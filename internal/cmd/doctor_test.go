package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/persistence"
)

func findDoctorCheck(t *testing.T, report DoctorReport, name string) DoctorCheck {
	t.Helper()
	for _, c := range report.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not found in report: %+v", name, report.Checks)
	return DoctorCheck{}
}

func TestRunDoctorReportCleanWorkspace(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	cfg := &config.Config{
		BaseURL: "http://localhost:11434/v1",
		Model:   "qwen2.5-coder:7b",
		APIType: "auto",
		IsLocal: true,
	}

	report := RunDoctorReport(context.Background(), ws, home, cfg)
	if report.HasFailures() {
		t.Fatalf("expected no failures on clean workspace, got:\n%s", report.Format())
	}

	provider := findDoctorCheck(t, report, "Provider")
	if provider.Status != StatusOK {
		t.Errorf("Provider status = %q, want ok (%s)", provider.Status, provider.Detail)
	}
	db := findDoctorCheck(t, report, "SQLite DB")
	if db.Status != StatusInfo {
		t.Errorf("SQLite DB status = %q, want info (%s)", db.Status, db.Detail)
	}
	hooksCheck := findDoctorCheck(t, report, "Project Hooks")
	if hooksCheck.Status != StatusInfo {
		t.Errorf("Project Hooks status = %q, want info (%s)", hooksCheck.Status, hooksCheck.Detail)
	}
	mcpCheck := findDoctorCheck(t, report, "Project MCP")
	if mcpCheck.Status != StatusInfo {
		t.Errorf("Project MCP status = %q, want info (%s)", mcpCheck.Status, mcpCheck.Detail)
	}
	extCheck := findDoctorCheck(t, report, "Extensions")
	if extCheck.Status != StatusInfo {
		t.Errorf("Extensions status = %q, want info (%s)", extCheck.Status, extCheck.Detail)
	}

	formatted := report.Format()
	for _, sym := range []string{"✓", "·", "Buddy Doctor", "Summary:"} {
		if !strings.Contains(formatted, sym) {
			t.Errorf("formatted report missing %q:\n%s", sym, formatted)
		}
	}
}

func TestRunDoctorReportRemoteMissingKeyAndNilConfig(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()

	nilReport := RunDoctorReport(context.Background(), ws, home, nil)
	if !nilReport.HasFailures() {
		t.Error("expected failure when cfg is nil")
	}
	if got := findDoctorCheck(t, nilReport, "Provider").Status; got != StatusFail {
		t.Errorf("Provider status with nil cfg = %q, want fail", got)
	}
	if !strings.Contains(nilReport.Format(), "✗") {
		t.Errorf("expected ✗ symbol in formatted output:\n%s", nilReport.Format())
	}

	remoteNoKey := &config.Config{
		BaseURL: "https://api.openai.com/v1",
		Model:   "gpt-4o",
		APIType: "openai",
		IsLocal: false,
	}
	warnReport := RunDoctorReport(context.Background(), ws, home, remoteNoKey)
	if got := findDoctorCheck(t, warnReport, "Provider").Status; got != StatusWarn {
		t.Errorf("Provider status with remote missing key = %q, want warn", got)
	}
	if !strings.Contains(warnReport.Format(), "!") {
		t.Errorf("expected ! symbol in formatted output:\n%s", warnReport.Format())
	}

	remoteWithKey := &config.Config{
		BaseURL: "https://api.openai.com/v1",
		APIKey:  "sk-super-secret-value",
		Model:   "gpt-4o",
		APIType: "openai",
		IsLocal: false,
	}
	okReport := RunDoctorReport(context.Background(), ws, home, remoteWithKey)
	prov := findDoctorCheck(t, okReport, "Provider")
	if prov.Status != StatusOK {
		t.Errorf("Provider status with key = %q, want ok", prov.Status)
	}
	if strings.Contains(prov.Detail, "sk-super-secret-value") {
		t.Error("doctor output must not leak API key value")
	}
}

