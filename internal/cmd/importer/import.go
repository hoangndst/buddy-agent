// Package importer implements the 'buddy import' CLI subcommand for migrating
// configuration, rules, commands, agents, skills, and MCP servers from Claude
// Code, Codex, and Hermes into a Buddy workspace.
package importer

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/spf13/cobra"
)

const maxImportFileBytes = 2 << 20 // 2 MiB per imported file

// NewImportCmd constructs the 'buddy import' command.
func NewImportCmd(f *cmdutil.Factory) *cobra.Command {
	var (
		from   string
		dryRun bool
	)

	cmd := &cobra.Command{
		Use:   "import",
		Short: "Import rules, commands, agents, skills, and MCP servers from external tools",
		Long: `Import workspace configuration from Claude Code (--from claude),
Codex (--from codex), or Hermes (--from hermes).

Existing project files and MCP server entries are preserved and never overwritten.
Use --dry-run to preview what would be imported without modifying any files.`,
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			source := strings.ToLower(strings.TrimSpace(from))
			switch source {
			case "claude", "codex", "hermes":
			default:
				return fmt.Errorf("invalid --from value %q (expected claude, codex, or hermes)", from)
			}

			workDir, err := f.WorkDir()
			if err != nil {
				return fmt.Errorf("determine working directory: %w", err)
			}
			userHome, err := f.UserHome()
			if err != nil {
				return fmt.Errorf("determine user home directory: %w", err)
			}

			rep, err := runImport(source, workDir, userHome, dryRun)
			if err != nil {
				return err
			}
			printReport(f.IOStreams.Out, source, dryRun, rep)
			return nil
		},
	}

	cmd.Flags().StringVar(&from, "from", "", "Source tool to import from (claude, codex, or hermes)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print what would be imported without writing files")
	_ = cmd.MarkFlagRequired("from")

	return cmd
}

type importReport struct {
	Imported []string
	Skipped  []string
	Warnings []string
}

func runImport(source, workDir, userHome string, dryRun bool) (*importReport, error) {
	if strings.TrimSpace(workDir) == "" {
		return nil, errors.New("workspace directory cannot be empty")
	}
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return nil, fmt.Errorf("open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	rep := &importReport{}
	switch source {
	case "claude":
		if err := importClaude(root, workDir, userHome, dryRun, rep); err != nil {
			return nil, err
		}
	case "codex":
		if err := importCodex(root, userHome, dryRun, rep); err != nil {
			return nil, err
		}
	case "hermes":
		if err := importHermes(root, userHome, dryRun, rep); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported import source %q", source)
	}
	return rep, nil
}

func printReport(out io.Writer, source string, dryRun bool, rep *importReport) {
	prefix := ""
	if dryRun {
		prefix = "[dry-run] "
	}
	_, _ = fmt.Fprintf(out, "%sImport from %s:\n", prefix, source)
	if len(rep.Imported) == 0 && len(rep.Skipped) == 0 && len(rep.Warnings) == 0 {
		_, _ = fmt.Fprintf(out, "%s  Nothing found to import.\n", prefix)
		return
	}
	for _, item := range rep.Imported {
		if dryRun {
			_, _ = fmt.Fprintf(out, "%s  Would import: %s\n", prefix, item)
		} else {
			_, _ = fmt.Fprintf(out, "  Imported: %s\n", item)
		}
	}
	for _, item := range rep.Skipped {
		_, _ = fmt.Fprintf(out, "%s  Skipped: %s\n", prefix, item)
	}
	for _, warn := range rep.Warnings {
		_, _ = fmt.Fprintf(out, "%s  Warning: %s\n", prefix, warn)
	}
}

// --- Claude Code Importer ---

type claudeSettings struct {
	Permissions struct {
		Allow []string `json:"allow"`
		Ask   []string `json:"ask"`
		Deny  []string `json:"deny"`
	} `json:"permissions"`
}

func importClaude(root *os.Root, workDir, userHome string, dryRun bool, rep *importReport) error {
	// 1. Permission rules from .claude/settings.local.json (project) and ~/.claude/settings.json (global).
	if data, err := root.ReadFile(".claude/settings.local.json"); err == nil {
		if err := importClaudeSettingsData(data, ".claude/settings.local.json", workDir, dryRun, rep); err != nil {
			rep.Warnings = append(rep.Warnings, err.Error())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("read .claude/settings.local.json: %v", err))
	}

	if strings.TrimSpace(userHome) != "" {
		globalPath := filepath.Join(userHome, ".claude", "settings.json")
		if data, err := readExternalFile(globalPath); err == nil {
			if err := importClaudeSettingsData(data, "~/.claude/settings.json", workDir, dryRun, rep); err != nil {
				rep.Warnings = append(rep.Warnings, err.Error())
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("read %s: %v", globalPath, err))
		}
	}

	// 2. Commands: .claude/commands/*.md -> .buddy/commands/*.md
	if err := copyMarkdownDirFromRoot(root, ".claude/commands", ".buddy/commands", dryRun, rep); err != nil {
		rep.Warnings = append(rep.Warnings, err.Error())
	}

	// 3. Agents: .claude/agents/*.md -> .buddy/agents/*.md
	if err := copyMarkdownDirFromRoot(root, ".claude/agents", ".buddy/agents", dryRun, rep); err != nil {
		rep.Warnings = append(rep.Warnings, err.Error())
	}

	// 4. MCP servers: .mcp.json -> .buddy/mcp.json (merge, never overwrite existing server names)
	if data, err := root.ReadFile(".mcp.json"); err == nil {
		if len(data) > maxImportFileBytes {
			rep.Warnings = append(rep.Warnings, ".mcp.json exceeds size limit")
		} else {
			var cfg mcp.Config
			if err := json.Unmarshal(data, &cfg); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("parse .mcp.json: %v", err))
			} else if len(cfg.MCPServers) > 0 {
				if err := mergeMCPServersIntoRoot(root, cfg.MCPServers, ".mcp.json", dryRun, rep); err != nil {
					return err
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("read .mcp.json: %v", err))
	}

	return nil
}

func importClaudeSettingsData(data []byte, source, workDir string, dryRun bool, rep *importReport) error {
	if len(data) > maxImportFileBytes {
		return fmt.Errorf("%s exceeds size limit", source)
	}
	var settings claudeSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return fmt.Errorf("parse %s: %w", source, err)
	}
	buckets := []struct {
		decision policy.PermissionDecision
		rules    []string
	}{
		{policy.DecisionAllow, settings.Permissions.Allow},
		{policy.DecisionAsk, settings.Permissions.Ask},
		{policy.DecisionDeny, settings.Permissions.Deny},
	}
	for _, b := range buckets {
		for _, rule := range b.rules {
			rule = strings.TrimSpace(rule)
			if rule == "" {
				continue
			}
			label := fmt.Sprintf("rule %s:%s (from %s)", b.decision, rule, source)
			if dryRun {
				rep.Imported = append(rep.Imported, label)
				continue
			}
			if err := policy.SaveLocalRule(workDir, b.decision, rule); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("skipped %s: %v", label, err))
				continue
			}
			rep.Imported = append(rep.Imported, label)
		}
	}
	return nil
}

