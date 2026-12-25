package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestSidePanelToggleStateAndSplitWrapping(t *testing.T) {
	m := NewModel(Header{Model: "gpt-test", Workspace: "/tmp/ws"})
	m.Width, m.Height = 130, 30
	m.SetScreenContent(ScreenContent{Header: []string{"hdr"}, Footer: []string{"ftr"}})

	// Ctrl+B opens and emits Prompt: "open".
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	msg, ok := cmd().(ActionMsg)
	if !ok || msg.Action.Kind != ActionToggleSidePanel || msg.Action.Prompt != "open" {
		t.Fatalf("expected ActionToggleSidePanel(open), got %#v", cmd())
	}
	if !m.SidePanelOpen() {
		t.Fatal("expected sidePanelOpen=true after first Ctrl+B")
	}

	// Second Ctrl+B closes and emits Prompt: "closed".
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	msg, ok = cmd().(ActionMsg)
	if !ok || msg.Action.Kind != ActionToggleSidePanel || msg.Action.Prompt != "closed" {
		t.Fatalf("expected ActionToggleSidePanel(closed), got %#v", cmd())
	}
	if m.SidePanelOpen() {
		t.Fatal("expected sidePanelOpen=false after second Ctrl+B")
	}

	// Re-open side panel and verify a long line wraps inside mainW instead of truncating with "…".
	m.SetSidePanelOpen(true)
	sentinel := "TAILMARKER999"
	longText := strings.Repeat("word ", 24) + sentinel
	m.Transcript.Append(TranscriptBlock{
		ID:   "long-1",
		Kind: BlockAssistantMessage,
		Role: "assistant",
		Body: longText,
	}, m.Width)
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, sentinel) {
		t.Fatalf("expected split-mode SidePanel transcript to wrap and keep %q visible, got:\n%s", sentinel, view)
	}

	// Also verify split-mode SideChat wraps cleanly to mainW.
	m.SetSidePanelOpen(false)
	m.OpenSideChat()
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, sentinel) {
		t.Fatalf("expected split-mode SideChat transcript to wrap and keep %q visible, got:\n%s", sentinel, view)
	}
}

func TestSideChatTypingCShiftedKeysAndCopyShortcuts(t *testing.T) {
	m := NewModel(Header{Model: "gpt-test"})
	m.Width, m.Height = 130, 30
	m.OpenSideChat()
	m.AddSideChatMessage("assistant", "Answer body")

	// Typing "check Foo" including 'c' and shifted 'F' works cleanly.
	for _, k := range []tea.KeyPressMsg{
		{Code: 'c', Text: "c"},
		{Code: 'h', Text: "h"},
		{Code: 'e', Text: "e"},
		{Code: 'c', Text: "c"},
		{Code: 'k', Text: "k"},
		{Code: tea.KeySpace, Text: " "},
		{Code: 'F', Text: "F", Mod: tea.ModShift},
		{Code: 'o', Text: "o"},
		{Code: 'o', Text: "o"},
	} {
		m.Update(k)
	}
	if got := m.SideChat().Input; got != "check Foo" {
		t.Fatalf("expected SideChat input %q, got %q", "check Foo", got)
	}

	// Alt+C copies latest answer even with non-empty input.
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModAlt})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionCopyFocusedBlock || action.Action.Prompt != "Answer body" {
		t.Fatalf("expected Alt+C copy action, got %#v", cmd())
	}

	// Ctrl+Y also copies latest answer.
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionCopyFocusedBlock || action.Action.Prompt != "Answer body" {
		t.Fatalf("expected Ctrl+Y copy action, got %#v", cmd())
	}
}

func TestPickerFilterAcceptsShiftedKeys(t *testing.T) {
	m := NewModel(Header{Model: "gpt-test"})
	m.Width, m.Height = 80, 24
	m.reduce(Event{
		Kind:       EventPickerSnapshot,
		PickerKind: PickerModel,
		Choices:    []Choice{{ID: "m1", Label: "Alpha"}, {ID: "m2", Label: "Beta"}},
	})
	m.Update(tea.KeyPressMsg{Code: 'A', Text: "A", Mod: tea.ModShift})
	m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if m.PickerFilter != "Al" {
		t.Fatalf("expected PickerFilter %q, got %q", "Al", m.PickerFilter)
	}
}

