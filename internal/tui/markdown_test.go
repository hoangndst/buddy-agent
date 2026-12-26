package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestRenderMarkdown(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("TERM", "dumb")
	rendered, err := RenderMarkdown("# Header\n\n**bold** and `code`\n\n- item", 60)
	if err != nil {
		t.Fatal(err)
	}
	plain := ansi.Strip(rendered)
	for _, want := range []string{"Header", "bold", "code", "item"} {
		if !strings.Contains(plain, want) {
			t.Errorf("rendered Markdown missing %q: %q", want, plain)
		}
	}
	if strings.Contains(plain, "**") || strings.Contains(plain, "`code`") {
		t.Fatalf("no-color output retained Markdown control syntax: %q", plain)
	}
}

func TestRenderMarkdownGolden(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("TERM", "dumb")
	t.Setenv("GLAMOUR_STYLE", "dark")
	got, err := RenderMarkdown("# Buddy\n\nReady **now**.\n\n- Inspect files\n- Explain changes", 40)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "conversation.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if got+"\n" != string(want) {
		t.Fatalf("Markdown golden mismatch\n got: %q\nwant: %q", got+"\n", string(want))
	}
}

func TestRenderMarkdownHighlightsCode(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	rendered, err := RenderMarkdown("```go\nfmt.Println(\"hi\")\n```", 50)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, "\x1b[") {
		t.Fatalf("syntax highlighted output has no terminal styling: %q", rendered)
	}
}

func TestRenderMarkdownTablesAndCode(t *testing.T) {
	rendered, err := RenderMarkdown("| Name | Value |\n| --- | --- |\n| buddy | 42 |\n\n```go\nfmt.Println(\"hi\")\n```", 50)
	if err != nil {
		t.Fatal(err)
	}
	plain := ansi.Strip(rendered)
	for _, want := range []string{"Name", "buddy", "fmt.Println"} {
		if !strings.Contains(plain, want) {
			t.Errorf("rendered Markdown missing %q: %q", want, plain)
		}
	}
}

func TestBuddyMarkdownLinksAndTheme(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")
	t.Setenv("GLAMOUR_STYLE", "")
	t.Setenv("COLORFGBG", "15;0")
	target := "https://example.com/very/long/path/123456789/hello"
	for _, width := range []int{40, 80, 120} {
		s, err := RenderMarkdown("See [Open Buddy]("+target+") and more.\n\n---\n\n# Title\n\nUse `code`.\n\nhttps://example.org", width)
		if err != nil {
			t.Fatal(err)
		}
		plain := ansi.Strip(s)
		if strings.Contains(plain, target) || !strings.Contains(plain, "https://example.org") || !strings.Contains(plain, strings.Repeat("─", width-4)) || !strings.Contains(plain, "and more.") {
			t.Fatalf("unexpected render %d: %q", width, plain)
		}
		line := strings.Split(strings.TrimLeft(s, "\n"), "\n")[0]
		if hyperlinkAt(line, 7) != target {
			t.Fatalf("missing label target %q", line)
		}
		if !strings.Contains(s, "239;162;118") || !strings.Contains(s, "155;220;165") {
			t.Fatalf("missing Buddy colors %q", s)
		}
	}
	t.Setenv("NO_COLOR", "1")
	s, _ := RenderMarkdown("[Open Buddy]("+target+")", 100)
	if !strings.Contains(s, target) {
		t.Fatalf("plain output lost URL: %q", s)
	}
}

