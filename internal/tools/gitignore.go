package tools

import (
	"bufio"
	"io/fs"
	"path"
	"strings"
)

type gitignoreRule struct {
	baseDir  string // slash-separated dir relative to walk root ("." for root)
	pattern  string // normalized pattern without leading '/' or trailing '/'
	negate   bool
	dirOnly  bool
	anchored bool // true if pattern originally contained a '/' before the end
}

// gitignoreMatcher evaluates hierarchical .gitignore rules while walking an fs.FS.
type gitignoreMatcher struct {
	rules []gitignoreRule
}

func newGitignoreMatcher() *gitignoreMatcher {
	return &gitignoreMatcher{}
}

// loadDir reads <dir>/.gitignore from fsys if present and appends its rules.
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
		rule, ok := parseGitignoreLine(base, raw)
		if ok {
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

// isIgnored returns true if relPath (slash-separated path relative to walk root)
// is ignored by any loaded .gitignore rule. Last matching rule wins.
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

		matched := false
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

// matchGlob matches a slash-separated path against a glob pattern supporting
// '*', '?', '[...]', '**', and single-level '{a,b}' brace expansion.
func matchGlob(pattern, name string) bool {
	pattern = strings.TrimPrefix(path.Clean("/"+pattern), "/")
	name = strings.TrimPrefix(path.Clean("/"+name), "/")

	if idx := strings.IndexByte(pattern, '{'); idx >= 0 {
		if end := strings.IndexByte(pattern[idx:], '}'); end > 0 {
			end += idx
			prefix := pattern[:idx]
			suffix := pattern[end+1:]
			alts := strings.Split(pattern[idx+1:end], ",")
			for _, alt := range alts {
				if matchGlob(prefix+alt+suffix, name) {
					return true
				}
			}
			return false
		}
	}

	// If pattern has no '/', match against basename for standard glob/gitignore ergonomics.
	if !strings.Contains(pattern, "/") {
		matched, err := path.Match(pattern, path.Base(name))
		return err == nil && matched
	}

	pSegs := strings.Split(pattern, "/")
	nSegs := strings.Split(name, "/")
	return matchSegments(pSegs, nSegs)
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			// Collapse consecutive "**"
			for len(pattern) > 1 && pattern[1] == "**" {
				pattern = pattern[1:]
			}
			// Trailing "**" matches everything remaining.
			if len(pattern) == 1 {
				return true
			}
			// Try matching "**" against 0, 1, 2, ... path segments.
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
