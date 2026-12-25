package daemon_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/checkpoint"
	"github.com/hoangndst/buddy-agent/internal/client"
	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type wave4bMockProvider struct {
	mu           sync.Mutex
	calls        int
	onGenerate   func(call int, req provider.GenerateRequest) (*provider.GenerateResponse, error)
	streamDeltas []string
}

func (p *wave4bMockProvider) Protocol() string { return "mock" }

func (p *wave4bMockProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	fn := p.onGenerate
	p.mu.Unlock()
	if fn != nil {
		return fn(call, req)
	}
	return &provider.GenerateResponse{Content: "done"}, nil
}

func (p *wave4bMockProvider) GenerateStreamWithCallbacks(ctx context.Context, req provider.GenerateRequest, cb provider.StreamCallbacks) (*provider.GenerateResponse, error) {
	p.mu.Lock()
	deltas := append([]string(nil), p.streamDeltas...)
	p.mu.Unlock()
	if cb.OnReasoningDelta != nil {
		for _, d := range deltas {
			if err := cb.OnReasoningDelta(d); err != nil {
				return nil, err
			}
		}
	}
	return p.Generate(ctx, req)
}

func startWave4BTestDaemon(t *testing.T, workspace string, prov provider.ModelProvider) (*daemon.Server, *client.Client, *tools.Registry) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "history.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var capturedReg *tools.Registry
	var regMu sync.Mutex

	factory := func(sessionID string, params protocol.SessionStartParams, emit agent.EventHandler) (*agent.Engine, func(), error) {
		reg := tools.NewRegistry(32000)
		reg.Register(tools.NewReadFileTool(workspace))
		reg.Register(tools.NewWriteFileTool(workspace))
		reg.Register(tools.NewBashTool(workspace, 5*time.Second))
		regMu.Lock()
		capturedReg = reg
		regMu.Unlock()

		eng := agent.NewEngine(prov, "initial-model", 6, reg, nil, emit,
			agent.WithWorkspaceDir(workspace),
			agent.WithStore(store),
			agent.WithMaxContextTokens(8000),
			agent.WithExecutionPolicy(params.Policy),
		)
		return eng, func() {}, nil
	}

	sm := daemon.NewSessionManager(factory)
	sm.SetCheckpointManager(checkpoint.NewManager(t.TempDir()))

	sockDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatalf("mkdir sockDir: %v", err)
	}
	sockPath := filepath.Join(sockDir, "daemon.sock")
	srv := daemon.NewServer(daemon.NewSocketManager(sockPath), sm)
	if err := srv.Start(); err != nil {
		t.Fatalf("start daemon server: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop() })

	cl, err := client.Connect(sockPath)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = cl.Close() })

	return srv, cl, capturedReg
}

func waitTurnFinished(t *testing.T, cl *client.Client) []protocol.SessionEventNotification {
	t.Helper()
	var events []protocol.SessionEventNotification
	deadline := time.After(8 * time.Second)
	for {
		select {
		case evt, ok := <-cl.ConversationEvents():
			if !ok {
				t.Fatalf("conversation events channel closed before turn finished")
			}
			events = append(events, evt)
			if evt.Type == string(agent.EventFinished) || evt.Type == string(agent.EventError) {
				return events
			}
		case <-deadline:
			t.Fatalf("timed out waiting for turn finished; got %d events", len(events))
		}
	}
}

