package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestPhaseCShiftTabAndQueuePromptActions(t *testing.T) {
	m := NewModel(Header{Workspace: "/tmp/ws"})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if cmd == nil {
		t.Fatal("expected ActionCycleMode cmd")
	}
	act, ok := cmd().(ActionMsg)
	if !ok || act.Action.Kind != ActionCycleMode {
		t.Fatalf("got %#v, want ActionCycleMode", cmd())
	}

	m.IsRunning = true
	m.Composer.SetValue("follow-up task", m.Width, m.Height)
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if cmd == nil {
		t.Fatal("expected ActionQueuePrompt cmd")
	}
	act, ok = cmd().(ActionMsg)
	if !ok || act.Action.Kind != ActionQueuePrompt || act.Action.Prompt != "follow-up task" {
		t.Fatalf("got %#v, want ActionQueuePrompt", act)
	}
	if m.Composer.Value() != "" {
		t.Fatalf("composer should reset after queueing, got %q", m.Composer.Value())
	}
}

func TestPhaseCCtrlXCtrlEChord(t *testing.T) {
	m := NewModel(Header{})
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if cmd != nil {
		t.Fatalf("first chord key should not emit action, got %#v", cmd())
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("expected ActionOpenEditor after Ctrl+X Ctrl+E")
	}
	act, ok := cmd().(ActionMsg)
	if !ok || act.Action.Kind != ActionOpenEditor {
		t.Fatalf("got %#v, want ActionOpenEditor", act)
	}
}

func TestPhaseCReverseHistorySearch(t *testing.T) {
	hist, err := NewInputHistoryRing(filepath.Join(t.TempDir(), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	_ = hist.Add("fix auth token bug")
	_ = hist.Add("refactor parser")
	_ = hist.Add("fix auth timeout")

	m := NewModel(Header{})
	m.Composer = NewComposer(hist)
	m.Composer.SetValue("current draft", m.Width, m.Height)

	m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	if !m.Composer.ReverseSearchActive {
		t.Fatal("expected reverse search active")
	}
	for _, r := range "auth" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if m.Composer.ReverseSearchMatch != "fix auth timeout" {
		t.Fatalf("match = %q, want fix auth timeout", m.Composer.ReverseSearchMatch)
	}
	// Cycle older match with Ctrl+R.
	m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	if m.Composer.ReverseSearchMatch != "fix auth token bug" {
		t.Fatalf("cycled match = %q, want fix auth token bug", m.Composer.ReverseSearchMatch)
	}
	// Esc restores draft.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.Composer.ReverseSearchActive || m.Composer.Value() != "current draft" {
		t.Fatalf("esc should restore draft, got active=%v val=%q", m.Composer.ReverseSearchActive, m.Composer.Value())
	}

	// Accept with Enter.
	m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	for _, r := range "parser" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.Composer.Value() != "refactor parser" {
		t.Fatalf("enter should accept match, got %q", m.Composer.Value())
	}
}

func TestPhaseCHugePastePillAndExpansion(t *testing.T) {
	c := NewComposer(nil)
	big := strings.Repeat("line content\n", 10) + "end"
	if !c.HandlePaste(big, 80, 24) {
		t.Fatal("expected large paste to collapse into a pill")
	}
	if !strings.Contains(c.Editor.Value(), "[Pasted text #1 +11 lines]") {
		t.Fatalf("editor should contain pill placeholder, got %q", c.Editor.Value())
	}
	if got := c.Value(); got != big {
		t.Fatalf("Value() should transparently expand pill, got len=%d want len=%d", len(got), len(big))
	}
	if got := c.Submit(); got != strings.TrimSpace(big) {
		t.Fatalf("Submit() should expand and trim pill")
	}
	if c.Value() != "" {
		t.Fatalf("Submit() should clear composer, got %q", c.Value())
	}
}

func TestPhaseCImageChips(t *testing.T) {
	c := NewComposer(nil)
	c.AddImage("/path/to/shot.png")
	c.AddImage("/other/diagram.jpg")
	view := ansi.Strip(c.ImageChipsView())
	if !strings.Contains(view, "[img: shot.png]") || !strings.Contains(view, "[img: diagram.jpg]") {
		t.Fatalf("chips view = %q", view)
	}
	c.RemoveImage(0)
	if len(c.AttachedImages) != 1 || c.AttachedImages[0] != "/other/diagram.jpg" {
		t.Fatalf("attached images = %#v", c.AttachedImages)
	}
	c.ClearImages()
	if c.ImageChipsView() != "" {
		t.Fatal("expected empty chips view after ClearImages")
	}
}

func TestPhaseCKillRing(t *testing.T) {
	c := NewComposer(nil)
	c.SetValue("hello world foo", 80, 24)
	c.Update(tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl}, 80, 24, "")
	if c.KillRing != "foo" || c.Value() != "hello world " {
		t.Fatalf("ctrl+w: kill=%q val=%q", c.KillRing, c.Value())
	}
	c.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}, 80, 24, "")
	if c.Value() != "hello world foo" {
		t.Fatalf("ctrl+y yank failed: val=%q", c.Value())
	}
	c.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}, 80, 24, "")
	if c.KillRing != "hello world foo" || c.Value() != "" {
		t.Fatalf("ctrl+u: kill=%q val=%q", c.KillRing, c.Value())
	}
	c.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}, 80, 24, "")
	if c.Value() != "hello world foo" {
		t.Fatalf("ctrl+y after ctrl+u failed: val=%q", c.Value())
	}
	c.Editor.MoveToBegin()
	c.Update(tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl}, 80, 24, "")
	if c.KillRing != "hello world foo" || c.Value() != "" {
		t.Fatalf("ctrl+k: kill=%q val=%q", c.KillRing, c.Value())
	}
}

