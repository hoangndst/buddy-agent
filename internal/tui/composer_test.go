package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComposerResizeAndCompletion(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "notes.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	composer := NewComposer(nil)
	composer.Commands.Register(SlashCommand{Name: "/clear"})
	composer.Commands.Register(SlashCommand{Name: "/copy"})
	if composer.Editor.Height() != 1 {
		t.Fatalf("empty composer height = %d, want 1", composer.Editor.Height())
	}
	composer.SetValue("first line\nsecond line\nthird line", 50, 24)
	if composer.Editor.Height() != 3 {
		t.Fatalf("multiline composer height = %d, want 3", composer.Editor.Height())
	}
	composer.SetValue(strings.Repeat("x", 100), 50, 24)
	if composer.Editor.Height() != 3 {
		t.Fatalf("wrapped composer height = %d, want capped height 3", composer.Editor.Height())
	}
	composer.SetValue("/cl", 80, 24)
	composer.UpdateCompletion(workspace)
	if composer.CompletionKind() != "command" || len(composer.CompletionCommands()) != 1 {
		t.Fatalf("slash completion = %q, %+v", composer.CompletionKind(), composer.CompletionCommands())
	}
	if !composer.AcceptCompletion(false) || composer.Editor.Value() != "/clear" {
		t.Fatalf("slash completion was not accepted: %q", composer.Editor.Value())
	}
	composer.SetValue("@not", 80, 24)
	composer.UpdateCompletion(workspace)
	if composer.CompletionKind() != "file" || len(composer.CompletionFiles()) != 1 || composer.CompletionFiles()[0] != "notes.md" {
		t.Fatalf("file completion = %q, %+v", composer.CompletionKind(), composer.CompletionFiles())
	}
	if !composer.AcceptCompletion(false) || composer.Editor.Value() != "notes.md" {
		t.Fatalf("file completion was not accepted: %q", composer.Editor.Value())
	}
}

func TestComposerHistoryRestoresDraft(t *testing.T) {
	history, err := NewInputHistoryRing(filepath.Join(t.TempDir(), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	composer := NewComposer(history)
	if err := composer.AddHistory("older"); err != nil {
		t.Fatal(err)
	}
	if err := composer.AddHistory("newer"); err != nil {
		t.Fatal(err)
	}
	if got, ok := composer.Previous("draft"); !ok || got != "newer" {
		t.Fatalf("history previous = %q, %t; want newer", got, ok)
	}
	if got, ok := composer.Next(); !ok || got != "draft" {
		t.Fatalf("history next = %q, %t; want restored draft", got, ok)
	}
}

func TestNewlinesGrowBeforeScrolling(t *testing.T) {
	c := NewComposer(nil)
	c.SetValue("first", 172, 52)
	for i := 1; i <= 15; i++ {
		c.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift}, 172, 52, "")
		if c.Editor.LineCount() != i+1 || c.Editor.ScrollYOffset() != max(0, i+1-12) {
			t.Fatalf("newline %d: lines %d offset %d", i, c.Editor.LineCount(), c.Editor.ScrollYOffset())
		}
		if i < 12 && !strings.HasPrefix(ansi.Strip(c.Editor.View()), "› first") {
			t.Fatal("lost first row")
		}
	}
}

func TestComposerImageCompletionKeepsAtPrefixAndMidPromptCursor(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "diagram.png"), []byte("png"), 0600); err != nil {
		t.Fatal(err)
	}
	c := NewComposer(nil)
	c.SetValue("check @dia please", 80, 24)
	c.Editor.MoveToBegin()
	c.Editor.SetCursorColumn(len("check @dia"))
	c.UpdateCompletion(workspace)
	if c.CompletionKind() != "file" || len(c.CompletionFiles()) != 1 || c.CompletionFiles()[0] != "diagram.png" {
		t.Fatalf("unexpected file completion: kind=%q files=%v", c.CompletionKind(), c.CompletionFiles())
	}
	if !c.AcceptCompletion(false) {
		t.Fatal("expected completion to be accepted")
	}
	want := "check @diagram.png please"
	if got := c.Editor.Value(); got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
	wantCol := len("check @diagram.png")
	if gotCol := c.Editor.Column(); gotCol != wantCol {
		t.Fatalf("cursor column = %d, want %d", gotCol, wantCol)
	}
}
