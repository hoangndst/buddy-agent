package cmd

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/cost"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/spf13/cobra"
)

const statsSessionLimit = 10000

type statsAggregate struct {
	sessions         int
	turns            int64
	inputTokens      int64
	outputTokens     int64
	reasoningTokens  int64
	cacheReadTokens  int64
	cacheWriteTokens int64
	totalTokens      int64
	estimatedCost    float64
	hasUnknownModel  bool
}

func (a statsAggregate) cacheHitRate() float64 {
	if a.cacheReadTokens <= 0 {
		return 0
	}
	denom := a.cacheReadTokens + a.inputTokens
	if denom <= 0 {
		return 0
	}
	return float64(a.cacheReadTokens) / float64(denom)
}

type modelStats struct {
	model string
	statsAggregate
}

// NewStatsCmd creates the `buddy stats` command for viewing session token usage
// and estimated cost statistics across the current workspace or all cataloged workspaces.
func NewStatsCmd(f *cmdutil.Factory) *cobra.Command {
	var days int
	var showModels bool
	var allWorkspaces bool

	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Show session token usage and estimated cost statistics",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if days < 0 {
				return fmt.Errorf("--days must be >= 0 (got %d)", days)
			}

			sessions, workspaceCount, err := loadStatsSessions(c.Context(), f, allWorkspaces)
			if err != nil {
				return err
			}

			var cutoff time.Time
			if days > 0 {
				cutoff = time.Now().UTC().AddDate(0, 0, -days)
			}

			var total statsAggregate
			byModel := make(map[string]*modelStats)

			for _, s := range sessions {
				if days > 0 && s.UpdatedAt.Before(cutoff) {
					continue
				}
				modelKey := strings.TrimSpace(s.Model)
				if modelKey == "" {
					modelKey = "(unknown)"
				}

				sessTotal := s.TokenUsage.TotalTokens
				if sessTotal == 0 {
					sessTotal = s.TokenUsage.PromptTokens + s.TokenUsage.CompletionTokens
				}

				bd, known := cost.EstimateCost(modelKey, cost.TokenUsage{
					InputTokens:      s.TokenUsage.PromptTokens,
					OutputTokens:     s.TokenUsage.CompletionTokens,
					CacheReadTokens:  s.TokenUsage.CacheReadTokens,
					CacheWriteTokens: s.TokenUsage.CacheWriteTokens,
					ReasoningTokens:  s.TokenUsage.ReasoningTokens,
				})

				total.sessions++
				total.turns += int64(s.TotalSteps)
				total.inputTokens += s.TokenUsage.PromptTokens
				total.outputTokens += s.TokenUsage.CompletionTokens
				total.reasoningTokens += s.TokenUsage.ReasoningTokens
				total.cacheReadTokens += s.TokenUsage.CacheReadTokens
				total.cacheWriteTokens += s.TokenUsage.CacheWriteTokens
				total.totalTokens += sessTotal
				total.estimatedCost += bd.TotalUSD
				if !known && sessTotal > 0 {
					total.hasUnknownModel = true
				}

				ms, ok := byModel[modelKey]
				if !ok {
					ms = &modelStats{model: modelKey}
					byModel[modelKey] = ms
				}
				ms.sessions++
				ms.turns += int64(s.TotalSteps)
				ms.inputTokens += s.TokenUsage.PromptTokens
				ms.outputTokens += s.TokenUsage.CompletionTokens
				ms.reasoningTokens += s.TokenUsage.ReasoningTokens
				ms.cacheReadTokens += s.TokenUsage.CacheReadTokens
				ms.cacheWriteTokens += s.TokenUsage.CacheWriteTokens
				ms.totalTokens += sessTotal
				ms.estimatedCost += bd.TotalUSD
				if !known && sessTotal > 0 {
					ms.hasUnknownModel = true
				}
			}

			out := f.IOStreams.Out
			if total.sessions == 0 {
				if allWorkspaces {
					_, _ = fmt.Fprintln(out, "No sessions found across cataloged workspaces for the selected period.")
				} else {
					_, _ = fmt.Fprintln(out, "No sessions found in active workspace for the selected period.")
				}
				return nil
			}

			scope := "current workspace"
			if allWorkspaces {
				scope = fmt.Sprintf("all workspaces (%d)", workspaceCount)
			}
			period := "all time"
			if days > 0 {
				period = fmt.Sprintf("last %d days", days)
			}

			_, _ = fmt.Fprintf(out, "Usage Stats (%s, %s)\n", scope, period)
			w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintf(w, "  Sessions:\t%d\n", total.sessions)
			_, _ = fmt.Fprintf(w, "  Turns:\t%d\n", total.turns)
			_, _ = fmt.Fprintf(w, "  Input tokens:\t%d\n", total.inputTokens)
			_, _ = fmt.Fprintf(w, "  Output tokens:\t%d\n", total.outputTokens)
			if total.reasoningTokens > 0 {
				_, _ = fmt.Fprintf(w, "  Reasoning tokens:\t%d\n", total.reasoningTokens)
			}
			if total.cacheReadTokens > 0 || total.cacheWriteTokens > 0 {
				_, _ = fmt.Fprintf(w, "  Cache read tokens:\t%d\n", total.cacheReadTokens)
				_, _ = fmt.Fprintf(w, "  Cache write tokens:\t%d\n", total.cacheWriteTokens)
				_, _ = fmt.Fprintf(w, "  Cache hit rate:\t%.1f%%\n", total.cacheHitRate()*100)
			}
			_, _ = fmt.Fprintf(w, "  Total tokens:\t%d\n", total.totalTokens)
			costLabel := fmt.Sprintf("$%.4f", total.estimatedCost)
			if total.hasUnknownModel {
				costLabel += " (partial; unknown model(s) excluded)"
			}
			_, _ = fmt.Fprintf(w, "  Est. cost:\t%s\n", costLabel)
			if err := w.Flush(); err != nil {
				return err
			}

			if showModels && len(byModel) > 0 {
				models := make([]*modelStats, 0, len(byModel))
				for _, ms := range byModel {
					models = append(models, ms)
				}
				sort.Slice(models, func(i, j int) bool {
					if models[i].estimatedCost != models[j].estimatedCost {
						return models[i].estimatedCost > models[j].estimatedCost
					}
					if models[i].totalTokens != models[j].totalTokens {
						return models[i].totalTokens > models[j].totalTokens
					}
					return models[i].model < models[j].model
				})

				_, _ = fmt.Fprintln(out)
				mw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
				_, _ = fmt.Fprintln(mw, "MODEL\tSESSIONS\tTURNS\tINPUT\tOUTPUT\tCACHE READ\tCACHE WRITE\tCACHE HIT\tEST. COST")
				for _, ms := range models {
					mCost := fmt.Sprintf("$%.4f", ms.estimatedCost)
					if ms.hasUnknownModel && ms.estimatedCost == 0 {
						mCost = "n/a"
					}
					hitStr := "-"
					if ms.cacheReadTokens > 0 {
						hitStr = fmt.Sprintf("%.1f%%", ms.cacheHitRate()*100)
					}
					_, _ = fmt.Fprintf(mw, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%s\t%s\n",
						ms.model,
						ms.sessions,
						ms.turns,
						ms.inputTokens,
						ms.outputTokens,
						ms.cacheReadTokens,
						ms.cacheWriteTokens,
						hitStr,
						mCost,
					)
				}
				if err := mw.Flush(); err != nil {
					return err
				}
			}

			return nil
		},
	}

	cmd.Flags().IntVar(&days, "days", 30, "Include sessions updated within the last N days (0 for all time)")
	cmd.Flags().BoolVar(&showModels, "models", false, "Show per-model usage and cost breakdown")
	cmd.Flags().BoolVar(&allWorkspaces, "all", false, "Aggregate stats across all cataloged workspaces")

	return cmd
}

