package tui

import (
	"os"
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

var (
	mermaidEndpointRE    = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	mermaidInlineNodeRE  = regexp.MustCompile(`([A-Za-z0-9_]+)\s*(?:\[([^\]]*)\]|\{([^}]*)\}|\(([^)]*)\))`)
	mermaidSeqMsgRE      = regexp.MustCompile(`^([A-Za-z0-9_]+)\s*(->>|-->>|->|-->|-x|--x)\s*([A-Za-z0-9_]+)\s*:\s*(.*)$`)
	mermaidParticipantRE = regexp.MustCompile(`(?i)^(?:participant|actor)\s+([A-Za-z0-9_]+)(?:\s+as\s+(.+))?$`)
	mermaidEdgeLabelRE   = regexp.MustCompile(`-->\s*\|([^|]*)\|\s*`)
)

type boxChars struct {
	tl, tr, bl, br string
	h, v           string
	arrowR, arrowD string
	arrowL         string
	tee            string
}

func diagramBoxChars() boxChars {
	if os.Getenv("TERM") == "dumb" {
		return boxChars{
			tl: "+", tr: "+", bl: "+", br: "+",
			h: "-", v: "|",
			arrowR: "-->", arrowD: "v", arrowL: "<--",
			tee: "+",
		}
	}
	return boxChars{
		tl: "┌", tr: "┐", bl: "└", br: "┘",
		h: "─", v: "│",
		arrowR: "─►", arrowD: "▼", arrowL: "◄─",
		tee: "┬",
	}
}

// renderMermaidFences replaces supported Mermaid flowchart (linear, branching,
// edge-labeled) and sequenceDiagram fences with crisp Unicode box-drawing
// diagrams (falling back to ASCII when TERM=dumb).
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
		var diagram []string
		var ok bool
		if isSequenceDiagram(body) {
			diagram, ok = renderSequenceDiagram(body, width)
		} else {
			diagram, ok = renderFlowchart(body, width)
		}
		if ok {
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

func isSequenceDiagram(lines []string) bool {
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "%%") {
			continue
		}
		return strings.EqualFold(line, "sequenceDiagram")
	}
	return false
}

type flowEdge struct {
	from, to, label string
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
	var nodeOrder []string
	seenNode := map[string]bool{}
	addNode := func(id, label string) {
		if label != "" {
			nodes[id] = label
		} else if _, ok := nodes[id]; !ok {
			nodes[id] = id
		}
		if !seenNode[id] {
			seenNode[id] = true
			nodeOrder = append(nodeOrder, id)
		}
	}

	var edges []flowEdge
	for _, raw := range lines[1:] {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "%%") {
			continue
		}
		if !strings.Contains(line, "-->") {
			if m := mermaidInlineNodeRE.FindStringSubmatch(line); m != nil && m[0] == line {
				addNode(m[1], pickNodeLabel(m))
				continue
			}
			return nil, false
		}
		// Extract edge labels sequentially from `-->|label|`.
		var labels []string
		normalized := mermaidEdgeLabelRE.ReplaceAllStringFunc(line, func(seg string) string {
			sub := mermaidEdgeLabelRE.FindStringSubmatch(seg)
			if len(sub) > 1 {
				labels = append(labels, strings.TrimSpace(sub[1]))
			}
			return "-->"
		})
		// Count raw arrows to keep label indices aligned.
		parts := strings.Split(normalized, "-->")
		labelIdx := 0
		for i := 0; i+1 < len(parts); i++ {
			leftID, leftLabel, leftOK := mermaidEndpoint(parts[i])
			rightID, rightLabel, rightOK := mermaidEndpoint(parts[i+1])
			if !leftOK || !rightOK {
				return nil, false
			}
			addNode(leftID, leftLabel)
			addNode(rightID, rightLabel)
			edgeLabel := ""
			if labelIdx < len(labels) && strings.Contains(line, "|"+labels[labelIdx]+"|") {
				// Attach label when original segment carried a pipe label.
				if strings.Contains(raw, "|") {
					edgeLabel = labels[labelIdx]
					labelIdx++
				}
			}
			edges = append(edges, flowEdge{from: leftID, to: rightID, label: edgeLabel})
		}
	}
	if len(edges) == 0 {
		return nil, false
	}
	for _, id := range nodeOrder {
		if ansi.StringWidth(nodes[id])+4 > width {
			return nil, false
		}
	}
	bc := diagramBoxChars()

	// Check if strictly linear chain without edge labels.
	isLinear := true
	hasLabels := false
	ids := []string{edges[0].from}
	for _, e := range edges {
		if e.label != "" {
			hasLabels = true
		}
		if ids[len(ids)-1] != e.from {
			isLinear = false
		} else {
			ids = append(ids, e.to)
		}
	}
	if isLinear && !hasLabels {
		labels := make([]string, len(ids))
		for i, id := range ids {
			labels[i] = nodes[id]
		}
		if direction == "LR" && horizontalWidth(labels, bc) <= width {
			return horizontalDiagram(labels, bc), true
		}
		return verticalDiagram(labels, bc), true
	}

	// Branching or edge-labeled flowchart rendering.
	return renderBranchingFlowchart(nodeOrder, nodes, edges, bc, width), true
}

