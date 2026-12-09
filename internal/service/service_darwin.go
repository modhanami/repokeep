//go:build darwin

package service

import (
	"bytes"
	"encoding/xml"
	"errors"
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

func launchdLogPath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		dir, err = os.UserConfigDir()
		if err != nil || strings.TrimSpace(dir) == "" {
			return "/tmp/repokeep-launchd.log", nil
		}
	}
	logDir := filepath.Join(dir, "repokeep")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return "", fmt.Errorf("create launchd log dir %s: %w", logDir, err)
	}
	return filepath.Join(logDir, "launchd.log"), nil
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

func escapeXMLText(s string) (string, error) {
	var b bytes.Buffer
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return "", err
	}
	return b.String(), nil
}

func renderLaunchAgentPlist(binaryPath, configPath, envPath, logFile string) (string, error) {
	escLabel, err := escapeXMLText(ServiceLabel)
	if err != nil {
		return "", err
	}
	escBin, err := escapeXMLText(binaryPath)
	if err != nil {
		return "", err
	}
	escEnv, err := escapeXMLText(envPath)
	if err != nil {
		return "", err
	}
	escLog, err := escapeXMLText(logFile)
	if err != nil {
		return "", err
	}

	var argsBuf strings.Builder
	argsBuf.WriteString("    <string>")
	argsBuf.WriteString(escBin)
	argsBuf.WriteString("</string>\n    <string>daemon</string>\n")
	if strings.TrimSpace(configPath) != "" {
		escCfg, err := escapeXMLText(configPath)
		if err != nil {
			return "", err
		}
		argsBuf.WriteString("    <string>--config</string>\n    <string>")
		argsBuf.WriteString(escCfg)
		argsBuf.WriteString("</string>\n")
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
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
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
</dict>
</plist>
`, escLabel, argsBuf.String(), escEnv, escLog, escLog), nil
}

// Install writes a macOS LaunchAgent plist with a complete PATH and loads it via launchctl.
func Install(binaryPath, configPath string) error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	logFile, err := launchdLogPath()
	if err != nil {
		return err
	}
	envPath := buildLaunchAgentPATH()

	plist, err := renderLaunchAgentPlist(binaryPath, configPath, envPath, logFile)
	if err != nil {
		return fmt.Errorf("render launchd plist: %w", err)
	}
	if err := os.WriteFile(p, []byte(plist), 0o644); err != nil {
		return err
	}

	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+ServiceLabel).Run()
	bootOut, bootErr := exec.Command("launchctl", "bootstrap", domain, p).CombinedOutput()
	if bootErr != nil {
		loadOut, loadErr := exec.Command("launchctl", "load", "-w", p).CombinedOutput()
		if loadErr != nil {
			return fmt.Errorf("load launchd agent failed (bootstrap: %v [%s]; load: %w [%s])",
				bootErr, strings.TrimSpace(string(bootOut)), loadErr, strings.TrimSpace(string(loadOut)))
		}
	}
	return nil
}

func isLaunchdNotLoaded(out []byte) bool {
	s := strings.ToLower(string(out))
	return strings.Contains(s, "no such process") ||
		strings.Contains(s, "could not find service") ||
		strings.Contains(s, "service cannot load") ||
		strings.Contains(s, "not loaded")
}

func isLaunchdJobLoaded(domain string) (bool, error) {
	out, err := exec.Command("launchctl", "print", domain+"/"+ServiceLabel).CombinedOutput()
	if err == nil {
		return true, nil
	}
	if isLaunchdNotLoaded(out) {
		return false, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && (exitErr.ExitCode() == 113 || exitErr.ExitCode() == 3) {
		return false, nil
	}
	return false, fmt.Errorf("check launchd job status: %w (%s)", err, strings.TrimSpace(string(out)))
}

// OwnsPID reports whether the currently loaded launchd job holds targetPID.
func OwnsPID(targetPID int) (bool, error) {
	if targetPID <= 0 {
		return false, nil
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	out, err := exec.Command("launchctl", "print", domain+"/"+ServiceLabel).CombinedOutput()
	if err != nil {
		if isLaunchdNotLoaded(out) {
			return false, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && (exitErr.ExitCode() == 113 || exitErr.ExitCode() == 3) {
			return false, nil
		}
		return false, fmt.Errorf("check launchd job ownership: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	info := parseLaunchctlPrint(string(out))
	return info.pid == targetPID, nil
}

// StopLoaded unloads the current-session launchd job only when it belongs to the
// specified daemon PID/configPath (including legacy KeepAlive restarts or pre-shutdown confirmation).
func StopLoaded(targetPID int, configPath, defaultConfigPath string, preConfirmed bool) error {
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	out, err := exec.Command("launchctl", "print", domain+"/"+ServiceLabel).CombinedOutput()
	if err != nil {
		if isLaunchdNotLoaded(out) {
			return nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && (exitErr.ExitCode() == 113 || exitErr.ExitCode() == 3) {
			return nil
		}
		return fmt.Errorf("check launchd job status: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if !launchdJobMatchesTarget(string(out), targetPID, configPath, defaultConfigPath, preConfirmed) {
		return nil
	}
	bootOut, bootErr := exec.Command("launchctl", "bootout", domain+"/"+ServiceLabel).CombinedOutput()
	if bootErr == nil || isLaunchdNotLoaded(bootOut) {
		return nil
	}
	p, pErr := plistPath()
	if pErr == nil {
		if unloadOut, unloadErr := exec.Command("launchctl", "unload", p).CombinedOutput(); unloadErr == nil || isLaunchdNotLoaded(unloadOut) {
			return nil
		}
	}
	return fmt.Errorf("stop launchd job: %w (%s)", bootErr, strings.TrimSpace(string(bootOut)))
}

// Uninstall unloads and removes the macOS LaunchAgent plist.
func Uninstall() error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	bootOut, bootErr := exec.Command("launchctl", "bootout", domain+"/"+ServiceLabel).CombinedOutput()
	if bootErr != nil && !isLaunchdNotLoaded(bootOut) {
		unloadOut, unloadErr := exec.Command("launchctl", "unload", "-w", p).CombinedOutput()
		if unloadErr != nil && !isLaunchdNotLoaded(unloadOut) {
			// Verify whether the job is actually absent before failing.
			loaded, checkErr := isLaunchdJobLoaded(domain)
			if checkErr != nil || loaded {
				return fmt.Errorf("unload launchd agent failed (bootout: %v [%s]; unload: %w [%s])",
					bootErr, strings.TrimSpace(string(bootOut)), unloadErr, strings.TrimSpace(string(unloadOut)))
			}
		}
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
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
	if _, err := os.Stat(p); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "not installed", nil
		}
		return "", fmt.Errorf("stat launchd plist %s: %w", p, err)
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
