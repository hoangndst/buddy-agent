package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/execenv"
)

const clipboardImageTimeout = 3 * time.Second

type clipboardCmdRunnerFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

var (
	clipboardGOOS      = runtime.GOOS
	clipboardGetenv    = os.Getenv
	clipboardCmdRunner = defaultClipboardCmdRunner
)

var allowedClipboardMIMEs = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpg",
	"image/webp": "webp",
	"image/gif":  "gif",
}

func defaultClipboardCmdRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = execenv.Filter(nil)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, provider.MaxImageBytes+1))
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%w: %s", waitErr, msg)
		}
		return nil, waitErr
	}
	return data, nil
}

// ReadClipboardImage reads an image from the system clipboard on Linux
// (Wayland via wl-paste or X11 via xclip) or macOS (via osascript), enforcing
// a 3-second timeout, 10 MiB size cap, and MIME type detection.
func ReadClipboardImage(ctx context.Context) (provider.ImagePart, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return readClipboardImage(ctx, clipboardGOOS, clipboardGetenv, clipboardCmdRunner)
}

type clipboardCommand struct {
	name string
	args []string
}

func clipboardCandidates(goos string, getenv func(string) string) ([]clipboardCommand, error) {
	switch goos {
	case "linux":
		wayland := clipboardCommand{name: "wl-paste", args: []string{"--type", "image/png"}}
		x11 := clipboardCommand{name: "xclip", args: []string{"-selection", "clipboard", "-t", "image/png", "-o"}}
		if getenv != nil && strings.TrimSpace(getenv("WAYLAND_DISPLAY")) != "" {
			return []clipboardCommand{wayland, x11}, nil
		}
		return []clipboardCommand{x11, wayland}, nil
	case "darwin":
		script := `set pngData to the clipboard as «class PNGf»
write pngData to (POSIX file "/dev/stdout")`
		return []clipboardCommand{
			{name: "osascript", args: []string{"-e", script}},
		}, nil
	default:
		return nil, fmt.Errorf("clipboard image paste is not supported on %s", goos)
	}
}

func readClipboardImage(ctx context.Context, goos string, getenv func(string) string, run clipboardCmdRunnerFunc) (provider.ImagePart, error) {
	candidates, err := clipboardCandidates(goos, getenv)
	if err != nil {
		return provider.ImagePart{}, err
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, clipboardImageTimeout)
	defer cancel()

	var errs []error
	for _, cand := range candidates {
		data, err := run(timeoutCtx, cand.name, cand.args...)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", cand.name, err))
			if errors.Is(timeoutCtx.Err(), context.DeadlineExceeded) {
				break
			}
			continue
		}
		if len(data) == 0 {
			errs = append(errs, fmt.Errorf("%s: clipboard returned empty data", cand.name))
			continue
		}
		return validateClipboardImage(data)
	}

	if len(errs) == 0 {
		return provider.ImagePart{}, errors.New("no clipboard image command available")
	}
	return provider.ImagePart{}, fmt.Errorf("failed to read image from clipboard: %w", errors.Join(errs...))
}

func validateClipboardImage(data []byte) (provider.ImagePart, error) {
	if len(data) == 0 {
		return provider.ImagePart{}, errors.New("clipboard image is empty")
	}
	if len(data) > provider.MaxImageBytes {
		return provider.ImagePart{}, fmt.Errorf("clipboard image exceeds maximum size of %d bytes", provider.MaxImageBytes)
	}
	mimeType := http.DetectContentType(data)
	if semi := strings.IndexByte(mimeType, ';'); semi != -1 {
		mimeType = strings.TrimSpace(mimeType[:semi])
	}
	ext, ok := allowedClipboardMIMEs[mimeType]
	if !ok {
		return provider.ImagePart{}, fmt.Errorf("unsupported clipboard image MIME type %q (allowed: image/png, image/jpeg, image/webp, image/gif)", mimeType)
	}
	return provider.ImagePart{
		MIMEType:   mimeType,
		Base64Data: base64.StdEncoding.EncodeToString(data),
		Filename:   "clipboard." + ext,
	}, nil
}
