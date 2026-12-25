package tui

import (
	"fmt"
	"strings"
	"time"
)

// TurnTiming describes one completed turn, including time spent outside tools.
type TurnTiming struct {
	StartedAt, FinishedAt time.Time
	Failed                bool
}

func (t TurnTiming) label(collapsed bool) string {
	arrow := "▾"
	if collapsed {
		arrow = "▸"
	}
	seconds := int(max(0, t.FinishedAt.Sub(t.StartedAt).Round(time.Second)/time.Second))
	elapsed := fmt.Sprintf("%ds", seconds)
	if seconds >= 60 {
		elapsed = fmt.Sprintf("%dm %02ds", seconds/60, seconds%60)
	}
	label := fmt.Sprintf("%s I worked for %s • %s", arrow, elapsed, t.FinishedAt.Local().Format("3:04 PM"))
	if t.Failed {
		label += " · Failed"
	}
	return label
}

// FoldTurns replaces per-step groups with one disclosure per finished turn.
// Tools retain their identities and subagent links for output inspection.
func FoldTurns(blocks []TranscriptBlock, timings map[string]TurnTiming) []TranscriptBlock {
	if len(timings) == 0 {
		return blocks
	}
	final := map[string]int{}
	omitted := map[string]int{}
	for i, b := range blocks {
		if b.Kind == BlockAssistantMessage && b.Role != "reasoning" && strings.TrimSpace(b.Body) != "" {
			final[b.TurnID] = i + 1
		}
		if b.Kind == BlockActivityGroup {
			omitted[b.TurnID] += b.OmittedActivities
		}
	}
	out := make([]TranscriptBlock, 0, len(blocks))
	seen := map[string]bool{}
	for i, b := range blocks {
		id := b.TurnID
		timing, ok := timings[id]
		if !ok || id == "" || timing.StartedAt.IsZero() || timing.FinishedAt.Before(timing.StartedAt) || b.Kind == BlockUserMessage {
			out = append(out, b)
			continue
		}
		group := "work-" + id
		if !seen[id] {
			seen[id] = true
			out = append(out, TranscriptBlock{ID: group, TurnID: id, Kind: BlockActivityGroup, Work: &timing, CreatedAt: timing.StartedAt, Completed: true, Collapsed: true, OmittedActivities: omitted[id]})
		}
		if b.Kind == BlockActivityGroup {
			continue
		}
		if b.ParentID == "" && i+1 != final[id] {
			b.GroupID = group
		}
		out = append(out, b)
	}
	return out
}

func (m *Model) foldFinishedTurn(id string, at time.Time, failed bool) {
	if id == "" {
		return
	}
	for _, b := range m.Transcript.Blocks {
		if b.TurnID != id || b.CreatedAt.IsZero() {
			continue
		}
		if b.Work != nil {
			return
		}
		timing := TurnTiming{StartedAt: b.CreatedAt, FinishedAt: at, Failed: failed}
		m.Transcript.Replace(FoldTurns(m.Transcript.Blocks, map[string]TurnTiming{id: timing}))
		return
	}
}
