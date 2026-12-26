package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/execenv"
	"github.com/hoangndst/buddy-agent/internal/tools/subprocess"
)

// Option configures hook config loading and execution behavior.
type Option func(*options)

type options struct {
	trustProjectHooks bool
	workDir           string
	env               []string
	defaultTimeout    time.Duration
}

// WithTrustProjectHooks explicitly opts in to loading and running .buddy/hooks.json
// for the current runner without requiring a stored trust record.
func WithTrustProjectHooks(trusted bool) Option {
	return func(o *options) {
		o.trustProjectHooks = trusted
	}
}

// WithWorkDir sets the working directory used when executing hook commands.
func WithWorkDir(dir string) Option {
	return func(o *options) {
		o.workDir = dir
	}
}

// WithEnv sets an explicit environment slice for hook subprocesses.
func WithEnv(env []string) Option {
	return func(o *options) {
		if env != nil {
			o.env = make([]string, len(env))
			copy(o.env, env)
		}
	}
}

// WithDefaultTimeout overrides the default per-hook timeout (still capped at MaxHookTimeout).
func WithDefaultTimeout(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.defaultTimeout = d
		}
	}
}

// LoadConfig loads ~/.buddy/hooks.json (always trusted) and .buddy/hooks.json
// (only when trusted via TrustProject or WithTrustProjectHooks(true)).
func LoadConfig(projectDir, userHome string, opts ...Option) (*Config, error) {
	cfgOpts := applyOptions(opts)
	if userHome == "" {
		if h, err := os.UserHomeDir(); err == nil {
			userHome = h
		}
	}

	merged := &Config{Hooks: make(map[Event][]MatchRule)}

	// 1. Global user hooks (~/.buddy/hooks.json)
	if userHome != "" {
		globalPath := filepath.Join(userHome, ".buddy", "hooks.json")
		globalCfg, err := loadSingleFile(globalPath)
		if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("load global hooks config (%s): %w", globalPath, err)
		}
		if globalCfg != nil {
			mergeConfig(merged, globalCfg)
		}
	}

	// 2. Project hooks (.buddy/hooks.json), gated by explicit trust
	if projectDir != "" {
		projPath := filepath.Join(projectDir, ".buddy", "hooks.json")
		data, err := readProjectFile(projectDir)
		if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("read project hooks config (%s): %w", projPath, err)
		}
		if err == nil {
			trusted := cfgOpts.trustProjectHooks || projectTrustedBytes(projectDir, userHome, data)
			if !trusted {
				merged.ProjectUntrusted = true
			} else {
				var projCfg Config
				if err := json.Unmarshal(data, &projCfg); err != nil {
					return nil, fmt.Errorf("invalid json in %s: %w", projPath, err)
				}
				mergeConfig(merged, &projCfg)
			}
		}
	}

	return merged, nil
}

func loadSingleFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("invalid json in %s: %w", path, err)
	}
	return &cfg, nil
}

func mergeConfig(dst, src *Config) {
	if dst.Hooks == nil {
		dst.Hooks = make(map[Event][]MatchRule)
	}
	for event, rules := range src.Hooks {
		dst.Hooks[event] = append(dst.Hooks[event], rules...)
	}
}

