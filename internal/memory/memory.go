// Package memory handles file-backed persona, hierarchical project instructions,
// durable notes, and progressive-disclosure procedural skills.
package memory

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed prompts/default_soul.md
var defaultSoulPrompt string

const (
	// MaxMemoryBytes caps the size of MEMORY.md before automatic consolidation trims oldest entries.
	MaxMemoryBytes = 16 * 1024
	// MaxInstructionFileBytes caps the size of any single AGENTS.md or CLAUDE.md file.
	MaxInstructionFileBytes = 32 * 1024
	// MaxTotalInstructionBytes caps the combined size of all loaded instruction files.
	MaxTotalInstructionBytes = 64 * 1024
	// instructionTruncatedNotice is appended when an instruction file exceeds its budget.
	instructionTruncatedNotice = "\n... [truncated to stay within instruction budget]\n"
)

var instructionFileNames = []string{"AGENTS.md", "CLAUDE.md"}

// InstructionFile represents a discovered project instruction file (AGENTS.md or CLAUDE.md).
type InstructionFile struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Manager coordinates file-backed identity, project instructions, durable memory,
// and progressive-disclosure skills.
type Manager struct {
	workspace string
	activeDir string
}

// NewManager creates a memory manager anchored at workspace.
func NewManager(workspace string) *Manager {
	return &Manager{workspace: workspace}
}

// SetActiveDir configures an optional subdirectory (relative to workspace or absolute
// within workspace) used to build the hierarchical AGENTS.md / CLAUDE.md chain.
func (m *Manager) SetActiveDir(dir string) {
	m.activeDir = dir
}

// WithActiveDir returns a shallow copy of Manager scoped to the given active subdirectory.
func (m *Manager) WithActiveDir(dir string) *Manager {
	return &Manager{
		workspace: m.workspace,
		activeDir: dir,
	}
}

