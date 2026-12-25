package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

type phaseEProvider struct {
	mu      sync.Mutex
	calls   int
	reqs    []provider.GenerateRequest
	respond func(call int, req provider.GenerateRequest) (*provider.GenerateResponse, error)
}

func (p *phaseEProvider) Protocol() string { return "test" }

func (p *phaseEProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.reqs = append(p.reqs, req)
	fn := p.respond
	p.mu.Unlock()
	return fn(n, req)
}

type staticCompactionClient struct {
	mu         sync.Mutex
	lastPrompt string
}

func (c *staticCompactionClient) CreateChatCompletion(_ context.Context, params openai.ChatCompletionNewParams, _ ...option.RequestOption) (*openai.ChatCompletion, error) {
	c.mu.Lock()
	for _, m := range params.Messages {
		if m.OfUser != nil && m.OfUser.Content.OfString.Valid() {
			c.lastPrompt = m.OfUser.Content.OfString.Value
		}
	}
	c.mu.Unlock()
	return &openai.ChatCompletion{
		Choices: []openai.ChatCompletionChoice{
			{Message: openai.ChatCompletionMessage{Role: "assistant", Content: "compacted summary"}},
		},
	}, nil
}

func TestEnginePersistsCacheTokensToSQLite(t *testing.T) {
	store, err := persistence.NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	tmp := t.TempDir()
	reg := tools.NewRegistry(0)
	if err := os.WriteFile(filepath.Join(tmp, "a.txt"), []byte("hello"), 0600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	reg.Register(tools.NewReadFileTool(tmp))

	prov := &phaseEProvider{
		respond: func(call int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if call == 1 {
				return &provider.GenerateResponse{
					Content: "reading",
					ToolCalls: []provider.ToolCall{
						{ID: "tc1", Name: "read_file", Arguments: `{"path":"a.txt"}`},
					},
					Usage: provider.TokenUsage{
						PromptTokens:     100,
						CompletionTokens: 20,
						CacheReadTokens:  800,
						CacheWriteTokens: 50,
						TotalTokens:      120,
					},
				}, nil
			}
			return &provider.GenerateResponse{
				Content: "done",
				Usage: provider.TokenUsage{
					PromptTokens:     60,
					CompletionTokens: 15,
					CacheReadTokens:  900,
					CacheWriteTokens: 25,
					TotalTokens:      75,
				},
			}, nil
		},
	}

	eng := NewEngine(prov, "claude-sonnet-4", 5, reg, nil, nil,
		WithStore(store),
		WithWorkspaceDir(tmp),
		WithSystemPromptOverride("sys"),
	)
	if _, err := eng.Run(context.Background(), "check a.txt"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	res := eng.LastExecutionResult()
	if res == nil {
		t.Fatal("expected LastExecutionResult")
	}
	if res.TokenUsage.CacheReadTokens != 1700 || res.TokenUsage.CacheWriteTokens != 75 {
		t.Fatalf("unexpected execution cache usage: read=%d write=%d", res.TokenUsage.CacheReadTokens, res.TokenUsage.CacheWriteTokens)
	}

	sess, err := store.GetSession(context.Background(), res.SessionID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sess.TokenUsage.CacheReadTokens != 1700 || sess.TokenUsage.CacheWriteTokens != 75 {
		t.Fatalf("unexpected persisted session cache usage: read=%d write=%d", sess.TokenUsage.CacheReadTokens, sess.TokenUsage.CacheWriteTokens)
	}

	turns, err := store.GetAllTurns(context.Background(), res.SessionID)
	if err != nil || len(turns) != 2 {
		t.Fatalf("GetAllTurns: err=%v len=%d", err, len(turns))
	}
	if turns[0].TokenUsage.CacheReadTokens != 800 || turns[0].TokenUsage.CacheWriteTokens != 50 {
		t.Fatalf("turn 0 cache tokens mismatch: %+v", turns[0].TokenUsage)
	}
	if turns[1].TokenUsage.CacheReadTokens != 900 || turns[1].TokenUsage.CacheWriteTokens != 25 {
		t.Fatalf("turn 1 cache tokens mismatch: %+v", turns[1].TokenUsage)
	}
}

func TestEngineAcceptEditsAutoApprovesEditsOnly(t *testing.T) {
	tmp := t.TempDir()
	pol := policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled"}
	reg := tools.NewRegistry(0)
	reg.Register(tools.NewWriteFileTool(tmp))
	reg.Register(tools.NewEditFileTool(tmp))
	reg.Register(tools.NewApplyPatchTool(tmp))
	reg.Register(tools.NewBashTool(tmp, 10*time.Second, tools.WithShellPolicy(pol)))

	var intercepted []string
	eng := NewEngine(&phaseEProvider{}, "gpt-4o", 5, reg, nil, nil,
		WithWorkspaceDir(tmp),
		WithExecutionPolicy(pol),
		WithToolInterceptor(func(_ context.Context, tool string, _ json.RawMessage) (bool, json.RawMessage, error) {
			intercepted = append(intercepted, tool)
			return false, nil, &ToolDeniedError{Reason: "must prompt"}
		}),
	)

	eng.SetAcceptEdits(true)
	if !eng.AcceptEdits() {
		t.Fatal("expected AcceptEdits() true")
	}

	for _, toolName := range []string{"write_file", "edit_file", "apply_patch"} {
		allow, _, err := eng.toolInterceptor(context.Background(), toolName, json.RawMessage(`{}`))
		if !allow || err != nil {
			t.Fatalf("expected %s to auto-approve under AcceptEdits, got allow=%v err=%v", toolName, allow, err)
		}
	}
	if len(intercepted) != 0 {
		t.Fatalf("expected no interceptor calls for edit tools, got %v", intercepted)
	}

	// bash must still be gated.
	allow, _, err := eng.toolInterceptor(context.Background(), "bash", json.RawMessage(`{"command":"echo hi"}`))
	if allow || err == nil || len(intercepted) != 1 || intercepted[0] != "bash" {
		t.Fatalf("expected bash to stay gated under AcceptEdits, got allow=%v err=%v intercepted=%v", allow, err, intercepted)
	}

	// PlanMode overrides AcceptEdits.
	eng.SetPlanMode(true)
	allow, _, err = eng.toolInterceptor(context.Background(), "write_file", json.RawMessage(`{}`))
	if allow || err == nil {
		t.Fatalf("expected PlanMode to block write_file even when AcceptEdits is true, got allow=%v err=%v", allow, err)
	}
}

func TestEngineAllSixNewHookEventsFire(t *testing.T) {
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "hooks.log")
	appendCmd := func(label string) string {
		return "printf '" + label + "\\n' >> " + logPath
	}

	cfg := &hooks.Config{
		Hooks: map[hooks.Event][]hooks.MatchRule{
			hooks.EventStop:               {{Hooks: []hooks.HookCommand{{Command: appendCmd("Stop")}}}},
			hooks.EventSessionEnd:         {{Hooks: []hooks.HookCommand{{Command: appendCmd("SessionEnd")}}}},
			hooks.EventPreCompact:         {{Hooks: []hooks.HookCommand{{Command: appendCmd("PreCompact")}}}},
			hooks.EventNotification:       {{Hooks: []hooks.HookCommand{{Command: appendCmd("Notification")}}}},
			hooks.EventPermissionRequest:  {{Hooks: []hooks.HookCommand{{Command: appendCmd("PermissionRequest")}}}},
			hooks.EventPostToolUseFailure: {{Hooks: []hooks.HookCommand{{Command: appendCmd("PostToolUseFailure")}}}},
		},
	}
	runner := hooks.NewRunner(cfg)

	reg := tools.NewRegistry(0)
	reg.Register(tools.NewBashTool(tmp, 10*time.Second))

	prov := &phaseEProvider{
		respond: func(call int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if call == 1 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{ID: "tc_fail", Name: "bash", Arguments: `{"command":"exit 3"}`},
					},
				}, nil
			}
			return &provider.GenerateResponse{Content: "finished"}, nil
		},
	}
	compClient := &staticCompactionClient{}

	eng := NewEngine(prov, "gpt-4o", 5, reg, nil, nil,
		WithWorkspaceDir(tmp),
		WithSystemPromptOverride("sys"),
		WithHookRunner(runner),
		WithCompletionClient(compClient),
		WithWorkingTailSize(1),
		WithToolInterceptor(func(_ context.Context, _ string, _ json.RawMessage) (bool, json.RawMessage, error) {
			return true, nil, nil
		}),
	)

	if _, err := eng.Run(context.Background(), "run failing bash"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, _, err := eng.ForceCompactWithInstructions(context.Background(), "keep auth notes"); err != nil {
		t.Fatalf("ForceCompactWithInstructions: %v", err)
	}
	if !strings.Contains(compClient.lastPrompt, "<focus_instructions>\nkeep auth notes\n</focus_instructions>") {
		t.Fatalf("expected focus instructions sent to compaction client, got:\n%s", compClient.lastPrompt)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read hooks log: %v", err)
	}
	logText := string(raw)
	for _, want := range []string{
		"PermissionRequest",
		"PostToolUseFailure",
		"Stop",
		"SessionEnd",
		"PreCompact",
		"Notification",
	} {
		if !strings.Contains(logText, want) {
			t.Errorf("expected hook event %q to fire; log:\n%s", want, logText)
		}
	}
}

