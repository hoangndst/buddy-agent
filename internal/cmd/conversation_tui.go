package cmd

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/client"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/execenv"
	"github.com/hoangndst/buddy-agent/internal/ext"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tui"
	"golang.org/x/term"
)

type conversationTUI struct {
	restrictedShell         bool
	ctx                     context.Context
	client                  conversationAPI
	workspace               string
	gitBranch               string
	startParams             protocol.ConversationStartParams
	conversation            string
	startPending            bool
	pendingStart            []pendingStartSubmission
	pendingStartInFlight    bool
	databasePath            string
	standalone              bool
	state                   string
	workerEpoch             string
	lastSequence            uint64
	ui                      *tui.Model
	pendingApprovals        []pendingApprovalRequest
	pendingAskUser          *protocol.AskUserRequestNotification
	pastedImages            []protocol.ImageAttachment
	mcpPrompts              map[string]mcp.PromptInfo
	statuslineConfig        tui.StatuslineConfig
	symbolRefreshGen        uint64
	approvalGeneration      uint64
	pickerGeneration        uint64
	resumeGeneration        uint64
	queued                  []string
	lastTranscriptSelection string
	copyNoticeUntil         time.Time
	queuedPrompts           map[string]string
	queuedPromptOrder       []string
	queuedPromptStatuses    map[string]string
	editingSubmissionID     string
	queuedEditDraft         string
	steers                  []string
	errorText               string
	noticeText              string
	outputIncomplete        bool
	workspaces              []protocol.ConversationWorkspace
	conversations           []protocol.ConversationSummary
	selectedWorkspace       string
	loadWorkspaceMCPConfig  func(string) (*mcp.Config, error)
	outputPageStarts        []int64
	outputPageIndex         int
	inspectionGeneration    uint64
	outputLoading           bool
	shimmerPhase            int
	shimmerPending          bool
	shimmerStart            time.Time
	interruptOnStart        bool
	planMode                bool
	userHome                string
	configLoader            func() (*config.Config, error)
	checkpoints             []protocol.ConversationCheckpoint
	rewindMode              string
	selectedCheckpointID    string
	acceptEdits             bool
	conversationTitle       string
	loopCancel              context.CancelFunc
	loopPrompt              string
	loopInterval            time.Duration
	turnStartedAt           time.Time
	lastEscAt               time.Time
	customCommands          map[string]ext.CustomCommand
	reasoningEffort         string
	estimatedCostUSD        float64
	tokensPerSec            float64
	streamStartAt           time.Time
	streamChars             int
	lastClickAt             time.Time
	lastClickRow            int
	lastClickCol            int
	clickCount              int
	pendingMultiClickCopy   bool
}

type shellCommandResultMsg struct {
	blockID  string
	command  string
	output   string
	exitCode int
	elapsed  time.Duration
	err      error
}

type linkOpenedMsg struct {
	url string
	err error
}

type editorFinishedMsg struct {
	path string
	err  error
}

type loopTickMsg struct {
	prompt   string
	interval time.Duration
}

type pendingApprovalRequest struct {
	request    protocol.PermissionRequestNotification
	generation uint64
}

// BlockKind is kept as an alias for the command adapter's transcript tests.
type BlockKind = tui.BlockKind

const (
	// BlockUserMessage identifies a submitted prompt.
	BlockUserMessage = tui.BlockUserMessage
	// BlockAssistantMessage identifies an assistant response.
	BlockAssistantMessage = tui.BlockAssistantMessage
	// BlockToolActivity identifies a tool execution.
	BlockToolActivity = tui.BlockToolActivity
	// BlockSubagentActivity identifies delegated tool activity.
	BlockSubagentActivity = tui.BlockSubagentActivity
	// BlockActivityGroup summarizes tool calls from one model step.
	BlockActivityGroup = tui.BlockActivityGroup
	// BlockSystemStatus identifies a system notice.
	BlockSystemStatus = tui.BlockSystemStatus
)

// TranscriptBlock is the canonical rendered conversation entry.
type TranscriptBlock = tui.TranscriptBlock

type conversationAPI interface {
	Capabilities() (*protocol.DaemonCapabilitiesResult, error)
	StartConversation(protocol.ConversationStartParams) (*protocol.ConversationStartResult, error)
	ResumeConversation(protocol.ConversationResumeParams) (*protocol.ConversationResumeResult, error)
	SyncConversation(protocol.ConversationSyncParams) (*protocol.ConversationSyncResult, error)
	ListConversationWorkspaces(int) (*protocol.ConversationListWorkspacesResult, error)
	ListConversations(protocol.ConversationListParams) (*protocol.ConversationListResult, error)
	SubmitConversation(protocol.ConversationSubmitParams) (*protocol.ConversationSubmitResult, error)
	InterruptTurn(protocol.TurnInterruptParams) (*protocol.TurnInterruptResult, error)
	ReadOutput(protocol.OutputReadParams) (*protocol.OutputReadResult, error)
	InspectDiff(protocol.DiffInspectParams) (*protocol.DiffInspectResult, error)
	RespondConversationPermissionParams(protocol.PermissionRespondParams) error
	ConversationEvents() <-chan protocol.SessionEventNotification
	PermissionRequests() <-chan protocol.PermissionRequestNotification
	ConversationEventGaps() <-chan struct{}
	ConversationEvictions() <-chan string
	ClearConversationEventGap()
	Close() error
}

type queuedConversationUpdater interface {
	UpdateQueuedConversation(protocol.ConversationUpdateQueuedParams) (*protocol.ConversationUpdateQueuedResult, error)
}

type conversationCompactor interface {
	CompactConversation(protocol.ConversationCompactParams) (*protocol.ConversationCompactResult, error)
}

type conversationContextReader interface {
	ConversationContext(protocol.ConversationContextParams) (*protocol.ConversationContextResult, error)
}

type conversationConfigSetter interface {
	SetConversationConfig(protocol.ConversationSetConfigParams) (*protocol.ConversationSetConfigResult, error)
}

type conversationNoteInjector interface {
	InjectConversationNote(protocol.ConversationInjectNoteParams) (*protocol.ConversationInjectNoteResult, error)
}

type conversationCheckpointer interface {
	ListConversationCheckpoints(protocol.ConversationCheckpointsParams) (*protocol.ConversationCheckpointsResult, error)
	RewindConversation(protocol.ConversationRewindParams) (*protocol.ConversationRewindResult, error)
}

type conversationForker interface {
	ForkConversation(protocol.ConversationForkParams) (*protocol.ConversationForkResult, error)
}

type askUserClient interface {
	AskUserRequests() <-chan protocol.AskUserRequestNotification
	RespondAskUser(protocol.AskUserRespondParams) error
}

type conversationRenamer interface {
	RenameConversation(protocol.ConversationRenameParams) (*protocol.ConversationRenameResult, error)
}

type conversationSideQuestioner interface {
	SideQuestion(protocol.ConversationSideQuestionParams) (*protocol.ConversationSideQuestionResult, error)
}

type conversationLifecycleClient interface {
	ArchiveConversation(protocol.ConversationArchiveParams) (*protocol.ConversationArchiveResult, error)
	DeleteConversation(protocol.ConversationDeleteParams) (*protocol.ConversationDeleteResult, error)
}

type mcpDaemonClient interface {
	MCPStatus() (*protocol.MCPStatusResult, error)
	MCPReconnect(protocol.MCPReconnectParams) (*protocol.MCPReconnectResult, error)
}

type bgShellClient interface {
	ListBGShells(protocol.BGShellListParams) (*protocol.BGShellListResult, error)
	KillBGShell(protocol.BGShellKillParams) (*protocol.BGShellKillResult, error)
}

type askUserRequestMsg protocol.AskUserRequestNotification
type askUserRespondedMsg struct{ err error }
type symbolsLoadedMsg struct {
	workspace string
	symbols   []string
}
type clipboardImagePastedMsg struct {
	image protocol.ImageAttachment
	err   error
}
type bgShellListMsg struct {
	generation uint64
	result     *protocol.BGShellListResult
	err        error
}
type bgShellKilledMsg struct {
	result *protocol.BGShellKillResult
	err    error
}
type conversationRenamedMsg struct {
	result *protocol.ConversationRenameResult
	err    error
}
type conversationSideQuestionMsg struct {
	question string
	result   *protocol.ConversationSideQuestionResult
	err      error
}
type conversationArchivedMsg struct {
	conversationID string
	err            error
}
type conversationDeletedMsg struct {
	conversationID string
	err            error
}
type mcpReconnectedMsg struct {
	server  string
	config  *mcp.Config
	prompts []mcp.PromptInfo
	err     error
}

type conversationForkedMsg struct {
	result *protocol.ConversationForkResult
	err    error
}

type conversationCompactMsg struct {
	result *protocol.ConversationCompactResult
	err    error
}

type conversationContextMsg struct {
	result *protocol.ConversationContextResult
	mode   string // "", "usage", "cost", or "silent"
	err    error
}

type conversationConfigUpdatedMsg struct {
	result *protocol.ConversationSetConfigResult
	kind   string // "plan", "model", or "effort"
	err    error
}

type conversationNoteInjectedMsg struct {
	err error
}

type conversationCheckpointsMsg struct {
	generation  uint64
	mode        string
	checkpoints []protocol.ConversationCheckpoint
	err         error
}

type conversationRewoundMsg struct {
	result *protocol.ConversationRewindResult
	err    error
}

type conversationStartedMsg struct {
	result *protocol.ConversationStartResult
	err    error
}

type queuedPromptUpdatedMsg struct {
	submissionID, prompt string
	err                  error
}
type conversationSubmittedMsg struct {
	result       *protocol.ConversationSubmitResult
	prompt       string
	mode         persistence.SubmissionMode
	pendingStart bool
	pastedImages []protocol.ImageAttachment
	pastedNames  []string
	err          error
}
type pendingStartSubmission struct {
	prompt string
	mode   persistence.SubmissionMode
}
type conversationEventMsg protocol.SessionEventNotification
type permissionRequestMsg protocol.PermissionRequestNotification
type permissionRespondedMsg struct {
	requestID  string
	generation uint64
	err        error
}
type conversationResumeListMsg struct {
	generation uint64
	workspaces []protocol.ConversationWorkspace
	err        error
}
type conversationListMsg struct {
	generation    uint64
	conversations []protocol.ConversationSummary
	err           error
}
type conversationResumedMsg struct {
	pickerGeneration     uint64
	resumeGeneration     uint64
	sourceConversationID string
	sourceWorkerEpoch    string
	result               *protocol.ConversationSyncResult
	workspace            string
	databasePath         string
	mcpConfig            *mcp.Config
	updateMCPConfig      bool
	err                  error
}
type conversationSyncMsg struct {
	approvalVersion uint64
	result          *protocol.ConversationSyncResult
	fromWorkerEpoch string
	err             error
}
type outputPageMsg struct {
	generation uint64
	ref        string
	start      int64
	result     *protocol.OutputReadResult
	err        error
}
type diffInspectMsg struct {
	generation uint64
	result     *protocol.DiffInspectResult
	err        error
}
type conversationGapMsg struct{}
type conversationEvictedMsg string
type gitBranchMsg struct {
	workspace string
	branch    string
}

func uiUserStyle() lipgloss.Style {
	if p, ok := tui.ThemePresetByName(tui.ActiveTheme()); ok {
		return lipgloss.NewStyle().Bold(true).Foreground(p.Info.Color())
	}
	return lipgloss.NewStyle().Bold(true).Foreground(tui.ThemeColor("#27609B", "#78B9EF"))
}

func uiBuddyStyle() lipgloss.Style {
	if p, ok := tui.ThemePresetByName(tui.ActiveTheme()); ok {
		return lipgloss.NewStyle().Bold(true).Foreground(p.Accent.Color())
	}
	return lipgloss.NewStyle().Bold(true).Foreground(tui.ThemeColor("#A94721", "#EFA276"))
}

func runConversationTUI(ctx context.Context, f *cmdutil.Factory, socketPath string, continueLatest, standalone bool) error {
	params, workspace, err := buildConversationStartParams(f)
	if err != nil {
		return err
	}
	var api conversationAPI
	if standalone {
		api, err = newLocalConversationAPI(ctx, f)
	} else {
		var cl *client.Client
		cl, err = client.ConnectOrSpawn(socketPath)
		api = cl
	}
	if err != nil {
		return fmt.Errorf("connect to conversation runtime: %w", err)
	}
	defer func() { _ = api.Close() }()
	return runConversationTUIWithAPI(ctx, f, api, params, workspace, continueLatest, standalone)
}

func runConversationTUIWithAPI(ctx context.Context, f *cmdutil.Factory, api conversationAPI, params protocol.ConversationStartParams, workspace string, continueLatest, standalone bool) error {
	capabilities, err := api.Capabilities()
	if err != nil {
		return fmt.Errorf("check daemon capabilities: %w", err)
	}
	if !capabilities.ExecutionPolicy {
		return fmt.Errorf("this daemon cannot confirm execution policy support. Restart it before continuing")
	}
	if !containsConversationMethods(capabilities.Methods) {
		return fmt.Errorf("this daemon does not support M9 conversations; restart it when its current work is safe to stop, then retry")
	}
	home := ""
	if f != nil && f.UserHome != nil {
		home, _ = f.UserHome()
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	tui.ApplySavedTheme(home)

	historyPath := os.Getenv("BUDDY_HISTORY_FILE")
	if historyPath == "" {
		if home == "" {
			var homeErr error
			home, homeErr = os.UserHomeDir()
			if homeErr != nil {
				return homeErr
			}
		}
		historyPath = filepath.Join(home, ".buddy", "history.jsonl")
	}
	history, historyErr := tui.NewInputHistoryRing(historyPath)
	uiModel := tui.NewModel(tui.Header{Model: params.Model, Workspace: workspace})
	uiModel.Composer.History = history
	prefs := tui.LoadPreferences(home)
	if prefs.VimMode {
		uiModel.Composer.SetVimMode(true)
	}
	var initialStatusline tui.StatuslineConfig
	if prefs.Statusline != nil {
		initialStatusline = *prefs.Statusline
		uiModel.SetStatuslineConfig(initialStatusline)
	}
	if f != nil && f.ConfigLoader != nil {
		if cfg, cfgErr := f.ConfigLoader(); cfgErr == nil && cfg != nil && len(cfg.Keybindings) > 0 {
			uiModel.SetKeybindings(cfg.Keybindings)
		}
	}
	m := &conversationTUI{
		ctx:              ctx,
		client:           api,
		workspace:        workspace,
		startParams:      params,
		restrictedShell:  capabilities.RestrictedShell,
		databasePath:     params.DBPath,
		standalone:       standalone,
		state:            "ready",
		ui:               uiModel,
		userHome:         home,
		statuslineConfig: initialStatusline,
	}
	if f != nil && f.ConfigLoader != nil {
		m.configLoader = f.ConfigLoader
	}
	for _, command := range []tui.SlashCommand{
		{Name: "/status", Description: "Show workspace, approvals and tool access"},
		{Name: "/help", Description: "Show available commands"},
		{Name: "/clear", Description: "Clear the transcript"},
		{Name: "/quit", Description: "Exit the client"},
		{Name: "/resume", Description: "Resume a conversation"},
		{Name: "/steer", Description: "Guide the active turn", ArgsHint: "<instruction>"},
		{Name: "/interrupt", Description: "Stop the active turn"},
		{Name: "/queue", Description: "Queue a prompt", ArgsHint: "<prompt>"},
		{Name: "/copy", Description: "Copy the transcript"},
		{Name: "/copy-last", Description: "Copy the latest response"},
		{Name: "/diff", Description: "Review working-tree changes"},
		{Name: "/theme", Description: "Switch color theme", ArgsHint: "[name]"},
		{Name: "/context", Description: "Show context and session breakdown"},
		{Name: "/usage", Description: "Show token usage, cache hit rate, and estimated cost"},
		{Name: "/cost", Description: "Show estimated session cost and token telemetry"},
		{Name: "/compact", Description: "Request context compaction", ArgsHint: "[instructions]"},
		{Name: "/model", Description: "Show or switch active model", ArgsHint: "[name]"},
		{Name: "/effort", Description: "Show or set reasoning effort", ArgsHint: "[none|low|medium|high]"},
		{Name: "/plan", Description: "Toggle read-only plan mode"},
		{Name: "/vim", Description: "Toggle Vim keybindings in the composer"},
		{Name: "/ps", Description: "List and manage background shell jobs"},
		{Name: "/new", Description: "Start a fresh conversation"},
		{Name: "/archive", Description: "Archive the current conversation"},
		{Name: "/delete", Description: "Delete the current conversation"},
		{Name: "/export", Description: "Export transcript to Markdown file", ArgsHint: "[file.md]"},
		{Name: "/rewind", Description: "Rewind files/context to a checkpoint", ArgsHint: "[code|chat|both]"},
		{Name: "/fork", Description: "Fork the current conversation into a new branch"},
		{Name: "/sessions", Description: "Open workspace and session switcher"},
		{Name: "/doctor", Description: "Run environment and workspace diagnostics"},
		{Name: "/memory", Description: "Show memory files, instructions hierarchy, and skills"},
		{Name: "/init", Description: "Inspect the workspace and create or update AGENTS.md"},
		{Name: "/review", Description: "Review uncommitted changes or diff against a base ref", ArgsHint: "[base]"},
		{Name: "/mcp", Description: "Inspect configured MCP servers"},
		{Name: "/permissions", Description: "Inspect active permission rules"},
		{Name: "/hooks", Description: "Inspect configured lifecycle hooks"},
		{Name: "/rename", Description: "Rename the active conversation title", ArgsHint: "<title>"},
		{Name: "/recap", Description: "Summarize conversation status, turns, and cost"},
		{Name: "/btw", Description: "Ask a quick side question in Side Chat drawer", ArgsHint: "<question>"},
		{Name: "/side", Description: "Open or ask a follow-up in the Side Chat drawer", ArgsHint: "[question]"},
		{Name: "/config", Description: "Open interactive runtime configuration picker"},
		{Name: "/agents", Description: "Inspect active and recent subagents"},
		{Name: "/statusline", Description: "Toggle visible footer statusline badges"},
		{Name: "/loop", Description: "Repeat a prompt on an interval", ArgsHint: "<interval> <prompt>|stop"},
		{Name: "/skills", Description: "List loaded workspace and global skills"},
		{Name: "/worktree", Description: "List git worktrees for this repository"},
	} {
		m.ui.Composer.Commands.Register(command)
	}
	if loadedCmds, loadErr := ext.LoadCommands(home, workspace); loadErr == nil && len(loadedCmds) > 0 {
		m.customCommands = make(map[string]ext.CustomCommand, len(loadedCmds))
		for _, custom := range loadedCmds {
			name := "/" + custom.Name
			m.customCommands[name] = custom
			m.ui.Composer.Commands.Register(tui.SlashCommand{
				Name:        name,
				Description: custom.Description,
			})
		}
	}
	if historyErr != nil {
		m.errorText = fmt.Sprintf("load prompt history: %v", historyErr)
	}
	if f.Policy.ExternalTools() && f.MCPConfigLoader != nil {
		home := ""
		if f.UserHome != nil {
			home, _ = f.UserHome()
		} else {
			home, _ = os.UserHomeDir()
		}
		m.loadWorkspaceMCPConfig = func(project string) (*mcp.Config, error) {
			return f.MCPConfigLoader(project, home)
		}
	}
	if continueLatest {
		result, resumeErr := api.ResumeConversation(conversationResumeParams(workspace, "", params))
		if resumeErr != nil {
			if isConversationNotFound(resumeErr) {
				return fmt.Errorf("no conversations found in workspace %q; run bare buddy to start one", workspace)
			}
			return fmt.Errorf("resume latest conversation: %w", resumeErr)
		}
		m.conversation = result.ConversationID
		m.state = result.State
		if syncResult, syncErr := readConversationSnapshot(api, result.ConversationID); syncErr == nil {
			m.loadSync(syncResult)
		} else {
			return fmt.Errorf("sync resumed conversation: %w", syncErr)
		}
	}
	return tui.Run(ctx, m, f.IOStreams.In, f.IOStreams.Out)
}

func isInteractive(stream any) bool {
	file, ok := stream.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(file.Fd()))
}

