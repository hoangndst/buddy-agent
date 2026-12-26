package repomap

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/tools"
)

// Compile-time check that RepoMapTool implements tools.Tool.
var _ tools.Tool = (*RepoMapTool)(nil)

// RepoMapTool exposes an Aider-style structural repository map as an agent tool.
type RepoMapTool struct {
	workspace string
}

// NewRepoMapTool creates a RepoMapTool confined to workspace.
func NewRepoMapTool(workspace string) *RepoMapTool {
	return &RepoMapTool{workspace: workspace}
}

// Name returns the tool identifier.
func (t *RepoMapTool) Name() string {
	return "repo_map"
}

// ReadOnly reports that repo_map never mutates the workspace.
func (t *RepoMapTool) ReadOnly() bool {
	return true
}

// WorkspaceConfined reports that repo_map restricts traversal to its workspace.
func (t *RepoMapTool) WorkspaceConfined() bool {
	return true
}

// Description returns a concise description for LLM tool selection.
func (t *RepoMapTool) Description() string {
	return "Generate a compact structural repository map (types, structs, interfaces, functions, methods) ranked by Personalized PageRank to understand codebase architecture in a small token budget."
}

// Parameters returns the JSON schema for repo_map arguments.
func (t *RepoMapTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"focus_files": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional list of workspace-relative file paths to boost in Personalized PageRank.",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "Optional subdirectory within the workspace to map. Defaults to '.'.",
				"default":     ".",
			},
			"max_tokens": map[string]any{
				"type":        "integer",
				"description": "Approximate token budget for the map (default 2048, max 8192).",
				"default":     DefaultMaxTokens,
			},
		},
	}
}

type repoMapInput struct {
	FocusFiles []string `json:"focus_files"`
	Path       string   `json:"path"`
	MaxTokens  int      `json:"max_tokens"`
}

// Execute builds and returns the ranked structural repository map.
func (t *RepoMapTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var input repoMapInput
	if len(strings.TrimSpace(string(raw))) > 0 && strings.TrimSpace(string(raw)) != "null" {
		if err := json.Unmarshal(raw, &input); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
	}
	return Build(ctx, Options{
		Workspace:  t.workspace,
		Subdir:     input.Path,
		FocusFiles: input.FocusFiles,
		MaxTokens:  input.MaxTokens,
	})
}