func loadStatsSessions(ctx context.Context, f *cmdutil.Factory, allWorkspaces bool) ([]*persistence.SessionRecord, int, error) {
	if allWorkspaces {
		return loadAllWorkspaceSessions(ctx, f)
	}

	var workDir string
	var customDBPath string
	if f.ConfigLoader != nil {
		if cfg, err := f.ConfigLoader(); err == nil && cfg != nil {
			workDir = cfg.WorkspaceDir
			customDBPath = cfg.DBPath
		}
	}
	if workDir == "" && f.WorkDir != nil {
		if wd, err := f.WorkDir(); err == nil {
			workDir = wd
		}
	}
	if workDir == "" {
		workDir = "."
	}

	if f.Store != nil {
		store, cleanup, err := f.Store()
		if err != nil {
			return nil, 0, fmt.Errorf("open persistence store: %w", err)
		}
		defer cleanup()

		sessions, err := store.ListAllSessions(ctx, workDir, statsSessionLimit)
		if err != nil {
			return nil, 0, fmt.Errorf("list sessions: %w", err)
		}
		return sessions, 1, nil
	}

	dbPath := customDBPath
	if dbPath == "" {
		dbPath = filepath.Join(workDir, ".buddy", "history.db")
	}
	sessions := readSessionsReadOnly(ctx, dbPath)
	return sessions, 1, nil
}

