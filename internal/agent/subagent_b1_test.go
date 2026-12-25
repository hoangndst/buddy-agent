package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/ext"
	"github.com/hoangndst/buddy-agent/internal/history"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type stubSubagentProvider struct {
	reply string
	fn    func(ctx context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error)
}

func (p *stubSubagentProvider) Protocol() string { return "chat" }

func (p *stubSubagentProvider) Generate(ctx context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	if p.fn != nil {
		return p.fn(ctx, req)
	}
	return &provider.GenerateResponse{Content: p.reply}, nil
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmds := [][]string{
		{"git", "init"},
		{"git", "config", "user.email", "test@example.com"},
		{"git", "config", "user.name", "Test User"},
		{"git", "config", "commit.gpgsign", "false"},
	}
	for _, args := range cmds {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v failed: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"git", "add", "README.md"},
		{"git", "commit", "-m", "initial commit"},
	} {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v failed: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestInvokeSubagentWorktreeIsolation(t *testing.T) {
	repoDir := initTempGitRepo(t)
	prov := &stubSubagentProvider{reply: "isolated work complete"}
	reg := tools.NewRegistry(10000)

	sub := NewInvokeSubagentTool(SubagentToolConfig{
		ParentRegistry: reg,
		Provider:       prov,
		Model:          "gpt-test",
		WorkspaceDir:   repoDir,
	})

	// Invalid isolation should fail before consuming quota
	if _, err := sub.Execute(context.Background(), json.RawMessage(`{"task":"hi","isolation":"docker"}`)); err == nil {
		t.Fatal("expected error for invalid isolation mode")
	}
	if sub.CallCount() != 0 {
		t.Fatalf("expected callCount=0 after invalid isolation, got %d", sub.CallCount())
	}

	// Valid worktree isolation should create a worktree and report its path/branch
	out, err := sub.Execute(context.Background(), json.RawMessage(`{"task":"inspect repo","role":"researcher","isolation":"worktree"}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "Status: success") {
		t.Fatalf("expected success status, got:\n%s", out)
	}
	if !strings.Contains(out, "Worktree: ") || !strings.Contains(out, ".buddy/worktrees/sub-") {
		t.Fatalf("expected Worktree path in summary, got:\n%s", out)
	}
	if !strings.Contains(out, "Branch: buddy/sub-") {
		t.Fatalf("expected Branch name in summary, got:\n%s", out)
	}
}

func TestInvokeSubagentPropagatesPolicyRulesAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewWriteFileTool(dir))

	var step atomic.Int32
	prov := &stubSubagentProvider{
		fn: func(ctx context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if step.Add(1) == 1 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{
							ID:        "call-1",
							Name:      "write_file",
							Arguments: `{"path":"a.txt","content":"hello"}`,
						},
					},
				}, nil
			}
			return &provider.GenerateResponse{Content: "done"}, nil
		},
	}

	var diagCalled atomic.Int32
	sub := NewInvokeSubagentTool(SubagentToolConfig{
		ParentRegistry: reg,
		Provider:       prov,
		Model:          "gpt-test",
		WorkspaceDir:   dir,
	})
	sub.SetExecutionPolicy(policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "enabled"})
	sub.SetPermissionRules(&policy.PermissionRules{Allow: []string{"write_file(*)"}})
	sub.SetPostEditDiagnostics(func(ctx context.Context, paths []string) string {
		diagCalled.Add(1)
		return "no errors"
	})

	out, err := sub.Execute(context.Background(), json.RawMessage(`{"task":"write a.txt","role":"worker"}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "Status: success") {
		t.Fatalf("expected success, got:\n%s", out)
	}
	if diagCalled.Load() != 1 {
		t.Fatalf("expected postEditDiagnostics to be called once in child engine, got %d", diagCalled.Load())
	}
}

func TestInvokeSubagentCustomAgentModifiedFilesRollup(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewWriteFileTool(dir))
	tracker := history.NewStateTracker("test goal", nil)

	var step atomic.Int32
	prov := &stubSubagentProvider{
		fn: func(ctx context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if step.Add(1) == 1 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{
							ID:        "call-w",
							Name:      "write_file",
							Arguments: `{"path":"custom.txt","content":"data"}`,
						},
					},
				}, nil
			}
			return &provider.GenerateResponse{Content: "wrote custom.txt"}, nil
		},
	}

	sub := NewInvokeSubagentTool(SubagentToolConfig{
		ParentRegistry: reg,
		ParentTracker:  tracker,
		Provider:       prov,
		Model:          "gpt-test",
		WorkspaceDir:   dir,
		CustomAgents: []ext.CustomAgent{
			{Name: "implementer", ReadOnly: false},
		},
	})

	out, err := sub.Execute(context.Background(), json.RawMessage(`{"task":"create custom.txt","role":"implementer"}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "Status: success") {
		t.Fatalf("expected success, got:\n%s", out)
	}

	data := tracker.ExportData()
	found := false
	for p := range data.ModifiedFiles {
		if strings.HasSuffix(p, "custom.txt") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected custom.txt to be rolled up into parent tracker, got files: %+v", data.ModifiedFiles)
	}
}

func TestResolveSubagentProvider(t *testing.T) {
	parent := &stubSubagentProvider{reply: "parent"}

	// Same model stays on parent
	p, m := resolveSubagentProvider(parent, "gpt-4o", "gpt-4o")
	if p != parent || m != "gpt-4o" {
		t.Fatalf("expected parent provider for same model, got %v %q", p, m)
	}

	// Missing API key falls back to parent
	t.Setenv("ANTHROPIC_API_KEY", "")
	p, m = resolveSubagentProvider(parent, "gpt-4o", "claude-3-7-sonnet-20250219")
	if p != parent || m != "claude-3-7-sonnet-20250219" {
		t.Fatalf("expected fallback to parent provider when ANTHROPIC_API_KEY empty, got %v %q", p, m)
	}

	// With ANTHROPIC_API_KEY set, switches provider and strips optional prefix
	t.Setenv("ANTHROPIC_API_KEY", "test-key-not-real")
	p, m = resolveSubagentProvider(parent, "gpt-4o", "anthropic/claude-3-7-sonnet-20250219")
	if p == parent {
		t.Fatal("expected new anthropic provider when ANTHROPIC_API_KEY is set")
	}
	if m != "claude-3-7-sonnet-20250219" {
		t.Fatalf("expected stripped model name, got %q", m)
	}

	// With GEMINI_API_KEY set, switches provider for gemini-* model
	t.Setenv("GEMINI_API_KEY", "test-gemini-key")
	p, m = resolveSubagentProvider(parent, "gpt-4o", "gemini-2.5-pro")
	if p == parent {
		t.Fatal("expected new gemini provider when GEMINI_API_KEY is set")
	}
	if m != "gemini-2.5-pro" {
		t.Fatalf("expected model gemini-2.5-pro, got %q", m)
	}
}
