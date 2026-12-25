//go:build (!linux && !darwin) || (linux && !amd64 && !arm64)

package subprocess

import (
	"context"
	"errors"
	"os/exec"
)

// SandboxInstalled reports whether the restricted shell launcher is present.
func SandboxInstalled() bool { return false }
func sandboxCommand(context.Context, ExecutionOptions) (*exec.Cmd, error) {
	return nil, errors.New("restricted shell execution is unavailable on this platform")
}