func TestRunDoctorReportDBRulesTrustAndExtensions(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatalf("chmod home: %v", err)
	}
	buddyWS := filepath.Join(ws, ".buddy")
	buddyHome := filepath.Join(home, ".buddy")
	if err := os.MkdirAll(buddyWS, 0700); err != nil {
		t.Fatalf("mkdir ws .buddy: %v", err)
	}
	if err := os.MkdirAll(buddyHome, 0700); err != nil {
		t.Fatalf("mkdir home .buddy: %v", err)
	}

	// Create valid SQLite DB.
	dbPath := filepath.Join(buddyWS, "state.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	_ = store.Close()

	// Permission rules (global + local).
	if err := os.WriteFile(filepath.Join(buddyHome, "permissions.json"), []byte(`{"allow":["Glob"],"deny":["Bash(rm -rf *)"]}`), 0600); err != nil {
		t.Fatalf("write global permissions: %v", err)
	}
	if err := os.WriteFile(filepath.Join(buddyWS, "permissions.local.json"), []byte(`{"ask":["WebFetch(*)"],"allow":["Read(*)"]}`), 0600); err != nil {
		t.Fatalf("write local permissions: %v", err)
	}

	// Untrusted hooks & MCP configs.
	if err := os.WriteFile(filepath.Join(buddyWS, "hooks.json"), []byte(`{"hooks":{}}`), 0600); err != nil {
		t.Fatalf("write hooks.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(buddyWS, "mcp.json"), []byte(`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}

	// Custom extensions.
	cmdsDir := filepath.Join(buddyWS, "commands")
	agentsDir := filepath.Join(buddyHome, "agents")
	if err := os.MkdirAll(cmdsDir, 0700); err != nil {
		t.Fatalf("mkdir commands: %v", err)
	}
	if err := os.MkdirAll(agentsDir, 0700); err != nil {
		t.Fatalf("mkdir agents: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cmdsDir, "review.md"), []byte("---\ndescription: Review changes\n---\nReview $ARGUMENTS"), 0600); err != nil {
		t.Fatalf("write command: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "helper.md"), []byte("---\ndescription: Helper agent\n---\nYou help."), 0600); err != nil {
		t.Fatalf("write agent: %v", err)
	}

	cfg := &config.Config{BaseURL: "http://localhost:11434/v1", Model: "local", IsLocal: true}
	untrusted := RunDoctorReport(context.Background(), ws, home, cfg)

	if got := findDoctorCheck(t, untrusted, "SQLite DB"); got.Status != StatusOK || !strings.Contains(got.Detail, "quick_check ok") {
		t.Errorf("SQLite DB = %+v, want ok with quick_check ok", got)
	}
	if got := findDoctorCheck(t, untrusted, "Permission Rules"); got.Status != StatusOK || !strings.Contains(got.Detail, "2 allow, 1 ask, 1 deny") {
		t.Errorf("Permission Rules = %+v, want 2 allow, 1 ask, 1 deny", got)
	}
	if got := findDoctorCheck(t, untrusted, "Project Hooks"); got.Status != StatusWarn || !strings.Contains(got.Detail, "untrusted") {
		t.Errorf("Project Hooks = %+v, want warn untrusted", got)
	}
	if got := findDoctorCheck(t, untrusted, "Project MCP"); got.Status != StatusWarn || !strings.Contains(got.Detail, "untrusted") {
		t.Errorf("Project MCP = %+v, want warn untrusted", got)
	}
	if got := findDoctorCheck(t, untrusted, "Extensions"); got.Status != StatusOK || !strings.Contains(got.Detail, "1 command(s), 1 agent(s)") {
		t.Errorf("Extensions = %+v, want 1 command(s), 1 agent(s)", got)
	}

	// Now trust hooks and MCP configs.
	if err := hooks.TrustProject(ws, home); err != nil {
		t.Fatalf("hooks.TrustProject: %v", err)
	}
	if err := mcp.TrustProject(ws, home); err != nil {
		t.Fatalf("mcp.TrustProject: %v", err)
	}
	trusted := RunDoctorReport(context.Background(), ws, home, cfg)
	if got := findDoctorCheck(t, trusted, "Project Hooks"); got.Status != StatusOK || !strings.Contains(got.Detail, "trusted") {
		t.Errorf("Project Hooks after trust = %+v, want ok trusted", got)
	}
	if got := findDoctorCheck(t, trusted, "Project MCP"); got.Status != StatusOK || !strings.Contains(got.Detail, "trusted") {
		t.Errorf("Project MCP after trust = %+v, want ok trusted", got)
	}
}

func TestRunDoctorReportCorruptSQLiteDB(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	buddyWS := filepath.Join(ws, ".buddy")
	if err := os.MkdirAll(buddyWS, 0700); err != nil {
		t.Fatalf("mkdir .buddy: %v", err)
	}
	if err := os.WriteFile(filepath.Join(buddyWS, "state.db"), []byte("not a sqlite database"), 0600); err != nil {
		t.Fatalf("write corrupt db: %v", err)
	}

	report := RunDoctorReport(context.Background(), ws, home, &config.Config{BaseURL: "http://localhost:11434/v1", IsLocal: true})
	if got := findDoctorCheck(t, report, "SQLite DB"); got.Status != StatusFail {
		t.Errorf("SQLite DB for corrupt file = %+v, want fail", got)
	}
}

func TestNewDoctorCmdOutputsReport(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	var out bytes.Buffer
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &bytes.Buffer{}},
		WorkDir:   func() (string, error) { return ws, nil },
		UserHome:  func() (string, error) { return home, nil },
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{
				BaseURL:      "http://localhost:11434/v1",
				Model:        "qwen2.5-coder:7b",
				APIType:      "auto",
				IsLocal:      true,
				WorkspaceDir: ws,
			}, nil
		},
	}

	cmd := NewDoctorCmd(f)
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("doctor command failed: %v", err)
	}
	got := out.String()
	for _, want := range []string{"Buddy Doctor", "Provider", "OS Sandbox", "CLI Tools", "Language Servers", "SQLite DB", "Permission Rules", "Project Hooks", "Project MCP", "Extensions"} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q:\n%s", want, got)
		}
	}
}
