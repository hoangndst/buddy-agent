package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// FlushMsg asks the model to publish buffered streaming text.
type FlushMsg struct{}

// Model owns the protocol-neutral conversation state rendered by the TUI.
// Runtime requests and protocol ordering remain in the command adapter.
type Model struct {
	Transcript    Transcript
	Composer      *Composer
	Approvals     []ApprovalRequest
	Choices       []Choice
	Picker        PickerKind
	PickerCursor  int
	PickerGen     uint64
	PickerFilter  string
	Width, Height int
	Metadata      Header
	State         string
	IsRunning     bool

	deltaBuffer            strings.Builder
	reasoningDeltaBuffer   strings.Builder
	tickerActive           bool
	activeBlockID          string
	activeReasoningBlockID string
	streamingText          string
	Todos                  []TodoItem
	blockSequence          uint64
	approvalModal          *ApprovalModal
	helpModal              HelpModalState
	askUserModal           AskUserModalState
	sideChat               SideChatState
	sidePanelOpen          bool
	diffStats              *DiffStats
	bgJobs                 []Choice
	statusline             StatuslineConfig
	inspection             inspectionState
	screenContent          *ScreenContent
	TranscriptFocused      bool
	SelectedActivity       string
	HasQueuedPrompts       bool
	SearchActive           bool
	SearchQuery            string
	SearchMatchIndex       int
	priorTheme             string
	pendingChord           string
	selection              transcriptSelection
	hasUnreadBelow         bool
	keybindings            map[string]string
	streamingToolArgs      map[string]string
	codeBlockCopyID        string
	codeBlockCopyIndex     int
}

// SetKeybindings installs custom keybinding overrides keyed by action name.
func (m *Model) SetKeybindings(bindings map[string]string) {
	if len(bindings) == 0 {
		m.keybindings = nil
		return
	}
	copied := make(map[string]string, len(bindings))
	for k, v := range bindings {
		name := strings.ToLower(strings.TrimSpace(k))
		key := strings.ToLower(strings.TrimSpace(v))
		if name != "" && key != "" {
			copied[name] = key
		}
	}
	m.keybindings = copied
}

func (m *Model) bindingFor(action, defaultKey string) string {
	if m.keybindings != nil {
		if v, ok := m.keybindings[action]; ok && v != "" {
			return v
		}
	}
	return defaultKey
}

func (m *Model) keyMatches(msg tea.KeyPressMsg, action, defaultKey string) bool {
	return strings.ToLower(msg.String()) == m.bindingFor(action, defaultKey)
}

// IsTranscriptSearching reports whether the in-transcript search bar is active.
func (m *Model) IsTranscriptSearching() bool { return m.SearchActive }

// SetStatuslineConfig updates which optional footer statusline badges are shown.
func (m *Model) SetStatuslineConfig(cfg StatuslineConfig) { m.statusline = cfg }

// StatuslineConfig returns the active statusline badge visibility config.
func (m *Model) StatuslineConfig() StatuslineConfig { return m.statusline }

// HasActiveOverlay reports whether a modal, side chat, or search overlay currently owns Esc/focus.
func (m *Model) HasActiveOverlay() bool {
	return m.HasHelpModal() ||
		m.HasAskUserModal() ||
		m.HasSideChat() ||
		m.IsTranscriptSearching() ||
		(m.Composer != nil && m.Composer.ReverseSearchActive)
}

// HasUnreadBelow reports whether new output arrived while scrolled up.
func (m *Model) HasUnreadBelow() bool { return m.hasUnreadBelow }

func (m *Model) markUnreadIfScrolled() {
	if m.Transcript.ScrollOffset > 0 {
		m.hasUnreadBelow = true
	}
}

func (m *Model) clearUnreadIfAtBottom() {
	if m.Transcript.ScrollOffset == 0 {
		m.hasUnreadBelow = false
	}
}

// NewModel creates conversation presentation state for one terminal session.
func NewModel(metadata Header) *Model {
	return &Model{Metadata: metadata, Composer: NewComposer(nil), Width: 80, Height: 24, State: "ready"}
}

// StreamingText returns the accumulated text for the active response.
func (m *Model) StreamingText() string { return m.streamingText }

// ActiveBlockID returns the block receiving stream updates, if any.
func (m *Model) ActiveBlockID() string { return m.activeBlockID }

// TickerActive reports whether streaming refresh messages are scheduled.
func (m *Model) TickerActive() bool { return m.tickerActive }

// HasBufferedDelta reports whether unflushed stream text is pending.
func (m *Model) HasBufferedDelta() bool {
	return m.deltaBuffer.Len() > 0 || m.reasoningDeltaBuffer.Len() > 0
}

// ClearActiveBlock forgets the current streaming block.
func (m *Model) ClearActiveBlock() { m.activeBlockID = "" }

// ResetStreaming drops transient text and closes the active streaming block.
func (m *Model) ResetStreaming() {
	m.deltaBuffer.Reset()
	m.reasoningDeltaBuffer.Reset()
	m.streamingText = ""
	m.finishStreaming()
}

// Init has no startup work; the command adapter owns runtime watches.
func (m *Model) Init() tea.Cmd { return nil }

