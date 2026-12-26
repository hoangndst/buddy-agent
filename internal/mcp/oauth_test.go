package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestOAuthTokenStoreRoundTripAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".buddy", "tokens.json")
	want := OAuthTokenStore{"graphify": &oauth2.Token{AccessToken: "secret", RefreshToken: "refresh"}}
	if err := SaveOAuthTokens(path, want); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	got, err := LoadOAuthTokens(path)
	if err != nil {
		t.Fatal(err)
	}
	if got["graphify"].AccessToken != "secret" || got["graphify"].RefreshToken != "refresh" {
		t.Fatalf("got %#v", got)
	}
}

func TestStreamableTransport_OAuthBearerAndRefreshPersistence(t *testing.T) {
	var gotAuth string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer apiSrv.Close()

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh-access-token",
			"refresh_token": "fresh-refresh-token",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer tokenSrv.Close()

	tokenPath := filepath.Join(t.TempDir(), ".buddy", "mcp-oauth.json")
	expired := &oauth2.Token{
		AccessToken:  "stale-access-token",
		RefreshToken: "old-refresh-token",
		Expiry:       time.Now().Add(-5 * time.Minute),
	}
	if err := SaveOAuthTokens(tokenPath, OAuthTokenStore{"docs": expired}); err != nil {
		t.Fatal(err)
	}

	transport, err := newStreamableTransportWithOAuth("docs", ServerConfig{
		URL: apiSrv.URL,
		OAuth: &OAuthConfig{
			TokenURL:     tokenSrv.URL,
			ClientID:     "buddy",
			ClientSecret: "secret",
		},
	}, tokenPath)
	if err != nil {
		t.Fatalf("newStreamableTransportWithOAuth failed: %v", err)
	}
	if transport.HTTPClient == nil {
		t.Fatal("expected HTTPClient configured with OAuth round tripper")
	}

	resp, err := transport.HTTPClient.Get(apiSrv.URL)
	if err != nil {
		t.Fatalf("GET failed: %v", err)
	}
	_ = resp.Body.Close()

	if gotAuth != "Bearer fresh-access-token" {
		t.Fatalf("Authorization header = %q, want %q", gotAuth, "Bearer fresh-access-token")
	}

	saved, err := LoadOAuthTokens(tokenPath)
	if err != nil {
		t.Fatalf("LoadOAuthTokens failed: %v", err)
	}
	if saved["docs"] == nil || saved["docs"].AccessToken != "fresh-access-token" {
		t.Fatalf("expected refreshed token persisted, got %#v", saved["docs"])
	}
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 perms after refresh save, got %o", info.Mode().Perm())
	}
}

func TestStreamableTransport_ExplicitAuthHeaderTakesPrecedence(t *testing.T) {
	var gotAuth string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer apiSrv.Close()

	refreshCalled := false
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refreshCalled = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer tokenSrv.Close()

	tokenPath := filepath.Join(t.TempDir(), ".buddy", "mcp-oauth.json")
	if err := SaveOAuthTokens(tokenPath, OAuthTokenStore{
		"docs": &oauth2.Token{
			AccessToken:  "stale-oauth-token",
			RefreshToken: "refresh-token",
			Expiry:       time.Now().Add(-5 * time.Minute),
		},
	}); err != nil {
		t.Fatal(err)
	}

	transport, err := newStreamableTransportWithOAuth("docs", ServerConfig{
		URL: apiSrv.URL,
		Headers: map[string]string{
			"Authorization": "Bearer explicit-header-token",
		},
		OAuth: &OAuthConfig{
			TokenURL: tokenSrv.URL,
		},
	}, tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.HTTPClient.Get(apiSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if gotAuth != "Bearer explicit-header-token" {
		t.Fatalf("Authorization header = %q, want explicit header", gotAuth)
	}
	if refreshCalled {
		t.Fatalf("OAuth token refresh must not be called when explicit Authorization header is configured")
	}
}
