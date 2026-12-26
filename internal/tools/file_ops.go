package tools

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hoangndst/buddy-agent/internal/execenv"
)

// ReadFileTool reads files with line-range pagination.
type ReadFileTool struct {
	workspace string
}

// NewReadFileTool creates a new ReadFileTool bound to workspace.
func NewReadFileTool(workspace string) *ReadFileTool {
	return &ReadFileTool{workspace: workspace}
}

// Name returns the identifier of the tool.
func (r *ReadFileTool) Name() string {
	return "read_file"
}

// Description returns a human-readable explanation of the tool.
func (r *ReadFileTool) Description() string {
	return "Read contents of a file within the workspace, optionally specifying start line and line limit."
}

// Parameters returns the JSON schema definition for tool arguments.
func (r *ReadFileTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file, relative to workspace.",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "Line number to start reading from (1-based index). Defaults to 1.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of lines to read. Defaults to 500.",
			},
		},
		"required": []string{"path"},
	}
}

type readFileInput struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

// Execute reads the requested line range from the target file.
func (r *ReadFileTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var input readFileInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	targetPath, err := resolvePath(r.workspace, input.Path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(r.workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Stat(targetPath)
	if err != nil {
		return "", fmt.Errorf("failed to open file: %w", err)
	}
	if info.IsDir() {
		return fmt.Sprintf("Path %q is a directory. Use list_directory to inspect its contents.", input.Path), nil
	}

	if !info.Mode().IsRegular() {
		return "", errors.New("expected a regular file")
	}

	if IsImagePath(targetPath) {
		return readImageResult(root, targetPath, input.Path, info.Size())
	}

	file, err := root.Open(targetPath)
	if err != nil {
		return "", fmt.Errorf("failed to open file: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()

	offset := input.Offset
	if offset < 1 {
		offset = 1
	}
	limit := input.Limit
	if limit <= 0 || limit > 2000 {
		limit = 500
	}

	reader := bufio.NewReader(file)
	currentLine := 0
	linesRead := 0
	var sb strings.Builder

	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			currentLine++
			if currentLine >= offset {
				if linesRead >= limit {
					sb.WriteString(fmt.Sprintf("\n...[Truncated: further lines omitted, read %d lines]...", limit))
					break
				}
				trimmedLine := strings.TrimRight(line, "\r\n")
				sb.WriteString(fmt.Sprintf("%4d | %s\n", currentLine, trimmedLine))
				linesRead++
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return "", fmt.Errorf("error reading file: %w", readErr)
		}
	}

	if linesRead == 0 && currentLine < offset {
		return fmt.Sprintf("File has only %d lines; offset %d exceeds line count.", currentLine, offset), nil
	}

	return sb.String(), nil
}

// WriteFileTool writes or creates files.
type WriteFileTool struct {
	workspace string
}

// NewWriteFileTool creates a new WriteFileTool bound to workspace.
func NewWriteFileTool(workspace string) *WriteFileTool {
	return &WriteFileTool{workspace: workspace}
}

// Name returns the identifier of the tool.
func (w *WriteFileTool) Name() string {
	return "write_file"
}

// Description returns a human-readable explanation of the tool.
func (w *WriteFileTool) Description() string {
	return "Create or overwrite a file with the given content."
}

// Parameters returns the JSON schema definition for tool arguments.
func (w *WriteFileTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to create or overwrite.",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "Full file content to write.",
			},
		},
		"required": []string{"path", "content"},
	}
}

type writeFileInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Execute creates or overwrites the file at the specified path.
func (w *WriteFileTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var input writeFileInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	targetPath, err := resolvePath(w.workspace, input.Path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(w.workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	dir := filepath.Dir(targetPath)
	if err := root.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("failed to create directory: %w", err)
	}

	if err := replaceFile(root, targetPath, []byte(input.Content)); err != nil {
		return "", fmt.Errorf("failed to write file: %w", err)
	}

	return fmt.Sprintf("Successfully wrote %d bytes to %s", len(input.Content), input.Path), nil
}

// EditFileTool performs precise block substitution.
type EditFileTool struct {
	workspace string
}

// NewEditFileTool creates a new EditFileTool bound to workspace.
func NewEditFileTool(workspace string) *EditFileTool {
	return &EditFileTool{workspace: workspace}
}

// Name returns the identifier of the tool.
func (e *EditFileTool) Name() string {
	return "edit_file"
}

// Description returns a human-readable explanation of the tool.
func (e *EditFileTool) Description() string {
	return "Replace a specific substring or code block in a file with new content."
}

// Parameters returns the JSON schema definition for tool arguments.
func (e *EditFileTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to edit.",
			},
			"target": map[string]any{
				"type":        "string",
				"description": "Exact text to find and replace.",
			},
			"replacement": map[string]any{
				"type":        "string",
				"description": "New text to substitute in place of target.",
			},
			"replace_all": map[string]any{
				"type":        "boolean",
				"description": "If true, replace all occurrences of target. Defaults to false (target must match uniquely).",
				"default":     false,
			},
		},
		"required": []string{"path", "target", "replacement"},
	}
}

