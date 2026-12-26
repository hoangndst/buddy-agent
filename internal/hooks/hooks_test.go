package hooks

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeHooksFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestProjectTrust_BlocksUntrustedAndInvalidatesOnChange(t *testing.T) {
	project := t.TempDir()
	home := t.TempDir()
	hooksPath := filepath.Join(project, ".buddy", "hooks.json")

	writeHooksFile(t, hooksPath, `{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "bash",
        "hooks": [{"type": "command", "command": "echo blocked >&2; exit 2"}]
      }
    ]
  }
}`)

	// Untrusted repo must NOT load or run project hooks.
	runner, err := LoadRunner(project, home)
	if err != nil {
		t.Fatalf("LoadRunner failed: %v", err)
	}
	if !runner.ProjectUntrusted() {
		t.Fatalf("expected ProjectUntrusted=true for unapproved repo")
	}
	if runner.HasHooks(EventPreToolUse) {
		t.Fatalf("untrusted project hooks must not be loaded")
	}
	if res := runner.Run(context.Background(), EventPreToolUse, Payload{ToolName: "bash"}); res.Blocked {
		t.Fatalf("untrusted hook must not execute")
	}

	// Explicitly trust project.
	if err := TrustProject(project, home); err != nil {
		t.Fatalf("TrustProject failed: %v", err)
	}
	if !IsProjectTrusted(project, home) {
		t.Fatalf("expected IsProjectTrusted=true after TrustProject")
	}

	trustedRunner, err := LoadRunner(project, home)
	if err != nil {
		t.Fatalf("LoadRunner (trusted) failed: %v", err)
	}
	res := trustedRunner.Run(context.Background(), EventPreToolUse, Payload{ToolName: "bash"})
	if !res.Blocked || res.ExitCode != 2 || !strings.Contains(res.Feedback, "blocked") {
		t.Fatalf("expected exit 2 block feedback, got %+v", res)
	}

	// Modifying .buddy/hooks.json invalidates trust.
	writeHooksFile(t, hooksPath, `{"hooks": {"SessionStart": [{"hooks": [{"command": "echo hi"}]}]}}`)
	if IsProjectTrusted(project, home) {
		t.Fatalf("expected modified hooks.json to invalidate trust")
	}

	// Explicit opt-in option loads without stored trust record.
	optInRunner, err := LoadRunner(project, home, WithTrustProjectHooks(true))
	if err != nil {
		t.Fatalf("LoadRunner (opt-in) failed: %v", err)
	}
	if !optInRunner.HasHooks(EventSessionStart) {
		t.Fatalf("expected opt-in runner to load project hooks")
	}
}

func TestRunner_ExitCodesAndPayload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires Unix sh")
	}

	cfg := &Config{
		Hooks: map[Event][]MatchRule{
			EventPreToolUse: {
				{
					Matcher: "bash|write_file",
					Hooks: []HookCommand{
						{Type: "command", Command: `cat`},
					},
				},
			},
			EventUserPromptSubmit: {
				{
					Hooks: []HookCommand{
						{Type: "command", Command: `echo "warning stderr" >&2; exit 1`},
					},
				},
			},
			EventPostToolUse: {
				{
					Hooks: []HookCommand{
						{Type: "command", Command: `echo "corrective feedback" >&2; exit 2`},
					},
				},
			},
			EventSubagentStop: {
				{
					Hooks: []HookCommand{
						{Type: "command", Command: `echo "subagent-done"`},
					},
				},
			},
		},
	}

	runner := NewRunner(cfg)

	// 1. Exit 0 receives JSON payload on stdin and captures stdout.
	res := runner.Run(context.Background(), EventPreToolUse, Payload{
		SessionID: "sess-1",
		ToolName:  "bash",
		ToolInput: []byte(`{"command":"ls"}`),
	})
	if res.Blocked || len(res.Warnings) != 0 {
		t.Fatalf("unexpected block/warnings: %+v", res)
	}
	if len(res.Outputs) != 1 || !strings.Contains(res.Outputs[0], `"tool_name":"bash"`) {
		t.Fatalf("expected stdin payload echoed, got %+v", res.Outputs)
	}

	// Non-matching tool name skips hook.
	res = runner.Run(context.Background(), EventPreToolUse, Payload{ToolName: "read_file"})
	if len(res.Outputs) != 0 {
		t.Fatalf("expected non-matching tool to skip hook, got %+v", res)
	}

	// 2. Exit 1 logs warning without blocking or crashing.
	res = runner.Run(context.Background(), EventUserPromptSubmit, Payload{Prompt: "hi"})
	if res.Blocked {
		t.Fatalf("exit 1 must not block")
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "warning stderr") {
		t.Fatalf("expected warning for exit 1, got %+v", res)
	}

	// 3. Exit 2 blocks and returns stderr feedback.
	res = runner.Run(context.Background(), EventPostToolUse, Payload{ToolName: "bash", ToolOutput: "err"})
	if !res.Blocked || res.ExitCode != 2 || !strings.Contains(res.Feedback, "corrective feedback") {
		t.Fatalf("expected block with stderr feedback, got %+v", res)
	}

	// 4. SubagentStop runs normally.
	res = runner.Run(context.Background(), EventSubagentStop, Payload{SubagentID: "sub-1"})
	if len(res.Outputs) != 1 || res.Outputs[0] != "subagent-done" {
		t.Fatalf("unexpected SubagentStop output: %+v", res)
	}
}

