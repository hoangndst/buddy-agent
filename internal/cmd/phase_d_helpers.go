package cmd

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/repomap"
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
			accept := nextAccept
			return func() tea.Msg {
				res, err := setter.SetConversationConfig(protocol.ConversationSetConfigParams{
					ConversationID: convID,
					PlanMode:       &plan,
					AcceptEdits:    &accept,
				})
				return conversationConfigUpdatedMsg{result: res, kind: "mode", err: err}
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

func (m *conversationTUI) openBGJobsPicker() tea.Cmd {
	if m.conversation == "" {
		m.noticeText = "Start a conversation before inspecting background jobs."
		return nil
	}
	lister, ok := m.client.(bgShellClient)
	if !ok {
		m.errorText = "Background shell management is not supported by this client."
		return nil
	}
	gen := m.nextPickerGeneration()
	convID := m.conversation
	return func() tea.Msg {
		res, err := lister.ListBGShells(protocol.BGShellListParams{ConversationID: convID})
		return bgShellListMsg{generation: gen, result: res, err: err}
	}
}

func (m *conversationTUI) killBGJob(jobID string) tea.Cmd {
	if m.conversation == "" || jobID == "" {
		return nil
	}
	killer, ok := m.client.(bgShellClient)
	if !ok {
		m.errorText = "Background shell management is not supported by this client."
		return nil
	}
	convID := m.conversation
	return func() tea.Msg {
		res, err := killer.KillBGShell(protocol.BGShellKillParams{ConversationID: convID, JobID: jobID})
		return bgShellKilledMsg{result: res, err: err}
	}
}

func (m *conversationTUI) deletePermissionRule(choiceID string) tea.Cmd {
	decisionStr, rule, ok := strings.Cut(choiceID, ":")
	if !ok || rule == "" {
		return nil
	}
	decision := policy.PermissionDecision(decisionStr)
	removed, err := policy.RemoveLocalRule(m.workspace, decision, rule)
	if err != nil {
		m.errorText = "Remove permission rule failed: " + err.Error()
		return nil
	}
	if !removed {
		m.noticeText = fmt.Sprintf("Rule %q is not in .buddy/permissions.local.json.", rule)
	} else {
		m.noticeText = fmt.Sprintf("Removed local %s rule: %s", decision, rule)
	}
	return m.openPermissionsPicker()
}

func (m *conversationTUI) toggleHookTrust() tea.Cmd {
	home := m.userHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if hooks.IsProjectTrusted(m.workspace, home) {
		if err := hooks.UntrustProject(m.workspace, home); err != nil {
			m.errorText = "Untrust project hooks failed: " + err.Error()
			return nil
		}
		m.noticeText = "Project hooks marked untrusted."
	} else {
		if err := hooks.TrustProject(m.workspace, home); err != nil {
			m.errorText = "Trust project hooks failed: " + err.Error()
			return nil
		}
		m.noticeText = "Project hooks trusted."
	}
	return m.openHooksPicker()
}

func (m *conversationTUI) reconnectMCP(serverName string) tea.Cmd {
	if m.loadWorkspaceMCPConfig == nil {
		m.noticeText = "MCP configuration is not available in this mode."
		return nil
	}
	ws := m.workspace
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		cfg, err := m.loadWorkspaceMCPConfig(ws)
		if err != nil {
			return mcpReconnectedMsg{server: serverName, err: err}
		}
		var prompts []mcp.PromptInfo
		if cfg != nil && len(cfg.MCPServers) > 0 {
			mgr := mcp.NewClientManager(cfg)
			pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if startErr := mgr.StartAll(pCtx); startErr == nil {
				prompts, _ = mgr.ListPrompts(pCtx)
				_ = mgr.Close()
			}
		}
		return mcpReconnectedMsg{server: serverName, config: cfg, prompts: prompts}
	}
}

func (m *conversationTUI) loadWorkspaceSymbols() tea.Cmd {
	ws := m.workspace
	if strings.TrimSpace(ws) == "" {
		return nil
	}
	return func() tea.Msg {
		root, err := os.OpenRoot(ws)
		if err != nil {
			return symbolsLoadedMsg{}
		}
		defer func() { _ = root.Close() }()
		seen := make(map[string]struct{}, 256)
		var syms []string
		const maxSymbols = 500
		const maxFiles = 200
		scanned := 0
		_ = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "node_modules" || name == "vendor" || name == "bin" || (p != "." && strings.HasPrefix(name, ".")) {
					return fs.SkipDir
				}
				return nil
			}
			if scanned >= maxFiles || len(syms) >= maxSymbols {
				return fs.SkipAll
			}
			ext := strings.ToLower(filepath.Ext(p))
			if !repomap.IsSupportedExt(ext) {
				return nil
			}
			info, statErr := d.Info()
			if statErr != nil || info.Size() > repomap.MaxFileSize {
				return nil
			}
			data, readErr := root.ReadFile(p)
			if readErr != nil {
				return nil
			}
			scanned++
			if fi, ok := repomap.ExtractFile(p, data); ok && fi != nil {
				for _, sym := range fi.Symbols {
					name := strings.TrimSpace(sym.Name)
					if name == "" {
						continue
					}
					if _, exists := seen[name]; !exists {
						seen[name] = struct{}{}
						syms = append(syms, name)
						if len(syms) >= maxSymbols {
							return fs.SkipAll
						}
					}
				}
			}
			return nil
		})
		sort.Strings(syms)
		return symbolsLoadedMsg{workspace: ws, symbols: syms}
	}
}

func (m *conversationTUI) pasteClipboardImage() tea.Cmd {
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		img, err := ReadClipboardImage(pCtx)
		if err != nil {
			return clipboardImagePastedMsg{err: err}
		}
		return clipboardImagePastedMsg{
			image: protocol.ImageAttachment{
				MIMEType:   img.MIMEType,
				Base64Data: img.Base64Data,
				Filename:   img.Filename,
			},
		}
	}
}

func (m *conversationTUI) collectSubmitImages(prompt string) ([]protocol.ImageAttachment, []string) {
	images, names := extractImageAttachments(m.workspace, prompt)
	if len(m.pastedImages) > 0 {
		for _, img := range m.pastedImages {
			images = append(images, img)
			name := img.Filename
			if name == "" {
				name = "clipboard.png"
			}
			names = append(names, name)
		}
		m.pastedImages = nil
		m.ui.Composer.ClearImages()
	}
	return images, names
}

func (m *conversationTUI) startFreshConversation() tea.Cmd {
	m.nextResumeGeneration()
	m.nextPickerGeneration()
	m.conversation = ""
	m.conversationTitle = ""
	m.workerEpoch = ""
	m.lastSequence = 0
	m.state = "ready"
	m.startPending = false
	m.pendingStart = nil
	m.pendingStartInFlight = false
	m.pendingApprovals = nil
	m.pendingAskUser = nil
	m.queued = nil
	m.steers = nil
	m.queuedPrompts = nil
	m.queuedPromptOrder = nil
	m.queuedPromptStatuses = nil
	m.editingSubmissionID = ""
	m.queuedEditDraft = ""
	m.errorText = ""
	m.noticeText = "Started a new conversation."
	m.turnStartedAt = time.Time{}
	m.pastedImages = nil
	m.ui.Composer.ClearImages()
	m.ui.ClearActiveBlock()
	m.ui.Transcript.Replace(nil)
	m.ui.Transcript.ScrollOffset = 0
	m.ui.Todos = nil
	m.ui.ResetStreaming()
	return nil
}
