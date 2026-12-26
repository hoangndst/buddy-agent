package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/ext"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools/subprocess"
	"github.com/spf13/cobra"
)

// CheckStatus represents the severity of a doctor diagnostic check.
type CheckStatus string

const (
	StatusOK   CheckStatus = "ok"
	StatusWarn CheckStatus = "warn"
	StatusFail CheckStatus = "fail"
	StatusInfo CheckStatus = "info"
)

// DoctorCheck holds the outcome of a single diagnostic check.
type DoctorCheck struct {
	Name   string
	Status CheckStatus
	Detail string
}

// DoctorReport aggregates diagnostic checks for a workspace.
type DoctorReport struct {
	Workspace string
	Checks    []DoctorCheck
}

// HasFailures reports whether any check in the report failed.
func (r DoctorReport) HasFailures() bool {
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			return true
		}
	}
	return false
}

// Format renders the diagnostic report as an aligned checklist using
// ✓ / ! / ✗ / · status symbols.
func (r DoctorReport) Format() string {
	var b strings.Builder
	b.WriteString("Buddy Doctor\n")
	if r.Workspace != "" {
		fmt.Fprintf(&b, "Workspace: %s\n", r.Workspace)
	}
	b.WriteByte('\n')

	maxName := 0
	for _, c := range r.Checks {
		if len(c.Name) > maxName {
			maxName = len(c.Name)
		}
	}

	var okCount, warnCount, failCount, infoCount int
	for _, c := range r.Checks {
		sym := statusSymbol(c.Status)
		switch c.Status {
		case StatusOK:
			okCount++
		case StatusWarn:
			warnCount++
		case StatusFail:
			failCount++
		default:
			infoCount++
		}
		fmt.Fprintf(&b, "  %s %-*s  %s\n", sym, maxName, c.Name, c.Detail)
	}

	fmt.Fprintf(&b, "\nSummary: %d ok, %d warn, %d fail, %d info\n", okCount, warnCount, failCount, infoCount)
	return b.String()
}

func statusSymbol(s CheckStatus) string {
	switch s {
	case StatusOK:
		return "✓"
	case StatusWarn:
		return "!"
	case StatusFail:
		return "✗"
	default:
		return "·"
	}
}

var doctorLanguageServers = []string{
	"gopls",
	"typescript-language-server",
	"pyright-langserver",
	"rust-analyzer",
	"clangd",
}

// NewDoctorCmd creates the `buddy doctor` diagnostic command.
func NewDoctorCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check environment health, sandbox, tools, DB, and workspace configuration",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			var cfg *config.Config
			if f.ConfigLoader != nil {
				loaded, err := f.ConfigLoader()
				if err == nil {
					cfg = loaded
				}
			}

			var workspace string
			if f.WorkDir != nil {
				if wd, err := f.WorkDir(); err == nil {
					workspace = wd
				}
			}
			if workspace == "" && cfg != nil {
				workspace = cfg.WorkspaceDir
			}
			if workspace == "" {
				workspace = "."
			}

			var home string
			if f.UserHome != nil {
				if h, err := f.UserHome(); err == nil {
					home = h
				}
			}

			report := RunDoctorReport(c.Context(), workspace, home, cfg)
			_, err := fmt.Fprint(f.IOStreams.Out, report.Format())
			return err
		},
	}
}

// RunDoctorReport executes environment and workspace health checks without
// mutating workspace state.
func RunDoctorReport(ctx context.Context, workspace, home string, cfg *config.Config) DoctorReport {
	report := DoctorReport{
		Workspace: workspace,
	}

	report.Checks = append(report.Checks, checkProvider(cfg))
	report.Checks = append(report.Checks, checkSandbox())
	report.Checks = append(report.Checks, checkLocalTools())
	report.Checks = append(report.Checks, checkLanguageServers())
	report.Checks = append(report.Checks, checkSQLiteDB(ctx, workspace, cfg))
	report.Checks = append(report.Checks, checkPermissionRules(home, workspace))
	report.Checks = append(report.Checks, checkProjectHooks(workspace, home))
	report.Checks = append(report.Checks, checkProjectMCP(workspace, home))
	report.Checks = append(report.Checks, checkExtensions(home, workspace))

	return report
}

