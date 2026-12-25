package checkpoint

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func runUserGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return string(out)
}

func mustWriteFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func mustReadFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

func TestCaptureDiffRestore_NonGitWorkspace(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	ws := t.TempDir()

	mustWriteFile(t, filepath.Join(ws, "keep.txt"), "keep-v1\n")
	mustWriteFile(t, filepath.Join(ws, "mod.txt"), "mod-v1\n")
	mustWriteFile(t, filepath.Join(ws, "del.txt"), "del-v1\n")
	mustWriteFile(t, filepath.Join(ws, "-dash.txt"), "dash-v1\n")
	mustWriteFile(t, filepath.Join(ws, "dir with spaces", "café.txt"), "cafe-v1\n")

	mgr := NewManager(stateDir)

	tree1, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 1: %v", err)
	}

	// Verify shadow repo lives under <stateDir>/snapshots/<16 hex>.
	shadowDir, err := mgr.ShadowDir(ws)
	if err != nil {
		t.Fatalf("ShadowDir: %v", err)
	}
	if !strings.HasPrefix(shadowDir, filepath.Join(stateDir, "snapshots")+string(filepath.Separator)) {
		t.Fatalf("unexpected shadowDir: %s", shadowDir)
	}
	if len(filepath.Base(shadowDir)) != 16 {
		t.Fatalf("expected 16-char hash dir, got %q", filepath.Base(shadowDir))
	}
	if _, err := os.Stat(filepath.Join(ws, ".git")); !os.IsNotExist(err) {
		t.Fatalf("workspace should not have a .git directory")
	}

	// Mutate workspace: modify, delete, add nested.
	mustWriteFile(t, filepath.Join(ws, "mod.txt"), "mod-v2\n")
	mustWriteFile(t, filepath.Join(ws, "-dash.txt"), "dash-v2\n")
	mustWriteFile(t, filepath.Join(ws, "dir with spaces", "café.txt"), "cafe-v2\n")
	if err := os.Remove(filepath.Join(ws, "del.txt")); err != nil {
		t.Fatalf("remove del.txt: %v", err)
	}
	mustWriteFile(t, filepath.Join(ws, "added", "nested", "new.txt"), "brand-new\n")

	tree2, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 2: %v", err)
	}
	if tree1 == tree2 {
		t.Fatalf("expected different tree hashes after mutations")
	}

	changes, err := mgr.DiffFiles(ctx, ws, tree1, tree2)
	if err != nil {
		t.Fatalf("DiffFiles: %v", err)
	}
	want := map[string]ChangeStatus{
		"-dash.txt":                ChangeModified,
		"added/nested/new.txt":     ChangeAdded,
		"del.txt":                  ChangeDeleted,
		"dir with spaces/café.txt": ChangeModified,
		"mod.txt":                  ChangeModified,
	}
	if len(changes) != len(want) {
		t.Fatalf("DiffFiles got %+v, want %+v", changes, want)
	}
	for _, ch := range changes {
		if want[ch.Path] != ch.Status {
			t.Fatalf("unexpected change %+v, want status %q", ch, want[ch.Path])
		}
	}

	reverted, err := mgr.Restore(ctx, ws, tree1, tree2)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(reverted) != len(want) {
		t.Fatalf("Restore returned %d changes, want %d", len(reverted), len(want))
	}

	// Verify restored state.
	if got := mustReadFile(t, filepath.Join(ws, "keep.txt")); got != "keep-v1\n" {
		t.Fatalf("keep.txt = %q", got)
	}
	if got := mustReadFile(t, filepath.Join(ws, "mod.txt")); got != "mod-v1\n" {
		t.Fatalf("mod.txt = %q", got)
	}
	if got := mustReadFile(t, filepath.Join(ws, "del.txt")); got != "del-v1\n" {
		t.Fatalf("del.txt = %q", got)
	}
	if got := mustReadFile(t, filepath.Join(ws, "-dash.txt")); got != "dash-v1\n" {
		t.Fatalf("-dash.txt = %q", got)
	}
	if got := mustReadFile(t, filepath.Join(ws, "dir with spaces", "café.txt")); got != "cafe-v1\n" {
		t.Fatalf("café.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "added", "nested", "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("added file should have been removed")
	}
	if _, err := os.Stat(filepath.Join(ws, "added")); !os.IsNotExist(err) {
		t.Fatalf("empty added parent dir should have been pruned")
	}

	// Re-capturing after restore should match tree1 exactly.
	tree3, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 3: %v", err)
	}
	if tree3 != tree1 {
		t.Fatalf("post-restore tree %s != original tree %s", tree3, tree1)
	}
}

