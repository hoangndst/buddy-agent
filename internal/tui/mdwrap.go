package tui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

var renderedListMarker = regexp.MustCompile(`^( *)(?:[•●▪◦‣]|[-+*]|[0-9]+[.)])\s+`)
var sourceListMarker = regexp.MustCompile(`^( *)(?:[-+*]|[0-9]+[.)])\s+`)

// fixMarkdownIndent repairs continuation rows in terminal Markdown output.
// Glamour's word wrapper can lose the hanging indent of lists and fenced code
// blocks, especially when ANSI sequences are present.
func fixMarkdownIndent(source, rendered string, width int) string {
	var fence byte
	var size int
	hasList := false
	// Index source lines so a continuation is only indented while it still
	// matches the original command. Never shift subsequent code or diagram rows.
	code := map[string][]string{}
	for line := range strings.SplitSeq(source, "\n") {
		if mark, n := markdownFence(line); mark != 0 {
			if fence == 0 {
				fence, size = mark, n
				continue
			}
			if mark == fence && n >= size && strings.TrimSpace(strings.TrimSpace(line)[n:]) == "" {
				fence = 0
				continue
			}
		}
		if fence == 0 {
			hasList = hasList || sourceListMarker.MatchString(line)
			continue
		}
		text := strings.TrimSpace(line)
		if text != "" && ansi.StringWidth(line)+8 > width {
			key := codePrefix(text)
			code[key] = append(code[key], text)
		}
	}
	if !hasList && len(code) == 0 {
		return rendered
	}
	rows := strings.Split(rendered, "\n")
	out := rows[:0]
	indent := 0
	remaining := ""
	afterList := false
	for _, line := range rows {
		plain := ansi.Strip(line)
		text := strings.TrimSpace(plain)
		if text == "" {
			if afterList {
				continue
			}
			afterList = indent > 0
			indent = 0
			remaining = ""
			out = append(out, line)
			continue
		}
		afterList = false
		leading := len(plain) - len(strings.TrimLeft(plain, " "))
		target := 0
		if remaining != "" && strings.HasPrefix(remaining, text) {
			target = 4
			remaining = strings.TrimSpace(remaining[len(text):])
		} else {
			remaining = ""
			if leading >= 4 {
				for _, raw := range code[codePrefix(text)] {
					if strings.HasPrefix(raw, text) {
						remaining = strings.TrimSpace(raw[len(text):])
						break
					}
				}
			}
			if hasList {
				if marker := renderedListMarker.FindString(plain); marker != "" {
					indent = ansi.StringWidth(marker)
				} else {
					target = indent
				}
			}
		}
		// Discard only right-hand padding when making room for the indent.
		if extra := target - leading; extra > 0 && target+ansi.StringWidth(text) <= width {
			line = strings.Repeat(" ", extra) + ansi.Truncate(line, width-extra, "")
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func codePrefix(text string) string {
	word, _, _ := strings.Cut(text, " ")
	return word[:min(4, len(word))]
}
