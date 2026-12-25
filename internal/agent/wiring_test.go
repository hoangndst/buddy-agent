package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/lsp"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type hookTestProvider struct {
	step        int
	toolResults []string
}

func (p *hookTestProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	p.step++
	if p.step == 1 {
		return &provider.GenerateResponse{
			ToolCalls: []provider.ToolCall{
				{
					ID:        "tc_blocked",
					Name:      "write_file",
					Arguments: `{"path":"blocked.txt","content":"nope"}`,
				},
			},
		}, nil
	}
	for _, msg := range req.Messages {
		if msg.OfTool != nil && msg.OfTool.Content.OfString.Valid() {
			p.toolResults = append(p.toolResults, msg.OfTool.Content.OfString.Value)
		}
	}
	return &provider.GenerateResponse{
		Content: "recovered after hook block",
	}, nil
}

func (p *hookTestProvider) Protocol() string { return "mock" }

func TestEnginePreToolUseHookBlockReturnsErrorWithoutCrashingTurn(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewWriteFileTool(dir))

	runner := hooks.NewRunner(&hooks.Config{
		Hooks: map[hooks.Event][]hooks.MatchRule{
			hooks.EventPreToolUse: {
				{
					Matcher: "write_file",
					Hooks: []hooks.HookCommand{
						{Command: `echo "policy violation: cannot write blocked.txt" >&2; exit 2`},
					},
				},
			},
		},
	}, hooks.WithWorkDir(dir))

	prov := &hookTestProvider{}
	eng := NewEngine(prov, "test-model", 5, reg, nil, nil,
		WithWorkspaceDir(dir),
		WithHookRunner(runner),
	)

	res, err := eng.Run(context.Background(), "write a file")
	if err != nil {
		t.Fatalf("expected turn to recover from PreToolUse exit-2 block, got error: %v", err)
	}
	if res != "recovered after hook block" {
		t.Fatalf("unexpected final response: %q", res)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "blocked.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("blocked write_file tool still created file: %v", statErr)
	}
	if len(prov.toolResults) == 0 || !strings.Contains(prov.toolResults[0], "policy violation: cannot write blocked.txt") {
		t.Fatalf("expected stderr feedback returned to model, got: %v", prov.toolResults)
	}
}

func TestEngineLifecycleHooksFireSessionAndSubagentEvents(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "hooks.log")

	runner := hooks.NewRunner(&hooks.Config{
		Hooks: map[hooks.Event][]hooks.MatchRule{
			hooks.EventSessionStart: {
				{Hooks: []hooks.HookCommand{{Command: `echo "SessionStart" >> "` + logFile + `"`}}},
			},
			hooks.EventUserPromptSubmit: {
				{Hooks: []hooks.HookCommand{{Command: `echo "UserPromptSubmit" >> "` + logFile + `"`}}},
			},
			hooks.EventPostToolUse: {
				{Matcher: "read_file", Hooks: []hooks.HookCommand{{Command: `echo "PostToolUse:read_file" >> "` + logFile + `"`}}},
			},
			hooks.EventSubagentStop: {
				{Hooks: []hooks.HookCommand{{Command: `echo "SubagentStop" >> "` + logFile + `"`}}},
			},
		},
	}, hooks.WithWorkDir(dir))

	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewReadFileTool(dir))

	childProv := &staticResponseProvider{content: "child findings"}
	subTool := NewInvokeSubagentTool(SubagentToolConfig{
		Depth:          0,
		ParentRegistry: reg,
		Provider:       childProv,
		Model:          "test-model",
		WorkspaceDir:   dir,
	})
	reg.Register(subTool)

	parentProv := &sequenceProvider{
		responses: []*provider.GenerateResponse{
			{
				ToolCalls: []provider.ToolCall{
					{ID: "tc1", Name: "read_file", Arguments: `{"path":"hello.txt"}`},
					{ID: "tc2", Name: "invoke_subagent", Arguments: `{"task":"inspect","role":"researcher"}`},
				},
			},
			{
				Content: "all done",
			},
		},
	}

	eng := NewEngine(parentProv, "test-model", 5, reg, nil, nil,
		WithWorkspaceDir(dir),
		WithHookRunner(runner),
	)

	if _, err := eng.Run(context.Background(), "check repo"); err != nil {
		t.Fatalf("engine run failed: %v", err)
	}

	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read hook log: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"SessionStart", "UserPromptSubmit", "PostToolUse:read_file", "SubagentStop"} {
		if !strings.Contains(content, want) {
			t.Fatalf("expected %q in hook log, got:\n%s", want, content)
		}
	}
}

