//go:build !windows

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/hoangndst/buddy-agent/internal/execenv"
	"github.com/hoangndst/buddy-agent/internal/policy"
)

const (
	defaultPTYRingBufferBytes = 256 * 1024 // 256 KiB per PTY
	defaultMaxPTYs            = 8
	defaultPTYCols            = 80
	defaultPTYRows            = 24
	defaultPTYGracePeriod     = 1500 * time.Millisecond
	maxPTYWaitMS              = 5000
	initialPTYWait            = 150 * time.Millisecond
)

// PTYShellOption configures a PTYShellManager.
type PTYShellOption func(*PTYShellManager)

// WithPTYPolicy binds the session policy to PTY shell invocations.
func WithPTYPolicy(p policy.Policy) PTYShellOption {
	return func(m *PTYShellManager) { m.policy = p.Defaults() }
}

// WithPTYEnv sets the base environment variables (still filtered through execenv.Filter).
func WithPTYEnv(env []string) PTYShellOption {
	return func(m *PTYShellManager) { m.env = env }
}

// WithPTYGracePeriod sets the SIGTERM-to-SIGKILL grace period for Kill/Close.
func WithPTYGracePeriod(d time.Duration) PTYShellOption {
	return func(m *PTYShellManager) {
		if d > 0 {
			m.gracePeriod = d
		}
	}
}

// WithPTYMaxSessions overrides the maximum concurrent running PTY sessions.
func WithPTYMaxSessions(n int) PTYShellOption {
	return func(m *PTYShellManager) {
		if n > 0 {
			m.maxSessions = n
		}
	}
}

// PTYShellStatus summarizes the state and buffered output of an interactive PTY session.
type PTYShellStatus struct {
	PTYID      string `json:"pty_id"`
	Command    string `json:"command"`
	Status     string `json:"status"` // "running" or "exited"
	ExitCode   int    `json:"exit_code"`
	Output     string `json:"output"`
	Truncated  bool   `json:"truncated,omitempty"`
	TotalBytes int64  `json:"total_bytes,omitempty"`
}

// Format renders a human- and LLM-readable summary of the PTY session status.
func (s PTYShellStatus) Format() string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("PTY ID: %s\n", s.PTYID))
	b.WriteString(fmt.Sprintf("Status: %s\n", s.Status))
	if s.Status == "exited" {
		b.WriteString(fmt.Sprintf("Exit Code: %d\n", s.ExitCode))
	}
	if s.Truncated {
		b.WriteString(fmt.Sprintf("Note: output truncated to latest %d bytes (total received: %d bytes)\n",
			defaultPTYRingBufferBytes, s.TotalBytes))
	}
	b.WriteString("Output:\n")
	if s.Output == "" {
		b.WriteString("(empty)\n")
	} else {
		b.WriteString(s.Output)
		if !strings.HasSuffix(s.Output, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}

// ptyRingBuffer is a thread-safe fixed-capacity circular buffer that retains
// the most recent cap bytes written to it.
type ptyRingBuffer struct {
	mu        sync.Mutex
	buf       []byte
	head      int
	size      int
	total     int64
	truncated bool
}

func newPTYRingBuffer(capacity int) *ptyRingBuffer {
	if capacity <= 0 {
		capacity = defaultPTYRingBufferBytes
	}
	return &ptyRingBuffer{
		buf: make([]byte, capacity),
	}
}

func (r *ptyRingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	r.total += int64(len(p))
	capacity := len(r.buf)
	if len(p) >= capacity {
		copy(r.buf, p[len(p)-capacity:])
		r.head = 0
		r.size = capacity
		r.truncated = true
		return len(p), nil
	}
	for _, b := range p {
		r.buf[r.head] = b
		r.head = (r.head + 1) % capacity
		if r.size == capacity {
			r.truncated = true
		} else {
			r.size++
		}
	}
	return len(p), nil
}

func (r *ptyRingBuffer) Snapshot() (output string, truncated bool, total int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.size == 0 {
		return "", r.truncated, r.total
	}
	out := make([]byte, r.size)
	start := (r.head - r.size + len(r.buf)) % len(r.buf)
	first := copy(out, r.buf[start:])
	if first < r.size {
		copy(out[first:], r.buf[:r.size-first])
	}
	return string(out), r.truncated, r.total
}

func (r *ptyRingBuffer) TotalBytes() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.total
}

