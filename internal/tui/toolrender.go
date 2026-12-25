package tui

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const (
	maxInlineToolLines = 24
	inlineHeadLines    = 8
	inlineTailLines    = 12
)

var (
	listDirHeaderRe = regexp.MustCompile(`^Directory\s+(.+?)\s+\((\d+)\s+entr(?:y|ies)\):?\s*$`)
	listDirFileRe   = regexp.MustCompile(`^\[FILE\]\s+(.+?)(?:\s+\((\d+)\s+bytes?\))?\s*$`)
	listDirDirRe    = regexp.MustCompile(`^\[DIR\]\s+(.+?)\s*$`)
	listDirLinkRe   = regexp.MustCompile(`^\[LINK\]\s+(.+?)\s*$`)
)

func noColorEnabled() bool {
	return os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb"
}

func isReadOnlyExplorationTool(tool string) bool {
	switch tool {
	case "list_directory",
		"read_file",
		"search_files",
		"glob",
		"lsp_diagnostics",
		"lsp_definition",
		"lsp_references",
		"lsp_hover",
		"lsp_document_symbols",
		"lsp_workspace_symbols",
		"lsp_code_actions",
		"lsp_workspace_diagnostics",
		"repo_map",
		"git_status",
		"git_diff",
		"recall_sessions",
		"load_skill",
		"web_fetch",
		"web_search":
		return true
	default:
		return false
	}
}

func defaultActivityCollapsed(activity Activity, output string) bool {
	failed := activity.ExitCode != nil && *activity.ExitCode != 0
	if failed {
		return false
	}
	if isReadOnlyExplorationTool(activity.Tool) {
		return true
	}
	return len(output) > 500 || activity.OutputRef != ""
}

func formatHumanBytes(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n < kb:
		return fmt.Sprintf("%d B", n)
	case n < mb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	case n < gb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gb))
	}
}

type dirEntry struct {
	name    string
	isDir   bool
	isLink  bool
	size    int64
	hasSize bool
}

func parseListDirectoryOutput(body string) (dirPath string, count int, entries []dirEntry, extra []string, ok bool) {
	lines := strings.Split(strings.TrimSuffix(cleanText(body), "\n"), "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if m := listDirHeaderRe.FindStringSubmatch(line); m != nil {
			dirPath = strings.TrimSpace(m[1])
			if n, err := strconv.Atoi(m[2]); err == nil {
				count = n
			}
			ok = true
			continue
		}
		if m := listDirDirRe.FindStringSubmatch(line); m != nil {
			name := strings.TrimSpace(m[1])
			if !strings.HasSuffix(name, "/") {
				name += "/"
			}
			entries = append(entries, dirEntry{name: name, isDir: true})
			ok = true
			continue
		}
		if m := listDirFileRe.FindStringSubmatch(line); m != nil {
			entry := dirEntry{name: strings.TrimSpace(m[1])}
			if m[2] != "" {
				if size, err := strconv.ParseInt(m[2], 10, 64); err == nil {
					entry.size = size
					entry.hasSize = true
				}
			}
			entries = append(entries, entry)
			ok = true
			continue
		}
		if m := listDirLinkRe.FindStringSubmatch(line); m != nil {
			entries = append(entries, dirEntry{name: strings.TrimSpace(m[1]), isLink: true})
			ok = true
			continue
		}
		extra = append(extra, raw)
	}
	if count == 0 && len(entries) > 0 {
		count = len(entries)
	}
	return dirPath, count, entries, extra, ok
}

func activityMetric(block TranscriptBlock) (pathHint, metric string) {
	if !block.Completed || block.Activity == nil || strings.TrimSpace(block.Body) == "" {
		return "", ""
	}
	body := cleanText(block.Body)
	switch block.Activity.Tool {
	case "list_directory":
		dirPath, count, _, _, ok := parseListDirectoryOutput(body)
		if !ok || count <= 0 {
			return "", ""
		}
		unit := "entries"
		if count == 1 {
			unit = "entry"
		}
		return dirPath, fmt.Sprintf("%d %s", count, unit)
	case "read_file":
		trimmed := strings.TrimSuffix(body, "\n")
		if trimmed == "" {
			return "", ""
		}
		lines := strings.Count(trimmed, "\n") + 1
		unit := "lines"
		if lines == 1 {
			unit = "line"
		}
		return "", fmt.Sprintf("%d %s", lines, unit)
	case "search_files":
		count := countNonEmptyLines(body)
		if count <= 0 {
			return "", ""
		}
		unit := "matches"
		if count == 1 {
			unit = "match"
		}
		return "", fmt.Sprintf("%d %s", count, unit)
	case "glob":
		count := countNonEmptyLines(body)
		if count <= 0 {
			return "", ""
		}
		unit := "files"
		if count == 1 {
			unit = "file"
		}
		return "", fmt.Sprintf("%d %s", count, unit)
	default:
		return "", ""
	}
}

