//go:build !windows

package syncer

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func hookShellArgs(command string) (string, []string) {
	return "sh", []string{"-c", command}
}

func configureHookCmd(cmd *exec.Cmd, _ string) func() {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
	cleanupTree := func() {
		if cmd.Process == nil {
			return
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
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
