package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tui"
)

func (m *conversationTUI) modeLabel() string {
	switch {
	case m.planMode:
		return "plan"
	case m.acceptEdits:
		return "accept-edits"
	default:
		return ""
	}
}

func (m *conversationTUI) cycleMode() tea.Cmd {
	var nextPlan, nextAccept bool
	var label string
	switch {
	case !m.planMode && !m.acceptEdits:
		nextAccept = true
		label = "Mode: accept-edits"
	case m.acceptEdits:
		nextPlan = true
		label = "Mode: plan (read-only)"
	default:
		label = "Mode: normal"
	}
	m.planMode = nextPlan
	m.acceptEdits = nextAccept
	m.noticeText = label
	if m.conversation != "" {
		if setter, ok := m.client.(conversationConfigSetter); ok {
			convID := m.conversation
			plan := nextPlan
			return func() tea.Msg {
				res, err := setter.SetConversationConfig(protocol.ConversationSetConfigParams{
					ConversationID: convID,
					PlanMode:       &plan,
				})
				return conversationConfigUpdatedMsg{result: res, kind: "plan", err: err}
			}
		}
	}
	return nil
}

func (m *conversationTUI) openPromptInEditor() tea.Cmd {
	editor := strings.TrimSpace(os.Getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if editor == "" {
		editor = "vi"
	}
	tmp, err := os.CreateTemp("", "buddy-prompt-*.md")
	if err != nil {
		m.errorText = "Create temp prompt file failed: " + err.Error()
		return nil
	}
	path := tmp.Name()
	if _, err := tmp.WriteString(m.ui.Composer.Editor.Value()); err != nil {
		_ = tmp.Close()
		_ = os.Remove(path)
		m.errorText = "Write temp prompt file failed: " + err.Error()
		return nil
	}
	_ = tmp.Close()

	parts := strings.Fields(editor)
	if len(parts) == 0 {
		_ = os.Remove(path)
		m.errorText = "Invalid EDITOR configuration."
		return nil
	}
	args := append(parts[1:], path)
	cmd := exec.Command(parts[0], args...)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return editorFinishedMsg{path: path, err: err}
	})
}

func (m *conversationTUI) openThemePicker() tea.Cmd {
	active := tui.ActiveTheme()
	names := tui.ThemeNames()
	choices := make([]tui.Choice, 0, len(names))
	for _, tName := range names {
		state := ""
		if tName == active {
			state = "active"
		}
		desc := ""
		if p, ok := tui.ThemePresetByName(tName); ok {
			desc = p.Description
		}
		choices = append(choices, tui.Choice{ID: tName, Label: tName, Detail: desc, State: state})
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerTheme,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) applyThemeChoice(name string) tea.Cmd {
	if !tui.SetTheme(name) {
		m.errorText = fmt.Sprintf("Unknown theme %q. Choose one of: %s", name, strings.Join(tui.ThemeNames(), ", "))
		return nil
	}
	m.ui.Composer.RefreshTheme()
	m.ui.Transcript.ClearCache()
	home := m.userHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		if err := tui.SaveThemePreference(home, name); err != nil {
			m.errorText = fmt.Sprintf("Theme set to %s (failed to save preference: %v)", strings.ToLower(name), err)
			return nil
		}
	}
	m.noticeText = fmt.Sprintf("Theme set to %s.", strings.ToLower(name))
	return nil
}