func TestWave4B_DaemonRPCs_ContextConfigCompactInjectNoteAndRewind(t *testing.T) {
	ws := t.TempDir()
	targetFile := filepath.Join(ws, "hello.txt")
	if err := os.WriteFile(targetFile, []byte("v1\n"), 0o600); err != nil {
		t.Fatalf("write initial file: %v", err)
	}

	prov := &wave4bMockProvider{
		streamDeltas: []string{"step 1 ", "thinking"},
		onGenerate: func(call int, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if call == 1 {
				return &provider.GenerateResponse{
					Content: "first reply",
					ToolCalls: []provider.ToolCall{
						{
							ID:        "tc-todo-1",
							Name:      "todo_write",
							Arguments: `{"todos":[{"id":"1","content":"Run tests","status":"in_progress"}]}`,
						},
					},
				}, nil
			}
			if call == 2 {
				return &provider.GenerateResponse{Content: "all set"}, nil
			}
			// Call 3: try write_file while plan mode is enabled — should be blocked by Engine.SetPlanMode(true).
			if call == 3 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{
							ID:        "tc-write-plan",
							Name:      "write_file",
							Arguments: `{"path":"blocked.txt","content":"should not be written"}`,
						},
					},
				}, nil
			}
			return &provider.GenerateResponse{Content: "plan blocked write"}, nil
		},
	}

	_, cl, _ := startWave4BTestDaemon(t, ws, prov)

	// Verify capabilities advertise all Wave 4B methods.
	caps, err := cl.Capabilities()
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	wantMethods := []string{
		protocol.MethodConversationCompact,
		protocol.MethodConversationContext,
		protocol.MethodConversationSetConfig,
		protocol.MethodConversationInjectNote,
		protocol.MethodConversationCheckpoints,
		protocol.MethodConversationRewind,
	}
	for _, want := range wantMethods {
		found := false
		for _, got := range caps.Methods {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("Capabilities missing %q: %v", want, caps.Methods)
		}
	}

	// Start conversation (YOLO approval so todo_write runs without prompting).
	startRes, err := cl.StartConversation(protocol.ConversationStartParams{
		Policy:       policy.Policy{Sandbox: "full-access", Approval: "yolo", Network: "enabled"},
		StartID:      "start-1",
		SubmissionID: "sub-1",
		Prompt:       "update checklist",
		WorkspaceDir: ws,
	})
	if err != nil {
		t.Fatalf("StartConversation: %v", err)
	}
	convID := startRes.ConversationID

	events := waitTurnFinished(t, cl)
	sawReasoningDelta := false
	sawTodoUpdate := false
	for _, evt := range events {
		if evt.Type == string(agent.EventReasoningDelta) && evt.Content != "" {
			sawReasoningDelta = true
		}
		if evt.Type == string(agent.EventTodoUpdate) && strings.Contains(evt.Content, "Run tests") {
			sawTodoUpdate = true
		}
	}
	if !sawReasoningDelta {
		t.Fatalf("expected live EventReasoningDelta notification to be forwarded to client")
	}
	if !sawTodoUpdate {
		t.Fatalf("expected live EventTodoUpdate notification from TodoStore.OnChange")
	}

	// 1. conversation.context
	ctxRes, err := cl.ConversationContext(protocol.ConversationContextParams{ConversationID: convID})
	if err != nil {
		t.Fatalf("ConversationContext: %v", err)
	}
	if ctxRes.TotalTokens <= 0 || ctxRes.MaxContextTokens != 8000 || ctxRes.Model != "initial-model" || ctxRes.PlanMode {
		t.Fatalf("unexpected context result: %+v", ctxRes)
	}

	// 2. conversation.injectNote
	noteRes, err := cl.InjectConversationNote(protocol.ConversationInjectNoteParams{
		ConversationID: convID,
		Note:           "[Local shell !echo hi]\nhi",
	})
	if err != nil || !noteRes.Accepted {
		t.Fatalf("InjectConversationNote failed: res=%+v err=%v", noteRes, err)
	}

	// 3. conversation.compact
	compactRes, err := cl.CompactConversation(protocol.ConversationCompactParams{ConversationID: convID})
	if err != nil {
		t.Fatalf("CompactConversation: %v", err)
	}
	if compactRes.BeforeTokens <= 0 {
		t.Fatalf("expected positive BeforeTokens from compaction, got %+v", compactRes)
	}

	// 4. conversation.setConfig — enable real plan_mode and switch model
	planOn := true
	nextModel := "gpt-next"
	cfgRes, err := cl.SetConversationConfig(protocol.ConversationSetConfigParams{
		ConversationID: convID,
		PlanMode:       &planOn,
		Model:          &nextModel,
	})
	if err != nil {
		t.Fatalf("SetConversationConfig: %v", err)
	}
	if !cfgRes.PlanMode || cfgRes.Model != "gpt-next" {
		t.Fatalf("unexpected setConfig result: %+v", cfgRes)
	}

	// Submit a turn that attempts write_file while plan_mode is ON; file must NOT be created!
	if _, err := cl.SubmitConversation(protocol.ConversationSubmitParams{
		ConversationID: convID,
		SubmissionID:   "sub-2",
		Prompt:         "try writing in plan mode",
		Mode:           "queue",
	}); err != nil {
		t.Fatalf("SubmitConversation: %v", err)
	}
	_ = waitTurnFinished(t, cl)
	if _, err := os.Stat(filepath.Join(ws, "blocked.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected plan_mode to block write_file, but blocked.txt exists")
	}

	// 5. conversation.checkpoints & conversation.rewind
	cpRes, err := cl.ListConversationCheckpoints(protocol.ConversationCheckpointsParams{ConversationID: convID})
	if err != nil {
		t.Fatalf("ListConversationCheckpoints: %v", err)
	}
	if len(cpRes.Checkpoints) == 0 {
		t.Fatalf("expected pre-turn shadow-git checkpoints to be captured automatically")
	}

	// Mutate hello.txt after checkpoint, then rewind to first checkpoint.
	if err := os.WriteFile(targetFile, []byte("mutated-v2\n"), 0o600); err != nil {
		t.Fatalf("mutate file: %v", err)
	}
	rewRes, err := cl.RewindConversation(protocol.ConversationRewindParams{
		ConversationID: convID,
		CheckpointID:   cpRes.Checkpoints[0].ID,
		Mode:           protocol.RewindModeCodeAndConversation,
	})
	if err != nil {
		t.Fatalf("RewindConversation: %v", err)
	}
	if len(rewRes.RestoredFiles) == 0 {
		t.Fatalf("expected hello.txt in RestoredFiles, got %+v", rewRes)
	}
	gotBytes, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("read restored file: %v", err)
	}
	if string(gotBytes) != "v1\n" {
		t.Fatalf("expected hello.txt restored to v1\\n, got %q", string(gotBytes))
	}
}

