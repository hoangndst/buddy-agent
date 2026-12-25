package tui

import (
	"bytes"
	"encoding/json"
	"slices"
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
	SuggestedPattern            string
	Generation                  uint64
}

// ApprovalDecision is the user's selected approval action.
type ApprovalDecision uint8

const (
	// ApprovalAllowOnce approves only the pending tool invocation.
	ApprovalAllowOnce ApprovalDecision = iota
	// ApprovalAllowSession approves eligible invocations for the session.
	ApprovalAllowSession
	// ApprovalAllowWorkspace persists an allow rule for the workspace.
	ApprovalAllowWorkspace
	// ApprovalDeny rejects the pending tool invocation.
	ApprovalDeny
)

// ApprovalChoice carries the user intent back to the command adapter.
type ApprovalChoice struct {
	Decision            ApprovalDecision
	EditedArgumentsJSON string
	CommandPattern      string
	SaveLocalRule       bool
}

// ApprovalModal owns the terminal editor and presentation state for approvals.
type ApprovalModal struct {
	editing  bool
	selected int
	Editor   textarea.Model
	err      string
	width    int
	height   int
}

// NewApprovalModal creates the JSON argument editor for a pending request.
func NewApprovalModal(argumentsJSON string, width, height int) *ApprovalModal {
	editor := textarea.New()
	editor.ShowLineNumbers = false
	editor.SetValue(argumentsJSON)
	editor.SetWidth(approvalEditorWidth(width))
	editor.SetHeight(max(1, min(8, height/8)))
	editor.Prompt = ""
	editor.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"), key.WithHelp("shift+enter/alt+enter/ctrl+j", "new line"))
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
	choices := approvalChoices(request)
	if msg.String() == "up" || msg.String() == "k" {
		m.selected = (m.selected + len(choices) - 1) % len(choices)
		return nil, false, nil
	}
	if msg.String() == "down" || msg.String() == "j" {
		m.selected = (m.selected + 1) % len(choices)
		return nil, false, nil
	}
	if msg.String() == "esc" {
		return &ApprovalChoice{Decision: ApprovalDeny}, true, nil
	}
	key := strings.ToLower(msg.String())
	for i, choice := range choices {
		selected := key == "enter" && i == m.selected
		if !selected && !slices.Contains(strings.Fields(choice.keys), key) {
			continue
		}
		if choice.edit {
			m.editing = true
			m.err = ""
			return nil, false, m.Editor.Focus()
		}
		return &ApprovalChoice{
			Decision:       choice.decision,
			CommandPattern: choice.commandPattern,
			SaveLocalRule:  choice.saveLocalRule,
		}, true, nil
	}
	return nil, false, nil
}

type approvalOption struct {
	keys, label, detail string
	decision            ApprovalDecision
	edit                bool
	commandPattern      string
	saveLocalRule       bool
}

