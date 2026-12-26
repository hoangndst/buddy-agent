// Package worktree provides Git worktree isolation for Buddy sessions under
// .buddy/worktrees/<name>, with safe .worktreeinclude file propagation.
package worktree

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hoangndst/buddy-agent/internal/execenv"
)

const (
	// DefaultGitTimeout bounds each git subprocess invocation.
	DefaultGitTimeout = 30 * time.Second

	worktreesSubdir = ".buddy/worktrees"
	branchPrefix    = "buddy/"
	includeFilename = ".worktreeinclude"
	maxNameLen      = 64
	maxIncludeBytes = 1 << 20 // 1 MiB
)

// Worktree describes a Buddy-managed git worktree.
type Worktree struct {
	Name          string   `json:"name"`
	Branch        string   `json:"branch"`
	Path          string   `json:"path"`
	RepoRoot      string   `json:"repo_root"`
	IncludedFiles []string `json:"included_files,omitempty"`
}

// SanitizeName validates a worktree name.
//
// Valid names contain only ASCII letters, digits, '-', and '_', do not start
// with '-', are not empty, '.', or '..', contain no path separators, and are at
// most 64 characters long.
func SanitizeName(name string) (string, error) {
	if name == "" {
		return "", errors.New("worktree: name must not be empty")
	}
	if len(name) > maxNameLen {
		return "", fmt.Errorf("worktree: name exceeds maximum length of %d characters", maxNameLen)
	}
	if name == "." || name == ".." {
		return "", fmt.Errorf("worktree: invalid name %q", name)
	}
	if strings.HasPrefix(name, "-") {
		return "", fmt.Errorf("worktree: name %q must not start with '-'", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '-' && c != '_' {
			return "", fmt.Errorf("worktree: invalid character %q in name %q (allowed: alphanumeric, '-', '_')", c, name)
		}
	}
	return name, nil
}

// generateName returns a timestamped default worktree name.
func generateName() string {
	return "session-" + time.Now().Format("20060102-150405")
}

// Create creates a new isolated git worktree at <repoRoot>/.buddy/worktrees/<name>
// on a new branch buddy/<name> based on HEAD, and copies regular files matching
// <repoRoot>/.worktreeinclude (if present) into the new worktree.
//
// If name is empty, a timestamped name such as session-20261225-132400 is used.
func Create(ctx context.Context, repoRoot, name string) (*Worktree, error) {
	if name == "" {
		name = generateName()
	}
	safeName, err := SanitizeName(name)
	if err != nil {
		return nil, err
	}

	topLevel, err := resolveRepoRoot(ctx, repoRoot)
	if err != nil {
		return nil, err
	}

	wtBase := filepath.Join(topLevel, filepath.FromSlash(worktreesSubdir))
	wtPath := filepath.Join(wtBase, safeName)
	if !isDirectChild(wtBase, wtPath) {
		return nil, fmt.Errorf("worktree: resolved path %q escapes %q", wtPath, wtBase)
	}

	if err := os.MkdirAll(wtBase, 0o755); err != nil {
		return nil, fmt.Errorf("worktree: create base dir: %w", err)
	}

	branch := branchPrefix + safeName
	if _, err := runGit(ctx, topLevel, "worktree", "add", "-b", branch, "--", wtPath, "HEAD"); err != nil {
		return nil, fmt.Errorf("worktree: create %q: %w", safeName, err)
	}

	included, err := copyIncludedFiles(topLevel, wtPath)
	if err != nil {
		return nil, fmt.Errorf("worktree: copy %s: %w", includeFilename, err)
	}

	return &Worktree{
		Name:          safeName,
		Branch:        branch,
		Path:          wtPath,
		RepoRoot:      topLevel,
		IncludedFiles: included,
	}, nil
}

// List returns all Buddy-managed git worktrees under <repoRoot>/.buddy/worktrees/.
func List(ctx context.Context, repoRoot string) ([]Worktree, error) {
	topLevel, err := resolveRepoRoot(ctx, repoRoot)
	if err != nil {
		return nil, err
	}

	out, err := runGit(ctx, topLevel, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("worktree: list: %w", err)
	}

	wtBase := filepath.Join(topLevel, filepath.FromSlash(worktreesSubdir))
	return parseWorktreeList(out, topLevel, wtBase), nil
}

// Remove removes the Buddy-managed worktree <repoRoot>/.buddy/worktrees/<name>.
// If force is true, --force is passed to git worktree remove.
func Remove(ctx context.Context, repoRoot, name string, force bool) error {
	safeName, err := SanitizeName(name)
	if err != nil {
		return err
	}

	topLevel, err := resolveRepoRoot(ctx, repoRoot)
	if err != nil {
		return err
	}

	wtBase := filepath.Join(topLevel, filepath.FromSlash(worktreesSubdir))
	wtPath := filepath.Join(wtBase, safeName)
	if !isDirectChild(wtBase, wtPath) {
		return fmt.Errorf("worktree: resolved path %q escapes %q", wtPath, wtBase)
	}

	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", wtPath)

	if _, err := runGit(ctx, topLevel, args...); err != nil {
		return fmt.Errorf("worktree: remove %q: %w", safeName, err)
	}
	return nil
}

func resolveRepoRoot(ctx context.Context, dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	out, err := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("worktree: resolve git root: %w", err)
	}
	topLevel := filepath.Clean(filepath.FromSlash(strings.TrimSpace(out)))
	if topLevel == "" {
		return "", errors.New("worktree: git rev-parse returned empty repo root")
	}
	return topLevel, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	gitCtx, cancel := context.WithTimeout(ctx, DefaultGitTimeout)
	defer cancel()

	cmd := exec.CommandContext(gitCtx, "git", args...)
	cmd.Dir = dir
	cmd.Env = execenv.Filter(nil)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.String(), nil
}

