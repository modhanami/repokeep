//go:build !windows

package syncer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func withStateLock(gitDir string, exclusive bool, fn func() error) error {
	if gitDir == "" {
		return fn()
	}
	lockPath := filepath.Join(gitDir, pendingStateFileName+".lock")
	if exclusive {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return fmt.Errorf("open sync state lock %s: %w", lockPath, err)
		}
		defer f.Close()
		return runWithUnixStateLock(f, lockPath, true, fn)
	}
	f, err := os.Open(lockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return fn()
		}
		return fmt.Errorf("open sync state lock %s: %w", lockPath, err)
	}
	defer f.Close()
	return runWithUnixStateLock(f, lockPath, false, fn)
}

func runWithUnixStateLock(f *os.File, lockPath string, exclusive bool, fn func() error) error {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if err == nil {
			break
		}
		if err == syscall.EINTR {
			continue
		}
		return fmt.Errorf("lock sync state %s: %w", lockPath, err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()
	return fn()
}
