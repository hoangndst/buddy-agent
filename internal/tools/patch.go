package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ApplyPatchTool applies multi-file, multi-hunk exact-context patches atomically.
type ApplyPatchTool struct {
	workspace string
}

// NewApplyPatchTool creates a new ApplyPatchTool bound to workspace.
func NewApplyPatchTool(workspace string) *ApplyPatchTool {
	return &ApplyPatchTool{workspace: workspace}
}

// Name returns the identifier of the tool.
func (p *ApplyPatchTool) Name() string {
	return "apply_patch"
}

// Description returns a human-readable explanation of the tool.
func (p *ApplyPatchTool) Description() string {
	return "Apply multiple exact-context edits across one or more files atomically. All hunks are validated before any file is written so partial failures never corrupt files."
}

// Parameters returns the JSON schema definition for tool arguments.
func (p *ApplyPatchTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"files": map[string]any{
				"type":        "array",
				"description": "List of file operations to validate and apply atomically.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"description": "Path to the file, relative to workspace.",
						},
						"action": map[string]any{
							"type":        "string",
							"enum":        []string{"modify", "create", "delete"},
							"description": "Operation to perform. Defaults to 'modify'.",
							"default":     "modify",
						},
						"content": map[string]any{
							"type":        "string",
							"description": "Full file content when action is 'create'.",
						},
						"hunks": map[string]any{
							"type":        "array",
							"description": "Ordered exact-context edits to apply when action is 'modify'.",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"target": map[string]any{
										"type":        "string",
										"description": "Exact text to find and replace.",
									},
									"replacement": map[string]any{
										"type":        "string",
										"description": "New text to substitute in place of target.",
									},
									"replace_all": map[string]any{
										"type":        "boolean",
										"description": "If true, replace all occurrences of target in this hunk. Defaults to false (unique match required).",
										"default":     false,
									},
								},
								"required": []string{"target", "replacement"},
							},
						},
					},
					"required": []string{"path"},
				},
			},
		},
		"required": []string{"files"},
	}
}

type applyPatchInput struct {
	Files []patchFileInput `json:"files"`
}

type patchFileInput struct {
	Path    string      `json:"path"`
	Action  string      `json:"action"`
	Content string      `json:"content"`
	Hunks   []patchHunk `json:"hunks"`
}

type patchHunk struct {
	Target      string `json:"target"`
	Replacement string `json:"replacement"`
	ReplaceAll  bool   `json:"replace_all"`
}

type preparedPatch struct {
	displayPath string
	relPath     string
	action      string
	origData    []byte
	newData     []byte
	hunkCount   int
}