func renderBranchingFlowchart(nodeOrder []string, nodes map[string]string, edges []flowEdge, bc boxChars, width int) []string {
	outgoing := map[string][]flowEdge{}
	inDegree := map[string]int{}
	for _, e := range edges {
		outgoing[e.from] = append(outgoing[e.from], e)
		inDegree[e.to]++
	}
	// Render each node box with its outgoing branches indented clearly.
	var out []string
	rendered := map[string]bool{}
	var roots []string
	for _, id := range nodeOrder {
		if inDegree[id] == 0 {
			roots = append(roots, id)
		}
	}
	if len(roots) == 0 && len(nodeOrder) > 0 {
		roots = []string{nodeOrder[0]}
	}

	var draw func(id string, indent string)
	draw = func(id string, indent string) {
		label := nodes[id]
		box := renderBox(label, bc)
		for _, row := range box {
			out = append(out, ansi.Truncate(indent+row, width, "…"))
		}
		if rendered[id] {
			return
		}
		rendered[id] = true
		children := outgoing[id]
		if len(children) == 0 {
			return
		}
		if len(children) == 1 {
			e := children[0]
			arrow := indent + "  " + bc.v
			if e.label != "" {
				arrow += " " + e.label
			}
			out = append(out, ansi.Truncate(arrow, width, "…"))
			out = append(out, indent+"  "+bc.arrowD)
			draw(e.to, indent)
			return
		}
		for i, e := range children {
			branchPrefix := indent + "  " + bc.bl + bc.h + bc.arrowR + " "
			if i+1 < len(children) {
				branchPrefix = indent + "  " + bc.v + bc.h + bc.arrowR + " "
			}
			line := branchPrefix
			if e.label != "" {
				line += "[" + e.label + "] "
			}
			out = append(out, ansi.Truncate(line+nodes[e.to], width, "…"))
			if len(outgoing[e.to]) > 0 && !rendered[e.to] {
				draw(e.to, indent+"    ")
			}
		}
	}
	for i, r := range roots {
		if i > 0 {
			out = append(out, "")
		}
		draw(r, "")
	}
	return out
}

func renderBox(label string, bc boxChars) []string {
	w := ansi.StringWidth(label) + 2
	return []string{
		bc.tl + strings.Repeat(bc.h, w) + bc.tr,
		bc.v + " " + label + " " + bc.v,
		bc.bl + strings.Repeat(bc.h, w) + bc.br,
	}
}

type seqMessage struct {
	from, to, arrow, text string
}

