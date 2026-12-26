package cmdutil

import (
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/openai/openai-go"
)

// Factory provides dependency injection for CLI commands, enabling decoupled
// testing of configuration, IO streams, and runtime client managers.
type Factory struct {
	Policy            policy.Policy
	IOStreams         *IOStreams
	ConfigLoader      func() (*config.Config, error)
	MCPConfigLoader   func(projectDir, userHome string) (*mcp.Config, error)
	WorkDir           func() (string, error)
	UserHome          func() (string, error)
	Environ           func() []string
	NewClientManager  func(cfg *mcp.Config, baseEnv ...[]string) *mcp.ClientManager
	NewModelProvider  func(cfg *config.Config, client *openai.Client) provider.ModelProvider
	Store             func() (persistence.Store, func(), error)
	StoreForWorkspace func(wsDir string, dbPath ...string) (persistence.Store, func(), error)
}

// NewFactory constructs a default production command factory.
func NewFactory() *Factory {
	return &Factory{
		IOStreams:       SystemIOStreams(),
		ConfigLoader:    config.Load,
		MCPConfigLoader: mcp.LoadConfig,
		WorkDir:         os.Getwd,
		UserHome:        os.UserHomeDir,
		Environ:         os.Environ,
		NewClientManager: func(cfg *mcp.Config, baseEnv ...[]string) *mcp.ClientManager {
			return mcp.NewClientManager(cfg, baseEnv...)
		},
		NewModelProvider: func(cfg *config.Config, client *openai.Client) provider.ModelProvider {
			retryPolicy := provider.DefaultRetryPolicy()
			if cfg == nil {
				return provider.NewRetryProvider(
					provider.NewAutoProvider(
						provider.NewChatCompletionsProvider(client),
						provider.NewResponsesProvider(client),
						false,
					),
					retryPolicy,
				)
			}
			prov, err := provider.NewProvider(provider.FactoryConfig{
				APIType:    cfg.APIType,
				BaseURL:    cfg.BaseURL,
				APIKey:     cfg.APIKey,
				IsLocal:    cfg.IsLocal,
				HTTPClient: &http.Client{Timeout: 120 * time.Second},
				Retry:      &retryPolicy,
			})
			if err == nil {
				return prov
			}
			return provider.NewRetryProvider(
				provider.NewAutoProvider(
					provider.NewChatCompletionsProvider(client),
					provider.NewResponsesProvider(client),
					cfg.IsLocal,
				),
				retryPolicy,
			)
		},
		Store: func() (persistence.Store, func(), error) {
			cfg, err := config.Load()
			if err != nil {
				return nil, nil, err
			}
			dbPath := cfg.DBPath
			if dbPath == "" {
				ws := cfg.WorkspaceDir
				if ws == "" {
					ws = "."
				}
				dbPath = filepath.Join(ws, ".buddy", "history.db")
			}
			store, err := persistence.NewSQLiteStore(dbPath)
			if err != nil {
				if home, homeErr := os.UserHomeDir(); homeErr == nil {
					fallbackPath := filepath.Join(home, ".buddy", "history.db")
					store, err = persistence.NewSQLiteStore(fallbackPath)
				}
				if err != nil {
					return nil, nil, err
				}
			}
			cleanup := func() {
				_ = store.Close()
			}
			return store, cleanup, nil
		},
		StoreForWorkspace: func(wsDir string, customDBPath ...string) (persistence.Store, func(), error) {
			var dbPath string
			if len(customDBPath) > 0 && customDBPath[0] != "" {
				dbPath = customDBPath[0]
			}
			if dbPath == "" {
				ws := wsDir
				if ws == "" {
					ws = "."
				}
				dbPath = filepath.Join(ws, ".buddy", "history.db")
			}
			store, err := persistence.NewSQLiteStore(dbPath)
			if err != nil {
				if home, homeErr := os.UserHomeDir(); homeErr == nil {
					fallbackPath := filepath.Join(home, ".buddy", "history.db")
					store, err = persistence.NewSQLiteStore(fallbackPath)
				}
				if err != nil {
					return nil, nil, err
				}
			}
			cleanup := func() {
				_ = store.Close()
			}
			return store, cleanup, nil
		},
	}
}
