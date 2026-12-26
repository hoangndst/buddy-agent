package cmd

import (
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tui"
)

type fakeSideQuestionClient struct {
	conversationAPI
	calls  []protocol.ConversationSideQuestionParams
	answer string
	err    error
}

func (f *fakeSideQuestionClient) SideQuestion(params protocol.ConversationSideQuestionParams) (*protocol.ConversationSideQuestionResult, error) {
	f.calls = append(f.calls, params)
	if f.err != nil {
		return nil, f.err
	}
	return &protocol.ConversationSideQuestionResult{
		ConversationID: params.ConversationID,
		Answer:         f.answer,
	}, nil
}

func newTestConversationTUI(t *testing.T, client conversationAPI) *conversationTUI {
	t.Helper()
	m := &conversationTUI{
		workspace:    t.TempDir(),
		client:       client,
		conversation: "conv-test-1",
	}
	m.ensureUIModel()
	return m
}

func TestPhaseL_SideChatOpenResolveAndFollowUp(t *testing.T) {
	fake := &fakeSideQuestionClient{answer: "42 is the answer."}
	m := newTestConversationTUI(t, fake)
	initialBlocks := len(m.ui.Transcript.Blocks)

	// /btw opens Side Chat immediately and invokes RPC.
	cmd := m.handlePromptInput("/btw what is the answer?")
	if !m.ui.HasSideChat() {
		t.Fatal("expected /btw to open Side Chat")
	}
	if !m.ui.SideChat().Loading {
		t.Fatal("expected Side Chat to be loading after /btw")
	}
	if cmd == nil {
		t.Fatal("expected RPC command from /btw")
	}
	msg := cmd()
	m.Update(msg)

	if len(fake.calls) != 1 || fake.calls[0].Question != "what is the answer?" {
		t.Fatalf("unexpected sideQuestion calls: %+v", fake.calls)
	}
	sc := m.ui.SideChat()
	if sc.Loading {
		t.Fatal("expected Side Chat loading to clear on resolution")
	}
	if got := m.ui.LatestSideChatAnswer(); got != "42 is the answer." {
		t.Fatalf("LatestSideChatAnswer = %q, want %q", got, "42 is the answer.")
	}
	if len(m.ui.Transcript.Blocks) != initialBlocks {
		t.Fatalf("main transcript polluted: got %d blocks, want %d", len(m.ui.Transcript.Blocks), initialBlocks)
	}

	// Follow-up via ActionSendSideChat.
	fake.answer = "Follow-up answer."
	_, followCmd := m.Update(tui.ActionMsg{Action: tui.Action{Kind: tui.ActionSendSideChat, Prompt: "why?"}})
	if followCmd == nil {
		t.Fatal("expected follow-up RPC command")
	}
	followMsg := followCmd()
	if batch, ok := followMsg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub == nil {
				continue
			}
			if sq, ok := sub().(conversationSideQuestionMsg); ok {
				m.Update(sq)
			}
		}
	} else {
		m.Update(followMsg)
	}
	if got := m.ui.LatestSideChatAnswer(); got != "Follow-up answer." {
		t.Fatalf("follow-up answer = %q, want %q", got, "Follow-up answer.")
	}

	// /side with no args toggles Side Chat closed and back open.
	_ = m.handlePromptInput("/side")
	if m.ui.HasSideChat() {
		t.Fatal("expected /side with no args to toggle Side Chat closed")
	}
	_ = m.handlePromptInput("/side")
	if !m.ui.HasSideChat() {
		t.Fatal("expected second /side with no args to toggle Side Chat open")
	}
}

func TestPhaseL_SessionsShowsTitle(t *testing.T) {
	m := newTestConversationTUI(t, nil)
	gen := m.nextPickerGeneration()
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerWorkspace,
		PickerGeneration: gen,
		Choices:          []tui.Choice{{ID: "/ws", Label: "/ws"}},
	})
	m.Update(conversationListMsg{
		generation: gen,
		conversations: []protocol.ConversationSummary{
			{ConversationID: "conv-1", Title: "Refactor auth", Task: "raw task prompt", State: "idle"},
		},
	})
	if m.ui.Picker != tui.PickerConversation {
		t.Fatalf("Picker = %v, want PickerConversation", m.ui.Picker)
	}
	if len(m.ui.Choices) != 1 || m.ui.Choices[0].Label != "Refactor auth  ·  conv-1" {
		t.Fatalf("unexpected conversation choice: %+v", m.ui.Choices)
	}
}

func TestPhaseL_ToggleSidePanelAndPickers(t *testing.T) {
	m := newTestConversationTUI(t, nil)
	if m.ui.SidePanelOpen() {
		t.Fatal("expected side panel closed by default")
	}
	m.ui.ToggleSidePanel()
	_, _ = m.Update(tui.ActionMsg{Action: tui.Action{Kind: tui.ActionToggleSidePanel, Prompt: "open"}})
	if !m.ui.SidePanelOpen() {
		t.Fatal("expected ActionToggleSidePanel(open) to keep side panel open")
	}

	// /config picker opens.
	_ = m.handlePromptInput("/config")
	if m.ui.Picker != tui.PickerConfig {
		t.Fatalf("expected PickerConfig, got %v", m.ui.Picker)
	}

	// /statusline picker opens and toggles HideCost.
	_ = m.handlePromptInput("/statusline")
	if m.ui.Picker != tui.PickerStatusline {
		t.Fatalf("expected PickerStatusline, got %v", m.ui.Picker)
	}
	if m.statuslineConfig.HideCost {
		t.Fatal("expected HideCost false initially")
	}
	_ = m.applyStatuslineChoice("cost")
	if !m.statuslineConfig.HideCost {
		t.Fatal("expected HideCost true after toggle")
	}
}

func TestPhaseL_NotebookEditPolicyRegistration(t *testing.T) {
	ws := t.TempDir()
	rwReg := cmdutil.NativeTools(policy.Policy{Sandbox: "workspace-write", Approval: "on-request"}, ws, 0, nil, nil)
	if _, ok := rwReg.Get("notebook_edit"); !ok {
		t.Fatal("expected notebook_edit to be registered under write-enabled policy")
	}
	roReg := cmdutil.NativeTools(policy.Policy{Sandbox: "read-only", Approval: "on-request"}, ws, 0, nil, nil)
	if _, ok := roReg.Get("notebook_edit"); ok {
		t.Fatal("expected notebook_edit to be absent under read-only policy")
	}
}

func TestPhaseL_EventToolArgDeltaAndPastedImageRestore(t *testing.T) {
	ev, ok := tuiEventFromProtocol(protocol.SessionEventNotification{
		TurnID:  "t1",
		Type:    string(agent.EventToolArgDelta),
		Content: `{"path":"main.go"}`,
		Data:    map[string]any{"tool_name": "edit_file", "step": float64(1)},
	})
	if !ok || ev.Kind != tui.EventToolArgDelta || ev.Text != `{"path":"main.go"}` {
		t.Fatalf("unexpected tool arg delta event: ok=%v ev=%+v", ok, ev)
	}

	m := newTestConversationTUI(t, nil)
	m.Update(conversationSubmittedMsg{
		prompt:       "check image",
		pastedImages: []protocol.ImageAttachment{{MIMEType: "image/png", Base64Data: "abc", Filename: "shot.png"}},
		pastedNames:  []string{"shot.png"},
		err:          errors.New("transient error"),
	})
	if len(m.pastedImages) != 1 || m.pastedImages[0].Filename != "shot.png" {
		t.Fatalf("expected pasted image to be restored on submit error, got %+v", m.pastedImages)
	}
}
