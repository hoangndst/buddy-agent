// Package checkpoint implements an isolated shadow-Git checkpoint and targeted
// per-file rewind engine. Each workspace gets its own bare shadow Git directory
// under <stateDir>/snapshots/<sha256(absWorkspace)[:16]>, invoked exclusively
// via GIT_DIR and GIT_WORK_TREE so the user's own .git directory, index, and
// HEAD are never modified.
package checkpoint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/execenv"
)

const (
	// DefaultGitTimeout bounds each shadow-git subprocess invocation.
	DefaultGitTimeout = 30 * time.Second

	checkoutBatchSize = 256
)

// ChangeStatus describes how a file changed between two tree snapshots.
type ChangeStatus string

const (
	ChangeAdded    ChangeStatus = "added"
	ChangeModified ChangeStatus = "modified"
	ChangeDeleted  ChangeStatus = "deleted"
)

// FileChange represents a single relative path difference between two trees.
type FileChange struct {
	Path   string       `json:"path"`
	Status ChangeStatus `json:"status"`
}

// Manager manages per-workspace shadow-Git snapshots and checkpoint metadata.
type Manager struct {
	stateDir   string
	gitTimeout time.Duration

	wsMu    sync.Mutex
	wsLocks map[string]*sync.Mutex

	metaMu      sync.Mutex
	metaLoaded  bool
	nextID      uint64
	checkpoints map[string][]Checkpoint
}

// NewManager creates a checkpoint Manager rooted at stateDir.
func NewManager(stateDir string) *Manager {
	return &Manager{
		stateDir:    strings.TrimSpace(stateDir),
		gitTimeout:  DefaultGitTimeout,
		wsLocks:     make(map[string]*sync.Mutex),
		checkpoints: make(map[string][]Checkpoint),
	}
}

// ShadowDir returns the isolated bare shadow-Git directory path for workspace.
func (m *Manager) ShadowDir(workspace string) (string, error) {
	if m == nil || m.stateDir == "" {
		return "", errors.New("checkpoint: stateDir is required")
	}
	absWS, err := canonicalWorkspace(workspace)
	if err != nil {
		return "", err
	}
	return m.shadowDirForCanonical(absWS), nil
}

func (m *Manager) shadowDirForCanonical(absWS string) string {
	sum := sha256.Sum256([]byte(absWS))
	key := hex.EncodeToString(sum[:])[:16]
	return filepath.Join(m.stateDir, "snapshots", key)
}

func (m *Manager) lockWorkspace(absWS string) func() {
	m.wsMu.Lock()
	mu, ok := m.wsLocks[absWS]
	if !ok {
		mu = &sync.Mutex{}
		m.wsLocks[absWS] = mu
	}
	m.wsMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// Capture snapshots the current state of workspace into its isolated shadow-Git
// repository and returns the resulting Git tree hash.
func (m *Manager) Capture(ctx context.Context, workspace string) (string, error) {
	if m == nil || m.stateDir == "" {
		return "", errors.New("checkpoint: stateDir is required")
	}
	absWS, err := canonicalWorkspace(workspace)
	if err != nil {
		return "", err
	}

	unlock := m.lockWorkspace(absWS)
	defer unlock()

	shadowDir, err := m.ensureShadowRepo(ctx, absWS)
	if err != nil {
		return "", err
	}

	if err := m.refreshExcludes(ctx, shadowDir, absWS); err != nil {
		return "", err
	}

	if _, err := m.runGit(ctx, shadowDir, absWS, "add", "-A"); err != nil {
		return "", fmt.Errorf("checkpoint: git add -A: %w", err)
	}

	out, err := m.runGit(ctx, shadowDir, absWS, "write-tree")
	if err != nil {
		return "", fmt.Errorf("checkpoint: git write-tree: %w", err)
	}

	treeHash := strings.TrimSpace(string(out))
	if err := validateTreeHash(treeHash); err != nil {
		return "", fmt.Errorf("checkpoint: invalid tree hash %q: %w", treeHash, err)
	}
	return treeHash, nil
}

// DiffFiles returns the sorted added, modified, and deleted relative paths
// between fromTree and toTree in workspace's shadow repository.
func (m *Manager) DiffFiles(ctx context.Context, workspace, fromTree, toTree string) ([]FileChange, error) {
	if m == nil || m.stateDir == "" {
		return nil, errors.New("checkpoint: stateDir is required")
	}
	if err := validateTreeHash(fromTree); err != nil {
		return nil, fmt.Errorf("checkpoint: invalid fromTree: %w", err)
	}
	if err := validateTreeHash(toTree); err != nil {
		return nil, fmt.Errorf("checkpoint: invalid toTree: %w", err)
	}

	absWS, err := canonicalWorkspace(workspace)
	if err != nil {
		return nil, err
	}

	unlock := m.lockWorkspace(absWS)
	defer unlock()

	shadowDir := m.shadowDirForCanonical(absWS)
	return m.diffFilesLocked(ctx, shadowDir, absWS, fromTree, toTree)
}

func (m *Manager) diffFilesLocked(ctx context.Context, shadowDir, absWS, fromTree, toTree string) ([]FileChange, error) {
	if fromTree == toTree {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(shadowDir, "HEAD")); err != nil {
		return nil, fmt.Errorf("checkpoint: shadow repo not initialized: %w", err)
	}

	out, err := m.runGit(ctx, shadowDir, absWS,
		"diff-tree", "-r", "--no-renames", "--name-status", "-z",
		fromTree, toTree,
	)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: git diff-tree: %w", err)
	}
	return parseDiffTreeZ(out)
}

