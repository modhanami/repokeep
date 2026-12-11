package service

import (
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
		quotedCfg, err := quoteSystemdArg(configPath)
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
	hasEnvCfg   bool
	envCfg      string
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
		case "ExecStart":
			if args, ok := parseSystemdExecStartArgv(val); ok {
				info.hasArgs = true
				info.args = args
			}
		case "Environment":
			for _, tok := range splitSystemdFields(val) {
				ek, ev, hasEq := strings.Cut(tok, "=")
				if hasEq && ek == "REPOKEEP_CONFIG" {
					info.hasEnvCfg = true
					info.envCfg = strings.TrimSpace(ev)
				}
			}
		}
	}
	return info
}

func parseSystemdExecStartArgv(val string) ([]string, bool) {
	const marker = "argv[]="
	idx := strings.Index(val, marker)
	if idx < 0 {
		return nil, false
	}
	rest := val[idx+len(marker):]
	if end := strings.Index(rest, " ; "); end >= 0 {
		rest = rest[:end]
	} else if end := strings.Index(rest, " }"); end >= 0 {
		rest = rest[:end]
	}
	args := splitSystemdFields(strings.TrimSpace(rest))
	if len(args) == 0 {
		return nil, false
	}
	return args, true
}

func splitSystemdFields(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	hasToken := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			hasToken = true
		case ch == '"':
			inQuote = !inQuote
			hasToken = true
		case (ch == ' ' || ch == '\t') && !inQuote:
			if hasToken {
				out = append(out, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	if hasToken {
		out = append(out, cur.String())
	}
	return out
}

func systemdJobMatchesTarget(showOut string, targetPID int, configPath, defaultConfigPath string, preConfirmed bool) bool {
	info := parseSystemdShow(showOut)
	if targetPID > 0 && info.pid == targetPID {
		return true
	}
	if info.hasArgs && len(info.args) > 0 {
		if jobCfg, ok := extractConfigArg(info.args); ok {
			return sameConfigPath(jobCfg, configPath)
		}
	}
	if info.hasEnvCfg {
		if info.envCfg != "" {
			return sameConfigPath(info.envCfg, configPath)
		}
		return sameConfigPath(defaultConfigPath, configPath)
	}
	if info.hasArgs && len(info.args) > 0 {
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
