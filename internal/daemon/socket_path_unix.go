//go:build !windows

package daemon

import (
	"fmt"
	"os"
	"syscall"
)

func checkSocketFile(info os.FileInfo, kind os.FileMode, forbidden os.FileMode) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || info.Mode().Type() != kind || info.Mode().Perm()&forbidden != 0 {
		return fmt.Errorf("unsafe daemon path %q: check type, ownership and permissions", info.Name())
	}
	if kind == 0 && stat.Nlink != 1 {
		return fmt.Errorf("daemon lock must have only one link")
	}
	return nil
}

func openSocketLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		err = checkSocketFile(info, 0, 0077)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
