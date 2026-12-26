package tui

import (
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
)

const (
	hugePasteLineThreshold = 8
	hugePasteCharThreshold = 1000
)

// Composer owns prompt editing, history navigation, kill-ring, paste pills,
// image chips, reverse history search, and inline completion.
type Composer struct {
	Editor   textarea.Model
	History  *InputHistoryRing
	Commands SlashCommandRegistry

	AttachedImages []string
	imagePreviews  map[string]imagePreview
	KillRing       string

	ReverseSearchActive bool
	ReverseSearchQuery  string
	ReverseSearchMatch  string
	reverseSearchIndex  int
	reverseSearchDraft  string

	pastedBlocks map[string]string
	pasteSeq     int

	symbols          []string
	fileIndex        FileIndex
	completionKind   string
	commandMatches   []SlashCommand
	fileMatches      []string
	completionCursor int
	completionStart  int
	completionEnd    int

	vimMode         bool
	vimInsert       bool
	vimPending      string
	vimCount        int
	vimUndo         []string
	vimVisual       bool
	vimVisualStart  int
	vimLastFind     rune
	vimLastFindMode string
}

// NewComposer creates a focused composer with the supplied history store.
func NewComposer(history *InputHistoryRing) *Composer {
	input := textarea.New()
	input.ShowLineNumbers = false
	input.Placeholder = "What should we figure out?"
	// Let the editor grow before it scrolls. Keep the draft limit independent
	// of the number of rows available on screen.
	input.DynamicHeight = true
	input.MaxContentHeight = math.MaxInt
	styles := textarea.DefaultStyles(!isLightTerminal())
	styles.Cursor.Blink = false
	styles.Focused.EndOfBuffer = composerStyle
	styles.Focused.Text = composerStyle
	styles.Focused.CursorLine = composerStyle
	styles.Focused.Prompt = composerStyle.Foreground(accentColor)
	styles.Focused.Placeholder = chatStyle.Foreground(pairColor(currentTheme().Placeholder))
	styles.Blurred = styles.Focused
	input.SetStyles(styles)
	input.Prompt = "› "
	input.SetVirtualCursor(true)
	input.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"), key.WithHelp("shift+enter/alt+enter/ctrl+j", "new line"))
	input.Focus()
	c := &Composer{Editor: input, History: history}
	c.Resize(80, 24)
	return c
}

// RefreshTheme updates composer styles after a runtime terminal background change.
func (c *Composer) RefreshTheme() {
	styles := textarea.DefaultStyles(!isLightTerminal())
	styles.Cursor.Blink = false
	styles.Focused.EndOfBuffer = composerStyle
	styles.Focused.Text = composerStyle
	styles.Focused.CursorLine = composerStyle
	styles.Focused.Prompt = composerStyle.Foreground(accentColor)
	styles.Focused.Placeholder = chatStyle.Foreground(pairColor(currentTheme().Placeholder))
	styles.Blurred = styles.Focused
	c.Editor.SetStyles(styles)
}

// Resize updates the editor width and bounds its height to the terminal.
func (c *Composer) Resize(width, terminalHeight int) {
	width = max(1, width)
	gutter := min(2, width-1)
	c.Editor.SetPromptFunc(gutter, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 && gutter > 0 {
			return "›" + strings.Repeat(" ", gutter-1)
		}
		return strings.Repeat(" ", gutter)
	})

	maxRows := min(12, terminalHeight/3)
	if width < 80 || terminalHeight < 24 {
		maxRows = 3
	}
	if terminalHeight < 12 {
		maxRows = 1
	} else if width < 40 {
		maxRows = 2
	}
	c.Editor.MaxHeight = maxRows
	c.Editor.SetWidth(max(1, width-1))
}

// SetSymbols installs workspace symbols used alongside files for @ completion.
func (c *Composer) SetSymbols(symbols []string) {
	c.symbols = append([]string(nil), symbols...)
}

type imagePreview struct {
	mimeType   string
	base64Data string
}

// AddImage attaches an image path chip to the composer draft.
func (c *Composer) AddImage(path string) {
	c.AddImageWithPreview(path, "", "")
}

// AddImageWithPreview attaches an image chip along with optional base64 preview
// data rendered inline on Kitty/iTerm2/WezTerm terminals.
func (c *Composer) AddImageWithPreview(label, mimeType, base64Data string) {
	label = strings.TrimSpace(label)
	if label == "" {
		return
	}
	c.AttachedImages = append(c.AttachedImages, label)
	if strings.TrimSpace(base64Data) != "" {
		if c.imagePreviews == nil {
			c.imagePreviews = make(map[string]imagePreview)
		}
		c.imagePreviews[label] = imagePreview{
			mimeType:   strings.TrimSpace(mimeType),
			base64Data: base64Data,
		}
	}
}

