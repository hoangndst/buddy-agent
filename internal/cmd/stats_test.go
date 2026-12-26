package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/persistence"
)

func seedSession(t *testing.T, store persistence.Store, id, workDir, model string, steps int, prompt, completion, reasoning int64, updatedAt time.Time) {
	t.Helper()
	ctx := context.Background()
	sess := &persistence.SessionRecord{
		ID:              id,
		CreatedAt:       updatedAt,
		UpdatedAt:       updatedAt,
		Status:          persistence.StatusCompleted,
		Task:            "test task " + id,
		Model:           model,
		WorkingDir:      workDir,
		MaxSteps:        20,
		TotalSteps:      steps,
		InteractionKind: persistence.InteractionConversation,
		TokenUsage: persistence.TokenUsage{
			PromptTokens:     prompt,
			CompletionTokens: completion,
			ReasoningTokens:  reasoning,
			TotalTokens:      prompt + completion,
		},
	}
	if err := store.CreateSession(ctx, sess); err != nil {
		t.Fatalf("CreateSession(%s): %v", id, err)
	}
	if err := store.UpdateSessionStatus(ctx, id, persistence.StatusCompleted, steps, sess.TokenUsage, ""); err != nil {
		t.Fatalf("UpdateSessionStatus(%s): %v", id, err)
	}
}

func TestStatsCmdDisplaysCacheTokensAndHitRate(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, ".buddy", "history.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}

	ctx := context.Background()
	now := time.Now().UTC()
	sess := &persistence.SessionRecord{
		ID:              "s-cache",
		CreatedAt:       now,
		UpdatedAt:       now,
		Status:          persistence.StatusCompleted,
		Task:            "cache test",
		Model:           "claude-sonnet-4",
		WorkingDir:      tmp,
		MaxSteps:        10,
		TotalSteps:      4,
		InteractionKind: persistence.InteractionConversation,
		TokenUsage: persistence.TokenUsage{
			PromptTokens:     100000,
			CompletionTokens: 10000,
			CacheReadTokens:  400000,
			CacheWriteTokens: 50000,
			TotalTokens:      110000,
		},
	}
	if err := store.CreateSession(ctx, sess); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_ = store.Close()

	// Exercise the read-only DB path (f.Store == nil).
	var out bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &out},
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{WorkspaceDir: tmp, DBPath: dbPath}, nil
		},
	}

	cmd := NewStatsCmd(f)
	cmd.SetArgs([]string{"--models"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got := out.String()
	// 400k / (400k + 100k) = 80.0%
	// Cost: 0.1*3 + 0.01*15 + 0.4*0.3 + 0.05*3.75 = 0.30 + 0.15 + 0.12 + 0.1875 = $0.7575
	for _, want := range []string{
		"Cache read tokens:",
		"400000",
		"Cache write tokens:",
		"50000",
		"Cache hit rate:",
		"80.0%",
		"CACHE READ",
		"CACHE WRITE",
		"CACHE HIT",
		"$0.7575",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("stats output missing %q:\n%s", want, got)
		}
	}
}

func TestStatsCmdEmptyWorkspace(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, ".buddy", "history.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var out bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &out},
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{WorkspaceDir: tmp, DBPath: dbPath}, nil
		},
		Store: func() (persistence.Store, func(), error) {
			return store, func() {}, nil
		},
	}

	cmd := NewStatsCmd(f)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out.String(), "No sessions found") {
		t.Fatalf("expected empty workspace message, got:\n%s", out.String())
	}
}

func TestStatsCmdNegativeDaysErrors(t *testing.T) {
	var out bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &out},
	}
	cmd := NewStatsCmd(f)
	cmd.SetArgs([]string{"--days", "-5"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected error for negative --days")
	}
}

