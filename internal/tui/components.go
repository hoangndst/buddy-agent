package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// ChoiceList is a bounded picker view over UI-owned labels or rich Choice entries.
type ChoiceList struct {
	Label       string
	Items       []string
	Choices     []Choice
	Cursor      int
	Height      int
	Width       int
	FilterQuery string
}

// RenderChoiceList renders a scrollable picker list with optional detail, state,
// timestamp columns, active-row highlight, and inline fuzzy filter header.
func RenderChoiceList(list ChoiceList) []string {
	lines := []string{titleStyle.Render(list.Label)}
	if list.FilterQuery != "" {
		lines = append(lines, mutedStyle.Render("filter: ")+cleanText(list.FilterQuery))
	}
	headerRows := len(lines)
	if list.Height <= headerRows {
		return lines[:min(len(lines), max(0, list.Height))]
	}
	count := len(list.Items)
	useChoices := len(list.Choices) > 0
	if useChoices {
		count = len(list.Choices)
	}
	bodyRows := list.Height - headerRows
	if count == 0 {
		if list.FilterQuery != "" {
			lines = append(lines, mutedStyle.Render("  (no matches)"))
		}
		return lines
	}
	start := max(0, min(list.Cursor-bodyRows+1, count-bodyRows))
	for i := start; i < min(count, start+bodyRows); i++ {
		marker := "  "
		if i == list.Cursor {
			marker = "› "
		}
		var row string
		if useChoices {
			row = formatChoiceRow(marker, list.Choices[i], list.Width)
		} else {
			row = marker + cleanText(list.Items[i])
			if list.Width > 0 {
				row = ansi.Truncate(row, list.Width, "…")
			}
		}
		if i == list.Cursor {
			if list.Width > 0 {
				if pad := list.Width - ansi.StringWidth(row); pad > 0 {
					row += strings.Repeat(" ", pad)
				}
			}
			row = selectedOptionStyle.Render(row)
		}
		lines = append(lines, row)
	}
	return lines
}

func formatChoiceRow(marker string, c Choice, width int) string {
	parts := []string{marker + cleanText(c.Label)}
	if detail := strings.TrimSpace(cleanText(c.Detail)); detail != "" {
		parts = append(parts, detail)
	}
	if state := strings.TrimSpace(cleanText(c.State)); state != "" {
		parts = append(parts, "["+state+"]")
	}
	if ts := strings.TrimSpace(cleanText(c.Timestamp)); ts != "" {
		parts = append(parts, ts)
	}
	row := strings.Join(parts, "  ")
	if width > 0 {
		row = ansi.Truncate(row, width, "…")
	}
	return row
}

// filterChoices returns choices matching query via case-insensitive fuzzy match on Label or Detail.
func filterChoices(choices []Choice, query string) []Choice {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return choices
	}
	out := make([]Choice, 0, len(choices))
	for _, c := range choices {
		if _, ok := fuzzyMatchScore(q, c.Label); ok {
			out = append(out, c)
			continue
		}
		if c.Detail != "" {
			if _, ok := fuzzyMatchScore(q, c.Detail); ok {
				out = append(out, c)
				continue
			}
		}
		if c.State != "" && strings.Contains(strings.ToLower(c.State), q) {
			out = append(out, c)
		}
	}
	return out
}

// CompletionView contains the already-filtered items and current window.
type CompletionView struct {
	Kind     string
	Commands []SlashCommand
	Files    []string
	Cursor   int
	Start    int
	Rows     int
}

// RenderCompletion draws the visible completion window.
func RenderCompletion(view CompletionView) []string {
	var rows []string
	if view.Kind == "command" {
		for i := view.Start; i < min(view.Start+view.Rows, len(view.Commands)); i++ {
			marker := "  "
			if i == view.Cursor {
				marker = "› "
			}
			command := view.Commands[i]
			rows = append(rows, marker+cleanText(command.Name)+"  "+mutedStyle.Render(cleanText(command.Description+" "+command.ArgsHint)))
		}
		return rows
	}
	for i := view.Start; i < min(view.Start+view.Rows, len(view.Files)); i++ {
		marker := "  "
		if i == view.Cursor {
			marker = "› "
		}
		rows = append(rows, marker+cleanText(view.Files[i]))
	}
	return rows
}