// Execute validates all file operations and hunks first, then commits them.
func (p *ApplyPatchTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var input applyPatchInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if len(input.Files) == 0 {
		return "", errors.New("files list cannot be empty")
	}

	root, err := os.OpenRoot(p.workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	seen := make(map[string]bool, len(input.Files))
	prepared := make([]preparedPatch, 0, len(input.Files))

	// Phase 1: Validate every file and every hunk before touching disk.
	for fi, f := range input.Files {
		relPath, err := resolvePath(p.workspace, f.Path)
		if err != nil {
			return "", fmt.Errorf("file %d (%s): %w", fi+1, f.Path, err)
		}
		if seen[relPath] {
			return "", fmt.Errorf("duplicate file path in patch: %s", f.Path)
		}
		seen[relPath] = true

		action := strings.ToLower(strings.TrimSpace(f.Action))
		if action == "" {
			action = "modify"
		}

		switch action {
		case "modify":
			if len(f.Hunks) == 0 {
				return "", fmt.Errorf("%s: modify action requires at least one hunk", f.Path)
			}
			info, err := root.Lstat(relPath)
			if err != nil {
				return "", fmt.Errorf("%s: %w", f.Path, err)
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("%s: expected a regular file", f.Path)
			}
			orig, err := root.ReadFile(relPath)
			if err != nil {
				return "", fmt.Errorf("%s: failed to read file: %w", f.Path, err)
			}
			content := string(orig)
			for hi, h := range f.Hunks {
				if h.Target == "" {
					return "", fmt.Errorf("%s hunk %d: target string cannot be empty", f.Path, hi+1)
				}
				count := strings.Count(content, h.Target)
				if count == 0 {
					return "", fmt.Errorf("%s hunk %d: target string not found", f.Path, hi+1)
				}
				if count > 1 && !h.ReplaceAll {
					return "", fmt.Errorf("%s hunk %d: target string appears %d times; provide more context or set replace_all: true", f.Path, hi+1, count)
				}
				if h.ReplaceAll {
					content = strings.ReplaceAll(content, h.Target, h.Replacement)
				} else {
					content = strings.Replace(content, h.Target, h.Replacement, 1)
				}
			}
			prepared = append(prepared, preparedPatch{
				displayPath: f.Path,
				relPath:     relPath,
				action:      action,
				origData:    orig,
				newData:     []byte(content),
				hunkCount:   len(f.Hunks),
			})

		case "create":
			if _, err := root.Lstat(relPath); err == nil {
				return "", fmt.Errorf("%s: file already exists", f.Path)
			} else if !os.IsNotExist(err) {
				return "", fmt.Errorf("%s: %w", f.Path, err)
			}
			prepared = append(prepared, preparedPatch{
				displayPath: f.Path,
				relPath:     relPath,
				action:      action,
				newData:     []byte(f.Content),
			})

		case "delete":
			info, err := root.Lstat(relPath)
			if err != nil {
				return "", fmt.Errorf("%s: %w", f.Path, err)
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("%s: expected a regular file", f.Path)
			}
			orig, err := root.ReadFile(relPath)
			if err != nil {
				return "", fmt.Errorf("%s: failed to read file: %w", f.Path, err)
			}
			prepared = append(prepared, preparedPatch{
				displayPath: f.Path,
				relPath:     relPath,
				action:      action,
				origData:    orig,
			})

		default:
			return "", fmt.Errorf("%s: unknown action %q (expected modify, create, or delete)", f.Path, f.Action)
		}
	}

	// Phase 2: Commit all validated changes atomically with best-effort rollback.
	applied := 0
	rollback := func() {
		for i := applied - 1; i >= 0; i-- {
			pp := prepared[i]
			switch pp.action {
			case "modify", "delete":
				_ = replaceFile(root, pp.relPath, pp.origData)
			case "create":
				_ = root.Remove(pp.relPath)
			}
		}
	}

	var summary strings.Builder
	summary.WriteString(fmt.Sprintf("Applied patch to %d file(s):\n", len(prepared)))

	for _, pp := range prepared {
		switch pp.action {
		case "modify":
			if err := replaceFile(root, pp.relPath, pp.newData); err != nil {
				rollback()
				return "", fmt.Errorf("failed to write %s (rolled back %d file(s)): %w", pp.displayPath, applied, err)
			}
			summary.WriteString(fmt.Sprintf("  [MODIFIED] %s (%d hunk(s))\n", pp.displayPath, pp.hunkCount))

		case "create":
			if err := root.MkdirAll(filepath.Dir(pp.relPath), 0755); err != nil {
				rollback()
				return "", fmt.Errorf("failed to create parent directory for %s (rolled back %d file(s)): %w", pp.displayPath, applied, err)
			}
			if err := replaceFile(root, pp.relPath, pp.newData); err != nil {
				rollback()
				return "", fmt.Errorf("failed to create %s (rolled back %d file(s)): %w", pp.displayPath, applied, err)
			}
			summary.WriteString(fmt.Sprintf("  [CREATED]  %s (%d bytes)\n", pp.displayPath, len(pp.newData)))

		case "delete":
			if err := root.Remove(pp.relPath); err != nil {
				rollback()
				return "", fmt.Errorf("failed to delete %s (rolled back %d file(s)): %w", pp.displayPath, applied, err)
			}
			summary.WriteString(fmt.Sprintf("  [DELETED]  %s\n", pp.displayPath))
		}
		applied++
	}

	return summary.String(), nil
}
