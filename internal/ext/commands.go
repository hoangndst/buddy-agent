package ext

import (
	"slices"
	"strings"
)

// CustomCommand represents a reusable slash command loaded from
// ~/.buddy/commands/*.md (global) or .buddy/commands/*.md (project).
type CustomCommand struct {
	Name        string
	Description string
	Model       string
	Agent       string
	Body        string
	SourcePath  string
	Scope       string // "global" or "project"
}

// LoadCommands reads custom slash commands from ~/.buddy/commands/*.md and
// <workspace>/.buddy/commands/*.md. Project commands override global commands
// with the same name. Project reads are confined via os.OpenRoot(workspace),
// and files larger than MaxFileBytes (32 KiB) are skipped.
func LoadCommands(homeDir, workspace string) ([]CustomCommand, error) {
	entries, err := loadMarkdownEntries(homeDir, workspace, "commands")
	if err != nil {
		return nil, err
	}

	byName := make(map[string]CustomCommand, len(entries))
	for _, entry := range entries {
		fm, body := parseFrontmatter(entry.content)
		name := strings.TrimSpace(fm.string("name"))
		if name == "" {
			name = entry.stem
		}
		if name == "" {
			continue
		}

		trimmedBody := strings.TrimSpace(body)
		desc := strings.TrimSpace(fm.string("description"))
		if desc == "" {
			desc = firstNonEmptyLine(trimmedBody)
		}

		// Project entries appear after global entries, so they override on name collision.
		byName[name] = CustomCommand{
			Name:        name,
			Description: desc,
			Model:       strings.TrimSpace(fm.string("model")),
			Agent:       strings.TrimSpace(fm.string("agent")),
			Body:        trimmedBody,
			SourcePath:  entry.sourcePath,
			Scope:       entry.scope,
		}
	}

	out := make([]CustomCommand, 0, len(byName))
	for _, cmd := range byName {
		out = append(out, cmd)
	}
	slices.SortFunc(out, func(a, b CustomCommand) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// ExpandCommand substitutes $ARGUMENTS in cmd.Body with args. If $ARGUMENTS is
// not present and args is non-empty, args is appended to the command body.
func ExpandCommand(cmd CustomCommand, args string) string {
	if strings.Contains(cmd.Body, "$ARGUMENTS") {
		return strings.ReplaceAll(cmd.Body, "$ARGUMENTS", args)
	}
	if args == "" {
		return cmd.Body
	}
	if cmd.Body == "" {
		return args
	}
	return strings.TrimRight(cmd.Body, "\n") + "\n\n" + args
}
