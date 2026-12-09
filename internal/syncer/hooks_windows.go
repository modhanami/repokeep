//go:build windows

package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

const createNoWindow = 0x08000000

func hookShellArgs(command string) (string, []string) {
	return "cmd.exe", []string{"/d", "/s", "/c", command}
}

func configureHookCmd(cmd *exec.Cmd, command string) func() error {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
		CmdLine:       `cmd.exe /d /s /c "` + command + `"`,
	}
	cleanupTree := func() error {
		if cmd.Process == nil {
			return nil
		}
		killCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		killCmd := exec.CommandContext(killCtx, "taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		killCmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: createNoWindow,
		}
		if err := killCmd.Run(); err != nil {
			if killErr := cmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
				return errors.Join(
					fmt.Errorf("taskkill pid %d: %w", cmd.Process.Pid, err),
					fmt.Errorf("process kill pid %d: %w", cmd.Process.Pid, killErr),
				)
			}
		}
		return nil
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return cleanupTree()
	}
	return cleanupTree
}
