package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestFileIndexRecursiveFuzzyAndIgnores(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(".gitignore", "*.log\nignored_dir/\n")
	mustWrite("internal/tui/composer.go", "package tui")
	mustWrite("internal/tui/components.go", "package tui")
	mustWrite("internal/cmd/root.go", "package cmd")
	mustWrite("node_modules/pkg/index.js", "module.exports = {}")
	mustWrite(".git/HEAD", "ref: refs/heads/main")
	mustWrite("vendor/lib/a.go", "package lib")
	mustWrite("bin/buddy", "binary")
	mustWrite("debug.log", "ignored")
	mustWrite("ignored_dir/secret.txt", "ignored")

	var idx FileIndex
	got := idx.Search(root, "tui/comp", 20)
	if len(got) == 0 || got[0] != "internal/tui/composer.go" {
		t.Fatalf("fuzzy search tui/comp = %v, want internal/tui/composer.go first", got)
	}
	all := idx.Search(root, "", 50)
	for _, p := range all {
		for _, forbidden := range []string{"node_modules/", ".git/", "vendor/", "bin/", "debug.log", "ignored_dir/"} {
			if strings.Contains(p, forbidden) {
				t.Fatalf("file index leaked ignored path %q in %v", p, all)
			}
		}
	}
}

func TestComposerFuzzyFileAndThemeCompletion(t *testing.T) {
	root := t.TempDir()
	compDir := filepath.Join(root, "internal", "tui")
	if err := os.MkdirAll(compDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(compDir, "composer.go"), []byte("package tui"), 0600); err != nil {
		t.Fatal(err)
	}
	c := NewComposer(nil)
	c.SetValue("@tui/comp", 80, 24)
	c.UpdateCompletion(root)
	if c.CompletionKind() != "file" || len(c.CompletionFiles()) == 0 || c.CompletionFiles()[0] != "internal/tui/composer.go" {
		t.Fatalf("expected fuzzy match internal/tui/composer.go, got kind=%q files=%v", c.CompletionKind(), c.CompletionFiles())
	}

	c.SetValue("/theme to", 80, 24)
	c.UpdateCompletion(root)
	if c.CompletionKind() != "command" || len(c.CompletionCommands()) != 1 || c.CompletionCommands()[0].Name != "tokyo-night" {
		t.Fatalf("expected /theme completion to match tokyo-night, got kind=%q cmds=%v", c.CompletionKind(), c.CompletionCommands())
	}
}

func TestThemePresetsSwitching(t *testing.T) {
	t.Cleanup(resetTerminalBackground)
	names := ThemeNames()
	if len(names) < 5 {
		t.Fatalf("expected at least 5 theme presets, got %v", names)
	}
	for _, name := range names {
		if !SetTheme(name) {
			t.Fatalf("SetTheme(%q) failed", name)
		}
		if ActiveTheme() != name {
			t.Fatalf("ActiveTheme() = %q, want %q", ActiveTheme(), name)
		}
	}
	if SetTheme("nonexistent-theme") {
		t.Fatal("SetTheme accepted unknown theme name")
	}
	if ActiveTheme() != names[len(names)-1] {
		t.Fatalf("failed SetTheme mutated ActiveTheme to %q", ActiveTheme())
	}
}

func TestReasoningBlockCollapsibleAndCtrlT(t *testing.T) {
	m := NewModel(Header{Model: "test", Workspace: t.TempDir()})
	_, _ = m.Update(Event{Kind: EventReasoning, TurnID: "t1", Text: "Checking edge cases."})
	if len(m.Transcript.Blocks) != 1 {
		t.Fatalf("expected 1 reasoning block, got %d", len(m.Transcript.Blocks))
	}
	block := m.Transcript.Blocks[0]
	if block.Role != "reasoning" || !block.Collapsed {
		t.Fatalf("expected collapsed reasoning block, got %+v", block)
	}
	// Append second reasoning chunk in same turn.
	_, _ = m.Update(Event{Kind: EventReasoning, TurnID: "t1", Text: "All checks pass."})
	if len(m.Transcript.Blocks) != 1 {
		t.Fatalf("expected reasoning chunks to coalesce, got %d blocks", len(m.Transcript.Blocks))
	}
	collapsed, _ := RenderBlock(m.Transcript.Blocks[0], m.Transcript.Blocks, 80, "", "", false)
	if plain := ansi.Strip(collapsed); !strings.Contains(plain, "▸ Thinking…") || strings.Contains(plain, "Checking edge cases.") {
		t.Fatalf("unexpected collapsed reasoning render: %q", plain)
	}
	// Toggle expand via Ctrl+T.
	_, _ = m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	expanded, _ := RenderBlock(m.Transcript.Blocks[0], m.Transcript.Blocks, 80, "", "", false)
	if plain := ansi.Strip(expanded); !strings.Contains(plain, "▾ Thinking…") || !strings.Contains(plain, "Checking edge cases.") || !strings.Contains(plain, "All checks pass.") {
		t.Fatalf("unexpected expanded reasoning render: %q", plain)
	}
	// Toggle collapse back via Ctrl+T.
	_, _ = m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	if !m.Transcript.Blocks[0].Collapsed {
		t.Fatal("second Ctrl+T did not collapse reasoning block")
	}
}