type ptySession struct {
	id       string
	command  string
	ptmx     *os.File
	cmd      *exec.Cmd
	buf      *ptyRingBuffer
	waitDone chan struct{}
	readDone chan struct{}
	notify   chan struct{}
	cancel   context.CancelFunc
	grace    time.Duration

	closePTYOnce sync.Once
	termOnce     sync.Once
	writeMu      sync.Mutex

	mu       sync.Mutex
	finished bool
	exitCode int
	killed   bool
}

func (s *ptySession) closePTMX() {
	s.closePTYOnce.Do(func() {
		_ = s.ptmx.Close()
	})
}

func (s *ptySession) signalNotify() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *ptySession) status() PTYShellStatus {
	s.mu.Lock()
	finished := s.finished
	exitCode := s.exitCode
	s.mu.Unlock()

	out, truncated, total := s.buf.Snapshot()
	state := "running"
	if finished {
		state = "exited"
	} else {
		exitCode = -1
	}
	return PTYShellStatus{
		PTYID:      s.id,
		Command:    s.command,
		Status:     state,
		ExitCode:   exitCode,
		Output:     out,
		Truncated:  truncated,
		TotalBytes: total,
	}
}

func (s *ptySession) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.finished
}

func (s *ptySession) write(data []byte) error {
	s.mu.Lock()
	finished := s.finished
	s.mu.Unlock()
	if finished {
		return fmt.Errorf("pty %q has already exited", s.id)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.ptmx.Write(data)
	return err
}

func (s *ptySession) terminate() PTYShellStatus {
	s.mu.Lock()
	alreadyDone := s.finished
	if !alreadyDone {
		s.killed = true
	}
	s.mu.Unlock()

	s.cancel()

	if !alreadyDone {
		s.termOnce.Do(func() {
			if s.cmd.Process != nil {
				pid := s.cmd.Process.Pid
				// creack/pty calls setsid+setctty, so pgid == pid.
				_ = syscall.Kill(-pid, syscall.SIGTERM)
			}
			timer := time.NewTimer(s.grace)
			defer timer.Stop()

			select {
			case <-s.waitDone:
			case <-timer.C:
				if s.cmd.Process != nil {
					_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
				}
				<-s.waitDone
			}
		})
	} else {
		<-s.waitDone
	}

	s.closePTMX()
	select {
	case <-s.readDone:
	case <-time.After(200 * time.Millisecond):
	}
	return s.status()
}

// PTYShellManager manages concurrent interactive PTY shell sessions bound to
// a workspace directory with bounded ring buffers and process-group cleanup.
type PTYShellManager struct {
	workspace   string
	policy      policy.Policy
	env         []string
	gracePeriod time.Duration
	maxSessions int

	mu       sync.Mutex
	nextID   int
	sessions map[string]*ptySession
	closed   bool
}

// NewPTYShellManager creates a PTYShellManager confined to workspace.
func NewPTYShellManager(workspace string, opts ...PTYShellOption) *PTYShellManager {
	m := &PTYShellManager{
		workspace:   workspace,
		gracePeriod: defaultPTYGracePeriod,
		maxSessions: defaultMaxPTYs,
		sessions:    make(map[string]*ptySession),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

func buildPTYEnv(base []string) []string {
	env := execenv.Filter(base)
	hasTerm := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "TERM=") {
			hasTerm = true
			break
		}
	}
	if !hasTerm {
		env = append(env, "TERM=xterm-256color")
	}
	return env
}

func resolvePTYShell(command string) (string, []string) {
	if p, err := exec.LookPath("bash"); err == nil && p != "" {
		return p, []string{"-c", command}
	}
	return "sh", []string{"-c", command}
}

// Start launches a new interactive PTY process inside the configured workspace.
func (m *PTYShellManager) Start(ctx context.Context, command string, cols, rows int, timeout time.Duration) (PTYShellStatus, error) {
	if err := ctx.Err(); err != nil {
		return PTYShellStatus{}, err
	}
	if strings.TrimSpace(command) == "" {
		return PTYShellStatus{}, errors.New("command argument cannot be empty")
	}
	if err := m.policy.Validate(); err != nil {
		return PTYShellStatus{}, err
	}
	if m.policy.Approval == "never" {
		return PTYShellStatus{}, errors.New("shell execution requires approval")
	}
	if cols <= 0 {
		cols = defaultPTYCols
	}
	if rows <= 0 {
		rows = defaultPTYRows
	}

	absWorkspace, err := filepath.Abs(m.workspace)
	if err != nil {
		return PTYShellStatus{}, fmt.Errorf("resolve pty workspace: %w", err)
	}
	info, err := os.Stat(absWorkspace)
	if err != nil {
		return PTYShellStatus{}, fmt.Errorf("stat pty workspace: %w", err)
	}
	if !info.IsDir() {
		return PTYShellStatus{}, fmt.Errorf("pty workspace %q is not a directory", absWorkspace)
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return PTYShellStatus{}, errors.New("pty shell manager is closed")
	}
	running := 0
	for _, s := range m.sessions {
		if s.isRunning() {
			running++
		}
	}
	if running >= m.maxSessions {
		m.mu.Unlock()
		return PTYShellStatus{}, fmt.Errorf("maximum concurrent PTY limit reached (%d)", m.maxSessions)
	}
	m.nextID++
	id := fmt.Sprintf("pty-%d", m.nextID)
	m.mu.Unlock()

	var runCtx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(context.Background(), timeout)
	} else {
		runCtx, cancel = context.WithCancel(context.Background())
	}

	shellBin, shellArgs := resolvePTYShell(command)
	cmd := exec.Command(shellBin, shellArgs...)
	cmd.Dir = absWorkspace
	cmd.Env = buildPTYEnv(m.env)

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{
		Rows: uint16(rows),
		Cols: uint16(cols),
	})
	if err != nil {
		cancel()
		return PTYShellStatus{}, fmt.Errorf("failed to start pty: %w", err)
	}

	sess := &ptySession{
		id:       id,
		command:  command,
		ptmx:     ptmx,
		cmd:      cmd,
		buf:      newPTYRingBuffer(defaultPTYRingBufferBytes),
		waitDone: make(chan struct{}),
		readDone: make(chan struct{}),
		notify:   make(chan struct{}, 1),
		cancel:   cancel,
		grace:    m.gracePeriod,
	}

	// Reader goroutine drains the PTY master into the bounded ring buffer.
	go func() {
		defer close(sess.readDone)
		tmp := make([]byte, 4096)
		for {
			n, err := sess.ptmx.Read(tmp)
			if n > 0 {
				_, _ = sess.buf.Write(tmp[:n])
				sess.signalNotify()
			}
			if err != nil {
				if !errors.Is(err, io.EOF) && !errors.Is(err, syscall.EIO) && !errors.Is(err, os.ErrClosed) {
					_, _ = sess.buf.Write([]byte(fmt.Sprintf("\n[pty read error: %v]\n", err)))
					sess.signalNotify()
				}
				return
			}
		}
	}()

	// Waiter goroutine tracks process exit and exit code.
	go func() {
		waitErr := cmd.Wait()
		code := 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}

		// Close PTY master so reader exits after draining any buffered kernel bytes.
		select {
		case <-sess.readDone:
		case <-time.After(100 * time.Millisecond):
			sess.closePTMX()
			<-sess.readDone
		}

		sess.mu.Lock()
		sess.finished = true
		sess.exitCode = code
		sess.mu.Unlock()
		sess.signalNotify()
		close(sess.waitDone)
		cancel()
	}()

	// Timeout / cancellation watcher.
	go func() {
		select {
		case <-sess.waitDone:
		case <-runCtx.Done():
			sess.terminate()
		}
	}()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		sess.terminate()
		return PTYShellStatus{}, errors.New("pty shell manager is closed")
	}
	m.sessions[id] = sess
	m.mu.Unlock()

	// Briefly wait for initial output or quick exit.
	return m.waitForOutput(ctx, sess, initialPTYWait, 0), nil
}

