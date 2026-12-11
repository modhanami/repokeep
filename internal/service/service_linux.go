//go:build linux

package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func systemdUnitPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(dir, "systemd", "user", SystemdUnitName), nil
}

func runSystemctlUser(args ...string) ([]byte, error) {
	fullArgs := append([]string{"--user"}, args...)
	return exec.Command("systemctl", fullArgs...).CombinedOutput()
}

// Install writes a systemd user service unit and enables + starts it via systemctl --user.
func Install(binaryPath, configPath string) error {
	unitPath, err := systemdUnitPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(unitPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create systemd user unit dir: %w", err)
	}

	envPath := buildLinuxServicePATH(os.Getenv("PATH"), userHomeDirBestEffort())
	unit, err := renderSystemdUnit(binaryPath, configPath, envPath)
	if err != nil {
		return fmt.Errorf("render systemd unit: %w", err)
	}

	tmp, err := os.CreateTemp(dir, "repokeep-*.service.tmp")
	if err != nil {
		return fmt.Errorf("create temp systemd unit: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func(orig error) error {
		if rmErr := os.Remove(tmpName); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return errors.Join(orig, rmErr)
		}
		return orig
	}
	if _, err := tmp.WriteString(unit); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("write systemd unit: %w", err))
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("chmod systemd unit: %w", err))
	}
	if err := tmp.Close(); err != nil {
		return cleanup(fmt.Errorf("close systemd unit: %w", err))
	}
	if err := os.Rename(tmpName, unitPath); err != nil {
		return cleanup(fmt.Errorf("replace systemd unit: %w", err))
	}

	if out, err := runSystemctlUser("daemon-reload"); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("systemd user service requires systemctl (not found in PATH); unit written to %s", unitPath)
		}
		return fmt.Errorf("systemctl --user daemon-reload failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := runSystemctlUser("enable", SystemdUnitName); err != nil {
		return fmt.Errorf("systemctl --user enable %s failed: %w (%s)", SystemdUnitName, err, strings.TrimSpace(string(out)))
	}
	if out, err := runSystemctlUser("restart", SystemdUnitName); err != nil {
		return fmt.Errorf("systemctl --user restart %s failed: %w (%s)", SystemdUnitName, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// OwnsPID reports whether the currently loaded systemd user service holds targetPID.
func OwnsPID(targetPID int) (bool, error) {
	if targetPID <= 0 {
		return false, nil
	}
	out, err := runSystemctlUser("show", "--no-pager", "--property=MainPID,LoadState", SystemdUnitName)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || isSystemdNotLoaded(out) || isSystemdBusUnavailable(out) {
			return false, nil
		}
		return false, fmt.Errorf("check systemd user service ownership: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	info := parseSystemdShow(string(out))
	if info.loadState == "not-found" {
		return false, nil
	}
	return info.pid == targetPID, nil
}

// StopLoaded stops the systemd user service only when it belongs to the specified daemon PID/configPath.
func StopLoaded(targetPID int, configPath, defaultConfigPath string, preConfirmed bool) error {
	out, err := runSystemctlUser("show", "--no-pager", "--property=MainPID,ExecStart,Environment,ActiveState,LoadState", SystemdUnitName)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || isSystemdNotLoaded(out) || isSystemdBusUnavailable(out) {
			return nil
		}
		return fmt.Errorf("check systemd user service status: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	info := parseSystemdShow(string(out))
	if info.loadState == "not-found" || info.activeState == "inactive" {
		return nil
	}
	if !systemdJobMatchesTarget(string(out), targetPID, configPath, defaultConfigPath, preConfirmed) {
		return nil
	}
	stopOut, stopErr := runSystemctlUser("stop", SystemdUnitName)
	if stopErr == nil || isSystemdNotLoaded(stopOut) {
		return nil
	}
	return fmt.Errorf("stop systemd user service: %w (%s)", stopErr, strings.TrimSpace(string(stopOut)))
}

// Uninstall disables, stops, and removes the systemd user service unit.
func Uninstall() error {
	unitPath, err := systemdUnitPath()
	if err != nil {
		return err
	}
	if out, disErr := runSystemctlUser("disable", "--now", SystemdUnitName); disErr != nil {
		if !errors.Is(disErr, exec.ErrNotFound) && !isSystemdNotLoaded(out) && !isSystemdBusUnavailable(out) {
			return fmt.Errorf("disable systemd user service failed: %w (%s)", disErr, strings.TrimSpace(string(out)))
		}
	}
	if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, _ = runSystemctlUser("daemon-reload")
	return nil
}

// IsInstalled reports whether the systemd user unit file exists.
func IsInstalled() bool {
	p, err := systemdUnitPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// Status reports whether the systemd user unit file is installed.
func Status() (string, error) {
	p, err := systemdUnitPath()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(p); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "not installed", nil
		}
		return "", fmt.Errorf("stat systemd unit %s: %w", p, err)
	}
	return "installed (" + p + ")", nil
}

// StartDetached spawns binaryPath with args in a new session detached from the terminal.
func StartDetached(binaryPath string, args ...string) error {
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devNull.Close()

	cmd := exec.Command(binaryPath, args...)
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = devNull
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}
