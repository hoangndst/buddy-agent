package tui

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	fileIndexTTL      = 5 * time.Second
	fileIndexMaxFiles = 2000
)

var skippedDirs = map[string]bool{
	".git":         true,
	".hg":          true,
	".svn":         true,
	"node_modules": true,
	"vendor":       true,
	"bin":          true,
	"dist":         true,
	"build":        true,
	"__pycache__":  true,
	".cache":       true,
	".venv":        true,
	"target":       true,
}

// FileIndexScannedMsg delivers the result of an asynchronous workspace file scan.
type FileIndexScannedMsg struct {
	Root  string
	Files []string
}

type ignorePattern struct {
	baseDir string
	raw     string
	dirOnly bool
	isSlash bool
}

// FileIndex caches a bounded recursive workspace file list for fuzzy @ completion.
type FileIndex struct {
	mu         sync.Mutex
	root       string
	files      []string
	updatedAt  time.Time
	refreshing bool
}

// HasFiles reports whether an initial scan has completed for root.
func (idx *FileIndex) HasFiles(root string) bool {
	if root == "" {
		return false
	}
	cleanRoot := filepath.Clean(root)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return idx.root == cleanRoot && !idx.updatedAt.IsZero()
}

// SetFiles installs scanned files for root.
func (idx *FileIndex) SetFiles(root string, files []string) {
	if root == "" {
		return
	}
	cleanRoot := filepath.Clean(root)
	idx.mu.Lock()
	idx.root = cleanRoot
	idx.files = append([]string(nil), files...)
	idx.updatedAt = time.Now()
	idx.refreshing = false
	idx.mu.Unlock()
}

// StartAsyncScan returns a function suitable for tea.Cmd that scans root without blocking the UI.
func (idx *FileIndex) StartAsyncScan(root string) func() FileIndexScannedMsg {
	if root == "" {
		return nil
	}
	cleanRoot := filepath.Clean(root)
	idx.mu.Lock()
	if idx.root != cleanRoot {
		idx.root = cleanRoot
		idx.files = nil
		idx.updatedAt = time.Time{}
		idx.refreshing = false
	}
	if idx.refreshing {
		idx.mu.Unlock()
		return nil
	}
	if !idx.updatedAt.IsZero() && time.Since(idx.updatedAt) <= fileIndexTTL {
		idx.mu.Unlock()
		return nil
	}
	idx.refreshing = true
	idx.mu.Unlock()
	return func() FileIndexScannedMsg {
		files := scanWorkspaceFiles(cleanRoot, fileIndexMaxFiles)
		idx.SetFiles(cleanRoot, files)
		return FileIndexScannedMsg{Root: cleanRoot, Files: files}
	}
}

// Search returns up to limit workspace-relative paths matching query via fuzzy subsequence ranking.
func (idx *FileIndex) Search(root, query string, limit int) []string {
	if root == "" || limit <= 0 {
		return nil
	}
	files := idx.getFiles(root)
	if len(files) == 0 {
		return nil
	}
	query = strings.TrimSpace(strings.TrimPrefix(query, "@"))
	query = filepath.ToSlash(query)
	if query == "" {
		out := make([]string, min(limit, len(files)))
		copy(out, files[:len(out)])
		return out
	}
	type ranked struct {
		path  string
		score int
	}
	matches := make([]ranked, 0, min(limit, len(files)))
	lowerQuery := strings.ToLower(query)
	for _, path := range files {
		if score, ok := fuzzyMatchScore(lowerQuery, path); ok {
			matches = append(matches, ranked{path: path, score: score})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if len(matches[i].path) != len(matches[j].path) {
			return len(matches[i].path) < len(matches[j].path)
		}
		return matches[i].path < matches[j].path
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.path
	}
	return out
}

func (idx *FileIndex) getFiles(root string) []string {
	cleanRoot := filepath.Clean(root)
	idx.mu.Lock()
	if idx.root != cleanRoot {
		idx.root = cleanRoot
		idx.files = nil
		idx.updatedAt = time.Time{}
		idx.refreshing = false
	}
	hasFiles := !idx.updatedAt.IsZero()
	stale := time.Since(idx.updatedAt) > fileIndexTTL
	refreshing := idx.refreshing
	cached := idx.files
	if !hasFiles {
		idx.mu.Unlock()
		files := scanWorkspaceFiles(cleanRoot, fileIndexMaxFiles)
		idx.mu.Lock()
		if idx.root == cleanRoot {
			idx.files = files
			idx.updatedAt = time.Now()
		}
		idx.mu.Unlock()
		return files
	}
	if stale && !refreshing {
		idx.refreshing = true
		go func(target string) {
			files := scanWorkspaceFiles(target, fileIndexMaxFiles)
			idx.mu.Lock()
			if idx.root == target {
				idx.files = files
				idx.updatedAt = time.Now()
				idx.refreshing = false
			}
			idx.mu.Unlock()
		}(cleanRoot)
	}
	idx.mu.Unlock()
	return cached
}

// Invalidate clears the cached file index so the next search rescans the workspace.
func (idx *FileIndex) Invalidate() {
	idx.mu.Lock()
	idx.updatedAt = time.Time{}
	idx.files = nil
	idx.mu.Unlock()
}

func scanWorkspaceFiles(root string, maxFiles int) []string {
	patternsByDir := map[string][]ignorePattern{}
	if rootPatterns := loadGitignorePatterns(root, ""); len(rootPatterns) > 0 {
		patternsByDir[""] = rootPatterns
	}
	var files []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if len(files) >= maxFiles {
			return filepath.SkipAll
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		name := d.Name()
		if d.IsDir() {
			if skippedDirs[name] || matchesNestedGitignore(relSlash, name, true, patternsByDir) {
				return filepath.SkipDir
			}
			if sub := loadGitignorePatterns(path, relSlash); len(sub) > 0 {
				patternsByDir[relSlash] = sub
			}
			return nil
		}
		if matchesNestedGitignore(relSlash, name, false, patternsByDir) {
			return nil
		}
		files = append(files, relSlash)
		return nil
	})
	sort.Strings(files)
	return files
}

