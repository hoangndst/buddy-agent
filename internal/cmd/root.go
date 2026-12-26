// Package cmd provides the root Cobra command and execution loop for buddy-agent.
package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/client"
	croncmd "github.com/hoangndst/buddy-agent/internal/cmd/cron"
	daemoncmd "github.com/hoangndst/buddy-agent/internal/cmd/daemon"
	"github.com/hoangndst/buddy-agent/internal/cmd/doc"
	gatewaycmd "github.com/hoangndst/buddy-agent/internal/cmd/gateway"
	hookscmd "github.com/hoangndst/buddy-agent/internal/cmd/hooks"
	"github.com/hoangndst/buddy-agent/internal/cmd/importer"
	mcpcmd "github.com/hoangndst/buddy-agent/internal/cmd/mcp"
	servecmd "github.com/hoangndst/buddy-agent/internal/cmd/serve"
	sessioncmd "github.com/hoangndst/buddy-agent/internal/cmd/session"
	worktreecmd "github.com/hoangndst/buddy-agent/internal/cmd/worktree"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/execenv"
	"github.com/hoangndst/buddy-agent/internal/ext"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/lsp"
	core "github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/worktree"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/spf13/cobra"
)

var (
	thoughtStyle = lipgloss.NewStyle()
	toolStyle    = lipgloss.NewStyle()
	resultStyle  = lipgloss.NewStyle()
	doneStyle    = lipgloss.NewStyle()
	errStyle     = lipgloss.NewStyle()
)

func init() {
	if isInteractive(os.Stdout) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" {
		thoughtStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("246")).Italic(true)
		toolStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
		resultStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
		doneStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
		errStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	}
}

