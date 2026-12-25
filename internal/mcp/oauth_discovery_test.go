package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDiscoverOAuthMetadataAndRegisterClient(t *testing.T) {
	var mux http.ServeMux
	var authSrv *httptest.Server
	authSrv = httptest.NewServer(&mux)
	defer authSrv.Close()

	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"authorization_servers": []string{authSrv.URL},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(OAuthMetadata{
			Issuer:                authSrv.URL,
			AuthorizationEndpoint: authSrv.URL + "/authorize",
			TokenEndpoint:         authSrv.URL + "/token",
			RegistrationEndpoint:  authSrv.URL + "/register",
			ScopesSupported:       []string{"read", "write"},
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"client_id":     "dyn-client-123",
			"client_secret": "dyn-secret-456",
		})
	})

	meta, err := DiscoverOAuthMetadataWithClient(context.Background(), authSrv.Client(), authSrv.URL+"/mcp")
	if err != nil {
		t.Fatalf("DiscoverOAuthMetadataWithClient failed: %v", err)
	}
	if meta.AuthorizationEndpoint != authSrv.URL+"/authorize" || meta.TokenEndpoint != authSrv.URL+"/token" {
		t.Fatalf("unexpected metadata: %+v", meta)
	}
	if meta.RegistrationEndpoint != authSrv.URL+"/register" {
		t.Fatalf("unexpected registration endpoint: %+v", meta)
	}

	cid, csec, err := RegisterOAuthClient(context.Background(), authSrv.Client(), meta.RegistrationEndpoint, "buddy-agent", "http://127.0.0.1:9999/callback", meta.ScopesSupported)
	if err != nil {
		t.Fatalf("RegisterOAuthClient failed: %v", err)
	}
	if cid != "dyn-client-123" || csec != "dyn-secret-456" {
		t.Fatalf("unexpected dynamic client creds: %q %q", cid, csec)
	}

	// Default SSRF-safe client blocks loopback
	if _, err := DiscoverOAuthMetadata(context.Background(), authSrv.URL); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("expected SSRF block for loopback URL, got %v", err)
	}
}