// LoadSystemPrompt combines SOUL.md, USER.md, MEMORY.md, hierarchical project
// instructions (AGENTS.md / CLAUDE.md), and a compact index of available skills.
func (m *Manager) LoadSystemPrompt() (string, error) {
	root, err := os.OpenRoot(m.workspace)
	if os.IsNotExist(err) {
		return strings.TrimSpace(defaultSoulPrompt), nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	var sb strings.Builder

	// 1. Core Identity & Directives (SOUL.md)
	soulContent, err := root.ReadFile("SOUL.md")
	if err != nil {
		if os.IsNotExist(err) {
			sb.WriteString(strings.TrimSpace(defaultSoulPrompt))
			sb.WriteString("\n\n")
		} else {
			return "", fmt.Errorf("failed to read SOUL.md: %w", err)
		}
	} else {
		sb.Write(soulContent)
		sb.WriteString("\n\n")
	}

	// 2. User Context (USER.md)
	if userContent, err := root.ReadFile("USER.md"); err == nil && len(userContent) > 0 {
		sb.WriteString("## User Context & Environment\n")
		sb.Write(userContent)
		sb.WriteString("\n\n")
	}

	// 3. Durable Memory / Scratchpad (MEMORY.md)
	if memoryContent, err := root.ReadFile("MEMORY.md"); err == nil && len(memoryContent) > 0 {
		sb.WriteString("## Persistent Memory & Project Facts\n")
		sb.Write(memoryContent)
		sb.WriteString("\n\n")
	}

	// 4. Hierarchical Project Instructions (AGENTS.md / CLAUDE.md)
	if instructions, err := m.loadInstructionsFromRoot(root, m.activeDir); err == nil && len(instructions) > 0 {
		sb.WriteString("## Project Instructions\n")
		for _, inst := range instructions {
			sb.WriteString(fmt.Sprintf("### %s\n%s\n\n", inst.Path, inst.Content))
		}
	}

	// 5. Progressive-disclosure skill index (load bodies on demand via LoadSkill / load_skill)
	skills, err := loadSkills(root)
	if err == nil && len(skills) > 0 {
		sb.WriteString("## Available Procedural Skills\n")
		sb.WriteString(FormatSkillIndex(skills))
		sb.WriteString("\n\n")
	}

	return strings.TrimSpace(sb.String()), nil
}

// LoadInstructions discovers and loads AGENTS.md and CLAUDE.md from the workspace root
// down to the optional subdirectory (or the manager's configured activeDir).
// All reads are confined to the workspace root via os.OpenRoot and bounded in size.
func (m *Manager) LoadInstructions(subDir ...string) ([]InstructionFile, error) {
	root, err := os.OpenRoot(m.workspace)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	target := m.activeDir
	if len(subDir) > 0 {
		target = subDir[0]
	}
	return m.loadInstructionsFromRoot(root, target)
}

func (m *Manager) loadInstructionsFromRoot(root *os.Root, subDir string) ([]InstructionFile, error) {
	dirs, err := m.instructionDirChain(subDir)
	if err != nil {
		return nil, err
	}

	var result []InstructionFile
	seen := make(map[string]struct{})
	remainingBudget := MaxTotalInstructionBytes

	for _, dir := range dirs {
		if remainingBudget <= 0 {
			break
		}
		for _, name := range instructionFileNames {
			if remainingBudget <= 0 {
				break
			}
			relPath := name
			if dir != "" && dir != "." {
				relPath = path.Join(dir, name)
			}
			if _, ok := seen[relPath]; ok {
				continue
			}

			raw, err := root.ReadFile(relPath)
			if err != nil {
				continue
			}
			text := strings.TrimSpace(string(raw))
			if text == "" {
				continue
			}

			seen[relPath] = struct{}{}
			limit := MaxInstructionFileBytes
			if remainingBudget < limit {
				limit = remainingBudget
			}
			truncated := false
			if len(text) > limit {
				text = strings.TrimSpace(text[:limit]) + instructionTruncatedNotice
				truncated = true
			}
			remainingBudget -= len(text)
			result = append(result, InstructionFile{
				Path:      relPath,
				Content:   text,
				Truncated: truncated,
			})
		}
	}

	return result, nil
}

// instructionDirChain returns cleaned slash-separated directory paths from the
// workspace root (".") down to subDir. Any path escaping the workspace root is rejected.
func (m *Manager) instructionDirChain(subDir string) ([]string, error) {
	dirs := []string{"."}
	trimmed := strings.TrimSpace(subDir)
	if trimmed == "" || trimmed == "." {
		return dirs, nil
	}

	var rel string
	if filepath.IsAbs(trimmed) {
		absWorkspace, err := filepath.Abs(m.workspace)
		if err != nil {
			return nil, fmt.Errorf("resolve workspace path: %w", err)
		}
		absTarget, err := filepath.Abs(trimmed)
		if err != nil {
			return nil, fmt.Errorf("resolve active directory path: %w", err)
		}
		rel, err = filepath.Rel(absWorkspace, absTarget)
		if err != nil {
			return nil, fmt.Errorf("active directory outside workspace: %w", err)
		}
	} else {
		rel = filepath.Clean(trimmed)
	}

	if rel == "." || rel == "" {
		return dirs, nil
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.HasPrefix(rel, "../") {
		return nil, fmt.Errorf("access denied: active directory %q escapes workspace root", subDir)
	}

	slashRel := filepath.ToSlash(rel)
	parts := strings.Split(slashRel, "/")
	current := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return nil, fmt.Errorf("access denied: active directory %q escapes workspace root", subDir)
		}
		if current == "" {
			current = p
		} else {
			current = current + "/" + p
		}
		dirs = append(dirs, current)
	}
	return dirs, nil
}

// Skill represents a learned procedural capability.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Path        string `json:"path,omitempty"`
	Content     string `json:"content,omitempty"`
}

// LoadSkills scans the skills/ directory for legacy skills/*.md files and
// folder-based skills/<name>/SKILL.md files, returning full skill definitions.
func (m *Manager) LoadSkills() ([]Skill, error) {
	root, err := os.OpenRoot(m.workspace)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return loadSkills(root)
}

