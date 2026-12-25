package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// WorkspaceCatalogEntry identifies a workspace database in the user-level catalog.
type WorkspaceCatalogEntry struct {
	WorkspacePath string    `json:"workspace_path"`
	DatabasePath  string    `json:"database_path"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// WorkspaceCatalog is a small user-level index for finding workspace databases.
// Conversation transcripts remain in their workspace-specific SQLite databases.
type WorkspaceCatalog struct{ db *sql.DB }

// NewWorkspaceCatalog opens or creates the workspace database catalog at path.
func NewWorkspaceCatalog(path string) (*WorkspaceCatalog, error) {
	if path == "" {
		return nil, fmt.Errorf("workspace catalog path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create workspace catalog directory: %w", err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, fmt.Errorf("open workspace catalog: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS workspace_catalog (
		workspace_path TEXT NOT NULL,
		database_path TEXT NOT NULL,
		updated_at DATETIME NOT NULL,
		PRIMARY KEY (workspace_path, database_path)
	); CREATE INDEX IF NOT EXISTS idx_workspace_catalog_updated ON workspace_catalog(updated_at DESC);`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize workspace catalog: %w", err)
	}
	return &WorkspaceCatalog{db: db}, nil
}

// Register adds or updates a workspace database entry.
func (c *WorkspaceCatalog) Register(ctx context.Context, workspacePath, databasePath string) error {
	if workspacePath == "" || databasePath == "" {
		return fmt.Errorf("workspace and database paths are required")
	}
	if _, err := c.db.ExecContext(ctx, `INSERT INTO workspace_catalog(workspace_path, database_path, updated_at)
		VALUES (?, ?, ?) ON CONFLICT(workspace_path, database_path) DO UPDATE SET updated_at = excluded.updated_at`,
		workspacePath, databasePath, time.Now().UTC()); err != nil {
		return fmt.Errorf("register workspace database: %w", err)
	}
	return nil
}

// List returns workspace database entries ordered by most recent update.
func (c *WorkspaceCatalog) List(ctx context.Context) (entries []WorkspaceCatalogEntry, retErr error) {
	rows, err := c.db.QueryContext(ctx, `SELECT workspace_path, database_path, updated_at FROM workspace_catalog ORDER BY updated_at DESC, workspace_path, database_path`)
	if err != nil {
		return nil, fmt.Errorf("list workspace catalog: %w", err)
	}
	defer func() {
		if err := rows.Close(); retErr == nil && err != nil {
			retErr = err
		}
	}()
	for rows.Next() {
		var entry WorkspaceCatalogEntry
		if err := rows.Scan(&entry.WorkspacePath, &entry.DatabasePath, &entry.UpdatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// Close releases the catalog database connection.
func (c *WorkspaceCatalog) Close() error { return c.db.Close() }

const maxCrossWorkspaceConcurrency = 4

// SearchAcrossWorkspaces searches cataloged workspace databases read-only using FTS5
// with bounded concurrency, skipping inaccessible, corrupt, or unmigrated databases gracefully.
// Results are merged and ordered by BM25 rank ascending (best match first), then recency descending.
func (c *WorkspaceCatalog) SearchAcrossWorkspaces(ctx context.Context, query string, limit int) ([]CrossWorkspaceSearchResult, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	entries, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}

	// Deduplicate by database path, keeping the most recently updated entry.
	seen := make(map[string]struct{}, len(entries))
	unique := make([]WorkspaceCatalogEntry, 0, len(entries))
	for _, entry := range entries {
		cleanPath := filepath.Clean(entry.DatabasePath)
		if _, ok := seen[cleanPath]; ok {
			continue
		}
		seen[cleanPath] = struct{}{}
		entry.DatabasePath = cleanPath
		unique = append(unique, entry)
	}

	var (
		mu      sync.Mutex
		merged  []CrossWorkspaceSearchResult
		wg      sync.WaitGroup
		sem     = make(chan struct{}, maxCrossWorkspaceConcurrency)
	)

	for _, entry := range unique {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(e WorkspaceCatalogEntry) {
			defer wg.Done()
			defer func() { <-sem }()

			matches := searchWorkspaceDBReadOnly(ctx, e.DatabasePath, trimmed, limit)
			if len(matches) == 0 {
				return
			}
			mu.Lock()
			for _, m := range matches {
				merged = append(merged, CrossWorkspaceSearchResult{
					SearchResult:  m,
					WorkspacePath: e.WorkspacePath,
					DatabasePath:  e.DatabasePath,
				})
			}
			mu.Unlock()
		}(entry)
	}
	wg.Wait()

	if len(merged) == 0 {
		return nil, nil
	}

	sort.Slice(merged, func(i, j int) bool {
		if merged[i].Rank != merged[j].Rank {
			return merged[i].Rank < merged[j].Rank
		}
		return merged[i].CreatedAt.After(merged[j].CreatedAt)
	})

	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged, nil
}

func searchWorkspaceDBReadOnly(ctx context.Context, dbPath, query string, limit int) []SearchResult {
	info, err := os.Stat(dbPath)
	if err != nil || info.IsDir() {
		return nil
	}

	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(1500)&_pragma=query_only(ON)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	var ftsExists int
	if err := db.QueryRowContext(ctx,
		`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'turns_fts' LIMIT 1;`,
	).Scan(&ftsExists); err != nil || ftsExists != 1 {
		return nil
	}

	results, err := searchTurnsWithQuery(ctx, db, query, limit)
	if err != nil {
		return nil
	}
	return results
}
