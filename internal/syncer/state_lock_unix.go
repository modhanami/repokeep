//go:build !windows

package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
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
		return runWithUnixStateLock(ctx, f, lockPath, true, fn)
	}
	f, err := os.Open(lockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return fn()
		}
		return fmt.Errorf("open sync state lock %s: %w", lockPath, err)
	}
	defer f.Close()
	return runWithUnixStateLock(ctx, f, lockPath, false, fn)
}

func runWithUnixStateLock(ctx context.Context, f *os.File, lockPath string, exclusive bool, fn func() error) error {
	lockCtx, cancel := context.WithTimeout(ctx, stateLockWaitTimeout)
	defer cancel()

	how := syscall.LOCK_SH | syscall.LOCK_NB
	if exclusive {
		how = syscall.LOCK_EX | syscall.LOCK_NB
	}
	for {
		if err := lockCtx.Err(); err != nil {
			return fmt.Errorf("lock sync state %s: %w", lockPath, err)
		}
		err := syscall.Flock(int(f.Fd()), how)
		if err == nil {
			break
		}
		if err == syscall.EINTR {
			continue
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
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
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()
	if err := lockCtx.Err(); err != nil {
		return fmt.Errorf("lock sync state %s: %w", lockPath, err)
	}
	return fn()
}