func TestMarkdownStreamResize(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	m := NewModel(Header{})
	chunks := []string{"## Check\n\n", "|Component|Status|Latency|Owner|Notes|\n|---|---|---|---|---|\n", "|Gateway|✅ Ready|18|platform|你好|\n\n", "\n```mermaid\nflowchart LR\nA[Input] --> B[Parse]\n", "```\n\nFinished"}
	for _, chunk := range chunks {
		updateEvent(m, Event{Kind: EventAssistantDelta, TurnID: "md", Text: chunk})
		m.Update(FlushMsg{})
		for _, w := range []int{40, 80, 120, 40} {
			m.Update(tea.WindowSizeMsg{Width: w, Height: 20})
			lines := m.Transcript.WrappedLines(m.Transcript.Blocks[0], w)
			for _, line := range lines {
				if ansi.StringWidth(line) > w {
					t.Fatalf("overflow at %d: %q", w, line)
				}
			}
			if !strings.Contains(strings.Join(lines, "\n"), "Check") {
				t.Fatal("missing earlier output")
			}
		}
	}
	updateEvent(m, Event{Kind: EventAssistantComplete, TurnID: "md"})
	for _, w := range []int{40, 120} {
		plain := strings.Join(m.Transcript.WrappedLines(m.Transcript.Blocks[0], w), "\n")
		for _, word := range []string{"Component", "Gateway", "你好", "Input", "Parse", "Finished"} {
			if !strings.Contains(plain, word) {
				t.Fatalf("lost %q at %d: %s", word, w, plain)
			}
		}
		if strings.Contains(plain, "flowchart LR") {
			t.Fatalf("unrendered diagram: %s", plain)
		}
	}
}

func TestMarkdownRendererAndOutputCache(t *testing.T) {
	markdownCacheMu.Lock()
	clear(markdownRendererCache)
	clear(markdownOutputCache)
	markdownCacheMu.Unlock()

	r1, err := getMarkdownRenderer(60, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := getMarkdownRenderer(60, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if r1 != r2 {
		t.Fatal("expected identical cached glamour.TermRenderer for matching key")
	}
	r3, err := getMarkdownRenderer(80, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if r1 == r3 {
		t.Fatal("expected distinct glamour.TermRenderer for different width")
	}

	out1, err := RenderMarkdown("# Cached\n\nhello", 60)
	if err != nil {
		t.Fatal(err)
	}
	out2, err := RenderMarkdown("# Cached\n\nhello", 60)
	if err != nil {
		t.Fatal(err)
	}
	if out1 != out2 {
		t.Fatalf("cached markdown output mismatch: %q != %q", out1, out2)
	}
	markdownCacheMu.Lock()
	entries := len(markdownOutputCache)
	markdownCacheMu.Unlock()
	if entries == 0 {
		t.Fatal("expected markdown output cache to store rendered entry")
	}
}

func TestMarkdownOutputCacheLRUAndThemeKey(t *testing.T) {
	t.Cleanup(resetTerminalBackground)
	markdownCacheMu.Lock()
	clear(markdownRendererCache)
	clear(markdownOutputCache)
	markdownOutputLRU.Init()
	markdownCacheMu.Unlock()

	for i := 0; i < maxMarkdownOutputCacheEntries+20; i++ {
		if _, err := RenderMarkdown(strings.Repeat("x", i+1), 40); err != nil {
			t.Fatal(err)
		}
	}
	markdownCacheMu.Lock()
	gotLen := len(markdownOutputCache)
	lruLen := markdownOutputLRU.Len()
	markdownCacheMu.Unlock()
	if gotLen != maxMarkdownOutputCacheEntries || lruLen != maxMarkdownOutputCacheEntries {
		t.Fatalf("LRU cache bounded mismatch: map=%d list=%d want=%d", gotLen, lruLen, maxMarkdownOutputCacheEntries)
	}

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("GLAMOUR_STYLE", "")
	SetTheme("buddy")
	buddyOut, err := RenderMarkdown("# Heading\n\n`code`", 40)
	if err != nil {
		t.Fatal(err)
	}
	SetTheme("tokyo-night")
	tokyoOut, err := RenderMarkdown("# Heading\n\n`code`", 40)
	if err != nil {
		t.Fatal(err)
	}
	if buddyOut == tokyoOut {
		t.Fatal("expected distinct cached markdown output across themes")
	}
}

func TestCloseUnclosedCodeFence(t *testing.T) {
	closed := "```go\nfmt.Println(1)\n```"
	if got := closeUnclosedCodeFence(closed); got != closed {
		t.Fatalf("closed fence modified: %q", got)
	}
	unclosed := "```go\nfmt.Println(1)"
	if got := closeUnclosedCodeFence(unclosed); got != unclosed+"\n```" {
		t.Fatalf("unclosed fence = %q, want closing backticks", got)
	}
	trailingNL := "```go\nfmt.Println(1)\n"
	if got := closeUnclosedCodeFence(trailingNL); got != trailingNL+"```" {
		t.Fatalf("unclosed fence with trailing newline = %q", got)
	}
}