// --- Codex Importer ---

func importCodex(root *os.Root, userHome string, dryRun bool, rep *importReport) error {
	if strings.TrimSpace(userHome) == "" {
		return nil
	}

	// 1. ~/.codex/config.toml -> MCP servers into .buddy/mcp.json
	tomlPath := filepath.Join(userHome, ".codex", "config.toml")
	if data, err := readExternalFile(tomlPath); err == nil {
		servers := parseCodexMCPTOML(string(data))
		if len(servers) > 0 {
			if err := mergeMCPServersIntoRoot(root, servers, "~/.codex/config.toml", dryRun, rep); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("read %s: %v", tomlPath, err))
	}

	// 2. ~/.codex/AGENTS.md -> AGENTS.md (only if destination doesn't exist)
	agentsPath := filepath.Join(userHome, ".codex", "AGENTS.md")
	if data, err := readExternalFile(agentsPath); err == nil {
		if err := writeFileIfAbsent(root, "AGENTS.md", data, "~/.codex/AGENTS.md", dryRun, rep); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("read %s: %v", agentsPath, err))
	}

	// 3. ~/.codex/prompts/*.md -> .buddy/commands/*.md
	promptsDir := filepath.Join(userHome, ".codex", "prompts")
	if err := copyMarkdownDirFromExternal(root, promptsDir, ".buddy/commands", "~/.codex/prompts", dryRun, rep); err != nil {
		rep.Warnings = append(rep.Warnings, err.Error())
	}

	return nil
}

