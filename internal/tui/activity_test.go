package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestRenderActivityGolden(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	block := TranscriptBlock{
		Kind:      BlockToolActivity,
		Header:    "Done read_file src/main.go",
		Collapsed: true,
		Completed: true,
		Activity:  &Activity{Elapsed: 800 * time.Millisecond},
	}
	got, _ := RenderBlock(block, nil, 80, "", "", false)
	want, err := os.ReadFile(filepath.Join("testdata", "activity.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if got := ansi.Strip(got) + "\n"; got != string(want) {
		t.Fatalf("activity golden mismatch\n got: %q\nwant: %q", got, string(want))
	}
}

func TestRenderBlockCleansTerminalControls(t *testing.T) {
	block := TranscriptBlock{Kind: BlockAssistantMessage, Body: "safe\x1b[2J text"}
	got, _ := RenderBlock(block, nil, 80, "", "", false)
	if strings.Contains(got, "\x1b[2J") {
		t.Fatalf("transcript retained terminal control sequence: %q", got)
	}
}

func TestRenderBlockCleansMarkdownFallback(t *testing.T) {
	t.Setenv("GLAMOUR_STYLE", "invalid-style")
	block := TranscriptBlock{Kind: BlockAssistantMessage, Body: "safe\x1b[2J text\x07\n\tnext\x00 line"}
	got, _ := RenderBlock(block, nil, 80, "", "", false)
	body := ansi.Strip(got)
	if want := "safe text\n\tnext line"; body != want {
		t.Fatalf("fallback body = %q, want %q", body, want)
	}
}

func TestRenderActivityGroupSummaryAndExpansion(t *testing.T) {
	code := 1
	group := TranscriptBlock{ID: "group", Kind: BlockActivityGroup, Collapsed: true}
	children := []TranscriptBlock{
		{ID: "running", GroupID: "group", Kind: BlockToolActivity, Header: "Running read_file src/main.go", Activity: &Activity{Tool: "read_file"}},
		{ID: "failed", GroupID: "group", Kind: BlockToolActivity, Header: "Failed bash", Body: "permission denied", Completed: true, Activity: &Activity{Tool: "bash", ExitCode: &code}},
	}
	blocks := append([]TranscriptBlock{group}, children...)
	collapsed, _ := RenderBlock(group, blocks, 80, "", "", false)
	if !strings.Contains(collapsed, "Explored files") || !strings.Contains(collapsed, "shell command") || !strings.Contains(collapsed, "1 running") || !strings.Contains(collapsed, "1 failed") || !strings.Contains(collapsed, "▸") || strings.Contains(collapsed, "click or Ctrl+O") || strings.Contains(collapsed, "permission denied") {
		t.Fatalf("collapsed activity group summary = %q", collapsed)
	}
	group.Collapsed = false
	expanded, _ := RenderBlock(group, append([]TranscriptBlock{group}, children...), 80, "", "", false)
	if !strings.Contains(expanded, "read file") || !strings.Contains(expanded, "shell command") || !strings.Contains(expanded, "permission denied") {
		t.Fatalf("expanded activity group omitted child details: %q", expanded)
	}
}

func TestConversationMessagesDoNotRepeatRoleLabels(t *testing.T) {
	user, _ := RenderBlock(TranscriptBlock{Kind: BlockUserMessage, Header: "You", Body: "Question"}, nil, 80, "", "", false)
	assistant, _ := RenderBlock(TranscriptBlock{Kind: BlockAssistantMessage, Header: "Buddy", Body: "Answer"}, nil, 80, "", "", false)
	user, assistant = ansi.Strip(user), ansi.Strip(assistant)
	if strings.Contains(user, "You") || !strings.Contains(user, "› Question") || strings.Contains(assistant, "Buddy") || !strings.Contains(assistant, "Answer") {
		t.Fatalf("role labels were not replaced with conversational styling: user=%q assistant=%q", user, assistant)
	}
}

func TestUserMessageUsesFullWidthChatRowsAndWraps(t *testing.T) {
	block := TranscriptBlock{Kind: BlockUserMessage, Header: "You", Body: "one two three four\nsecond line"}
	got, _ := RenderBlock(block, nil, 12, "", "", false)
	lines := strings.Split(ansi.Strip(got), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "› ") || !strings.HasPrefix(lines[1], "  ") || !strings.HasPrefix(lines[len(lines)-1], "  ") {
		t.Fatalf("user message lines are not marked and indented: %q", lines)
	}
	for _, line := range lines {
		if width := ansi.StringWidth(line); width > 12 {
			t.Fatalf("user message line width = %d, want at most 12: %q", width, line)
		}
	}

	wide, _ := RenderBlock(block, nil, 80, "", "", false)
	wideLines := strings.Split(ansi.Strip(wide), "\n")
	if len(wideLines) < 4 || wideLines[0] != strings.Repeat(" ", 80) || wideLines[len(wideLines)-1] != strings.Repeat(" ", 80) {
		t.Fatalf("wide user message should have full-width padding rows: %q", wideLines)
	}
}
