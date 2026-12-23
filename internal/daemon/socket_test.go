package daemon

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/testutil"
)

func TestSocketManager_AcquireAndDoubleLock(t *testing.T) {
	sockPath := testutil.SocketPath(t)

	mgr1 := NewSocketManager(sockPath)
	listener1, err := mgr1.AcquireLockAndBind()
	if err != nil {
		t.Fatalf("mgr1 failed to acquire lock and bind: %v", err)
	}
	defer func() { _ = mgr1.Close() }()

	if listener1 == nil {
		t.Fatalf("expected non-nil listener")
	}

	// Verify socket file exists
	for _, path := range []string{sockPath, sockPath + ".lock"} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("expected private socket and lock: %v %v", info, err)
		}
	}

	// Attempt secondary acquire on the same socket path (must fail fast due to flock)
	mgr2 := NewSocketManager(sockPath)
	_, err = mgr2.AcquireLockAndBind()
	if err == nil {
		t.Fatalf("expected mgr2 to fail acquiring lock, but it succeeded")
	}
	if !strings.Contains(err.Error(), "another daemon instance is actively running") {
		t.Fatalf("unexpected error message: %v", err)
	}

	// Verify client can connect to listener1
	client, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("client failed to dial active socket: %v", err)
	}
	_ = client.Close()

	// Clean close of mgr1
	if err := mgr1.Close(); err != nil {
		t.Fatalf("failed to close mgr1: %v", err)
	}

	// Verify companion lock file remains permanently on disk, but socket file is unlinked
	lockPath := sockPath + ".lock"
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("expected lock file %s to remain on disk after Close, got: %v", lockPath, err)
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected socket file %s to be unlinked after Close", sockPath)
	}

	// Now mgr2 should be able to acquire and bind cleanly
	listener2, err := mgr2.AcquireLockAndBind()
	if err != nil {
		t.Fatalf("mgr2 failed to acquire after mgr1 closed: %v", err)
	}
	defer func() { _ = mgr2.Close() }()
	if listener2 == nil {
		t.Fatalf("expected non-nil listener from mgr2")
	}
}

func TestSocketManager_LockFilePreservedOnShutdown(t *testing.T) {
	sockPath := testutil.SocketPath(t)
	lockPath := sockPath + ".lock"

	mgr1 := NewSocketManager(sockPath)
	l1, err := mgr1.AcquireLockAndBind()
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	if l1 == nil {
		t.Fatal("expected non-nil listener")
	}

	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock file %s not found while active: %v", lockPath, err)
	}

	if err := mgr1.Close(); err != nil {
		t.Fatalf("mgr1 close failed: %v", err)
	}

	// Lock file must still exist after shutdown
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock file %s must remain permanently after shutdown: %v", lockPath, err)
	}

	// Immediate re-acquire by new manager must succeed
	mgr2 := NewSocketManager(sockPath)
	l2, err := mgr2.AcquireLockAndBind()
	if err != nil {
		t.Fatalf("second acquire failed to reuse existing lock file: %v", err)
	}
	defer func() { _ = mgr2.Close() }()
	if l2 == nil {
		t.Fatal("expected non-nil listener on second acquire")
	}
}

func TestSocketManager_StaleSocketRecovery(t *testing.T) {
	sockPath := testutil.SocketPath(t)

	// Simulate stale socket file left behind by killed process
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}

	mgr := NewSocketManager(sockPath)
	listener, err := mgr.AcquireLockAndBind()
	if err != nil {
		t.Fatalf("expected manager to cleanly recover from stale socket, got: %v", err)
	}
	defer func() { _ = mgr.Close() }()

	if listener == nil {
		t.Fatalf("expected listener to be valid")
	}

	// Verify we can connect to the recovered socket
	client, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("failed to dial recovered socket: %v", err)
	}
	_ = client.Close()
}

func TestSocketManagerRejectsUnsafePaths(t *testing.T) {
	for _, tc := range []string{"shared parent", "symlink parent", "regular socket path", "symlink socket path", "symlink lock", "shared lock", "hard-linked lock"} {
		t.Run(tc, func(t *testing.T) {
			path := testutil.SocketPath(t)
			target := path + ".data"
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.WriteFile(target, []byte("keep"), 0600))
			switch tc {
			case "shared parent":
				must(os.Chmod(filepath.Dir(path), 0770))
			case "symlink parent":
				link := path + ".dir"
				must(os.Symlink(filepath.Dir(path), link))
				path = filepath.Join(link, "d.sock")
			case "regular socket path":
				must(os.WriteFile(path, []byte("keep"), 0600))
				target = path
			case "symlink socket path":
				must(os.Symlink(target, path))
			case "symlink lock":
				must(os.Symlink(target, path+".lock"))
			case "shared lock":
				must(os.WriteFile(path+".lock", nil, 0600))
				must(os.Chmod(path+".lock", 0660))
			case "hard-linked lock":
				must(os.Link(target, path+".lock"))
			}
			mgr := NewSocketManager(path)
			if _, err := mgr.AcquireLockAndBind(); err == nil {
				_ = mgr.Close()
				t.Fatal("accepted unsafe path")
			}
			must(mgr.Close())
			data, err := os.ReadFile(target)
			must(err)
			if string(data) != "keep" {
				t.Fatal("changed unrelated file")
			}
			if tc == "symlink socket path" {
				_, err := os.Readlink(path)
				must(err)
			}
		})
	}
}