// ListSkills returns metadata-only skill entries (Content omitted) for progressive disclosure.
func (m *Manager) ListSkills() ([]Skill, error) {
	skills, err := m.LoadSkills()
	if err != nil {
		return nil, err
	}
	res := make([]Skill, len(skills))
	for i, s := range skills {
		res[i] = Skill{
			Name:        s.Name,
			Description: s.Description,
			Path:        s.Path,
		}
	}
	return res, nil
}

// LoadSkill loads a single skill by name, normalized slug, or filename stem.
func (m *Manager) LoadSkill(name string) (*Skill, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, errors.New("skill name cannot be empty")
	}
	if strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
		return nil, fmt.Errorf("invalid skill name %q: must not contain path separators or traversal sequences", name)
	}

	skills, err := m.LoadSkills()
	if err != nil {
		return nil, err
	}
	targetSlug := normalizeSkillSlug(trimmed)
	for i := range skills {
		s := &skills[i]
		if strings.EqualFold(s.Name, trimmed) || normalizeSkillSlug(s.Name) == targetSlug {
			return s, nil
		}
		if s.Path != "" {
			base := path.Base(s.Path)
			if strings.EqualFold(base, "SKILL.md") {
				dirName := path.Base(path.Dir(s.Path))
				if strings.EqualFold(dirName, trimmed) || normalizeSkillSlug(dirName) == targetSlug {
					return s, nil
				}
			} else {
				stem := strings.TrimSuffix(base, ".md")
				if strings.EqualFold(stem, trimmed) || normalizeSkillSlug(stem) == targetSlug {
					return s, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("skill %q not found", trimmed)
}

// FormatSkillIndex renders a compact progressive-disclosure index of skills
// suitable for injection into the system prompt.
func FormatSkillIndex(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Use `load_skill` to load the full instructions for a skill when needed.\n")
	for _, s := range skills {
		desc := strings.TrimSpace(s.Description)
		if desc == "" {
			desc = "Procedural skill"
		}
		if s.Path != "" {
			sb.WriteString(fmt.Sprintf("- **%s**: %s (`%s`)\n", s.Name, desc, s.Path))
		} else {
			sb.WriteString(fmt.Sprintf("- **%s**: %s\n", s.Name, desc))
		}
	}
	return strings.TrimSpace(sb.String())
}

func loadSkills(root *os.Root) ([]Skill, error) {
	const skillsDir = "skills"
	entries, err := fs.ReadDir(root.FS(), skillsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var skills []Skill
	for _, entry := range entries {
		if entry.IsDir() {
			relPath := path.Join(skillsDir, entry.Name(), "SKILL.md")
			content, err := root.ReadFile(relPath)
			if err != nil {
				continue
			}
			skills = append(skills, parseSkillFile(entry.Name(), relPath, string(content)))
			continue
		}
		if strings.HasSuffix(entry.Name(), ".md") {
			relPath := path.Join(skillsDir, entry.Name())
			content, err := root.ReadFile(relPath)
			if err != nil {
				continue
			}
			fallbackName := strings.TrimSuffix(entry.Name(), ".md")
			skills = append(skills, parseSkillFile(fallbackName, relPath, string(content)))
		}
	}

	sort.Slice(skills, func(i, j int) bool {
		if skills[i].Name != skills[j].Name {
			return skills[i].Name < skills[j].Name
		}
		return skills[i].Path < skills[j].Path
	})
	return skills, nil
}

func parseSkillFile(fallbackName, relPath, raw string) Skill {
	trimmed := strings.TrimSpace(raw)
	fmName, fmDesc, body := parseFrontmatter(trimmed)

	name := strings.TrimSpace(fmName)
	if name == "" {
		name = fallbackName
	}

	desc := strings.TrimSpace(fmDesc)
	if desc == "" {
		desc = firstSummaryLine(body)
	}

	return Skill{
		Name:        name,
		Description: desc,
		Path:        relPath,
		Content:     trimmed,
	}
}

func parseFrontmatter(content string) (name, description, body string) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", "", normalized
	}
	rest := normalized[len("---\n"):]
	endIdx := strings.Index(rest, "\n---")
	if endIdx < 0 {
		return "", "", normalized
	}

	fm := rest[:endIdx]
	after := rest[endIdx+len("\n---"):]
	body = strings.TrimLeft(after, "\n")

	lines := strings.Split(fm, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)

		// Handle simple YAML block scalars (> or |)
		if val == ">" || val == "|" || val == ">-" || val == "|-" {
			var blockParts []string
			for i+1 < len(lines) {
				next := lines[i+1]
				if len(next) == 0 || (next[0] != ' ' && next[0] != '\t') {
					break
				}
				i++
				blockParts = append(blockParts, strings.TrimSpace(next))
			}
			val = strings.Join(blockParts, " ")
		} else {
			val = unquoteYAMLValue(val)
		}

		switch key {
		case "name":
			name = val
		case "description":
			description = val
		}
	}
	return name, description, body
}

func unquoteYAMLValue(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return strings.TrimSpace(v[1 : len(v)-1])
		}
	}
	return v
}

func firstSummaryLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		trimmed = strings.TrimLeft(trimmed, "#")
		trimmed = strings.TrimSpace(trimmed)
		if trimmed == "" {
			continue
		}
		const maxLen = 140
		if len(trimmed) > maxLen {
			return trimmed[:maxLen-3] + "..."
		}
		return trimmed
	}
	return ""
}

func normalizeSkillSlug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.TrimSuffix(s, ".md")
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ReplaceAll(s, "_", "-")
	return s
}

// AppendMemory appends a durable note or finding to MEMORY.md, confined to the
// workspace root via os.OpenRoot. Automatically runs ConsolidateMemory when
// MEMORY.md exceeds MaxMemoryBytes.
func (m *Manager) AppendMemory(entry string) (err error) {
	if err := os.MkdirAll(m.workspace, 0755); err != nil {
		return fmt.Errorf("failed to ensure workspace directory: %w", err)
	}
	root, err := os.OpenRoot(m.workspace)
	if err != nil {
		return fmt.Errorf("failed to open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	f, err := root.OpenFile("MEMORY.md", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open MEMORY.md: %w", err)
	}

	trimmed := strings.TrimSpace(entry)
	if _, err := fmt.Fprintf(f, "\n- %s\n", trimmed); err != nil {
		_ = f.Close()
		return fmt.Errorf("failed to write to MEMORY.md: %w", err)
	}
	var size int64
	if info, statErr := f.Stat(); statErr == nil {
		size = info.Size()
	}
	if closeErr := f.Close(); closeErr != nil {
		return fmt.Errorf("failed to close MEMORY.md: %w", closeErr)
	}

	if size > MaxMemoryBytes {
		return m.consolidateMemoryFromRoot(root)
	}
	return nil
}

// ConsolidateMemory deduplicates repeated bullet lines in MEMORY.md and trims
// oldest bullet entries when the file exceeds MaxMemoryBytes, writing the
// result atomically via os.OpenRoot.
func (m *Manager) ConsolidateMemory() error {
	root, err := os.OpenRoot(m.workspace)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()
	return m.consolidateMemoryFromRoot(root)
}

func (m *Manager) consolidateMemoryFromRoot(root *os.Root) error {
	raw, err := root.ReadFile("MEMORY.md")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to read MEMORY.md: %w", err)
	}

	consolidated := consolidateMemoryContent(string(raw), MaxMemoryBytes)
	if consolidated == string(raw) {
		return nil
	}

	tmpName := fmt.Sprintf(".MEMORY.md.tmp.%d", os.Getpid())
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("failed to create temp MEMORY.md: %w", err)
	}
	if _, err := f.WriteString(consolidated); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return fmt.Errorf("failed to write temp MEMORY.md: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpName)
		return fmt.Errorf("failed to close temp MEMORY.md: %w", err)
	}
	if err := root.Rename(tmpName, "MEMORY.md"); err != nil {
		_ = root.Remove(tmpName)
		return fmt.Errorf("failed to replace MEMORY.md atomically: %w", err)
	}
	return nil
}

