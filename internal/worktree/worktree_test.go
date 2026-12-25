package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-b", "main")
	runTestGit(t, dir, "config", "user.name", "Test User")
	runTestGit(t, dir, "config", "user.email", "test@example.com")
	runTestGit(t, dir, "config", "commit.gpgsign", "false")

	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".buddy/\n.env\n.env.*\nconfig/*.local\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	runTestGit(t, dir, "add", "README.md", ".gitignore")
	runTestGit(t, dir, "commit", "-m", "initial commit")
	return dir
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func TestSanitizeName(t *testing.T) {
	valid := []string{"a", "session-1", "feat_foo_2", "ABC-123", strings.Repeat("a", 64)}
	for _, name := range valid {
		got, err := SanitizeName(name)
		if err != nil {
			t.Errorf("SanitizeName(%q) unexpected error: %v", name, err)
		}
		if got != name {
			t.Errorf("SanitizeName(%q) = %q, want %q", name, got, name)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"../evil",
		"a/b",
		`a\b`,
		"-leading",
		"--force",
		"has space",
		"foo$bar",
		strings.Repeat("x", 65),
	}
	for _, name := range invalid {
		if _, err := SanitizeName(name); err == nil {
			t.Errorf("SanitizeName(%q) expected error, got nil", name)
		}
	}
}

func TestCreateListRemoveNamed(t *testing.T) {
	repo := initTestRepo(t)
	ctx := context.Background()

	// Create from a subdirectory to verify top-level resolution.
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}

	wt, err := Create(ctx, sub, "task-alpha")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if wt.Name != "task-alpha" {
		t.Fatalf("Name = %q, want task-alpha", wt.Name)
	}
	if wt.Branch != "buddy/task-alpha" {
		t.Fatalf("Branch = %q, want buddy/task-alpha", wt.Branch)
	}
	wantSuffix := filepath.Join(".buddy", "worktrees", "task-alpha")
	if !strings.HasSuffix(wt.Path, wantSuffix) {
		t.Fatalf("Path = %q, want suffix %q", wt.Path, wantSuffix)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "README.md")); err != nil {
		t.Fatalf("expected README.md in worktree: %v", err)
	}

	list, err := List(ctx, repo)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("List len = %d, want 1 (%+v)", len(list), list)
	}
	if list[0].Name != "task-alpha" || list[0].Branch != "buddy/task-alpha" {
		t.Fatalf("List[0] = %+v", list[0])
	}

	if err := Remove(ctx, repo, "task-alpha", false); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree dir removed, stat err = %v", err)
	}

	list, err = List(ctx, repo)
	if err != nil {
		t.Fatalf("List after remove: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected empty list after remove, got %+v", list)
	}
}

func TestCreateAutoNamed(t *testing.T) {
	repo := initTestRepo(t)
	ctx := context.Background()

	wt, err := Create(ctx, repo, "")
	if err != nil {
		t.Fatalf("Create auto-named: %v", err)
	}
	if !strings.HasPrefix(wt.Name, "session-") {
		t.Fatalf("auto-generated name = %q, want prefix session-", wt.Name)
	}
	if wt.Branch != "buddy/"+wt.Name {
		t.Fatalf("Branch = %q, want buddy/%s", wt.Branch, wt.Name)
	}

	if err := Remove(ctx, repo, wt.Name, true); err != nil {
		t.Fatalf("Remove auto-named: %v", err)
	}
}

func TestWorktreeIncludeCopiesRegularFilesAndSkipsSymlinks(t *testing.T) {
	repo := initTestRepo(t)
	outsideDir := t.TempDir()
	secretFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET\n"), 0o600); err != nil {
		t.Fatalf("write secretFile: %v", err)
	}

	// Regular files to copy.
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("API_KEY=local\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "config"), 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "config", "app.local"), []byte("debug=true\n"), 0o644); err != nil {
		t.Fatalf("write config/app.local: %v", err)
	}
	// Symlink matching pattern that tries to escape the repo.
	if err := os.Symlink(secretFile, filepath.Join(repo, ".env.escape")); err != nil {
		t.Fatalf("symlink .env.escape: %v", err)
	}

	includeContent := strings.Join([]string{
		"# Local environment files",
		"",
		".env",
		".env.*",
		"config/*.local",
		"../secret.txt",
		"/etc/passwd",
		".git/config",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(repo, ".worktreeinclude"), []byte(includeContent), 0o644); err != nil {
		t.Fatalf("write .worktreeinclude: %v", err)
	}

	wt, err := Create(context.Background(), repo, "with-include")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	wantIncluded := []string{".env", "config/app.local"}
	if !slices.Equal(wt.IncludedFiles, wantIncluded) {
		t.Fatalf("IncludedFiles = %v, want %v", wt.IncludedFiles, wantIncluded)
	}

	envData, err := os.ReadFile(filepath.Join(wt.Path, ".env"))
	if err != nil {
		t.Fatalf("read copied .env: %v", err)
	}
	if string(envData) != "API_KEY=local\n" {
		t.Fatalf("copied .env = %q, want %q", string(envData), "API_KEY=local\n")
	}

	localData, err := os.ReadFile(filepath.Join(wt.Path, "config", "app.local"))
	if err != nil {
		t.Fatalf("read copied config/app.local: %v", err)
	}
	if string(localData) != "debug=true\n" {
		t.Fatalf("copied config/app.local = %q, want %q", string(localData), "debug=true\n")
	}

	if _, err := os.Lstat(filepath.Join(wt.Path, ".env.escape")); !os.IsNotExist(err) {
		t.Fatalf("expected symlink .env.escape to be skipped, lstat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "secret.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected ../secret.txt not copied, stat err = %v", err)
	}

	if err := Remove(context.Background(), repo, "with-include", true); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

func TestRejectsTraversalAndFlagNames(t *testing.T) {
	repo := initTestRepo(t)
	ctx := context.Background()

	for _, bad := range []string{"../evil", "--force", "-x", "a/b", "..", "."} {
		if _, err := Create(ctx, repo, bad); err == nil {
			t.Errorf("Create(%q) expected error, got nil", bad)
		}
		if err := Remove(ctx, repo, bad, false); err == nil {
			t.Errorf("Remove(%q) expected error, got nil", bad)
		}
	}
}
