// Package subprocess provides process group lifecycle supervision, dual-phase termination,
// and memory-bounded streaming output truncation for agent tools.
package subprocess

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/policy"
)

// ExecutionResult encapsulates the outcome of a supervised command execution.
type ExecutionResult struct {
	ExitCode      int           // Process exit code (0 for success, non-zero for command failures, -1 for terminated)
	Stdout        string        // Line-aware truncated standard output
	Stderr        string        // Line-aware truncated standard error
	Combined      string        // Formatted summary string containing exit status, duration, and output
	Terminated    bool          // True if process was terminated by timeout or context cancellation
	EscalatedKill bool          // True if process group required SIGKILL escalation
	Duration      time.Duration // Wall-clock execution duration
	OmittedLines  int           // Total lines omitted across stdout and stderr
	OmittedBytes  int64         // Total bytes omitted across stdout and stderr
}

// ExecutionOptions specifies execution parameters for the subprocess runner.
type ExecutionOptions struct {
	Policy         policy.Policy
	Command        string        // Command string to execute via shell
	Dir            string        // Working directory for execution
	Timeout        time.Duration // Maximum execution duration before triggering termination
	GracePeriod    time.Duration // Grace period between SIGTERM and SIGKILL (defaults to 1500ms)
	MaxOutputBytes int           // Maximum byte capacity for output (defaults to 10000)
	Env            []string      // Optional environment variables (nil = inherit os.Environ())
}

// Runner defines the contract for supervised subprocess execution.
type Runner interface {
	Run(ctx context.Context, opts ExecutionOptions) (*ExecutionResult, error)
}

// Supervisor defines the internal cross-platform OS process management contract.
type Supervisor interface {
	PrepareCmd(cmd *exec.Cmd) error
	AttachProcess(cmd *exec.Cmd) error
	Terminate(graceful bool) error
	IsAlive() bool
	Close() error
}

// NewSupervisor instantiates a platform-specific OS process lifecycle supervisor.
func NewSupervisor() Supervisor {
	return newPlatformSupervisor()
}

// DefaultRunner implements Runner using OS process groups and streaming truncation.
type DefaultRunner struct {
	defaultGracePeriod time.Duration
}

// NewDefaultRunner creates a DefaultRunner with a default grace period.
func NewDefaultRunner(gracePeriod time.Duration) *DefaultRunner {
	if gracePeriod <= 0 {
		gracePeriod = 1500 * time.Millisecond
	}
	return &DefaultRunner{
		defaultGracePeriod: gracePeriod,
	}
}

