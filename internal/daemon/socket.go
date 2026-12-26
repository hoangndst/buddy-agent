package daemon

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// DefaultSocketFileName defines the standard socket filename.
const DefaultSocketFileName = "buddy.sock"

// GetDefaultSocketPath resolves the standard socket path adhering to OS hierarchy conventions.
func GetDefaultSocketPath() string {
	if env := os.Getenv("BUDDY_SOCKET_PATH"); strings.TrimSpace(env) != "" {
		return env
	}

	switch runtime.GOOS {
	case "windows":
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			return filepath.Join(localAppData, "buddy", DefaultSocketFileName)
		}
	case "linux":
		if xdgRuntime := os.Getenv("XDG_RUNTIME_DIR"); xdgRuntime != "" {
			return filepath.Join(xdgRuntime, "buddy", DefaultSocketFileName)
		}
	}

	// Default fallback: ~/.buddy/buddy.sock
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".buddy", DefaultSocketFileName)
}

// SocketManager coordinates single-instance file locking, socket probing, and UDS binding.
type SocketManager struct {
	sockPath string
	lockPath string
	lockFile *os.File
	listener net.Listener
}

// NewSocketManager creates a new SocketManager for the given socket path.
func NewSocketManager(sockPath string) *SocketManager {
	if sockPath == "" {
		sockPath = GetDefaultSocketPath()
	}
	return &SocketManager{
		sockPath: sockPath,
		lockPath: sockPath + ".lock",
	}
}

// SocketPath returns the configured socket file path.
func (m *SocketManager) SocketPath() string {
	return m.sockPath
}

// Listener returns the active network listener once bound.
func (m *SocketManager) Listener() net.Listener {
	return m.listener
}

// AcquireLockAndBind guarantees single-instance daemon ownership and binds the socket.
func (m *SocketManager) AcquireLockAndBind() (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(m.sockPath), 0700); err != nil {
		return nil, fmt.Errorf("failed to create socket directory: %w", err)
	}

	dir, err := os.Lstat(filepath.Dir(m.sockPath))
	if err != nil {
		return nil, err
	}
	if err := checkSocketFile(dir, os.ModeDir, 0022); err != nil {
		return nil, err
	}

	// Open and lock companion .lock file using non-blocking advisory file lock
	f, err := openSocketLock(m.lockPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open lockfile %s: %w", m.lockPath, err)
	}
	m.lockFile = f

	if err := acquireFileLock(f); err != nil {
		_ = f.Close()
		m.lockFile = nil
		return nil, fmt.Errorf("another daemon instance is actively running (lock acquired on %s): %w", m.lockPath, err)
	}

	if err := m.removeStaleSocket(); err != nil {
		m.releaseLock()
		return nil, err
	}

	// Bind the Unix Domain Socket listener
	listener, err := net.Listen("unix", m.sockPath)
	if err != nil {
		m.releaseLock()
		return nil, fmt.Errorf("failed to bind socket listener on %s: %w", m.sockPath, err)
	}
	m.listener = listener

	// Enforce strict permissions (owner read/write only)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(m.sockPath, 0600); err != nil {
			_ = m.Close()
			return nil, fmt.Errorf("set daemon socket permissions: %w", err)
		}
		info, err := os.Lstat(m.sockPath)
		if err == nil {
			err = checkSocketFile(info, os.ModeSocket, 0077)
		}
		if err != nil {
			_ = m.Close()
			return nil, err
		}
	}

	return listener, nil
}

// Only a refused connection to an owned socket establishes staleness.
func (m *SocketManager) removeStaleSocket() error {
	info, err := os.Lstat(m.sockPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := checkSocketFile(info, os.ModeSocket, 0); err != nil {
		return err
	}
	conn, err := net.DialTimeout("unix", m.sockPath, 100*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("active daemon responds on socket %s", m.sockPath)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("probe existing socket: %w", err)
	}
	return os.Remove(m.sockPath)
}

func (m *SocketManager) releaseLock() {
	if m.lockFile != nil {
		_ = releaseFileLock(m.lockFile)
		_ = m.lockFile.Close()
		m.lockFile = nil
	}
}

// Close unlinks the socket file, releases the advisory file lock, and closes the listener.
func (m *SocketManager) Close() error {
	var firstErr error
	if m.listener != nil {
		if err := m.listener.Close(); err != nil {
			firstErr = err
		}
		m.listener = nil
	}
	m.releaseLock()
	return firstErr
}