// Restore performs a targeted per-file restore of workspace from currentTree
// back to targetTree. Only files that changed between targetTree and
// currentTree are touched:
//   - Files added since targetTree are removed (along with newly emptied dirs).
//   - Files modified or deleted since targetTree are checked out from targetTree.
//   - Untouched files are never modified, preserving their mtimes.
//   - All path operations are confined strictly within workspace.
//
// If currentTree is empty, Restore captures the workspace's current tree first.
// The returned FileChange slice describes the diff from targetTree to
// currentTree that was reverted.
func (m *Manager) Restore(ctx context.Context, workspace, targetTree, currentTree string) ([]FileChange, error) {
	if m == nil || m.stateDir == "" {
		return nil, errors.New("checkpoint: stateDir is required")
	}
	if err := validateTreeHash(targetTree); err != nil {
		return nil, fmt.Errorf("checkpoint: invalid targetTree: %w", err)
	}
	if currentTree != "" {
		if err := validateTreeHash(currentTree); err != nil {
			return nil, fmt.Errorf("checkpoint: invalid currentTree: %w", err)
		}
	}

	absWS, err := canonicalWorkspace(workspace)
	if err != nil {
		return nil, err
	}

	unlock := m.lockWorkspace(absWS)
	defer unlock()

	shadowDir := m.shadowDirForCanonical(absWS)
	if _, err := os.Stat(filepath.Join(shadowDir, "HEAD")); err != nil {
		return nil, fmt.Errorf("checkpoint: shadow repo not initialized: %w", err)
	}

	if currentTree == "" {
		if err := m.refreshExcludes(ctx, shadowDir, absWS); err != nil {
			return nil, err
		}
		if _, err := m.runGit(ctx, shadowDir, absWS, "add", "-A"); err != nil {
			return nil, fmt.Errorf("checkpoint: git add -A: %w", err)
		}
		out, err := m.runGit(ctx, shadowDir, absWS, "write-tree")
		if err != nil {
			return nil, fmt.Errorf("checkpoint: git write-tree: %w", err)
		}
		currentTree = strings.TrimSpace(string(out))
		if err := validateTreeHash(currentTree); err != nil {
			return nil, fmt.Errorf("checkpoint: invalid currentTree: %w", err)
		}
	}

	changes, err := m.diffFilesLocked(ctx, shadowDir, absWS, targetTree, currentTree)
	if err != nil {
		return nil, err
	}
	if len(changes) == 0 {
		return nil, nil
	}

	// Validate every path before mutating the workspace.
	var toRemove []string
	var toCheckout []string
	for _, ch := range changes {
		if err := validateRelPath(ch.Path); err != nil {
			return nil, fmt.Errorf("checkpoint: unsafe path %q: %w", ch.Path, err)
		}
		switch ch.Status {
		case ChangeAdded:
			toRemove = append(toRemove, ch.Path)
		case ChangeModified, ChangeDeleted:
			toCheckout = append(toCheckout, ch.Path)
		default:
			return nil, fmt.Errorf("checkpoint: unsupported change status %q for %q", ch.Status, ch.Path)
		}
	}

	root, err := os.OpenRoot(absWS)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	// Step 1: Remove files added after targetTree (and clean up empty parent
	// directories) BEFORE checking out targetTree paths so file<->dir
	// transitions succeed cleanly.
	for _, rel := range toRemove {
		if err := removeConfinedFile(root, rel); err != nil {
			return nil, err
		}
	}
	for _, rel := range toRemove {
		pruneEmptyParents(root, rel)
	}

	// Step 2: Before git checkout writes anything, verify no parent directory
	// component is a symlink (preventing symlink traversal outside workspace)
	// and unlink any existing symlink at the target path itself.
	for _, rel := range toCheckout {
		if err := ensureSafeCheckoutTarget(root, rel); err != nil {
			return nil, err
		}
	}

	// Step 3: Targeted per-file checkout from targetTree in bounded batches.
	for i := 0; i < len(toCheckout); i += checkoutBatchSize {
		end := i + checkoutBatchSize
		if end > len(toCheckout) {
			end = len(toCheckout)
		}
		args := make([]string, 0, 3+(end-i))
		args = append(args, "checkout", targetTree, "--")
		args = append(args, toCheckout[i:end]...)
		if _, err := m.runGit(ctx, shadowDir, absWS, args...); err != nil {
			return nil, fmt.Errorf("checkpoint: git checkout: %w", err)
		}
	}

	return changes, nil
}

