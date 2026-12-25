package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/client"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/cron"
	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/execenv"
	"github.com/hoangndst/buddy-agent/internal/ext"
	core "github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/spf13/cobra"
)

func newCmdStart(f *cmdutil.Factory) *cobra.Command {
	var socketPath string
	var foreground bool
	var detach bool

	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the buddy-agent background daemon",
		RunE: func(c *cobra.Command, _ []string) error {
			if socketPath == "" {
				socketPath = daemon.GetDefaultSocketPath()
			}

			if foreground && detach {
				return fmt.Errorf("--foreground and --detach cannot be combined")
			}

			if detach || !foreground {
				// Spawn detached background process
				execPath, err := os.Executable()
				if err != nil {
					execPath = os.Args[0]
				}

				cmdArgs := []string{"daemon", "start", "--foreground"}
				if socketPath != "" {
					cmdArgs = append(cmdArgs, "--socket", socketPath)
				}

				proc := exec.Command(execPath, cmdArgs...)
				// Detach from current process group
				client.SetDetachedProcess(proc)
				if err := proc.Start(); err != nil {
					return fmt.Errorf("failed to start background daemon: %w", err)
				}

				// Wait until daemon.ping succeeds on the Unix socket.
				deadline := time.Now().Add(5 * time.Second)
				var lastErr error
				for time.Now().Before(deadline) {
					time.Sleep(25 * time.Millisecond)
					cl, err := client.Connect(socketPath)
					if err != nil {
						lastErr = err
						continue
					}
					pingErr := cl.Ping()
					_ = cl.Close()
					if pingErr == nil {
						_, _ = fmt.Fprintf(f.IOStreams.Out, "Daemon started in background (PID: %d, socket: %s)\n", proc.Process.Pid, socketPath)
						return nil
					}
					lastErr = pingErr
				}
				return fmt.Errorf("daemon started (PID: %d) but daemon.ping did not succeed on %s: %v", proc.Process.Pid, socketPath, lastErr)
			}

			// Foreground execution mode
			sockMgr := daemon.NewSocketManager(socketPath)
			storePool := daemon.NewStorePool()
			userHome := ""
			var homeErr error
			if f.UserHome != nil {
				userHome, homeErr = f.UserHome()
			} else {
				userHome, homeErr = os.UserHomeDir()
			}
			if homeErr != nil {
				return fmt.Errorf("resolve user home for conversation catalog: %w", homeErr)
			}
			workspaceCatalog, err := persistence.NewWorkspaceCatalog(filepath.Join(userHome, ".buddy", "workspaces.db"))
			if err != nil {
				return fmt.Errorf("open conversation workspace catalog: %w", err)
			}
			daemonFactory := *f
			if openStore := f.StoreForWorkspace; openStore != nil {
				daemonFactory.StoreForWorkspace = func(workspace string, customDBPath ...string) (persistence.Store, func(), error) {
					dbPath := ""
					if len(customDBPath) > 0 {
						dbPath = customDBPath[0]
					}
					if dbPath == "" {
						if workspace == "" {
							workspace = "."
						}
						dbPath = filepath.Join(workspace, ".buddy", "history.db")
					}
					key, err := filepath.Abs(filepath.Clean(dbPath))
					if err != nil {
						return nil, nil, err
					}
					if resolved, err := filepath.EvalSymlinks(key); err == nil {
						key = resolved
					}
					return storePool.Get(key, func() (persistence.Store, func(), error) {
						return openStore(workspace, customDBPath...)
					})
				}
			}

			engineFactory := func(sessionID string, params protocol.SessionStartParams, emitHandler agent.EventHandler) (*agent.Engine, func(), error) {
				return buildEngineForSession(c.Context(), &daemonFactory, sessionID, params, emitHandler)
			}

			sessionMgr := daemon.NewSessionManager(engineFactory)
			sessionMgr.SetStorePool(storePool)
			sessionMgr.SetWorkspaceCatalog(workspaceCatalog)
			if userHome != "" {
				wd := ""
				if f.WorkDir != nil {
					wd, _ = f.WorkDir()
				}
				if wd == "" {
					wd, _ = os.Getwd()
				}
				cfgLoader := f.MCPConfigLoader
				if cfgLoader == nil {
					cfgLoader = core.LoadConfig
				}
				if mcpCfg, mcpErr := cfgLoader(wd, userHome); mcpErr == nil && mcpCfg != nil && len(mcpCfg.MCPServers) > 0 {
					var mcpMgr *core.ClientManager
					if f.NewClientManager != nil {
						mcpMgr = f.NewClientManager(mcpCfg)
					} else {
						mcpMgr = core.NewClientManager(mcpCfg)
					}
					_ = mcpMgr.StartAll(c.Context())
					sessionMgr.SetMCPManager(mcpMgr)
				}
			}
			server := daemon.NewServer(sockMgr, sessionMgr)
			if home, homeErr := f.UserHome(); homeErr == nil && home != "" {
				if sched, schedErr := cron.NewScheduler(filepath.Join(home, ".buddy", "cron.json")); schedErr == nil {
					server.SetCronScheduler(sched)
				}
			}

			if err := server.Start(); err != nil {
				sessionMgr.Drain(0)
				return fmt.Errorf("daemon failed to start: %w", err)
			}

			_, _ = fmt.Fprintf(f.IOStreams.Out, "Daemon listening on %s (PID: %d)\n", socketPath, os.Getpid())

			// Wait for termination signal or programmatic server shutdown
			sigCh := make(chan os.Signal, 1)
			signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
			select {
			case sig := <-sigCh:
				_, _ = fmt.Fprintf(f.IOStreams.Out, "\nReceived signal %s; shutting down daemon...\n", sig)
				return server.Stop()
			case <-server.Done():
				_, _ = fmt.Fprintln(f.IOStreams.Out, "Daemon stopped via RPC.")
				return nil
			}
		},
	}

	cmd.Flags().StringVar(&socketPath, "socket", "", "Path to the Unix domain socket")
	cmd.Flags().BoolVar(&foreground, "foreground", false, "Run daemon in the foreground")
	cmd.Flags().BoolVar(&detach, "detach", false, "Run daemon detached in the background (default)")

	return cmd
}

