package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestFooterOverlaysAndDuplicateErrorSuppression(t *testing.T) {
	rows := RenderFooter(Footer{
		Width:            80,
		Height:           12,
		State:            "ready",
		Error:            "boom error",
		StatusText:       "boom error",
		SearchBar:        "search: foo (1/2)",
		ImageChips:       "[img: shot.png]",
		ScrollPill:       ScrollPillText,
		VimMode:          "NORMAL",
		Composer:         "› draft",
		ContextTokensUsed: 100,
		ContextTokensLimit: 1000,
	})
	plain := ansi.Strip(strings.Join(rows, "\n"))
	if strings.Count(plain, "boom error") != 1 {
		t.Fatalf("expected error to appear exactly once, got:\n%s", plain)
	}
	for _, want := range []string{ScrollPillText, "[img: shot.png]", "search: foo (1/2)", "NORMAL"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected footer to contain %q, got:\n%s", want, plain)
		}
	}

	revRows := RenderFooter(Footer{
		Width:            80,
		Height:           10,
		State:            "ready",
		ReverseSearchBar: "(reverse-i-search)`abc': abcde",
		Composer:         "› ",
		VimMode:          "INSERT",
	})
	revPlain := ansi.Strip(strings.Join(revRows, "\n"))
	if !strings.Contains(revPlain, "(reverse-i-search)`abc': abcde") || !strings.Contains(revPlain, "INSERT") {
		t.Fatalf("expected reverse search and INSERT badge, got:\n%s", revPlain)
	}
}

func TestScreenContentViewShowsSearchReverseSearchImageChipsAndScrollPill(t *testing.T) {
	m := NewModel(Header{Model: "m", Workspace: "/tmp"})
	m.Width, m.Height = 80, 20
	m.SetScreenContent(ScreenContent{
		Header: []string{"header"},
		Footer: []string{"footer-composer"},
	})
	m.Transcript.Append(TranscriptBlock{ID: "b1", Kind: BlockAssistantMessage, Role: "assistant", Header: "Buddy", Body: "hello world"}, 80)

	// Image chips in screenContent mode.
	m.Composer.AddImage("/tmp/diagram.png")
	m.SearchActive = true
	m.SearchQuery = "hello"
	m.Transcript.ScrollOffset = 2
	m.hasUnreadBelow = true

	view := ansi.Strip(m.View().Content)
	for _, want := range []string{ScrollPillText, "[img: diagram.png]", "search: hello"} {
		if !strings.Contains(view, want) {
			t.Fatalf("screenContent view missing %q:\n%s", want, view)
		}
	}

	// Reverse search in screenContent mode.
	m.SearchActive = false
	m.Composer.ReverseSearchActive = true
	m.Composer.ReverseSearchQuery = "hel"
	m.Composer.ReverseSearchMatch = "hello"
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "(reverse-i-search)`hel': hello") {
		t.Fatalf("screenContent view missing reverse search bar:\n%s", view)
	}
}