// Run executes the command in an isolated process group with streaming output truncation.
func (r *DefaultRunner) Run(ctx context.Context, opts ExecutionOptions) (*ExecutionResult, error) {
	if opts.Command == "" {
		return nil, errors.New("command argument cannot be empty")
	}

	maxBytes := opts.MaxOutputBytes
	if maxBytes < 500 {
		maxBytes = 10000
	}

	stdoutBudget := (maxBytes * 7) / 10
	stderrBudget := maxBytes - stdoutBudget

	stdoutTruncator := NewStreamingLineTruncator(stdoutBudget)
	stderrTruncator := NewStreamingLineTruncator(stderrBudget)

	var execCtx context.Context
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
	} else {
		execCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	if err := opts.Policy.Validate(); err != nil {
		return nil, err
	}
	if opts.Policy.Approval == "never" {
		return nil, errors.New("shell execution requires approval")
	}
	if err := execCtx.Err(); err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if opts.Policy.ExternalTools() {
		shellBin, shellArgs := buildShellCommand(opts.Command)
		cmd = exec.Command(shellBin, shellArgs...)
		cmd.Dir = opts.Dir
		cmd.Env = opts.Env
	} else {
		var err error
		cmd, err = sandboxCommand(execCtx, opts)
		if err != nil {
			return nil, err
		}
		for _, file := range cmd.ExtraFiles {
			defer func() { _ = file.Close() }()
		}
	}
	cmd.Stdout = stdoutTruncator
	cmd.Stderr = stderrTruncator
	cmd.WaitDelay = 500 * time.Millisecond

	sup := NewSupervisor()
	defer func() {
		_ = sup.Close()
	}()

	if err := sup.PrepareCmd(cmd); err != nil {
		return nil, fmt.Errorf("failed to prepare command: %w", err)
	}

	if err := execCtx.Err(); err != nil {
		return nil, err
	}
	startTime := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("command execution failed to start: %w", err)
	}

	if err := sup.AttachProcess(cmd); err != nil {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("failed to attach process group: %w", err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var exitCode int
	var terminated bool
	var escalatedKill bool
	var waitErr error

	select {
	case waitErr = <-waitDone:
		// Normal completion before timeout/cancellation
	case <-execCtx.Done():
		terminated = true
		_ = sup.Terminate(true) // Phase 1: Graceful SIGTERM

		gracePeriod := opts.GracePeriod
		if gracePeriod <= 0 {
			gracePeriod = r.defaultGracePeriod
		}
		graceTimer := time.NewTimer(gracePeriod)
		defer graceTimer.Stop()

		select {
		case waitErr = <-waitDone:
			// Leader exited. Check if background child descendants are still alive
			if sup.IsAlive() {
				ticker := time.NewTicker(25 * time.Millisecond)
				defer ticker.Stop()
				escalated := false
			descendantLoop:
				for {
					select {
					case <-graceTimer.C:
						_ = sup.Terminate(false) // Phase 2: Forced SIGKILL
						escalatedKill = true
						escalated = true
						break descendantLoop
					case <-ticker.C:
						if !sup.IsAlive() {
							break descendantLoop
						}
					}
				}
				if escalated {
					time.Sleep(10 * time.Millisecond)
				}
			}
		case <-graceTimer.C:
			// Grace period expired without leader exit; escalate to forced SIGKILL
			_ = sup.Terminate(false)
			escalatedKill = true
			waitErr = <-waitDone
		}
	}

	if waitErr != nil {
		if errors.Is(waitErr, exec.ErrWaitDelay) {
			_ = sup.Terminate(false)
			exitCode = -1
			terminated = true
		} else if exitErr, ok := waitErr.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else if terminated {
			exitCode = -1
		} else {
			return nil, fmt.Errorf("command execution failed: %w", waitErr)
		}
	} else {
		exitCode = 0
	}

	duration := time.Since(startTime)
	stdoutStr := stdoutTruncator.String()
	stderrStr := stderrTruncator.String()
	omittedLines := stdoutTruncator.OmittedLines() + stderrTruncator.OmittedLines()
	omittedBytes := stdoutTruncator.OmittedBytes() + stderrTruncator.OmittedBytes()

	var b strings.Builder
	b.WriteString(fmt.Sprintf("Exit Code: %d\n", exitCode))
	if terminated {
		if escalatedKill {
			b.WriteString("Status: Terminated (Timeout / Cancelled, SIGKILL Escalated)\n")
		} else {
			b.WriteString("Status: Terminated (Timeout / Cancelled, Graceful Exit)\n")
		}
	}
	b.WriteString(fmt.Sprintf("Duration: %s\n", duration.Round(time.Millisecond)))
	b.WriteString("Stdout:\n")
	if stdoutStr == "" {
		b.WriteString("(empty)\n")
	} else {
		b.WriteString(stdoutStr)
		if !strings.HasSuffix(stdoutStr, "\n") {
			b.WriteString("\n")
		}
	}
	b.WriteString("Stderr:\n")
	if stderrStr == "" {
		b.WriteString("(empty)\n")
	} else {
		b.WriteString(stderrStr)
		if !strings.HasSuffix(stderrStr, "\n") {
			b.WriteString("\n")
		}
	}

	return &ExecutionResult{
		ExitCode:      exitCode,
		Stdout:        stdoutStr,
		Stderr:        stderrStr,
		Combined:      b.String(),
		Terminated:    terminated,
		EscalatedKill: escalatedKill,
		Duration:      duration,
		OmittedLines:  omittedLines,
		OmittedBytes:  omittedBytes,
	}, nil
}

// Process represents a started, supervised subprocess with ring-buffered stdout/stderr.
type Process struct {
	cmd       *exec.Cmd
	sup       Supervisor
	supMu     sync.Mutex
	supClosed bool
	stdout    *StreamingLineTruncator
	stderr    *StreamingLineTruncator
	startTime time.Time
	grace     time.Duration
	extra     []interface{ Close() error }

	done     chan struct{}
	termOnce sync.Once
	mu       sync.Mutex
	finished bool
	exitCode int
	killed   bool
	duration time.Duration
	waitErr  error
}

// Start launches a command in an isolated process group without blocking until exit.
// If ctx is cancelled or expires after launch, the process group is terminated.
// Callers inspect output with Snapshot(), wait with Done(), and terminate with Terminate().
func Start(ctx context.Context, opts ExecutionOptions) (*Process, error) {
	if opts.Command == "" {
		return nil, errors.New("command argument cannot be empty")
	}
	if err := opts.Policy.Validate(); err != nil {
		return nil, err
	}
	if opts.Policy.Approval == "never" {
		return nil, errors.New("shell execution requires approval")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	maxBytes := opts.MaxOutputBytes
	if maxBytes < 500 {
		maxBytes = 10000
	}
	stdoutBudget := (maxBytes * 7) / 10
	stderrBudget := maxBytes - stdoutBudget

	stdoutTruncator := NewStreamingLineTruncator(stdoutBudget)
	stderrTruncator := NewStreamingLineTruncator(stderrBudget)

	var cmd *exec.Cmd
	var extra []interface{ Close() error }
	if opts.Policy.ExternalTools() {
		shellBin, shellArgs := buildShellCommand(opts.Command)
		cmd = exec.Command(shellBin, shellArgs...)
		cmd.Dir = opts.Dir
		cmd.Env = opts.Env
	} else {
		var err error
		cmd, err = sandboxCommand(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, f := range cmd.ExtraFiles {
			extra = append(extra, f)
		}
	}
	cmd.Stdout = stdoutTruncator
	cmd.Stderr = stderrTruncator
	cmd.WaitDelay = 500 * time.Millisecond

	sup := NewSupervisor()
	closeExtra := func() {
		for _, f := range extra {
			_ = f.Close()
		}
	}
	if err := sup.PrepareCmd(cmd); err != nil {
		_ = sup.Close()
		closeExtra()
		return nil, fmt.Errorf("failed to prepare command: %w", err)
	}
	if err := ctx.Err(); err != nil {
		_ = sup.Close()
		closeExtra()
		return nil, err
	}

	startTime := time.Now()
	if err := cmd.Start(); err != nil {
		_ = sup.Close()
		closeExtra()
		return nil, fmt.Errorf("command execution failed to start: %w", err)
	}
	if err := sup.AttachProcess(cmd); err != nil {
		_ = cmd.Process.Kill()
		_ = sup.Close()
		closeExtra()
		return nil, fmt.Errorf("failed to attach process group: %w", err)
	}

	grace := opts.GracePeriod
	if grace <= 0 {
		grace = 1500 * time.Millisecond
	}

	p := &Process{
		cmd:       cmd,
		sup:       sup,
		stdout:    stdoutTruncator,
		stderr:    stderrTruncator,
		startTime: startTime,
		grace:     grace,
		extra:     extra,
		done:      make(chan struct{}),
	}

	go func() {
		waitErr := cmd.Wait()
		duration := time.Since(startTime)
		code := 0
		if waitErr != nil {
			if exitErr, ok := waitErr.(*exec.ExitError); ok {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		closeExtra()

		p.mu.Lock()
		p.finished = true
		p.exitCode = code
		p.duration = duration
		p.waitErr = waitErr
		p.mu.Unlock()
		close(p.done)
	}()

	// Watch caller context for timeout/cancellation after launch.
	go func() {
		select {
		case <-p.done:
		case <-ctx.Done():
			p.Terminate()
		}
		p.closeSupervisor()
	}()

	return p, nil
}

func (p *Process) closeSupervisor() {
	p.supMu.Lock()
	defer p.supMu.Unlock()
	if !p.supClosed {
		p.supClosed = true
		_ = p.sup.Close()
	}
}

func (p *Process) signalGroup(graceful bool) {
	p.supMu.Lock()
	defer p.supMu.Unlock()
	if !p.supClosed {
		_ = p.sup.Terminate(graceful)
	}
}

func (p *Process) groupAlive() bool {
	p.supMu.Lock()
	defer p.supMu.Unlock()
	if p.supClosed {
		return false
	}
	return p.sup.IsAlive()
}

// Done returns a channel that is closed when the process exits.
func (p *Process) Done() <-chan struct{} {
	return p.done
}

// ProcessSnapshot captures the current status and ring-buffered output of a Process.
type ProcessSnapshot struct {
	Running      bool
	Killed       bool
	ExitCode     int
	Duration     time.Duration
	Stdout       string
	Stderr       string
	OmittedLines int
	OmittedBytes int64
}

// Snapshot returns a thread-safe snapshot of status and buffered output.
func (p *Process) Snapshot() ProcessSnapshot {
	p.mu.Lock()
	running := !p.finished
	killed := p.killed
	exitCode := p.exitCode
	dur := p.duration
	if running {
		dur = time.Since(p.startTime)
		exitCode = -1
	}
	p.mu.Unlock()

	return ProcessSnapshot{
		Running:      running,
		Killed:       killed,
		ExitCode:     exitCode,
		Duration:     dur,
		Stdout:       p.stdout.String(),
		Stderr:       p.stderr.String(),
		OmittedLines: p.stdout.OmittedLines() + p.stderr.OmittedLines(),
		OmittedBytes: p.stdout.OmittedBytes() + p.stderr.OmittedBytes(),
	}
}

// Terminate stops the entire process group using graceful SIGTERM followed by SIGKILL
// if the leader or any descendant process remains alive past the grace period.
func (p *Process) Terminate() ProcessSnapshot {
	p.mu.Lock()
	alreadyDone := p.finished
	if !alreadyDone {
		p.killed = true
	}
	p.mu.Unlock()

	if !alreadyDone {
		p.termOnce.Do(func() {
			p.signalGroup(true) // Phase 1: Graceful SIGTERM
			timer := time.NewTimer(p.grace)
			defer timer.Stop()

			select {
			case <-p.done:
				// Leader exited. Check if descendants in the process group are still alive.
				if p.groupAlive() {
					ticker := time.NewTicker(25 * time.Millisecond)
					defer ticker.Stop()
				descendantLoop:
					for {
						select {
						case <-timer.C:
							p.signalGroup(false) // Phase 2: Forced SIGKILL
							time.Sleep(10 * time.Millisecond)
							break descendantLoop
						case <-ticker.C:
							if !p.groupAlive() {
								break descendantLoop
							}
						}
					}
				}
			case <-timer.C:
				// Grace period expired; escalate to forced SIGKILL.
				p.signalGroup(false)
				<-p.done
			}
		})
	} else {
		<-p.done
	}
	p.closeSupervisor()
	return p.Snapshot()
}

func buildShellCommand(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("bash.exe"); err == nil && p != "" {
			return p, []string{"-c", command}
		}
		if p, err := exec.LookPath("powershell.exe"); err == nil && p != "" {
			return p, []string{"-Command", command}
		}
		return "cmd.exe", []string{"/c", command}
	}
	if p, err := exec.LookPath("bash"); err == nil && p != "" {
		return p, []string{"-c", command}
	}
	return "sh", []string{"-c", command}
}
