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

// StatuslineConfig controls which optional footer statusline badges are shown.
type StatuslineConfig struct {
	HideTokensPerSec bool `json:"hide_tokens_per_sec,omitempty"`
	HideCost         bool `json:"hide_cost,omitempty"`
	HideEffort       bool `json:"hide_effort,omitempty"`
	HideVim          bool `json:"hide_vim,omitempty"`
	HideContext      bool `json:"hide_context,omitempty"`
	HidePlan         bool `json:"hide_plan,omitempty"`
}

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
	Statusline                 *StatuslineConfig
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
	cfg := StatuslineConfig{}
	if f.Statusline != nil {
		cfg = *f.Statusline
	}
	type badge struct {
		priority int // higher = kept longer; lower = shed first
		rendered string
		width    int
	}
	var badges []badge
	if !cfg.HideVim {
		if vm := strings.TrimSpace(f.VimMode); vm != "" {
			vmColor := pairColor(t.Info)
			if vm == "NORMAL" {
				vmColor = pairColor(t.ToolRunning)
			}
			badges = append(badges, badge{priority: 4, rendered: lipgloss.NewStyle().Bold(true).Foreground(vmColor).Render(vm), width: 3 + ansi.StringWidth(vm)})
		}
	}
	if !cfg.HidePlan && f.PlanMode {
		badges = append(badges, badge{priority: 6, rendered: lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.DiffHunk)).Render("plan"), width: 3 + ansi.StringWidth("plan")})
	}
	if !cfg.HideEffort {
		if effort := strings.TrimSpace(f.ReasoningEffort); effort != "" {
			badges = append(badges, badge{priority: 3, rendered: mutedStyle.Render(effort), width: 3 + ansi.StringWidth(effort)})
		}
	}
	if !cfg.HideTokensPerSec && f.TokensPerSec > 0 {
		tpsLabel := fmt.Sprintf("%.0f t/s", f.TokensPerSec)
		badges = append(badges, badge{priority: 1, rendered: mutedStyle.Render(tpsLabel), width: 3 + ansi.StringWidth(tpsLabel)})
	}
	if !cfg.HideCost && f.CostUSD > 0 {
		costLabel := fmt.Sprintf("$%.4f", f.CostUSD)
		if f.CostUSD >= 0.01 {
			costLabel = fmt.Sprintf("$%.2f", f.CostUSD)
		}
		badges = append(badges, badge{priority: 2, rendered: mutedStyle.Render(costLabel), width: 3 + ansi.StringWidth(costLabel)})
	}
	if !cfg.HideContext && f.ContextTokensLimit > 0 {
		pct := min(100, max(0, f.ContextTokensUsed*100/f.ContextTokensLimit))
		ctxLabel := fmt.Sprintf("%d%% ctx", pct)
		ctxStyle := mutedStyle
		if pct >= 90 {
			ctxStyle = toolFailed
		} else if pct >= 75 {
			ctxStyle = toolRunning
		}
		badges = append(badges, badge{priority: 5, rendered: ctxStyle.Render(ctxLabel), width: 3 + ansi.StringWidth(ctxLabel)})
	}

	const minReadable = 12
	baseFixed := 2 + 6 + ansi.StringWidth(mode)
	totalExtra := func() int {
		sum := 0
		for _, b := range badges {
			sum += b.width
		}
		return sum
	}
	desiredDir := dir
	shortDir := filepath.Base(dir)
	minModelDir := min(minReadable, ansi.StringWidth(model)) + min(minReadable, ansi.StringWidth(shortDir))
	// Shed lowest-priority badges progressively: t/s (1), $cost (2), effort (3), vim (4), ctx% (5), plan (6).
	for shedLevel := 1; shedLevel <= 6; shedLevel++ {
		if f.Width-baseFixed-totalExtra() >= minModelDir {
			break
		}
		kept := badges[:0]
		for _, b := range badges {
			if b.priority > shedLevel {
				kept = append(kept, b)
			}
		}
		badges = kept
	}
	extraWidth := totalExtra()
	budget := max(1, f.Width-baseFixed-extraWidth)
	if ansi.StringWidth(model)+ansi.StringWidth(desiredDir) > budget {
		dir = shortDir
	}
	model = ansi.Truncate(model, max(1, budget-min(minReadable, ansi.StringWidth(dir))), "…")
	dir = ansi.Truncate(dir, max(1, budget-ansi.StringWidth(model)), "…")
	line := lipgloss.NewStyle().Foreground(dot).Render("●") + " " + lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.Model)).Render(model) + sep + lipgloss.NewStyle().Foreground(pairColor(t.Dir)).Render(dir) + sep + lipgloss.NewStyle().Bold(true).Foreground(color).Render(mode)
	for _, b := range badges {
		line += sep + b.rendered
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