func (m *PTYShellManager) waitForOutput(ctx context.Context, sess *ptySession, wait time.Duration, baselineBytes int64) PTYShellStatus {
	if wait > 0 && sess.isRunning() && sess.buf.TotalBytes() == baselineBytes {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		for sess.isRunning() && sess.buf.TotalBytes() == baselineBytes {
			select {
			case <-sess.notify:
			case <-sess.waitDone:
			case <-timer.C:
				return sess.status()
			case <-ctx.Done():
				return sess.status()
			}
		}
	}
	return sess.status()
}

func (m *PTYShellManager) lookup(id string) (*ptySession, error) {
	m.mu.Lock()
	sess, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("pty session %q not found", id)
	}
	return sess, nil
}

// Write sends raw input (text or control characters such as "\n" or "\x03")
// to the specified PTY session's master fd.
func (m *PTYShellManager) Write(id, input string) error {
	sess, err := m.lookup(id)
	if err != nil {
		return err
	}
	return sess.write([]byte(input))
}

// Read returns buffered output, status, and exit code for the specified PTY.
// If waitMS > 0 (capped at 5000ms) and the process is still running, it waits
// up to waitMS for new output or process exit.
func (m *PTYShellManager) Read(ctx context.Context, id string, waitMS int) (PTYShellStatus, error) {
	sess, err := m.lookup(id)
	if err != nil {
		return PTYShellStatus{}, err
	}
	if waitMS < 0 {
		waitMS = 0
	}
	if waitMS > maxPTYWaitMS {
		waitMS = maxPTYWaitMS
	}
	baseline := sess.buf.TotalBytes()
	return m.waitForOutput(ctx, sess, time.Duration(waitMS)*time.Millisecond, baseline), nil
}

