//go:build windows

package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

const stateLockWaitTimeout = 10 * time.Second

func withStateLock(ctx context.Context, gitDir string, exclusive bool, fn func() error) error {
	if gitDir == "" {
		return fn()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lockPath := filepath.Join(gitDir, pendingStateFileName+".lock")
	if exclusive {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return fmt.Errorf("open sync state lock %s: %w", lockPath, err)
		}
		defer f.Close()
		return runWithWindowsStateLock(ctx, f, lockPath, true, fn)
	}
	f, err := os.Open(lockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return fn()
		}
		return fmt.Errorf("open sync state lock %s: %w", lockPath, err)
	}
	defer f.Close()
	return runWithWindowsStateLock(ctx, f, lockPath, false, fn)
}

func runWithWindowsStateLock(ctx context.Context, f *os.File, lockPath string, exclusive bool, fn func() error) error {
	lockCtx, cancel := context.WithTimeout(ctx, stateLockWaitTimeout)
	defer cancel()

	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	handle := windows.Handle(f.Fd())
	for {
		if err := lockCtx.Err(); err != nil {
			return fmt.Errorf("lock sync state %s: %w", lockPath, err)
		}
		var ol windows.Overlapped
		err := windows.LockFileEx(handle, flags, 0, 1, 0, &ol)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return fmt.Errorf("lock sync state %s: %w", lockPath, err)
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-lockCtx.Done():
			timer.Stop()
			return fmt.Errorf("lock sync state %s: %w", lockPath, lockCtx.Err())
		case <-timer.C:
		}
	}
	defer func() {
		var uol windows.Overlapped
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &uol)
	}()
	if err := lockCtx.Err(); err != nil {
		return fmt.Errorf("lock sync state %s: %w", lockPath, err)
	}
	return fn()
}
