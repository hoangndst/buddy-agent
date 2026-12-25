package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedSessionAndTurn(t *testing.T, s *SQLiteStore, sessionID string, kind InteractionKind, step int, role, content string, createdAt time.Time) {
	t.Helper()
	ctx := context.Background()

	if _, err := s.GetSession(ctx, sessionID); err != nil {
		sess := &SessionRecord{
			ID:              sessionID,
			CreatedAt:       createdAt,
			UpdatedAt:       createdAt,
			Status:          StatusCompleted,
			Task:            "test task",
			Model:           "gpt-test",
			WorkingDir:      "/tmp/work",
			MaxSteps:        10,
			InteractionKind: kind,
		}
		if err := s.CreateSession(ctx, sess); err != nil {
			t.Fatalf("CreateSession(%s): %v", sessionID, err)
		}
	}

	turn := &TurnRecord{
		SessionID:  sessionID,
		StepNumber: step,
		Role:       role,
		Content:    content,
		CreatedAt:  createdAt,
	}
	if err := s.CommitTurn(ctx, turn, step, TokenUsage{}); err != nil {
		t.Fatalf("CommitTurn(%s, %d): %v", sessionID, step, err)
	}
}

func TestFTS5MigrationBackfillsExistingTurns(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Create a pre-v7 database (v3 schema) with existing sessions and turns.
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	schema := `
	CREATE TABLE sessions (
		id TEXT PRIMARY KEY,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL,
		status TEXT NOT NULL,
		task TEXT NOT NULL,
		model TEXT NOT NULL,
		working_dir TEXT NOT NULL,
		max_steps INTEGER NOT NULL DEFAULT 30,
		total_steps INTEGER DEFAULT 0,
		prompt_tokens INTEGER DEFAULT 0,
		completion_tokens INTEGER DEFAULT 0,
		reasoning_tokens INTEGER DEFAULT 0,
		total_tokens INTEGER DEFAULT 0,
		error_message TEXT,
		parent_session_id TEXT,
		role TEXT NOT NULL DEFAULT 'root',
		depth INTEGER NOT NULL DEFAULT 0,
		interaction_kind TEXT NOT NULL DEFAULT 'task',
		history_revision INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE turns (
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		step_number INTEGER NOT NULL,
		role TEXT NOT NULL,
		content TEXT NOT NULL,
		reasoning_content TEXT,
		tool_calls JSON,
		prompt_tokens INTEGER DEFAULT 0,
		completion_tokens INTEGER DEFAULT 0,
		reasoning_tokens INTEGER DEFAULT 0,
		total_tokens INTEGER DEFAULT 0,
		duration_ms INTEGER NOT NULL,
		created_at DATETIME NOT NULL,
		conversation_turn_id TEXT,
		history_revision INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (session_id, step_number)
	);
	CREATE TABLE episodic_snapshots (
		id INTEGER PRIMARY KEY,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		step_number INTEGER NOT NULL,
		distilled_narrative TEXT NOT NULL,
		state_tracker JSON NOT NULL,
		current_tokens INTEGER NOT NULL,
		created_at DATETIME NOT NULL,
		history_revision INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE conversation_starts (
		working_dir TEXT NOT NULL,
		start_id TEXT NOT NULL,
		payload_fingerprint TEXT NOT NULL,
		conversation_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		submission_id TEXT NOT NULL,
		created_at DATETIME NOT NULL,
		PRIMARY KEY (working_dir, start_id)
	);
	CREATE TABLE conversation_submissions (
		conversation_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		submission_id TEXT NOT NULL,
		prompt TEXT NOT NULL,
		mode TEXT NOT NULL CHECK (mode IN ('queue', 'steer')),
		payload_fingerprint TEXT NOT NULL,
		sequence INTEGER NOT NULL,
		turn_id TEXT,
		status TEXT NOT NULL,
		created_at DATETIME NOT NULL,
		history_revision INTEGER NOT NULL,
		PRIMARY KEY (conversation_id, submission_id),
		UNIQUE (conversation_id, sequence)
	);
	CREATE TABLE conversation_turns (
		conversation_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		turn_id TEXT NOT NULL,
		submission_id TEXT NOT NULL,
		status TEXT NOT NULL,
		started_at DATETIME NOT NULL,
		finished_at DATETIME,
		error_message TEXT,
		history_revision INTEGER NOT NULL,
		PRIMARY KEY (conversation_id, turn_id),
		FOREIGN KEY (conversation_id, submission_id)
			REFERENCES conversation_submissions(conversation_id, submission_id)
	);
	PRAGMA user_version = 3;
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sessions (id, created_at, updated_at, status, task, model, working_dir, interaction_kind) VALUES (?, ?, ?, 'completed', 'migrate', 'm', '/w', 'conversation')`,
		"conv-legacy-1", now, now); err != nil {
		_ = db.Close()
		t.Fatalf("insert session: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO turns (session_id, step_number, role, content, duration_ms, created_at) VALUES (?, 1, 'assistant', 'Kubernetes ingress TLS certificate renewal fixed', 100, ?)`,
		"conv-legacy-1", now); err != nil {
		_ = db.Close()
		t.Fatalf("insert turn: %v", err)
	}
	_ = db.Close()

	// Re-open with SQLiteStore to trigger v4..v7 migrations and FTS5 backfill.
	store, err := NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore migrate: %v", err)
	}
	defer func() { _ = store.Close() }()

	results, err := store.SearchTurns(context.Background(), "certificate renewal", 10)
	if err != nil {
		t.Fatalf("SearchTurns after migration: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 backfilled result, got %d (%+v)", len(results), results)
	}
	if results[0].SessionID != "conv-legacy-1" || results[0].ConversationID != "conv-legacy-1" {
		t.Fatalf("unexpected IDs: %+v", results[0])
	}
	if results[0].Role != "assistant" || results[0].StepNumber != 1 {
		t.Fatalf("unexpected metadata: %+v", results[0])
	}
}