func runConversationLines(ctx context.Context, f *cmdutil.Factory, socketPath string, continueLatest bool) error {
	params, workspace, err := buildConversationStartParams(f)
	if err != nil {
		return err
	}
	cl, err := client.ConnectOrSpawn(socketPath)
	if err != nil {
		return fmt.Errorf("connect to conversation daemon: %w", err)
	}
	defer func() { _ = cl.Close() }()
	capabilities, err := cl.Capabilities()
	if err != nil {
		return fmt.Errorf("check daemon capabilities: %w", err)
	}
	if !containsConversationMethods(capabilities.Methods) {
		return fmt.Errorf("this daemon does not support M9 conversations; restart it when its current work is safe to stop, then retry")
	}
	conversationID := ""
	if continueLatest {
		resumed, err := cl.ResumeConversation(conversationResumeParams(workspace, "", params))
		if err != nil {
			if isConversationNotFound(err) {
				return fmt.Errorf("no conversations found in workspace %q; run bare buddy to start one", workspace)
			}
			return fmt.Errorf("resume latest conversation: %w", err)
		}
		conversationID = resumed.ConversationID
		if syncResult, syncErr := readConversationSnapshot(cl, conversationID); syncErr == nil {
			for _, entry := range syncResult.Transcript {
				if entry.Role == "user" {
					_, _ = fmt.Fprintf(f.IOStreams.Out, "\n%s\n", uiUserStyle().Render("You: ")+entry.Content)
				}
				if entry.Role == "assistant" {
					_, _ = fmt.Fprintf(f.IOStreams.Out, "\n%s\n", uiBuddyStyle().Render("Buddy: ")+entry.Content)
				}
			}
		}
	}
	scanner := bufio.NewScanner(f.IOStreams.In)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for {
		_, _ = fmt.Fprint(f.IOStreams.Out, "\nbuddy> ")
		if !scanner.Scan() {
			break
		}
		prompt := strings.TrimSpace(scanner.Text())
		if prompt == "" {
			continue
		}
		if prompt == "exit" || prompt == "quit" || prompt == "/quit" {
			break
		}
		mode := persistence.SubmissionQueue
		if strings.HasPrefix(prompt, "/steer ") {
			mode = persistence.SubmissionSteer
			prompt = strings.TrimSpace(strings.TrimPrefix(prompt, "/steer "))
		}
		if conversationID == "" {
			params.StartID, params.SubmissionID, params.Prompt = newConversationID("start"), newConversationID("submission"), prompt
			started, err := cl.StartConversation(params)
			if err != nil {
				return fmt.Errorf("start conversation: %w", err)
			}
			conversationID = started.ConversationID
			if err := waitConversationSubmissionTerminal(ctx, f, cl, conversationID, started.SubmissionID, started.TurnID); err != nil {
				return err
			}
		} else {
			submissionID := newConversationID("submission")
			submitted, err := cl.SubmitConversation(protocol.ConversationSubmitParams{ConversationID: conversationID, SubmissionID: submissionID, Prompt: prompt, Mode: string(mode)})
			if err != nil {
				return fmt.Errorf("submit conversation prompt: %w", err)
			}
			if err := waitConversationSubmissionTerminal(ctx, f, cl, conversationID, submitted.SubmissionID, submitted.TurnID); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return err
	}
	return nil
}

func waitConversationSubmissionTerminal(ctx context.Context, f *cmdutil.Factory, cl *client.Client, conversationID, submissionID, turnID string) error {
	return waitConversationSubmissionEvents(ctx, f, conversationID, submissionID, turnID,
		cl.ConversationEvents(), cl.ConversationEventGaps(), cl,
		func(targetSubmissionID, targetTurnID string) (*protocol.ConversationSyncResult, error) {
			return cl.SyncConversation(protocol.ConversationSyncParams{ConversationID: conversationID, PageSize: 1, TargetSubmissionID: targetSubmissionID, TargetTurnID: targetTurnID, OmitTurns: true})
		},
		func() (*protocol.ConversationSyncResult, error) { return readConversationSnapshot(cl, conversationID) },
		func() error {
			_, err := cl.SyncConversation(protocol.ConversationSyncParams{ConversationID: conversationID, OmitTurns: true})
			return err
		})
}

type linePermissionClient interface {
	PermissionRequests() <-chan protocol.PermissionRequestNotification
	RespondConversationPermission(conversationID, turnID, requestID, decision string) error
}

func waitConversationSubmissionEvents(ctx context.Context, f *cmdutil.Factory, conversationID, submissionID, turnID string,
	events <-chan protocol.SessionEventNotification, gaps <-chan struct{}, permissions linePermissionClient,
	snapshot func(submissionID, turnID string) (*protocol.ConversationSyncResult, error), fullSnapshot func() (*protocol.ConversationSyncResult, error), resync func() error,
) error {
	var requests <-chan protocol.PermissionRequestNotification
	if permissions != nil {
		requests = permissions.PermissionRequests()
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	terminalTurns := make(map[string]bool)
	terminalErrors := make(map[string]string)
	renderedAssistantSteps := make(map[string]map[int]bool)
	turnStatus, turnError := "", ""
	resolveTurn := func() error {
		requestedTurnID := turnID
		if submissionID == "" && turnID == "" {
			return nil
		}
		synced, err := snapshot(submissionID, turnID)
		if err != nil {
			return fmt.Errorf("sync conversation while waiting for submitted turn: %w", err)
		}
		if submissionID != "" {
			if synced.TargetSubmission == nil {
				return fmt.Errorf("conversation submission not found: %s", submissionID)
			}
			switch synced.TargetSubmission.Status {
			case string(persistence.SubmissionQueued), string(persistence.SubmissionSteerPending):
				return nil
			case string(persistence.SubmissionAttached), string(persistence.SubmissionConsumed):
				if synced.TargetSubmission.TurnID != "" {
					turnID = synced.TargetSubmission.TurnID
				}
			default:
				return fmt.Errorf("unknown conversation submission status %q", synced.TargetSubmission.Status)
			}
		}
		if turnID != "" {
			if synced.TargetTurn == nil || synced.TargetTurn.TurnID != turnID {
				if requestedTurnID != "" {
					return fmt.Errorf("conversation turn not found: %s", requestedTurnID)
				}
				return nil
			}
			turnStatus, turnError = synced.TargetTurn.Status, synced.TargetTurn.Error
		}
		return nil
	}
	for {
		if err := resolveTurn(); err != nil {
			return err
		}
		if turnID != "" && (turnStatus == string(persistence.StatusCompleted) || turnStatus == string(persistence.StatusFailed) || turnStatus == string(persistence.StatusInterrupted)) {
			if !terminalTurns[turnID] {
				if history, err := fullSnapshot(); err == nil {
					for _, entry := range history.Transcript {
						if entry.Role == "assistant" && entry.TurnID == turnID {
							if renderedAssistantSteps[turnID][entry.StepNumber] {
								continue
							}
							_, _ = fmt.Fprintln(f.IOStreams.Out, entry.Content)
							if entry.StepNumber > 0 {
								if renderedAssistantSteps[turnID] == nil {
									renderedAssistantSteps[turnID] = make(map[int]bool)
								}
								renderedAssistantSteps[turnID][entry.StepNumber] = true
							}
						}
					}
				}
			}
			if turnStatus != string(persistence.StatusCompleted) {
				if turnError == "" {
					turnError = turnStatus
				}
				return fmt.Errorf("conversation turn failed: %s", turnError)
			}
			return nil
		}
		if turnID != "" && terminalErrors[turnID] != "" {
			return fmt.Errorf("conversation turn failed: %s", terminalErrors[turnID])
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case req, ok := <-requests:
			if !ok {
				requests = nil
				continue
			}
			if req.ConversationID != conversationID {
				continue
			}
			// Line input is conversation text, never evidence of consent.
			if err := permissions.RespondConversationPermission(conversationID, req.TurnID, req.RequestID, string(protocol.DecisionDeny)); err != nil {
				return fmt.Errorf("deny unattended tool request: %w", err)
			}
		case evt, ok := <-events:
			if !ok {
				return fmt.Errorf("conversation daemon connection closed")
			}
			if evt.ConversationID != conversationID {
				continue
			}
			renderEvent(f, evt)
			if evt.Type == string(agent.EventTextComplete) && evt.TurnID != "" && evt.Content != "" {
				if step := conversationEventStep(evt); step > 0 {
					if renderedAssistantSteps[evt.TurnID] == nil {
						renderedAssistantSteps[evt.TurnID] = make(map[int]bool)
					}
					renderedAssistantSteps[evt.TurnID][step] = true
				}
			}
			terminal := evt.Type == string(agent.EventFinished) || evt.Type == string(agent.EventError) && evt.Data["terminal"] == true
			if terminal {
				terminalTurns[evt.TurnID] = true
				if evt.Type == string(agent.EventError) && evt.Content != "" {
					terminalErrors[evt.TurnID] = evt.Content
				}
			}
		case <-gaps:
			if err := resync(); err != nil {
				return fmt.Errorf("resync conversation after event gap: %w", err)
			}
		case <-ticker.C:
		}
	}
}

func conversationEventStep(event protocol.SessionEventNotification) int {
	if event.Data == nil {
		return 0
	}
	switch step := event.Data["step"].(type) {
	case int:
		return step
	case float64:
		return int(step)
	default:
		return 0
	}
}

func containsConversationMethods(methods []string) bool {
	wanted := map[string]bool{
		protocol.MethodConversationStart: false, protocol.MethodConversationResume: false,
		protocol.MethodConversationSubmit: false, protocol.MethodConversationSync: false,
		protocol.MethodConversationList: false, protocol.MethodConversationWorkspaces: false,
		protocol.MethodTurnInterrupt: false,
	}
	for _, method := range methods {
		if _, ok := wanted[method]; ok {
			wanted[method] = true
		}
	}
	for _, found := range wanted {
		if !found {
			return false
		}
	}
	return true
}

func isConversationNotFound(err error) bool {
	if errors.Is(err, persistence.ErrSessionNotFound) {
		return true
	}
	var rpcErr *protocol.JSONRPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeSessionNotFound
}

type shimmerTickMsg time.Time

// Keep a single timer across submissions, reconnects and approval pauses.
func (m *conversationTUI) scheduleShimmer(cmd tea.Cmd) tea.Cmd {
	sideChatLoading := m.ui != nil && m.ui.HasSideChat() && m.ui.SideChat().Loading
	if m.state != "running" && !m.startPending && m.state != "awaiting_approval" && !sideChatLoading {
		m.shimmerStart = time.Time{}
		m.shimmerPhase = 0
		return cmd
	}
	if m.shimmerStart.IsZero() {
		m.shimmerStart = time.Now()
	}
	if m.hasPendingApproval() || m.state == "awaiting_approval" || m.ui.HasInspection() || m.ui.HasPicker() || m.ui.TranscriptSelectionInProgress() || m.ui.Width < 10 || m.ui.Height < 3 {
		return cmd
	}
	if m.shimmerPending {
		return cmd
	}
	m.shimmerPending = true
	return tea.Batch(cmd, tea.Tick(60*time.Millisecond, func(now time.Time) tea.Msg { return shimmerTickMsg(now) }))
}

func (m *conversationTUI) Init() tea.Cmd {
	m.ensureUIModel()
	cmd := tea.Batch(m.loadGitBranch(), m.loadWorkspaceSymbols())
	if m.conversation != "" {
		cmd = tea.Batch(cmd, m.watchEvent(), m.watchPermission(), m.watchAskUser())
	}
	return m.scheduleShimmer(cmd)
}

func (m *conversationTUI) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.ensureUIModel()
	if tick, ok := msg.(shimmerTickMsg); ok {
		m.shimmerPending = false
		if !m.shimmerStart.IsZero() {
			m.shimmerPhase = int(max(0, time.Time(tick).Sub(m.shimmerStart)) / (60 * time.Millisecond))
		}
		return m, m.scheduleShimmer(nil)
	}
	model, cmd := m.update(msg)
	return model, m.scheduleShimmer(cmd)
}

func (m *conversationTUI) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tui.FileIndexScannedMsg:
		_, cmd := m.ui.Update(msg)
		return m, cmd
	case symbolsLoadedMsg:
		if msg.workspace == m.workspace && len(msg.symbols) > 0 {
			m.ui.Composer.SetSymbols(msg.symbols)
		}
		return m, nil
	case symbolRefreshTickMsg:
		if msg.gen == m.symbolRefreshGen {
			return m, m.loadWorkspaceSymbols()
		}
		return m, nil
	case sidePanelDiffStatsMsg:
		if msg.workspace == m.workspace {
			m.ui.SetDiffStats(msg.stats)
		}
		return m, nil
	case sidePanelBGJobsMsg:
		if msg.conversationID == m.conversation {
			m.ui.SetBGJobs(msg.jobs)
		}
		return m, nil
	case clipboardImagePastedMsg:
		if msg.err != nil {
			m.errorText = "Paste image failed: " + msg.err.Error()
			return m, nil
		}
		label := msg.image.Filename
		if label == "" {
			label = "clipboard.png"
		}
		m.pastedImages = append(m.pastedImages, msg.image)
		m.ui.Composer.AddImageWithPreview(label, msg.image.MIMEType, msg.image.Base64Data)
		m.noticeText = "Attached image from clipboard: " + label
		return m, nil
	case askUserRequestMsg:
		if msg.ConversationID == m.conversation && msg.Question != "" {
			req := protocol.AskUserRequestNotification(msg)
			m.pendingAskUser = &req
			m.ui.OpenAskUserModal(req.Question, req.Options, req.MultiSelect)
			m.emitTerminalNotification("Buddy", "Question: "+req.Question)
		}
		return m, m.watchAskUser()
	case askUserRespondedMsg:
		if msg.err != nil {
			m.errorText = "Send answer failed: " + msg.err.Error()
		}
		return m, nil
	case bgShellListMsg:
		if msg.generation != m.pickerGeneration {
			return m, nil
		}
		if msg.err != nil {
			m.errorText = "List background jobs failed: " + msg.err.Error()
			return m, nil
		}
		if msg.result == nil || len(msg.result.Jobs) == 0 {
			m.noticeText = "No background shell jobs."
			return m, nil
		}
		choices := make([]tui.Choice, 0, len(msg.result.Jobs))
		for _, job := range msg.result.Jobs {
			detail := fmt.Sprintf("%s · %dms", job.Status, job.DurationMS)
			choices = append(choices, tui.Choice{ID: job.ID, Label: job.ID + "  " + job.Command, Detail: detail, State: job.Status})
		}
		_, _ = m.ui.Update(tui.Event{
			Kind:             tui.EventPickerSnapshot,
			PickerKind:       tui.PickerBGJobs,
			PickerGeneration: msg.generation,
			Choices:          choices,
		})
		return m, nil
	case bgShellKilledMsg:
		if msg.err != nil {
			m.errorText = "Kill background job failed: " + msg.err.Error()
			return m, nil
		}
		if msg.result != nil {
			m.noticeText = fmt.Sprintf("Killed background job %s.", msg.result.Job.ID)
		}
		return m, m.openBGJobsPicker()
	case conversationRenamedMsg:
		if msg.err != nil {
			m.errorText = "Rename failed: " + msg.err.Error()
			return m, nil
		}
		if msg.result != nil {
			m.conversationTitle = msg.result.Title
			m.noticeText = "Renamed conversation to: " + msg.result.Title
		}
		return m, nil
	case conversationSideQuestionMsg:
		m.ui.OpenSideChat()
		if msg.err != nil {
			m.ui.AddSideChatMessage("assistant", "Error: "+msg.err.Error())
			m.ui.SetSideChatLoading(false)
			m.errorText = "Side question failed: " + msg.err.Error()
			return m, nil
		}
		answer := ""
		if msg.result != nil {
			answer = msg.result.Answer
		}
		m.ui.AddSideChatMessage("assistant", answer)
		m.ui.SetSideChatLoading(false)
		return m, nil
	case conversationArchivedMsg:
		if msg.err != nil {
			m.errorText = "Archive failed: " + msg.err.Error()
			return m, nil
		}
		m.noticeText = "Archived conversation " + msg.conversationID
		return m, m.startFreshConversation()
	case conversationDeletedMsg:
		if msg.err != nil {
			m.errorText = "Delete failed: " + msg.err.Error()
			return m, nil
		}
		m.noticeText = "Deleted conversation " + msg.conversationID
		return m, m.startFreshConversation()
	case mcpReconnectedMsg:
		if msg.err != nil {
			m.errorText = "Reconnect MCP failed: " + msg.err.Error()
			return m, nil
		}
		if len(msg.prompts) > 0 {
			if m.mcpPrompts == nil {
				m.mcpPrompts = make(map[string]mcp.PromptInfo, len(msg.prompts))
			}
			for _, p := range msg.prompts {
				slash := "/mcp:" + p.Server + ":" + p.Name
				m.mcpPrompts[slash] = p
				m.ui.Composer.Commands.Register(tui.SlashCommand{
					Name:        slash,
					Description: p.Description,
				})
			}
			m.noticeText = fmt.Sprintf("Reloaded MCP (%d prompt(s) registered).", len(msg.prompts))
		} else if msg.server != "" {
			m.noticeText = "Reloaded MCP server: " + msg.server
		} else {
			m.noticeText = "Reloaded MCP configuration."
		}
		return m, m.openMCPPicker()
	case editorFinishedMsg:
		defer func() { _ = os.Remove(msg.path) }()
		if msg.err != nil {
			m.errorText = "Editor failed: " + msg.err.Error()
			return m, nil
		}
		data, err := os.ReadFile(msg.path)
		if err != nil {
			m.errorText = "Read edited prompt failed: " + err.Error()
			return m, nil
		}
		m.ui.Composer.SetValue(strings.TrimRight(string(data), "\r\n"), m.ui.Width, m.ui.Height)
		m.ui.Composer.Editor.Focus()
		m.noticeText = "Loaded prompt from editor."
		return m, nil
	case loopTickMsg:
		if m.loopCancel == nil || m.loopPrompt == "" {
			return m, nil
		}
		var cmds []tea.Cmd
		if m.state == "idle" || m.state == "" {
			cmds = append(cmds, m.submit(msg.prompt, persistence.SubmissionQueue))
		}
		cmds = append(cmds, tea.Tick(msg.interval, func(time.Time) tea.Msg {
			return loopTickMsg{prompt: msg.prompt, interval: msg.interval}
		}))
		return m, tea.Batch(cmds...)
	case linkOpenedMsg:
		if msg.err != nil {
			m.errorText = "Could not open link: " + msg.err.Error()
		} else {
			m.noticeText = "Opened link in browser."
		}
		return m, nil
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			now := time.Now()
			dy := msg.Y - m.lastClickRow
			dx := msg.X - m.lastClickCol
			if dy < 0 {
				dy = -dy
			}
			if dx < 0 {
				dx = -dx
			}
			if now.Sub(m.lastClickAt) <= 450*time.Millisecond && dy == 0 && dx <= 1 {
				m.clickCount++
				if m.clickCount > 3 {
					m.clickCount = 1
				}
			} else {
				m.clickCount = 1
			}
			m.lastClickAt = now
			m.lastClickRow = msg.Y
			m.lastClickCol = msg.X
			m.pendingMultiClickCopy = false

			if m.clickCount == 2 {
				if _, ok := m.ui.SelectWordAt(msg.Y, msg.X); ok {
					m.pendingMultiClickCopy = true
					return m, nil
				}
			} else if m.clickCount == 3 {
				if _, ok := m.ui.SelectLineAt(msg.Y); ok {
					m.pendingMultiClickCopy = true
					return m, nil
				}
			}
			if m.ui.BeginTranscriptSelection(msg.Y, msg.X) {
				return m, nil
			}
		}
		_, cmd := m.ui.Update(msg)
		return m, cmd

	case tea.MouseMotionMsg:
		if m.pendingMultiClickCopy {
			return m, nil
		}
		m.ui.MoveTranscriptSelection(msg.Y, msg.X)
		return m, nil
	case tea.MouseReleaseMsg:
		if m.pendingMultiClickCopy {
			m.pendingMultiClickCopy = false
			selected := m.ui.SelectedText()
			m.ui.ClearTranscriptSelection()
			if selected != "" {
				m.lastTranscriptSelection = selected
				m.noticeText = "Copied selection."
				m.copyNoticeUntil = time.Now().Add(2 * time.Second)
				return m, tea.SetClipboard(selected)
			}
			return m, nil
		}
		if !m.ui.TranscriptSelectionInProgress() {
			return m, nil
		}
		selected, dragged := m.ui.EndTranscriptSelection(msg.Y, msg.X)
		if dragged {
			if selected != "" {
				m.lastTranscriptSelection = selected
				m.noticeText = "Copied selection."
				m.copyNoticeUntil = time.Now().Add(2 * time.Second)
				return m, tea.SetClipboard(selected)
			}
			return m, nil
		}
		if target := m.ui.HyperlinkAt(msg.Y, msg.X); target != "" {
			return m, openExternalLink(target)
		}
		if _, cmd := m.ui.ActivateTranscriptAt(msg.Y); cmd != nil {
			return m, cmd
		}
		return m, nil
	case tea.WindowSizeMsg:
		_, _ = m.ui.Update(msg)
		m.clearCache()
		if m.ui.SelectedText() == "" && !m.copyNoticeUntil.IsZero() {
			m.lastTranscriptSelection = ""
			m.copyNoticeUntil = time.Time{}
		}
		if m.ui.ActiveBlockID() != "" {
			for _, b := range m.ui.Transcript.Blocks {
				if b.ID == m.ui.ActiveBlockID() {
					_ = m.getWrappedLines(b, m.ui.Width)
					break
				}
			}
		}
		visible := m.computeVisibleBlocks()
		for _, b := range visible {
			_ = m.getWrappedLines(b, m.ui.Width)
		}
	case tea.MouseWheelMsg:
		_, _ = m.ui.Update(msg)
		return m, nil
	case gitBranchMsg:
		if msg.workspace == m.workspace {
			m.gitBranch = msg.branch
		}
	case shellCommandResultMsg:
		return m, m.handleShellCommandResult(msg)
	case conversationCompactMsg:
		if msg.err != nil {
			m.errorText = "Compact failed: " + msg.err.Error()
			return m, nil
		}
		if msg.result != nil {
			summary := fmt.Sprintf("Compacted history: %d → %d tokens.", msg.result.BeforeTokens, msg.result.AfterTokens)
			m.noticeText = summary
			m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Compact", Body: summary, CreatedAt: time.Now()})
		}
		return m, nil
	case conversationContextMsg:
		if msg.err != nil {
			if msg.mode != "silent" {
				m.errorText = "Context breakdown failed: " + msg.err.Error()
			}
			return m, nil
		}
		if msg.result != nil {
			r := msg.result
			m.planMode = r.PlanMode
			m.acceptEdits = r.AcceptEdits
			if r.Model != "" {
				m.startParams.Model = r.Model
				m.ui.Metadata.Model = r.Model
			}
			m.reasoningEffort = r.ReasoningEffort
			m.estimatedCostUSD = r.EstimatedCostUSD
			if msg.mode == "silent" {
				return m, nil
			}
			if msg.mode == "usage" || msg.mode == "cost" {
				m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Usage", Body: formatUsageSummary(r), CreatedAt: time.Now()})
				return m, nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Model: %s\n", fallbackString(r.Model, "default"))
			if r.ReasoningEffort != "" {
				fmt.Fprintf(&b, "Reasoning effort: %s\n", r.ReasoningEffort)
			}
			fmt.Fprintf(&b, "Theme: %s\n", tui.ActiveTheme())
			fmt.Fprintf(&b, "Plan mode: %t\n", r.PlanMode)
			if r.MaxContextTokens > 0 {
				fmt.Fprintf(&b, "Context usage: %d / %d tokens (%.1f%%)\n", r.TotalTokens, r.MaxContextTokens, r.UsagePercent)
			} else {
				fmt.Fprintf(&b, "Context usage: %d tokens\n", r.TotalTokens)
			}
			fmt.Fprintf(&b, "Breakdown: system %d · episodic %d · working tail %d tokens", r.SystemTokens, r.EpisodicTokens, r.WorkingTailTokens)
			if r.InputTokens > 0 || r.OutputTokens > 0 || r.CacheReadTokens > 0 || r.EstimatedCostUSD > 0 {
				fmt.Fprintf(&b, "\n%s", formatUsageSummary(r))
			}
			m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Context", Body: b.String(), CreatedAt: time.Now()})
		}
		return m, nil
	case conversationConfigUpdatedMsg:
		if msg.err != nil {
			m.errorText = "Update config failed: " + msg.err.Error()
			return m, nil
		}
		if msg.result != nil {
			m.planMode = msg.result.PlanMode
			m.acceptEdits = msg.result.AcceptEdits
			if msg.result.Model != "" {
				m.startParams.Model = msg.result.Model
				m.ui.Metadata.Model = msg.result.Model
			}
			m.reasoningEffort = msg.result.ReasoningEffort
			switch msg.kind {
			case "mode":
				m.noticeText = "Mode: " + fallbackString(m.modeLabel(), "normal")
			case "plan":
				if msg.result.PlanMode {
					m.noticeText = "Plan mode enabled (read-only enforcement active)."
					m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Body: "Plan mode ON — non-read-only tools are blocked.", CreatedAt: time.Now()})
				} else {
					m.noticeText = "Plan mode disabled."
					m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Body: "Plan mode OFF.", CreatedAt: time.Now()})
				}
			case "model":
				m.noticeText = fmt.Sprintf("Model switched to %s.", msg.result.Model)
				m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Body: fmt.Sprintf("Active model switched to %s.", msg.result.Model), CreatedAt: time.Now()})
			case "effort":
				label := msg.result.ReasoningEffort
				if label == "" {
					label = "default"
				}
				m.noticeText = fmt.Sprintf("Reasoning effort set to %s.", label)
				m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Effort", Body: fmt.Sprintf("Reasoning effort set to %s.", label), CreatedAt: time.Now()})
			}
		}
		return m, nil
	case conversationNoteInjectedMsg:
		if msg.err != nil {
			m.noticeText = "Shell output shown locally (context note not injected)."
		}
		return m, nil
	case conversationCheckpointsMsg:
		if msg.generation != m.pickerGeneration {
			return m, nil
		}
		if msg.err != nil {
			m.errorText = "List checkpoints failed: " + msg.err.Error()
			return m, nil
		}
		if len(msg.checkpoints) == 0 {
			m.noticeText = "No checkpoints captured yet for this conversation."
			return m, nil
		}
		m.checkpoints = msg.checkpoints
		m.rewindMode = msg.mode
		choices := make([]tui.Choice, 0, len(msg.checkpoints))
		for i := len(msg.checkpoints) - 1; i >= 0; i-- {
			cp := msg.checkpoints[i]
			preview := strings.ReplaceAll(strings.TrimSpace(cp.PromptPreview), "\n", " ")
			if preview == "" {
				preview = cp.ID
			}
			label := fmt.Sprintf("%s · %s", cp.ID, preview)
			detail := ""
			if cp.FilesChanged > 0 || cp.Additions > 0 || cp.Deletions > 0 {
				detail = fmt.Sprintf("+%d -%d · %d files", cp.Additions, cp.Deletions, cp.FilesChanged)
			}
			choices = append(choices, tui.Choice{ID: cp.ID, Label: label, Detail: detail, Timestamp: cp.CreatedAt})
		}
		_, _ = m.ui.Update(tui.Event{
			Kind:             tui.EventPickerSnapshot,
			PickerKind:       tui.PickerRewind,
			PickerGeneration: msg.generation,
			Choices:          choices,
		})
		return m, nil
	case conversationForkedMsg:
		if msg.err != nil {
			m.errorText = "Fork failed: " + msg.err.Error()
			return m, nil
		}
		if msg.result != nil && msg.result.ConversationID != "" {
			newID := msg.result.ConversationID
			notice := fmt.Sprintf("Forked conversation -> %s", newID)
			m.noticeText = notice
			m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Fork", Body: notice, CreatedAt: time.Now()})
			m.resumeGeneration++
			resumeGen := m.resumeGeneration
			pickerGen := m.pickerGeneration
			sourceID := m.conversation
			sourceEpoch := m.workerEpoch
			api := m.client
			ws := m.workspace
			dbPath := m.databasePath
			params := m.startParams
			return m, func() tea.Msg {
				resumeParams := conversationResumeParams(ws, dbPath, params)
				resumeParams.ConversationID = newID
				res, err := api.ResumeConversation(resumeParams)
				if err != nil {
					return conversationResumedMsg{pickerGeneration: pickerGen, resumeGeneration: resumeGen, sourceConversationID: sourceID, sourceWorkerEpoch: sourceEpoch, err: err}
				}
				syncRes, err := readConversationSnapshot(api, res.ConversationID)
				return conversationResumedMsg{pickerGeneration: pickerGen, resumeGeneration: resumeGen, sourceConversationID: sourceID, sourceWorkerEpoch: sourceEpoch, result: syncRes, err: err}
			}
		}
		return m, nil
	case conversationRewoundMsg:
		if msg.err != nil {
			m.errorText = "Rewind failed: " + msg.err.Error()
			return m, nil
		}
		if msg.result != nil {
			var b strings.Builder
			b.WriteString(msg.result.Message)
			if len(msg.result.RestoredFiles) > 0 {
				b.WriteString("\nRestored files:")
				for _, f := range msg.result.RestoredFiles {
					fmt.Fprintf(&b, "\n  %s (%s)", f.Path, f.Status)
				}
			}
			m.noticeText = msg.result.Message
			m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Rewind", Body: b.String(), CreatedAt: time.Now()})
		}
		return m, nil
	case tui.FlushMsg:
		_, cmd := m.ui.Update(msg)
		m.syncUIRenderState()
		return m, cmd
	case tui.ActionMsg:
		switch msg.Action.Kind {
		case tui.ActionSubmitPrompt:
			if msg.Action.Mode == "" && m.editingSubmissionID != "" {
				submissionID := m.editingSubmissionID
				m.editingSubmissionID = ""
				m.queuedEditDraft = ""
				return m, m.updateQueuedPrompt(submissionID, msg.Action.Prompt)
			}
			if msg.Action.Mode == "" {
				return m, m.handlePromptInput(msg.Action.Prompt)
			}
			m.pickerGeneration++
			mode := persistence.SubmissionQueue
			if msg.Action.Mode == string(persistence.SubmissionSteer) {
				mode = persistence.SubmissionSteer
			}
			return m, m.submit(msg.Action.Prompt, mode)
		case tui.ActionOpenQueuedPicker:
			return m, m.openQueuedPromptPicker()
		case tui.ActionOpenSessions:
			return m, m.listWorkspaces(m.nextPickerGeneration())
		case tui.ActionCycleMode:
			return m, m.cycleMode()
		case tui.ActionQueuePrompt:
			prompt := strings.TrimSpace(msg.Action.Prompt)
			if prompt == "" {
				return m, nil
			}
			m.ui.Composer.SetValue("", m.ui.Width, m.ui.Height)
			return m, m.submit(prompt, persistence.SubmissionQueue)
		case tui.ActionOpenEditor:
			return m, m.openPromptInEditor()
		case tui.ActionInterruptTurn:
			return m, m.interruptTurn()
		case tui.ActionOpenOutput:
			m.inspectionGeneration++
			m.outputPageStarts, m.outputPageIndex, m.outputLoading = []int64{0}, 0, true
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventInspectionStart, InspectionKind: tui.InspectionOutput, InspectionGeneration: m.inspectionGeneration, InspectionRef: msg.Action.Ref})
			m.ui.Composer.Editor.Blur()
			return m, m.readOutputPage(msg.Action.Ref, 0, m.inspectionGeneration)
		case tui.ActionChangeOutputPage:
			if m.ui.HasInspection() && msg.Action.InspectionGeneration == m.inspectionGeneration {
				return m, m.changeOutputPage(msg.Action.PageDelta)
			}
		case tui.ActionCloseInspection:
			if msg.Action.InspectionGeneration == m.inspectionGeneration {
				m.inspectionGeneration++
				m.outputPageStarts, m.outputPageIndex, m.outputLoading = nil, 0, false
			}
		case tui.ActionPermissionChoice:
			request := m.approvalForGeneration(msg.Action.ApprovalGeneration)
			if request == nil {
				return m, m.syncConversation()
			}
			params, err := approvalParamsForRequest(msg.Action.ApprovalChoice, request.request)
			if err != nil {
				m.errorText = err.Error()
				return m, nil
			}
			if msg.Action.ApprovalChoice.SaveLocalRule && msg.Action.ApprovalChoice.CommandPattern != "" && m.workspace != "" {
				rule := fmt.Sprintf("Bash(%s)", msg.Action.ApprovalChoice.CommandPattern)
				if saveErr := policy.SaveLocalRule(m.workspace, policy.DecisionAllow, rule); saveErr != nil {
					m.errorText = fmt.Sprintf("save local permission rule: %v", saveErr)
				} else {
					m.noticeText = fmt.Sprintf("Saved allow rule %s to .buddy/permissions.local.json.", rule)
				}
			}
			return m, m.respondPermission(request, *params)
		case tui.ActionSelectChoice:
			if m.ui.Picker != msg.Action.PickerKind || msg.Action.PickerGeneration == 0 || msg.Action.PickerGeneration != m.pickerGeneration {
				return m, nil
			}
			generation := m.nextPickerGeneration()
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerGeneration, PickerGeneration: generation})
			switch msg.Action.PickerKind {
			case tui.PickerWorkspace:
				for _, workspace := range m.workspaces {
					if workspace.WorkspaceDir == msg.Action.ChoiceID {
						m.selectedWorkspace = workspace.WorkspaceDir
						return m, m.listConversations(m.selectedWorkspace, generation)
					}
				}
			case tui.PickerConversation:
				for _, conversation := range m.conversations {
					if conversation.ConversationID == msg.Action.ChoiceID {
						return m, m.resumeSelected(conversation, generation, m.nextResumeGeneration())
					}
				}
			case tui.PickerQueuedPrompt:
				prompt, ok := m.queuedPrompts[msg.Action.ChoiceID]
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				if !ok {
					m.errorText = "That pending prompt is no longer queued."
					return m, m.syncConversation()
				}
				m.queuedEditDraft = m.ui.Composer.Editor.Value()
				m.editingSubmissionID = msg.Action.ChoiceID
				m.ui.Composer.SetValue(prompt, m.ui.Width, m.ui.Height)
				m.ui.Composer.Editor.Focus()
				m.noticeText = "Editing pending prompt · Enter save · Esc cancel"
				return m, nil
			case tui.PickerModel:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				return m, m.applyModelChoice(msg.Action.ChoiceID)
			case tui.PickerTheme:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				return m, m.applyThemeChoice(msg.Action.ChoiceID)
			case tui.PickerMCP:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				m.noticeText = "MCP server: " + msg.Action.ChoiceID
				return m, nil
			case tui.PickerConfig:
				return m, m.applyConfigChoice(msg.Action.ChoiceID)
			case tui.PickerSkills:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				skillName := msg.Action.ChoiceID
				mm := memory.NewManager(m.workspace)
				if skill, err := mm.LoadSkill(skillName); err == nil && skill != nil {
					body := strings.TrimSpace(skill.Content)
					if body == "" {
						body = skill.Description
					}
					header := "Skill: " + skill.Name
					m.appendBlock(TranscriptBlock{
						ID:        newConversationID("block"),
						Kind:      BlockSystemStatus,
						Role:      "system",
						Header:    header,
						Body:      body,
						CreatedAt: time.Now(),
					})
					m.noticeText = "Loaded skill: " + skill.Name
				} else {
					m.noticeText = "Skill: " + skillName + " (use /" + skillName + " or ask the agent to load it)"
				}
				return m, nil
			case tui.PickerWorktrees:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				target := strings.TrimSpace(msg.Action.ChoiceID)
				if target != "" && target != m.workspace {
					m.workspace = target
					m.ui.Metadata.Workspace = target
					m.startParams.WorkspaceDir = target
					m.noticeText = "Switched worktree: " + target
					return m, tea.Batch(m.loadGitBranch(), m.loadWorkspaceSymbols())
				}
				m.noticeText = "Active worktree: " + target
				return m, nil
			case tui.PickerAgents:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				agentID := msg.Action.ChoiceID
				found := -1
				for i := len(m.ui.Transcript.Blocks) - 1; i >= 0; i-- {
					b := m.ui.Transcript.Blocks[i]
					if b.Activity == nil {
						continue
					}
					if b.Activity.Identity == agentID || b.ID == agentID {
						found = i
						break
					}
				}
				if found >= 0 {
					m.ui.Transcript.Update(found, func(b *TranscriptBlock) {
						b.Collapsed = false
					}, m.ui.Width)
					m.ui.TranscriptFocused = true
					m.ui.SelectedActivity = m.ui.Transcript.Blocks[found].ID
					m.noticeText = "Focused subagent: " + agentID
				} else {
					m.noticeText = "Subagent: " + agentID
				}
				return m, nil
			case tui.PickerStatusline:
				return m, m.applyStatuslineChoice(msg.Action.ChoiceID)
			case tui.PickerPermissions:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				m.noticeText = "Permission rule: " + msg.Action.ChoiceID
				return m, nil
			case tui.PickerHooks:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				m.noticeText = "Hook: " + msg.Action.ChoiceID
				return m, nil
			case tui.PickerRewind:
				if m.rewindMode != "" {
					_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
					mode := m.rewindMode
					m.rewindMode = ""
					return m, m.rewindToCheckpoint(msg.Action.ChoiceID, mode)
				}
				m.selectedCheckpointID = msg.Action.ChoiceID
				_, _ = m.ui.Update(tui.Event{
					Kind:             tui.EventPickerSnapshot,
					PickerKind:       tui.PickerRewindMode,
					PickerGeneration: generation,
					Choices:          tui.RewindModeChoices(),
				})
				return m, nil
			case tui.PickerRewindMode:
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
				cpID := m.selectedCheckpointID
				m.selectedCheckpointID = ""
				if cpID == "" {
					return m, nil
				}
				mode := protocol.RewindModeCodeAndConversation
				switch msg.Action.ChoiceID {
				case "code":
					mode = protocol.RewindModeCodeOnly
				case "chat":
					mode = protocol.RewindModeConversationOnly
				}
				return m, m.rewindToCheckpoint(cpID, mode)
			}
			return m, nil
		case tui.ActionCancelPicker:
			if msg.Action.PickerKind == tui.PickerRewind || msg.Action.PickerKind == tui.PickerRewindMode {
				m.selectedCheckpointID = ""
				m.rewindMode = ""
			}
			if msg.Action.PickerKind != tui.PickerNone && msg.Action.PickerGeneration != 0 && msg.Action.PickerGeneration == m.pickerGeneration {
				m.pickerGeneration++
			}
			return m, nil
		case tui.ActionRespondAskUser:
			req := m.pendingAskUser
			m.pendingAskUser = nil
			if req == nil {
				return m, nil
			}
			asker, ok := m.client.(askUserClient)
			if !ok {
				m.errorText = "ask_user response is not supported by this client."
				return m, nil
			}
			resp := protocol.AskUserRespondParams{
				RequestID:       req.RequestID,
				ConversationID:  req.ConversationID,
				TurnID:          req.TurnID,
				Answer:          msg.Action.Prompt,
				SelectedOptions: msg.Action.SelectedOptions,
				Canceled:        msg.Action.Canceled,
			}
			return m, func() tea.Msg {
				return askUserRespondedMsg{err: asker.RespondAskUser(resp)}
			}
		case tui.ActionPasteImage:
			return m, m.pasteClipboardImage()
		case tui.ActionDeletePermissionRule:
			if msg.Action.PickerKind == tui.PickerPermissions {
				return m, m.deletePermissionRule(msg.Action.ChoiceID)
			}
			return m, nil
		case tui.ActionToggleHookTrust:
			if msg.Action.PickerKind == tui.PickerHooks {
				return m, m.toggleHookTrust()
			}
			return m, nil
		case tui.ActionReconnectMCP:
			if msg.Action.PickerKind == tui.PickerMCP {
				return m, m.reconnectMCP(msg.Action.ChoiceID)
			}
			return m, nil
		case tui.ActionKillBGJob:
			if msg.Action.PickerKind == tui.PickerBGJobs {
				return m, m.killBGJob(msg.Action.ChoiceID)
			}
			return m, nil
		case tui.ActionToggleSidePanel:
			open := msg.Action.Prompt == "open"
			if open {
				m.noticeText = "Workbench side panel opened (Ctrl+B to close)."
				return m, m.refreshSidePanelData()
			}
			m.noticeText = "Workbench side panel closed."
			return m, nil
		case tui.ActionSendSideChat:
			q := strings.TrimSpace(msg.Action.Prompt)
			if q == "" {
				return m, nil
			}
			m.ui.OpenSideChat()
			m.ui.SetSideChatLoading(true)
			if m.conversation != "" {
				if sq, ok := m.client.(conversationSideQuestioner); ok {
					convID := m.conversation
					return m, func() tea.Msg {
						res, err := sq.SideQuestion(protocol.ConversationSideQuestionParams{ConversationID: convID, Question: q})
						return conversationSideQuestionMsg{question: q, result: res, err: err}
					}
				}
			}
			m.ui.AddSideChatMessage("assistant", "Side chat requires an active daemon conversation.")
			m.ui.SetSideChatLoading(false)
			return m, nil
		case tui.ActionCopyFocusedBlock:
			if text := msg.Action.Prompt; text != "" {
				m.noticeText = "Copied to clipboard."
				return m, tea.SetClipboard(text)
			}
			return m, nil
		case tui.ActionCopyCodeBlock:
			if text := msg.Action.Prompt; text != "" {
				m.noticeText = "Copied code block."
				return m, tea.SetClipboard(text)
			}
			return m, nil
		case tui.ActionRemoveImageChip:
			if len(m.pastedImages) > 0 {
				m.pastedImages = m.pastedImages[:len(m.pastedImages)-1]
			}
			if m.ui.Composer != nil && len(m.ui.Composer.AttachedImages) > 0 {
				m.ui.Composer.RemoveImage(len(m.ui.Composer.AttachedImages) - 1)
			}
			return m, nil
		}
		return m, nil
	case conversationStartedMsg:
		interrupt := m.interruptOnStart
		m.interruptOnStart = false
		if msg.err != nil {
			m.startPending = false
			m.errorText = msg.err.Error()
			if len(m.pendingStart) > 0 {
				m.pendingStart = nil
				m.errorText += "; prompts queued while starting were discarded; resubmit them"
			}
			return m, nil
		}
		m.startPending = false
		if msg.result == nil || msg.result.ConversationID == "" {
			m.errorText = "start conversation returned no conversation ID"
			m.pendingStart = nil
			return m, nil
		}
		m.nextResumeGeneration()
		m.conversation = msg.result.ConversationID
		m.state = "running"
		cmds := []tea.Cmd{m.syncConversation(), m.watchPermission(), m.watchAskUser()}
		if m.planMode {
			if setter, ok := m.client.(conversationConfigSetter); ok {
				convID := m.conversation
				enabled := true
				cmds = append(cmds, func() tea.Msg {
					res, err := setter.SetConversationConfig(protocol.ConversationSetConfigParams{
						ConversationID: convID,
						PlanMode:       &enabled,
					})
					return conversationConfigUpdatedMsg{result: res, kind: "", err: err}
				})
			}
		}
		if interrupt {
			cmds = append(cmds, m.interruptTurn())
		}
		cmds = append(cmds, m.submitNextPendingStart())
		return m, tea.Batch(cmds...)
	case queuedPromptUpdatedMsg:
		if msg.err != nil {
			m.errorText = "Could not update pending prompt: " + msg.err.Error()
			return m, m.syncConversation()
		}
		if m.queuedPrompts != nil {
			m.queuedPrompts[msg.submissionID] = msg.prompt
		}
		m.noticeText = "Updated pending prompt."
		return m, m.syncConversation()
	case conversationSubmittedMsg:
		if msg.pendingStart {
			m.pendingStartInFlight = false
		}
		if msg.err != nil {
			m.errorText = msg.err.Error()
			m.state = "idle"
			if len(msg.pastedImages) > 0 {
				m.pastedImages = append(msg.pastedImages, m.pastedImages...)
				for i, name := range msg.pastedNames {
					if i < len(msg.pastedImages) {
						m.ui.Composer.AddImageWithPreview(name, msg.pastedImages[i].MIMEType, msg.pastedImages[i].Base64Data)
					} else {
						m.ui.Composer.AddImage(name)
					}
				}
			}
			if msg.pendingStart {
				return m, nil
			}
			return m, nil
		}
		if msg.pendingStart && len(m.pendingStart) > 0 {
			m.pendingStart = m.pendingStart[1:]
		}
		if msg.mode == persistence.SubmissionSteer {
			m.steers = append(m.steers, msg.prompt)
		} else {
			m.queued = append(m.queued, msg.prompt)
		}
		m.state = "running"
		if len(m.pendingStart) > 0 {
			return m, tea.Batch(m.syncConversation(), m.submitNextPendingStart())
		}
		return m, m.syncConversation()
	case conversationEventMsg:
		if msg.ConversationID != m.conversation || (msg.WorkerEpoch != "" && m.workerEpoch != "" && msg.WorkerEpoch != m.workerEpoch) {
			return m, m.watchEvent()
		}
		if msg.Sequence > 0 && msg.Sequence <= m.lastSequence {
			return m, m.watchEvent()
		}
		if m.lastSequence > 0 && msg.Sequence > m.lastSequence+1 {
			return m, m.syncConversation()
		}
		if msg.Sequence > 0 {
			m.lastSequence = msg.Sequence
		}
		event, ok := tuiEventFromProtocol(protocol.SessionEventNotification(msg))
		if !ok {
			return m, m.watchEvent()
		}
		if event.Kind == tui.EventAssistantDelta {
			if m.streamStartAt.IsZero() {
				m.streamStartAt = time.Now()
				m.streamChars = 0
			}
			m.streamChars += len(event.Text)
			if elapsed := time.Since(m.streamStartAt).Seconds(); elapsed >= 0.2 && m.streamChars > 0 {
				m.tokensPerSec = (float64(m.streamChars) / 4.0) / elapsed
			}
		}
		if event.Kind == tui.EventTurnFinished || event.Kind == tui.EventFailure {
			m.state = "idle"
			m.streamStartAt = time.Time{}
			m.streamChars = 0
		}
		if event.Kind == tui.EventFailure {
			m.errorText = event.Text
		}
		_, renderCmd := m.ui.Update(event)
		m.syncUIRenderState()
		if event.Kind == tui.EventTurnFinished || event.Kind == tui.EventFailure {
			if event.Kind == tui.EventTurnFinished && !m.turnStartedAt.IsZero() && time.Since(m.turnStartedAt) >= 10*time.Second {
				m.emitTerminalNotification("Buddy", "Turn finished")
			}
			m.turnStartedAt = time.Time{}
			cmds := []tea.Cmd{renderCmd, m.syncConversation()}
			if m.conversation != "" {
				if reader, ok := m.client.(conversationContextReader); ok {
					convID := m.conversation
					cmds = append(cmds, func() tea.Msg {
						res, err := reader.ConversationContext(protocol.ConversationContextParams{ConversationID: convID})
						return conversationContextMsg{result: res, mode: "silent", err: err}
					})
				}
			}
			return m, tea.Batch(cmds...)
		}
		if event.Kind == tui.EventAssistantDelta {
			return m, tea.Batch(renderCmd, m.watchEvent())
		}
		if event.Kind == tui.EventActivityCompleted && event.Activity != nil {
			switch event.Activity.Tool {
			case "write_file", "edit_file", "notebook_edit", "apply_patch":
				return m, tea.Batch(m.scheduleSymbolRefresh(), m.watchEvent())
			}
		}
		return m, m.watchEvent()
	case permissionRequestMsg:
		if msg.ConversationID == m.conversation && msg.TurnID != "" && msg.RequestID != "" {
			request := protocol.PermissionRequestNotification(msg)
			m.addPendingApproval(request)
			m.state = "awaiting_approval"
			m.emitTerminalNotification("Buddy", "Approval required: "+request.Tool)
		}
		return m, m.watchPermission()
	case permissionRespondedMsg:
		if msg.err != nil {
			m.errorText = msg.err.Error()
		} else if m.resolvePendingApproval(msg.requestID, msg.generation) {
			return m, m.syncConversation()
		} else {
			return m, m.syncConversation()
		}
		return m, nil
	case conversationGapMsg:
		m.client.ClearConversationEventGap()
		return m, m.syncConversation()
	case conversationEvictedMsg:
		if string(msg) != m.conversation {
			return m, m.watchEvent()
		}
		m.state = "restoring"
		return m, m.resumeEvictedConversation(m.nextResumeGeneration(), m.conversation, m.workerEpoch)
	case conversationResumeListMsg:
		if msg.generation == 0 || msg.generation != m.pickerGeneration {
			return m, nil
		}
		if msg.err != nil {
			m.errorText = msg.err.Error()
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
			return m, nil
		}
		m.workspaces = msg.workspaces
		if len(msg.workspaces) == 0 {
			m.errorText = "No saved conversations are available. Submit a prompt to start one."
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
			return m, nil
		}
		choices := make([]tui.Choice, len(msg.workspaces))
		for i, workspace := range msg.workspaces {
			choices[i] = tui.Choice{ID: workspace.WorkspaceDir, Label: workspace.WorkspaceDir}
		}
		_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerSnapshot, PickerKind: tui.PickerWorkspace, PickerGeneration: msg.generation, Choices: choices})
	case conversationListMsg:
		if msg.generation == 0 || msg.generation != m.pickerGeneration || m.ui.Picker != tui.PickerWorkspace {
			return m, nil
		}
		if msg.err != nil {
			m.errorText = msg.err.Error()
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
			return m, nil
		}
		m.conversations = msg.conversations
		if len(msg.conversations) == 0 {
			m.errorText = "No saved conversations in this project."
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
			return m, nil
		}
		choices := make([]tui.Choice, len(msg.conversations))
		for i, conversation := range msg.conversations {
			label := conversation.Task
			if strings.TrimSpace(conversation.Title) != "" {
				label = conversation.Title
			}
			if strings.TrimSpace(label) == "" {
				label = conversation.ConversationID
			} else {
				label += "  ·  " + conversation.ConversationID
			}
			choices[i] = tui.Choice{ID: conversation.ConversationID, Label: label, State: conversation.State}
		}
		_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerSnapshot, PickerKind: tui.PickerConversation, PickerGeneration: msg.generation, Choices: choices})
	case conversationResumedMsg:
		if (msg.resumeGeneration != 0 && msg.resumeGeneration != m.resumeGeneration) ||
			(msg.sourceConversationID != "" && msg.sourceConversationID != m.conversation) ||
			(msg.sourceWorkerEpoch != "" && msg.sourceWorkerEpoch != m.workerEpoch) ||
			(msg.pickerGeneration != 0 && (msg.pickerGeneration != m.pickerGeneration || m.ui.Picker != tui.PickerConversation)) {
			return m, nil
		}
		if msg.err != nil {
			m.errorText = msg.err.Error()
			if msg.pickerGeneration != 0 {
				_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
			}
			return m, nil
		}
		if msg.pickerGeneration != 0 {
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerClosed})
		}
		if msg.workspace != "" {
			m.workspace = msg.workspace
			m.startParams.WorkspaceDir = msg.workspace
		}
		if msg.databasePath != "" {
			m.databasePath = msg.databasePath
		}
		if msg.updateMCPConfig {
			m.startParams.MCPConfig = msg.mcpConfig
		}
		m.loadSync(msg.result)
		return m, tea.Batch(m.loadGitBranch(), m.watchEvent(), m.watchPermission(), m.watchAskUser())
	case conversationSyncMsg:
		if msg.fromWorkerEpoch != "" && msg.fromWorkerEpoch != m.workerEpoch {
			return m, nil
		}
		if msg.err != nil {
			m.errorText = msg.err.Error()
		} else {
			if msg.result != nil && msg.result.ConversationID != m.conversation {
				return m, nil
			}
			// The daemon can publish a permission request while reading the
			// transcript. An older snapshot must not erase that live prompt.
			if msg.approvalVersion != m.approvalGeneration {
				return m, m.syncConversation()
			}
			m.loadSync(msg.result)
			return m, m.watchEvent()
		}
	case outputPageMsg:
		if msg.generation != m.inspectionGeneration || !m.ui.HasInspection() || msg.ref != m.ui.InspectionRef() || m.ui.InspectionKind() != tui.InspectionOutput {
			return m, nil
		}
		m.outputLoading = false
		if msg.err != nil {
			m.errorText = msg.err.Error()
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventInspectionFailure, InspectionGeneration: msg.generation, InspectionError: msg.err.Error()})
			return m, nil
		}
		pageIndex := indexInt64(m.outputPageStarts, msg.start)
		m.outputPageIndex = pageIndex
		var page *tui.OutputPage
		if msg.result != nil {
			page = &tui.OutputPage{Data: msg.result.Data, Offset: msg.start, TotalBytes: msg.result.TotalBytes, NextOffset: msg.result.NextOffset, HasMore: msg.result.HasMore, Truncated: msg.result.Truncated}
		}
		_, _ = m.ui.Update(tui.Event{Kind: tui.EventOutputPage, InspectionGeneration: msg.generation, OutputPage: page})
		return m, nil
	case diffInspectMsg:
		if msg.generation != m.inspectionGeneration || !m.ui.HasInspection() || m.ui.InspectionKind() != tui.InspectionDiff {
			return m, nil
		}
		if msg.err != nil {
			m.errorText = msg.err.Error()
			_, _ = m.ui.Update(tui.Event{Kind: tui.EventInspectionFailure, InspectionGeneration: msg.generation, InspectionError: msg.err.Error()})
			return m, nil
		}
		_, _ = m.ui.Update(tui.Event{Kind: tui.EventDiffResult, InspectionGeneration: msg.generation, DiffView: toTUIDiffView(msg.result)})
		return m, nil
	case tea.KeyPressMsg:
		if !m.copyNoticeUntil.IsZero() && time.Now().After(m.copyNoticeUntil) {
			m.lastTranscriptSelection = ""
			m.copyNoticeUntil = time.Time{}
		}
		copySelection := msg.String() == "ctrl+c" || msg.Code == 'c' && msg.Mod&(tea.ModCtrl|tea.ModSuper|tea.ModMeta) != 0
		if !copySelection {
			m.ui.ClearTranscriptSelection()
			if m.copyNoticeUntil.IsZero() || time.Now().After(m.copyNoticeUntil) {
				m.lastTranscriptSelection = ""
			}
		}
		if msg.String() == "ctrl+c" || msg.Code == 'c' && msg.Mod&tea.ModCtrl != 0 {
			selected := m.ui.SelectedText()
			if selected == "" {
				selected = m.lastTranscriptSelection
			}
			if selected != "" {
				m.ui.ClearTranscriptSelection()
				m.lastTranscriptSelection = ""
				m.noticeText = "Copied selection."
				m.copyNoticeUntil = time.Now().Add(2 * time.Second)
				return m, tea.SetClipboard(selected)
			}
			if msg.String() == "ctrl+c" || msg.Mod&tea.ModCtrl != 0 {
				m.ui.ClearTranscriptSelection()
				m.lastTranscriptSelection = ""
				return m, tea.Quit
			}
			m.lastTranscriptSelection = ""
			return m, tea.Quit
		}
		if msg.Code == 'c' && msg.Mod&(tea.ModCtrl|tea.ModSuper|tea.ModMeta) != 0 {
			selected := m.ui.SelectedText()
			if selected == "" {
				selected = m.lastTranscriptSelection
			}
			if selected != "" {
				m.ui.ClearTranscriptSelection()
				m.lastTranscriptSelection = ""
				m.noticeText = "Copied selection."
				m.copyNoticeUntil = time.Now().Add(2 * time.Second)
				return m, tea.SetClipboard(selected)
			}
		}
		if msg.String() == "alt+c" {
			return m, m.copyLatestResponse()
		}
		if m.hasPendingApproval() {
			_, cmd := m.ui.Update(msg)
			return m, cmd
		}
		if m.ui.HasPicker() {
			_, cmd := m.ui.Update(msg)
			return m, cmd
		}
		if m.ui.HasInspection() {
			_, cmd := m.ui.Update(msg)
			return m, cmd
		}
		if msg.String() == "esc" && (m.ui.HasActiveOverlay() || m.ui.Composer.VimConsumesEsc()) {
			_, cmd := m.ui.Update(msg)
			return m, cmd
		}
		if msg.String() == "esc" && m.ui.Composer.CompletionKind() == "" {
			if m.editingSubmissionID != "" {
				m.editingSubmissionID = ""
				m.ui.Composer.SetValue(m.queuedEditDraft, m.ui.Width, m.ui.Height)
				m.queuedEditDraft = ""
				m.noticeText = "Canceled editing pending prompt."
				return m, nil
			}
			if m.startPending {
				m.interruptOnStart = true
				return m, nil
			}
			if m.state == "running" {
				return m, m.interruptTurn()
			}
			if strings.TrimSpace(m.ui.Composer.Editor.Value()) == "" {
				now := time.Now()
				if !m.lastEscAt.IsZero() && now.Sub(m.lastEscAt) <= 600*time.Millisecond {
					m.lastEscAt = time.Time{}
					return m, m.openRewindPicker(protocol.RewindModeCodeAndConversation)
				}
				m.lastEscAt = now
				m.noticeText = "Press Esc again to rewind to a checkpoint."
				return m, nil
			}
		}
		m.ui.HasQueuedPrompts = len(m.queuedPromptOrder) > 0 || len(m.queued)+len(m.steers) > 0
		_, cmd := m.ui.Update(msg)
		return m, cmd
	case tea.PasteMsg:
		_, cmd := m.ui.Update(msg)
		return m, cmd
	}
	_, cmd := m.ui.Update(msg)
	return m, cmd
}