func TestPhaseCNestedGitignoreAndAsyncScanAndSymbols(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub", "ignored_dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "keep.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", ".gitignore"), []byte("*.secret\nignored_dir/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "ok.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "key.secret"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "ignored_dir", "nope.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}

	var idx FileIndex
	fn := idx.StartAsyncScan(root)
	if fn == nil {
		t.Fatal("expected async scan function")
	}
	msg := fn()
	joined := strings.Join(msg.Files, ",")
	if !strings.Contains(joined, "keep.go") || !strings.Contains(joined, "sub/ok.go") {
		t.Fatalf("missing expected files: %q", joined)
	}
	if strings.Contains(joined, "key.secret") || strings.Contains(joined, "nope.go") {
		t.Fatalf("nested .gitignore failed to filter files: %q", joined)
	}

	m := NewModel(Header{Workspace: root})
	m.Composer.SetSymbols([]string{"MyService", "HandleRequest"})
	m.Update(msg)
	m.Composer.SetValue("@MyS", 80, 24)
	m.Composer.UpdateCompletion(root)
	if m.Composer.CompletionKind() != "file" || len(m.Composer.CompletionFiles()) == 0 || m.Composer.CompletionFiles()[0] != "MyService" {
		t.Fatalf("symbol completion failed: %#v", m.Composer.CompletionFiles())
	}
}

func TestPhaseCRichPickerFilterAndLiveThemePreview(t *testing.T) {
	t.Cleanup(resetTerminalBackground)
	SetTheme("buddy")
	m := NewModel(Header{})
	m.Width, m.Height = 80, 24
	m.Update(Event{
		Kind:             EventPickerSnapshot,
		PickerKind:       PickerTheme,
		PickerGeneration: 5,
		Choices: []Choice{
			{ID: "buddy", Label: "buddy", Detail: "Warm orange", State: "active", Timestamp: "now"},
			{ID: "tokyo-night", Label: "tokyo-night", Detail: "Indigo night", State: "preset"},
			{ID: "gruvbox", Label: "gruvbox", Detail: "Warm retro"},
		},
	})
	view := ansi.Strip(strings.Join(m.PickerView(10), "\n"))
	if !strings.Contains(view, "Warm orange") || !strings.Contains(view, "[active]") || !strings.Contains(view, "now") {
		t.Fatalf("rich choice columns missing: %q", view)
	}
	// Move down to tokyo-night -> live preview switches theme.
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if ActiveTheme() != "tokyo-night" {
		t.Fatalf("expected live theme preview tokyo-night, got %q", ActiveTheme())
	}
	// Esc restores prior theme.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if ActiveTheme() != "buddy" {
		t.Fatalf("expected Esc to restore buddy theme, got %q", ActiveTheme())
	}

	// Inline fuzzy filter on PickerMCP.
	m.Update(Event{
		Kind:       EventPickerSnapshot,
		PickerKind: PickerMCP,
		Choices: []Choice{
			{ID: "fs", Label: "filesystem", State: "connected"},
			{ID: "gh", Label: "github", State: "disconnected"},
		},
	})
	m.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	m.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	filtered := ansi.Strip(strings.Join(m.PickerView(10), "\n"))
	if !strings.Contains(filtered, "filter: gh") || !strings.Contains(filtered, "github") || strings.Contains(filtered, "filesystem") {
		t.Fatalf("fuzzy filter failed: %q", filtered)
	}
}