func TestCaptureRestore_ExistingGitRepoUntouched(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	ws := t.TempDir()

	runUserGit(t, ws, "init")
	mustWriteFile(t, filepath.Join(ws, "committed.txt"), "v1\n")
	mustWriteFile(t, filepath.Join(ws, "staged.txt"), "staged-v1\n")
	runUserGit(t, ws, "add", "committed.txt", "staged.txt")
	runUserGit(t, ws, "commit", "-m", "initial")

	// Create staged change, unstaged change, and untracked file in user's repo.
	mustWriteFile(t, filepath.Join(ws, "staged.txt"), "staged-v2\n")
	runUserGit(t, ws, "add", "staged.txt")
	mustWriteFile(t, filepath.Join(ws, "committed.txt"), "v1-unstaged\n")
	mustWriteFile(t, filepath.Join(ws, "untracked.txt"), "untracked-v1\n")

	headBefore := mustReadFile(t, filepath.Join(ws, ".git", "HEAD"))
	indexBefore, err := os.ReadFile(filepath.Join(ws, ".git", "index"))
	if err != nil {
		t.Fatalf("read user .git/index: %v", err)
	}
	statusBefore := runUserGit(t, ws, "status", "--porcelain")

	mgr := NewManager(stateDir)
	tree1, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 1: %v", err)
	}

	// Simulate edits on top of user's working tree.
	mustWriteFile(t, filepath.Join(ws, "committed.txt"), "v1-agent-edit\n")
	mustWriteFile(t, filepath.Join(ws, "agent-added.txt"), "temp\n")
	if err := os.Remove(filepath.Join(ws, "untracked.txt")); err != nil {
		t.Fatalf("remove untracked.txt: %v", err)
	}

	tree2, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 2: %v", err)
	}

	if _, err := mgr.Restore(ctx, ws, tree1, tree2); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	headAfter := mustReadFile(t, filepath.Join(ws, ".git", "HEAD"))
	indexAfter, err := os.ReadFile(filepath.Join(ws, ".git", "index"))
	if err != nil {
		t.Fatalf("read user .git/index after: %v", err)
	}
	statusAfter := runUserGit(t, ws, "status", "--porcelain")

	if headBefore != headAfter {
		t.Fatalf("user .git/HEAD changed: %q -> %q", headBefore, headAfter)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Fatalf("user .git/index was modified by shadow-git operations")
	}
	if statusBefore != statusAfter {
		t.Fatalf("user git status changed:\nbefore:\n%s\nafter:\n%s", statusBefore, statusAfter)
	}
	if got := mustReadFile(t, filepath.Join(ws, "untracked.txt")); got != "untracked-v1\n" {
		t.Fatalf("untracked.txt not restored: %q", got)
	}
}

func TestCaptureRestore_BashStyleEdits(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	ws := t.TempDir()

	mustWriteFile(t, filepath.Join(ws, "app.go"), "package app\n// original\n")
	mustWriteFile(t, filepath.Join(ws, "obsolete.txt"), "delete me via bash\n")

	mgr := NewManager(stateDir)
	beforeTree, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture before: %v", err)
	}

	// Perform bash-style create, modify, delete.
	cmd := exec.Command("sh", "-c", `
		set -e
		mkdir -p gen/sub
		printf 'generated\n' > gen/sub/out.txt
		printf 'package app\n// modified by bash\n' > app.go
		rm obsolete.txt
	`)
	cmd.Dir = ws
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bash script failed: %v\n%s", err, string(out))
	}

	// Restore with empty currentTree (forces automatic current snapshot).
	changes, err := mgr.Restore(ctx, ws, beforeTree, "")
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(changes) != 3 {
		t.Fatalf("expected 3 reverted changes, got %+v", changes)
	}

	if got := mustReadFile(t, filepath.Join(ws, "app.go")); got != "package app\n// original\n" {
		t.Fatalf("app.go = %q", got)
	}
	if got := mustReadFile(t, filepath.Join(ws, "obsolete.txt")); got != "delete me via bash\n" {
		t.Fatalf("obsolete.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "gen")); !os.IsNotExist(err) {
		t.Fatalf("gen/ should have been removed after bash revert")
	}
}

