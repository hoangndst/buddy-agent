package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestSelectWordAndLineAt(t *testing.T) {
	m := NewModel(Header{})
	m.Width, m.Height = 80, 20
	m.Transcript.Replace([]TranscriptBlock{
		{ID: "b1", Kind: BlockAssistantMessage, Role: "assistant", Body: "hello_world from buddy-agent"},
	})
	m.SetScreenContent(ScreenContent{
		Header: []string{"header"},
		Footer: []string{"footer"},
	})

	headerRows, _, lines := m.transcriptBody()
	if len(lines) == 0 {
		t.Fatal("expected rendered transcript lines")
	}
	targetRow := -1
	for i, line := range lines {
		if strings.Contains(ansi.Strip(line), "hello_world") {
			targetRow = headerRows + i
			break
		}
	}
	if targetRow < 0 {
		t.Fatalf("could not find target line in %v", lines)
	}

	// Find column of "hello_world" inside plain line (strip ANSI escapes).
	col := strings.Index(ansi.Strip(lines[targetRow-headerRows]), "hello_world") + 2
	word, ok := m.SelectWordAt(targetRow, col)
	if !ok || word != "hello_world" {
		t.Fatalf("SelectWordAt() = (%q, %v), want (%q, true)", word, ok, "hello_world")
	}

	line, ok := m.SelectLineAt(targetRow)
	if !ok || !strings.Contains(line, "hello_world from buddy-agent") {
		t.Fatalf("SelectLineAt() = (%q, %v), want line containing full text", line, ok)
	}
}

func TestInspectionOverlayDragSelection(t *testing.T) {
	m := NewModel(Header{})
	m.Width, m.Height = 80, 20
	m.SetScreenContent(ScreenContent{
		Header: []string{"header"},
		Footer: []string{"footer"},
	})
	m.inspection = inspectionState{
		Kind: InspectionOutput,
		Output: &OutputPage{
			Data:       "alpha beta gamma\ndelta epsilon zeta\n",
			TotalBytes: 36,
		},
	}

	if !m.HasInspection() {
		t.Fatal("expected HasInspection() to be true")
	}
	headerRows, _, lines := m.transcriptBody()
	if len(lines) == 0 {
		t.Fatal("expected inspection body lines to be selectable")
	}
	targetRow := -1
	for i, line := range lines {
		if strings.Contains(ansi.Strip(line), "alpha beta") {
			targetRow = headerRows + i
			break
		}
	}
	if targetRow < 0 {
		t.Fatalf("could not find alpha beta in inspection view: %v", lines)
	}
	if !m.BeginTranscriptSelection(targetRow, 0) {
		t.Fatal("expected BeginTranscriptSelection to succeed in inspection overlay")
	}
	if !m.MoveTranscriptSelection(targetRow, 9) {
		t.Fatal("expected MoveTranscriptSelection to succeed in inspection overlay")
	}
	selected, dragged := m.EndTranscriptSelection(targetRow, 9)
	if !dragged || !strings.Contains(selected, "alpha") {
		t.Fatalf("EndTranscriptSelection() = (%q, %v), want text containing alpha", selected, dragged)
	}
}

func TestFooterShowsEffortCostAndTPS(t *testing.T) {
	rows := RenderFooter(Footer{
		Width:              120,
		Height:             6,
		Model:              "gpt-4o",
		Workspace:          "/repo",
		ReasoningEffort:    "high",
		CostUSD:            0.03,
		TokensPerSec:       48,
		ContextTokensUsed:  500,
		ContextTokensLimit: 1000,
	})
	joined := strings.Join(rows, "\n")
	for _, want := range []string{"high", "48 t/s", "$0.03", "50% ctx"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected footer to contain %q\nfooter:\n%s", want, joined)
		}
	}
}