func TestFTS5SearchRankingAndTriggers(t *testing.T) {
	store, err := NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	seedSessionAndTurn(t, store, "sess-low", InteractionTask, 1, "user",
		"We briefly discussed database pooling among many other unrelated topics like CSS layout, icons, animations, fonts, and colors.", base)
	seedSessionAndTurn(t, store, "sess-high", InteractionConversation, 1, "assistant",
		"Database pooling tuning: database pooling prevents exhaustion. Configure database pooling max idle connections.", base.Add(time.Minute))
	seedSessionAndTurn(t, store, "sess-delete", InteractionTask, 1, "user",
		"Database pooling temporary experiment to be removed.", base.Add(2*time.Minute))

	ctx := context.Background()
	results, err := store.SearchTurns(ctx, "database pooling", 10)
	if err != nil {
		t.Fatalf("SearchTurns: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 matches, got %d", len(results))
	}
	if results[0].SessionID != "sess-high" {
		t.Fatalf("expected highest BM25 match sess-high first, got %s (ranks: %.4f, %.4f, %.4f)",
			results[0].SessionID, results[0].Rank, results[1].Rank, results[2].Rank)
	}
	if results[0].ConversationID != "sess-high" {
		t.Fatalf("expected conversation_id populated for conversation session, got %q", results[0].ConversationID)
	}
	if results[1].SessionID == "sess-low" && results[1].ConversationID != "" {
		t.Fatalf("expected empty conversation_id for task session, got %q", results[1].ConversationID)
	}

	// Verify delete trigger cleans up turns_fts when session is deleted.
	if _, err := store.writerDB.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, "sess-delete"); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	afterDelete, err := store.SearchTurns(ctx, "database pooling", 10)
	if err != nil {
		t.Fatalf("SearchTurns after delete: %v", err)
	}
	if len(afterDelete) != 2 {
		t.Fatalf("expected 2 matches after cascade delete, got %d", len(afterDelete))
	}
	for _, r := range afterDelete {
		if r.SessionID == "sess-delete" {
			t.Fatalf("deleted session turn should not remain in FTS5 index")
		}
	}
}

