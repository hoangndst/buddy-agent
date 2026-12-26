package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tui"
)

type wave4bStubAPI struct {
	*conversationAPITestDouble
	compactCalled  bool
	contextCalled  bool
	setConfigCalls []protocol.ConversationSetConfigParams
	injectedNotes  []string
	checkpoints    []protocol.ConversationCheckpoint
	rewindCalls    []protocol.ConversationRewindParams
}

func (s *wave4bStubAPI) CompactConversation(params protocol.ConversationCompactParams) (*protocol.ConversationCompactResult, error) {
	s.compactCalled = true
	return &protocol.ConversationCompactResult{ConversationID: params.ConversationID, BeforeTokens: 4200, AfterTokens: 1200}, nil
}

func (s *wave4bStubAPI) ConversationContext(params protocol.ConversationContextParams) (*protocol.ConversationContextResult, error) {
	s.contextCalled = true
	return &protocol.ConversationContextResult{
		ConversationID:    params.ConversationID,
		SystemTokens:      500,
		EpisodicTokens:    300,
		WorkingTailTokens: 700,
		TotalTokens:       1500,
		MaxContextTokens:  10000,
		UsagePercent:      15.0,
		PlanMode:          true,
		Model:             "claude-sonnet",
	}, nil
}

func (s *wave4bStubAPI) SetConversationConfig(params protocol.ConversationSetConfigParams) (*protocol.ConversationSetConfigResult, error) {
	s.setConfigCalls = append(s.setConfigCalls, params)
	res := &protocol.ConversationSetConfigResult{ConversationID: params.ConversationID, Model: "claude-sonnet"}
	if params.PlanMode != nil {
		res.PlanMode = *params.PlanMode
	}
	if params.Model != nil {
		res.Model = *params.Model
	}
	return res, nil
}

func (s *wave4bStubAPI) InjectConversationNote(params protocol.ConversationInjectNoteParams) (*protocol.ConversationInjectNoteResult, error) {
	s.injectedNotes = append(s.injectedNotes, params.Note)
	return &protocol.ConversationInjectNoteResult{ConversationID: params.ConversationID, Accepted: true}, nil
}

func (s *wave4bStubAPI) ListConversationCheckpoints(params protocol.ConversationCheckpointsParams) (*protocol.ConversationCheckpointsResult, error) {
	return &protocol.ConversationCheckpointsResult{ConversationID: params.ConversationID, Checkpoints: s.checkpoints}, nil
}

func (s *wave4bStubAPI) RewindConversation(params protocol.ConversationRewindParams) (*protocol.ConversationRewindResult, error) {
	s.rewindCalls = append(s.rewindCalls, params)
	return &protocol.ConversationRewindResult{
		ConversationID: params.ConversationID,
		CheckpointID:   params.CheckpointID,
		Mode:           params.Mode,
		RestoredFiles:  []protocol.RewindFileChange{{Path: "main.go", Status: "modified"}},
		Message:        "Rewound to checkpoint " + params.CheckpointID,
	}, nil
}

