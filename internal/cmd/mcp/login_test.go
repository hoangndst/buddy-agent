package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	core "github.com/hoangndst/buddy-agent/internal/mcp"
)

func TestPerformOAuthPKCELogin_Success(t *testing.T) {
	var mu sync.Mutex
	var recordedChallenge, recordedMethod, recordedVerifier, recordedCode string

	var provider *httptest.Server
	provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorize":
			q := r.URL.Query()
			mu.Lock()
			recordedChallenge = q.Get("code_challenge")
			recordedMethod = q.Get("code_challenge_method")
			recordedCode = "auth-code-xyz"
			mu.Unlock()

			redirect, err := url.Parse(q.Get("redirect_uri"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			rq := redirect.Query()
			rq.Set("code", "auth-code-xyz")
			rq.Set("state", q.Get("state"))
			redirect.RawQuery = rq.Encode()
			http.Redirect(w, r, redirect.String(), http.StatusFound)

		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			recordedVerifier = r.FormValue("code_verifier")
			code := r.FormValue("code")
			wantCode := recordedCode
			wantChallenge := recordedChallenge
			mu.Unlock()

			if code != wantCode {
				http.Error(w, "bad code", http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256([]byte(recordedVerifier))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			if gotChallenge != wantChallenge {
				http.Error(w, "PKCE verification failed", http.StatusBadRequest)
				return
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-access-123",
				"token_type":    "Bearer",
				"refresh_token": "tok-refresh-456",
				"expires_in":    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	home := t.TempDir()
	tokenPath := core.OAuthTokenPath(home)
	var out bytes.Buffer

	tok, err := performOAuthPKCELogin(context.Background(), oauthLoginOptions{
		Server:    "remote-srv",
		AuthURL:   provider.URL + "/authorize",
		TokenURL:  provider.URL + "/token",
		ClientID:  "buddy-cli",
		Scopes:    []string{"read", "write"},
		NoBrowser: true,
		Timeout:   10 * time.Second,
		TokenPath: tokenPath,
		Out:       &out,
		OnAuthURL: func(authURL string) {
			go func() {
				resp, err := http.Get(authURL)
				if err == nil {
					_ = resp.Body.Close()
				}
			}()
		},
	})
	if err != nil {
		t.Fatalf("performOAuthPKCELogin failed: %v", err)
	}
	if tok.AccessToken != "tok-access-123" || tok.RefreshToken != "tok-refresh-456" || tok.TokenType != "Bearer" {
		t.Fatalf("unexpected token: %+v", tok)
	}
	if recordedMethod != "S256" || recordedChallenge == "" || recordedVerifier == "" {
		t.Fatalf("expected S256 PKCE parameters, method=%q challenge=%q verifier=%q", recordedMethod, recordedChallenge, recordedVerifier)
	}

	// Verify SaveOAuthTokens persists securely with 0600 permissions.
	if err := core.SaveOAuthTokens(tokenPath, core.OAuthTokenStore{"remote-srv": tok}); err != nil {
		t.Fatalf("SaveOAuthTokens failed: %v", err)
	}
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token file failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on %s, got %o", tokenPath, info.Mode().Perm())
	}
	loaded, err := core.LoadOAuthTokens(tokenPath)
	if err != nil {
		t.Fatalf("LoadOAuthTokens failed: %v", err)
	}
	if loaded["remote-srv"] == nil || loaded["remote-srv"].AccessToken != "tok-access-123" {
		t.Fatalf("unexpected persisted token: %+v", loaded)
	}
}

func TestPerformOAuthPKCELogin_RejectsStateMismatch(t *testing.T) {
	_, err := performOAuthPKCELogin(context.Background(), oauthLoginOptions{
		Server:    "remote-srv",
		AuthURL:   "https://auth.example.com/authorize",
		TokenURL:  "https://auth.example.com/token",
		ClientID:  "buddy-cli",
		NoBrowser: true,
		Timeout:   5 * time.Second,
		OnAuthURL: func(authURL string) {
			go func() {
				u, err := url.Parse(authURL)
				if err != nil {
					return
				}
				cb, err := url.Parse(u.Query().Get("redirect_uri"))
				if err != nil {
					return
				}
				q := cb.Query()
				q.Set("code", "abc")
				q.Set("state", "forged-state")
				cb.RawQuery = q.Encode()
				resp, err := http.Get(cb.String())
				if err == nil {
					_ = resp.Body.Close()
				}
			}()
		},
	})
	if err == nil || !strings.Contains(err.Error(), "state mismatch") {
		t.Fatalf("expected state mismatch error, got %v", err)
	}
}

func TestPersistOAuthClientConfig_Atomic0600(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	if err := core.SaveGlobalConfig(home, &core.Config{
		MCPServers: map[string]core.ServerConfig{
			"remote": {URL: "https://mcp.example.com"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if err := persistOAuthClientConfig(
		project, home, "global", "remote",
		"https://auth.example.com/authorize",
		"https://auth.example.com/token",
		"dcr-client-id",
		"dcr-client-secret",
		[]string{"read", "write"},
	); err != nil {
		t.Fatalf("persistOAuthClientConfig failed: %v", err)
	}

	cfgPath := home + "/.buddy/mcp.json"
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on %s, got %o", cfgPath, info.Mode().Perm())
	}

	loaded, err := core.LoadConfig(project, home)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	srv := loaded.MCPServers["remote"]
	if srv.OAuth == nil || srv.OAuth.ClientID != "dcr-client-id" || srv.OAuth.ClientSecret != "dcr-client-secret" ||
		srv.OAuth.AuthURL != "https://auth.example.com/authorize" || srv.OAuth.TokenURL != "https://auth.example.com/token" {
		t.Fatalf("unexpected persisted OAuth config: %+v", srv.OAuth)
	}
}
