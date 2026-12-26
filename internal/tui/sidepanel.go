package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// SidePanelWidth is the target width of the collapsible right-hand side panel.
const SidePanelWidth = 34

// SidePanelOpen reports whether the collapsible split side panel is enabled.
func (m *Model) SidePanelOpen() bool {
	return m.sidePanelOpen
}

// SetSidePanelOpen explicitly sets whether the split side panel is visible.
func (m *Model) SetSidePanelOpen(open bool) {
	m.sidePanelOpen = open
}

// ToggleSidePanel toggles the collapsible split side panel.
func (m *Model) ToggleSidePanel() {
	m.sidePanelOpen = !m.sidePanelOpen
}

// SetDiffStats updates the live diff stats displayed in the split side panel.
func (m *Model) SetDiffStats(stats DiffStats) {
	cp := stats
	m.diffStats = &cp
}

// SetBGJobs updates the background shell job list displayed in the split side panel.
func (m *Model) SetBGJobs(jobs []Choice) {
	m.bgJobs = append([]Choice(nil), jobs...)
}

// SidePanelView renders the compact right-hand workbench side panel:
// pinned live todos, diff stats, active subagents, and background jobs.
func (m *Model) SidePanelView(width, height int) []string {
	if height <= 0 || width <= 0 {
		return nil
	}
	innerW := max(1, width-4)
	innerH := max(1, height-2)

	var lines []string
	lines = append(lines, titleStyle.Render("Workbench"))
	lines = append(lines, mutedStyle.Render(strings.Repeat("─", innerW)))

	// 1. Live todos
	lines = append(lines, titleStyle.Render("Tasks"))
	if len(m.Todos) == 0 {
		lines = append(lines, mutedStyle.Render("  No tasks yet"))
	} else {
		done := 0
		for _, it := range m.Todos {
			if it.Status == "completed" {
				done++
			}
		}
		lines = append(lines, mutedStyle.Render(fmt.Sprintf("  %d/%d completed", done, len(m.Todos))))
		for _, it := range m.Todos {
			icon := "○"
			st := mutedStyle
			switch it.Status {
			case "completed":
				icon = "✓"
				st = toolSucceeded
			case "in_progress":
				icon = "▸"
				st = toolRunning
			}
			label := strings.Join(strings.Fields(cleanText(it.Content)), " ")
			lines = append(lines, ansi.Truncate("  "+st.Render(icon)+" "+label, innerW, "…"))
		}
	}

	lines = append(lines, "")

	// 2. Diff stats
	lines = append(lines, titleStyle.Render("Diff"))
	if m.diffStats != nil {
		add := lipgloss.NewStyle().Foreground(pairColor(currentTheme().DiffAdd)).Render(fmt.Sprintf("+%d", m.diffStats.Additions))
		del := lipgloss.NewStyle().Foreground(pairColor(currentTheme().DiffDel)).Render(fmt.Sprintf("−%d", m.diffStats.Deletions))
		lines = append(lines, fmt.Sprintf("  %d files · %s %s", m.diffStats.FilesChanged, add, del))
	} else {
		lines = append(lines, mutedStyle.Render("  No diff stats"))
	}

	lines = append(lines, "")

	// 3. Active subagents
	lines = append(lines, titleStyle.Render("Subagents"))
	var activeAgents []string
	for _, b := range m.Transcript.Blocks {
		if b.Activity != nil && b.Activity.Tool == "invoke_subagent" && !b.Completed {
			activeAgents = append(activeAgents, subagentName(b))
		}
	}
	if len(activeAgents) == 0 {
		lines = append(lines, mutedStyle.Render("  None running"))
	} else {
		for _, name := range activeAgents {
			lines = append(lines, ansi.Truncate("  "+toolRunning.Render("●")+" "+name, innerW, "…"))
		}
	}

	lines = append(lines, "")

	// 4. Background jobs
	lines = append(lines, titleStyle.Render("BG Jobs"))
	if len(m.bgJobs) == 0 {
		lines = append(lines, mutedStyle.Render("  None active"))
	} else {
		for _, job := range m.bgJobs {
			label := cleanText(job.Label)
			if job.State != "" {
				label += " · " + cleanText(job.State)
			}
			lines = append(lines, ansi.Truncate("  "+label, innerW, "…"))
		}
	}

	if len(lines) > innerH {
		lines = lines[:innerH]
	}
	for len(lines) < innerH {
		lines = append(lines, "")
	}

	border := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(pairColor(currentTheme().Muted)).
		Padding(0, 1).
		Width(max(1, width-2))
	rendered := border.Render(strings.Join(lines, "\n"))
	out := strings.Split(rendered, "\n")
	for len(out) < height {
		out = append(out, strings.Repeat(" ", width))
	}
	if len(out) > height {
		out = out[:height]
	}
	return out
}

func sidePanelSplitWidths(width int) (mainW, panelW int) {
	panelW = min(SidePanelWidth, max(24, width/4))
	mainW = max(20, width-panelW-1)
	return mainW, panelW
}

func (m *Model) composeSidePanelLayout(mainBody []string, width, height int) []string {
	if height <= 0 {
		return nil
	}
	mainW, panelW := sidePanelSplitWidths(width)
	panelLines := m.SidePanelView(panelW, height)
	out := make([]string, height)
	for i := 0; i < height; i++ {
		left := ""
		if i < len(mainBody) {
			left = mainBody[i]
		}
		left = padOrTruncate(left, mainW)
		right := ""
		if i < len(panelLines) {
			right = panelLines[i]
		}
		out[i] = left + " " + right
	}
	return out
}
