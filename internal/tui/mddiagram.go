package tui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

var mermaidEndpointRE = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
var mermaidInlineNodeRE = regexp.MustCompile(`([A-Za-z0-9_]+)\s*(?:\[([^\]]*)\]|\{([^}]*)\}|\(([^)]*)\))`)

// renderMermaidFences replaces supported Mermaid flowchart fences with plain text
// diagrams. Unsupported Mermaid remains intact for the Markdown renderer.
func renderMermaidFences(source string, width int) string {
	if width < 1 {
		width = 1
	}
	lines := strings.Split(source, "\n")
	var out []string
	for i := 0; i < len(lines); {
		mark, n := markdownFence(lines[i])
		if mark == 0 {
			out = append(out, lines[i])
			i++
			continue
		}
		start := i
		lang := strings.TrimSpace(strings.TrimSpace(lines[i])[n:])
		end := i + 1
		for ; end < len(lines); end++ {
			m, k := markdownFence(lines[end])
			if m == mark && k >= n && len(strings.TrimSpace(lines[end])) == k {
				break
			}
		}
		if end == len(lines) {
			out = append(out, lines[start:]...)
			break
		}
		if !strings.EqualFold(lang, "mermaid") {
			out = append(out, lines[start:end+1]...)
			i = end + 1
			continue
		}
		body := lines[start+1 : end]
		if diagram, ok := renderFlowchart(body, width); ok {
			out = append(out, "```text")
			out = append(out, diagram...)
			out = append(out, "```")
		} else {
			out = append(out, lines[start:end+1]...)
		}
		i = end + 1
	}
	return strings.Join(out, "\n")
}

func renderFlowchart(lines []string, width int) ([]string, bool) {
	if len(lines) == 0 {
		return nil, false
	}
	direction := ""
	first := strings.Fields(strings.TrimSpace(lines[0]))
	if len(first) == 2 && (strings.EqualFold(first[0], "flowchart") || strings.EqualFold(first[0], "graph")) {
		direction = strings.ToUpper(first[1])
	} else {
		return nil, false
	}
	if direction != "LR" && direction != "TD" && direction != "TB" {
		return nil, false
	}
	nodes := map[string]string{}
	var edges [][2]string
	for _, raw := range lines[1:] {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "%%") {
			continue
		}
		for _, m := range mermaidInlineNodeRE.FindAllStringSubmatch(line, -1) {
			label := m[2]
			if label == "" {
				label = m[3]
			}
			if label == "" {
				label = m[4]
			}
			nodes[m[1]] = label
		}
		if !strings.Contains(line, "-->") {
			if mermaidInlineNodeRE.FindString(line) == line {
				continue
			}
			return nil, false
		}
		// Edge labels and other Mermaid syntax are not rendered yet. Keep the
		// entire original fence intact instead of discarding their meaning.
		if strings.Contains(line, "|") {
			return nil, false
		}
		parts := strings.Split(line, "-->")
		for i := 0; i+1 < len(parts); i++ {
			leftID, leftOK := mermaidEndpointID(parts[i])
			rightID, rightOK := mermaidEndpointID(parts[i+1])
			if !leftOK || !rightOK {
				return nil, false
			}
			edges = append(edges, [2]string{leftID, rightID})
		}
	}
	if len(edges) == 0 {
		return nil, false
	}
	ids := []string{edges[0][0]}
	for _, edge := range edges {
		if ids[len(ids)-1] != edge[0] {
			return nil, false
		}
		ids = append(ids, edge[1])
	}
	labels := make([]string, len(ids))
	for i, id := range ids {
		label, ok := nodes[id]
		if !ok {
			label = id
		}
		if ansi.StringWidth(label)+4 > width {
			return nil, false
		}
		labels[i] = label
	}
	if direction == "LR" && horizontalWidth(labels) <= width {
		return horizontalDiagram(labels), true
	}
	return verticalDiagram(labels), true
}

func horizontalWidth(labels []string) int {
	w := 0
	for _, s := range labels {
		w += ansi.StringWidth(s) + 4
	}
	if len(labels) > 1 {
		w += (len(labels) - 1) * 5
	}
	return w
}

func horizontalDiagram(labels []string) []string {
	var top, mid, bot strings.Builder
	for i, label := range labels {
		if i > 0 {
			top.WriteString("     ")
			mid.WriteString(" --> ")
			bot.WriteString("     ")
		}
		top.WriteString("+" + strings.Repeat("-", ansi.StringWidth(label)+2) + "+")
		mid.WriteString("| " + label + " |")
		bot.WriteString("+" + strings.Repeat("-", ansi.StringWidth(label)+2) + "+")
	}
	return []string{top.String(), mid.String(), bot.String()}
}

func verticalDiagram(labels []string) []string {
	var out []string
	boxWidth := 0
	for _, label := range labels {
		boxWidth = max(boxWidth, ansi.StringWidth(label)+4)
	}
	for i, label := range labels {
		pad := (boxWidth - ansi.StringWidth(label) - 4) / 2
		inner := strings.Repeat(" ", pad) + label + strings.Repeat(" ", boxWidth-4-ansi.StringWidth(label)-pad)
		out = append(out, "+"+strings.Repeat("-", boxWidth-2)+"+", "| "+inner+" |", "+"+strings.Repeat("-", boxWidth-2)+"+")
		if i+1 < len(labels) {
			out = append(out, strings.Repeat(" ", boxWidth/2)+"|", strings.Repeat(" ", boxWidth/2)+"v")
		}
	}
	return out
}

func mermaidEndpointID(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if m := mermaidInlineNodeRE.FindStringSubmatch(s); m != nil && m[0] == s {
		return m[1], true
	}
	return s, mermaidEndpointRE.MatchString(s)
}