func renderSequenceDiagram(lines []string, width int) ([]string, bool) {
	participants := map[string]string{}
	var order []string
	seen := map[string]bool{}
	addParticipant := func(id, alias string) {
		if !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
		if alias != "" {
			participants[id] = strings.TrimSpace(alias)
		} else if _, ok := participants[id]; !ok {
			participants[id] = id
		}
	}
	var messages []seqMessage
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "%%") || strings.EqualFold(line, "sequenceDiagram") {
			continue
		}
		if m := mermaidParticipantRE.FindStringSubmatch(line); m != nil {
			addParticipant(m[1], m[2])
			continue
		}
		if m := mermaidSeqMsgRE.FindStringSubmatch(line); m != nil {
			addParticipant(m[1], "")
			addParticipant(m[3], "")
			messages = append(messages, seqMessage{
				from:  m[1],
				arrow: m[2],
				to:    m[3],
				text:  strings.TrimSpace(m[4]),
			})
			continue
		}
		return nil, false
	}
	if len(order) == 0 || len(messages) == 0 {
		return nil, false
	}

	bc := diagramBoxChars()
	// Compute column centers for each participant.
	colW := 14
	if len(order) > 0 && width > 0 {
		colW = max(10, min(22, width/len(order)))
	}
	for _, id := range order {
		colW = max(colW, ansi.StringWidth(participants[id])+4)
	}
	totalW := len(order) * colW
	if totalW > width && width >= len(order)*6 {
		colW = width / len(order)
		totalW = len(order) * colW
	}

	centers := make(map[string]int, len(order))
	var top, mid, bot strings.Builder
	for i, id := range order {
		label := participants[id]
		boxW := ansi.StringWidth(label) + 2
		if boxW+2 > colW {
			label = ansi.Truncate(label, max(1, colW-4), "…")
			boxW = ansi.StringWidth(label) + 2
		}
		padLeft := max(0, (colW-boxW-2)/2)
		padRight := max(0, colW-boxW-2-padLeft)
		top.WriteString(strings.Repeat(" ", padLeft) + bc.tl + strings.Repeat(bc.h, boxW) + bc.tr + strings.Repeat(" ", padRight))
		mid.WriteString(strings.Repeat(" ", padLeft) + bc.v + " " + label + " " + bc.v + strings.Repeat(" ", padRight))
		bot.WriteString(strings.Repeat(" ", padLeft) + bc.bl + strings.Repeat(bc.h, boxW) + bc.br + strings.Repeat(" ", padRight))
		centers[id] = i*colW + padLeft + (boxW+2)/2
	}

	lifeline := func() []rune {
		row := make([]rune, max(totalW, 1))
		for i := range row {
			row[i] = ' '
		}
		vr := []rune(bc.v)[0]
		for _, id := range order {
			if c := centers[id]; c >= 0 && c < len(row) {
				row[c] = vr
			}
		}
		return row
	}

	out := []string{top.String(), mid.String(), bot.String()}
	hr := []rune(bc.h)[0]
	for _, msg := range messages {
		// Label line.
		fromC, toC := centers[msg.from], centers[msg.to]
		if msg.text != "" {
			lr := lifeline()
			start := min(fromC, toC) + 1
			textRunes := []rune(msg.text)
			for i, r := range textRunes {
				pos := start + i
				if pos >= len(lr) {
					break
				}
				lr[pos] = r
			}
			out = append(out, string(lr))
		}
		// Arrow line.
		ar := lifeline()
		if fromC < toC {
			for pos := fromC + 1; pos < toC && pos < len(ar); pos++ {
				if strings.HasPrefix(msg.arrow, "--") && (pos-fromC)%2 == 0 {
					ar[pos] = ' '
				} else {
					ar[pos] = hr
				}
			}
			if toC-1 >= 0 && toC-1 < len(ar) {
				if os.Getenv("TERM") == "dumb" {
					ar[toC-1] = '>'
				} else {
					ar[toC-1] = '►'
				}
			}
		} else if fromC > toC {
			for pos := toC + 1; pos < fromC && pos < len(ar); pos++ {
				if strings.HasPrefix(msg.arrow, "--") && (pos-toC)%2 == 0 {
					ar[pos] = ' '
				} else {
					ar[pos] = hr
				}
			}
			if toC+1 >= 0 && toC+1 < len(ar) {
				if os.Getenv("TERM") == "dumb" {
					ar[toC+1] = '<'
				} else {
					ar[toC+1] = '◄'
				}
			}
		}
		out = append(out, string(ar))
	}
	out = append(out, string(lifeline()))
	return out, true
}

func horizontalWidth(labels []string, bc boxChars) int {
	w := 0
	for _, s := range labels {
		w += ansi.StringWidth(s) + 4
	}
	if len(labels) > 1 {
		w += (len(labels) - 1) * (ansi.StringWidth(bc.arrowR) + 2)
	}
	return w
}

func horizontalDiagram(labels []string, bc boxChars) []string {
	arrow := " " + bc.arrowR + " "
	gap := strings.Repeat(" ", ansi.StringWidth(arrow))
	var top, mid, bot strings.Builder
	for i, label := range labels {
		if i > 0 {
			top.WriteString(gap)
			mid.WriteString(arrow)
			bot.WriteString(gap)
		}
		w := ansi.StringWidth(label) + 2
		top.WriteString(bc.tl + strings.Repeat(bc.h, w) + bc.tr)
		mid.WriteString(bc.v + " " + label + " " + bc.v)
		bot.WriteString(bc.bl + strings.Repeat(bc.h, w) + bc.br)
	}
	return []string{top.String(), mid.String(), bot.String()}
}

func verticalDiagram(labels []string, bc boxChars) []string {
	var out []string
	boxWidth := 0
	for _, label := range labels {
		boxWidth = max(boxWidth, ansi.StringWidth(label)+4)
	}
	for i, label := range labels {
		pad := (boxWidth - ansi.StringWidth(label) - 4) / 2
		inner := strings.Repeat(" ", pad) + label + strings.Repeat(" ", boxWidth-4-ansi.StringWidth(label)-pad)
		out = append(out,
			bc.tl+strings.Repeat(bc.h, boxWidth-2)+bc.tr,
			bc.v+" "+inner+" "+bc.v,
			bc.bl+strings.Repeat(bc.h, boxWidth-2)+bc.br,
		)
		if i+1 < len(labels) {
			out = append(out, strings.Repeat(" ", boxWidth/2)+bc.v, strings.Repeat(" ", boxWidth/2)+bc.arrowD)
		}
	}
	return out
}

func pickNodeLabel(m []string) string {
	label := m[2]
	if label == "" {
		label = m[3]
	}
	if label == "" {
		label = m[4]
	}
	return label
}

func mermaidEndpoint(s string) (string, string, bool) {
	s = strings.TrimSpace(s)
	if m := mermaidInlineNodeRE.FindStringSubmatch(s); m != nil && m[0] == s {
		return m[1], pickNodeLabel(m), true
	}
	return s, "", mermaidEndpointRE.MatchString(s)
}
