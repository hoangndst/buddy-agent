package cron

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Job represents a persisted scheduled prompt job.
type Job struct {
	ID        string    `json:"id"`
	Name      string    `json:"name,omitempty"`
	Schedule  string    `json:"schedule"`
	Prompt    string    `json:"prompt"`
	WorkDir   string    `json:"work_dir,omitempty"`
	Paused    bool      `json:"paused,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	LastRunAt time.Time `json:"last_run_at,omitempty"`
	NextRunAt time.Time `json:"next_run_at,omitempty"`
}

// DefaultStorePath returns ~/.buddy/cron.json for the given home directory.
func DefaultStorePath(userHome string) string {
	return filepath.Join(userHome, ".buddy", "cron.json")
}

// LoadJobs reads jobs from path. Returns an empty slice if the file does not exist.
func LoadJobs(path string) ([]Job, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Job{}, nil
		}
		return nil, fmt.Errorf("read cron store (%s): %w", path, err)
	}
	if len(data) == 0 {
		return []Job{}, nil
	}
	var jobs []Job
	if err := json.Unmarshal(data, &jobs); err != nil {
		return nil, fmt.Errorf("decode cron store (%s): %w", path, err)
	}
	if jobs == nil {
		jobs = []Job{}
	}
	return jobs, nil
}

// SaveJobs atomically writes jobs to path with 0600 permissions.
func SaveJobs(path string, jobs []Job) error {
	if jobs == nil {
		jobs = []Job{}
	}
	data, err := json.MarshalIndent(jobs, "", "  ")
	if err != nil {
		return fmt.Errorf("encode cron store: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create cron store dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".cron-*")
	if err != nil {
		return fmt.Errorf("create temp cron file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
