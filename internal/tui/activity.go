package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// RenderBlock formats one transcript block and its child activity rows.
func RenderBlock(block TranscriptBlock, blocks []TranscriptBlock, width int, streamingText, selectedActivity string, focused bool) (string, int) {
	if width < 1 {
		width = 80
	}
	var content string
	childOffset := -1
	switch block.Kind {
	case BlockUserMessage:
		content = renderUserMessage(block.Body, width)
	case BlockAssistantMessage:
		body := block.Body
		if block.Role != "reasoning" && block.Streaming && streamingText != "" && len(streamingText) > len(body) {
			body = streamingText
		}
		if block.Role == "reasoning" {
			if block.Collapsed {
				content = thoughtStyle.Render("▸ Thinking…")
			} else {
				content = thoughtStyle.Render("▾ Thinking…") + "\n" + thoughtStyle.Render(cleanText(body))
			}
		} else if strings.TrimSpace(body) == "" {
			if !block.Streaming {
				return "", -1
			}
			content = buddyMarkStyle.Render("◆") + " " + mutedStyle.Render("Thinking through it…")
		} else {
			body = cleanText(body)
			if block.Streaming {
				body = closeUnclosedCodeFence(body)
			}
			if rendered, err := RenderMarkdown(body, max(1, width-4)); err == nil {
				body = strings.TrimLeft(rendered, "\n")
			}
			content = buddyMarkStyle.Render("◆") + " " + body
		}
	case BlockToolActivity:
		icon, elapsed := activityPresentation(block)
		header := activitySummary(block.Header)
		pathHint, metric := activityMetric(block)
		summary := ""
		if block.Activity != nil && block.Activity.Summary != "" {
			summary = cleanText(block.Activity.Summary)
		} else if pathHint != "" && !strings.Contains(header, pathHint) {
			summary = cleanText(pathHint)
		}
		if summary != "" {
			header += " · " + summary
		}
		if metric != "" && !strings.Contains(summary, metric) {
			header += " · " + metric
		}
		statusStyle := toolRunning
		if block.Completed {
			statusStyle = toolSucceeded
			if block.Activity != nil && block.Activity.ExitCode != nil && *block.Activity.ExitCode != 0 {
				statusStyle = toolFailed
			}
		}
		label := statusStyle.Render(icon) + " " + toolStyle.Render(header+elapsed)
		if block.Collapsed || block.Body == "" {
			content = label
		} else if !block.Completed && block.Streaming {
			content = label + "\n" + block.Body
		} else {
			content = label + "\n" + renderToolBody(block)
		}
		children := childActivities(block.ID, blocks)
		if len(children) > 0 {
			completed := 0
			for _, child := range children {
				if child.Completed {
					completed++
				}
			}
			count := fmt.Sprintf("%d steps", len(children))
			if len(children) == 1 {
				count = "1 step"
			}
			if completed == len(children) {
				count += " completed"
			}
			content = toolStyle.Render(fmt.Sprintf("[Subagent: %s (%s)]", subagentName(block), count))
			if !block.Collapsed {
				for _, child := range children {
					childLine := "  ↳ " + cleanText(child.Header)
					if child.Activity != nil && child.Activity.OutputRef != "" {
						childLine += "  ·  Enter to inspect"
					}
					if child.ID == selectedActivity && child.Kind != BlockUserMessage {
						childOffset = len(content)
						if focused {
							childLine = selectedActivityStyle.Width(max(1, width)).Render("› " + strings.TrimSpace(childLine))
						}
					}
					content += "\n" + childLine
					if child.Body != "" && !child.Collapsed {
						content += "\n    " + cleanText(child.Body)
					}
				}
				if block.Body != "" {
					content += "\n" + mutedStyle.Render(cleanText(block.Body))
				}
			}
		}
	case BlockSubagentActivity:
		header := block.Header
		if header == "" {
			header = "Subagent"
		}
		content = titleStyle.Render("↳ "+cleanText(header)) + "\n"
		if !block.Collapsed {
			content += cleanText(block.Body)
		}
	case BlockSystemStatus:
		body := mutedStyle.Render(cleanText(block.Body))
		if block.Header != "" {
			content = titleStyle.Render(cleanText(block.Header)) + "\n" + body
		} else {
			content = body
		}
	case BlockActivityGroup:
		if block.Work != nil && block.Collapsed {
			content = toolStyle.Render(block.Work.label(true))
			break
		}
		children := activityGroupChildren(block.ID, blocks)
		if block.Work != nil {
			content = toolStyle.Render(block.Work.label(false))
		} else {
			content = mutedStyle.Render(ansi.Truncate(activityGroupSummary(block, children), width, "…"))
		}
		if !block.Collapsed {
			if block.Work != nil && block.OmittedActivities > 0 {
				content += fmt.Sprintf("\n  %d more omitted", block.OmittedActivities)
			}
			for _, child := range children {
				rendered, nestedOffset := RenderBlock(child, blocks, max(1, width-2), streamingText, selectedActivity, focused)
				if child.ID == selectedActivity && child.Kind != BlockUserMessage {
					childOffset = len(content)
				} else if nestedOffset >= 0 {
					childOffset = len(content) + len("\n  ") + len(strings.ReplaceAll(rendered[:nestedOffset], "\n", "\n  "))
				}
				content += "\n  " + strings.ReplaceAll(rendered, "\n", "\n  ")
			}
		}
	default:
		content = cleanText(block.Body)
	}
	if focused && block.ID == selectedActivity && block.Kind != BlockUserMessage {
		content = selectedActivityStyle.Width(max(1, width)).Render("› " + content)
	}
	return content, childOffset
}