func approvalChoices(request ApprovalRequest) []approvalOption {
	choices := []approvalOption{{keys: "1 y a", label: "Allow once", detail: "Approve only this request", decision: ApprovalAllowOnce}}
	if request.AllowSession {
		if request.Tool == "bash" && strings.TrimSpace(request.SuggestedPattern) != "" {
			pat := strings.TrimSpace(request.SuggestedPattern)
			choices = append(choices, approvalOption{
				keys:           "2",
				label:          "Allow '" + pat + "' for session",
				detail:         "Matching commands this session",
				decision:       ApprovalAllowSession,
				commandPattern: pat,
			})
		} else {
			scope := "This read tool on any path this session"
			if request.Tool == "bash" {
				scope = "Same command this session"
			}
			choices = append(choices, approvalOption{keys: "2", label: "Allow for session", detail: scope, decision: ApprovalAllowSession})
		}
	}
	choices = append(choices,
		approvalOption{keys: "3 n d", label: "Deny", detail: "Skip this request", decision: ApprovalDeny},
		approvalOption{keys: "4", label: "Edit arguments", detail: "Inspect or change the request before approving", edit: true},
	)
	if request.AllowSession && request.Tool == "bash" && strings.TrimSpace(request.SuggestedPattern) != "" {
		pat := strings.TrimSpace(request.SuggestedPattern)
		choices = append(choices, approvalOption{
			keys:           "5",
			label:          "Always allow '" + pat + "'",
			detail:         "Save rule to .buddy/permissions.local.json",
			decision:       ApprovalAllowWorkspace,
			commandPattern: pat,
			saveLocalRule:  true,
		})
	}
	return choices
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
	return lipgloss.NewStyle().Foreground(pairColor(currentTheme().ToolRunning)).Render(ansi.Truncate("Resize terminal to decide", width, "…"))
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
	t := currentTheme()
	panel := lipgloss.NewStyle().Foreground(pairColor(t.Text)).Width(width)
	title := "Allow " + safeLine(request.Tool) + "?"
	if request.Tool == "bash" {
		title = "Would you like to run this command?"
	}
	row := func(text string, style lipgloss.Style) string {
		return style.Render(ansi.Truncate("  "+text, width, "…"))
	}
	if m.editing {
		m.Editor.SetHeight(max(1, min(8, height-4)))
		rows := []string{row("Edit arguments", panel.Bold(true)), panel.Render(m.Editor.View())}
		if m.err != "" {
			rows = append(rows, row(m.err, panel.Foreground(accentColor)))
		}
		return strings.Join(append(rows, mutedStyle.Render(ansi.Truncate("  Enter allow once · Shift+Enter newline · Esc back", width, "…"))), "\n")
	}
	choices := approvalChoices(request)
	extra := height - 2 - len(choices)
	hint := extra > 0
	if hint {
		extra--
	}
	rows := []string{}
	blank := panel.Render(" ")
	if extra >= 3 {
		rows = append(rows, blank)
		extra--
	}
	rows = append(rows, row(title, panel.Bold(true)))
	preview := approvalPreview(request)
	if isDiffTool(request.Tool) {
		if diff := synthesizeToolDiff(request.Tool, request.ArgumentsJSON); diff != "" && extra > 1 {
			diffLines := strings.Split(diff, "\n")
			maxLines := min(maxDiffPreviewLines, extra)
			truncated := len(diffLines) > maxLines
			if truncated && maxLines > 1 {
				maxLines--
			}
			limit := min(len(diffLines), maxLines)
			diffFile := approvalDiffFilename(request.ArgumentsJSON, diffLines)
			rows = append(rows, row(preview, panel))
			for _, line := range diffLines[:limit] {
				clean := safeLine(line)
				styled := "  " + styleDiffLineForFile(diffFile, clean, 0, max(1, width-2))
				rows = append(rows, styled)
				extra--
			}
			if truncated && extra > 0 {
				rows = append(rows, mutedStyle.Render(ansi.Truncate("  … press 4 to inspect full diff", width, "…")))
				extra--
			}
		} else if lipgloss.Width(preview) > width-2 && extra > 0 {
			rows = append(rows, row(preview, panel), row("… press 4 to inspect", panel.Bold(true)))
			extra--
		} else {
			rows = append(rows, panel.Render(ansi.Truncate("  "+preview, width, "… [4 inspect]")))
		}
	} else if lipgloss.Width(preview) > width-2 && extra > 0 {
		rows = append(rows, row(preview, panel), row("… press 4 to inspect", panel.Bold(true)))
		extra--
	} else {
		rows = append(rows, panel.Render(ansi.Truncate("  "+preview, width, "… [4 inspect]")))
	}
	if extra > 0 {
		rows = append(rows, blank)
		extra--
	}
	for i, choice := range choices {
		marker := "  "
		style := panel
		if i == m.selected {
			marker = "› "
			style = selectedOptionStyle.Width(width).Bold(true)
		}
		label := choice.label
		detail := choice.detail
		if width < 24+lipgloss.Width(detail) {
			if choice.decision == ApprovalAllowWorkspace {
				label = "Always allow"
			} else if choice.decision == ApprovalAllowSession {
				label = "Any path (sess)"
				if request.Tool == "bash" {
					label = "Same cmd (sess)"
				}
				if width >= 5+lipgloss.Width(detail) {
					label = detail
				}
			}
			detail = ""
		}
		line := marker + choice.keys[:1] + ". " + label
		if detail != "" {
			pad := max(2, 24-lipgloss.Width(line))
			line += strings.Repeat(" ", pad)
			if i != m.selected {
				detail = chatStyle.Foreground(pairColor(t.Muted)).Render(detail)
			}
			line += detail
		}
		rows = append(rows, style.Render(ansi.Truncate(line, width, "…")))
	}
	if extra > 0 {
		rows = append(rows, blank)
	}
	if hint {
		rows = append(rows, mutedStyle.Render(ansi.Truncate("  Enter select · Esc deny", width, "…")))
	}
	return strings.Join(rows, "\n")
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

func hasWorkspaceApprovalOption(request ApprovalRequest) bool {
	return request.AllowSession && request.Tool == "bash" && strings.TrimSpace(request.SuggestedPattern) != ""
}

func fullApprovalActions(request ApprovalRequest) string {
	actions := []string{"1 Allow once"}
	if request.AllowSession {
		actions = append(actions, "2 Allow session")
	}
	actions = append(actions, "3 Deny", "4 Edit")
	if hasWorkspaceApprovalOption(request) {
		actions = append(actions, "5 Always allow")
	}
	return strings.Join(actions, "  ")
}

func compactApprovalActions(request ApprovalRequest) string {
	actions := []string{"1"}
	if request.AllowSession {
		actions = append(actions, "2")
	}
	actions = append(actions, "3", "4")
	if hasWorkspaceApprovalOption(request) {
		actions = append(actions, "5")
	}
	return strings.Join(actions, " ")
}

func approvalEditorWidth(width int) int { return max(1, min(68, width-8)) }

func approvalDiffFilename(argumentsJSON string, diffLines []string) string {
	var args map[string]any
	if json.Unmarshal([]byte(argumentsJSON), &args) == nil && args != nil {
		if path := firstStringArg(args, "path", "file_path", "file"); path != "" {
			return path
		}
	}
	for _, line := range diffLines {
		if strings.HasPrefix(line, "+++ b/") {
			return strings.TrimPrefix(line, "+++ b/")
		}
		if strings.HasPrefix(line, "--- a/") {
			return strings.TrimPrefix(line, "--- a/")
		}
	}
	return ""
}