type editFileInput struct {
	Path        string `json:"path"`
	Target      string `json:"target"`
	Replacement string `json:"replacement"`
	ReplaceAll  bool   `json:"replace_all"`
}

// Execute replaces the target block with the replacement string in the file.
func (e *EditFileTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var input editFileInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	if input.Target == "" {
		return "", errors.New("target string cannot be empty")
	}

	targetPath, err := resolvePath(e.workspace, input.Path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(e.workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(targetPath)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected a regular file")
	}
	data, err := root.ReadFile(targetPath)
	if err != nil {
		return "", fmt.Errorf("failed to read file: %w", err)
	}

	content := string(data)
	count := strings.Count(content, input.Target)
	if count == 0 {
		return "", fmt.Errorf("target string not found in %s", input.Path)
	}
	if count > 1 && !input.ReplaceAll {
		return "", fmt.Errorf("target string appears %d times in %s; provide more surrounding context to make it unique, or set replace_all: true", count, input.Path)
	}

	var newContent string
	if input.ReplaceAll {
		newContent = strings.ReplaceAll(content, input.Target, input.Replacement)
	} else {
		newContent = strings.Replace(content, input.Target, input.Replacement, 1)
	}
	if err := replaceFile(root, targetPath, []byte(newContent)); err != nil {
		return "", fmt.Errorf("failed to save edited file: %w", err)
	}

	if input.ReplaceAll {
		return fmt.Sprintf("Successfully replaced %d occurrences in %s", count, input.Path), nil
	}
	return fmt.Sprintf("Successfully replaced target block in %s", input.Path), nil
}

// ListDirectoryTool lists entries in a workspace directory.
type ListDirectoryTool struct {
	workspace string
}

// NewListDirectoryTool creates a new ListDirectoryTool bound to workspace.
func NewListDirectoryTool(workspace string) *ListDirectoryTool {
	return &ListDirectoryTool{workspace: workspace}
}

// Name returns the identifier of the tool.
func (l *ListDirectoryTool) Name() string {
	return "list_directory"
}

// Description returns an explanation of the tool.
func (l *ListDirectoryTool) Description() string {
	return "List files and subdirectories within a directory in the workspace."
}

// Parameters returns the JSON schema definition for tool arguments.
func (l *ListDirectoryTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the directory, relative to workspace. Defaults to '.' (workspace root).",
				"default":     ".",
			},
		},
	}
}

type listDirInput struct {
	Path string `json:"path"`
}

// Execute returns a formatted listing of the directory contents.
func (l *ListDirectoryTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var input listDirInput
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &input)
	}
	if input.Path == "" {
		input.Path = "."
	}

	targetPath, err := resolvePath(l.workspace, input.Path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(l.workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(targetPath))
	if err != nil {
		return "", fmt.Errorf("failed to read directory: %w", err)
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Directory %s (%d entries):\n", input.Path, len(entries)))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if entry.IsDir() {
			sb.WriteString(fmt.Sprintf("  [DIR]  %s/\n", entry.Name()))
		} else {
			sb.WriteString(fmt.Sprintf("  [FILE] %s (%d bytes)\n", entry.Name(), info.Size()))
		}
	}
	return sb.String(), nil
}

// SearchFilesTool performs substring or keyword search across files in the workspace.
type SearchFilesTool struct {
	workspace string
}

// NewSearchFilesTool creates a new SearchFilesTool bound to workspace.
func NewSearchFilesTool(workspace string) *SearchFilesTool {
	return &SearchFilesTool{workspace: workspace}
}

// Name returns the identifier of the tool.
func (s *SearchFilesTool) Name() string {
	return "search_files"
}