func loadGitignorePatterns(dir, baseDir string) []ignorePattern {
	data, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		return nil
	}
	var patterns []ignorePattern
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		dirOnly := strings.HasSuffix(line, "/")
		line = strings.TrimSuffix(line, "/")
		isSlash := strings.HasPrefix(line, "/") || strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		if line != "" {
			patterns = append(patterns, ignorePattern{baseDir: baseDir, raw: line, dirOnly: dirOnly, isSlash: isSlash})
		}
	}
	return patterns
}

func matchesNestedGitignore(relSlash, baseName string, isDir bool, patternsByDir map[string][]ignorePattern) bool {
	// Check root patterns first, then each ancestor directory up to parent of relSlash.
	if patterns, ok := patternsByDir[""]; ok {
		if matchesGitignore(relSlash, baseName, isDir, patterns) {
			return true
		}
	}
	dir := relSlash
	for {
		idx := strings.LastIndex(dir, "/")
		if idx < 0 {
			break
		}
		dir = dir[:idx]
		patterns, ok := patternsByDir[dir]
		if !ok {
			continue
		}
		subRel := strings.TrimPrefix(relSlash, dir+"/")
		if matchesGitignore(subRel, baseName, isDir, patterns) {
			return true
		}
	}
	return false
}

func matchesGitignore(relSlash, baseName string, isDir bool, patterns []ignorePattern) bool {
	for _, p := range patterns {
		if p.dirOnly && !isDir {
			continue
		}
		if p.isSlash {
			if ok, _ := filepath.Match(p.raw, relSlash); ok {
				return true
			}
			if strings.HasPrefix(relSlash, p.raw+"/") {
				return true
			}
			continue
		}
		if ok, _ := filepath.Match(p.raw, baseName); ok {
			return true
		}
	}
	return false
}

// fuzzyMatchScore performs case-insensitive subsequence matching of lowerQuery against candidate.
// Higher scores indicate better matches (prefix, boundary, contiguous runs, basename hits).
func fuzzyMatchScore(lowerQuery, candidate string) (int, bool) {
	if lowerQuery == "" {
		return 0, true
	}
	lowerCand := strings.ToLower(candidate)
	qRunes := []rune(lowerQuery)
	cRunes := []rune(lowerCand)
	if len(qRunes) > len(cRunes) {
		return 0, false
	}

	// Fast substring check bonus.
	subIdx := strings.Index(lowerCand, lowerQuery)
	if subIdx >= 0 {
		score := 120 - min(40, subIdx)
		baseIdx := strings.LastIndex(lowerCand, "/") + 1
		if subIdx >= baseIdx {
			score += 35
			if subIdx == baseIdx {
				score += 25
			}
		}
		if subIdx == 0 {
			score += 30
		}
		score -= min(30, len(cRunes)-len(qRunes))
		return score, true
	}

	qi := 0
	prevMatch := -2
	score := 0
	baseIdx := 0
	for i, r := range cRunes {
		if r == '/' {
			baseIdx = i + 1
		}
		if qi < len(qRunes) && r == qRunes[qi] {
			bonus := 1
			if i == prevMatch+1 {
				bonus += 12 // contiguous run
			}
			if i == 0 || isPathBoundary(cRunes[i-1]) {
				bonus += 10
			}
			if i >= baseIdx {
				bonus += 4
			}
			score += bonus
			prevMatch = i
			qi++
		}
	}
	if qi != len(qRunes) {
		return 0, false
	}
	score -= min(40, len(cRunes)-len(qRunes))
	return score, true
}

func isPathBoundary(r rune) bool {
	return r == '/' || r == '_' || r == '-' || r == '.' || r == ' '
}