// RemoveImage removes the attached image chip at index.
func (c *Composer) RemoveImage(index int) {
	if index < 0 || index >= len(c.AttachedImages) {
		return
	}
	label := c.AttachedImages[index]
	c.AttachedImages = append(c.AttachedImages[:index], c.AttachedImages[index+1:]...)
	if c.imagePreviews != nil {
		delete(c.imagePreviews, label)
	}
}

// ClearImages removes all attached image chips.
func (c *Composer) ClearImages() {
	c.AttachedImages = nil
	c.imagePreviews = nil
}

// ImageChipsView renders subtle attachment pills for AttachedImages, emitting
// an inline thumbnail sequence alongside the chip when the terminal supports it.
func (c *Composer) ImageChipsView() string {
	if len(c.AttachedImages) == 0 {
		return ""
	}
	proto := DetectGraphicsProtocol()
	pills := make([]string, 0, len(c.AttachedImages))
	for _, img := range c.AttachedImages {
		name := filepath.Base(img)
		if name == "" || name == "." || name == "/" {
			name = img
		}
		chip := mutedStyle.Render("[img: " + cleanText(name) + "]")
		if proto != GraphicsNone && c.imagePreviews != nil {
			if preview, ok := c.imagePreviews[img]; ok {
				if seq := FormatInlineImage(preview.mimeType, preview.base64Data, 20); seq != "" {
					chip = seq + " " + chip
				}
			}
		}
		pills = append(pills, chip)
	}
	return strings.Join(pills, " ")
}

// Value returns the editor text with any collapsed paste pills transparently expanded.
func (c *Composer) Value() string {
	val := c.Editor.Value()
	if len(c.pastedBlocks) == 0 {
		return val
	}
	for token, raw := range c.pastedBlocks {
		val = strings.ReplaceAll(val, token, raw)
	}
	return val
}

// Submit expands any paste pills, trims whitespace, and resets the editor draft.
func (c *Composer) Submit() string {
	val := strings.TrimSpace(c.Value())
	c.Editor.Reset()
	c.pastedBlocks = nil
	c.pasteSeq = 0
	c.ClearCompletion()
	return val
}

// HandlePaste collapses large bracketed pastes into a compact pill placeholder.
// It returns true if the paste was collapsed and already inserted into the editor.
func (c *Composer) HandlePaste(content string, width, terminalHeight int) bool {
	if content == "" {
		return false
	}
	lines := strings.Count(content, "\n") + 1
	chars := utf8.RuneCountInString(content)
	if lines <= hugePasteLineThreshold && chars <= hugePasteCharThreshold {
		return false
	}
	c.pasteSeq++
	token := fmt.Sprintf("[Pasted text #%d +%d lines]", c.pasteSeq, lines)
	if c.pastedBlocks == nil {
		c.pastedBlocks = make(map[string]string)
	}
	c.pastedBlocks[token] = content
	c.insertAtCursor(token, width, terminalHeight)
	return true
}

// SetValue replaces the draft, moves the cursor to its end, and resizes.
func (c *Composer) SetValue(value string, width, terminalHeight int) {
	c.Editor.SetValue(value)
	c.Editor.CursorEnd()
	c.Resize(width, terminalHeight)
}

// Reset clears the draft, paste pills, and returns the editor to its compact height.
func (c *Composer) Reset(width, terminalHeight int) {
	c.Editor.Reset()
	c.pastedBlocks = nil
	c.pasteSeq = 0
	c.ClearCompletion()
	c.Resize(width, terminalHeight)
}

// StartReverseSearch opens interactive reverse history search over InputHistoryRing.
func (c *Composer) StartReverseSearch() {
	if !c.ReverseSearchActive {
		c.ReverseSearchActive = true
		c.ReverseSearchQuery = ""
		c.reverseSearchDraft = c.Editor.Value()
		c.reverseSearchIndex = -1
		if c.History != nil {
			if match, idx, ok := c.History.SearchBackward("", -1); ok {
				c.ReverseSearchMatch = match
				c.reverseSearchIndex = idx
			} else {
				c.ReverseSearchMatch = ""
			}
		} else {
			c.ReverseSearchMatch = ""
		}
		return
	}
	// Pressing Ctrl+R while active cycles to older matches.
	if c.History == nil {
		return
	}
	start := c.reverseSearchIndex - 1
	if start < 0 {
		start = -1
		return
	}
	if match, idx, ok := c.History.SearchBackward(c.ReverseSearchQuery, start); ok {
		c.ReverseSearchMatch = match
		c.reverseSearchIndex = idx
	}
}

