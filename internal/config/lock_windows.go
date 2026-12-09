//go:build windows

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func withConfigLock(path string, exclusive bool, fn func() error) error {
	lockPath := path + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return fmt.Errorf("create config lock dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open config lock %s: %w", lockPath, err)
	}
	defer f.Close()

	return runWithWindowsLock(f, lockPath, exclusive, fn)
}

func tryWithSharedConfigLock(path string, fn func() error) error {
	lockPath := path + ".lock"
	f, err := os.Open(lockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return fn()
		}
		return fmt.Errorf("open config lock %s: %w", lockPath, err)
	}
	defer f.Close()

	return runWithWindowsLock(f, lockPath, false, fn)
}

func runWithWindowsLock(f *os.File, lockPath string, exclusive bool, fn func() error) error {
	var flags uint32
	if exclusive {
		flags = windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	var ol windows.Overlapped
	handle := windows.Handle(f.Fd())
	if err := windows.LockFileEx(handle, flags, 0, 1, 0, &ol); err != nil {
		return fmt.Errorf("lock config %s: %w", lockPath, err)
	}
	defer func() {
		var uol windows.Overlapped
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &uol)
	}()

	return fn()
}