func (m *conversationTUI) handlePromptInput(input string) tea.Cmd {
	text := strings.TrimSpace(input)
	if text == "" {
		return nil
	}
	m.errorText = ""
	m.noticeText = ""
	if err := m.ui.Composer.AddHistory(text); err != nil {
		m.errorText = fmt.Sprintf("save prompt history: %v", err)
	}
	if text == "/resume" || text == "/sessions" {
		return m.listWorkspaces(m.nextPickerGeneration())
	}
	m.pickerGeneration++
	if strings.HasPrefix(text, "!") {
		shellCmd := strings.TrimSpace(strings.TrimPrefix(text, "!"))
		if shellCmd == "" {
			m.errorText = "Usage: !<command>"
			return nil
		}
		return m.runInlineShell(shellCmd)
	}
	if text == "/theme" || strings.HasPrefix(text, "/theme ") {
		name := strings.TrimSpace(strings.TrimPrefix(text, "/theme"))
		if name == "" {
			return m.openThemePicker()
		}
		return m.applyThemeChoice(name)
	}
	if text == "/plan" {
		nextPlan := !m.planMode
		if m.conversation != "" {
			if setter, ok := m.client.(conversationConfigSetter); ok {
				convID := m.conversation
				return func() tea.Msg {
					res, err := setter.SetConversationConfig(protocol.ConversationSetConfigParams{
						ConversationID: convID,
						PlanMode:       &nextPlan,
					})
					return conversationConfigUpdatedMsg{result: res, kind: "plan", err: err}
				}
			}
		}
		m.planMode = nextPlan
		if m.planMode {
			m.noticeText = "Plan mode enabled (read-only indicator)."
			m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Body: "Plan mode ON — footer shows plan indicator.", CreatedAt: time.Now()})
		} else {
			m.noticeText = "Plan mode disabled."
			m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Body: "Plan mode OFF.", CreatedAt: time.Now()})
		}
		return nil
	}
	if text == "/model" || strings.HasPrefix(text, "/model ") {
		target := strings.TrimSpace(strings.TrimPrefix(text, "/model"))
		if target == "" {
			return m.openModelPicker()
		}
		return m.applyModelChoice(target)
	}
	if text == "/effort" || strings.HasPrefix(text, "/effort ") {
		target := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(text, "/effort")))
		if target == "" {
			cur := m.reasoningEffort
			if cur == "" {
				cur = "default"
			}
			m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Effort", Body: fmt.Sprintf("Active reasoning effort: %s\nUse /effort <none|low|medium|high> to change.", cur), CreatedAt: time.Now()})
			return nil
		}
		switch target {
		case "none", "low", "medium", "high":
		default:
			m.errorText = fmt.Sprintf("Invalid effort %q. Use none, low, medium, or high.", target)
			return nil
		}
		if m.conversation != "" {
			if setter, ok := m.client.(conversationConfigSetter); ok {
				convID := m.conversation
				effortVal := target
				return func() tea.Msg {
					res, err := setter.SetConversationConfig(protocol.ConversationSetConfigParams{
						ConversationID:  convID,
						ReasoningEffort: &effortVal,
					})
					return conversationConfigUpdatedMsg{result: res, kind: "effort", err: err}
				}
			}
		}
		m.reasoningEffort = target
		effCopy := target
		m.startParams.ReasoningEffort = &effCopy
		m.noticeText = fmt.Sprintf("Reasoning effort set to %s.", target)
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Effort", Body: fmt.Sprintf("Reasoning effort set to %s (applies to new conversations).", target), CreatedAt: time.Now()})
		return nil
	}
	if text == "/usage" || text == "/cost" {
		mode := strings.TrimPrefix(text, "/")
		if m.conversation != "" {
			if reader, ok := m.client.(conversationContextReader); ok {
				convID := m.conversation
				return func() tea.Msg {
					res, err := reader.ConversationContext(protocol.ConversationContextParams{ConversationID: convID})
					return conversationContextMsg{result: res, mode: mode, err: err}
				}
			}
		}
		summary := formatUsageSummary(&protocol.ConversationContextResult{
			Model:            m.startParams.Model,
			EstimatedCostUSD: m.estimatedCostUSD,
			ReasoningEffort:  m.reasoningEffort,
		})
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Usage", Body: summary, CreatedAt: time.Now()})
		return nil
	}
	if text == "/export" || strings.HasPrefix(text, "/export ") {
		target := strings.TrimSpace(strings.TrimPrefix(text, "/export"))
		if target == "" {
			target = fmt.Sprintf("buddy-transcript-%s.md", time.Now().Format("20060102-150405"))
		}
		outPath, err := exportTranscriptMarkdown(m.workspace, target, m.ui.Transcript.Blocks)
		if err != nil {
			m.errorText = "Export failed: " + err.Error()
			return nil
		}
		m.noticeText = fmt.Sprintf("Exported transcript to %s", outPath)
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Export", Body: fmt.Sprintf("Transcript exported to %s", outPath), CreatedAt: time.Now()})
		return nil
	}
	if text == "/context" {
		if m.conversation != "" {
			if reader, ok := m.client.(conversationContextReader); ok {
				convID := m.conversation
				return func() tea.Msg {
					res, err := reader.ConversationContext(protocol.ConversationContextParams{ConversationID: convID})
					return conversationContextMsg{result: res, err: err}
				}
			}
		}
		used := m.estimatedContextTokens()
		limit := m.startParams.MaxContextTokens
		var userCount, assistantCount, toolCount, reasoningCount int
		for _, b := range m.ui.Transcript.Blocks {
			switch b.Kind {
			case BlockUserMessage:
				userCount++
			case BlockAssistantMessage:
				if b.Role == "reasoning" {
					reasoningCount++
				} else {
					assistantCount++
				}
			case BlockToolActivity, BlockSubagentActivity:
				toolCount++
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Model: %s\n", fallbackString(m.startParams.Model, "default"))
		fmt.Fprintf(&b, "Theme: %s\n", tui.ActiveTheme())
		fmt.Fprintf(&b, "Plan mode: %t\n", m.planMode)
		if limit > 0 {
			pct := min(100, max(0, used*100/limit))
			fmt.Fprintf(&b, "Context usage (est.): ~%d / %d tokens (%d%%)\n", used, limit, pct)
		} else {
			fmt.Fprintf(&b, "Context usage (est.): ~%d tokens (limit not configured)\n", used)
		}
		fmt.Fprintf(&b, "Transcript blocks: %d user · %d assistant · %d reasoning · %d tools", userCount, assistantCount, reasoningCount, toolCount)
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Context", Body: b.String(), CreatedAt: time.Now()})
		return nil
	}
	if text == "/fork" {
		if m.conversation == "" {
			m.errorText = "Start or resume a conversation before using /fork."
			return nil
		}
		forker, ok := m.client.(conversationForker)
		if !ok {
			m.errorText = "Conversation forking is not supported by this client."
			return nil
		}
		convID := m.conversation
		m.noticeText = "Forking conversation…"
		return func() tea.Msg {
			res, err := forker.ForkConversation(protocol.ConversationForkParams{ConversationID: convID})
			return conversationForkedMsg{result: res, err: err}
		}
	}
	if text == "/compact" || strings.HasPrefix(text, "/compact ") {
		instructions := strings.TrimSpace(strings.TrimPrefix(text, "/compact"))
		if m.conversation != "" {
			if compactor, ok := m.client.(conversationCompactor); ok {
				convID := m.conversation
				m.noticeText = "Compacting conversation history…"
				return func() tea.Msg {
					res, err := compactor.CompactConversation(protocol.ConversationCompactParams{
						ConversationID: convID,
						Instructions:   instructions,
					})
					return conversationCompactMsg{result: res, err: err}
				}
			}
		}
		m.noticeText = "Compaction requested."
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Body: "Context compaction notice: Buddy compacts history automatically when approaching the context limit.", CreatedAt: time.Now()})
		return nil
	}
	if text == "/vim" {
		next := !m.ui.Composer.VimMode()
		m.ui.Composer.SetVimMode(next)
		if next {
			m.noticeText = "Vim mode enabled (normal/insert)."
		} else {
			m.noticeText = "Vim mode disabled."
		}
		home := m.userHome
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home != "" {
			if err := tui.SaveVimModePreference(home, next); err != nil {
				m.errorText = fmt.Sprintf("Failed to save Vim mode preference: %v", err)
			}
		}
		return nil
	}
	if text == "/ps" {
		return m.openBGJobsPicker()
	}
	if text == "/new" {
		return m.startFreshConversation()
	}
	if text == "/archive" {
		if m.conversation == "" {
			m.errorText = "No active conversation to archive."
			return nil
		}
		lc, ok := m.client.(conversationLifecycleClient)
		if !ok {
			m.errorText = "Archiving conversations is not supported by this client."
			return nil
		}
		convID := m.conversation
		return func() tea.Msg {
			_, err := lc.ArchiveConversation(protocol.ConversationArchiveParams{ConversationID: convID})
			return conversationArchivedMsg{conversationID: convID, err: err}
		}
	}
	if text == "/delete" {
		if m.conversation == "" {
			m.errorText = "No active conversation to delete."
			return nil
		}
		lc, ok := m.client.(conversationLifecycleClient)
		if !ok {
			m.errorText = "Deleting conversations is not supported by this client."
			return nil
		}
		convID := m.conversation
		return func() tea.Msg {
			_, err := lc.DeleteConversation(protocol.ConversationDeleteParams{ConversationID: convID})
			return conversationDeletedMsg{conversationID: convID, err: err}
		}
	}
	if text == "/rewind" || strings.HasPrefix(text, "/rewind ") {
		arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(text, "/rewind")))
		mode := ""
		switch arg {
		case "":
			mode = ""
		case "both", protocol.RewindModeCodeAndConversation:
			mode = protocol.RewindModeCodeAndConversation
		case "code", protocol.RewindModeCodeOnly:
			mode = protocol.RewindModeCodeOnly
		case "chat", "conversation", protocol.RewindModeConversationOnly:
			mode = protocol.RewindModeConversationOnly
		default:
			m.errorText = fmt.Sprintf("Unknown rewind mode %q. Use code, chat, or both.", arg)
			return nil
		}
		return m.openRewindPicker(mode)
	}
	if text == "/status" {
		body := m.policyView().Status(strconv.QuoteToGraphic(m.startParams.Model), strconv.QuoteToGraphic(m.workspace), m.standalone)
		if m.outputIncomplete {
			body += "\nHistory: Some live activity may be missing from the saved transcript."
		}
		m.appendBlock(TranscriptBlock{Kind: BlockSystemStatus, Role: "system", Body: body, CreatedAt: time.Now()})
		return nil
	}
	if text == "/help" {
		m.ui.OpenHelpModal()
		return nil
	}
	if text == "/mcp" {
		return m.openMCPPicker()
	}
	if text == "/permissions" {
		return m.openPermissionsPicker()
	}
	if text == "/hooks" {
		return m.openHooksPicker()
	}
	if text == "/rename" || strings.HasPrefix(text, "/rename ") {
		title := strings.TrimSpace(strings.TrimPrefix(text, "/rename"))
		if title == "" {
			m.errorText = "Usage: /rename <title>"
			return nil
		}
		m.conversationTitle = title
		if m.conversation != "" {
			if renamer, ok := m.client.(conversationRenamer); ok {
				convID := m.conversation
				return func() tea.Msg {
					res, err := renamer.RenameConversation(protocol.ConversationRenameParams{ConversationID: convID, Title: title})
					return conversationRenamedMsg{result: res, err: err}
				}
			}
		}
		m.noticeText = "Renamed conversation to: " + title
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Rename", Body: "Conversation title set to: " + title, CreatedAt: time.Now()})
		return nil
	}
	if text == "/recap" {
		var userTurns, toolCalls int
		for _, b := range m.ui.Transcript.Blocks {
			if b.Kind == BlockUserMessage {
				userTurns++
			}
			if b.Kind == BlockToolActivity || b.Kind == BlockSubagentActivity {
				toolCalls++
			}
		}
		title := fallbackString(m.conversationTitle, fallbackString(m.conversation, "New conversation"))
		body := fmt.Sprintf("Conversation: %s\nWorkspace: %s (%s)\nModel: %s · Mode: %s\nTurns: %d user · %d tool calls\nEst. tokens: ~%d · Est. cost: $%.4f",
			title, filepath.Base(m.workspace), fallbackString(m.gitBranch, "detached"),
			fallbackString(m.startParams.Model, "default"), fallbackString(m.modeLabel(), "normal"),
			userTurns, toolCalls, m.estimatedContextTokens(), m.estimatedCostUSD)
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Recap", Body: body, CreatedAt: time.Now()})
		return nil
	}
	if text == "/side" || strings.HasPrefix(text, "/side ") || text == "/btw" || strings.HasPrefix(text, "/btw ") {
		q := ""
		if strings.HasPrefix(text, "/side") {
			q = strings.TrimSpace(strings.TrimPrefix(text, "/side"))
		} else {
			q = strings.TrimSpace(strings.TrimPrefix(text, "/btw"))
		}
		if q == "" {
			if strings.HasPrefix(text, "/side") {
				if m.ui.HasSideChat() {
					m.ui.CloseSideChat()
				} else {
					m.ui.OpenSideChat()
				}
				return nil
			}
			m.ui.OpenSideChat()
			return nil
		}
		m.ui.OpenSideChat()
		m.ui.AddSideChatMessage("user", q)
		m.ui.SetSideChatLoading(true)
		if m.conversation != "" {
			if sq, ok := m.client.(conversationSideQuestioner); ok {
				convID := m.conversation
				return func() tea.Msg {
					res, err := sq.SideQuestion(protocol.ConversationSideQuestionParams{ConversationID: convID, Question: q})
					return conversationSideQuestionMsg{question: q, result: res, err: err}
				}
			}
		}
		m.ui.AddSideChatMessage("assistant", "Side chat requires an active daemon conversation.")
		m.ui.SetSideChatLoading(false)
		return nil
	}
	if text == "/config" {
		return m.openConfigPicker()
	}
	if text == "/agents" {
		return m.openAgentsPicker()
	}
	if text == "/statusline" {
		return m.openStatuslinePicker()
	}
	if text == "/loop" || strings.HasPrefix(text, "/loop ") {
		args := strings.TrimSpace(strings.TrimPrefix(text, "/loop"))
		if args == "stop" {
			if m.loopCancel != nil {
				m.loopCancel()
				m.loopCancel = nil
			}
			m.loopPrompt = ""
			m.loopInterval = 0
			m.noticeText = "Stopped /loop."
			return nil
		}
		parts := strings.SplitN(args, " ", 2)
		if len(parts) < 2 {
			m.errorText = "Usage: /loop <interval> <prompt>  or  /loop stop"
			return nil
		}
		d, err := time.ParseDuration(parts[0])
		if err != nil || d < 5*time.Second {
			m.errorText = "Invalid interval (minimum 5s, e.g. 30s, 2m)."
			return nil
		}
		if m.loopCancel != nil {
			m.loopCancel()
		}
		_, cancel := context.WithCancel(context.Background())
		m.loopCancel = cancel
		m.loopInterval = d
		m.loopPrompt = strings.TrimSpace(parts[1])
		m.noticeText = fmt.Sprintf("Loop started (%s): %s", d, m.loopPrompt)
		prompt := m.loopPrompt
		return tea.Tick(d, func(time.Time) tea.Msg {
			return loopTickMsg{prompt: prompt, interval: d}
		})
	}
	if text == "/skills" {
		return m.openSkillsPicker()
	}
	if text == "/worktree" {
		return m.openWorktreePicker()
	}
	if text == "/doctor" {
		if custom, ok := m.customCommands["/doctor"]; ok {
			return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: ext.ExpandCommand(custom, ""), Mode: string(persistence.SubmissionQueue)})
		}
		var cfg *config.Config
		if m.configLoader != nil {
			if loaded, err := m.configLoader(); err == nil {
				cfg = loaded
			}
		}
		if cfg == nil {
			cfg = &config.Config{
				WorkspaceDir:     m.workspace,
				Model:            m.startParams.Model,
				BaseURL:          m.startParams.BaseURL,
				DBPath:           m.databasePath,
				MaxSteps:         m.startParams.MaxSteps,
				MaxContextTokens: m.startParams.MaxContextTokens,
				MaxOutputChars:   m.startParams.MaxOutputChars,
				WorkingTailSize:  m.startParams.WorkingTailSize,
				APIType:          m.startParams.APIType,
			}
			if m.startParams.APIKey != nil {
				cfg.APIKey = *m.startParams.APIKey
			}
			if m.startParams.ReasoningEffort != nil {
				cfg.ReasoningEffort = *m.startParams.ReasoningEffort
			}
		}
		ctx := m.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		report := RunDoctorReport(ctx, m.workspace, m.userHome, cfg)
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Doctor", Body: strings.TrimSpace(report.Format()), CreatedAt: time.Now()})
		return nil
	}
	if text == "/memory" {
		if custom, ok := m.customCommands["/memory"]; ok {
			return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: ext.ExpandCommand(custom, ""), Mode: string(persistence.SubmissionQueue)})
		}
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Header: "Memory", Body: formatMemorySummary(m.workspace), CreatedAt: time.Now()})
		return nil
	}
	if text == "/init" {
		if custom, ok := m.customCommands["/init"]; ok {
			return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: ext.ExpandCommand(custom, ""), Mode: string(persistence.SubmissionQueue)})
		}
		return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: initCommandPrompt, Mode: string(persistence.SubmissionQueue)})
	}
	if text == "/review" || strings.HasPrefix(text, "/review ") {
		base := strings.TrimSpace(strings.TrimPrefix(text, "/review"))
		if custom, ok := m.customCommands["/review"]; ok {
			return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: ext.ExpandCommand(custom, base), Mode: string(persistence.SubmissionQueue)})
		}
		return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: reviewCommandPrompt(base), Mode: string(persistence.SubmissionQueue)})
	}
	if text == "/diff" {
		if m.conversation == "" {
			m.errorText = "Start or resume a conversation before opening /diff."
			return nil
		}
		return m.inspectDiff()
	}
	if text == "/interrupt" {
		if m.conversation == "" {
			m.errorText = "No active conversation."
			return nil
		}
		return tui.EmitAction(tui.Action{Kind: tui.ActionInterruptTurn})
	}
	if text == "/copy" {
		formatted := formatTranscriptMarkdown(m.ui.Transcript.Blocks)
		m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Body: "Requested clipboard copy of full transcript.", CreatedAt: time.Now()})
		return tea.SetClipboard(formatted)
	}
	if text == "/copy-last" {
		return m.copyLatestResponse()
	}
	if text == "/quit" || text == "/exit" {
		return tea.Quit
	}
	if text == "/clear" {
		var retained []TranscriptBlock
		if m.ui.ActiveBlockID() != "" {
			for _, block := range m.ui.Transcript.Blocks {
				if block.ID == m.ui.ActiveBlockID() {
					retained = append(retained, block)
					break
				}
			}
			if len(retained) == 0 {
				m.ui.ClearActiveBlock()
			}
		}
		m.ui.Transcript.Replace(retained)
		m.ui.Transcript.ScrollOffset = 0
		m.ui.Todos = nil
		return nil
	}
	if strings.HasPrefix(text, "/steer ") {
		return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: strings.TrimSpace(strings.TrimPrefix(text, "/steer ")), Mode: string(persistence.SubmissionSteer)})
	}
	if strings.HasPrefix(text, "/queue ") {
		return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: strings.TrimSpace(strings.TrimPrefix(text, "/queue ")), Mode: string(persistence.SubmissionQueue)})
	}
	if strings.HasPrefix(text, "/") && len(m.customCommands) > 0 {
		if expanded, ok := expandChainedCommands(text, m.customCommands); ok {
			return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: expanded, Mode: string(persistence.SubmissionQueue)})
		}
	}
	return tui.EmitAction(tui.Action{Kind: tui.ActionSubmitPrompt, Prompt: text, Mode: string(persistence.SubmissionQueue)})
}

