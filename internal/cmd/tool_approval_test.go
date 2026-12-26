package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/client"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/openai/openai-go"
)

type approvalProvider struct{ called bool }

func (*approvalProvider) Protocol() string { return "test" }
func (p *approvalProvider) Generate(context.Context, provider.GenerateRequest) (*provider.GenerateResponse, error) {
	if p.called {
		return &provider.GenerateResponse{Protocol: "test", Content: "done"}, nil
	}
	p.called = true
	return &provider.GenerateResponse{Protocol: "test", ToolCalls: []provider.ToolCall{{ID: "marker", Name: "write_file", Arguments: `{"path":"marker","content":"approved"}`}}}, nil
}

func TestPipedYesCannotAuthorizeStandaloneOrFallback(t *testing.T) {
	for _, standalone := range []bool{true, false} {
		dir, home := t.TempDir(), t.TempDir()
		streams, in, _, _ := cmdutil.TestIOStreams()
		in.WriteString("yes\n")
		f := cmdutil.NewFactory()
		f.IOStreams = streams
		f.Store = nil
		f.UserHome = func() (string, error) { return home, nil }
		f.ConfigLoader = func() (*config.Config, error) { return &config.Config{WorkspaceDir: dir, Model: "test"}, nil }
		p := &approvalProvider{}
		f.NewModelProvider = func(*config.Config, *openai.Client) provider.ModelProvider { return p }
		connected := false
		err := runTaskWithConnector(t.Context(), f, []string{"write"}, standalone, "", func(string) (*client.Client, error) { connected = true; return nil, errors.New("offline") })
		if err != nil || !p.called || connected == standalone {
			t.Fatalf("standalone=%v called=%v connected=%v err=%v", standalone, p.called, connected, err)
		}
		if in.String() != "yes\n" {
			t.Fatal("consumed piped input")
		}
		if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) {
			t.Fatalf("unapproved file created: %v", err)
		}
	}
}

type lineApprovalStub struct {
	requests chan protocol.PermissionRequestNotification
	denied   bool
}

func (s *lineApprovalStub) PermissionRequests() <-chan protocol.PermissionRequestNotification {
	return s.requests
}
func (s *lineApprovalStub) RespondConversationPermission(conversation, turn, request, decision string) error {
	s.denied = conversation == "conversation" && turn == "turn" && request == "req" && decision == "deny"
	return nil
}
func TestLineConversationRejectsToolWithoutConsumingPrompt(t *testing.T) {
	streams, in, _, _ := cmdutil.TestIOStreams()
	in.WriteString("y\n")
	stub := &lineApprovalStub{requests: make(chan protocol.PermissionRequestNotification, 1)}
	stub.requests <- protocol.PermissionRequestNotification{ConversationID: "conversation", TurnID: "turn", RequestID: "req"}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := waitConversationSubmissionEvents(ctx, &cmdutil.Factory{IOStreams: streams}, "conversation", "", "turn", nil, nil, stub,
		func(string, string) (*protocol.ConversationSyncResult, error) {
			status := "running"
			if stub.denied {
				status = "completed"
			}
			return &protocol.ConversationSyncResult{TargetTurn: &protocol.ConversationTurnState{TurnID: "turn", Status: status}}, nil
		}, func() (*protocol.ConversationSyncResult, error) { return &protocol.ConversationSyncResult{}, nil }, func() error { return nil })
	if err != nil || !stub.denied || in.String() != "y\n" {
		t.Fatalf("line approval failed: %v", err)
	}
}
