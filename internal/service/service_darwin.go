//go:build darwin

package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func plistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", ServiceLabel+".plist"), nil
}

func launchdLogPath() string {
	dir, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		dir, _ = os.UserConfigDir()
	}
	if dir == "" {
		return "/tmp/repokeep-launchd.log"
	}
	logDir := filepath.Join(dir, "repokeep")
	_ = os.MkdirAll(logDir, 0o755)
	return filepath.Join(logDir, "launchd.log")
}

func buildLaunchAgentPATH() string {
	var parts []string
	seen := make(map[string]struct{})
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			parts = append(parts, p)
		}
	}
	for _, p := range strings.Split(os.Getenv("PATH"), ":") {
		add(p)
	}
	for _, p := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		add(p)
	}
	return strings.Join(parts, ":")
}

// Install writes a macOS LaunchAgent plist with a complete PATH and loads it via launchctl.
func Install(binaryPath string) error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	logFile := launchdLogPath()
	envPath := buildLaunchAgentPATH()

	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>daemon</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s</string>
  </dict>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>
`, ServiceLabel, binaryPath, envPath, logFile, logFile)

	if err := os.WriteFile(p, []byte(plist), 0o644); err != nil {
		return err
	}

	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+ServiceLabel).Run()
	if err := exec.Command("launchctl", "bootstrap", domain, p).Run(); err != nil {
		_ = exec.Command("launchctl", "load", "-w", p).Run()
	}
	return nil
}

// Uninstall unloads and removes the macOS LaunchAgent plist.
func Uninstall() error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+ServiceLabel).Run()
	_ = exec.Command("launchctl", "unload", "-w", p).Run()
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// IsInstalled reports whether the LaunchAgent plist exists.
func IsInstalled() bool {
	p, err := plistPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// Status reports whether the LaunchAgent plist is installed.
func Status() (string, error) {
	p, err := plistPath()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(p); err == nil {
		return "installed (" + p + ")", nil
	}
	return "not installed", nil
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
	return cmd.Start()
}