// NewRootCmd constructs the primary buddy-agent root command tree.
func NewRootCmd(source *cmdutil.Factory) *cobra.Command {
	local := *source
	local.Policy = source.Policy.Defaults()
	f := &local
	var standalone bool
	var socketPath string
	var continueConversation bool
	var yolo bool
	var outputFormat string
	var inputFormat string
	var autoCommit bool
	var printPrompt string
	var resumeSessionID string
	var imagePaths []string
	var worktreeName string

	rootCmd := &cobra.Command{
		Use:   "buddy [task]",
		Short: "buddy-agent is an autonomous software engineering agent",
		Long: `buddy-agent executes autonomous software engineering tasks via ReAct loops,
three-partition context memory compaction, and Model Context Protocol (MCP) integrations.`,
		SilenceUsage: true,
		Args:         cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if err := validateOutputFormat(outputFormat); err != nil {
				return err
			}
			if inputFormat != "" && inputFormat != outputFormatStreamJSON {
				return fmt.Errorf("invalid --input-format %q: must be empty or %q", inputFormat, outputFormatStreamJSON)
			}
			if printPrompt != "" && len(args) > 0 {
				return fmt.Errorf("--print cannot be combined with positional task arguments")
			}
			if continueConversation && (len(args) > 0 || printPrompt != "") {
				return fmt.Errorf("--continue cannot be combined with a task argument")
			}
			if worktreeName != "" {
				if err := applyWorktree(c.Context(), f, worktreeName, outputFormat); err != nil {
					return err
				}
			}
			if inputFormat == outputFormatStreamJSON {
				if printPrompt != "" || len(args) > 0 {
					return fmt.Errorf("--input-format stream-json cannot be combined with a task prompt or -p/--print")
				}
				in := f.IOStreams.In
				if in == nil {
					in = os.Stdin
				}
				err := RunHeadlessStream(c.Context(), f, in, outputFormat)
				if err == nil && autoCommit {
					return autoCommitWorkspace(c.Context(), f, "stream-json session")
				}
				return err
			}
			if printPrompt != "" {
				if printPrompt == "-" {
					data, err := io.ReadAll(f.IOStreams.In)
					if err != nil {
						return fmt.Errorf("read prompt from stdin: %w", err)
					}
					printPrompt = string(data)
				}
				images, err := loadImageAttachments(f, imagePaths)
				if err != nil {
					return err
				}
				var err2 error
				if outputFormat == outputFormatJSON || outputFormat == outputFormatStreamJSON {
					err2 = runHeadlessTask(c.Context(), f, printPrompt, outputFormat, images, resumeSessionID)
				} else {
					err2 = runTaskWithImages(c.Context(), f, []string{printPrompt}, standalone, socketPath, images)
				}
				if err2 == nil && autoCommit {
					return autoCommitWorkspace(c.Context(), f, printPrompt)
				}
				return err2
			}
			if len(args) > 0 {
				images, err := loadImageAttachments(f, imagePaths)
				if err != nil {
					return err
				}
				var err2 error
				if outputFormat == outputFormatJSON || outputFormat == outputFormatStreamJSON {
					err2 = runHeadlessTask(c.Context(), f, strings.Join(args, " "), outputFormat, images, resumeSessionID)
				} else {
					err2 = runTaskWithImages(c.Context(), f, args, standalone, socketPath, images)
				}
				if err2 == nil && autoCommit {
					return autoCommitWorkspace(c.Context(), f, strings.Join(args, " "))
				}
				return err2
			}
			if resumeSessionID != "" {
				images, err := loadImageAttachments(f, imagePaths)
				if err != nil {
					return err
				}
				if outputFormat == outputFormatJSON || outputFormat == outputFormatStreamJSON {
					return runHeadlessTask(c.Context(), f, "", outputFormat, images, resumeSessionID)
				}
				return fmt.Errorf("--resume flag on root command requires --output-format json or stream-json (or use 'buddy resume %s')", resumeSessionID)
			}
			if outputFormat == outputFormatJSON || outputFormat == outputFormatStreamJSON {
				return fmt.Errorf("--output-format %s requires a task prompt or -p/--print", outputFormat)
			}
			if isInteractive(f.IOStreams.In) && isInteractive(f.IOStreams.Out) {
				return runConversationTUI(c.Context(), f, socketPath, continueConversation, standalone)
			}
			if standalone {
				return runConversationStandalone(c.Context(), f, continueConversation)
			}
			return runConversationLines(c.Context(), f, socketPath, continueConversation)
		},
	}

	rootCmd.PersistentFlags().BoolVar(&standalone, "standalone", false, "Run tasks and conversations in-process without the background daemon")
	rootCmd.PersistentFlags().StringVar(&socketPath, "socket", "", "Path to the Unix domain socket")
	rootCmd.Flags().BoolVar(&continueConversation, "continue", false, "Continue the latest conversation in the current workspace")
	rootCmd.PersistentFlags().BoolVar(&yolo, "yolo", false, "Run with full host access and no tool approval prompts")
	rootCmd.PersistentFlags().StringVar(&outputFormat, "output-format", outputFormatText, "Output format for headless task execution (text, json, stream-json)")
	rootCmd.Flags().StringVar(&inputFormat, "input-format", "", "Input format for multi-turn headless mode (stream-json)")
	rootCmd.Flags().BoolVar(&autoCommit, "auto-commit", false, "Automatically create a git commit after a successful one-shot task with workspace changes")
	rootCmd.Flags().StringVarP(&printPrompt, "print", "p", "", "Run a single prompt non-interactively and print the result (use - to read from stdin)")
	rootCmd.Flags().StringVar(&resumeSessionID, "resume", "", "Resume a previous headless session by ID")
	rootCmd.Flags().StringSliceVarP(&imagePaths, "image", "i", nil, "Attach image file(s) relative to workspace (png, jpg, webp, gif)")
	rootCmd.Flags().StringVarP(&worktreeName, "worktree", "w", "", "Run in an isolated git worktree under .buddy/worktrees/<name>")
	rootCmd.Flags().Lookup("worktree").NoOptDefVal = "auto"

	rootCmd.PersistentFlags().StringVar(&f.Policy.Sandbox, "sandbox", f.Policy.Sandbox, "Tool filesystem policy (read-only, workspace-write, full-access)")
	rootCmd.PersistentFlags().StringVar(&f.Policy.Approval, "approval", f.Policy.Approval, "Tool approval (always, on-request, never)")
	rootCmd.PersistentFlags().StringVar(&f.Policy.Network, "network", f.Policy.Network, "Tool network access (disabled, enabled)")
	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		if yolo {
			for _, flag := range []string{"sandbox", "approval", "network"} {
				if cmd.Flags().Changed(flag) {
					return fmt.Errorf("--yolo cannot be combined with --%s", flag)
				}
			}
			if cmd != rootCmd {
				return fmt.Errorf("--yolo is available only for buddy tasks and chat")
			}
			f.Policy = policy.Policy{Sandbox: "full-access", Approval: "yolo", Network: "enabled"}
		}
		for _, flag := range []string{"sandbox", "approval", "network"} {
			if cmd.Flags().Changed(flag) {
				if cmd != rootCmd && cmd.Name() != "resume" {
					return fmt.Errorf("--%s applies only to new tasks and conversation or session starts", flag)
				}
				if cmd.Flags().Lookup(flag).Value.String() == "" {
					return fmt.Errorf("--%s cannot be empty", flag)
				}
			}
		}
		if cmd.Flags().Changed("approval") && f.Policy.Approval == "yolo" {
			return fmt.Errorf("--approval yolo is reserved for --yolo")
		}
		return f.Policy.Validate()
	}

	rootCmd.AddCommand(mcpcmd.NewCmdMCP(f))
	rootCmd.AddCommand(doc.NewCmdDoc(f))
	rootCmd.AddCommand(sessioncmd.NewCmdSession(f))
	rootCmd.AddCommand(NewCmdResume(f))
	rootCmd.AddCommand(daemoncmd.NewCmdDaemon(f))
	rootCmd.AddCommand(NewCmdAttach(f))
	rootCmd.AddCommand(NewStatsCmd(f))
	rootCmd.AddCommand(NewDoctorCmd(f))
	rootCmd.AddCommand(hookscmd.NewHooksCmd(f))
	rootCmd.AddCommand(worktreecmd.NewWorktreeCmd(f))
	rootCmd.AddCommand(croncmd.NewCronCmd(f))
	rootCmd.AddCommand(importer.NewImportCmd(f))
	rootCmd.AddCommand(servecmd.NewServeCmd(f))
	rootCmd.AddCommand(gatewaycmd.NewGatewayCmd(f))

	return rootCmd
}

