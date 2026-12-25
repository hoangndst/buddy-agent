package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/execenv"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools/subprocess"
)

// BackgroundShellOption configures a BackgroundShellManager.
type BackgroundShellOption func(*BackgroundShellManager)

// WithBackgroundPolicy binds the session policy to every background shell invocation.
func WithBackgroundPolicy(p policy.Policy) BackgroundShellOption {
	return func(m *BackgroundShellManager) { m.policy = p.Defaults() }
}

// WithBackgroundEnv sets the base environment variables (still filtered through execenv.Filter).
func WithBackgroundEnv(env []string) BackgroundShellOption {
	return func(m *BackgroundShellManager) { m.env = env }
}

// WithBackgroundMaxOutputBytes sets the per-process ring-buffer output cap.
func WithBackgroundMaxOutputBytes(n int) BackgroundShellOption {
	return func(m *BackgroundShellManager) {
		if n > 0 {
			m.maxOutputBytes = n
		}
	}
}

// WithBackgroundGracePeriod sets the SIGTERM-to-SIGKILL grace period.
func WithBackgroundGracePeriod(d time.Duration) BackgroundShellOption {
	return func(m *BackgroundShellManager) {
		if d > 0 {
			m.gracePeriod = d
		}
	}
}

// BackgroundShellStatus summarizes the state and buffered output of a background shell job.
type BackgroundShellStatus struct {
	ID           string        `json:"id"`
	Command      string        `json:"command"`
	Status       string        `json:"status"` // "running", "exited", or "killed"
	ExitCode     int           `json:"exit_code"`
	Duration     time.Duration `json:"duration"`
	Stdout       string        `json:"stdout"`
	Stderr       string        `json:"stderr"`
	OmittedLines int           `json:"omitted_lines,omitempty"`
	OmittedBytes int64         `json:"omitted_bytes,omitempty"`
}

func (s BackgroundShellStatus) Format() string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Background Shell: %s\n", s.ID))
	b.WriteString(fmt.Sprintf("Command: %s\n", s.Command))
	b.WriteString(fmt.Sprintf("Status: %s\n", s.Status))
	if s.Status != "running" {
		b.WriteString(fmt.Sprintf("Exit Code: %d\n", s.ExitCode))
	}
	b.WriteString(fmt.Sprintf("Duration: %s\n", s.Duration.Round(time.Millisecond)))
	b.WriteString("Stdout:\n")
	if s.Stdout == "" {
		b.WriteString("(empty)\n")
	} else {
		b.WriteString(s.Stdout)
		if !strings.HasSuffix(s.Stdout, "\n") {
			b.WriteString("\n")
		}
	}
	b.WriteString("Stderr:\n")
	if s.Stderr == "" {
		b.WriteString("(empty)\n")
	} else {
		b.WriteString(s.Stderr)
		if !strings.HasSuffix(s.Stderr, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}

type bgJob struct {
	id      string
	command string
	proc    *subprocess.Process
	cancel  context.CancelFunc
}

func (j *bgJob) status() BackgroundShellStatus {
	snap := j.proc.Snapshot()
	state := "exited"
	if snap.Running {
		state = "running"
	} else if snap.Killed {
		state = "killed"
	}
	return BackgroundShellStatus{
		ID:           j.id,
		Command:      j.command,
		Status:       state,
		ExitCode:     snap.ExitCode,
		Duration:     snap.Duration,
		Stdout:       snap.Stdout,
		Stderr:       snap.Stderr,
		OmittedLines: snap.OmittedLines,
		OmittedBytes: snap.OmittedBytes,
	}
}

// BackgroundShellManager tracks long-running background shell commands with
// ring-buffered output and clean process-group teardown.
type BackgroundShellManager struct {
	workspace      string
	policy         policy.Policy
	env            []string
	maxOutputBytes int
	gracePeriod    time.Duration

	mu     sync.Mutex
	nextID int
	jobs   map[string]*bgJob
	closed bool
}

// NewBackgroundShellManager creates a BackgroundShellManager bound to workspace.
func NewBackgroundShellManager(workspace string, opts ...BackgroundShellOption) *BackgroundShellManager {
	m := &BackgroundShellManager{
		workspace:      workspace,
		maxOutputBytes: 10000,
		gracePeriod:    1500 * time.Millisecond,
		jobs:           make(map[string]*bgJob),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// Start launches command in the background (detached from the tool-call context)
// and returns its unique job ID.
func (m *BackgroundShellManager) Start(ctx context.Context, command string, timeout time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(command) == "" {
		return "", errors.New("command argument cannot be empty")
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errors.New("background shell manager is closed")
	}
	m.mu.Unlock()

	var runCtx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(context.Background(), timeout)
	} else {
		runCtx, cancel = context.WithCancel(context.Background())
	}

	runnerMaxBytes := m.maxOutputBytes - 256
	if runnerMaxBytes < 500 {
		runnerMaxBytes = 500
	}

	proc, err := subprocess.Start(runCtx, subprocess.ExecutionOptions{
		Policy:         m.policy,
		Command:        command,
		Dir:            m.workspace,
		GracePeriod:    m.gracePeriod,
		MaxOutputBytes: runnerMaxBytes,
		Env:            execenv.Filter(m.env),
	})
	if err != nil {
		cancel()
		return "", fmt.Errorf("failed to start background command: %w", err)
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		proc.Terminate()
		return "", errors.New("background shell manager is closed")
	}
	m.nextID++
	id := fmt.Sprintf("bg-%d", m.nextID)
	m.jobs[id] = &bgJob{
		id:      id,
		command: command,
		proc:    proc,
		cancel:  cancel,
	}
	m.mu.Unlock()

	// Cancel context when process completes to avoid timer leaks.
	go func() {
		<-proc.Done()
		cancel()
	}()

	return id, nil
}

// Output returns the current status and ring-buffered output for job id.
func (m *BackgroundShellManager) Output(id string) (BackgroundShellStatus, error) {
	m.mu.Lock()
	job, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return BackgroundShellStatus{}, fmt.Errorf("background shell %q not found", id)
	}
	return job.status(), nil
}

// Kill terminates job id's entire process group and returns its final status.
func (m *BackgroundShellManager) Kill(id string) (BackgroundShellStatus, error) {
	m.mu.Lock()
	job, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return BackgroundShellStatus{}, fmt.Errorf("background shell %q not found", id)
	}
	job.cancel()
	job.proc.Terminate()
	return job.status(), nil
}

