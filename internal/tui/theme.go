package tui

import (
	"image/color"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"charm.land/lipgloss/v2"
)

var terminalBgOverride atomic.Int32 // 0=unset, 1=dark, 2=light

// SetTerminalDarkBackground records a runtime OSC 11 background polarity update.
func SetTerminalDarkBackground(dark bool) {
	if dark {
		terminalBgOverride.Store(1)
	} else {
		terminalBgOverride.Store(2)
	}
	refreshThemeStyles()
}

func resetTerminalBackground() {
	terminalBgOverride.Store(0)
	refreshThemeStyles()
}

// ThemeColor selects a foreground or accent color for detected light/dark terminals.
func ThemeColor(light, dark string) color.Color {
	if isLightTerminal() {
		return lipgloss.Color(light)
	}
	return lipgloss.Color(dark)
}

func isLightTerminal() bool {
	switch terminalBgOverride.Load() {
	case 1:
		return false
	case 2:
		return true
	}
	background := os.Getenv("COLORFGBG")
	if background == "" {
		return false
	}
	value, err := strconv.Atoi(background[strings.LastIndex(background, ";")+1:])
	return err == nil && value > 7
}

var (
	accentColor           color.Color
	titleStyle            lipgloss.Style
	selectedOptionStyle   lipgloss.Style
	mutedStyle            lipgloss.Style
	chatBackground        color.Color
	chatStyle             lipgloss.Style
	composerStyle         lipgloss.Style
	buddyMarkStyle        lipgloss.Style
	toolStyle             lipgloss.Style
	toolRunning           lipgloss.Style
	toolSucceeded         lipgloss.Style
	toolFailed            lipgloss.Style
	selectedActivityStyle lipgloss.Style
	thoughtStyle          lipgloss.Style
)

func init() {
	refreshThemeStyles()
}

func refreshThemeStyles() {
	accentColor = ThemeColor("#A94721", "#EFA276")
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(accentColor)
	selectedOptionStyle = lipgloss.NewStyle().Background(accentColor).Foreground(ThemeColor("#FFFFFF", "#21170F"))
	mutedStyle = lipgloss.NewStyle().Foreground(ThemeColor("#62656D", "#9297A3"))
	chatBackground = ThemeColor("#EEF1F5", "#313438")
	// User turns use a quiet full-width panel so prompts are easy to distinguish from Buddy's replies.
	chatStyle = lipgloss.NewStyle().Foreground(ThemeColor("#24282F", "#D4D7DD")).Background(chatBackground)
	composerStyle = lipgloss.NewStyle().Foreground(ThemeColor("#24282F", "#D4D7DD")).Background(chatBackground)
	buddyMarkStyle = lipgloss.NewStyle().Bold(true).Foreground(accentColor)
	toolStyle = lipgloss.NewStyle().Foreground(ThemeColor("#555963", "#B8B8B8"))
	toolRunning = lipgloss.NewStyle().Bold(true).Foreground(ThemeColor("#946100", "#EFC36E"))
	toolSucceeded = lipgloss.NewStyle().Bold(true).Foreground(ThemeColor("#23744D", "#78C79D"))
	toolFailed = lipgloss.NewStyle().Bold(true).Foreground(ThemeColor("#B42336", "#FF8088"))
	selectedActivityStyle = lipgloss.NewStyle().Background(ThemeColor("#DCE2EA", "#30343b"))
	thoughtStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#929292")).Italic(true)
	inspectionErrorStyle = lipgloss.NewStyle().Foreground(ThemeColor("#B42318", "#F07B72"))
}