func TestModalMouseGuardsScrollingCopyLabelsAndHasActiveOverlay(t *testing.T) {
	m := NewModel(Header{Model: "m", Workspace: "/tmp"})
	m.Width, m.Height = 80, 20
	m.SetScreenContent(ScreenContent{Header: []string{"header"}, Footer: []string{"footer"}})
	m.Transcript.Append(TranscriptBlock{ID: "b1", Kind: BlockAssistantMessage, Role: "assistant", Header: "Buddy", Body: "See [link](https://example.com)"}, 80)

	if m.HasActiveOverlay() {
		t.Fatal("expected no active overlay initially")
	}

	// Help modal: mouse guards + copy labels + scrolling.
	m.OpenHelpModal()
	if !m.HasActiveOverlay() {
		t.Fatal("expected HasActiveOverlay=true with HelpModal open")
	}
	if _, h, lines := m.transcriptBody(); h != 0 || len(lines) != 0 {
		t.Fatalf("expected transcriptBody guarded during HelpModal, got h=%d len=%d", h, len(lines))
	}
	if got := m.HyperlinkAt(1, 5); got != "" {
		t.Fatalf("expected HyperlinkAt empty during HelpModal, got %q", got)
	}
	fullHelp := ansi.Strip(strings.Join(m.HelpModalView(100, 30), "\n"))
	if !strings.Contains(fullHelp, "Copy full transcript") || !strings.Contains(fullHelp, "/copy-last") || !strings.Contains(fullHelp, "Copy last response") {
		t.Fatalf("help modal missing updated /copy and /copy-last labels:\n%s", fullHelp)
	}
	topView := ansi.Strip(strings.Join(m.HelpModalView(80, 8), "\n"))
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	scrolledView := ansi.Strip(strings.Join(m.HelpModalView(80, 8), "\n"))
	if topView == scrolledView {
		t.Fatalf("expected HelpModalView to scroll on PgDn")
	}
	m.CloseHelpModal()

	// AskUser modal: mouse guards + scrolling.
	opts := make([]string, 15)
	for i := range opts {
		opts[i] = "Option " + string(rune('A'+i))
	}
	m.OpenAskUserModal("Pick one", opts, false)
	if !m.HasActiveOverlay() {
		t.Fatal("expected HasActiveOverlay=true with AskUserModal open")
	}
	if _, h, lines := m.transcriptBody(); h != 0 || len(lines) != 0 {
		t.Fatalf("expected transcriptBody guarded during AskUserModal, got h=%d len=%d", h, len(lines))
	}
	if got := m.HyperlinkAt(1, 5); got != "" {
		t.Fatalf("expected HyperlinkAt empty during AskUserModal, got %q", got)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	askView := ansi.Strip(strings.Join(m.AskUserModalView(60, 8), "\n"))
	if m.askUserModal.Cursor == 0 || m.askUserModal.Scroll == 0 {
		t.Fatalf("expected AskUserModal to advance cursor and scroll on PgDn: cursor=%d scroll=%d view=%s", m.askUserModal.Cursor, m.askUserModal.Scroll, askView)
	}
	m.CloseAskUserModal()

	// Search & ReverseSearch also count as active overlays.
	m.SearchActive = true
	if !m.HasActiveOverlay() || !m.IsTranscriptSearching() {
		t.Fatal("expected HasActiveOverlay and IsTranscriptSearching true")
	}
	m.SearchActive = false
	m.Composer.ReverseSearchActive = true
	if !m.HasActiveOverlay() {
		t.Fatal("expected HasActiveOverlay true during reverse search")
	}
}

func TestCustomKeybindingsRemap(t *testing.T) {
	m := NewModel(Header{})
	m.SetKeybindings(map[string]string{
		"cycle_mode":        "ctrl+m",
		"open_sessions":     "ctrl+b",
		"transcript_search": "ctrl+s",
		"open_editor":       "ctrl+e",
		"paste_image":       "alt+v",
	})
	m.Composer.SetValue("keep draft", 80, 24)

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionCycleMode {
		t.Fatalf("expected remapped cycle_mode action, got %#v", cmd)
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionOpenSessions {
		t.Fatalf("expected remapped open_sessions action, got %#v", cmd)
	}
	m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if !m.SearchActive {
		t.Fatal("expected remapped transcript_search to activate search")
	}
	m.SearchActive = false
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionOpenEditor {
		t.Fatalf("expected remapped open_editor action, got %#v", cmd)
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'v', Mod: tea.ModAlt})
	if action, ok := cmd().(ActionMsg); !ok || action.Action.Kind != ActionPasteImage {
		t.Fatalf("expected remapped paste_image action, got %#v", cmd)
	}
}

func TestChromaDiffHighlightingUnifiedAndSideBySide(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/main.go b/main.go",
		"--- a/main.go",
		"+++ b/main.go",
		"@@ -1,2 +1,2 @@",
		"-func oldName() int { return 1 }",
		"+func newName() int { return 2 }",
		" var keep = true",
	}, "\n")

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	added := styleDiffLineForFile("main.go", "+func newName() int { return 2 }", 0, 80)
	if added == "+func newName() int { return 2 }" || !strings.Contains(ansi.Strip(added), "func newName() int { return 2 }") {
		t.Fatalf("expected ANSI-highlighted Go diff line, got %q", added)
	}
	sbs := renderSideBySideDiffForFile("main.go", diff, 100)
	if len(sbs) < 5 {
		t.Fatalf("expected side-by-side rows, got %d", len(sbs))
	}
	joined := strings.Join(sbs, "\n")
	if !strings.Contains(ansi.Strip(joined), "oldName") || !strings.Contains(ansi.Strip(joined), "newName") {
		t.Fatalf("side-by-side diff missing code text:\n%s", ansi.Strip(joined))
	}
	if !strings.Contains(joined, "\x1b[") {
		t.Fatalf("expected ANSI escape codes in syntax-highlighted side-by-side diff")
	}

	// Respects NO_COLOR / TERM=dumb.
	t.Setenv("NO_COLOR", "1")
	plain := styleDiffLineForFile("main.go", "+func newName() int { return 2 }", 0, 80)
	if plain != "+func newName() int { return 2 }" {
		t.Fatalf("expected plain line under NO_COLOR, got %q", plain)
	}
}

