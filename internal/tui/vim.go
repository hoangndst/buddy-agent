package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

// SetVimMode enables or disables Vim keybindings in the composer.
// When enabled, the composer starts in INSERT mode.
func (c *Composer) SetVimMode(enabled bool) {
	c.vimMode = enabled
	c.vimInsert = true
	c.vimPending = ""
}

// VimMode reports whether Vim mode is enabled in the composer.
func (c *Composer) VimMode() bool { return c.vimMode }

// VimInsertMode reports whether the composer is currently in INSERT mode.
// When Vim mode is disabled, this returns true.
func (c *Composer) VimInsertMode() bool { return !c.vimMode || c.vimInsert }

// VimModeLabel returns "INSERT", "NORMAL", or "" when Vim mode is disabled.
func (c *Composer) VimModeLabel() string {
	if !c.vimMode {
		return ""
	}
	if c.vimInsert {
		return "INSERT"
	}
	return "NORMAL"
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
			c.moveCursorCols(-1, width, terminalHeight)
			return true
		}
		return false
	}

	// NORMAL mode
	if c.vimPending == "d" {
		c.vimPending = ""
		if k == "d" {
			c.vimDeleteCurrentLine(width, terminalHeight)
		}
		return true
	}

	switch k {
	case "esc":
		c.vimPending = ""
		return true
	case "i":
		c.vimInsert = true
		return true
	case "a":
		c.moveCursorCols(1, width, terminalHeight)
		c.vimInsert = true
		return true
	case "I":
		c.vimMoveLineStart(width, terminalHeight)
		c.vimInsert = true
		return true
	case "A":
		c.vimMoveLineEnd(width, terminalHeight)
		c.vimInsert = true
		return true
	case "o":
		c.vimOpenLineBelow(width, terminalHeight)
		c.vimInsert = true
		return true
	case "O":
		c.vimOpenLineAbove(width, terminalHeight)
		c.vimInsert = true
		return true
	case "h", "left":
		c.moveCursorCols(-1, width, terminalHeight)
		return true
	case "l", "right":
		c.moveCursorCols(1, width, terminalHeight)
		return true
	case "j", "down":
		c.Editor.CursorDown()
		return true
	case "k", "up":
		c.Editor.CursorUp()
		return true
	case "w":
		c.vimMoveWordForward(width, terminalHeight)
		return true
	case "b":
		c.vimMoveWordBackward(width, terminalHeight)
		return true
	case "0":
		c.vimMoveLineStart(width, terminalHeight)
		return true
	case "$":
		c.vimMoveLineEnd(width, terminalHeight)
		return true
	case "x":
		c.vimDeleteChar(width, terminalHeight)
		return true
	case "d":
		c.vimPending = "d"
		return true
	case "p":
		c.vimPasteAfter(width, terminalHeight)
		return true
	default:
		// Consume printable characters in NORMAL mode so they don't edit text.
		if msg.Text != "" && msg.Mod == 0 {
			return true
		}
		return false
	}
}

func (c *Composer) moveCursorCols(delta, width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	lineStart := strings.LastIndexByte(text[:offset], '\n') + 1
	relEnd := strings.IndexByte(text[offset:], '\n')
	lineEnd := len(text)
	if relEnd >= 0 {
		lineEnd = offset + relEnd
	}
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
	lineStart := strings.LastIndexByte(text[:offset], '\n') + 1
	c.setTextAndCursor(text, lineStart, width, terminalHeight)
}

func (c *Composer) vimMoveLineEnd(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	relEnd := strings.IndexByte(text[offset:], '\n')
	lineEnd := len(text)
	if relEnd >= 0 {
		lineEnd = offset + relEnd
	}
	c.setTextAndCursor(text, lineEnd, width, terminalHeight)
}

func (c *Composer) vimOpenLineBelow(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	relEnd := strings.IndexByte(text[offset:], '\n')
	lineEnd := len(text)
	if relEnd >= 0 {
		lineEnd = offset + relEnd
	}
	newText := text[:lineEnd] + "\n" + text[lineEnd:]
	c.setTextAndCursor(newText, lineEnd+1, width, terminalHeight)
}

func (c *Composer) vimOpenLineAbove(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	lineStart := strings.LastIndexByte(text[:offset], '\n') + 1
	newText := text[:lineStart] + "\n" + text[lineStart:]
	c.setTextAndCursor(newText, lineStart, width, terminalHeight)
}

func (c *Composer) vimMoveWordForward(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	n := len(text)
	if offset >= n {
		return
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
	c.setTextAndCursor(text, offset, width, terminalHeight)
}

func (c *Composer) vimMoveWordBackward(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	if offset <= 0 {
		return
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
	c.setTextAndCursor(text, offset, width, terminalHeight)
}

func (c *Composer) vimDeleteChar(width, terminalHeight int) {
	text := c.Editor.Value()
	offset := c.cursorByteOffset(text)
	relEnd := strings.IndexByte(text[offset:], '\n')
	lineEnd := len(text)
	if relEnd >= 0 {
		lineEnd = offset + relEnd
	}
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
	lineStart := strings.LastIndexByte(text[:c.cursorByteOffset(text)], '\n') + 1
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
	relEnd := strings.IndexByte(text[offset:], '\n')
	lineEnd := len(text)
	if relEnd >= 0 {
		lineEnd = offset + relEnd
	}
	if offset < lineEnd {
		_, size := utf8.DecodeRuneInString(text[offset:])
		offset += size
	}
	newText := text[:offset] + c.KillRing + text[offset:]
	c.setTextAndCursor(newText, offset+len(c.KillRing), width, terminalHeight)
}
