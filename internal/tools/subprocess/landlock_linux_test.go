//go:build linux && (amd64 || arm64)

package subprocess

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/policy"
)

func TestLandlockABIProbe(t *testing.T) {
	abi := LandlockABI()
	if abi < 0 {
		t.Fatalf("LandlockABI() returned negative version: %d", abi)
	}
	if abi > 0 && !SandboxInstalled() {
		t.Fatal("expected SandboxInstalled() == true when LandlockABI() > 0")
	}
	t.Logf("detected Linux Landlock ABI version: %d", abi)
}

func TestHandledAccessFS(t *testing.T) {
	if got := handledAccessFS(0); got != 0 {
		t.Fatalf("expected 0 for ABI 0, got %#x", got)
	}
	v1 := handledAccessFS(1)
	if v1 != landlockAccessFSV1Mask {
		t.Fatalf("ABI 1 mask mismatch: got %#x want %#x", v1, landlockAccessFSV1Mask)
	}
	if v1&landlockAccessFSRefer != 0 || v1&landlockAccessFSTruncate != 0 {
		t.Fatalf("ABI 1 must not include v2/v3 rights: %#x", v1)
	}
	v2 := handledAccessFS(2)
	if v2&landlockAccessFSRefer == 0 || v2&landlockAccessFSTruncate != 0 {
		t.Fatalf("ABI 2 mask mismatch: %#x", v2)
	}
	v3 := handledAccessFS(3)
	if v3&landlockAccessFSRefer == 0 || v3&landlockAccessFSTruncate == 0 {
		t.Fatalf("ABI 3 mask mismatch: %#x", v3)
	}
}

func TestLandlockRulesConstruction(t *testing.T) {
	ws := "/tmp/example-workspace"

	roRules := landlockRules(ws, true, 3)
	var foundWS bool
	var foundDevNull bool
	for _, r := range roRules {
		if r.Path == ws {
			foundWS = true
			if r.Access&landlockAccessFSWriteFile != 0 {
				t.Errorf("read-only workspace rule must not grant write: %#x", r.Access)
			}
			if r.Access&landlockAccessFSReadFile == 0 || r.Access&landlockAccessFSReadDir == 0 {
				t.Errorf("read-only workspace rule must grant read: %#x", r.Access)
			}
		}
		if r.Path == "/usr" && r.Access&landlockAccessFSWriteFile != 0 {
			t.Errorf("/usr rule must be read-only: %#x", r.Access)
		}
		if r.Path == "/dev/null" {
			foundDevNull = true
			if r.Access&landlockAccessFSWriteFile == 0 {
				t.Errorf("/dev/null rule must allow write: %#x", r.Access)
			}
			if r.Access&landlockAccessFSTruncate == 0 {
				t.Errorf("/dev/null rule on ABI 3 must allow truncate: %#x", r.Access)
			}
		}
	}
	if !foundWS {
		t.Fatal("missing workspace rule in read-only ruleset")
	}
	if !foundDevNull {
		t.Fatal("missing /dev/null rule")
	}

	rwRules := landlockRules(ws, false, 3)
	foundWS = false
	for _, r := range rwRules {
		if r.Path == ws {
			foundWS = true
			if r.Access != handledAccessFS(3) {
				t.Errorf("workspace-write rule mismatch: got %#x want %#x", r.Access, handledAccessFS(3))
			}
		}
	}
	if !foundWS {
		t.Fatal("missing workspace rule in workspace-write ruleset")
	}
}

func TestLandlockCommandEnforcement(t *testing.T) {
	if LandlockABI() <= 0 {
		t.Skip("Linux Landlock is not supported on this kernel")
	}

	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "data.txt")
	if err := os.WriteFile(outsideFile, []byte("TOP_SECRET_VALUE_99"), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Read-only policy must block writing inside workspace.
	roCmd, err := landlockCommand(ctx, ExecutionOptions{
		Dir:     workspace,
		Command: "printf x > blocked.txt",
		Policy:  policy.Policy{Sandbox: "read-only", Network: "disabled"},
		Env:     []string{"BUDDY_SECRET=should_not_leak", "PATH=/usr/bin:/bin"},
	})
	if err != nil {
		t.Fatalf("landlockCommand(read-only): %v", err)
	}
	if out, err := roCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected read-only Landlock to block workspace write, output: %s", out)
	}
	if _, err := os.Stat(filepath.Join(workspace, "blocked.txt")); !os.IsNotExist(err) {
		t.Fatal("read-only Landlock created file in workspace")
	}

	// Workspace-write policy must allow writing inside workspace, block outside, and filter env.
	wsCmd, err := landlockCommand(ctx, ExecutionOptions{
		Dir:     workspace,
		Command: "printf ok > allowed.txt && printf 'secret=%s' \"${BUDDY_SECRET-unset}\"",
		Policy:  policy.Policy{Sandbox: "workspace-write", Network: "disabled"},
		Env:     []string{"BUDDY_SECRET=should_not_leak", "PATH=/usr/bin:/bin"},
	})
	if err != nil {
		t.Fatalf("landlockCommand(workspace-write): %v", err)
	}
	out, err := wsCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("expected workspace-write Landlock to succeed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "secret=unset") || strings.Contains(string(out), "should_not_leak") {
		t.Fatalf("expected env filtering in Landlock child, got: %s", out)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "allowed.txt"))
	if err != nil || string(data) != "ok" {
		t.Fatalf("workspace write did not persist: %q %v", data, err)
	}

	// Reading outside workspace must be blocked.
	escapeCmd, err := landlockCommand(ctx, ExecutionOptions{
		Dir:     workspace,
		Command: "cat " + outsideFile,
		Policy:  policy.Policy{Sandbox: "workspace-write", Network: "disabled"},
		Env:     []string{"PATH=/usr/bin:/bin"},
	})
	if err != nil {
		t.Fatalf("landlockCommand(escape): %v", err)
	}
	if out, err := escapeCmd.CombinedOutput(); err == nil || strings.Contains(string(out), "TOP_SECRET_VALUE_99") {
		t.Fatalf("expected Landlock to block reading outside workspace: err=%v out=%s", err, out)
	}
}