func TestPhaseCHelpAndAskUserModals(t *testing.T) {
	m := NewModel(Header{})
	m.Width, m.Height = 100, 30
	m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if !m.HasHelpModal() {
		t.Fatal("expected ? on empty composer to open help modal")
	}
	help := ansi.Strip(strings.Join(m.HelpModalView(100, 28), "\n"))
	if !strings.Contains(help, "Shift+Tab") || !strings.Contains(help, "/rewind") {
		t.Fatalf("help modal missing expected entries: %q", help)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.HasHelpModal() {
		t.Fatal("expected Esc to close help modal")
	}

	m.OpenAskUserModal("Pick targets", []string{"linux", "darwin", "windows"}, true)
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.HasAskUserModal() {
		t.Fatal("expected Enter to close AskUser modal")
	}
	act, ok := cmd().(ActionMsg)
	if !ok || act.Action.Kind != ActionRespondAskUser {
		t.Fatalf("got %#v, want ActionRespondAskUser", cmd())
	}
	if len(act.Action.SelectedOptions) != 2 || act.Action.SelectedOptions[0] != "linux" || act.Action.SelectedOptions[1] != "windows" {
		t.Fatalf("selected options = %#v", act.Action.SelectedOptions)
	}
}

func TestPhaseCSideBySideDiffAndTranscriptSearchAndTurnJump(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	m := NewModel(Header{})
	m.Width, m.Height = 128, 24
	m.Update(Event{Kind: EventInspectionStart, InspectionKind: InspectionDiff, InspectionGeneration: 1})
	m.Update(Event{Kind: EventDiffResult, InspectionGeneration: 1, DiffView: &DiffView{
		Files: []DiffFile{{Path: "a.go", Diff: "@@ -1,2 +1,2 @@\n-old line\n+new line\n ctx"}},
		Stats: DiffStats{FilesChanged: 1, Additions: 1, Deletions: 1},
	}})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.inspection.SideBySide {
		t.Fatal("expected side-by-side auto-enabled when width >= 120")
	}
	sbs := ansi.Strip(strings.Join(m.InspectionView(20), "\n"))
	if !strings.Contains(sbs, "│") || !strings.Contains(sbs, "-old line") || !strings.Contains(sbs, "+new line") {
		t.Fatalf("side-by-side diff missing columns: %q", sbs)
	}
	// Toggle back to unified with 's'.
	m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if m.inspection.SideBySide {
		t.Fatal("expected 's' to toggle side-by-side off")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// Transcript search & turn jumping.
	m.Transcript.Append(TranscriptBlock{ID: "u1", Kind: BlockUserMessage, Body: "first question alpha"}, 80)
	m.Transcript.Append(TranscriptBlock{ID: "a1", Kind: BlockAssistantMessage, Body: "answer one"}, 80)
	m.Transcript.Append(TranscriptBlock{ID: "u2", Kind: BlockUserMessage, Body: "second question beta"}, 80)
	m.Transcript.Append(TranscriptBlock{ID: "a2", Kind: BlockAssistantMessage, Body: "answer alpha two"}, 80)

	matches := m.Transcript.SearchMatches("alpha")
	if len(matches) != 2 {
		t.Fatalf("expected 2 matches for alpha, got %#v", matches)
	}
	m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	if !m.SearchActive {
		t.Fatal("expected Ctrl+F to activate search")
	}
	for _, r := range "alpha" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.SearchActive || m.SearchQuery != "alpha" {
		t.Fatalf("search confirm state: active=%v query=%q", m.SearchActive, m.SearchQuery)
	}
	m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if m.SearchMatchIndex != 1 {
		t.Fatalf("expected n to advance match index to 1, got %d", m.SearchMatchIndex)
	}
	idx := m.Transcript.JumpToTurn(-1, 10, 80)
	if idx < 0 || m.Transcript.Blocks[idx].Kind != BlockUserMessage {
		t.Fatalf("expected JumpToTurn to land on BlockUserMessage, got %d", idx)
	}
}

func TestPhaseCHeaderAndNotification(t *testing.T) {
	compact := ansi.Strip(RenderHeader(Header{Width: 100, Workspace: "buddy", GitBranch: "main", Mode: "auto"})[0])
	if !strings.Contains(compact, "Buddy · buddy (main) · auto") {
		t.Fatalf("compact header = %q", compact)
	}

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	got := FormatTerminalNotification("Buddy", "Turn complete")
	if got != "\x1b]9;Buddy: Turn complete\x07" {
		t.Fatalf("notification = %q", got)
	}
	t.Setenv("NO_COLOR", "1")
	if FormatTerminalNotification("Buddy", "Turn complete") != "" {
		t.Fatal("expected empty notification under NO_COLOR")
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")
	if FormatTerminalNotification("Buddy", "Turn complete") != "" {
		t.Fatal("expected empty notification under TERM=dumb")
	}
}