func expandChainedCommands(text string, customCommands map[string]ext.CustomCommand) (string, bool) {
	rest := strings.TrimSpace(text)
	var matched []ext.CustomCommand
	for strings.HasPrefix(rest, "/") {
		token := rest
		after := ""
		if idx := strings.IndexAny(rest, " \t\n"); idx != -1 {
			token = rest[:idx]
			after = strings.TrimSpace(rest[idx+1:])
		}
		custom, ok := customCommands[token]
		if !ok {
			break
		}
		matched = append(matched, custom)
		rest = after
	}
	if len(matched) == 0 {
		return "", false
	}
	if len(matched) == 1 {
		return ext.ExpandCommand(matched[0], rest), true
	}
	parts := make([]string, 0, len(matched))
	for i, cmd := range matched {
		args := ""
		if i == len(matched)-1 {
			args = rest
		}
		parts = append(parts, ext.ExpandCommand(cmd, args))
	}
	return strings.Join(parts, "\n\n"), true
}

func (m *conversationTUI) copyLatestResponse() tea.Cmd {
	for i := len(m.ui.Transcript.Blocks) - 1; i >= 0; i-- {
		block := m.ui.Transcript.Blocks[i]
		if block.Kind == BlockAssistantMessage && block.Role != "reasoning" && !block.Streaming && strings.TrimSpace(block.Body) != "" {
			m.noticeText = "Requested clipboard copy of latest response."
			return tea.SetClipboard(block.Body)
		}
	}
	m.noticeText = "No completed response to copy yet."
	return nil
}

