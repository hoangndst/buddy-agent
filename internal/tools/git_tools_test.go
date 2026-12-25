package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setupTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	run("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("line1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("beta1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt", "b.txt")
	run("commit", "-m", "initial")
	return dir
}

func TestGitTools(t *testing.T) {
	dir := setupTestGitRepo(t)
	ctx := context.Background()

	statusTool := NewGitStatusTool(dir)
	diffTool := NewGitDiffTool(dir)
	commitTool := NewGitCommitTool(dir)

	if !statusTool.ReadOnly() || !statusTool.WorkspaceConfined() {
		t.Fatal("git_status must be ReadOnly and WorkspaceConfined")
	}
	if !diffTool.ReadOnly() || !diffTool.WorkspaceConfined() {
		t.Fatal("git_diff must be ReadOnly and WorkspaceConfined")
	}
	if commitTool.ReadOnly() || !commitTool.WorkspaceConfined() {
		t.Fatal("git_commit must be non-ReadOnly and WorkspaceConfined")
	}

	// Clean status
	out, err := statusTool.Execute(ctx, nil)
	if err != nil {
		t.Fatalf("git_status clean failed: %v", err)
	}
	if !strings.Contains(out, "Working tree clean.") {
		t.Fatalf("expected clean working tree, got: %q", out)
	}

	// Modify a.txt and b.txt
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("line1\nline2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("beta1\nbeta2\n"), 0644); err != nil {
		t.Fatal(err)
	}

	out, err = statusTool.Execute(ctx, nil)
	if err != nil {
		t.Fatalf("git_status dirty failed: %v", err)
	}
	if !strings.Contains(out, "a.txt") || !strings.Contains(out, "b.txt") {
		t.Fatalf("expected modified files in status, got:\n%s", out)
	}

	// Diff scoped to a.txt
	diffOut, err := diffTool.Execute(ctx, json.RawMessage(`{"path":"a.txt"}`))
	if err != nil {
		t.Fatalf("git_diff failed: %v", err)
	}
	if !strings.Contains(diffOut, "+line2") || strings.Contains(diffOut, "beta2") {
		t.Fatalf("unexpected scoped diff:\n%s", diffOut)
	}

	// Security validations on git_diff
	if _, err := diffTool.Execute(ctx, json.RawMessage(`{"path":"../escape"}`)); err == nil {
		t.Fatal("expected error for escaping path")
	}
	if _, err := diffTool.Execute(ctx, json.RawMessage(`{"base":"--output=/tmp/x"}`)); err == nil {
		t.Fatal("expected error for flag-like base ref")
	}

	// Security validations on git_commit
	if _, err := commitTool.Execute(ctx, json.RawMessage(`{"message":""}`)); err == nil {
		t.Fatal("expected error for empty commit message")
	}
	if _, err := commitTool.Execute(ctx, json.RawMessage(`{"message":"bad","files":["../outside.txt"]}`)); err == nil {
		t.Fatal("expected error for traversal file in git_commit")
	}
	if _, err := commitTool.Execute(ctx, json.RawMessage(`{"message":"bad","files":["/etc/passwd"]}`)); err == nil {
		t.Fatal("expected error for absolute file in git_commit")
	}

	// Commit ONLY a.txt; b.txt must remain unstaged/modified
	commitOut, err := commitTool.Execute(ctx, json.RawMessage(`{"message":"update a","files":["a.txt"]}`))
	if err != nil {
		t.Fatalf("git_commit a.txt failed: %v", err)
	}
	if !strings.Contains(commitOut, "update a") {
		t.Fatalf("unexpected commit output: %q", commitOut)
	}

	statusAfter, err := statusTool.Execute(ctx, nil)
	if err != nil {
		t.Fatalf("git_status after commit failed: %v", err)
	}
	if strings.Contains(statusAfter, "a.txt") {
		t.Fatalf("a.txt should be clean after commit, got:\n%s", statusAfter)
	}
	if !strings.Contains(statusAfter, "b.txt") {
		t.Fatalf("b.txt must remain dirty (no implicit git add -A), got:\n%s", statusAfter)
	}
}
