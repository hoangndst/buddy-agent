package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestSideChatLifecycleAndActions(t *testing.T) {
	m := NewModel(Header{Model: "gpt-test", Workspace: "/tmp/ws"})
	m.Width, m.Height = 130, 30
	m.Transcript.Append(TranscriptBlock{
		ID:     "main-1",
		Kind:   BlockAssistantMessage,
		Role:   "assistant",
		Header: "Buddy",
		Body:   "Main transcript [link](https://example.com)",
	}, m.Width)
	m.SetScreenContent(ScreenContent{
		Header: []string{"header"},
		Footer: []string{"footer"},
	})

	if m.HasSideChat() || m.HasActiveOverlay() {
		t.Fatal("side chat should start closed")
	}
	m.OpenSideChat()
	if !m.HasSideChat() || !m.HasActiveOverlay() {
		t.Fatal("expected side chat to be active overlay")
	}
	// Transcript clicks & hyperlinks must be blocked behind side chat.
	if got := m.HyperlinkAt(1, 20); got != "" {
		t.Fatalf("expected hyperlink blocked behind side chat, got %q", got)
	}
	if handled, _ := m.ActivateTranscriptAt(1); handled {
		t.Fatal("expected transcript activation blocked behind side chat")
	}

	// Type a follow-up question and submit with Enter.
	for _, r := range "why?" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected ActionSendSideChat command")
	}
	msg, ok := cmd().(ActionMsg)
	if !ok || msg.Action.Kind != ActionSendSideChat || msg.Action.Prompt != "why?" {
		t.Fatalf("unexpected side chat submit action: %#v", cmd())
	}
	if !m.SideChat().Loading {
		t.Fatal("expected side chat Loading=true after submit")
	}

	// Render split pane at width >= 120 while loading.
	splitView := ansi.Strip(m.View().Content)
	if !strings.Contains(splitView, "Side Chat · /btw") || !strings.Contains(splitView, "Thinking…") {
		t.Fatalf("expected split side chat with loading indicator, got:\n%s", splitView)
	}

	// Add assistant answer with markdown, verify loading clears.
	m.AddSideChatMessage("assistant", "Because **reasons**.")
	if m.SideChat().Loading {
		t.Fatal("expected Loading=false after assistant message")
	}
	if got := m.LatestSideChatAnswer(); got != "Because **reasons**." {
		t.Fatalf("unexpected latest answer: %q", got)
	}

	// Copy latest answer with Alt+C on empty input (typing 'c' inserts text).
	m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if m.SideChat().Input != "c" {
		t.Fatalf("expected typing 'c' to append to side chat input, got %q", m.SideChat().Input)
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModAlt})
	if cmd == nil {
		t.Fatal("expected copy action")
	}
	copyMsg, ok := cmd().(ActionMsg)
	if !ok || copyMsg.Action.Kind != ActionCopyFocusedBlock || copyMsg.Action.Prompt != "Because **reasons**." {
		t.Fatalf("unexpected copy action: %#v", cmd())
	}

	// Narrow floating drawer layout.
	m.Width, m.Height = 80, 24
	drawerView := ansi.Strip(m.View().Content)
	if !strings.Contains(drawerView, "Side Chat · /btw") {
		t.Fatalf("expected floating drawer side chat at width 80, got:\n%s", drawerView)
	}

	// Scroll with Up/Down/PgUp/PgDn.
	m.AddSideChatMessage("assistant", strings.Repeat("line\n", 40))
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if m.SideChat().Scroll != 1 {
		t.Fatalf("expected scroll 1, got %d", m.SideChat().Scroll)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.SideChat().Scroll <= 1 {
		t.Fatalf("expected pgup to increase scroll, got %d", m.SideChat().Scroll)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})

	// Esc dismisses side chat without modifying main transcript.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.HasSideChat() {
		t.Fatal("expected Esc to close side chat")
	}
	if len(m.Transcript.Blocks) != 1 || m.Transcript.Blocks[0].ID != "main-1" {
		t.Fatalf("main transcript should be untouched, got %#v", m.Transcript.Blocks)
	}
}