func formatMemorySummary(workspace string) string {
	var b strings.Builder
	b.WriteString("Memory files:\n")
	for _, name := range []string{"SOUL.md", "USER.md", "MEMORY.md"} {
		info, err := os.Stat(filepath.Join(workspace, name))
		if err == nil && !info.IsDir() {
			fmt.Fprintf(&b, "  ✓ %s (%d bytes)\n", name, info.Size())
		} else {
			fmt.Fprintf(&b, "  · %s (not present)\n", name)
		}
	}

	mgr := memory.NewManager(workspace)
	b.WriteString("\nInstructions hierarchy (AGENTS.md / CLAUDE.md):\n")
	instructions, err := mgr.LoadInstructions()
	if err != nil {
		fmt.Fprintf(&b, "  ! error: %v\n", err)
	} else if len(instructions) == 0 {
		b.WriteString("  (none)\n")
	} else {
		for _, inst := range instructions {
			suffix := ""
			if inst.Truncated {
				suffix = " (truncated)"
			}
			fmt.Fprintf(&b, "  ✓ %s (%d bytes)%s\n", inst.Path, len(inst.Content), suffix)
		}
	}

	b.WriteString("\nSkills:\n")
	skills, err := mgr.ListSkills()
	if err != nil {
		fmt.Fprintf(&b, "  ! error: %v\n", err)
	} else if len(skills) == 0 {
		b.WriteString("  (none)\n")
	} else {
		for _, sk := range skills {
			if sk.Description != "" {
				fmt.Fprintf(&b, "  - %s: %s\n", sk.Name, sk.Description)
			} else {
				fmt.Fprintf(&b, "  - %s\n", sk.Name)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

const initCommandPrompt = "Inspect this workspace using repo_map, directory listings, and key build/test/config files (such as go.mod, package.json, Makefile, README.md, and existing AGENTS.md if present). Then write or update a concise, accurate AGENTS.md at the workspace root documenting the repository layout, build/test commands, architecture conventions, and key guidelines for coding agents."

func reviewCommandPrompt(base string) string {
	if base != "" {
		return fmt.Sprintf("Perform a focused code review of `git diff %s...HEAD` in this workspace. Inspect the changed files in context as needed and report real bugs, security or race-condition issues, regressions, and missing tests with `file:line` citations, ordered by severity.", base)
	}
	return "Perform a focused code review of uncommitted changes (`git status` and `git diff`, plus `git diff --cached`) in this workspace. Inspect the changed files in context as needed and report real bugs, security or race-condition issues, regressions, and missing tests with `file:line` citations, ordered by severity."
}

func openExternalLink(raw string) tea.Cmd {
	parsed, err := url.Parse(raw)
	scheme := ""
	if parsed != nil {
		scheme = strings.ToLower(parsed.Scheme)
	}
	if err != nil || parsed.User != nil || (scheme != "http" && scheme != "https" && scheme != "file") ||
		((scheme == "http" || scheme == "https") && parsed.Hostname() == "") ||
		(scheme == "file" && parsed.Host != "" && parsed.Host != "localhost") {
		return func() tea.Msg { return linkOpenedMsg{url: raw, err: fmt.Errorf("unsupported link")} }
	}
	if scheme == "file" {
		editor := strings.TrimSpace(os.Getenv("VISUAL"))
		if editor == "" {
			editor = strings.TrimSpace(os.Getenv("EDITOR"))
		}
		if editor != "" {
			line := 0
			if strings.HasPrefix(parsed.Fragment, "L") {
				if n, parseErr := strconv.Atoi(strings.TrimPrefix(parsed.Fragment, "L")); parseErr == nil && n > 0 {
					line = n
				}
			}
			parts := strings.Fields(editor)
			bin := parts[0]
			baseArgs := parts[1:]
			base := strings.ToLower(filepath.Base(bin))
			filePath := parsed.Path
			switch base {
			case "code", "code-insiders", "cursor", "windsurf":
				target := filePath
				if line > 0 {
					target = fmt.Sprintf("%s:%d", filePath, line)
				}
				args := append(baseArgs, "-g", target)
				return func() tea.Msg {
					cmd := exec.Command(bin, args...)
					if err := cmd.Start(); err != nil {
						return linkOpenedMsg{url: raw, err: err}
					}
					go func() { _ = cmd.Wait() }()
					return linkOpenedMsg{url: raw}
				}
			case "zed", "subl":
				target := filePath
				if line > 0 {
					target = fmt.Sprintf("%s:%d", filePath, line)
				}
				args := append(baseArgs, target)
				return func() tea.Msg {
					cmd := exec.Command(bin, args...)
					if err := cmd.Start(); err != nil {
						return linkOpenedMsg{url: raw, err: err}
					}
					go func() { _ = cmd.Wait() }()
					return linkOpenedMsg{url: raw}
				}
			default:
				args := append([]string(nil), baseArgs...)
				if line > 0 {
					args = append(args, fmt.Sprintf("+%d", line))
				}
				args = append(args, filePath)
				cmd := exec.Command(bin, args...)
				return tea.ExecProcess(cmd, func(err error) tea.Msg {
					return linkOpenedMsg{url: raw, err: err}
				})
			}
		}
	}
	var command string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		command, args = "open", []string{"--", raw}
	case "windows":
		command, args = "rundll32", []string{"url.dll,FileProtocolHandler", raw}
	default:
		command, args = "xdg-open", []string{raw}
	}
	return func() tea.Msg {
		cmd := exec.Command(command, args...)
		if err := cmd.Start(); err != nil {
			return linkOpenedMsg{url: raw, err: err}
		}
		go func() { _ = cmd.Wait() }()
		return linkOpenedMsg{url: raw}
	}
}

func (m *conversationTUI) View() tea.View {
	m.ensureUIModel()
	width, height := max(1, m.ui.Width), max(1, m.ui.Height)
	emergency := width < 40 || height < 12
	standard := width >= 80 && height >= 24
	m.ui.State = m.state
	if m.startPending {
		m.ui.State = "running"
	}
	footer := m.renderBottom(emergency, standard)
	status := "Connected"
	if m.standalone {
		status = "Standalone"
	}
	if m.errorText != "" {
		status = "Needs attention"
	}
	var header []string
	if len(m.ui.Transcript.Blocks) > 0 {
		header = tui.RenderHeader(tui.Header{
			Width:     width,
			Workspace: filepath.Base(m.workspace),
			GitBranch: m.gitBranch,
			Model:     m.startParams.Model,
			PlanMode:  m.planMode,
			Mode:      m.modeLabel(),
			State:     m.ui.State,
			Standard:  false,
		})
	}
	m.ui.SetScreenContent(tui.ScreenContent{Header: header, Footer: footer, WelcomeStatus: status, Version: tui.BuildVersion()})
	return m.ui.View()
}

func (m *conversationTUI) policyView() tui.PolicyView {
	p := m.startParams.Policy.Defaults()
	return tui.PolicyView{Sandbox: p.Sandbox, Approval: p.Approval, Network: p.Network, RestrictedShell: m.restrictedShell}
}

func (m *conversationTUI) renderBottom(emergency, standard bool) []string {
	queued, steering := len(m.queued), len(m.steers)
	for _, submission := range m.pendingStart {
		if submission.mode == persistence.SubmissionSteer {
			steering++
		} else {
			queued++
		}
	}
	var approvalView, approvalKeys string
	if m.hasPendingApproval() {
		approvalKeys = m.ui.ApprovalActionRow()
		modalHeight := min(max(2, m.ui.Height/2), max(2, m.ui.Height))
		approvalView = m.ui.ApprovalView(modalHeight)
	}
	composer := m.renderTextarea()
	var renderedError string
	if m.errorText != "" {
		renderedError = errStyle.Render(terminalText(m.errorText))
	}
	return tui.RenderFooter(tui.Footer{
		Policy: m.policyView(), ShimmerPhase: m.shimmerPhase, ElapsedSeconds: m.shimmerPhase * 60 / 1000,
		Width: m.ui.Width, Height: m.ui.Height, Emergency: emergency, Standard: standard,
		PendingApproval: m.hasPendingApproval(), ApprovalView: approvalView, ApprovalKeys: approvalKeys,
		Queued: queued, Steering: steering, Error: renderedError, Notice: terminalText(m.noticeText),
		HasError: m.errorText != "", Completion: m.completionLines(), Composer: composer,
		State: m.state, StatusText: terminalText(m.errorText), Model: terminalText(m.startParams.Model), Workspace: terminalText(m.workspace),
		ContextTokensUsed: m.estimatedContextTokens(), ContextTokensLimit: m.startParams.MaxContextTokens, PlanMode: m.planMode,
		ReasoningEffort: m.reasoningEffort, CostUSD: m.estimatedCostUSD, TokensPerSec: m.tokensPerSec,
		Todos: m.ui.Todos, Statusline: &m.statuslineConfig,
	})
}

const (
	inlineShellTimeout  = 30 * time.Second
	inlineShellMaxBytes = 16 * 1024
)

type cappedBuffer struct {
	mu        sync.Mutex
	maxBytes  int
	data      []byte
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.maxBytes - len(b.data)
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		b.data = append(b.data, p[:remaining]...)
		b.truncated = true
	} else {
		b.data = append(b.data, p...)
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := string(b.data)
	if b.truncated {
		text += "\n… (output truncated at 16 KiB)"
	}
	return text
}

func (m *conversationTUI) runInlineShell(command string) tea.Cmd {
	blockID := newConversationID("shell")
	workspace := m.workspace
	startedAt := time.Now()
	m.appendBlock(TranscriptBlock{
		ID:        blockID,
		Kind:      BlockToolActivity,
		Role:      "tool",
		Header:    "Running !" + command,
		CreatedAt: startedAt,
		Activity:  &tui.Activity{Tool: "shell", Summary: command, StartedAt: startedAt},
	})
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, inlineShellTimeout)
		defer cancel()
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(ctx, "cmd", "/C", command)
		} else {
			cmd = exec.CommandContext(ctx, "sh", "-c", command)
		}
		if workspace != "" {
			cmd.Dir = workspace
		}
		cmd.Env = execenv.Filter(os.Environ())
		cmd.WaitDelay = 500 * time.Millisecond
		buf := &cappedBuffer{maxBytes: inlineShellMaxBytes}
		cmd.Stdout = buf
		cmd.Stderr = buf
		err := cmd.Run()
		elapsed := time.Since(startedAt)
		exitCode := 0
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				exitCode = exitErr.ExitCode()
				err = nil
			} else {
				exitCode = -1
			}
		}
		return shellCommandResultMsg{
			blockID:  blockID,
			command:  command,
			output:   strings.TrimRight(buf.String(), "\n"),
			exitCode: exitCode,
			elapsed:  elapsed,
			err:      err,
		}
	}
}

