package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

const maxVimUndoDepth = 50

// SetVimMode enables or disables Vim keybindings in the composer.
// When enabled, the composer starts in INSERT mode.
func (c *Composer) SetVimMode(enabled bool) {
	c.vimMode = enabled
	c.vimInsert = true
	c.vimPending = ""
	c.vimCount = 0
	c.vimVisual = false
}

// VimMode reports whether Vim mode is enabled in the composer.
func (c *Composer) VimMode() bool { return c.vimMode }

// VimInsertMode reports whether the composer is currently in INSERT mode.
// When Vim mode is disabled, this returns true.
func (c *Composer) VimInsertMode() bool { return !c.vimMode || c.vimInsert }

// VimVisualMode reports whether the composer is currently in VISUAL mode.
func (c *Composer) VimVisualMode() bool { return c.vimMode && c.vimVisual }

// VimConsumesEsc reports whether pressing Esc should be consumed by Vim mode
// (leaving INSERT/VISUAL mode or canceling a pending operator/find chord)
// rather than interrupting an active run.
func (c *Composer) VimConsumesEsc() bool {
	return c.VimMode() && (c.VimInsertMode() || c.VimVisualMode() || c.vimPending != "")
}

// VimModeLabel returns "INSERT", "VISUAL", "NORMAL", or "" when Vim mode is disabled.
func (c *Composer) VimModeLabel() string {
	if !c.vimMode {
		return ""
	}
	if c.vimVisual {
		return "VISUAL"
	}
	if c.vimInsert {
		return "INSERT"
	}
	return "NORMAL"
}

func (c *Composer) saveVimUndo(text string) {
	if n := len(c.vimUndo); n > 0 && c.vimUndo[n-1] == text {
		return
	}
	c.vimUndo = append(c.vimUndo, text)
	if len(c.vimUndo) > maxVimUndoDepth {
		c.vimUndo = c.vimUndo[len(c.vimUndo)-maxVimUndoDepth:]
	}
}

func (c *Composer) vimPopUndo(width, terminalHeight int) {
	if len(c.vimUndo) == 0 {
		return
	}
	prev := c.vimUndo[len(c.vimUndo)-1]
	c.vimUndo = c.vimUndo[:len(c.vimUndo)-1]
	offset := min(c.cursorByteOffset(c.Editor.Value()), len(prev))
	c.setTextAndCursor(prev, offset, width, terminalHeight)
}

func (c *Composer) takeVimCount() int {
	n := c.vimCount
	c.vimCount = 0
	if n <= 0 {
		return 1
	}
	return n
}

