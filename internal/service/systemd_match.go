package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func quoteSystemdArg(s string) (string, error) {
	if strings.ContainsAny(s, "\r\n") {
		return "", errors.New("systemd argument must not contain newlines")
	}
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`%`, `%%`,
	)
	return `"` + replacer.Replace(s) + `"`, nil
}

func quoteSystemdExecArg(s string) (string, error) {
	if strings.ContainsAny(s, "\r\n") {
		return "", errors.New("systemd argument must not contain newlines")
	}
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`%`, `%%`,
		`$`, `$$`,
	)
	return `"` + replacer.Replace(s) + `"`, nil
}

func buildLinuxServicePATH(currentPath, homeDir string) string {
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
	for _, p := range strings.Split(currentPath, ":") {
		add(p)
	}
	if strings.TrimSpace(homeDir) != "" {
		add(filepath.Join(homeDir, ".local", "bin"))
	}
	for _, p := range []string{"/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		add(p)
	}
	return strings.Join(parts, ":")
}

func renderSystemdUnit(binaryPath, configPath, envPath string) (string, error) {
	if strings.TrimSpace(binaryPath) == "" {
		return "", errors.New("binary path is empty")
	}
	quotedBin, err := quoteSystemdArg(binaryPath)
	if err != nil {
		return "", fmt.Errorf("quote binary path: %w", err)
	}
	execStart := quotedBin + " daemon"
	if strings.TrimSpace(configPath) != "" {
		quotedCfg, err := quoteSystemdExecArg(configPath)
		if err != nil {
			return "", fmt.Errorf("quote config path: %w", err)
		}
		execStart += " --config " + quotedCfg
	}
	quotedEnv, err := quoteSystemdArg("PATH=" + envPath)
	if err != nil {
		return "", fmt.Errorf("quote PATH environment: %w", err)
	}

	return fmt.Sprintf(`[Unit]
Description=repokeep Git + Git LFS background sync daemon
After=network-online.target

[Service]
Type=simple
ExecStart=%s
Environment=%s
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`, execStart, quotedEnv), nil
}

type systemdJobInfo struct {
	pid         int
	loadState   string
	activeState string
	args        []string
	hasArgs     bool
	env         []string
	hasEnv      bool
}

func parseSystemdShow(showOut string) systemdJobInfo {
	var info systemdJobInfo
	for _, rawLine := range strings.Split(showOut, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "MainPID":
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
				info.pid = n
			}
		case "LoadState":
			info.loadState = strings.TrimSpace(val)
		case "ActiveState":
			info.activeState = strings.TrimSpace(val)
		}
	}
	return info
}

func parseBusctlObjectPath(raw []byte) (string, error) {
	var payload struct {
		Data []string `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	if len(payload.Data) == 0 || strings.TrimSpace(payload.Data[0]) == "" {
		return "", errors.New("empty busctl object path")
	}
	return payload.Data[0], nil
}

func parseBusctlExecStartArgv(raw []byte) ([]string, error) {
	var payload struct {
		Data [][]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("unmarshal ExecStart JSON: %w", err)
	}
	if len(payload.Data) == 0 {
		return nil, errors.New("empty ExecStart data")
	}
	last := payload.Data[len(payload.Data)-1]
	if len(last) < 2 {
		return nil, errors.New("missing argv tuple element in ExecStart")
	}
	var argv []string
	if err := json.Unmarshal(last[1], &argv); err != nil {
		return nil, fmt.Errorf("unmarshal ExecStart argv: %w", err)
	}
	if len(argv) == 0 {
		return nil, errors.New("empty ExecStart argv")
	}
	return argv, nil
}

func parseBusctlStringArray(raw []byte) ([]string, error) {
	var payload struct {
		Data []string `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("unmarshal string array JSON: %w", err)
	}
	return payload.Data, nil
}

func systemdJobMatchesTarget(info systemdJobInfo, targetPID int, configPath, defaultConfigPath string, preConfirmed bool) bool {
	if targetPID > 0 && info.pid == targetPID {
		return true
	}
	if info.hasArgs && len(info.args) > 0 {
		if jobCfg, ok := extractConfigArg(info.args); ok {
			return sameConfigPath(jobCfg, configPath)
		}
	}
	if info.hasEnv {
		for _, entry := range info.env {
			ek, ev, hasEq := strings.Cut(entry, "=")
			if hasEq && ek == "REPOKEEP_CONFIG" {
				ev = strings.TrimSpace(ev)
				if ev != "" {
					return sameConfigPath(ev, configPath)
				}
				return sameConfigPath(defaultConfigPath, configPath)
			}
		}
	}
	if info.hasArgs && len(info.args) > 0 && info.hasEnv {
		return sameConfigPath(defaultConfigPath, configPath)
	}
	return preConfirmed
}

func isSystemdNotLoaded(out []byte) bool {
	s := strings.ToLower(string(out))
	return strings.Contains(s, "not loaded") ||
		strings.Contains(s, "not-found") ||
		strings.Contains(s, "does not exist") ||
		strings.Contains(s, "no such file") ||
		strings.Contains(s, "unit "+SystemdUnitName+" could not be found")
}

func isSystemdBusUnavailable(out []byte) bool {
	s := strings.ToLower(string(out))
	return strings.Contains(s, "failed to connect to bus") ||
		strings.Contains(s, "system has not been booted with systemd") ||
		strings.Contains(s, "no medium found") ||
		strings.Contains(s, "cannot find user")
}

func userHomeDirBestEffort() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}
