package tui

import (
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// stackNarrowTables rewrites pipe tables that are wider than width into
// readable label/value blocks. Markdown inside cells is left untouched.
func stackNarrowTables(source string, width int) string {
	if width < 1 || !strings.Contains(source, "|") {
		return source
	}
	lines := strings.Split(source, "\n")
	var out []string
	var fence byte
	fenceLen := 0
	for i := 0; i < len(lines); {
		line := lines[i]
		if mark, n := markdownFence(line); mark != 0 {
			if fence == 0 {
				fence, fenceLen = mark, n
			} else if mark == fence && n >= fenceLen {
				fence, fenceLen = 0, 0
			}
			out = append(out, line)
			i++
			continue
		}
		if fence != 0 || i+1 >= len(lines) {
			out = append(out, line)
			i++
			continue
		}
		headers, ok := parseTableRow(line)
		if !ok {
			out = append(out, line)
			i++
			continue
		}
		align, ok := parseTableRow(lines[i+1])
		if !ok || len(align) != len(headers) || !isTableDivider(align) {
			out = append(out, line)
			i++
			continue
		}
		end := i + 2
		for end < len(lines) {
			cells, valid := parseTableRow(lines[end])
			if !valid || len(cells) != len(headers) {
				break
			}
			end++
		}
		if end == i+2 || estimatedTableWidth(headers, lines[i+2:end]...) <= width-4 {
			out = append(out, lines[i:end]...)
			i = end
			continue
		}
		for rowIndex, raw := range lines[i+2 : end] {
			cells, _ := parseTableRow(raw)
			for col, value := range cells {
				if col > 0 {
					out = append(out, "")
				}
				label := strings.TrimSpace(headers[col])
				if label == "" {
					label = "Column " + strconv.Itoa(col+1)
				}
				out = append(out, "**"+label+":** "+strings.TrimSpace(value))
			}
			if rowIndex+1 < end-(i+2) {
				out = append(out, "", "---", "")
			}
		}
		i = end
	}
	return strings.Join(out, "\n")
}

func markdownFence(line string) (byte, int) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return 0, 0
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == trimmed[0] {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	return trimmed[0], n
}

func parseTableRow(line string) ([]string, bool) {
	if !strings.Contains(line, "|") {
		return nil, false
	}
	var cells []string
	var b strings.Builder
	codeTicks := 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '`' {
			n := 1
			for i+n < len(line) && line[i+n] == '`' {
				n++
			}
			if codeTicks == 0 {
				codeTicks = n
			} else if codeTicks == n {
				codeTicks = 0
			}
			b.WriteString(line[i : i+n])
			i += n - 1
			continue
		}
		if c == '|' && codeTicks == 0 {
			if i > 0 && line[i-1] == '\\' {
				b.WriteByte(c)
				continue
			}
			cells = append(cells, strings.TrimSpace(b.String()))
			b.Reset()
			continue
		}
		b.WriteByte(c)
	}
	cells = append(cells, strings.TrimSpace(b.String()))
	if strings.HasPrefix(strings.TrimSpace(line), "|") && len(cells) > 0 {
		cells = cells[1:]
	}
	if strings.HasSuffix(strings.TrimSpace(line), "|") && len(cells) > 0 {
		cells = cells[:len(cells)-1]
	}
	return cells, len(cells) > 0
}

func isTableDivider(cells []string) bool {
	for _, cell := range cells {
		v := strings.TrimSpace(cell)
		v = strings.Trim(v, ":")
		if len(v) < 3 || strings.Trim(v, "-") != "" {
			return false
		}
	}
	return true
}

func estimatedTableWidth(headers []string, rows ...string) int {
	maxes := make([]int, len(headers))
	for i, h := range headers {
		maxes[i] = ansi.StringWidth(h)
	}
	for _, row := range rows {
		cells, ok := parseTableRow(row)
		if !ok {
			continue
		}
		for i, cell := range cells {
			if i < len(maxes) {
				maxes[i] = max(maxes[i], min(16, ansi.StringWidth(cell)))
			}
		}
	}
	total := len(maxes)*3 + 1
	for _, n := range maxes {
		total += n
	}
	return total
}
