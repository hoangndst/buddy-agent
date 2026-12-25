//go:build !windows

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/policy"
)

func TestPTYShell_InteractiveEchoCatRoundTripAndEnvFilter(t *testing.T) {
	dir := t.TempDir()
	env := append(os.Environ(), "BUDDY_PTY_SECRET=should_be_filtered")
	mgr := NewPTYShellManager(dir, WithPTYEnv(env), WithPTYGracePeriod(300*time.Millisecond))
	defer func() { _ = mgr.Close() }()

	startTool := NewPTYStartTool(mgr)
	writeTool := NewPTYWriteTool(mgr)
	readTool := NewPTYReadTool(mgr)
	killTool := NewPTYKillTool(mgr)
	ctx := context.Background()

	// 1. Start a fast command verifying cwd and env filtering.
	out, err := startTool.Execute(ctx, json.RawMessage(`{"command": "pwd && printf 'secret=%s\\n' \"${BUDDY_PTY_SECRET-unset}\""}`))
	if err != nil {
		t.Fatalf("pty_start failed: %v", err)
	}
	if !strings.Contains(out, "PTY ID: pty-1") {
		t.Fatalf("expected pty-1 in output, got:\n%s", out)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		out, err = readTool.Execute(ctx, json.RawMessage(`{"pty_id": "pty-1", "wait_ms": 200}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "Status: exited") {
			break
		}
	}
	if !strings.Contains(out, "Status: exited") || !strings.Contains(out, "Exit Code: 0") {
		t.Fatalf("expected exited with code 0, got:\n%s", out)
	}
	if !strings.Contains(out, dir) {
		t.Errorf("expected pwd output to contain workspace %q, got:\n%s", dir, out)
	}
	if !strings.Contains(out, "secret=unset") || strings.Contains(out, "should_be_filtered") {
		t.Errorf("expected BUDDY_PTY_SECRET to be filtered, got:\n%s", out)
	}

	// 2. Start interactive cat, write input, read echoed output, then send Ctrl+C.
	startOut, err := startTool.Execute(ctx, json.RawMessage(`{"command": "cat", "cols": 100, "rows": 30}`))
	if err != nil {
		t.Fatalf("pty_start cat failed: %v", err)
	}
	if !strings.Contains(startOut, "PTY ID: pty-2") {
		t.Fatalf("expected pty-2, got:\n%s", startOut)
	}

	if _, err := writeTool.Execute(ctx, json.RawMessage(`{"pty_id": "pty-2", "input": "hello-pty\n"}`)); err != nil {
		t.Fatalf("pty_write failed: %v", err)
	}

	var readOut string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		readOut, err = readTool.Execute(ctx, json.RawMessage(`{"pty_id": "pty-2", "wait_ms": 200}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(readOut, "hello-pty") {
			break
		}
	}
	if !strings.Contains(readOut, "hello-pty") {
		t.Fatalf("expected echoed hello-pty in output, got:\n%s", readOut)
	}

	// Send Ctrl+C (\x03 / JSON \u0003) to interrupt cat.
	if _, err := writeTool.Execute(ctx, json.RawMessage(`{"pty_id": "pty-2", "input": "\u0003"}`)); err != nil {
		t.Fatalf("pty_write Ctrl+C failed: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		readOut, err = readTool.Execute(ctx, json.RawMessage(`{"pty_id": "pty-2", "wait_ms": 200}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(readOut, "Status: exited") {
			break
		}
	}
	if !strings.Contains(readOut, "Status: exited") {
		t.Fatalf("expected cat to exit after Ctrl+C, got:\n%s", readOut)
	}

	// Calling pty_kill on an exited session should return exited status without error.
	killOut, err := killTool.Execute(ctx, json.RawMessage(`{"pty_id": "pty-2"}`))
	if err != nil {
		t.Fatalf("pty_kill on exited session failed: %v", err)
	}
	if !strings.Contains(killOut, "Status: exited") {
		t.Fatalf("expected exited status after kill on exited session, got:\n%s", killOut)
	}
}

func TestPTYShell_ExitStatusAndKill(t *testing.T) {
	dir := t.TempDir()
	mgr := NewPTYShellManager(dir, WithPTYGracePeriod(200*time.Millisecond))
	defer func() { _ = mgr.Close() }()
	ctx := context.Background()

	// Non-zero exit code.
	st, err := mgr.Start(ctx, "exit 42", 80, 24, 5*time.Second)
	if err != nil {
		t.Fatalf("start exit 42 failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && st.Status == "running" {
		st, err = mgr.Read(ctx, st.PTYID, 100)
		if err != nil {
			t.Fatal(err)
		}
	}
	if st.Status != "exited" || st.ExitCode != 42 {
		t.Fatalf("expected exited with code 42, got %+v", st)
	}

	// Kill a long-running process group.
	sleepSt, err := mgr.Start(ctx, "sleep 30", 80, 24, 0)
	if err != nil {
		t.Fatalf("start sleep failed: %v", err)
	}
	killed, err := mgr.Kill(sleepSt.PTYID)
	if err != nil {
		t.Fatalf("kill failed: %v", err)
	}
	if killed.Status != "exited" {
		t.Fatalf("expected exited status after kill, got %+v", killed)
	}
}

func TestPTYShell_MaxConcurrentLimitAndClose(t *testing.T) {
	dir := t.TempDir()
	mgr := NewPTYShellManager(dir, WithPTYGracePeriod(200*time.Millisecond))
	ctx := context.Background()

	ids := make([]string, 0, defaultMaxPTYs)
	for i := 0; i < defaultMaxPTYs; i++ {
		st, err := mgr.Start(ctx, "sleep 30", 80, 24, 0)
		if err != nil {
			t.Fatalf("failed to start PTY %d: %v", i+1, err)
		}
		ids = append(ids, st.PTYID)
	}

	// 9th concurrent PTY must fail.
	if _, err := mgr.Start(ctx, "sleep 30", 80, 24, 0); err == nil {
		t.Fatal("expected error when exceeding max concurrent PTYs")
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	for _, id := range ids {
		st, err := mgr.Read(ctx, id, 0)
		if err != nil {
			t.Fatalf("read %s after Close failed: %v", id, err)
		}
		if st.Status != "exited" {
			t.Errorf("expected %s to be exited after Close, got %s", id, st.Status)
		}
	}

	// Starting after Close must fail.
	if _, err := mgr.Start(ctx, "echo nope", 80, 24, 0); err == nil {
		t.Fatal("expected error starting PTY after Close")
	}
}

func TestPTYShell_RingBufferCap(t *testing.T) {
	rb := newPTYRingBuffer(defaultPTYRingBufferBytes)

	// Write more than 256 KiB.
	chunk := bytes.Repeat([]byte("A"), 1024)
	for i := 0; i < 300; i++ {
		if _, err := rb.Write(chunk); err != nil {
			t.Fatalf("ring buffer write %d failed: %v", i, err)
		}
	}
	marker := []byte("TAIL_MARKER")
	if _, err := rb.Write(marker); err != nil {
		t.Fatal(err)
	}

	out, truncated, total := rb.Snapshot()
	if !truncated {
		t.Fatal("expected ring buffer to report truncated=true")
	}
	if len(out) != defaultPTYRingBufferBytes {
		t.Fatalf("expected ring buffer len %d, got %d", defaultPTYRingBufferBytes, len(out))
	}
	if !strings.HasSuffix(out, string(marker)) {
		t.Fatalf("expected ring buffer output to end with %q", marker)
	}
	wantTotal := int64(300*len(chunk) + len(marker))
	if total != wantTotal {
		t.Fatalf("expected total bytes %d, got %d", wantTotal, total)
	}
}

func TestPTYShell_PolicyEnforcementAndValidation(t *testing.T) {
	dir := t.TempDir()
	mgr := NewPTYShellManager(dir, WithPTYPolicy(policy.Policy{Approval: "never"}))
	defer func() { _ = mgr.Close() }()

	if _, err := mgr.Start(context.Background(), "echo blocked", 80, 24, 0); err == nil {
		t.Fatal("expected approval:never policy to block PTY start")
	}

	mgrOK := NewPTYShellManager(dir)
	defer func() { _ = mgrOK.Close() }()
	if _, err := mgrOK.Start(context.Background(), "   ", 80, 24, 0); err == nil {
		t.Fatal("expected error for empty command")
	}
	if _, err := mgrOK.Read(context.Background(), fmt.Sprintf("pty-%d", 999), 0); err == nil {
		t.Fatal("expected error for unknown pty_id")
	}
	if err := mgrOK.Write("pty-999", "hi"); err == nil {
		t.Fatal("expected error writing to unknown pty_id")
	}
	if _, err := mgrOK.Kill("pty-999"); err == nil {
		t.Fatal("expected error killing unknown pty_id")
	}
}
