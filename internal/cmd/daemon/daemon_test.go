package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	core "github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/testutil"
	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
)

func TestCmdDaemon_StatusStopped(t *testing.T) {
	tempDir := t.TempDir()
	sockPath := filepath.Join(tempDir, "non_existent.sock")

	f := cmdutil.NewFactory()
	ioStreams, _, outBuf, _ := cmdutil.TestIOStreams()
	f.IOStreams = ioStreams

	cmd := newCmdStatus(f)
	cmd.SetArgs([]string{"--socket", sockPath})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("expected status command to succeed, got error: %v", err)
	}

	if !strings.Contains(outBuf.String(), "Daemon Status: Stopped") {
		t.Errorf("expected output to indicate stopped daemon, got:\n%s", outBuf.String())
	}
}

func TestCmdDaemon_StatusAndStopActive(t *testing.T) {
	sockPath := testutil.SocketPath(t)

	sockMgr := daemon.NewSocketManager(sockPath)
	factory := func(_ string, _ protocol.SessionStartParams, emitHandler agent.EventHandler) (*agent.Engine, func(), error) {
		eng := agent.NewEngine(
			nil,
			"test-model",
			5,
			tools.NewRegistry(10000),
			nil,
			emitHandler,
			agent.WithSystemPromptOverride("mock prompt"),
		)
		return eng, nil, nil
	}

	sessionMgr := daemon.NewSessionManager(factory)
	server := daemon.NewServer(sockMgr, sessionMgr)

	if err := server.Start(); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer func() { _ = server.Stop() }()

	f := cmdutil.NewFactory()
	ioStreams, _, outBuf, _ := cmdutil.TestIOStreams()
	f.IOStreams = ioStreams

	// 1. Check status of running daemon
	statusCmd := newCmdStatus(f)
	statusCmd.SetArgs([]string{"--socket", sockPath})
	if err := statusCmd.Execute(); err != nil {
		t.Fatalf("status command failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "Daemon Status:   Active") {
		t.Errorf("expected Active daemon status, got:\n%s", outBuf.String())
	}

	// 2. Stop daemon via stop command
	outBuf.Reset()
	stopCmd := newCmdStop(f)
	stopCmd.SetArgs([]string{"--socket", sockPath})
	if err := stopCmd.Execute(); err != nil {
		t.Fatalf("stop command failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "stopped successfully") {
		t.Errorf("expected success message, got:\n%s", outBuf.String())
	}

	time.Sleep(100 * time.Millisecond)

	// 3. Status should now report stopped
	outBuf.Reset()
	statusCmd2 := newCmdStatus(f)
	statusCmd2.SetArgs([]string{"--socket", sockPath})
	_ = statusCmd2.Execute()
	if !strings.Contains(outBuf.String(), "Daemon Status: Stopped") {
		t.Errorf("expected daemon to report Stopped after stop command, got:\n%s", outBuf.String())
	}
}

func TestBuildEngineForSession_EffectiveLocality(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	// Initial daemon config: configured as local
	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "local-llama",
			BaseURL:          "http://127.0.0.1:11434/v1",
			IsLocal:          true,
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			MaxSteps:         10,
			MaxContextTokens: 16384,
		}, nil
	}

	var observedConfig *config.Config
	f.NewModelProvider = func(cfg *config.Config, _ *openai.Client) provider.ModelProvider {
		c := *cfg
		observedConfig = &c
		return provider.NewAutoProvider(nil, nil, cfg.IsLocal)
	}

	// Client session specifies remote base URL and APIType
	params := protocol.SessionStartParams{
		Task:         "analyze code",
		BaseURL:      "https://api.openai.com/v1",
		Model:        "gpt-4o",
		APIType:      "responses",
		WorkspaceDir: tempDir,
	}

	eng, cleanup, err := buildEngineForSession(context.Background(), f, "sess_test_locality", params, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup != nil {
		cleanup()
	}
	if eng == nil {
		t.Fatal("expected non-nil engine")
	}

	if observedConfig == nil {
		t.Fatal("expected NewModelProvider to be invoked with session config")
	}
	if observedConfig.IsLocal {
		t.Errorf("expected observedConfig.IsLocal to be false for remote endpoint, got true")
	}
	if observedConfig.Model != "gpt-4o" {
		t.Errorf("expected observedConfig.Model to be 'gpt-4o', got %q", observedConfig.Model)
	}
	if observedConfig.BaseURL != "https://api.openai.com/v1" {
		t.Errorf("expected observedConfig.BaseURL to be 'https://api.openai.com/v1', got %q", observedConfig.BaseURL)
	}
	if observedConfig.APIType != "responses" {
		t.Errorf("expected observedConfig.APIType to be 'responses', got %q", observedConfig.APIType)
	}
}

func TestBuildEngineForSession_EmptyKeyEndpointSwitch(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	// Initial daemon config: has secret API key and remote base URL
	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "gpt-4o",
			BaseURL:          "https://api.openai.com/v1",
			APIKey:           "sk-super-secret-key",
			IsLocal:          false,
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	var observedConfig *config.Config
	f.NewModelProvider = func(cfg *config.Config, _ *openai.Client) provider.ModelProvider {
		c := *cfg
		observedConfig = &c
		return provider.NewAutoProvider(nil, nil, cfg.IsLocal)
	}

	// Client session targets local endpoint with explicitly empty key
	emptyKey := ""
	params := protocol.SessionStartParams{
		Task:         "local task",
		BaseURL:      "http://127.0.0.1:11434/v1",
		APIKey:       &emptyKey,
		Model:        "qwen",
		WorkspaceDir: tempDir,
	}

	eng, cleanup, err := buildEngineForSession(context.Background(), f, "sess_test_empty_key", params, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup != nil {
		cleanup()
	}
	if eng == nil {
		t.Fatal("expected non-nil engine")
	}

	if observedConfig == nil {
		t.Fatal("expected NewModelProvider to be invoked with session config")
	}
	if observedConfig.APIKey != "" {
		t.Errorf("expected empty APIKey when caller explicitly overrides with empty key, got %q", observedConfig.APIKey)
	}
}

func TestBuildEngineForSession_EmptyReasoningEffortOverride(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	// Initial daemon config: configured with high reasoning effort
	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "o3-mini",
			BaseURL:          "https://api.openai.com/v1",
			ReasoningEffort:  "high",
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	var observedConfig *config.Config
	f.NewModelProvider = func(cfg *config.Config, _ *openai.Client) provider.ModelProvider {
		c := *cfg
		observedConfig = &c
		return provider.NewAutoProvider(nil, nil, cfg.IsLocal)
	}

	// Client session specifies explicitly empty reasoning effort
	emptyEffort := ""
	params := protocol.SessionStartParams{
		Task:            "quick task",
		ReasoningEffort: &emptyEffort,
		WorkspaceDir:    tempDir,
	}

	eng, cleanup, err := buildEngineForSession(context.Background(), f, "sess_test_empty_effort", params, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup != nil {
		cleanup()
	}
	if eng == nil {
		t.Fatal("expected non-nil engine")
	}

	if observedConfig == nil {
		t.Fatal("expected NewModelProvider to be invoked with session config")
	}
	if observedConfig.ReasoningEffort != "" {
		t.Errorf("expected empty ReasoningEffort when caller explicitly overrides with empty string, got %q", observedConfig.ReasoningEffort)
	}
}

func TestBuildEngineForSession_CallerResolvedMCPConfig(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "test-model",
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	loaderCalled := false
	f.MCPConfigLoader = func(_, _ string) (*core.Config, error) {
		loaderCalled = true
		return &core.Config{
			MCPServers: map[string]core.ServerConfig{
				"daemon-default": {Command: "echo"},
			},
		}, nil
	}

	var observedMCPConfig *core.Config
	f.NewClientManager = func(cfg *core.Config, baseEnv ...[]string) *core.ClientManager {
		observedMCPConfig = cfg
		return core.NewClientManager(cfg, baseEnv...)
	}

	callerMCPConfig := &core.Config{
		MCPServers: map[string]core.ServerConfig{
			"caller-server": {
				Command: "node",
				Headers: map[string]string{
					"Authorization": "Bearer caller-secret-token",
				},
			},
		},
	}

	params := protocol.SessionStartParams{
		Task:         "task with caller mcp",
		WorkspaceDir: tempDir,
		MCPConfig:    callerMCPConfig,
	}

	eng, cleanup, err := buildEngineForSession(context.Background(), f, "sess_mcp_test", params, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup != nil {
		cleanup()
	}
	if eng == nil {
		t.Fatal("expected non-nil engine")
	}

	if loaderCalled {
		t.Error("expected f.MCPConfigLoader NOT to be called when caller supplies MCPConfig")
	}
	if observedMCPConfig == nil {
		t.Fatal("expected NewClientManager to be invoked with caller's MCPConfig")
	}
	srv, ok := observedMCPConfig.MCPServers["caller-server"]
	if !ok {
		t.Fatal("expected caller-server in observed MCPConfig")
	}
	if srv.Headers["Authorization"] != "Bearer caller-secret-token" {
		t.Errorf("expected caller token in headers, got %q", srv.Headers["Authorization"])
	}
}

func TestBuildEngineForSession_MCPConfigFallback(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "test-model",
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	loaderCalled := false
	f.MCPConfigLoader = func(_, _ string) (*core.Config, error) {
		loaderCalled = true
		return &core.Config{
			MCPServers: map[string]core.ServerConfig{
				"fallback-server": {Command: "echo"},
			},
		}, nil
	}

	var observedMCPConfig *core.Config
	f.NewClientManager = func(cfg *core.Config, baseEnv ...[]string) *core.ClientManager {
		observedMCPConfig = cfg
		return core.NewClientManager(cfg, baseEnv...)
	}

	params := protocol.SessionStartParams{
		Task:         "task without mcp config",
		WorkspaceDir: tempDir,
		MCPConfig:    nil,
	}

	eng, cleanup, err := buildEngineForSession(context.Background(), f, "sess_mcp_fallback", params, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup != nil {
		cleanup()
	}
	if eng == nil {
		t.Fatal("expected non-nil engine")
	}

	if !loaderCalled {
		t.Error("expected f.MCPConfigLoader to be called when params.MCPConfig is nil")
	}
	if observedMCPConfig == nil || observedMCPConfig.MCPServers["fallback-server"].Command != "echo" {
		t.Errorf("expected fallback server in observed MCPConfig, got %+v", observedMCPConfig)
	}
}

func TestBuildEngineForSession_ExplicitDBPathForwarding(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "test-model",
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	var observedWsDir, observedDBPath string
	f.StoreForWorkspace = func(wsDir string, customDBPath ...string) (persistence.Store, func(), error) {
		observedWsDir = wsDir
		if len(customDBPath) > 0 {
			observedDBPath = customDBPath[0]
		}
		return nil, nil, nil
	}

	customDB := filepath.Join(tempDir, "caller_custom.db")
	params := protocol.SessionStartParams{
		Task:         "task with custom db",
		WorkspaceDir: tempDir,
		DBPath:       customDB,
	}

	eng, cleanup, err := buildEngineForSession(context.Background(), f, "sess_db_test", params, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup != nil {
		cleanup()
	}
	if eng == nil {
		t.Fatal("expected non-nil engine")
	}

	if observedWsDir != tempDir {
		t.Errorf("expected observed wsDir %q, got %q", tempDir, observedWsDir)
	}
	if observedDBPath != customDB {
		t.Errorf("expected observed DBPath %q, got %q", customDB, observedDBPath)
	}
}

func TestBuildEngineForSession_MaxOutputCharsForwarding(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "test-model",
			WorkspaceDir:     tempDir,
			MaxOutputChars:   50,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	longText := strings.Repeat("a", 100)

	// 1. Session with caller-provided higher limit
	paramsWithHighLimit := protocol.SessionStartParams{
		Task:           "test output limit",
		WorkspaceDir:   tempDir,
		MaxOutputChars: 500,
	}

	eng1, cleanup1, err := buildEngineForSession(context.Background(), f, "sess_limit_1", paramsWithHighLimit, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup1 != nil {
		defer cleanup1()
	}

	out1 := eng1.Registry().Dispatch(context.Background(), "bash", json.RawMessage(`{"command": "echo `+longText+`"}`))
	if !strings.Contains(out1, longText) {
		t.Errorf("expected caller higher limit 500 to retain all 100 chars, got:\n%s", out1)
	}

	// 2. Session with no limit (0) falls back to daemon's default 50 chars
	paramsDefault := protocol.SessionStartParams{
		Task:         "test output limit default",
		WorkspaceDir: tempDir,
	}

	eng2, cleanup2, err := buildEngineForSession(context.Background(), f, "sess_limit_2", paramsDefault, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup2 != nil {
		defer cleanup2()
	}

	out2 := eng2.Registry().Dispatch(context.Background(), "bash", json.RawMessage(`{"command": "echo `+longText+`"}`))
	if strings.Contains(out2, longText) {
		t.Errorf("expected daemon default limit 50 to truncate 100 chars, got:\n%s", out2)
	}
}

func TestBuildEngineForSession_WorkingTailSizeForwarding(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "test-model",
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			WorkingTailSize:  3,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	// 1. Session with caller-provided working tail size
	paramsCustom := protocol.SessionStartParams{
		Task:            "test tail size custom",
		WorkspaceDir:    tempDir,
		WorkingTailSize: 8,
	}

	eng1, cleanup1, err := buildEngineForSession(context.Background(), f, "sess_tail_1", paramsCustom, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup1 != nil {
		defer cleanup1()
	}

	if eng1.WorkingTailSize() != 8 {
		t.Errorf("expected working tail size 8, got %d", eng1.WorkingTailSize())
	}

	// 2. Session with default (0) working tail size falls back to daemon config (3)
	paramsDefault := protocol.SessionStartParams{
		Task:         "test tail size default",
		WorkspaceDir: tempDir,
	}

	eng2, cleanup2, err := buildEngineForSession(context.Background(), f, "sess_tail_2", paramsDefault, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup2 != nil {
		defer cleanup2()
	}

	if eng2.WorkingTailSize() != 3 {
		t.Errorf("expected default working tail size 3 from daemon config, got %d", eng2.WorkingTailSize())
	}
}

func TestBuildEngineForSession_CallerEnvironment(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "test-model",
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	params := protocol.SessionStartParams{
		Task:         "echo caller environment",
		WorkspaceDir: tempDir,
		Env:          append(os.Environ(), "BUDDY_CALLER_ENV_TEST=custom_token_12345"),
	}

	eng, cleanup, err := buildEngineForSession(context.Background(), f, "sess_env_test", params, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup != nil {
		defer cleanup()
	}

	if eng.Registry() == nil {
		t.Fatal("expected non-nil registry")
	}

	out := eng.Registry().Dispatch(context.Background(), "bash", json.RawMessage(`{"command": "echo filtered-${BUDDY_CALLER_ENV_TEST-unset}"}`))
	if !strings.Contains(out, "filtered-unset") {
		t.Errorf("expected bash execution to exclude the caller token, got:\n%s", out)
	}
}

func TestBuildEngineForSession_FiltersCallerEnvForMCPManager(t *testing.T) {
	tempDir := t.TempDir()
	f := cmdutil.NewFactory()

	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			Model:            "test-model",
			WorkspaceDir:     tempDir,
			MaxOutputChars:   10000,
			MaxSteps:         10,
			MaxContextTokens: 64000,
		}, nil
	}

	var observedBaseEnv []string
	f.NewClientManager = func(cfg *core.Config, baseEnv ...[]string) *core.ClientManager {
		if len(baseEnv) > 0 {
			observedBaseEnv = baseEnv[0]
		}
		return core.NewClientManager(cfg, baseEnv...)
	}

	callerMCPConfig := &core.Config{
		MCPServers: map[string]core.ServerConfig{
			"caller-server": {
				Command: "echo",
			},
		},
	}

	callerEnv := []string{
		"LANG=C",
		"BUDDY_API_KEY=secret_key_123",
		"BUDDY_CUSTOM_SETTING=enabled",
	}

	params := protocol.SessionStartParams{
		Task:         "task with caller env and mcp",
		WorkspaceDir: tempDir,
		MCPConfig:    callerMCPConfig,
		Env:          callerEnv,
	}

	eng, cleanup, err := buildEngineForSession(context.Background(), f, "sess_mcp_env_test", params, nil)
	if err != nil {
		t.Fatalf("buildEngineForSession failed: %v", err)
	}
	if cleanup != nil {
		defer cleanup()
	}
	if eng == nil {
		t.Fatal("expected non-nil engine")
	}

	if len(observedBaseEnv) != 1 || observedBaseEnv[0] != "LANG=C" {
		t.Fatal("expected only LANG in MCP base environment")
	}
}

func TestEngineRejectsRevokedMCPBeforeDiscovery(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	f := cmdutil.NewFactory()
	f.UserHome = func() (string, error) { return home, nil }
	f.ConfigLoader = func() (*config.Config, error) { return &config.Config{WorkspaceDir: dir, Model: "test"}, nil }
	f.NewClientManager = func(*core.Config, ...[]string) *core.ClientManager {
		t.Fatal("untrusted server reached discovery")
		return nil
	}
	if err := core.SaveProjectConfig(dir, &core.Config{MCPServers: map[string]core.ServerConfig{"server": {Command: "never-run"}}}); err != nil {
		t.Fatal(err)
	}
	if err := core.TrustProject(dir, home); err != nil {
		t.Fatal(err)
	}
	cfg, err := core.LoadConfig(dir, home)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(protocol.SessionStartParams{WorkspaceDir: dir, MCPConfig: cfg})
	if err != nil {
		t.Fatal(err)
	}
	var params protocol.SessionStartParams
	if err := json.Unmarshal(wire, &params); err != nil {
		t.Fatal(err)
	}
	if err := core.UntrustProject(dir, home); err != nil {
		t.Fatal(err)
	}
	_, _, err = buildEngineForSession(context.Background(), f, "stale", params, nil)
	if err == nil || !strings.Contains(err.Error(), "MCP approval") {
		t.Fatalf("expected stale snapshot rejection, got %v", err)
	}
	params.MCPConfig = nil
	_, cleanup, err := buildEngineForSession(context.Background(), f, "fallback", params, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup != nil {
		cleanup()
	}
}
