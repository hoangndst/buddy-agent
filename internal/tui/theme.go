package tui

import (
	"image/color"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"charm.land/lipgloss/v2"
)

type colorPair struct {
	light string
	dark  string
}

func (p colorPair) Color() color.Color { return pairColor(p) }

// ThemePreset defines a complete named color skin with light and dark terminal values.
type ThemePreset struct {
	Name          string
	Description   string
	Accent        colorPair
	AccentText    colorPair
	Muted         colorPair
	Text          colorPair
	ChatBg        colorPair
	Placeholder   colorPair
	Tool          colorPair
	ToolRunning   colorPair
	ToolSucceeded colorPair
	ToolFailed    colorPair
	SelectedBg    colorPair
	Thought       colorPair
	InspectionErr colorPair
	Model         colorPair
	Dir           colorPair
	Info          colorPair
	DiffAdd       colorPair
	DiffDel       colorPair
	DiffHunk      colorPair
	Code          colorPair
}

var themeOrder = []string{"buddy", "tokyo-night", "catppuccin", "gruvbox", "mono"}

var themePresets = map[string]ThemePreset{
	"buddy": {
		Name:          "buddy",
		Description:   "Warm corgi-workbench orange (default)",
		Accent:        colorPair{"#A94721", "#EFA276"},
		AccentText:    colorPair{"#FFFFFF", "#21170F"},
		Muted:         colorPair{"#62656D", "#9297A3"},
		Text:          colorPair{"#24282F", "#D4D7DD"},
		ChatBg:        colorPair{"#EEF1F5", "#313438"},
		Placeholder:   colorPair{"#596675", "#AAB5C5"},
		Tool:          colorPair{"#555963", "#B8B8B8"},
		ToolRunning:   colorPair{"#946100", "#EFC36E"},
		ToolSucceeded: colorPair{"#23744D", "#78C79D"},
		ToolFailed:    colorPair{"#B42336", "#FF8088"},
		SelectedBg:    colorPair{"#DCE2EA", "#30343b"},
		Thought:       colorPair{"#929292", "#929292"},
		InspectionErr: colorPair{"#B42318", "#F07B72"},
		Model:         colorPair{"#785320", "#F5DEAF"},
		Dir:           colorPair{"#397237", "#A3DFA0"},
		Info:          colorPair{"#2366A2", "#91BFFF"},
		DiffAdd:       colorPair{"#23744D", "#78C79D"},
		DiffDel:       colorPair{"#B42336", "#FF8088"},
		DiffHunk:      colorPair{"#0E7490", "#67E8F9"},
		Code:          colorPair{"#226639", "#9BDCA5"},
	},
	"tokyo-night": {
		Name:          "tokyo-night",
		Description:   "Cool indigo and cyan night palette",
		Accent:        colorPair{"#2E7DE9", "#7AA2F7"},
		AccentText:    colorPair{"#FFFFFF", "#1A1B26"},
		Muted:         colorPair{"#6172B0", "#737AA2"},
		Text:          colorPair{"#3760BF", "#C0CAF5"},
		ChatBg:        colorPair{"#E1E2E7", "#24283B"},
		Placeholder:   colorPair{"#68709A", "#7982A9"},
		Tool:          colorPair{"#4E5D84", "#A9B1D6"},
		ToolRunning:   colorPair{"#8C6C3E", "#E0AF68"},
		ToolSucceeded: colorPair{"#587539", "#9ECE6A"},
		ToolFailed:    colorPair{"#F52A65", "#F7768E"},
		SelectedBg:    colorPair{"#D0D5E3", "#2F3549"},
		Thought:       colorPair{"#68709A", "#737AA2"},
		InspectionErr: colorPair{"#F52A65", "#F7768E"},
		Model:         colorPair{"#7847BD", "#BB9AF7"},
		Dir:           colorPair{"#118C74", "#73DACA"},
		Info:          colorPair{"#007197", "#7DCFFF"},
		DiffAdd:       colorPair{"#387068", "#9ECE6A"},
		DiffDel:       colorPair{"#C64343", "#F7768E"},
		DiffHunk:      colorPair{"#007197", "#7DCFFF"},
		Code:          colorPair{"#587539", "#9ECE6A"},
	},
	"catppuccin": {
		Name:          "catppuccin",
		Description:   "Soft pastel Mocha / Latte palette",
		Accent:        colorPair{"#8839EF", "#CBA6F7"},
		AccentText:    colorPair{"#FFFFFF", "#1E1E2E"},
		Muted:         colorPair{"#6C6F85", "#9399B2"},
		Text:          colorPair{"#4C4F69", "#CDD6F4"},
		ChatBg:        colorPair{"#E6E9EF", "#313244"},
		Placeholder:   colorPair{"#7C7F93", "#A6ADC8"},
		Tool:          colorPair{"#5C5F77", "#BAC2DE"},
		ToolRunning:   colorPair{"#DF8E1D", "#F9E2AF"},
		ToolSucceeded: colorPair{"#40A02B", "#A6E3A1"},
		ToolFailed:    colorPair{"#D20F39", "#F38BA8"},
		SelectedBg:    colorPair{"#CCD0DA", "#45475A"},
		Thought:       colorPair{"#7C7F93", "#9399B2"},
		InspectionErr: colorPair{"#D20F39", "#F38BA8"},
		Model:         colorPair{"#FE640B", "#FAB387"},
		Dir:           colorPair{"#179299", "#94E2D5"},
		Info:          colorPair{"#1E66F5", "#89B4FA"},
		DiffAdd:       colorPair{"#40A02B", "#A6E3A1"},
		DiffDel:       colorPair{"#D20F39", "#F38BA8"},
		DiffHunk:      colorPair{"#04A5E5", "#89DCEB"},
		Code:          colorPair{"#40A02B", "#A6E3A1"},
	},
	"gruvbox": {
		Name:          "gruvbox",
		Description:   "Retro earthy warm palette",
		Accent:        colorPair{"#AF3A03", "#FE8019"},
		AccentText:    colorPair{"#FBF1C7", "#282828"},
		Muted:         colorPair{"#665C54", "#A89984"},
		Text:          colorPair{"#3C3836", "#EBDBB2"},
		ChatBg:        colorPair{"#F2E5BC", "#3C3836"},
		Placeholder:   colorPair{"#7C6F64", "#928374"},
		Tool:          colorPair{"#504945", "#D5C4A1"},
		ToolRunning:   colorPair{"#B57614", "#FABD2F"},
		ToolSucceeded: colorPair{"#79740E", "#B8BB26"},
		ToolFailed:    colorPair{"#9D0006", "#FB4934"},
		SelectedBg:    colorPair{"#EBDBB2", "#504945"},
		Thought:       colorPair{"#7C6F64", "#928374"},
		InspectionErr: colorPair{"#9D0006", "#FB4934"},
		Model:         colorPair{"#B57614", "#FABD2F"},
		Dir:           colorPair{"#427B58", "#8EC07C"},
		Info:          colorPair{"#076678", "#83A598"},
		DiffAdd:       colorPair{"#79740E", "#B8BB26"},
		DiffDel:       colorPair{"#9D0006", "#FB4934"},
		DiffHunk:      colorPair{"#076678", "#83A598"},
		Code:          colorPair{"#79740E", "#B8BB26"},
	},
	"mono": {
		Name:          "mono",
		Description:   "High-contrast monochrome grayscale",
		Accent:        colorPair{"#111111", "#F5F5F5"},
		AccentText:    colorPair{"#FFFFFF", "#111111"},
		Muted:         colorPair{"#666666", "#999999"},
		Text:          colorPair{"#111111", "#E5E5E5"},
		ChatBg:        colorPair{"#EEEEEE", "#262626"},
		Placeholder:   colorPair{"#666666", "#888888"},
		Tool:          colorPair{"#444444", "#CCCCCC"},
		ToolRunning:   colorPair{"#222222", "#DDDDDD"},
		ToolSucceeded: colorPair{"#222222", "#DDDDDD"},
		ToolFailed:    colorPair{"#000000", "#FFFFFF"},
		SelectedBg:    colorPair{"#DDDDDD", "#3A3A3A"},
		Thought:       colorPair{"#666666", "#888888"},
		InspectionErr: colorPair{"#000000", "#FFFFFF"},
		Model:         colorPair{"#222222", "#E5E5E5"},
		Dir:           colorPair{"#444444", "#CCCCCC"},
		Info:          colorPair{"#333333", "#D4D4D4"},
		DiffAdd:       colorPair{"#111111", "#FFFFFF"},
		DiffDel:       colorPair{"#555555", "#AAAAAA"},
		DiffHunk:      colorPair{"#333333", "#CCCCCC"},
		Code:          colorPair{"#222222", "#DDDDDD"},
	},
}

