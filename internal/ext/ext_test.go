package ext

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestLoadCommandsMissingAndEmptyDirs(t *testing.T) {
	emptyHome := t.TempDir()
	emptyWS := t.TempDir()

	cmds, err := LoadCommands(emptyHome, emptyWS)
	if err != nil {
		t.Fatalf("LoadCommands missing dirs error: %v", err)
	}
	if len(cmds) != 0 {
		t.Fatalf("expected 0 commands, got %d", len(cmds))
	}

	if err := os.MkdirAll(filepath.Join(emptyWS, ".buddy", "commands"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmds, err = LoadCommands("", emptyWS)
	if err != nil {
		t.Fatalf("LoadCommands empty dir error: %v", err)
	}
	if len(cmds) != 0 {
		t.Fatalf("expected 0 commands, got %d", len(cmds))
	}
}

func TestLoadCommandsFrontmatterAndFallbacks(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	writeTestFile(t, filepath.Join(home, ".buddy", "commands", "review.md"), `---
name: review-pr
description: "Review a pull request #carefully"
model: gpt-5-mini
agent: reviewer
---
Please review the diff for: $ARGUMENTS
Focus on correctness and security.
`)

	writeTestFile(t, filepath.Join(ws, ".buddy", "commands", "lint.md"), `
# Run linters across changed files

Check formatting and vet errors.
`)

	writeTestFile(t, filepath.Join(ws, ".buddy", "commands", "notes.txt"), "not a markdown command")

	writeTestFile(t, filepath.Join(ws, ".buddy", "commands", "block.md"), `---
description: >
  Summarize recent commits
  and highlight risks.
---
Inspect git log.
`)

	cmds, err := LoadCommands(home, ws)
	if err != nil {
		t.Fatalf("LoadCommands error: %v", err)
	}
	if len(cmds) != 3 {
		t.Fatalf("expected 3 commands, got %d: %+v", len(cmds), cmds)
	}

	// Sorted by Name: block, lint, review-pr
	if cmds[0].Name != "block" || cmds[0].Description != "Summarize recent commits and highlight risks." || cmds[0].Scope != ScopeProject {
		t.Fatalf("unexpected block cmd: %+v", cmds[0])
	}
	if cmds[1].Name != "lint" || cmds[1].Description != "Run linters across changed files" || cmds[1].Scope != ScopeProject {
		t.Fatalf("unexpected lint cmd: %+v", cmds[1])
	}
	if cmds[2].Name != "review-pr" ||
		cmds[2].Description != "Review a pull request #carefully" ||
		cmds[2].Model != "gpt-5-mini" ||
		cmds[2].Agent != "reviewer" ||
		cmds[2].Scope != ScopeGlobal {
		t.Fatalf("unexpected review-pr cmd: %+v", cmds[2])
	}
	if !strings.Contains(cmds[2].Body, "$ARGUMENTS") {
		t.Fatalf("expected body to preserve $ARGUMENTS, got %q", cmds[2].Body)
	}
}

func TestLoadCommandsProjectOverridesGlobal(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	writeTestFile(t, filepath.Join(home, ".buddy", "commands", "deploy.md"), `---
description: Global deploy
model: global-model
---
Global body
`)
	writeTestFile(t, filepath.Join(ws, ".buddy", "commands", "deploy.md"), `---
description: Project deploy
model: project-model
---
Project body
`)

	cmds, err := LoadCommands(home, ws)
	if err != nil {
		t.Fatalf("LoadCommands error: %v", err)
	}
	if len(cmds) != 1 {
		t.Fatalf("expected 1 command after override, got %d", len(cmds))
	}
	got := cmds[0]
	if got.Scope != ScopeProject || got.Description != "Project deploy" || got.Model != "project-model" || got.Body != "Project body" {
		t.Fatalf("expected project command to override global, got %+v", got)
	}
}

func TestExpandCommand(t *testing.T) {
	withPlaceholder := CustomCommand{Body: "Inspect $ARGUMENTS and verify $ARGUMENTS."}
	if got := ExpandCommand(withPlaceholder, "internal/ext"); got != "Inspect internal/ext and verify internal/ext." {
		t.Fatalf("unexpected placeholder expansion: %q", got)
	}
	if got := ExpandCommand(withPlaceholder, ""); got != "Inspect  and verify ." {
		t.Fatalf("unexpected empty placeholder expansion: %q", got)
	}

	withoutPlaceholder := CustomCommand{Body: "Explain the architecture."}
	if got := ExpandCommand(withoutPlaceholder, "focus on caching"); got != "Explain the architecture.\n\nfocus on caching" {
		t.Fatalf("unexpected appended expansion: %q", got)
	}
	if got := ExpandCommand(withoutPlaceholder, ""); got != "Explain the architecture." {
		t.Fatalf("unexpected no-args expansion: %q", got)
	}

	emptyBody := CustomCommand{Body: ""}
	if got := ExpandCommand(emptyBody, "hello"); got != "hello" {
		t.Fatalf("unexpected empty-body expansion: %q", got)
	}
}

func TestLoadAgentsFrontmatterAndOverride(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	writeTestFile(t, filepath.Join(home, ".buddy", "agents", "auditor.md"), `---
name: auditor
description: Global security auditor
model: claude-sonnet-4
reasoning_effort: high
read_only: true
tools: [read_file, search_files, glob]
disallowed_tools:
  - bash
  - write_file # never write
---
You are a strict read-only security auditor.
`)

	writeTestFile(t, filepath.Join(ws, ".buddy", "agents", "auditor.md"), `---
description: Project security auditor
model: gpt-5
reasoning_effort: medium
read_only: true
tools:
  - read_file
  - "glob"
disallowed_tools: [bash, edit_file]
---
Audit strictly inside this repository.
`)

	writeTestFile(t, filepath.Join(ws, ".buddy", "agents", "helper.md"), `Helper agent without frontmatter.

Keep answers short.
`)

	agents, err := LoadAgents(home, ws)
	if err != nil {
		t.Fatalf("LoadAgents error: %v", err)
	}
	if len(agents) != 2 {
		t.Fatalf("expected 2 agents, got %d: %+v", len(agents), agents)
	}

	auditor := agents[0]
	if auditor.Name != "auditor" || auditor.Scope != ScopeProject || auditor.Description != "Project security auditor" {
		t.Fatalf("unexpected auditor metadata: %+v", auditor)
	}
	if auditor.Model != "gpt-5" || auditor.ReasoningEffort != "medium" || !auditor.ReadOnly {
		t.Fatalf("unexpected auditor model/effort/readonly: %+v", auditor)
	}
	if !reflect.DeepEqual(auditor.Tools, []string{"read_file", "glob"}) {
		t.Fatalf("unexpected auditor tools: %#v", auditor.Tools)
	}
	if !reflect.DeepEqual(auditor.DisallowedTools, []string{"bash", "edit_file"}) {
		t.Fatalf("unexpected auditor disallowed tools: %#v", auditor.DisallowedTools)
	}
	if auditor.SystemPrompt != "Audit strictly inside this repository." {
		t.Fatalf("unexpected auditor system prompt: %q", auditor.SystemPrompt)
	}

	helper := agents[1]
	if helper.Name != "helper" || helper.Description != "Helper agent without frontmatter." || helper.ReadOnly {
		t.Fatalf("unexpected helper agent: %+v", helper)
	}
}

func TestLoadRejectsSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	ws := t.TempDir()

	writeTestFile(t, filepath.Join(outside, "commands", "secret.md"), "leaked command")
	writeTestFile(t, filepath.Join(outside, "agents", "secret.md"), "leaked agent")

	// Symlink entire .buddy directory to outside workspace.
	if err := os.Symlink(outside, filepath.Join(ws, ".buddy")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cmds, err := LoadCommands("", ws)
	if err != nil {
		t.Fatalf("LoadCommands error: %v", err)
	}
	if len(cmds) != 0 {
		t.Fatalf("expected symlinked .buddy commands to be rejected, got %+v", cmds)
	}

	agents, err := LoadAgents("", ws)
	if err != nil {
		t.Fatalf("LoadAgents error: %v", err)
	}
	if len(agents) != 0 {
		t.Fatalf("expected symlinked .buddy agents to be rejected, got %+v", agents)
	}
}

func TestLoadRejectsIndividualFileSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	ws := t.TempDir()

	secretFile := filepath.Join(outside, "secret.md")
	writeTestFile(t, secretFile, "secret prompt")
	writeTestFile(t, filepath.Join(ws, ".buddy", "commands", "safe.md"), "safe command")
	if err := os.Symlink(secretFile, filepath.Join(ws, ".buddy", "commands", "escape.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cmds, err := LoadCommands("", ws)
	if err != nil {
		t.Fatalf("LoadCommands error: %v", err)
	}
	if len(cmds) != 1 || cmds[0].Name != "safe" {
		t.Fatalf("expected only safe command, got %+v", cmds)
	}
}

func TestLoadSkipsOversizedFiles(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	oversized := strings.Repeat("a", MaxFileBytes+1)
	exact := strings.Repeat("b", MaxFileBytes)

	writeTestFile(t, filepath.Join(ws, ".buddy", "commands", "too-big.md"), oversized)
	writeTestFile(t, filepath.Join(ws, ".buddy", "commands", "just-right.md"), exact)
	writeTestFile(t, filepath.Join(home, ".buddy", "agents", "too-big.md"), oversized)
	writeTestFile(t, filepath.Join(home, ".buddy", "agents", "ok.md"), "valid agent")

	cmds, err := LoadCommands(home, ws)
	if err != nil {
		t.Fatalf("LoadCommands error: %v", err)
	}
	if len(cmds) != 1 || cmds[0].Name != "just-right" {
		t.Fatalf("expected only just-right command, got %d (%v)", len(cmds), cmds)
	}

	agents, err := LoadAgents(home, ws)
	if err != nil {
		t.Fatalf("LoadAgents error: %v", err)
	}
	if len(agents) != 1 || agents[0].Name != "ok" {
		t.Fatalf("expected only ok agent, got %+v", agents)
	}
}