func (m *Manager) ensureShadowRepo(ctx context.Context, absWS string) (string, error) {
	shadowDir := m.shadowDirForCanonical(absWS)
	headPath := filepath.Join(shadowDir, "HEAD")
	if _, err := os.Stat(headPath); err == nil {
		return shadowDir, nil
	}

	if err := os.MkdirAll(filepath.Dir(shadowDir), 0o700); err != nil {
		return "", fmt.Errorf("checkpoint: create snapshots dir: %w", err)
	}

	// git init --bare must NOT receive GIT_WORK_TREE or GIT_DIR.
	if _, err := m.runGitInit(ctx, shadowDir); err != nil {
		return "", fmt.Errorf("checkpoint: git init --bare: %w", err)
	}

	excludesPath := filepath.Join(shadowDir, "excludes")
	if err := writeExcludesFile(excludesPath, nil); err != nil {
		return "", err
	}

	configs := [][2]string{
		{"core.excludesfile", excludesPath},
		{"core.autocrlf", "false"},
		{"core.quotepath", "false"},
		{"core.fsmonitor", "false"},
		{"core.hooksPath", os.DevNull},
		{"gc.auto", "0"},
		{"advice.addEmbeddedRepo", "false"},
	}
	for _, kv := range configs {
		if _, err := m.runGit(ctx, shadowDir, absWS, "config", kv[0], kv[1]); err != nil {
			return "", fmt.Errorf("checkpoint: git config %s: %w", kv[0], err)
		}
	}
	return shadowDir, nil
}

func (m *Manager) refreshExcludes(ctx context.Context, shadowDir, absWS string) error {
	nested, err := findNestedGitDirs(ctx, absWS)
	if err != nil {
		return err
	}
	excludesPath := filepath.Join(shadowDir, "excludes")
	if err := writeExcludesFile(excludesPath, nested); err != nil {
		return err
	}
	return nil
}

func writeExcludesFile(excludesPath string, nestedRepos []string) error {
	var b strings.Builder
	b.WriteString(".git/\n")
	b.WriteString(".git\n")
	for _, rel := range nestedRepos {
		b.WriteByte('/')
		b.WriteString(escapeGitIgnorePattern(rel))
		b.WriteString("/\n")
	}
	return atomicWriteFile(excludesPath, []byte(b.String()), 0o600)
}

