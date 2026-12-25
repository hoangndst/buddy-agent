package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// HelpModalState holds state for the 2-column keybinding and slash-command cheatsheet.
type HelpModalState struct {
	Open bool
}

// AskUserModalState holds state for an interactive multi/single-select question modal.
type AskUserModalState struct {
	Open        bool
	Question    string
	Options     []string
	MultiSelect bool
	Cursor      int
	Selected    map[int]bool
}

// OpenHelpModal opens the keybinding and slash-command cheatsheet modal.
func (m *Model) OpenHelpModal() {
	m.helpModal.Open = true
}

// CloseHelpModal closes the help modal.
func (m *Model) CloseHelpModal() {
	m.helpModal.Open = false
}

// HasHelpModal reports whether the help modal is currently open.
func (m *Model) HasHelpModal() bool {
	return m.helpModal.Open
}

// OpenAskUserModal opens an interactive question modal for single or multi-select answers.
func (m *Model) OpenAskUserModal(question string, options []string, multiSelect bool) {
	m.askUserModal = AskUserModalState{
		Open:        true,
		Question:    question,
		Options:     append([]string(nil), options...),
		MultiSelect: multiSelect,
		Selected:    make(map[int]bool),
	}
}

// CloseAskUserModal closes the AskUser modal.
func (m *Model) CloseAskUserModal() {
	m.askUserModal = AskUserModalState{}
}

// HasAskUserModal reports whether the AskUser modal is currently open.
func (m *Model) HasAskUserModal() bool {
	return m.askUserModal.Open
}

// HelpModalView renders a 2-column keybinding and slash-command cheatsheet.
func (m *Model) HelpModalView(width, height int) []string {
	if !m.helpModal.Open || height <= 0 {
		return nil
	}
	width = max(1, width)
	bindings := [][2]string{
		{"Enter", "Submit prompt"},
		{"Shift+Enter", "Insert newline"},
		{"Shift+Tab", "Cycle mode"},
		{"Tab", "Queue prompt (while running)"},
		{"Ctrl+R", "Reverse history search"},
		{"Ctrl+F", "Search transcript"},
		{"n / N", "Next / prev search match"},
		{"Alt+Up / Down", "Jump user turn"},
		{"Ctrl+X Ctrl+E", "Open external editor"},
		{"Ctrl+U / K / W", "Kill text to kill-ring"},
		{"Ctrl+Y", "Yank from kill-ring"},
		{"Ctrl+T", "Toggle reasoning blocks"},
		{"Ctrl+O", "Toggle tool activity groups"},
		{"Ctrl+G", "Open sessions picker"},
		{"F6", "Focus transcript"},
		{"?", "Toggle this help modal"},
	}
	commands := [][2]string{
		{"/help", "Show help"},
		{"/clear", "Clear transcript"},
		{"/copy", "Copy last response"},
		{"/diff", "Inspect working tree diff"},
		{"/model", "Choose active model"},
		{"/theme", "Choose color theme"},
		{"/mcp", "Inspect MCP servers"},
		{"/permissions", "Inspect permission rules"},
		{"/hooks", "Inspect hooks"},
		{"/rewind", "Rewind workspace checkpoint"},
		{"/sessions", "Browse conversations"},
		{"/compact", "Compact context"},
	}
	lines := []string{
		titleStyle.Render("Buddy Keyboard & Command Help"),
		"",
	}
	colWidth := max(24, (width-4)/2)
	maxRows := max(len(bindings), len(commands))
	for i := 0; i < maxRows; i++ {
		left := ""
		if i < len(bindings) {
			left = bindings[i][0] + "  " + mutedStyle.Render(bindings[i][1])
		}
		right := ""
		if i < len(commands) {
			right = commands[i][0] + "  " + mutedStyle.Render(commands[i][1])
		}
		if width >= 56 {
			left = padOrTruncate(left, colWidth)
			right = ansi.Truncate(right, max(1, width-colWidth-2), "…")
			lines = append(lines, left+"  "+right)
		} else {
			if left != "" {
				lines = append(lines, ansi.Truncate(left, width, "…"))
			}
			if right != "" {
				lines = append(lines, ansi.Truncate(right, width, "…"))
			}
		}
	}
	lines = append(lines, "", mutedStyle.Render("Esc / q / ? to close"))
	if len(lines) > height {
		lines = lines[:height]
	}
	return lines
}

func padOrTruncate(s string, width int) string {
	s = ansi.Truncate(s, width, "…")
	if pad := width - ansi.StringWidth(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

// AskUserModalView renders the active AskUser modal.
func (m *Model) AskUserModalView(width, height int) []string {
	a := &m.askUserModal
	if !a.Open || height <= 0 {
		return nil
	}
	width = max(1, width)
	lines := []string{titleStyle.Render(cleanText(a.Question)), ""}
	for i, opt := range a.Options {
		marker := "  "
		if i == a.Cursor {
			marker = "› "
		}
		prefix := ""
		if a.MultiSelect {
			if a.Selected[i] {
				prefix = "[x] "
			} else {
				prefix = "[ ] "
			}
		}
		row := marker + prefix + cleanText(opt)
		if width > 0 {
			row = ansi.Truncate(row, width, "…")
		}
		if i == a.Cursor {
			if pad := width - ansi.StringWidth(row); pad > 0 {
				row += strings.Repeat(" ", pad)
			}
			row = selectedOptionStyle.Render(row)
		}
		lines = append(lines, row)
	}
	hint := "↑/↓ select · Enter confirm · Esc cancel"
	if a.MultiSelect {
		hint = "↑/↓ select · Space toggle · Enter confirm · Esc cancel"
	}
	lines = append(lines, "", mutedStyle.Render(hint))
	if len(lines) > height {
		lines = lines[:height]
	}
	return lines
}

func (m *Model) updateHelpModalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "?", "enter":
		m.CloseHelpModal()
	}
	return m, nil
}

func (m *Model) updateAskUserModalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	a := &m.askUserModal
	switch msg.String() {
	case "up", "k":
		if a.Cursor > 0 {
			a.Cursor--
		}
	case "down", "j":
		if a.Cursor+1 < len(a.Options) {
			a.Cursor++
		}
	case "space", " ":
		if a.MultiSelect && a.Cursor >= 0 && a.Cursor < len(a.Options) {
			a.Selected[a.Cursor] = !a.Selected[a.Cursor]
		}
	case "enter":
		var chosen []string
		if a.MultiSelect {
			for i, opt := range a.Options {
				if a.Selected[i] {
					chosen = append(chosen, opt)
				}
			}
		} else if a.Cursor >= 0 && a.Cursor < len(a.Options) {
			chosen = []string{a.Options[a.Cursor]}
		}
		question := a.Question
		m.CloseAskUserModal()
		return m, EmitAction(Action{
			Kind:            ActionRespondAskUser,
			Prompt:          strings.Join(chosen, ", "),
			Ref:             question,
			SelectedOptions: chosen,
		})
	case "esc":
		question := a.Question
		m.CloseAskUserModal()
		return m, EmitAction(Action{
			Kind: ActionRespondAskUser,
			Ref:  question,
		})
	}
	return m, nil
}

// RewindModeChoices returns the standard choices for PickerRewindMode.
func RewindModeChoices() []Choice {
	return []Choice{
		{ID: "both", Label: "Code + Chat", Detail: "Restore workspace files and conversation history"},
		{ID: "code", Label: "Code only", Detail: "Restore workspace files and keep current chat"},
		{ID: "chat", Label: "Chat only", Detail: "Rewind conversation history and keep workspace files"},
	}
}
