//go:build darwin

package subprocess

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// Never resolve the isolation boundary through the caller's PATH.
const sandboxExec = "/usr/bin/sandbox-exec"

// SandboxInstalled reports whether the restricted shell launcher is present.
func SandboxInstalled() bool {
	info, err := os.Stat(sandboxExec)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

// sandboxCommand never starts an unconfined host shell. It wraps the shell
// invocation with macOS Seatbelt using a generated SBPL profile.
func sandboxCommand(ctx context.Context, opts ExecutionOptions) (*exec.Cmd, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !SandboxInstalled() {
		return nil, fmt.Errorf("sandbox unavailable: %s is required", sandboxExec)
	}
	if opts.Dir == "" {
		return nil, fmt.Errorf("sandbox workspace is required")
	}
	workspace, err := filepath.EvalSymlinks(opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("resolve sandbox workspace: %w", err)
	}
	workspace = filepath.Clean(workspace)
	info, err := os.Stat(workspace)
	if err != nil {
		return nil, fmt.Errorf("stat sandbox workspace: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("sandbox workspace is not a directory: %q", workspace)
	}

	profile, err := BuildDarwinSeatbeltProfile(workspace, opts.Policy)
	if err != nil {
		return nil, fmt.Errorf("build seatbelt profile: %w", err)
	}

	cmd := exec.Command(sandboxExec, "-p", profile, "--", "/bin/bash", "--noprofile", "--norc", "-c", opts.Command)
	cmd.Dir = workspace
	cmd.Env = []string{
		"HOME=/private/tmp",
		"TMPDIR=/private/tmp",
		"PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin",
		"LANG=C.UTF-8",
	}
	return cmd, nil
}