func autoCommitWorkspace(ctx context.Context, f *cmdutil.Factory, task string) error {
	workspace := "."
	if f.WorkDir != nil {
		if wd, err := f.WorkDir(); err == nil && wd != "" {
			workspace = wd
		}
	}
	if _, err := exec.CommandContext(ctx, "git", "-C", workspace, "rev-parse", "--is-inside-work-tree").Output(); err != nil {
		return nil
	}
	statusOut, err := exec.CommandContext(ctx, "git", "-C", workspace, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil || strings.TrimSpace(string(statusOut)) == "" {
		return nil
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", workspace, "add", "-u").CombinedOutput(); err != nil {
		return fmt.Errorf("auto-commit git add failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	msg := strings.TrimSpace(task)
	if idx := strings.IndexAny(msg, "\r\n"); idx != -1 {
		msg = strings.TrimSpace(msg[:idx])
	}
	if len(msg) > 72 {
		msg = strings.TrimSpace(msg[:72])
	}
	if msg == "" {
		msg = "apply buddy task changes"
	}
	commitMsg := "chore(buddy): " + msg
	if out, err := exec.CommandContext(ctx, "git", "-C", workspace, "commit", "-m", commitMsg).CombinedOutput(); err != nil {
		return fmt.Errorf("auto-commit git commit failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if f.IOStreams.ErrOut != nil {
		_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "Auto-committed changes: %s\n", commitMsg)
	}
	return nil
}

func applyWorktree(ctx context.Context, f *cmdutil.Factory, worktreeName, outputFormat string) error {
	workspace := "."
	if f.WorkDir != nil {
		if wd, err := f.WorkDir(); err == nil && wd != "" {
			workspace = wd
		}
	}
	name := worktreeName
	if name == "auto" {
		name = ""
	}
	wt, err := worktree.Create(ctx, workspace, name)
	if err != nil {
		return err
	}
	f.WorkDir = func() (string, error) {
		return wt.Path, nil
	}
	origConfigLoader := f.ConfigLoader
	if origConfigLoader != nil {
		f.ConfigLoader = func() (*config.Config, error) {
			cfg, err := origConfigLoader()
			if err != nil || cfg == nil {
				return cfg, err
			}
			cloned := *cfg
			cloned.WorkspaceDir = wt.Path
			return &cloned, nil
		}
	}
	noticeOut := f.IOStreams.Out
	if outputFormat == outputFormatJSON || outputFormat == outputFormatStreamJSON {
		noticeOut = f.IOStreams.ErrOut
	}
	_, _ = fmt.Fprintf(noticeOut, "Using isolated worktree: %s (branch %s)\n", wt.Path, wt.Branch)
	return nil
}

// formatToolPreview produces clean, human-readable tool invocation previews.
func formatToolPreview(name, rawArgs string) string {
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(rawArgs), &args); err == nil {
		switch name {
		case "bash":
			if cmd, ok := args["command"].(string); ok && cmd != "" {
				return fmt.Sprintf("⚙ bash: %s", cmd)
			}
		case "read_file":
			if p, ok := args["path"].(string); ok && p != "" {
				return fmt.Sprintf("⚙ read_file: %s", p)
			}
		case "write_file":
			if p, ok := args["path"].(string); ok && p != "" {
				return fmt.Sprintf("⚙ write_file: %s", p)
			}
		case "edit_file":
			if p, ok := args["path"].(string); ok && p != "" {
				return fmt.Sprintf("⚙ edit_file: %s", p)
			}
		case "save_memory":
			if topic, ok := args["topic"].(string); ok && topic != "" {
				return fmt.Sprintf("⚙ save_memory: %s", topic)
			}
		case "create_skill":
			if n, ok := args["name"].(string); ok && n != "" {
				return fmt.Sprintf("⚙ create_skill: %s", n)
			}
		default:
			for _, key := range []string{"path", "query", "command", "url", "name", "id", "prompt"} {
				if val, ok := args[key].(string); ok && val != "" {
					return fmt.Sprintf("⚙ %s: %s", name, val)
				}
			}
		}
	}
	return fmt.Sprintf("⚙ %s(%s)", name, rawArgs)
}

func absolutizePATHEntries(env []string, baseDir string) ([]string, error) {
	baseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, err
	}

	resolved := slices.Clone(env)
	for i, envVar := range resolved {
		key, value, ok := strings.Cut(envVar, "=")
		if !ok || key != "PATH" && (runtime.GOOS != "windows" || !strings.EqualFold(key, "PATH")) {
			continue
		}
		entries := filepath.SplitList(value)
		for j, entry := range entries {
			if entry == "" {
				entry = "."
			}
			if !filepath.IsAbs(entry) {
				entry = filepath.Join(baseDir, entry)
			}
			entries[j] = filepath.Clean(entry)
		}
		resolved[i] = key + "=" + strings.Join(entries, string(filepath.ListSeparator))
	}
	return resolved, nil
}

func setupEngine(ctx context.Context, f *cmdutil.Factory) (*agent.Engine, func(), error) {
	return setupEngineWithEventHandler(ctx, f, nil)
}

func setupEngineWithEventHandler(ctx context.Context, f *cmdutil.Factory, customHandler agent.EventHandler) (*agent.Engine, func(), error) {
	return setupEngineWithEventHandlerAndSessionID(ctx, f, customHandler, "")
}

func setupEngineWithEventHandlerAndSessionID(ctx context.Context, f *cmdutil.Factory, customHandler agent.EventHandler, sessionIDOverride string) (*agent.Engine, func(), error) {
	if err := f.Policy.Validate(); err != nil {
		return nil, nil, err
	}
	cfg, err := f.ConfigLoader()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load configuration: %w", err)
	}

	// Initialize LLM Client with official openai-go SDK
	opts := []option.RequestOption{
		option.WithAPIKey(cfg.APIKey),
		option.WithRequestTimeout(120 * time.Second),
	}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	client := openai.NewClient(opts...)

	var prov provider.ModelProvider
	if f.NewModelProvider != nil {
		prov = f.NewModelProvider(cfg, &client)
	} else {
		prov = provider.NewAutoProvider(
			provider.NewChatCompletionsProvider(&client),
			provider.NewResponsesProvider(&client),
			cfg.IsLocal,
		)
	}

	// Initialize Memory & Native Tools
	memMgr := memory.NewManager(cfg.WorkspaceDir)

	var callerEnv []string
	if f.Environ != nil {
		callerEnv = execenv.Filter(f.Environ())
	}
	reg, nativeCleanup, err := cmdutil.NativeToolsWithCleanup(f.Policy, cfg.WorkspaceDir, cfg.MaxOutputChars, callerEnv, memMgr)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize native tools: %w", err)
	}

	// Initialize MCP Client Engine and discover tools
	cleanupFunc := func() {
		if nativeCleanup != nil {
			nativeCleanup()
		}
	}
	wd := cfg.WorkspaceDir
	if wd == "" {
		wd, _ = f.WorkDir()
	}
	home, _ := f.UserHome()
	var mcpCfg *core.Config
	var mcpErr error
	if f.Policy.ExternalTools() && f.MCPConfigLoader != nil {
		mcpCfg, mcpErr = f.MCPConfigLoader(wd, home)
	}
	if mcpErr == nil && mcpCfg != nil && len(mcpCfg.MCPServers) > 0 {
		mcpMgr := f.NewClientManager(mcpCfg, callerEnv)
		_ = mcpMgr.StartAll(ctx)
		prevCleanup := cleanupFunc
		cleanupFunc = func() {
			_ = mcpMgr.Close()
			if prevCleanup != nil {
				prevCleanup()
			}
		}

		for _, t := range mcpMgr.Tools() {
			reg.Register(t)
		}
		reg.Register(core.NewResourceListerTool(mcpMgr))
		reg.Register(core.NewResourceReaderTool(mcpMgr))
	}

	// Terminal event listener rendering via IOStreams
	eventHandler := customHandler
	if eventHandler == nil {
		eventHandler = func(ev agent.Event) {
			switch ev.Type {
			case agent.EventStepStart:
				// Unobtrusive: raw step banners eliminated for clean interactive REPL UX
			case agent.EventReasoning:
				styledReasoning := thoughtStyle.Render(fmt.Sprintf("💭 Thinking:\n   %s", strings.ReplaceAll(strings.TrimSpace(ev.Content), "\n", "\n   ")))
				_, _ = fmt.Fprintln(f.IOStreams.Out, styledReasoning)
			case agent.EventTextComplete:
				_, _ = fmt.Fprintln(f.IOStreams.Out, ev.Content)
			case agent.EventToolCall:
				preview := formatToolPreview(ev.ToolName, ev.ToolArgs)
				if ev.Step > 1 {
					preview = fmt.Sprintf("⚙ [Step %d] %s", ev.Step, strings.TrimPrefix(preview, "⚙ "))
				}
				_, _ = fmt.Fprintln(f.IOStreams.Out, toolStyle.Render(preview))
			case agent.EventToolResult:
				trimmed := strings.TrimSpace(ev.ToolResult)
				if len(trimmed) > 300 {
					trimmed = trimmed[:300] + "..."
				}
				if ev.ToolExitCode > 0 {
					_, _ = fmt.Fprintln(f.IOStreams.Out, resultStyle.Render(fmt.Sprintf("→ (exit %d) %s", ev.ToolExitCode, trimmed)))
				} else {
					_, _ = fmt.Fprintln(f.IOStreams.Out, resultStyle.Render(fmt.Sprintf("→ %s", trimmed)))
				}
			case agent.EventFinished:
				_, _ = fmt.Fprintln(f.IOStreams.Out, doneStyle.Render("\n✓ Done"))
			case agent.EventCompactionStart:
				_, _ = fmt.Fprintln(f.IOStreams.Out, thoughtStyle.Render("⚡ Compacting context history..."))
			case agent.EventCompactionDone:
				_, _ = fmt.Fprintln(f.IOStreams.Out, thoughtStyle.Render("✓ Context compaction complete"))
			case agent.EventContextRetrying:
				_, _ = fmt.Fprintln(f.IOStreams.Out, thoughtStyle.Render(fmt.Sprintf("⚡ Context limit reached; self-healing with compaction (step %d)...", ev.Step)))
			case agent.EventContextExhausted:
				_, _ = fmt.Fprintln(f.IOStreams.ErrOut, errStyle.Render(fmt.Sprintf("\n✖ Context Exhausted: %v", ev.Error)))
			case agent.EventError:
				_, _ = fmt.Fprintln(f.IOStreams.ErrOut, errStyle.Render(fmt.Sprintf("\n✖ Error: %v", ev.Error)))
			}
		}
	}

	// Initialize Persistence Store
	var store persistence.Store
	var storeCleanup func()
	if f.Store != nil {
		s, sCleanup, sErr := f.Store()
		if sErr == nil && s != nil {
			store = s
			storeCleanup = sCleanup
		}
	}

	combinedCleanup := func() {
		cleanupFunc()
		if storeCleanup != nil {
			storeCleanup()
		}
	}

	// Register recall_sessions tool when persistence store is available
	cmdutil.RegisterRecallTool(reg, store, nil)

	// Wire LSP manager & post-edit diagnostics formatter
	var postEditDiagnostics func(context.Context, []string) string
	if wd != "" {
		lspMgr := lsp.NewManager(lsp.ManagerConfig{})
		lsp.RegisterTools(reg, lspMgr, wd)
		postEditDiagnostics = lsp.PostEditDiagnosticsFormatter(lspMgr, wd)
		prevCleanup := combinedCleanup
		combinedCleanup = func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = lspMgr.Shutdown(shutdownCtx)
			cancel()
			prevCleanup()
		}
	}

	// Load deterministic lifecycle hooks
	var hookRunner *hooks.Runner
	if wd != "" {
		if runner, hookErr := hooks.LoadRunner(wd, home); hookErr == nil {
			hookRunner = runner
		}
	}

	// Register InvokeSubagentTool on the root engine (depth = 0)
	var customAgents []ext.CustomAgent
	if loaded, err := ext.LoadAgents(home, cfg.WorkspaceDir); err == nil {
		customAgents = loaded
	}
	subTool := agent.NewInvokeSubagentTool(agent.SubagentToolConfig{
		Depth:            0,
		ParentRegistry:   reg,
		Provider:         prov,
		Model:            cfg.Model,
		WorkspaceDir:     cfg.WorkspaceDir,
		ReasoningEffort:  cfg.ReasoningEffort,
		Store:            store,
		EventHandler:     eventHandler,
		IsLocal:          cfg.IsLocal,
		MaxContextTokens: cfg.MaxContextTokens,
		CustomAgents:     customAgents,
	})
	if f.Policy.Defaults().Approval != "never" {
		reg.Register(subTool)
	}

	engineOpts := []agent.EngineOption{
		agent.WithMaxContextTokens(cfg.MaxContextTokens),
		agent.WithWorkingTailSize(cfg.WorkingTailSize),
		agent.WithIsLocal(cfg.IsLocal),
		agent.WithReasoningEffort(cfg.ReasoningEffort),
		agent.WithStore(store),
		agent.WithExecutionPolicy(f.Policy),
		agent.WithToolInterceptor(localToolApproval(f.IOStreams)),
		agent.WithWorkspaceDir(cfg.WorkspaceDir),
	}
	if sessionIDOverride != "" {
		engineOpts = append(engineOpts, agent.WithSessionIDOverride(sessionIDOverride))
	}
	if postEditDiagnostics != nil {
		engineOpts = append(engineOpts, agent.WithPostEditDiagnostics(postEditDiagnostics))
	}
	if hookRunner != nil {
		engineOpts = append(engineOpts, agent.WithHookRunner(hookRunner))
	}
	if rules, ruleErr := policy.LoadRules(wd); ruleErr == nil {
		engineOpts = append(engineOpts, agent.WithPermissionRules(&rules))
	}

	engine := agent.NewEngine(
		prov,
		cfg.Model,
		cfg.MaxSteps,
		reg,
		memMgr,
		eventHandler,
		engineOpts...,
	)

	return engine, combinedCleanup, nil
}