func TestAskUserOtherInputShiftedKeysPasteAndHorizontalScroll(t *testing.T) {
	m := NewModel(Header{Model: "gpt-test"})
	m.Width, m.Height = 40, 12
	m.OpenAskUserModal("Pick one?", []string{"Option A"}, false)

	// Move to Other option and activate it.
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.askUserModal.OtherActive {
		t.Fatal("expected OtherActive=true")
	}

	// Shifted key works.
	m.Update(tea.KeyPressMsg{Code: 'H', Text: "H", Mod: tea.ModShift})
	m.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	if m.askUserModal.OtherInput != "Hi" {
		t.Fatalf("expected OtherInput %q, got %q", "Hi", m.askUserModal.OtherInput)
	}

	// PasteMsg routes into OtherInput when OtherActive.
	longSuffix := strings.Repeat("abcdefghij", 6) + "ENDCURSOR"
	m.Update(tea.PasteMsg{Content: " " + longSuffix})
	if !strings.HasSuffix(m.askUserModal.OtherInput, "ENDCURSOR") {
		t.Fatalf("expected pasted text in OtherInput, got %q", m.askUserModal.OtherInput)
	}

	// Horizontal window scrolling keeps the end of input and cursor visible.
	rendered := ansi.Strip(strings.Join(m.AskUserModalView(40, 10), "\n"))
	if !strings.Contains(rendered, "ENDCURSOR▌") {
		t.Fatalf("expected horizontal scroll to keep cursor visible, got:\n%s", rendered)
	}
}

func TestEventToolArgDeltaAutoCreateDiffPreviewAndMerge(t *testing.T) {
	m := NewModel(Header{Model: "gpt-test", Workspace: "/tmp/ws"})
	m.Width, m.Height = 100, 30

	// Delta arrives BEFORE EventActivityStarted.
	m.reduce(Event{
		Kind:     EventToolArgDelta,
		TurnID:   "t1",
		Text:     `{"path":"internal/tui/foo.go","target":"oldLine()`,
		Activity: &Activity{Identity: "call-1", Tool: "edit_file"},
	})
	m.reduce(Event{
		Kind:     EventToolArgDelta,
		TurnID:   "t1",
		Text:     `","replacement":"newLine()"}`,
		Activity: &Activity{Identity: "call-1", Tool: "edit_file"},
	})

	idx := m.activityBlock("call-1")
	if idx < 0 {
		t.Fatal("expected pending streaming BlockToolActivity to be auto-created")
	}
	block := m.Transcript.Blocks[idx]
	if block.Activity == nil || !strings.Contains(block.Activity.Summary, "Editing internal/tui/foo.go…") {
		t.Fatalf("expected Editing preview, got %#v", block.Activity)
	}
	bodyPlain := ansi.Strip(block.Body)
	if !strings.Contains(bodyPlain, "- oldLine()") || !strings.Contains(bodyPlain, "+ newLine()") {
		t.Fatalf("expected live compact diff preview in block body, got %q", bodyPlain)
	}

	countBefore := 0
	for _, b := range m.Transcript.Blocks {
		if b.Kind == BlockToolActivity && b.Activity != nil && b.Activity.Identity == "call-1" {
			countBefore++
		}
	}
	if countBefore != 1 {
		t.Fatalf("expected 1 streaming block, got %d", countBefore)
	}

	// EventActivityStarted with matching Identity reuses/merges without duplicating.
	m.reduce(Event{
		Kind:     EventActivityStarted,
		TurnID:   "t1",
		Activity: &Activity{Identity: "call-1", Tool: "edit_file", Path: "internal/tui/foo.go"},
	})
	countAfter := 0
	for _, b := range m.Transcript.Blocks {
		if b.Kind == BlockToolActivity && b.Activity != nil && b.Activity.Identity == "call-1" {
			countAfter++
		}
	}
	if countAfter != 1 {
		t.Fatalf("expected EventActivityStarted to merge into existing block, got %d blocks", countAfter)
	}

	// Completing clears streamingToolArgs entry.
	exitCode := 0
	m.reduce(Event{
		Kind:     EventActivityCompleted,
		TurnID:   "t1",
		Text:     "updated",
		Activity: &Activity{Identity: "call-1", Tool: "edit_file", ExitCode: &exitCode},
	})
	if _, ok := m.streamingToolArgs["call-1"]; ok {
		t.Fatal("expected streamingToolArgs entry to be cleared on completion")
	}
}

