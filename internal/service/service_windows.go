//go:build windows

package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	runKey           = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	createNoWindow   = 0x08000000
	detachedProcess  = 0x00000008
)

func vbsLauncherPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(dir, "repokeep", "launch.vbs"), nil
}

// Install registers repokeep daemon in HKCU Run via a silent wscript launcher so no console window flashes on login.
func Install(binaryPath string) error {
	vbsPath, err := vbsLauncherPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(vbsPath), 0o755); err != nil {
		return fmt.Errorf("create launcher dir: %w", err)
	}

	escapedExe := strings.ReplaceAll(binaryPath, `"`, `""`)
	vbs := fmt.Sprintf("CreateObject(\"WScript.Shell\").Run \"\"\"%s\"\" daemon\", 0, False\r\n", escapedExe)
	if err := os.WriteFile(vbsPath, []byte(vbs), 0o644); err != nil {
		return fmt.Errorf("write launcher script: %w", err)
	}

	val := fmt.Sprintf(`wscript.exe "%s"`, vbsPath)
	cmd := exec.Command("reg", "add", runKey, "/v", WindowsRunName, "/t", "REG_SZ", "/d", val, "/f")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("reg add failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Uninstall removes the repokeep entry from HKCU Run and cleans up the silent launcher script.
func Uninstall() error {
	cmd := exec.Command("reg", "delete", runKey, "/v", WindowsRunName, "/f")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.ToLower(string(out))
		if !strings.Contains(msg, "unable to find") {
			return fmt.Errorf("reg delete failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	if vbsPath, pErr := vbsLauncherPath(); pErr == nil {
		_ = os.Remove(vbsPath)
	}
	return nil
}

// IsInstalled reports whether the HKCU Run entry is present.
func IsInstalled() bool {
	cmd := exec.Command("reg", "query", runKey, "/v", WindowsRunName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return cmd.Run() == nil
}

// Status checks whether the HKCU Run entry is present.
func Status() (string, error) {
	cmd := exec.Command("reg", "query", runKey, "/v", WindowsRunName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "not installed", nil
	}
	return "installed (" + strings.TrimSpace(string(out)) + ")", nil
}

// StartDetached spawns binaryPath with args completely hidden and detached from the console.
func StartDetached(binaryPath string, args ...string) error {
	cmd := exec.Command(binaryPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow | detachedProcess,
	}
	return cmd.Start()
}
