package service

import (
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type launchctlJobInfo struct {
	pid             int
	args            []string
	hasArgs         bool
	hasEnvCfg       bool
	envCfg          string
	inheritedEnvCfg string
}

func parseLaunchctlPrint(printOut string) launchctlJobInfo {
	var info launchctlJobInfo
	inArgs := false
	inEnv := false
	inInheritedEnv := false
	for _, rawLine := range strings.Split(printOut, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if inArgs {
			if line == "}" || strings.HasPrefix(line, "}") {
				inArgs = false
				continue
			}
			val := trimOptionalQuotes(line)
			if val != "" {
				info.args = append(info.args, val)
			}
			continue
		}
		if inEnv || inInheritedEnv {
			if line == "}" || strings.HasPrefix(line, "}") {
				inEnv = false
				inInheritedEnv = false
				continue
			}
			if key, val, ok := strings.Cut(line, "=>"); ok {
				if trimOptionalQuotes(strings.TrimSpace(key)) == "REPOKEEP_CONFIG" {
					cfg := strings.TrimSpace(trimOptionalQuotes(strings.TrimSpace(val)))
					if inEnv {
						info.hasEnvCfg = true
						info.envCfg = cfg
					} else {
						info.inheritedEnvCfg = cfg
					}
				}
			}
			continue
		}
		if line == "arguments = {" {
			inArgs = true
			info.hasArgs = true
			continue
		}
		if line == "environment = {" {
			inEnv = true
			continue
		}
		if line == "inherited environment = {" {
			inInheritedEnv = true
			continue
		}
		if strings.HasPrefix(line, "pid = ") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "pid = "))
			if n, err := strconv.Atoi(val); err == nil {
				info.pid = n
			}
		}
	}
	return info
}

func trimOptionalQuotes(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func extractConfigArg(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--config" && i+1 < len(args) {
			return args[i+1], true
		}
		if strings.HasPrefix(arg, "--config=") {
			return strings.TrimPrefix(arg, "--config="), true
		}
	}
	return "", false
}

func sameConfigPath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca := filepath.ToSlash(filepath.Clean(a))
	cb := filepath.ToSlash(filepath.Clean(b))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func launchdJobMatchesTarget(printOut string, targetPID int, configPath, defaultConfigPath string, preConfirmed bool) bool {
	info := parseLaunchctlPrint(printOut)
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
	if info.inheritedEnvCfg != "" {
		return sameConfigPath(info.inheritedEnvCfg, configPath)
	}
	if info.hasArgs && len(info.args) > 0 {
		return sameConfigPath(defaultConfigPath, configPath)
	}
	return preConfirmed
}
