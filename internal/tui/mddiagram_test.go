package tui

import (
	"strings"
	"testing"
)

func TestRenderMermaidFencesFlowchart(t *testing.T) {
	t.Setenv("TERM", "dumb")
	source := "Before\n\n```mermaid\nflowchart LR\nA[Markdown input] --> B{Parse} --> C[Build tree]\n```\nAfter"
	got := renderMermaidFences(source, 100)
	for _, want := range []string{"```text", "Markdown input", "Parse", "Build tree", " --> ", "Before", "After"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered flowchart missing %q: %q", want, got)
		}
	}
	if strings.Contains(got, "flowchart LR") {
		t.Fatalf("Mermaid source remained in rendered fence: %q", got)
	}
}

func TestRenderMermaidFencesFlowchartUnicode(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	source := "```mermaid\nflowchart LR\nA[Input] --> B{Parse}\n```"
	got := renderMermaidFences(source, 80)
	for _, want := range []string{"┌", "┐", "└", "┘", "│", "─►", "Input", "Parse"} {
		if !strings.Contains(got, want) {
			t.Errorf("Unicode flowchart missing %q: %q", want, got)
		}
	}
}

func TestRenderMermaidFencesWrapsNarrowAndSupportsTD(t *testing.T) {
	t.Setenv("TERM", "dumb")
	got := renderMermaidFences("```mermaid\nflowchart TD\nA[Input] --> B{Parse}\n```", 20)
	if !strings.Contains(got, "| Input |\n") || !strings.Contains(got, "v\n") || !strings.Contains(got, "| Parse |") {
		t.Fatalf("expected vertical diagram: %q", got)
	}
}

func TestRenderMermaidFencesSequenceDiagram(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	source := "```mermaid\nsequenceDiagram\nA->>B: hello\nB-->>A: world\n```"
	got := renderMermaidFences(source, 80)
	for _, want := range []string{"```text", "A", "B", "hello", "world", "┌", "┘", "►", "◄"} {
		if !strings.Contains(got, want) {
			t.Fatalf("sequenceDiagram missing %q: %q", want, got)
		}
	}
}

func TestRenderMermaidFencesBranchesAndEdgeLabels(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	branch := "```mermaid\nflowchart LR\nA[Input] --> B[Parse]\nB --> C[Done]\nB --> D[Error]\n```"
	gotBranch := renderMermaidFences(branch, 80)
	for _, want := range []string{"```text", "Input", "Parse", "Done", "Error"} {
		if !strings.Contains(gotBranch, want) {
			t.Errorf("branching flowchart missing %q: %q", want, gotBranch)
		}
	}
	labeled := "```mermaid\nflowchart LR\nA[Input] -->|valid| B[Parse]\n```"
	gotLabeled := renderMermaidFences(labeled, 80)
	for _, want := range []string{"```text", "Input", "valid", "Parse"} {
		if !strings.Contains(gotLabeled, want) {
			t.Errorf("edge-labeled flowchart missing %q: %q", want, gotLabeled)
		}
	}
}

func TestRenderMermaidFencesPreservesUnsupported(t *testing.T) {
	source := "```mermaid\npie\n\"A\": 50\n```"
	if got := renderMermaidFences(source, 80); got != source {
		t.Fatalf("unsupported Mermaid changed: %q", got)
	}
}

func TestRenderMermaidFencesUsesTerminalCellWidth(t *testing.T) {
	t.Setenv("TERM", "dumb")
	got := renderMermaidFences("```mermaid\nflowchart LR\nA[界界] --> B[ok]\n```", 20)
	if !strings.Contains(got, "| 界界 |") || !strings.Contains(got, "| ok |") {
		t.Fatalf("Unicode flowchart labels missing: %q", got)
	}
	if strings.Contains(got, "```mermaid") {
		t.Fatalf("fitting Unicode flowchart should render horizontally: %q", got)
	}
}