// List returns statuses for all tracked background jobs sorted by ID.
func (m *BackgroundShellManager) List() []BackgroundShellStatus {
	m.mu.Lock()
	jobs := make([]*bgJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()

	sort.Slice(jobs, func(i, j int) bool {
		return jobs[i].id < jobs[j].id
	})
	res := make([]BackgroundShellStatus, len(jobs))
	for i, j := range jobs {
		res[i] = j.status()
	}
	return res
}

// Close terminates all running background shell process groups and prevents new jobs.
func (m *BackgroundShellManager) Close() error {
	m.mu.Lock()
	m.closed = true
	jobs := make([]*bgJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, j := range jobs {
		j.cancel()
		wg.Add(1)
		go func(job *bgJob) {
			defer wg.Done()
			job.proc.Terminate()
		}(j)
	}
	wg.Wait()
	return nil
}

// BashOutputTool inspects status and ring-buffered output of background shell jobs.
type BashOutputTool struct {
	manager *BackgroundShellManager
}

// NewBashOutputTool creates a new BashOutputTool backed by manager.
func NewBashOutputTool(manager *BackgroundShellManager) *BashOutputTool {
	return &BashOutputTool{manager: manager}
}

// Manager returns the underlying BackgroundShellManager.
func (t *BashOutputTool) Manager() *BackgroundShellManager {
	if t == nil {
		return nil
	}
	return t.manager
}

// Name returns the identifier of the tool.
func (t *BashOutputTool) Name() string { return "bash_output" }

// Description returns a human-readable explanation of the tool.
func (t *BashOutputTool) Description() string {
	return "Inspect status, exit code, and buffered stdout/stderr of a background shell job started with bash (background: true). Omit id to list all jobs."
}

// Parameters returns the JSON schema definition for tool arguments.
func (t *BashOutputTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id": map[string]any{
				"type":        "string",
				"description": "Background shell job ID (e.g. 'bg-1'). Omit to list all background jobs.",
			},
		},
	}
}

type bashOutputInput struct {
	ID string `json:"id"`
}

// Execute returns the status and output of a single job or lists all jobs.
func (t *BashOutputTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "", errors.New("background shell manager is not configured")
	}
	var input bashOutputInput
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &input); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
	}
	id := strings.TrimSpace(input.ID)
	if id == "" {
		jobs := t.manager.List()
		if len(jobs) == 0 {
			return "No background shell jobs.", nil
		}
		var b strings.Builder
		for _, j := range jobs {
			b.WriteString(fmt.Sprintf("%s  status=%s  exit_code=%d  duration=%s  cmd=%q\n",
				j.ID, j.Status, j.ExitCode, j.Duration.Round(time.Millisecond), j.Command))
		}
		return b.String(), nil
	}

	status, err := t.manager.Output(id)
	if err != nil {
		return "", err
	}
	return status.Format(), nil
}

// BashKillTool terminates a running background shell job and its process group.
type BashKillTool struct {
	manager *BackgroundShellManager
}

// NewBashKillTool creates a new BashKillTool backed by manager.
func NewBashKillTool(manager *BackgroundShellManager) *BashKillTool {
	return &BashKillTool{manager: manager}
}

// Name returns the identifier of the tool.
func (t *BashKillTool) Name() string { return "bash_kill" }

// Description returns a human-readable explanation of the tool.
func (t *BashKillTool) Description() string {
	return "Terminate a running background shell job and its entire process group, returning its final status and buffered output."
}

// Parameters returns the JSON schema definition for tool arguments.
func (t *BashKillTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id": map[string]any{
				"type":        "string",
				"description": "Background shell job ID to kill (e.g. 'bg-1').",
			},
		},
		"required": []string{"id"},
	}
}

type bashKillInput struct {
	ID string `json:"id"`
}

// Execute kills the specified background shell job.
func (t *BashKillTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "", errors.New("background shell manager is not configured")
	}
	var input bashKillInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	id := strings.TrimSpace(input.ID)
	if id == "" {
		return "", errors.New("id cannot be empty")
	}
	status, err := t.manager.Kill(id)
	if err != nil {
		return "", err
	}
	return status.Format(), nil
}
