//go:build !darwin && !windows

package tray

import "os/exec"

func openPath(target string) error {
	cmd := exec.Command("xdg-open", target)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func openTextFile(target string) error {
	return openPath(target)
}
