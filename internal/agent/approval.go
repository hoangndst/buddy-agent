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
		command, err := tools.ParseBashCommand(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("decode bash tool arguments for approval: %w", err)
		}
		args["command"] = command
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
		e.SetToolInterceptor(e.toolInterceptor)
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
	// Unconfigured library engines retain their caller's interceptor.
	if p == (policy.Policy{}) {
		return next
	}
	return func(ctx context.Context, name string, raw json.RawMessage) (bool, json.RawMessage, error) {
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
		case *tools.WriteFileTool, *tools.EditFileTool, *tools.ApplyPatchTool:
			if p.Sandbox == "read-only" {
				return false, nil, &ToolDeniedError{Reason: "read-only workspace"}
			}
		case *InvokeSubagentTool:
		// Child tools retain these same constraints.
		default:
			if isAutoApprovedReadOnlyTool(tool) {
				if p.Approval != "always" {
					return true, nil, nil
				}
			} else if !p.ExternalTools() {
				return false, nil, &ToolDeniedError{Reason: "tool unavailable under execution policy"}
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