// Description returns an explanation of the tool.
func (s *SearchFilesTool) Description() string {
	return "Search for a text pattern or keyword across files in the workspace."
}

// Parameters returns the JSON schema definition for tool arguments.
func (s *SearchFilesTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "The text pattern or regular expression to search for.",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "Subdirectory to restrict search within. Defaults to '.' (entire workspace).",
				"default":     ".",
			},
			"glob": map[string]any{
				"type":        "string",
				"description": "Optional glob pattern to filter files (e.g. '*.go', '**/*.ts').",
			},
			"regex": map[string]any{
				"type":        "boolean",
				"description": "If true, interpret query as a regular expression. Defaults to false (literal substring).",
				"default":     false,
			},
			"max_results": map[string]any{
				"type":        "integer",
				"description": "Maximum number of matching lines to return. Defaults to 50.",
				"default":     50,
			},
		},
		"required": []string{"query"},
	}
}

type searchFilesInput struct {
	Query      string `json:"query"`
	Path       string `json:"path"`
	Glob       string `json:"glob"`
	Regex      bool   `json:"regex"`
	MaxResults int    `json:"max_results"`
}

// Execute scans files for the target query string or regex, preferring ripgrep when available.
func (s *SearchFilesTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var input searchFilesInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if strings.TrimSpace(input.Query) == "" {
		return "", errors.New("search query cannot be empty")
	}
	if input.Path == "" {
		input.Path = "."
	}
	maxResults := input.MaxResults
	if maxResults <= 0 || maxResults > 200 {
		maxResults = 50
	}

	var re *regexp.Regexp
	if input.Regex {
		var err error
		re, err = regexp.Compile(input.Query)
		if err != nil {
			return "", fmt.Errorf("invalid regex %q: %w", input.Query, err)
		}
	}

	startPath, err := resolvePath(s.workspace, input.Path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(s.workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	if _, err := root.Stat(startPath); err != nil {
		return "", fmt.Errorf("search path not accessible: %w", err)
	}

	// Prefer ripgrep (rg) via safe subprocess when available and path does not escape root.
	if out, ok, rgErr := s.searchWithRipgrep(ctx, startPath, input, maxResults); rgErr != nil {
		return "", rgErr
	} else if ok {
		return out, nil
	}

	return s.searchPureGo(ctx, root, startPath, input, re, maxResults)
}

func buildRipgrepArgs(input searchFilesInput) []string {
	args := []string{
		"--no-config",
		"--line-number",
		"--no-heading",
		"--color=never",
		"--with-filename",
		"--max-filesize=2M",
	}
	if !input.Regex {
		args = append(args, "--fixed-strings")
	}
	if input.Glob != "" {
		args = append(args, "--glob="+input.Glob)
	}
	args = append(args, "--", input.Query, ".")
	return args
}

func (s *SearchFilesTool) searchWithRipgrep(ctx context.Context, startPath string, input searchFilesInput, maxResults int) (string, bool, error) {
	rgBin, err := exec.LookPath("rg")
	if err != nil || rgBin == "" {
		return "", false, nil
	}

	absWorkspace, err := filepath.EvalSymlinks(s.workspace)
	if err != nil {
		return "", false, nil
	}
	absStart := filepath.Join(absWorkspace, startPath)
	resolvedStart, err := filepath.EvalSymlinks(absStart)
	if err != nil {
		return "", false, nil
	}
	relCheck, err := filepath.Rel(absWorkspace, resolvedStart)
	if err != nil || !filepath.IsLocal(relCheck) {
		return "", false, nil
	}
	info, err := os.Stat(resolvedStart)
	if err != nil || !info.IsDir() {
		return "", false, nil
	}

	rgCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(rgCtx, rgBin, buildRipgrepArgs(input)...)
	cmd.Dir = resolvedStart
	cmd.Env = execenv.Filter(nil)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false, nil
	}
	if err := cmd.Start(); err != nil {
		return "", false, nil
	}

	cleanStart := filepath.ToSlash(startPath)
	var sb strings.Builder
	count := 0
	hitLimit := false
	reader := bufio.NewReader(stdout)
	for count < maxResults {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			formatted, ok := formatRipgrepLine(line, cleanStart, input.Query, input.Regex)
			if ok {
				sb.WriteString(formatted)
				sb.WriteByte('\n')
				count++
			}
		}
		if readErr != nil {
			break
		}
	}
	if count >= maxResults {
		hitLimit = true
		cancel()
		_ = stdout.Close()
	}

	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return "", true, ctx.Err()
	}
	if hitLimit {
		return sb.String(), true, nil
	}
	if count == 0 && waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1 {
			return fmt.Sprintf("No matches found for %q in %s", input.Query, input.Path), true, nil
		}
		// Any other rg failure falls back to pure-Go search.
		return "", false, nil
	}
	if count == 0 {
		return fmt.Sprintf("No matches found for %q in %s", input.Query, input.Path), true, nil
	}
	return sb.String(), true, nil
}