// handleVimKey processes a key event under Vim rules.
// Returns true if the key was consumed by Vim mode.
func (c *Composer) handleVimKey(msg tea.KeyPressMsg, width, terminalHeight int) bool {
	if !c.vimMode {
		return false
	}
	k := msg.String()
	if c.vimInsert {
		if k == "esc" {
			c.vimInsert = false
			c.vimPending = ""
			c.vimCount = 0
			c.vimVisual = false
			c.moveCursorCols(-1, width, terminalHeight)
			return true
		}
		return false
	}

	// Handle pending character-find motions: f, F, t, T
	if c.vimPending == "f" || c.vimPending == "F" || c.vimPending == "t" || c.vimPending == "T" {
		mode := c.vimPending
		c.vimPending = ""
		count := c.takeVimCount()
		if k == "esc" {
			return true
		}
		if r, ok := singleRuneKey(msg); ok {
			c.vimLastFind = r
			c.vimLastFindMode = mode
			for i := 0; i < count; i++ {
				c.vimFindChar(r, mode, width, terminalHeight)
			}
		}
		return true
	}

	// Handle pending operator / chord: d, c, y, g
	if c.vimPending == "d" || c.vimPending == "c" || c.vimPending == "y" {
		op := c.vimPending
		c.vimPending = ""
		count := c.takeVimCount()
		switch k {
		case "esc":
			return true
		case "d":
			if op == "d" {
				c.saveVimUndo(c.Editor.Value())
				for i := 0; i < count; i++ {
					c.vimDeleteCurrentLine(width, terminalHeight)
				}
			}
		case "c":
			if op == "c" {
				c.saveVimUndo(c.Editor.Value())
				c.vimChangeCurrentLine(width, terminalHeight)
			}
		case "y":
			if op == "y" {
				c.vimYankCurrentLine()
			}
		case "w":
			c.vimOperatorMotion(op, func() int {
				off := c.cursorByteOffset(c.Editor.Value())
				for i := 0; i < count; i++ {
					off = c.nextWordOffset(c.Editor.Value(), off)
				}
				return off
			}, width, terminalHeight)
		case "e":
			c.vimOperatorMotion(op, func() int {
				text := c.Editor.Value()
				off := c.cursorByteOffset(text)
				for i := 0; i < count; i++ {
					off = c.endWordOffset(text, off)
				}
				if off < len(text) {
					_, sz := utf8.DecodeRuneInString(text[off:])
					off += sz
				}
				return off
			}, width, terminalHeight)
		case "b":
			c.vimOperatorMotion(op, func() int {
				off := c.cursorByteOffset(c.Editor.Value())
				for i := 0; i < count; i++ {
					off = c.prevWordOffset(c.Editor.Value(), off)
				}
				return off
			}, width, terminalHeight)
		case "$":
			c.vimOperatorMotion(op, func() int {
				return c.lineEndOffset(c.Editor.Value(), c.cursorByteOffset(c.Editor.Value()))
			}, width, terminalHeight)
		case "0":
			c.vimOperatorMotion(op, func() int {
				return c.lineStartOffset(c.Editor.Value(), c.cursorByteOffset(c.Editor.Value()))
			}, width, terminalHeight)
		}
		return true
	}

	if c.vimPending == "g" {
		c.vimPending = ""
		c.vimCount = 0
		if k == "g" {
			c.setTextAndCursor(c.Editor.Value(), 0, width, terminalHeight)
		}
		return true
	}

	// Visual mode operations
	if c.vimVisual {
		switch k {
		case "esc", "v":
			c.vimVisual = false
			c.vimCount = 0
			return true
		case "d", "x":
			c.vimApplyVisualOp("d", width, terminalHeight)
			return true
		case "c":
			c.vimApplyVisualOp("c", width, terminalHeight)
			return true
		case "y":
			c.vimApplyVisualOp("y", width, terminalHeight)
			return true
		}
	}

	// Accumulate numeric counts (1-9, or 0 if count already started).
	if len(k) == 1 && k[0] >= '1' && k[0] <= '9' {
		c.vimCount = c.vimCount*10 + int(k[0]-'0')
		return true
	}
	if k == "0" && c.vimCount > 0 {
		c.vimCount *= 10
		return true
	}

	switch k {
	case "esc":
		c.vimPending = ""
		c.vimCount = 0
		c.vimVisual = false
		return true
	case "v":
		c.vimCount = 0
		c.vimVisual = true
		c.vimVisualStart = c.cursorByteOffset(c.Editor.Value())
		return true
	case "i":
		c.vimCount = 0
		c.vimVisual = false
		c.vimInsert = true
		return true
	case "a":
		c.vimCount = 0
		c.vimVisual = false
		c.moveCursorCols(1, width, terminalHeight)
		c.vimInsert = true
		return true
	case "I":
		c.vimCount = 0
		c.vimVisual = false
		c.vimMoveLineStart(width, terminalHeight)
		c.vimInsert = true
		return true
	case "A":
		c.vimCount = 0
		c.vimVisual = false
		c.vimMoveLineEnd(width, terminalHeight)
		c.vimInsert = true
		return true
	case "o":
		c.vimCount = 0
		c.saveVimUndo(c.Editor.Value())
		c.vimOpenLineBelow(width, terminalHeight)
		c.vimInsert = true
		return true
	case "O":
		c.vimCount = 0
		c.saveVimUndo(c.Editor.Value())
		c.vimOpenLineAbove(width, terminalHeight)
		c.vimInsert = true
		return true
	case "h", "left":
		c.moveCursorCols(-c.takeVimCount(), width, terminalHeight)
		return true
	case "l", "right":
		c.moveCursorCols(c.takeVimCount(), width, terminalHeight)
		return true
	case "j", "down":
		n := c.takeVimCount()
		for i := 0; i < n; i++ {
			c.Editor.CursorDown()
		}
		return true
	case "k", "up":
		n := c.takeVimCount()
		for i := 0; i < n; i++ {
			c.Editor.CursorUp()
		}
		return true
	case "w":
		n := c.takeVimCount()
		for i := 0; i < n; i++ {
			c.vimMoveWordForward(width, terminalHeight)
		}
		return true
	case "e":
		n := c.takeVimCount()
		text := c.Editor.Value()
		off := c.cursorByteOffset(text)
		for i := 0; i < n; i++ {
			off = c.endWordOffset(text, off)
		}
		c.setTextAndCursor(text, off, width, terminalHeight)
		return true
	case "b":
		n := c.takeVimCount()
		for i := 0; i < n; i++ {
			c.vimMoveWordBackward(width, terminalHeight)
		}
		return true
	case "0":
		c.vimCount = 0
		c.vimMoveLineStart(width, terminalHeight)
		return true
	case "$":
		c.vimCount = 0
		c.vimMoveLineEnd(width, terminalHeight)
		return true
	case "g":
		c.vimPending = "g"
		return true
	case "G":
		c.vimCount = 0
		text := c.Editor.Value()
		lastLineStart := strings.LastIndexByte(text, '\n') + 1
		c.setTextAndCursor(text, lastLineStart, width, terminalHeight)
		return true
	case "f", "F", "t", "T":
		c.vimPending = k
		return true
	case ";":
		n := c.takeVimCount()
		if c.vimLastFindMode != "" {
			for i := 0; i < n; i++ {
				c.vimFindChar(c.vimLastFind, c.vimLastFindMode, width, terminalHeight)
			}
		}
		return true
	case ",":
		n := c.takeVimCount()
		if c.vimLastFindMode != "" {
			rev := reverseFindMode(c.vimLastFindMode)
			for i := 0; i < n; i++ {
				c.vimFindChar(c.vimLastFind, rev, width, terminalHeight)
			}
		}
		return true
	case "x":
		n := c.takeVimCount()
		c.saveVimUndo(c.Editor.Value())
		for i := 0; i < n; i++ {
			c.vimDeleteChar(width, terminalHeight)
		}
		return true
	case "D":
		c.vimCount = 0
		c.vimOperatorMotion("d", func() int {
			return c.lineEndOffset(c.Editor.Value(), c.cursorByteOffset(c.Editor.Value()))
		}, width, terminalHeight)
		return true
	case "C":
		c.vimCount = 0
		c.vimOperatorMotion("c", func() int {
			return c.lineEndOffset(c.Editor.Value(), c.cursorByteOffset(c.Editor.Value()))
		}, width, terminalHeight)
		return true
	case "d", "c", "y":
		c.vimPending = k
		return true
	case "u":
		c.vimCount = 0
		c.vimPopUndo(width, terminalHeight)
		return true
	case "p":
		n := c.takeVimCount()
		c.saveVimUndo(c.Editor.Value())
		for i := 0; i < n; i++ {
			c.vimPasteAfter(width, terminalHeight)
		}
		return true
	default:
		c.vimCount = 0
		// Consume printable characters in NORMAL mode so they don't edit text.
		if msg.Text != "" && msg.Mod == 0 {
			return true
		}
		return false
	}
}

