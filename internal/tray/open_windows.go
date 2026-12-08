//go:build windows

package tray

import (
	"os/exec"
	"syscall"
)

func openPath(target string) error {
	cmd := exec.Command("explorer.exe", target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

func openTextFile(target string) error {
	cmd := exec.Command("notepad.exe", target)
	return cmd.Start()
}
