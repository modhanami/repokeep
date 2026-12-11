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

func runBusctlUserJSON(args ...string) ([]byte, error) {
	fullArgs := append([]string{"--user", "--json=short"}, args...)
	return exec.Command("busctl", fullArgs...).Output()
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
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
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("write systemd unit: %w", err))
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("chmod systemd unit: %w", err))
	}
	if err := tmp.Close(); err != nil {
		return cleanup(fmt.Errorf("close systemd unit: %w", err))
	}
	if err := os.Rename(tmpName, path); err != nil {
		return cleanup(fmt.Errorf("replace systemd unit: %w", err))
	}
	return nil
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

	prevBytes, prevErr := os.ReadFile(unitPath)
	hadPrev := prevErr == nil
	if prevErr != nil && !errors.Is(prevErr, os.ErrNotExist) {
		return fmt.Errorf("read existing systemd unit: %w", prevErr)
	}
	wasEnabled := false
	if hadPrev {
		enOut, enErr := runSystemctlUser("is-enabled", SystemdUnitName)
		state := strings.TrimSpace(string(enOut))
		switch state {
		case "enabled":
			wasEnabled = true
		case "disabled", "static", "indirect", "not-found", "enabled-runtime", "linked", "linked-runtime", "masked", "masked-runtime", "generated", "transient", "bad":
			wasEnabled = false
		default:
			if enErr != nil {
				return fmt.Errorf("check existing systemd unit enabled state: %w (%s)", enErr, state)
			}
			return fmt.Errorf("unexpected systemd unit enabled state %q", state)
		}
	}

	if err := writeFileAtomic(unitPath, []byte(unit), 0o644); err != nil {
		return err
	}

	enabled := false
	rollback := func(orig error) error {
		var errs []error
		errs = append(errs, orig)
		if enabled && !wasEnabled {
			disableArgs := []string{"disable", SystemdUnitName}
			if !hadPrev {
				disableArgs = []string{"disable", "--now", SystemdUnitName}
			}
			if out, disErr := runSystemctlUser(disableArgs...); disErr != nil && !isSystemdNotLoaded(out) {
				errs = append(errs, fmt.Errorf("rollback disable %s failed: %w (%s)", SystemdUnitName, disErr, strings.TrimSpace(string(out))))
			}
		}
		if hadPrev {
			if restoreErr := writeFileAtomic(unitPath, prevBytes, 0o644); restoreErr != nil {
				errs = append(errs, fmt.Errorf("restore previous systemd unit: %w", restoreErr))
			}
		} else if rmErr := os.Remove(unitPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove failed systemd unit: %w", rmErr))
		}
		if out, reloadErr := runSystemctlUser("daemon-reload"); reloadErr != nil && !errors.Is(reloadErr, exec.ErrNotFound) {
			errs = append(errs, fmt.Errorf("rollback daemon-reload failed: %w (%s)", reloadErr, strings.TrimSpace(string(out))))
		}
		return errors.Join(errs...)
	}

	if out, err := runSystemctlUser("daemon-reload"); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return rollback(fmt.Errorf("systemd user service requires systemctl (not found in PATH)"))
		}
		return rollback(fmt.Errorf("systemctl --user daemon-reload failed: %w (%s)", err, strings.TrimSpace(string(out))))
	}
	if out, err := runSystemctlUser("enable", SystemdUnitName); err != nil {
		return rollback(fmt.Errorf("systemctl --user enable %s failed: %w (%s)", SystemdUnitName, err, strings.TrimSpace(string(out))))
	}
	enabled = true
	if out, err := runSystemctlUser("restart", SystemdUnitName); err != nil {
		return rollback(fmt.Errorf("systemctl --user restart %s failed: %w (%s)", SystemdUnitName, err, strings.TrimSpace(string(out))))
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

func populateSystemdStructuredProps(info *systemdJobInfo) error {
	unitOut, err := runBusctlUserJSON(
		"call",
		"org.freedesktop.systemd1",
		"/org/freedesktop/systemd1",
		"org.freedesktop.systemd1.Manager",
		"GetUnit",
		"s",
		SystemdUnitName,
	)
	if err != nil {
		return fmt.Errorf("busctl GetUnit %s: %w", SystemdUnitName, err)
	}
	objPath, err := parseBusctlObjectPath(unitOut)
	if err != nil {
		return fmt.Errorf("parse busctl unit object path: %w", err)
	}
	execOut, err := runBusctlUserJSON(
		"get-property",
		"org.freedesktop.systemd1",
		objPath,
		"org.freedesktop.systemd1.Service",
		"ExecStart",
	)
	if err != nil {
		return fmt.Errorf("busctl get-property ExecStart: %w", err)
	}
	args, err := parseBusctlExecStartArgv(execOut)
	if err != nil {
		return fmt.Errorf("parse ExecStart property: %w", err)
	}
	info.hasArgs = true
	info.args = args

	envOut, err := runBusctlUserJSON(
		"get-property",
		"org.freedesktop.systemd1",
		objPath,
		"org.freedesktop.systemd1.Service",
		"Environment",
	)
	if err != nil {
		return fmt.Errorf("busctl get-property Environment: %w", err)
	}
	env, err := parseBusctlStringArray(envOut)
	if err != nil {
		return fmt.Errorf("parse Environment property: %w", err)
	}
	info.hasEnv = true
	info.env = env
	return nil
}

// StopLoaded stops the systemd user service only when it belongs to the specified daemon PID/configPath.
func StopLoaded(targetPID int, configPath, defaultConfigPath string, preConfirmed bool) error {
	out, err := runSystemctlUser("show", "--no-pager", "--property=MainPID,ActiveState,LoadState", SystemdUnitName)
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
	if targetPID <= 0 || info.pid != targetPID {
		if propErr := populateSystemdStructuredProps(&info); propErr != nil && !preConfirmed {
			return fmt.Errorf("inspect systemd user service properties: %w", propErr)
		}
	}
	if !systemdJobMatchesTarget(info, targetPID, configPath, defaultConfigPath, preConfirmed) {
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
		if !isSystemdNotLoaded(out) {
			return fmt.Errorf("disable systemd user service failed: %w (%s)", disErr, strings.TrimSpace(string(out)))
		}
	}
	if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove systemd unit %s: %w", unitPath, err)
	}
	if out, reloadErr := runSystemctlUser("daemon-reload"); reloadErr != nil {
		return fmt.Errorf("systemctl --user daemon-reload failed: %w (%s)", reloadErr, strings.TrimSpace(string(out)))
	}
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