// Update reduces terminal and neutral conversation events into UI state.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.BackgroundColorMsg:
		SetTerminalDarkBackground(msg.IsDark())
		if m.Composer != nil {
			m.Composer.RefreshTheme()
		}
		m.Transcript.ClearCache()
	case tea.WindowSizeMsg:
		m.Width, m.Height = msg.Width, msg.Height
		m.selection = transcriptSelection{}
		if m.Composer != nil {
			m.Composer.Resize(msg.Width, msg.Height)
		}
		if m.approvalModal != nil {
			m.approvalModal.Resize(msg.Width, msg.Height)
		}
		m.Transcript.ClearCache()
	case tea.MouseWheelMsg:
		m.selection = transcriptSelection{}
		if m.HasInspection() {
			return m, m.updateInspectionWheel(msg)
		}
		switch msg.Button {
		case tea.MouseWheelUp:
			m.Transcript.ScrollOffset += 3
		case tea.MouseWheelDown:
			m.Transcript.ScrollOffset = max(0, m.Transcript.ScrollOffset-3)
			m.clearUnreadIfAtBottom()
		}
	case FlushMsg:
		m.clearTranscriptSelectionIfIdle()
		m.tickerActive = false
		m.flushDelta()
	case FileIndexScannedMsg:
		if m.Composer != nil {
			m.Composer.fileIndex.SetFiles(msg.Root, msg.Files)
			m.Composer.UpdateCompletion(m.Metadata.Workspace)
		}
		return m, nil
	case Event:
		m.clearTranscriptSelectionIfIdle()
		return m, m.reduce(msg)
	case tea.KeyPressMsg:
		if request := m.ActiveApproval(); request != nil && m.approvalModal != nil {
			choice, done, cmd := m.approvalModal.HandleKey(msg, *request)
			if done && choice != nil {
				return m, EmitAction(Action{Kind: ActionPermissionChoice, ApprovalGeneration: request.Generation, ApprovalChoice: *choice})
			}
			return m, cmd
		}
		if m.pendingChord == "ctrl+x" {
			m.pendingChord = ""
			if msg.String() == "ctrl+e" {
				return m, EmitAction(Action{Kind: ActionOpenEditor})
			}
		}
		if m.HasAskUserModal() {
			return m.updateAskUserModalKey(msg)
		}
		if m.HasHelpModal() {
			return m.updateHelpModalKey(msg)
		}
		if m.HasSideChat() {
			return m.updateSideChatKey(msg)
		}
		if m.HasPicker() {
			filtered := filterChoices(m.Choices, m.PickerFilter)
			emitPickerAction := func(kind ActionKind) tea.Cmd {
				if len(filtered) == 0 {
					return nil
				}
				idx := min(max(0, m.PickerCursor), len(filtered)-1)
				return EmitAction(Action{Kind: kind, PickerKind: m.Picker, PickerGeneration: m.PickerGen, ChoiceID: filtered[idx].ID})
			}
			switch msg.String() {
			case "up":
				m.PickerCursor = max(0, m.PickerCursor-1)
				m.previewThemeChoice(filtered)
			case "down":
				m.PickerCursor = min(max(0, len(filtered)-1), m.PickerCursor+1)
				m.previewThemeChoice(filtered)
			case "k":
				if m.PickerFilter == "" {
					if m.Picker == PickerBGJobs {
						return m, emitPickerAction(ActionKillBGJob)
					}
					m.PickerCursor = max(0, m.PickerCursor-1)
					m.previewThemeChoice(filtered)
					return m, nil
				}
				m.PickerFilter += "k"
				m.PickerCursor = 0
				m.previewThemeChoice(filterChoices(m.Choices, m.PickerFilter))
			case "j":
				if m.PickerFilter == "" {
					m.PickerCursor = min(max(0, len(filtered)-1), m.PickerCursor+1)
					m.previewThemeChoice(filtered)
					return m, nil
				}
				m.PickerFilter += "j"
				m.PickerCursor = 0
				m.previewThemeChoice(filterChoices(m.Choices, m.PickerFilter))
			case "x":
				if m.PickerFilter == "" {
					switch m.Picker {
					case PickerBGJobs:
						return m, emitPickerAction(ActionKillBGJob)
					case PickerPermissions:
						return m, emitPickerAction(ActionDeletePermissionRule)
					}
				}
				m.PickerFilter += "x"
				m.PickerCursor = 0
				m.previewThemeChoice(filterChoices(m.Choices, m.PickerFilter))
			case "d":
				if m.PickerFilter == "" && m.Picker == PickerPermissions {
					return m, emitPickerAction(ActionDeletePermissionRule)
				}
				m.PickerFilter += "d"
				m.PickerCursor = 0
				m.previewThemeChoice(filterChoices(m.Choices, m.PickerFilter))
			case "t":
				if m.PickerFilter == "" && m.Picker == PickerHooks {
					return m, emitPickerAction(ActionToggleHookTrust)
				}
				m.PickerFilter += "t"
				m.PickerCursor = 0
				m.previewThemeChoice(filterChoices(m.Choices, m.PickerFilter))
			case "r":
				if m.PickerFilter == "" && m.Picker == PickerMCP {
					return m, emitPickerAction(ActionReconnectMCP)
				}
				m.PickerFilter += "r"
				m.PickerCursor = 0
				m.previewThemeChoice(filterChoices(m.Choices, m.PickerFilter))
			case "backspace":
				if m.PickerFilter == "" && m.Picker == PickerPermissions {
					return m, emitPickerAction(ActionDeletePermissionRule)
				}
				if r := []rune(m.PickerFilter); len(r) > 0 {
					m.PickerFilter = string(r[:len(r)-1])
					m.PickerCursor = 0
					m.previewThemeChoice(filterChoices(m.Choices, m.PickerFilter))
				}
			case "esc":
				picker := m.Picker
				generation := m.PickerGen
				if picker == PickerTheme && m.priorTheme != "" {
					SetTheme(m.priorTheme)
					if m.Composer != nil {
						m.Composer.RefreshTheme()
					}
					m.Transcript.ClearCache()
				}
				m.closePicker()
				return m, EmitAction(Action{Kind: ActionCancelPicker, PickerKind: picker, PickerGeneration: generation})
			case "enter":
				if len(filtered) > 0 {
					idx := min(max(0, m.PickerCursor), len(filtered)-1)
					choiceID := filtered[idx].ID
					picker := m.Picker
					generation := m.PickerGen
					m.priorTheme = ""
					kind := ActionSelectChoice
					switch picker {
					case PickerBGJobs:
						kind = ActionKillBGJob
					case PickerHooks:
						kind = ActionToggleHookTrust
					case PickerMCP:
						kind = ActionReconnectMCP
					}
					return m, EmitAction(Action{Kind: kind, PickerKind: picker, PickerGeneration: generation, ChoiceID: choiceID})
				}
			default:
				if msg.Text != "" && (msg.Mod == 0 || msg.Mod == tea.ModShift) {
					m.PickerFilter += msg.Text
					m.PickerCursor = 0
					m.previewThemeChoice(filterChoices(m.Choices, m.PickerFilter))
				}
			}
			return m, nil
		}
		if m.HasInspection() {
			return m.updateInspectionKey(msg)
		}
		if m.SearchActive {
			return m.updateTranscriptSearchKey(msg)
		}
		if m.Composer != nil && m.Composer.ReverseSearchActive {
			m.Composer.HandleReverseSearchKey(msg, m.Width, m.Height)
			return m, nil
		}
		if m.keyMatches(msg, "cycle_mode", "shift+tab") {
			return m, EmitAction(Action{Kind: ActionCycleMode})
		}
		if editorBind := m.bindingFor("open_editor", "ctrl+x ctrl+e"); editorBind != "ctrl+x ctrl+e" && strings.ToLower(msg.String()) == editorBind {
			return m, EmitAction(Action{Kind: ActionOpenEditor})
		}
		if msg.String() == "ctrl+x" {
			m.pendingChord = "ctrl+x"
			return m, nil
		}
		if m.keyMatches(msg, "transcript_search", "ctrl+f") {
			m.SearchActive = true
			m.SearchQuery = ""
			m.SearchMatchIndex = 0
			return m, nil
		}
		if m.keyMatches(msg, "reverse_search", "ctrl+r") && m.Composer != nil {
			m.Composer.StartReverseSearch()
			return m, nil
		}
		if m.keyMatches(msg, "paste_image", "ctrl+v") {
			return m, EmitAction(Action{Kind: ActionPasteImage})
		}
		if m.keyMatches(msg, "jump_prev_turn", "alt+up") {
			m.Transcript.JumpToTurn(-1, m.transcriptViewportHeight(), m.Width)
			return m, nil
		}
		if m.keyMatches(msg, "jump_next_turn", "alt+down") {
			m.Transcript.JumpToTurn(1, m.transcriptViewportHeight(), m.Width)
			m.clearUnreadIfAtBottom()
			return m, nil
		}
		if (m.keyMatches(msg, "open_queued", "alt+q") || (msg.String() == "ctrl+e" && m.Composer.Editor.Value() == "")) && m.HasQueuedPrompts {
			return m, EmitAction(Action{Kind: ActionOpenQueuedPicker})
		}
		if m.keyMatches(msg, "open_sessions", "ctrl+g") {
			return m, EmitAction(Action{Kind: ActionOpenSessions})
		}
		if m.keyMatches(msg, "toggle_side_panel", "ctrl+b") {
			m.ToggleSidePanel()
			state := "closed"
			if m.sidePanelOpen {
				state = "open"
			}
			return m, EmitAction(Action{Kind: ActionToggleSidePanel, Prompt: state})
		}
		if m.keyMatches(msg, "toggle_reasoning", "ctrl+t") {
			m.toggleReasoningBlocks()
			return m, nil
		}
		if m.keyMatches(msg, "toggle_activity", "ctrl+o") {
			m.toggleActivityGroups()
			return m, nil
		}
		if m.keyMatches(msg, "open_help", "?") && m.Composer != nil && m.Composer.Editor.Value() == "" && !m.TranscriptFocused && m.Composer.VimInsertMode() {
			m.OpenHelpModal()
			return m, nil
		}
		if m.SearchQuery != "" && !m.SearchActive && (m.TranscriptFocused || (m.Composer != nil && m.Composer.Editor.Value() == "" && (!m.Composer.VimMode() || m.Composer.VimInsertMode()))) {
			if m.keyMatches(msg, "search_next", "n") {
				m.jumpSearchMatch(1)
				return m, nil
			}
			if m.keyMatches(msg, "search_prev", "N") {
				m.jumpSearchMatch(-1)
				return m, nil
			}
		}
		if m.keyMatches(msg, "focus_activity", "f6") {
			m.TranscriptFocused = !m.TranscriptFocused
			if m.TranscriptFocused {
				m.Composer.Editor.Blur()
				m.selectActivity(0)
			} else {
				m.Composer.Editor.Focus()
				m.invalidateActivity(m.SelectedActivity)
			}
			return m, nil
		}
		if m.TranscriptFocused {
			if m.keyMatches(msg, "copy_block", "c") {
				if text := m.focusedBlockText(); text != "" {
					return m, EmitAction(Action{Kind: ActionCopyFocusedBlock, Prompt: text})
				}
				return m, nil
			}
			if m.keyMatches(msg, "copy_code_block", "y") {
				if code := m.nextFocusedCodeBlock(); code != "" {
					return m, EmitAction(Action{Kind: ActionCopyCodeBlock, Prompt: code})
				}
				return m, nil
			}
			switch msg.String() {
			case "up":
				m.selectActivity(-1)
			case "down":
				m.selectActivity(1)
			case "enter":
				return m, m.activateSelectedActivity()
			case "pgup":
				m.Transcript.ScrollOffset += max(1, m.Height/2)
			case "pgdown":
				m.Transcript.ScrollOffset = max(0, m.Transcript.ScrollOffset-max(1, m.Height/2))
				m.clearUnreadIfAtBottom()
			case "end":
				m.Transcript.ScrollOffset = 0
				m.hasUnreadBelow = false
			}
			return m, nil
		}
		if msg.String() == "alt+backspace" && m.Composer != nil && m.Composer.Editor.Value() == "" && len(m.Composer.AttachedImages) > 0 {
			m.Composer.RemoveImage(len(m.Composer.AttachedImages) - 1)
			return m, EmitAction(Action{Kind: ActionRemoveImageChip})
		}
		if m.Composer != nil && m.Composer.VimMode() && m.Composer.handleVimKey(msg, m.Width, m.Height) {
			return m, nil
		}
		if m.Composer.CompletionKind() != "" {
			switch msg.String() {
			case "esc":
				m.Composer.ClearCompletion()
				return m, nil
			case "up", "down":
				step := -1
				if msg.String() == "down" {
					step = 1
				}
				m.Composer.MoveCompletion(step)
				return m, nil
			case "tab", "enter":
				if m.Composer.AcceptCompletion(msg.String() == "enter") {
					return m, nil
				}
			}
		}
		if m.Composer.HasHistory() {
			switch msg.String() {
			case "ctrl+p":
				if prompt, ok := m.Composer.Previous(m.Composer.Editor.Value()); ok {
					m.Composer.SetValue(prompt, m.Width, m.Height)
					m.Composer.ClearCompletion()
				}
				return m, nil
			case "ctrl+n":
				if prompt, ok := m.Composer.Next(); ok {
					m.Composer.SetValue(prompt, m.Width, m.Height)
					m.Composer.ClearCompletion()
				}
				return m, nil
			case "up":
				lineInfo := m.Composer.Editor.LineInfo()
				if m.Composer.Editor.Line() == 0 && lineInfo.RowOffset == 0 {
					if prompt, ok := m.Composer.Previous(m.Composer.Editor.Value()); ok {
						m.Composer.SetValue(prompt, m.Width, m.Height)
						m.Composer.ClearCompletion()
						return m, nil
					}
				}
			case "down":
				lineInfo := m.Composer.Editor.LineInfo()
				if m.Composer.Editor.Line() == m.Composer.Editor.LineCount()-1 && lineInfo.RowOffset+1 >= lineInfo.Height {
					if prompt, ok := m.Composer.Next(); ok {
						m.Composer.SetValue(prompt, m.Width, m.Height)
						m.Composer.ClearCompletion()
						return m, nil
					}
				}
			}
		}
		if m.keyMatches(msg, "queue_prompt", "tab") && (m.IsRunning || m.State == "running") && m.Composer.CompletionKind() == "" {
			prompt := m.Composer.Submit()
			m.Composer.Resize(m.Width, m.Height)
			if prompt != "" {
				return m, EmitAction(Action{Kind: ActionQueuePrompt, Prompt: prompt})
			}
			return m, nil
		}
		switch msg.String() {
		case "pgup":
			m.Transcript.ScrollOffset += max(1, m.Height/2)
			return m, nil
		case "pgdown":
			m.Transcript.ScrollOffset = max(0, m.Transcript.ScrollOffset-max(1, m.Height/2))
			m.clearUnreadIfAtBottom()
			return m, nil
		case "end":
			if m.Composer.Editor.Value() == "" {
				m.Transcript.ScrollOffset = 0
				m.hasUnreadBelow = false
				return m, nil
			}
		case "enter":
			prompt := m.Composer.Submit()
			m.Composer.Resize(m.Width, m.Height)
			if prompt == "" {
				return m, nil
			}
			return m, EmitAction(Action{Kind: ActionSubmitPrompt, Prompt: prompt})
		}
	case tea.PasteMsg:
		if m.approvalModal != nil && m.approvalModal.Editing() {
			return m, m.approvalModal.UpdateEditor(msg)
		}
		if m.HasPicker() || m.HasInspection() || m.HasHelpModal() {
			return m, nil
		}
		if m.HasAskUserModal() {
			if m.askUserModal.OtherActive {
				m.askUserModal.OtherInput += msg.Content
			}
			return m, nil
		}
		if m.HasSideChat() {
			m.sideChat.Input += msg.Content
			return m, nil
		}
		if m.Composer != nil && m.Composer.HandlePaste(msg.Content, m.Width, m.Height) {
			return m, nil
		}
	}
	return m, m.Composer.Update(msg, m.Width, m.Height, m.Metadata.Workspace)
}

