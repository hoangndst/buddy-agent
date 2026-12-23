// Package testutil provides shared fixtures for integration tests.
package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

// SocketPath uses a short, private parent independent of the test name and umask.
func SocketPath(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "buddy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "d.sock")
}