// HandleReverseSearchKey handles key events while ReverseSearchActive is true.
// Returns true if the key was consumed.
func (c *Composer) HandleReverseSearchKey(msg tea.KeyPressMsg, width, terminalHeight int) bool {
	if !c.ReverseSearchActive {
		return false
	}
	switch msg.String() {
	case "ctrl+r":
		c.StartReverseSearch()
		return true
	case "esc":
		c.ReverseSearchActive = false
		c.ReverseSearchQuery = ""
		c.ReverseSearchMatch = ""
		c.reverseSearchIndex = -1
		c.SetValue(c.reverseSearchDraft, width, terminalHeight)
		c.reverseSearchDraft = ""
		return true
	case "enter":
		match := c.ReverseSearchMatch
		c.ReverseSearchActive = false
		c.ReverseSearchQuery = ""
		c.ReverseSearchMatch = ""
		c.reverseSearchIndex = -1
		c.reverseSearchDraft = ""
		if match != "" {
			c.SetValue(match, width, terminalHeight)
		}
		return true
	case "backspace":
		if r := []rune(c.ReverseSearchQuery); len(r) > 0 {
			c.ReverseSearchQuery = string(r[:len(r)-1])
			c.refreshReverseSearchMatch()
		}
		return true
	default:
		if msg.Text != "" && (msg.Mod == 0 || msg.Mod == tea.ModShift) {
			c.ReverseSearchQuery += msg.Text
			c.refreshReverseSearchMatch()
			return true
		}
		if msg.String() == "space" {
			c.ReverseSearchQuery += " "
			c.refreshReverseSearchMatch()
			return true
		}
	}
	return true
}

func (c *Composer) refreshReverseSearchMatch() {
	if c.History == nil {
		c.ReverseSearchMatch = ""
		c.reverseSearchIndex = -1
		return
	}
	if match, idx, ok := c.History.SearchBackward(c.ReverseSearchQuery, -1); ok {
		c.ReverseSearchMatch = match
		c.reverseSearchIndex = idx
	} else {
		c.ReverseSearchMatch = ""
		c.reverseSearchIndex = -1
	}
}

// ReverseSearchView renders the active reverse-search prompt line.
func (c *Composer) ReverseSearchView() string {
	if !c.ReverseSearchActive {
		return ""
	}
	match := c.ReverseSearchMatch
	if match == "" {
		match = "(no match)"
	}
	return mutedStyle.Render(fmt.Sprintf("(reverse-i-search)`%s': ", cleanText(c.ReverseSearchQuery))) + cleanText(strings.ReplaceAll(match, "\n", " "))
}

// Update processes an editor message and refreshes completion after edits.
func (c *Composer) Update(msg tea.Msg, width, terminalHeight int, workspace string) tea.Cmd {
	if keyMsg, ok := msg.(tea.KeyPressMsg); ok {
		if c.handleKillRingKey(keyMsg, width, terminalHeight) {
			c.UpdateCompletion(workspace)
			return nil
		}
	}
	beforeValue, beforeLine, beforeLineInfo := c.Editor.Value(), c.Editor.Line(), c.Editor.LineInfo()
	var cmd tea.Cmd
	c.Editor, cmd = c.Editor.Update(msg)
	c.Resize(width, terminalHeight)
	if beforeValue != c.Editor.Value() || beforeLine != c.Editor.Line() || beforeLineInfo != c.Editor.LineInfo() {
		if scanCmd := c.updateCompletionInternal(workspace, true); scanCmd != nil {
			return tea.Batch(cmd, scanCmd)
		}
	}
	return cmd
}

func (c *Composer) handleKillRingKey(msg tea.KeyPressMsg, width, terminalHeight int) bool {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	switch msg.String() {
	case "ctrl+u":
		lineStart := strings.LastIndexByte(text[:offset], '\n') + 1
		if lineStart == offset {
			return true
		}
		c.KillRing = text[lineStart:offset]
		newText := text[:lineStart] + text[offset:]
		c.setTextAndCursor(newText, lineStart, width, terminalHeight)
		return true
	case "ctrl+k":
		relEnd := strings.IndexByte(text[offset:], '\n')
		lineEnd := len(text)
		if relEnd >= 0 {
			lineEnd = offset + relEnd
		}
		if lineEnd == offset {
			return true
		}
		c.KillRing = text[offset:lineEnd]
		newText := text[:offset] + text[lineEnd:]
		c.setTextAndCursor(newText, offset, width, terminalHeight)
		return true
	case "ctrl+w":
		start := offset
		runes := []rune(text[:offset])
		i := len(runes)
		for i > 0 && unicode.IsSpace(runes[i-1]) {
			i--
		}
		for i > 0 && !unicode.IsSpace(runes[i-1]) {
			i--
		}
		start = len(string(runes[:i]))
		if start == offset {
			return true
		}
		c.KillRing = text[start:offset]
		newText := text[:start] + text[offset:]
		c.setTextAndCursor(newText, start, width, terminalHeight)
		return true
	case "ctrl+y":
		if c.KillRing == "" {
			return true
		}
		c.insertAtCursor(c.KillRing, width, terminalHeight)
		return true
	default:
		return false
	}
}

