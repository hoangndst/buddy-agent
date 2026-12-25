package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
)

func newTestFactory(t *testing.T, workDir, userHome string) (*cmdutil.Factory, func(args ...string) (string, error)) {
	t.Helper()
	f := cmdutil.NewFactory()
	f.WorkDir = func() (string, error) { return workDir, nil }
	f.UserHome = func() (string, error) { return userHome, nil }
	streams, _, out, _ := cmdutil.TestIOStreams()
	f.IOStreams = streams

	run := func(args ...string) (string, error) {
		out.Reset()
		cmd := NewHooksCmd(f)
		cmd.SetArgs(args)
		cmd.SetOut(out)
		cmd.SetErr(out)
		err := cmd.Execute()
		return out.String(), err
	}
	return f, run
}

func TestHooksCmd_ListTrustUntrust(t *testing.T) {
	workDir := t.TempDir()
	userHome := t.TempDir()
	_, run := newTestFactory(t, workDir, userHome)

	// 1. Empty config.
	out, err := run("list")
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if !strings.Contains(out, "No hooks configured") {
		t.Fatalf("expected empty message, got %q", out)
	}

	// 2. Write global hook and untrusted project hook.
	globalHooks := filepath.Join(userHome, ".buddy", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(globalHooks), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalHooks, []byte(`{"hooks":{"SessionStart":[{"hooks":[{"command":"echo global"}]}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	projHooks := filepath.Join(workDir, ".buddy", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(projHooks), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projHooks, []byte(`{"hooks":{"PreToolUse":[{"matcher":"bash","hooks":[{"command":"echo proj","timeout":5}]}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err = run("list")
	if err != nil {
		t.Fatalf("list (untrusted) failed: %v", err)
	}
	if !strings.Contains(out, "untrusted") {
		t.Fatalf("expected untrusted warning, got %q", out)
	}
	if !strings.Contains(out, "echo global") || strings.Contains(out, "echo proj") {
		t.Fatalf("expected only global hook listed while project untrusted, got %q", out)
	}

	// 3. Trust project hooks.
	out, err = run("trust")
	if err != nil {
		t.Fatalf("trust failed: %v", err)
	}
	if !strings.Contains(out, "Approved") {
		t.Fatalf("expected approval message, got %q", out)
	}

	out, err = run("list")
	if err != nil {
		t.Fatalf("list (trusted) failed: %v", err)
	}
	if strings.Contains(out, "untrusted") {
		t.Fatalf("did not expect untrusted warning after trust, got %q", out)
	}
	if !strings.Contains(out, "echo proj") || !strings.Contains(out, "timeout: 5s") {
		t.Fatalf("expected trusted project hook listed, got %q", out)
	}

	// 4. Untrust project hooks.
	out, err = run("untrust")
	if err != nil {
		t.Fatalf("untrust failed: %v", err)
	}
	if !strings.Contains(out, "Revoked") {
		t.Fatalf("expected revoke message, got %q", out)
	}

	out, err = run("list")
	if err != nil {
		t.Fatalf("list (after untrust) failed: %v", err)
	}
	if !strings.Contains(out, "untrusted") || strings.Contains(out, "echo proj") {
		t.Fatalf("expected project hook skipped after untrust, got %q", out)
	}
}
