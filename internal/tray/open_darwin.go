//go:build darwin

package tray

import "os/exec"

func openPath(target string) error {
	return exec.Command("open", target).Start()
}

func openTextFile(target string) error {
	return exec.Command("open", "-t", target).Start()
}