func (c *Composer) cursorByteOffset(text string) int {
	lines := strings.Split(text, "\n")
	line := min(c.Editor.Line(), max(0, len(lines)-1))
	lineStart := 0
	for i := 0; i < line; i++ {
		lineStart += len(lines[i]) + 1
	}
	info := c.Editor.LineInfo()
	runes := []rune(lines[line])
	col := min(len(runes), info.StartColumn+info.ColumnOffset)
	return lineStart + len(string(runes[:col]))
}

func (c *Composer) insertAtCursor(insert string, width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	newText := text[:offset] + insert + text[offset:]
	c.setTextAndCursor(newText, offset+len(insert), width, terminalHeight)
}

func (c *Composer) setTextAndCursor(newText string, cursorByte, width, terminalHeight int) {
	cursorByte = max(0, min(len(newText), cursorByte))
	prefix := newText[:cursorByte]
	targetLine := strings.Count(prefix, "\n")
	lineStart := strings.LastIndexByte(prefix, '\n') + 1
	targetCol := utf8.RuneCountInString(prefix[lineStart:])

	c.Editor.SetValue(newText)
	c.Editor.MoveToBegin()
	for i := 0; i < len(newText)+1 && c.Editor.Line() < targetLine; i++ {
		c.Editor.CursorDown()
	}
	c.Editor.SetCursorColumn(targetCol)
	c.Resize(width, terminalHeight)
}

// UpdateCompletion matches the current word against commands, workspace files, or symbols.
func (c *Composer) UpdateCompletion(workspace string) {
	_ = c.updateCompletionInternal(workspace, false)
}

func (c *Composer) updateCompletionInternal(workspace string, asyncScan bool) tea.Cmd {
	text := c.Editor.Value()
	line := c.Editor.Line()
	lines := strings.Split(text, "\n")
	if line >= len(lines) {
		c.completionKind = ""
		return nil
	}
	current := lines[line]
	runes := []rune(current)
	lineInfo := c.Editor.LineInfo()
	cursor := min(len(runes), lineInfo.StartColumn+lineInfo.ColumnOffset)
	start, end := cursor, cursor
	for start > 0 && runes[start-1] != ' ' && runes[start-1] != '\t' {
		start--
	}
	for end < len(runes) && runes[end] != ' ' && runes[end] != '\t' {
		end++
	}
	word := string(runes[start:cursor])
	lineStart := 0
	for i := 0; i < line; i++ {
		lineStart += len(lines[i]) + 1
	}
	c.completionStart = lineStart + len(string(runes[:start]))
	c.completionEnd = lineStart + len(string(runes[:end]))
	c.completionCursor = 0
	if strings.HasPrefix(current, "/theme ") && start > 0 {
		prefix := strings.ToLower(word)
		c.commandMatches = nil
		for _, name := range ThemeNames() {
			if strings.HasPrefix(name, prefix) {
				desc := ""
				if p, ok := ThemePresetByName(name); ok {
					desc = p.Description
				}
				c.commandMatches = append(c.commandMatches, SlashCommand{Name: name, Description: desc})
			}
		}
		c.fileMatches = nil
		c.completionKind = "command"
		if len(c.commandMatches) == 0 {
			c.completionKind = ""
		}
		return nil
	}
	if strings.HasPrefix(word, "/") {
		c.commandMatches = c.Commands.Match(word)
		c.fileMatches = nil
		c.completionKind = "command"
		if len(c.commandMatches) == 0 {
			c.completionKind = ""
		}
		return nil
	}
	if strings.HasPrefix(word, "@") {
		query := strings.TrimPrefix(word, "@")
		var scanCmd tea.Cmd
		var matches []string
		if asyncScan && workspace != "" && !c.fileIndex.HasFiles(workspace) {
			if fn := c.fileIndex.StartAsyncScan(workspace); fn != nil {
				scanCmd = func() tea.Msg { return fn() }
			}
		} else {
			matches = c.fileIndex.Search(workspace, query, 50)
		}
		symbolMatches := matchSymbols(c.symbols, query, 20)
		if len(symbolMatches) > 0 {
			matches = append(matches, symbolMatches...)
		}
		c.fileMatches = matches
		c.commandMatches = nil
		c.completionKind = "file"
		if len(c.fileMatches) == 0 {
			c.completionKind = ""
		}
		return scanCmd
	}
	c.completionKind = ""
	return nil
}

