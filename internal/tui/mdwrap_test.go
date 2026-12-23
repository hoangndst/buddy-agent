package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestFixMarkdownIndentListContinuations(t *testing.T) {
	source := "- first item that wraps\n- second"
	rendered := "• first item\ncontinued text\n• second\n\n\nnext paragraph"
	got := fixMarkdownIndent(source, rendered, 24)
	want := "• first item\n  continued text\n• second\n\nnext paragraph"
	if got != want {
		t.Fatalf("fixMarkdownIndent() = %q, want %q", got, want)
	}
}

func TestFixMarkdownIndentPreservesANSIAndUnicodeWidth(t *testing.T) {
	source := "- entry"
	rendered := "• 界界\nwrapped"
	got := fixMarkdownIndent(source, rendered, 20)
	if !strings.HasPrefix(got, "• 界界\n  wrapped") {
		t.Fatalf("wide list marker continuation was not indented: %q", got)
	}

	rendered = "\x1b[31m•\x1b[0m item\n\x1b[32mwrapped\x1b[0m"
	got = fixMarkdownIndent(source, rendered, 20)
	if !strings.Contains(got, "\n  \x1b[32mwrapped") {
		t.Fatalf("ANSI was lost or continuation was not indented: %q", got)
	}
	if ansi.Strip(got) != "• item\n  wrapped" {
		t.Fatalf("unexpected plain output: %q", ansi.Strip(got))
	}
}

func TestFixMarkdownIndentFencedCodeContinuation(t *testing.T) {
	source := "```text\nabcdefghijkl\n```"
	rendered := "    abcdef\n  ghijkl"
	got := fixMarkdownIndent(source, rendered, 12)
	if got != "    abcdef\n    ghijkl" {
		t.Fatalf("code continuation = %q", got)
	}
}

func TestFixMarkdownIndentLeavesNonListAndDiagramAlone(t *testing.T) {
	rendered := "  ┌─┐\n  │x│\n  └─┘"
	if got := fixMarkdownIndent("```mermaid\ngraph TD\n```", rendered, 20); got != rendered {
		t.Fatalf("diagram output changed: %q", got)
	}
	if got := fixMarkdownIndent("plain text", rendered, 20); got != rendered {
		t.Fatalf("plain output changed: %q", got)
	}
}

func TestMarkdownRealLongCommand(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	rendered, err := RenderMarkdown("~~~bash\nrun "+strings.Repeat("x", 90)+"\n~~~", 40)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(rendered, "x") != 90 {
		t.Fatal("lost command text")
	}
	for _, line := range strings.Split(rendered, "\n") {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "    ") {
			t.Fatalf("lost command indent %q", line)
		}
	}
}