func TestVimConsumesEscAndSearchNPriority(t *testing.T) {
	c := NewComposer(nil)
	if c.VimConsumesEsc() {
		t.Fatal("expected VimConsumesEsc=false when Vim mode disabled")
	}
	c.SetVimMode(true)
	if !c.VimConsumesEsc() {
		t.Fatal("expected VimConsumesEsc=true in INSERT mode")
	}
	// Exit INSERT to NORMAL.
	c.handleVimKey(tea.KeyPressMsg{Code: tea.KeyEsc}, 80, 24)
	if c.VimConsumesEsc() {
		t.Fatal("expected VimConsumesEsc=false in idle NORMAL mode")
	}
	// Pending operator 'd'.
	c.handleVimKey(tea.KeyPressMsg{Code: 'd', Text: "d"}, 80, 24)
	if !c.VimConsumesEsc() {
		t.Fatal("expected VimConsumesEsc=true with pending Vim operator")
	}
	c.handleVimKey(tea.KeyPressMsg{Code: tea.KeyEsc}, 80, 24)
	// VISUAL mode.
	c.handleVimKey(tea.KeyPressMsg{Code: 'v', Text: "v"}, 80, 24)
	if !c.VimConsumesEsc() {
		t.Fatal("expected VimConsumesEsc=true in VISUAL mode")
	}

	// n/N must not steal keys from Vim NORMAL mode even when SearchQuery is set.
	m := NewModel(Header{Model: "gpt-test"})
	m.Width, m.Height = 80, 24
	m.Composer.SetVimMode(true)
	m.Composer.handleVimKey(tea.KeyPressMsg{Code: tea.KeyEsc}, 80, 24) // NORMAL mode
	m.SearchQuery = "match"
	m.Transcript.Append(TranscriptBlock{ID: "b1", Kind: BlockAssistantMessage, Body: "first match"}, 80)
	m.Transcript.Append(TranscriptBlock{ID: "b2", Kind: BlockAssistantMessage, Body: "second match"}, 80)
	m.SearchMatchIndex = 0
	m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if m.SearchMatchIndex != 0 {
		t.Fatalf("expected Vim NORMAL mode to prevent transcript search n jump, got match index %d", m.SearchMatchIndex)
	}
	// When transcript is focused, n works.
	m.TranscriptFocused = true
	m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if m.SearchMatchIndex != 1 {
		t.Fatalf("expected focused transcript search n to advance match index to 1, got %d", m.SearchMatchIndex)
	}
}

func TestPreferencesPersistVimModeAndStatusline(t *testing.T) {
	home := t.TempDir()
	path := PreferencesPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// Backwards-compatible load of theme-only JSON.
	if err := os.WriteFile(path, []byte(`{"theme":"ocean"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := LoadPreferences(home)
	if loaded.Theme != "ocean" || loaded.VimMode || loaded.Statusline != nil {
		t.Fatalf("unexpected backwards-compatible load: %#v", loaded)
	}

	// Persist VimMode and Statusline while preserving Theme.
	if err := SaveVimModePreference(home, true); err != nil {
		t.Fatal(err)
	}
	cfg := StatuslineConfig{HideCost: true, HideTokensPerSec: true}
	if err := SaveStatuslinePreference(home, cfg); err != nil {
		t.Fatal(err)
	}
	after := LoadPreferences(home)
	if after.Theme != "ocean" {
		t.Fatalf("expected theme preserved as ocean, got %q", after.Theme)
	}
	if !after.VimMode {
		t.Fatal("expected VimMode=true persisted")
	}
	if after.Statusline == nil || !after.Statusline.HideCost || !after.Statusline.HideTokensPerSec || after.Statusline.HideVim {
		t.Fatalf("unexpected persisted statusline: %#v", after.Statusline)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid preferences JSON: %v", err)
	}
}

func TestEmojiShortcodeExpansionOutsideCode(t *testing.T) {
	input := strings.Join([]string{
		"Ship it :rocket: :white_check_mark: :sparkles:",
		"Inline `:bug: :fire:` stays literal",
		"```go",
		"// :wrench: :tada: inside fence stays literal",
		"```",
		"After fence :warning: :100: :unknown_xyz:",
	}, "\n")
	got := expandEmojiShortcodes(input)
	for _, want := range []string{"🚀", "✅", "✨", "⚠️", "💯", "`:bug: :fire:`", "// :wrench: :tada:", ":unknown_xyz:"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in expanded markdown, got:\n%s", want, got)
		}
	}
}

