package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

// ApprovalArguments prepares the displayed arguments and any required replacement
// for dispatch. Bash's strict parser rejects ambiguous command fields.
func ApprovalArguments(tool string, raw json.RawMessage) (map[string]any, json.RawMessage, error) {
	args := make(map[string]any)
	if tool == "bash" {
		parsed, err := tools.ParseBashArgs(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("decode bash tool arguments for approval: %w", err)
		}
		args["command"] = parsed.Command
		if parsed.Background {
			args["background"] = true
		}
		if len(raw) > 0 {
			var extra map[string]any
			if json.Unmarshal(raw, &extra) == nil {
				if timeoutVal, ok := extra["timeout"]; ok && timeoutVal != nil {
					args["timeout"] = timeoutVal
				}
			}
		}
		canonical, err := json.Marshal(args)
		return args, canonical, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, nil, fmt.Errorf("decode %s arguments for approval: %w", tool, err)
		}
	}
	return args, nil, nil
}

// ValidateBashCommandPattern checks that pattern is either an exact match for
// command or a safe prefix/glob pattern (e.g. "go test *") that matches command
// without allowing unrestricted wildcards.
func ValidateBashCommandPattern(pattern, command string) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return errors.New("bash session authorization pattern cannot be empty")
	}
	if !strings.Contains(pattern, "*") {
		if pattern != command {
			return errors.New("bash session authorization must match the exact approved command")
		}
		return nil
	}
	prefix := strings.TrimSpace(pattern[:strings.Index(pattern, "*")])
	if prefix == "" {
		return errors.New("bash session pattern must include a concrete command prefix before '*'")
	}
	if !MatchBashCommandPattern(pattern, command) {
		return errors.New("bash session pattern must match the approved command")
	}
	return nil
}

// MatchBashCommandPattern reports whether command matches an exact bash command
// or a glob/prefix pattern (such as "go test *"). Wildcard segments reject shell
// command-chaining metacharacters unless explicitly present in the pattern.
func MatchBashCommandPattern(pattern, command string) bool {
	if pattern == "" || command == "" {
		return false
	}
	if !strings.Contains(pattern, "*") {
		return pattern == command
	}
	prefix := strings.TrimSpace(pattern[:strings.Index(pattern, "*")])
	if prefix == "" {
		return false
	}
	return matchBashGlob(pattern, command)
}

func matchBashGlob(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	// Prefix before first '*' must match at start.
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	rest := s[len(parts[0]):]
	last := parts[len(parts)-1]
	// Suffix after last '*' must match at end.
	if last != "" {
		if !strings.HasSuffix(rest, last) {
			return false
		}
		rest = rest[:len(rest)-len(last)]
	}
	// Match intermediate literal segments in order, validating each wildcard capture.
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
	if containsShellChainMeta(rest) {
		return false
	}
	return true
}

func containsShellChainMeta(segment string) bool {
	if strings.ContainsAny(segment, ";|&><`\n\r") {
		return true
	}
	if strings.Contains(segment, "$(") {
		return true
	}
	return false
}

// WithExecutionPolicy installs an immutable tool policy. The wrapped interceptor
// is also passed to subagents, whose registry is a subset of the parent's.
func WithExecutionPolicy(p policy.Policy) EngineOption {
	return func(e *Engine) {
		e.policy = p.Defaults()
		e.SetToolInterceptor(e.rawToolInterceptor)
	}
}

// WithPermissionRules installs Claude Code-style allow/ask/deny permission rules on the engine.
func WithPermissionRules(rules *policy.PermissionRules) EngineOption {
	return func(e *Engine) {
		e.SetPermissionRules(rules)
	}
}

// SetPermissionRules updates the active permission rules on the engine and its subagent tool.
func (e *Engine) SetPermissionRules(rules *policy.PermissionRules) {
	e.stateMu.Lock()
	if rules == nil {
		e.permissionRules = nil
	} else {
		cp := *rules
		e.permissionRules = &cp
	}
	raw := e.rawToolInterceptor
	e.stateMu.Unlock()
	e.SetToolInterceptor(raw)
}

// PermissionRules returns a copy of the active permission rules, or nil if unset.
func (e *Engine) PermissionRules() *policy.PermissionRules {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	if e.permissionRules == nil {
		return nil
	}
	cp := *e.permissionRules
	return &cp
}

type ruleMatchKind uint8

const (
	ruleNoMatch ruleMatchKind = iota
	ruleMatchAllow
	ruleMatchAsk
	ruleMatchDeny
)

func matchRuleBucket(list []string, tool, target string) bool {
	if len(list) == 0 {
		return false
	}
	return policy.PermissionRules{Allow: list}.Evaluate(tool, target) == policy.DecisionAllow
}

func (e *Engine) evaluatePermissionRuleMatch(toolName string, raw json.RawMessage) ruleMatchKind {
	rules := e.PermissionRules()
	if rules == nil {
		return ruleNoMatch
	}
	targets := permissionTargetsForTool(e.workspaceDir, toolName, raw)
	hasAsk := false
	hasAllow := false
	for _, target := range targets {
		if matchRuleBucket(rules.Deny, toolName, target) {
			return ruleMatchDeny
		}
		if matchRuleBucket(rules.Ask, toolName, target) {
			hasAsk = true
		}
		if matchRuleBucket(rules.Allow, toolName, target) {
			hasAllow = true
		}
	}
	if hasAsk {
		return ruleMatchAsk
	}
	if hasAllow {
		return ruleMatchAllow
	}
	return ruleNoMatch
}

