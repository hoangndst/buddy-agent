//go:build windows

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/hoangndst/buddy-agent/internal/policy"
)

// ErrPTYUnsupported is returned on platforms where interactive PTY allocation is unsupported.
var ErrPTYUnsupported = errors.New("interactive PTY shells are not supported on Windows")

// PTYShellOption configures a PTYShellManager.
type PTYShellOption func(*PTYShellManager)

// WithPTYPolicy binds the session policy to PTY shell invocations.
func WithPTYPolicy(p policy.Policy) PTYShellOption {
	return func(*PTYShellManager) {}
}

// WithPTYEnv sets the base environment variables.
func WithPTYEnv(env []string) PTYShellOption {
	return func(*PTYShellManager) {}
}

// WithPTYGracePeriod sets the shutdown grace period.
func WithPTYGracePeriod(d time.Duration) PTYShellOption {
	return func(*PTYShellManager) {}
}

// WithPTYMaxSessions overrides the maximum concurrent running PTY sessions.
func WithPTYMaxSessions(n int) PTYShellOption {
	return func(*PTYShellManager) {}
}

// PTYShellManager is a stub on Windows where creack/pty is unavailable.
type PTYShellManager struct{}

// NewPTYShellManager returns a stub PTYShellManager on Windows.
func NewPTYShellManager(workspace string, opts ...PTYShellOption) *PTYShellManager {
	return &PTYShellManager{}
}

// Close is a no-op on Windows.
func (m *PTYShellManager) Close() error { return nil }

// PTYStartTool is a stub tool on Windows.
type PTYStartTool struct{ manager *PTYShellManager }

// NewPTYStartTool constructs a stub pty_start tool on Windows.
func NewPTYStartTool(manager *PTYShellManager) *PTYStartTool {
	return &PTYStartTool{manager: manager}
}

func (t *PTYStartTool) Name() string        { return "pty_start" }
func (t *PTYStartTool) Description() string { return "Start an interactive PTY shell session (unsupported on Windows)." }
func (t *PTYStartTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}}}
}
func (t *PTYStartTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	return "", ErrPTYUnsupported
}

// PTYWriteTool is a stub tool on Windows.
type PTYWriteTool struct{ manager *PTYShellManager }

// NewPTYWriteTool constructs a stub pty_write tool on Windows.
func NewPTYWriteTool(manager *PTYShellManager) *PTYWriteTool {
	return &PTYWriteTool{manager: manager}
}

func (t *PTYWriteTool) Name() string        { return "pty_write" }
func (t *PTYWriteTool) Description() string { return "Write input to an interactive PTY shell session (unsupported on Windows)." }
func (t *PTYWriteTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{"pty_id": map[string]any{"type": "string"}, "input": map[string]any{"type": "string"}}}
}
func (t *PTYWriteTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	return "", ErrPTYUnsupported
}

// PTYReadTool is a stub tool on Windows.
type PTYReadTool struct{ manager *PTYShellManager }

// NewPTYReadTool constructs a stub pty_read tool on Windows.
func NewPTYReadTool(manager *PTYShellManager) *PTYReadTool {
	return &PTYReadTool{manager: manager}
}

func (t *PTYReadTool) Name() string        { return "pty_read" }
func (t *PTYReadTool) Description() string { return "Read buffered output from an interactive PTY shell session (unsupported on Windows)." }
func (t *PTYReadTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{"pty_id": map[string]any{"type": "string"}}}
}
func (t *PTYReadTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	return "", ErrPTYUnsupported
}

// PTYKillTool is a stub tool on Windows.
type PTYKillTool struct{ manager *PTYShellManager }

// NewPTYKillTool constructs a stub pty_kill tool on Windows.
func NewPTYKillTool(manager *PTYShellManager) *PTYKillTool {
	return &PTYKillTool{manager: manager}
}

func (t *PTYKillTool) Name() string        { return "pty_kill" }
func (t *PTYKillTool) Description() string { return "Terminate an interactive PTY shell session (unsupported on Windows)." }
func (t *PTYKillTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{"pty_id": map[string]any{"type": "string"}}}
}
func (t *PTYKillTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	return "", ErrPTYUnsupported
}
