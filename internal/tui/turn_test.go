package tui

import (
	"github.com/charmbracelet/x/ansi"
	"strings"
	"testing"
	"time"
)

func TestTurnDisclosure(t *testing.T) {
	end := time.Date(2026, 12, 23, 15, 7, 0, 0, time.Local)
	blocks := []TranscriptBlock{
		{ID: "prompt", Kind: BlockUserMessage, Body: "question"},
		{ID: "progress", Kind: BlockAssistantMessage, Body: "investigating"},
		{ID: "step1", Kind: BlockActivityGroup},
		{ID: "tool1", GroupID: "step1", Kind: BlockToolActivity, Header: "Done bash", Body: "details"},
		{ID: "step2", Kind: BlockActivityGroup},
		{ID: "tool2", GroupID: "step2", Kind: BlockToolActivity, Header: "Done search"},
		{ID: "final", Kind: BlockAssistantMessage, Body: "answer"},
	}
	for i := range blocks {
		blocks[i].TurnID = "t"
	}
	m := NewModel(Header{})
	m.Width = 100
	snapshot := Event{Kind: EventSnapshot, Blocks: FoldTurns(blocks, map[string]TurnTiming{"t": {StartedAt: end.Add(-20 * time.Second), FinishedAt: end}})}
	m.Update(snapshot)
	view := func() string { return ansi.Strip(strings.Join(m.Transcript.VisibleLines(50, 100), "\n")) }
	if got := view(); strings.Count(got, "I worked for") != 1 || !strings.Contains(got, "▸ I worked for 20s • 3:07 PM") || !strings.Contains(got, "answer") || strings.Contains(got, "investigating") || strings.Contains(got, "details") {
		t.Fatal(got)
	}
	m.SelectedActivity = m.Transcript.Blocks[1].ID
	m.activateSelectedActivity()
	if got := view(); !strings.Contains(got, "investigating") || !strings.Contains(got, "details") || !strings.Contains(got, "search") || strings.Count(got, "answer") != 1 {
		t.Fatal(got)
	}
	m.activateSelectedActivity()
	if got := view(); strings.Contains(got, "details") {
		t.Fatal(got)
	}
}
