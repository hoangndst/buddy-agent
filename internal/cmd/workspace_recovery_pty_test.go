//go:build darwin || linux

package cmd

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/client"
	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/testutil"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type recoveryModel struct{}

func (recoveryModel) Protocol() string { return "chat" }
func (recoveryModel) Generate(context.Context, provider.GenerateRequest) (*provider.GenerateResponse, error) {
	return &provider.GenerateResponse{Content: "saved workspace answer", Protocol: "chat"}, nil
}

func TestWorkspaceSwitchAfterDaemonRestartPTY(t *testing.T) {
	root := t.TempDir()
	socket := testutil.SocketPath(t)
	saved := t.TempDir()
	db := filepath.Join(saved, "buddy.db")
	factory := func(id string, p protocol.SessionStartParams, emit agent.EventHandler) (*agent.Engine, func(), error) {
		store, err := persistence.NewSQLiteStore(p.DBPath)
		if err != nil {
			return nil, nil, err
		}
		cleanup := func() { _ = store.Close() }
		if err := store.Migrate(t.Context()); err != nil {
			cleanup()
			return nil, nil, err
		}
		return agent.NewEngine(recoveryModel{}, "pty-scripted", 3, tools.NewRegistry(1000), nil, emit,
			agent.WithExecutionPolicy(p.Policy), agent.WithSystemPromptOverride("system"), agent.WithStore(store),
			agent.WithWorkspaceDir(p.WorkspaceDir), agent.WithSessionIDOverride(id)), cleanup, nil
	}
	startDaemon := func() *daemon.Server {
		catalog, err := persistence.NewWorkspaceCatalog(filepath.Join(root, "catalog.db"))
		if err != nil {
			t.Fatal(err)
		}
		manager := daemon.NewSessionManager(factory)
		manager.SetWorkspaceCatalog(catalog)
		server := daemon.NewServer(daemon.NewSocketManager(socket), manager)
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = server.Stop() })
		return server
	}
	original := startDaemon()
	cl, err := client.Connect(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cl.Close() }()
	_, err = cl.StartConversation(protocol.ConversationStartParams{StartID: "save", SubmissionID: "first", Prompt: "saved task", WorkspaceDir: saved, DBPath: db, Model: "pty-scripted", Policy: policy.Policy{Approval: "on-request"}})
	if err != nil {
		t.Fatal(err)
	}
	timeout := time.After(5 * time.Second)
wait:
	for {
		select {
		case evt, ok := <-cl.ConversationEvents():
			if !ok {
				t.Fatal("event stream closed")
			}
			if evt.Data["terminal"] == true {
				break wait
			}
		case <-timeout:
			t.Fatal("saved task timed out")
		}
	}
	if err := original.Stop(); err != nil {
		t.Fatal(err)
	}
	startDaemon()
	child := startPTYChildWithEnv(t, "daemon-approval", map[string]string{"BUDDY_TEST_SOCKET": socket, "BUDDY_TEST_WORKSPACE": t.TempDir()})
	child.waitOutput(t, "Connected")
	child.writeInput(t, "/resume\r")
	child.waitOutput(t, "Choose a project")
	child.writeInput(t, "\r")
	child.waitOutput(t, "saved task")
	child.writeInput(t, "\r")
	child.waitOutput(t, "saved workspace answer")
	child.writeInput(t, "/status\r")
	child.waitOutput(t, "Session status")
	child.writeInput(t, "\x03")
	if done := child.waitReport(t, "done", nil); done.Error != "" || !done.Restored {
		t.Fatalf("resume failed: %+v", done)
	}
}