func checkProvider(cfg *config.Config) DoctorCheck {
	const name = "Provider"
	if cfg == nil {
		return DoctorCheck{Name: name, Status: StatusFail, Detail: "configuration not loaded"}
	}

	apiType := cfg.APIType
	if apiType == "" {
		apiType = "auto"
	}
	model := cfg.Model
	if model == "" {
		model = "(unset)"
	}
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = "(unset)"
	}

	keyState := "api_key=missing"
	if cfg.APIKey != "" {
		keyState = "api_key=set"
	} else if cfg.IsLocal {
		keyState = "api_key=not required (local)"
	}

	detail := fmt.Sprintf("type=%s model=%s base_url=%s (%s)", apiType, model, baseURL, keyState)
	if cfg.APIKey == "" && !cfg.IsLocal {
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: detail}
	}
	return DoctorCheck{Name: name, Status: StatusOK, Detail: detail}
}

func checkSandbox() DoctorCheck {
	const name = "OS Sandbox"
	installed := subprocess.SandboxInstalled()

	switch runtime.GOOS {
	case "linux":
		if installed {
			return DoctorCheck{Name: name, Status: StatusOK, Detail: "Linux bwrap/seccomp available (/usr/bin/bwrap)"}
		}
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: "Linux bwrap unavailable (/usr/bin/bwrap not found or not executable)"}
	case "darwin":
		if installed {
			return DoctorCheck{Name: name, Status: StatusOK, Detail: "macOS sandbox-exec available (/usr/bin/sandbox-exec)"}
		}
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: "macOS sandbox-exec unavailable (/usr/bin/sandbox-exec not found or not executable)"}
	default:
		return DoctorCheck{Name: name, Status: StatusInfo, Detail: fmt.Sprintf("unsupported platform (%s/%s)", runtime.GOOS, runtime.GOARCH)}
	}
}

func checkLocalTools() DoctorCheck {
	const name = "CLI Tools"
	var found []string
	var missing []string
	for _, bin := range []string{"git", "rg"} {
		if _, err := exec.LookPath(bin); err == nil {
			found = append(found, bin)
		} else {
			missing = append(missing, bin)
		}
	}
	if len(missing) == 0 {
		return DoctorCheck{Name: name, Status: StatusOK, Detail: fmt.Sprintf("found %s", strings.Join(found, ", "))}
	}
	if len(found) == 0 {
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: fmt.Sprintf("missing %s", strings.Join(missing, ", "))}
	}
	return DoctorCheck{Name: name, Status: StatusWarn, Detail: fmt.Sprintf("found %s; missing %s", strings.Join(found, ", "), strings.Join(missing, ", "))}
}

func checkLanguageServers() DoctorCheck {
	const name = "Language Servers"
	var found []string
	for _, bin := range doctorLanguageServers {
		if _, err := exec.LookPath(bin); err == nil {
			found = append(found, bin)
		}
	}
	if len(found) == 0 {
		return DoctorCheck{Name: name, Status: StatusInfo, Detail: "0 found on PATH"}
	}
	return DoctorCheck{Name: name, Status: StatusOK, Detail: fmt.Sprintf("%d found (%s)", len(found), strings.Join(found, ", "))}
}

func checkSQLiteDB(ctx context.Context, workspace string, cfg *config.Config) DoctorCheck {
	const name = "SQLite DB"

	var candidates []string
	if cfg != nil && strings.TrimSpace(cfg.DBPath) != "" {
		candidates = append(candidates, cfg.DBPath)
	}
	if strings.TrimSpace(workspace) != "" {
		candidates = append(candidates,
			filepath.Join(workspace, ".buddy", "state.db"),
			filepath.Join(workspace, ".buddy", "history.db"),
		)
	}

	var dbPath string
	for _, p := range candidates {
		info, err := os.Stat(p)
		if err == nil && !info.IsDir() {
			dbPath = p
			break
		}
	}
	if dbPath == "" {
		return DoctorCheck{Name: name, Status: StatusInfo, Detail: "not created yet"}
	}

	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(1500)&_pragma=query_only(ON)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return DoctorCheck{Name: name, Status: StatusFail, Detail: fmt.Sprintf("%s: open failed: %v", dbPath, err)}
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1);").Scan(&result); err != nil {
		return DoctorCheck{Name: name, Status: StatusFail, Detail: fmt.Sprintf("%s: quick_check failed: %v", dbPath, err)}
	}
	if !strings.EqualFold(strings.TrimSpace(result), "ok") {
		return DoctorCheck{Name: name, Status: StatusFail, Detail: fmt.Sprintf("%s: quick_check=%s", dbPath, result)}
	}
	return DoctorCheck{Name: name, Status: StatusOK, Detail: fmt.Sprintf("%s (quick_check ok)", dbPath)}
}

