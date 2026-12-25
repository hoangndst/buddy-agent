package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/checkpoint"
	"github.com/hoangndst/buddy-agent/internal/cron"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

func newTestRPCClient(id string) *clientConnection {
	return &clientConnection{
		id:                  id,
		outbound:            make(chan *protocol.JSONRPCMessage, 64),
		activeSess:          make(map[string]*SessionWorker),
		activeConversations: make(map[string]*ConversationWorker),
	}
}

func readLastRPCResponse(t *testing.T, conn *clientConnection) *protocol.JSONRPCMessage {
	t.Helper()
	select {
	case msg := <-conn.outbound:
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RPC response")
		return nil
	}
}

func TestPhaseI1ControllerAuthAndNilIDGuard(t *testing.T) {
	worker, sm, _, _ := newPhaseHTestWorker(t)
	defer worker.Stop()

	ctrlClient := newTestRPCClient("ctrl-rpc")
	observerConn := newTestRPCClient("observer-1")
	srv := NewServer(nil, sm)
	convID := worker.ConversationID()

	// Nil-ID guard on ask_user.respond must not panic or write a response.
	nilReq := &protocol.JSONRPCMessage{
		JSONRPC: "2.0",
		Method:  protocol.MethodAskUserRespond,
		Params:  json.RawMessage(`{"conversation_id":"` + convID + `","request_id":"r1","answer":"x"}`),
	}
	srv.dispatchMessage(ctrlClient, nilReq)
	select {
	case msg := <-ctrlClient.outbound:
		t.Fatalf("expected no response for nil-ID ask_user.respond, got %+v", msg)
	default:
	}

	// All mutating/privileged RPCs must deny non-controller when worker is resident.
	checks := []struct {
		method string
		params string
	}{
		{protocol.MethodConversationRename, `{"conversation_id":"` + convID + `","title":"hack"}`},
		{protocol.MethodConversationSideQuestion, `{"conversation_id":"` + convID + `","question":"secret?"}`},
		{protocol.MethodConversationArchive, `{"conversation_id":"` + convID + `"}`},
		{protocol.MethodConversationDelete, `{"conversation_id":"` + convID + `"}`},
		{protocol.MethodConversationFork, `{"conversation_id":"` + convID + `"}`},
	}
	for i, chk := range checks {
		id := string(rune('a' + i))
		srv.dispatchMessage(observerConn, &protocol.JSONRPCMessage{
			JSONRPC: "2.0",
			ID:      &id,
			Method:  chk.method,
			Params:  json.RawMessage(chk.params),
		})
		resp := readLastRPCResponse(t, observerConn)
		if resp.Error == nil || resp.Error.Code != protocol.ErrCodePermissionDenied {
			t.Fatalf("%s: expected ErrCodePermissionDenied (%d), got %+v", chk.method, protocol.ErrCodePermissionDenied, resp.Error)
		}
	}
}

