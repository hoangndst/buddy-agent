package repomap

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// DefaultMaxTokens is the default output budget for Build.
	DefaultMaxTokens = 2048
	// MaxAllowedTokens is the hard upper bound on MaxTokens.
	MaxAllowedTokens = 8192
	// CharsPerToken is the approximate character-to-token ratio used for packing.
	CharsPerToken = 4
	// MaxFileSize is the maximum source file size parsed into the repo map (512 KB).
	MaxFileSize = 512 * 1024
)

var skippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"bin":          true,
}

// Options configures repository map construction.
type Options struct {
	// Workspace is the root directory opened via os.OpenRoot.
	Workspace string
	// Subdir optionally narrows scanning to a subdirectory within Workspace.
	Subdir string
	// FocusFiles biases Personalized PageRank toward the listed relative paths.
	FocusFiles []string
	// MaxTokens caps the formatted output at roughly MaxTokens * CharsPerToken bytes.
	MaxTokens int
}

// Build walks opts.Workspace via os.OpenRoot, extracts structural declarations,
// ranks files via Personalized PageRank, and uses binary search over ranked
// definitions to pack the maximum number of signatures into opts.MaxTokens
// using Aider-style `⋮` elision.
func Build(ctx context.Context, opts Options) (string, error) {
	if strings.TrimSpace(opts.Workspace) == "" {
		return "", errors.New("workspace cannot be empty")
	}

	maxTokens := opts.MaxTokens
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}
	if maxTokens > MaxAllowedTokens {
		maxTokens = MaxAllowedTokens
	}
	charBudget := maxTokens * CharsPerToken

	startRel, err := resolveSubdir(opts.Workspace, opts.Subdir)
	if err != nil {
		return "", err
	}

	root, err := os.OpenRoot(opts.Workspace)
	if err != nil {
		return "", fmt.Errorf("open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if startRel != "." {
		info, err := root.Stat(startRel)
		if err != nil {
			return "", fmt.Errorf("stat subdir %q: %w", startRel, err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("path %q is not a directory", startRel)
		}
	}

	fsys := root.FS()
	matcher := newGitignoreMatcher()
	matcher.loadDir(fsys, ".")
	if startRel != "." {
		parts := strings.Split(startRel, "/")
		cur := ""
		for _, part := range parts {
			if cur == "" {
				cur = part
			} else {
				cur += "/" + part
			}
			matcher.loadDir(fsys, cur)
		}
	}

	var files []*FileInfo
	walkErr := fs.WalkDir(fsys, startRel, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() {
			if p != startRel {
				name := entry.Name()
				if skippedDirs[name] || strings.HasPrefix(name, ".") {
					return fs.SkipDir
				}
				if matcher.isIgnored(p, true) {
					return fs.SkipDir
				}
				matcher.loadDir(fsys, p)
			}
			return nil
		}

		if matcher.isIgnored(p, false) {
			return nil
		}

		ext := strings.ToLower(filepath.Ext(p))
		if !IsSupportedExt(ext) {
			return nil
		}

		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > MaxFileSize {
			return nil
		}

		data, err := fs.ReadFile(fsys, p)
		if err != nil || isBinary(data) {
			return nil
		}

		fi, ok := ExtractFile(p, data)
		if ok && len(fi.Symbols) > 0 {
			files = append(files, fi)
		}
		return nil
	})
	if walkErr != nil {
		return "", fmt.Errorf("walk workspace: %w", walkErr)
	}

	if len(files) == 0 {
		return "No supported source symbols found.", nil
	}

	ranked := RankFiles(files, RankOptions{FocusFiles: opts.FocusFiles})
	return packRepoMap(ranked, charBudget), nil
}

type rankedDef struct {
	fileRank int
	symIdx   int
	score    float64
}