func TestRestore_PreservesUntouchedMtimeAndNestedGitRepos(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	ws := t.TempDir()

	untouched := filepath.Join(ws, "untouched.txt")
	mustWriteFile(t, untouched, "do not touch\n")
	past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(untouched, past, past); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	untouchedInfoBefore, err := os.Stat(untouched)
	if err != nil {
		t.Fatalf("stat untouched: %v", err)
	}

	mustWriteFile(t, filepath.Join(ws, "changed.txt"), "v1\n")

	// Create a nested git repository inside workspace.
	nestedDir := filepath.Join(ws, "deps", "subrepo")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	runUserGit(t, nestedDir, "init")
	mustWriteFile(t, filepath.Join(nestedDir, "lib.txt"), "nested-v1\n")
	runUserGit(t, nestedDir, "add", "lib.txt")
	runUserGit(t, nestedDir, "commit", "-m", "nested init")

	mgr := NewManager(stateDir)
	tree1, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 1: %v", err)
	}

	// Mutate parent workspace AND mutate/commit inside nested repo.
	mustWriteFile(t, filepath.Join(ws, "changed.txt"), "v2\n")
	mustWriteFile(t, filepath.Join(nestedDir, "lib.txt"), "nested-v2\n")
	runUserGit(t, nestedDir, "add", "lib.txt")
	runUserGit(t, nestedDir, "commit", "-m", "nested v2")
	nestedHeadAfterCommit := runUserGit(t, nestedDir, "rev-parse", "HEAD")

	tree2, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 2: %v", err)
	}

	changes, err := mgr.DiffFiles(ctx, ws, tree1, tree2)
	if err != nil {
		t.Fatalf("DiffFiles: %v", err)
	}
	if len(changes) != 1 || changes[0].Path != "changed.txt" || changes[0].Status != ChangeModified {
		t.Fatalf("expected only changed.txt in diff (nested repo excluded), got %+v", changes)
	}

	if _, err := mgr.Restore(ctx, ws, tree1, tree2); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	// Untouched file mtime must be strictly preserved.
	untouchedInfoAfter, err := os.Stat(untouched)
	if err != nil {
		t.Fatalf("stat untouched after: %v", err)
	}
	if !untouchedInfoAfter.ModTime().Equal(untouchedInfoBefore.ModTime()) {
		t.Fatalf("untouched mtime changed: before=%v after=%v",
			untouchedInfoBefore.ModTime(), untouchedInfoAfter.ModTime())
	}

	// Parent file reverted, nested repo completely untouched.
	if got := mustReadFile(t, filepath.Join(ws, "changed.txt")); got != "v1\n" {
		t.Fatalf("changed.txt = %q, want v1", got)
	}
	if got := mustReadFile(t, filepath.Join(nestedDir, "lib.txt")); got != "nested-v2\n" {
		t.Fatalf("nested repo file was clobbered: got %q, want nested-v2", got)
	}
	if got := runUserGit(t, nestedDir, "rev-parse", "HEAD"); got != nestedHeadAfterCommit {
		t.Fatalf("nested repo HEAD was clobbered: got %q, want %q", got, nestedHeadAfterCommit)
	}
}

func TestRestore_FileDirTransitions(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	ws := t.TempDir()

	mustWriteFile(t, filepath.Join(ws, "flip"), "i am a file\n")
	mustWriteFile(t, filepath.Join(ws, "dirflip", "inner.txt"), "inside dir\n")

	mgr := NewManager(stateDir)
	tree1, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 1: %v", err)
	}

	// Replace file "flip" with directory "flip/child.txt", and dir "dirflip" with file "dirflip".
	if err := os.Remove(filepath.Join(ws, "flip")); err != nil {
		t.Fatalf("remove flip: %v", err)
	}
	mustWriteFile(t, filepath.Join(ws, "flip", "child.txt"), "now a dir\n")

	if err := os.RemoveAll(filepath.Join(ws, "dirflip")); err != nil {
		t.Fatalf("remove dirflip: %v", err)
	}
	mustWriteFile(t, filepath.Join(ws, "dirflip"), "now a file\n")

	tree2, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 2: %v", err)
	}

	if _, err := mgr.Restore(ctx, ws, tree1, tree2); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	if got := mustReadFile(t, filepath.Join(ws, "flip")); got != "i am a file\n" {
		t.Fatalf("flip = %q", got)
	}
	if got := mustReadFile(t, filepath.Join(ws, "dirflip", "inner.txt")); got != "inside dir\n" {
		t.Fatalf("dirflip/inner.txt = %q", got)
	}
}

