package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/lsp"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type noopWiringProvider struct{}

func (noopWiringProvider) Generate(_ context.Context, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
	return &provider.GenerateResponse{Content: "ok"}, nil
}
func (noopWiringProvider) Protocol() string { return "mock" }

func TestDaemonSharedLSPAndRecallRegisteredAndShutdownCleanly(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "history.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	var capturedReg *tools.Registry
	factory := func(sessionID string, params protocol.SessionStartParams, emit agent.EventHandler) (*agent.Engine, func(), error) {
		reg := tools.NewRegistry(10000)
		capturedReg = reg
		eng := agent.NewEngine(noopWiringProvider{}, "test-model", 2, reg, nil, emit,
			agent.WithWorkspaceDir(dir),
			agent.WithStore(store),
		)
		return eng, func() {}, nil
	}

	sm := NewSessionManager(factory)
	sockDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(sockDir, 0700); err != nil {
		t.Fatalf("mkdir sockDir: %v", err)
	}
	sockPath := filepath.Join(sockDir, "daemon.sock")
	srv := NewServer(NewSocketManager(sockPath), sm)
	if err := srv.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}

	sharedLSP := srv.LSPManager()
	if sharedLSP == nil {
		t.Fatal("expected daemon server to host a non-nil shared LSP manager")
	}

	worker, err := sm.StartSession(context.Background(), protocol.SessionStartParams{
		Task:         "hello",
		WorkspaceDir: dir,
	}, nil)
	if err != nil {
		t.Fatalf("StartSession failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for worker.IsActive() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if capturedReg == nil {
		t.Fatal("expected engine registry to be captured")
	}
	for _, want := range []string{"lsp_diagnostics", "lsp_definition", "lsp_references", "lsp_hover", "recall_sessions"} {
		if _, ok := capturedReg.Get(want); !ok {
			t.Fatalf("expected daemon session worker registry to have tool %q", want)
		}
	}

	if err := srv.Stop(); err != nil {
		t.Fatalf("server stop failed: %v", err)
	}
	// After Server.Stop(), the shared LSP manager must be shut down cleanly.
	if _, err := sharedLSP.Diagnostics(context.Background(), dir, filepath.Join(dir, "main.go")); err != lsp.ErrManagerClosed {
		t.Fatalf("expected shared LSP manager to be closed after Server.Stop, got err=%v", err)
	}
}

func TestConversationWorkerBashSessionApprovalSupportsPrefixGlobPatterns(t *testing.T) {
	controller := &permissionTestConn{id: "controller", messages: make(chan *protocol.JSONRPCMessage, 8)}
	worker, cancel := newApprovalLifecycleWorker(controller, time.Second, time.Second)
	defer cancel()

	initialCmd := "go test ./internal/agent/..."
	result := make(chan protocol.PermissionRespondParams, 1)
	go func() {
		resp, err := worker.requestPermission(context.Background(), "bash", map[string]any{"command": initialCmd})
		if err != nil {
			result <- protocol.PermissionRespondParams{DenialReason: err.Error()}
			return
		}
		result <- resp
	}()

	var request protocol.PermissionRequestNotification
	select {
	case msg := <-controller.messages:
		if err := json.Unmarshal(msg.Params, &request); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("approval request was not sent")
	}

	// Reject bare wildcard.
	if err := worker.RespondPermission(controller, protocol.PermissionRespondParams{
		RequestID:      request.RequestID,
		TurnID:         request.TurnID,
		Decision:       protocol.DecisionAllowSession,
		CommandPattern: "*",
	}); err == nil {
		t.Fatal("expected bare wildcard pattern '*' to be rejected")
	}

	// Approve prefix glob pattern matching the command.
	if err := worker.RespondPermission(controller, protocol.PermissionRespondParams{
		RequestID:      request.RequestID,
		TurnID:         request.TurnID,
		Decision:       protocol.DecisionAllowSession,
		CommandPattern: "go test *",
	}); err != nil {
		t.Fatalf("expected prefix glob 'go test *' to be accepted: %v", err)
	}

	select {
	case resp := <-result:
		if resp.Decision != protocol.DecisionAllowSession {
			t.Fatalf("unexpected approval response: %+v", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("approval response was not returned")
	}

	// Subsequent matching command auto-approves without prompting.
	resp, err := worker.requestPermission(context.Background(), "bash", map[string]any{"command": "go test -race ./internal/daemon/..."})
	if err != nil || resp.Decision != protocol.DecisionAllowOnce {
		t.Fatalf("expected matching command to auto-approve from session glob rule, got resp=%+v err=%v", resp, err)
	}

	// Chained command must NOT match the glob pattern and must prompt again.
	chainedResult := make(chan protocol.PermissionRespondParams, 1)
	go func() {
		r, err := worker.requestPermission(context.Background(), "bash", map[string]any{"command": "go test ./...; rm -rf /tmp/x"})
		if err != nil {
			chainedResult <- protocol.PermissionRespondParams{DenialReason: err.Error()}
			return
		}
		chainedResult <- r
	}()
	select {
	case msg := <-controller.messages:
		var chainedReq protocol.PermissionRequestNotification
		if err := json.Unmarshal(msg.Params, &chainedReq); err != nil {
			t.Fatal(err)
		}
		_ = worker.RespondPermission(controller, protocol.PermissionRespondParams{
			RequestID: chainedReq.RequestID,
			TurnID:    chainedReq.TurnID,
			Decision:  protocol.DecisionDeny,
		})
	case <-time.After(time.Second):
		t.Fatal("expected chained bash command to require a fresh approval prompt")
	}
	<-chainedResult
}