// parseCodexMCPTOML is a lightweight pure-Go TOML parser extracting
// [mcp_servers.<name>] and [mcp_servers.<name>.env] sections.
func parseCodexMCPTOML(content string) map[string]mcp.ServerConfig {
	servers := make(map[string]mcp.ServerConfig)
	var (
		currentName string
		inEnv       bool
	)

	lines := strings.Split(content, "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			header := strings.TrimSpace(line[1 : len(line)-1])
			currentName, inEnv = parseMCPTableHeader(header)
			if currentName != "" {
				if _, ok := servers[currentName]; !ok {
					servers[currentName] = mcp.ServerConfig{}
				}
			}
			continue
		}
		if currentName == "" {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = unquoteTOMLKey(strings.TrimSpace(key))
		val = strings.TrimSpace(val)

		srv := servers[currentName]
		if inEnv {
			if srv.Env == nil {
				srv.Env = make(map[string]string)
			}
			srv.Env[key] = unquoteTOMLString(val)
			servers[currentName] = srv
			continue
		}

		switch key {
		case "command":
			srv.Command = unquoteTOMLString(val)
		case "args":
			srv.Args = parseTOMLStringArray(val)
		case "url":
			srv.URL = unquoteTOMLString(val)
		case "cwd":
			srv.Cwd = unquoteTOMLString(val)
		case "env":
			if envMap := parseTOMLInlineTable(val); len(envMap) > 0 {
				if srv.Env == nil {
					srv.Env = make(map[string]string)
				}
				for k, v := range envMap {
					srv.Env[k] = v
				}
			}
		}
		servers[currentName] = srv
	}

	return servers
}

func parseMCPTableHeader(header string) (name string, isEnv bool) {
	if !strings.HasPrefix(header, "mcp_servers.") {
		return "", false
	}
	rest := strings.TrimPrefix(header, "mcp_servers.")
	if rest == "" {
		return "", false
	}
	if strings.HasSuffix(rest, ".env") {
		base := strings.TrimSuffix(rest, ".env")
		return unquoteTOMLKey(strings.TrimSpace(base)), true
	}
	return unquoteTOMLKey(strings.TrimSpace(rest)), false
}

func stripTOMLComment(line string) string {
	var inSingle, inDouble, escaped bool
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if ch == '#' && !inSingle && !inDouble {
			return line[:i]
		}
	}
	return line
}

func unquoteTOMLKey(s string) string {
	return unquoteTOMLString(s)
}

func unquoteTOMLString(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var out string
		if err := json.Unmarshal([]byte(s), &out); err == nil {
			return out
		}
		return s[1 : len(s)-1]
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	return s
}

func parseTOMLStringArray(s string) []string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		return nil
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return nil
	}
	parts := splitTOMLTopLevel(inner, ',')
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, unquoteTOMLString(p))
	}
	return out
}

func parseTOMLInlineTable(s string) map[string]string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return nil
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return nil
	}
	out := make(map[string]string)
	for _, pair := range splitTOMLTopLevel(inner, ',') {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		out[unquoteTOMLKey(strings.TrimSpace(k))] = unquoteTOMLString(strings.TrimSpace(v))
	}
	return out
}

func splitTOMLTopLevel(s string, sep byte) []string {
	var (
		parts    []string
		start    int
		inSingle bool
		inDouble bool
		escaped  bool
	)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if ch == sep && !inSingle && !inDouble {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// --- Hermes Importer ---

func importHermes(root *os.Root, userHome string, dryRun bool, rep *importReport) error {
	if strings.TrimSpace(userHome) == "" {
		return nil
	}

	// 1. ~/.hermes/skills/*.md -> skills/*.md
	skillsDir := filepath.Join(userHome, ".hermes", "skills")
	if err := copyMarkdownDirFromExternal(root, skillsDir, "skills", "~/.hermes/skills", dryRun, rep); err != nil {
		rep.Warnings = append(rep.Warnings, err.Error())
	}

	// 2. ~/.hermes/MEMORY.md -> MEMORY.md (never overwrite existing file)
	memPath := filepath.Join(userHome, ".hermes", "MEMORY.md")
	if data, err := readExternalFile(memPath); err == nil {
		if err := writeFileIfAbsent(root, "MEMORY.md", data, "~/.hermes/MEMORY.md", dryRun, rep); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("read %s: %v", memPath, err))
	}

	return nil
}

// --- Safe Root-Confined File Helpers ---

func copyMarkdownDirFromRoot(root *os.Root, srcDir, dstDir string, dryRun bool, rep *importReport) error {
	f, err := root.Open(srcDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open %s: %w", srcDir, err)
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return fmt.Errorf("read dir %s: %w", srcDir, err)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			continue
		}
		srcRel := path.Join(srcDir, entry.Name())
		dstRel := path.Join(dstDir, entry.Name())
		data, err := root.ReadFile(srcRel)
		if err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("read %s: %v", srcRel, err))
			continue
		}
		if len(data) > maxImportFileBytes {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s exceeds size limit", srcRel))
			continue
		}
		if err := writeFileIfAbsent(root, dstRel, data, srcRel, dryRun, rep); err != nil {
			return err
		}
	}
	return nil
}

