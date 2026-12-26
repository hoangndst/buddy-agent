package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

func TestEngine_LiveReasoningDeltasAndFinalEvent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Check \"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"code.\"}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"All good.\"}}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":10}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		for _, ev := range events {
			_, _ = io.WriteString(w, ev)
		}
	}))
	defer srv.Close()

	prov := provider.NewAnthropicProvider(provider.AnthropicConfig{
		BaseURL:    srv.URL,
		APIKey:     "test",
		HTTPClient: srv.Client(),
	})

	var mu sync.Mutex
	var events []Event
	engine := NewEngine(
		prov,
		"claude-sonnet-4-20250514",
		3,
		tools.NewRegistry(1000),
		nil,
		func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		WithReasoningEffort("medium"),
		WithSystemPromptOverride("You are helpful."),
	)

	out, err := engine.Run(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Engine.Run failed: %v", err)
	}
	if out != "All good." {
		t.Fatalf("unexpected output: %q", out)
	}

	var reasoningDeltas []string
	var textDeltas []string
	var finalReasoning string
	firstDeltaIdx := -1
	finalReasoningIdx := -1

	mu.Lock()
	for i, ev := range events {
		switch ev.Type {
		case EventReasoningDelta:
			if firstDeltaIdx == -1 {
				firstDeltaIdx = i
			}
			reasoningDeltas = append(reasoningDeltas, ev.Content)
		case EventTextDelta:
			textDeltas = append(textDeltas, ev.Content)
		case EventReasoning:
			finalReasoningIdx = i
			finalReasoning = ev.Content
		}
	}
	mu.Unlock()

	if got := strings.Join(reasoningDeltas, "|"); got != "Check |code." {
		t.Fatalf("expected live reasoning deltas %q, got %q", "Check |code.", got)
	}
	if got := strings.Join(textDeltas, ""); got != "All good." {
		t.Fatalf("expected text deltas %q, got %q", "All good.", got)
	}
	if finalReasoning != "Check code." {
		t.Fatalf("expected final EventReasoning %q, got %q", "Check code.", finalReasoning)
	}
	if firstDeltaIdx == -1 || finalReasoningIdx == -1 || firstDeltaIdx >= finalReasoningIdx {
		t.Fatalf("expected EventReasoningDelta (%d) before EventReasoning (%d)", firstDeltaIdx, finalReasoningIdx)
	}
}

type queuedProvider struct {
	mu        sync.Mutex
	protocol  string
	responses []*provider.GenerateResponse
	reqs      []provider.GenerateRequest
}

func (s *queuedProvider) Protocol() string {
	if s.protocol != "" {
		return s.protocol
	}
	return "chat"
}

func (s *queuedProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, req)
	if len(s.responses) == 0 {
		return &provider.GenerateResponse{Content: "done", Protocol: s.Protocol()}, nil
	}
	resp := s.responses[0]
	s.responses = s.responses[1:]
	return resp, nil
}

