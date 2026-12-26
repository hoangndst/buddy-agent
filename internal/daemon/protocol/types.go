package protocol

import (
	"encoding/json"

	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/policy"
)

// Canonical JSON-RPC 2.0 Error Codes.
const (
	ErrCodeParseError       = -32700
	ErrCodeInvalidRequest   = -32600
	ErrCodeMethodNotFound   = -32601
	ErrCodeInvalidParams    = -32602
	ErrCodeInternalError    = -32603
	ErrCodeSessionNotFound  = -32001
	ErrCodePermissionDenied = -32002
	ErrCodeConflict         = -32009
)

// Supported JSON-RPC 2.0 Methods and Notifications.
const (
	MethodSessionStart             = "session.start"
	MethodSessionAttach            = "session.attach"
	MethodSessionDetach            = "session.detach"
	MethodSessionCancel            = "session.cancel"
	MethodSessionTakeControl       = "session.take_control"
	MethodPermissionRespond        = "permission.respond"
	MethodAskUserRespond           = "ask_user.respond"
	MethodConversationStart        = "conversation.start"
	MethodConversationResume       = "conversation.resume"
	MethodConversationSubmit       = "conversation.submit"
	MethodConversationUpdateQueued = "conversation.updateQueued"
	MethodConversationSync         = "conversation.sync"
	MethodConversationWorkspaces   = "conversation.list_workspaces"
	MethodConversationList         = "conversation.list"
	MethodConversationCompact      = "conversation.compact"
	MethodConversationContext      = "conversation.context"
	MethodConversationSetConfig    = "conversation.setConfig"
	MethodConversationInjectNote   = "conversation.injectNote"
	MethodConversationCheckpoints  = "conversation.checkpoints"
	MethodConversationRewind       = "conversation.rewind"
	MethodConversationFork         = "conversation.fork"
	MethodConversationRename       = "conversation.rename"
	MethodConversationSideQuestion = "conversation.sideQuestion"
	MethodConversationArchive      = "conversation.archive"
	MethodConversationDelete       = "conversation.delete"
	MethodBGShellList              = "bg_shell.list"
	MethodBGShellKill              = "bg_shell.kill"
	MethodTurnInterrupt            = "turn.interrupt"
	MethodOutputRead               = "output.read"
	MethodDiffInspect              = "diff.inspect"
	MethodDaemonPing               = "daemon.ping"
	MethodDaemonStatus             = "daemon.status"
	MethodDaemonCapabilities       = "daemon.capabilities"
	MethodDaemonStop               = "daemon.stop"
	MethodCronStatus               = "cron.status"
	MethodMCPStatus                = "mcp.status"
	MethodMCPReconnect             = "mcp.reconnect"

	// Server-to-client notifications.
	NotifySessionEvent        = "session.event"
	NotifyConversationEvent   = "conversation.event"
	NotifyConversationEvicted = "conversation.evicted"
	NotifyPermissionRequired  = "permission.requested"
	NotifyAskUserRequested    = "ask_user.requested"
	NotifyDaemonShuttingDown  = "daemon.shutting_down"
)