func permissionTargetsForTool(workspaceDir, toolName string, raw json.RawMessage) []string {
	normalize := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		if workspaceDir != "" {
			if rel := normalizeWorkspacePath(workspaceDir, p); rel != "" {
				return rel
			}
		}
		return p
	}
	switch toolName {
	case "bash":
		if cmd, err := tools.ParseBashCommand(raw); err == nil {
			return []string{cmd}
		}
		var args struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(raw, &args) == nil && args.Command != "" {
			return []string{args.Command}
		}
		return []string{""}
	case "apply_patch":
		if paths := extractModifiedToolPaths(workspaceDir, toolName, raw); len(paths) > 0 {
			return paths
		}
		return []string{""}
	case "read_file", "write_file", "edit_file", "list_directory", "glob", "search_files":
		var args struct {
			Path    string `json:"path"`
			Pattern string `json:"pattern"`
		}
		if json.Unmarshal(raw, &args) == nil {
			if args.Path != "" {
				return []string{normalize(args.Path)}
			}
			if args.Pattern != "" {
				return []string{args.Pattern}
			}
		}
		return []string{""}
	case "web_fetch":
		var args struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(raw, &args) == nil && args.URL != "" {
			return []string{args.URL}
		}
		return []string{""}
	case "web_search":
		var args struct {
			Query string `json:"query"`
		}
		if json.Unmarshal(raw, &args) == nil && args.Query != "" {
			return []string{args.Query}
		}
		return []string{""}
	default:
		return []string{""}
	}
}

// ExecutionPolicy returns the active tool restrictions.
func (e *Engine) ExecutionPolicy() policy.Policy { return e.policy.Defaults() }

func isAutoApprovedReadOnlyTool(tool tools.Tool) bool {
	if tool == nil {
		return false
	}
	switch tool.(type) {
	case *tools.ReadFileTool, *tools.ListDirectoryTool, *tools.SearchFilesTool, *tools.GlobTool,
		*persistence.RecallSessionsTool, *memory.LoadSkillTool:
		return true
	}
	if confined, ok := tool.(interface{ WorkspaceConfined() bool }); ok && confined.WorkspaceConfined() {
		if ro, declared := toolDeclaresReadOnly(tool); declared && ro {
			return true
		}
	}
	return false
}

func (e *Engine) authorize(next ToolInterceptor) ToolInterceptor {
	p := e.policy
	// Unconfigured library engines retain their caller's interceptor unless permission rules are set.
	if p == (policy.Policy{}) && e.PermissionRules() == nil {
		return next
	}
	return func(ctx context.Context, name string, raw json.RawMessage) (bool, json.RawMessage, error) {
		ruleMatch := e.evaluatePermissionRuleMatch(name, raw)
		if ruleMatch == ruleMatchDeny {
			return false, nil, &ToolDeniedError{Reason: "denied by permission rule"}
		}
		if p == (policy.Policy{}) {
			if ruleMatch == ruleMatchAllow {
				return true, nil, nil
			}
			if next != nil {
				return next(ctx, name, raw)
			}
			if ruleMatch == ruleMatchAsk {
				return false, nil, &ToolDeniedError{Reason: "approval required by permission rule"}
			}
			return true, nil, nil
		}
		if err := p.Validate(); err != nil {
			return false, nil, err
		}
		tool, _ := e.registry.Get(name)
		if e.PlanMode() && !isPlanModeAllowedTool(tool) {
			return false, nil, &ToolDeniedError{Reason: "plan mode active: only read-only tools are permitted"}
		}
		switch tool := tool.(type) {
		case *tools.BashTool:
			if !tool.MatchesPolicy(p) {
				return false, nil, &ToolDeniedError{Reason: "shell policy mismatch"}
			}
		case *tools.WriteFileTool, *tools.EditFileTool, *tools.ApplyPatchTool, *tools.NotebookEditTool:
			if p.Sandbox == "read-only" {
				return false, nil, &ToolDeniedError{Reason: "read-only workspace"}
			}
		case *tools.TodoWriteTool, *tools.BashOutputTool, *tools.BashKillTool,
			*tools.PTYStartTool, *tools.PTYWriteTool, *tools.PTYReadTool, *tools.PTYKillTool:
			if p.Sandbox == "read-only" {
				return false, nil, &ToolDeniedError{Reason: "read-only workspace"}
			}
		case *tools.WebFetchTool, *tools.WebSearchTool:
			if p.Network != "enabled" {
				return false, nil, &ToolDeniedError{Reason: "network disabled under execution policy"}
			}
		case *InvokeSubagentTool:
		// Child tools retain these same constraints.
		default:
			if isAutoApprovedReadOnlyTool(tool) {
				if ruleMatch != ruleMatchAsk && p.Approval != "always" {
					return true, nil, nil
				}
			} else if !p.ExternalTools() {
				return false, nil, &ToolDeniedError{Reason: "tool unavailable under execution policy"}
			}
		}
		if ruleMatch == ruleMatchAsk {
			if p.Approval == "never" || next == nil {
				return false, nil, &ToolDeniedError{Reason: "approval required by permission rule"}
			}
			return next(ctx, name, raw)
		}
		if ruleMatch == ruleMatchAllow && p.Approval != "never" {
			return true, nil, nil
		}
		if e.AcceptEdits() && !e.PlanMode() && p.Sandbox != "read-only" {
			switch name {
			case "edit_file", "write_file", "apply_patch", "notebook_edit":
				return true, nil, nil
			}
		}
		if p.FullAccess() {
			return true, nil, nil
		}
		if p.Approval == "never" || next == nil {
			return false, nil, &ToolDeniedError{Reason: "approval unavailable under execution policy"}
		}
		return next(ctx, name, raw)
	}
}