func loadImageAttachments(f *cmdutil.Factory, paths []string) ([]provider.ImagePart, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	workspace := "."
	if f.ConfigLoader != nil {
		if cfg, err := f.ConfigLoader(); err == nil && cfg != nil && cfg.WorkspaceDir != "" {
			workspace = cfg.WorkspaceDir
		}
	}
	if workspace == "." && f.WorkDir != nil {
		if wd, err := f.WorkDir(); err == nil && wd != "" {
			workspace = wd
		}
	}
	parts := make([]provider.ImagePart, 0, len(paths))
	for _, p := range paths {
		img, err := provider.LoadImageAttachment(workspace, p)
		if err != nil {
			return nil, fmt.Errorf("attach image %q: %w", p, err)
		}
		parts = append(parts, img)
	}
	return parts, nil
}

func runTask(ctx context.Context, f *cmdutil.Factory, args []string, standalone bool, socketPath string) error {
	return runTaskWithImages(ctx, f, args, standalone, socketPath, nil)
}

func runTaskWithImages(ctx context.Context, f *cmdutil.Factory, args []string, standalone bool, socketPath string, images []provider.ImagePart) error {
	return runTaskWithConnectorAndImages(ctx, f, args, standalone, socketPath, client.ConnectOrSpawn, images)
}