func (m *conversationTUI) handleShellCommandResult(msg shellCommandResultMsg) tea.Cmd {
	body := msg.output
	if msg.err != nil {
		if body != "" {
			body += "\n"
		}
		body += "error: " + msg.err.Error()
	}
	exitCode := msg.exitCode
	mark := "Done"
	if exitCode != 0 {
		mark = "Failed"
	}
	if idx := m.ui.Transcript.Index(msg.blockID); idx >= 0 {
		m.ui.Transcript.Update(idx, func(block *TranscriptBlock) {
			block.Header = fmt.Sprintf("%s !%s", mark, msg.command)
			block.Body = body
			block.Completed = true
			block.Collapsed = len(body) > 1200
			if block.Activity != nil {
				block.Activity.Elapsed = msg.elapsed
				block.Activity.ExitCode = &exitCode
			}
		}, m.ui.Width)
	}
	if m.conversation != "" {
		if injector, ok := m.client.(conversationNoteInjector); ok {
			convID := m.conversation
			note := fmt.Sprintf("[Local shell !%s (exit %d)]\n%s", msg.command, exitCode, body)
			return func() tea.Msg {
				_, err := injector.InjectConversationNote(protocol.ConversationInjectNoteParams{
					ConversationID: convID,
					Note:           note,
				})
				return conversationNoteInjectedMsg{err: err}
			}
		}
	}
	return nil
}

func (m *conversationTUI) openRewindPicker(mode string) tea.Cmd {
	if m.conversation == "" {
		m.errorText = "Start or resume a conversation before using /rewind."
		return nil
	}
	cp, ok := m.client.(conversationCheckpointer)
	if !ok {
		m.errorText = "Checkpoints and /rewind are not supported by this client."
		return nil
	}
	generation := m.nextPickerGeneration()
	convID := m.conversation
	return func() tea.Msg {
		res, err := cp.ListConversationCheckpoints(protocol.ConversationCheckpointsParams{ConversationID: convID})
		var list []protocol.ConversationCheckpoint
		if res != nil {
			list = res.Checkpoints
		}
		return conversationCheckpointsMsg{generation: generation, mode: mode, checkpoints: list, err: err}
	}
}

func (m *conversationTUI) rewindToCheckpoint(checkpointID, mode string) tea.Cmd {
	cp, ok := m.client.(conversationCheckpointer)
	if !ok {
		m.errorText = "Checkpoints and /rewind are not supported by this client."
		return nil
	}
	convID := m.conversation
	return func() tea.Msg {
		res, err := cp.RewindConversation(protocol.ConversationRewindParams{
			ConversationID: convID,
			CheckpointID:   checkpointID,
			Mode:           mode,
		})
		return conversationRewoundMsg{result: res, err: err}
	}
}

func (m *conversationTUI) estimatedContextTokens() int {
	m.ensureUIModel()
	chars := 0
	for _, b := range m.ui.Transcript.Blocks {
		chars += len(b.Body)
	}
	chars += len(m.ui.StreamingText())
	return chars / 4
}

func fallbackString(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

func (m *conversationTUI) completionLines() []string {
	return m.ui.Composer.CompletionView(m.completionRows())
}

func (m *conversationTUI) start(prompt string) tea.Cmd {
	images, attachedNames := m.collectSubmitImages(prompt)
	if len(attachedNames) > 0 {
		m.noticeText = "Attached image: " + strings.Join(attachedNames, ", ")
	}
	params := m.startParams
	params.StartID, params.SubmissionID = newConversationID("start"), newConversationID("submission")
	params.Prompt = prompt
	params.Images = images
	m.turnStartedAt = time.Now()
	return func() tea.Msg {
		result, err := m.client.StartConversation(params)
		if err != nil {
			return conversationStartedMsg{err: err}
		}
		return conversationStartedMsg{result: result}
	}
}

func (m *conversationTUI) loadGitBranch() tea.Cmd {
	workspace := m.workspace
	return func() tea.Msg {
		ctx := m.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		branch, err := exec.CommandContext(ctx, "git", "-C", workspace, "branch", "--show-current").Output()
		if err != nil {
			return gitBranchMsg{workspace: workspace}
		}
		return gitBranchMsg{workspace: workspace, branch: strings.TrimSpace(string(branch))}
	}
}

func (m *conversationTUI) readOutputPage(ref string, offset int64, generation uint64) tea.Cmd {
	conversationID := m.conversation
	return func() tea.Msg {
		result, err := m.client.ReadOutput(protocol.OutputReadParams{ConversationID: conversationID, OutputRef: ref, Offset: offset})
		return outputPageMsg{generation: generation, ref: ref, start: offset, result: result, err: err}
	}
}

func (m *conversationTUI) changeOutputPage(delta int) tea.Cmd {
	if m.outputLoading || len(m.outputPageStarts) == 0 {
		return nil
	}
	index := m.outputPageIndex + delta
	if index < 0 {
		return nil
	}
	if index < len(m.outputPageStarts) {
		m.outputLoading = true
		_, _ = m.ui.Update(tui.Event{Kind: tui.EventInspectionPageLoading, InspectionGeneration: m.inspectionGeneration})
		return m.readOutputPage(m.ui.InspectionRef(), m.outputPageStarts[index], m.inspectionGeneration)
	}
	page := m.ui.CurrentOutputPage()
	if delta > 0 && page != nil && page.HasMore {
		offset := page.NextOffset
		m.outputPageStarts = append(m.outputPageStarts, offset)
		m.outputLoading = true
		_, _ = m.ui.Update(tui.Event{Kind: tui.EventInspectionPageLoading, InspectionGeneration: m.inspectionGeneration})
		return m.readOutputPage(m.ui.InspectionRef(), offset, m.inspectionGeneration)
	}
	return nil
}

func indexInt64(values []int64, value int64) int {
	for i, v := range values {
		if v == value {
			return i
		}
	}
	return 0
}

func (m *conversationTUI) inspectDiff() tea.Cmd {
	m.ensureUIModel()
	conversationID := m.conversation
	m.inspectionGeneration++
	generation := m.inspectionGeneration
	_, _ = m.ui.Update(tui.Event{Kind: tui.EventInspectionStart, InspectionKind: tui.InspectionDiff, InspectionGeneration: generation})
	return func() tea.Msg {
		result, err := m.client.InspectDiff(protocol.DiffInspectParams{ConversationID: conversationID})
		return diffInspectMsg{generation: generation, result: result, err: err}
	}
}

func toTUIDiffView(result *protocol.DiffInspectResult) *tui.DiffView {
	if result == nil {
		return &tui.DiffView{}
	}
	view := &tui.DiffView{Stats: tui.DiffStats{FilesChanged: result.Stats.FilesChanged, Additions: result.Stats.Additions, Deletions: result.Stats.Deletions}, Warning: result.Warning, OmittedPaths: result.OmittedPaths, Truncated: result.Truncated}
	view.Files = make([]tui.DiffFile, len(result.Files))
	for i, file := range result.Files {
		view.Files[i] = tui.DiffFile{Path: file.Path, Diff: file.Diff, WasDirtyAtStart: file.WasDirtyAtStart, IsBuddyEdit: file.IsBuddyEdit, AttributionUnknown: file.AttributionUnknown, IsBinary: file.IsBinary, Truncated: file.Truncated}
	}
	return view
}

func (m *conversationTUI) submit(prompt string, mode persistence.SubmissionMode) tea.Cmd {
	if strings.TrimSpace(prompt) == "" {
		return nil
	}
	if m.conversation == "" {
		if m.startPending {
			m.pendingStart = append(m.pendingStart, pendingStartSubmission{prompt: prompt, mode: mode})
			return nil
		}
		m.state = "running"
		m.errorText = ""
		m.startPending = true
		return m.start(prompt)
	}
	if len(m.pendingStart) > 0 || m.pendingStartInFlight {
		m.state = "running"
		m.errorText = ""
		m.pendingStart = append(m.pendingStart, pendingStartSubmission{prompt: prompt, mode: mode})
		return m.submitNextPendingStart()
	}
	pastedCopy := append([]protocol.ImageAttachment(nil), m.pastedImages...)
	pastedNames := append([]string(nil), m.ui.Composer.AttachedImages...)
	images, attachedNames := m.collectSubmitImages(prompt)
	if len(attachedNames) > 0 {
		m.noticeText = "Attached image: " + strings.Join(attachedNames, ", ")
	}
	params := protocol.ConversationSubmitParams{
		ConversationID: m.conversation,
		SubmissionID:   newConversationID("submission"),
		Prompt:         prompt,
		Mode:           string(mode),
		Images:         images,
	}
	m.state = "running"
	m.errorText = ""
	if m.turnStartedAt.IsZero() {
		m.turnStartedAt = time.Now()
	}
	return func() tea.Msg {
		result, err := m.client.SubmitConversation(params)
		return conversationSubmittedMsg{
			result:       result,
			prompt:       prompt,
			mode:         mode,
			pastedImages: pastedCopy,
			pastedNames:  pastedNames,
			err:          err,
		}
	}
}

func (m *conversationTUI) interruptTurn() tea.Cmd {
	if m.conversation == "" {
		return func() tea.Msg { return errorMessage(fmt.Errorf("no active conversation")) }
	}
	return func() tea.Msg {
		result, err := m.client.SyncConversation(protocol.ConversationSyncParams{ConversationID: m.conversation, OmitTurns: true})
		if err != nil {
			return errorMessage(err)
		}
		if result.ActiveTurnID == "" {
			return errorMessage(fmt.Errorf("no active turn to interrupt"))
		}
		_, err = m.client.InterruptTurn(protocol.TurnInterruptParams{ConversationID: m.conversation, TurnID: result.ActiveTurnID})
		return errorMessage(err)
	}
}

func (m *conversationTUI) submitNextPendingStart() tea.Cmd {
	if m.conversation == "" || m.pendingStartInFlight || len(m.pendingStart) == 0 {
		return nil
	}
	submission := m.pendingStart[0]
	images, attachedNames := m.collectSubmitImages(submission.prompt)
	if len(attachedNames) > 0 {
		m.noticeText = "Attached image: " + strings.Join(attachedNames, ", ")
	}
	params := protocol.ConversationSubmitParams{
		ConversationID: m.conversation,
		SubmissionID:   newConversationID("submission"),
		Prompt:         submission.prompt,
		Mode:           string(submission.mode),
		Images:         images,
	}
	m.pendingStartInFlight = true
	return func() tea.Msg {
		result, err := m.client.SubmitConversation(params)
		return conversationSubmittedMsg{result: result, prompt: submission.prompt, mode: submission.mode, pendingStart: true, err: err}
	}
}

func (m *conversationTUI) watchEvent() tea.Cmd {
	return func() tea.Msg {
		select {
		case <-m.ctx.Done():
			return nil
		case event, ok := <-m.client.ConversationEvents():
			if !ok {
				return conversationSyncMsg{err: fmt.Errorf("conversation event stream closed")}
			}
			return conversationEventMsg(event)
		case <-m.client.ConversationEventGaps():
			return conversationGapMsg{}
		case conversationID := <-m.client.ConversationEvictions():
			return conversationEvictedMsg(conversationID)
		}
	}
}

func (m *conversationTUI) watchPermission() tea.Cmd {
	return func() tea.Msg {
		select {
		case <-m.ctx.Done():
			return nil
		case request, ok := <-m.client.PermissionRequests():
			if !ok {
				return nil
			}
			return permissionRequestMsg(request)
		}
	}
}

func (m *conversationTUI) watchAskUser() tea.Cmd {
	asker, ok := m.client.(askUserClient)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		select {
		case <-m.ctx.Done():
			return nil
		case request, ok := <-asker.AskUserRequests():
			if !ok {
				return nil
			}
			return askUserRequestMsg(request)
		}
	}
}