func copyMarkdownDirFromExternal(root *os.Root, srcDir, dstDir, displaySrc string, dryRun bool, rep *importReport) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read dir %s: %w", displaySrc, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			continue
		}
		fullPath := filepath.Join(srcDir, entry.Name())
		data, err := readExternalFile(fullPath)
		if err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("read %s: %v", path.Join(displaySrc, entry.Name()), err))
			continue
		}
		dstRel := path.Join(dstDir, entry.Name())
		if err := writeFileIfAbsent(root, dstRel, data, path.Join(displaySrc, entry.Name()), dryRun, rep); err != nil {
			return err
		}
	}
	return nil
}

func readExternalFile(fullPath string) ([]byte, error) {
	info, err := os.Stat(fullPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", fullPath)
	}
	if info.Size() > maxImportFileBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", fullPath, maxImportFileBytes)
	}
	return os.ReadFile(fullPath)
}

func mkdirAllRoot(root *os.Root, relDir string) error {
	relDir = path.Clean(relDir)
	if relDir == "." || relDir == "" {
		return nil
	}
	parts := strings.Split(relDir, "/")
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur = path.Join(cur, p)
		}
		if err := root.Mkdir(cur, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create directory %s: %w", cur, err)
		}
	}
	return nil
}

func writeFileIfAbsent(root *os.Root, dstRel string, data []byte, source string, dryRun bool, rep *importReport) error {
	dstRel = path.Clean(dstRel)
	if _, err := root.Stat(dstRel); err == nil {
		rep.Skipped = append(rep.Skipped, fmt.Sprintf("%s (already exists)", dstRel))
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", dstRel, err)
	}

	label := fmt.Sprintf("%s (from %s)", dstRel, source)
	if dryRun {
		rep.Imported = append(rep.Imported, label)
		return nil
	}

	if err := mkdirAllRoot(root, path.Dir(dstRel)); err != nil {
		return err
	}
	if err := writeAtomicRoot(root, dstRel, data, 0o600); err != nil {
		return err
	}
	rep.Imported = append(rep.Imported, label)
	return nil
}

func mergeMCPServersIntoRoot(root *os.Root, incoming map[string]mcp.ServerConfig, source string, dryRun bool, rep *importReport) error {
	rel := path.Join(".buddy", "mcp.json")
	cfg := mcp.Config{MCPServers: make(map[string]mcp.ServerConfig)}

	if existing, err := root.ReadFile(rel); err == nil {
		if len(strings.TrimSpace(string(existing))) > 0 {
			if err := json.Unmarshal(existing, &cfg); err != nil {
				return fmt.Errorf("parse existing %s: %w", rel, err)
			}
		}
		if cfg.MCPServers == nil {
			cfg.MCPServers = make(map[string]mcp.ServerConfig)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", rel, err)
	}

	names := make([]string, 0, len(incoming))
	for name := range incoming {
		names = append(names, name)
	}
	sort.Strings(names)

	changed := false
	for _, name := range names {
		if _, exists := cfg.MCPServers[name]; exists {
			rep.Skipped = append(rep.Skipped, fmt.Sprintf("mcp server %q (already exists in %s)", name, rel))
			continue
		}
		cfg.MCPServers[name] = incoming[name]
		rep.Imported = append(rep.Imported, fmt.Sprintf("mcp server %q -> %s (from %s)", name, rel, source))
		changed = true
	}

	if !changed || dryRun {
		return nil
	}

	if err := mkdirAllRoot(root, ".buddy"); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(mcp.Config{MCPServers: cfg.MCPServers}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", rel, err)
	}
	encoded = append(encoded, '\n')
	return writeAtomicRoot(root, rel, encoded, 0o600)
}

func writeAtomicRoot(root *os.Root, rel string, data []byte, perm os.FileMode) error {
	dir := path.Dir(rel)
	base := path.Base(rel)
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return fmt.Errorf("generate temp nonce: %w", err)
	}
	tmpName := fmt.Sprintf(".%s.tmp-%d-%s", base, os.Getpid(), hex.EncodeToString(nonce[:]))
	tmpRel := tmpName
	if dir != "." && dir != "" {
		tmpRel = path.Join(dir, tmpName)
	}

	f, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("create temp file %s: %w", tmpRel, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpRel)
		return fmt.Errorf("write temp file %s: %w", tmpRel, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpRel)
		return fmt.Errorf("sync temp file %s: %w", tmpRel, err)
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpRel)
		return fmt.Errorf("close temp file %s: %w", tmpRel, err)
	}
	if err := root.Rename(tmpRel, rel); err != nil {
		_ = root.Remove(tmpRel)
		return fmt.Errorf("rename temp file %s -> %s: %w", tmpRel, rel, err)
	}
	return nil
}
