//go:build windows

package syncer

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const createNoWindow = 0x08000000

func hookShellArgs(command string) (string, []string) {
	return "cmd.exe", []string{"/d", "/s", "/c", command}
}

func configureHookCmd(cmd *exec.Cmd, command string) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
		CmdLine:       `cmd.exe /d /s /c "` + command + `"`,
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		killCmd := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		killCmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: createNoWindow,
		}
		if err := killCmd.Run(); err != nil {
			if kErr := cmd.Process.Kill(); kErr != nil {
				return kErr
			}
		}
		return nil
	}
}