// View renders the transcript model without any runtime or command state.
func (m *Model) View() tea.View {
	m.Transcript.SetRenderState(m.streamingText, m.SelectedActivity, m.TranscriptFocused)
	if m.screenContent != nil {
		content := m.screenContent
		body, footer := content.Body, content.Footer
		if m.HasAskUserModal() && !m.HasPendingApproval() {
			footer = nil
			body = m.AskUserModalView(m.Width, m.Height-len(content.Header))
		} else if m.HasHelpModal() && !m.HasPendingApproval() {
			footer = nil
			body = m.HelpModalView(m.Width, m.Height-len(content.Header))
		} else if m.HasPicker() && !m.HasPendingApproval() {
			footer = nil
			if m.Width >= 40 && m.Height >= 12 {
				footer = []string{mutedStyle.Render("↑/↓ select · type to filter · Enter choose · Esc back")}
			}
			body = m.PickerView(m.Height - len(content.Header) - len(footer))
		} else if m.HasInspection() && !m.HasPendingApproval() {
			footer = nil
			available := max(0, m.Height-len(content.Header))
			if m.TranscriptSelectionInProgress() {
				body = m.renderTranscriptSelection(m.selection.pinnedLines[:min(available, len(m.selection.pinnedLines))])
			} else {
				body = m.renderTranscriptSelection(m.InspectionView(available))
			}
		} else if content.Body == nil {
			var extras []string
			if m.hasUnreadBelow && m.Transcript.ScrollOffset > 0 {
				extras = append(extras, renderScrollPill(ScrollPillText, m.Width))
			}
			if m.Composer != nil {
				if chips := m.Composer.ImageChipsView(); chips != "" {
					extras = append(extras, chips)
				}
			}
			if m.SearchActive {
				extras = append(extras, m.TranscriptSearchView())
			} else if m.Composer != nil && m.Composer.ReverseSearchActive {
				extras = append(extras, m.Composer.ReverseSearchView())
			}
			if len(extras) > 0 {
				combined := make([]string, 0, len(extras)+len(footer))
				combined = append(combined, extras...)
				combined = append(combined, footer...)
				footer = combined
			}
			available := max(0, m.Height-len(content.Header)-len(footer))
			mainW := m.Width
			splitSideChat := m.HasSideChat() && !m.HasPendingApproval() && m.Width >= 120
			splitSidePanel := !splitSideChat && m.sidePanelOpen && m.Width >= 120 && !m.HasPendingApproval()
			if splitSideChat {
				mainW, _ = sideChatSplitWidths(m.Width)
			} else if splitSidePanel {
				mainW, _ = sidePanelSplitWidths(m.Width)
			}
			if len(m.Transcript.Blocks) == 0 && m.streamingText == "" {
				if m.State != "running" {
					status := content.WelcomeStatus
					if status == "" {
						status = "Connected"
					}
					body = RenderWelcome(Welcome{Width: mainW, Height: available, Model: m.Metadata.Model, Workspace: m.Metadata.Workspace, GitBranch: m.Metadata.GitBranch, Version: content.Version, Status: status})
				}
			} else {
				body = m.renderTranscriptSelection(m.transcriptLinesForWidth(available, mainW))
			}
			if m.HasSideChat() && !m.HasPendingApproval() {
				body = m.composeSideChatLayout(body, m.Width, available)
			} else if splitSidePanel {
				body = m.composeSidePanelLayout(body, m.Width, available)
			}
		}
		return RenderScreen(Screen{Width: m.Width, Height: m.Height, Header: content.Header, Body: body, Footer: footer})
	}
	if m.HasAskUserModal() && !m.HasPendingApproval() {
		return RenderScreen(Screen{
			Width: m.Width, Height: m.Height,
			Header: RenderHeader(Header{Width: m.Width, Model: m.Metadata.Model, Workspace: m.Metadata.Workspace, GitBranch: m.Metadata.GitBranch, State: m.State, Mode: m.Metadata.Mode, PlanMode: m.Metadata.PlanMode, Standard: m.Metadata.Standard}),
			Body:   m.AskUserModalView(m.Width, max(0, m.Height-2)),
		})
	}
	if m.HasHelpModal() && !m.HasPendingApproval() {
		return RenderScreen(Screen{
			Width: m.Width, Height: m.Height,
			Header: RenderHeader(Header{Width: m.Width, Model: m.Metadata.Model, Workspace: m.Metadata.Workspace, GitBranch: m.Metadata.GitBranch, State: m.State, Mode: m.Metadata.Mode, PlanMode: m.Metadata.PlanMode, Standard: m.Metadata.Standard}),
			Body:   m.HelpModalView(m.Width, max(0, m.Height-2)),
		})
	}
	bodyHeight := max(0, m.Height-2)
	mainW := m.Width
	splitSideChat := m.HasSideChat() && !m.HasPendingApproval() && m.Width >= 120
	splitSidePanel := !splitSideChat && m.sidePanelOpen && m.Width >= 120 && !m.HasPendingApproval()
	if splitSideChat {
		mainW, _ = sideChatSplitWidths(m.Width)
	} else if splitSidePanel {
		mainW, _ = sidePanelSplitWidths(m.Width)
	}
	body := m.renderTranscriptSelection(m.transcriptLinesForWidth(bodyHeight, mainW))
	if m.HasSideChat() && !m.HasPendingApproval() {
		body = m.composeSideChatLayout(body, m.Width, bodyHeight)
	} else if splitSidePanel {
		body = m.composeSidePanelLayout(body, m.Width, bodyHeight)
	}
	var footer []string
	if m.hasUnreadBelow && m.Transcript.ScrollOffset > 0 {
		footer = append(footer, renderScrollPill(ScrollPillText, m.Width))
	}
	if m.SearchActive {
		footer = append(footer, m.TranscriptSearchView())
	} else if m.Composer != nil && m.Composer.ReverseSearchActive {
		footer = append(footer, m.Composer.ReverseSearchView())
	} else if m.Composer != nil {
		if chips := m.Composer.ImageChipsView(); chips != "" {
			footer = append(footer, chips)
		}
	}
	return RenderScreen(Screen{
		Width: m.Width, Height: m.Height,
		Header: RenderHeader(Header{Width: m.Width, Model: m.Metadata.Model, Workspace: m.Metadata.Workspace, GitBranch: m.Metadata.GitBranch, State: m.State, Mode: m.Metadata.Mode, PlanMode: m.Metadata.PlanMode, Standard: m.Metadata.Standard}),
		Body:   body,
		Footer: footer,
	})
}