func applyOptions(opts []Option) options {
	o := options{
		defaultTimeout: DefaultHookTimeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.defaultTimeout <= 0 || o.defaultTimeout > MaxHookTimeout {
		o.defaultTimeout = DefaultHookTimeout
	}
	return o
}

// Runner executes configured lifecycle hooks deterministically.
type Runner struct {
	mu      sync.RWMutex
	cfg     *Config
	opts    options
	matcher map[string]*regexp.Regexp
}

// NewRunner constructs a Runner from an already loaded Config.
func NewRunner(cfg *Config, opts ...Option) *Runner {
	if cfg == nil {
		cfg = &Config{Hooks: make(map[Event][]MatchRule)}
	}
	return &Runner{
		cfg:     cfg,
		opts:    applyOptions(opts),
		matcher: make(map[string]*regexp.Regexp),
	}
}

// LoadRunner loads global and (if trusted) project hooks and returns a Runner.
func LoadRunner(projectDir, userHome string, opts ...Option) (*Runner, error) {
	cfg, err := LoadConfig(projectDir, userHome, opts...)
	if err != nil {
		return nil, err
	}
	mergedOpts := append([]Option{WithWorkDir(projectDir)}, opts...)
	return NewRunner(cfg, mergedOpts...), nil
}

// ProjectUntrusted reports whether a project .buddy/hooks.json was detected but skipped
// because it lacked explicit trust approval.
func (r *Runner) ProjectUntrusted() bool {
	if r == nil || r.cfg == nil {
		return false
	}
	return r.cfg.ProjectUntrusted
}

// HasHooks reports whether at least one hook rule is configured for event.
func (r *Runner) HasHooks(event Event) bool {
	if r == nil || r.cfg == nil {
		return false
	}
	return len(r.cfg.Hooks[event]) > 0
}

// Run executes all matching shell hooks for event with payload encoded as JSON on stdin.
// Exit 0 allows, exit 2 blocks and returns stderr as corrective feedback, and any other
// non-zero exit or error records a warning without crashing.
func (r *Runner) Run(ctx context.Context, event Event, payload Payload) Result {
	if r == nil || r.cfg == nil || len(r.cfg.Hooks[event]) == 0 {
		return Result{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload.Event = event
	if payload.Cwd == "" {
		payload.Cwd = r.opts.workDir
	}

	inputJSON, err := json.Marshal(payload)
	if err != nil {
		return Result{Warnings: []string{fmt.Sprintf("hook %s: failed to marshal payload: %v", event, err)}}
	}

	matchTarget := payload.ToolName
	var res Result

	for _, rule := range r.cfg.Hooks[event] {
		if !r.matches(rule.Matcher, matchTarget) {
			continue
		}
		for _, hook := range rule.Hooks {
			if hook.Type != "" && !strings.EqualFold(hook.Type, "command") {
				res.Warnings = append(res.Warnings, fmt.Sprintf("hook %s: unsupported hook type %q", event, hook.Type))
				continue
			}
			cmdStr := strings.TrimSpace(hook.Command)
			if cmdStr == "" {
				continue
			}

			timeout := r.effectiveTimeout(hook.Timeout)
			out, errOut, exitCode, runErr := r.execCommand(ctx, cmdStr, inputJSON, timeout)

			switch {
			case runErr == nil && exitCode == 0:
				if trimmed := strings.TrimSpace(out); trimmed != "" {
					res.Outputs = append(res.Outputs, trimmed)
				}
			case exitCode == 2:
				feedback := strings.TrimSpace(errOut)
				if feedback == "" {
					feedback = strings.TrimSpace(out)
				}
				if feedback == "" {
					feedback = fmt.Sprintf("Blocked by %s hook", event)
				}
				res.Blocked = true
				res.Feedback = feedback
				res.ExitCode = 2
				return res
			default:
				if errors.Is(runErr, context.DeadlineExceeded) {
					res.Warnings = append(res.Warnings, fmt.Sprintf("hook %s (%q) timed out after %s", event, cmdStr, timeout))
				} else if exitCode != 0 {
					msg := strings.TrimSpace(errOut)
					if msg == "" {
						msg = fmt.Sprintf("exit status %d", exitCode)
					}
					res.Warnings = append(res.Warnings, fmt.Sprintf("hook %s (%q) exited %d: %s", event, cmdStr, exitCode, msg))
				} else if runErr != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("hook %s (%q) failed: %v", event, cmdStr, runErr))
				}
			}
		}
	}

	return res
}

func (r *Runner) effectiveTimeout(seconds int) time.Duration {
	if seconds <= 0 {
		return r.opts.defaultTimeout
	}
	d := time.Duration(seconds) * time.Second
	if d > MaxHookTimeout {
		return MaxHookTimeout
	}
	return d
}

func (r *Runner) matches(pattern, target string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" || p == "*" {
		return true
	}
	if p == target {
		return true
	}

	r.mu.RLock()
	re, ok := r.matcher[p]
	r.mu.RUnlock()
	if !ok {
		compiled, err := regexp.Compile(p)
		if err != nil {
			// Fall back to literal exact match for invalid regex patterns.
			r.mu.Lock()
			r.matcher[p] = nil
			r.mu.Unlock()
			return false
		}
		re = compiled
		r.mu.Lock()
		r.matcher[p] = re
		r.mu.Unlock()
	}
	if re == nil {
		return false
	}
	return re.MatchString(target)
}

func (r *Runner) execCommand(ctx context.Context, command string, stdinData []byte, timeout time.Duration) (stdout, stderr string, exitCode int, err error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(runCtx, "cmd", "/c", command)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-c", command)
	}
	if r.opts.workDir != "" {
		cmd.Dir = r.opts.workDir
	}
	cmd.Env = execenv.Filter(r.opts.env)
	cmd.Stdin = bytes.NewReader(stdinData)
	cmd.WaitDelay = 500 * time.Millisecond

	sup := subprocess.NewSupervisor()
	if err := sup.PrepareCmd(cmd); err != nil {
		return "", "", -1, fmt.Errorf("prepare hook process group: %w", err)
	}
	defer func() { _ = sup.Close() }()

	outBuf := &limitedBuffer{limit: maxHookOutputBytes}
	errBuf := &limitedBuffer{limit: maxHookOutputBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf

	if err := cmd.Start(); err != nil {
		return "", "", -1, err
	}
	if err := sup.AttachProcess(cmd); err != nil {
		_ = sup.Terminate(false)
		_ = cmd.Wait()
		return "", "", -1, fmt.Errorf("attach hook process supervisor: %w", err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var runErr error
	timedOut := false
	select {
	case runErr = <-waitDone:
	case <-runCtx.Done():
		timedOut = errors.Is(runCtx.Err(), context.DeadlineExceeded)
		_ = sup.Terminate(true)
		select {
		case runErr = <-waitDone:
		case <-time.After(500 * time.Millisecond):
			_ = sup.Terminate(false)
			runErr = <-waitDone
		}
	}
	if timedOut || sup.IsAlive() {
		_ = sup.Terminate(false)
	}

	stdout = outBuf.String()
	stderr = errBuf.String()

	if timedOut {
		return stdout, stderr, -1, context.DeadlineExceeded
	}
	if runErr == nil {
		return stdout, stderr, 0, nil
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return stdout, stderr, -1, context.DeadlineExceeded
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return stdout, stderr, exitErr.ExitCode(), runErr
	}
	return stdout, stderr, -1, runErr
}

type limitedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		return origLen, nil
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	_, err := io.Copy(&b.buf, bytes.NewReader(p))
	if err != nil {
		return 0, err
	}
	return origLen, nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}