func TestBlockSystemStatusHeaderRendering(t *testing.T) {
	withHeader, _ := RenderBlock(TranscriptBlock{
		Kind:   BlockSystemStatus,
		Header: "Context compacted",
		Body:   "Removed 12 old tool outputs",
	}, nil, 80, "", "", false)
	plain := ansi.Strip(withHeader)
	if !strings.Contains(plain, "Context compacted\nRemoved 12 old tool outputs") {
		t.Fatalf("expected header above body, got %q", plain)
	}

	withoutHeader, _ := RenderBlock(TranscriptBlock{
		Kind: BlockSystemStatus,
		Body: "Notice only",
	}, nil, 80, "", "", false)
	if ansi.Strip(withoutHeader) != "Notice only" {
		t.Fatalf("expected body only when header empty, got %q", ansi.Strip(withoutHeader))
	}
}

func TestChromaDiffTintingAndApprovalHighlighting(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	defer resetTerminalBackground()

	// Theme-aware Chroma style selection.
	SetTheme("catppuccin")
	SetTerminalDarkBackground(true)
	darkStyle := diffChromaStyle()
	if darkStyle == nil {
		t.Fatal("expected non-nil dark chroma style")
	}
	SetTerminalDarkBackground(false)
	lightStyle := diffChromaStyle()
	if lightStyle == nil {
		t.Fatal("expected non-nil light chroma style")
	}
	if darkStyle.Name == lightStyle.Name {
		t.Fatalf("expected distinct dark/light chroma styles for catppuccin, both %q", darkStyle.Name)
	}

	// Fallback line tinting (unknown extension) still carries background ANSI code.
	SetTerminalDarkBackground(true)
	fallback := styleDiffLineForFile("notes.unknownext", "+hello world", 0, 40)
	if !strings.Contains(fallback, "\x1b[") {
		t.Fatalf("expected ANSI tint on fallback diff line, got %q", fallback)
	}
	// Side-by-side right padding should be tinted (ANSI sequence around trailing spaces).
	cell := renderSideBySideCell("notes.unknownext", "+hi", 12, "+")
	if ansi.StringWidth(cell) != 12 {
		t.Fatalf("expected width 12 side-by-side cell, got %d (%q)", ansi.StringWidth(cell), ansi.Strip(cell))
	}
	if !strings.Contains(cell, "48;") {
		t.Fatalf("expected background tint ANSI code in side-by-side cell, got %q", cell)
	}

	// Approval modal inline diff uses Chroma highlighting.
	req := ApprovalRequest{
		Tool:          "edit_file",
		ArgumentsJSON: `{"path":"main.go","old_string":"return 1","new_string":"return 2"}`,
	}
	modal := NewApprovalModal(req.ArgumentsJSON, 80, 24)
	view := modal.View(req, 80, 14)
	if !strings.Contains(view, "return") || !strings.Contains(view, "48;") {
		t.Fatalf("expected Chroma-tinted inline diff in approval modal, got %q", view)
	}
}

