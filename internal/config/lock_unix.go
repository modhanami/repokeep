//go:build !windows

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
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

	return runWithFlock(f, lockPath, exclusive, fn)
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

	return runWithFlock(f, lockPath, false, fn)
}

func runWithFlock(f *os.File, lockPath string, exclusive bool, fn func() error) error {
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
		return fmt.Errorf("lock config %s: %w", lockPath, err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()

	return fn()
}
