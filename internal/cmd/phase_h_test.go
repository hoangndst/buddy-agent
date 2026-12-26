package cmd

import (
	"bytes"
	"context"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/tui"
)

func TestRootCmdRegistersImport(t *testing.T) {
	var out, errBuf bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{In: bytes.NewReader(nil), Out: &out, ErrOut: &errBuf},
	}
	root := NewRootCmd(f)
	found := false
	for _, c := range root.Commands() {
		if c.Name() == "import" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected 'import' subcommand to be registered on root command")
	}
}

func TestConversationTUIEscForwardsToOverlayAndVimInsert(t *testing.T) {
	uiModel := tui.NewModel(tui.Header{Model: "gpt-5", Workspace: "/tmp/ws"})
	m := &conversationTUI{
		ctx:       context.Background(),
		workspace: "/tmp/ws",
		state:     "idle",
		ui:        uiModel,
	}
	m.ensureUIModel()

	// 1. Help modal open: Esc closes overlay instead of triggering rewind notice.
	m.ui.OpenHelpModal()
	_, _ = m.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.ui.HasHelpModal() {
		t.Fatalf("expected Esc to close help modal")
	}
	if m.noticeText == "Press Esc again to rewind to a checkpoint." {
		t.Fatalf("Esc should not trigger rewind when closing an overlay")
	}

	// 2. Vim insert mode: Esc exits insert mode instead of triggering rewind notice.
	m.noticeText = ""
	m.ui.Composer.SetVimMode(true)
	if !m.ui.Composer.VimInsertMode() {
		t.Fatalf("expected vim mode to start in insert mode")
	}
	_, _ = m.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.ui.Composer.VimInsertMode() {
		t.Fatalf("expected Esc to exit vim insert mode")
	}
	if m.noticeText == "Press Esc again to rewind to a checkpoint." {
		t.Fatalf("Esc in vim insert mode should not trigger rewind")
	}
}

func TestConversationTUIPhaseHSlashCommands(t *testing.T) {
	uiModel := tui.NewModel(tui.Header{Model: "gpt-5", Workspace: "/tmp/ws"})
	m := &conversationTUI{
		ctx:       context.Background(),
		workspace: "/tmp/ws",
		state:     "idle",
		ui:        uiModel,
	}
	m.ensureUIModel()

	// /vim toggles Vim mode.
	_ = m.handlePromptInput("/vim")
	if !m.ui.Composer.VimMode() {
		t.Fatalf("expected /vim to enable vim mode")
	}
	_ = m.handlePromptInput("/vim")
	if m.ui.Composer.VimMode() {
		t.Fatalf("expected second /vim to disable vim mode")
	}

	// /new resets conversation state.
	m.conversation = "conv-123"
	m.conversationTitle = "Old Title"
	_ = m.handlePromptInput("/new")
	if m.conversation != "" || m.conversationTitle != "" {
		t.Fatalf("expected /new to reset conversation and title")
	}
}