func TestFTS5SpecialCharacterQuerySafety(t *testing.T) {
	store, err := NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	seedSessionAndTurn(t, store, "sess-special", InteractionTask, 1, "assistant",
		"Fixed foo-bar C++ panic in handler:parse_request (status 500)", time.Now().UTC())

	ctx := context.Background()
	queries := []string{
		"",
		"   ",
		`"unterminated`,
		"foo AND",
		"OR bar",
		"NOT",
		"***",
		"()",
		`""`,
		"a:b:c",
		"foo-bar",
		"handler:parse_request",
		"C++",
		"unmatched)paren(",
	}
	for _, q := range queries {
		if _, err := store.SearchTurns(ctx, q, 10); err != nil {
			t.Fatalf("SearchTurns(%q) returned unexpected SQL error: %v", q, err)
		}
	}

	// Literal fallback should still find hyphenated / colon tokens.
	results, err := store.SearchTurns(ctx, `"foo-bar`, 10)
	if err != nil {
		t.Fatalf("SearchTurns quoted fallback: %v", err)
	}
	if len(results) != 1 || results[0].SessionID != "sess-special" {
		t.Fatalf("expected quoted fallback match for foo-bar, got %+v", results)
	}
}

func TestFTS5SearchLimit(t *testing.T) {
	store, err := NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	for i := 1; i <= 5; i++ {
		seedSessionAndTurn(t, store, "sess-lim", InteractionTask, i, "assistant",
			"telemetry pipeline checkpoint ok", now.Add(time.Duration(i)*time.Second))
	}

	results, err := store.SearchTurns(context.Background(), "telemetry pipeline", 2)
	if err != nil {
		t.Fatalf("SearchTurns: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected limit 2 results, got %d", len(results))
	}
}