// JSONRPCMessage represents the standard JSON-RPC 2.0 frame.
type JSONRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *string         `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *JSONRPCError   `json:"error,omitempty"`
}

// JSONRPCError defines structured errors in JSON-RPC 2.0 format.
type JSONRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements the standard Go error interface.
func (e *JSONRPCError) Error() string {
	return e.Message
}

// SessionStartParams specifies options for session.start.
type SessionStartParams struct {
	Policy           policy.Policy `json:"policy"`
	Task             string        `json:"task"`
	WorkspaceDir     string        `json:"workspace_dir,omitempty"`
	Model            string        `json:"model,omitempty"`
	ReasoningEffort  *string       `json:"reasoning_effort,omitempty"`
	MaxSteps         int           `json:"max_steps,omitempty"`
	MaxStepsSet      bool          `json:"max_steps_set,omitempty"` // Distinguish an uncapped client from an omitted budget.
	MaxContextTokens int           `json:"max_context_tokens,omitempty"`
	MaxOutputChars   int           `json:"max_output_chars,omitempty"`
	WorkingTailSize  int           `json:"working_tail_size,omitempty"`
	BaseURL          string        `json:"base_url,omitempty"`
	APIKey           *string       `json:"api_key,omitempty"`
	APIType          string        `json:"api_type,omitempty"`
	CredentialSource string        `json:"credential_source,omitempty"`
	MCPConfig        *mcp.Config   `json:"mcp_config,omitempty"`
	DBPath           string            `json:"db_path,omitempty"`
	Env              []string          `json:"env"`
	Images           []ImageAttachment `json:"images,omitempty"`
}

// SessionStartResult returns the created session identifier.
type SessionStartResult struct {
	SessionID string `json:"session_id"`
}

// ConversationStartParams creates a durable conversation and accepts its first prompt.
// StartID and SubmissionID are client-generated retry identities.
type ConversationStartParams struct {
	Policy           policy.Policy `json:"policy"`
	StartID          string        `json:"start_id"`
	SubmissionID     string        `json:"submission_id"`
	Prompt           string        `json:"prompt"`
	Mode             string        `json:"mode,omitempty"` // queue or steer; initial prompts are normally queue
	WorkspaceDir     string        `json:"workspace_dir,omitempty"`
	Model            string        `json:"model,omitempty"`
	ReasoningEffort  *string       `json:"reasoning_effort,omitempty"`
	MaxSteps         int           `json:"max_steps,omitempty"`
	MaxStepsSet      bool          `json:"max_steps_set,omitempty"` // Distinguish an uncapped client from an omitted budget.
	MaxContextTokens int           `json:"max_context_tokens,omitempty"`
	MaxOutputChars   int           `json:"max_output_chars,omitempty"`
	WorkingTailSize  int           `json:"working_tail_size,omitempty"`
	BaseURL          string        `json:"base_url,omitempty"`
	APIKey           *string       `json:"api_key,omitempty"`
	APIType          string        `json:"api_type,omitempty"`
	MCPConfig        *mcp.Config   `json:"mcp_config,omitempty"`
	DBPath           string            `json:"db_path,omitempty"`
	Env              []string          `json:"env"`
	Images           []ImageAttachment `json:"images,omitempty"`
}

// ConversationStartResult identifies the accepted conversation and initial turn.
type ConversationStartResult struct {
	ConversationID string `json:"conversation_id"`
	SessionID      string `json:"session_id"` // compatibility alias
	SubmissionID   string `json:"submission_id"`
	TurnID         string `json:"turn_id"`
	Existing       bool   `json:"existing,omitempty"`
}

// ConversationResumeParams restores a conversation by ID or selects the latest in a workspace.
type ConversationResumeParams struct {
	Policy           policy.Policy `json:"policy"`
	WorkspaceDir     string        `json:"workspace_dir"`
	ConversationID   string        `json:"conversation_id,omitempty"`
	DBPath           string        `json:"db_path,omitempty"`
	Model            string        `json:"model,omitempty"`
	BaseURL          string        `json:"base_url,omitempty"`
	APIType          string        `json:"api_type,omitempty"`
	CredentialSource string        `json:"credential_source,omitempty"`
	APIKey           *string       `json:"api_key,omitempty"`
	ReasoningEffort  *string       `json:"reasoning_effort,omitempty"`
	MaxSteps         int           `json:"max_steps,omitempty"`
	MaxContextTokens int           `json:"max_context_tokens,omitempty"`
	MaxOutputChars   int           `json:"max_output_chars,omitempty"`
	WorkingTailSize  int           `json:"working_tail_size,omitempty"`
	MCPConfig        *mcp.Config   `json:"mcp_config,omitempty"`
	Env              []string      `json:"env"`
}

// ConversationResumeResult reports the attached conversation and current state.
type ConversationResumeResult struct {
	ConversationID  string `json:"conversation_id"`
	SessionID       string `json:"session_id"` // compatibility alias
	Role            string `json:"role"`
	WorkspaceDir    string `json:"workspace_dir"`
	Task            string `json:"task"`
	HistoryRevision int64  `json:"history_revision"`
	State           string `json:"state"` // idle, running, awaiting_approval, or terminal
}

// ImageAttachment carries a base64-encoded image for multimodal prompts.
type ImageAttachment struct {
	MIMEType   string `json:"mime_type"`
	Base64Data string `json:"base64_data"`
	Filename   string `json:"filename,omitempty"`
}

// ConversationSubmitParams durably accepts a later prompt before acknowledging it.
type ConversationSubmitParams struct {
	ConversationID string            `json:"conversation_id"`
	SubmissionID   string            `json:"submission_id"`
	Prompt         string            `json:"prompt"`
	Mode           string            `json:"mode"` // queue or steer
	Images         []ImageAttachment `json:"images,omitempty"`
}

// ConversationSubmitResult confirms durable acceptance of a conversation prompt.
type ConversationSubmitResult struct {
	ConversationID string `json:"conversation_id"`
	SubmissionID   string `json:"submission_id"`
	Sequence       int64  `json:"sequence"`
	Status         string `json:"status"`
	TurnID         string `json:"turn_id,omitempty"`
	Existing       bool   `json:"existing,omitempty"`
}

// ConversationUpdateQueuedParams replaces the prompt of a queued submission.
type ConversationUpdateQueuedParams struct {
	ConversationID string `json:"conversation_id"`
	SubmissionID   string `json:"submission_id"`
	Prompt         string `json:"prompt"`
}

// ConversationUpdateQueuedResult returns the updated durable submission entry.
type ConversationUpdateQueuedResult struct {
	ConversationID     string `json:"conversation_id"`
	SubmissionID       string `json:"submission_id"`
	Prompt             string `json:"prompt"`
	Mode               string `json:"mode"`
	PayloadFingerprint string `json:"payload_fingerprint"`
	Sequence           int64  `json:"sequence"`
	Status             string `json:"status"`
	TurnID             string `json:"turn_id,omitempty"`
}

// ConversationSyncParams requests a durable transcript page and the event watermark.
type ConversationSyncParams struct {
	ConversationID     string `json:"conversation_id"`
	WorkerEpoch        string `json:"worker_epoch,omitempty"`
	AfterSequence      uint64 `json:"after_sequence,omitempty"`
	HistoryRevision    int64  `json:"history_revision,omitempty"`
	PageToken          string `json:"page_token,omitempty"`
	PageSize           int    `json:"page_size,omitempty"`
	TargetSubmissionID string `json:"target_submission_id,omitempty"`
	TargetTurnID       string `json:"target_turn_id,omitempty"`
	OmitTurns          bool   `json:"omit_turns,omitempty"`
}

// ConversationTranscriptEntry is one durable user or assistant transcript item.
type ConversationTranscriptEntry struct {
	SubmissionID      string                 `json:"submission_id,omitempty"`
	TurnID            string                 `json:"turn_id,omitempty"`
	StepNumber        int                    `json:"step_number,omitempty"`
	Role              string                 `json:"role"`
	Mode              string                 `json:"mode,omitempty"`
	Status            string                 `json:"status,omitempty"`
	Content           string                 `json:"content"`
	ContentTruncated  bool                   `json:"content_truncated,omitempty"`
	CreatedAt         string                 `json:"created_at,omitempty"`
	Activities        []ConversationActivity `json:"activities,omitempty"`
	ActivitiesOmitted int                    `json:"activities_omitted,omitempty"`
}

// ConversationActivity is a bounded, redacted presentation preview of one stored tool call.
type ConversationActivity struct {
	ID              string `json:"id"`
	Tool            string `json:"tool"`
	Summary         string `json:"summary,omitempty"`
	Output          string `json:"output,omitempty"`
	OutputTruncated bool   `json:"output_truncated,omitempty"`
	ExitCode        int    `json:"exit_code,omitempty"`
}

// ConversationTurnState reports the persisted lifecycle of one conversation turn.
type ConversationTurnState struct {
	TurnID       string `json:"turn_id"`
	SubmissionID string `json:"submission_id"`
	Status       string `json:"status"`
	StartedAt    string `json:"started_at"`
	FinishedAt   string `json:"finished_at,omitempty"`
	Error        string `json:"error,omitempty"`
}

// ConversationSubmissionState is a targeted, prompt-free submission status observation.
type ConversationSubmissionState struct {
	SubmissionID string `json:"submission_id"`
	Status       string `json:"status"`
	TurnID       string `json:"turn_id,omitempty"`
}

// ConversationSyncResult contains a transcript page and event synchronization state.
type ConversationSyncResult struct {
	ConversationID   string                          `json:"conversation_id"`
	Role             string                          `json:"role"`
	WorkerEpoch      string                          `json:"worker_epoch"`
	EventWatermark   uint64                          `json:"event_watermark"`
	HistoryRevision  int64                           `json:"history_revision"`
	State            string                          `json:"state"`
	ActiveTurnID     string                          `json:"active_turn_id,omitempty"`
	Transcript       []ConversationTranscriptEntry   `json:"transcript"`
	Turns            []ConversationTurnState         `json:"turns"`
	TargetSubmission *ConversationSubmissionState    `json:"target_submission,omitempty"`
	TargetTurn       *ConversationTurnState          `json:"target_turn,omitempty"`
	NextPageToken    string                          `json:"next_page_token,omitempty"`
	PendingApprovals []PermissionRequestNotification `json:"pending_approvals,omitempty"`
	PendingAskUsers  []AskUserRequestNotification    `json:"pending_ask_users,omitempty"`
	OutputIncomplete bool                            `json:"output_incomplete,omitempty"`
	ExecutionBlocked string                          `json:"execution_blocked,omitempty"`
	OmitTurns        bool                            `json:"-"`
}

// MarshalJSON preserves the legacy empty array while allowing updated callers to omit it.
func (r ConversationSyncResult) MarshalJSON() ([]byte, error) {
	type resultAlias ConversationSyncResult
	var turns *[]ConversationTurnState
	if !r.OmitTurns {
		legacyTurns := r.Turns
		if legacyTurns == nil {
			legacyTurns = []ConversationTurnState{}
		}
		turns = &legacyTurns
	}
	return json.Marshal(struct {
		*resultAlias
		Turns *[]ConversationTurnState `json:"turns,omitempty"`
	}{resultAlias: (*resultAlias)(&r), Turns: turns})
}

// ConversationListWorkspacesParams limits workspace discovery results.
type ConversationListWorkspacesParams struct {
	Limit int `json:"limit,omitempty"`
}

// ConversationWorkspace summarizes a workspace containing conversations.
type ConversationWorkspace struct {
	WorkspaceDir      string `json:"workspace_dir"`
	ConversationCount int    `json:"conversation_count"`
	UpdatedAt         string `json:"updated_at,omitempty"`
}

// ConversationListWorkspacesResult contains discovered workspaces.
type ConversationListWorkspacesResult struct {
	Workspaces []ConversationWorkspace `json:"workspaces"`
}

// ConversationListParams selects conversations in a workspace.
type ConversationListParams struct {
	WorkspaceDir string `json:"workspace_dir"`
	Limit        int    `json:"limit,omitempty"`
}

// ConversationSummary is a conversation entry in a workspace list.
type ConversationSummary struct {
	ConversationID  string `json:"conversation_id"`
	DBPath          string `json:"db_path,omitempty"`
	Title           string `json:"title,omitempty"`
	Task            string `json:"task"`
	State           string `json:"state"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	HistoryRevision int64  `json:"history_revision"`
}