// packRepoMap uses binary search over ranked definitions to pack the highest-ranked
// signatures into charBudget bytes with Aider-style `⋮` elision.
func packRepoMap(ranked []RankedFile, charBudget int) string {
	var defs []rankedDef
	for fi, rf := range ranked {
		for si, sym := range rf.Info.Symbols {
			symScore := rf.Score
			if sym.Exported {
				symScore *= 1.25
			}
			defs = append(defs, rankedDef{
				fileRank: fi,
				symIdx:   si,
				score:    symScore,
			})
		}
	}
	if len(defs) == 0 {
		return "No supported source symbols found."
	}

	// Sort definitions descending by weighted score, then file rank, then source line.
	sort.Slice(defs, func(i, j int) bool {
		if defs[i].score != defs[j].score {
			return defs[i].score > defs[j].score
		}
		if defs[i].fileRank != defs[j].fileRank {
			return defs[i].fileRank < defs[j].fileRank
		}
		return ranked[defs[i].fileRank].Info.Symbols[defs[i].symIdx].Line <
			ranked[defs[j].fileRank].Info.Symbols[defs[j].symIdx].Line
	})

	// Binary search for the largest prefix of defs whose rendered output fits in charBudget.
	lo, hi := 0, len(defs)
	best := ""
	for lo <= hi {
		mid := lo + (hi-lo)/2
		if mid == 0 {
			lo = 1
			continue
		}
		rendered := renderDefs(ranked, defs[:mid])
		if len(rendered) <= charBudget {
			best = rendered
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}

	if best == "" && charBudget > 0 {
		// Budget is too small even for a single full definition; truncate cleanly.
		single := renderDefs(ranked, defs[:1])
		if len(single) > charBudget {
			return single[:charBudget]
		}
		return single
	}
	return best
}

func renderDefs(ranked []RankedFile, selected []rankedDef) string {
	byFile := make(map[int][]int)
	var fileOrder []int
	for _, d := range selected {
		if _, exists := byFile[d.fileRank]; !exists {
			fileOrder = append(fileOrder, d.fileRank)
		}
		byFile[d.fileRank] = append(byFile[d.fileRank], d.symIdx)
	}
	// Present files in descending PageRank order.
	sort.Ints(fileOrder)

	var sb strings.Builder
	for fi, fileIdx := range fileOrder {
		if fi > 0 {
			sb.WriteByte('\n')
		}
		rf := ranked[fileIdx]
		syms := rf.Info.Symbols
		indices := byFile[fileIdx]
		sort.Ints(indices)

		sb.WriteString(rf.Path)
		sb.WriteString(":\n")

		prevIdx := -1
		for _, si := range indices {
			if prevIdx == -1 && si > 0 {
				sb.WriteString("⋮\n")
			} else if prevIdx >= 0 && si > prevIdx+1 {
				sb.WriteString("⋮\n")
			}
			sb.WriteString("│ ")
			sb.WriteString(syms[si].Signature)
			sb.WriteByte('\n')
			prevIdx = si
		}
		if prevIdx >= 0 && prevIdx < len(syms)-1 {
			sb.WriteString("⋮\n")
		}
	}
	return sb.String()
}

func resolveSubdir(workspace, subdir string) (string, error) {
	s := strings.TrimSpace(subdir)
	if s == "" || s == "." {
		return ".", nil
	}
	if filepath.IsAbs(s) {
		absWS, err := filepath.Abs(workspace)
		if err != nil {
			return "", fmt.Errorf("resolve workspace: %w", err)
		}
		rel, err := filepath.Rel(absWS, filepath.Clean(s))
		if err != nil {
			return "", fmt.Errorf("path %q escapes workspace", subdir)
		}
		s = rel
	}
	clean := filepath.Clean(s)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace", subdir)
	}
	return filepath.ToSlash(clean), nil
}

func isBinary(data []byte) bool {
	limit := len(data)
	if limit > 8192 {
		limit = 8192
	}
	return bytes.IndexByte(data[:limit], 0) >= 0
}

type gitignoreRule struct {
	baseDir  string
	pattern  string
	negate   bool
	dirOnly  bool
	anchored bool
}

type gitignoreMatcher struct {
	rules []gitignoreRule
}

func newGitignoreMatcher() *gitignoreMatcher {
	return &gitignoreMatcher{}
}

func (m *gitignoreMatcher) loadDir(fsys fs.FS, dir string) {
	p := ".gitignore"
	if dir != "." && dir != "" {
		p = path.Join(dir, ".gitignore")
	}
	f, err := fsys.Open(p)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	base := dir
	if base == "" {
		base = "."
	}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		raw := strings.TrimRight(scanner.Text(), "\r")
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		if rule, ok := parseGitignoreLine(base, raw); ok {
			m.rules = append(m.rules, rule)
		}
	}
}

func parseGitignoreLine(baseDir, raw string) (gitignoreRule, bool) {
	rule := gitignoreRule{baseDir: baseDir}
	s := raw
	if strings.HasPrefix(s, "!") {
		rule.negate = true
		s = s[1:]
	} else if strings.HasPrefix(s, `\#`) || strings.HasPrefix(s, `\!`) {
		s = s[1:]
	}
	if strings.HasSuffix(s, "/") {
		rule.dirOnly = true
		s = strings.TrimSuffix(s, "/")
	}
	if s == "" {
		return rule, false
	}
	if strings.HasPrefix(s, "/") {
		rule.anchored = true
		s = strings.TrimPrefix(s, "/")
	} else if strings.Contains(s, "/") {
		rule.anchored = true
	}
	rule.pattern = s
	return rule, true
}

func (m *gitignoreMatcher) isIgnored(relPath string, isDir bool) bool {
	if len(m.rules) == 0 {
		return false
	}
	clean := path.Clean(relPath)
	if clean == "." {
		return false
	}
	ignored := false
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			continue
		}
		var sub string
		if r.baseDir == "." {
			sub = clean
		} else {
			prefix := r.baseDir + "/"
			if !strings.HasPrefix(clean, prefix) {
				continue
			}
			sub = strings.TrimPrefix(clean, prefix)
		}
		var matched bool
		if r.anchored {
			matched = matchGlob(r.pattern, sub)
		} else {
			matched = matchGlob(r.pattern, path.Base(sub)) || matchGlob(r.pattern, sub)
		}
		if matched {
			ignored = !r.negate
		}
	}
	return ignored
}

func matchGlob(pattern, name string) bool {
	pattern = strings.TrimPrefix(path.Clean("/"+pattern), "/")
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if !strings.Contains(pattern, "/") {
		matched, err := path.Match(pattern, path.Base(name))
		return err == nil && matched
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for len(pattern) > 1 && pattern[1] == "**" {
				pattern = pattern[1:]
			}
			if len(pattern) == 1 {
				return true
			}
			for i := 0; i <= len(name); i++ {
				if matchSegments(pattern[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		matched, err := path.Match(pattern[0], name[0])
		if err != nil || !matched {
			return false
		}
		pattern = pattern[1:]
		name = name[1:]
	}
	return len(name) == 0
}
