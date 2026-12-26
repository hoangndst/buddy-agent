package cron

import (
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
)

func TestCronCmd_Workflow(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()

	f := cmdutil.NewFactory()
	f.UserHome = func() (string, error) { return home, nil }
	f.WorkDir = func() (string, error) { return workDir, nil }
	streams, _, out, _ := cmdutil.TestIOStreams()
	f.IOStreams = streams

	run := func(args ...string) (string, error) {
		out.Reset()
		cmd := NewCronCmd(f)
		cmd.SetArgs(args)
		cmd.SetOut(out)
		cmd.SetErr(out)
		err := cmd.Execute()
		return out.String(), err
	}

	// Empty list.
	got, err := run("list")
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if !strings.Contains(got, "No cron jobs configured") {
		t.Fatalf("expected empty message, got %q", got)
	}

	// Add job.
	got, err = run("add", "--name", "nightly", "--schedule", "0 2 * * *", "--prompt", "run audit")
	if err != nil {
		t.Fatalf("add failed: %v", err)
	}
	if !strings.Contains(got, "Added job job-") {
		t.Fatalf("unexpected add output: %q", got)
	}
	fields := strings.Fields(got)
	jobID := fields[2]

	// List shows active job and daemon status columns (gracefully '-' when daemon is not running).
	got, err = run("list", "--socket", workDir+"/no-such-daemon.sock")
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if !strings.Contains(got, jobID) || !strings.Contains(got, "active") || !strings.Contains(got, "nightly") ||
		!strings.Contains(got, "LAST RUN") || !strings.Contains(got, "ERROR") {
		t.Fatalf("unexpected list output: %q", got)
	}

	// Pause job.
	if _, err := run("pause", jobID); err != nil {
		t.Fatalf("pause failed: %v", err)
	}
	got, _ = run("list")
	if !strings.Contains(got, "paused") {
		t.Fatalf("expected paused status, got %q", got)
	}

	// Resume job.
	if _, err := run("resume", jobID); err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	got, _ = run("list")
	if !strings.Contains(got, "active") {
		t.Fatalf("expected active status after resume, got %q", got)
	}

	// Remove job.
	if _, err := run("remove", jobID); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	got, _ = run("list")
	if !strings.Contains(got, "No cron jobs configured") {
		t.Fatalf("expected empty list after remove, got %q", got)
	}
}
