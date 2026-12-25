package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// SideChatMessage is a single Q&A message inside the /btw side chat drawer.
type SideChatMessage struct {
	Role      string // "user" or "assistant"
	Content   string
	CreatedAt time.Time
}

// SideChatState holds state for the floating or split /btw side chat pane.
type SideChatState struct {
	Open         bool
	Messages     []SideChatMessage
	Loading      bool
	Scroll       int
	Input        string
	SpinnerPhase int
	Copied       bool
}

// OpenSideChat opens the /btw side chat drawer or split pane.
func (m *Model) OpenSideChat() {
	m.sideChat.Open = true
	m.sideChat.Copied = false
}

// CloseSideChat dismisses the /btw side chat without touching the main transcript.
func (m *Model) CloseSideChat() {
	m.sideChat.Open = false
	m.sideChat.Copied = false
}

// HasSideChat reports whether the /btw side chat is currently open.
func (m *Model) HasSideChat() bool {
	return m.sideChat.Open
}

// SideChat returns a copy of the current side chat state.
func (m *Model) SideChat() SideChatState {
	cp := m.sideChat
	cp.Messages = append([]SideChatMessage(nil), m.sideChat.Messages...)
	return cp
}

// AddSideChatMessage appends a message to the side chat conversation.
func (m *Model) AddSideChatMessage(role, content string) {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "assistant"
	}
	m.sideChat.Messages = append(m.sideChat.Messages, SideChatMessage{
		Role:      role,
		Content:   content,
		CreatedAt: time.Now(),
	})
	if role == "assistant" {
		m.sideChat.Loading = false
	}
	m.sideChat.Copied = false
	m.sideChat.Scroll = 0
}

// SetSideChatLoading toggles the live "Thinking…" indicator inside the side chat.
func (m *Model) SetSideChatLoading(loading bool) {
	m.sideChat.Loading = loading
}

// ClearSideChat removes all messages from the side chat while preserving Open state.
func (m *Model) ClearSideChat() {
	m.sideChat.Messages = nil
	m.sideChat.Loading = false
	m.sideChat.Scroll = 0
	m.sideChat.Input = ""
	m.sideChat.Copied = false
}

// LatestSideChatAnswer returns the most recent assistant answer in the side chat.
func (m *Model) LatestSideChatAnswer() string {
	for i := len(m.sideChat.Messages) - 1; i >= 0; i-- {
		if m.sideChat.Messages[i].Role == "assistant" && strings.TrimSpace(m.sideChat.Messages[i].Content) != "" {
			return m.sideChat.Messages[i].Content
		}
	}
	return ""
}

func (m *Model) updateSideChatKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	sc := &m.sideChat
	switch msg.String() {
	case "esc":
		m.CloseSideChat()
		return m, nil
	case "up":
		sc.Scroll++
		return m, nil
	case "down":
		sc.Scroll = max(0, sc.Scroll-1)
		return m, nil
	case "pgup":
		sc.Scroll += max(1, m.Height/2)
		return m, nil
	case "pgdown":
		sc.Scroll = max(0, sc.Scroll-max(1, m.Height/2))
		return m, nil
	case "backspace":
		if r := []rune(sc.Input); len(r) > 0 {
			sc.Input = string(r[:len(r)-1])
		}
		sc.Copied = false
		return m, nil
	case "enter":
		prompt := strings.TrimSpace(sc.Input)
		if prompt == "" {
			return m, nil
		}
		sc.Input = ""
		sc.Copied = false
		sc.Messages = append(sc.Messages, SideChatMessage{
			Role:      "user",
			Content:   prompt,
			CreatedAt: time.Now(),
		})
		sc.Loading = true
		sc.Scroll = 0
		return m, EmitAction(Action{
			Kind:   ActionSendSideChat,
			Prompt: prompt,
		})
	case "alt+c", "ctrl+y":
		if ans := m.LatestSideChatAnswer(); ans != "" {
			sc.Copied = true
			return m, EmitAction(Action{
				Kind:   ActionCopyFocusedBlock,
				Prompt: ans,
			})
		}
		return m, nil
	case "space", " ":
		sc.Input += " "
		sc.Copied = false
		return m, nil
	default:
		if msg.Text != "" && (msg.Mod == 0 || msg.Mod == tea.ModShift) {
			sc.Input += msg.Text
			sc.Copied = false
		}
		return m, nil
	}
}