type staticResponseProvider struct {
	content string
}

func (p *staticResponseProvider) Generate(_ context.Context, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
	return &provider.GenerateResponse{Content: p.content}, nil
}

func (p *staticResponseProvider) Protocol() string { return "mock" }

type sequenceProvider struct {
	responses []*provider.GenerateResponse
	idx       int
}

func (p *sequenceProvider) Generate(_ context.Context, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
	if p.idx >= len(p.responses) {
		return &provider.GenerateResponse{Content: "done"}, nil
	}
	resp := p.responses[p.idx]
	p.idx++
	return resp, nil
}

func (p *sequenceProvider) Protocol() string { return "mock" }

type hintedMCPTool struct {
	name     string
	hint     bool
	hintSet  bool
	inFlight *atomic.Int32
	maxConc  *atomic.Int32
}

func (m *hintedMCPTool) Name() string        { return m.name }
func (m *hintedMCPTool) Description() string { return "mock mcp tool" }
func (m *hintedMCPTool) Parameters() any     { return map[string]any{"type": "object"} }
func (m *hintedMCPTool) ReadOnlyHint() (bool, bool) {
	return m.hint, m.hintSet
}
func (m *hintedMCPTool) IsReadOnly() bool { return m.hintSet && m.hint }
func (m *hintedMCPTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	if m.inFlight != nil && m.maxConc != nil {
		cur := m.inFlight.Add(1)
		for {
			prev := m.maxConc.Load()
			if cur <= prev || m.maxConc.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		m.inFlight.Add(-1)
	}
	return "ok", nil
}

func TestReadOnlyInterfacesHonoredByParallelEngineAndResearcherSubagent(t *testing.T) {
	dir := t.TempDir()
	memMgr := memory.NewManager(dir)
	lspMgr := lsp.NewManager(lsp.ManagerConfig{IdleTimeout: -1})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = lspMgr.Shutdown(ctx)
		cancel()
	}()

	var inFlight, maxConc atomic.Int32
	mcpReadOnlyCustomName := &hintedMCPTool{
		name:     "mcp_db_sql_query_exec", // contains "exec", but explicitly marked ReadOnlyHint=true
		hint:     true,
		hintSet:  true,
		inFlight: &inFlight,
		maxConc:  &maxConc,
	}
	mcpMutatingDisguised := &hintedMCPTool{
		name:    "mcp_db_get_record", // contains "get", but explicitly marked ReadOnlyHint=false
		hint:    false,
		hintSet: true,
	}

	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewReadFileTool(dir))
	reg.Register(tools.NewGlobTool(dir))
	reg.Register(memory.NewLoadSkillTool(memMgr))
	reg.Register(memory.NewManageSkillTool(memMgr))
	reg.Register(persistence.NewRecallSessionsTool(nil, nil))
	lsp.RegisterTools(reg, lspMgr, dir)
	reg.Register(mcpReadOnlyCustomName)
	reg.Register(mcpMutatingDisguised)

	// 1. Verify researcher subagent registry gating
	sub := NewInvokeSubagentTool(SubagentToolConfig{ParentRegistry: reg})
	researcherReg := sub.buildChildRegistry("researcher")

	for _, wantAllowed := range []string{
		"read_file", "glob", "load_skill", "recall_sessions",
		"lsp_diagnostics", "lsp_definition", "lsp_references", "lsp_hover",
		"mcp_db_sql_query_exec",
	} {
		if _, ok := researcherReg.Get(wantAllowed); !ok {
			t.Fatalf("expected researcher registry to allow %q", wantAllowed)
		}
	}
	for _, wantBlocked := range []string{"manage_skill", "mcp_db_get_record"} {
		if _, ok := researcherReg.Get(wantBlocked); ok {
			t.Fatalf("expected researcher registry to block %q", wantBlocked)
		}
	}

	// 2. Verify worker subagent also bars manage_skill
	workerReg := sub.buildChildRegistry("worker")
	if _, ok := workerReg.Get("manage_skill"); ok {
		t.Fatal("expected worker subagent registry to bar manage_skill")
	}

	// 3. Verify engine parallelizes ReadOnly() / IsReadOnly() tools safely
	prov := &sequenceProvider{
		responses: []*provider.GenerateResponse{
			{
				ToolCalls: []provider.ToolCall{
					{ID: "p1", Name: "mcp_db_sql_query_exec", Arguments: `{}`},
					{ID: "p2", Name: "mcp_db_sql_query_exec", Arguments: `{}`},
				},
			},
			{Content: "parallel complete"},
		},
	}
	eng := NewEngine(prov, "test-model", 3, reg, nil, nil, WithWorkspaceDir(dir))
	if _, err := eng.Run(context.Background(), "run read-only mcp calls"); err != nil {
		t.Fatalf("engine run failed: %v", err)
	}
	if maxConc.Load() < 2 {
		t.Fatalf("expected concurrent execution for ReadOnlyHint=true MCP tools, max concurrency = %d", maxConc.Load())
	}
	if !isConcurrentSafeTool(persistence.NewRecallSessionsTool(nil, nil)) {
		t.Fatal("expected recall_sessions to be concurrent-safe via ReadOnly()")
	}
	if !isConcurrentSafeTool(memory.NewLoadSkillTool(memMgr)) {
		t.Fatal("expected load_skill to be concurrent-safe via IsReadOnly()")
	}
	if isConcurrentSafeTool(memory.NewManageSkillTool(memMgr)) {
		t.Fatal("expected manage_skill NOT to be concurrent-safe")
	}
}

