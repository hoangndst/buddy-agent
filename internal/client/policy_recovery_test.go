package client

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/testutil"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

func TestPolicyRecoveryAcrossWorkspaces(t *testing.T) {
	socket := testutil.SocketPath(t)
	workspaces := []string{t.TempDir(), t.TempDir()}
	policies := []policy.Policy{
		{Sandbox: "read-only", Approval: "never", Network: "disabled"},
		{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled"},
	}
	var saved []protocol.ConversationResumeParams
	revisions := make(map[string]int64)
	run := func(restart bool) {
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
			return agent.NewEngine(&mockProvider{}, "test-model", 3, tools.NewRegistry(1000), nil, emit,
				agent.WithExecutionPolicy(p.Policy), agent.WithSystemPromptOverride("system"), agent.WithStore(store),
				agent.WithWorkspaceDir(p.WorkspaceDir), agent.WithSessionIDOverride(id)), cleanup, nil
		}
		server := daemon.NewServer(daemon.NewSocketManager(socket), daemon.NewSessionManager(factory))
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = server.Stop() }()
		cl, err := Connect(socket)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cl.Close() }()
		if !restart {
			for i, workspace := range workspaces {
				db := filepath.Join(workspace, "buddy.db")
				start, err := cl.StartConversation(protocol.ConversationStartParams{
					Policy: policies[i], DBPath: db, WorkspaceDir: workspace,
					StartID: fmt.Sprintf("start-%d", i), SubmissionID: "first", Prompt: "hello", Model: "test-model",
				})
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
						if evt.ConversationID == start.ConversationID && evt.Data["terminal"] == true {
							revisions[start.ConversationID] = evt.HistoryRevision
							break wait
						}
					case <-timeout:
						t.Fatal("initial turn timed out")
					}
				}
				saved = append(saved, protocol.ConversationResumeParams{
					Policy: policies[i], WorkspaceDir: workspace, DBPath: db,
					ConversationID: start.ConversationID, Model: "test-model",
				})
			}
		}
		for i, resume := range saved {
			wrong := resume
			wrong.WorkspaceDir = workspaces[1-i]
			if _, err := cl.ResumeConversation(wrong); err == nil {
				t.Fatal("resumed under wrong workspace")
			}
			// An empty ID is the --continue path. Try it before the explicit
			// selection in one workspace to cover both cold restore paths.
			ids := []string{resume.ConversationID, ""}
			if i == 1 {
				ids[0], ids[1] = ids[1], ids[0]
			}
			for _, id := range ids {
				selected := resume
				selected.ConversationID = id
				wrong = selected
				wrong.Policy = policy.Policy{}
				if _, err := cl.ResumeConversation(wrong); err == nil || !strings.Contains(err.Error(), "--sandbox, --approval and --network") {
					t.Fatalf("policy mismatch (restart=%t, id=%q): %v", restart, id, err)
				}
				result, err := cl.ResumeConversation(selected)
				if err != nil {
					t.Fatal(err)
				}
				if result.ConversationID != resume.ConversationID || result.HistoryRevision == 0 || result.HistoryRevision != revisions[resume.ConversationID] {
					t.Fatalf("lost history: %+v", result)
				}
			}
		}
	}
	run(false)
	// Reopen the socket and both databases with a fresh manager.
	run(true)
}
