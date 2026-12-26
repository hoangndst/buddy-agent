package cmd

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/repomap"
	"github.com/hoangndst/buddy-agent/internal/tui"
	"github.com/hoangndst/buddy-agent/internal/worktree"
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
	if statusClient, ok := m.client.(mcpDaemonClient); ok && !m.standalone {
		if res, err := statusClient.MCPStatus(); err == nil && res != nil && len(res.Servers) > 0 {
			choices := make([]tui.Choice, 0, len(res.Servers))
			for _, srv := range res.Servers {
				state := srv.Status
				if state == "" {
					state = "unknown"
				}
				detail := fmt.Sprintf("%d tools · %d prompts", srv.DiscoveredTools, srv.PromptCount)
				if srv.LastError != "" {
					detail = srv.LastError
				}
				choices = append(choices, tui.Choice{ID: srv.Name, Label: srv.Name, Detail: detail, State: state})
			}
			_, _ = m.ui.Update(tui.Event{
				Kind:             tui.EventPickerSnapshot,
				PickerKind:       tui.PickerMCP,
				PickerGeneration: m.nextPickerGeneration(),
				Choices:          choices,
			})
			return nil
		}
	}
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
	ws := m.workspace
	if mc, ok := m.client.(mcpDaemonClient); ok && !m.standalone {
		return func() tea.Msg {
			res, err := mc.MCPReconnect(protocol.MCPReconnectParams{WorkspaceDir: ws})
			if err != nil {
				return mcpReconnectedMsg{server: serverName, err: err}
			}
			var errs []string
			if res != nil {
				for srv, msg := range res.Errors {
					errs = append(errs, srv+": "+msg)
				}
			}
			if len(errs) > 0 {
				sort.Strings(errs)
				return mcpReconnectedMsg{server: serverName, err: fmt.Errorf("%s", strings.Join(errs, "; "))}
			}
			return mcpReconnectedMsg{server: serverName}
		}
	}
	if m.loadWorkspaceMCPConfig == nil {
		m.noticeText = "MCP configuration is not available in this mode."
		return nil
	}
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
		const maxSymbols = 2000
		const maxFiles = 1000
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

type sidePanelDiffStatsMsg struct {
	workspace string
	stats     tui.DiffStats
}

type sidePanelBGJobsMsg struct {
	conversationID string
	jobs           []tui.Choice
}

type symbolRefreshTickMsg struct {
	gen uint64
}

var (
	shortStatFilesRe = regexp.MustCompile(`(\d+)\s+file(?:s)?\s+changed`)
	shortStatAddRe   = regexp.MustCompile(`(\d+)\s+insertion(?:s)?\(\+\)`)
	shortStatDelRe   = regexp.MustCompile(`(\d+)\s+deletion(?:s)?\(-\)`)
)

func (m *conversationTUI) scheduleSymbolRefresh() tea.Cmd {
	m.symbolRefreshGen++
	gen := m.symbolRefreshGen
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg {
		return symbolRefreshTickMsg{gen: gen}
	})
}

