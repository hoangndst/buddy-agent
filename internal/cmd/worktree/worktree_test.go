package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	core "github.com/hoangndst/buddy-agent/internal/worktree"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("-c", "commit.gpgsign=false", "commit", "-m", "initial")
	return dir
}

func TestWorktreeCmd_ListAndRemove(t *testing.T) {
	repo := initTestRepo(t)
	f := cmdutil.NewFactory()
	f.WorkDir = func() (string, error) { return repo, nil }
	streams, _, out, _ := cmdutil.TestIOStreams()
	f.IOStreams = streams

	run := func(args ...string) (string, error) {
		out.Reset()
		cmd := NewWorktreeCmd(f)
		cmd.SetArgs(args)
		cmd.SetOut(out)
		cmd.SetErr(out)
		err := cmd.Execute()
		return out.String(), err
	}

	// Empty list.
	got, err := run("list")
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if !strings.Contains(got, "No Buddy worktrees found") {
		t.Fatalf("expected empty message, got %q", got)
	}

	// Create two worktrees via core package.
	wt1, err := core.Create(context.Background(), repo, "alpha")
	if err != nil {
		t.Fatalf("Create alpha failed: %v", err)
	}
	wt2, err := core.Create(context.Background(), repo, "dirty")
	if err != nil {
		t.Fatalf("Create dirty failed: %v", err)
	}
	// Make dirty worktree modified.
	if err := os.WriteFile(filepath.Join(wt2.Path, "untracked.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err = run("list")
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if !strings.Contains(got, "alpha") || !strings.Contains(got, "buddy/alpha") || !strings.Contains(got, wt1.Path) {
		t.Fatalf("expected alpha worktree in list, got %q", got)
	}
	if !strings.Contains(got, "dirty") {
		t.Fatalf("expected dirty worktree in list, got %q", got)
	}

	// Remove clean worktree.
	got, err = run("remove", "alpha")
	if err != nil {
		t.Fatalf("remove alpha failed: %v", err)
	}
	if !strings.Contains(got, `Removed worktree "alpha"`) {
		t.Fatalf("unexpected remove output: %q", got)
	}

	// Remove dirty worktree with --force.
	got, err = run("remove", "dirty", "--force")
	if err != nil {
		t.Fatalf("remove dirty --force failed: %v", err)
	}
	if !strings.Contains(got, `Removed worktree "dirty"`) {
		t.Fatalf("unexpected force remove output: %q", got)
	}

	// List should be empty again.
	got, err = run("list")
	if err != nil {
		t.Fatalf("list after remove failed: %v", err)
	}
	if !strings.Contains(got, "No Buddy worktrees found") {
		t.Fatalf("expected empty list after removals, got %q", got)
	}
}
