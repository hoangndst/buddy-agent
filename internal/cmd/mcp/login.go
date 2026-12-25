package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	core "github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"
)

type oauthLoginOptions struct {
	Server       string
	AuthURL      string
	TokenURL     string
	ClientID     string
	ClientSecret string
	Scopes       []string
	NoBrowser    bool
	Timeout      time.Duration
	TokenPath    string
	Out          io.Writer
	HTTPClient           *http.Client
	OpenBrowser          func(string) error
	OnAuthURL            func(string) // Optional hook used by tests to drive the callback flow.
	registrationEndpoint string
}

// NewCmdLogin constructs the 'buddy mcp login <server>' command implementing
// OAuth2 Authorization Code + PKCE (S256) with a local 127.0.0.1:0 callback server.
func NewCmdLogin(f *cmdutil.Factory) *cobra.Command {
	var opts oauthLoginOptions
	cmd := &cobra.Command{
		Use:   "login <server>",
		Short: "Authenticate with a remote MCP server via OAuth2 PKCE",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Server = args[0]
			opts.Out = f.IOStreams.Out

			dir, home, err := projectPaths(f)
			if err != nil {
				return err
			}

			cfgLoader := f.MCPConfigLoader
			if cfgLoader == nil {
				cfgLoader = core.LoadConfig
			}
			cfg, err := cfgLoader(dir, home)
			if err != nil {
				return fmt.Errorf("load MCP config: %w", err)
			}
			srv, ok := cfg.MCPServers[opts.Server]
			if !ok {
				return fmt.Errorf("%w: %s", core.ErrServerNotFound, opts.Server)
			}
			if srv.OAuth != nil {
				if opts.AuthURL == "" {
					opts.AuthURL = srv.OAuth.AuthURL
				}
				if opts.TokenURL == "" {
					opts.TokenURL = srv.OAuth.TokenURL
				}
				if opts.ClientID == "" {
					opts.ClientID = srv.OAuth.ClientID
				}
				if opts.ClientSecret == "" {
					opts.ClientSecret = srv.OAuth.ClientSecret
				}
				if len(opts.Scopes) == 0 && len(srv.OAuth.Scopes) > 0 {
					opts.Scopes = append([]string(nil), srv.OAuth.Scopes...)
				}
			}
			if opts.TokenPath == "" {
				opts.TokenPath = core.OAuthTokenPath(home)
			}

			var discoveredMeta *core.OAuthMetadata
			if (opts.AuthURL == "" || opts.TokenURL == "" || opts.ClientID == "") && strings.TrimSpace(srv.URL) != "" {
				meta, dErr := core.DiscoverOAuthMetadataWithClient(cmd.Context(), opts.HTTPClient, srv.URL)
				if dErr == nil {
					discoveredMeta = meta
					if opts.AuthURL == "" {
						opts.AuthURL = meta.AuthorizationEndpoint
					}
					if opts.TokenURL == "" {
						opts.TokenURL = meta.TokenEndpoint
					}
					if len(opts.Scopes) == 0 && len(meta.ScopesSupported) > 0 {
						opts.Scopes = append([]string(nil), meta.ScopesSupported...)
					}
				} else if opts.AuthURL == "" || opts.TokenURL == "" {
					return fmt.Errorf("auto-discover OAuth metadata for %q failed: %w (specify --auth-url and --token-url manually)", opts.Server, dErr)
				}
			}

			if opts.AuthURL == "" {
				return errors.New("authorization URL is required (specify --auth-url or configure oauth.authUrl)")
			}
			if opts.TokenURL == "" {
				return errors.New("token URL is required (specify --token-url or configure oauth.tokenUrl)")
			}
			if opts.ClientID == "" && (discoveredMeta == nil || discoveredMeta.RegistrationEndpoint == "") {
				return errors.New("client ID is required (specify --client-id or configure oauth.clientId)")
			}
			if discoveredMeta != nil {
				opts.registrationEndpoint = discoveredMeta.RegistrationEndpoint
			}

			tok, regClientID, regClientSecret, err := performOAuthPKCELoginWithDCR(cmd.Context(), opts)
			if err != nil {
				return err
			}

			if regClientID != "" {
				opts.ClientID = regClientID
			}
			if regClientSecret != "" {
				opts.ClientSecret = regClientSecret
			}
			if regClientID != "" || discoveredMeta != nil {
				if err := persistOAuthClientConfig(dir, home, srv.Source, opts.Server, opts.AuthURL, opts.TokenURL, opts.ClientID, opts.ClientSecret, opts.Scopes); err != nil {
					return fmt.Errorf("persist OAuth client config: %w", err)
				}
			}

			tokens, err := core.LoadOAuthTokens(opts.TokenPath)
			if err != nil {
				return err
			}
			tokens[opts.Server] = tok
			if err := core.SaveOAuthTokens(opts.TokenPath, tokens); err != nil {
				return fmt.Errorf("save OAuth tokens: %w", err)
			}

			_, err = fmt.Fprintf(f.IOStreams.Out, "Saved OAuth token for MCP server %q to %s\n", opts.Server, opts.TokenPath)
			return err
		},
	}

	cmd.Flags().StringVar(&opts.AuthURL, "auth-url", "", "OAuth2 authorization endpoint URL")
	cmd.Flags().StringVar(&opts.TokenURL, "token-url", "", "OAuth2 token endpoint URL (defaults to server oauth.tokenUrl)")
	cmd.Flags().StringVar(&opts.ClientID, "client-id", "", "OAuth2 client ID (defaults to server oauth.clientId)")
	cmd.Flags().StringVar(&opts.ClientSecret, "client-secret", "", "OAuth2 client secret (defaults to server oauth.clientSecret)")
	cmd.Flags().StringSliceVar(&opts.Scopes, "scope", nil, "OAuth2 scopes (defaults to server oauth.scopes)")
	cmd.Flags().BoolVar(&opts.NoBrowser, "no-browser", false, "Print the authorization URL instead of opening a browser")
	cmd.Flags().DurationVar(&opts.Timeout, "timeout", 2*time.Minute, "Maximum time to wait for OAuth callback")

	return cmd
}

