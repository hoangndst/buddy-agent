package tui

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Footer contains pre-rendered UI data for the transcript's bottom region.
type Footer struct {
	Policy                     PolicyView
	Width, Height              int
	Emergency, Standard        bool
	PendingApproval            bool
	ApprovalView, ApprovalKeys string
	Queued, Steering           int
	Error                      string
	Notice                     string
	HasError                   bool
	Completion                 []string
	Composer                   string
	State                      string
	Model, Workspace           string
	StatusText                 string
	ShimmerPhase               int
	ElapsedSeconds             int
	ContextTokensUsed          int
	ContextTokensLimit         int
	PlanMode                   bool
	ReasoningEffort            string
	CostUSD                    float64
	TokensPerSec               float64
	Todos                      []TodoItem
	SearchBar                  string
	ReverseSearchBar           string
	ImageChips                 string
	ScrollPill                 string
	VimMode                    string
}

// RenderFooter lays out status, approvals, completions, and the composer.
func RenderFooter(f Footer) []string {
	var rows []string
	if f.PendingApproval {
		if f.Emergency {
			if f.Height <= 1 {
				return []string{f.ApprovalKeys}
			}
			return fitFooterRows(strings.Split(f.ApprovalView, "\n"), f.Height)
		}
		rows = strings.Split(f.ApprovalView, "\n")
		if f.Error != "" && len(rows) < f.Height {
			rows = append(rows, f.Error)
		}
		return fitFooterRows(rows, f.Height)
	}
	if f.ScrollPill != "" {
		rows = append(rows, renderScrollPill(f.ScrollPill, f.Width))
	}
	if f.Queued+f.Steering > 0 {
		queueStatus := fmt.Sprintf("%d queued · %d steering", f.Queued, f.Steering)
		queueStatus += " · Alt+Q view pending"
		rows = append(rows, mutedStyle.Render(queueStatus))
	}
	if len(f.Todos) > 0 && !f.Emergency && f.Height >= 5 && f.Width >= 20 {
		rows = append(rows, renderCompactTodos(f.Todos, f.Width)...)
	}
	if f.Error != "" {
		rows = append(rows, f.Error)
	}
	if f.Notice != "" {
		rows = append(rows, mutedStyle.Render(f.Notice))
	}
	rows = append(rows, f.Completion...)
	if f.Height <= 0 {
		return rows
	}
	if f.Width >= 10 && f.Height >= 3 {
		var status string
		switch f.State {
		case "running":
			elapsed := fmt.Sprintf("%ds", f.ElapsedSeconds)
			if f.ElapsedSeconds >= 60 {
				elapsed = fmt.Sprintf("%dm %02ds", f.ElapsedSeconds/60, f.ElapsedSeconds%60)
			}
			status = "◆ " + renderShimmer("On it", f.ShimmerPhase) + mutedStyle.Render(" ("+elapsed+" · esc to interrupt)")
		case "awaiting_approval":
			status = "◆ " + toolRunning.Render("I need your say-so") + mutedStyle.Render(" · choose an approval option")
		case "restoring":
			status = "◆ " + renderShimmer("Finding our place", f.ShimmerPhase)
		case "failed":
			status = "◆ " + toolFailed.Render("That run stopped")
		case "completed":
			status = "◆ " + toolSucceeded.Render("Done")
		default:
			if f.Error == "" || f.StatusText != f.Error {
				status = f.StatusText
			}
		}
		if status != "" {
			rows = append(rows, ansi.Truncate(status, f.Width, "…"), "")
		}
	}
	if f.ImageChips != "" {
		rows = append(rows, ansi.Truncate(f.ImageChips, max(1, f.Width), "…"))
	}
	if f.SearchBar != "" {
		rows = append(rows, ansi.Truncate(f.SearchBar, max(1, f.Width), "…"))
	} else if f.ReverseSearchBar != "" {
		rows = append(rows, ansi.Truncate(f.ReverseSearchBar, max(1, f.Width), "…"))
	}
	input := f.Composer
	if f.Width >= 4 {
		style := composerStyle.Width(f.Width)
		if f.Standard {
			style = style.Padding(1, 0)
		}
		input = style.Render(input)
	}
	rows = append(rows, strings.Split(input, "\n")...)
	if !f.Emergency {
		rows = append(rows, statusLine(f))
	}
	return fitFooterRows(rows, max(1, f.Height))
}

