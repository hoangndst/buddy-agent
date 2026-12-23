package tui

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// ApprovalRequest is the protocol-neutral content presented for a tool approval.
type ApprovalRequest struct {
	Tool, TurnID, ArgumentsJSON string
	AllowSession                bool
	Generation                  uint64
}

// ApprovalDecision is the user's selected approval action.
type ApprovalDecision uint8

const (
	// ApprovalAllowOnce approves only the pending tool invocation.
	ApprovalAllowOnce ApprovalDecision = iota
	// ApprovalAllowSession approves eligible invocations for the session.
	ApprovalAllowSession
	// ApprovalDeny rejects the pending tool invocation.
	ApprovalDeny
)

// ApprovalChoice carries the user intent back to the command adapter.
type ApprovalChoice struct {
	Decision            ApprovalDecision
	EditedArgumentsJSON string
}

// ApprovalModal owns the terminal editor and presentation state for approvals.
type ApprovalModal struct {
	editing bool
	Editor  textarea.Model
	err     string
	width   int
	height  int
}

// NewApprovalModal creates the JSON argument editor for a pending request.
func NewApprovalModal(argumentsJSON string, width, height int) *ApprovalModal {
	editor := textarea.New()
	editor.ShowLineNumbers = false
	editor.SetValue(argumentsJSON)
	editor.SetWidth(approvalEditorWidth(width))
	editor.SetHeight(max(1, min(8, height/8)))
	editor.Prompt = ""
	editor.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter"), key.WithHelp("shift+enter", "new line"))
	return &ApprovalModal{Editor: editor, width: width, height: height}
}

// Resize updates the editor to the new terminal dimensions.
func (m *ApprovalModal) Resize(width, height int) {
	m.width, m.height = width, height
	m.Editor.SetWidth(approvalEditorWidth(width))
	m.Editor.SetHeight(max(1, min(8, height/8)))
}

// Editing reports whether the JSON editor currently has focus.
func (m *ApprovalModal) Editing() bool { return m.editing }

// Error reports the current JSON editor validation message.
func (m *ApprovalModal) Error() string { return m.err }

// UpdateEditor applies a paste or other non-key editor message.
func (m *ApprovalModal) UpdateEditor(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	m.Editor, cmd = m.Editor.Update(msg)
	return cmd
}

// HandleKey reduces an approval key into a UI-neutral choice or editor update.
func (m *ApprovalModal) HandleKey(msg tea.KeyPressMsg, request ApprovalRequest) (*ApprovalChoice, bool, tea.Cmd) {
	if m.editing {
		if !m.editSurfaceVisible() {
			if msg.String() == "esc" {
				m.editing = false
				m.err = ""
			}
			return nil, false, nil
		}
		switch msg.String() {
		case "esc":
			m.editing = false
			m.err = ""
			return nil, false, nil
		case "enter":
			var args map[string]any
			if err := json.Unmarshal([]byte(m.Editor.Value()), &args); err != nil || args == nil {
				m.err = "Arguments must be a JSON object."
				return nil, false, nil
			}
			return &ApprovalChoice{Decision: ApprovalAllowOnce, EditedArgumentsJSON: m.Editor.Value()}, true, nil
		default:
			var cmd tea.Cmd
			m.Editor, cmd = m.Editor.Update(msg)
			m.err = ""
			return nil, false, cmd
		}
	}
	if !m.editSurfaceVisible() {
		switch msg.String() {
		case "3", "n", "d":
			return &ApprovalChoice{Decision: ApprovalDeny}, true, nil
		}
		return nil, false, nil
	}
	switch strings.ToLower(msg.String()) {
	case "1", "y", "a":
		return &ApprovalChoice{Decision: ApprovalAllowOnce}, true, nil
	case "2":
		if request.AllowSession {
			return &ApprovalChoice{Decision: ApprovalAllowSession}, true, nil
		}
	case "3", "n", "d":
		return &ApprovalChoice{Decision: ApprovalDeny}, true, nil
	case "4":
		m.editing = true
		cmd := m.Editor.Focus()
		m.err = ""
		return nil, false, cmd
	}
	return nil, false, nil
}

