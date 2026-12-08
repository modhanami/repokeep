//go:build !darwin && !windows

package tray

import "os/exec"

func openPath(target string) error {
	return exec.Command("xdg-open", target).Start()
}

func openTextFile(target string) error {
	return openPath(target)
}
