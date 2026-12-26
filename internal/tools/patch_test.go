package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyPatch_MultiFileAtomic(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	patchTool := NewApplyPatchTool(dir)

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("line1\nline2\nline3\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "delete_me.txt"), []byte("bye"), 0644); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(map[string]any{
		"files": []map[string]any{
			{
				"path":   "a.txt",
				"action": "modify",
				"hunks": []map[string]any{
					{"target": "line1", "replacement": "ONE"},
					{"target": "line3", "replacement": "THREE"},
				},
			},
			{
				"path":    "nested/new.txt",
				"action":  "create",
				"content": "created content\n",
			},
			{
				"path":   "delete_me.txt",
				"action": "delete",
			},
		},
	})

	out, err := patchTool.Execute(ctx, raw)
	if err != nil {
		t.Fatalf("apply_patch failed: %v", err)
	}
	if !strings.Contains(out, "[MODIFIED] a.txt") || !strings.Contains(out, "[CREATED]  nested/new.txt") || !strings.Contains(out, "[DELETED]  delete_me.txt") {
		t.Errorf("unexpected summary:\n%s", out)
	}

	gotA, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(gotA) != "ONE\nline2\nTHREE\n" {
		t.Errorf("a.txt = %q", string(gotA))
	}
	gotNew, _ := os.ReadFile(filepath.Join(dir, "nested/new.txt"))
	if string(gotNew) != "created content\n" {
		t.Errorf("nested/new.txt = %q", string(gotNew))
	}
	if _, err := os.Stat(filepath.Join(dir, "delete_me.txt")); !os.IsNotExist(err) {
		t.Errorf("expected delete_me.txt to be deleted")
	}
}

func TestApplyPatch_PartialFailureLeavesFilesUntouched(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	patchTool := NewApplyPatchTool(dir)

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("original-a\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("dup\ndup\n"), 0644); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(map[string]any{
		"files": []map[string]any{
			{
				"path": "a.txt",
				"hunks": []map[string]any{
					{"target": "original-a", "replacement": "modified-a"},
				},
			},
			{
				"path": "b.txt",
				"hunks": []map[string]any{
					{"target": "dup", "replacement": "unique"},
				},
			},
			{
				"path":    "should_not_exist.txt",
				"action":  "create",
				"content": "nope",
			},
		},
	})

	_, err := patchTool.Execute(ctx, raw)
	if err == nil {
		t.Fatal("expected error due to non-unique hunk in b.txt")
	}
	if !strings.Contains(err.Error(), "2 times") {
		t.Errorf("expected match count in error, got: %v", err)
	}

	gotA, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(gotA) != "original-a\n" {
		t.Fatalf("a.txt was modified despite validation failure: %q", string(gotA))
	}
	if _, err := os.Stat(filepath.Join(dir, "should_not_exist.txt")); !os.IsNotExist(err) {
		t.Fatalf("should_not_exist.txt was created despite validation failure")
	}
}

func TestApplyPatch_ConfinementAndDuplicatePaths(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	patchTool := NewApplyPatchTool(dir)

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Path traversal rejected
	escRaw, _ := json.Marshal(map[string]any{
		"files": []map[string]any{
			{"path": "../escape.txt", "action": "create", "content": "bad"},
		},
	})
	if _, err := patchTool.Execute(ctx, escRaw); err == nil {
		t.Fatal("expected traversal path to be rejected")
	}

	// Duplicate path rejected
	dupRaw, _ := json.Marshal(map[string]any{
		"files": []map[string]any{
			{"path": "a.txt", "hunks": []map[string]any{{"target": "hello", "replacement": "hi"}}},
			{"path": "./a.txt", "hunks": []map[string]any{{"target": "hi", "replacement": "yo"}}},
		},
	})
	if _, err := patchTool.Execute(ctx, dupRaw); err == nil {
		t.Fatal("expected duplicate file path to be rejected")
	}
}
