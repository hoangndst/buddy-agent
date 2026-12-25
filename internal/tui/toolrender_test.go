package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestReadOnlyToolsAutoCollapseOnSuccessAndExpandOnFailure(t *testing.T) {
	tools := []string{
		"list_directory",
		"read_file",
		"search_files",
		"glob",
		"lsp_diagnostics",
		"lsp_definition",
		"lsp_references",
		"lsp_hover",
		"recall_sessions",
		"load_skill",
		"web_fetch",
	}
	shortOutput := "short result"
	zero := 0
	one := 1

	for _, tool := range tools {
		t.Run(tool+"/unmatched-success", func(t *testing.T) {
			m := NewModel(Header{Workspace: "/work"})
			updateEvent(m, Event{
				Kind:     EventActivityCompleted,
				TurnID:   "turn",
				Activity: &Activity{Identity: "id-1", Tool: tool, ExitCode: &zero},
				Text:     shortOutput,
			})
			if len(m.Transcript.Blocks) < 2 {
				t.Fatalf("expected activity block, got %+v", m.Transcript.Blocks)
			}
			block := m.Transcript.Blocks[len(m.Transcript.Blocks)-1]
			if !block.Collapsed {
				t.Fatalf("%s with short output should auto-collapse on success", tool)
			}
		})

		t.Run(tool+"/matched-success", func(t *testing.T) {
			m := NewModel(Header{Workspace: "/work"})
			started := &Activity{Identity: "id-2", Tool: tool, Step: 1}
			updateEvent(m, Event{Kind: EventActivityStarted, TurnID: "turn", Activity: started})
			completed := *started
			completed.ExitCode = &zero
			updateEvent(m, Event{Kind: EventActivityCompleted, TurnID: "turn", Activity: &completed, Text: shortOutput})
			block := m.Transcript.Blocks[len(m.Transcript.Blocks)-1]
			if !block.Collapsed {
				t.Fatalf("%s should auto-collapse on matched success", tool)
			}
		})

		t.Run(tool+"/failure-expands", func(t *testing.T) {
			m := NewModel(Header{Workspace: "/work"})
			started := &Activity{Identity: "id-3", Tool: tool, Step: 1}
			updateEvent(m, Event{Kind: EventActivityStarted, TurnID: "turn", Activity: started})
			completed := *started
			completed.ExitCode = &one
			updateEvent(m, Event{Kind: EventActivityCompleted, TurnID: "turn", Activity: &completed, Text: "boom"})
			block := m.Transcript.Blocks[len(m.Transcript.Blocks)-1]
			if block.Collapsed {
				t.Fatalf("%s should auto-expand on failure", tool)
			}
		})
	}
}

func TestListDirectoryFormattingAndMetrics(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	body := strings.Join([]string{
		"Directory internal/daemon/security (4 entries):",
		"[DIR] protocol/",
		"[FILE] sqlite.go (78501 bytes)",
		"[FILE] tiny.go (354 bytes)",
		"[FILE] big.bin (1258291 bytes)",
	}, "\n")

	collapsed := TranscriptBlock{
		Kind:      BlockToolActivity,
		Header:    "Done list_directory",
		Body:      body,
		Collapsed: true,
		Completed: true,
		Activity:  &Activity{Tool: "list_directory"},
	}
	gotCollapsed, _ := RenderBlock(collapsed, nil, 80, "", "", false)
	plainCollapsed := ansi.Strip(gotCollapsed)
	for _, want := range []string{"✓", "list directory", "internal/daemon/security", "4 entries"} {
		if !strings.Contains(plainCollapsed, want) {
			t.Fatalf("collapsed list_directory missing %q: %q", want, plainCollapsed)
		}
	}
	if strings.Contains(plainCollapsed, "[FILE]") || strings.Contains(plainCollapsed, "[DIR]") {
		t.Fatalf("collapsed list_directory leaked raw tags: %q", plainCollapsed)
	}

	expanded := collapsed
	expanded.Collapsed = false
	gotExpanded, _ := RenderBlock(expanded, nil, 80, "", "", false)
	plainExpanded := ansi.Strip(gotExpanded)
	for _, want := range []string{"  │ protocol/", "sqlite.go", "76.7 KB", "tiny.go", "354 B", "big.bin", "1.2 MB"} {
		if !strings.Contains(plainExpanded, want) {
			t.Fatalf("expanded list_directory missing %q:\n%s", want, plainExpanded)
		}
	}
	for _, forbidden := range []string{"[FILE]", "[DIR]", "Directory internal/daemon/security (4 entries):"} {
		if strings.Contains(plainExpanded, forbidden) {
			t.Fatalf("expanded list_directory should not contain %q:\n%s", forbidden, plainExpanded)
		}
	}
}

