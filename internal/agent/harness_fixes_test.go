package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/repomap"
	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
)

func TestApprovalArguments_BashPreservesBackgroundAndTimeout(t *testing.T) {
	raw := json.RawMessage(`{"command":"sleep 10","background":true,"timeout":30}`)
	display, canonical, err := ApprovalArguments("bash", raw)
	if err != nil {
		t.Fatalf("ApprovalArguments error: %v", err)
	}
	if display["command"] != "sleep 10" {
		t.Fatalf("command = %v, want sleep 10", display["command"])
	}
	if display["background"] != true {
		t.Fatalf("display background = %v, want true", display["background"])
	}
	if display["timeout"] != float64(30) {
		t.Fatalf("display timeout = %v, want 30", display["timeout"])
	}
	var roundtrip map[string]any
	if err := json.Unmarshal(canonical, &roundtrip); err != nil {
		t.Fatalf("unmarshal canonical: %v", err)
	}
	if roundtrip["background"] != true {
		t.Fatalf("canonical background = %v, want true", roundtrip["background"])
	}
	if roundtrip["timeout"] != float64(30) {
		t.Fatalf("canonical timeout = %v, want 30", roundtrip["timeout"])
	}
}

func TestAuthorize_AllowsRegisteredWorkspaceTools(t *testing.T) {
	dir := t.TempDir()
	bgMgr := tools.NewBackgroundShellManager(dir)
	defer func() { _ = bgMgr.Close() }()

	// Workspace-write policy with network enabled
	p := policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "enabled"}
	reg := tools.NewRegistry(4096)
	reg.Register(repomap.NewRepoMapTool(dir))
	reg.Register(tools.NewTodoWriteTool(nil))
	reg.Register(tools.NewBashOutputTool(bgMgr))
	reg.Register(tools.NewBashKillTool(bgMgr))
	reg.Register(tools.NewWebFetchTool())
	reg.Register(tools.NewWebSearchTool())

	prompted := map[string]int{}
	e := NewEngine(nil, "test", 1, reg, nil, nil, WithExecutionPolicy(p))
	e.SetToolInterceptor(func(_ context.Context, name string, _ json.RawMessage) (bool, json.RawMessage, error) {
		prompted[name]++
		return true, nil, nil
	})

	// repo_map is workspace-confined read-only -> auto-approved without prompt.
	if ok, _, err := e.toolInterceptor(t.Context(), "repo_map", json.RawMessage(`{}`)); !ok || err != nil {
		t.Fatalf("repo_map should be allowed, got ok=%v err=%v", ok, err)
	}
	if prompted["repo_map"] != 0 {
		t.Fatalf("repo_map should auto-approve without prompt, got %d prompts", prompted["repo_map"])
	}

	// todo_write, bash_output, bash_kill allowed under workspace-write.
	for _, name := range []string{"todo_write", "bash_output", "bash_kill"} {
		if ok, _, err := e.toolInterceptor(t.Context(), name, json.RawMessage(`{}`)); !ok || err != nil {
			t.Fatalf("%s should be allowed under workspace-write, got ok=%v err=%v", name, ok, err)
		}
	}

	// web_fetch, web_search allowed when Network == "enabled".
	for _, name := range []string{"web_fetch", "web_search"} {
		if ok, _, err := e.toolInterceptor(t.Context(), name, json.RawMessage(`{}`)); !ok || err != nil {
			t.Fatalf("%s should be allowed when network=enabled, got ok=%v err=%v", name, ok, err)
		}
	}

	// Under read-only + network disabled, todo_write/bash_output/bash_kill and web tools are denied.
	ro := policy.Policy{Sandbox: "read-only", Approval: "on-request", Network: "disabled"}
	roEngine := NewEngine(nil, "test", 1, reg, nil, nil, WithExecutionPolicy(ro))
	roEngine.SetToolInterceptor(func(context.Context, string, json.RawMessage) (bool, json.RawMessage, error) {
		return true, nil, nil
	})
	for _, name := range []string{"todo_write", "bash_output", "bash_kill", "web_fetch", "web_search"} {
		if ok, _, _ := roEngine.toolInterceptor(t.Context(), name, json.RawMessage(`{}`)); ok {
			t.Fatalf("%s should be denied under read-only/network-disabled", name)
		}
	}
}

