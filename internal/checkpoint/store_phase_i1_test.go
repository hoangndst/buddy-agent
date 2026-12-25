package checkpoint

import (
	"strings"
	"testing"
)

func TestDeleteCheckpoints(t *testing.T) {
	mgr := NewManager(t.TempDir())
	hashA := strings.Repeat("a", 40)
	hashB := strings.Repeat("b", 40)

	if err := mgr.SaveCheckpoint(Checkpoint{ID: "cp-1", ConversationID: "conv-a", TreeHash: hashA}); err != nil {
		t.Fatalf("SaveCheckpoint conv-a: %v", err)
	}
	if err := mgr.SaveCheckpoint(Checkpoint{ID: "cp-2", ConversationID: "conv-b", TreeHash: hashB}); err != nil {
		t.Fatalf("SaveCheckpoint conv-b: %v", err)
	}

	if err := mgr.DeleteCheckpoints("conv-a"); err != nil {
		t.Fatalf("DeleteCheckpoints conv-a: %v", err)
	}
	// Deleting missing conversation is a no-op.
	if err := mgr.DeleteCheckpoints("conv-missing"); err != nil {
		t.Fatalf("DeleteCheckpoints conv-missing: %v", err)
	}

	listA, err := mgr.ListCheckpoints("conv-a")
	if err != nil {
		t.Fatalf("ListCheckpoints conv-a: %v", err)
	}
	if len(listA) != 0 {
		t.Fatalf("expected conv-a checkpoints removed, got %d", len(listA))
	}

	listB, err := mgr.ListCheckpoints("conv-b")
	if err != nil {
		t.Fatalf("ListCheckpoints conv-b: %v", err)
	}
	if len(listB) != 1 || listB[0].ID != "cp-2" {
		t.Fatalf("expected conv-b checkpoints untouched, got %+v", listB)
	}
}