var (
	terminalBgOverride atomic.Int32 // 0=unset, 1=dark, 2=light
	activeThemeMu      sync.RWMutex
	activeThemeName    = "buddy"
)

// ThemeNames returns the supported named themes in display order.
func ThemeNames() []string {
	out := make([]string, len(themeOrder))
	copy(out, themeOrder)
	return out
}

// ActiveTheme returns the currently active theme preset name.
func ActiveTheme() string {
	activeThemeMu.RLock()
	defer activeThemeMu.RUnlock()
	return activeThemeName
}

// ThemePresetByName returns the preset for name if it exists.
func ThemePresetByName(name string) (ThemePreset, bool) {
	p, ok := themePresets[strings.ToLower(strings.TrimSpace(name))]
	return p, ok
}

func currentTheme() ThemePreset {
	activeThemeMu.RLock()
	name := activeThemeName
	activeThemeMu.RUnlock()
	if p, ok := themePresets[name]; ok {
		return p
	}
	return themePresets["buddy"]
}

// SetTheme switches the active named theme preset and refreshes cached styles.
func SetTheme(name string) bool {
	key := strings.ToLower(strings.TrimSpace(name))
	if _, ok := themePresets[key]; !ok {
		return false
	}
	activeThemeMu.Lock()
	activeThemeName = key
	activeThemeMu.Unlock()
	refreshThemeStyles()
	return true
}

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
	activeThemeMu.Lock()
	activeThemeName = "buddy"
	activeThemeMu.Unlock()
	refreshThemeStyles()
}