// ConversationListResult contains conversation summaries.
type ConversationListResult struct {
	Conversations []ConversationSummary `json:"conversations"`
}

// TurnInterruptParams identifies the conversation turn to interrupt.
type TurnInterruptParams struct {
	ConversationID string `json:"conversation_id"`
	TurnID         string `json:"turn_id"`
}

// TurnInterruptResult reports the result of a turn interruption request.
type TurnInterruptResult struct {
	ConversationID string `json:"conversation_id"`
	TurnID         string `json:"turn_id"`
	Status         string `json:"status"`
}

// DaemonCapabilitiesResult lists the daemon protocol version and supported methods.
type DaemonCapabilitiesResult struct {
	ProtocolVersion int      `json:"protocol_version"`
	Methods         []string `json:"methods"`
	ExecutionPolicy bool     `json:"execution_policy"`
	RestrictedShell bool     `json:"restricted_shell"`
}

// OutputReadParams selects a byte range from a worker-local tool output.
type OutputReadParams struct {
	ConversationID string `json:"conversation_id"`
	OutputRef      string `json:"output_ref"`
	Offset         int64  `json:"offset,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

// OutputReadResult contains one UTF-8-safe output page.
type OutputReadResult struct {
	Data       string `json:"data"`
	TotalBytes int64  `json:"total_bytes"`
	NextOffset int64  `json:"next_offset"`
	HasMore    bool   `json:"has_more"`
	Truncated  bool   `json:"truncated"`
}

// DiffInspectParams selects the conversation workspace to inspect.
type DiffInspectParams struct {
	ConversationID string `json:"conversation_id"`
}

// DiffFileEntry describes one changed file and its attribution.
type DiffFileEntry struct {
	Path               string `json:"path"`
	Diff               string `json:"diff"`
	WasDirtyAtStart    bool   `json:"was_dirty_at_start"`
	IsBuddyEdit        bool   `json:"is_buddy_edit"`
	AttributionUnknown bool   `json:"attribution_unknown,omitempty"`
	IsBinary           bool   `json:"is_binary"`
	Truncated          bool   `json:"truncated,omitempty"`
}

// DiffStats summarizes the changed files and line counts.
type DiffStats struct {
	FilesChanged int `json:"files_changed"`
	Additions    int `json:"additions"`
	Deletions    int `json:"deletions"`
}

// DiffInspectResult contains the bounded working-tree inspection response.
type DiffInspectResult struct {
	Files        []DiffFileEntry `json:"files"`
	Stats        DiffStats       `json:"stats"`
	Warning      string          `json:"warning,omitempty"`
	OmittedPaths int             `json:"omitted_paths,omitempty"`
	Truncated    bool            `json:"truncated,omitempty"`
}

// SessionAttachParams specifies options for session.attach.
type SessionAttachParams struct {
	SessionID   string `json:"session_id"`
	LastEventID uint64 `json:"last_event_id,omitempty"`
	TakeControl bool   `json:"take_control,omitempty"`
}

// SessionAttachResult reports the attachment status and role.
type SessionAttachResult struct {
	SessionID string `json:"session_id"`
	Role      string `json:"role"` // "controller" or "observer"
	Active    bool   `json:"active"`
}

// SessionCancelParams identifies the session to be canceled.
type SessionCancelParams struct {
	SessionID string `json:"session_id"`
}

// PermissionDecision is the action taken on a pending tool approval.
type PermissionDecision string

const (
	// DecisionAllowOnce allows one tool invocation.
	DecisionAllowOnce PermissionDecision = "allow_once"
	// DecisionAllowSession allows matching tool invocations for the conversation.
	DecisionAllowSession PermissionDecision = "allow_session"
	// DecisionDeny rejects the pending tool invocation.
	DecisionDeny PermissionDecision = "deny"
)

// UnmarshalJSON accepts the legacy "allow" decision as allow_once.
func (d *PermissionDecision) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value == "allow" {
		value = string(DecisionAllowOnce)
	}
	*d = PermissionDecision(value)
	return nil
}

// PermissionRespondParams delivers a user's decision for a pending tool call.
type PermissionRespondParams struct {
	RequestID         string             `json:"request_id"`
	Decision          PermissionDecision `json:"decision"`
	SessionID         string             `json:"session_id,omitempty"`
	ConversationID    string             `json:"conversation_id,omitempty"`
	TurnID            string             `json:"turn_id,omitempty"`
	SessionWhitelist  bool               `json:"session_whitelist,omitempty"`
	CommandPattern    string             `json:"command_pattern,omitempty"`
	ModifiedArguments *map[string]any    `json:"modified_arguments,omitempty"`
	DenialReason      string             `json:"denial_reason,omitempty"`
}

// PermissionRequestNotification prompts the client for human-in-the-loop tool approval.
type PermissionRequestNotification struct {
	RequestID      string         `json:"request_id"`
	SessionID      string         `json:"session_id"`
	ConversationID string         `json:"conversation_id,omitempty"`
	TurnID         string         `json:"turn_id,omitempty"`
	Tool           string         `json:"tool"`
	Arguments      map[string]any `json:"arguments"`
}

// SessionEventNotification delivers real-time agent execution events to clients.
type SessionEventNotification struct {
	SessionID       string         `json:"session_id"`
	ConversationID  string         `json:"conversation_id,omitempty"`
	TurnID          string         `json:"turn_id,omitempty"`
	WorkerEpoch     string         `json:"worker_epoch,omitempty"`
	Sequence        uint64         `json:"sequence,omitempty"`
	HistoryRevision int64          `json:"history_revision,omitempty"`
	EventID         uint64         `json:"event_id"`
	Type            string         `json:"type"` // reasoning, text_delta, tool_call, tool_result, step_start, finished
	Content         string         `json:"content,omitempty"`
	Data            map[string]any `json:"data,omitempty"`
}

// DaemonStatusResult reports overall daemon liveness and metrics.
type DaemonStatusResult struct {
	PID            int      `json:"pid"`
	UptimeSeconds  int64    `json:"uptime_seconds"`
	SocketPath     string   `json:"socket_path"`
	ActiveSessions []string `json:"active_sessions"`
}

// ConversationCompactParams requests immediate history compaction for a conversation.
type ConversationCompactParams struct {
	ConversationID string `json:"conversation_id"`
	Instructions   string `json:"instructions,omitempty"`
}

// ConversationCompactResult reports token counts before and after compaction.
type ConversationCompactResult struct {
	ConversationID string `json:"conversation_id"`
	BeforeTokens   int    `json:"before_tokens"`
	AfterTokens    int    `json:"after_tokens"`
}

// ConversationContextParams requests live context breakdown for a conversation.
type ConversationContextParams struct {
	ConversationID string `json:"conversation_id"`
}

// ConversationContextResult reports real-time token usage and active engine config.
type ConversationContextResult struct {
	ConversationID    string  `json:"conversation_id"`
	SystemTokens      int     `json:"system_tokens"`
	EpisodicTokens    int     `json:"episodic_tokens"`
	WorkingTailTokens int     `json:"working_tail_tokens"`
	TotalTokens       int     `json:"total_tokens"`
	MaxContextTokens  int     `json:"max_context_tokens"`
	UsagePercent      float64 `json:"usage_percent"`
	BlockCount        int     `json:"block_count,omitempty"`
	TurnCount         int     `json:"turn_count,omitempty"`
	CompactedStep     int     `json:"compacted_step,omitempty"`
	HasActiveSession  bool    `json:"has_active_session,omitempty"`
	PlanMode          bool    `json:"plan_mode"`
	AcceptEdits       bool    `json:"accept_edits"`
	Model             string  `json:"model"`
	InputTokens       int64   `json:"input_tokens,omitempty"`
	OutputTokens      int64   `json:"output_tokens,omitempty"`
	CacheReadTokens   int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens  int64   `json:"cache_write_tokens,omitempty"`
	ReasoningTokens   int64   `json:"reasoning_tokens,omitempty"`
	EstimatedCostUSD  float64 `json:"estimated_cost_usd,omitempty"`
	CacheHitRate      float64 `json:"cache_hit_rate,omitempty"`
	ReasoningEffort   string  `json:"reasoning_effort,omitempty"`
}

// ConversationSetConfigParams hot-swaps plan mode, accept-edits, model name, and/or reasoning effort mid-conversation.
type ConversationSetConfigParams struct {
	ConversationID  string  `json:"conversation_id"`
	PlanMode        *bool   `json:"plan_mode,omitempty"`
	AcceptEdits     *bool   `json:"accept_edits,omitempty"`
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
}

// ConversationSetConfigResult returns the active configuration after applying changes.
type ConversationSetConfigResult struct {
	ConversationID  string `json:"conversation_id"`
	PlanMode        bool   `json:"plan_mode"`
	AcceptEdits     bool   `json:"accept_edits"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// ConversationInjectNoteParams injects a bounded context note (e.g. !cmd output) into the active conversation.
type ConversationInjectNoteParams struct {
	ConversationID string `json:"conversation_id"`
	Note           string `json:"note"`
}

// ConversationInjectNoteResult confirms whether the context note was injected.
type ConversationInjectNoteResult struct {
	ConversationID string `json:"conversation_id"`
	Accepted       bool   `json:"accepted"`
}

// ConversationCheckpointsParams lists captured workspace checkpoints for a conversation.
type ConversationCheckpointsParams struct {
	ConversationID string `json:"conversation_id"`
}

// ConversationCheckpoint describes one captured pre-turn shadow-git checkpoint.
type ConversationCheckpoint struct {
	ID            string   `json:"id"`
	TurnID        string   `json:"turn_id"`
	Step          int      `json:"step"`
	PromptPreview string   `json:"prompt_preview"`
	TreeHash      string   `json:"tree_hash"`
	CreatedAt     string   `json:"created_at"`
	FilesChanged  int      `json:"files_changed,omitempty"`
	Additions     int      `json:"additions,omitempty"`
	Deletions     int      `json:"deletions,omitempty"`
	ChangedFiles  []string `json:"changed_files,omitempty"`
}

// ConversationCheckpointsResult contains captured checkpoints for a conversation.
type ConversationCheckpointsResult struct {
	ConversationID string                   `json:"conversation_id"`
	Checkpoints    []ConversationCheckpoint `json:"checkpoints"`
}

// RewindMode values supported by conversation.rewind.
const (
	RewindModeCodeOnly            = "code_only"
	RewindModeConversationOnly    = "conversation_only"
	RewindModeCodeAndConversation = "code_and_conversation"
)

// ConversationRewindParams rewinds workspace files and/or conversation context to a checkpoint.
type ConversationRewindParams struct {
	ConversationID string `json:"conversation_id"`
	CheckpointID   string `json:"checkpoint_id"`
	Mode           string `json:"mode,omitempty"` // code_only, conversation_only, code_and_conversation
}

// RewindFileChange describes one workspace file reverted during rewind.
type RewindFileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// ConversationRewindResult reports the outcome of a conversation.rewind call.
type ConversationRewindResult struct {
	ConversationID string             `json:"conversation_id"`
	CheckpointID   string             `json:"checkpoint_id"`
	Mode           string             `json:"mode"`
	RestoredFiles  []RewindFileChange `json:"restored_files,omitempty"`
	Message        string             `json:"message,omitempty"`
}

// ConversationForkParams clones an existing conversation into a new conversation ID.
type ConversationForkParams struct {
	ConversationID    string `json:"conversation_id"`
	NewConversationID string `json:"new_conversation_id,omitempty"`
}

// ConversationForkResult reports the newly created forked conversation ID.
type ConversationForkResult struct {
	SourceConversationID string `json:"source_conversation_id"`
	ConversationID       string `json:"conversation_id"`
}

// AskUserRequestNotification prompts the client to answer a clarifying question from the agent.
type AskUserRequestNotification struct {
	RequestID      string   `json:"request_id"`
	ConversationID string   `json:"conversation_id"`
	TurnID         string   `json:"turn_id,omitempty"`
	Question       string   `json:"question"`
	Options        []string `json:"options,omitempty"`
	MultiSelect    bool     `json:"multi_select,omitempty"`
}

// AskUserRespondParams delivers the user's answer to a pending ask_user_question tool call.
type AskUserRespondParams struct {
	RequestID       string   `json:"request_id"`
	ConversationID  string   `json:"conversation_id"`
	TurnID          string   `json:"turn_id,omitempty"`
	Answer          string   `json:"answer,omitempty"`
	SelectedOptions []string `json:"selected_options,omitempty"`
	Canceled        bool     `json:"canceled,omitempty"`
}

// ConversationRenameParams updates the display title of a conversation.
type ConversationRenameParams struct {
	ConversationID string `json:"conversation_id"`
	Title          string `json:"title"`
}

// ConversationRenameResult confirms the updated conversation title.
type ConversationRenameResult struct {
	ConversationID string `json:"conversation_id"`
	Title          string `json:"title"`
}

// ConversationSideQuestionParams asks an ephemeral side question (/btw) without mutating history.
type ConversationSideQuestionParams struct {
	ConversationID string `json:"conversation_id"`
	Question       string `json:"question"`
}

// ConversationSideQuestionResult returns the ephemeral side question answer.
type ConversationSideQuestionResult struct {
	ConversationID string `json:"conversation_id"`
	Answer         string `json:"answer"`
}

// ConversationArchiveParams archives a conversation by ID.
type ConversationArchiveParams struct {
	ConversationID string `json:"conversation_id"`
}

// ConversationArchiveResult confirms conversation archival.
type ConversationArchiveResult struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
}

