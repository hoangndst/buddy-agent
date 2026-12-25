package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/checkpoint"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type fixTestClientConn struct {
	id string
}

func (c *fixTestClientConn) ID() string                                            { return c.id }
func (c *fixTestClientConn) Send(*protocol.JSONRPCMessage) error                   { return nil }
func (c *fixTestClientConn) SendWithTimeout(*protocol.JSONRPCMessage, time.Duration) error { return nil }
func (c *fixTestClientConn) Close() error                                          { return nil }

type fixTestProvider struct {
	responses []string
	idx       int
}

func (p *fixTestProvider) Protocol() string { return "chat" }
func (p *fixTestProvider) Generate(_ context.Context, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
	if p.idx < len(p.responses) {
		txt := p.responses[p.idx]
		p.idx++
		return &provider.GenerateResponse{Content: txt}, nil
	}
	return &provider.GenerateResponse{Content: "ok"}, nil
}

func TestConversationWorker_InterceptToolPreservesBashBackgroundAndTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	w := &ConversationWorker{
		conversationID:   "conv-bash-args",
		active:           true,
		currentTurn:      "turn-1",
		currentTurnCtx:   ctx,
		approvalTimeout:  time.Second,
		detachedTimeout:  time.Second,
		sessionToolAllow: make(map[string]struct{}),
		sessionBashAllow: make(map[string]struct{}),
		controller:       &fixTestClientConn{id: "ctrl"},
	}

	raw := json.RawMessage(`{"command":"sleep 10","background":true,"timeout":45}`)
	done := make(chan struct {
		allowed bool
		args    json.RawMessage
		err     error
	}, 1)
	go func() {
		allowed, modified, err := w.interceptTool(ctx, "bash", raw)
		done <- struct {
			allowed bool
			args    json.RawMessage
			err     error
		}{allowed, modified, err}
	}()

	// Wait for pendingApproval to appear.
	deadline := time.Now().Add(time.Second)
	var reqID string
	for time.Now().Before(deadline) {
		w.mu.Lock()
		if w.pendingApproval != nil {
			reqID = w.pendingApproval.request.RequestID
		}
		w.mu.Unlock()
		if reqID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if reqID == "" {
		t.Fatal("timed out waiting for pending permission request")
	}

	mod := map[string]any{"command": "echo hi", "background": true, "timeout": float64(120)}
	if err := w.RespondPermission(w.controller, protocol.PermissionRespondParams{
		ConversationID:    "conv-bash-args",
		TurnID:            "turn-1",
		RequestID:         reqID,
		Decision:          protocol.DecisionAllowOnce,
		ModifiedArguments: &mod,
	}); err != nil {
		t.Fatalf("RespondPermission: %v", err)
	}

	res := <-done
	if res.err != nil {
		t.Fatalf("interceptTool returned error: %v", res.err)
	}
	if !res.allowed {
		t.Fatal("expected tool call to be allowed")
	}

	var got map[string]any
	if err := json.Unmarshal(res.args, &got); err != nil {
		t.Fatalf("unmarshal canonical args: %v", err)
	}
	if got["command"] != "echo hi" {
		t.Fatalf("expected command 'echo hi', got %v", got["command"])
	}
	if got["background"] != true {
		t.Fatalf("expected background=true preserved, got %v", got["background"])
	}
	if got["timeout"] != float64(120) {
		t.Fatalf("expected timeout=120 preserved, got %v", got["timeout"])
	}
}

func TestConversationWorker_RewindTruncatesSQLiteAndReloadsSession(t *testing.T) {
	ctx := t.Context()
	workspace := t.TempDir()
	stateDir := t.TempDir()

	store, err := persistence.NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	prov := &fixTestProvider{responses: []string{"ok"}}
	sm := NewSessionManager(func(sessionID string, params protocol.SessionStartParams, emit agent.EventHandler) (*agent.Engine, func(), error) {
		return agent.NewEngine(prov, "test-model", 5, tools.NewRegistry(0), memory.NewManager(workspace), emit,
			agent.WithStore(store),
			agent.WithWorkspaceDir(workspace),
			agent.WithSessionIDOverride(sessionID),
		), func() {}, nil
	})

	ctrl := &fixTestClientConn{id: "ctrl-rewind"}
	worker, started, err := sm.StartConversation(ctx, protocol.ConversationStartParams{
		StartID:      "start-rewind",
		SubmissionID: "sub-rewind-1",
		Prompt:       "first prompt",
		WorkspaceDir: workspace,
	}, ctrl)
	if err != nil {
		t.Fatalf("StartConversation: %v", err)
	}
	t.Cleanup(func() { worker.Stop() })

	// Wait for initial turn to commit and worker to become idle.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		turns, _ := store.GetAllTurns(ctx, started.ConversationID)
		if len(turns) > 0 && worker.State() == "idle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	cpMgr := checkpoint.NewManager(stateDir)
	treeHash, err := cpMgr.Capture(ctx, workspace)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if err := cpMgr.SaveCheckpoint(checkpoint.Checkpoint{
		ID:             "cp-step-1",
		ConversationID: started.ConversationID,
		TurnID:         started.TurnID,
		Step:           1,
		PromptPreview:  "after step 1",
		TreeHash:       treeHash,
		CreatedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	worker.SetCheckpointManager(cpMgr)

	// Commit an extra turn at step 2 directly in SQLite.
	if err := store.CommitTurn(ctx, &persistence.TurnRecord{
		SessionID:          started.ConversationID,
		ConversationTurnID: started.TurnID,
		StepNumber:         2,
		Role:               "assistant",
		Content:            "should be removed by rewind",
		CreatedAt:          time.Now().UTC(),
	}, 2, persistence.TokenUsage{TotalTokens: 25}); err != nil {
		t.Fatalf("CommitTurn step 2: %v", err)
	}

	revBefore, err := store.GetHistoryRevision(ctx, started.ConversationID)
	if err != nil {
		t.Fatalf("GetHistoryRevision before: %v", err)
	}

	res, err := worker.Rewind(ctx, protocol.ConversationRewindParams{
		ConversationID: started.ConversationID,
		CheckpointID:   "cp-step-1",
		Mode:           protocol.RewindModeConversationOnly,
	})
	if err != nil {
		t.Fatalf("Rewind: %v", err)
	}
	if res.CheckpointID != "cp-step-1" {
		t.Fatalf("unexpected checkpoint id: %s", res.CheckpointID)
	}

	revAfter, err := store.GetHistoryRevision(ctx, started.ConversationID)
	if err != nil {
		t.Fatalf("GetHistoryRevision after: %v", err)
	}
	if revAfter != revBefore+1 {
		t.Fatalf("expected history_revision %d, got %d", revBefore+1, revAfter)
	}

	turns, err := store.GetAllTurns(ctx, started.ConversationID)
	if err != nil {
		t.Fatalf("GetAllTurns: %v", err)
	}
	for _, tr := range turns {
		if tr.StepNumber > 1 {
			t.Fatalf("expected turns after step 1 deleted on rewind, found step %d", tr.StepNumber)
		}
	}
}