func TestWorkspaceCatalogSearchAcrossWorkspaces(t *testing.T) {
	tmp := t.TempDir()
	catalog, err := NewWorkspaceCatalog(filepath.Join(tmp, "workspaces.db"))
	if err != nil {
		t.Fatalf("NewWorkspaceCatalog: %v", err)
	}
	defer func() { _ = catalog.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()

	// Workspace Alpha (moderate match)
	wsAlphaDB := filepath.Join(tmp, "alpha", ".buddy", "history.db")
	storeAlpha, err := NewSQLiteStore(wsAlphaDB)
	if err != nil {
		t.Fatalf("open alpha: %v", err)
	}
	seedSessionAndTurn(t, storeAlpha, "alpha-1", InteractionConversation, 1, "assistant",
		"We briefly saw a webhook retry error during deployment.", now)
	_ = storeAlpha.Close()

	// Workspace Beta (stronger match)
	wsBetaDB := filepath.Join(tmp, "beta", ".buddy", "history.db")
	storeBeta, err := NewSQLiteStore(wsBetaDB)
	if err != nil {
		t.Fatalf("open beta: %v", err)
	}
	seedSessionAndTurn(t, storeBeta, "beta-1", InteractionConversation, 1, "assistant",
		"Webhook retry backoff: webhook retry succeeded after webhook retry jitter fix.", now.Add(time.Minute))
	_ = storeBeta.Close()

	// Corrupt DB file
	corruptDB := filepath.Join(tmp, "corrupt", "history.db")
	if err := os.MkdirAll(filepath.Dir(corruptDB), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptDB, []byte("not a sqlite database"), 0600); err != nil {
		t.Fatal(err)
	}

	// Pre-v7 DB without turns_fts
	unmigratedDB := filepath.Join(tmp, "old", "history.db")
	if err := os.MkdirAll(filepath.Dir(unmigratedDB), 0700); err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", "file:"+unmigratedDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`CREATE TABLE dummy (id INT);`); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	_ = rawDB.Close()

	// Register all including missing path and duplicate entry.
	for _, entry := range []struct{ ws, db string }{
		{filepath.Join(tmp, "alpha"), wsAlphaDB},
		{filepath.Join(tmp, "beta"), wsBetaDB},
		{filepath.Join(tmp, "missing"), filepath.Join(tmp, "missing", "nope.db")},
		{filepath.Join(tmp, "corrupt"), corruptDB},
		{filepath.Join(tmp, "old"), unmigratedDB},
		{filepath.Join(tmp, "beta-dup"), wsBetaDB},
	} {
		if err := catalog.Register(ctx, entry.ws, entry.db); err != nil {
			t.Fatalf("register %s: %v", entry.ws, err)
		}
	}

	results, err := catalog.SearchAcrossWorkspaces(ctx, "webhook retry", 5)
	if err != nil {
		t.Fatalf("SearchAcrossWorkspaces: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 deduplicated results from healthy FTS DBs, got %d (%+v)", len(results), results)
	}
	if results[0].SessionID != "beta-1" {
		t.Fatalf("expected stronger match beta-1 first, got %+v", results[0])
	}
	if results[0].DatabasePath != filepath.Clean(wsBetaDB) {
		t.Fatalf("unexpected database path: %s", results[0].DatabasePath)
	}
	if results[1].SessionID != "alpha-1" {
		t.Fatalf("expected alpha-1 second, got %+v", results[1])
	}
}

func TestRecallSessionsTool(t *testing.T) {
	tmp := t.TempDir()
	wsADir := filepath.Join(tmp, "ws-a")
	wsADB := filepath.Join(wsADir, ".buddy", "history.db")
	storeA, err := NewSQLiteStore(wsADB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storeA.Close() }()

	wsBDir := filepath.Join(tmp, "ws-b")
	wsBDB := filepath.Join(wsBDir, ".buddy", "history.db")
	storeB, err := NewSQLiteStore(wsBDB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storeB.Close() }()

	now := time.Now().UTC()
	longContent := "migration rollback " + strings.Repeat("details ", 120)
	seedSessionAndTurn(t, storeA, "session-aaaa-1111", InteractionConversation, 1, "assistant", longContent, now)
	seedSessionAndTurn(t, storeB, "session-bbbb-2222", InteractionConversation, 2, "user", "migration rollback checklist verified", now.Add(time.Minute))

	catalog, err := NewWorkspaceCatalog(filepath.Join(tmp, "workspaces.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = catalog.Close() }()
	ctx := context.Background()
	if err := catalog.Register(ctx, wsADir, wsADB); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Register(ctx, wsBDir, wsBDB); err != nil {
		t.Fatal(err)
	}

	tool := NewRecallSessionsTool(storeA, catalog)
	if tool.Name() != "recall_sessions" {
		t.Fatalf("unexpected tool name: %s", tool.Name())
	}
	if tool.Description() == "" {
		t.Fatalf("empty description")
	}
	if tool.Parameters() == nil {
		t.Fatalf("nil parameters")
	}

	// Missing query returns error.
	if _, err := tool.Execute(ctx, json.RawMessage(`{"query":"   "}`)); err == nil {
		t.Fatalf("expected error on empty query")
	}

	// Local workspace search.
	outLocal, err := tool.Execute(ctx, json.RawMessage(`{"query":"migration rollback","limit":5}`))
	if err != nil {
		t.Fatalf("Execute local: %v", err)
	}
	if !strings.Contains(outLocal, "session-") || strings.Contains(outLocal, "ws-b") {
		t.Fatalf("unexpected local output:\n%s", outLocal)
	}
	if len(outLocal) > maxRecallTotalOutputChar+128 {
		t.Fatalf("local output exceeded token budget: %d chars", len(outLocal))
	}

	// Cross-workspace search.
	outAll, err := tool.Execute(ctx, json.RawMessage(`{"query":"migration rollback","all_workspaces":true,"limit":5}`))
	if err != nil {
		t.Fatalf("Execute all_workspaces: %v", err)
	}
	if !strings.Contains(outAll, "ws-a/") || !strings.Contains(outAll, "ws-b/") {
		t.Fatalf("expected both workspaces in output:\n%s", outAll)
	}
}