func TestEngineSideQuestionIsEphemeral(t *testing.T) {
	store, err := persistence.NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	prov := &phaseEProvider{
		respond: func(_ int, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if len(req.Tools) != 0 {
				t.Errorf("expected SideQuestion to send no tools, got %d", len(req.Tools))
			}
			return &provider.GenerateResponse{Content: "42 is the answer"}, nil
		},
	}

	eng := NewEngine(prov, "gpt-4o", 5, tools.NewRegistry(0), nil, nil,
		WithStore(store),
		WithSystemPromptOverride("sys"),
	)
	sess, err := eng.NewHistorySession("main task")
	if err != nil {
		t.Fatalf("NewHistorySession: %v", err)
	}
	sessID := "conv_btw_1"
	if err := store.CreateSession(context.Background(), &persistence.SessionRecord{
		ID:         sessID,
		Status:     persistence.StatusRunning,
		Task:       "main task",
		Model:      "gpt-4o",
		WorkingDir: t.TempDir(),
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	eng.SetActiveSession(sessID, sess)

	beforeBlocks := sess.BlockCount()
	beforeMsgs := len(sess.CompileMessages())

	answer, err := eng.SideQuestion(context.Background(), "what is the answer?")
	if err != nil {
		t.Fatalf("SideQuestion: %v", err)
	}
	if answer != "42 is the answer" {
		t.Fatalf("unexpected SideQuestion answer: %q", answer)
	}

	if sess.BlockCount() != beforeBlocks || len(sess.CompileMessages()) != beforeMsgs {
		t.Fatalf("SideQuestion mutated history.Session: blocks %d->%d msgs %d->%d",
			beforeBlocks, sess.BlockCount(), beforeMsgs, len(sess.CompileMessages()))
	}
	turns, err := store.GetAllTurns(context.Background(), sessID)
	if err != nil || len(turns) != 0 {
		t.Fatalf("SideQuestion mutated SQLite turns: err=%v len=%d", err, len(turns))
	}
}