func escapeGitIgnorePattern(rel string) string {
	var b strings.Builder
	b.Grow(len(rel))
	for i := 0; i < len(rel); i++ {
		c := rel[i]
		switch c {
		case '\\', '*', '?', '[', ']', '#', '!':
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

// findNestedGitDirs locates nested git repositories or worktrees (subdirectories
// containing a .git directory or file) without descending into .git directories
// or following symlinks.
func findNestedGitDirs(ctx context.Context, absWS string) ([]string, error) {
	var nested []string
	err := filepath.WalkDir(absWS, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			// Skip unreadable entries rather than failing the whole snapshot.
			return nil
		}
		if p == absWS {
			return nil
		}
		// Never follow symlinks.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if d.Name() == ".git" {
			return filepath.SkipDir
		}
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			rel, err := filepath.Rel(absWS, p)
			if err == nil && rel != "." && rel != "" {
				nested = append(nested, filepath.ToSlash(rel))
			}
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("checkpoint: scan nested git dirs: %w", err)
	}
	sort.Strings(nested)
	return nested, nil
}

func (m *Manager) commandContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := m.gitTimeout
	if timeout <= 0 {
		timeout = DefaultGitTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func (m *Manager) runGitInit(ctx context.Context, shadowDir string) ([]byte, error) {
	cmdCtx, cancel := m.commandContext(ctx)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "git", "init", "--bare", "--template=", shadowDir)
	cmd.Env = append(execenv.Filter(nil),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (m *Manager) runGit(ctx context.Context, shadowDir, absWS string, args ...string) ([]byte, error) {
	cmdCtx, cancel := m.commandContext(ctx)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "git", args...)
	cmd.Dir = absWS
	cmd.Env = append(execenv.Filter(nil),
		"GIT_DIR="+shadowDir,
		"GIT_WORK_TREE="+absWS,
		"GIT_INDEX_FILE="+filepath.Join(shadowDir, "index"),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_LFS_SKIP_SMUDGE=1",
		"GIT_LITERAL_PATHSPECS=1",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func canonicalWorkspace(workspace string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", errors.New("checkpoint: workspace is required")
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("checkpoint: resolve workspace: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("checkpoint: stat workspace: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("checkpoint: stat workspace: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("checkpoint: workspace %q is not a directory", workspace)
	}
	return filepath.Clean(resolved), nil
}

func validateTreeHash(hash string) error {
	if len(hash) != 40 && len(hash) != 64 {
		return fmt.Errorf("expected 40 or 64 hex chars, got %d", len(hash))
	}
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return fmt.Errorf("invalid hex character %q", c)
		}
	}
	return nil
}

func validateRelPath(rel string) error {
	if rel == "" {
		return errors.New("empty path")
	}
	if strings.ContainsRune(rel, 0) {
		return errors.New("contains NUL byte")
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || filepath.IsAbs(rel) {
		return errors.New("path must be relative")
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return errors.New("path escapes workspace")
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." || seg == ".git" {
			return fmt.Errorf("forbidden path segment %q", seg)
		}
	}
	return nil
}

func parseDiffTreeZ(raw []byte) ([]FileChange, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	parts := bytes.Split(raw, []byte{0})
	// Trailing NUL produces an empty final element.
	if len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
		parts = parts[:len(parts)-1]
	}
	if len(parts)%2 != 0 {
		return nil, fmt.Errorf("checkpoint: malformed git diff-tree -z output (%d tokens)", len(parts))
	}

	changes := make([]FileChange, 0, len(parts)/2)
	for i := 0; i < len(parts); i += 2 {
		code := string(parts[i])
		filePath := string(parts[i+1])
		if err := validateRelPath(filePath); err != nil {
			return nil, fmt.Errorf("checkpoint: invalid diff path %q: %w", filePath, err)
		}
		var status ChangeStatus
		switch code {
		case "A":
			status = ChangeAdded
		case "M", "T":
			status = ChangeModified
		case "D":
			status = ChangeDeleted
		default:
			return nil, fmt.Errorf("checkpoint: unexpected diff status %q for %q", code, filePath)
		}
		changes = append(changes, FileChange{
			Path:   filePath,
			Status: status,
		})
	}
	sort.Slice(changes, func(i, j int) bool {
		return changes[i].Path < changes[j].Path
	})
	return changes, nil
}

func removeConfinedFile(root *os.Root, relSlash string) error {
	relOS := filepath.FromSlash(relSlash)
	info, err := root.Lstat(relOS)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("checkpoint: lstat %q: %w", relSlash, err)
	}
	if info.IsDir() {
		// Safety: never recursively delete a directory that wasn't a plain file.
		// Empty directories are pruned separately by pruneEmptyParents.
		if err := root.Remove(relOS); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("checkpoint: remove dir %q: %w", relSlash, err)
		}
		return nil
	}
	if err := root.Remove(relOS); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("checkpoint: remove %q: %w", relSlash, err)
	}
	return nil
}

func pruneEmptyParents(root *os.Root, relSlash string) {
	dir := path.Dir(relSlash)
	for dir != "." && dir != "/" && dir != "" {
		if err := validateRelPath(dir); err != nil {
			return
		}
		if err := root.Remove(filepath.FromSlash(dir)); err != nil {
			return
		}
		dir = path.Dir(dir)
	}
}

func ensureSafeCheckoutTarget(root *os.Root, relSlash string) error {
	// Check every existing parent directory component is a real directory, not a symlink.
	parts := strings.Split(relSlash, "/")
	for i := 1; i < len(parts); i++ {
		parent := filepath.FromSlash(strings.Join(parts[:i], "/"))
		info, err := root.Lstat(parent)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return fmt.Errorf("checkpoint: lstat parent %q: %w", parent, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("checkpoint: refusing to checkout through symlink parent %q", parent)
		}
		if !info.IsDir() {
			return fmt.Errorf("checkpoint: parent %q is not a directory", parent)
		}
	}

	// If the target path itself currently exists as a symlink, remove it first
	// so git checkout cannot possibly write through a symlink.
	relOS := filepath.FromSlash(relSlash)
	if info, err := root.Lstat(relOS); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if err := root.Remove(relOS); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("checkpoint: remove symlink %q: %w", relSlash, err)
			}
		}
	}
	return nil
}

func atomicWriteFile(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("checkpoint: mkdir %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("checkpoint: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("checkpoint: write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("checkpoint: chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("checkpoint: close temp file: %w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("checkpoint: rename temp file: %w", err)
	}
	cleanup = false
	return nil
}
