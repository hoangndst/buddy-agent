package ext

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	// MaxFileBytes is the maximum size of a single command or agent markdown file (32 KiB).
	MaxFileBytes = 32 * 1024

	// ScopeGlobal marks definitions loaded from ~/.buddy/.
	ScopeGlobal = "global"
	// ScopeProject marks definitions loaded from <workspace>/.buddy/.
	ScopeProject = "project"
)

type markdownEntry struct {
	fileName   string
	stem       string
	sourcePath string
	scope      string
	content    string
}

type frontmatter struct {
	scalars map[string]string
	lists   map[string][]string
}

func (fm frontmatter) string(keys ...string) string {
	for _, k := range keys {
		if v, ok := fm.scalars[strings.ToLower(k)]; ok {
			return v
		}
	}
	return ""
}

func (fm frontmatter) bool(keys ...string) bool {
	v := strings.TrimSpace(strings.ToLower(fm.string(keys...)))
	if v == "" {
		return false
	}
	if b, err := strconv.ParseBool(v); err == nil {
		return b
	}
	return v == "yes"
}

func (fm frontmatter) list(keys ...string) []string {
	for _, k := range keys {
		lk := strings.ToLower(k)
		if items, ok := fm.lists[lk]; ok {
			out := make([]string, len(items))
			copy(out, items)
			return out
		}
		if raw, ok := fm.scalars[lk]; ok {
			if items := parseInlineOrCSVList(raw); len(items) > 0 {
				return items
			}
		}
	}
	return nil
}

// loadMarkdownEntries reads regular .md files (<= MaxFileBytes) from both global
// (~/.buddy/<subDir>) and project (<workspace>/.buddy/<subDir>) directories.
// Project files are strictly confined with os.OpenRoot(workspace) so symlinked
// .buddy directories or files cannot escape the workspace.
func loadMarkdownEntries(homeDir, workspace, subDir string) ([]markdownEntry, error) {
	var entries []markdownEntry

	if homeDir != "" {
		globalDir := filepath.Join(homeDir, ".buddy", subDir)
		globalEntries, err := readGlobalDir(globalDir)
		if err != nil {
			return nil, err
		}
		entries = append(entries, globalEntries...)
	}

	if workspace != "" {
		projectEntries := readProjectDir(workspace, path.Join(".buddy", subDir))
		entries = append(entries, projectEntries...)
	}

	return entries, nil
}