func (m *conversationTUI) refreshSidePanelData() tea.Cmd {
	var cmds []tea.Cmd
	ws := m.workspace
	if strings.TrimSpace(ws) != "" {
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, "git", "-C", ws, "diff", "--shortstat").Output()
			if err != nil {
				return sidePanelDiffStatsMsg{workspace: ws}
			}
			s := string(out)
			var stats tui.DiffStats
			if match := shortStatFilesRe.FindStringSubmatch(s); len(match) == 2 {
				stats.FilesChanged, _ = strconv.Atoi(match[1])
			}
			if match := shortStatAddRe.FindStringSubmatch(s); len(match) == 2 {
				stats.Additions, _ = strconv.Atoi(match[1])
			}
			if match := shortStatDelRe.FindStringSubmatch(s); len(match) == 2 {
				stats.Deletions, _ = strconv.Atoi(match[1])
			}
			return sidePanelDiffStatsMsg{workspace: ws, stats: stats}
		})
	}
	if m.conversation != "" {
		if lister, ok := m.client.(bgShellClient); ok {
			convID := m.conversation
			cmds = append(cmds, func() tea.Msg {
				res, err := lister.ListBGShells(protocol.BGShellListParams{ConversationID: convID})
				if err != nil || res == nil {
					return sidePanelBGJobsMsg{conversationID: convID}
				}
				jobs := make([]tui.Choice, 0, len(res.Jobs))
				for _, j := range res.Jobs {
					jobs = append(jobs, tui.Choice{ID: j.ID, Label: j.ID + " " + j.Command, State: j.Status})
				}
				return sidePanelBGJobsMsg{conversationID: convID, jobs: jobs}
			})
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *conversationTUI) openConfigPicker() tea.Cmd {
	planState := "off"
	if m.planMode {
		planState = "on"
	}
	acceptState := "off"
	if m.acceptEdits {
		acceptState = "on"
	}
	vimState := "off"
	if m.ui.Composer != nil && m.ui.Composer.VimMode() {
		vimState = "on"
	}
	panelState := "off"
	if m.ui.SidePanelOpen() {
		panelState = "on"
	}
	modelLabel := m.startParams.Model
	if modelLabel == "" {
		modelLabel = "default"
	}
	effortLabel := m.reasoningEffort
	if effortLabel == "" {
		effortLabel = "default"
	}
	choices := []tui.Choice{
		{ID: "plan", Label: "Plan mode", Detail: "Read-only exploration & planning", State: planState},
		{ID: "accept-edits", Label: "Accept edits", Detail: "Auto-approve workspace file edits", State: acceptState},
		{ID: "vim", Label: "Vim keybindings", Detail: "Modal editing in composer", State: vimState},
		{ID: "sidepanel", Label: "Workbench side panel", Detail: "Split tasks, diff, subagents & BG jobs (Ctrl+B)", State: panelState},
		{ID: "model", Label: "Model", Detail: modelLabel, State: "open"},
		{ID: "effort", Label: "Reasoning effort", Detail: effortLabel, State: "cycle"},
		{ID: "theme", Label: "Theme", Detail: tui.ActiveTheme(), State: "open"},
		{ID: "statusline", Label: "Statusline badges", Detail: "Configure footer telemetry badges", State: "open"},
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerConfig,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) applyConfigChoice(id string) tea.Cmd {
	switch id {
	case "plan":
		cmd := m.togglePlanMode()
		return tea.Batch(cmd, m.openConfigPicker())
	case "accept-edits":
		cmd := m.toggleAcceptEdits()
		return tea.Batch(cmd, m.openConfigPicker())
	case "vim":
		if m.ui.Composer != nil {
			next := !m.ui.Composer.VimMode()
			m.ui.Composer.SetVimMode(next)
			if next {
				m.noticeText = "Vim mode enabled."
			} else {
				m.noticeText = "Vim mode disabled."
			}
			home := m.userHome
			if home == "" {
				home, _ = os.UserHomeDir()
			}
			if home != "" {
				if err := tui.SaveVimModePreference(home, next); err != nil {
					m.errorText = fmt.Sprintf("Failed to save Vim mode preference: %v", err)
				}
			}
		}
		return m.openConfigPicker()
	case "sidepanel":
		m.ui.ToggleSidePanel()
		var cmd tea.Cmd
		if m.ui.SidePanelOpen() {
			cmd = m.refreshSidePanelData()
		}
		return tea.Batch(cmd, m.openConfigPicker())
	case "model":
		return m.openModelPicker()
	case "effort":
		return m.cycleReasoningEffort()
	case "theme":
		return m.openThemePicker()
	case "statusline":
		return m.openStatuslinePicker()
	default:
		return nil
	}
}

func (m *conversationTUI) togglePlanMode() tea.Cmd {
	next := !m.planMode
	m.planMode = next
	if next {
		m.acceptEdits = false
		m.noticeText = "Mode: plan (read-only)"
	} else {
		m.noticeText = "Mode: normal"
	}
	if m.conversation != "" {
		if setter, ok := m.client.(conversationConfigSetter); ok {
			convID := m.conversation
			plan := next
			accept := m.acceptEdits
			return func() tea.Msg {
				res, err := setter.SetConversationConfig(protocol.ConversationSetConfigParams{
					ConversationID: convID,
					PlanMode:       &plan,
					AcceptEdits:    &accept,
				})
				return conversationConfigUpdatedMsg{result: res, kind: "plan", err: err}
			}
		}
	}
	return nil
}

func (m *conversationTUI) toggleAcceptEdits() tea.Cmd {
	next := !m.acceptEdits
	m.acceptEdits = next
	if next {
		m.planMode = false
		m.noticeText = "Mode: accept-edits"
	} else {
		m.noticeText = "Mode: normal"
	}
	if m.conversation != "" {
		if setter, ok := m.client.(conversationConfigSetter); ok {
			convID := m.conversation
			plan := m.planMode
			accept := next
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

func (m *conversationTUI) cycleReasoningEffort() tea.Cmd {
	order := []string{"", "low", "medium", "high"}
	idx := 0
	for i, v := range order {
		if v == m.reasoningEffort {
			idx = (i + 1) % len(order)
			break
		}
	}
	next := order[idx]
	m.reasoningEffort = next
	label := next
	if label == "" {
		label = "default"
	}
	m.noticeText = "Reasoning effort: " + label
	if m.conversation != "" {
		if setter, ok := m.client.(conversationConfigSetter); ok {
			convID := m.conversation
			eff := next
			return func() tea.Msg {
				res, err := setter.SetConversationConfig(protocol.ConversationSetConfigParams{
					ConversationID:  convID,
					ReasoningEffort: &eff,
				})
				return conversationConfigUpdatedMsg{result: res, kind: "effort", err: err}
			}
		}
	}
	return m.openConfigPicker()
}

func (m *conversationTUI) openSkillsPicker() tea.Cmd {
	mm := memory.NewManager(m.workspace)
	skills, err := mm.ListSkills()
	if err != nil {
		m.errorText = "List skills failed: " + err.Error()
		return nil
	}
	if len(skills) == 0 {
		m.noticeText = "No skills found."
		return nil
	}
	choices := make([]tui.Choice, 0, len(skills))
	for _, s := range skills {
		choices = append(choices, tui.Choice{ID: s.Name, Label: s.Name, Detail: s.Description, State: "skill"})
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerSkills,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) openWorktreePicker() tea.Cmd {
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	wts, err := worktree.List(ctx, m.workspace)
	if err != nil {
		m.errorText = "List worktrees failed: " + err.Error()
		return nil
	}
	if len(wts) == 0 {
		m.noticeText = "No git worktrees found."
		return nil
	}
	choices := make([]tui.Choice, 0, len(wts))
	for _, wt := range wts {
		state := ""
		if filepath.Clean(wt.Path) == filepath.Clean(m.workspace) {
			state = "active"
		}
		detail := wt.Branch
		if wt.Path != "" {
			if detail != "" {
				detail += " · " + wt.Path
			} else {
				detail = wt.Path
			}
		}
		choices = append(choices, tui.Choice{ID: wt.Path, Label: wt.Name, Detail: detail, State: state})
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerWorktrees,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) openAgentsPicker() tea.Cmd {
	var choices []tui.Choice
	seen := make(map[string]bool)
	for i := len(m.ui.Transcript.Blocks) - 1; i >= 0; i-- {
		b := m.ui.Transcript.Blocks[i]
		if b.Activity == nil || b.Activity.Tool != "invoke_subagent" {
			continue
		}
		id := b.Activity.Identity
		if id == "" {
			id = b.ID
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		label := b.Activity.AgentName
		if label == "" {
			label = b.Activity.Summary
		}
		if label == "" {
			label = "subagent"
		}
		state := "running"
		if b.Completed {
			state = "done"
			if b.Activity.ExitCode != nil && *b.Activity.ExitCode != 0 {
				state = "failed"
			}
		}
		choices = append(choices, tui.Choice{ID: id, Label: label, Detail: b.Activity.Summary, State: state})
	}
	if len(choices) == 0 {
		m.noticeText = "No subagents in this conversation yet."
		return nil
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerAgents,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) openStatuslinePicker() tea.Cmd {
	badgeState := func(hidden bool) string {
		if hidden {
			return "hidden"
		}
		return "shown"
	}
	c := m.statuslineConfig
	choices := []tui.Choice{
		{ID: "tps", Label: "Tokens/sec", Detail: "Live streaming throughput badge", State: badgeState(c.HideTokensPerSec)},
		{ID: "cost", Label: "Estimated cost", Detail: "Session dollar cost badge", State: badgeState(c.HideCost)},
		{ID: "effort", Label: "Reasoning effort", Detail: "Active reasoning effort badge", State: badgeState(c.HideEffort)},
		{ID: "vim", Label: "Vim mode", Detail: "NORMAL/INSERT mode indicator", State: badgeState(c.HideVim)},
		{ID: "context", Label: "Context usage", Detail: "Context window percentage badge", State: badgeState(c.HideContext)},
		{ID: "plan", Label: "Plan/Accept-Edits", Detail: "Execution mode indicator badge", State: badgeState(c.HidePlan)},
	}
	_, _ = m.ui.Update(tui.Event{
		Kind:             tui.EventPickerSnapshot,
		PickerKind:       tui.PickerStatusline,
		PickerGeneration: m.nextPickerGeneration(),
		Choices:          choices,
	})
	return nil
}

func (m *conversationTUI) applyStatuslineChoice(id string) tea.Cmd {
	switch id {
	case "tps":
		m.statuslineConfig.HideTokensPerSec = !m.statuslineConfig.HideTokensPerSec
	case "cost":
		m.statuslineConfig.HideCost = !m.statuslineConfig.HideCost
	case "effort":
		m.statuslineConfig.HideEffort = !m.statuslineConfig.HideEffort
	case "vim":
		m.statuslineConfig.HideVim = !m.statuslineConfig.HideVim
	case "context":
		m.statuslineConfig.HideContext = !m.statuslineConfig.HideContext
	case "plan":
		m.statuslineConfig.HidePlan = !m.statuslineConfig.HidePlan
	}
	home := m.userHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		if err := tui.SaveStatuslinePreference(home, m.statuslineConfig); err != nil {
			m.errorText = fmt.Sprintf("Failed to save statusline preference: %v", err)
		}
	}
	m.noticeText = "Updated statusline badge: " + id
	return m.openStatuslinePicker()
}