func singleRuneKey(msg tea.KeyPressMsg) (rune, bool) {
	if msg.Text != "" {
		r, _ := utf8.DecodeRuneInString(msg.Text)
		if r != utf8.RuneError {
			return r, true
		}
	}
	s := msg.String()
	if s == "space" {
		return ' ', true
	}
	if utf8.RuneCountInString(s) == 1 {
		r, _ := utf8.DecodeRuneInString(s)
		return r, true
	}
	return 0, false
}

func reverseFindMode(mode string) string {
	switch mode {
	case "f":
		return "F"
	case "F":
		return "f"
	case "t":
		return "T"
	case "T":
		return "t"
	default:
		return mode
	}
}

func (c *Composer) vimFindChar(target rune, mode string, width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	lineStart := c.lineStartOffset(text, offset)
	lineEnd := c.lineEndOffset(text, offset)
	switch mode {
	case "f", "t":
		pos := offset
		if pos < lineEnd {
			_, sz := utf8.DecodeRuneInString(text[pos:])
			pos += sz
		}
		for pos < lineEnd {
			r, sz := utf8.DecodeRuneInString(text[pos:])
			if r == target {
				if mode == "t" {
					_, prevSz := utf8.DecodeLastRuneInString(text[lineStart:pos])
					c.setTextAndCursor(text, max(offset, pos-prevSz), width, terminalHeight)
				} else {
					c.setTextAndCursor(text, pos, width, terminalHeight)
				}
				return
			}
			pos += sz
		}
	case "F", "T":
		pos := offset
		for pos > lineStart {
			r, sz := utf8.DecodeLastRuneInString(text[lineStart:pos])
			pos -= sz
			if r == target {
				if mode == "T" {
					_, nextSz := utf8.DecodeRuneInString(text[pos:])
					c.setTextAndCursor(text, min(offset, pos+nextSz), width, terminalHeight)
				} else {
					c.setTextAndCursor(text, pos, width, terminalHeight)
				}
				return
			}
		}
	}
}

