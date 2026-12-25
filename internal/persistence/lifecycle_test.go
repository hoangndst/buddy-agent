package persistence

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSchemaV9TitleAndConversationLifecycle(t *testing.T) {
	store, err := NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()

	// CreateConversation with initial title and associated records.
	convID := "conv_lifecycle_1"
	turnID := "turn_0"
	req := &ConversationStartRequest{
		StartID:            "start_lifecycle_1",
		PayloadFingerprint: SubmissionFingerprint("Initial task", SubmissionQueue),
		Session: SessionRecord{
			ID:         convID,
			CreatedAt:  now,
			UpdatedAt:  now,
			Status:     StatusRunning,
			Task:       "Initial task",
			Title:      "Initial title",
			Model:      "gpt-4o",
			WorkingDir: "/tmp/ws",
			MaxSteps:   10,
			Role:       "root",
		},
		FirstSubmission: SubmissionRecord{
			SubmissionID: "sub_1",
			Prompt:       "Initial task",
			Mode:         SubmissionQueue,
			TurnID:       &turnID,
			Status:       SubmissionAttached,
			CreatedAt:    now,
		},
		ProviderProfile: &ConversationProviderProfile{
			BaseURL:          "https://api.example.com",
			APIType:          "openai",
			Model:            "gpt-4o",
			MaxSteps:         10,
			MaxContextTokens: 64000,
			MaxOutputChars:   16000,
			WorkingTailSize:  5,
			CredentialSource: ConversationCredentialDaemonDefault,
		},
	}
	if _, err := store.CreateConversation(ctx, req); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	got, err := store.GetSession(ctx, convID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Title != "Initial title" {
		t.Fatalf("expected title %q, got %q", "Initial title", got.Title)
	}

	// UpdateConversationTitle (including secret redaction)
	if err := store.UpdateConversationTitle(ctx, convID, "Auth refactor sk-1234567890abcdef1234567890abcdef"); err != nil {
		t.Fatalf("UpdateConversationTitle: %v", err)
	}
	got, err = store.GetSession(ctx, convID)
	if err != nil {
		t.Fatalf("GetSession after title update: %v", err)
	}
	if got.Title == "Auth refactor sk-1234567890abcdef1234567890abcdef" || got.Title == "" {
		t.Fatalf("expected redacted non-empty title, got %q", got.Title)
	}

	// ListConversations reflects updated title.
	listed, err := store.ListConversations(ctx, "/tmp/ws", 10)
	if err != nil || len(listed) != 1 || listed[0].Title != got.Title {
		t.Fatalf("ListConversations mismatch: err=%v listed=%+v", err, listed)
	}

	// UpdateConversationModel
	if err := store.UpdateConversationModel(ctx, convID, "claude-sonnet-4"); err != nil {
		t.Fatalf("UpdateConversationModel: %v", err)
	}
	got, err = store.GetSession(ctx, convID)
	if err != nil {
		t.Fatalf("GetSession after model update: %v", err)
	}
	if got.Model != "claude-sonnet-4" {
		t.Fatalf("expected model claude-sonnet-4, got %q", got.Model)
	}

	// ArchiveConversation
	if err := store.ArchiveConversation(ctx, convID); err != nil {
		t.Fatalf("ArchiveConversation: %v", err)
	}
	got, err = store.GetSession(ctx, convID)
	if err != nil {
		t.Fatalf("GetSession after archive: %v", err)
	}
	if got.Status != StatusArchived {
		t.Fatalf("expected status %q, got %q", StatusArchived, got.Status)
	}

	// Add conversation turn, turn record, and snapshot before delete.
	if err := store.CreateConversationTurn(ctx, &ConversationTurnRecord{
		ConversationID:  convID,
		TurnID:          "turn_1",
		SubmissionID:    "sub_1",
		Status:          StatusCompleted,
		StartedAt:       now,
		HistoryRevision: 1,
	}); err != nil {
		t.Fatalf("CreateConversationTurn: %v", err)
	}
	if err := store.CommitTurn(ctx, &TurnRecord{
		SessionID:          convID,
		ConversationTurnID: "turn_1",
		StepNumber:         1,
		Role:               "assistant",
		Content:            "done",
		DurationMs:         10,
		CreatedAt:          now,
	}, 1, TokenUsage{TotalTokens: 10}); err != nil {
		t.Fatalf("CommitTurn: %v", err)
	}
	if err := store.SaveSnapshot(ctx, &SnapshotRecord{
		SessionID:          convID,
		StepNumber:         1,
		DistilledNarrative: "summary",
		StateTrackerJSON:   "{}",
		CurrentTokens:      100,
		CreatedAt:          now,
	}); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	// Missing ID errors
	for name, fn := range map[string]func() error{
		"title":   func() error { return store.UpdateConversationTitle(ctx, "missing", "x") },
		"model":   func() error { return store.UpdateConversationModel(ctx, "missing", "x") },
		"archive": func() error { return store.ArchiveConversation(ctx, "missing") },
		"delete":  func() error { return store.DeleteConversation(ctx, "missing") },
	} {
		if err := fn(); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("%s on missing ID: expected ErrSessionNotFound, got %v", name, err)
		}
	}

	// DeleteConversation removes everything atomically.
	if err := store.DeleteConversation(ctx, convID); err != nil {
		t.Fatalf("DeleteConversation: %v", err)
	}
	if _, err := store.GetSession(ctx, convID); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected ErrSessionNotFound after delete, got %v", err)
	}
	for _, table := range []struct {
		name  string
		query string
	}{
		{"turns", `SELECT COUNT(*) FROM turns WHERE session_id = ?`},
		{"conversation_turns", `SELECT COUNT(*) FROM conversation_turns WHERE conversation_id = ?`},
		{"conversation_submissions", `SELECT COUNT(*) FROM conversation_submissions WHERE conversation_id = ?`},
		{"episodic_snapshots", `SELECT COUNT(*) FROM episodic_snapshots WHERE session_id = ?`},
		{"conversation_provider_profiles", `SELECT COUNT(*) FROM conversation_provider_profiles WHERE conversation_id = ?`},
		{"conversation_starts", `SELECT COUNT(*) FROM conversation_starts WHERE conversation_id = ?`},
	} {
		var count int
		if err := store.readerDB.QueryRowContext(ctx, table.query, convID).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table.name, err)
		}
		if count != 0 {
			t.Fatalf("expected 0 rows in %s after DeleteConversation, got %d", table.name, count)
		}
	}

	// Verify Migrate() is idempotent at v9.
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}