func consolidateMemoryContent(raw string, maxBytes int) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	// 1. Deduplicate repeated bullet lines, keeping the most recent occurrence.
	lastSeen := make(map[string]int)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- ") {
			lastSeen[trimmed] = i
		}
	}

	deduped := make([]string, 0, len(lines))
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- ") {
			if lastSeen[trimmed] != i {
				continue
			}
		}
		deduped = append(deduped, line)
	}

	// Collapse consecutive blank lines left after deduplication.
	collapsed := collapseBlankLines(deduped)
	out := strings.Join(collapsed, "\n")
	if len(out) <= maxBytes {
		return out
	}

	// 2. Trim oldest bullet lines until within maxBytes.
	for len(out) > maxBytes {
		dropIdx := -1
		for i, line := range collapsed {
			if strings.HasPrefix(strings.TrimSpace(line), "- ") {
				dropIdx = i
				break
			}
		}
		if dropIdx < 0 {
			break
		}
		collapsed = append(collapsed[:dropIdx], collapsed[dropIdx+1:]...)
		collapsed = collapseBlankLines(collapsed)
		out = strings.Join(collapsed, "\n")
	}

	// 3. Final safety cap if non-bullet content alone exceeds maxBytes.
	if len(out) > maxBytes {
		out = strings.TrimSpace(out[:maxBytes])
	}
	return out
}

func collapseBlankLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	prevBlank := false
	for _, line := range lines {
		isBlank := strings.TrimSpace(line) == ""
		if isBlank && prevBlank {
			continue
		}
		out = append(out, line)
		prevBlank = isBlank
	}
	return out
}

// SaveSkill saves a procedural skill to skills/<name>.md using os.OpenRoot confinement.
func (m *Manager) SaveSkill(name, content string) error {
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return errors.New("skill name cannot be empty")
	}

	// Reject path separators and traversal attempts
	if strings.ContainsAny(trimmedName, `/\`) || strings.Contains(trimmedName, "..") {
		return fmt.Errorf("invalid skill name %q: must not contain path separators or traversal sequences", name)
	}

	if err := os.MkdirAll(m.workspace, 0755); err != nil {
		return fmt.Errorf("failed to ensure workspace directory: %w", err)
	}
	root, err := os.OpenRoot(m.workspace)
	if err != nil {
		return fmt.Errorf("failed to open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if err := root.MkdirAll("skills", 0755); err != nil {
		return fmt.Errorf("failed to create skills directory: %w", err)
	}

	safeName := strings.ToLower(strings.ReplaceAll(trimmedName, " ", "-"))
	if !strings.HasSuffix(safeName, ".md") {
		safeName += ".md"
	}
	if strings.ContainsAny(safeName, `/\`) || strings.Contains(safeName, "..") {
		return fmt.Errorf("access denied: skill name %q escapes skills directory", name)
	}

	targetPath := path.Join("skills", safeName)
	data := []byte(strings.TrimSpace(content) + "\n")
	if err := root.WriteFile(targetPath, data, 0644); err != nil {
		return fmt.Errorf("failed to write skill file: %w", err)
	}
	return nil
}

// DeleteSkill removes a legacy skills/<name>.md file or folder-based skills/<name>/ directory.
func (m *Manager) DeleteSkill(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("skill name cannot be empty")
	}
	if strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
		return fmt.Errorf("invalid skill name %q: must not contain path separators or traversal sequences", name)
	}

	skill, err := m.LoadSkill(trimmed)
	if err != nil {
		return err
	}

	root, err := os.OpenRoot(m.workspace)
	if err != nil {
		return fmt.Errorf("failed to open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if strings.EqualFold(path.Base(skill.Path), "SKILL.md") {
		return root.RemoveAll(path.Dir(skill.Path))
	}
	return root.Remove(skill.Path)
}