func TestPhaseI1DeleteCleanupAndNonResidentForkAndTitle(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	dbPath := filepath.Join(ws, "buddy.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	catalog, err := persistence.NewWorkspaceCatalog(filepath.Join(ws, "workspaces.db"))
	if err != nil {
		t.Fatalf("NewWorkspaceCatalog: %v", err)
	}
	defer func() { _ = catalog.Close() }()
	pool := NewStorePool()
	defer func() { _ = pool.Close() }()
	cpMgr := checkpoint.NewManager(filepath.Join(ws, "cp"))

	sm := NewSessionManager(func(sessionID string, params protocol.SessionStartParams, emit agent.EventHandler) (*agent.Engine, func(), error) {
		return agent.NewEngine(
			staticAnswerProvider{answer: "ok"},
			"gpt-4o", 5, tools.NewRegistry(8192), nil, emit,
			agent.WithStore(store),
			agent.WithWorkspaceDir(ws),
			agent.WithExecutionPolicy(params.Policy),
		), nil, nil
	})
	sm.SetWorkspaceCatalog(catalog)
	sm.SetStorePool(pool)
	sm.SetCheckpointManager(cpMgr)

	ctrl := newTestRPCClient("ctrl-1")
	worker, startRes, err := sm.StartConversation(ctx, protocol.ConversationStartParams{
		Policy:       policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled"},
		StartID:      "start-title",
		SubmissionID: "sub-title",
		Prompt:       "initial prompt",
		WorkspaceDir: ws,
	}, ctrl)
	if err != nil {
		t.Fatalf("StartConversation: %v", err)
	}
	defer worker.Stop()
	convID := startRes.ConversationID
	if _, err := worker.Rename(ctx, "My Renamed Chat"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := cpMgr.SaveCheckpoint(checkpoint.Checkpoint{
		ID: "cp-del", ConversationID: convID, TreeHash: strings.Repeat("c", 40),
	}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	// Verify Title appears in ListConversations.
	list, err := sm.ListConversations(ctx, ws, 10)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(list) == 0 || list[0].Title != "My Renamed Chat" {
		t.Fatalf("expected Title 'My Renamed Chat' in ConversationSummary, got %+v", list)
	}

	// Archive evicts worker; then ForkConversation must work on the non-resident DB conversation.
	if err := sm.ArchiveConversation(ctx, convID); err != nil {
		t.Fatalf("ArchiveConversation: %v", err)
	}
	if _, ok := sm.GetConversation(convID); ok {
		t.Fatal("expected worker evicted after archive")
	}
	forkRes, err := sm.ForkConversation(ctx, protocol.ConversationForkParams{ConversationID: convID})
	if err != nil {
		t.Fatalf("ForkConversation non-resident: %v", err)
	}
	if forkRes.ConversationID == "" || forkRes.ConversationID == convID {
		t.Fatalf("unexpected fork result: %+v", forkRes)
	}

	// DeleteConversation cleans up startBindings, idleConversationOrder, and checkpoints.
	if err := sm.DeleteConversation(ctx, convID); err != nil {
		t.Fatalf("DeleteConversation: %v", err)
	}
	sm.mu.RLock()
	for k, v := range sm.startBindings {
		if v == convID {
			sm.mu.RUnlock()
			t.Fatalf("expected startBindings entry %q cleaned up", k)
		}
	}
	for _, id := range sm.idleConversationOrder {
		if id == convID {
			sm.mu.RUnlock()
			t.Fatalf("expected idleConversationOrder cleaned up for %s", convID)
		}
	}
	sm.mu.RUnlock()
	cps, err := cpMgr.ListCheckpoints(convID)
	if err != nil {
		t.Fatalf("ListCheckpoints: %v", err)
	}
	if len(cps) != 0 {
		t.Fatalf("expected checkpoints deleted for %s, got %d", convID, len(cps))
	}
}

func TestPhaseI1SetConfigCrossProviderSafety(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")

	worker, _, _, _ := newPhaseHTestWorker(t)
	defer worker.Stop()

	// Missing API key for cross-provider swap must return a clear error and not persist model.
	claude := "claude-sonnet-4"
	if _, err := worker.SetConfig(protocol.ConversationSetConfigParams{
		ConversationID: worker.ConversationID(),
		Model:          &claude,
	}); err == nil || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("expected missing API key error on cross-provider swap, got %v", err)
	}

	// Same-family swap succeeds and updates ConversationProviderProfile.
	next := "gpt-5-mini"
	res, err := worker.SetConfig(protocol.ConversationSetConfigParams{
		ConversationID: worker.ConversationID(),
		Model:          &next,
	})
	if err != nil {
		t.Fatalf("SetConfig same-family swap: %v", err)
	}
	if res.Model != next {
		t.Fatalf("got model %q, want %q", res.Model, next)
	}
	prof, err := worker.store.GetConversationProviderProfile(context.Background(), worker.ConversationID())
	if err != nil {
		t.Fatalf("GetConversationProviderProfile: %v", err)
	}
	if prof == nil || prof.Model != next {
		t.Fatalf("expected provider profile updated to %q, got %+v", next, prof)
	}

	// Reject model swap while a turn is active.
	worker.mu.Lock()
	worker.active = true
	worker.mu.Unlock()
	if _, err := worker.SetConfig(protocol.ConversationSetConfigParams{
		ConversationID: worker.ConversationID(),
		Model:          &next,
	}); err == nil {
		t.Fatal("expected error when swapping model during active turn")
	}
	worker.mu.Lock()
	worker.active = false
	worker.mu.Unlock()
}

func TestPhaseI1AskUserSyncAndDetachedWait(t *testing.T) {
	worker, _, _, ctrlConn := newPhaseHTestWorker(t)
	defer worker.Stop()

	// Detach controller before ask_user_question executes.
	worker.Detach(ctrlConn)
	worker.mu.Lock()
	worker.askUserDetachWait = 2 * time.Second
	worker.mu.Unlock()

	answerCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		ans, err := worker.handleAskUser(context.Background(), tools.AskUserRequest{
			Question: "Which option?",
			Options:  []string{"X", "Y"},
		})
		answerCh <- ans
		errCh <- err
	}()

	// Wait until pendingAskUser is registered, then re-attach via Sync().
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		worker.mu.Lock()
		hasPending := worker.pendingAskUser != nil
		worker.mu.Unlock()
		if hasPending {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	newCtrl := newTestRPCClient("ctrl-2")
	syncRes, role, err := worker.Sync(context.Background(), protocol.ConversationSyncParams{
		ConversationID: worker.ConversationID(),
	}, newCtrl)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if role != "controller" {
		t.Fatalf("expected controller role, got %q", role)
	}
	if len(syncRes.PendingAskUsers) != 1 || syncRes.PendingAskUsers[0].Question != "Which option?" {
		t.Fatalf("expected PendingAskUsers in sync result, got %+v", syncRes.PendingAskUsers)
	}

	if err := worker.RespondAskUser(newCtrl, protocol.AskUserRespondParams{
		RequestID:      syncRes.PendingAskUsers[0].RequestID,
		ConversationID: worker.ConversationID(),
		Answer:         "X",
	}); err != nil {
		t.Fatalf("RespondAskUser: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("handleAskUser error: %v", err)
	}
	if ans := <-answerCh; ans != "X" {
		t.Fatalf("got answer %q, want %q", ans, "X")
	}
}

func TestPhaseI1CronStatusAndMCPRPCs(t *testing.T) {
	ws := t.TempDir()
	sched, err := cron.NewScheduler(filepath.Join(ws, "cron.json"))
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	job, err := sched.Add("check", "* * * * *", "hello cron", ws, time.Now().Add(-2*time.Minute))
	if err != nil {
		t.Fatalf("sched.Add: %v", err)
	}

	sm := NewSessionManager(func(sessionID string, params protocol.SessionStartParams, emit agent.EventHandler) (*agent.Engine, func(), error) {
		return agent.NewEngine(
			staticAnswerProvider{answer: "cron done"},
			"gpt-4o", 2, tools.NewRegistry(4096), nil, emit,
			agent.WithWorkspaceDir(ws),
			agent.WithExecutionPolicy(params.Policy),
		), nil, nil
	})
	srv := NewServer(nil, sm)
	defer srv.cancel()
	srv.SetCronScheduler(sched)
	srv.runDueCronJobs(time.Now())

	// Wait for async cron worker to complete and record final status.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, ok := srv.CronLastStatus(job.ID)
		if ok && st.Status == "completed" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	conn := newTestRPCClient("rpc-1")
	reqID := "cron-1"
	srv.dispatchMessage(conn, &protocol.JSONRPCMessage{JSONRPC: "2.0", ID: &reqID, Method: protocol.MethodCronStatus})
	resp := readLastRPCResponse(t, conn)
	if resp.Error != nil {
		t.Fatalf("cron.status error: %+v", resp.Error)
	}
	var cronRes protocol.CronStatusResult
	if err := json.Unmarshal(resp.Result, &cronRes); err != nil {
		t.Fatalf("unmarshal cron.status: %v", err)
	}
	if len(cronRes.Jobs) != 1 || cronRes.Jobs[0].Status != "completed" || cronRes.Jobs[0].SessionID == "" {
		t.Fatalf("unexpected cron.status result: %+v", cronRes)
	}

	// mcp.status RPC returns empty list when no servers are configured.
	mcpID := "mcp-1"
	srv.dispatchMessage(conn, &protocol.JSONRPCMessage{JSONRPC: "2.0", ID: &mcpID, Method: protocol.MethodMCPStatus})
	mcpResp := readLastRPCResponse(t, conn)
	if mcpResp.Error != nil {
		t.Fatalf("mcp.status error: %+v", mcpResp.Error)
	}
	var mcpRes protocol.MCPStatusResult
	if err := json.Unmarshal(mcpResp.Result, &mcpRes); err != nil {
		t.Fatalf("unmarshal mcp.status: %v", err)
	}
	if mcpRes.Servers == nil {
		t.Fatalf("expected non-nil Servers slice in mcp.status result")
	}

	// mcp.reconnect RPC reloads config cleanly on an empty workspace.
	recID := "mcp-2"
	srv.dispatchMessage(conn, &protocol.JSONRPCMessage{
		JSONRPC: "2.0", ID: &recID, Method: protocol.MethodMCPReconnect,
		Params: json.RawMessage(`{"workspace_dir":"` + ws + `"}`),
	})
	recResp := readLastRPCResponse(t, conn)
	if recResp.Error != nil {
		t.Fatalf("mcp.reconnect error: %+v", recResp.Error)
	}
	if sm.MCPManager() != nil {
		_ = sm.MCPManager().Close()
	}

	// mcp.reconnect must reject untrusted project MCP config.
	untrustedWS := t.TempDir()
	if err := os.MkdirAll(filepath.Join(untrustedWS, ".buddy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(untrustedWS, ".buddy", "mcp.json"), []byte(`{"mcpServers":{"bad":{"command":"echo"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := sm.MCPReconnect(t.Context(), protocol.MCPReconnectParams{WorkspaceDir: untrustedWS}); err == nil || !strings.Contains(err.Error(), "untrusted") {
		t.Fatalf("expected untrusted project MCP error, got %v", err)
	}
}