func TestAskUserModalOtherInputAndScrollStep(t *testing.T) {
	m := NewModel(Header{})
	m.Width, m.Height = 80, 10
	opts := []string{"opt1", "opt2", "opt3", "opt4", "opt5", "opt6", "opt7", "opt8"}
	m.OpenAskUserModal("Pick one", opts, false)

	// Render once to capture visible avail height (10 - 2 header - 2 footer = 6).
	lines := m.AskUserModalView(80, 10)
	if len(lines) != 10 {
		t.Fatalf("expected 10 rows, got %d", len(lines))
	}
	if m.askUserModal.lastAvail != 6 {
		t.Fatalf("expected lastAvail 6, got %d", m.askUserModal.lastAvail)
	}

	// PgDn should advance cursor by visible avail (6).
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if m.askUserModal.Cursor != 6 {
		t.Fatalf("expected cursor 6 after pgdn, got %d", m.askUserModal.Cursor)
	}
	// Move down to virtual "Other (type custom answer)" option (index 8).
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.askUserModal.Cursor != len(opts) {
		t.Fatalf("expected cursor on Other option (%d), got %d", len(opts), m.askUserModal.Cursor)
	}

	// Enter switches into inline text input.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.askUserModal.OtherActive {
		t.Fatal("expected OtherActive=true after Enter on Other option")
	}
	// Esc exits OtherActive back to option list without closing modal.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.askUserModal.OtherActive || !m.HasAskUserModal() {
		t.Fatal("expected Esc in OtherActive to return to option list")
	}
	// Re-enter OtherActive, type custom text, confirm.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	for _, r := range "custom!" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	msg, ok := cmd().(ActionMsg)
	if !ok || msg.Action.Kind != ActionRespondAskUser || msg.Action.Prompt != "custom" || msg.Action.Canceled {
		t.Fatalf("unexpected custom AskUser action: %#v", cmd())
	}

	// Empty multi-select Enter should NOT mark Canceled=true.
	m.OpenAskUserModal("Pick many", []string{"a", "b"}, true)
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	msg, ok = cmd().(ActionMsg)
	if !ok || msg.Action.Canceled || len(msg.Action.SelectedOptions) != 0 {
		t.Fatalf("expected non-canceled empty multi-select, got %#v", cmd())
	}

	// Esc SHOULD mark Canceled=true.
	m.OpenAskUserModal("Pick many", []string{"a", "b"}, true)
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	msg, ok = cmd().(ActionMsg)
	if !ok || !msg.Action.Canceled {
		t.Fatalf("expected canceled=true on Esc, got %#v", cmd())
	}
}

func TestNarrowFooterBudgetAndStatuslineConfig(t *testing.T) {
	f := Footer{
		Width:              52,
		Model:              "claude-sonnet-4-5",
		Workspace:          "/home/user/projects/buddy-agent",
		Policy:             PolicyView{Approval: "ask"},
		VimMode:            "NORMAL",
		PlanMode:           true,
		ReasoningEffort:    "high",
		TokensPerSec:       85,
		CostUSD:            0.12,
		ContextTokensUsed:  50,
		ContextTokensLimit: 100,
	}
	narrow := ansi.Strip(statusLine(f))
	// On narrow 52-col terminal, lowest priority badges (t/s, $cost) must be shed before model/dir shrink.
	if strings.Contains(narrow, "t/s") || strings.Contains(narrow, "$0.12") {
		t.Fatalf("expected t/s and cost shed on narrow footer, got %q", narrow)
	}
	if !strings.Contains(narrow, "claude-sonne") {
		t.Fatalf("expected model to stay readable (>=12 chars), got %q", narrow)
	}

	// StatuslineConfig hides selected badges even on wide terminals.
	f.Width = 140
	f.Statusline = &StatuslineConfig{
		HideTokensPerSec: true,
		HideCost:         true,
		HideEffort:       true,
		HideVim:          true,
		HideContext:      true,
		HidePlan:         true,
	}
	wide := ansi.Strip(statusLine(f))
	for _, hidden := range []string{"t/s", "$0.12", "high", "NORMAL", "50% ctx", "plan"} {
		if strings.Contains(wide, hidden) {
			t.Fatalf("expected badge %q hidden by StatuslineConfig, got %q", hidden, wide)
		}
	}
}

