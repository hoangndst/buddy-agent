package daemon

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/persistence"
)

func TestSessionManagerForkConversation(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	srcID := "conv-src"
	turnID := "turn-1"
	_, err = store.CreateConversation(ctx, &persistence.ConversationStartRequest{
		Session: persistence.SessionRecord{
			ID:         srcID,
			CreatedAt:  now,
			UpdatedAt:  now,
			Status:     persistence.StatusCompleted,
			Task:       "original task",
			Model:      "test-model",
			WorkingDir: t.TempDir(),
			MaxSteps:   10,
		},
		StartID:            "start-1",
		PayloadFingerprint: persistence.SubmissionFingerprint("original task", persistence.SubmissionQueue),
		FirstSubmission: persistence.SubmissionRecord{
			SubmissionID:       "sub-1",
			Prompt:             "original task",
			Mode:               persistence.SubmissionQueue,
			PayloadFingerprint: persistence.SubmissionFingerprint("original task", persistence.SubmissionQueue),
			TurnID:             &turnID,
		},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	sm := NewSessionManager(nil)
	sm.conversations[srcID] = &ConversationWorker{
		conversationID: srcID,
		store:          store,
	}

	res, err := sm.ForkConversation(ctx, protocol.ConversationForkParams{ConversationID: srcID})
	if err != nil {
		t.Fatalf("ForkConversation: %v", err)
	}
	if res.SourceConversationID != srcID {
		t.Fatalf("source ID = %q, want %q", res.SourceConversationID, srcID)
	}
	if res.ConversationID == "" || res.ConversationID == srcID {
		t.Fatalf("expected distinct new conversation ID, got %q", res.ConversationID)
	}

	if _, err := store.GetSession(ctx, res.ConversationID); err != nil {
		t.Fatalf("expected forked session to exist: %v", err)
	}
	if _, err := store.GetSession(ctx, srcID); err != nil {
		t.Fatalf("expected source session to remain untouched: %v", err)
	}
}
