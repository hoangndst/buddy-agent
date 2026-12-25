package tui

import (
	"runtime/debug"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// BuildVersion returns the linked application version or a short local revision.
func BuildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "dev"
	}
	if strings.HasPrefix(info.Main.Version, "v0.0.0-") {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && len(setting.Value) >= 7 {
				return "dev+" + setting.Value[:7]
			}
		}
		return "dev"
	}
	return info.Main.Version
}

// Welcome contains the display metadata shown before a conversation has content.
type Welcome struct {
	Width, Height             int
	Model, Workspace, Version string
	GitBranch                 string
	Status                    string
}

// RenderWelcome lays out Buddy's mascot and first-use guidance when there is room.
func RenderWelcome(w Welcome) []string {
	width := max(1, w.Width)
	workspace := cleanText(strings.TrimSpace(w.Workspace))
	if workspace == "" {
		workspace = "workspace"
	}
	model := cleanText(strings.TrimSpace(w.Model))
	version := cleanText(strings.TrimSpace(w.Version))
	if version == "" {
		version = "dev"
	}
	status := cleanText(strings.TrimSpace(w.Status))
	if status == "" {
		status = "Connected"
	}
	if width < 70 || w.Height < 19 {
		return compactWelcome(width, model, workspace, w.GitBranch, version, status)
	}

	mascotSize := MascotWelcome
	if w.Height < 23 {
		mascotSize = MascotCompact
	}
	art := RenderMascot(mascotSize)
	leftWidth := min(52, max(34, width/3))
	rightWidth := width - leftWidth - 7
	if rightWidth < 24 {
		return compactWelcome(width, model, workspace, w.GitBranch, version, status)
	}

	left := append([]string{}, art...)
	left = append(left, titleStyle.Render("Hey, I'm Buddy."), mutedStyle.Render("A careful pair of eyes for your code."))
	if model != "" {
		left = append(left, mutedStyle.Render(ansi.Truncate(model, leftWidth, "…")))
	}
	left = append(left,
		mutedStyle.Render(ansi.Truncate(workspace, leftWidth, "…")),
	)
	if branch := cleanText(strings.TrimSpace(w.GitBranch)); branch != "" {
		left = append(left, mutedStyle.Render("on "+ansi.Truncate(branch, leftWidth-3, "…")))
	}
	left = append(left, mutedStyle.Render("Version "+version), runtimeStatus(status))

	right := []string{
		accentStyle().Render("Start anywhere"),
		"Tell me what you want to understand or change.",
		accentRule(rightWidth),
		accentStyle().Render("How I work"),
		"I inspect first, make focused changes, and verify them.",
		"I’ll call out uncertainty instead of guessing.",
		"I explain trade-offs and keep your intent in view.",
		"",
		accentStyle().Render("Useful commands"),
		"/help       Show available commands",
		"/resume     Continue a previous conversation",
		"/diff       Review working-tree changes",
	}
	var wrappedRight []string
	for _, line := range right {
		wrappedRight = append(wrappedRight, WrapLines(line, rightWidth)...)
	}
	right = wrappedRight

	rows := max(len(left), len(right))
	left = padPane(left, leftWidth, rows)
	right = padPane(right, rightWidth, rows)
	return welcomeFrame(welcomeTitle(version), left, right, rightWidth, width)
}

func compactWelcome(width int, model, workspace, branch, version, status string) []string {
	lines := []string{titleStyle.Render("Buddy"), mutedStyle.Render("Careful with your code. Clear about my work.")}
	if model != "" {
		lines = append(lines, mutedStyle.Render(ansi.Truncate(model, width, "…")))
	}
	lines = append(lines, mutedStyle.Render(ansi.Truncate(workspace, width, "…")))
	if branch = cleanText(strings.TrimSpace(branch)); branch != "" {
		lines = append(lines, mutedStyle.Render("on "+ansi.Truncate(branch, max(1, width-3), "…")))
	}
	lines = append(lines, mutedStyle.Render("Version "+version), runtimeStatus(status))
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], width, "…")
	}
	return lines
}

func welcomeTitle(version string) string {
	return titleStyle.Render("Buddy") + " " + mutedStyle.Render("v"+version)
}

func runtimeStatus(status string) string {
	if status == "Needs attention" {
		return lipgloss.NewStyle().Foreground(ThemeColor("#B42318", "#F28B82")).Render("● " + status)
	}
	return lipgloss.NewStyle().Foreground(ThemeColor("#387E61", "#78B99A")).Render("● " + status)
}

func accentStyle() lipgloss.Style {
	return lipgloss.NewStyle().Bold(true).Foreground(ThemeColor("#A94721", "#EFA276"))
}

func accentRule(width int) string {
	return lipgloss.NewStyle().Foreground(ThemeColor("#A94721", "#EFA276")).Render(strings.Repeat("─", max(1, width)))
}

func padPane(lines []string, width, height int) []string {
	if len(lines) < height {
		lines = append(lines, make([]string, height-len(lines))...)
	}
	for i := range lines {
		lines[i] = lipgloss.NewStyle().Width(width).Render(ansi.Truncate(lines[i], width, "…"))
	}
	return lines
}

func welcomeFrame(title string, left, right []string, rightWidth, width int) []string {
	topText := "╭─ " + title + " "
	fill := max(0, width-ansi.StringWidth(topText)-1)
	rows := []string{accentStyle().Render(topText + strings.Repeat("─", fill) + "╮")}
	for i := range left {
		rows = append(rows,
			"│ "+left[i]+" │ "+right[i]+strings.Repeat(" ", max(0, rightWidth-ansi.StringWidth(right[i])))+" │",
		)
	}
	bottom := "╰" + strings.Repeat("─", max(0, width-2)) + "╯"
	rows = append(rows, accentStyle().Render(bottom))
	for i := range rows {
		rows[i] = ansi.Truncate(rows[i], width, "…")
	}
	return rows
}
