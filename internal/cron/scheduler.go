package cron

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// ErrJobNotFound is returned when a job ID does not exist in the scheduler store.
var ErrJobNotFound = errors.New("cron job not found")

// Scheduler manages scheduled cron jobs backed by an atomic JSON store.
type Scheduler struct {
	mu        sync.Mutex
	storePath string
	jobs      []Job
}

// NewScheduler loads existing jobs from storePath (if any) and returns a Scheduler.
func NewScheduler(storePath string) (*Scheduler, error) {
	if strings.TrimSpace(storePath) == "" {
		return nil, errors.New("cron: store path is required")
	}
	jobs, err := LoadJobs(storePath)
	if err != nil {
		return nil, err
	}
	return &Scheduler{
		storePath: storePath,
		jobs:      jobs,
	}, nil
}

func generateJobID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "job-" + hex.EncodeToString(b[:])
}

// Add validates expr, creates a new job scheduled strictly after now, persists
// it to disk, and returns a copy of the created Job.
func (s *Scheduler) Add(name, expr, prompt, workDir string, now time.Time) (*Job, error) {
	sched, err := ParseSchedule(expr)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, errors.New("cron: prompt is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	next := sched.Next(now)
	if next.IsZero() {
		return nil, fmt.Errorf("cron: schedule %q has no upcoming run time", expr)
	}

	job := Job{
		ID:        generateJobID(),
		Name:      strings.TrimSpace(name),
		Schedule:  sched.String(),
		Prompt:    prompt,
		WorkDir:   strings.TrimSpace(workDir),
		CreatedAt: now,
		NextRunAt: next,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, job)
	if err := SaveJobs(s.storePath, s.jobs); err != nil {
		s.jobs = s.jobs[:len(s.jobs)-1]
		return nil, err
	}
	cp := job
	return &cp, nil
}

// List returns a snapshot copy of all configured jobs.
func (s *Scheduler) List() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Job, len(s.jobs))
	copy(out, s.jobs)
	return out
}

// Pause marks the specified job as paused and persists the change.
func (s *Scheduler) Pause(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.jobs {
		if s.jobs[i].ID == id {
			prev := s.jobs[i].Paused
			s.jobs[i].Paused = true
			if err := SaveJobs(s.storePath, s.jobs); err != nil {
				s.jobs[i].Paused = prev
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrJobNotFound, id)
}

// Resume unpauses the specified job, recomputes NextRunAt after now if needed,
// and persists the change.
func (s *Scheduler) Resume(id string, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.jobs {
		if s.jobs[i].ID == id {
			sched, err := ParseSchedule(s.jobs[i].Schedule)
			if err != nil {
				return err
			}
			prevPaused := s.jobs[i].Paused
			prevNext := s.jobs[i].NextRunAt
			s.jobs[i].Paused = false
			s.jobs[i].NextRunAt = sched.Next(now)
			if err := SaveJobs(s.storePath, s.jobs); err != nil {
				s.jobs[i].Paused = prevPaused
				s.jobs[i].NextRunAt = prevNext
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrJobNotFound, id)
}

// Remove deletes the specified job and persists the change.
func (s *Scheduler) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.jobs {
		if s.jobs[i].ID == id {
			removed := s.jobs[i]
			s.jobs = append(s.jobs[:i], s.jobs[i+1:]...)
			if err := SaveJobs(s.storePath, s.jobs); err != nil {
				// Restore removed entry on save failure.
				s.jobs = append(s.jobs[:i], append([]Job{removed}, s.jobs[i:]...)...)
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrJobNotFound, id)
}

// Due returns all non-paused jobs whose NextRunAt <= now, advances each due
// job's LastRunAt and NextRunAt, and persists the updated state.
func (s *Scheduler) Due(now time.Time) []Job {
	if now.IsZero() {
		now = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var due []Job
	dirty := false
	for i := range s.jobs {
		j := &s.jobs[i]
		if j.Paused || j.NextRunAt.IsZero() || now.Before(j.NextRunAt) {
			continue
		}
		due = append(due, *j)
		j.LastRunAt = now
		if sched, err := ParseSchedule(j.Schedule); err == nil {
			j.NextRunAt = sched.Next(now)
		}
		dirty = true
	}
	if dirty {
		if err := SaveJobs(s.storePath, s.jobs); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to persist updated cron jobs to %s: %v\n", s.storePath, err)
		}
	}
	return due
}