// ThemeColor selects a foreground or accent color for detected light/dark terminals.
func ThemeColor(light, dark string) color.Color {
	if isLightTerminal() {
		return lipgloss.Color(light)
	}
	return lipgloss.Color(dark)
}

func pairColor(p colorPair) color.Color {
	return ThemeColor(p.light, p.dark)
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
	toolDirStyle          lipgloss.Style
	toolGutterStyle       lipgloss.Style
	selectedActivityStyle lipgloss.Style
	thoughtStyle          lipgloss.Style
)

func init() {
	refreshThemeStyles()
}

func refreshThemeStyles() {
	t := currentTheme()
	accentColor = pairColor(t.Accent)
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(accentColor)
	selectedOptionStyle = lipgloss.NewStyle().Background(accentColor).Foreground(pairColor(t.AccentText))
	mutedStyle = lipgloss.NewStyle().Foreground(pairColor(t.Muted))
	chatBackground = pairColor(t.ChatBg)
	// User turns use a quiet full-width panel so prompts are easy to distinguish from Buddy's replies.
	chatStyle = lipgloss.NewStyle().Foreground(pairColor(t.Text)).Background(chatBackground)
	composerStyle = lipgloss.NewStyle().Foreground(pairColor(t.Text)).Background(chatBackground)
	buddyMarkStyle = lipgloss.NewStyle().Bold(true).Foreground(accentColor)
	toolStyle = lipgloss.NewStyle().Foreground(pairColor(t.Tool))
	toolRunning = lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.ToolRunning))
	toolSucceeded = lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.ToolSucceeded))
	toolFailed = lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.ToolFailed))
	toolDirStyle = lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.Dir))
	toolGutterStyle = lipgloss.NewStyle().Foreground(pairColor(t.Muted))
	selectedActivityStyle = lipgloss.NewStyle().Background(pairColor(t.SelectedBg))
	thoughtStyle = lipgloss.NewStyle().Foreground(pairColor(t.Thought)).Italic(true)
	inspectionErrorStyle = lipgloss.NewStyle().Foreground(pairColor(t.InspectionErr))
}