func generatePKCE() (verifier, challenge string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate PKCE verifier: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

func generateState() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate OAuth state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

type callbackResult struct {
	code string
	err  error
}

func performOAuthPKCELogin(ctx context.Context, opts oauthLoginOptions) (*oauth2.Token, error) {
	tok, _, _, err := performOAuthPKCELoginWithDCR(ctx, opts)
	return tok, err
}

func performOAuthPKCELoginWithDCR(ctx context.Context, opts oauthLoginOptions) (*oauth2.Token, string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	loginCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	verifier, challenge, err := generatePKCE()
	if err != nil {
		return nil, "", "", err
	}
	state, err := generateState()
	if err != nil {
		return nil, "", "", err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", "", fmt.Errorf("start loopback callback listener: %w", err)
	}
	redirectURI := fmt.Sprintf("http://%s/callback", ln.Addr().String())

	var registeredClientID, registeredClientSecret string
	if opts.ClientID == "" && opts.registrationEndpoint != "" {
		cid, csec, regErr := core.RegisterOAuthClient(loginCtx, opts.HTTPClient, opts.registrationEndpoint, "buddy-agent", redirectURI, opts.Scopes)
		if regErr != nil {
			return nil, "", "", fmt.Errorf("dynamic client registration: %w", regErr)
		}
		opts.ClientID = cid
		registeredClientID = cid
		if opts.ClientSecret == "" {
			opts.ClientSecret = csec
			registeredClientSecret = csec
		}
	}

	resultCh := make(chan callbackResult, 1)
	var once sync.Once
	send := func(res callbackResult) {
		once.Do(func() { resultCh <- res })
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if errParam := q.Get("error"); errParam != "" {
			desc := q.Get("error_description")
			http.Error(w, "OAuth authorization failed: "+errParam, http.StatusBadRequest)
			if desc != "" {
				send(callbackResult{err: fmt.Errorf("oauth error %s: %s", errParam, desc)})
			} else {
				send(callbackResult{err: fmt.Errorf("oauth error: %s", errParam)})
			}
			return
		}
		if q.Get("state") != state {
			http.Error(w, "Invalid OAuth state parameter", http.StatusBadRequest)
			send(callbackResult{err: errors.New("oauth state mismatch (possible CSRF)")})
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "Missing authorization code", http.StatusBadRequest)
			send(callbackResult{err: errors.New("oauth callback missing authorization code")})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body><h1>Authentication complete</h1><p>You may close this window.</p></body></html>")
		send(callbackResult{code: code})
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutdownCancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	authURL, err := buildAuthURL(opts.AuthURL, opts.ClientID, redirectURI, state, challenge, opts.Scopes)
	if err != nil {
		return nil, "", "", err
	}

	if opts.Out != nil {
		_, _ = fmt.Fprintf(opts.Out, "Authorize MCP server %q by opening:\n%s\n", opts.Server, authURL)
	}
	if opts.OnAuthURL != nil {
		opts.OnAuthURL(authURL)
	} else if !opts.NoBrowser {
		opener := opts.OpenBrowser
		if opener == nil {
			opener = defaultOpenBrowser
		}
		_ = opener(authURL)
	}

	var res callbackResult
	select {
	case res = <-resultCh:
	case <-loginCtx.Done():
		return nil, "", "", fmt.Errorf("oauth login timed out or canceled: %w", loginCtx.Err())
	}
	if res.err != nil {
		return nil, "", "", res.err
	}

	tok, err := exchangeAuthCode(loginCtx, opts.HTTPClient, opts.TokenURL, opts.ClientID, opts.ClientSecret, redirectURI, res.code, verifier)
	if err != nil {
		return nil, "", "", err
	}
	return tok, registeredClientID, registeredClientSecret, nil
}

// persistOAuthClientConfig atomically persists OAuth2 client credentials and endpoints
// into the server's MCP config file with 0600 permissions so token refresh works after expiry.
func persistOAuthClientConfig(projectDir, userHome, source, serverName, authURL, tokenURL, clientID, clientSecret string, scopes []string) error {
	var cfgPath string
	isProject := source == "project"
	if isProject {
		cfgPath = filepath.Join(projectDir, ".buddy", "mcp.json")
	} else {
		cfgPath = filepath.Join(userHome, ".buddy", "mcp.json")
	}

	var rawDoc core.Config
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		rawDoc.MCPServers = make(map[string]core.ServerConfig)
	} else {
		if err := json.Unmarshal(data, &rawDoc); err != nil {
			return fmt.Errorf("parse %s: %w", cfgPath, err)
		}
		if rawDoc.MCPServers == nil {
			rawDoc.MCPServers = make(map[string]core.ServerConfig)
		}
	}

	srv, ok := rawDoc.MCPServers[serverName]
	if !ok {
		return nil
	}
	if srv.OAuth == nil {
		srv.OAuth = &core.OAuthConfig{}
	}
	if authURL != "" {
		srv.OAuth.AuthURL = authURL
	}
	if tokenURL != "" {
		srv.OAuth.TokenURL = tokenURL
	}
	if clientID != "" {
		srv.OAuth.ClientID = clientID
	}
	if clientSecret != "" {
		srv.OAuth.ClientSecret = clientSecret
	}
	if len(scopes) > 0 && len(srv.OAuth.Scopes) == 0 {
		srv.OAuth.Scopes = append([]string(nil), scopes...)
	}
	rawDoc.MCPServers[serverName] = srv

	dir := filepath.Dir(cfgPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(core.Config{MCPServers: rawDoc.MCPServers}, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	tmp, err := os.CreateTemp(dir, ".mcp-oauth-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), cfgPath); err != nil {
		return err
	}
	if isProject {
		if err := core.TrustProject(projectDir, userHome); err != nil {
			return fmt.Errorf("refresh project MCP trust after saving OAuth config: %w", err)
		}
	}
	return nil
}

func buildAuthURL(rawAuthURL, clientID, redirectURI, state, codeChallenge string, scopes []string) (string, error) {
	u, err := url.Parse(rawAuthURL)
	if err != nil {
		return "", fmt.Errorf("invalid auth URL: %w", err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func exchangeAuthCode(ctx context.Context, client *http.Client, tokenURL, clientID, clientSecret, redirectURI, code, codeVerifier string) (*oauth2.Token, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {codeVerifier},
	}
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("token exchange request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read token response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("token endpoint returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var raw struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode token response: %w", err)
	}
	if raw.AccessToken == "" {
		return nil, errors.New("token response missing access_token")
	}

	tok := &oauth2.Token{
		AccessToken:  raw.AccessToken,
		TokenType:    raw.TokenType,
		RefreshToken: raw.RefreshToken,
	}
	if raw.ExpiresIn > 0 {
		tok.Expiry = time.Now().Add(time.Duration(raw.ExpiresIn) * time.Second)
	}
	return tok, nil
}

func defaultOpenBrowser(targetURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", targetURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	return cmd.Start()
}
