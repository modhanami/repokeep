//go:build windows

package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const (
	runRegSubKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
	createNoWindow  = 0x08000000
	detachedProcess = 0x00000008
)

func vbsLauncherPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(dir, "repokeep", "launch.vbs"), nil
}

func buildVBSLauncher(binaryPath, configPath string) (string, error) {
	if strings.ContainsAny(binaryPath, "\r\n") || strings.ContainsAny(configPath, "\r\n") {
		return "", errors.New("launcher paths must not contain newlines")
	}
	escapedExe := strings.ReplaceAll(binaryPath, `"`, `""`)
	cmdLine := fmt.Sprintf(`""%s"" daemon`, escapedExe)
	if strings.TrimSpace(configPath) != "" {
		escapedCfg := strings.ReplaceAll(configPath, `"`, `""`)
		cmdLine += fmt.Sprintf(` --config ""%s""`, escapedCfg)
	}
	return fmt.Sprintf("CreateObject(\"WScript.Shell\").Run \"%s\", 0, False\r\n", cmdLine), nil
}

// Install registers repokeep daemon in HKCU Run via a silent wscript launcher so no console window flashes on login.
func Install(binaryPath, configPath string) error {
	vbsPath, err := vbsLauncherPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(vbsPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create launcher dir: %w", err)
	}

	vbs, err := buildVBSLauncher(binaryPath, configPath)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "launch-*.vbs.tmp")
	if err != nil {
		return fmt.Errorf("create temp launcher script: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func(orig error) error {
		if rmErr := os.Remove(tmpName); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return errors.Join(orig, rmErr)
		}
		return orig
	}
	if _, err := tmp.WriteString(vbs); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("write launcher script: %w", err))
	}
	if err := tmp.Close(); err != nil {
		return cleanup(fmt.Errorf("close launcher script: %w", err))
	}
	if err := os.Rename(tmpName, vbsPath); err != nil {
		return cleanup(fmt.Errorf("replace launcher script: %w", err))
	}

	k, _, err := registry.CreateKey(registry.CURRENT_USER, runRegSubKey, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open HKCU Run key: %w", err)
	}
	defer k.Close()

	val := fmt.Sprintf(`wscript.exe "%s"`, vbsPath)
	if err := k.SetStringValue(WindowsRunName, val); err != nil {
		return fmt.Errorf("write HKCU Run value: %w", err)
	}
	return nil
}

// OwnsPID reports false on Windows where launchd is unused.
func OwnsPID(targetPID int) (bool, error) {
	return false, nil
}

// StopLoaded is a no-op on Windows where the Run key does not respawn exited processes.
func StopLoaded(targetPID int, configPath, defaultConfigPath string, preConfirmed bool) error {
	return nil
}

// Uninstall removes the repokeep entry from HKCU Run and cleans up the silent launcher script.
func Uninstall() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegSubKey, registry.SET_VALUE)
	if err != nil {
		if !errors.Is(err, registry.ErrNotExist) {
			return fmt.Errorf("open HKCU Run key: %w", err)
		}
	} else {
		delErr := k.DeleteValue(WindowsRunName)
		_ = k.Close()
		if delErr != nil && !errors.Is(delErr, registry.ErrNotExist) {
			return fmt.Errorf("delete HKCU Run value: %w", delErr)
		}
	}

	vbsPath, err := vbsLauncherPath()
	if err != nil {
		return fmt.Errorf("resolve launcher script path after registry removal: %w", err)
	}
	if err := os.Remove(vbsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove launcher script %s (registry entry already removed): %w", vbsPath, err)
	}
	return nil
}

// IsInstalled reports whether the HKCU Run entry is present.
func IsInstalled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegSubKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(WindowsRunName)
	return err == nil
}

// Status checks whether the HKCU Run entry is present.
func Status() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegSubKey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "not installed", nil
		}
		return "", fmt.Errorf("open HKCU Run key: %w", err)
	}
	defer k.Close()

	val, _, err := k.GetStringValue(WindowsRunName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "not installed", nil
		}
		return "", fmt.Errorf("query HKCU Run value: %w", err)
	}
	return "installed (" + strings.TrimSpace(val) + ")", nil
}

// StartDetached spawns binaryPath with args completely hidden and detached from the console.
func StartDetached(binaryPath string, args ...string) error {
	cmd := exec.Command(binaryPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow | detachedProcess,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}
