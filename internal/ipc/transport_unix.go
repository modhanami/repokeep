//go:build !windows

package ipc

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

// Endpoint returns the Unix domain socket path for configPath.
func Endpoint(configPath string) string {
	h := configHash(configPath)
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		candidate := filepath.Join(cacheDir, "repokeep", "ipc-"+h+".sock")
		if len(candidate) <= 90 {
			return candidate
		}
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("repokeep-%d-%s.sock", os.Getuid(), h))
}

func listenLocal(configPath string) (net.Listener, func(), error) {
	sockPath := Endpoint(configPath)
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, nil, err
	}

	if _, err := os.Stat(sockPath); err == nil {
		conn, dialErr := net.DialTimeout("unix", sockPath, 200*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return nil, nil, ErrAlreadyRunning
		}
		_ = os.Remove(sockPath)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, nil, err
	}
	if uln, ok := ln.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	_ = os.Chmod(sockPath, 0o600)
	createdInfo, statErr := os.Lstat(sockPath)
	cleanup := func() {
		if statErr != nil {
			return
		}
		curInfo, err := os.Lstat(sockPath)
		if err == nil && os.SameFile(createdInfo, curInfo) {
			_ = os.Remove(sockPath)
		}
	}
	return ln, cleanup, nil
}

func dialLocal(ctx context.Context, configPath string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", Endpoint(configPath))
}