func TestSecurity_InvalidHashesAndSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	ws := t.TempDir()
	outside := t.TempDir()

	mustWriteFile(t, filepath.Join(ws, "sub", "target.txt"), "safe-v1\n")
	outsideFile := filepath.Join(outside, "target.txt")
	mustWriteFile(t, outsideFile, "outside-secret\n")

	mgr := NewManager(stateDir)
	tree1, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 1: %v", err)
	}

	// Reject flag/revision injection in tree hashes.
	for _, bad := range []string{"", "--exec=id", "HEAD", "../foo", strings.Repeat("z", 40)} {
		if _, err := mgr.DiffFiles(ctx, ws, bad, tree1); err == nil {
			t.Fatalf("DiffFiles accepted bad fromTree %q", bad)
		}
		if _, err := mgr.Restore(ctx, ws, bad, tree1); err == nil {
			t.Fatalf("Restore accepted bad targetTree %q", bad)
		}
		if err := mgr.SaveCheckpoint(Checkpoint{TreeHash: bad}); err == nil {
			t.Fatalf("SaveCheckpoint accepted bad TreeHash %q", bad)
		}
	}

	// Modify sub/target.txt and capture tree2.
	mustWriteFile(t, filepath.Join(ws, "sub", "target.txt"), "safe-v2\n")
	tree2, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 2: %v", err)
	}

	// Now replace ws/sub with a symlink pointing outside ws BEFORE Restore.
	if err := os.RemoveAll(filepath.Join(ws, "sub")); err != nil {
		t.Fatalf("remove sub: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "sub")); err != nil {
		t.Fatalf("symlink sub -> outside: %v", err)
	}

	if _, err := mgr.Restore(ctx, ws, tree1, tree2); err == nil {
		t.Fatalf("Restore should have refused to checkout through symlink parent")
	}
	if got := mustReadFile(t, outsideFile); got != "outside-secret\n" {
		t.Fatalf("outside file was modified: %q", got)
	}
}

func TestRestore_LiteralPathspecsWithGlobChars(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	ws := t.TempDir()

	globFile := filepath.Join(ws, "foo[1].txt")
	sibling := filepath.Join(ws, "foo1.txt")
	starFile := filepath.Join(ws, "a*b.txt")
	starSibling := filepath.Join(ws, "axb.txt")

	mustWriteFile(t, globFile, "glob-v1\n")
	mustWriteFile(t, sibling, "sibling-v1\n")
	mustWriteFile(t, starFile, "star-v1\n")
	mustWriteFile(t, starSibling, "starsib-v1\n")

	past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	for _, p := range []string{sibling, starSibling} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
	}
	sibInfoBefore, err := os.Stat(sibling)
	if err != nil {
		t.Fatalf("stat sibling: %v", err)
	}
	starSibInfoBefore, err := os.Stat(starSibling)
	if err != nil {
		t.Fatalf("stat starSibling: %v", err)
	}

	mgr := NewManager(stateDir)
	tree1, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 1: %v", err)
	}

	// Modify only the literal glob-char filenames; leave glob-matching siblings untouched.
	mustWriteFile(t, globFile, "glob-v2\n")
	mustWriteFile(t, starFile, "star-v2\n")

	tree2, err := mgr.Capture(ctx, ws)
	if err != nil {
		t.Fatalf("Capture 2: %v", err)
	}

	if _, err := mgr.Restore(ctx, ws, tree1, tree2); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	if got := mustReadFile(t, globFile); got != "glob-v1\n" {
		t.Fatalf("foo[1].txt = %q, want glob-v1", got)
	}
	if got := mustReadFile(t, starFile); got != "star-v1\n" {
		t.Fatalf("a*b.txt = %q, want star-v1", got)
	}

	// Sibling files that would match foo[1].txt or a*b.txt as globs must keep their mtimes.
	sibInfoAfter, err := os.Stat(sibling)
	if err != nil {
		t.Fatalf("stat sibling after: %v", err)
	}
	if !sibInfoAfter.ModTime().Equal(sibInfoBefore.ModTime()) {
		t.Fatalf("foo1.txt mtime was clobbered by glob pathspec: before=%v after=%v",
			sibInfoBefore.ModTime(), sibInfoAfter.ModTime())
	}
	starSibInfoAfter, err := os.Stat(starSibling)
	if err != nil {
		t.Fatalf("stat starSibling after: %v", err)
	}
	if !starSibInfoAfter.ModTime().Equal(starSibInfoBefore.ModTime()) {
		t.Fatalf("axb.txt mtime was clobbered by glob pathspec: before=%v after=%v",
			starSibInfoBefore.ModTime(), starSibInfoAfter.ModTime())
	}
}

