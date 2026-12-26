package policy

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

var localRulesMu sync.Mutex

// PermissionDecision represents the outcome of evaluating permission rules.
type PermissionDecision string

const (
	// DecisionAllow permits the tool invocation without prompting.
	DecisionAllow PermissionDecision = "allow"
	// DecisionAsk requires interactive user approval before executing.
	DecisionAsk PermissionDecision = "ask"
	// DecisionDeny blocks the tool invocation unconditionally.
	DecisionDeny PermissionDecision = "deny"
)

const (
	globalPermissionsDir   = ".buddy"
	globalPermissionsFile  = "permissions.json"
	localPermissionsDir    = ".buddy"
	localPermissionsFile   = "permissions.local.json"
	maxRuleFileSizeBytes   = 1 << 20 // 1 MiB safety limit
)

// PermissionRules defines Claude Code-style allow, ask, and deny rules.
// Rules use "Tool(specifier)" syntax (for example "Bash(go test *)",
// "Read(.env)", "Read(secrets/**)", "WebFetch(domain:pkg.go.dev)") or a
// bare tool name (for example "Glob").
//
// Evaluation precedence is strictly: deny -> ask -> allow -> default (ask).
type PermissionRules struct {
	Allow []string `json:"allow,omitempty"`
	Ask   []string `json:"ask,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// Merge returns a new PermissionRules combining r and other, preserving order
// and removing duplicate entries within each decision bucket.
func (r PermissionRules) Merge(other PermissionRules) PermissionRules {
	return PermissionRules{
		Allow: mergeUnique(r.Allow, other.Allow),
		Ask:   mergeUnique(r.Ask, other.Ask),
		Deny:  mergeUnique(r.Deny, other.Deny),
	}
}

func mergeUnique(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, item := range list {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Evaluate checks a tool invocation against the rule set with strict
// precedence: deny -> ask -> allow -> default (ask).
func (r PermissionRules) Evaluate(tool, target string) PermissionDecision {
	canonTool := canonicalToolName(tool)
	if canonTool == "" {
		return DecisionAsk
	}
	if matchesAnyRule(r.Deny, canonTool, target) {
		return DecisionDeny
	}
	if matchesAnyRule(r.Ask, canonTool, target) {
		return DecisionAsk
	}
	if matchesAnyRule(r.Allow, canonTool, target) {
		return DecisionAllow
	}
	return DecisionAsk
}

func matchesAnyRule(rules []string, canonTool, target string) bool {
	for _, raw := range rules {
		ruleTool, spec, hasSpec, ok := ParseRule(raw)
		if !ok {
			continue
		}
		if ruleTool != canonTool {
			continue
		}
		if !hasSpec {
			return true
		}
		if matchSpecifier(canonTool, spec, target) {
			return true
		}
	}
	return false
}

// ParseRule parses a permission rule in "Tool(specifier)" or bare "Tool" form.
// The returned tool name is canonicalized (lowercase, mapping common aliases
// such as "Bash"->"bash", "Read"->"read_file", "WebFetch"->"web_fetch").
func ParseRule(rule string) (tool string, specifier string, hasSpec bool, ok bool) {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return "", "", false, false
	}
	openIdx := strings.IndexByte(rule, '(')
	if openIdx < 0 {
		if strings.ContainsAny(rule, " \t\r\n)") {
			return "", "", false, false
		}
		canon := canonicalToolName(rule)
		return canon, "", false, canon != ""
	}
	if !strings.HasSuffix(rule, ")") {
		return "", "", false, false
	}
	rawTool := strings.TrimSpace(rule[:openIdx])
	if rawTool == "" || strings.ContainsAny(rawTool, " \t\r\n") {
		return "", "", false, false
	}
	spec := strings.TrimSpace(rule[openIdx+1 : len(rule)-1])
	if spec == "" {
		return "", "", false, false
	}
	return canonicalToolName(rawTool), spec, true, true
}

func canonicalToolName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "bash", "shell":
		return "bash"
	case "read", "read_file":
		return "read_file"
	case "write", "write_file":
		return "write_file"
	case "edit", "edit_file":
		return "edit_file"
	case "applypatch", "apply_patch":
		return "apply_patch"
	case "glob":
		return "glob"
	case "grep", "search_files":
		return "search_files"
	case "ls", "list_directory":
		return "list_directory"
	case "webfetch", "web_fetch":
		return "web_fetch"
	case "todowrite", "todo_write":
		return "todo_write"
	default:
		return lower
	}
}

func matchSpecifier(canonTool, spec, target string) bool {
	if target == "" {
		return false
	}
	switch canonTool {
	case "bash":
		return matchBashPattern(spec, target)
	case "web_fetch":
		return matchWebFetchSpec(spec, target)
	case "read_file", "write_file", "edit_file", "apply_patch", "list_directory", "glob", "search_files":
		return matchPathSpec(spec, target)
	default:
		return matchSimpleGlob(spec, target)
	}
}

// matchBashPattern matches an exact bash command or a safe glob/prefix pattern
// (such as "go test *"). It rejects bare "*" and rejects shell chaining or
// redirection metacharacters inside wildcard captures.
func matchBashPattern(pattern, command string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || command == "" {
		return false
	}
	if !strings.Contains(pattern, "*") {
		return pattern == command
	}
	prefix := strings.TrimSpace(pattern[:strings.IndexByte(pattern, '*')])
	if prefix == "" {
		return false
	}
	return matchBashGlob(pattern, command)
}

func matchBashGlob(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	rest := s[len(parts[0]):]
	last := parts[len(parts)-1]
	if last != "" {
		if !strings.HasSuffix(rest, last) {
			return false
		}
		rest = rest[:len(rest)-len(last)]
	}
	for _, seg := range parts[1 : len(parts)-1] {
		if seg == "" {
			continue
		}
		idx := strings.Index(rest, seg)
		if idx < 0 {
			return false
		}
		if containsShellChainMeta(rest[:idx]) {
			return false
		}
		rest = rest[idx+len(seg):]
	}
	return !containsShellChainMeta(rest)
}

func containsShellChainMeta(s string) bool {
	return strings.ContainsAny(s, ";|&><`\n\r") || strings.Contains(s, "$(")
}

func matchWebFetchSpec(spec, target string) bool {
	if strings.HasPrefix(strings.ToLower(spec), "domain:") {
		domainPattern := strings.ToLower(strings.TrimSpace(spec[len("domain:"):]))
		if domainPattern == "" {
			return false
		}
		host := extractHost(target)
		if host == "" {
			return false
		}
		if strings.HasPrefix(domainPattern, "*.") {
			suffix := domainPattern[1:] // ".example.com"
			return strings.HasSuffix(host, suffix) && len(host) > len(suffix)
		}
		return host == domainPattern
	}
	return matchSimpleGlob(spec, target)
}

func extractHost(target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	if strings.Contains(target, "://") {
		u, err := url.Parse(target)
		if err != nil {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	if host, _, err := net.SplitHostPort(target); err == nil {
		return strings.ToLower(host)
	}
	// Strip any path suffix if a bare host/path was passed.
	if slash := strings.IndexByte(target, '/'); slash >= 0 {
		target = target[:slash]
	}
	return strings.ToLower(target)
}

func matchPathSpec(pattern, target string) bool {
	p := normalizeMatchPath(pattern)
	t := normalizeMatchPath(target)
	if p == "" || t == "" {
		return false
	}
	// A bare pattern without "/" matches either the full path or the basename.
	if !strings.Contains(p, "/") {
		if matchGlobStar(p, t) {
			return true
		}
		return matchGlobStar(p, path.Base(t))
	}
	return matchGlobStar(p, t)
}

func normalizeMatchPath(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	cleaned := path.Clean(s)
	if cleaned == "." {
		return ""
	}
	return cleaned
}

// matchGlobStar matches slash-separated paths with "*" (single segment) and
// "**" (zero or more segments).
func matchGlobStar(pattern, target string) bool {
	pSegs := strings.Split(pattern, "/")
	tSegs := strings.Split(target, "/")
	return matchSegments(pSegs, tSegs)
}

func matchSegments(pSegs, tSegs []string) bool {
	memo := make([][]int8, len(pSegs)+1)
	for i := range memo {
		memo[i] = make([]int8, len(tSegs)+1)
	}
	var dp func(i, j int) bool
	dp = func(i, j int) bool {
		if memo[i][j] != 0 {
			return memo[i][j] == 1
		}
		var res bool
		switch {
		case i == len(pSegs) && j == len(tSegs):
			res = true
		case i == len(pSegs):
			res = false
		case pSegs[i] == "**":
			// "**" matches zero segments or consumes one segment and stays on "**".
			res = dp(i+1, j) || (j < len(tSegs) && dp(i, j+1))
		case j == len(tSegs):
			res = false
		default:
			matched, err := path.Match(pSegs[i], tSegs[j])
			res = err == nil && matched && dp(i+1, j+1)
		}
		if res {
			memo[i][j] = 1
		} else {
			memo[i][j] = -1
		}
		return res
	}
	return dp(0, 0)
}

func matchSimpleGlob(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	rest := s[len(parts[0]):]
	last := parts[len(parts)-1]
	if last != "" {
		if !strings.HasSuffix(rest, last) {
			return false
		}
		rest = rest[:len(rest)-len(last)]
	}
	for _, seg := range parts[1 : len(parts)-1] {
		if seg == "" {
			continue
		}
		idx := strings.Index(rest, seg)
		if idx < 0 {
			return false
		}
		rest = rest[idx+len(seg):]
	}
	return true
}

// SuggestBashPrefixPattern generalizes a safe bash command into a reusable
// prefix wildcard pattern (for example "go test ./internal/tui/..." -> "go test *",
// "npm run test" -> "npm run *"). It returns "" when the command contains shell
// metacharacters, has too few tokens, or starts with a command that is unsafe
// to generalize.
func SuggestBashPrefixPattern(command string) string {
	command = strings.TrimSpace(command)
	if command == "" || containsShellChainMeta(command) {
		return ""
	}
	fields := strings.Fields(command)
	if len(fields) < 2 {
		return ""
	}
	first := strings.ToLower(fields[0])
	if isUnsafeToGeneralize(first) {
		return ""
	}
	// Reject commands containing literal wildcards in the base token.
	if strings.Contains(fields[0], "*") {
		return ""
	}

	if isSubcommandTool(first) {
		second := fields[1]
		if isPlainSubcommand(second) {
			return fields[0] + " " + second + " *"
		}
		return ""
	}
	return fields[0] + " *"
}

func isUnsafeToGeneralize(cmd string) bool {
	switch path.Base(cmd) {
	case "sudo", "su", "doas", "env", "sh", "bash", "zsh", "dash", "fish",
		"eval", "exec", "xargs", "rm", "rmdir", "dd", "chmod", "chown",
		"curl", "wget", "ssh", "scp", "rsync",
		"python", "python3", "node", "ruby", "perl", "php", "awk", "sed":
		return true
	}
	return false
}

func isSubcommandTool(cmd string) bool {
	switch path.Base(cmd) {
	case "go", "git", "npm", "pnpm", "yarn", "cargo", "docker", "podman",
		"kubectl", "helm", "terraform", "pip", "pip3", "uv", "poetry",
		"dotnet", "mvn", "gradle", "gh", "gcloud", "aws", "az", "bazel":
		return true
	}
	return false
}

func isPlainSubcommand(tok string) bool {
	if tok == "" || strings.HasPrefix(tok, "-") || strings.ContainsAny(tok, "/*?.=") {
		return false
	}
	return true
}

// LoadRules loads permission rules hierarchically from the global
// ~/.buddy/permissions.json and project .buddy/permissions.local.json
// (confined via os.OpenRoot(workspace) so symlinked .buddy cannot escape).
// Missing files are treated as empty rule sets.
func LoadRules(workspace string) (PermissionRules, error) {
	globalRules, err := LoadGlobalRules()
	if err != nil {
		return PermissionRules{}, err
	}
	if strings.TrimSpace(workspace) == "" {
		return globalRules, nil
	}
	localRules, err := LoadLocalRules(workspace)
	if err != nil {
		return PermissionRules{}, err
	}
	return globalRules.Merge(localRules), nil
}

// LoadGlobalRules loads permission rules from ~/.buddy/permissions.json.
func LoadGlobalRules() (PermissionRules, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return PermissionRules{}, nil
	}
	p := filepath.Join(home, globalPermissionsDir, globalPermissionsFile)
	return loadRulesFromPath(p)
}

func loadRulesFromPath(filePath string) (PermissionRules, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PermissionRules{}, nil
		}
		return PermissionRules{}, fmt.Errorf("read permission rules %s: %w", filePath, err)
	}
	return unmarshalRules(data, filePath)
}