func TestStatsCmdWorkspaceFilteringAndModels(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, ".buddy", "history.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Now().UTC()
	seedSession(t, store, "s-gpt", tmp, "gpt-4o", 4, 1000, 500, 0, now)
	seedSession(t, store, "s-local", tmp, "local/llama3", 2, 200, 100, 0, now)

	// Backdate s-old directly so --days 30 excludes it while --days 0 includes it.
	oldTime := now.AddDate(0, 0, -45)
	seedSession(t, store, "s-old", tmp, "claude-sonnet-4", 10, 10000, 5000, 0, oldTime)
	rawDB, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := rawDB.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`, oldTime, "s-old"); err != nil {
		_ = rawDB.Close()
		t.Fatalf("backdate s-old: %v", err)
	}
	_ = rawDB.Close()

	var out bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &out},
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{WorkspaceDir: tmp, DBPath: dbPath}, nil
		},
		Store: func() (persistence.Store, func(), error) {
			return store, func() {}, nil
		},
	}

	// Default --days 30 should exclude s-old.
	cmd30 := NewStatsCmd(f)
	cmd30.SetArgs([]string{"--models"})
	if err := cmd30.Execute(); err != nil {
		t.Fatalf("Execute --days 30: %v", err)
	}
	got30 := out.String()
	if strings.Contains(got30, "claude-sonnet-4") {
		t.Errorf("expected --days 30 to exclude old session, got:\n%s", got30)
	}
	for _, want := range []string{"current workspace, last 30 days", "Sessions:", "2", "Turns:", "6"} {
		if !strings.Contains(got30, want) {
			t.Errorf("--days 30 output missing %q:\n%s", want, got30)
		}
	}

	// --days 0 should include all 3 sessions.
	out.Reset()
	cmdAll := NewStatsCmd(f)
	cmdAll.SetArgs([]string{"--days", "0", "--models"})
	if err := cmdAll.Execute(); err != nil {
		t.Fatalf("Execute --days 0: %v", err)
	}
	got := out.String()
	for _, want := range []string{"current workspace, all time", "Sessions:", "3", "Turns:", "16", "gpt-4o", "claude-sonnet-4", "local/llama3", "n/a", "partial"} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q:\n%s", want, got)
		}
	}
}

func TestStatsCmdAllWorkspacesSkipsMissingAndCorrupt(t *testing.T) {
	home := t.TempDir()
	ws1 := filepath.Join(home, "ws1")
	ws2 := filepath.Join(home, "ws2")
	corruptDB := filepath.Join(home, "corrupt.db")
	missingDB := filepath.Join(home, "missing.db")

	db1 := filepath.Join(ws1, ".buddy", "history.db")
	db2 := filepath.Join(ws2, ".buddy", "history.db")

	s1, err := persistence.NewSQLiteStore(db1)
	if err != nil {
		t.Fatalf("NewSQLiteStore db1: %v", err)
	}
	seedSession(t, s1, "s1", ws1, "gpt-4o", 3, 1000, 200, 50, time.Now().UTC())
	_ = s1.Close()

	s2, err := persistence.NewSQLiteStore(db2)
	if err != nil {
		t.Fatalf("NewSQLiteStore db2: %v", err)
	}
	seedSession(t, s2, "s2", ws2, "claude-sonnet-4", 5, 2000, 400, 0, time.Now().UTC())
	_ = s2.Close()

	if err := os.WriteFile(corruptDB, []byte("not a sqlite database"), 0600); err != nil {
		t.Fatalf("write corrupt db: %v", err)
	}

	catalogPath := filepath.Join(home, ".buddy", "workspaces.db")
	catalog, err := persistence.NewWorkspaceCatalog(catalogPath)
	if err != nil {
		t.Fatalf("NewWorkspaceCatalog: %v", err)
	}
	ctx := context.Background()
	for _, e := range []struct{ ws, db string }{
		{ws1, db1},
		{ws1, db1}, // duplicate entry should be deduplicated
		{ws2, db2},
		{filepath.Join(home, "corrupt"), corruptDB},
		{filepath.Join(home, "missing"), missingDB},
	} {
		if err := catalog.Register(ctx, e.ws, e.db); err != nil {
			t.Fatalf("Register(%s): %v", e.db, err)
		}
	}
	_ = catalog.Close()

	var out bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &out},
		UserHome:  func() (string, error) { return home, nil },
	}

	cmd := NewStatsCmd(f)
	cmd.SetArgs([]string{"--all", "--models"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute --all: %v", err)
	}
	got := out.String()
	for _, want := range []string{"all workspaces (2)", "Sessions:", "2", "Turns:", "8", "3000", "600", "gpt-4o", "claude-sonnet-4", "Reasoning tokens:", "50"} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q:\n%s", want, got)
		}
	}
}

func TestStatsCmdAllWorkspacesNoCatalogDoesNotCreateFile(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &out},
		UserHome:  func() (string, error) { return home, nil },
	}

	cmd := NewStatsCmd(f)
	cmd.SetArgs([]string{"--all"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute --all: %v", err)
	}
	if !strings.Contains(out.String(), "No sessions found") {
		t.Fatalf("expected empty message, got:\n%s", out.String())
	}
	catalogPath := filepath.Join(home, ".buddy", "workspaces.db")
	if _, err := os.Stat(catalogPath); !os.IsNotExist(err) {
		t.Fatalf("expected catalog file not to be created, stat err=%v", err)
	}
}