// SetScreenContent supplies rows the runtime adapter derives from daemon state.
func (m *Model) SetScreenContent(content ScreenContent) {
	if previous := m.screenContent; previous != nil && len(previous.Header)+len(previous.Footer) != len(content.Header)+len(content.Footer) {
		m.clearTranscriptSelectionIfIdle()
	}
	m.screenContent = &content
}

// ActiveApproval returns the oldest pending approval shown by the modal.
func (m *Model) ActiveApproval() *ApprovalRequest {
	if len(m.Approvals) == 0 {
		return nil
	}
	return &m.Approvals[0]
}

// HasPendingApproval reports whether approval interaction currently has focus.
func (m *Model) HasPendingApproval() bool { return len(m.Approvals) > 0 }

// HasPicker reports whether a workspace or conversation picker is active.
func (m *Model) HasPicker() bool { return m.Picker != PickerNone }

// HasInspection reports whether an output or diff inspector is active.
func (m *Model) HasInspection() bool { return m.inspection.Kind != InspectionNone }

// HyperlinkAt resolves a screen coordinate to a visible Markdown link.
func (m *Model) HyperlinkAt(row, column int) string {
	if m.HasPicker() || m.HasInspection() || m.HasPendingApproval() || m.HasHelpModal() || m.HasAskUserModal() || m.HasSideChat() || m.screenContent == nil || m.screenContent.Body != nil {
		return ""
	}
	headerRows, footerRows := len(m.screenContent.Header), len(m.screenContent.Footer)
	bodyHeight := max(0, m.Height-headerRows-footerRows)
	return m.Transcript.HyperlinkAt(row-headerRows, column, bodyHeight, m.Width)
}

// InspectionKind returns the currently active inspector type.
func (m *Model) InspectionKind() InspectionKind { return m.inspection.Kind }

// InspectionRef returns the output reference displayed by the active output inspector.
func (m *Model) InspectionRef() string { return m.inspection.Ref }

// CurrentOutputPage returns the output page currently displayed by the model.
func (m *Model) CurrentOutputPage() *OutputPage { return m.inspection.Output }

func (m *Model) selectActivity(delta int) {
	activities := make([]string, 0)
	for _, block := range m.Transcript.Blocks {
		if block.Kind == BlockActivityGroup || (block.Kind == BlockAssistantMessage && block.Role == "reasoning") {
			activities = append(activities, block.ID)
			continue
		}
		if block.Kind == BlockAssistantMessage && len(extractCodeBlocks(block.Body)) > 0 {
			activities = append(activities, block.ID)
			continue
		}
		if block.Kind != BlockToolActivity && block.Kind != BlockSubagentActivity {
			continue
		}
		if block.ParentID != "" && parentActivityIsExpanded(block, m.Transcript.Blocks) || block.ParentID == "" && (block.GroupID == "" || activityGroupIsExpanded(block, m.Transcript.Blocks)) {
			activities = append(activities, block.ID)
		}
	}
	if len(activities) == 0 {
		m.invalidateActivity(m.SelectedActivity)
		m.SelectedActivity = ""
		m.Transcript.SetRenderState(m.streamingText, "", true)
		return
	}
	index := 0
	for i, id := range activities {
		if id == m.SelectedActivity {
			index = i
			break
		}
	}
	previous := m.SelectedActivity
	m.SelectedActivity = activities[max(0, min(len(activities)-1, index+delta))]
	m.invalidateActivity(previous)
	m.invalidateActivity(m.SelectedActivity)
	m.Transcript.SetRenderState(m.streamingText, m.SelectedActivity, true)
	selected := m.Transcript.Index(m.SelectedActivity)
	if selected < 0 {
		return
	}
	container := m.activityContainerID(m.Transcript.Blocks[selected])
	target := m.SelectedActivity
	if container != "" {
		target = container
	}
	viewportHeight := max(1, m.Height-len(m.screenContentHeader())-len(m.screenContentFooter()))
	rowsAfter := 0
	for i := len(m.Transcript.Blocks) - 1; i >= 0; i-- {
		block := m.Transcript.Blocks[i]
		count := m.Transcript.LineCount(block, m.Width)
		if block.ID == target {
			row := count / 2
			if container != "" {
				rendered, childOffset := RenderBlock(block, m.Transcript.Blocks, m.Width, m.streamingText, m.SelectedActivity, true)
				if childOffset >= 0 {
					row = len(WrapLines(rendered[:childOffset], m.Width))
				}
			}
			m.Transcript.ScrollOffset = max(0, rowsAfter+count-row-viewportHeight/2)
			break
		}
		rowsAfter += count
	}
}

func (m *Model) screenContentHeader() []string {
	if m.screenContent == nil {
		return nil
	}
	return m.screenContent.Header
}
func (m *Model) screenContentFooter() []string {
	if m.screenContent == nil {
		return nil
	}
	return m.screenContent.Footer
}

func (m *Model) invalidateActivity(id string) {
	if id == "" {
		return
	}
	if index := m.Transcript.Index(id); index >= 0 {
		m.Transcript.Invalidate(id)
		if container := m.activityContainerID(m.Transcript.Blocks[index]); container != "" {
			m.Transcript.Invalidate(container)
		}
	}
}

func (m *Model) activityContainerID(block TranscriptBlock) string {
	if block.ParentID == "" {
		return block.GroupID
	}
	if index := m.Transcript.Index(block.ParentID); index >= 0 && m.Transcript.Blocks[index].GroupID != "" {
		return m.Transcript.Blocks[index].GroupID
	}
	return block.ParentID
}

func parentActivityIsExpanded(block TranscriptBlock, blocks []TranscriptBlock) bool {
	for _, parent := range blocks {
		if parent.ID == block.ParentID {
			return !parent.Collapsed && (parent.GroupID == "" || activityGroupIsExpanded(parent, blocks))
		}
	}
	return false
}

func activityGroupIsExpanded(block TranscriptBlock, blocks []TranscriptBlock) bool {
	for _, group := range blocks {
		if group.ID == block.GroupID {
			return !group.Collapsed
		}
	}
	return false
}

func (m *Model) activateSelectedActivity() tea.Cmd {
	m.Transcript.SetRenderState(m.streamingText, m.SelectedActivity, m.TranscriptFocused)
	for index, block := range m.Transcript.Blocks {
		if block.ID != m.SelectedActivity {
			continue
		}
		if block.Kind == BlockActivityGroup {
			m.setActivityGroupCollapsed(index, !block.Collapsed)
			return nil
		}
		if block.Activity != nil && block.Activity.OutputRef != "" {
			return EmitAction(Action{Kind: ActionOpenOutput, Ref: block.Activity.OutputRef})
		}
		m.Transcript.Update(index, func(current *TranscriptBlock) { current.Collapsed = !current.Collapsed }, m.Width)
		return nil
	}
	return nil
}

func (m *Model) toggleReasoningBlocks() {
	allExpanded := true
	found := false
	for _, block := range m.Transcript.Blocks {
		if block.Kind == BlockAssistantMessage && block.Role == "reasoning" {
			found = true
			if block.Collapsed {
				allExpanded = false
				break
			}
		}
	}
	if !found {
		return
	}
	for index := range m.Transcript.Blocks {
		if m.Transcript.Blocks[index].Kind == BlockAssistantMessage && m.Transcript.Blocks[index].Role == "reasoning" {
			m.Transcript.Update(index, func(block *TranscriptBlock) { block.Collapsed = allExpanded }, m.Width)
		}
	}
}