func matchSymbols(symbols []string, query string, limit int) []string {
	if len(symbols) == 0 || limit <= 0 {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		out := make([]string, min(limit, len(symbols)))
		copy(out, symbols[:len(out)])
		return out
	}
	type ranked struct {
		name  string
		score int
	}
	var matches []ranked
	for _, s := range symbols {
		if score, ok := fuzzyMatchScore(q, s); ok {
			matches = append(matches, ranked{name: s, score: score})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].name < matches[j].name
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.name
	}
	return out
}

// ClearCompletion dismisses suggestions and resets their selection state.
func (c *Composer) ClearCompletion() {
	c.completionKind = ""
	c.commandMatches = nil
	c.fileMatches = nil
	c.completionCursor = 0
	c.completionStart = 0
	c.completionEnd = 0
}

// CompletionKind reports whether commands or files are currently suggested.
func (c *Composer) CompletionKind() string { return c.completionKind }

// CompletionCommands returns the current slash-command matches.
func (c *Composer) CompletionCommands() []SlashCommand { return c.commandMatches }

// CompletionFiles returns the current workspace file and symbol matches.
func (c *Composer) CompletionFiles() []string { return c.fileMatches }

// CompletionCursor reports the selected suggestion index.
func (c *Composer) CompletionCursor() int { return c.completionCursor }

// CompletionCount reports the number of current suggestions.
func (c *Composer) CompletionCount() int {
	if c.completionKind == "file" {
		return len(c.fileMatches)
	}
	return len(c.commandMatches)
}

// MoveCompletion advances or reverses the selected suggestion.
func (c *Composer) MoveCompletion(step int) {
	items := c.CompletionCount()
	if items > 0 {
		c.completionCursor = (c.completionCursor + step + items) % items
	}
}

// AcceptCompletion inserts the selected match and reports whether the key was consumed.
func (c *Composer) AcceptCompletion(enter bool) bool {
	if c.CompletionCount() == 0 {
		return false
	}
	if c.completionKind == "file" {
		match := c.fileMatches[c.completionCursor]
		if isImageCompletionFile(match) {
			match = "@" + match
		}
		c.replaceCompletion(match)
		c.ClearCompletion()
		return true
	}
	command := c.commandMatches[c.completionCursor]
	suffix := ""
	if command.ArgsHint != "" {
		suffix = " "
	}
	c.replaceCompletion(command.Name + suffix)
	c.ClearCompletion()
	return !enter || suffix != ""
}

// Previous navigates to an earlier prompt while retaining the current draft.
func (c *Composer) Previous(draft string) (string, bool) {
	if c.History == nil {
		return "", false
	}
	return c.History.Previous(draft)
}

// HasHistory reports whether prompt history is available.
func (c *Composer) HasHistory() bool { return c.History != nil }

// Next navigates forward through prompt history and restores the saved draft.
func (c *Composer) Next() (string, bool) {
	if c.History == nil {
		return "", false
	}
	return c.History.Next()
}

// AddHistory persists a submitted prompt and resets history navigation.
func (c *Composer) AddHistory(prompt string) error {
	if c.History == nil {
		return nil
	}
	if err := c.History.Add(prompt); err != nil {
		return err
	}
	c.History.Reset()
	return nil
}

// CompletionView renders the selected window of current suggestions.
func (c *Composer) CompletionView(rows int) []string {
	count := c.CompletionCount()
	start := min(max(0, c.completionCursor-rows+1), max(0, count-rows))
	return RenderCompletion(CompletionView{
		Kind: c.completionKind, Commands: c.commandMatches, Files: c.fileMatches,
		Cursor: c.completionCursor, Start: start, Rows: rows,
	})
}

func isImageCompletionFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	default:
		return false
	}
}

func (c *Composer) replaceCompletion(value string) {
	text := c.Editor.Value()
	if c.completionStart <= c.completionEnd && c.completionEnd <= len(text) {
		newText := text[:c.completionStart] + value + text[c.completionEnd:]
		c.setTextAndCursor(newText, c.completionStart+len(value), c.Editor.Width()+1, c.Editor.MaxHeight*3)
	}
}
