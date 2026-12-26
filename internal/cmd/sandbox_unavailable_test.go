//go:build linux && (amd64 || arm64)

package cmd

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/tools/subprocess"
	"github.com/openai/openai-go"
)

type unavailableSandboxCLIProvider struct {
	turn           int
	args           string
	bashAdvertised bool
}

func (*unavailableSandboxCLIProvider) Protocol() string { return "chat" }

func (p *unavailableSandboxCLIProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	p.turn++
	if p.turn == 1 {
		for _, tool := range req.Tools {
			if tool.Name() == "bash" {
				p.bashAdvertised = true
			}
		}
		return &provider.GenerateResponse{
			ToolCalls: []provider.ToolCall{{
				ID: "restricted-shell", Name: "bash",
				Arguments: p.args,
			}},
			Protocol: "chat",
		}, nil
	}
	return &provider.GenerateResponse{Content: "finished", Protocol: "chat"}, nil
}

func TestCLIRestrictedShellUnavailableDoesNotFallBackToHost(t *testing.T) {
	if subprocess.SandboxInstalled() {
		// Give the CLI an ordinary shell but mask its sandbox launcher only
		// inside a disposable namespace. Do not alter the host installation.
		if os.Getenv("BUDDY_MASKED_LAUNCHER") == "1" {
			if subprocess.LandlockABI() > 0 {
				t.Skip("Linux Landlock is available in this kernel, so SandboxInstalled() remains true even with /usr/bin/bwrap masked")
			}
			t.Fatal("launcher still executable")
		}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		mask := filepath.Join(t.TempDir(), "disabled")
		if err := os.WriteFile(mask, nil, 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		base := []string{"--unshare-all", "--unshare-user", "--disable-userns",
			"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin",
			"--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64"}
		if out, err := exec.CommandContext(ctx, "/usr/bin/bwrap", append(base, "--", "/bin/true")...).CombinedOutput(); err != nil {
			t.Skipf("namespace unavailable: %v %s", err, out)
		}
		args := append(base, "--ro-bind", mask, "/usr/bin/bwrap", "--ro-bind", self, "/check",
			"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
			"--unsetenv", "GOCOVERDIR", "--setenv", "TMPDIR", "/tmp", "--setenv", "HOME", "/tmp", "--setenv", "BUDDY_MASKED_LAUNCHER", "1",
			"--chdir", "/tmp", "--", "/check", "-test.run=^TestCLIRestrictedShellUnavailableDoesNotFallBackToHost$")
		if out, err := exec.CommandContext(ctx, "/usr/bin/bwrap", args...).CombinedOutput(); err != nil {
			t.Fatalf("CLI without launcher: %v %s", err, out)
		}
		return
	}
	workspace := t.TempDir()
	hostMarker := filepath.Join(t.TempDir(), "host-shell-ran")
	mockProvider := &unavailableSandboxCLIProvider{}
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	// Make permission available so a denial cannot hide a host fallback.
	if _, err := master.WriteString("yes\n"); err != nil {
		t.Fatal(err)
	}
	f := cmdutil.NewFactory()
	f.IOStreams = &cmdutil.IOStreams{In: slave, Out: slave, ErrOut: slave}
	f.Store = nil
	f.StoreForWorkspace = nil
	f.ConfigLoader = func() (*config.Config, error) {
		return &config.Config{
			APIKey: "test-key", Model: "test-model", WorkspaceDir: workspace,
			MaxOutputChars: 1000, MaxContextTokens: 4096,
		}, nil
	}
	f.NewModelProvider = func(_ *config.Config, _ *openai.Client) provider.ModelProvider {
		args, err := json.Marshal(map[string]string{"command": "printf reached > " + hostMarker})
		if err != nil {
			t.Fatal(err)
		}
		mockProvider.args = string(args)
		return mockProvider
	}

	cmd := NewRootCmd(f)
	cmd.SetArgs([]string{"--standalone", "--sandbox=read-only", "--approval=on-request", "--network=disabled", "run restricted command"})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("CLI task failed: %v", err)
	}
	if _, err := os.Stat(hostMarker); !os.IsNotExist(err) {
		t.Fatalf("restricted shell fell back to host execution; marker stat error = %v", err)
	}
	if mockProvider.turn < 2 || mockProvider.bashAdvertised {
		t.Fatalf("turns=%d, advertised bash=%t", mockProvider.turn, mockProvider.bashAdvertised)
	}
}
