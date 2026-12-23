package tui

import (
	"image/color"
	"os"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
)

// ThemeColor selects a foreground or accent color for detected light/dark terminals.
func ThemeColor(light, dark string) color.Color {
	if isLightTerminal() {
		return lipgloss.Color(light)
	}
	return lipgloss.Color(dark)
}

func isLightTerminal() bool {
	background := os.Getenv("COLORFGBG")
	if background == "" {
		return false
	}
	value, err := strconv.Atoi(background[strings.LastIndex(background, ";")+1:])
	return err == nil && value > 7
}

var (
	accentColor         = ThemeColor("#A94721", "#EFA276")
	titleStyle          = lipgloss.NewStyle().Bold(true).Foreground(accentColor)
	selectedOptionStyle = lipgloss.NewStyle().Background(accentColor).Foreground(ThemeColor("#FFFFFF", "#21170F"))
	mutedStyle          = lipgloss.NewStyle().Foreground(ThemeColor("#62656D", "#9297A3"))
	chatStyle           = lipgloss.NewStyle().Foreground(ThemeColor("#24282F", "#D4D7DD")).Background(ThemeColor("#EEF1F5", "#313438"))
	toolStyle           = lipgloss.NewStyle().Foreground(ThemeColor("#555963", "#B8B8B8"))
	thoughtStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("#929292")).Italic(true)
)
