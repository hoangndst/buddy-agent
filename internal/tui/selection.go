package tui

import (
	"slices"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type transcriptPoint struct{ row, column int }

type transcriptSelection struct {
	start, end  transcriptPoint
	pinnedLines []string
	active      bool
}

// ClearTranscriptSelection removes the visible selection and drag state.
func (m *Model) ClearTranscriptSelection() { m.selection = transcriptSelection{} }

func (m *Model) clearTranscriptSelectionIfIdle() {
	if !m.TranscriptSelectionInProgress() {
		m.ClearTranscriptSelection()
	}
}

// TranscriptSelectionInProgress reports whether a left-button drag is active.
func (m *Model) TranscriptSelectionInProgress() bool { return m.selection.pinnedLines != nil }

// BeginTranscriptSelection starts a drag selection at a terminal screen cell.
func (m *Model) BeginTranscriptSelection(screenRow, column int) bool {
	headerRows, _, lines := m.transcriptBody()
	row := screenRow - headerRows
	if row < 0 || row >= len(lines) || column < 0 || column >= m.Width {
		m.ClearTranscriptSelection()
		return false
	}
	point := transcriptPoint{row, column}
	m.selection = transcriptSelection{start: point, end: point, pinnedLines: lines}
	return true
}

// MoveTranscriptSelection updates an in-progress drag.
func (m *Model) MoveTranscriptSelection(screenRow, column int) bool {
	if !m.TranscriptSelectionInProgress() {
		return false
	}
	row, column := m.clampTranscriptPoint(screenRow, column)
	m.selection.end = transcriptPoint{row, column}
	return true
}

// EndTranscriptSelection returns the selected text and whether it handled the release.
func (m *Model) EndTranscriptSelection(screenRow, column int) (string, bool) {
	if !m.TranscriptSelectionInProgress() {
		return "", false
	}
	row, column := m.clampTranscriptPoint(screenRow, column)
	m.selection.end = transcriptPoint{row, column}
	m.selection.active = m.selection.start != m.selection.end
	selected := m.SelectedText()
	pinned := m.selection.pinnedLines
	m.selection.pinnedLines = nil

	_, _, live := m.transcriptBody()
	first, last := min(m.selection.start.row, row), max(m.selection.start.row, row)
	wasActive := m.selection.active
	if last >= len(live) || !slices.Equal(pinned[first:last+1], live[first:last+1]) {
		// The old rows can no longer be highlighted or clicked.
		m.ClearTranscriptSelection()
		return selected, true
	}
	// Keep copied text on the clipboard, then clear the in-app highlight so
	// completed user prompts return to their normal panel styling.
	m.ClearTranscriptSelection()
	return selected, wasActive
}

// SelectedText returns plain text from the current rendered selection.
func (m *Model) SelectedText() string {
	if !m.selection.active {
		return ""
	}
	_, _, lines := m.transcriptBody()
	start, end := m.selection.start, m.selection.end
	if pointBefore(end, start) {
		start, end = end, start
	}
	if start.row < 0 || end.row >= len(lines) {
		return ""
	}
	parts := make([]string, 0, end.row-start.row+1)
	for row := start.row; row <= end.row; row++ {
		left, right := 0, lipgloss.Width(lines[row])
		if row == start.row {
			left = start.column
		}
		if row == end.row {
			right = end.column + 1
		}
		text := ansi.Strip(ansi.Cut(lines[row], left, right))
		if right >= lipgloss.Width(lines[row]) {
			text = strings.TrimRight(text, " ")
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n")
}

// SelectWordAt selects the contiguous word around screenRow, column and returns it.
func (m *Model) SelectWordAt(screenRow, column int) (string, bool) {
	headerRows, _, lines := m.transcriptBody()
	row := screenRow - headerRows
	if row < 0 || row >= len(lines) || column < 0 || column >= m.Width {
		m.ClearTranscriptSelection()
		return "", false
	}
	plain := ansi.Strip(lines[row])
	runes := []rune(plain)
	if len(runes) == 0 {
		return "", false
	}
	idx := min(max(column, 0), len(runes)-1)
	isWord := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
	}
	if !isWord(runes[idx]) {
		// Select contiguous non-whitespace punctuation run or single cell.
		if unicode.IsSpace(runes[idx]) {
			return "", false
		}
		start, end := idx, idx
		for start > 0 && !unicode.IsSpace(runes[start-1]) && !isWord(runes[start-1]) {
			start--
		}
		for end+1 < len(runes) && !unicode.IsSpace(runes[end+1]) && !isWord(runes[end+1]) {
			end++
		}
		word := string(runes[start : end+1])
		m.selection = transcriptSelection{
			start:  transcriptPoint{row, start},
			end:    transcriptPoint{row, end},
			active: true,
		}
		return word, word != ""
	}
	start, end := idx, idx
	for start > 0 && isWord(runes[start-1]) {
		start--
	}
	for end+1 < len(runes) && isWord(runes[end+1]) {
		end++
	}
	word := string(runes[start : end+1])
	m.selection = transcriptSelection{
		start:  transcriptPoint{row, start},
		end:    transcriptPoint{row, end},
		active: true,
	}
	return word, word != ""
}

// SelectLineAt selects the full rendered line at screenRow and returns its trimmed plain text.
func (m *Model) SelectLineAt(screenRow int) (string, bool) {
	headerRows, _, lines := m.transcriptBody()
	row := screenRow - headerRows
	if row < 0 || row >= len(lines) {
		m.ClearTranscriptSelection()
		return "", false
	}
	plain := strings.TrimRight(ansi.Strip(lines[row]), " ")
	if plain == "" {
		return "", false
	}
	endCol := max(0, lipgloss.Width(plain)-1)
	m.selection = transcriptSelection{
		start:  transcriptPoint{row, 0},
		end:    transcriptPoint{row, endCol},
		active: true,
	}
	return plain, true
}

// ActivateTranscriptAt toggles the activity block at a screen row, if present.
func (m *Model) ActivateTranscriptAt(screenRow int) (bool, tea.Cmd) {
	if m.HasInspection() || m.HasSideChat() {
		return false, nil
	}
	row, ok := m.transcriptBodyRow(screenRow)
	if !ok {
		return false, nil
	}
	blockID := m.Transcript.BlockAt(row, m.transcriptBodyHeight(), m.Width)
	index := m.Transcript.Index(blockID)
	if index < 0 {
		return false, nil
	}
	block := m.Transcript.Blocks[index]
	if block.Kind != BlockActivityGroup && block.Kind != BlockToolActivity && block.Kind != BlockSubagentActivity {
		return false, nil
	}
	m.SelectedActivity = block.ID
	return true, m.activateSelectedActivity()
}

func (m *Model) transcriptBodyRow(screenRow int) (int, bool) {
	headerRows, bodyHeight, lines := m.transcriptBody()
	row := screenRow - headerRows
	return row, row >= 0 && row < bodyHeight && row < len(lines)
}

func (m *Model) transcriptBody() (int, int, []string) {
	if m.HasPicker() || m.HasPendingApproval() || m.HasHelpModal() || m.HasAskUserModal() || m.HasSideChat() {
		return 0, 0, nil
	}
	if m.HasInspection() {
		headerRows := 1
		if m.screenContent != nil {
			headerRows = len(m.screenContent.Header)
		}
		height := max(0, m.Height-headerRows)
		if m.TranscriptSelectionInProgress() {
			return headerRows, height, m.selection.pinnedLines[:min(height, len(m.selection.pinnedLines))]
		}
		return headerRows, height, m.InspectionView(height)
	}
	if m.screenContent != nil && m.screenContent.Body != nil {
		return 0, 0, nil
	}
	headerRows, footerRows := 0, 0
	if m.screenContent != nil {
		headerRows, footerRows = len(m.screenContent.Header), len(m.screenContent.Footer)
	} else {
		headerRows, footerRows = 1, 1
	}
	height := max(0, m.Height-headerRows-footerRows)
	return headerRows, height, m.transcriptLines(height)
}

func (m *Model) transcriptLines(height int) []string {
	return m.transcriptLinesForWidth(height, m.Width)
}

func (m *Model) transcriptLinesForWidth(height, width int) []string {
	if m.TranscriptSelectionInProgress() {
		return m.selection.pinnedLines[:min(height, len(m.selection.pinnedLines))]
	}
	return m.Transcript.VisibleLines(height, width)
}

func (m *Model) transcriptBodyHeight() int {
	_, height, _ := m.transcriptBody()
	return height
}

func (m *Model) clampTranscriptPoint(screenRow, column int) (int, int) {
	headerRows, height, lines := m.transcriptBody()
	row := min(max(screenRow-headerRows, 0), max(0, min(height, len(lines))-1))
	column = min(max(column, 0), max(0, m.Width-1))
	return row, column
}

func (m *Model) renderTranscriptSelection(lines []string) []string {
	if !m.selection.active && !m.TranscriptSelectionInProgress() || len(lines) == 0 {
		return lines
	}
	start, end := m.selection.start, m.selection.end
	if pointBefore(end, start) {
		start, end = end, start
	}
	if start.row < 0 || end.row >= len(lines) {
		return lines
	}
	if m.TranscriptSelectionInProgress() {
		lines = slices.Clone(lines)
	}
	t := currentTheme()
	selectedStyle := lipgloss.NewStyle().Foreground(pairColor(t.AccentText)).Background(pairColor(t.Accent))
	for row := start.row; row <= end.row; row++ {
		left, right := 0, lipgloss.Width(lines[row])
		if row == start.row {
			left = start.column
		}
		if row == end.row {
			right = end.column + 1
		}
		if left >= right {
			continue
		}
		lines[row] = ansi.Cut(lines[row], 0, left) + selectedStyle.Render(ansi.Strip(ansi.Cut(lines[row], left, right))) + ansi.Cut(lines[row], right, lipgloss.Width(lines[row]))
	}
	return lines
}

func pointBefore(a, b transcriptPoint) bool {
	return a.row < b.row || a.row == b.row && a.column < b.column
}
