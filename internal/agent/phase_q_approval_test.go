package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

func TestAuthorizePTYAndNotebookEdit(t *testing.T) {
	ws := t.TempDir()
	reg := tools.NewRegistry(0)
	ptyMgr := tools.NewPTYShellManager(ws)
	defer func() { _ = ptyMgr.Close() }()

	reg.Register(tools.NewNotebookEditTool(ws))
	reg.Register(tools.NewPTYStartTool(ptyMgr))
	reg.Register(tools.NewPTYWriteTool(ptyMgr))
	reg.Register(tools.NewPTYReadTool(ptyMgr))
	reg.Register(tools.NewPTYKillTool(ptyMgr))

	// Under read-only sandbox, pty_* and notebook_edit are denied as read-only workspace.
	roEng := NewEngine(nil, "test-model", 1, reg, memory.NewManager(ws), nil,
		WithExecutionPolicy(policy.Policy{Sandbox: "read-only", Approval: "on-request", Network: "disabled"}),
		WithToolInterceptor(func(context.Context, string, json.RawMessage) (bool, json.RawMessage, error) {
			return true, nil, nil
		}),
	)
	for _, name := range []string{"notebook_edit", "pty_start", "pty_write", "pty_read", "pty_kill"} {
		ok, _, err := roEng.toolInterceptor(t.Context(), name, json.RawMessage(`{}`))
		if ok || err == nil {
			t.Fatalf("expected %s to be blocked under read-only sandbox, got ok=%v err=%v", name, ok, err)
		}
		if err.Error() != "read-only workspace" {
			t.Fatalf("expected 'read-only workspace' for %s, got %q", name, err.Error())
		}
	}

	// Under workspace-write + on-request, pty_* and notebook_edit are gated by approval (not blocked as unavailable).
	var prompted []string
	wwEng := NewEngine(nil, "test-model", 1, reg, memory.NewManager(ws), nil,
		WithExecutionPolicy(policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled"}),
		WithToolInterceptor(func(_ context.Context, name string, _ json.RawMessage) (bool, json.RawMessage, error) {
			prompted = append(prompted, name)
			return true, nil, nil
		}),
	)
	for _, name := range []string{"notebook_edit", "pty_start", "pty_write", "pty_read", "pty_kill"} {
		ok, _, err := wwEng.toolInterceptor(t.Context(), name, json.RawMessage(`{}`))
		if !ok || err != nil {
			t.Fatalf("expected %s to be allowed when approved under workspace-write, got ok=%v err=%v", name, ok, err)
		}
	}
	if len(prompted) != 5 {
		t.Fatalf("expected all 5 tools to hit approval interceptor, got %v", prompted)
	}

	// With AcceptEdits enabled under workspace-write, notebook_edit is auto-approved without prompting.
	prompted = nil
	wwEng.SetAcceptEdits(true)
	ok, _, err := wwEng.toolInterceptor(t.Context(), "notebook_edit", json.RawMessage(`{}`))
	if !ok || err != nil {
		t.Fatalf("expected notebook_edit auto-approved under AcceptEdits, got ok=%v err=%v", ok, err)
	}
	if len(prompted) != 0 {
		t.Fatalf("expected notebook_edit to bypass prompt under AcceptEdits, got prompted=%v", prompted)
	}
}
