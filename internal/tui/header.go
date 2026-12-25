package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Header contains display metadata for the conversation header.
type Header struct {
	Width              int
	Model              string
	Workspace          string
	GitBranch          string
	State              string
	Mode               string
	Standard           bool
	ContextTokensUsed  int
	ContextTokensLimit int
	PlanMode           bool
}

// RenderHeader formats the compact or standard conversation header.
func RenderHeader(header Header) []string {
	width := max(1, header.Width)
	workspace := header.Workspace
	if workspace == "" {
		workspace = "workspace"
	}
	title := titleStyle.Render("Buddy")
	if !header.Standard {
		location := workspace
		if header.GitBranch != "" {
			location += " (" + header.GitBranch + ")"
		}
		mode := strings.TrimSpace(header.Mode)
		if mode == "" && header.PlanMode {
			mode = "plan"
		}
		state := strings.TrimSpace(header.State)
		var meta []string
		if state != "" {
			meta = append(meta, state)
		} else if mode == "" {
			meta = append(meta, "idle")
		}
		meta = append(meta, location)
		if mode != "" {
			meta = append(meta, mode)
		}
		prefix := title + mutedStyle.Render(" · ")
		avail := max(1, width-ansi.StringWidth(prefix))
		return []string{prefix + mutedStyle.Render(ansi.Truncate(strings.Join(meta, " · "), avail, "…"))}
	}
	metadata := []string{workspace}
	if model := strings.TrimSpace(header.Model); model != "" {
		metadata = append([]string{model}, metadata...)
	}
	if header.GitBranch != "" {
		metadata = append(metadata, header.GitBranch)
	}
	if header.Mode != "" {
		metadata = append(metadata, header.Mode)
	} else if header.PlanMode {
		metadata = append(metadata, "plan")
	}
	return []string{title, mutedStyle.Render(ansi.Truncate(strings.Join(metadata, " · "), width, "…"))}
}