func TestApprovalModalInlineDiffPreview(t *testing.T) {
	req := ApprovalRequest{
		Tool:          "edit_file",
		TurnID:        "t1",
		ArgumentsJSON: `{"path":"main.go","old_string":"oldLine := 1","new_string":"newLine := 2"}`,
	}
	modal := NewApprovalModal(req.ArgumentsJSON, 80, 20)
	view := modal.View(req, 80, 16)
	plain := ansi.Strip(view)
	for _, want := range []string{"--- a/main.go", "+++ b/main.go", "@@ edit @@", "-oldLine := 1", "+newLine := 2"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("approval diff preview missing %q in:\n%s", want, plain)
		}
	}
	if len(strings.Split(view, "\n")) > 16 {
		t.Fatalf("approval modal exceeded height limit: %d lines", len(strings.Split(view, "\n")))
	}
	// write_file synthesis
	wDiff := synthesizeToolDiff("write_file", `{"path":"hello.go","content":"package main\nfunc main() {}"}`)
	if !strings.Contains(wDiff, "+package main") || !strings.Contains(wDiff, "+++ b/hello.go") {
		t.Fatalf("unexpected write_file diff: %q", wDiff)
	}
	// apply_patch string fallback
	pDiff := synthesizeToolDiff("apply_patch", `{"patch":"@@ -1 +1 @@\n-a\n+b"}`)
	if !strings.Contains(pDiff, "-a") || !strings.Contains(pDiff, "+b") {
		t.Fatalf("unexpected apply_patch diff: %q", pDiff)
	}
	// apply_patch Buddy files/hunks schema
	fDiff := synthesizeToolDiff("apply_patch", `{
		"files": [
			{"path": "a.go", "action": "modify", "hunks": [{"target": "oldVal", "replacement": "newVal"}]},
			{"path": "b.go", "action": "create", "content": "package b\n"},
			{"path": "c.go", "action": "delete"}
		]
	}`)
	for _, want := range []string{"--- a/a.go", "+++ b/a.go", "-oldVal", "+newVal", "--- /dev/null", "+++ b/b.go", "+package b", "--- a/c.go", "+++ /dev/null"} {
		if !strings.Contains(fDiff, want) {
			t.Fatalf("apply_patch files diff missing %q in:\n%s", want, fDiff)
		}
	}
}

func TestFooterContextMeterAndPlanMode(t *testing.T) {
	rows := RenderFooter(Footer{
		Width:              100,
		Height:             10,
		Standard:           true,
		Composer:           "draft",
		Model:              "gpt-5.4",
		Workspace:          "/tmp/proj",
		State:              "ready",
		ContextTokensUsed:  8200,
		ContextTokensLimit: 10000,
		PlanMode:           true,
	})
	line := ansi.Strip(rows[len(rows)-1])
	if !strings.Contains(line, "82% ctx") || !strings.Contains(line, "plan") {
		t.Fatalf("footer status line missing context meter or plan mode: %q", line)
	}
	if ansi.StringWidth(line) > 100 {
		t.Fatalf("footer status line exceeded width: %d > 100", ansi.StringWidth(line))
	}
}

func TestCtrlGEmitsOpenSessionsAction(t *testing.T) {
	m := NewModel(Header{Model: "m", Workspace: t.TempDir()})
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("Ctrl+G returned nil cmd")
	}
	msg := cmd()
	am, ok := msg.(ActionMsg)
	if !ok || am.Action.Kind != ActionOpenSessions {
		t.Fatalf("Ctrl+G emitted %#v, want ActionOpenSessions", msg)
	}
}

func TestExpandedToolBlockStylesDiffLines(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	b := TranscriptBlock{
		ID:        "b1",
		Kind:      BlockToolActivity,
		Role:      "tool",
		Header:    "Done edit_file",
		Body:      "--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-old\n+new",
		Completed: true,
		Collapsed: false,
		Activity:  &Activity{Tool: "edit_file"},
	}
	rendered, _ := RenderBlock(b, []TranscriptBlock{b}, 80, "", "", false)
	plain := ansi.Strip(rendered)
	if !strings.Contains(plain, "-old") || !strings.Contains(plain, "+new") {
		t.Fatalf("expanded edit_file block missing diff lines: %q", plain)
	}
}
