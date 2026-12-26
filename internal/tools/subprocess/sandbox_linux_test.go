//go:build linux && (amd64 || arm64)

package subprocess

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/policy"
)

func requireSandbox(t *testing.T, workspace string) {
	t.Helper()
	// The runner's sandbox requires bubblewrap's user namespace support. Skip
	// only when a minimal isolated invocation cannot start on this host.
	probe := exec.CommandContext(t.Context(), bubblewrap, "--unshare-all", "--unshare-user", "--disable-userns", "--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64", "--", "/bin/true")
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("bubblewrap unavailable: %v %s", err, out)
	}
	res := sandboxRun(t, workspace, "true", "read-only")
	if res.ExitCode != 0 {
		t.Fatal(res.Stderr)
	}
}

func sandboxRun(t *testing.T, dir, command, mode string) *ExecutionResult {
	t.Helper()
	res, err := NewDefaultRunner(0).Run(context.Background(), ExecutionOptions{
		Dir: dir, Command: command, Timeout: 5 * time.Second,
		Policy: policy.Policy{Sandbox: mode, Network: "disabled"},
	})
	if err != nil {
		t.Fatalf("Run(%q): %v", command, err)
	}
	return res
}

func TestLinuxSandboxReadOnlyAndWorkspaceWrite(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	requireSandbox(t, workspace)

	res := sandboxRun(t, workspace, "printf x > relative.txt", "read-only")
	if res.ExitCode == 0 {
		t.Fatal("read-only policy allowed workspace write")
	}
	res = sandboxRun(t, workspace, "printf ok > relative.txt; test \"$(cat relative.txt)\" = ok", "workspace-write")
	if res.ExitCode != 0 {
		t.Fatalf("workspace write failed: %s", res.Stderr)
	}
}

func TestLinuxSandboxBlocksSiblingThroughSymlink(t *testing.T) {
	root := t.TempDir()
	workspace, sibling := filepath.Join(root, "workspace"), filepath.Join(root, "sibling")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sibling, 0700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(sibling, "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sibling, filepath.Join(workspace, "escape")); err != nil {
		t.Fatal(err)
	}
	requireSandbox(t, workspace)
	res := sandboxRun(t, workspace, "cat escape/secret", "workspace-write")
	if res.ExitCode == 0 || strings.Contains(res.Stdout, "secret") {
		t.Fatal("read sibling through symlink")
	}
	res = sandboxRun(t, workspace, "printf changed > escape/secret", "workspace-write")
	if res.ExitCode == 0 {
		t.Fatal("wrote sibling through symlink")
	}
}

func TestLinuxSandboxNetworkDisabledIncludingChild(t *testing.T) {
	root := t.TempDir()
	rawListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawListener.Close() }()
	listener := rawListener.(*net.TCPListener)
	addr := listener.Addr().(*net.TCPAddr)
	workspace := root
	requireSandbox(t, workspace)
	command := fmt.Sprintf("(bash -c 'echo child; exec 3<>/dev/tcp/127.0.0.1/%d' >/dev/null 2>&1) & wait $!", addr.Port)
	res := sandboxRun(t, workspace, command, "workspace-write")
	if res.ExitCode == 0 {
		t.Fatal("child inherited working network access")
	}
	_ = listener.SetDeadline(time.Now().Add(100 * time.Millisecond))
	conn, err := listener.Accept()
	if err == nil {
		_ = conn.Close()
		t.Fatal("sandboxed process reached local TCP listener")
	}
}

func TestLinuxSandboxEnabledNetworkAndEnvironment(t *testing.T) {
	dir := t.TempDir()
	requireSandbox(t, dir)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	cmd := fmt.Sprintf(`test "$HOME" = /tmp/home && test -z "$PRIVATE_VALUE" && test "$PWD" = /workspace && echo ok >/dev/tcp/127.0.0.1/%d`, ln.Addr().(*net.TCPAddr).Port)
	res, err := NewDefaultRunner(0).Run(t.Context(), ExecutionOptions{Dir: dir, Command: cmd, Timeout: 5 * time.Second, Policy: policy.Policy{Sandbox: "read-only", Network: "enabled"}, Env: []string{"PRIVATE_VALUE=secret", "HOME=/host"}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("enabled network: %+v %v", res, err)
	}
}
func TestLinuxSandboxRejectsHardLinks(t *testing.T) {
	dir := t.TempDir()
	requireSandbox(t, dir)
	outside := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(outside, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	_, err := NewDefaultRunner(0).Run(t.Context(), ExecutionOptions{Dir: dir, Command: "echo changed > link", Policy: policy.Policy{Sandbox: "workspace-write"}})
	if err == nil || !strings.Contains(err.Error(), "hard-linked") {
		t.Fatalf("expected hard link rejection: %v", err)
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "original" {
		t.Fatal("external file changed")
	}
}
func TestLinuxSandboxTimeoutStopsChild(t *testing.T) {
	dir := t.TempDir()
	requireSandbox(t, dir)
	res, err := NewDefaultRunner(0).Run(t.Context(), ExecutionOptions{Dir: dir, Command: "(sleep 0.6; touch late) & wait $!", Timeout: 200 * time.Millisecond, Policy: policy.Policy{Sandbox: "workspace-write", Network: "disabled"}})
	if err != nil || !res.Terminated {
		t.Fatalf("expected timeout: %+v %v", res, err)
	}
	time.Sleep(650 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "late")); !os.IsNotExist(err) {
		t.Fatal("child outlived timeout")
	}
}

// Run the preflight itself inside a disposable mount namespace. The extra
// tmpfs exists only in the child and never changes the host mount table.
func TestLinuxSandboxRejectsNestedMount(t *testing.T) {
	if os.Getenv("BUDDY_TEST_NESTED_MOUNT") == "1" {
		dir, err := os.Open("/workspace")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = dir.Close() }()
		if err := checkWorkspace(t.Context(), dir); err == nil || !strings.Contains(err.Error(), `nested mount at "nested"`) {
			t.Fatalf("nested mount preflight: %v", err)
		}
		return
	}
	requireSandbox(t, t.TempDir())
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bubblewrap, "--unshare-all", "--unshare-user", "--disable-userns",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64",
		"--tmpfs", "/tmp", "--setenv", "TMPDIR", "/tmp", "--unsetenv", "GOCOVERDIR",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/workspace", "--tmpfs", "/workspace/nested",
		"--ro-bind", binary, "/check", "--setenv", "BUDDY_TEST_NESTED_MOUNT", "1",
		"--", "/check", "-test.run=^TestLinuxSandboxRejectsNestedMount$")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nested mount fixture: %v\n%s", err, out)
	}
}