// ConversationDeleteParams permanently deletes a conversation by ID.
type ConversationDeleteParams struct {
	ConversationID string `json:"conversation_id"`
}

// ConversationDeleteResult confirms conversation deletion.
type ConversationDeleteResult struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
}

// BGShellListParams lists background shell jobs for a conversation.
type BGShellListParams struct {
	ConversationID string `json:"conversation_id"`
}

// BGShellInfo summarizes a background shell job.
type BGShellInfo struct {
	ID         string `json:"id"`
	Command    string `json:"command"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
}

// BGShellListResult contains background shell jobs for a conversation.
type BGShellListResult struct {
	ConversationID string        `json:"conversation_id"`
	Jobs           []BGShellInfo `json:"jobs"`
}

// BGShellKillParams terminates a background shell job in a conversation.
type BGShellKillParams struct {
	ConversationID string `json:"conversation_id"`
	JobID          string `json:"job_id"`
}

// BGShellKillResult reports the terminated background shell job status.
type BGShellKillResult struct {
	ConversationID string      `json:"conversation_id"`
	Job            BGShellInfo `json:"job"`
}

// CronJobStatusEntry summarizes the latest execution status of a cron job.
type CronJobStatusEntry struct {
	JobID      string `json:"job_id"`
	Name       string `json:"name,omitempty"`
	Schedule   string `json:"schedule,omitempty"`
	Paused     bool   `json:"paused,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	Status     string `json:"status,omitempty"` // running, completed, failed, idle
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	Error      string `json:"error,omitempty"`
}

// CronStatusResult reports the daemon's cron scheduler state and job run outcomes.
type CronStatusResult struct {
	Jobs []CronJobStatusEntry `json:"jobs"`
}

// MCPServerStatus reports live connection diagnostics for a configured MCP server.
type MCPServerStatus struct {
	Name            string `json:"name"`
	Transport       string `json:"transport"`
	Source          string `json:"source,omitempty"`
	Status          string `json:"status"`
	DiscoveredTools int    `json:"discovered_tools"`
	PromptCount     int    `json:"prompt_count"`
	LastError       string `json:"last_error,omitempty"`
}

// MCPStatusResult returns live connection statuses for all MCP servers managed by the daemon.
type MCPStatusResult struct {
	Servers []MCPServerStatus `json:"servers"`
}

// MCPReconnectParams selects the workspace whose MCP configuration should be reloaded and reconnected.
type MCPReconnectParams struct {
	WorkspaceDir string `json:"workspace_dir,omitempty"`
}

// MCPReconnectResult returns updated MCP server statuses after reconnecting.
type MCPReconnectResult struct {
	Servers []MCPServerStatus `json:"servers"`
	Errors  map[string]string `json:"errors,omitempty"`
}