func (m *Model) toggleActivityGroups() {
	allExpanded := true
	for _, block := range m.Transcript.Blocks {
		if block.Kind == BlockActivityGroup && block.Collapsed {
			allExpanded = false
			break
		}
	}
	for index := range m.Transcript.Blocks {
		if m.Transcript.Blocks[index].Kind == BlockActivityGroup {
			m.setActivityGroupCollapsed(index, allExpanded)
		}
	}
}

func (m *Model) setActivityGroupCollapsed(index int, collapsed bool) {
	groupID := m.Transcript.Blocks[index].ID
	m.Transcript.Update(index, func(block *TranscriptBlock) { block.Collapsed = collapsed }, m.Width)
	for i := range m.Transcript.Blocks {
		if m.Transcript.Blocks[i].GroupID == groupID {
			m.Transcript.Update(i, func(block *TranscriptBlock) { block.Collapsed = collapsed }, m.Width)
		}
	}
}

// InspectionView renders the active inspector within the supplied row budget.
func (m *Model) InspectionView(height int) []string { return m.inspection.view(m.Width, height) }

// PickerView renders the active picker within the supplied row budget.
func (m *Model) PickerView(height int) []string {
	if !m.HasPicker() {
		return nil
	}
	label := "Choose a project"
	switch m.Picker {
	case PickerConversation:
		label = "Choose a conversation"
	case PickerQueuedPrompt:
		label = "Edit a pending prompt"
	case PickerRewind:
		label = "Rewind to a checkpoint"
	case PickerModel:
		label = "Choose a model"
	case PickerTheme:
		label = "Choose a theme"
	case PickerMCP:
		label = "MCP servers"
	case PickerPermissions:
		label = "Permission rules"
	case PickerHooks:
		label = "Hooks"
	case PickerRewindMode:
		label = "Rewind mode"
	case PickerBGJobs:
		label = "Background jobs"
	case PickerConfig:
		label = "Configuration"
	case PickerSkills:
		label = "Skills"
	case PickerWorktrees:
		label = "Git worktrees"
	case PickerAgents:
		label = "Agents"
	case PickerStatusline:
		label = "Statusline badges"
	}
	filtered := filterChoices(m.Choices, m.PickerFilter)
	listHeight := height
	var preview []string
	if m.Picker == PickerSkills && len(filtered) > 0 && height >= 8 {
		idx := min(max(0, m.PickerCursor), len(filtered)-1)
		if detail := strings.TrimSpace(filtered[idx].Detail); detail != "" {
			preview = []string{"", mutedStyle.Render("Preview: " + cleanText(detail))}
			listHeight = max(3, height-len(preview))
		}
	}
	rows := RenderChoiceList(ChoiceList{
		Label:       label,
		Choices:     filtered,
		Cursor:      m.PickerCursor,
		Height:      listHeight,
		Width:       m.Width,
		FilterQuery: m.PickerFilter,
	})
	if len(preview) > 0 {
		rows = append(rows, preview...)
	}
	return rows
}

func (m *Model) previewThemeChoice(filtered []Choice) {
	if m.Picker != PickerTheme || len(filtered) == 0 {
		return
	}
	idx := min(max(0, m.PickerCursor), len(filtered)-1)
	if SetTheme(filtered[idx].ID) {
		if m.Composer != nil {
			m.Composer.RefreshTheme()
		}
		m.Transcript.ClearCache()
	}
}

func (m *Model) transcriptViewportHeight() int {
	return max(1, m.Height-len(m.screenContentHeader())-len(m.screenContentFooter()))
}

func (m *Model) updateTranscriptSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.SearchActive = false
		m.SearchQuery = ""
		m.SearchMatchIndex = 0
	case "enter":
		m.SearchActive = false
		if matches := m.Transcript.SearchMatches(m.SearchQuery); len(matches) > 0 {
			m.SearchMatchIndex = 0
			m.Transcript.ScrollToBlock(matches[0], m.transcriptViewportHeight(), m.Width)
		}
	case "backspace":
		if r := []rune(m.SearchQuery); len(r) > 0 {
			m.SearchQuery = string(r[:len(r)-1])
			m.SearchMatchIndex = 0
		}
	default:
		if msg.Text != "" && (msg.Mod == 0 || msg.Mod == tea.ModShift) {
			m.SearchQuery += msg.Text
			m.SearchMatchIndex = 0
			if matches := m.Transcript.SearchMatches(m.SearchQuery); len(matches) > 0 {
				m.Transcript.ScrollToBlock(matches[0], m.transcriptViewportHeight(), m.Width)
			}
		} else if msg.String() == "space" {
			m.SearchQuery += " "
			m.SearchMatchIndex = 0
		}
	}
	return m, nil
}

func (m *Model) jumpSearchMatch(delta int) {
	matches := m.Transcript.SearchMatches(m.SearchQuery)
	if len(matches) == 0 {
		return
	}
	m.SearchMatchIndex = (m.SearchMatchIndex + delta + len(matches)) % len(matches)
	m.Transcript.ScrollToBlock(matches[m.SearchMatchIndex], m.transcriptViewportHeight(), m.Width)
}

// TranscriptSearchView renders the active in-transcript search bar.
func (m *Model) TranscriptSearchView() string {
	matches := m.Transcript.SearchMatches(m.SearchQuery)
	status := "0 matches"
	if len(matches) > 0 {
		idx := min(max(0, m.SearchMatchIndex), len(matches)-1)
		status = fmt.Sprintf("%d/%d", idx+1, len(matches))
	}
	return mutedStyle.Render("search: ") + cleanText(m.SearchQuery) + mutedStyle.Render("  ("+status+")")
}

// ApprovalView renders the active approval within the supplied footer area.
func (m *Model) ApprovalView(height int) string {
	request := m.ActiveApproval()
	if request == nil || m.approvalModal == nil {
		return ""
	}
	modalHeight := min(max(2, m.Height/2), max(2, m.Height))
	return m.approvalModal.View(*request, m.Width, min(height, modalHeight))
}

// ApprovalActionRow renders the active approval's keyboard choices.
func (m *Model) ApprovalActionRow() string {
	request := m.ActiveApproval()
	if request == nil || m.approvalModal == nil {
		return "Resize terminal to decide"
	}
	return m.approvalModal.ActionRow(*request, max(1, m.Width))
}

// ApprovalEditing reports whether the active approval editor is open.
func (m *Model) ApprovalEditing() bool {
	return m.approvalModal != nil && m.approvalModal.Editing()
}