func runTaskWithConnector(ctx context.Context, f *cmdutil.Factory, args []string, standalone bool, socketPath string, connect func(string) (*client.Client, error)) error {
	return runTaskWithConnectorAndImages(ctx, f, args, standalone, socketPath, connect, nil)
}

func runTaskWithConnectorAndImages(ctx context.Context, f *cmdutil.Factory, args []string, standalone bool, socketPath string, connect func(string) (*client.Client, error), images []provider.ImagePart) error {
	task := strings.Join(args, " ")
	if !standalone {
		// Attempt to execute via background daemon
		cl, err := connect(socketPath)
		if err == nil {
			defer func() { _ = cl.Close() }()
			cfg, _ := f.ConfigLoader()
			workspaceDir := ""
			model := ""
			maxSteps := 0
			maxContextTokens := 0
			var reasoningEffort *string
			baseURL := ""
			var apiKey *string
			apiType := ""
			dbPath := ""
			maxOutputChars := 0
			workingTailSize := 0
			if cfg != nil {
				workspaceDir = cfg.WorkspaceDir
				model = cfg.Model
				maxSteps = cfg.MaxSteps
				maxContextTokens = cfg.MaxContextTokens
				r := cfg.ReasoningEffort
				reasoningEffort = &r
				baseURL = cfg.BaseURL
				k := cfg.APIKey
				apiKey = &k
				apiType = cfg.APIType
				dbPath = cfg.DBPath
				maxOutputChars = cfg.MaxOutputChars
				workingTailSize = cfg.WorkingTailSize
			}
			if dbPath != "" && dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") && !filepath.IsAbs(dbPath) {
				if wd, err := f.WorkDir(); err == nil && wd != "" {
					dbPath = filepath.Clean(filepath.Join(wd, dbPath))
				}
			}
			effectiveDir := workspaceDir
			if effectiveDir == "" {
				effectiveDir, _ = f.WorkDir()
			}
			var mcpCfg *core.Config
			if f.Policy.ExternalTools() && f.MCPConfigLoader != nil {
				home, _ := f.UserHome()
				mcpCfg, _ = f.MCPConfigLoader(effectiveDir, home)
			}
			var callerEnv []string
			if f.Environ != nil {
				callerEnv = execenv.Filter(f.Environ())
			}
			callerDir := ""
			if f.WorkDir != nil {
				callerDir, _ = f.WorkDir()
			}
			if callerDir == "" {
				var err error
				callerDir, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("failed to resolve caller working directory: %w", err)
				}
			}
			callerEnv, err = absolutizePATHEntries(callerEnv, callerDir)
			if err != nil {
				return fmt.Errorf("failed to resolve caller PATH entries: %w", err)
			}
			var protoImages []protocol.ImageAttachment
			if len(images) > 0 {
				protoImages = make([]protocol.ImageAttachment, 0, len(images))
				for _, img := range images {
					protoImages = append(protoImages, protocol.ImageAttachment{
						MIMEType:   img.MIMEType,
						Base64Data: img.Base64Data,
						Filename:   img.Filename,
					})
				}
			}
			sessionID, startErr := cl.StartSession(protocol.SessionStartParams{
				Policy:           f.Policy,
				Task:             task,
				WorkspaceDir:     workspaceDir,
				Model:            model,
				MaxSteps:         maxSteps,
				MaxStepsSet:      cfg != nil,
				MaxContextTokens: maxContextTokens,
				MaxOutputChars:   maxOutputChars,
				WorkingTailSize:  workingTailSize,
				ReasoningEffort:  reasoningEffort,
				BaseURL:          baseURL,
				APIKey:           apiKey,
				APIType:          apiType,
				MCPConfig:        mcpCfg,
				DBPath:           dbPath,
				Env:              callerEnv,
				Images:           protoImages,
			})
			if startErr != nil {
				// Avoid ambiguous double-execution: if daemon connection succeeded but start failed, abort immediately
				return fmt.Errorf("failed to start daemon session: %w", startErr)
			}
			_, _ = fmt.Fprintf(f.IOStreams.Out, "Dispatched task to daemon (Session ID: %s)\n", sessionID)
			return streamClientEvents(ctx, f, cl, sessionID)
		}
		// Graceful fallback to standalone ONLY if daemon connection/spawn failed before request submission
		_, _ = fmt.Fprintln(f.IOStreams.Out, "Notice: Daemon unavailable; running task in-process.")
	}

	engine, cleanup, err := setupEngine(ctx, f)
	if err != nil {
		return err
	}
	defer cleanup()

	if len(images) > 0 {
		engine.AttachImages(images)
	}

	_, _ = fmt.Fprintf(f.IOStreams.Out, "Executing task: %s\n", task)
	_, err = engine.Run(ctx, task)
	return err
}

