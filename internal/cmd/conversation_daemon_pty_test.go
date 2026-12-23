//go:build darwin || linux

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/testutil"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type ptyApprovalModel struct{ calls int }

func (*ptyApprovalModel) Protocol() string { return "test" }
func (m *ptyApprovalModel) Generate(context.Context, provider.GenerateRequest) (*provider.GenerateResponse, error) {
	m.calls++
	if m.calls == 1 {
		return &provider.GenerateResponse{Protocol: "test", ToolCalls: []provider.ToolCall{{
			ID: "pty-tool", Name: "bash", Arguments: `{"command":"touch pty-approval-marker"}`,
		}}}, nil
	}
	return &provider.GenerateResponse{Protocol: "test", Content: "scripted model finished"}, nil
}

func TestConversationToolApprovalThroughRealPTYAndDaemon(t *testing.T) {
	for _, decision := range []struct {
		name, input string
		allowed     bool
	}{{"deny", "3", false}, {"allow", "1", true}} {
		t.Run(decision.name, func(t *testing.T) {
			workspace := t.TempDir()
			socket := testutil.SocketPath(t)
			model := &ptyApprovalModel{}
			factory := func(id string, params protocol.SessionStartParams, emit agent.EventHandler) (*agent.Engine, func(), error) {
				store, err := persistence.NewSQLiteStore(params.DBPath)
				if err != nil {
					return nil, nil, err
				}
				if err := store.Migrate(t.Context()); err != nil {
					_ = store.Close()
					return nil, nil, err
				}
				registry := tools.NewRegistry(1000)
				registry.Register(tools.NewBashTool(params.WorkspaceDir, time.Second*5, tools.WithShellPolicy(params.Policy)))
				engine := agent.NewEngine(model, "pty-scripted", 3, registry, nil, emit,
					agent.WithWorkspaceDir(params.WorkspaceDir), agent.WithExecutionPolicy(params.Policy), agent.WithProviderMetadata("", "test", 1000),
					agent.WithStore(store), agent.WithSessionIDOverride(id))
				return engine, func() { _ = store.Close() }, nil
			}
			server := daemon.NewServer(daemon.NewSocketManager(socket), daemon.NewSessionManager(factory))
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = server.Stop() })

			child := startPTYChildWithEnv(t, "daemon-approval", map[string]string{
				"BUDDY_TEST_SOCKET": socket, "BUDDY_TEST_WORKSPACE": workspace,
				"BUDDY_TEST_DB": filepath.Join(workspace, "buddy.db"),
			})
			child.waitOutput(t, "\x1b[?1049h")
			child.writeInput(t, "make marker\r")
			child.waitOutput(t, "touch pty-approval-marker")
			child.writeInput(t, decision.input)
			child.waitOutput(t, "scripted model finished")
			marker := filepath.Join(workspace, "pty-approval-marker")
			_, err := os.Stat(marker)
			if decision.allowed && err != nil {
				t.Fatalf("approved bash command did not create marker: %v", err)
			}
			if !decision.allowed && !os.IsNotExist(err) {
				t.Fatalf("marker exists=%t, want allowed=%t (stat err %v)", err == nil, decision.allowed, err)
			}
			child.writeInput(t, string([]byte{3}))
			done := child.waitReport(t, "done", nil)
			if done.Error != "" || !done.Restored {
				t.Fatalf("conversation TUI did not exit cleanly: %+v", done)
			}
		})
	}
}

var _ provider.ModelProvider = (*ptyApprovalModel)(nil)
