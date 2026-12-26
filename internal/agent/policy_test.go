package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

func TestToolPolicyMatrix(t *testing.T) {
	dir := t.TempDir()

	for _, sandbox := range []string{"read-only", "workspace-write", "full-access"} {
		for _, approval := range []string{"always", "on-request", "never"} {
			for _, network := range []string{"disabled", "enabled"} {
				p := policy.Policy{Sandbox: sandbox, Approval: approval, Network: network}
				reg := tools.NewRegistry(1000)
				reg.Register(tools.NewReadFileTool(dir))
				reg.Register(tools.NewWriteFileTool(dir))
				reg.Register(tools.NewBashTool(dir, 0, tools.WithShellPolicy(p)))
				e := NewEngine(nil, "test", 1, reg, nil, nil, WithExecutionPolicy(p))
				prompted := false
				e.SetToolInterceptor(func(context.Context, string, json.RawMessage) (bool, json.RawMessage, error) {
					prompted = true
					return true, nil, nil
				})
				for _, name := range []string{"read_file", "write_file", "bash"} {
					prompted = false
					allow, _, _ := e.toolInterceptor(t.Context(), name, nil)
					want := name == "read_file" || approval != "never" && ((name == "write_file" && sandbox != "read-only") || name == "bash")
					wantPrompt := want && (name != "read_file" || approval == "always")
					if allow != want || prompted != wantPrompt {
						t.Fatalf("%+v %s allowed=%v prompted=%v", p, name, allow, prompted)
					}
				}
			}
		}
	}
}

func TestUnrestrictedShellRejectedByRestrictedEngine(t *testing.T) {
	reg := tools.NewRegistry(1000)
	reg.Register(tools.NewBashTool(t.TempDir(), 0))
	e := NewEngine(nil, "test", 1, reg, nil, nil, WithExecutionPolicy(policy.Policy{Sandbox: "read-only"}))
	e.SetToolInterceptor(func(context.Context, string, json.RawMessage) (bool, json.RawMessage, error) {
		t.Fatal("unexpected prompt for mismatched shell")
		return true, nil, nil
	})
	if ok, _, _ := e.toolInterceptor(t.Context(), "bash", nil); ok {
		t.Fatal("unrestricted shell allowed")
	}
}

func TestYoloBypassesPromptOnlyWithFullAccess(t *testing.T) {
	p := policy.Policy{Sandbox: "full-access", Approval: "yolo", Network: "enabled"}
	reg := tools.NewRegistry(1000)
	reg.Register(tools.NewBashTool(t.TempDir(), 0, tools.WithShellPolicy(p)))
	e := NewEngine(nil, "test", 1, reg, nil, nil, WithExecutionPolicy(p))
	e.SetToolInterceptor(func(context.Context, string, json.RawMessage) (bool, json.RawMessage, error) {
		t.Fatal("unexpected approval in yolo mode")
		return false, nil, nil
	})
	if ok, _, err := e.toolInterceptor(t.Context(), "bash", json.RawMessage(`{"command":"pwd"}`)); !ok || err != nil {
		t.Fatalf("allowed=%v err=%v", ok, err)
	}
	p.Network = "disabled"
	if p.Validate() == nil {
		t.Fatal("accepted incompatible policy")
	}
}