func TestWave4B_PermissionRulesDenyAndAllowInDaemonApproval(t *testing.T) {
	ws := t.TempDir()
	// Save a deny rule for "Bash(rm *)" and an allow rule for "Bash(echo *)".
	if err := policy.SaveLocalRule(ws, policy.DecisionDeny, "Bash(rm *)"); err != nil {
		t.Fatalf("SaveLocalRule deny: %v", err)
	}
	if err := policy.SaveLocalRule(ws, policy.DecisionAllow, "Bash(echo *)"); err != nil {
		t.Fatalf("SaveLocalRule allow: %v", err)
	}

	var toolResults []string
	prov := &wave4bMockProvider{
		onGenerate: func(call int, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if call == 1 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{ID: "tc-allow", Name: "bash", Arguments: `{"command":"echo allowed-by-rule"}`},
					},
				}, nil
			}
			if call == 2 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{ID: "tc-deny", Name: "bash", Arguments: `{"command":"rm -rf /tmp/nonexistent"}`},
					},
				}, nil
			}
			for _, msg := range req.Messages {
				if msg.OfTool != nil && msg.OfTool.Content.OfString.Valid() {
					toolResults = append(toolResults, msg.OfTool.Content.OfString.Value)
				}
			}
			return &provider.GenerateResponse{Content: "finished"}, nil
		},
	}

	_, cl, _ := startWave4BTestDaemon(t, ws, prov)

	// Approval = "always": normally both bash calls would prompt the client!
	// Because of permission rules: "echo *" auto-approves, "rm *" auto-denies, zero prompts!
	_, err := cl.StartConversation(protocol.ConversationStartParams{
		Policy:       policy.Policy{Sandbox: "full-access", Approval: "always", Network: "enabled"},
		StartID:      "start-rules",
		SubmissionID: "sub-rules",
		Prompt:       "test rules",
		WorkspaceDir: ws,
	})
	if err != nil {
		t.Fatalf("StartConversation: %v", err)
	}

	events := waitTurnFinished(t, cl)
	select {
	case req := <-cl.PermissionRequests():
		t.Fatalf("expected zero interactive permission prompts, got %+v", req)
	default:
	}

	sawAllowed := false
	sawDenied := false
	for _, evt := range events {
		if evt.Type == string(agent.EventToolResult) {
			raw, _ := json.Marshal(evt.Data)
			if strings.Contains(string(raw), "allowed-by-rule") || strings.Contains(evt.Content, "allowed-by-rule") {
				sawAllowed = true
			}
			if strings.Contains(string(raw), "denied by permission rule") || strings.Contains(evt.Content, "denied by permission rule") {
				sawDenied = true
			}
		}
	}
	if !sawAllowed {
		t.Fatalf("expected echo command to auto-approve via allow rule")
	}
	if !sawDenied {
		t.Fatalf("expected rm command to auto-deny via deny rule")
	}
}
