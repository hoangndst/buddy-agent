package persistence

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestForkConversation(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "fork.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	srcID := "conv-source"
	forkID := "conv-fork"

	srcRec := &SessionRecord{
		ID:              srcID,
		CreatedAt:       now,
		UpdatedAt:       now,
		Status:          StatusCompleted,
		Task:            "build feature X",
		Model:           "gpt-test",
		WorkingDir:      "/workspace/demo",
		MaxSteps:        25,
		TotalSteps:      2,
		TokenUsage:      TokenUsage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150},
		Role:            "root",
		Depth:           0,
		InteractionKind: InteractionConversation,
	}
	if err := store.CreateSession(ctx, srcRec); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	profile := &ConversationProviderProfile{
		BaseURL:          "https://api.example.com/v1",
		APIType:          "chat",
		Model:            "gpt-test",
		ReasoningEffort:  "medium",
		MaxSteps:         25,
		MaxContextTokens: 32000,
		MaxOutputChars:   8000,
		WorkingTailSize:  6,
		CredentialSource: ConversationCredentialDaemonDefault,
	}
	if err := store.SaveConversationProviderProfile(ctx, srcID, profile); err != nil {
		t.Fatalf("SaveConversationProviderProfile: %v", err)
	}

	turn1 := &TurnRecord{
		SessionID:  srcID,
		StepNumber: 1,
		Role:       "user",
		Content:    "unique forkalpha prompt",
		CreatedAt:  now,
	}
	turn2 := &TurnRecord{
		SessionID:        srcID,
		StepNumber:       2,
		Role:             "assistant",
		Content:          "implemented forkbeta response",
		ReasoningContent: "thought through design",
		ToolCalls: []ToolCallRecord{
			{ID: "tc1", Name: "write_file", Args: `{"path":"a.go"}`, Result: "ok", ExitCode: 0},
		},
		TokenUsage: TokenUsage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150},
		DurationMs: 42,
		CreatedAt:  now.Add(time.Second),
	}
	if err := store.CommitTurn(ctx, turn1, 1, TokenUsage{}); err != nil {
		t.Fatalf("CommitTurn 1: %v", err)
	}
	if err := store.CommitTurn(ctx, turn2, 2, TokenUsage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150}); err != nil {
		t.Fatalf("CommitTurn 2: %v", err)
	}

	snap1 := &SnapshotRecord{
		SessionID:          srcID,
		StepNumber:         1,
		DistilledNarrative: "older snapshot",
		StateTrackerJSON:   `{"files":["old.go"]}`,
		CurrentTokens:      120,
		CreatedAt:          now,
	}
	snap2 := &SnapshotRecord{
		SessionID:          srcID,
		StepNumber:         2,
		DistilledNarrative: "latest snapshot narrative",
		StateTrackerJSON:   `{"files":["a.go"]}`,
		CurrentTokens:      250,
		CreatedAt:          now.Add(2 * time.Second),
	}
	if err := store.SaveSnapshot(ctx, snap1); err != nil {
		t.Fatalf("SaveSnapshot 1: %v", err)
	}
	if err := store.SaveSnapshot(ctx, snap2); err != nil {
		t.Fatalf("SaveSnapshot 2: %v", err)
	}

	srcRev, err := store.GetHistoryRevision(ctx, srcID)
	if err != nil {
		t.Fatalf("GetHistoryRevision(src): %v", err)
	}

	forked, err := store.ForkConversation(ctx, srcID, forkID)
	if err != nil {
		t.Fatalf("ForkConversation: %v", err)
	}
	if forked.ID != forkID {
		t.Fatalf("forked ID = %q, want %q", forked.ID, forkID)
	}
	if forked.Status != SessionStatus("idle") {
		t.Fatalf("forked status = %q, want %q", forked.Status, "idle")
	}
	if forked.WorkingDir != srcRec.WorkingDir || forked.Model != srcRec.Model || forked.InteractionKind != srcRec.InteractionKind {
		t.Fatalf("forked metadata mismatch: %+v", forked)
	}

	forkRev, err := store.GetHistoryRevision(ctx, forkID)
	if err != nil {
		t.Fatalf("GetHistoryRevision(fork): %v", err)
	}
	if forkRev != srcRev {
		t.Fatalf("fork history_revision = %d, want %d", forkRev, srcRev)
	}

	forkProfile, err := store.GetConversationProviderProfile(ctx, forkID)
	if err != nil {
		t.Fatalf("GetConversationProviderProfile(fork): %v", err)
	}
	if forkProfile == nil || forkProfile.BaseURL != profile.BaseURL || forkProfile.Model != profile.Model {
		t.Fatalf("fork provider profile mismatch: %+v", forkProfile)
	}

	// Verify turns match source.
	forkTurns, err := store.GetAllTurns(ctx, forkID)
	if err != nil {
		t.Fatalf("GetAllTurns(fork): %v", err)
	}
	if len(forkTurns) != 2 {
		t.Fatalf("len(forkTurns) = %d, want 2", len(forkTurns))
	}
	if forkTurns[0].Content != turn1.Content || forkTurns[1].Content != turn2.Content {
		t.Fatalf("forked turn contents mismatch: %+v", forkTurns)
	}
	if len(forkTurns[1].ToolCalls) != 1 || forkTurns[1].ToolCalls[0].Name != "write_file" {
		t.Fatalf("forked turn tool calls mismatch: %+v", forkTurns[1].ToolCalls)
	}

	// Verify latest snapshot was copied.
	forkSnap, err := store.GetLatestSnapshot(ctx, forkID)
	if err != nil {
		t.Fatalf("GetLatestSnapshot(fork): %v", err)
	}
	if forkSnap == nil || forkSnap.StepNumber != 2 || forkSnap.DistilledNarrative != snap2.DistilledNarrative {
		t.Fatalf("fork snapshot mismatch: %+v", forkSnap)
	}

	// Verify turns_fts indexed the forked turns.
	ftsResults, err := store.SearchTurns(ctx, "forkbeta", 10)
	if err != nil {
		t.Fatalf("SearchTurns: %v", err)
	}
	var foundSource, foundFork bool
	for _, r := range ftsResults {
		if r.SessionID == srcID {
			foundSource = true
		}
		if r.SessionID == forkID && r.ConversationID == forkID {
			foundFork = true
		}
	}
	if !foundSource || !foundFork {
		t.Fatalf("expected FTS results for both source and fork, got: %+v", ftsResults)
	}

	// Add a new turn to the fork and ensure source remains untouched.
	forkTurn3 := &TurnRecord{
		SessionID:  forkID,
		StepNumber: 3,
		Role:       "assistant",
		Content:    "diverged branch output",
		CreatedAt:  now.Add(3 * time.Second),
	}
	if err := store.CommitTurn(ctx, forkTurn3, 3, TokenUsage{PromptTokens: 120, CompletionTokens: 60, TotalTokens: 180}); err != nil {
		t.Fatalf("CommitTurn 3 on fork: %v", err)
	}

	srcTurnsAfter, err := store.GetAllTurns(ctx, srcID)
	if err != nil {
		t.Fatalf("GetAllTurns(src after): %v", err)
	}
	if len(srcTurnsAfter) != 2 {
		t.Fatalf("source turn count mutated: got %d, want 2", len(srcTurnsAfter))
	}
	srcAfter, err := store.GetSession(ctx, srcID)
	if err != nil {
		t.Fatalf("GetSession(src after): %v", err)
	}
	if srcAfter.Status != StatusCompleted || srcAfter.TotalSteps != 2 {
		t.Fatalf("source session mutated: %+v", srcAfter)
	}
}

func TestForkConversationMissingSource(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "missing.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	_, err = store.ForkConversation(ctx, "does-not-exist", "new-conv")
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected ErrSessionNotFound, got %v", err)
	}
}