func TestActivityMetricsForReadSearchGlob(t *testing.T) {
	tests := []struct {
		name string
		tool string
		body string
		want string
	}{
		{name: "read_file plural", tool: "read_file", body: "a\nb\nc\n", want: "3 lines"},
		{name: "read_file singular", tool: "read_file", body: "only", want: "1 line"},
		{name: "search_files", tool: "search_files", body: "a.go:1:foo\nb.go:2:foo\n", want: "2 matches"},
		{name: "glob", tool: "glob", body: "a.go\nb.go\nc.go\n", want: "3 files"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			block := TranscriptBlock{
				Kind:      BlockToolActivity,
				Header:    "Done " + tt.tool,
				Body:      tt.body,
				Collapsed: true,
				Completed: true,
				Activity:  &Activity{Tool: tt.tool},
			}
			got, _ := RenderBlock(block, nil, 80, "", "", false)
			plain := ansi.Strip(got)
			if !strings.Contains(plain, tt.want) {
				t.Fatalf("rendered header missing %q: %q", tt.want, plain)
			}
		})
	}
}

func TestDiffAndGeneralToolGutterAndCap(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	diffBlock := TranscriptBlock{
		Kind:      BlockToolActivity,
		Header:    "Done edit_file",
		Body:      "--- a/foo.go\n+++ b/foo.go\n@@ -1 +1 @@\n-old\n+new\n",
		Collapsed: false,
		Completed: true,
		Activity:  &Activity{Tool: "edit_file"},
	}
	gotDiff, _ := RenderBlock(diffBlock, nil, 80, "", "", false)
	diffLines := strings.Split(gotDiff, "\n")[1:]
	for _, line := range diffLines {
		if strings.Contains(line, "\x1b[") {
			t.Fatalf("NO_COLOR diff body line contained ANSI escapes: %q", line)
		}
		if !strings.HasPrefix(line, "  │ ") {
			t.Fatalf("diff line missing gutter: %q", line)
		}
	}

	var many []string
	for i := 1; i <= 40; i++ {
		many = append(many, fmt.Sprintf("line %d", i))
	}
	bashBlock := TranscriptBlock{
		Kind:      BlockToolActivity,
		Header:    "Done bash",
		Body:      strings.Join(many, "\n"),
		Collapsed: false,
		Completed: true,
		Activity:  &Activity{Tool: "bash"},
	}
	gotBash, _ := RenderBlock(bashBlock, nil, 80, "", "", false)
	if !strings.Contains(gotBash, "… +20 more lines") {
		t.Fatalf("expected inline truncation notice, got:\n%s", gotBash)
	}
	bashLines := strings.Split(gotBash, "\n")[1:]
	for _, line := range bashLines {
		if strings.Contains(line, "\x1b[") {
			t.Fatalf("NO_COLOR bash body line contained ANSI escapes: %q", line)
		}
		if !strings.HasPrefix(line, "  │ ") {
			t.Fatalf("bash line missing gutter: %q", line)
		}
	}
}

func TestListDirectoryRespectsTermDumb(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")

	block := TranscriptBlock{
		Kind:      BlockToolActivity,
		Header:    "Done list_directory",
		Body:      "[DIR] sub/\n[FILE] a.go (512 bytes)\n",
		Collapsed: false,
		Completed: true,
		Activity:  &Activity{Tool: "list_directory"},
	}
	rendered := renderToolBody(block)
	if strings.Contains(rendered, "\x1b[") {
		t.Fatalf("TERM=dumb should not emit ANSI styling: %q", rendered)
	}
}