func formatRipgrepLine(line, cleanStart, query string, isRegex bool) (string, bool) {
	line = strings.TrimRight(line, "\r\n")
	// Format: <path>:<lineno>:<text>
	firstColon := strings.IndexByte(line, ':')
	if firstColon <= 0 {
		return "", false
	}
	rest := line[firstColon+1:]
	secondColon := strings.IndexByte(rest, ':')
	if secondColon <= 0 {
		return "", false
	}
	lineNumStr := rest[:secondColon]
	if _, err := strconv.Atoi(lineNumStr); err != nil {
		return "", false
	}
	filePart := strings.TrimPrefix(line[:firstColon], "./")
	textPart := rest[secondColon+1:]

	relPath := filePart
	if cleanStart != "." {
		relPath = filepath.ToSlash(filepath.Join(cleanStart, filePart))
	}
	if !filepath.IsLocal(filepath.FromSlash(relPath)) {
		return "", false
	}

	snippet := strings.TrimSpace(textPart)
	if !isRegex && len(textPart) > 300 {
		snippet = extractSnippet(textPart, query, 300)
	} else if len(snippet) > 300 {
		snippet = snippet[:300] + "..."
	}
	return fmt.Sprintf("%s:%s: %s", filepath.FromSlash(relPath), lineNumStr, snippet), true
}

func (s *SearchFilesTool) searchPureGo(ctx context.Context, root *os.Root, startPath string, input searchFilesInput, re *regexp.Regexp, maxResults int) (string, error) {
	cleanStart := filepath.ToSlash(startPath)
	fsys := root.FS()
	matcher := newGitignoreMatcher()
	matcher.loadDir(fsys, ".")
	if cleanStart != "." {
		parts := strings.Split(cleanStart, "/")
		cur := ""
		for _, part := range parts {
			if cur == "" {
				cur = part
			} else {
				cur = cur + "/" + part
			}
			matcher.loadDir(fsys, cur)
		}
	}

	var sb strings.Builder
	count := 0

	walkErr := fs.WalkDir(fsys, cleanStart, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || count >= maxResults {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() {
			if p != cleanStart {
				name := entry.Name()
				if strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "bin" {
					return filepath.SkipDir
				}
				if matcher.isIgnored(p, true) {
					return filepath.SkipDir
				}
				matcher.loadDir(fsys, p)
			}
			return nil
		}
		if matcher.isIgnored(p, false) {
			return nil
		}
		if input.Glob != "" {
			relToStart := p
			if cleanStart != "." {
				relToStart = strings.TrimPrefix(p, cleanStart+"/")
			}
			if !matchGlob(input.Glob, relToStart) && !matchGlob(input.Glob, p) {
				return nil
			}
		}

		// Skip binary files or large files > 2MB
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 2*1024*1024 || info.Size() == 0 {
			return nil
		}

		relPath := filepath.FromSlash(p)
		f, err := root.Open(relPath)
		if err != nil {
			return nil
		}
		defer func() { _ = f.Close() }()

		reader := bufio.NewReader(f)
		lineNum := 0
		for {
			line, readErr := reader.ReadString('\n')
			if len(line) > 0 {
				lineNum++
				var matched bool
				var snippet string
				if re != nil {
					if loc := re.FindStringIndex(line); loc != nil {
						matched = true
						snippet = extractSnippet(line, line[loc[0]:loc[1]], 300)
					}
				} else if strings.Contains(line, input.Query) {
					matched = true
					snippet = extractSnippet(line, input.Query, 300)
				}
				if matched {
					sb.WriteString(fmt.Sprintf("%s:%d: %s\n", relPath, lineNum, snippet))
					count++
					if count >= maxResults {
						return nil
					}
				}
			}
			if readErr != nil {
				if errors.Is(readErr, io.EOF) {
					break
				}
				return fmt.Errorf("reading %s: %w", relPath, readErr)
			}
		}
		return nil
	})
	if walkErr != nil {
		return "", fmt.Errorf("search failed: %w", walkErr)
	}

	if count == 0 {
		return fmt.Sprintf("No matches found for %q in %s", input.Query, input.Path), nil
	}
	return sb.String(), nil
}

