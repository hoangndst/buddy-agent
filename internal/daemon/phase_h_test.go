package daemon

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type captureConn struct {
	id   string
	msgs chan *protocol.JSONRPCMessage
}

func (c *captureConn) ID() string { return c.id }
func (c *captureConn) Send(msg *protocol.JSONRPCMessage) error {
	c.msgs <- msg
	return nil
}
func (c *captureConn) SendWithTimeout(msg *protocol.JSONRPCMessage, _ time.Duration) error {
	c.msgs <- msg
	return nil
}
func (c *captureConn) Close() error { return nil }

type staticAnswerProvider struct {
	answer string
}

func (p staticAnswerProvider) Protocol() string { return "chat" }
func (p staticAnswerProvider) Generate(_ context.Context, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
	return &provider.GenerateResponse{Protocol: "chat", Content: p.answer}, nil
}

func newPhaseHTestWorker(t *testing.T) (*ConversationWorker, *SessionManager, persistence.Store, *captureConn) {
	t.Helper()
	ws := t.TempDir()
	dbPath := filepath.Join(ws, "buddy.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	conn := &captureConn{id: "ctrl-1", msgs: make(chan *protocol.JSONRPCMessage, 32)}
	sm := NewSessionManager(func(sessionID string, params protocol.SessionStartParams, emit agent.EventHandler) (*agent.Engine, func(), error) {
		reg := tools.NewRegistry(8192)
		bgMgr := tools.NewBackgroundShellManager(ws, tools.WithBackgroundPolicy(params.Policy))
		reg.Register(tools.NewBashOutputTool(bgMgr))
		reg.Register(tools.NewBashKillTool(bgMgr))
		eng := agent.NewEngine(
			staticAnswerProvider{answer: "side answer"},
			"gpt-5",
			5,
			reg,
			nil,
			emit,
			agent.WithStore(store),
			agent.WithWorkspaceDir(ws),
			agent.WithExecutionPolicy(params.Policy),
			agent.WithSystemPromptOverride("system"),
		)
		return eng, func() { _ = bgMgr.Close() }, nil
	})

	worker, _, err := sm.StartConversation(context.Background(), protocol.ConversationStartParams{
		Policy:       policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled"},
		StartID:      "start-h1",
		SubmissionID: "sub-h1",
		Prompt:       "hello",
		WorkspaceDir: ws,
	}, conn)
	if err != nil {
		t.Fatalf("StartConversation: %v", err)
	}
	// Wait for the initial turn to finish before returning.
	deadline := time.After(3 * time.Second)
	for {
		select {
		case msg := <-conn.msgs:
			if msg.Method == protocol.NotifyConversationEvent {
				var evt protocol.SessionEventNotification
				if json.Unmarshal(msg.Params, &evt) == nil && (evt.Type == string(agent.EventFinished) || evt.Type == string(agent.EventError)) {
					waitIdle := time.Now().Add(2 * time.Second)
					for worker.IsActive() && time.Now().Before(waitIdle) {
						time.Sleep(5 * time.Millisecond)
					}
					t.Cleanup(func() { worker.Stop() })
					return worker, sm, store, conn
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for initial turn to finish")
		}
	}
}

func TestPhaseHWorkerRPCs(t *testing.T) {
	ctx := context.Background()
	worker, sm, store, conn := newPhaseHTestWorker(t)

	// 1. SetConfig AcceptEdits
	accept := true
	cfgRes, err := worker.SetConfig(protocol.ConversationSetConfigParams{
		ConversationID: worker.ConversationID(),
		AcceptEdits:    &accept,
	})
	if err != nil {
		t.Fatalf("SetConfig AcceptEdits: %v", err)
	}
	if !cfgRes.AcceptEdits {
		t.Fatalf("expected AcceptEdits=true, got false")
	}
	ctxRes, err := worker.ContextBreakdown()
	if err != nil {
		t.Fatalf("ContextBreakdown: %v", err)
	}
	if !ctxRes.AcceptEdits {
		t.Fatalf("expected ContextBreakdown.AcceptEdits=true")
	}

	// 2. Rename
	renRes, err := worker.Rename(ctx, "Phase H Title")
	if err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if renRes.Title != "Phase H Title" {
		t.Fatalf("got title %q, want %q", renRes.Title, "Phase H Title")
	}

	// 3. SideQuestion
	sqRes, err := worker.SideQuestion(ctx, "quick check?")
	if err != nil {
		t.Fatalf("SideQuestion: %v", err)
	}
	if sqRes.Answer != "side answer" {
		t.Fatalf("got side answer %q, want %q", sqRes.Answer, "side answer")
	}

	// 4. Compact with instructions
	if _, err := worker.Compact(ctx, "keep error details"); err != nil {
		t.Fatalf("Compact with instructions: %v", err)
	}

	// 5. BGShell list & kill (empty list, unknown kill error)
	listRes, err := worker.ListBGShells()
	if err != nil {
		t.Fatalf("ListBGShells: %v", err)
	}
	if len(listRes.Jobs) != 0 {
		t.Fatalf("expected 0 bg jobs, got %d", len(listRes.Jobs))
	}
	if _, err := worker.KillBGShell("missing-job"); err == nil {
		t.Fatalf("expected error killing unknown bg job")
	}

	// 6. ask_user_question round-trip
	askTool, ok := worker.engine.Registry().Get("ask_user_question")
	if !ok {
		t.Fatalf("ask_user_question tool not registered on ConversationWorker")
	}
	answerCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		raw, _ := json.Marshal(tools.AskUserRequest{Question: "Pick one", Options: []string{"A", "B"}})
		ans, err := askTool.Execute(ctx, raw)
		answerCh <- ans
		errCh <- err
	}()

	var askNotif protocol.AskUserRequestNotification
	select {
	case msg := <-conn.msgs:
		if msg.Method != protocol.NotifyAskUserRequested {
			// Drain non-ask_user events until we see ask_user.requested.
			deadline := time.After(2 * time.Second)
			found := false
			for !found {
				select {
				case m := <-conn.msgs:
					if m.Method == protocol.NotifyAskUserRequested {
						if err := json.Unmarshal(m.Params, &askNotif); err != nil {
							t.Fatalf("unmarshal ask_user notification: %v", err)
						}
						found = true
					}
				case <-deadline:
					t.Fatalf("timed out waiting for ask_user.requested notification")
				}
			}
		} else {
			if err := json.Unmarshal(msg.Params, &askNotif); err != nil {
				t.Fatalf("unmarshal ask_user notification: %v", err)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for notification")
	}

	if err := worker.RespondAskUser(conn, protocol.AskUserRespondParams{
		RequestID:       askNotif.RequestID,
		ConversationID:  worker.ConversationID(),
		SelectedOptions: []string{"B"},
	}); err != nil {
		t.Fatalf("RespondAskUser: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("ask_user_question execute error: %v", err)
	}
	if ans := <-answerCh; ans != "B" {
		t.Fatalf("got ask_user answer %q, want %q", ans, "B")
	}

	// 7. Archive (evicts resident worker) & Delete (cleans up via catalog/pool)
	convID := worker.ConversationID()
	dbPath := store.(*persistence.SQLiteStore).DatabasePath()
	catalog, err := persistence.NewWorkspaceCatalog(filepath.Join(filepath.Dir(dbPath), "workspaces.db"))
	if err != nil {
		t.Fatalf("NewWorkspaceCatalog: %v", err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	pool := NewStorePool()
	t.Cleanup(func() { _ = pool.Close() })
	sm.SetWorkspaceCatalog(catalog)
	sm.SetStorePool(pool)
	if rec, err := store.GetSession(ctx, convID); err == nil && rec != nil {
		if err := catalog.Register(ctx, rec.WorkingDir, dbPath); err != nil {
			t.Fatalf("catalog.Register: %v", err)
		}
	}
	if err := sm.ArchiveConversation(ctx, convID); err != nil {
		t.Fatalf("ArchiveConversation: %v", err)
	}
	if _, ok := sm.GetConversation(convID); ok {
		t.Fatalf("expected archived conversation worker to be evicted")
	}
	if err := sm.DeleteConversation(ctx, convID); err != nil {
		t.Fatalf("DeleteConversation: %v", err)
	}
	if _, err := store.GetSession(ctx, convID); err == nil {
		t.Fatalf("expected deleted conversation to be missing from store")
	}
}