func TestCopyCodeBlockCyclesUnderF6(t *testing.T) {
	m := NewModel(Header{Model: "gpt-test"})
	m.Width, m.Height = 80, 24
	m.Transcript.Append(TranscriptBlock{
		ID:   "asst-code",
		Kind: BlockAssistantMessage,
		Role: "assistant",
		Body: "First:\n```go\nfmt.Println(1)\n```\nSecond:\n```sh\necho hi\n```",
	}, 80)

	m.Update(tea.KeyPressMsg{Code: tea.KeyF6})
	if !m.TranscriptFocused || m.SelectedActivity != "asst-code" {
		t.Fatalf("expected F6 to focus assistant block with code fences, focused=%v selected=%q", m.TranscriptFocused, m.SelectedActivity)
	}

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	msg, ok := cmd().(ActionMsg)
	if !ok || msg.Action.Kind != ActionCopyCodeBlock || msg.Action.Prompt != "fmt.Println(1)" {
		t.Fatalf("expected first code block copy, got %#v", cmd())
	}

	_, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	msg, ok = cmd().(ActionMsg)
	if !ok || msg.Action.Kind != ActionCopyCodeBlock || msg.Action.Prompt != "echo hi" {
		t.Fatalf("expected second code block copy, got %#v", cmd())
	}

	// Cycles back to first block.
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	msg, ok = cmd().(ActionMsg)
	if !ok || msg.Action.Kind != ActionCopyCodeBlock || msg.Action.Prompt != "fmt.Println(1)" {
		t.Fatalf("expected wrapped first code block copy, got %#v", cmd())
	}
}

func TestFormatInlineImageProtocols(t *testing.T) {
	t.Run("kitty window id", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("TERM_PROGRAM", "")
		t.Setenv("KITTY_WINDOW_ID", "1")
		got := FormatInlineImage("image/png", "YWJj", 12)
		if !strings.HasPrefix(got, "\x1b_Gf=100,a=T,c=12;YWJj\x1b\\") {
			t.Fatalf("unexpected kitty sequence: %q", got)
		}
	})

	t.Run("kitty term chunked", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-kitty")
		t.Setenv("TERM_PROGRAM", "")
		t.Setenv("KITTY_WINDOW_ID", "")
		payload := strings.Repeat("A", 5000)
		got := FormatInlineImage("image/png", payload, 10)
		if !strings.Contains(got, ",m=1;") || !strings.Contains(got, "\x1b_Gm=0;") {
			t.Fatalf("expected chunked kitty sequence, got len=%d", len(got))
		}
	})

	t.Run("iterm2", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("KITTY_WINDOW_ID", "")
		t.Setenv("TERM_PROGRAM", "iTerm.app")
		got := FormatInlineImage("image/png", "YWJj", 15)
		want := "\x1b]1337;File=inline=1;width=15;preserveAspectRatio=1;type=image/png:YWJj\a"
		if got != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
	})

	t.Run("wezterm", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("KITTY_WINDOW_ID", "")
		t.Setenv("TERM_PROGRAM", "WezTerm")
		if DetectGraphicsProtocol() != GraphicsITerm2 {
			t.Fatalf("expected WezTerm to use GraphicsITerm2")
		}
	})

	t.Run("no_color fallback", func(t *testing.T) {
		t.Setenv("NO_COLOR", "1")
		t.Setenv("KITTY_WINDOW_ID", "1")
		if got := FormatInlineImage("image/png", "YWJj", 10); got != "" {
			t.Fatalf("expected empty fallback under NO_COLOR, got %q", got)
		}
	})

	t.Run("dumb term fallback", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "dumb")
		t.Setenv("KITTY_WINDOW_ID", "1")
		if got := FormatInlineImage("image/png", "YWJj", 10); got != "" {
			t.Fatalf("expected empty fallback under TERM=dumb, got %q", got)
		}
	})

	t.Run("unsupported terminal fallback", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("KITTY_WINDOW_ID", "")
		t.Setenv("TERM_PROGRAM", "Apple_Terminal")
		if got := FormatInlineImage("image/png", "YWJj", 10); got != "" {
			t.Fatalf("expected empty fallback for unsupported terminal, got %q", got)
		}
	})

	t.Run("escape injection rejected and mimetype sanitized", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("KITTY_WINDOW_ID", "1")
		t.Setenv("TERM_PROGRAM", "")
		for _, bad := range []string{"YWJj\x1b\\pwn", "YWJj\apwn", "YWJj;pwn", "YWJj\\pwn"} {
			if got := FormatInlineImage("image/png", bad, 10); got != "" {
				t.Fatalf("expected empty output for injected base64 %q, got %q", bad, got)
			}
		}
		t.Setenv("KITTY_WINDOW_ID", "")
		t.Setenv("TERM_PROGRAM", "iTerm.app")
		got := FormatInlineImage("image/png\x1b\a\r\n;:", "YWJj", 10)
		want := "\x1b]1337;File=inline=1;width=10;preserveAspectRatio=1;type=image/png:YWJj\a"
		if got != want {
			t.Fatalf("expected sanitized mimeType %q, got %q", want, got)
		}
	})
}