// LoadLocalRules loads permission rules from <workspace>/.buddy/permissions.local.json
// using os.OpenRoot to prevent symlink escapes outside workspace.
func LoadLocalRules(workspace string) (PermissionRules, error) {
	localRulesMu.Lock()
	defer localRulesMu.Unlock()

	root, err := os.OpenRoot(workspace)
	if err != nil {
		return PermissionRules{}, fmt.Errorf("open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	rel := path.Join(localPermissionsDir, localPermissionsFile)
	data, err := root.ReadFile(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PermissionRules{}, nil
		}
		return PermissionRules{}, fmt.Errorf("read local permission rules %s: %w", rel, err)
	}
	return unmarshalRules(data, rel)
}

func unmarshalRules(data []byte, source string) (PermissionRules, error) {
	if len(data) > maxRuleFileSizeBytes {
		return PermissionRules{}, fmt.Errorf("permission rules %s exceeds %d bytes", source, maxRuleFileSizeBytes)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return PermissionRules{}, nil
	}
	var rules PermissionRules
	if err := json.Unmarshal(data, &rules); err != nil {
		return PermissionRules{}, fmt.Errorf("parse permission rules %s: %w", source, err)
	}
	return rules, nil
}

// SaveLocalRule appends rule to the given decision bucket in
// <workspace>/.buddy/permissions.local.json with deduplication, confined to
// workspace via os.OpenRoot, using an atomic 0600 temp-file rename.
func SaveLocalRule(workspace string, decision PermissionDecision, rule string) error {
	rule = strings.TrimSpace(rule)
	ruleTool, spec, hasSpec, ok := ParseRule(rule)
	if !ok {
		return fmt.Errorf("invalid permission rule %q", rule)
	}
	if ruleTool == "bash" && hasSpec && strings.Contains(spec, "*") {
		prefix := strings.TrimSpace(spec[:strings.IndexByte(spec, '*')])
		if prefix == "" {
			return fmt.Errorf("unsafe bash wildcard rule %q: concrete prefix required", rule)
		}
	}

	switch decision {
	case DecisionAllow, DecisionAsk, DecisionDeny:
	default:
		return fmt.Errorf("invalid permission decision %q (expected allow, ask, or deny)", decision)
	}

	localRulesMu.Lock()
	defer localRulesMu.Unlock()

	root, err := os.OpenRoot(workspace)
	if err != nil {
		return fmt.Errorf("open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if err := root.Mkdir(localPermissionsDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create %s directory: %w", localPermissionsDir, err)
	}

	rel := path.Join(localPermissionsDir, localPermissionsFile)
	var rules PermissionRules
	if existing, err := root.ReadFile(rel); err == nil {
		rules, err = unmarshalRules(existing, rel)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read local permission rules %s: %w", rel, err)
	}

	switch decision {
	case DecisionAllow:
		rules.Allow = mergeUnique(rules.Allow, []string{rule})
	case DecisionAsk:
		rules.Ask = mergeUnique(rules.Ask, []string{rule})
	case DecisionDeny:
		rules.Deny = mergeUnique(rules.Deny, []string{rule})
	}

	return writeLocalRulesAtomic(root, rules)
}

// RemoveLocalRule removes rule from the given decision bucket in
// <workspace>/.buddy/permissions.local.json, confined to workspace via
// os.OpenRoot, using an atomic 0600 temp-file rename. It returns true if the
// rule was found and removed.
func RemoveLocalRule(workspace string, decision PermissionDecision, rule string) (bool, error) {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return false, fmt.Errorf("invalid permission rule %q", rule)
	}
	switch decision {
	case DecisionAllow, DecisionAsk, DecisionDeny:
	default:
		return false, fmt.Errorf("invalid permission decision %q (expected allow, ask, or deny)", decision)
	}

	localRulesMu.Lock()
	defer localRulesMu.Unlock()

	root, err := os.OpenRoot(workspace)
	if err != nil {
		return false, fmt.Errorf("open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	rel := path.Join(localPermissionsDir, localPermissionsFile)
	existing, err := root.ReadFile(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read local permission rules %s: %w", rel, err)
	}
	rules, err := unmarshalRules(existing, rel)
	if err != nil {
		return false, err
	}

	var removed bool
	switch decision {
	case DecisionAllow:
		rules.Allow, removed = removeExactRule(rules.Allow, rule)
	case DecisionAsk:
		rules.Ask, removed = removeExactRule(rules.Ask, rule)
	case DecisionDeny:
		rules.Deny, removed = removeExactRule(rules.Deny, rule)
	}
	if !removed {
		return false, nil
	}

	if err := writeLocalRulesAtomic(root, rules); err != nil {
		return false, err
	}
	return true, nil
}

func removeExactRule(list []string, target string) ([]string, bool) {
	if len(list) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(list))
	removed := false
	for _, item := range list {
		if strings.TrimSpace(item) == target {
			removed = true
			continue
		}
		out = append(out, item)
	}
	if !removed {
		return list, false
	}
	if len(out) == 0 {
		return nil, true
	}
	return out, true
}

func writeLocalRulesAtomic(root *os.Root, rules PermissionRules) error {
	rel := path.Join(localPermissionsDir, localPermissionsFile)
	encoded, err := json.MarshalIndent(rules, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal permission rules: %w", err)
	}
	encoded = append(encoded, '\n')

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return fmt.Errorf("generate temp filename nonce: %w", err)
	}
	tmpRel := path.Join(localPermissionsDir, fmt.Sprintf(".%s.tmp-%d-%s", localPermissionsFile, os.Getpid(), hex.EncodeToString(nonce[:])))
	tmpFile, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temp permission file: %w", err)
	}
	if _, err := tmpFile.Write(encoded); err != nil {
		_ = tmpFile.Close()
		_ = root.Remove(tmpRel)
		return fmt.Errorf("write temp permission file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		_ = root.Remove(tmpRel)
		return fmt.Errorf("sync temp permission file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = root.Remove(tmpRel)
		return fmt.Errorf("close temp permission file: %w", err)
	}
	if err := root.Rename(tmpRel, rel); err != nil {
		_ = root.Remove(tmpRel)
		return fmt.Errorf("rename temp permission file: %w", err)
	}
	return nil
}
