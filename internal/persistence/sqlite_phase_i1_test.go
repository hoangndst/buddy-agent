package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestArchiveFilterAndRecursiveDelete(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	ws := "/tmp/ws-i1"

	// Create root conversation + child subagent + grandchild subagent.
	res, err := store.CreateConversation(ctx, &ConversationStartRequest{
		StartID: "start-1",
		Session: SessionRecord{
			ID: "conv-root", CreatedAt: now, UpdatedAt: now,
			Status: StatusRunning, Task: "root task", Title: "Root Title",
			Model: "gpt-4o", WorkingDir: ws, MaxSteps: 10,
			InteractionKind: InteractionConversation,
		},
		FirstSubmission: SubmissionRecord{
			SubmissionID: "sub-1", Prompt: "root task",
			Mode: SubmissionQueue, TurnID: ptrString("turn-1"),
			Status: SubmissionAttached, CreatedAt: now,
		},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	childParent := res.ConversationID
	if err := store.CreateSession(ctx, &SessionRecord{
		ID: "child-1", CreatedAt: now, UpdatedAt: now,
		Status: StatusCompleted, Task: "child task", Model: "gpt-4o",
		WorkingDir: ws, MaxSteps: 5, ParentSessionID: &childParent,
		Role: "explorer", Depth: 1, InteractionKind: InteractionTask,
	}); err != nil {
		t.Fatalf("CreateSession child: %v", err)
	}
	grandParent := "child-1"
	if err := store.CreateSession(ctx, &SessionRecord{
		ID: "grandchild-1", CreatedAt: now, UpdatedAt: now,
		Status: StatusCompleted, Task: "grandchild task", Model: "gpt-4o",
		WorkingDir: ws, MaxSteps: 5, ParentSessionID: &grandParent,
		Role: "worker", Depth: 2, InteractionKind: InteractionTask,
	}); err != nil {
		t.Fatalf("CreateSession grandchild: %v", err)
	}

	// Add turns and snapshot to child & grandchild.
	for _, sid := range []string{"child-1", "grandchild-1"} {
		if err := store.CommitTurn(ctx, &TurnRecord{
			SessionID: sid, StepNumber: 1, Role: "assistant", Content: "done",
			DurationMs: 10, CreatedAt: now,
		}, 1, TokenUsage{TotalTokens: 10}); err != nil {
			t.Fatalf("CommitTurn %s: %v", sid, err)
		}
		if err := store.SaveSnapshot(ctx, &SnapshotRecord{
			SessionID: sid, StepNumber: 1, DistilledNarrative: "snap",
			StateTrackerJSON: "{}", CurrentTokens: 10, CreatedAt: now,
		}); err != nil {
			t.Fatalf("SaveSnapshot %s: %v", sid, err)
		}
	}

	// Archive root conversation and verify ListConversations & ListSessions exclude it.
	if err := store.ArchiveConversation(ctx, res.ConversationID); err != nil {
		t.Fatalf("ArchiveConversation: %v", err)
	}
	convs, err := store.ListConversations(ctx, ws, 10)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(convs) != 0 {
		t.Fatalf("expected archived conversation filtered from ListConversations, got %d", len(convs))
	}
	sessions, err := store.ListSessions(ctx, ws, 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("expected archived session filtered from ListSessions, got %d", len(sessions))
	}

	// Delete root conversation and confirm descendants and their turns/snapshots are removed.
	if err := store.DeleteConversation(ctx, res.ConversationID); err != nil {
		t.Fatalf("DeleteConversation: %v", err)
	}
	for _, sid := range []string{res.ConversationID, "child-1", "grandchild-1"} {
		if _, err := store.GetSession(ctx, sid); err == nil {
			t.Fatalf("expected session %s to be deleted", sid)
		}
		if turns, err := store.GetAllTurns(ctx, sid); err == nil && len(turns) != 0 {
			t.Fatalf("expected turns for %s to be deleted, got %d", sid, len(turns))
		}
		if snap, err := store.GetLatestSnapshot(ctx, sid); err == nil && snap != nil {
			t.Fatalf("expected snapshot for %s to be deleted", sid)
		}
	}
}

func ptrString(s string) *string { return &s }