func TestCheckpointStore_RingPersistenceAndPrune(t *testing.T) {
	stateDir := t.TempDir()
	mgr := NewManager(stateDir)

	baseTime := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= MaxCheckpoints+25; i++ {
		hash := fmt.Sprintf("%040x", i)
		err := mgr.SaveCheckpoint(Checkpoint{
			ID:             fmt.Sprintf("cp-%03d", i),
			ConversationID: "conv-1",
			TurnID:         fmt.Sprintf("turn-%d", i),
			Step:           i,
			PromptPreview:  fmt.Sprintf("prompt %d", i),
			TreeHash:       hash,
			CreatedAt:      baseTime.Add(time.Duration(i) * time.Second),
		})
		if err != nil {
			t.Fatalf("SaveCheckpoint %d: %v", i, err)
		}
	}

	// Also save a checkpoint in a second conversation.
	if err := mgr.SaveCheckpoint(Checkpoint{
		ID:             "cp-other",
		ConversationID: "conv-2",
		TurnID:         "turn-1",
		Step:           1,
		PromptPreview:  "other",
		TreeHash:       strings.Repeat("a", 40),
		CreatedAt:      baseTime,
	}); err != nil {
		t.Fatalf("SaveCheckpoint conv-2: %v", err)
	}

	list, err := mgr.ListCheckpoints("conv-1")
	if err != nil {
		t.Fatalf("ListCheckpoints conv-1: %v", err)
	}
	if len(list) != MaxCheckpoints {
		t.Fatalf("len(list) = %d, want %d", len(list), MaxCheckpoints)
	}
	if list[0].ID != "cp-026" || list[len(list)-1].ID != "cp-125" {
		t.Fatalf("ring range = [%s .. %s], want [cp-026 .. cp-125]", list[0].ID, list[len(list)-1].ID)
	}

	// Verify persistence by loading from a fresh Manager instance.
	mgr2 := NewManager(stateDir)
	reloaded, err := mgr2.ListCheckpoints("conv-1")
	if err != nil {
		t.Fatalf("reloaded ListCheckpoints: %v", err)
	}
	if len(reloaded) != MaxCheckpoints || reloaded[0].ID != "cp-026" {
		t.Fatalf("reloaded mismatch: len=%d first=%+v", len(reloaded), reloaded[0])
	}

	cp, ok, err := mgr2.GetCheckpoint("conv-1", "cp-125")
	if err != nil || !ok || cp.Step != 125 {
		t.Fatalf("GetCheckpoint = (%+v, %v, %v)", cp, ok, err)
	}

	all, err := mgr2.ListCheckpoints("")
	if err != nil {
		t.Fatalf("ListCheckpoints all: %v", err)
	}
	if len(all) != MaxCheckpoints+1 {
		t.Fatalf("len(all) = %d, want %d", len(all), MaxCheckpoints+1)
	}

	pruned, err := mgr2.PruneCheckpoints("conv-1", 10)
	if err != nil {
		t.Fatalf("PruneCheckpoints: %v", err)
	}
	if pruned != MaxCheckpoints-10 {
		t.Fatalf("pruned = %d, want %d", pruned, MaxCheckpoints-10)
	}
	afterPrune, err := mgr2.ListCheckpoints("conv-1")
	if err != nil {
		t.Fatalf("ListCheckpoints after prune: %v", err)
	}
	if len(afterPrune) != 10 || afterPrune[0].ID != "cp-116" || afterPrune[9].ID != "cp-125" {
		t.Fatalf("afterPrune = %+v", afterPrune)
	}

	// conv-2 should remain intact.
	conv2, err := mgr2.ListCheckpoints("conv-2")
	if err != nil || len(conv2) != 1 {
		t.Fatalf("conv-2 after conv-1 prune: %+v, err=%v", conv2, err)
	}
}

func TestConcurrency_RaceSafety(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	ws := t.TempDir()
	mustWriteFile(t, filepath.Join(ws, "shared.txt"), "initial\n")

	mgr := NewManager(stateDir)

	var wg sync.WaitGroup
	errCh := make(chan error, 32)

	for i := 0; i < 8; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			tree, err := mgr.Capture(ctx, ws)
			if err != nil {
				errCh <- fmt.Errorf("capture %d: %w", i, err)
				return
			}
			if err := mgr.SaveCheckpoint(Checkpoint{
				ConversationID: "race-conv",
				Step:           i,
				TreeHash:       tree,
			}); err != nil {
				errCh <- fmt.Errorf("save %d: %w", i, err)
				return
			}
			if _, err := mgr.ListCheckpoints("race-conv"); err != nil {
				errCh <- fmt.Errorf("list %d: %w", i, err)
				return
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
