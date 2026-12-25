package tui

import (
	"strings"
)

// PolicyView summarizes the selected policy and the runtime's advertised capabilities.
type PolicyView struct {
	Sandbox, Approval, Network string
	RestrictedShell            bool
}

func (p PolicyView) scope() string {
	if p.Approval == "never" {
		return "read-only"
	}
	if p.Network == "disabled" && p.Sandbox == "full-access" {
		return "workspace-write"
	}
	return p.Sandbox
}

// Status is local display text. No RPC, tool execution or model request is needed.
func (p PolicyView) Status(model, workspace string, standalone bool) string {
	runtime := "Daemon · Ctrl+C detaches the client"
	if standalone {
		runtime = "Standalone · Ctrl+C stops the local runtime"
	}
	shell, mcp := "Host shell", "Eligible global and approved project servers"
	switch {
	case p.Approval == "never":
		shell, mcp = "Unavailable with approval never", "Disabled"
	case p.scope() != "full-access":
		shell, mcp = "Restricted launcher unavailable", "Disabled"
		if p.RestrictedShell {
			shell = "Bubblewrap required on each launch · no host fallback"
		}
	}
	rules := map[string]string{
		"always":     "Ask before tool calls unless a session grant applies",
		"on-request": "Native reads run automatically. Other calls require approval",
		"never":      "Only native reads can run. No prompts",
		"yolo":       "Full host access. Tool calls run without prompts",
	}
	return strings.Join([]string{
		"Session status", runtime, "Model  " + model, "Workspace  " + workspace,
		"Sandbox  " + p.Sandbox + " · effective tools " + p.scope(),
		"Approval  " + p.Approval + " · " + rules[p.Approval],
		"Tool network setting  " + p.Network + " · model requests are separate",
		"Bash  " + shell, "MCP  " + mcp,
	}, "\n")
}
