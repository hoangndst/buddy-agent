package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// HelpModalState holds state for the 2-column keybinding and slash-command cheatsheet.
type HelpModalState struct {
	Open   bool
	Scroll int
}

// AskUserModalState holds state for an interactive multi/single-select question modal.
type AskUserModalState struct {
	Open        bool
	Question    string
	Options     []string
	MultiSelect bool
	Cursor      int
	Scroll      int
	Selected    map[int]bool
	OtherActive bool
	OtherInput  string
	lastAvail   int
}

const askUserOtherLabel = "Other (type custom answer)"

// OpenHelpModal opens the keybinding and slash-command cheatsheet modal.
func (m *Model) OpenHelpModal() {
	m.helpModal.Open = true
	m.helpModal.Scroll = 0
}

// CloseHelpModal closes the help modal.
func (m *Model) CloseHelpModal() {
	m.helpModal.Open = false
	m.helpModal.Scroll = 0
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
		{"/copy", "Copy full transcript"},
		{"/copy-last", "Copy last response"},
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
	header := []string{
		titleStyle.Render("Buddy Keyboard & Command Help"),
		"",
	}
	var body []string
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
			body = append(body, left+"  "+right)
		} else {
			if left != "" {
				body = append(body, ansi.Truncate(left, width, "…"))
			}
			if right != "" {
				body = append(body, ansi.Truncate(right, width, "…"))
			}
		}
	}
	footer := []string{"", mutedStyle.Render("↑/↓/PgUp/PgDn scroll · Esc / q / ? to close")}
	if height <= len(header) {
		return header[:height]
	}
	if height <= len(header)+len(footer) {
		return append(header, footer[len(footer)-1])[:height]
	}
	avail := height - len(header) - len(footer)
	maxScroll := max(0, len(body)-avail)
	m.helpModal.Scroll = max(0, min(m.helpModal.Scroll, maxScroll))
	start := m.helpModal.Scroll
	end := min(len(body), start+avail)
	lines := make([]string, 0, len(header)+end-start+len(footer))
	lines = append(lines, header...)
	lines = append(lines, body[start:end]...)
	lines = append(lines, footer...)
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
	header := []string{titleStyle.Render(cleanText(a.Question)), ""}
	var body []string
	totalOpts := len(a.Options) + 1
	for i := 0; i < totalOpts; i++ {
		marker := "  "
		if i == a.Cursor {
			marker = "› "
		}
		var row string
		if i == len(a.Options) {
			if a.OtherActive {
				prefix := marker + "Other: "
				availInput := max(1, width-ansi.StringWidth(prefix)-1) // reserve 1 col for cursor block
				shown := strings.ReplaceAll(cleanText(a.OtherInput), "\n", " ")
				if w := ansi.StringWidth(shown); w > availInput {
					shown = ansi.Cut(shown, w-availInput, w)
				}
				row = prefix + shown + "▌"
			} else {
				row = marker + askUserOtherLabel
			}
		} else {
			opt := a.Options[i]
			prefix := ""
			if a.MultiSelect {
				if a.Selected[i] {
					prefix = "[x] "
				} else {
					prefix = "[ ] "
				}
			}
			row = marker + prefix + cleanText(opt)
		}
		if width > 0 {
			row = ansi.Truncate(row, width, "…")
		}
		if i == a.Cursor {
			if pad := width - ansi.StringWidth(row); pad > 0 {
				row += strings.Repeat(" ", pad)
			}
			row = selectedOptionStyle.Render(row)
		}
		body = append(body, row)
	}
	hint := "↑/↓ select · PgUp/PgDn scroll · Enter confirm · Esc cancel"
	if a.OtherActive {
		hint = "Type custom answer · Enter confirm · Esc back"
	} else if a.MultiSelect {
		hint = "↑/↓ select · Space toggle · PgUp/PgDn scroll · Enter confirm · Esc cancel"
	}
	footer := []string{"", mutedStyle.Render(hint)}
	if height <= len(header) {
		return header[:height]
	}
	if height <= len(header)+len(footer) {
		return append(header, footer[len(footer)-1])[:height]
	}
	avail := height - len(header) - len(footer)
	a.lastAvail = avail
	maxScroll := max(0, len(body)-avail)
	if a.Cursor < a.Scroll {
		a.Scroll = a.Cursor
	}
	if a.Cursor >= a.Scroll+avail {
		a.Scroll = a.Cursor - avail + 1
	}
	a.Scroll = max(0, min(a.Scroll, maxScroll))
	end := min(len(body), a.Scroll+avail)
	lines := make([]string, 0, len(header)+end-a.Scroll+len(footer))
	lines = append(lines, header...)
	lines = append(lines, body[a.Scroll:end]...)
	lines = append(lines, footer...)
	return lines
}

func (m *Model) updateHelpModalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		m.helpModal.Scroll = max(0, m.helpModal.Scroll-1)
	case "down", "j":
		m.helpModal.Scroll++
	case "pgup":
		m.helpModal.Scroll = max(0, m.helpModal.Scroll-max(1, m.Height/2))
	case "pgdown":
		m.helpModal.Scroll += max(1, m.Height/2)
	case "esc", "q", "?", "enter":
		m.CloseHelpModal()
	}
	return m, nil
}

func (m *Model) updateAskUserModalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	a := &m.askUserModal
	if a.OtherActive {
		switch msg.String() {
		case "esc":
			a.OtherActive = false
			return m, nil
		case "backspace":
			if r := []rune(a.OtherInput); len(r) > 0 {
				a.OtherInput = string(r[:len(r)-1])
			}
			return m, nil
		case "enter":
			custom := strings.TrimSpace(a.OtherInput)
			question := a.Question
			var chosen []string
			if custom != "" {
				chosen = []string{custom}
			}
			m.CloseAskUserModal()
			return m, EmitAction(Action{
				Kind:            ActionRespondAskUser,
				Prompt:          custom,
				Ref:             question,
				SelectedOptions: chosen,
				Canceled:        false,
			})
		case "space", " ":
			a.OtherInput += " "
			return m, nil
		default:
			if msg.Text != "" && (msg.Mod == 0 || msg.Mod == tea.ModShift) {
				a.OtherInput += msg.Text
			}
			return m, nil
		}
	}
	totalOpts := len(a.Options) + 1
	availStep := a.lastAvail
	if availStep <= 0 {
		availStep = max(1, m.Height-len(m.screenContentHeader())-4)
	}
	switch msg.String() {
	case "up", "k":
		if a.Cursor > 0 {
			a.Cursor--
		}
	case "down", "j":
		if a.Cursor+1 < totalOpts {
			a.Cursor++
		}
	case "pgup":
		a.Cursor = max(0, a.Cursor-availStep)
		a.Scroll = max(0, a.Scroll-availStep)
	case "pgdown":
		a.Cursor = min(totalOpts-1, a.Cursor+availStep)
		a.Scroll += availStep
	case "space", " ":
		if a.MultiSelect && a.Cursor >= 0 && a.Cursor < len(a.Options) {
			a.Selected[a.Cursor] = !a.Selected[a.Cursor]
		}
	case "enter":
		if a.Cursor == len(a.Options) {
			a.OtherActive = true
			return m, nil
		}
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
			Canceled:        false,
		})
	case "esc":
		question := a.Question
		m.CloseAskUserModal()
		return m, EmitAction(Action{
			Kind:     ActionRespondAskUser,
			Ref:      question,
			Canceled: true,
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
