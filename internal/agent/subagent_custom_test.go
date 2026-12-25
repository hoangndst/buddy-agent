package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/ext"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

func TestInvokeSubagentCustomAgentFilteringAndPrompt(t *testing.T) {
	ws := t.TempDir()
	agentDir := filepath.Join(ws, ".buddy", "agents")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agentMD := `---
name: security-reviewer
description: Reviews code for security issues
model: review-model
reasoning_effort: high
read_only: true
tools:
  - read_file
  - search_files
  - invoke_subagent
disallowed_tools:
  - search_files
---
Focus strictly on security vulnerabilities and auth boundaries.
`
	if err := os.WriteFile(filepath.Join(agentDir, "security-reviewer.md"), []byte(agentMD), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewReadFileTool(ws))
	reg.Register(tools.NewSearchFilesTool(ws))
	reg.Register(tools.NewWriteFileTool(ws))
	reg.Register(tools.NewSaveMemoryTool(nil))

	sub := NewInvokeSubagentTool(SubagentToolConfig{
		Depth:          0,
		ParentRegistry: reg,
		Model:          "default-model",
		WorkspaceDir:   ws,
	})

	// Parameters schema should include the custom agent name.
	paramsJSON, err := json.Marshal(sub.Parameters())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(paramsJSON), "security-reviewer") {
		t.Fatalf("expected parameters schema to include custom agent name, got: %s", string(paramsJSON))
	}

	custom := &ext.CustomAgent{
		Name:            "security-reviewer",
		Model:           "review-model",
		ReasoningEffort: "high",
		ReadOnly:        true,
		Tools:           []string{"read_file", "search_files", "invoke_subagent"},
		DisallowedTools: []string{"search_files"},
		SystemPrompt:    "Focus strictly on security vulnerabilities and auth boundaries.",
	}
	childReg := sub.buildChildRegistryForAgent(custom.Name, custom)
	if _, ok := childReg.Get("read_file"); !ok {
		t.Error("expected read_file to be allowed")
	}
	if _, ok := childReg.Get("search_files"); ok {
		t.Error("expected search_files to be blocked by disallowed_tools")
	}
	if _, ok := childReg.Get("write_file"); ok {
		t.Error("expected write_file to be blocked by read_only and tools allowlist")
	}
	if _, ok := childReg.Get("invoke_subagent"); ok {
		t.Error("expected invoke_subagent to always be barred")
	}
	if _, ok := childReg.Get("save_memory"); ok {
		t.Error("expected save_memory to always be barred")
	}

	prompt := sub.buildSubagentSystemPromptForAgent(custom.Name, "audit auth", nil, custom)
	if !strings.Contains(prompt, "Focus strictly on security vulnerabilities and auth boundaries.") {
		t.Fatalf("expected custom system prompt in child prompt, got:\n%s", prompt)
	}

	_ = context.Background()
}