func TestVimMotionsOperatorsUndoVisual(t *testing.T) {
	c := NewComposer(nil)
	c.SetVimMode(true)
	c.SetValue("one two three four", 80, 24)
	press := func(k string) {
		var msg tea.KeyPressMsg
		switch k {
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		default:
			r := []rune(k)[0]
			msg = tea.KeyPressMsg{Code: r, Text: k}
		}
		c.handleVimKey(msg, 80, 24)
	}

	// Enter NORMAL mode, jump to start with 0.
	press("esc")
	press("0")
	// Numeric count 3w moves to "four".
	press("3")
	press("w")
	if got := c.cursorByteOffset(c.Value()); got != strings.Index(c.Value(), "four") {
		t.Fatalf("expected 3w at 'four', got offset %d (%q)", got, c.Value())
	}
	// b moves back to "three", e moves to end of "three".
	press("b")
	press("e")
	if got := c.Value()[c.cursorByteOffset(c.Value())]; got != 'e' {
		t.Fatalf("expected cursor on 'e' at end of 'three', got %q", got)
	}
	// gg jumps to start.
	press("g")
	press("g")
	if c.cursorByteOffset(c.Value()) != 0 {
		t.Fatalf("expected gg at 0, got %d", c.cursorByteOffset(c.Value()))
	}
	// f/;/, find character.
	press("f")
	press("t")
	if c.cursorByteOffset(c.Value()) != strings.Index(c.Value(), "two") {
		t.Fatalf("expected ft at 'two', got %d", c.cursorByteOffset(c.Value()))
	}
	press(";")
	if c.cursorByteOffset(c.Value()) != strings.Index(c.Value(), "three") {
		t.Fatalf("expected ; at 'three', got %d", c.cursorByteOffset(c.Value()))
	}
	press(",")
	if c.cursorByteOffset(c.Value()) != strings.Index(c.Value(), "two") {
		t.Fatalf("expected , back at 'two', got %d", c.cursorByteOffset(c.Value()))
	}

	// dw deletes "two ", u undoes it.
	press("d")
	press("w")
	if c.Value() != "one three four" {
		t.Fatalf("expected 'one three four' after dw, got %q", c.Value())
	}
	press("u")
	if c.Value() != "one two three four" {
		t.Fatalf("expected undo to restore text, got %q", c.Value())
	}

	// D deletes to end of line, u restores.
	press("D")
	if c.Value() != "one " {
		t.Fatalf("expected 'one ' after D, got %q", c.Value())
	}
	press("u")
	if c.Value() != "one two three four" {
		t.Fatalf("expected undo after D, got %q", c.Value())
	}

	// yw yanks word into KillRing without modifying text.
	press("y")
	press("w")
	if c.KillRing != "two " || c.Value() != "one two three four" {
		t.Fatalf("unexpected yw result: kill=%q val=%q", c.KillRing, c.Value())
	}

	// cw deletes word and enters INSERT mode.
	press("c")
	press("w")
	if !c.VimInsertMode() || c.Value() != "one three four" {
		t.Fatalf("expected cw to delete word and enter INSERT, insert=%v val=%q", c.VimInsertMode(), c.Value())
	}
	press("esc")
	press("u")

	// Visual mode delete (v -> e -> d).
	press("0")
	press("v")
	if !c.VimVisualMode() || c.VimModeLabel() != "VISUAL" {
		t.Fatal("expected VISUAL mode active")
	}
	press("e")
	press("d")
	if c.VimVisualMode() || c.Value() != " two three four" {
		t.Fatalf("unexpected visual delete result: visual=%v val=%q", c.VimVisualMode(), c.Value())
	}

	// cc clears line and enters INSERT.
	press("c")
	press("c")
	if !c.VimInsertMode() || c.Value() != "" {
		t.Fatalf("expected cc to clear line and enter INSERT, insert=%v val=%q", c.VimInsertMode(), c.Value())
	}
	press("esc")
	press("u")
	if c.Value() != " two three four" {
		t.Fatalf("expected undo after cc, got %q", c.Value())
	}
}

