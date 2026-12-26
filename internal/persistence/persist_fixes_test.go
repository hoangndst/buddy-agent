package persistence

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTruncateConversationToStep(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	convID := "conv-truncate-1"
	turnID := "turn-1"
	now := time.Now().UTC()

	_, err := store.CreateConversation(ctx, &ConversationStartRequest{
		StartID: "start-trunc",
		Session: SessionRecord{
			ID:         convID,
			CreatedAt:  now,
			UpdatedAt:  now,
			Status:     StatusRunning,
			Model:      "test-model",
			WorkingDir: t.TempDir(),
			MaxSteps:   10,
		},
		FirstSubmission: SubmissionRecord{
			SubmissionID: "sub-1",
			Prompt:       "initial prompt",
			Mode:         SubmissionQueue,
			TurnID:       &turnID,
			Status:       SubmissionAttached,
			CreatedAt:    now,
		},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	for step := 1; step <= 3; step++ {
		if err := store.CommitTurn(ctx, &TurnRecord{
			SessionID:          convID,
			ConversationTurnID: turnID,
			StepNumber:         step,
			Role:               "assistant",
			Content:            "step output",
			CreatedAt:          now.Add(time.Duration(step) * time.Second),
		}, step, TokenUsage{TotalTokens: int64(step * 10)}); err != nil {
			t.Fatalf("CommitTurn step %d: %v", step, err)
		}
		if err := store.SaveSnapshot(ctx, &SnapshotRecord{
			SessionID:          convID,
			StepNumber:         step,
			DistilledNarrative: "narrative",
			StateTrackerJSON:   "{}",
			CurrentTokens:      step * 10,
			CreatedAt:          now.Add(time.Duration(step) * time.Second),
		}); err != nil {
			t.Fatalf("SaveSnapshot step %d: %v", step, err)
		}
	}

	revBefore, err := store.GetHistoryRevision(ctx, convID)
	if err != nil {
		t.Fatalf("GetHistoryRevision before: %v", err)
	}

	if err := store.TruncateConversationToStep(ctx, convID, 1); err != nil {
		t.Fatalf("TruncateConversationToStep: %v", err)
	}

	revAfter, err := store.GetHistoryRevision(ctx, convID)
	if err != nil {
		t.Fatalf("GetHistoryRevision after: %v", err)
	}
	if revAfter != revBefore+1 {
		t.Fatalf("expected history_revision %d, got %d", revBefore+1, revAfter)
	}

	turns, err := store.GetAllTurns(ctx, convID)
	if err != nil {
		t.Fatalf("GetAllTurns: %v", err)
	}
	if len(turns) != 1 || turns[0].StepNumber != 1 {
		t.Fatalf("expected only step 1 after truncate, got %+v", turns)
	}

	snap, err := store.GetLatestSnapshot(ctx, convID)
	if err != nil {
		t.Fatalf("GetLatestSnapshot: %v", err)
	}
	if snap == nil || snap.StepNumber != 1 {
		t.Fatalf("expected latest snapshot at step 1, got %+v", snap)
	}

	sess, err := store.GetSession(ctx, convID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sess.TotalSteps != 1 {
		t.Fatalf("expected total_steps=1, got %d", sess.TotalSteps)
	}

	if err := store.TruncateConversationToStep(ctx, "nonexistent-conv", 0); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected ErrSessionNotFound for missing conv, got %v", err)
	}
}

func TestCacheTokensPersistenceAndIdempotentMigrationV8(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	ws := t.TempDir()
	now := time.Now().UTC()

	// Re-running Migrate must be idempotent.
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate failed: %v", err)
	}

	sess := &SessionRecord{
		ID:         "sess-cache-tokens",
		CreatedAt:  now,
		UpdatedAt:  now,
		Status:     StatusRunning,
		Task:       "test cache tokens",
		Model:      "claude-sonnet",
		WorkingDir: ws,
		MaxSteps:   10,
		TokenUsage: TokenUsage{
			PromptTokens:     100,
			CompletionTokens: 50,
			ReasoningTokens:  10,
			CacheReadTokens:  80,
			CacheWriteTokens: 20,
			TotalTokens:      160,
		},
	}
	if err := store.CreateSession(ctx, sess); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	got, err := store.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.TokenUsage.CacheReadTokens != 80 || got.TokenUsage.CacheWriteTokens != 20 {
		t.Fatalf("GetSession cache tokens mismatch: read=%d write=%d", got.TokenUsage.CacheReadTokens, got.TokenUsage.CacheWriteTokens)
	}

	turnUsage := TokenUsage{
		PromptTokens:     200,
		CompletionTokens: 60,
		ReasoningTokens:  15,
		CacheReadTokens:  120,
		CacheWriteTokens: 35,
		TotalTokens:      275,
	}
	if err := store.CommitTurn(ctx, &TurnRecord{
		SessionID:  sess.ID,
		StepNumber: 1,
		Role:       "assistant",
		Content:    "cached response",
		TokenUsage: turnUsage,
		CreatedAt:  now,
	}, 1, turnUsage); err != nil {
		t.Fatalf("CommitTurn: %v", err)
	}

	turns, err := store.GetAllTurns(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetAllTurns: %v", err)
	}
	if len(turns) != 1 || turns[0].TokenUsage.CacheReadTokens != 120 || turns[0].TokenUsage.CacheWriteTokens != 35 {
		t.Fatalf("GetAllTurns cache tokens mismatch: %+v", turns)
	}

	finalUsage := TokenUsage{
		PromptTokens:     300,
		CompletionTokens: 100,
		ReasoningTokens:  25,
		CacheReadTokens:  200,
		CacheWriteTokens: 50,
		TotalTokens:      425,
	}
	if err := store.UpdateSessionStatus(ctx, sess.ID, StatusCompleted, 1, finalUsage, ""); err != nil {
		t.Fatalf("UpdateSessionStatus: %v", err)
	}

	listed, err := store.ListSessions(ctx, ws, 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 1 || listed[0].TokenUsage.CacheReadTokens != 200 || listed[0].TokenUsage.CacheWriteTokens != 50 {
		t.Fatalf("ListSessions cache tokens mismatch: %+v", listed)
	}
}
