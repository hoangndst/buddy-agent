package tui

import (
	"image/color"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func TestUserAndComposerStylesHaveSubtleBackgroundFill(t *testing.T) {
	if _, noColor := chatStyle.GetBackground().(lipgloss.NoColor); noColor {
		t.Fatal("user messages should have a background panel")
	}
	if composerStyle.GetBackground() == nil {
		t.Fatal("composer style should retain a distinct input background")
	}
}

func TestThemeColorAdaptsToBackground(t *testing.T) {
	t.Cleanup(resetTerminalBackground)
	resetTerminalBackground()
	t.Setenv("COLORFGBG", "0;15")
	light := ThemeColor("#111111", "#eeeeee")
	r, _, _, _ := light.RGBA()
	if r != 0x1111 {
		t.Fatalf("light terminal color red = %#x", r)
	}
	t.Setenv("COLORFGBG", "15;0")
	dark := ThemeColor("#111111", "#eeeeee")
	r, _, _, _ = dark.RGBA()
	if r != 0xeeee {
		t.Fatalf("dark terminal color red = %#x", r)
	}
}

func TestBackgroundColorMsgOverridesCOLORFGBG(t *testing.T) {
	t.Cleanup(resetTerminalBackground)
	t.Setenv("COLORFGBG", "15;0")
	m := NewModel(Header{})
	_, _ = m.Update(tea.BackgroundColorMsg{Color: color.White})
	if !isLightTerminal() {
		t.Fatal("expected light terminal after white BackgroundColorMsg")
	}
	_, _ = m.Update(tea.BackgroundColorMsg{Color: color.Black})
	if isLightTerminal() {
		t.Fatal("expected dark terminal after black BackgroundColorMsg")
	}
	if _, noColor := selectedActivityStyle.GetBackground().(lipgloss.NoColor); noColor {
		t.Fatal("selectedActivityStyle should have a theme background color")
	}
}