func parseWorktreeList(porcelain, repoRoot, wtBase string) []Worktree {
	canonBase := canonicalPath(wtBase)
	var result []Worktree

	var cur Worktree
	hasEntry := false

	flush := func() {
		if !hasEntry {
			return
		}
		canonPath := canonicalPath(cur.Path)
		if isDirectChild(canonBase, canonPath) {
			cur.Name = filepath.Base(canonPath)
			cur.RepoRoot = repoRoot
			result = append(result, cur)
		}
		cur = Worktree{}
		hasEntry = false
	}

	scanner := bufio.NewScanner(strings.NewReader(porcelain))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur.Path = filepath.Clean(filepath.FromSlash(strings.TrimPrefix(line, "worktree ")))
			hasEntry = true
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimPrefix(line, "branch ")
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		}
	}
	flush()

	return result
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func isDirectChild(base, candidate string) bool {
	rel, err := filepath.Rel(base, candidate)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !strings.ContainsRune(rel, filepath.Separator)
}

func copyIncludedFiles(repoRoot, wtPath string) ([]string, error) {
	srcRoot, err := os.OpenRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = srcRoot.Close() }()

	patterns, ok, err := readIncludePatterns(srcRoot)
	if err != nil {
		return nil, err
	}
	if !ok || len(patterns) == 0 {
		return nil, nil
	}

	dstRoot, err := os.OpenRoot(wtPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dstRoot.Close() }()

	matched := make(map[string]struct{})
	err = fs.WalkDir(srcRoot.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// Skip unreadable entries (e.g. broken symlinks).
			return nil
		}
		if rel == "." {
			return nil
		}
		relSlash := path.Clean(filepath.ToSlash(rel))
		if isGitPath(relSlash) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// Never follow or copy symlinks.
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		for _, pat := range patterns {
			if matchesPattern(pat, relSlash) {
				matched[relSlash] = struct{}{}
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if len(matched) == 0 {
		return nil, nil
	}

	rels := make([]string, 0, len(matched))
	for rel := range matched {
		rels = append(rels, rel)
	}
	sort.Strings(rels)

	copied := make([]string, 0, len(rels))
	for _, rel := range rels {
		didCopy, err := copyRegularFile(srcRoot, dstRoot, rel)
		if err != nil {
			return nil, fmt.Errorf("copy %q: %w", rel, err)
		}
		if didCopy {
			copied = append(copied, rel)
		}
	}
	return copied, nil
}

func readIncludePatterns(srcRoot *os.Root) ([]string, bool, error) {
	info, err := srcRoot.Lstat(includeFilename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		// Refuse symlinked or non-regular .worktreeinclude files.
		return nil, false, nil
	}

	f, err := srcRoot.Open(includeFilename)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxIncludeBytes))
	if err != nil {
		return nil, false, err
	}

	var patterns []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pat, valid := sanitizeIncludePattern(line)
		if !valid {
			continue
		}
		patterns = append(patterns, pat)
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}
	return patterns, true, nil
}

func sanitizeIncludePattern(raw string) (string, bool) {
	p := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(p, "/") {
		return "", false
	}
	p = strings.TrimPrefix(p, "./")
	p = path.Clean(p)
	if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", false
	}
	if strings.Contains(p, "/../") || strings.HasSuffix(p, "/..") {
		return "", false
	}
	if isGitPath(p) {
		return "", false
	}
	return p, true
}

func isGitPath(p string) bool {
	return p == ".git" || strings.HasPrefix(p, ".git/") || strings.Contains(p, "/.git/") || strings.HasSuffix(p, "/.git")
}

func matchesPattern(pat, rel string) bool {
	if rel == pat {
		return true
	}
	if ok, err := path.Match(pat, rel); err == nil && ok {
		return true
	}
	return false
}

func copyRegularFile(srcRoot, dstRoot *os.Root, rel string) (bool, error) {
	info, err := srcRoot.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}

	src, err := srcRoot.Open(rel)
	if err != nil {
		// os.Root rejects symlinks and path escapes.
		return false, nil
	}
	defer func() { _ = src.Close() }()

	srcInfo, err := src.Stat()
	if err != nil || !srcInfo.Mode().IsRegular() {
		return false, nil
	}

	nativeRel := filepath.FromSlash(rel)
	if parent := filepath.Dir(nativeRel); parent != "." && parent != "" {
		if err := dstRoot.MkdirAll(parent, 0o755); err != nil {
			return false, err
		}
	}

	dst, err := dstRoot.OpenFile(nativeRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, srcInfo.Mode().Perm())
	if err != nil {
		return false, err
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return true, nil
}
