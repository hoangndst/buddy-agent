package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/oauth2"
)

// oauthStoreMu serializes read-modify-write updates to the OAuth token file within a process.
var oauthStoreMu sync.Mutex

// OAuthConfig configures optional OAuth2 token refresh for a remote MCP server.
type OAuthConfig struct {
	TokenURL     string   `json:"tokenUrl,omitempty"`
	ClientID     string   `json:"clientId,omitempty"`
	ClientSecret string   `json:"clientSecret,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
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
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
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
