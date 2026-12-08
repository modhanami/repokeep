package config

import (
	"fmt"
	"strconv"
	"strings"
)

// KeySpec describes a configurable key exposed through `repokeep config`.
type KeySpec struct {
	Name        string
	Type        string // "int", "string", "bool", "list"
	Description string
	RepoScoped  bool
}

// GlobalKeys returns metadata for all global config keys.
func GlobalKeys() []KeySpec {
	return []KeySpec{
		{Name: "debounce_sec", Type: "int", Description: "Quiet window after file edits before syncing (>= 3)", RepoScoped: true},
		{Name: "max_wait_sec", Type: "int", Description: "Max wait during continuous edits (>= debounce_sec)", RepoScoped: true},
		{Name: "min_push_interval_sec", Type: "int", Description: "Minimum cooldown between sync runs (>= 10)", RepoScoped: true},
		{Name: "pull_interval_sec", Type: "int", Description: "Periodic remote pull interval (>= 30)", RepoScoped: true},
		{Name: "lfs_threshold_mb", Type: "int", Description: "Auto-LFS threshold for non-binary files (>= 1)", RepoScoped: true},
		{Name: "max_file_mb", Type: "int", Description: "Hard size cap before oversized policy applies (>= lfs_threshold_mb)", RepoScoped: true},
		{Name: "oversized_policy", Type: "string", Description: "Oversized file policy: block or skip", RepoScoped: true},
		{Name: "lfs_extensions", Type: "list", Description: "File extensions always tracked by Git LFS"},
		{Name: "ignore_globs", Type: "list", Description: "Filename globs excluded from watching and staging"},
	}
}

// RepoKeys returns metadata for all per-repo config keys.
func RepoKeys() []KeySpec {
	return []KeySpec{
		{Name: "name", Type: "string", Description: "Short alias for CLI and tray display", RepoScoped: true},
		{Name: "branch", Type: "string", Description: "Pinned branch to sync", RepoScoped: true},
		{Name: "remote", Type: "string", Description: "Git remote name", RepoScoped: true},
		{Name: "paused", Type: "bool", Description: "Whether syncing is paused for this repo", RepoScoped: true},
		{Name: "debounce_sec", Type: "int", Description: "Per-repo debounce override (>= 3)", RepoScoped: true},
		{Name: "max_wait_sec", Type: "int", Description: "Per-repo max wait override", RepoScoped: true},
		{Name: "min_push_interval_sec", Type: "int", Description: "Per-repo min push interval override (>= 10)", RepoScoped: true},
		{Name: "pull_interval_sec", Type: "int", Description: "Per-repo pull interval override (>= 30)", RepoScoped: true},
		{Name: "lfs_threshold_mb", Type: "int", Description: "Per-repo LFS threshold override (>= 1)", RepoScoped: true},
		{Name: "max_file_mb", Type: "int", Description: "Per-repo max file size override", RepoScoped: true},
		{Name: "oversized_policy", Type: "string", Description: "Per-repo oversized policy: block or skip", RepoScoped: true},
		{Name: "auto_lfs", Type: "bool", Description: "Enable or disable automatic .gitattributes LFS tracking", RepoScoped: true},
		{Name: "extra_ignore_globs", Type: "list", Description: "Additional ignore globs merged with global ignore_globs", RepoScoped: true},
	}
}

