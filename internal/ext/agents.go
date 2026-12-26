// Package ext loads custom project commands and agent definitions from .buddy/.
package ext

import (
	"slices"
	"strings"
)

// CustomAgent represents a custom subagent persona loaded from
// ~/.buddy/agents/*.md (global) or .buddy/agents/*.md (project).
type CustomAgent struct {
	Name            string
	Description     string
	Model           string
	ReasoningEffort string
	ReadOnly        bool
	Tools           []string
	DisallowedTools []string
	SystemPrompt    string
	SourcePath      string
	Scope           string // "global" or "project"
}

// LoadAgents reads custom subagent definitions from ~/.buddy/agents/*.md and
// <workspace>/.buddy/agents/*.md. Project agents override global agents with
// the same name. Project reads are confined via os.OpenRoot(workspace), and
// files larger than MaxFileBytes (32 KiB) are skipped.
func LoadAgents(homeDir, workspace string) ([]CustomAgent, error) {
	entries, err := loadMarkdownEntries(homeDir, workspace, "agents")
	if err != nil {
		return nil, err
	}

	byName := make(map[string]CustomAgent, len(entries))
	for _, entry := range entries {
		fm, body := parseFrontmatter(entry.content)
		name := strings.TrimSpace(fm.string("name"))
		if name == "" {
			name = entry.stem
		}
		if name == "" {
			continue
		}

		systemPrompt := strings.TrimSpace(body)
		desc := strings.TrimSpace(fm.string("description"))
		if desc == "" {
			desc = firstNonEmptyLine(systemPrompt)
		}

		// Project entries appear after global entries, so they override on name collision.
		byName[name] = CustomAgent{
			Name:            name,
			Description:     desc,
			Model:           strings.TrimSpace(fm.string("model")),
			ReasoningEffort: strings.TrimSpace(fm.string("reasoning_effort", "reasoningEffort")),
			ReadOnly:        fm.bool("read_only", "readOnly", "readonly"),
			Tools:           fm.list("tools"),
			DisallowedTools: fm.list("disallowed_tools", "disallowedTools"),
			SystemPrompt:    systemPrompt,
			SourcePath:      entry.sourcePath,
			Scope:           entry.scope,
		}
	}

	out := make([]CustomAgent, 0, len(byName))
	for _, agent := range byName {
		out = append(out, agent)
	}
	slices.SortFunc(out, func(a, b CustomAgent) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}
