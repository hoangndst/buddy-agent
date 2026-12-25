package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/policy"
)

func TestBackgroundShell_LifecycleAndCleanup(t *testing.T) {
	dir := t.TempDir()
	customEnv := append(os.Environ(), "BUDDY_BG_SECRET=should_be_filtered")
	mgr := NewBackgroundShellManager(
		dir,
		WithBackgroundEnv(customEnv),
		WithBackgroundMaxOutputBytes(2000),
		WithBackgroundGracePeriod(300*time.Millisecond),
	)
	defer func() { _ = mgr.Close() }()

	bash := NewBashTool(dir, 5*time.Second, WithBackgroundManager(mgr))
	outTool := NewBashOutputTool(mgr)
	killTool := NewBashKillTool(mgr)

	ctx := context.Background()

	// 1. Start a fast command in background and inspect its output + env filtering.
	startOut, err := bash.Execute(ctx, json.RawMessage(`{"command": "echo bg-hello && printf 'secret=%s\n' \"${BUDDY_BG_SECRET-unset}\"", "background": true}`))
	if err != nil {
		t.Fatalf("start background bash failed: %v", err)
	}
	if !strings.Contains(startOut, "bg-1") {
		t.Fatalf("expected job ID bg-1, got: %s", startOut)
	}

	// Wait briefly for completion
	var statusOut string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		statusOut, err = outTool.Execute(ctx, json.RawMessage(`{"id": "bg-1"}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(statusOut, "Status: exited") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(statusOut, "Status: exited") || !strings.Contains(statusOut, "Exit Code: 0") {
		t.Fatalf("expected exited with code 0, got:\n%s", statusOut)
	}
	if !strings.Contains(statusOut, "bg-hello") {
		t.Errorf("expected stdout to contain bg-hello, got:\n%s", statusOut)
	}
	if !strings.Contains(statusOut, "secret=unset") || strings.Contains(statusOut, "should_be_filtered") {
		t.Errorf("expected BUDDY_BG_SECRET to be filtered, got:\n%s", statusOut)
	}

	// 2. Start a long-running command, list it, and kill it.
	_, err = bash.Execute(ctx, json.RawMessage(`{"command": "echo started; sleep 30", "background": true}`))
	if err != nil {
		t.Fatalf("start sleeping bash failed: %v", err)
	}

	listOut, err := outTool.Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("list background jobs failed: %v", err)
	}
	if !strings.Contains(listOut, "bg-1") || !strings.Contains(listOut, "bg-2") {
		t.Errorf("expected both jobs in list, got:\n%s", listOut)
	}

	killOut, err := killTool.Execute(ctx, json.RawMessage(`{"id": "bg-2"}`))
	if err != nil {
		t.Fatalf("kill failed: %v", err)
	}
	if !strings.Contains(killOut, "Status: killed") {
		t.Errorf("expected killed status, got:\n%s", killOut)
	}

	// Unknown job ID returns error.
	if _, err := outTool.Execute(ctx, json.RawMessage(`{"id": "bg-999"}`)); err == nil {
		t.Error("expected error for unknown job id")
	}
}

func TestBackgroundShell_PolicyEnforcement(t *testing.T) {
	dir := t.TempDir()
	mgr := NewBackgroundShellManager(dir, WithBackgroundPolicy(policy.Policy{Approval: "never"}))
	defer func() { _ = mgr.Close() }()

	if _, err := mgr.Start(context.Background(), "echo blocked", 0); err == nil {
		t.Fatal("expected approval:never policy to block background execution")
	}
}