func renderUserMessage(body string, width int) string {
	body = cleanText(body)
	var lines []string
	for i, sourceLine := range strings.Split(body, "\n") {
		prefix := "  "
		if i == 0 {
			// Keep this plain text inside chatStyle. A nested Lipgloss style emits
			// a full SGR reset after the marker, which clears the panel background
			// for the rest of the first line in terminals that honor those resets.
			prefix = "› "
		}
		wrapped := strings.Split(ansi.Wrap(sourceLine, max(1, width-2), ""), "\n")
		for j, line := range wrapped {
			if i > 0 || j > 0 {
				prefix = "  "
			}
			lines = append(lines, prefix+line)
		}
	}
	if width >= 80 {
		lines = append([]string{""}, lines...)
		lines = append(lines, "")
	}
	return chatStyle.Width(width).Render(strings.Join(lines, "\n"))
}

func activityGroupChildren(groupID string, blocks []TranscriptBlock) []TranscriptBlock {
	var children []TranscriptBlock
	for _, block := range blocks {
		if block.GroupID == groupID {
			children = append(children, block)
		}
	}
	return children
}

func activityGroupSummary(group TranscriptBlock, children []TranscriptBlock) string {
	arrow := "▸"
	if !group.Collapsed {
		arrow = "▾"
	}
	commands, files, other, failed, running := 0, 0, 0, 0, 0
	latest := ""
	for _, child := range children {
		a := child.Activity
		if a == nil {
			other++
			continue
		}
		if !child.Completed {
			running++
		} else if a.ExitCode != nil && *a.ExitCode != 0 {
			failed++
		}
		preview := strings.Join(strings.Fields(cleanText(a.Summary)), " ")
		switch a.Tool {
		case "bash":
			commands++
			latest = "Ran"
			if !child.Completed {
				latest = "Running"
			}
			if preview == "" {
				preview = "shell command"
			}
		case "read_file", "search_files", "list_directory":
			files++
			latest = map[string]string{"read_file": "Read", "search_files": "Searched", "list_directory": "Listed"}[a.Tool]
		default:
			other++
			latest = strings.ReplaceAll(cleanText(a.Tool), "_", " ")
		}
		latest = strings.TrimSpace(latest + " " + preview)
	}
	parts := []string{}
	if files > 0 {
		parts = append(parts, "Explored files")
	}
	if commands > 0 {
		label := fmt.Sprintf("Ran %d commands", commands)
		if commands == 1 {
			label = "Ran 1 command"
		}
		if running > 0 {
			label = strings.TrimPrefix(label, "Ran ")
		}
		parts = append(parts, label)
	}
	if other > 0 {
		parts = append(parts, fmt.Sprintf("%d other calls", other))
	}
	if running > 0 {
		parts = append(parts, fmt.Sprintf("%d running", running))
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	if group.OmittedActivities > 0 {
		parts = append(parts, fmt.Sprintf("%d omitted", group.OmittedActivities))
	}
	if len(children) == 1 && group.OmittedActivities == 0 && latest != "" {
		parts = []string{latest}
		if failed > 0 {
			parts = []string{"Failed · " + strings.TrimPrefix(latest, "Ran ")}
		}
	} else if latest != "" {
		parts = append(parts, strings.TrimPrefix(latest, "Ran "))
	}
	return arrow + " " + strings.Join(parts, " · ")
}

func activityPresentation(block TranscriptBlock) (string, string) {
	icon := "●"
	if block.Completed {
		icon = "✓"
		if block.Activity != nil && block.Activity.ExitCode != nil && *block.Activity.ExitCode != 0 {
			icon = "!"
		}
	}
	elapsed := ""
	if block.Activity != nil && block.Activity.Elapsed >= 50*time.Millisecond {
		elapsed = "  ·  " + block.Activity.Elapsed.Round(100*time.Millisecond).String()
	} else if !block.Completed && !block.CreatedAt.IsZero() {
		elapsed = "  ·  " + time.Since(block.CreatedAt).Round(time.Second).String()
	}
	return icon, elapsed
}

func activitySummary(header string) string {
	for _, prefix := range []string{"Running ", "Done ", "Failed "} {
		header = strings.TrimPrefix(header, prefix)
	}
	if header == "bash" {
		return "shell command"
	}
	replacer := strings.NewReplacer(
		"read_file", "read file",
		"list_directory", "list directory",
		"search_files", "search files",
	)
	return replacer.Replace(header)
}

func childActivities(parentID string, blocks []TranscriptBlock) []TranscriptBlock {
	var children []TranscriptBlock
	for _, block := range blocks {
		if block.ParentID == parentID {
			children = append(children, block)
		}
	}
	return children
}

func subagentName(block TranscriptBlock) string {
	if block.Activity != nil && block.Activity.Tool == "invoke_subagent" {
		if block.Activity.AgentName != "" {
			return cleanText(block.Activity.AgentName)
		}
		return "worker"
	}
	return cleanText(block.Header)
}

func cleanText(value string) string {
	value = ansi.Strip(value)
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, value)
}