func (c *Composer) vimOperatorMotion(op string, targetFn func() int, width, terminalHeight int) {
	text := c.Editor.Value()
	start := c.cursorByteOffset(text)
	end := targetFn()
	if end < start {
		start, end = end, start
	}
	if start == end {
		if op == "c" {
			c.vimInsert = true
		}
		return
	}
	start = max(0, min(len(text), start))
	end = max(start, min(len(text), end))
	c.KillRing = text[start:end]
	if op == "y" {
		return
	}
	c.saveVimUndo(text)
	newText := text[:start] + text[end:]
	c.setTextAndCursor(newText, start, width, terminalHeight)
	if op == "c" {
		c.vimInsert = true
	}
}

func (c *Composer) vimApplyVisualOp(op string, width, terminalHeight int) {
	text := c.Editor.Value()
	cur := c.cursorByteOffset(text)
	start, end := c.vimVisualStart, cur
	if end < start {
		start, end = end, start
	}
	if end < len(text) {
		_, sz := utf8.DecodeRuneInString(text[end:])
		end += sz
	}
	start = max(0, min(len(text), start))
	end = max(start, min(len(text), end))
	c.vimVisual = false
	c.vimCount = 0
	c.KillRing = text[start:end]
	if op == "y" {
		c.setTextAndCursor(text, start, width, terminalHeight)
		return
	}
	c.saveVimUndo(text)
	newText := text[:start] + text[end:]
	c.setTextAndCursor(newText, start, width, terminalHeight)
	if op == "c" {
		c.vimInsert = true
	}
}

func (c *Composer) vimChangeCurrentLine(width, terminalHeight int) {
	text := c.Editor.Value()
	off := c.cursorByteOffset(text)
	lineStart := c.lineStartOffset(text, off)
	lineEnd := c.lineEndOffset(text, off)
	c.KillRing = text[lineStart:lineEnd]
	newText := text[:lineStart] + text[lineEnd:]
	c.setTextAndCursor(newText, lineStart, width, terminalHeight)
	c.vimInsert = true
}

func (c *Composer) vimYankCurrentLine() {
	text := c.Editor.Value()
	off := c.cursorByteOffset(text)
	lineStart := c.lineStartOffset(text, off)
	relEnd := strings.IndexByte(text[lineStart:], '\n')
	if relEnd >= 0 {
		c.KillRing = text[lineStart : lineStart+relEnd+1]
		return
	}
	c.KillRing = text[lineStart:]
}

func (c *Composer) lineStartOffset(text string, offset int) int {
	offset = max(0, min(len(text), offset))
	return strings.LastIndexByte(text[:offset], '\n') + 1
}

func (c *Composer) lineEndOffset(text string, offset int) int {
	offset = max(0, min(len(text), offset))
	relEnd := strings.IndexByte(text[offset:], '\n')
	if relEnd >= 0 {
		return offset + relEnd
	}
	return len(text)
}

func (c *Composer) nextWordOffset(text string, offset int) int {
	n := len(text)
	if offset >= n {
		return n
	}
	r, size := utf8.DecodeRuneInString(text[offset:])
	if !unicode.IsSpace(r) {
		for offset < n {
			r, size = utf8.DecodeRuneInString(text[offset:])
			if unicode.IsSpace(r) {
				break
			}
			offset += size
		}
	}
	for offset < n {
		r, size = utf8.DecodeRuneInString(text[offset:])
		if !unicode.IsSpace(r) {
			break
		}
		offset += size
	}
	return offset
}

func (c *Composer) endWordOffset(text string, offset int) int {
	n := len(text)
	if offset >= n {
		return n
	}
	// Advance at least one rune to escape current end-of-word.
	_, sz := utf8.DecodeRuneInString(text[offset:])
	if offset+sz < n {
		offset += sz
	}
	for offset < n {
		r, size := utf8.DecodeRuneInString(text[offset:])
		if !unicode.IsSpace(r) {
			break
		}
		offset += size
	}
	last := offset
	for offset < n {
		r, size := utf8.DecodeRuneInString(text[offset:])
		if unicode.IsSpace(r) {
			break
		}
		last = offset
		offset += size
	}
	return last
}

func (c *Composer) prevWordOffset(text string, offset int) int {
	if offset <= 0 {
		return 0
	}
	for offset > 0 {
		r, size := utf8.DecodeLastRuneInString(text[:offset])
		if !unicode.IsSpace(r) {
			break
		}
		offset -= size
	}
	for offset > 0 {
		r, size := utf8.DecodeLastRuneInString(text[:offset])
		if unicode.IsSpace(r) {
			break
		}
		offset -= size
	}
	return offset
}