func TestEngine_SetPlanModeBlocksMutatingAllowsReadOnly(t *testing.T) {
	dir := t.TempDir()
	samplePath := filepath.Join(dir, "readme.txt")
	if err := os.WriteFile(samplePath, []byte("hello from readme"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := policy.Policy{Sandbox: "full-access", Approval: "yolo", Network: "enabled"}
	reg := tools.NewRegistry(4000)
	reg.Register(tools.NewReadFileTool(dir))
	reg.Register(tools.NewWriteFileTool(dir))
	reg.Register(tools.NewBashTool(dir, 0, tools.WithShellPolicy(p)))

	prov := &queuedProvider{
		responses: []*provider.GenerateResponse{
			{
				Protocol: "chat",
				ToolCalls: []provider.ToolCall{
					{ID: "call_1", Name: "read_file", Arguments: `{"path":"readme.txt"}`},
					{ID: "call_2", Name: "write_file", Arguments: `{"path":"blocked.txt","content":"should not exist"}`},
					{ID: "call_3", Name: "bash", Arguments: `{"command":"echo should-not-run"}`},
				},
			},
			{
				Protocol: "chat",
				Content:  "Plan complete without mutating files.",
			},
		},
	}

	var mu sync.Mutex
	toolResults := make(map[string]string)
	engine := NewEngine(
		prov,
		"test-model",
		5,
		reg,
		nil,
		func(ev Event) {
			if ev.Type == EventToolResult {
				mu.Lock()
				toolResults[ev.ToolCallID] = ev.ToolResult
				mu.Unlock()
			}
		},
		WithExecutionPolicy(p),
		WithWorkspaceDir(dir),
		WithSystemPromptOverride("system"),
	)

	// Toggle plan mode on.
	engine.SetPlanMode(true)
	if !engine.PlanMode() {
		t.Fatal("expected PlanMode() to be true")
	}

	// Verify authorize directly blocks mutating tools even under full-access/yolo.
	if allow, _, err := engine.toolInterceptor(context.Background(), "write_file", json.RawMessage(`{}`)); allow || err == nil {
		t.Fatalf("expected write_file blocked in plan mode, got allow=%v err=%v", allow, err)
	}
	if allow, _, err := engine.toolInterceptor(context.Background(), "read_file", json.RawMessage(`{}`)); !allow || err != nil {
		t.Fatalf("expected read_file allowed in plan mode, got allow=%v err=%v", allow, err)
	}

	// Run full loop: read_file succeeds, write_file and bash are cleanly blocked.
	out, err := engine.Run(context.Background(), "inspect and plan")
	if err != nil {
		t.Fatalf("Engine.Run failed in plan mode: %v", err)
	}
	if out != "Plan complete without mutating files." {
		t.Fatalf("unexpected output: %q", out)
	}

	if _, err := os.Stat(filepath.Join(dir, "blocked.txt")); !os.IsNotExist(err) {
		t.Fatal("blocked.txt should not have been created in plan mode")
	}

	mu.Lock()
	readRes := toolResults["call_1"]
	writeRes := toolResults["call_2"]
	bashRes := toolResults["call_3"]
	mu.Unlock()

	if !strings.Contains(readRes, "hello from readme") {
		t.Fatalf("expected read_file to succeed, got %q", readRes)
	}
	if !strings.Contains(strings.ToLower(writeRes), "plan mode") {
		t.Fatalf("expected plan mode message for write_file, got %q", writeRes)
	}
	if !strings.Contains(strings.ToLower(bashRes), "plan mode") {
		t.Fatalf("expected plan mode message for bash, got %q", bashRes)
	}

	// Disabling plan mode restores mutating tool authorization.
	engine.SetPlanMode(false)
	if allow, _, err := engine.toolInterceptor(context.Background(), "write_file", json.RawMessage(`{}`)); !allow || err != nil {
		t.Fatalf("expected write_file allowed after disabling plan mode, got allow=%v err=%v", allow, err)
	}
}

func TestEngine_SetModelProviderSwapsBetweenTurns(t *testing.T) {
	prov1 := &queuedProvider{
		protocol: "chat",
		responses: []*provider.GenerateResponse{
			{Content: "turn 1 from prov1", Protocol: "chat"},
		},
	}
	prov2 := &queuedProvider{
		protocol: "anthropic",
		responses: []*provider.GenerateResponse{
			{Content: "turn 2 from prov2", Protocol: "anthropic"},
		},
	}

	engine := NewEngine(prov1, "model-v1", 3, tools.NewRegistry(1000), nil, nil, WithSystemPromptOverride("sys"))
	if engine.ModelName() != "model-v1" {
		t.Fatalf("expected model-v1, got %q", engine.ModelName())
	}

	out1, err := engine.Run(context.Background(), "first turn")
	if err != nil || out1 != "turn 1 from prov1" {
		t.Fatalf("turn 1 failed: out=%q err=%v", out1, err)
	}

	// Swap provider and model concurrently with reads and compClient use to verify race safety.
	_, _, oldComp := engine.currentProviderAndModel()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		engine.SetModelProvider(nil, "model-v1b")
		engine.SetModelProvider(prov2, "model-v2")
	}()
	go func() {
		defer wg.Done()
		_ = engine.ModelName()
	}()
	go func() {
		defer wg.Done()
		_, _ = oldComp.CreateChatCompletion(context.Background(), openai.ChatCompletionNewParams{})
	}()
	wg.Wait()

	if engine.ModelName() != "model-v2" {
		t.Fatalf("expected model-v2, got %q", engine.ModelName())
	}

	out2, err := engine.Run(context.Background(), "second turn")
	if err != nil || out2 != "turn 2 from prov2" {
		t.Fatalf("turn 2 failed: out=%q err=%v", out2, err)
	}
	if len(prov2.reqs) != 1 || prov2.reqs[0].Model != "model-v2" {
		t.Fatalf("expected prov2 to receive model-v2, got %+v", prov2.reqs)
	}
}

type stubCompactionClient struct {
	summary string
}

func (c *stubCompactionClient) CreateChatCompletion(_ context.Context, _ openai.ChatCompletionNewParams, _ ...option.RequestOption) (*openai.ChatCompletion, error) {
	return &openai.ChatCompletion{
		Choices: []openai.ChatCompletionChoice{
			{
				Message: openai.ChatCompletionMessage{
					Role:    "assistant",
					Content: c.summary,
				},
			},
		},
	}, nil
}

func TestEngine_ContextBreakdownAndForceCompactAndInjectContextNote(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "test.db")
	store, err := persistence.NewSQLiteStore(storePath)
	if err != nil {
		t.Fatalf("NewSQLiteStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	var mu sync.Mutex
	var eventTypes []EventType
	engine := NewEngine(
		&queuedProvider{},
		"test-model",
		5,
		tools.NewRegistry(1000),
		nil,
		func(ev Event) {
			mu.Lock()
			eventTypes = append(eventTypes, ev.Type)
			mu.Unlock()
		},
		WithStore(store),
		WithMaxContextTokens(32000),
		WithWorkingTailSize(2),
		WithProviderMetadata("", "chat", 128),
		WithSystemPromptOverride("You are a precise coding assistant."),
		WithCompletionClient(&stubCompactionClient{summary: "Distilled earlier exploration."}),
	)

	// Before any active session.
	emptyBD := engine.ContextBreakdown()
	if emptyBD.HasActiveSession {
		t.Fatal("expected HasActiveSession=false before session binding")
	}
	if emptyBD.MaxContextTokens != 32000 || emptyBD.SystemTokens <= 0 {
		t.Fatalf("unexpected pre-session breakdown: %+v", emptyBD)
	}
	if _, _, err := engine.ForceCompact(context.Background()); err == nil {
		t.Fatal("expected ForceCompact to error without active session")
	}
	if err := engine.InjectContextNote(context.Background(), "note"); err == nil {
		t.Fatal("expected InjectContextNote to error without active session")
	}

	// Create and bind a persisted session with enough blocks to compact.
	sessionID := "sess_ctrl_test"
	if err := store.CreateSession(context.Background(), &persistence.SessionRecord{
		ID:         sessionID,
		Status:     persistence.StatusRunning,
		Task:       "analyze codebase",
		Model:      "test-model",
		WorkingDir: t.TempDir(),
		MaxSteps:   10,
	}); err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	sess, err := engine.NewHistorySession("analyze codebase")
	if err != nil {
		t.Fatalf("NewHistorySession failed: %v", err)
	}
	largeBody := strings.Repeat("detailed inspection output line\n", 80)
	for step := 1; step <= 4; step++ {
		sess.SetCurrentStep(step)
		sess.CommitSimpleAssistant(openai.ChatCompletionMessage{
			Role:    "assistant",
			Content: largeBody,
		})
	}
	engine.SetActiveSession(sessionID, sess)

	// Verify ContextBreakdown before compaction.
	bdBefore := engine.ContextBreakdown()
	if !bdBefore.HasActiveSession {
		t.Fatal("expected HasActiveSession=true")
	}
	if bdBefore.SystemTokens <= 0 || bdBefore.WorkingTailTokens <= 0 || bdBefore.TotalTokens <= 0 {
		t.Fatalf("expected positive token counts, got %+v", bdBefore)
	}
	if bdBefore.BlockCount != 5 || bdBefore.TurnCount != 4 || bdBefore.UsagePercent <= 0 {
		t.Fatalf("unexpected breakdown metrics: %+v", bdBefore)
	}

	// Verify ForceCompact reduces tokens and persists snapshot.
	beforeTokens, afterTokens, err := engine.ForceCompact(context.Background())
	if err != nil {
		t.Fatalf("ForceCompact failed: %v", err)
	}
	if afterTokens >= beforeTokens {
		t.Fatalf("expected afterTokens (%d) < beforeTokens (%d)", afterTokens, beforeTokens)
	}

	snap, err := store.GetLatestSnapshot(context.Background(), sessionID)
	if err != nil || snap == nil {
		t.Fatalf("expected persisted snapshot, got snap=%v err=%v", snap, err)
	}
	if snap.DistilledNarrative != "Distilled earlier exploration." {
		t.Fatalf("unexpected persisted narrative: %q", snap.DistilledNarrative)
	}

	bdAfter := engine.ContextBreakdown()
	if bdAfter.EpisodicTokens <= 0 || bdAfter.CompactedStep <= 0 {
		t.Fatalf("expected episodic tokens and compacted step after compaction, got %+v", bdAfter)
	}

	// Verify InjectContextNote appends bounded shell note cleanly.
	if err := engine.InjectContextNote(context.Background(), "   "); err == nil {
		t.Fatal("expected error for empty context note")
	}
	longNote := "$ git diff\n" + strings.Repeat("x", 300)
	if err := engine.InjectContextNote(context.Background(), longNote); err != nil {
		t.Fatalf("InjectContextNote failed: %v", err)
	}
	msgs := sess.CompileMessages()
	lastMsg := msgs[len(msgs)-1]
	if lastMsg.OfUser == nil || !lastMsg.OfUser.Content.OfString.Valid() {
		t.Fatalf("expected injected note as user message, got %+v", lastMsg)
	}
	injected := lastMsg.OfUser.Content.OfString.Value
	if !strings.HasPrefix(injected, "$ git diff\n") || !strings.Contains(injected, "[context note truncated]") {
		t.Fatalf("expected bounded truncated note, got %q", injected)
	}

	mu.Lock()
	gotStart, gotDone, gotSnap := false, false, false
	for _, et := range eventTypes {
		switch et {
		case EventCompactionStart:
			gotStart = true
		case EventCompactionDone:
			gotDone = true
		case EventSnapshotCommitted:
			gotSnap = true
		}
	}
	mu.Unlock()
	if !gotStart || !gotDone || !gotSnap {
		t.Fatalf("expected compaction + snapshot events, got start=%v done=%v snap=%v", gotStart, gotDone, gotSnap)
	}
}
