package cmd

import (
	"bytes"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/ext"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tui"
)

func TestRootCmdRegistersServeAndInputFormatFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{
			In:     strings.NewReader(""),
			Out:    &stdout,
			ErrOut: &stderr,
		},
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{WorkspaceDir: t.TempDir()}, nil
		},
	}
	root := NewRootCmd(f)

	serveCmd, _, err := root.Find([]string{"serve"})
	if err != nil || serveCmd == nil || serveCmd.Name() != "serve" {
		t.Fatalf("expected 'serve' subcommand registered, got cmd=%v err=%v", serveCmd, err)
	}
	if root.Flags().Lookup("input-format") == nil {
		t.Fatal("expected --input-format flag on root command")
	}
	if root.Flags().Lookup("auto-commit") == nil {
		t.Fatal("expected --auto-commit flag on root command")
	}

	root.SetArgs([]string{"--input-format", "bogus"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "invalid --input-format") {
		t.Fatalf("expected invalid --input-format error, got %v", err)
	}

	root2 := NewRootCmd(f)
	root2.SetArgs([]string{"--input-format", "stream-json", "some task"})
	if err := root2.Execute(); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("expected mutual-exclusion error for --input-format stream-json with prompt, got %v", err)
	}
}

func TestSidePanelSingleToggle(t *testing.T) {
	ui := tui.NewModel(tui.Header{Model: "test", Workspace: t.TempDir()})
	ui.Width = 120
	ui.Height = 36
	m := &conversationTUI{
		workspace: t.TempDir(),
		state:     "ready",
		ui:        ui,
	}

	// Simulate tui.Model.Update already having toggled sidePanelOpen to true.
	m.ui.ToggleSidePanel()
	if !m.ui.SidePanelOpen() {
		t.Fatal("precondition: expected side panel open")
	}

	_, _ = m.update(tui.ActionMsg{Action: tui.Action{Kind: tui.ActionToggleSidePanel, Prompt: "open"}})
	if !m.ui.SidePanelOpen() {
		t.Fatal("expected ActionToggleSidePanel(open) NOT to double-toggle panel closed")
	}
	if !strings.Contains(m.noticeText, "opened") {
		t.Fatalf("expected opened notice, got %q", m.noticeText)
	}

	m.ui.ToggleSidePanel()
	_, _ = m.update(tui.ActionMsg{Action: tui.Action{Kind: tui.ActionToggleSidePanel, Prompt: "closed"}})
	if m.ui.SidePanelOpen() {
		t.Fatal("expected ActionToggleSidePanel(closed) NOT to double-toggle panel open")
	}
	if !strings.Contains(m.noticeText, "closed") {
		t.Fatalf("expected closed notice, got %q", m.noticeText)
	}
}

func TestActionCopyCodeBlock(t *testing.T) {
	ui := tui.NewModel(tui.Header{Model: "test", Workspace: t.TempDir()})
	m := &conversationTUI{ui: ui, state: "ready"}
	_, cmd := m.update(tui.ActionMsg{Action: tui.Action{Kind: tui.ActionCopyCodeBlock, Prompt: "fmt.Println(42)"}})
	if cmd == nil {
		t.Fatal("expected clipboard command for ActionCopyCodeBlock")
	}
	if m.noticeText != "Copied code block." {
		t.Fatalf("expected notice %q, got %q", "Copied code block.", m.noticeText)
	}
}

func TestVimConsumesEscInConversationTUI(t *testing.T) {
	ui := tui.NewModel(tui.Header{Model: "test", Workspace: t.TempDir()})
	ui.Width = 100
	ui.Height = 30
	ui.Composer.SetVimMode(true)
	m := &conversationTUI{ui: ui, state: "ready", workspace: t.TempDir()}

	// In INSERT mode, Esc must be consumed by Vim (switches to NORMAL, does NOT open rewind or clear).
	if !m.ui.Composer.VimConsumesEsc() {
		t.Fatal("expected VimConsumesEsc()=true in INSERT mode")
	}
	_, _ = m.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.ui.Composer.VimInsertMode() {
		t.Fatal("expected Esc in INSERT mode to switch composer to NORMAL mode")
	}
	if !m.lastEscAt.IsZero() {
		t.Fatal("expected Esc in INSERT mode not to arm double-Esc rewind")
	}

	// In idle NORMAL mode, VimConsumesEsc is false so Esc falls through to conversationTUI.
	if m.ui.Composer.VimConsumesEsc() {
		t.Fatal("expected VimConsumesEsc()=false in idle NORMAL mode")
	}
	_, _ = m.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.lastEscAt.IsZero() {
		t.Fatal("expected Esc in idle NORMAL mode to arm double-Esc rewind timer")
	}
}