func (m *Model) reduce(event Event) tea.Cmd {
	at := event.At
	if at.IsZero() {
		at = time.Now()
	}
	switch event.Kind {
	case EventSnapshot:
		m.flushDelta()
		m.activeBlockID, m.streamingText, m.tickerActive = "", "", false
		m.streamingToolArgs = nil
		for i, b := range event.Blocks {
			if b.Work != nil {
				if old := m.Transcript.Index(b.ID); old >= 0 {
					event.Blocks[i].Collapsed = m.Transcript.Blocks[old].Collapsed
				}
			}
		}
		m.Transcript.Replace(mergeLiveGroups(event.Blocks))
		m.hasUnreadBelow = false
	case EventApprovalSnapshot:
		m.setApprovals(event.Approvals)
	case EventApprovalPending:
		if event.Approval != nil {
			approvals := append([]ApprovalRequest(nil), m.Approvals...)
			found := false
			for i := range approvals {
				if approvals[i].Generation == event.Approval.Generation {
					approvals[i], found = *event.Approval, true
					break
				}
			}
			if !found {
				approvals = append(approvals, *event.Approval)
			}
			m.setApprovals(approvals)
		}
	case EventApprovalResolved:
		approvals := make([]ApprovalRequest, 0, len(m.Approvals))
		for _, approval := range m.Approvals {
			if approval.Generation != event.ApprovalGeneration {
				approvals = append(approvals, approval)
			}
		}
		m.setApprovals(approvals)
	case EventPickerSnapshot:
		m.Picker = event.PickerKind
		m.PickerGen = event.PickerGeneration
		m.Choices = append(m.Choices[:0], event.Choices...)
		m.PickerCursor = 0
		m.PickerFilter = ""
		if event.PickerKind == PickerTheme {
			m.priorTheme = ActiveTheme()
		} else {
			m.priorTheme = ""
		}
	case EventPickerGeneration:
		m.PickerGen = event.PickerGeneration
	case EventPickerClosed:
		m.closePicker()
	case EventInspectionStart:
		m.inspection = inspectionState{Kind: event.InspectionKind, Generation: event.InspectionGeneration, Ref: event.InspectionRef, Loading: true}
	case EventInspectionPageLoading:
		if m.inspection.Generation == event.InspectionGeneration {
			m.inspection.Loading, m.inspection.Error = true, ""
			m.inspection.Scroll, m.inspection.Column = 0, 0
		}
	case EventOutputPage:
		if m.inspection.Generation == event.InspectionGeneration && m.inspection.Kind == InspectionOutput {
			m.inspection.Output = event.OutputPage
			m.inspection.Loading, m.inspection.Error = false, ""
		}
	case EventDiffResult:
		if m.inspection.Generation == event.InspectionGeneration && m.inspection.Kind == InspectionDiff {
			m.inspection.Diff = event.DiffView
			m.inspection.Loading, m.inspection.Error = false, ""
			m.inspection.SelectedFile, m.inspection.FileOpen, m.inspection.Scroll, m.inspection.Column = 0, false, 0, 0
		}
		if event.DiffView != nil {
			cp := event.DiffView.Stats
			m.diffStats = &cp
		}
	case EventInspectionFailure:
		if m.inspection.Generation == event.InspectionGeneration {
			m.inspection.Loading, m.inspection.Error = false, event.InspectionError
		}
	case EventInspectionClosed:
		if event.InspectionGeneration == 0 || m.inspection.Generation == event.InspectionGeneration {
			m.closeInspection()
		}
	case EventAssistantDelta:
		if event.Text == "" {
			return nil
		}
		m.finishReasoningStreaming()
		m.deltaBuffer.WriteString(event.Text)
		if m.activeBlockID == "" {
			block := TranscriptBlock{ID: m.newBlockID(), TurnID: event.TurnID, Kind: BlockAssistantMessage, Role: "assistant", Header: "Buddy", Streaming: true, CreatedAt: at}
			m.Transcript.Append(block, m.Width)
			m.activeBlockID = block.ID
		}
		m.markUnreadIfScrolled()
		if !m.tickerActive {
			m.tickerActive = true
			return tea.Tick(33*time.Millisecond, func(time.Time) tea.Msg { return FlushMsg{} })
		}
	case EventAssistantComplete:
		m.finishReasoningStreaming()
		m.flushDelta()
		content := event.Text
		if content == "" {
			content = m.streamingText
		}
		m.streamingText, m.tickerActive = "", false
		if i := m.Transcript.Index(m.activeBlockID); i >= 0 {
			m.Transcript.Update(i, func(block *TranscriptBlock) {
				block.Streaming = false
				if content != "" {
					block.Body = content
				}
			}, m.Width)
			m.activeBlockID = ""
		} else if content != "" {
			m.Transcript.Append(TranscriptBlock{ID: m.newBlockID(), TurnID: event.TurnID, Kind: BlockAssistantMessage, Role: "assistant", Header: "Buddy", Body: content, CreatedAt: at, Activity: event.Activity}, m.Width)
		}
		m.markUnreadIfScrolled()
	case EventReasoningDelta:
		if event.Text == "" {
			return nil
		}
		m.reasoningDeltaBuffer.WriteString(event.Text)
		if m.activeReasoningBlockID == "" {
			block := TranscriptBlock{
				ID:        m.newBlockID(),
				TurnID:    event.TurnID,
				Kind:      BlockAssistantMessage,
				Role:      "reasoning",
				Header:    "Thinking…",
				Streaming: true,
				Collapsed: true,
				CreatedAt: at,
			}
			m.Transcript.Append(block, m.Width)
			m.activeReasoningBlockID = block.ID
		}
		m.markUnreadIfScrolled()
		if !m.tickerActive {
			m.tickerActive = true
			return tea.Tick(33*time.Millisecond, func(time.Time) tea.Msg { return FlushMsg{} })
		}
	case EventReasoning:
		m.flushDelta()
		if strings.TrimSpace(event.Text) == "" {
			m.finishReasoningStreaming()
			return nil
		}
		if m.activeReasoningBlockID != "" {
			if idx := m.Transcript.Index(m.activeReasoningBlockID); idx >= 0 {
				m.Transcript.Update(idx, func(block *TranscriptBlock) {
					block.Streaming = false
					if strings.TrimSpace(block.Body) == "" {
						block.Body = event.Text
					}
				}, m.Width)
				m.activeReasoningBlockID = ""
				return nil
			}
			m.activeReasoningBlockID = ""
		}
		if n := len(m.Transcript.Blocks); n > 0 {
			last := m.Transcript.Blocks[n-1]
			if last.Kind == BlockAssistantMessage && last.Role == "reasoning" && (event.TurnID == "" || last.TurnID == event.TurnID) {
				m.Transcript.Update(n-1, func(block *TranscriptBlock) {
					if block.Body != "" && !strings.HasSuffix(block.Body, "\n") {
						block.Body += "\n"
					}
					block.Body += event.Text
				}, m.Width)
				return nil
			}
		}
		m.Transcript.Append(TranscriptBlock{
			ID:        m.newBlockID(),
			TurnID:    event.TurnID,
			Kind:      BlockAssistantMessage,
			Role:      "reasoning",
			Header:    "Thinking…",
			Body:      event.Text,
			Collapsed: true,
			CreatedAt: at,
		}, m.Width)
	case EventTodoUpdate:
		m.Todos = append([]TodoItem(nil), event.Todos...)
	case EventToolArgDelta:
		m.applyToolArgDelta(event)
	case EventActivityStarted:
		m.finishReasoningStreaming()
		if event.Activity == nil {
			return nil
		}
		a := *event.Activity
		a.Tool = cleanText(a.Tool)
		a.Summary = cleanText(a.Summary)
		a.Path = cleanText(a.Path)
		kind := BlockToolActivity
		if a.ParentIdentity != "" {
			kind = BlockSubagentActivity
		}
		header := a.Tool
		if header == "" {
			header = "tool"
		}
		if a.Path != "" {
			header += " " + FormatWorkspaceFileHyperlink(m.Metadata.Workspace, a.Path, a.Line)
		}
		// Reuse a pending streaming BlockToolActivity created by EventToolArgDelta.
		if a.Identity != "" {
			if existingIdx := m.activityBlock(a.Identity); existingIdx >= 0 && !m.Transcript.Blocks[existingIdx].Completed {
				m.Transcript.Update(existingIdx, func(b *TranscriptBlock) {
					if event.TurnID != "" {
						b.TurnID = event.TurnID
					}
					if a.Step > 0 {
						b.Step = a.Step
					}
					b.Header = "Running " + header
					b.Streaming = true
					if b.Activity == nil {
						b.Activity = &a
					} else {
						if a.Tool != "" {
							b.Activity.Tool = a.Tool
						}
						if a.Summary != "" {
							b.Activity.Summary = a.Summary
						}
						if a.Path != "" {
							b.Activity.Path = a.Path
						}
						if a.Line > 0 {
							b.Activity.Line = a.Line
						}
						if a.AgentName != "" {
							b.Activity.AgentName = a.AgentName
						}
						if a.ParentIdentity != "" {
							b.Activity.ParentIdentity = a.ParentIdentity
						}
						if a.Step > 0 {
							b.Activity.Step = a.Step
						}
					}
				}, m.Width)
				m.markUnreadIfScrolled()
				return nil
			}
		}
		groupID := ""
		if a.ParentIdentity == "" {
			groupID = m.activityGroup(event.TurnID, a.Step, at)
		}
		block := TranscriptBlock{ID: m.newBlockID(), TurnID: event.TurnID, GroupID: groupID, Step: a.Step, Kind: kind, Role: "tool", Header: "Running " + header, CreatedAt: at, Activity: &a}
		if kind == BlockSubagentActivity {
			block.Collapsed = true
			if parent := m.activityBlock(a.ParentIdentity); parent >= 0 {
				block.ParentID = m.Transcript.Blocks[parent].ID
				m.Transcript.Update(parent, func(b *TranscriptBlock) { b.Collapsed = true }, m.Width)
			} else {
				block.Header = "Detached child · " + block.Header
			}
		}
		m.Transcript.Append(block, m.Width)
		m.markUnreadIfScrolled()
	case EventActivityCompleted:
		if event.Activity == nil {
			return nil
		}
		activity := *event.Activity
		activity.Tool = cleanText(activity.Tool)
		activity.Summary = cleanText(activity.Summary)
		activity.Path = cleanText(activity.Path)
		if activity.Identity != "" && m.streamingToolArgs != nil {
			delete(m.streamingToolArgs, activity.Identity)
		}
		matched := false
		for i := len(m.Transcript.Blocks) - 1; i >= 0; i-- {
			block := m.Transcript.Blocks[i]
			if event.TurnID != "" && block.TurnID != event.TurnID || block.Activity == nil || activity.Identity == "" || block.Activity.Identity != activity.Identity {
				continue
			}
			m.completeActivity(i, event.Text, activity)
			matched = true
			break
		}
		if !matched {
			if activity.Identity == "" {
				if candidate := m.unambiguousActivity(event.TurnID, activity); candidate >= 0 {
					m.completeActivity(candidate, event.Text, activity)
					matched = true
				}
			}
			if !matched && (event.Text != "" || activity.ExitCode != nil) {
				kind := BlockToolActivity
				if activity.ParentIdentity != "" {
					kind = BlockSubagentActivity
				}
				tool := activity.Tool
				if tool == "" {
					tool = "tool"
				}
				mark := "Done"
				if activity.ExitCode != nil && *activity.ExitCode != 0 {
					mark = "Failed"
				}
				groupID := ""
				if activity.ParentIdentity == "" {
					groupID = m.activityGroup(event.TurnID, activity.Step, at)
				}
				block := TranscriptBlock{ID: m.newBlockID(), TurnID: event.TurnID, GroupID: groupID, Step: activity.Step, Kind: kind, Role: "tool", Header: mark + " " + tool, Body: event.Text, CreatedAt: at, Collapsed: defaultActivityCollapsed(activity, event.Text), Completed: true, Activity: &activity}
				if kind == BlockSubagentActivity {
					if parent := m.activityBlock(activity.ParentIdentity); parent >= 0 {
						block.ParentID = m.Transcript.Blocks[parent].ID
						m.Transcript.Update(parent, func(b *TranscriptBlock) { b.Collapsed = true }, m.Width)
					} else {
						block.Header = "Detached child · " + block.Header
					}
				}
				m.Transcript.Append(block, m.Width)
			}
		}
	case EventTurnFinished:
		m.flushDelta()
		m.finishStreaming()
		m.streamingText = ""
		m.streamingToolArgs = nil
		m.foldFinishedTurn(event.TurnID, at, false)
	case EventFailure:
		m.deltaBuffer.Reset()
		m.reasoningDeltaBuffer.Reset()
		m.streamingText = ""
		m.streamingToolArgs = nil
		m.finishStreaming()
		m.foldFinishedTurn(event.TurnID, at, true)
	case EventCompactionStatus:
		m.Transcript.Append(TranscriptBlock{ID: m.newBlockID(), TurnID: event.TurnID, Kind: BlockSystemStatus, Role: "system", Header: "System", Body: event.Text, CreatedAt: at}, m.Width)
		m.markUnreadIfScrolled()
	}
	return nil
}

