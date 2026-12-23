package agent

import (
	"context"
	"encoding/json"
	"fmt"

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
		switch tool := tool.(type) {
		case *tools.BashTool:
			if !tool.MatchesPolicy(p) {
				return false, nil, &ToolDeniedError{Reason: "shell policy mismatch"}
			}
		case *tools.ReadFileTool, *tools.ListDirectoryTool, *tools.SearchFilesTool:
			if p.Approval != "always" {
				return true, nil, nil
			}
		case *tools.WriteFileTool, *tools.EditFileTool:
			if p.Sandbox == "read-only" {
				return false, nil, &ToolDeniedError{Reason: "read-only workspace"}
			}
		case *InvokeSubagentTool:
		// Child tools retain these same constraints.
		default:
			if !p.ExternalTools() {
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