// GetValue reads a global or repo-scoped key. The bool indicates whether a repo
// override is explicitly set (always true for global keys and core repo fields).
func GetValue(cfg Config, repoTarget, key string) (any, bool, error) {
	k := strings.ToLower(strings.TrimSpace(key))
	if strings.TrimSpace(repoTarget) == "" {
		switch k {
		case "debounce_sec":
			return cfg.DebounceSec, true, nil
		case "max_wait_sec":
			return cfg.MaxWaitSec, true, nil
		case "min_push_interval_sec":
			return cfg.MinPushIntervalSec, true, nil
		case "pull_interval_sec":
			return cfg.PullIntervalSec, true, nil
		case "lfs_threshold_mb":
			return cfg.LFSThresholdMB, true, nil
		case "max_file_mb":
			return cfg.MaxFileMB, true, nil
		case "oversized_policy":
			return cfg.OversizedPolicy, true, nil
		case "lfs_extensions":
			return append([]string(nil), cfg.LFSExtensions...), true, nil
		case "ignore_globs":
			return append([]string(nil), cfg.IgnoreGlobs...), true, nil
		default:
			return nil, false, fmt.Errorf("unknown global config key %q", key)
		}
	}

	_, repo, err := cfg.FindRepo(repoTarget)
	if err != nil {
		return nil, false, err
	}
	eff := cfg.EffectiveFor(*repo)
	switch k {
	case "name":
		return repo.Name, repo.Name != "", nil
	case "path":
		return repo.Path, true, nil
	case "branch":
		return repo.Branch, true, nil
	case "remote":
		return repo.Remote, true, nil
	case "paused":
		return repo.Paused, true, nil
	case "debounce_sec":
		return eff.DebounceSec, repo.DebounceSec != nil, nil
	case "max_wait_sec":
		return eff.MaxWaitSec, repo.MaxWaitSec != nil, nil
	case "min_push_interval_sec":
		return eff.MinPushIntervalSec, repo.MinPushIntervalSec != nil, nil
	case "pull_interval_sec":
		return eff.PullIntervalSec, repo.PullIntervalSec != nil, nil
	case "lfs_threshold_mb":
		return eff.LFSThresholdMB, repo.LFSThresholdMB != nil, nil
	case "max_file_mb":
		return eff.MaxFileMB, repo.MaxFileMB != nil, nil
	case "oversized_policy":
		return eff.OversizedPolicy, strings.TrimSpace(repo.OversizedPolicy) != "", nil
	case "auto_lfs":
		return repo.AutoLFSEnabled(), repo.AutoLFS != nil, nil
	case "extra_ignore_globs":
		return append([]string(nil), repo.ExtraIgnoreGlobs...), len(repo.ExtraIgnoreGlobs) > 0, nil
	default:
		return nil, false, fmt.Errorf("unknown repo config key %q", key)
	}
}

// SetValue updates a global or repo-scoped key and validates the resulting Config.
func SetValue(cfg *Config, repoTarget, key, rawVal string) error {
	copyCfg := cloneConfig(*cfg)
	k := strings.ToLower(strings.TrimSpace(key))
	val := strings.TrimSpace(rawVal)

	if strings.TrimSpace(repoTarget) == "" {
		switch k {
		case "debounce_sec":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			copyCfg.DebounceSec = v
		case "max_wait_sec":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			copyCfg.MaxWaitSec = v
		case "min_push_interval_sec":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			copyCfg.MinPushIntervalSec = v
		case "pull_interval_sec":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			copyCfg.PullIntervalSec = v
		case "lfs_threshold_mb":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			copyCfg.LFSThresholdMB = v
		case "max_file_mb":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			copyCfg.MaxFileMB = v
		case "oversized_policy":
			copyCfg.OversizedPolicy = strings.ToLower(val)
		case "lfs_extensions":
			copyCfg.LFSExtensions = splitCSVList(val)
		case "ignore_globs":
			copyCfg.IgnoreGlobs = splitCSVList(val)
		default:
			return fmt.Errorf("unknown global config key %q", key)
		}
	} else {
		_, repo, err := copyCfg.FindRepo(repoTarget)
		if err != nil {
			return err
		}
		switch k {
		case "name":
			repo.Name = val
		case "branch":
			if val == "" {
				return fmt.Errorf("branch must not be empty")
			}
			repo.Branch = val
		case "remote":
			if val == "" {
				return fmt.Errorf("remote must not be empty")
			}
			repo.Remote = val
		case "paused":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("invalid bool for %s: %q", k, rawVal)
			}
			repo.Paused = b
		case "debounce_sec":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			repo.DebounceSec = &v
		case "max_wait_sec":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			repo.MaxWaitSec = &v
		case "min_push_interval_sec":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			repo.MinPushIntervalSec = &v
		case "pull_interval_sec":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			repo.PullIntervalSec = &v
		case "lfs_threshold_mb":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			repo.LFSThresholdMB = &v
		case "max_file_mb":
			v, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("invalid int for %s: %q", k, rawVal)
			}
			repo.MaxFileMB = &v
		case "oversized_policy":
			repo.OversizedPolicy = strings.ToLower(val)
		case "auto_lfs":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("invalid bool for %s: %q", k, rawVal)
			}
			repo.AutoLFS = &b
		case "extra_ignore_globs":
			repo.ExtraIgnoreGlobs = splitCSVList(val)
		default:
			return fmt.Errorf("unknown repo config key %q", key)
		}
	}

	if err := Validate(&copyCfg); err != nil {
		return err
	}
	*cfg = copyCfg
	return nil
}