// extractSnippet extracts a contextual snippet around query from a line, preserving UTF-8 integrity.
func extractSnippet(line, query string, maxContext int) string {
	idx := strings.Index(line, query)
	if idx < 0 {
		return ""
	}
	if len(line) <= maxContext {
		return strings.TrimSpace(line)
	}

	start := idx - maxContext/2
	if start < 0 {
		start = 0
	} else {
		for start < len(line) && !utf8.RuneStart(line[start]) {
			start++
		}
	}

	end := idx + len(query) + maxContext/2
	if end >= len(line) {
		end = len(line)
	} else {
		for end < len(line) && !utf8.RuneStart(line[end]) {
			end++
		}
	}

	snippet := strings.TrimSpace(line[start:end])
	prefix := ""
	if start > 0 {
		prefix = "..."
	}
	suffix := ""
	if end < len(line) {
		suffix = "..."
	}
	return prefix + snippet + suffix
}

// MaxReadImageBytes caps image files read via read_file at 10 MiB.
const MaxReadImageBytes = 10 << 20

var readFileImageExts = map[string]bool{
	".png":  true,
	".jpg":  true,
	".jpeg": true,
	".webp": true,
	".gif":  true,
}

var readFileAllowedImageMIMEs = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/webp": true,
	"image/gif":  true,
}

// IsImagePath reports whether path has a supported image file extension.
func IsImagePath(path string) bool {
	return readFileImageExts[strings.ToLower(filepath.Ext(strings.TrimSpace(path)))]
}

func readImageResult(root *os.Root, relPath, displayPath string, fileSize int64) (string, error) {
	if fileSize > MaxReadImageBytes {
		return "", fmt.Errorf("image %q exceeds maximum size of %d bytes (got %d)", displayPath, MaxReadImageBytes, fileSize)
	}
	f, err := root.Open(relPath)
	if err != nil {
		return "", fmt.Errorf("failed to open image: %w", err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, MaxReadImageBytes+1))
	if err != nil {
		return "", fmt.Errorf("failed to read image: %w", err)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("image %q is empty", displayPath)
	}
	if len(data) > MaxReadImageBytes {
		return "", fmt.Errorf("image %q exceeds maximum size of %d bytes", displayPath, MaxReadImageBytes)
	}

	mimeType := http.DetectContentType(data)
	if semi := strings.IndexByte(mimeType, ';'); semi != -1 {
		mimeType = strings.TrimSpace(mimeType[:semi])
	}
	if !readFileAllowedImageMIMEs[mimeType] {
		return "", fmt.Errorf("unsupported image MIME type %q for %q (allowed: image/png, image/jpeg, image/webp, image/gif)", mimeType, displayPath)
	}

	payload := struct {
		Type      string `json:"type"`
		Path      string `json:"path"`
		MIMEType  string `json:"mime_type"`
		SizeBytes int    `json:"size_bytes"`
		Message   string `json:"message"`
	}{
		Type:      "image",
		Path:      filepath.ToSlash(relPath),
		MIMEType:  mimeType,
		SizeBytes: len(data),
		Message:   "Image loaded and attached for visual inspection.",
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// resolvePath canonicalizes target path and ensures it stays strictly within the workspace.
func resolvePath(workspace, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path cannot be empty")
	}

	absWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("failed to resolve workspace directory: %w", err)
	}
	absWorkspace = filepath.Clean(absWorkspace)

	var target string
	if filepath.IsAbs(path) {
		target = filepath.Clean(path)
	} else {
		target = filepath.Clean(filepath.Join(absWorkspace, path))
	}

	rel, err := filepath.Rel(absWorkspace, target)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("access denied: path %q is outside workspace directory", path)
	}

	return rel, nil
}

// Replace within the root rather than truncating a potentially hard-linked inode.
func replaceFile(root *os.Root, path string, data []byte) error {
	mode := os.FileMode(0644)
	info, err := root.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("expected a regular file")
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	name := filepath.Join(filepath.Dir(path), ".buddy-write-"+rand.Text())
	tmp, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(name) }()
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return root.Rename(name, path)
}
