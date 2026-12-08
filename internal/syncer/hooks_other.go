//go:build !windows

package syncer

import "os/exec"

func hookShellArgs(command string) (string, []string) {
	return "sh", []string{"-c", command}
}

func configureHookCmd(cmd *exec.Cmd) {}