func TestScrollPillTracking(t *testing.T) {
	m := NewModel(Header{})
	m.Width, m.Height = 80, 12
	m.Transcript.ScrollOffset = 5
	m.Update(Event{Kind: EventAssistantDelta, TurnID: "t1", Text: "new output"})
	if !m.HasUnreadBelow() {
		t.Fatal("expected hasUnreadBelow=true when delta arrives while scrolled up")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	if m.HasUnreadBelow() || m.Transcript.ScrollOffset != 0 {
		t.Fatalf("expected End to clear scroll offset and unread pill: offset=%d unread=%v", m.Transcript.ScrollOffset, m.HasUnreadBelow())
	}
}

func TestVimModeComposerMotionsAndKillRing(t *testing.T) {
	c := NewComposer(nil)
	c.SetVimMode(true)
	if !c.VimMode() || !c.VimInsertMode() || c.VimModeLabel() != "INSERT" {
		t.Fatalf("expected vim mode enabled in INSERT: mode=%v insert=%v label=%q", c.VimMode(), c.VimInsertMode(), c.VimModeLabel())
	}
	c.SetValue("hello world\nsecond line", 80, 24)

	// Esc enters NORMAL mode (consumed).
	if !c.handleVimKey(tea.KeyPressMsg{Code: tea.KeyEsc}, 80, 24) {
		t.Fatal("expected Esc in vim INSERT to be consumed")
	}
	if c.VimInsertMode() || c.VimModeLabel() != "NORMAL" {
		t.Fatalf("expected NORMAL mode after Esc, got label=%q", c.VimModeLabel())
	}

	// Model.Update should also NOT emit ActionInterruptTurn on Esc in vim mode.
	m := NewModel(Header{})
	m.IsRunning = true
	m.State = "running"
	m.Composer.SetVimMode(true)
	m.Composer.SetValue("draft", 80, 24)
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if cmd != nil {
		if act, ok := cmd().(ActionMsg); ok && act.Action.Kind == ActionInterruptTurn {
			t.Fatal("Esc in vim INSERT mode must not interrupt turn")
		}
	}
	if m.Composer.VimInsertMode() {
		t.Fatal("expected model Esc to switch composer to NORMAL mode")
	}

	// 0 moves to line start, x deletes char into KillRing, p pastes back.
	c.handleVimKey(tea.KeyPressMsg{Text: "0"}, 80, 24)
	c.handleVimKey(tea.KeyPressMsg{Text: "x"}, 80, 24)
	if c.KillRing != "s" {
		t.Fatalf("expected x to yank 's', got %q", c.KillRing)
	}
	c.handleVimKey(tea.KeyPressMsg{Text: "p"}, 80, 24)
	if !strings.Contains(c.Value(), "escond line") {
		t.Fatalf("expected p to paste after cursor, got %q", c.Value())
	}

	// dd deletes current line into KillRing, p restores it.
	c.handleVimKey(tea.KeyPressMsg{Text: "d"}, 80, 24)
	c.handleVimKey(tea.KeyPressMsg{Text: "d"}, 80, 24)
	if !strings.Contains(c.KillRing, "escond line") {
		t.Fatalf("expected dd to yank line into KillRing, got %q", c.KillRing)
	}
	if strings.Contains(c.Value(), "escond line") {
		t.Fatalf("expected dd to delete line, got %q", c.Value())
	}

	// i/a/I/A/o/O enter INSERT mode.
	for _, k := range []string{"i", "a", "I", "A", "o", "O"} {
		c.vimInsert = false
		c.handleVimKey(tea.KeyPressMsg{Text: k}, 80, 24)
		if !c.VimInsertMode() {
			t.Fatalf("expected %q to enter INSERT mode", k)
		}
	}
}

func TestActionableModalActionsAndBGJobsPicker(t *testing.T) {
	cases := []struct {
		name     string
		picker   PickerKind
		choiceID string
		key      tea.KeyPressMsg
		want     ActionKind
	}{
		{"BGJob k", PickerBGJobs, "job-1", tea.KeyPressMsg{Text: "k"}, ActionKillBGJob},
		{"BGJob x", PickerBGJobs, "job-1", tea.KeyPressMsg{Text: "x"}, ActionKillBGJob},
		{"BGJob enter", PickerBGJobs, "job-1", tea.KeyPressMsg{Code: tea.KeyEnter}, ActionKillBGJob},
		{"Perm d", PickerPermissions, "rule-1", tea.KeyPressMsg{Text: "d"}, ActionDeletePermissionRule},
		{"Perm x", PickerPermissions, "rule-1", tea.KeyPressMsg{Text: "x"}, ActionDeletePermissionRule},
		{"Perm backspace", PickerPermissions, "rule-1", tea.KeyPressMsg{Code: tea.KeyBackspace}, ActionDeletePermissionRule},
		{"Hook t", PickerHooks, "hook-1", tea.KeyPressMsg{Text: "t"}, ActionToggleHookTrust},
		{"Hook enter", PickerHooks, "hook-1", tea.KeyPressMsg{Code: tea.KeyEnter}, ActionToggleHookTrust},
		{"MCP r", PickerMCP, "srv-1", tea.KeyPressMsg{Text: "r"}, ActionReconnectMCP},
		{"MCP enter", PickerMCP, "srv-1", tea.KeyPressMsg{Code: tea.KeyEnter}, ActionReconnectMCP},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewModel(Header{})
			m.Update(Event{
				Kind:             EventPickerSnapshot,
				PickerKind:       tc.picker,
				PickerGeneration: 5,
				Choices:          []Choice{{ID: tc.choiceID, Label: tc.choiceID}},
			})
			_, cmd := m.Update(tc.key)
			if cmd == nil {
				t.Fatalf("expected action command for %s", tc.name)
			}
			act, ok := cmd().(ActionMsg)
			if !ok || act.Action.Kind != tc.want || act.Action.ChoiceID != tc.choiceID || act.Action.PickerGeneration != 5 {
				t.Fatalf("got %#v, want kind=%v choice=%q gen=5", act, tc.want, tc.choiceID)
			}
		})
	}

	// Default Ctrl+V emits ActionPasteImage.
	m := NewModel(Header{})
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl})
	if act, ok := cmd().(ActionMsg); !ok || act.Action.Kind != ActionPasteImage {
		t.Fatalf("expected ActionPasteImage on Ctrl+V, got %#v", cmd)
	}
}