func TestBashCommandPatternMatchingAndValidation(t *testing.T) {
	if err := ValidateBashCommandPattern("go test *", "go test ./internal/agent/..."); err != nil {
		t.Fatalf("expected valid prefix glob pattern, got: %v", err)
	}
	if !MatchBashCommandPattern("go test *", "go test -race ./internal/daemon/...") {
		t.Fatal("expected 'go test *' to match 'go test -race ./internal/daemon/...'")
	}
	if MatchBashCommandPattern("go test *", "go test ./... && rm -rf /") {
		t.Fatal("expected shell chaining to be rejected by glob pattern")
	}
	if MatchBashCommandPattern("go test *", "go test ./...; echo pwn") {
		t.Fatal("expected semicolon chaining to be rejected by glob pattern")
	}
	if MatchBashCommandPattern("go test *", "go test . & whoami") {
		t.Fatal("expected background '&' command separator to be rejected by glob pattern")
	}
	if MatchBashCommandPattern("go test *", "go test . > /tmp/pwn") {
		t.Fatal("expected redirection '>' to be rejected by glob pattern")
	}
	if MatchBashCommandPattern("go test *", "go test . <(whoami)") {
		t.Fatal("expected process substitution '<(' to be rejected by glob pattern")
	}
	if err := ValidateBashCommandPattern("*", "go test ./..."); err == nil {
		t.Fatal("expected bare '*' wildcard to be rejected")
	}
	if err := ValidateBashCommandPattern("git", "git status"); err == nil {
		t.Fatal("expected non-wildcard prefix 'git' not matching exact 'git status' to be rejected")
	}
}