func statusLine(f Footer) string {
	t := currentTheme()
	dot := pairColor(t.ToolSucceeded)
	if f.State == "running" || f.State == "restoring" || f.State == "awaiting_approval" {
		dot = pairColor(t.ToolRunning)
	}
	red := pairColor(t.ToolFailed)
	if f.HasError || f.State == "failed" {
		dot = red
	}
	model := strings.Join(strings.Fields(cleanText(f.Model)), " ")
	if model == "" {
		model = "default"
	}
	dir := strings.NewReplacer("\n", " ", "\t", " ").Replace(cleanText(f.Workspace))
	if dir == "" {
		dir = "."
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && (dir == home || strings.HasPrefix(dir, home+string(filepath.Separator))) {
		dir = "~" + strings.TrimPrefix(dir, home)
	}
	mode := f.Policy.Approval
	color := pairColor(t.Info)
	switch mode {
	case "yolo":
		color = red
	case "never":
		mode = "read-only"
	case "always", "":
		mode = "ask"
	case "on-request":
		color = pairColor(t.ToolRunning)
	}
	sep := mutedStyle.Render(" · ")
	var extras []string
	extraWidth := 0
	if vm := strings.TrimSpace(f.VimMode); vm != "" {
		vmColor := pairColor(t.Info)
		if vm == "NORMAL" {
			vmColor = pairColor(t.ToolRunning)
		}
		extras = append(extras, lipgloss.NewStyle().Bold(true).Foreground(vmColor).Render(vm))
		extraWidth += 3 + ansi.StringWidth(vm)
	}
	if f.PlanMode {
		extras = append(extras, lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.DiffHunk)).Render("plan"))
		extraWidth += 3 + ansi.StringWidth("plan")
	}
	if effort := strings.TrimSpace(f.ReasoningEffort); effort != "" {
		extras = append(extras, mutedStyle.Render(effort))
		extraWidth += 3 + ansi.StringWidth(effort)
	}
	if f.TokensPerSec > 0 {
		tpsLabel := fmt.Sprintf("%.0f t/s", f.TokensPerSec)
		extras = append(extras, mutedStyle.Render(tpsLabel))
		extraWidth += 3 + ansi.StringWidth(tpsLabel)
	}
	if f.CostUSD > 0 {
		costLabel := fmt.Sprintf("$%.4f", f.CostUSD)
		if f.CostUSD >= 0.01 {
			costLabel = fmt.Sprintf("$%.2f", f.CostUSD)
		}
		extras = append(extras, mutedStyle.Render(costLabel))
		extraWidth += 3 + ansi.StringWidth(costLabel)
	}
	if f.ContextTokensLimit > 0 {
		pct := min(100, max(0, f.ContextTokensUsed*100/f.ContextTokensLimit))
		ctxLabel := fmt.Sprintf("%d%% ctx", pct)
		ctxStyle := mutedStyle
		if pct >= 90 {
			ctxStyle = toolFailed
		} else if pct >= 75 {
			ctxStyle = toolRunning
		}
		extras = append(extras, ctxStyle.Render(ctxLabel))
		extraWidth += 3 + ansi.StringWidth(ctxLabel)
	}
	budget := max(1, f.Width-2-6-ansi.StringWidth(mode)-extraWidth)
	if ansi.StringWidth(model)+ansi.StringWidth(dir) > budget {
		dir = filepath.Base(dir)
	}
	model = ansi.Truncate(model, max(1, budget-min(8, ansi.StringWidth(dir))), "…")
	dir = ansi.Truncate(dir, max(1, budget-ansi.StringWidth(model)), "…")
	line := lipgloss.NewStyle().Foreground(dot).Render("●") + " " + lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.Model)).Render(model) + sep + lipgloss.NewStyle().Foreground(pairColor(t.Dir)).Render(dir) + sep + lipgloss.NewStyle().Bold(true).Foreground(color).Render(mode)
	for _, extra := range extras {
		line += sep + extra
	}
	return line
}

func fitFooterRows(rows []string, height int) []string {
	if height <= 0 {
		return nil
	}
	if len(rows) > height {
		return rows[len(rows)-height:]
	}
	return rows
}

func renderCompactTodos(items []TodoItem, width int) []string {
	const maxVisible = 4
	done := 0
	for _, it := range items {
		if it.Status == "completed" {
			done++
		}
	}
	rows := []string{mutedStyle.Render(ansi.Truncate(fmt.Sprintf("Tasks (%d/%d)", done, len(items)), width, "…"))}
	limit := min(len(items), maxVisible)
	for _, it := range items[:limit] {
		var icon string
		var style lipgloss.Style
		switch it.Status {
		case "completed":
			icon = "✓"
			style = toolSucceeded
		case "in_progress":
			icon = "▸"
			style = toolRunning
		default:
			icon = "○"
			style = mutedStyle
		}
		label := strings.Join(strings.Fields(cleanText(it.Content)), " ")
		line := style.Render("  "+icon) + " " + mutedStyle.Render(label)
		if it.Status == "in_progress" {
			line = style.Render("  "+icon+" ") + label
		}
		rows = append(rows, ansi.Truncate(line, width, "…"))
	}
	if len(items) > maxVisible {
		rows = append(rows, mutedStyle.Render(ansi.Truncate(fmt.Sprintf("  … +%d more", len(items)-maxVisible), width, "…")))
	}
	return rows
}

// ScrollPillText is the floating scroll-to-bottom indicator label.
const ScrollPillText = "↓ New output · End to jump"

func renderScrollPill(text string, width int) string {
	t := currentTheme()
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return ansi.Truncate(text, max(1, width), "…")
	}
	pill := lipgloss.NewStyle().
		Bold(true).
		Foreground(pairColor(t.AccentText)).
		Background(pairColor(t.Accent)).
		Padding(0, 1).
		Render(text)
	return ansi.Truncate(pill, max(1, width), "…")
}

// renderShimmer adds a small moving highlight to the active status label.
func renderShimmer(text string, phase int) string {
	t := currentTheme()
	shades := []lipgloss.Style{
		lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.Accent)),
		lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.Text)),
		lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.Placeholder)),
		lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.Muted)),
		lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.Thought)),
	}
	runes := []rune(text)
	center := float64(phase%32)*float64(len(runes)+8)/32 - 4
	var out strings.Builder
	for i := 0; i < len(runes); {
		shade := func(j int) int { return min(len(shades)-1, int(math.Abs(float64(j)-center)*1.5)) }
		level := shade(i)
		j := i + 1
		for j < len(runes) && shade(j) == level {
			j++
		}
		out.WriteString(shades[level].Render(string(runes[i:j])))
		i = j
	}
	return out.String()
}
