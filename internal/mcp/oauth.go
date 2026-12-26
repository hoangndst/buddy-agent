package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const maxOAuthDiscoveryBytes = 256 * 1024

// oauthStoreMu serializes read-modify-write updates to the OAuth token file within a process.
var oauthStoreMu sync.Mutex

// OAuthConfig configures optional OAuth2 token refresh for a remote MCP server.
type OAuthConfig struct {
	AuthURL      string   `json:"authUrl,omitempty"`
	TokenURL     string   `json:"tokenUrl,omitempty"`
	ClientID     string   `json:"clientId,omitempty"`
	ClientSecret string   `json:"clientSecret,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
}

// OAuthMetadata describes endpoints discovered via RFC 9728 / RFC 8414 well-known metadata.
type OAuthMetadata struct {
	Issuer                string   `json:"issuer,omitempty"`
	AuthorizationEndpoint string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string   `json:"token_endpoint,omitempty"`
	RegistrationEndpoint  string   `json:"registration_endpoint,omitempty"`
	ScopesSupported       []string `json:"scopes_supported,omitempty"`
}

// DiscoverOAuthMetadata discovers OAuth2 authorization metadata for an MCP server URL
// using RFC 9728 (/.well-known/oauth-protected-resource) and RFC 8414
// (/.well-known/oauth-authorization-server) with an SSRF-safe HTTP client and bounded reads.
func DiscoverOAuthMetadata(ctx context.Context, serverURL string) (*OAuthMetadata, error) {
	client, transport := newSSRFUnsafeFreeHTTPClient()
	defer transport.CloseIdleConnections()
	return DiscoverOAuthMetadataWithClient(ctx, client, serverURL)
}

// DiscoverOAuthMetadataWithClient performs RFC 9728 / RFC 8414 discovery using client.
// If client is nil, an SSRF-safe default HTTP client is used.
func DiscoverOAuthMetadataWithClient(ctx context.Context, client *http.Client, serverURL string) (*OAuthMetadata, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := validateOAuthDiscoveryURL(serverURL)
	if err != nil {
		return nil, err
	}
	if client == nil {
		var transport *http.Transport
		client, transport = newSSRFUnsafeFreeHTTPClient()
		defer transport.CloseIdleConnections()
	}

	origin := parsed.Scheme + "://" + parsed.Host
	authServerBase := origin

	// 1. RFC 9728 Protected Resource Metadata (best-effort)
	var protectedURLs []string
	if cleanPath := strings.TrimRight(parsed.Path, "/"); cleanPath != "" && cleanPath != "/" {
		protectedURLs = append(protectedURLs, origin+"/.well-known/oauth-protected-resource"+cleanPath)
	}
	protectedURLs = append(protectedURLs, origin+"/.well-known/oauth-protected-resource")

	for _, u := range protectedURLs {
		var prm struct {
			AuthorizationServers []string `json:"authorization_servers"`
			ScopesSupported      []string `json:"scopes_supported"`
		}
		if err := fetchJSONBounded(ctx, client, u, &prm); err == nil && len(prm.AuthorizationServers) > 0 {
			candidate := strings.TrimSpace(prm.AuthorizationServers[0])
			if _, vErr := validateOAuthDiscoveryURL(candidate); vErr == nil {
				authServerBase = strings.TrimRight(candidate, "/")
				break
			}
		}
	}

	// 2. RFC 8414 Authorization Server Metadata
	authParsed, err := validateOAuthDiscoveryURL(authServerBase)
	if err != nil {
		return nil, err
	}
	authOrigin := authParsed.Scheme + "://" + authParsed.Host
	var authURLs []string
	if cleanPath := strings.TrimRight(authParsed.Path, "/"); cleanPath != "" && cleanPath != "/" {
		authURLs = append(authURLs, authOrigin+"/.well-known/oauth-authorization-server"+cleanPath)
	}
	authURLs = append(authURLs, authOrigin+"/.well-known/oauth-authorization-server")
	if authOrigin != origin {
		authURLs = append(authURLs, origin+"/.well-known/oauth-authorization-server")
	}

	var lastErr error
	for _, u := range authURLs {
		var meta OAuthMetadata
		if err := fetchJSONBounded(ctx, client, u, &meta); err != nil {
			lastErr = err
			continue
		}
		if meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" {
			return &meta, nil
		}
		lastErr = fmt.Errorf("metadata at %s missing authorization_endpoint or token_endpoint", u)
	}
	if lastErr == nil {
		lastErr = errors.New("no OAuth authorization server metadata found")
	}
	return nil, fmt.Errorf("discover OAuth metadata for %s: %w", serverURL, lastErr)
}

// RegisterOAuthClient performs optional RFC 7591 Dynamic Client Registration against registrationEndpoint.
func RegisterOAuthClient(ctx context.Context, client *http.Client, registrationEndpoint, clientName, redirectURI string, scopes []string) (clientID, clientSecret string, err error) {
	if _, err := validateOAuthDiscoveryURL(registrationEndpoint); err != nil {
		return "", "", err
	}
	if client == nil {
		var transport *http.Transport
		client, transport = newSSRFUnsafeFreeHTTPClient()
		defer transport.CloseIdleConnections()
	}
	payload := map[string]any{
		"client_name":                clientName,
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	}
	if len(scopes) > 0 {
		payload["scope"] = strings.Join(scopes, " ")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, registrationEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("dynamic client registration failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthDiscoveryBytes))
	if err != nil {
		return "", "", fmt.Errorf("read registration response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("registration endpoint returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var reg struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(raw, &reg); err != nil {
		return "", "", fmt.Errorf("decode registration response: %w", err)
	}
	if reg.ClientID == "" {
		return "", "", errors.New("registration response missing client_id")
	}
	return reg.ClientID, reg.ClientSecret, nil
}

func validateOAuthDiscoveryURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid OAuth URL %q: %w", rawURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported OAuth URL scheme %q (must be http or https)", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("invalid OAuth URL %q: missing host", rawURL)
	}
	return u, nil
}

func fetchJSONBounded(ctx context.Context, client *http.Client, targetURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, targetURL)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthDiscoveryBytes))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

var oauthBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("100::/64"),
}

func isBlockedOAuthIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range oauthBlockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func newSSRFUnsafeFreeHTTPClient() (*http.Client, *http.Transport) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP addresses found for %s", host)
			}
			for _, ipAddr := range ips {
				if isBlockedOAuthIP(ipAddr.IP) {
					return nil, fmt.Errorf("blocked OAuth discovery target IP %s (%s)", ipAddr.IP, host)
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	client := &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects during OAuth discovery")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("blocked redirect to scheme %q", req.URL.Scheme)
			}
			return nil
		},
	}
	return client, transport
}

// OAuthTokenStore maps MCP server names to their persisted OAuth2 tokens.
type OAuthTokenStore map[string]*oauth2.Token

func OAuthTokenPath(home string) string { return filepath.Join(home, ".buddy", "mcp-oauth.json") }

func LoadOAuthTokens(path string) (OAuthTokenStore, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return OAuthTokenStore{}, nil
	}
	if err != nil {
		return nil, err
	}
	var tokens OAuthTokenStore
	if err := json.Unmarshal(b, &tokens); err != nil {
		return nil, fmt.Errorf("decode MCP OAuth tokens: %w", err)
	}
	if tokens == nil {
		tokens = OAuthTokenStore{}
	}
	return tokens, nil
}

func SaveOAuthTokens(path string, tokens OAuthTokenStore) error {
	b, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".mcp-oauth-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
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
	return os.Rename(tmp.Name(), path)
}

func updateOAuthToken(path, serverName string, tok *oauth2.Token) error {
	if path == "" || serverName == "" || tok == nil {
		return nil
	}
	oauthStoreMu.Lock()
	defer oauthStoreMu.Unlock()

	tokens, err := LoadOAuthTokens(path)
	if err != nil {
		return err
	}
	tokens[serverName] = tok
	return SaveOAuthTokens(path, tokens)
}
