package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestReasoningDeltaStreamsLiveWithoutDuplication(t *testing.T) {
	m := NewModel(Header{Model: "test-model", Workspace: "/tmp/ws"})
	m.Width, m.Height = 80, 24

	_, _ = m.Update(Event{Kind: EventReasoningDelta, TurnID: "t1", Text: "Checking "})
	_, _ = m.Update(Event{Kind: EventReasoningDelta, TurnID: "t1", Text: "the code."})

	if !m.HasBufferedDelta() {
		t.Fatal("expected reasoning delta to be buffered before FlushMsg")
	}
	_, _ = m.Update(FlushMsg{})

	if len(m.Transcript.Blocks) != 1 {
		t.Fatalf("expected 1 reasoning block, got %d", len(m.Transcript.Blocks))
	}
	blk := m.Transcript.Blocks[0]
	if blk.Role != "reasoning" || blk.Body != "Checking the code." || !blk.Streaming {
		t.Fatalf("unexpected streaming reasoning block: %+v", blk)
	}

	// Final EventReasoning after streaming deltas must not duplicate body.
	_, _ = m.Update(Event{Kind: EventReasoning, TurnID: "t1", Text: "Checking the code."})
	if len(m.Transcript.Blocks) != 1 {
		t.Fatalf("expected 1 reasoning block after completion, got %d", len(m.Transcript.Blocks))
	}
	if m.Transcript.Blocks[0].Body != "Checking the code." || m.Transcript.Blocks[0].Streaming {
		t.Fatalf("unexpected finalized reasoning block: %+v", m.Transcript.Blocks[0])
	}
}

func TestTodoUpdateRendersCompactChecklistInFooter(t *testing.T) {
	m := NewModel(Header{Model: "test-model", Workspace: "/tmp/ws"})
	_, _ = m.Update(Event{
		Kind: EventTodoUpdate,
		Todos: []TodoItem{
			{ID: "1", Content: "Read files", Status: "completed"},
			{ID: "2", Content: "Wire RPCs", Status: "in_progress"},
			{ID: "3", Content: "Run tests", Status: "pending"},
		},
	})
	if len(m.Todos) != 3 {
		t.Fatalf("expected 3 todos stored on model, got %d", len(m.Todos))
	}
	rows := RenderFooter(Footer{
		Width:    80,
		Height:   12,
		Composer: "> ",
		State:    "running",
		Todos:    m.Todos,
	})
	rendered := ansi.Strip(strings.Join(rows, "\n"))
	for _, want := range []string{"Tasks (1/3)", "Read files", "Wire RPCs", "Run tests"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("expected footer checklist to contain %q, got:\n%s", want, rendered)
		}
	}
}

func TestApprovalModalBashPrefixPatternAndLocalRuleSave(t *testing.T) {
	req := ApprovalRequest{
		Tool:             "bash",
		TurnID:           "turn-1",
		ArgumentsJSON:    `{"command":"go test ./internal/tui/..."}`,
		AllowSession:     true,
		SuggestedPattern: "go test *",
	}
	modal := NewApprovalModal(req.ArgumentsJSON, 80, 14)
	view := ansi.Strip(modal.View(req, 80, 14))
	if !strings.Contains(view, "Allow 'go test *' for session") {
		t.Fatalf("expected prefix session option in approval view:\n%s", view)
	}
	if !strings.Contains(view, "Always allow 'go test *'") {
		t.Fatalf("expected always-allow local rule option in approval view:\n%s", view)
	}

	choice, done, _ := modal.HandleKey(tea.KeyPressMsg{Text: "2", Code: '2'}, req)
	if !done || choice == nil || choice.Decision != ApprovalAllowSession || choice.CommandPattern != "go test *" || choice.SaveLocalRule {
		t.Fatalf("unexpected choice for key 2: %+v done=%t", choice, done)
	}

	choice5, done5, _ := modal.HandleKey(tea.KeyPressMsg{Text: "5", Code: '5'}, req)
	if !done5 || choice5 == nil || choice5.Decision != ApprovalAllowWorkspace || choice5.CommandPattern != "go test *" || !choice5.SaveLocalRule {
		t.Fatalf("unexpected choice for key 5: %+v done=%t", choice5, done5)
	}
}

func TestThemePersistenceAtomicAndRespectsNoColor(t *testing.T) {
	defer resetTerminalBackground()
	home := t.TempDir()

	if err := SaveThemePreference(home, "catppuccin"); err != nil {
		t.Fatalf("SaveThemePreference: %v", err)
	}
	prefPath := filepath.Join(home, ".buddy", "preferences.json")
	info, err := os.Stat(prefPath)
	if err != nil {
		t.Fatalf("stat preferences.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions on preferences.json, got %o", perm)
	}

	t.Setenv("NO_COLOR", "")
	if got := LoadThemePreference(home); got != "catppuccin" {
		t.Fatalf("LoadThemePreference = %q, want catppuccin", got)
	}
	ApplySavedTheme(home)
	if got := ActiveTheme(); got != "catppuccin" {
		t.Fatalf("ActiveTheme = %q, want catppuccin", got)
	}

	// NO_COLOR must override saved theme with mono.
	t.Setenv("NO_COLOR", "1")
	ApplySavedTheme(home)
	if got := ActiveTheme(); got != "mono" {
		t.Fatalf("expected NO_COLOR to force mono theme, got %q", got)
	}
}
