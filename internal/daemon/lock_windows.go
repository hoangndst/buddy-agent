//go:build windows

package daemon

import (
	"os"

	"golang.org/x/sys/windows"
)

func acquireFileLock(f *os.File) error {
	var overlapped windows.Overlapped
	return windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		1,
		0,
		&overlapped,
	)
}

func releaseFileLock(f *os.File) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &overlapped)
}

func checkSocketFile(info os.FileInfo, kind os.FileMode, _ os.FileMode) error {
	if info.Mode().Type() != kind {
		return os.ErrInvalid
	}
	return nil
}

func openSocketLock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
}