func streamClientEvents(ctx context.Context, f *cmdutil.Factory, cl *client.Client, sessionID string) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	permCh := cl.Permissions()
	eventsCh := cl.Events()

	for {
		select {
		case <-ctx.Done():
			_, _ = fmt.Fprintf(f.IOStreams.Out, "\nDetaching from session %s. Task continues in background.\nRun 'buddy attach %s' to reconnect.\n", sessionID, sessionID)
			_ = cl.DetachSession(sessionID)
			return nil

		case req, ok := <-permCh:
			if !ok {
				permCh = nil
				continue
			}
			decision := terminalDecision(ctx, f.IOStreams, req.Tool, req.Arguments)
			if ctx.Err() != nil {
				continue
			}
			if err := cl.RespondPermission(req.RequestID, string(decision)); err != nil {
				return fmt.Errorf("respond to tool approval: %w", err)
			}

		case evt, ok := <-eventsCh:
			if !ok {
				return fmt.Errorf("connection to daemon closed unexpectedly before session completed")
			}
			renderEvent(f, evt)
			if evt.Type == string(agent.EventFinished) {
				return nil
			}
			if evt.Type == string(agent.EventError) {
				isTerminal, _ := evt.Data["terminal"].(bool)
				if isTerminal {
					errMsg := evt.Content
					if errMsg == "" && evt.Data != nil {
						if e, ok := evt.Data["error"].(string); ok {
							errMsg = e
						}
					}
					return fmt.Errorf("task failed: %s", errMsg)
				}
			}
		}
	}
}