func loadAllWorkspaceSessions(ctx context.Context, f *cmdutil.Factory) ([]*persistence.SessionRecord, int, error) {
	var home string
	if f.UserHome != nil {
		if h, err := f.UserHome(); err == nil {
			home = h
		}
	}
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		return nil, 0, nil
	}

	catalogPath := filepath.Join(home, ".buddy", "workspaces.db")
	if info, err := os.Stat(catalogPath); err != nil || info.IsDir() {
		return nil, 0, nil
	}

	catalog, err := persistence.NewWorkspaceCatalog(catalogPath)
	if err != nil {
		return nil, 0, fmt.Errorf("open workspace catalog: %w", err)
	}
	defer func() { _ = catalog.Close() }()

	entries, err := catalog.List(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list workspace catalog: %w", err)
	}

	seenDB := make(map[string]struct{}, len(entries))
	var sessions []*persistence.SessionRecord
	wsCount := 0

	for _, entry := range entries {
		cleanPath := filepath.Clean(entry.DatabasePath)
		if _, ok := seenDB[cleanPath]; ok {
			continue
		}
		seenDB[cleanPath] = struct{}{}

		wsSessions := readSessionsReadOnly(ctx, cleanPath)
		if len(wsSessions) == 0 {
			continue
		}
		wsCount++
		sessions = append(sessions, wsSessions...)
	}

	return sessions, wsCount, nil
}

// readSessionsReadOnly opens a workspace SQLite DB in read-only mode and returns
// its session rows. Missing, directory, corrupt, or unmigrated databases are skipped.
func readSessionsReadOnly(ctx context.Context, dbPath string) []*persistence.SessionRecord {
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

	var hasSessions int
	if err := db.QueryRowContext(ctx,
		`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'sessions' LIMIT 1;`,
	).Scan(&hasSessions); err != nil || hasSessions != 1 {
		return nil
	}

	hasCacheRead := sqliteTableHasColumn(ctx, db, "sessions", "cache_read_tokens")
	hasCacheWrite := sqliteTableHasColumn(ctx, db, "sessions", "cache_write_tokens")

	if hasCacheRead && hasCacheWrite {
		rows, err := db.QueryContext(ctx, `
			SELECT id, updated_at, model, working_dir, total_steps,
			       prompt_tokens, completion_tokens, reasoning_tokens,
			       cache_read_tokens, cache_write_tokens, total_tokens
			FROM sessions
			ORDER BY updated_at DESC
			LIMIT ?;
		`, statsSessionLimit)
		if err != nil {
			return nil
		}
		defer func() { _ = rows.Close() }()

		var out []*persistence.SessionRecord
		for rows.Next() {
			var s persistence.SessionRecord
			if err := rows.Scan(
				&s.ID,
				&s.UpdatedAt,
				&s.Model,
				&s.WorkingDir,
				&s.TotalSteps,
				&s.TokenUsage.PromptTokens,
				&s.TokenUsage.CompletionTokens,
				&s.TokenUsage.ReasoningTokens,
				&s.TokenUsage.CacheReadTokens,
				&s.TokenUsage.CacheWriteTokens,
				&s.TokenUsage.TotalTokens,
			); err != nil {
				continue
			}
			out = append(out, &s)
		}
		return out
	}

	rows, err := db.QueryContext(ctx, `
		SELECT id, updated_at, model, working_dir, total_steps,
		       prompt_tokens, completion_tokens, reasoning_tokens, total_tokens
		FROM sessions
		ORDER BY updated_at DESC
		LIMIT ?;
	`, statsSessionLimit)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()

	var out []*persistence.SessionRecord
	for rows.Next() {
		var s persistence.SessionRecord
		if err := rows.Scan(
			&s.ID,
			&s.UpdatedAt,
			&s.Model,
			&s.WorkingDir,
			&s.TotalSteps,
			&s.TokenUsage.PromptTokens,
			&s.TokenUsage.CompletionTokens,
			&s.TokenUsage.ReasoningTokens,
			&s.TokenUsage.TotalTokens,
		); err != nil {
			continue
		}
		out = append(out, &s)
	}
	return out
}

func sqliteTableHasColumn(ctx context.Context, db *sql.DB, table, column string) bool {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s);", table))
	if err != nil {
		return false
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &defaultVal, &pk); err != nil {
			continue
		}
		if name == column {
			return true
		}
	}
	return false
}
