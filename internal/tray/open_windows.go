//go:build windows

package tray

import (
	"os/exec"
	"syscall"
)

func openPath(target string, onErr func(error)) error {
	cmd := exec.Command("explorer.exe", target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		if err := cmd.Wait(); err != nil && onErr != nil {
			onErr(err)
		}
	}()
	return nil
}

func openTextFile(target string, onErr func(error)) error {
	cmd := exec.Command("notepad.exe", target)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		if err := cmd.Wait(); err != nil && onErr != nil {
			onErr(err)
		}
	}()
	return nil
}
