package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// GlobTool discovers workspace files matching glob patterns (including '**').
type GlobTool struct {
	workspace string
}

// NewGlobTool creates a new GlobTool bound to workspace.
func NewGlobTool(workspace string) *GlobTool {
	return &GlobTool{workspace: workspace}
}

// Name returns the identifier of the tool.
func (g *GlobTool) Name() string {
	return "glob"
}

// Description returns a human-readable explanation of the tool.
func (g *GlobTool) Description() string {
	return "Find files in the workspace matching a glob pattern (supports '**' recursive matching and respects .gitignore)."
}

// Parameters returns the JSON schema definition for tool arguments.
func (g *GlobTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pattern": map[string]any{
				"type":        "string",
				"description": "Glob pattern to match file paths against (e.g. '**/*.go', 'src/**/*.ts', '*.md').",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "Subdirectory within the workspace to search. Defaults to '.'.",
				"default":     ".",
			},
			"sort": map[string]any{
				"type":        "string",
				"enum":        []string{"mtime", "path"},
				"description": "Sort order: 'mtime' (newest first, default) or 'path' (alphabetical).",
				"default":     "mtime",
			},
			"max_results": map[string]any{
				"type":        "integer",
				"description": "Maximum number of file paths to return. Defaults to 100 (max 500).",
				"default":     100,
			},
		},
		"required": []string{"pattern"},
	}
}

type globInput struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path"`
	Sort       string `json:"sort"`
	MaxResults int    `json:"max_results"`
}

type globMatch struct {
	relPath string
	mtime   time.Time
}

// Execute walks the workspace root, respects .gitignore, and returns matched files.
func (g *GlobTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var input globInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if strings.TrimSpace(input.Pattern) == "" {
		return "", errors.New("pattern cannot be empty")
	}
	if input.Path == "" {
		input.Path = "."
	}
	sortMode := strings.ToLower(strings.TrimSpace(input.Sort))
	if sortMode == "" {
		sortMode = "mtime"
	}
	if sortMode != "mtime" && sortMode != "path" {
		return "", fmt.Errorf("invalid sort mode %q (expected 'mtime' or 'path')", input.Sort)
	}
	maxResults := input.MaxResults
	if maxResults <= 0 {
		maxResults = 100
	}
	if maxResults > 500 {
		maxResults = 500
	}

	startPath, err := resolvePath(g.workspace, input.Path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(g.workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	cleanStart := filepath.ToSlash(startPath)
	fsys := root.FS()
	matcher := newGitignoreMatcher()
	matcher.loadDir(fsys, ".")
	if cleanStart != "." {
		// Load intermediate .gitignore files between workspace root and cleanStart.
		parts := strings.Split(cleanStart, "/")
		cur := ""
		for _, part := range parts {
			if cur == "" {
				cur = part
			} else {
				cur = cur + "/" + part
			}
			matcher.loadDir(fsys, cur)
		}
	}

	allowHidden := strings.HasPrefix(input.Pattern, ".")
	var matches []globMatch

	walkErr := fs.WalkDir(fsys, cleanStart, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() {
			if p != cleanStart {
				name := entry.Name()
				if name == ".git" || (!allowHidden && strings.HasPrefix(name, ".")) {
					return fs.SkipDir
				}
				if matcher.isIgnored(p, true) {
					return fs.SkipDir
				}
				matcher.loadDir(fsys, p)
			}
			return nil
		}

		if matcher.isIgnored(p, false) {
			return nil
		}

		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}

		relToStart := p
		if cleanStart != "." {
			relToStart = strings.TrimPrefix(p, cleanStart+"/")
		}
		if !matchGlob(input.Pattern, relToStart) {
			return nil
		}

		matches = append(matches, globMatch{
			relPath: p,
			mtime:   info.ModTime(),
		})
		return nil
	})
	if walkErr != nil {
		return "", fmt.Errorf("glob failed: %w", walkErr)
	}

	if len(matches) == 0 {
		return fmt.Sprintf("No files matched pattern %q in %s", input.Pattern, input.Path), nil
	}

	if sortMode == "path" {
		sort.Slice(matches, func(i, j int) bool {
			return matches[i].relPath < matches[j].relPath
		})
	} else {
		sort.Slice(matches, func(i, j int) bool {
			if !matches[i].mtime.Equal(matches[j].mtime) {
				return matches[i].mtime.After(matches[j].mtime)
			}
			return matches[i].relPath < matches[j].relPath
		})
	}

	truncated := false
	if len(matches) > maxResults {
		matches = matches[:maxResults]
		truncated = true
	}

	var sb strings.Builder
	for _, m := range matches {
		sb.WriteString(m.relPath)
		sb.WriteByte('\n')
	}
	if truncated {
		sb.WriteString(fmt.Sprintf("... (truncated at %d results; more files matched)\n", maxResults))
	}
	return sb.String(), nil
}
