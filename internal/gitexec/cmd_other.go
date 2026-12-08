//go:build !windows

package gitexec

import "os/exec"

func configureCmd(cmd *exec.Cmd) {}