func readGlobalDir(dirPath string) ([]markdownEntry, error) {
	dirEntries, err := os.ReadDir(dirPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var out []markdownEntry
	for _, de := range dirEntries {
		name := de.Name()
		if de.IsDir() || !isMarkdownFile(name) {
			continue
		}
		fullPath := filepath.Join(dirPath, name)
		content, ok := readBoundedFile(func() (*os.File, error) {
			return os.Open(fullPath)
		})
		if !ok {
			continue
		}
		out = append(out, markdownEntry{
			fileName:   name,
			stem:       markdownStem(name),
			sourcePath: fullPath,
			scope:      ScopeGlobal,
			content:    content,
		})
	}
	return out, nil
}

func readProjectDir(workspace, relDir string) []markdownEntry {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()

	dir, err := root.Open(relDir)
	if err != nil {
		// Rejects missing directories as well as symlinked .buddy escaping workspace.
		return nil
	}
	defer func() { _ = dir.Close() }()

	dirEntries, err := dir.ReadDir(-1)
	if err != nil {
		return nil
	}
	slices.SortFunc(dirEntries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	var out []markdownEntry
	for _, de := range dirEntries {
		name := de.Name()
		if de.IsDir() || !isMarkdownFile(name) {
			continue
		}
		relPath := path.Join(relDir, name)
		content, ok := readBoundedFile(func() (*os.File, error) {
			return root.Open(relPath)
		})
		if !ok {
			continue
		}
		out = append(out, markdownEntry{
			fileName:   name,
			stem:       markdownStem(name),
			sourcePath: filepath.Join(workspace, filepath.FromSlash(relPath)),
			scope:      ScopeProject,
			content:    content,
		})
	}
	return out
}

func readBoundedFile(openFn func() (*os.File, error)) (string, bool) {
	f, err := openFn()
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxFileBytes {
		return "", false
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil || len(data) > MaxFileBytes {
		return "", false
	}
	return string(data), true
}

func isMarkdownFile(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".md")
}

func markdownStem(name string) string {
	ext := filepath.Ext(name)
	return strings.TrimSuffix(name, ext)
}

func firstNonEmptyLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		// Strip leading markdown heading markers for cleaner command/agent descriptions.
		trimmed = strings.TrimLeft(trimmed, "#")
		trimmed = strings.TrimSpace(trimmed)
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// parseFrontmatter parses an optional YAML frontmatter block delimited by "---" lines.
// It supports scalar values, quoted strings, simple block scalars (>, |, >-, |-),
// inline arrays ([a, b]), comma-separated lists, and block sequences (- a).
func parseFrontmatter(content string) (frontmatter, string) {
	fm := frontmatter{
		scalars: make(map[string]string),
		lists:   make(map[string][]string),
	}

	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return fm, normalized
	}

	rest := normalized[len("---\n"):]
	endIdx := findFrontmatterEnd(rest)
	if endIdx < 0 {
		return fm, normalized
	}

	header := rest[:endIdx]
	after := rest[endIdx:]
	// Skip the closing "---" line.
	if nl := strings.IndexByte(after, '\n'); nl >= 0 {
		after = after[nl+1:]
	} else {
		after = ""
	}
	body := strings.TrimLeft(after, "\n")

	lines := strings.Split(header, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, rawVal, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			continue
		}
		val := strings.TrimSpace(stripInlineComment(rawVal))

		switch val {
		case ">", "|", ">-", "|-":
			var blockParts []string
			for i+1 < len(lines) {
				next := lines[i+1]
				if len(next) == 0 || (next[0] != ' ' && next[0] != '\t') {
					break
				}
				i++
				blockParts = append(blockParts, strings.TrimSpace(next))
			}
			fm.scalars[key] = strings.Join(blockParts, " ")

		case "":
			// Could be a YAML block list following this key.
			var items []string
			j := i + 1
			for j < len(lines) {
				next := lines[j]
				nextTrim := strings.TrimSpace(next)
				if nextTrim == "" || strings.HasPrefix(nextTrim, "#") {
					j++
					continue
				}
				if strings.HasPrefix(nextTrim, "- ") || nextTrim == "-" {
					item := strings.TrimSpace(strings.TrimPrefix(nextTrim, "-"))
					item = unquoteYAML(strings.TrimSpace(stripInlineComment(item)))
					if item != "" {
						items = append(items, item)
					}
					j++
					continue
				}
				break
			}
			if len(items) > 0 {
				fm.lists[key] = items
				i = j - 1
			} else {
				fm.scalars[key] = ""
			}

		default:
			if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
				fm.lists[key] = parseInlineOrCSVList(val)
			} else {
				fm.scalars[key] = unquoteYAML(val)
			}
		}
	}

	return fm, body
}

func findFrontmatterEnd(rest string) int {
	offset := 0
	for {
		var line string
		nl := strings.IndexByte(rest[offset:], '\n')
		if nl < 0 {
			line = rest[offset:]
		} else {
			line = rest[offset : offset+nl]
		}
		if strings.TrimSpace(line) == "---" {
			return offset
		}
		if nl < 0 {
			return -1
		}
		offset += nl + 1
	}
}

func stripInlineComment(s string) string {
	var inSingle, inDouble, escaped bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inDouble {
			escaped = true
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if c == '#' && !inSingle && !inDouble {
			if i == 0 || s[i-1] == ' ' || s[i-1] == '\t' {
				return s[:i]
			}
		}
	}
	return s
}

func unquoteYAML(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			inner := s[1 : len(s)-1]
			if s[0] == '"' {
				if u, err := strconv.Unquote(s); err == nil {
					return u
				}
			}
			return strings.ReplaceAll(inner, "''", "'")
		}
	}
	return s
}

func parseInlineOrCSVList(raw string) []string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	if strings.TrimSpace(s) == "" {
		return nil
	}

	var out []string
	var cur strings.Builder
	var inSingle, inDouble bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
			cur.WriteByte(c)
		case c == '"' && !inSingle:
			inDouble = !inDouble
			cur.WriteByte(c)
		case c == ',' && !inSingle && !inDouble:
			if item := unquoteYAML(strings.TrimSpace(cur.String())); item != "" {
				out = append(out, item)
			}
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if item := unquoteYAML(strings.TrimSpace(cur.String())); item != "" {
		out = append(out, item)
	}
	return out
}
