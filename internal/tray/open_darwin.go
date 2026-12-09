//go:build darwin

package tray

import "os/exec"

func openPath(target string, onErr func(error)) error {
	cmd := exec.Command("open", target)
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
	cmd := exec.Command("open", "-t", target)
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