// ActionRow renders all approval actions when they fit, or a resize hint.
func (m *ApprovalModal) ActionRow(request ApprovalRequest, width int) string {
	if m.editing {
		return ansi.Truncate("Enter allow once · Esc back", width, "…")
	}
	if !m.editSurfaceVisible() {
		return resizeActions(width)
	}
	full := fullApprovalActions(request)
	if lipgloss.Width(full) <= width {
		return full
	}
	compact := compactApprovalActions(request)
	if lipgloss.Width(compact) <= width {
		return compact
	}
	if width <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color("#D6A23D")).Render(ansi.Truncate("Resize terminal to decide", width, "…"))
}

// View renders the approval card within the given terminal rectangle.
func (m *ApprovalModal) View(request ApprovalRequest, width, height int) string {
	width, height = max(1, width), max(1, height)
	if m.editing && (width < 20 || height < 6) {
		return ansi.Truncate("Resize to edit · Esc cancels", width, "…")
	}
	if width < 20 || height < 6 {
		if height == 1 {
			return resizeActions(width)
		}
		return ansi.Truncate(approvalPreview(request), width, "…") + "\n" + resizeActions(width)
	}
	bordered := width >= 55 && height >= 8
	inner := width
	if bordered {
		inner = min(width, 76) - 4
	}
	rows := []string{ansi.Truncate("Approve "+safeLine(request.Tool)+" · "+safeLine(request.TurnID), inner, "…")}
	if m.editing {
		rows = append(rows, ansi.Truncate("Edit JSON · Enter allow once · Shift+Enter newline · Esc back", inner, "…"))
		m.Editor.SetHeight(max(1, min(m.Editor.Height(), height-5)))
		rows = append(rows, m.Editor.View())
		if m.err != "" {
			rows = append(rows, ansi.Truncate(m.err, inner, "…"))
		}
	} else {
		preview := approvalPreview(request)
		rows = append(rows, ansi.Truncate(preview, inner, "…"))
		if lipgloss.Width(preview) > inner {
			rows = append(rows, "… press 4 to inspect")
		}
		if request.AllowSession {
			scope := "2 this read tool on any path this session"
			if request.Tool == "bash" {
				scope = "2 same command this session"
			}
			rows = append(rows, ansi.Wrap(scope, inner, ""))
		}
		rows = append(rows, m.ActionRow(request, inner))
	}
	content := strings.Join(rows, "\n")
	if !bordered {
		return content
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("#D6A23D")).Padding(0, 1).Width(inner + 4).Render(content)
}

func resizeActions(width int) string {
	return ansi.Truncate("3 Deny · Resize to inspect", width, "…")
}

func safeLine(value string) string {
	if strings.IndexFunc(value, func(r rune) bool { return !strconv.IsPrint(r) }) >= 0 {
		return strconv.Quote(value)
	}
	return value
}

func approvalPreview(request ApprovalRequest) string {
	raw := []byte(request.ArgumentsJSON)
	var args map[string]any
	if request.Tool == "bash" && json.Unmarshal(raw, &args) == nil && len(args) == 1 {
		if command, ok := args["command"].(string); ok && command != "" {
			return "$ " + safeLine(command)
		}
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) == nil {
		return safeLine(compact.String())
	}
	return safeLine(request.ArgumentsJSON)
}

func (m *ApprovalModal) editSurfaceVisible() bool {
	modalHeight := min(max(2, m.height/2), max(2, m.height))
	return m.width >= 20 && modalHeight >= 6
}

func fullApprovalActions(request ApprovalRequest) string {
	actions := []string{"1 Allow once"}
	if request.AllowSession {
		actions = append(actions, "2 Allow session")
	}
	actions = append(actions, "3 Deny", "4 Edit")
	return strings.Join(actions, "  ")
}

func compactApprovalActions(request ApprovalRequest) string {
	actions := []string{"1"}
	if request.AllowSession {
		actions = append(actions, "2")
	}
	actions = append(actions, "3", "4")
	return strings.Join(actions, " ")
}

func approvalEditorWidth(width int) int { return max(1, min(68, width-8)) }
