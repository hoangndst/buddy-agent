package tui

import (
	"strings"
	"testing"
)

func TestRenderMermaidFencesFlowchart(t *testing.T) {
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

func TestRenderMermaidFencesWrapsNarrowAndSupportsTD(t *testing.T) {
	got := renderMermaidFences("```mermaid\nflowchart TD\nA[Input] --> B{Parse}\n```", 20)
	if !strings.Contains(got, "| Input |\n") || !strings.Contains(got, "v\n") || !strings.Contains(got, "| Parse |") {
		t.Fatalf("expected vertical diagram: %q", got)
	}
}

func TestRenderMermaidFencesPreservesUnsupported(t *testing.T) {
	source := "```mermaid\nsequenceDiagram\nA->>B: hello\n```"
	if got := renderMermaidFences(source, 80); got != source {
		t.Fatalf("unsupported Mermaid changed: %q", got)
	}
}

func TestRenderMermaidFencesPreservesBranchesAndEdgeLabels(t *testing.T) {
	for _, source := range []string{
		"```mermaid\nflowchart LR\nA[Input] --> B[Parse]\nB --> C[Done]\nB --> D[Error]\n```",
		"```mermaid\nflowchart LR\nA[Input] -->|valid| B[Parse]\n```",
	} {
		if got := renderMermaidFences(source, 80); got != source {
			t.Errorf("unsupported flowchart syntax changed: %q", got)
		}
	}
}

func TestRenderMermaidFencesUsesTerminalCellWidth(t *testing.T) {
	got := renderMermaidFences("```mermaid\nflowchart LR\nA[界界] --> B[ok]\n```", 20)
	if !strings.Contains(got, "| 界界 |") || !strings.Contains(got, "| ok |") {
		t.Fatalf("Unicode flowchart labels missing: %q", got)
	}
	if strings.Contains(got, "```mermaid") {
		t.Fatalf("fitting Unicode flowchart should render horizontally: %q", got)
	}
}
