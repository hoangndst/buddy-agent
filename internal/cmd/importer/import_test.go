package importer

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/policy"
)

func newTestFactory(workDir, userHome string) (*cmdutil.Factory, *bytes.Buffer) {
	var out bytes.Buffer
	return &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{
			In:     strings.NewReader(""),
			Out:    &out,
			ErrOut: &out,
		},
		WorkDir:  func() (string, error) { return workDir, nil },
		UserHome: func() (string, error) { return userHome, nil },
	}, &out
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestImportClaude(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()

	// Project & global Claude settings.
	writeFile(t, filepath.Join(ws, ".claude", "settings.local.json"), `{
		"permissions": {
			"allow": ["Bash(go test *)", "Bash(*)"],
			"deny": ["Read(.env)"]
		}
	}`)
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{
		"permissions": {
			"ask": ["Write(prod/**)"]
		}
	}`)

	// Commands and agents (one existing file must NOT be overwritten).
	writeFile(t, filepath.Join(ws, ".claude", "commands", "deploy.md"), "new deploy")
	writeFile(t, filepath.Join(ws, ".claude", "commands", "keep.md"), "incoming keep")
	writeFile(t, filepath.Join(ws, ".buddy", "commands", "keep.md"), "existing keep")
	writeFile(t, filepath.Join(ws, ".claude", "agents", "reviewer.md"), "reviewer agent")

	// MCP servers (.mcp.json merges with existing .buddy/mcp.json without overwriting).
	writeFile(t, filepath.Join(ws, ".buddy", "mcp.json"), `{
		"mcpServers": {
			"existing": {"command": "orig-cmd"}
		}
	}`)
	writeFile(t, filepath.Join(ws, ".mcp.json"), `{
		"mcpServers": {
			"existing": {"command": "overwrite-attempt"},
			"sqlite": {"command": "uvx", "args": ["mcp-server-sqlite"]}
		}
	}`)

	// 1. Dry-run first: must NOT write anything.
	fDry, outDry := newTestFactory(ws, home)
	cmdDry := NewImportCmd(fDry)
	cmdDry.SetArgs([]string{"--from", "claude", "--dry-run"})
	if err := cmdDry.Execute(); err != nil {
		t.Fatalf("dry-run execute: %v", err)
	}
	if !strings.Contains(outDry.String(), "[dry-run]") || !strings.Contains(outDry.String(), "Would import:") {
		t.Errorf("unexpected dry-run output:\n%s", outDry.String())
	}
	if _, err := os.Stat(filepath.Join(ws, ".buddy", "commands", "deploy.md")); !os.IsNotExist(err) {
		t.Fatal("dry-run should not create .buddy/commands/deploy.md")
	}
	if _, err := os.Stat(filepath.Join(ws, ".buddy", "permissions.local.json")); !os.IsNotExist(err) {
		t.Fatal("dry-run should not create .buddy/permissions.local.json")
	}

	// 2. Real import.
	f, out := newTestFactory(ws, home)
	cmd := NewImportCmd(f)
	cmd.SetArgs([]string{"--from", "claude"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !strings.Contains(out.String(), "Warning:") || !strings.Contains(out.String(), "Bash(*)") {
		t.Errorf("expected warning for unsafe Bash(*) rule, got:\n%s", out.String())
	}

	// Verify permission rules.
	rules, err := policy.LoadLocalRules(ws)
	if err != nil {
		t.Fatalf("LoadLocalRules: %v", err)
	}
	if !slices.Equal(rules.Allow, []string{"Bash(go test *)"}) {
		t.Errorf("Allow = %v, want [Bash(go test *)]", rules.Allow)
	}
	if !slices.Equal(rules.Ask, []string{"Write(prod/**)"}) {
		t.Errorf("Ask = %v, want [Write(prod/**)]", rules.Ask)
	}
	if !slices.Equal(rules.Deny, []string{"Read(.env)"}) {
		t.Errorf("Deny = %v, want [Read(.env)]", rules.Deny)
	}

	// Verify commands/agents copied and existing preserved.
	gotDeploy, err := os.ReadFile(filepath.Join(ws, ".buddy", "commands", "deploy.md"))
	if err != nil || string(gotDeploy) != "new deploy" {
		t.Errorf("deploy.md = %q, err=%v", string(gotDeploy), err)
	}
	gotKeep, err := os.ReadFile(filepath.Join(ws, ".buddy", "commands", "keep.md"))
	if err != nil || string(gotKeep) != "existing keep" {
		t.Errorf("keep.md should be preserved, got %q, err=%v", string(gotKeep), err)
	}
	gotReviewer, err := os.ReadFile(filepath.Join(ws, ".buddy", "agents", "reviewer.md"))
	if err != nil || string(gotReviewer) != "reviewer agent" {
		t.Errorf("reviewer.md = %q, err=%v", string(gotReviewer), err)
	}

	// Verify MCP merge preserved existing and added sqlite.
	rawMCP, err := os.ReadFile(filepath.Join(ws, ".buddy", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg mcp.Config
	if err := json.Unmarshal(rawMCP, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.MCPServers["existing"].Command != "orig-cmd" {
		t.Errorf("existing MCP server overwritten: %+v", cfg.MCPServers["existing"])
	}
	if cfg.MCPServers["sqlite"].Command != "uvx" || !slices.Equal(cfg.MCPServers["sqlite"].Args, []string{"mcp-server-sqlite"}) {
		t.Errorf("sqlite MCP server mismatch: %+v", cfg.MCPServers["sqlite"])
	}
}

func TestImportCodex(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()

	writeFile(t, filepath.Join(home, ".codex", "config.toml"), `
# Top-level comment
model = "o3"

[mcp_servers.docs]
command = "npx"
args = ["-y", "docs-server"] # inline comment
cwd = "/tmp/docs"

[mcp_servers.docs.env]
API_KEY = "secret#value"

[mcp_servers."remote-api"]
url = "https://example.com/mcp"
env = { TOKEN = "abc" }

[other_section]
command = "should-be-ignored"
`)
	writeFile(t, filepath.Join(home, ".codex", "AGENTS.md"), "# Codex instructions\n")
	writeFile(t, filepath.Join(home, ".codex", "prompts", "review.md"), "review prompt")

	f, _ := newTestFactory(ws, home)
	cmd := NewImportCmd(f)
	cmd.SetArgs([]string{"--from", "codex"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute codex: %v", err)
	}

	rawMCP, err := os.ReadFile(filepath.Join(ws, ".buddy", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg mcp.Config
	if err := json.Unmarshal(rawMCP, &cfg); err != nil {
		t.Fatal(err)
	}
	docs, ok := cfg.MCPServers["docs"]
	if !ok {
		t.Fatalf("missing docs MCP server: %+v", cfg.MCPServers)
	}
	if docs.Command != "npx" || !slices.Equal(docs.Args, []string{"-y", "docs-server"}) || docs.Cwd != "/tmp/docs" {
		t.Errorf("docs server mismatch: %+v", docs)
	}
	if docs.Env["API_KEY"] != "secret#value" {
		t.Errorf("docs env mismatch: %+v", docs.Env)
	}
	remote, ok := cfg.MCPServers["remote-api"]
	if !ok || remote.URL != "https://example.com/mcp" || remote.Env["TOKEN"] != "abc" {
		t.Errorf("remote-api server mismatch: %+v", remote)
	}
	if len(cfg.MCPServers) != 2 {
		t.Errorf("expected 2 MCP servers, got %d: %+v", len(cfg.MCPServers), cfg.MCPServers)
	}

	agents, err := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
	if err != nil || string(agents) != "# Codex instructions\n" {
		t.Errorf("AGENTS.md = %q, err=%v", string(agents), err)
	}
	prompt, err := os.ReadFile(filepath.Join(ws, ".buddy", "commands", "review.md"))
	if err != nil || string(prompt) != "review prompt" {
		t.Errorf("review.md = %q, err=%v", string(prompt), err)
	}
}

func TestImportHermes(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()

	writeFile(t, filepath.Join(home, ".hermes", "skills", "tdd.md"), "tdd skill")
	writeFile(t, filepath.Join(home, ".hermes", "skills", "existing.md"), "new existing")
	writeFile(t, filepath.Join(ws, "skills", "existing.md"), "orig existing")
	writeFile(t, filepath.Join(home, ".hermes", "MEMORY.md"), "# Hermes memory\n")

	f, _ := newTestFactory(ws, home)
	cmd := NewImportCmd(f)
	cmd.SetArgs([]string{"--from", "hermes"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute hermes: %v", err)
	}

	tdd, err := os.ReadFile(filepath.Join(ws, "skills", "tdd.md"))
	if err != nil || string(tdd) != "tdd skill" {
		t.Errorf("tdd.md = %q, err=%v", string(tdd), err)
	}
	existing, err := os.ReadFile(filepath.Join(ws, "skills", "existing.md"))
	if err != nil || string(existing) != "orig existing" {
		t.Errorf("existing.md overwritten: %q, err=%v", string(existing), err)
	}
	mem, err := os.ReadFile(filepath.Join(ws, "MEMORY.md"))
	if err != nil || string(mem) != "# Hermes memory\n" {
		t.Errorf("MEMORY.md = %q, err=%v", string(mem), err)
	}
}

func TestImportInvalidSourceAndSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	f, _ := newTestFactory(ws, home)

	cmd := NewImportCmd(f)
	cmd.SetArgs([]string{"--from", "unknown"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected error for unknown --from source")
	}

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, ".buddy")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(ws, ".mcp.json"), `{"mcpServers":{"s":{"command":"echo"}}}`)

	cmd2 := NewImportCmd(f)
	cmd2.SetArgs([]string{"--from", "claude"})
	if err := cmd2.Execute(); err == nil {
		t.Fatal("expected error when .buddy is a symlink escaping workspace")
	}
}