func (m *Model) closePicker() {
	m.Picker = PickerNone
	m.PickerGen = 0
	m.Choices = nil
	m.PickerCursor = 0
	m.PickerFilter = ""
	m.priorTheme = ""
}

func (m *Model) setApprovals(approvals []ApprovalRequest) {
	oldGeneration := uint64(0)
	if active := m.ActiveApproval(); active != nil {
		oldGeneration = active.Generation
	}
	m.Approvals = append(m.Approvals[:0], approvals...)
	if len(m.Approvals) == 0 {
		m.approvalModal = nil
		return
	}
	if m.Approvals[0].Generation != oldGeneration || m.approvalModal == nil {
		m.approvalModal = NewApprovalModal(m.Approvals[0].ArgumentsJSON, m.Width, m.Height)
	}
}

func (m *Model) flushDelta() {
	if m.reasoningDeltaBuffer.Len() > 0 {
		text := m.reasoningDeltaBuffer.String()
		m.reasoningDeltaBuffer.Reset()
		if idx := m.Transcript.Index(m.activeReasoningBlockID); idx >= 0 {
			m.Transcript.Update(idx, func(block *TranscriptBlock) {
				block.Body += text
				block.Streaming = true
			}, m.Width)
		}
	}
	if m.deltaBuffer.Len() == 0 {
		return
	}
	text := m.deltaBuffer.String()
	m.deltaBuffer.Reset()
	if i := m.Transcript.Index(m.activeBlockID); i >= 0 {
		m.Transcript.Update(i, func(block *TranscriptBlock) { block.Body += text }, m.Width)
	}
	m.streamingText += text
}

func (m *Model) finishReasoningStreaming() {
	m.flushDelta()
	if m.activeReasoningBlockID == "" {
		return
	}
	if idx := m.Transcript.Index(m.activeReasoningBlockID); idx >= 0 {
		m.Transcript.Update(idx, func(block *TranscriptBlock) {
			block.Streaming = false
		}, m.Width)
	}
	m.activeReasoningBlockID = ""
}

func (m *Model) finishStreaming() {
	m.finishReasoningStreaming()
	if i := m.Transcript.Index(m.activeBlockID); i >= 0 {
		m.Transcript.Update(i, func(block *TranscriptBlock) { block.Streaming = false }, m.Width)
	}
	m.activeBlockID, m.tickerActive = "", false
}

func (m *Model) activityBlock(identity string) int {
	if identity == "" {
		return -1
	}
	for i := range m.Transcript.Blocks {
		if m.Transcript.Blocks[i].Activity != nil && m.Transcript.Blocks[i].Activity.Identity == identity {
			return i
		}
	}
	return -1
}

func (m *Model) activityGroup(turnID string, step int, at time.Time) string {
	// Keep adjacent calls together until a public message separates them.
	if step > 0 && turnID != "" {
		for i := len(m.Transcript.Blocks) - 1; i >= 0; i-- {
			b := m.Transcript.Blocks[i]
			if b.TurnID != turnID {
				break
			}
			if b.Kind == BlockToolActivity || b.Kind == BlockSubagentActivity {
				continue
			}
			if b.Kind == BlockActivityGroup && b.Work == nil && b.Step > 0 {
				return b.ID
			}
			break
		}
	}
	id := m.newBlockID()
	m.Transcript.Append(TranscriptBlock{ID: id, TurnID: turnID, Kind: BlockActivityGroup, Step: step, Header: "Tool activity", Collapsed: true, CreatedAt: at}, m.Width)
	return id
}

func (m *Model) completeActivity(index int, output string, activity Activity) {
	if started := m.Transcript.Blocks[index].Activity; started != nil {
		if activity.Identity == "" {
			activity.Identity = started.Identity
		}
		if activity.Summary == "" {
			activity.Summary = started.Summary
		}
		if activity.Path == "" {
			activity.Path = started.Path
		}
		if activity.Line == 0 {
			activity.Line = started.Line
		}
	}
	if activity.Step == 0 {
		activity.Step = m.Transcript.Blocks[index].Step
	}
	m.Transcript.Update(index, func(block *TranscriptBlock) {
		block.Body, block.Activity, block.Completed, block.Streaming, block.Collapsed = output, &activity, true, false, defaultActivityCollapsed(activity, output)
		name, mark := activity.Tool, "Done"
		if activity.ExitCode != nil && *activity.ExitCode != 0 {
			mark = "Failed"
		}
		if name != "" {
			header := mark + " " + name
			if activity.Path != "" {
				header += " " + FormatWorkspaceFileHyperlink(m.Metadata.Workspace, activity.Path, activity.Line)
			}
			block.Header = header
		}
	}, m.Width)
}

func (m *Model) unambiguousActivity(turnID string, activity Activity) int {
	candidate := -1
	for i := len(m.Transcript.Blocks) - 1; i >= 0; i-- {
		block := m.Transcript.Blocks[i]
		if block.Activity == nil || block.Completed || activity.Tool == "" || block.Activity.Tool != activity.Tool || block.Activity.ParentIdentity != activity.ParentIdentity || turnID != "" && block.TurnID != turnID {
			continue
		}
		step := activity.Step
		if step == 0 {
			step = block.Step
		}
		if step > 0 && block.Step != step {
			continue
		}
		if candidate >= 0 {
			return -1
		}
		candidate = i
	}
	return candidate
}

func (m *Model) newBlockID() string {
	m.blockSequence++
	return fmt.Sprintf("ui-block-%d", m.blockSequence)
}

// mergeLiveGroups applies the live grouping rule to per-step history snapshots.
func mergeLiveGroups(blocks []TranscriptBlock) []TranscriptBlock {
	out := make([]TranscriptBlock, 0, len(blocks))
	group := -1
	for _, b := range blocks {
		switch b.Kind {
		case BlockActivityGroup:
			if b.Work != nil || b.Step <= 0 || b.TurnID == "" {
				group = -1
				break
			}
			if group >= 0 && out[group].TurnID == b.TurnID {
				out[group].OmittedActivities += b.OmittedActivities
				continue
			}
			group = len(out)
		case BlockToolActivity, BlockSubagentActivity:
			if group >= 0 && b.TurnID == out[group].TurnID && b.GroupID != "" {
				b.GroupID = out[group].ID
			}
		default:
			group = -1
		}
		out = append(out, b)
	}
	return out
}

func (m *Model) focusedBlockText() string {
	if m.SelectedActivity == "" {
		return ""
	}
	idx := m.Transcript.Index(m.SelectedActivity)
	if idx < 0 {
		return ""
	}
	b := m.Transcript.Blocks[idx]
	if strings.TrimSpace(b.Body) != "" {
		return b.Body
	}
	return b.Header
}

