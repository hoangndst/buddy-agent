// Package hooks implements Claude Code-style deterministic lifecycle hooks
// configured via ~/.buddy/hooks.json and .buddy/hooks.json.
package hooks

import (
	"encoding/json"
	"time"
)

// Event identifies a lifecycle hook event.
type Event string

// Supported lifecycle hook events.
const (
	EventSessionStart       Event = "SessionStart"
	EventSessionEnd         Event = "SessionEnd"
	EventUserPromptSubmit   Event = "UserPromptSubmit"
	EventPreToolUse         Event = "PreToolUse"
	EventPostToolUse        Event = "PostToolUse"
	EventPostToolUseFailure Event = "PostToolUseFailure"
	EventPermissionRequest  Event = "PermissionRequest"
	EventPreCompact         Event = "PreCompact"
	EventNotification       Event = "Notification"
	EventStop               Event = "Stop"
	EventSubagentStop       Event = "SubagentStop"
)

// AllEvents lists every supported lifecycle hook event.
var AllEvents = []Event{
	EventSessionStart,
	EventSessionEnd,
	EventUserPromptSubmit,
	EventPreToolUse,
	EventPostToolUse,
	EventPostToolUseFailure,
	EventPermissionRequest,
	EventPreCompact,
	EventNotification,
	EventStop,
	EventSubagentStop,
}

const (
	// DefaultHookTimeout is used when a hook does not specify a timeout.
	DefaultHookTimeout = 10 * time.Second
	// MaxHookTimeout caps any configured hook execution timeout.
	MaxHookTimeout = 60 * time.Second
	// maxHookOutputBytes caps captured stdout/stderr per hook command.
	maxHookOutputBytes = 64 * 1024
)

// Config represents merged global and project hook configuration.
type Config struct {
	ProjectUntrusted bool                  `json:"-"`
	Hooks            map[Event][]MatchRule `json:"hooks"`
}

// MatchRule binds a tool/event matcher pattern to one or more shell hooks.
type MatchRule struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []HookCommand `json:"hooks"`
}

// HookCommand describes a single executable hook command.
type HookCommand struct {
	Type    string `json:"type,omitempty"`    // "command" (default)
	Command string `json:"command"`           // shell command line
	Timeout int    `json:"timeout,omitempty"` // seconds; capped at MaxHookTimeout
}

// Payload is serialized as JSON and passed to each hook process on stdin.
type Payload struct {
	Event      Event           `json:"event"`
	SessionID  string          `json:"session_id,omitempty"`
	Cwd        string          `json:"cwd,omitempty"`
	Prompt     string          `json:"prompt,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	ToolInput  json.RawMessage `json:"tool_input,omitempty"`
	ToolOutput string          `json:"tool_output,omitempty"`
	ToolError  string          `json:"tool_error,omitempty"`
	SubagentID string          `json:"subagent_id,omitempty"`
	Transcript string          `json:"transcript,omitempty"`
	Extra      map[string]any  `json:"extra,omitempty"`
}

// Result summarizes the outcome of running all matching hooks for an event.
type Result struct {
	Blocked  bool     `json:"blocked,omitempty"`
	Feedback string   `json:"feedback,omitempty"`
	ExitCode int      `json:"exit_code,omitempty"`
	Outputs  []string `json:"outputs,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// IsValidEvent reports whether e is one of the supported lifecycle events.
func IsValidEvent(e Event) bool {
	switch e {
	case EventSessionStart,
		EventSessionEnd,
		EventUserPromptSubmit,
		EventPreToolUse,
		EventPostToolUse,
		EventPostToolUseFailure,
		EventPermissionRequest,
		EventPreCompact,
		EventNotification,
		EventStop,
		EventSubagentStop:
		return true
	default:
		return false
	}
}
