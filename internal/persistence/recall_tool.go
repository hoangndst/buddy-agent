package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

const (
	defaultRecallLimit       = 10
	maxRecallLimit           = 25
	maxRecallSnippetChars    = 240
	maxRecallTotalOutputChar = 4000
)

// RecallSessionsTool provides read-only FTS5 cross-session recall over the
// current workspace store and optionally across all cataloged workspaces.
// It structurally satisfies internal/tools.Tool without importing internal/tools.
type RecallSessionsTool struct {
	store   Store
	catalog *WorkspaceCatalog
}

// NewRecallSessionsTool constructs a read-only recall_sessions tool adapter.
// catalog may be nil when cross-workspace recall is not configured.
func NewRecallSessionsTool(store Store, catalog *WorkspaceCatalog) *RecallSessionsTool {
	return &RecallSessionsTool{
		store:   store,
		catalog: catalog,
	}
}

// Name returns the tool identifier.
func (t *RecallSessionsTool) Name() string { return "recall_sessions" }

// ReadOnly reports that recall_sessions performs read-only FTS5 queries.
func (t *RecallSessionsTool) ReadOnly() bool { return true }

// Description returns the LLM-facing description of the recall tool.
func (t *RecallSessionsTool) Description() string {
	return "Search past sessions and conversations using full-text search (FTS5) to recall prior context, decisions, errors, or code snippets. Read-only and token-bounded."
}

// Parameters returns the JSON Schema object describing the tool arguments.
func (t *RecallSessionsTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Search query keywords or phrase to match against past session turns.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of matching excerpts to return (default 10, max 25).",
			},
			"all_workspaces": map[string]any{
				"type":        "boolean",
				"description": "When true, search across all cataloged workspaces in addition to the current one.",
			},
		},
		"required": []string{"query"},
	}
}

type recallArgs struct {
	Query         string `json:"query"`
	Limit         int    `json:"limit"`
	AllWorkspaces bool   `json:"all_workspaces"`
}

// Execute runs the FTS5 search and formats concise, token-bounded excerpts.
func (t *RecallSessionsTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var args recallArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", fmt.Errorf("invalid recall_sessions arguments: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return "", fmt.Errorf("recall_sessions requires a non-empty query")
	}

	limit := args.Limit
	if limit <= 0 {
		limit = defaultRecallLimit
	}
	if limit > maxRecallLimit {
		limit = maxRecallLimit
	}

	if args.AllWorkspaces && t.catalog != nil {
		results, err := t.catalog.SearchAcrossWorkspaces(ctx, query, limit)
		if err != nil {
			return "", err
		}
		if len(results) == 0 {
			return fmt.Sprintf("No matching sessions found across workspaces for %q.", query), nil
		}
		return formatCrossWorkspaceResults(query, results), nil
	}

	if t.store == nil {
		return "", fmt.Errorf("recall_sessions store is not configured")
	}
	results, err := t.store.SearchTurns(ctx, query, limit)
	if err != nil {
		return "", err
	}
	if len(results) == 0 {
		return fmt.Sprintf("No matching sessions found for %q.", query), nil
	}
	return formatSearchResults(query, results), nil
}

func formatSearchResults(query string, results []SearchResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Found %d match(es) for %q:\n", len(results), query)
	for i, r := range results {
		sid := shortID(r.SessionID)
		snippet := compactExcerpt(r.Snippet, maxRecallSnippetChars)
		line := fmt.Sprintf("%d. [%s] step %d (%s, %s, rank %.2f): %s\n",
			i+1, sid, r.StepNumber, r.Role, r.CreatedAt.UTC().Format("2006-01-02 15:04Z"), r.Rank, snippet)
		if b.Len()+len(line) > maxRecallTotalOutputChar {
			b.WriteString("...(truncated to fit token budget)\n")
			break
		}
		b.WriteString(line)
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatCrossWorkspaceResults(query string, results []CrossWorkspaceSearchResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Found %d match(es) across workspaces for %q:\n", len(results), query)
	for i, r := range results {
		ws := filepath.Base(r.WorkspacePath)
		sid := shortID(r.SessionID)
		snippet := compactExcerpt(r.Snippet, maxRecallSnippetChars)
		line := fmt.Sprintf("%d. [%s/%s] step %d (%s, %s, rank %.2f): %s\n",
			i+1, ws, sid, r.StepNumber, r.Role, r.CreatedAt.UTC().Format("2006-01-02 15:04Z"), r.Rank, snippet)
		if b.Len()+len(line) > maxRecallTotalOutputChar {
			b.WriteString("...(truncated to fit token budget)\n")
			break
		}
		b.WriteString(line)
	}
	return strings.TrimRight(b.String(), "\n")
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func compactExcerpt(s string, maxChars int) string {
	cleaned := strings.Join(strings.Fields(s), " ")
	if len(cleaned) <= maxChars {
		return cleaned
	}
	if maxChars <= 3 {
		return cleaned[:maxChars]
	}
	return cleaned[:maxChars-3] + "..."
}