func buildEngineForSession(
	ctx context.Context,
	f *cmdutil.Factory,
	sessionID string,
	params protocol.SessionStartParams,
	emitHandler agent.EventHandler,
) (*agent.Engine, func(), error) {
	if err := params.Policy.Validate(); err != nil {
		return nil, nil, err
	}
	cfg, err := f.ConfigLoader()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load configuration: %w", err)
	}

	apiKey := cfg.APIKey
	if params.APIKey != nil {
		apiKey = *params.APIKey
	} else if params.BaseURL != "" && params.BaseURL != cfg.BaseURL {
		apiKey = ""
	}
	baseURL := cfg.BaseURL
	if params.BaseURL != "" {
		baseURL = params.BaseURL
	}
	if params.CredentialSource == persistence.ConversationCredentialDaemonDefault && baseURL != cfg.BaseURL {
		return nil, nil, fmt.Errorf("conversation requires daemon-default credentials for endpoint %q, but daemon is configured for %q", baseURL, cfg.BaseURL)
	}
	if params.CredentialSource == persistence.ConversationCredentialEphemeral && params.APIKey == nil {
		apiKey = ""
	}
	isLocal := cfg.IsLocal
	if params.BaseURL != "" {
		isLocal = config.IsLocalEndpoint(baseURL)
	}
	apiType := cfg.APIType
	if params.APIType != "" {
		apiType = params.APIType
	}

	model := cfg.Model
	if params.Model != "" {
		model = params.Model
	}
	maxSteps := cfg.MaxSteps
	if params.MaxSteps > 0 || (params.MaxStepsSet && params.MaxSteps == 0) {
		maxSteps = params.MaxSteps
	}
	effort := cfg.ReasoningEffort
	if params.ReasoningEffort != nil {
		effort = *params.ReasoningEffort
	}
	maxCtx := cfg.MaxContextTokens
	if params.MaxContextTokens > 0 {
		maxCtx = params.MaxContextTokens
	} else if params.BaseURL != "" && isLocal != cfg.IsLocal {
		if isLocal {
			maxCtx = config.DefaultLocalContextTokens
		} else {
			maxCtx = config.DefaultRemoteContextTokens
		}
	}

	wsDir := cfg.WorkspaceDir
	if params.WorkspaceDir != "" {
		wsDir = params.WorkspaceDir
	}

	sessionCfg := *cfg
	sessionCfg.APIKey = apiKey
	sessionCfg.BaseURL = baseURL
	sessionCfg.IsLocal = isLocal
	sessionCfg.Model = model
	sessionCfg.MaxSteps = maxSteps
	sessionCfg.ReasoningEffort = effort
	sessionCfg.MaxContextTokens = maxCtx
	sessionCfg.WorkspaceDir = wsDir
	sessionCfg.APIType = apiType

	opts := []option.RequestOption{
		option.WithAPIKey(apiKey),
		option.WithRequestTimeout(120 * time.Second),
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	llmClient := openai.NewClient(opts...)

	var prov provider.ModelProvider
	if f.NewModelProvider != nil {
		prov = f.NewModelProvider(&sessionCfg, &llmClient)
	} else {
		switch apiType {
		case "chat":
			prov = provider.NewChatCompletionsProvider(&llmClient)
		case "responses":
			prov = provider.NewResponsesProvider(&llmClient)
		default:
			prov = provider.NewAutoProvider(
				provider.NewChatCompletionsProvider(&llmClient),
				provider.NewResponsesProvider(&llmClient),
				isLocal,
			)
		}
	}

	outputLimit := cfg.MaxOutputChars
	if params.MaxOutputChars > 0 {
		outputLimit = params.MaxOutputChars
	}
	memMgr := memory.NewManager(wsDir)
	params.Env = execenv.Filter(params.Env)
	reg, nativeCleanup, err := cmdutil.NativeToolsWithCleanup(params.Policy, wsDir, outputLimit, params.Env, memMgr)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize native tools: %w", err)
	}

	var cleanups []func()
	if nativeCleanup != nil {
		cleanups = append(cleanups, nativeCleanup)
	}
	returnCleanups := true
	defer func() {
		if returnCleanups {
			for _, c := range cleanups {
				c()
			}
		}
	}()

	var mcpCfg *core.Config
	var mcpErr error
	external := params.Policy.ExternalTools()
	if external && params.MCPConfig != nil {
		mcpCfg = params.MCPConfig
		if mcpCfg.ProjectSnapshot != "" {
			home, err := f.UserHome()
			if err != nil || !mcpCfg.ProjectCurrent(wsDir, home) {
				return nil, nil, fmt.Errorf("project MCP approval changed or expired, reload the workspace before starting")
			}
		}
	} else if external && f.MCPConfigLoader != nil {
		home, _ := f.UserHome()
		mcpCfg, mcpErr = f.MCPConfigLoader(wsDir, home)
	}
	if mcpErr == nil && mcpCfg != nil && len(mcpCfg.MCPServers) > 0 {
		for name, srv := range mcpCfg.MCPServers {
			if srv.WorkDir == "" && srv.Cwd != "" {
				srv.WorkDir = srv.Cwd
			}
			if srv.WorkDir == "" && wsDir != "" {
				srv.WorkDir = wsDir
			}
			if srv.WorkDir != "" && !filepath.IsAbs(srv.WorkDir) && wsDir != "" {
				srv.WorkDir = filepath.Clean(filepath.Join(wsDir, srv.WorkDir))
			}
			if srv.Cwd != "" && !filepath.IsAbs(srv.Cwd) && wsDir != "" {
				srv.Cwd = filepath.Clean(filepath.Join(wsDir, srv.Cwd))
			}
			mcpCfg.MCPServers[name] = srv
		}
		mcpMgr := f.NewClientManager(mcpCfg, params.Env)
		_ = mcpMgr.StartAll(ctx)
		cleanups = append(cleanups, func() {
			_ = mcpMgr.Close()
		})
		for _, t := range mcpMgr.Tools() {
			reg.Register(t)
		}
		reg.Register(core.NewResourceListerTool(mcpMgr))
		reg.Register(core.NewResourceReaderTool(mcpMgr))
	}

	var store persistence.Store
	if f.StoreForWorkspace != nil {
		s, closer, sErr := f.StoreForWorkspace(wsDir, params.DBPath)
		if sErr == nil && s != nil {
			store = s
			if closer != nil {
				cleanups = append(cleanups, func() {
					closer()
				})
			}
		}
	} else if f.Store != nil {
		s, closer, sErr := f.Store()
		if sErr == nil && s != nil {
			store = s
			if closer != nil {
				cleanups = append(cleanups, func() {
					closer()
				})
			}
		}
	}

	var customAgents []ext.CustomAgent
	agentHome := ""
	if f.UserHome != nil {
		agentHome, _ = f.UserHome()
	}
	if loaded, err := ext.LoadAgents(agentHome, wsDir); err == nil {
		customAgents = loaded
	}
	subTool := agent.NewInvokeSubagentTool(agent.SubagentToolConfig{
		Depth:            0,
		ParentSessionID:  sessionID,
		ParentRegistry:   reg,
		Provider:         prov,
		Model:            model,
		WorkspaceDir:     wsDir,
		ReasoningEffort:  effort,
		Store:            store,
		EventHandler:     emitHandler,
		IsLocal:          isLocal,
		MaxContextTokens: maxCtx,
		CustomAgents:     customAgents,
	})
	if params.Policy.Defaults().Approval != "never" {
		reg.Register(subTool)
	}

	workingTailSize := cfg.WorkingTailSize
	if params.WorkingTailSize > 0 {
		workingTailSize = params.WorkingTailSize
	}

	engineOpts := []agent.EngineOption{
		agent.WithExecutionPolicy(params.Policy),
		agent.WithMaxContextTokens(maxCtx),
		agent.WithWorkingTailSize(workingTailSize),
		agent.WithIsLocal(isLocal),
		agent.WithReasoningEffort(effort),
		agent.WithProviderMetadata(baseURL, apiType, outputLimit),
		agent.WithStore(store),
		agent.WithWorkspaceDir(wsDir),
		agent.WithSessionIDOverride(sessionID),
	}
	if rules, ruleErr := policy.LoadRules(wsDir); ruleErr == nil {
		engineOpts = append(engineOpts, agent.WithPermissionRules(&rules))
	}

	eng := agent.NewEngine(
		prov,
		model,
		maxSteps,
		reg,
		memMgr,
		emitHandler,
		engineOpts...,
	)

	cleanup := func() {
		for _, c := range cleanups {
			c()
		}
	}

	returnCleanups = false
	return eng, cleanup, nil
}

// BuildEngineForSession constructs a session engine for the in-process standalone
// conversation runtime. The daemon command uses the same builder for RPC workers.
func BuildEngineForSession(
	ctx context.Context,
	f *cmdutil.Factory,
	sessionID string,
	params protocol.SessionStartParams,
	emitHandler agent.EventHandler,
) (*agent.Engine, func(), error) {
	return buildEngineForSession(ctx, f, sessionID, params, emitHandler)
}