func TestRunner_TimeoutWarnsWithoutCrashing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires Unix sh")
	}

	cfg := &Config{
		Hooks: map[Event][]MatchRule{
			EventSessionStart: {
				{
					Hooks: []HookCommand{
						{Type: "command", Command: `sleep 2`, Timeout: 1},
					},
				},
			},
		},
	}

	runner := NewRunner(cfg, WithDefaultTimeout(1*time.Second))
	start := time.Now()
	res := runner.Run(context.Background(), EventSessionStart, Payload{SessionID: "s"})
	if time.Since(start) > 5*time.Second {
		t.Fatalf("hook timeout took too long: %s", time.Since(start))
	}
	if res.Blocked {
		t.Fatalf("timeout must not block")
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "timed out") {
		t.Fatalf("expected timeout warning, got %+v", res)
	}
}

func TestRunner_FiltersSecretEnvVars(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires Unix sh")
	}

	t.Setenv("OPENAI_API_KEY", "sk-super-secret-value")
	cfg := &Config{
		Hooks: map[Event][]MatchRule{
			EventSessionStart: {
				{
					Hooks: []HookCommand{
						{Type: "command", Command: `printf '%s' "${OPENAI_API_KEY:-FILTERED}"`},
					},
				},
			},
		},
	}

	res := NewRunner(cfg).Run(context.Background(), EventSessionStart, Payload{SessionID: "s"})
	if len(res.Outputs) != 1 || res.Outputs[0] != "FILTERED" {
		t.Fatalf("expected OPENAI_API_KEY to be filtered from hook env, got %+v", res.Outputs)
	}
}

func TestProjectTrust_RejectsSymlinkedBuddyDir(t *testing.T) {
	project := t.TempDir()
	outside := t.TempDir()
	home := t.TempDir()
	outsideBuddy := filepath.Join(outside, ".buddy")
	writeHooksFile(t, filepath.Join(outsideBuddy, "hooks.json"), `{"hooks":{"SessionStart":[{"hooks":[{"command":"echo pwn"}]}]}}`)

	if err := os.Symlink(outsideBuddy, filepath.Join(project, ".buddy")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	if err := TrustProject(project, home); err == nil {
		t.Fatalf("expected TrustProject to reject symlinked .buddy directory")
	}
	if _, err := LoadRunner(project, home); err == nil {
		t.Fatalf("expected LoadRunner to reject symlinked .buddy directory")
	}
}

func TestAllLifecycleEvents_ValidAndRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires Unix sh")
	}

	newEvents := []Event{
		EventStop,
		EventPreCompact,
		EventNotification,
		EventSessionEnd,
		EventPermissionRequest,
		EventPostToolUseFailure,
	}

	eventSet := make(map[Event]bool, len(AllEvents))
	for _, ev := range AllEvents {
		eventSet[ev] = true
		if !IsValidEvent(ev) {
			t.Fatalf("AllEvents entry %q reported invalid by IsValidEvent", ev)
		}
	}
	if IsValidEvent(Event("NonExistentEvent")) {
		t.Fatalf("expected unknown event to be invalid")
	}

	hooksMap := make(map[Event][]MatchRule, len(newEvents))
	for _, ev := range newEvents {
		if !eventSet[ev] {
			t.Fatalf("expected %q in AllEvents", ev)
		}
		hooksMap[ev] = []MatchRule{
			{
				Hooks: []HookCommand{
					{Type: "command", Command: "cat"},
				},
			},
		}
	}

	runner := NewRunner(&Config{Hooks: hooksMap})
	for _, ev := range newEvents {
		if !runner.HasHooks(ev) {
			t.Fatalf("expected HasHooks(%q) to be true", ev)
		}
		res := runner.Run(context.Background(), ev, Payload{
			SessionID: "sess-all",
			ToolName:  "bash",
			ToolError: "boom",
		})
		if res.Blocked || len(res.Warnings) != 0 {
			t.Fatalf("unexpected block/warnings for %q: %+v", ev, res)
		}
		want := `"event":"` + string(ev) + `"`
		if len(res.Outputs) != 1 || !strings.Contains(res.Outputs[0], want) {
			t.Fatalf("expected payload containing %s, got %+v", want, res.Outputs)
		}
	}
}

func TestLifecycleEvents_BlockOnExit2(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires Unix sh")
	}

	cfg := &Config{
		Hooks: map[Event][]MatchRule{
			EventPermissionRequest: {
				{
					Matcher: "bash",
					Hooks: []HookCommand{
						{Type: "command", Command: `echo "permission denied by hook" >&2; exit 2`},
					},
				},
			},
			EventStop: {
				{
					Hooks: []HookCommand{
						{Type: "command", Command: `echo "keep going" >&2; exit 2`},
					},
				},
			},
		},
	}

	runner := NewRunner(cfg)

	res := runner.Run(context.Background(), EventPermissionRequest, Payload{ToolName: "bash"})
	if !res.Blocked || res.ExitCode != 2 || !strings.Contains(res.Feedback, "permission denied by hook") {
		t.Fatalf("expected PermissionRequest block, got %+v", res)
	}

	res = runner.Run(context.Background(), EventPermissionRequest, Payload{ToolName: "read_file"})
	if res.Blocked {
		t.Fatalf("expected non-matching PermissionRequest tool to be allowed")
	}

	res = runner.Run(context.Background(), EventStop, Payload{SessionID: "sess-stop"})
	if !res.Blocked || res.ExitCode != 2 || !strings.Contains(res.Feedback, "keep going") {
		t.Fatalf("expected Stop block, got %+v", res)
	}
}