func (m *conversationTUI) openModelPicker() tea.Cmd {
	active := m.startParams.Model
	candidates := []string{
		"gpt-5",
		"gpt-5-mini",
		"gpt-4.1",
		"claude-sonnet-4-5",
		"claude-opus-4-1",
		"gemini-2.5-pro",
		"gemini-2.5-flash",
	}
	seen := make(map[string]bool, len(candidates)+1)
	var list []string
	if active != "" {
		list = append(list, active)
		seen[active] = true
	}
	for _, c := range candidates {
		if !seen[c] {
			list = append(list, c)
			seen[c] = true
		}
	}
	choices := make([]tui.Choice, 0, len(list))
	for _, id := range list {
		state := ""
		if id == active {
			state = "active"
		}
		choices = append(choices, tui.Choice{ID: id, Label: id, State: state})
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerModel,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) applyModelChoice(target string) tea.Cmd {
	if m.conversation != "" {
		if setter, ok := m.client.(conversationConfigSetter); ok {
			convID := m.conversation
			modelName := target
			return func() tea.Msg {
				res, err := setter.SetConversationConfig(protocol.ConversationSetConfigParams{
					ConversationID: convID,
					Model:          &modelName,
				})
				return conversationConfigUpdatedMsg{result: res, kind: "model", err: err}
			}
		}
	}
	m.startParams.Model = target
	m.ui.Metadata.Model = target
	m.noticeText = fmt.Sprintf("Model set to %s (applies to new conversations).", target)
	m.appendBlock(TranscriptBlock{ID: newConversationID("block"), Kind: BlockSystemStatus, Role: "system", Body: fmt.Sprintf("Switched model to %s (takes effect on new conversations).", target), CreatedAt: time.Now()})
	return nil
}

func (m *conversationTUI) openMCPPicker() tea.Cmd {
	if m.loadWorkspaceMCPConfig == nil {
		m.noticeText = "MCP configuration is not available in this mode."
		return nil
	}
	cfg, err := m.loadWorkspaceMCPConfig(m.workspace)
	if err != nil {
		m.errorText = "Load MCP config failed: " + err.Error()
		return nil
	}
	if cfg == nil || len(cfg.MCPServers) == 0 {
		m.noticeText = "No MCP servers configured."
		return nil
	}
	names := make([]string, 0, len(cfg.MCPServers))
	for name := range cfg.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	choices := make([]tui.Choice, 0, len(names))
	for _, name := range names {
		srv := cfg.MCPServers[name]
		detail := srv.Command
		if detail == "" {
			detail = srv.URL
		}
		state := "configured"
		if srv.Disabled {
			state = "disabled"
		}
		choices = append(choices, tui.Choice{ID: name, Label: name, Detail: detail, State: state})
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerMCP,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) openPermissionsPicker() tea.Cmd {
	rules, err := policy.LoadRules(m.workspace)
	if err != nil {
		m.errorText = "Load permission rules failed: " + err.Error()
		return nil
	}
	var choices []tui.Choice
	for _, r := range rules.Allow {
		choices = append(choices, tui.Choice{ID: "allow:" + r, Label: r, State: "allow"})
	}
	for _, r := range rules.Ask {
		choices = append(choices, tui.Choice{ID: "ask:" + r, Label: r, State: "ask"})
	}
	for _, r := range rules.Deny {
		choices = append(choices, tui.Choice{ID: "deny:" + r, Label: r, State: "deny"})
	}
	if len(choices) == 0 {
		m.noticeText = "No custom permission rules configured."
		return nil
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerPermissions,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) openHooksPicker() tea.Cmd {
	home := m.userHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	trusted := hooks.IsProjectTrusted(m.workspace, home)
	cfg, err := hooks.LoadConfig(m.workspace, home, hooks.WithTrustProjectHooks(trusted))
	if err != nil {
		m.errorText = "Load hooks failed: " + err.Error()
		return nil
	}
	var choices []tui.Choice
	for _, event := range hooks.AllEvents {
		rules := cfg.Hooks[event]
		for i, rule := range rules {
			for j, h := range rule.Hooks {
				id := fmt.Sprintf("%s#%d.%d", event, i+1, j+1)
				detail := h.Command
				if rule.Matcher != "" {
					detail = rule.Matcher + " → " + detail
				}
				state := "untrusted"
				if trusted {
					state = "trusted"
				}
				choices = append(choices, tui.Choice{ID: id, Label: string(event), Detail: detail, State: state})
			}
		}
	}
	if len(choices) == 0 {
		m.noticeText = "No hooks configured."
		return nil
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerHooks,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) emitTerminalNotification(title, body string) {
	if seq := tui.FormatTerminalNotification(title, body); seq != "" {
		_, _ = os.Stderr.WriteString(seq)
	}
}