// ListAdd appends item to a list config key if not already present.
func ListAdd(cfg *Config, repoTarget, key, item string) (bool, error) {
	item = strings.TrimSpace(item)
	if item == "" {
		return false, fmt.Errorf("item must not be empty")
	}
	k := strings.ToLower(strings.TrimSpace(key))
	listPtr, err := resolveListKey(cfg, repoTarget, k)
	if err != nil {
		return false, err
	}
	if k == "lfs_extensions" && !strings.HasPrefix(item, ".") {
		item = "." + strings.ToLower(item)
	}
	for _, existing := range *listPtr {
		if strings.EqualFold(existing, item) {
			return false, nil
		}
	}
	*listPtr = append(*listPtr, item)
	return true, nil
}

// ListRemove deletes item from a list config key if present.
func ListRemove(cfg *Config, repoTarget, key, item string) (bool, error) {
	item = strings.TrimSpace(item)
	if item == "" {
		return false, fmt.Errorf("item must not be empty")
	}
	k := strings.ToLower(strings.TrimSpace(key))
	listPtr, err := resolveListKey(cfg, repoTarget, k)
	if err != nil {
		return false, err
	}
	if k == "lfs_extensions" && !strings.HasPrefix(item, ".") {
		item = "." + strings.ToLower(item)
	}
	for i, existing := range *listPtr {
		if strings.EqualFold(existing, item) {
			*listPtr = append((*listPtr)[:i], (*listPtr)[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

// ResetValue restores defaults for a single key or all keys (when key is empty).
func ResetValue(cfg *Config, repoTarget, key string) error {
	copyCfg := cloneConfig(*cfg)
	k := strings.ToLower(strings.TrimSpace(key))
	def := DefaultConfig()

	if strings.TrimSpace(repoTarget) == "" {
		if k == "" {
			def.Repos = copyCfg.Repos
			copyCfg = def
		} else {
			switch k {
			case "debounce_sec":
				copyCfg.DebounceSec = def.DebounceSec
			case "max_wait_sec":
				copyCfg.MaxWaitSec = def.MaxWaitSec
			case "min_push_interval_sec":
				copyCfg.MinPushIntervalSec = def.MinPushIntervalSec
			case "pull_interval_sec":
				copyCfg.PullIntervalSec = def.PullIntervalSec
			case "lfs_threshold_mb":
				copyCfg.LFSThresholdMB = def.LFSThresholdMB
			case "max_file_mb":
				copyCfg.MaxFileMB = def.MaxFileMB
			case "oversized_policy":
				copyCfg.OversizedPolicy = def.OversizedPolicy
			case "lfs_extensions":
				copyCfg.LFSExtensions = def.LFSExtensions
			case "ignore_globs":
				copyCfg.IgnoreGlobs = def.IgnoreGlobs
			default:
				return fmt.Errorf("unknown global config key %q", key)
			}
		}
	} else {
		_, repo, err := copyCfg.FindRepo(repoTarget)
		if err != nil {
			return err
		}
		if k == "" {
			repo.DebounceSec = nil
			repo.MaxWaitSec = nil
			repo.MinPushIntervalSec = nil
			repo.PullIntervalSec = nil
			repo.LFSThresholdMB = nil
			repo.MaxFileMB = nil
			repo.OversizedPolicy = ""
			repo.AutoLFS = nil
			repo.ExtraIgnoreGlobs = nil
		} else {
			switch k {
			case "name":
				repo.Name = ""
			case "debounce_sec":
				repo.DebounceSec = nil
			case "max_wait_sec":
				repo.MaxWaitSec = nil
			case "min_push_interval_sec":
				repo.MinPushIntervalSec = nil
			case "pull_interval_sec":
				repo.PullIntervalSec = nil
			case "lfs_threshold_mb":
				repo.LFSThresholdMB = nil
			case "max_file_mb":
				repo.MaxFileMB = nil
			case "oversized_policy":
				repo.OversizedPolicy = ""
			case "auto_lfs":
				repo.AutoLFS = nil
			case "extra_ignore_globs":
				repo.ExtraIgnoreGlobs = nil
			default:
				return fmt.Errorf("cannot reset repo key %q", key)
			}
		}
	}

	if err := Validate(&copyCfg); err != nil {
		return err
	}
	*cfg = copyCfg
	return nil
}

func resolveListKey(cfg *Config, repoTarget, key string) (*[]string, error) {
	if strings.TrimSpace(repoTarget) == "" {
		switch key {
		case "lfs_extensions":
			return &cfg.LFSExtensions, nil
		case "ignore_globs":
			return &cfg.IgnoreGlobs, nil
		default:
			return nil, fmt.Errorf("%q is not a global list key (expected lfs_extensions or ignore_globs)", key)
		}
	}
	_, repo, err := cfg.FindRepo(repoTarget)
	if err != nil {
		return nil, err
	}
	switch key {
	case "extra_ignore_globs", "ignore_globs":
		return &repo.ExtraIgnoreGlobs, nil
	default:
		return nil, fmt.Errorf("%q is not a repo list key (expected extra_ignore_globs)", key)
	}
}

func splitCSVList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func cloneConfig(c Config) Config {
	out := c
	out.LFSExtensions = append([]string(nil), c.LFSExtensions...)
	out.IgnoreGlobs = append([]string(nil), c.IgnoreGlobs...)
	if len(c.Repos) > 0 {
		out.Repos = make([]RepoConfig, len(c.Repos))
		for i, r := range c.Repos {
			rCopy := r
			if r.DebounceSec != nil {
				v := *r.DebounceSec
				rCopy.DebounceSec = &v
			}
			if r.MaxWaitSec != nil {
				v := *r.MaxWaitSec
				rCopy.MaxWaitSec = &v
			}
			if r.MinPushIntervalSec != nil {
				v := *r.MinPushIntervalSec
				rCopy.MinPushIntervalSec = &v
			}
			if r.PullIntervalSec != nil {
				v := *r.PullIntervalSec
				rCopy.PullIntervalSec = &v
			}
			if r.LFSThresholdMB != nil {
				v := *r.LFSThresholdMB
				rCopy.LFSThresholdMB = &v
			}
			if r.MaxFileMB != nil {
				v := *r.MaxFileMB
				rCopy.MaxFileMB = &v
			}
			if r.AutoLFS != nil {
				v := *r.AutoLFS
				rCopy.AutoLFS = &v
			}
			rCopy.ExtraIgnoreGlobs = append([]string(nil), r.ExtraIgnoreGlobs...)
			out.Repos[i] = rCopy
		}
	}
	return out
}
