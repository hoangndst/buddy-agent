package cron

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestParseScheduleAndNext(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 15, 30, 0, time.UTC) // Sunday

	tests := []struct {
		name string
		expr string
		want time.Time
	}{
		{
			name: "every minute",
			expr: "* * * * *",
			want: time.Date(2026, 3, 1, 10, 16, 0, 0, time.UTC),
		},
		{
			name: "step minutes",
			expr: "*/15 * * * *",
			want: time.Date(2026, 3, 1, 10, 30, 0, 0, time.UTC),
		},
		{
			name: "daily 9am",
			expr: "0 9 * * *",
			want: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC),
		},
		{
			name: "list and range",
			expr: "0,30 12-14 * * *",
			want: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		},
		{
			name: "weekday monday",
			expr: "0 8 * * 1",
			want: time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC),
		},
		{
			name: "sunday as 7",
			expr: "0 11 * * 7",
			want: time.Date(2026, 3, 1, 11, 0, 0, 0, time.UTC),
		},
		{
			name: "dom and dow both restricted (OR semantics)",
			expr: "0 12 15 * 1",
			// Monday March 2 comes before March 15.
			want: time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC),
		},
		{
			name: "year rollover",
			expr: "5 0 1 1 *",
			want: time.Date(2027, 1, 1, 0, 5, 0, 0, time.UTC),
		},
		{
			name: "leap day",
			expr: "0 0 29 2 *",
			want: time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sched, err := ParseSchedule(tc.expr)
			if err != nil {
				t.Fatalf("ParseSchedule(%q) failed: %v", tc.expr, err)
			}
			got := sched.Next(base)
			if !got.Equal(tc.want) {
				t.Fatalf("Next(%s) = %s, want %s", base, got, tc.want)
			}
		})
	}
}

func TestParseSchedule_Invalid(t *testing.T) {
	invalids := []string{
		"",
		"* * * *",
		"* * * * * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * * 13 *",
		"* * * * 8",
		"*/0 * * * *",
		"10-5 * * * *",
		"abc * * * *",
	}
	for _, expr := range invalids {
		if _, err := ParseSchedule(expr); err == nil {
			t.Errorf("expected error for invalid schedule %q", expr)
		}
	}
}

func TestScheduler_LifecycleAndPermissions(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), ".buddy", "cron.json")
	sched, err := NewScheduler(storePath)
	if err != nil {
		t.Fatalf("NewScheduler failed: %v", err)
	}

	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	job, err := sched.Add("check-ci", "*/30 * * * *", "check CI status", "/repo", now)
	if err != nil {
		t.Fatalf("Add failed: %v", err)
	}
	if !job.NextRunAt.Equal(time.Date(2026, 3, 1, 10, 30, 0, 0, time.UTC)) {
		t.Fatalf("unexpected NextRunAt: %s", job.NextRunAt)
	}

	// Verify 0600 permissions.
	info, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", info.Mode().Perm())
	}

	// Not due before 10:30.
	if due := sched.Due(now.Add(10 * time.Minute)); len(due) != 0 {
		t.Fatalf("expected no due jobs at 10:10, got %+v", due)
	}

	// Due at 10:30 and advances NextRunAt to 11:00.
	due := sched.Due(now.Add(30 * time.Minute))
	if len(due) != 1 || due[0].ID != job.ID {
		t.Fatalf("expected job %s due at 10:30, got %+v", job.ID, due)
	}
	if list := sched.List(); !list[0].NextRunAt.Equal(now.Add(60 * time.Minute)) {
		t.Fatalf("expected NextRunAt advanced to 11:00, got %s", list[0].NextRunAt)
	}

	// Pause prevents Due.
	if err := sched.Pause(job.ID); err != nil {
		t.Fatalf("Pause failed: %v", err)
	}
	if due := sched.Due(now.Add(2 * time.Hour)); len(due) != 0 {
		t.Fatalf("expected paused job not to run, got %+v", due)
	}

	// Resume re-enables and recomputes NextRunAt.
	if err := sched.Resume(job.ID, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("Resume failed: %v", err)
	}

	// Reload from disk confirms persistence.
	reloaded, err := NewScheduler(storePath)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if jobs := reloaded.List(); len(jobs) != 1 || jobs[0].Paused {
		t.Fatalf("unexpected reloaded jobs: %+v", jobs)
	}

	// Remove deletes job and subsequent remove returns ErrJobNotFound.
	if err := reloaded.Remove(job.ID); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	if err := reloaded.Remove(job.ID); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("expected ErrJobNotFound, got %v", err)
	}
}

func TestScheduler_ConcurrentRace(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "cron.json")
	sched, err := NewScheduler(storePath)
	if err != nil {
		t.Fatalf("NewScheduler failed: %v", err)
	}

	now := time.Now().UTC()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			job, err := sched.Add("concurrent", "* * * * *", "ping", ".", now)
			if err != nil {
				t.Errorf("Add failed: %v", err)
				return
			}
			_ = sched.List()
			_ = sched.Due(now.Add(2 * time.Minute))
			_ = sched.Pause(job.ID)
			_ = sched.Resume(job.ID, now.Add(3*time.Minute))
			_ = sched.Remove(job.ID)
		}()
	}
	wg.Wait()
	if got := len(sched.List()); got != 0 {
		t.Fatalf("expected 0 remaining jobs, got %d", got)
	}
}