func countNonEmptyLines(text string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func renderToolGutter(lines []string) string {
	gutter := "  │ "
	if !noColorEnabled() {
		gutter = "  " + toolGutterStyle.Render("│") + " "
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = gutter + line
	}
	return strings.Join(out, "\n")
}

func styleToolMuted(text string) string {
	if noColorEnabled() {
		return text
	}
	return mutedStyle.Render(text)
}

func styleToolDir(name string) string {
	if noColorEnabled() {
		return name
	}
	return toolDirStyle.Render(name)
}

func styleToolFile(name string) string {
	if noColorEnabled() {
		return name
	}
	return toolStyle.Render(name)
}

func renderToolBody(block TranscriptBlock) string {
	body := cleanText(block.Body)
	if block.Activity != nil && block.Activity.Tool == "list_directory" {
		if rendered, ok := renderListDirectoryBody(body); ok {
			return rendered
		}
	}
	isDiff := (block.Activity != nil && isDiffTool(block.Activity.Tool)) || looksLikeUnifiedDiff(body)
	if isDiff {
		return renderDiffBody(body)
	}
	return renderGeneralToolBody(body)
}

func renderListDirectoryBody(body string) (string, bool) {
	_, _, entries, extra, ok := parseListDirectoryOutput(body)
	if !ok {
		return "", false
	}
	if len(entries) == 0 && len(extra) == 0 {
		return renderToolGutter([]string{styleToolMuted("(empty directory)")}), true
	}
	maxNameWidth := 0
	for _, entry := range entries {
		if w := ansi.StringWidth(entry.name); w > maxNameWidth {
			maxNameWidth = w
		}
	}
	if maxNameWidth > 44 {
		maxNameWidth = 44
	}
	lines := make([]string, 0, len(entries)+len(extra))
	for _, entry := range entries {
		switch {
		case entry.isDir:
			lines = append(lines, styleToolDir(entry.name))
		case entry.hasSize:
			pad := max(1, maxNameWidth-ansi.StringWidth(entry.name)+2)
			lines = append(lines, styleToolFile(entry.name)+strings.Repeat(" ", pad)+styleToolMuted(formatHumanBytes(entry.size)))
		default:
			lines = append(lines, styleToolFile(entry.name))
		}
	}
	for _, line := range extra {
		lines = append(lines, styleToolMuted(line))
	}
	return renderToolGutter(capInlineToolLines(lines)), true
}

func renderDiffBody(body string) string {
	rawLines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	styled := make([]string, len(rawLines))
	for i, line := range rawLines {
		styled[i] = styleDiffLine(line, line)
	}
	return renderToolGutter(capInlineToolLines(styled))
}

func renderGeneralToolBody(body string) string {
	rawLines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if len(rawLines) > maxInlineToolLines {
		omitted := len(rawLines) - inlineHeadLines - inlineTailLines
		capped := make([]string, 0, inlineHeadLines+1+inlineTailLines)
		for _, line := range rawLines[:inlineHeadLines] {
			capped = append(capped, styleToolMuted(line))
		}
		capped = append(capped, styleToolMuted(fmt.Sprintf("… +%d more lines", omitted)))
		for _, line := range rawLines[len(rawLines)-inlineTailLines:] {
			capped = append(capped, styleToolMuted(line))
		}
		return renderToolGutter(capped)
	}
	styled := make([]string, len(rawLines))
	for i, line := range rawLines {
		styled[i] = styleToolMuted(line)
	}
	return renderToolGutter(styled)
}

func capInlineToolLines(lines []string) []string {
	if len(lines) <= maxInlineToolLines {
		return lines
	}
	omitted := len(lines) - (maxInlineToolLines - 1)
	capped := make([]string, 0, maxInlineToolLines)
	capped = append(capped, lines[:maxInlineToolLines-1]...)
	capped = append(capped, styleToolMuted(fmt.Sprintf("… +%d more lines", omitted)))
	return capped
}
