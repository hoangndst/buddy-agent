package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hoangndst/buddy-agent/internal/execenv"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools/subprocess"
)

// BashToolOption configures a BashTool.
type BashToolOption func(*BashTool)

// WithShellPolicy binds the session policy to every invocation, including child calls.
func WithShellPolicy(p policy.Policy) BashToolOption {
	return func(b *BashTool) { b.policy = p.Defaults() }
}

// WithRunner sets the subprocess.Runner for the BashTool.
func WithRunner(r subprocess.Runner) BashToolOption {
	return func(b *BashTool) {
		if r != nil {
			b.runner = r
		}
	}
}

// WithMaxOutputBytes sets the maximum byte output limit for the BashTool.
func WithMaxOutputBytes(n int) BashToolOption {
	return func(b *BashTool) {
		if n > 0 {
			b.maxOutputBytes = n
		}
	}
}

// WithEnv sets the environment variables for the BashTool subprocess execution.
func WithEnv(env []string) BashToolOption {
	return func(b *BashTool) {
		b.env = env
	}
}

// WithBackgroundManager enables background: true execution on BashTool.
func WithBackgroundManager(mgr *BackgroundShellManager) BashToolOption {
	return func(b *BashTool) {
		b.bgManager = mgr
	}
}

// BashTool executes shell commands in the agent's workspace.
type BashTool struct {
	policy         policy.Policy
	workspace      string
	timeout        time.Duration
	maxOutputBytes int
	runner         subprocess.Runner
	env            []string
	bgManager      *BackgroundShellManager
}

// NewBashTool creates a new BashTool with optional configuration options.
func NewBashTool(workspace string, timeout time.Duration, opts ...BashToolOption) *BashTool {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	b := &BashTool{
		workspace:      workspace,
		timeout:        timeout,
		maxOutputBytes: 10000,
		runner:         subprocess.NewDefaultRunner(1500 * time.Millisecond),
	}
	for _, opt := range opts {
		opt(b)
	}
	return b
}

// MatchesPolicy prevents an unrestricted Bash tool from serving a restricted engine.
func (b *BashTool) MatchesPolicy(p policy.Policy) bool {
	return b.policy.Defaults() == p.Defaults()
}

// Name returns the identifier of the tool.
func (b *BashTool) Name() string {
	return "bash"
}

// Description returns a human-readable explanation of the tool.
func (b *BashTool) Description() string {
	if !b.policy.ExternalTools() {
		return "Run approved Bash in an isolated /workspace with private /tmp and HOME. Workspace mode: " + b.policy.Defaults().Sandbox + ". Tool network: " + b.policy.Defaults().Network + "."
	}
	return "Execute a bash shell command in the workspace directory. Returns exit code, duration, stdout, and stderr."
}

// Parameters returns the JSON schema definition for tool arguments.
func (b *BashTool) Parameters() any {
	props := map[string]any{
		"command": map[string]any{
			"type":        "string",
			"description": "The bash command to run.",
		},
	}
	if b.bgManager != nil {
		props["background"] = map[string]any{
			"type":        "boolean",
			"description": "If true, start the command in the background and return a job ID immediately. Inspect output with bash_output and stop with bash_kill.",
			"default":     false,
		}
	}
	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   []string{"command"},
	}
}

// BashArgs holds strictly parsed arguments for BashTool.
type BashArgs struct {
	Command    string
	Background bool
}

// ParseBashArgs extracts command and optional background flag while rejecting ambiguous casing.
func ParseBashArgs(raw json.RawMessage) (BashArgs, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return BashArgs{}, errors.New("arguments must be an object containing one command field")
	}
	commandSeen := false
	var args BashArgs
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return BashArgs{}, err
		}
		key, ok := token.(string)
		if !ok {
			return BashArgs{}, errors.New("bash argument field name must be a string")
		}
		switch {
		case key == "command":
			var value any
			if err := dec.Decode(&value); err != nil {
				return BashArgs{}, err
			}
			text, okString := value.(string)
			if !okString {
				return BashArgs{}, errors.New("bash command field must be a string")
			}
			// JSON object decoders conventionally retain the last repeated key.
			// The approval layer canonicalizes this value before showing and dispatching it.
			args.Command = text
			commandSeen = true
		case key == "background":
			var bg bool
			if err := dec.Decode(&bg); err != nil {
				return BashArgs{}, errors.New("bash background field must be a boolean")
			}
			args.Background = bg
		case strings.EqualFold(key, "command"):
			return BashArgs{}, fmt.Errorf("ambiguous bash command field %q", key)
		default:
			var ignored json.RawMessage
			if err := dec.Decode(&ignored); err != nil {
				return BashArgs{}, err
			}
		}
	}
	closing, err := dec.Token()
	if err != nil {
		return BashArgs{}, err
	}
	if closing != json.Delim('}') {
		return BashArgs{}, errors.New("bash arguments object is not closed")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return BashArgs{}, errors.New("unexpected data after bash arguments")
		}
		return BashArgs{}, err
	}
	if !commandSeen {
		return BashArgs{}, errors.New("bash command field is required")
	}
	if args.Command == "" {
		return BashArgs{}, errors.New("command argument cannot be empty")
	}
	return args, nil
}

// ParseBashCommand extracts a command string and ignores unrelated model metadata fields.
func ParseBashCommand(raw json.RawMessage) (string, error) {
	args, err := ParseBashArgs(raw)
	if err != nil {
		return "", err
	}
	return args.Command, nil
}

// Execute runs the specified bash command with timeout in the workspace,
// or starts it in the background when background: true.
func (b *BashTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	args, err := ParseBashArgs(raw)
	if err != nil {
		return "", fmt.Errorf("invalid bash tool arguments: %w", err)
	}

	if args.Background {
		if b.bgManager == nil {
			return "", errors.New("background execution is not enabled for this bash tool")
		}
		id, err := b.bgManager.Start(ctx, args.Command, 0)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Started background shell %s (status: running)\nUse bash_output with id=%q to inspect output or bash_kill with id=%q to terminate.", id, id, id), nil
	}

	// Reserve 256 bytes for execution summary headers so res.Combined <= b.maxOutputBytes
	runnerMaxBytes := b.maxOutputBytes - 256
	if runnerMaxBytes < 500 {
		runnerMaxBytes = 500
	}

	res, err := b.runner.Run(ctx, subprocess.ExecutionOptions{
		Policy:         b.policy,
		Command:        args.Command,
		Dir:            b.workspace,
		Timeout:        b.timeout,
		MaxOutputBytes: runnerMaxBytes,
		Env:            execenv.Filter(b.env),
	})
	if err != nil {
		return "", fmt.Errorf("command execution failed: %w", err)
	}

	return res.Combined, nil
}