type harnessFixProvider struct {
	mu       sync.Mutex
	requests []provider.GenerateRequest
	steps    []*provider.GenerateResponse
}

func (s *harnessFixProvider) Protocol() string { return "scripted" }

func (s *harnessFixProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	if len(s.steps) == 0 {
		return &provider.GenerateResponse{Content: "done", Protocol: "scripted"}, nil
	}
	resp := s.steps[0]
	s.steps = s.steps[1:]
	return resp, nil
}

func TestPermissionRules_EnforcedInParallelReadOnlyBatch(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("hello world"), 0600)
	_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET_KEY=topsecret"), 0600)
	_ = os.MkdirAll(filepath.Join(dir, "secrets"), 0700)
	_ = os.WriteFile(filepath.Join(dir, "secrets", "api.key"), []byte("API=xyz"), 0600)
	_ = os.WriteFile(filepath.Join(dir, "ask.txt"), []byte("needs approval"), 0600)

	reg := tools.NewRegistry(8192)
	reg.Register(tools.NewReadFileTool(dir))

	prov := &harnessFixProvider{
		steps: []*provider.GenerateResponse{
			{
				Protocol: "scripted",
				ToolCalls: []provider.ToolCall{
					{ID: "c1", Name: "read_file", Arguments: `{"path":"ok.txt"}`},
					{ID: "c2", Name: "read_file", Arguments: `{"path":".env"}`},
					{ID: "c3", Name: "read_file", Arguments: `{"path":"secrets/api.key"}`},
					{ID: "c4", Name: "read_file", Arguments: `{"path":"ask.txt"}`},
				},
			},
			{Content: "finished", Protocol: "scripted"},
		},
	}

	rules := &policy.PermissionRules{
		Deny: []string{"Read(.env)", "Read(secrets/**)"},
		Ask:  []string{"Read(ask.txt)"},
	}

	var asked []string
	var resultsMu sync.Mutex
	results := make(map[string]string)

	e := NewEngine(prov, "test-model", 5, reg, nil, func(ev Event) {
		if ev.Type == EventToolResult {
			resultsMu.Lock()
			results[ev.ToolCallID] = ev.ToolResult
			resultsMu.Unlock()
		}
	},
		WithWorkspaceDir(dir),
		WithExecutionPolicy(policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled"}),
		WithPermissionRules(rules),
	)
	e.SetToolInterceptor(func(_ context.Context, _ string, raw json.RawMessage) (bool, json.RawMessage, error) {
		var a struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(raw, &a)
		asked = append(asked, a.Path)
		return true, nil, nil
	})

	if _, err := e.Run(t.Context(), "read files"); err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if !strings.Contains(results["c1"], "hello world") {
		t.Fatalf("ok.txt should succeed, got: %q", results["c1"])
	}
	if strings.Contains(results["c2"], "topsecret") || !strings.Contains(results["c2"], "blocked by permission rule") {
		t.Fatalf(".env must be denied, got: %q", results["c2"])
	}
	if strings.Contains(results["c3"], "API=xyz") || !strings.Contains(results["c3"], "blocked by permission rule") {
		t.Fatalf("secrets/api.key must be denied, got: %q", results["c3"])
	}
	if !strings.Contains(results["c4"], "needs approval") {
		t.Fatalf("ask.txt should succeed after prompt approval, got: %q", results["c4"])
	}
	if len(asked) != 1 || asked[0] != "ask.txt" {
		t.Fatalf("expected interceptor prompt only for ask.txt, got %v", asked)
	}
}