// SideChatView renders the /btw side chat pane within width x height.
func (m *Model) SideChatView(width, height int) []string {
	if !m.sideChat.Open || height <= 0 || width <= 0 {
		return nil
	}
	sc := &m.sideChat
	innerW := max(1, width-4)
	innerH := max(1, height-2)

	headerLine := titleStyle.Render("Side Chat · /btw")
	if sc.Copied {
		headerLine += mutedStyle.Render("  copied")
	}

	var msgLines []string
	if len(sc.Messages) == 0 && !sc.Loading {
		msgLines = append(msgLines, mutedStyle.Render("Ask a quick side question without leaving this thread."))
	}
	for _, msg := range sc.Messages {
		if msg.Role == "user" {
			prefix := "› "
			for i, l := range strings.Split(ansi.Wrap(cleanText(msg.Content), max(1, innerW-2), ""), "\n") {
				if i > 0 {
					prefix = "  "
				}
				msgLines = append(msgLines, chatStyle.Width(innerW).Render(prefix+l))
			}
			msgLines = append(msgLines, "")
			continue
		}
		body := cleanText(msg.Content)
		if rendered, err := RenderMarkdown(body, max(1, innerW-2)); err == nil {
			body = strings.TrimLeft(rendered, "\n")
		}
		for _, l := range strings.Split(body, "\n") {
			msgLines = append(msgLines, ansi.Truncate(l, innerW, "…"))
		}
		msgLines = append(msgLines, "")
	}
	if sc.Loading {
		sc.SpinnerPhase++
		msgLines = append(msgLines, "◆ "+renderShimmer("Thinking…", sc.SpinnerPhase))
	}

	inputLine := "› " + cleanText(sc.Input) + "▌"
	if ansi.StringWidth(inputLine) > innerW {
		inputLine = ansi.Cut(inputLine, ansi.StringWidth(inputLine)-innerW, ansi.StringWidth(inputLine))
	}
	hintLine := mutedStyle.Render(ansi.Truncate("Enter send · ↑/↓ scroll · Alt+C copy · Esc close", innerW, "…"))

	reserved := 4 // header + blank + input + hint
	availMsg := max(0, innerH-reserved)
	maxScroll := max(0, len(msgLines)-availMsg)
	sc.Scroll = max(0, min(sc.Scroll, maxScroll))
	end := len(msgLines) - sc.Scroll
	start := max(0, end-availMsg)

	var content []string
	content = append(content, ansi.Truncate(headerLine, innerW, "…"))
	if innerH >= 2 {
		content = append(content, strings.Repeat("─", innerW))
	}
	if availMsg > 0 {
		visible := msgLines[start:end]
		content = append(content, visible...)
		for len(content) < 2+availMsg {
			content = append(content, "")
		}
	}
	if len(content) < innerH-1 {
		content = append(content, chatStyle.Width(innerW).Render(inputLine))
	}
	if len(content) < innerH {
		content = append(content, hintLine)
	}
	if len(content) > innerH {
		content = content[:innerH]
	}

	border := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(pairColor(currentTheme().Muted)).
		Padding(0, 1).
		Width(max(1, width-2))
	rendered := border.Render(strings.Join(content, "\n"))
	lines := strings.Split(rendered, "\n")
	for len(lines) < height {
		lines = append(lines, strings.Repeat(" ", width))
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	return lines
}

func sideChatSplitWidths(width int) (mainW, sideW int) {
	sideW = min(max(36, width*38/100), width-50)
	mainW = max(20, width-sideW-1)
	return mainW, sideW
}

// composeSideChatLayout renders the side chat as a right-hand split pane when width >= 120,
// or as a centered floating drawer overlay on narrower terminals.
func (m *Model) composeSideChatLayout(mainBody []string, width, height int) []string {
	if height <= 0 {
		return nil
	}
	if width >= 120 {
		mainW, sideW := sideChatSplitWidths(width)
		sideLines := m.SideChatView(sideW, height)
		out := make([]string, height)
		for i := 0; i < height; i++ {
			left := ""
			if i < len(mainBody) {
				left = mainBody[i]
			}
			left = padOrTruncate(left, mainW)
			right := ""
			if i < len(sideLines) {
				right = sideLines[i]
			}
			out[i] = left + " " + right
		}
		return out
	}
	// Floating drawer overlay on narrower terminals.
	drawerW := min(max(28, width-4), 84)
	drawerH := min(max(8, height-2), height)
	drawer := m.SideChatView(drawerW, drawerH)
	top := max(0, (height-drawerH)/2)
	left := max(0, (width-drawerW)/2)

	out := make([]string, height)
	for i := 0; i < height; i++ {
		base := ""
		if i < len(mainBody) {
			base = mainBody[i]
		}
		if i < top || i >= top+len(drawer) {
			out[i] = ansi.Truncate(base, width, "…")
			continue
		}
		prefix := ansi.Cut(padOrTruncate(base, width), 0, left)
		suffix := ansi.Cut(padOrTruncate(base, width), left+drawerW, width)
		out[i] = prefix + drawer[i-top] + suffix
	}
	return out
}