// Kill terminates the PTY session's process group cleanly (SIGTERM -> SIGKILL).
func (m *PTYShellManager) Kill(id string) (PTYShellStatus, error) {
	sess, err := m.lookup(id)
	if err != nil {
		return PTYShellStatus{}, err
	}
	return sess.terminate(), nil
}

// Close terminates all running PTY sessions and prevents new ones from starting.
func (m *PTYShellManager) Close() error {
	m.mu.Lock()
	m.closed = true
	sessions := make([]*ptySession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Add(1)
		go func(sess *ptySession) {
			defer wg.Done()
			sess.terminate()
		}(s)
	}
	wg.Wait()
	return nil
}

// PTYStartTool starts an interactive PTY shell process.
type PTYStartTool struct {
	manager *PTYShellManager
}

// NewPTYStartTool creates a new PTYStartTool backed by manager.
func NewPTYStartTool(manager *PTYShellManager) *PTYStartTool {
	return &PTYStartTool{manager: manager}
}

func (t *PTYStartTool) Name() string { return "pty_start" }

func (t *PTYStartTool) Description() string {
	return "Start an interactive PTY shell command in the workspace and return its pty_id and initial output. Use pty_write, pty_read, and pty_kill to interact with it."
}

func (t *PTYStartTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command": map[string]any{
				"type":        "string",
				"description": "Shell command to run inside the interactive PTY.",
			},
			"cols": map[string]any{
				"type":        "integer",
				"description": "Optional PTY terminal width in columns (default 80).",
			},
			"rows": map[string]any{
				"type":        "integer",
				"description": "Optional PTY terminal height in rows (default 24).",
			},
			"timeout_seconds": map[string]any{
				"type":        "integer",
				"description": "Optional maximum lifetime in seconds before the PTY process group is terminated.",
			},
		},
		"required": []string{"command"},
	}
}