func (c *Composer) moveCursorCols(delta, width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	lineStart := c.lineStartOffset(text, offset)
	lineEnd := c.lineEndOffset(text, offset)
	if delta < 0 {
		for i := 0; i < -delta && offset > lineStart; i++ {
			_, size := utf8.DecodeLastRuneInString(text[:offset])
			offset -= size
		}
	} else {
		for i := 0; i < delta && offset < lineEnd; i++ {
			_, size := utf8.DecodeRuneInString(text[offset:])
			offset += size
		}
	}
	c.setTextAndCursor(text, offset, width, terminalHeight)
}

func (c *Composer) vimMoveLineStart(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	c.setTextAndCursor(text, c.lineStartOffset(text, offset), width, terminalHeight)
}

func (c *Composer) vimMoveLineEnd(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	c.setTextAndCursor(text, c.lineEndOffset(text, offset), width, terminalHeight)
}

func (c *Composer) vimOpenLineBelow(width, terminalHeight int) {
	text := c.Editor.Value()
	lineEnd := c.lineEndOffset(text, c.cursorByteOffset(text))
	newText := text[:lineEnd] + "\n" + text[lineEnd:]
	c.setTextAndCursor(newText, lineEnd+1, width, terminalHeight)
}

func (c *Composer) vimOpenLineAbove(width, terminalHeight int) {
	text := c.Editor.Value()
	lineStart := c.lineStartOffset(text, c.cursorByteOffset(text))
	newText := text[:lineStart] + "\n" + text[lineStart:]
	c.setTextAndCursor(newText, lineStart, width, terminalHeight)
}

func (c *Composer) vimMoveWordForward(width, terminalHeight int) {
	text := c.Editor.Value()
	c.setTextAndCursor(text, c.nextWordOffset(text, c.cursorByteOffset(text)), width, terminalHeight)
}

func (c *Composer) vimMoveWordBackward(width, terminalHeight int) {
	text := c.Editor.Value()
	c.setTextAndCursor(text, c.prevWordOffset(text, c.cursorByteOffset(text)), width, terminalHeight)
}

func (c *Composer) vimDeleteChar(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	lineEnd := c.lineEndOffset(text, offset)
	if offset >= lineEnd {
		return
	}
	_, size := utf8.DecodeRuneInString(text[offset:])
	c.KillRing = text[offset : offset+size]
	newText := text[:offset] + text[offset+size:]
	c.setTextAndCursor(newText, offset, width, terminalHeight)
}

func (c *Composer) vimDeleteCurrentLine(width, terminalHeight int) {
	text := c.Editor.Value()
	lineStart := c.lineStartOffset(text, c.cursorByteOffset(text))
	relEnd := strings.IndexByte(text[lineStart:], '\n')
	if relEnd >= 0 {
		lineEnd := lineStart + relEnd
		c.KillRing = text[lineStart : lineEnd+1]
		newText := text[:lineStart] + text[lineEnd+1:]
		c.setTextAndCursor(newText, lineStart, width, terminalHeight)
		return
	}
	// Last (or only) line
	c.KillRing = text[lineStart:]
	newText := text[:lineStart]
	cursor := lineStart
	if lineStart > 0 && newText[lineStart-1] == '\n' {
		newText = newText[:lineStart-1]
		cursor = strings.LastIndexByte(newText, '\n') + 1
	}
	c.setTextAndCursor(newText, cursor, width, terminalHeight)
}

func (c *Composer) vimPasteAfter(width, terminalHeight int) {
	if c.KillRing == "" {
		return
	}
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	if strings.HasSuffix(c.KillRing, "\n") {
		relEnd := strings.IndexByte(text[offset:], '\n')
		insertPos := len(text)
		if relEnd >= 0 {
			insertPos = offset + relEnd + 1
			newText := text[:insertPos] + c.KillRing + text[insertPos:]
			c.setTextAndCursor(newText, insertPos, width, terminalHeight)
			return
		}
		trimmed := strings.TrimSuffix(c.KillRing, "\n")
		newText := text + "\n" + trimmed
		c.setTextAndCursor(newText, len(text)+1, width, terminalHeight)
		return
	}
	lineEnd := c.lineEndOffset(text, offset)
	if offset < lineEnd {
		_, size := utf8.DecodeRuneInString(text[offset:])
		offset += size
	}
	newText := text[:offset] + c.KillRing + text[offset:]
	c.setTextAndCursor(newText, offset+len(c.KillRing), width, terminalHeight)
}