func TestExpandChainedCommands(t *testing.T) {
	cmds := map[string]ext.CustomCommand{
		"/first":  {Name: "first", Body: "FIRST($ARGUMENTS)"},
		"/second": {Name: "second", Body: "SECOND($ARGUMENTS)"},
	}

	got, ok := expandChainedCommands("/first /second hello world", cmds)
	if !ok {
		t.Fatal("expected chained commands to expand")
	}
	want := "FIRST()\n\nSECOND(hello world)"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	gotSingle, ok := expandChainedCommands("/first solo arg", cmds)
	if !ok || gotSingle != "FIRST(solo arg)" {
		t.Fatalf("got single (%q, %v), want (%q, true)", gotSingle, ok, "FIRST(solo arg)")
	}

	if _, ok := expandChainedCommands("/unknown arg", cmds); ok {
		t.Fatal("expected unknown command not to expand")
	}
}

func TestPersistentVimModeAndStatuslinePreferences(t *testing.T) {
	home := t.TempDir()
	ui := tui.NewModel(tui.Header{Model: "test", Workspace: t.TempDir()})
	m := &conversationTUI{
		ui:        ui,
		userHome:  home,
		workspace: t.TempDir(),
		state:     "ready",
	}

	_ = m.handlePromptInput("/vim")
	if !m.ui.Composer.VimMode() {
		t.Fatal("expected /vim to enable VimMode")
	}
	prefs := tui.LoadPreferences(home)
	if !prefs.VimMode {
		t.Fatal("expected VimMode=true persisted via /vim")
	}

	_ = m.applyStatuslineChoice("cost")
	prefs = tui.LoadPreferences(home)
	if prefs.Statusline == nil || !prefs.Statusline.HideCost {
		t.Fatalf("expected Statusline.HideCost=true persisted, got %#v", prefs.Statusline)
	}

	_ = m.applyConfigChoice("vim")
	prefs = tui.LoadPreferences(home)
	if prefs.VimMode {
		t.Fatal("expected VimMode=false persisted via /config")
	}
	if m.ui.Picker != tui.PickerConfig {
		t.Fatalf("expected PickerConfig refreshed after toggle, got %v", m.ui.Picker)
	}
}

func TestLocalConversationAPIMCPParity(_ *testing.T) {
	var _ mcpDaemonClient = (*localConversationAPI)(nil)
}

func TestNativeToolsRegistersPTYToolsByPolicy(t *testing.T) {
	ws := t.TempDir()
	reg, cleanup, err := cmdutil.NativeToolsWithCleanup(
		policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "enabled"},
		ws,
		4096,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("NativeToolsWithCleanup failed: %v", err)
	}
	defer cleanup()

	for _, name := range []string{"pty_start", "pty_write", "pty_read", "pty_kill"} {
		if _, ok := reg.Get(name); !ok {
			t.Fatalf("expected tool %q registered under writable policy", name)
		}
	}

	roReg, roCleanup, err := cmdutil.NativeToolsWithCleanup(
		policy.Policy{Sandbox: "read-only", Approval: "on-request", Network: "disabled"},
		ws,
		4096,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("read-only NativeToolsWithCleanup failed: %v", err)
	}
	defer roCleanup()

	for _, name := range []string{"pty_start", "pty_write", "pty_read", "pty_kill"} {
		if _, ok := roReg.Get(name); ok {
			t.Fatalf("expected tool %q omitted under read-only policy", name)
		}
	}
}