type ptyStartInput struct {
	Command        string `json:"command"`
	Cols           int    `json:"cols"`
	Rows           int    `json:"rows"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

func (t *PTYStartTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "", errors.New("pty shell manager is not configured")
	}
	var input ptyStartInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	var timeout time.Duration
	if input.TimeoutSeconds > 0 {
		timeout = time.Duration(input.TimeoutSeconds) * time.Second
	}
	status, err := t.manager.Start(ctx, input.Command, input.Cols, input.Rows, timeout)
	if err != nil {
		return "", err
	}
	return status.Format(), nil
}

// PTYWriteTool writes text or control characters to an interactive PTY master.
type PTYWriteTool struct {
	manager *PTYShellManager
}

// NewPTYWriteTool creates a new PTYWriteTool backed by manager.
func NewPTYWriteTool(manager *PTYShellManager) *PTYWriteTool {
	return &PTYWriteTool{manager: manager}
}

func (t *PTYWriteTool) Name() string { return "pty_write" }

func (t *PTYWriteTool) Description() string {
	return "Write text or control characters (such as '\\n' or '\\x03' for Ctrl+C) to a running PTY session."
}

func (t *PTYWriteTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pty_id": map[string]any{
				"type":        "string",
				"description": "PTY session ID returned by pty_start (e.g. 'pty-1').",
			},
			"input": map[string]any{
				"type":        "string",
				"description": "Text or control sequence to send to the PTY master.",
			},
		},
		"required": []string{"pty_id", "input"},
	}
}

type ptyWriteInput struct {
	PTYID string `json:"pty_id"`
	Input string `json:"input"`
}

func (t *PTYWriteTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "", errors.New("pty shell manager is not configured")
	}
	var input ptyWriteInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	id := strings.TrimSpace(input.PTYID)
	if id == "" {
		return "", errors.New("pty_id cannot be empty")
	}
	if err := t.manager.Write(id, input.Input); err != nil {
		return "", err
	}
	return fmt.Sprintf("Wrote %d bytes to %s.", len(input.Input), id), nil
}

// PTYReadTool reads buffered output and status from an interactive PTY session.
type PTYReadTool struct {
	manager *PTYShellManager
}

// NewPTYReadTool creates a new PTYReadTool backed by manager.
func NewPTYReadTool(manager *PTYShellManager) *PTYReadTool {
	return &PTYReadTool{manager: manager}
}

func (t *PTYReadTool) Name() string { return "pty_read" }

func (t *PTYReadTool) Description() string {
	return "Read buffered output, status (running/exited), and exit code from a PTY session. Optionally wait up to wait_ms (max 5000) for new output."
}

func (t *PTYReadTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pty_id": map[string]any{
				"type":        "string",
				"description": "PTY session ID returned by pty_start (e.g. 'pty-1').",
			},
			"wait_ms": map[string]any{
				"type":        "integer",
				"description": "Optional milliseconds to wait for new output or exit (capped at 5000).",
			},
		},
		"required": []string{"pty_id"},
	}
}

type ptyReadInput struct {
	PTYID  string `json:"pty_id"`
	WaitMS int    `json:"wait_ms"`
}

func (t *PTYReadTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "", errors.New("pty shell manager is not configured")
	}
	var input ptyReadInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	id := strings.TrimSpace(input.PTYID)
	if id == "" {
		return "", errors.New("pty_id cannot be empty")
	}
	status, err := t.manager.Read(ctx, id, input.WaitMS)
	if err != nil {
		return "", err
	}
	return status.Format(), nil
}

// PTYKillTool terminates an interactive PTY session's process group cleanly.
type PTYKillTool struct {
	manager *PTYShellManager
}

// NewPTYKillTool creates a new PTYKillTool backed by manager.
func NewPTYKillTool(manager *PTYShellManager) *PTYKillTool {
	return &PTYKillTool{manager: manager}
}

func (t *PTYKillTool) Name() string { return "pty_kill" }

func (t *PTYKillTool) Description() string {
	return "Terminate a running PTY session and its entire process group cleanly."
}

func (t *PTYKillTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pty_id": map[string]any{
				"type":        "string",
				"description": "PTY session ID to terminate (e.g. 'pty-1').",
			},
		},
		"required": []string{"pty_id"},
	}
}

type ptyKillInput struct {
	PTYID string `json:"pty_id"`
}

func (t *PTYKillTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "", errors.New("pty shell manager is not configured")
	}
	var input ptyKillInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	id := strings.TrimSpace(input.PTYID)
	if id == "" {
		return "", errors.New("pty_id cannot be empty")
	}
	status, err := t.manager.Kill(id)
	if err != nil {
		return "", err
	}
	return status.Format(), nil
}