func checkPermissionRules(home, workspace string) DoctorCheck {
	const name = "Permission Rules"
	rules, err := loadDoctorPermissionRules(home, workspace)
	if err != nil {
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: fmt.Sprintf("load error: %v", err)}
	}
	return DoctorCheck{
		Name:   name,
		Status: StatusOK,
		Detail: fmt.Sprintf("%d allow, %d ask, %d deny", len(rules.Allow), len(rules.Ask), len(rules.Deny)),
	}
}

func loadDoctorPermissionRules(home, workspace string) (policy.PermissionRules, error) {
	if strings.TrimSpace(home) == "" {
		return policy.LoadRules(workspace)
	}

	var global policy.PermissionRules
	globalPath := filepath.Join(home, ".buddy", "permissions.json")
	if data, err := os.ReadFile(globalPath); err == nil {
		if len(strings.TrimSpace(string(data))) > 0 {
			if err := json.Unmarshal(data, &global); err != nil {
				return policy.PermissionRules{}, fmt.Errorf("parse %s: %w", globalPath, err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return policy.PermissionRules{}, fmt.Errorf("read %s: %w", globalPath, err)
	}

	if strings.TrimSpace(workspace) == "" {
		return global, nil
	}
	local, err := policy.LoadLocalRules(workspace)
	if err != nil {
		return policy.PermissionRules{}, err
	}
	return global.Merge(local), nil
}

func checkProjectHooks(workspace, home string) DoctorCheck {
	const name = "Project Hooks"
	if strings.TrimSpace(workspace) == "" {
		return DoctorCheck{Name: name, Status: StatusInfo, Detail: "no workspace"}
	}
	path := filepath.Join(workspace, ".buddy", "hooks.json")
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DoctorCheck{Name: name, Status: StatusInfo, Detail: "none (.buddy/hooks.json absent)"}
		}
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: fmt.Sprintf("stat failed: %v", err)}
	}
	if !info.Mode().IsRegular() {
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: ".buddy/hooks.json is not a regular file"}
	}
	if hooks.IsProjectTrusted(workspace, home) {
		return DoctorCheck{Name: name, Status: StatusOK, Detail: "present and trusted"}
	}
	return DoctorCheck{Name: name, Status: StatusWarn, Detail: "present but untrusted"}
}

func checkProjectMCP(workspace, home string) DoctorCheck {
	const name = "Project MCP"
	if strings.TrimSpace(workspace) == "" {
		return DoctorCheck{Name: name, Status: StatusInfo, Detail: "no workspace"}
	}
	path := filepath.Join(workspace, ".buddy", "mcp.json")
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DoctorCheck{Name: name, Status: StatusInfo, Detail: "none (.buddy/mcp.json absent)"}
		}
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: fmt.Sprintf("stat failed: %v", err)}
	}
	if !info.Mode().IsRegular() {
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: ".buddy/mcp.json is not a regular file"}
	}
	cfg, err := mcp.LoadConfig(workspace, home)
	if err != nil {
		return DoctorCheck{Name: name, Status: StatusFail, Detail: fmt.Sprintf("invalid config: %v", err)}
	}
	if cfg.ProjectUntrusted {
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: "present but untrusted"}
	}
	return DoctorCheck{Name: name, Status: StatusOK, Detail: "present and trusted"}
}

func checkExtensions(home, workspace string) DoctorCheck {
	const name = "Extensions"
	cmds, cmdErr := ext.LoadCommands(home, workspace)
	agents, agentErr := ext.LoadAgents(home, workspace)
	if cmdErr != nil || agentErr != nil {
		var parts []string
		if cmdErr != nil {
			parts = append(parts, fmt.Sprintf("commands: %v", cmdErr))
		}
		if agentErr != nil {
			parts = append(parts, fmt.Sprintf("agents: %v", agentErr))
		}
		return DoctorCheck{Name: name, Status: StatusWarn, Detail: strings.Join(parts, "; ")}
	}
	if len(cmds) == 0 && len(agents) == 0 {
		return DoctorCheck{Name: name, Status: StatusInfo, Detail: "0 commands, 0 agents"}
	}
	return DoctorCheck{
		Name:   name,
		Status: StatusOK,
		Detail: fmt.Sprintf("%d command(s), %d agent(s)", len(cmds), len(agents)),
	}
}
