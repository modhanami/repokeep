//go:build windows

package syncer

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

func hookShellArgs(command string) (string, []string) {
	return "cmd", []string{"/C", command}
}

func configureHookCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}
