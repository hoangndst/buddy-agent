package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/hoangndst/buddy-agent/internal/execenv"
)

const (
	defaultGitToolTimeout = 30 * time.Second
	maxGitDiffBytes       = 64 * 1024
)

var (
	_ Tool = (*GitStatusTool)(nil)
	_ Tool = (*GitDiffTool)(nil)
	_ Tool = (*GitCommitTool)(nil)
)

// NewGitTools returns the dedicated git_status, git_diff, and git_commit tools
// bound to workspace.
func NewGitTools(workspace string) []Tool {
	return []Tool{
		NewGitStatusTool(workspace),
		NewGitDiffTool(workspace),
		NewGitCommitTool(workspace),
	}
}

// GitStatusTool returns a concise porcelain git status summary for the workspace.
type GitStatusTool struct {
	workspace string
}

// NewGitStatusTool creates a new git_status tool bound to workspace.
func NewGitStatusTool(workspace string) *GitStatusTool {
	return &GitStatusTool{workspace: workspace}
}

func (t *GitStatusTool) Name() string            { return "git_status" }
func (t *GitStatusTool) ReadOnly() bool          { return true }
func (t *GitStatusTool) WorkspaceConfined() bool { return true }

func (t *GitStatusTool) Description() string {
	return "Show a concise porcelain summary of the git working tree status (branch, staged, unstaged, and untracked files)."
}

func (t *GitStatusTool) Parameters() any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

func (t *GitStatusTool) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	out, err := runGitTool(ctx, t.workspace, "status", "--porcelain=v1", "-b")
	if err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return "Working tree clean.", nil
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) == 1 && strings.HasPrefix(lines[0], "## ") {
		return lines[0] + "\nWorking tree clean.", nil
	}
	return trimmed, nil
}

// GitDiffTool returns a bounded git diff for the workspace.
type GitDiffTool struct {
	workspace string
}

// NewGitDiffTool creates a new git_diff tool bound to workspace.
func NewGitDiffTool(workspace string) *GitDiffTool {
	return &GitDiffTool{workspace: workspace}
}

func (t *GitDiffTool) Name() string            { return "git_diff" }
func (t *GitDiffTool) ReadOnly() bool          { return true }
func (t *GitDiffTool) WorkspaceConfined() bool { return true }

func (t *GitDiffTool) Description() string {
	return "Show bounded git diff output for working tree or staged changes, optionally scoped to a base ref and/or workspace-relative path."
}

func (t *GitDiffTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"staged": map[string]any{
				"type":        "boolean",
				"description": "When true, show staged changes (--cached).",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "Optional workspace-relative file or directory path to diff.",
			},
			"base": map[string]any{
				"type":        "string",
				"description": "Optional base commit, branch, or ref to diff against (e.g. HEAD~1 or main).",
			},
		},
	}
}

type gitDiffArgs struct {
	Staged bool   `json:"staged"`
	Path   string `json:"path"`
	Base   string `json:"base"`
}

func (t *GitDiffTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args gitDiffArgs
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments for git_diff: %w", err)
		}
	}

	gitArgs := []string{"diff"}
	if args.Staged {
		gitArgs = append(gitArgs, "--cached")
	}

	if base := strings.TrimSpace(args.Base); base != "" {
		if strings.HasPrefix(base, "-") {
			return "", fmt.Errorf("invalid base ref %q: must not start with '-'", base)
		}
		gitArgs = append(gitArgs, base)
	}

	if relPath := strings.TrimSpace(args.Path); relPath != "" {
		cleanRel, err := validateWorkspaceRelPath(relPath)
		if err != nil {
			return "", err
		}
		gitArgs = append(gitArgs, "--", cleanRel)
	} else {
		gitArgs = append(gitArgs, "--")
	}

	out, err := runGitTool(ctx, t.workspace, gitArgs...)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return "No differences.", nil
	}
	if len(out) > maxGitDiffBytes {
		return out[:maxGitDiffBytes] + fmt.Sprintf("\n... [diff truncated at %d bytes; total %d bytes]", maxGitDiffBytes, len(out)), nil
	}
	return strings.TrimRight(out, "\n"), nil
}

// GitCommitTool creates a git commit containing only explicitly specified files
// or already-staged changes. Never runs implicit `git add -A`.
type GitCommitTool struct {
	workspace string
}

// NewGitCommitTool creates a new approval-gated git_commit tool bound to workspace.
func NewGitCommitTool(workspace string) *GitCommitTool {
	return &GitCommitTool{workspace: workspace}
}

func (t *GitCommitTool) Name() string            { return "git_commit" }
func (t *GitCommitTool) ReadOnly() bool          { return false }
func (t *GitCommitTool) WorkspaceConfined() bool { return true }

func (t *GitCommitTool) Description() string {
	return "Create a git commit with the given message. Stages only explicitly specified workspace-relative files, or commits already-staged changes if files is omitted."
}

func (t *GitCommitTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"message": map[string]any{
				"type":        "string",
				"description": "The commit message.",
			},
			"files": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "string",
				},
				"description": "Optional list of workspace-relative file paths to stage and commit. If omitted, commits only already-staged changes.",
			},
		},
		"required": []string{"message"},
	}
}

type gitCommitArgs struct {
	Message string   `json:"message"`
	Files   []string `json:"files"`
}

func (t *GitCommitTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args gitCommitArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments for git_commit: %w", err)
	}
	msg := strings.TrimSpace(args.Message)
	if msg == "" {
		return "", errors.New("commit message cannot be empty")
	}

	validFiles := make([]string, 0, len(args.Files))
	for _, f := range args.Files {
		cleanRel, err := validateWorkspaceRelPath(f)
		if err != nil {
			return "", err
		}
		validFiles = append(validFiles, cleanRel)
	}

	if len(validFiles) > 0 {
		addArgs := append([]string{"add", "--"}, validFiles...)
		if _, err := runGitTool(ctx, t.workspace, addArgs...); err != nil {
			return "", fmt.Errorf("stage files failed: %w", err)
		}
		commitArgs := append([]string{"commit", "-m", msg, "--"}, validFiles...)
		out, err := runGitTool(ctx, t.workspace, commitArgs...)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(out), nil
	}

	out, err := runGitTool(ctx, t.workspace, "commit", "-m", msg)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func validateWorkspaceRelPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", errors.New("file path cannot be empty")
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("invalid path %q: must not start with '-'", p)
	}
	if filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("access denied: path %q must be workspace-relative", p)
	}
	cleaned := filepath.Clean(trimmed)
	if !filepath.IsLocal(cleaned) || cleaned == "." {
		return "", fmt.Errorf("access denied: path %q escapes or invalidly references workspace root", p)
	}
	return filepath.ToSlash(cleaned), nil
}

func runGitTool(ctx context.Context, workspace string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	gitCtx, cancel := context.WithTimeout(ctx, defaultGitToolTimeout)
	defer cancel()

	dir := workspace
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}

	cmd := exec.CommandContext(gitCtx, "git", args...)
	cmd.Dir = dir
	cmd.Env = execenv.Filter(nil)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, errMsg)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.String(), nil
}