func (m *conversationTUI) hasPendingApproval() bool {
	return len(m.pendingApprovals) > 0
}

func (m *conversationTUI) activeApproval() *pendingApprovalRequest {
	if len(m.pendingApprovals) == 0 {
		return nil
	}
	return &m.pendingApprovals[0]
}

func (m *conversationTUI) approvalForGeneration(generation uint64) *pendingApprovalRequest {
	active := m.activeApproval()
	if active == nil || generation == 0 || active.generation != generation {
		return nil
	}
	return active
}

func (m *conversationTUI) addPendingApproval(request protocol.PermissionRequestNotification) {
	index := -1
	for i := range m.pendingApprovals {
		if m.pendingApprovals[i].request.RequestID == request.RequestID {
			index = i
			break
		}
	}
	var generation uint64
	if index >= 0 && m.pendingApprovals[index].request.ConversationID == request.ConversationID && m.pendingApprovals[index].request.TurnID == request.TurnID {
		m.pendingApprovals[index].request = request
	} else {
		m.approvalGeneration++
		generation = m.approvalGeneration
		pending := pendingApprovalRequest{request: request, generation: generation}
		if index >= 0 {
			m.pendingApprovals[index] = pending
		} else {
			m.pendingApprovals = append(m.pendingApprovals, pending)
		}
	}
	requests := make([]protocol.PermissionRequestNotification, len(m.pendingApprovals))
	for i := range m.pendingApprovals {
		requests[i] = m.pendingApprovals[i].request
	}
	m.setPendingApprovals(requests)
}

func (m *conversationTUI) resolvePendingApproval(requestID string, generation uint64) bool {
	index := -1
	for i, pending := range m.pendingApprovals {
		if pending.request.RequestID == requestID && pending.generation == generation {
			index = i
			continue
		}
	}
	if index < 0 {
		return false
	}
	m.approvalGeneration++
	copy(m.pendingApprovals[index:], m.pendingApprovals[index+1:])
	m.pendingApprovals = m.pendingApprovals[:len(m.pendingApprovals)-1]
	_, _ = m.ui.Update(tui.Event{Kind: tui.EventApprovalResolved, ApprovalGeneration: generation})
	if !m.hasPendingApproval() && !m.ui.TranscriptFocused {
		m.ui.Composer.Editor.Focus()
	}
	return true
}

func (m *conversationTUI) setPendingApprovals(requests []protocol.PermissionRequestNotification) {
	wasPending := m.hasPendingApproval()
	type approvalIdentity struct{ requestID, conversationID, turnID string }
	previous := make(map[approvalIdentity]uint64, len(m.pendingApprovals))
	for _, pending := range m.pendingApprovals {
		request := pending.request
		previous[approvalIdentity{request.RequestID, request.ConversationID, request.TurnID}] = pending.generation
	}
	next := make([]pendingApprovalRequest, 0, len(requests))
	visible := make([]tui.ApprovalRequest, 0, len(requests))
	for _, request := range requests {
		if request.RequestID == "" || request.ConversationID == "" || request.TurnID == "" {
			continue
		}
		generation := previous[approvalIdentity{request.RequestID, request.ConversationID, request.TurnID}]
		if generation == 0 {
			m.approvalGeneration++
			generation = m.approvalGeneration
		}
		next = append(next, pendingApprovalRequest{request: request, generation: generation})
		visible = append(visible, approvalViewRequest(request, generation))
	}
	m.pendingApprovals = next
	_, _ = m.ui.Update(tui.Event{Kind: tui.EventApprovalSnapshot, Approvals: visible})
	if m.hasPendingApproval() && !m.ui.TranscriptFocused {
		m.ui.Composer.Editor.Blur()
	} else if wasPending && !m.hasPendingApproval() && !m.ui.TranscriptFocused {
		m.ui.Composer.Editor.Focus()
	}
}

func (m *conversationTUI) respondPermission(request *pendingApprovalRequest, params protocol.PermissionRespondParams) tea.Cmd {
	if request == nil {
		return nil
	}
	requestID := request.request.RequestID
	generation := request.generation
	params.RequestID, params.ConversationID, params.TurnID = request.request.RequestID, request.request.ConversationID, request.request.TurnID
	return func() tea.Msg {
		err := m.client.RespondConversationPermissionParams(params)
		return permissionRespondedMsg{requestID: requestID, generation: generation, err: err}
	}
}

func (m *conversationTUI) syncConversation() tea.Cmd {
	id, epoch, version := m.conversation, m.workerEpoch, m.approvalGeneration
	return func() tea.Msg {
		result, err := readConversationSnapshot(m.client, id)
		return conversationSyncMsg{approvalVersion: version, result: result, fromWorkerEpoch: epoch, err: err}
	}
}

func (m *conversationTUI) updateQueuedPrompt(submissionID, prompt string) tea.Cmd {
	updater, ok := m.client.(queuedConversationUpdater)
	if !ok {
		m.errorText = "Queued prompt editing is not supported by this client."
		return nil
	}
	conversationID := m.conversation
	return func() tea.Msg {
		_, err := updater.UpdateQueuedConversation(protocol.ConversationUpdateQueuedParams{
			ConversationID: conversationID,
			SubmissionID:   submissionID,
			Prompt:         prompt,
		})
		return queuedPromptUpdatedMsg{submissionID: submissionID, prompt: prompt, err: err}
	}
}

func (m *conversationTUI) openQueuedPromptPicker() tea.Cmd {
	if len(m.queuedPromptOrder) == 0 {
		m.noticeText = "There are no pending prompts."
		return nil
	}
	choices := make([]tui.Choice, 0, len(m.queuedPromptOrder))
	for _, id := range m.queuedPromptOrder {
		prompt := m.queuedPrompts[id]
		status := m.queuedPromptStatuses[id]
		label := strings.ReplaceAll(strings.TrimSpace(prompt), "\n", " ")
		if label == "" {
			label = "(empty prompt)"
		}
		prefix := "Queued · "
		if status == string(persistence.SubmissionSteerPending) {
			prefix = "Steering · "
		}
		choices = append(choices, tui.Choice{ID: id, Label: ansi.Truncate(prefix+label, max(10, m.ui.Width-12), "…")})
	}
	generation := m.nextPickerGeneration()
	_, _ = m.ui.Update(tui.Event{Kind: tui.EventPickerSnapshot, PickerKind: tui.PickerQueuedPrompt, PickerGeneration: generation, Choices: choices})
	m.ui.Composer.Editor.Blur()
	m.noticeText = "Select a queued prompt to edit."
	return nil
}

func (m *conversationTUI) loadSync(result *protocol.ConversationSyncResult) {
	m.ensureUIModel()
	m.ui.ResetStreaming()
	if result == nil {
		m.setPendingApprovals(nil)
		return
	}
	cachedGroups := make(map[string]TranscriptBlock)
	cachedActivities := make(map[string][]TranscriptBlock)
	if m.conversation == result.ConversationID && m.workerEpoch == result.WorkerEpoch {
		parentActivities := make(map[string]struct{})
		for _, block := range m.ui.Transcript.Blocks {
			if block.Kind != BlockToolActivity || block.Activity == nil || block.Activity.ParentIdentity != "" {
				continue
			}
			parts := strings.SplitN(block.Activity.Identity, "\x00", 3)
			if len(parts) != 3 || parts[0] != block.TurnID || parts[2] == "" {
				continue
			}
			step, err := strconv.Atoi(parts[1])
			if err == nil && step == block.Step && step == block.Activity.Step {
				parentActivities[block.Activity.Identity] = struct{}{}
			}
		}
		for _, block := range m.ui.Transcript.Blocks {
			if block.Kind == BlockActivityGroup && block.Work == nil {
				cachedGroups[transcriptActivityKey(block.TurnID, block.Step)] = block
				continue
			}
			if block.Kind != BlockToolActivity && block.Kind != BlockSubagentActivity || block.Activity == nil {
				continue
			}
			parts := strings.SplitN(block.Activity.Identity, "\x00", 3)
			if len(parts) != 3 || parts[2] == "" {
				continue
			}
			step, err := strconv.Atoi(parts[1])
			if err != nil || step != block.Step || step != block.Activity.Step {
				continue
			}
			if block.Kind == BlockSubagentActivity {
				parent := strings.SplitN(block.Activity.ParentIdentity, "\x00", 3)
				if len(parent) != 3 || parent[0] != block.TurnID || parent[2] == "" {
					continue
				}
				parentStep, parentErr := strconv.Atoi(parent[1])
				if parentErr != nil {
					continue
				}
				if _, ok := parentActivities[block.Activity.ParentIdentity]; !ok {
					continue
				}
				key := transcriptActivityKey(parent[0], parentStep)
				cachedActivities[key] = append(cachedActivities[key], block)
				continue
			} else if parts[0] != block.TurnID || block.Activity.ParentIdentity != "" {
				continue
			}
			key := transcriptActivityKey(block.TurnID, block.Step)
			cachedActivities[key] = append(cachedActivities[key], block)
		}
	} else {
		m.ui.SelectedActivity = ""
		m.ui.Todos = nil
		m.inspectionGeneration++
		m.outputPageStarts, m.outputPageIndex, m.outputLoading = nil, 0, false
		_, _ = m.ui.Update(tui.Event{Kind: tui.EventInspectionClosed})
	}
	convChanged := m.conversation != "" && m.conversation != result.ConversationID
	m.conversation, m.state = result.ConversationID, result.State
	m.workerEpoch = result.WorkerEpoch
	if result.ExecutionBlocked != "" {
		m.errorText = "Execution is paused: " + result.ExecutionBlocked
	} else if strings.HasPrefix(m.errorText, "Execution is paused: ") {
		m.errorText = ""
	}
	m.setPendingApprovals(result.PendingApprovals)
	if len(result.PendingAskUsers) > 0 && m.pendingAskUser == nil {
		req := result.PendingAskUsers[0]
		m.pendingAskUser = &req
		m.ui.OpenAskUserModal(req.Question, req.Options, req.MultiSelect)
	}
	m.lastSequence = result.EventWatermark
	restoredBlocks := make([]TranscriptBlock, 0, len(result.Transcript))
	m.queued, m.steers = nil, nil
	m.queuedPrompts = make(map[string]string)
	m.queuedPromptOrder = nil
	m.queuedPromptStatuses = make(map[string]string)
	m.outputIncomplete = result.OutputIncomplete
	if convChanged || m.copyNoticeUntil.IsZero() || !time.Now().Before(m.copyNoticeUntil) {
		m.noticeText = ""
	}
	// Replace the canonical blocks together so recovery keeps the reading offset.
	usedActivitySteps := make(map[string]bool)
	for _, entry := range result.Transcript {
		createdAt, _ := time.Parse(time.RFC3339Nano, entry.CreatedAt)
		if createdAt.IsZero() {
			createdAt = time.Now()
		}
		if entry.Role == "user" {
			restoredBlocks = append(restoredBlocks, TranscriptBlock{
				ID:        newConversationID("block"),
				TurnID:    entry.TurnID,
				Kind:      BlockUserMessage,
				Role:      "user",
				Header:    "You",
				Body:      entry.Content,
				CreatedAt: createdAt,
			})
			if entry.Status == string(persistence.SubmissionQueued) {
				m.queued = append(m.queued, entry.Content)
				if entry.SubmissionID != "" {
					m.queuedPrompts[entry.SubmissionID] = entry.Content
					m.queuedPromptOrder = append(m.queuedPromptOrder, entry.SubmissionID)
					m.queuedPromptStatuses[entry.SubmissionID] = entry.Status
				}
			}
			if entry.Status == string(persistence.SubmissionSteerPending) {
				m.steers = append(m.steers, entry.Content)
				if entry.SubmissionID != "" {
					m.queuedPromptOrder = append(m.queuedPromptOrder, entry.SubmissionID)
					m.queuedPromptStatuses[entry.SubmissionID] = entry.Status
					m.queuedPrompts[entry.SubmissionID] = entry.Content
				}
			}
		}
		if entry.Role == "assistant" {
			if strings.TrimSpace(entry.Content) != "" {
				restoredBlocks = append(restoredBlocks, TranscriptBlock{
					ID:        newConversationID("block"),
					TurnID:    entry.TurnID,
					Kind:      BlockAssistantMessage,
					Role:      "assistant",
					Header:    "Buddy",
					Body:      entry.Content,
					CreatedAt: createdAt,
				})
			}
			key := transcriptActivityKey(entry.TurnID, entry.StepNumber)
			usedActivitySteps[key] = true
			restoredBlocks = append(restoredBlocks, mergeRestoredActivityBlocks(entry, cachedGroups[key], cachedActivities[key])...)
		}
	}
	for key, blocks := range cachedActivities {
		activeState := result.State == "running" || result.State == "awaiting_approval"
		if !usedActivitySteps[key] && activeState && result.ActiveTurnID != "" && strings.HasPrefix(key, result.ActiveTurnID+"\x00") {
			if group, ok := cachedGroups[key]; ok {
				restoredBlocks = append(restoredBlocks, group)
			}
			restoredBlocks = append(restoredBlocks, blocks...)
		}
	}
	if result.TargetTurn != nil && result.TargetTurn.Status == string(persistence.StatusInterrupted) {
		restoredBlocks = append(restoredBlocks, TranscriptBlock{
			ID: newConversationID("status"), Kind: BlockSystemStatus, Body: "Previous turn interrupted.", CreatedAt: time.Now(),
		})
	}
	_, _ = m.ui.Update(tui.Event{Kind: tui.EventSnapshot, Blocks: tui.FoldTurns(restoredBlocks, restoredTurnTimings(result.Turns))})
	m.syncUIRenderState()
}

func restoredTurnTimings(turns []protocol.ConversationTurnState) map[string]tui.TurnTiming {
	timings := make(map[string]tui.TurnTiming)
	for _, turn := range turns {
		if turn.TurnID == "" || turn.FinishedAt == "" {
			continue
		}
		startedAt, startErr := time.Parse(time.RFC3339Nano, turn.StartedAt)
		finishedAt, finishErr := time.Parse(time.RFC3339Nano, turn.FinishedAt)
		if startErr != nil || finishErr != nil {
			continue
		}
		timings[turn.TurnID] = tui.TurnTiming{
			StartedAt: startedAt, FinishedAt: finishedAt,
			Failed: turn.Status == string(persistence.StatusFailed) || turn.Status == string(persistence.StatusInterrupted),
		}
	}
	return timings
}

func transcriptActivityKey(turnID string, step int) string {
	return turnID + "\x00" + strconv.Itoa(step)
}

func restoredActivityBlocks(entry protocol.ConversationTranscriptEntry) []TranscriptBlock {
	if len(entry.Activities) == 0 && entry.ActivitiesOmitted == 0 {
		return nil
	}
	createdAt, _ := time.Parse(time.RFC3339Nano, entry.CreatedAt)
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	groupID := newConversationID("activity")
	blocks := []TranscriptBlock{{
		ID: groupID, TurnID: entry.TurnID, Step: entry.StepNumber,
		Kind: BlockActivityGroup, Header: "Tool activity", Collapsed: true,
		OmittedActivities: entry.ActivitiesOmitted, CreatedAt: createdAt,
	}}
	for _, item := range entry.Activities {
		identity := entry.TurnID + "\x00" + strconv.Itoa(entry.StepNumber) + "\x00" + item.ID
		if item.ID == "" {
			identity = newConversationID("activity-call")
		}
		activity := &tui.Activity{
			Identity: identity, Step: entry.StepNumber, Tool: item.Tool,
			Summary: item.Summary, OutputTruncated: item.OutputTruncated,
		}
		if item.ExitCode != 0 {
			code := item.ExitCode
			activity.ExitCode = &code
		}
		mark := "Done"
		if item.ExitCode != 0 {
			mark = "Failed"
		}
		blocks = append(blocks, TranscriptBlock{
			ID: newConversationID("activity-call"), TurnID: entry.TurnID, GroupID: groupID,
			Step: entry.StepNumber, Kind: BlockToolActivity, Role: "tool",
			Header: mark + " " + item.Tool, Body: item.Output, Collapsed: true,
			Completed: true, CreatedAt: createdAt, Activity: activity,
		})
	}
	return blocks
}

