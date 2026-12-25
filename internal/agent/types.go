// Package agent implements the core ReAct execution engine and event contracts.
package agent

import (
	"context"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

// ChatClient abstracts the OpenAI-compatible completion client for testability.
type ChatClient interface {
	CreateChatCompletion(ctx context.Context, params openai.ChatCompletionNewParams, opts ...option.RequestOption) (*openai.ChatCompletion, error)
}

// ClientAdapter adapts an openai.Client to the ChatClient interface.
type ClientAdapter struct {
	client *openai.Client
}

// NewClientAdapter wraps an openai.Client.
func NewClientAdapter(client *openai.Client) *ClientAdapter {
	return &ClientAdapter{client: client}
}

// CreateChatCompletion executes a completion request using the official SDK.
func (a *ClientAdapter) CreateChatCompletion(ctx context.Context, params openai.ChatCompletionNewParams, opts ...option.RequestOption) (*openai.ChatCompletion, error) {
	return a.client.Chat.Completions.New(ctx, params, opts...)
}

// EventType distinguishes agent execution events.
type EventType string

// Supported agent event types.
const (
	EventStepStart          EventType = "step_start"
	EventReasoning          EventType = "reasoning"
	EventReasoningDelta     EventType = "reasoning_delta"
	EventThought            EventType = "reasoning"  // Deprecated alias for backward test compatibility
	EventTextDelta          EventType = "text_delta" // Reserved for Milestone 9 streaming tokens
	EventTextComplete       EventType = "text_complete"
	EventStepCommitted      EventType = "step_committed"
	EventSnapshotCommitted  EventType = "snapshot_committed"
	EventSubmissionAccepted EventType = "submission_accepted"
	EventSubmissionApplied  EventType = "submission_applied"
	EventToolCall           EventType = "tool_call"
	EventToolArgDelta       EventType = "tool_arg_delta"
	EventToolResult         EventType = "tool_result"
	EventFinished           EventType = "finished"
	EventError              EventType = "error"
	EventCompactionStart    EventType = "compaction_start"
	EventCompactionDone     EventType = "compaction_done"
	EventMicroPruning       EventType = "micro_pruning"
	EventContextRetrying    EventType = "context_retrying"
	EventContextExhausted   EventType = "context_exhausted"
	EventTodoUpdate         EventType = "todo_update"
)

// Event conveys real-time execution telemetry to listeners.
type Event struct {
	Type             EventType
	Step             int
	Timestamp        time.Time
	Duration         time.Duration
	Protocol         string
	Content          string
	ToolCallID       string
	ToolName         string
	ToolArgs         string
	ToolResult       string
	ToolExitCode     int
	ActivityID       ActivityID
	ParentActivityID ActivityID
	Depth            int
	OutputRef        string
	OutputBytes      int64
	OutputTruncated  bool
	Usage            provider.TokenUsage
	HistoryRevision  int64
	Error            error
}

// ActivityID identifies one tool invocation across conversation turns.
type ActivityID struct {
	TurnID     string `json:"turn_id"`
	Step       int    `json:"step"`
	ToolCallID string `json:"tool_call_id"`
}

type parentActivityContextKey struct{}

func withParentActivity(ctx context.Context, id ActivityID) context.Context {
	return context.WithValue(ctx, parentActivityContextKey{}, id)
}

func parentActivityFromContext(ctx context.Context) ActivityID {
	id, _ := ctx.Value(parentActivityContextKey{}).(ActivityID)
	return id
}

// EventHandler receives agent lifecycle events.
type EventHandler func(event Event)

// ContextBreakdown reports real-time token usage across the three history partitions.
type ContextBreakdown struct {
	SystemTokens      int     `json:"system_tokens"`
	EpisodicTokens    int     `json:"episodic_tokens"`
	WorkingTailTokens int     `json:"working_tail_tokens"`
	TotalTokens       int     `json:"total_tokens"`
	MaxContextTokens  int     `json:"max_context_tokens"`
	UsagePercent      float64 `json:"usage_percent"`
	BlockCount        int     `json:"block_count"`
	TurnCount         int     `json:"turn_count"`
	CompactedStep     int     `json:"compacted_step"`
	HasActiveSession  bool    `json:"has_active_session"`
}
