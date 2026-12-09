//go:build windows

package syncer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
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
		return runWithWindowsStateLock(f, lockPath, true, fn)
	}
	f, err := os.Open(lockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return fn()
		}
		return fmt.Errorf("open sync state lock %s: %w", lockPath, err)
	}
	defer f.Close()
	return runWithWindowsStateLock(f, lockPath, false, fn)
}

func runWithWindowsStateLock(f *os.File, lockPath string, exclusive bool, fn func() error) error {
	var flags uint32
	if exclusive {
		flags = windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	var ol windows.Overlapped
	handle := windows.Handle(f.Fd())
	if err := windows.LockFileEx(handle, flags, 0, 1, 0, &ol); err != nil {
		return fmt.Errorf("lock sync state %s: %w", lockPath, err)
	}
	defer func() {
		var uol windows.Overlapped
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &uol)
	}()
	return fn()
}