func mergeRestoredActivityBlocks(entry protocol.ConversationTranscriptEntry, cachedGroup TranscriptBlock, cached []TranscriptBlock) []TranscriptBlock {
	persisted := restoredActivityBlocks(entry)
	persistedIDs := make(map[string]struct{}, len(entry.Activities))
	for _, item := range entry.Activities {
		if item.ID != "" {
			persistedIDs[entry.TurnID+"\x00"+strconv.Itoa(entry.StepNumber)+"\x00"+item.ID] = struct{}{}
		}
	}
	live := make([]TranscriptBlock, 0, len(cached))
	for _, block := range cached {
		if block.Activity == nil || block.Activity.Identity == "" {
			continue
		}
		if _, persistedCall := persistedIDs[block.Activity.Identity]; !persistedCall {
			live = append(live, block)
		}
	}
	if len(persisted) == 0 && len(live) == 0 {
		return nil
	}
	var group TranscriptBlock
	if len(persisted) > 0 {
		group = persisted[0]
	}
	if cachedGroup.ID != "" {
		if group.ID == "" {
			group = cachedGroup
		} else {
			group.ID = cachedGroup.ID
			group.Collapsed = cachedGroup.Collapsed
			group.CreatedAt = cachedGroup.CreatedAt
			group.OmittedActivities = entry.ActivitiesOmitted
		}
	}
	if group.ID == "" {
		group = TranscriptBlock{ID: newConversationID("activity"), TurnID: entry.TurnID, Step: entry.StepNumber, Kind: BlockActivityGroup, Header: "Tool activity", Collapsed: true, CreatedAt: time.Now()}
	}
	blocks := []TranscriptBlock{group}
	if len(persisted) > 1 {
		for i := 1; i < len(persisted); i++ {
			persisted[i].GroupID = group.ID
			for _, cachedBlock := range cached {
				if persisted[i].Activity == nil || cachedBlock.Activity == nil || persisted[i].Activity.Identity != cachedBlock.Activity.Identity {
					continue
				}
				persisted[i].ID = cachedBlock.ID
				persisted[i].GroupID = group.ID
				persisted[i].Activity = cachedBlock.Activity
				persisted[i].Completed = cachedBlock.Completed
				persisted[i].Collapsed = cachedBlock.Collapsed
				persisted[i].Header = cachedBlock.Header
				break
			}
		}
		blocks = append(blocks, persisted[1:]...)
	}
	for _, block := range live {
		if block.Kind != BlockSubagentActivity {
			block.GroupID = group.ID
		}
		blocks = append(blocks, block)
	}
	return blocks
}

func (m *conversationTUI) renderTextarea() string {
	defer func() {
		_ = recover()
	}()
	return m.ui.Composer.Editor.View()
}

func (m *conversationTUI) viewportHeight() int {
	return max(0, m.ui.Height-m.viewportOverhead()-m.completionRows())
}

func (m *conversationTUI) viewportOverhead() int {
	width, height := max(1, m.ui.Width), max(1, m.ui.Height)
	emergency := width < 40 || height < 12
	standard := width >= 80 && height >= 24
	composerHeight := max(1, m.ui.Composer.Editor.Height())
	if standard && width >= 40 {
		composerHeight += 2
	}
	footerHeight := 0
	if !emergency {
		footerHeight = 1
	}
	hasStatus := m.state == "running" || m.startPending || m.state == "awaiting_approval" || m.state == "restoring" || m.state == "failed" || m.state == "completed" || m.errorText != ""
	if hasStatus && width >= 10 && height >= 3 {
		footerHeight += 2
	}
	overhead := footerHeight
	if len(m.ui.Transcript.Blocks) > 0 {
		overhead++
	}
	if m.hasPendingApproval() {
		if height <= 1 {
			return 1
		}
		modalHeight := min(max(2, height/2), max(2, height))
		return min(height, lipgloss.Height(m.ui.ApprovalView(modalHeight))+footerHeight)
	}
	overhead += composerHeight
	if len(m.ui.Todos) > 0 && !emergency && height >= 5 && width >= 20 {
		todoRows := 1 + min(len(m.ui.Todos), 4)
		if len(m.ui.Todos) > 4 {
			todoRows++
		}
		overhead += todoRows
	}
	if m.noticeText != "" {
		overhead++
	}
	if len(m.queued)+len(m.steers)+len(m.pendingStart) > 0 {
		overhead++
	}
	return overhead
}

func (m *conversationTUI) completionRows() int {
	if m.ui.Composer.CompletionKind() == "" {
		return 0
	}
	return min(8, min(m.ui.Composer.CompletionCount(), max(0, m.ui.Height-m.viewportOverhead()-4)))
}

func (m *conversationTUI) ensureUIModel() {
	if m.ui == nil {
		m.ui = tui.NewModel(tui.Header{Model: m.startParams.Model, Workspace: m.workspace})
	}
	if m.ui.Composer == nil {
		m.ui.Composer = tui.NewComposer(nil)
	}
	m.ui.Metadata.Model = m.startParams.Model
	m.ui.Metadata.Workspace = m.workspace
	m.ui.Metadata.GitBranch = m.gitBranch
	m.ui.State = m.state
}

func (m *conversationTUI) syncUIRenderState() {
	m.ensureUIModel()
	m.ui.Metadata.Model = m.startParams.Model
	m.ui.Metadata.Workspace = m.workspace
	m.ui.Metadata.GitBranch = m.gitBranch
	m.ui.State = m.state
	m.ui.Transcript.SetRenderState(m.ui.StreamingText(), m.ui.SelectedActivity, m.ui.TranscriptFocused)
	m.ui.HasQueuedPrompts = len(m.queuedPromptOrder) > 0 || len(m.queued)+len(m.steers) > 0
}

func (m *conversationTUI) clearCache() { m.ensureUIModel(); m.ui.Transcript.ClearCache() }

func (m *conversationTUI) appendBlock(block TranscriptBlock) {
	m.ensureUIModel()
	if block.ID == "" {
		block.ID = newConversationID("block")
	}
	m.setTranscriptRenderState()
	m.ui.Transcript.Append(block, m.ui.Width)
}

func (m *conversationTUI) getWrappedLines(block TranscriptBlock, width int) []string {
	m.ensureUIModel()
	m.setTranscriptRenderState()
	return m.ui.Transcript.WrappedLines(block, width)
}

func (m *conversationTUI) renderBlock(block TranscriptBlock, width int) (string, int) {
	m.ensureUIModel()
	m.setTranscriptRenderState()
	return tui.RenderBlock(block, m.ui.Transcript.Blocks, width, m.ui.StreamingText(), m.ui.SelectedActivity, m.ui.TranscriptFocused)
}

func (m *conversationTUI) setTranscriptRenderState() {
	m.ensureUIModel()
	m.ui.Transcript.SetRenderState(m.ui.StreamingText(), m.ui.SelectedActivity, m.ui.TranscriptFocused)
	m.ui.HasQueuedPrompts = len(m.queuedPromptOrder) > 0 || len(m.queued)+len(m.steers) > 0
}

func terminalText(value string) string {
	value = ansi.Strip(value)
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, value)
}

func tuiEventFromProtocol(msg protocol.SessionEventNotification) (tui.Event, bool) {
	event := tui.Event{TurnID: msg.TurnID, At: time.Now()}
	switch msg.Type {
	case string(agent.EventFinished):
		event.Kind = tui.EventTurnFinished
	case string(agent.EventError):
		event.Kind, event.Text = tui.EventFailure, msg.Content
	case string(agent.EventTextDelta):
		event.Kind, event.Text = tui.EventAssistantDelta, msg.Content
	case string(agent.EventToolCall):
		event.Kind, event.Activity = tui.EventActivityStarted, activityFromEvent(msg.Data, msg.TurnID)
	case string(agent.EventToolArgDelta):
		event.Kind, event.Activity, event.Text = tui.EventToolArgDelta, activityFromEvent(msg.Data, msg.TurnID), msg.Content
	case string(agent.EventToolResult):
		event.Kind, event.Activity, event.Text = tui.EventActivityCompleted, activityFromEvent(msg.Data, msg.TurnID), msg.Content
		if msg.Data != nil {
			if result, ok := msg.Data["tool_result"].(string); ok && result != "" {
				event.Text = result
			}
		}
	case string(agent.EventReasoningDelta):
		event.Kind, event.Text = tui.EventReasoningDelta, msg.Content
	case string(agent.EventReasoning):
		event.Kind, event.Text, event.Activity = tui.EventReasoning, msg.Content, activityFromEvent(msg.Data, msg.TurnID)
	case string(agent.EventTodoUpdate):
		var items []tui.TodoItem
		if err := json.Unmarshal([]byte(msg.Content), &items); err != nil {
			return tui.Event{}, false
		}
		event.Kind, event.Todos = tui.EventTodoUpdate, items
	case string(agent.EventTextComplete):
		event.Kind, event.Text, event.Activity = tui.EventAssistantComplete, msg.Content, activityFromEvent(msg.Data, msg.TurnID)
	case string(agent.EventCompactionStart):
		event.Kind, event.Text = tui.EventCompactionStatus, "Compacting conversation context…"
	default:
		return tui.Event{}, false
	}
	return event, true
}

func activityDataKey(data map[string]any) string {
	if data == nil {
		return ""
	}
	id, ok := data["activity_id"].(map[string]any)
	if !ok {
		return ""
	}
	return activityIdentityKey(id)
}

func activityFromEvent(data map[string]any, _ string) *tui.Activity {
	step := eventInt(data["step"])
	if step <= 0 {
		if id, ok := data["activity_id"].(map[string]any); ok {
			step = eventInt(id["step"])
		}
	}
	activity := &tui.Activity{Identity: activityDataKey(data), Step: step, StartedAt: time.Now()}
	if data == nil {
		return activity
	}
	activity.Tool, _ = data["tool_name"].(string)
	activity.Summary, _ = data["activity_summary"].(string)
	activity.AgentName, _ = data["agent_name"].(string)
	activity.Path, _ = data["path"].(string)
	if activity.Path == "" {
		activity.Path, _ = data["file_path"].(string)
	}
	activity.Line = eventInt(data["line"])
	activity.OutputRef, _ = data["output_ref"].(string)
	activity.OutputBytes = int64(eventInt(data["output_bytes"]))
	activity.OutputTruncated, _ = data["output_truncated"].(bool)
	if duration := eventInt(data["duration_ms"]); duration > 0 {
		activity.Elapsed = time.Duration(duration) * time.Millisecond
	}
	if exitCode, ok := data["exit_code"]; ok {
		code := eventInt(exitCode)
		activity.ExitCode = &code
	}
	if parent, ok := data["parent_activity_id"].(map[string]any); ok {
		activity.ParentIdentity = activityIdentityKey(parent)
	}
	return activity
}

func eventInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func activityIdentityKey(id map[string]any) string {
	if id == nil {
		return ""
	}
	turn, _ := id["turn_id"].(string)
	step := eventInt(id["step"])
	call, _ := id["tool_call_id"].(string)
	if turn == "" || call == "" {
		return ""
	}
	return turn + "\x00" + strconv.Itoa(step) + "\x00" + call
}

func (m *conversationTUI) computeVisibleBlocks() []TranscriptBlock {
	m.ensureUIModel()
	m.setTranscriptRenderState()
	return m.ui.Transcript.VisibleBlocks(m.viewportHeight(), m.ui.Width)
}

func (m *conversationTUI) computeVisibleLines() []string {
	m.ensureUIModel()
	m.setTranscriptRenderState()
	return m.ui.Transcript.VisibleLines(m.viewportHeight(), m.ui.Width)
}

func (m *conversationTUI) nextPickerGeneration() uint64 {
	m.pickerGeneration++
	return m.pickerGeneration
}

func (m *conversationTUI) nextResumeGeneration() uint64 {
	m.resumeGeneration++
	return m.resumeGeneration
}

func (m *conversationTUI) listWorkspaces(generation uint64) tea.Cmd {
	return func() tea.Msg {
		result, err := m.client.ListConversationWorkspaces(50)
		if err != nil {
			return conversationResumeListMsg{generation: generation, err: err}
		}
		return conversationResumeListMsg{generation: generation, workspaces: result.Workspaces}
	}
}

func (m *conversationTUI) listConversations(workspace string, generation uint64) tea.Cmd {
	return func() tea.Msg {
		result, err := m.client.ListConversations(protocol.ConversationListParams{WorkspaceDir: workspace, Limit: 50})
		if err != nil {
			return conversationListMsg{generation: generation, err: err}
		}
		return conversationListMsg{generation: generation, conversations: result.Conversations}
	}
}

func (m *conversationTUI) resumeSelected(selected protocol.ConversationSummary, pickerGeneration, resumeGeneration uint64) tea.Cmd {
	workspace := m.selectedWorkspace
	startParams := m.startParams
	loadMCPConfig := m.loadWorkspaceMCPConfig
	api := m.client
	return func() tea.Msg {
		resumeParams, mcpConfig, err := conversationResumeParamsForWorkspace(workspace, selected.ConversationID, selected.DBPath, startParams, loadMCPConfig)
		if err != nil {
			return conversationResumedMsg{pickerGeneration: pickerGeneration, resumeGeneration: resumeGeneration, err: err}
		}
		_, err = api.ResumeConversation(resumeParams)
		if err != nil {
			return conversationResumedMsg{pickerGeneration: pickerGeneration, resumeGeneration: resumeGeneration, err: err}
		}
		result, err := readConversationSnapshot(api, selected.ConversationID)
		return conversationResumedMsg{
			pickerGeneration: pickerGeneration, resumeGeneration: resumeGeneration, result: result,
			workspace: workspace, databasePath: selected.DBPath, mcpConfig: mcpConfig, updateMCPConfig: true, err: err,
		}
	}
}

func (m *conversationTUI) resumeEvictedConversation(resumeGeneration uint64, sourceConversationID, sourceWorkerEpoch string) tea.Cmd {
	workspace, conversationID, databasePath := m.workspace, m.conversation, m.databasePath
	startParams := m.startParams
	api := m.client
	return func() tea.Msg {
		resumeParams := conversationResumeParams(workspace, conversationID, startParams)
		resumeParams.DBPath = databasePath
		_, err := api.ResumeConversation(resumeParams)
		if err != nil {
			return conversationResumedMsg{resumeGeneration: resumeGeneration, sourceConversationID: sourceConversationID, sourceWorkerEpoch: sourceWorkerEpoch, err: err}
		}
		result, err := readConversationSnapshot(api, conversationID)
		return conversationResumedMsg{
			resumeGeneration: resumeGeneration, sourceConversationID: sourceConversationID, sourceWorkerEpoch: sourceWorkerEpoch, result: result,
			workspace: workspace, databasePath: databasePath, mcpConfig: startParams.MCPConfig, updateMCPConfig: true, err: err,
		}
	}
}

func (m *conversationTUI) resumeParamsForWorkspace(workspace, conversationID, dbPath string) (protocol.ConversationResumeParams, *mcp.Config, error) {
	return conversationResumeParamsForWorkspace(workspace, conversationID, dbPath, m.startParams, m.loadWorkspaceMCPConfig)
}

func conversationResumeParamsForWorkspace(workspace, conversationID, dbPath string, start protocol.ConversationStartParams, loadMCPConfig func(string) (*mcp.Config, error)) (protocol.ConversationResumeParams, *mcp.Config, error) {
	params := conversationResumeParams(workspace, conversationID, start)
	params.DBPath = dbPath
	mcpConfig := start.MCPConfig
	if loadMCPConfig != nil {
		loaded, err := loadMCPConfig(workspace)
		if err != nil {
			return params, nil, fmt.Errorf("load MCP configuration for workspace %q: %w", workspace, err)
		}
		mcpConfig = loaded
	} else if workspace != start.WorkspaceDir {
		// The current config was resolved for another project. Never send it to
		// the selected workspace if no workspace loader is available.
		mcpConfig = nil
	}
	params.MCPConfig = mcpConfig
	return params, mcpConfig, nil
}

func conversationResumeParams(workspace, conversationID string, start protocol.ConversationStartParams) protocol.ConversationResumeParams {
	return protocol.ConversationResumeParams{
		Policy: start.Policy, WorkspaceDir: workspace, ConversationID: conversationID, DBPath: start.DBPath,
		Model: start.Model, BaseURL: start.BaseURL, APIType: start.APIType, APIKey: start.APIKey,
		ReasoningEffort: start.ReasoningEffort, MaxSteps: start.MaxSteps, MaxContextTokens: start.MaxContextTokens,
		MaxOutputChars: start.MaxOutputChars, WorkingTailSize: start.WorkingTailSize, MCPConfig: start.MCPConfig, Env: start.Env,
	}
}

func readConversationSnapshot(cl conversationAPI, conversationID string) (*protocol.ConversationSyncResult, error) {
	result, err := cl.SyncConversation(protocol.ConversationSyncParams{ConversationID: conversationID, PageSize: 100})
	if err != nil {
		return nil, err
	}
	for result.NextPageToken != "" {
		page, err := cl.SyncConversation(protocol.ConversationSyncParams{
			ConversationID:  conversationID,
			HistoryRevision: result.HistoryRevision,
			PageToken:       result.NextPageToken,
			PageSize:        100,
			OmitTurns:       true,
		})
		if err != nil {
			return nil, err
		}
		result.Transcript = append(result.Transcript, page.Transcript...)
		result.NextPageToken = page.NextPageToken
	}
	targetTurnID := result.ActiveTurnID
	if targetTurnID == "" {
		for i := len(result.Transcript) - 1; i >= 0; i-- {
			entry := result.Transcript[i]
			if entry.TurnID != "" {
				targetTurnID = entry.TurnID
				break
			}
		}
	}
	if targetTurnID != "" {
		status, err := cl.SyncConversation(protocol.ConversationSyncParams{
			ConversationID: conversationID, TargetTurnID: targetTurnID, OmitTurns: true,
		})
		if err != nil {
			return nil, err
		}
		result.TargetTurn = status.TargetTurn
	}
	return result, nil
}

func newConversationID(prefix string) string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, timeNowUnixNano())
	}
	return prefix + "_" + hex.EncodeToString(bytes[:])
}

func timeNowUnixNano() int64 { return time.Now().UnixNano() }

func errorMessage(err error) tea.Msg {
	if err == nil {
		return conversationSyncMsg{}
	}
	return conversationSyncMsg{err: err}
}

func buildConversationStartParams(f *cmdutil.Factory) (protocol.ConversationStartParams, string, error) {
	cfg, err := f.ConfigLoader()
	if err != nil {
		return protocol.ConversationStartParams{}, "", fmt.Errorf("load configuration: %w", err)
	}
	workspace := "."
	params := protocol.ConversationStartParams{Policy: f.Policy}
	if cfg != nil {
		if cfg.WorkspaceDir != "" {
			workspace = cfg.WorkspaceDir
		}
		params.Model, params.MaxSteps = cfg.Model, cfg.MaxSteps
		params.MaxStepsSet = true
		params.MaxContextTokens, params.MaxOutputChars = cfg.MaxContextTokens, cfg.MaxOutputChars
		params.WorkingTailSize = cfg.WorkingTailSize
		reasoning := cfg.ReasoningEffort
		params.ReasoningEffort = &reasoning
		params.BaseURL, params.APIType, params.DBPath = cfg.BaseURL, cfg.APIType, cfg.DBPath
		// The daemon resolves its configured credential. Do not send API keys on
		// ordinary starts; explicit API clients may supply an ephemeral key.
	}
	params.WorkspaceDir = workspace
	if params.DBPath != "" && params.DBPath != ":memory:" && !strings.HasPrefix(params.DBPath, "file:") && !filepath.IsAbs(params.DBPath) && f.WorkDir != nil {
		if cwd, cwdErr := f.WorkDir(); cwdErr == nil && cwd != "" {
			params.DBPath = filepath.Clean(filepath.Join(cwd, params.DBPath))
		}
	}
	if f.WorkDir != nil && f.Environ != nil {
		if cwd, cwdErr := f.WorkDir(); cwdErr == nil && cwd != "" {
			params.Env, _ = absolutizePATHEntries(execenv.Filter(f.Environ()), cwd)
		}
	}
	if f.Policy.ExternalTools() && f.MCPConfigLoader != nil {
		home, _ := f.UserHome()
		params.MCPConfig, _ = f.MCPConfigLoader(workspace, home)
	}
	return params, workspace, nil
}