func TestEngine_ReplaysThinkingSignaturesAcrossToolTurns(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0600)

	reg := tools.NewRegistry(4096)
	reg.Register(tools.NewReadFileTool(dir))

	prov := &harnessFixProvider{
		steps: []*provider.GenerateResponse{
			{
				Protocol: "anthropic",
				ThinkingBlocks: []provider.ThinkingBlock{
					{Thinking: "step 1 thought", Signature: "sig_ant_123"},
				},
				ToolCalls: []provider.ToolCall{
					{ID: "toolu_1", Name: "read_file", Arguments: `{"path":"a.txt"}`, ThoughtSignature: "sig_gem_456"},
				},
			},
			{Content: "done", Protocol: "anthropic"},
		},
	}

	e := NewEngine(prov, "claude", 3, reg, nil, nil, WithWorkspaceDir(dir))
	if _, err := e.Run(t.Context(), "go"); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(prov.requests) < 2 {
		t.Fatalf("expected 2 provider requests, got %d", len(prov.requests))
	}
	second := prov.requests[1]
	tbs := second.ThinkingBlocksByToolCall["toolu_1"]
	if len(tbs) != 1 || tbs[0].Signature != "sig_ant_123" || tbs[0].Thinking != "step 1 thought" {
		t.Fatalf("expected Anthropic thinking block replayed on turn 2, got %+v", second.ThinkingBlocksByToolCall)
	}
	if second.ThoughtSignaturesByToolCall["toolu_1"] != "sig_gem_456" {
		t.Fatalf("expected Gemini thoughtSignature replayed on turn 2, got %+v", second.ThoughtSignaturesByToolCall)
	}
}

func TestEngine_TracksApplyPatchAndReloadsPromptAfterSkillTools(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("old\n"), 0600)
	mem := memory.NewManager(dir)

	reg := tools.NewRegistry(8192)
	reg.Register(tools.NewApplyPatchTool(dir))
	reg.Register(tools.NewCreateSkillTool(mem))
	reg.Register(memory.NewManageSkillTool(mem))

	patchArgs := `{"files":[{"path":"hello.txt","action":"modify","hunks":[{"target":"old","replacement":"new"}]}]}`
	skillArgs := `{"name":"test-skill","instructions":"Do the special skill thing."}`

	prov := &harnessFixProvider{
		steps: []*provider.GenerateResponse{
			{
				Protocol: "scripted",
				ToolCalls: []provider.ToolCall{
					{ID: "p1", Name: "apply_patch", Arguments: patchArgs},
					{ID: "s1", Name: "create_skill", Arguments: skillArgs},
				},
			},
			{Content: "done", Protocol: "scripted"},
		},
	}

	e := NewEngine(prov, "test", 4, reg, mem, nil, WithWorkspaceDir(dir))
	if _, err := e.Run(t.Context(), "patch and create skill"); err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	res := e.LastExecutionResult()
	if res == nil {
		t.Fatal("expected execution result")
	}
	if _, ok := res.ModifiedFiles["hello.txt"]; !ok {
		t.Fatalf("expected apply_patch file hello.txt in ModifiedFiles, got %+v", res.ModifiedFiles)
	}

	if len(prov.requests) < 2 {
		t.Fatalf("expected 2 provider requests, got %d", len(prov.requests))
	}
	sysMsg := findSystemContent(prov.requests[1].Messages)
	if !strings.Contains(sysMsg, "test-skill") {
		t.Fatalf("expected reloaded system prompt to mention created skill test-skill, got: %q", sysMsg)
	}
}

func findSystemContent(msgs []openai.ChatCompletionMessageParamUnion) string {
	for _, m := range msgs {
		if m.OfSystem != nil && m.OfSystem.Content.OfString.Valid() {
			return m.OfSystem.Content.OfString.Value
		}
	}
	return ""
}
