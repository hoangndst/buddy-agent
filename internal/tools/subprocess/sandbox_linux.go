//go:build linux && (amd64 || arm64)

package subprocess

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// Never resolve the isolation boundary through the caller's PATH.
const bubblewrap = "/usr/bin/bwrap"

func bwrapInstalled() bool {
	info, err := os.Stat(bubblewrap)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

// SandboxInstalled reports whether the restricted shell launcher is present
// (bubblewrap or Linux Landlock fallback).
func SandboxInstalled() bool {
	return bwrapInstalled() || LandlockABI() > 0
}

// sandboxCommand never starts an unconfined host shell. Bubblewrap is preferred
// when installed; otherwise Linux Landlock filesystem confinement is used when
// supported by the kernel.
func sandboxCommand(ctx context.Context, opts ExecutionOptions) (*exec.Cmd, error) {
	if !bwrapInstalled() {
		if LandlockABI() > 0 {
			return landlockCommand(ctx, opts)
		}
		return nil, fmt.Errorf("sandbox unavailable: %s or Linux Landlock is required", bubblewrap)
	}
	if opts.Dir == "" {
		return nil, fmt.Errorf("sandbox workspace is required")
	}
	fd, err := unix.Open(opts.Dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open sandbox workspace: %w", err)
	}
	workspace := os.NewFile(uintptr(fd), opts.Dir)
	if err := checkWorkspace(ctx, workspace); err != nil {
		_ = workspace.Close()
		return nil, fmt.Errorf("unsafe sandbox workspace: %w", err)
	}
	p := opts.Policy.Defaults()
	mount := "--bind-fd"
	if p.Sandbox == "read-only" {
		mount = "--ro-bind-fd"
	}
	args := []string{"--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent", "--new-session", "--cap-drop", "ALL",
		"--ro-bind", "/usr/bin", "/usr/bin", "--ro-bind", "/usr/lib", "/usr/lib",
		"--ro-bind-try", "/usr/lib64", "/usr/lib64", "--ro-bind-try", "/usr/share", "/usr/share",
		"--ro-bind-try", "/usr/local/go", "/usr/local/go",
		"--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--dir", "/tmp/home",
		mount, "3", "/workspace", "--chdir", "/workspace"}
	if p.Network == "enabled" {
		args = append(args, "--share-net", "--ro-bind-try", "/etc/resolv.conf", "/etc/resolv.conf", "--ro-bind-try", "/etc/hosts", "/etc/hosts", "--ro-bind-try", "/etc/ssl/certs", "/etc/ssl/certs")
	}
	filter, err := socketFilter(p.Network == "enabled")
	if err != nil {
		_ = workspace.Close()
		return nil, fmt.Errorf("sandbox socket filter: %w", err)
	}
	args = append(args, "--remount-ro", "/", "--seccomp", "4", "--", "/bin/bash", "--noprofile", "--norc", "-c", opts.Command)
	cmd := exec.Command(bubblewrap, args...)
	cmd.ExtraFiles = []*os.File{workspace, filter}
	cmd.Env = []string{"HOME=/tmp/home", "TMPDIR=/tmp", "PATH=/usr/local/go/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	return cmd, nil
}

// A network namespace alone still exposes pathname Unix sockets in bind mounts.
// Limit new sockets to Internet address families when requested. Block alternate
// syscall ABIs and asynchronous socket creation through io_uring.
func socketFilter(network bool) (*os.File, error) {
	arch := uint32(unix.AUDIT_ARCH_X86_64)
	if runtime.GOARCH == "arm64" {
		arch = unix.AUDIT_ARCH_AARCH64
	}
	const load = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
	const equal = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
	const ret = unix.BPF_RET | unix.BPF_K
	deny := unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)}
	allow := unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW}
	rules := []unix.SockFilter{
		{Code: load, K: 4}, // seccomp_data.arch
		{Code: equal, K: arch, Jt: 1}, deny,
		{Code: load, K: 0}, // seccomp_data.nr
		{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: 0x40000000, Jf: 1}, deny,
		{Code: equal, K: unix.SYS_IO_URING_SETUP, Jf: 1}, deny,
		{Code: equal, K: unix.SYS_SOCKET, Jt: 1}, allow,
	}
	if network {
		rules = append(rules, unix.SockFilter{Code: load, K: 16}, // seccomp_data.args[0]
			unix.SockFilter{Code: equal, K: unix.AF_INET, Jf: 1}, allow,
			unix.SockFilter{Code: equal, K: unix.AF_INET6, Jf: 1}, allow)
	}
	rules = append(rules, deny)
	var data bytes.Buffer
	if err := binary.Write(&data, binary.NativeEndian, rules); err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = w.Close() }()
	if _, err = w.Write(data.Bytes()); err != nil {
		_ = r.Close()
		return nil, err
	}
	return r, nil
}

// A bind mount includes nested mounts and existing links to shared inodes.
// Check the same directory descriptor handed to Bubblewrap before each launch.
// The host must not change the mount layout or inject new aliases concurrently.
func checkWorkspace(ctx context.Context, dir *os.File) error {
	fd := int(dir.Fd())
	root, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var mountID uint64
	return fs.WalkDir(root.FS(), ".", func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var stat unix.Statx_t
		const mask = unix.STATX_TYPE | unix.STATX_NLINK | unix.STATX_MNT_ID
		if err := unix.Statx(fd, path, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, mask, &stat); err != nil {
			return err
		}
		if stat.Mask&mask != mask {
			return fmt.Errorf("filesystem does not provide mount and link metadata")
		}
		if path == "." {
			mountID = stat.Mnt_id
		}
		if stat.Mnt_id != mountID {
			return fmt.Errorf("nested mount at %q", path)
		}
		switch stat.Mode & unix.S_IFMT {
		case unix.S_IFDIR, unix.S_IFLNK:
		case unix.S_IFREG:
			if stat.Nlink != 1 {
				return fmt.Errorf("hard-linked file at %q", path)
			}
		default:
			return fmt.Errorf("special file at %q", path)
		}
		return nil
	})
}
