//go:build !windows

package syncer

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func hookShellArgs(command string) (string, []string) {
	return "sh", []string{"-c", command}
}

func configureHookCmd(cmd *exec.Cmd, _ string) func() error {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
	cleanupTree := func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("kill process group %d: %w", cmd.Process.Pid, err)
		}
		return nil
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return cleanupTree
}