func (m *Model) nextFocusedCodeBlock() string {
	text := m.focusedBlockText()
	blocks := extractCodeBlocks(text)
	if len(blocks) == 0 {
		return ""
	}
	if m.codeBlockCopyID != m.SelectedActivity {
		m.codeBlockCopyID = m.SelectedActivity
		m.codeBlockCopyIndex = 0
	}
	code := blocks[m.codeBlockCopyIndex%len(blocks)]
	m.codeBlockCopyIndex = (m.codeBlockCopyIndex + 1) % len(blocks)
	return code
}

func (m *Model) applyToolArgDelta(event Event) {
	id := ""
	toolName := ""
	if event.Activity != nil {
		id = event.Activity.Identity
		toolName = cleanText(event.Activity.Tool)
	}
	targetIdx := -1
	if id != "" {
		targetIdx = m.activityBlock(id)
	}
	if targetIdx < 0 && id != "" {
		// Auto-create a pending streaming BlockToolActivity when deltas arrive
		// before EventActivityStarted.
		at := event.At
		if at.IsZero() {
			at = time.Now()
		}
		headerTool := toolName
		if headerTool == "" {
			headerTool = "tool"
		}
		a := Activity{Identity: id, Tool: toolName}
		if event.Activity != nil {
			a.Step = event.Activity.Step
			a.Path = cleanText(event.Activity.Path)
			a.ParentIdentity = event.Activity.ParentIdentity
		}
		groupID := ""
		if a.ParentIdentity == "" {
			groupID = m.activityGroup(event.TurnID, a.Step, at)
		}
		block := TranscriptBlock{
			ID:        m.newBlockID(),
			TurnID:    event.TurnID,
			GroupID:   groupID,
			Step:      a.Step,
			Kind:      BlockToolActivity,
			Role:      "tool",
			Header:    "Running " + headerTool,
			Streaming: true,
			Collapsed: false,
			CreatedAt: at,
			Activity:  &a,
		}
		m.Transcript.Append(block, m.Width)
		targetIdx = len(m.Transcript.Blocks) - 1
		m.markUnreadIfScrolled()
	}
	if targetIdx < 0 {
		for i := len(m.Transcript.Blocks) - 1; i >= 0; i-- {
			b := m.Transcript.Blocks[i]
			if b.Kind == BlockToolActivity && !b.Completed {
				targetIdx = i
				if id == "" && b.Activity != nil {
					id = b.Activity.Identity
				}
				if toolName == "" && b.Activity != nil {
					toolName = b.Activity.Tool
				}
				break
			}
		}
	}
	if targetIdx < 0 {
		return
	}
	if toolName == "" && m.Transcript.Blocks[targetIdx].Activity != nil {
		toolName = m.Transcript.Blocks[targetIdx].Activity.Tool
	}

	// Accumulate JSON argument deltas per toolID.
	accumulated := event.Text
	if id != "" {
		if m.streamingToolArgs == nil {
			m.streamingToolArgs = make(map[string]string)
		}
		m.streamingToolArgs[id] += event.Text
		accumulated = m.streamingToolArgs[id]
	}

	preview := toolArgPreview(toolName, accumulated)
	diffPreview := streamingToolDiffPreview(toolName, accumulated)
	if preview == "" && diffPreview == "" {
		return
	}
	m.Transcript.Update(targetIdx, func(b *TranscriptBlock) {
		if b.Activity == nil {
			b.Activity = &Activity{Identity: id, Tool: toolName}
		}
		if preview != "" {
			b.Activity.Summary = preview
		}
		if diffPreview != "" {
			b.Body = diffPreview
			b.Streaming = true
			b.Collapsed = false
		}
	}, m.Width)
}

func streamingToolDiffPreview(toolName, rawArgs string) string {
	if toolName != "edit_file" && toolName != "apply_patch" {
		return ""
	}
	target := extractJSONStringUnescaped(rawArgs, "target", "old_string", "old_text", "search", "old")
	replacement := extractJSONStringUnescaped(rawArgs, "replacement", "new_string", "new_text", "replace", "new")
	if target == "" && replacement == "" && toolName == "apply_patch" {
		if synth := synthesizeToolDiff(toolName, rawArgs); synth != "" {
			return formatStreamingDiffLines(strings.Split(synth, "\n"))
		}
		patch := extractJSONStringUnescaped(rawArgs, "patch", "diff")
		if patch == "" {
			return ""
		}
		return formatStreamingDiffLines(strings.Split(patch, "\n"))
	}
	if target == "" && replacement == "" {
		return ""
	}
	var lines []string
	if target != "" {
		for _, l := range strings.Split(strings.TrimSuffix(target, "\n"), "\n") {
			lines = append(lines, "- "+l)
		}
	}
	if replacement != "" {
		for _, l := range strings.Split(strings.TrimSuffix(replacement, "\n"), "\n") {
			lines = append(lines, "+ "+l)
		}
	}
	return formatStreamingDiffLines(lines)
}

func formatStreamingDiffLines(lines []string) string {
	const maxLines = 8
	truncated := 0
	if len(lines) > maxLines {
		truncated = len(lines) - maxLines
		lines = lines[:maxLines]
	}
	t := currentTheme()
	addStyle := lipgloss.NewStyle().Foreground(pairColor(t.DiffAdd))
	delStyle := lipgloss.NewStyle().Foreground(pairColor(t.DiffDel))
	out := make([]string, 0, len(lines)+1)
	for _, l := range lines {
		cl := cleanText(l)
		switch {
		case strings.HasPrefix(cl, "+") && !strings.HasPrefix(cl, "+++"):
			out = append(out, "  "+addStyle.Render(cl))
		case strings.HasPrefix(cl, "-") && !strings.HasPrefix(cl, "---"):
			out = append(out, "  "+delStyle.Render(cl))
		default:
			out = append(out, "  "+mutedStyle.Render(cl))
		}
	}
	if truncated > 0 {
		out = append(out, fmt.Sprintf("  %s", mutedStyle.Render(fmt.Sprintf("… +%d more lines", truncated))))
	}
	return strings.Join(out, "\n")
}

func extractJSONStringUnescaped(s string, keys ...string) string {
	for _, k := range keys {
		needle := `"` + k + `"`
		idx := strings.Index(s, needle)
		if idx < 0 {
			continue
		}
		rest := strings.TrimLeft(s[idx+len(needle):], " \t\n\r")
		if !strings.HasPrefix(rest, ":") {
			continue
		}
		rest = strings.TrimLeft(rest[1:], " \t\n\r")
		if !strings.HasPrefix(rest, `"`) {
			continue
		}
		rest = rest[1:]
		var out strings.Builder
		escaped := false
		for i := 0; i < len(rest); i++ {
			ch := rest[i]
			if escaped {
				switch ch {
				case 'n':
					out.WriteByte('\n')
				case 'r':
					out.WriteByte('\r')
				case 't':
					out.WriteByte('\t')
				default:
					out.WriteByte(ch)
				}
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				break
			}
			out.WriteByte(ch)
		}
		if val := out.String(); val != "" {
			return val
		}
	}
	return ""
}

func toolArgPreview(toolName, rawDelta string) string {
	s := strings.TrimSpace(cleanText(rawDelta))
	if s == "" {
		return ""
	}
	// Extract a partial path/command value if present in streamed JSON fragment.
	hint := extractJSONStringHint(s, "path", "file_path", "file", "command", "query", "pattern")
	if hint == "" {
		hint = strings.Join(strings.Fields(s), " ")
		if len(hint) > 48 {
			hint = hint[:48] + "…"
		}
	}
	verb := "Running"
	switch toolName {
	case "edit_file", "write_file", "apply_patch", "notebook_edit":
		verb = "Editing"
	case "read_file":
		verb = "Reading"
	case "search_files", "grep", "glob":
		verb = "Searching"
	case "list_directory":
		verb = "Listing"
	}
	return verb + " " + hint + "…"
}

func extractJSONStringHint(s string, keys ...string) string {
	for _, k := range keys {
		needle := `"` + k + `"`
		idx := strings.Index(s, needle)
		if idx < 0 {
			continue
		}
		rest := strings.TrimLeft(s[idx+len(needle):], " \t\n\r")
		if !strings.HasPrefix(rest, ":") {
			continue
		}
		rest = strings.TrimLeft(rest[1:], " \t\n\r")
		if !strings.HasPrefix(rest, `"`) {
			continue
		}
		rest = rest[1:]
		var out strings.Builder
		escaped := false
		for i := 0; i < len(rest); i++ {
			ch := rest[i]
			if escaped {
				out.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				break
			}
			out.WriteByte(ch)
			if out.Len() >= 48 {
				break
			}
		}
		if val := strings.TrimSpace(out.String()); val != "" {
			return val
		}
	}
	return ""
}