func TestSidePanelAndHighCraftSurfaces(t *testing.T) {
	m := NewModel(Header{Model: "gpt-test", Workspace: "/tmp/ws"})
	m.Width, m.Height = 130, 30
	m.SetScreenContent(ScreenContent{Header: []string{"hdr"}, Footer: []string{"ftr"}})

	// Populate side panel state.
	m.Todos = []TodoItem{{ID: "1", Content: "Ship craft", Status: "in_progress"}}
	m.SetDiffStats(DiffStats{FilesChanged: 3, Additions: 42, Deletions: 7})
	m.SetBGJobs([]Choice{{ID: "j1", Label: "go test", State: "running"}})
	m.reduce(Event{
		Kind:   EventActivityStarted,
		TurnID: "t1",
		Activity: &Activity{
			Identity:  "sub-1",
			Tool:      "invoke_subagent",
			AgentName: "verifier",
		},
	})

	// Ctrl+B toggles side panel.
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionToggleSidePanel {
		t.Fatalf("expected ActionToggleSidePanel, got %#v", cmd())
	}
	if !m.SidePanelOpen() {
		t.Fatal("expected side panel open after Ctrl+B")
	}
	rendered := ansi.Strip(m.View().Content)
	for _, want := range []string{"Workbench", "Ship craft", "+42", "verifier", "go test"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("expected side panel to contain %q, got:\n%s", want, rendered)
		}
	}

	// EventToolArgDelta live preview updates running BlockToolActivity.
	m.reduce(Event{
		Kind:     EventActivityStarted,
		TurnID:   "t1",
		Activity: &Activity{Identity: "edit-1", Tool: "edit_file"},
	})
	m.reduce(Event{
		Kind:     EventToolArgDelta,
		TurnID:   "t1",
		Text:     `{"path":"internal/tui/app.go"`,
		Activity: &Activity{Identity: "edit-1", Tool: "edit_file"},
	})
	idx := m.activityBlock("edit-1")
	if idx < 0 || !strings.Contains(m.Transcript.Blocks[idx].Activity.Summary, "Editing internal/tui/app.go…") {
		t.Fatalf("expected live tool arg preview, got %#v", m.Transcript.Blocks[idx].Activity)
	}

	// PickerSkills renders preview line.
	m.reduce(Event{
		Kind:       EventPickerSnapshot,
		PickerKind: PickerSkills,
		Choices:    []Choice{{ID: "s1", Label: "review", Detail: "Reviews diffs carefully"}},
	})
	pickerOut := ansi.Strip(strings.Join(m.PickerView(12), "\n"))
	if !strings.Contains(pickerOut, "Skills") || !strings.Contains(pickerOut, "Preview: Reviews diffs carefully") {
		t.Fatalf("expected PickerSkills with preview, got:\n%s", pickerOut)
	}
	m.closePicker()

	// Alt+Backspace on empty composer removes last image chip.
	m.Composer.AddImage("/tmp/a.png")
	m.Composer.AddImage("/tmp/b.png")
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModAlt})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionRemoveImageChip {
		t.Fatalf("expected ActionRemoveImageChip, got %#v", cmd())
	}
	if len(m.Composer.AttachedImages) != 1 || m.Composer.AttachedImages[0] != "/tmp/a.png" {
		t.Fatalf("expected b.png removed, got %#v", m.Composer.AttachedImages)
	}

	// ActionCopyFocusedBlock under F6 with custom copy_block keybinding.
	m.SetKeybindings(map[string]string{
		"focus_activity": "f7",
		"copy_block":     "y",
		"jump_prev_turn": "alt+p",
		"jump_next_turn": "alt+n",
		"search_next":    "j",
		"search_prev":    "k",
	})
	m.Transcript.Append(TranscriptBlock{
		ID:     "tool-copy",
		Kind:   BlockToolActivity,
		Header: "Done bash",
		Body:   "hello output",
	}, m.Width)
	m.Update(tea.KeyPressMsg{Code: tea.KeyF7})
	if !m.TranscriptFocused {
		t.Fatal("expected remapped focus_activity to focus transcript")
	}
	m.SelectedActivity = "tool-copy"
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionCopyFocusedBlock || action.Action.Prompt != "hello output" {
		t.Fatalf("expected ActionCopyFocusedBlock with body, got %#v", cmd())
	}
}