func TestWave4B_TUICommandsWireToRealDaemonRPCs(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	api := &wave4bStubAPI{
		conversationAPITestDouble: &conversationAPITestDouble{},
		checkpoints: []protocol.ConversationCheckpoint{
			{ID: "cp-1", TurnID: "turn-1", PromptPreview: "initial edit", TreeHash: "1234567890abcdef1234567890abcdef12345678", CreatedAt: "2026-12-25T00:00:00Z"},
		},
	}
	ui := tui.NewModel(tui.Header{Model: "initial", Workspace: ws})
	m := &conversationTUI{
		ctx:          context.Background(),
		client:       api,
		workspace:    ws,
		userHome:     home,
		conversation: "conv-1",
		state:        "idle",
		ui:           ui,
	}

	// 1. /compact
	cmd := m.handlePromptInput("/compact")
	if cmd == nil {
		t.Fatal("expected /compact to return RPC command")
	}
	_, _ = m.Update(cmd())
	if !api.compactCalled {
		t.Fatal("expected /compact to invoke CompactConversation RPC")
	}

	// 2. /context
	cmd = m.handlePromptInput("/context")
	if cmd == nil {
		t.Fatal("expected /context to return RPC command")
	}
	_, _ = m.Update(cmd())
	if !api.contextCalled {
		t.Fatal("expected /context to invoke ConversationContext RPC")
	}

	// 3. /plan
	cmd = m.handlePromptInput("/plan")
	if cmd == nil {
		t.Fatal("expected /plan to return RPC command")
	}
	_, _ = m.Update(cmd())
	if len(api.setConfigCalls) == 0 || api.setConfigCalls[0].PlanMode == nil {
		t.Fatalf("expected /plan to call SetConversationConfig, got %+v", api.setConfigCalls)
	}

	// 4. /model
	cmd = m.handlePromptInput("/model gpt-5")
	if cmd == nil {
		t.Fatal("expected /model to return RPC command")
	}
	_, _ = m.Update(cmd())
	if len(api.setConfigCalls) < 2 || api.setConfigCalls[1].Model == nil || *api.setConfigCalls[1].Model != "gpt-5" {
		t.Fatalf("expected /model to call SetConversationConfig with gpt-5, got %+v", api.setConfigCalls)
	}

	// 5. !cmd injects context note
	shellCmd := m.handleShellCommandResult(shellCommandResultMsg{
		blockID:  "b1",
		command:  "echo hello",
		output:   "hello",
		exitCode: 0,
		elapsed:  10 * time.Millisecond,
	})
	if shellCmd == nil {
		t.Fatal("expected shell command result to trigger InjectConversationNote")
	}
	_, _ = m.Update(shellCmd())
	if len(api.injectedNotes) != 1 || !strings.Contains(api.injectedNotes[0], "echo hello") {
		t.Fatalf("expected injected shell note, got %+v", api.injectedNotes)
	}

	// 6. Double-Esc when composer is empty opens rewind picker, selecting calls RewindConversation
	m.ui.Composer.SetValue("", 80, 24)
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if cmd == nil {
		t.Fatal("expected double-Esc on empty composer to list checkpoints")
	}
	_, _ = m.Update(cmd())
	if m.ui.Picker != tui.PickerRewind {
		t.Fatalf("expected PickerRewind open, got %v", m.ui.Picker)
	}
	_, cmd = m.Update(tui.ActionMsg{Action: tui.Action{
		Kind:             tui.ActionSelectChoice,
		PickerKind:       tui.PickerRewind,
		PickerGeneration: m.pickerGeneration,
		ChoiceID:         "cp-1",
	}})
	if cmd == nil {
		t.Fatal("expected selecting checkpoint to invoke RewindConversation")
	}
	_, _ = m.Update(cmd())
	if len(api.rewindCalls) != 1 || api.rewindCalls[0].CheckpointID != "cp-1" {
		t.Fatalf("expected RewindConversation(cp-1), got %+v", api.rewindCalls)
	}

	// 7. /theme persists to ~/.buddy/preferences.json
	t.Setenv("NO_COLOR", "")
	_ = m.handlePromptInput("/theme gruvbox")
	if got := tui.LoadThemePreference(home); got != "gruvbox" {
		t.Fatalf("expected /theme to persist gruvbox, got %q", got)
	}
	_ = tui.SetTheme("buddy")
}

func TestWave4B_ApprovalModalPrefixPatternSavesLocalRule(t *testing.T) {
	ws := t.TempDir()
	req := protocol.PermissionRequestNotification{
		RequestID:      "req-1",
		ConversationID: "conv-1",
		TurnID:         "turn-1",
		Tool:           "bash",
		Arguments:      map[string]any{"command": "go test ./internal/cmd/..."},
	}
	viewReq := approvalViewRequest(req, 1)
	if viewReq.SuggestedPattern != "go test *" {
		t.Fatalf("expected SuggestedPattern 'go test *', got %q", viewReq.SuggestedPattern)
	}

	params, err := approvalParamsForRequest(tui.ApprovalChoice{
		Decision:       tui.ApprovalAllowSession,
		CommandPattern: "go test *",
		SaveLocalRule:  true,
	}, req)
	if err != nil {
		t.Fatalf("approvalParamsForRequest: %v", err)
	}
	if params.CommandPattern != "go test *" {
		t.Fatalf("expected CommandPattern 'go test *', got %q", params.CommandPattern)
	}

	// Exercise ActionPermissionChoice saving local rule.
	api := &conversationAPITestDouble{}
	m := &conversationTUI{
		ctx:          context.Background(),
		client:       api,
		workspace:    ws,
		conversation: "conv-1",
		ui:           tui.NewModel(tui.Header{Workspace: ws}),
		pendingApprovals: []pendingApprovalRequest{
			{request: req, generation: 1},
		},
	}
	_, _ = m.Update(tui.ActionMsg{Action: tui.Action{
		Kind:               tui.ActionPermissionChoice,
		ApprovalGeneration: 1,
		ApprovalChoice: tui.ApprovalChoice{
			Decision:       tui.ApprovalAllowSession,
			CommandPattern: "go test *",
			SaveLocalRule:  true,
		},
	}})

	rules, err := policy.LoadLocalRules(ws)
	if err != nil {
		t.Fatalf("LoadLocalRules: %v", err)
	}
	if rules.Evaluate("bash", "go test ./...") != policy.DecisionAllow {
		t.Fatalf("expected saved local rule to allow 'go test ./...', got rules=%+v", rules)
	}
	if _, err := os.Stat(filepath.Join(ws, ".buddy", "permissions.local.json")); err != nil {
		t.Fatalf("expected .buddy/permissions.local.json to exist: %v", err)
	}
}
