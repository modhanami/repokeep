//go:build windows

package ipc

import (
	"context"
	"net"
	"time"

	"github.com/Microsoft/go-winio"
)

// Endpoint returns the Windows named pipe path for configPath.
func Endpoint(configPath string) string {
	return `\\.\pipe\repokeep-` + configHash(configPath)
}

func listenLocal(configPath string) (net.Listener, func(), error) {
	pipePath := Endpoint(configPath)
	// Probe if an existing daemon is already listening on this pipe.
	probeTimeout := 150 * time.Millisecond
	if conn, err := winio.DialPipe(pipePath, &probeTimeout); err == nil {
		_ = conn.Close()
		return nil, nil, ErrAlreadyRunning
	}

	ln, err := winio.ListenPipe(pipePath, &winio.PipeConfig{
		InputBufferSize:  65536,
		OutputBufferSize: 65536,
	})
	if err != nil {
		return nil, nil, err
	}
	return ln, func() {}, nil
}

func dialLocal(ctx context.Context, configPath string) (net.Conn, error) {
	pipePath := Endpoint(configPath)
	return winio.DialPipeContext(ctx, pipePath)
}
