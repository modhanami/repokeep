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
		{Name: "sync_mode", Type: "string", Description: "Sync direction: two_way, pull_only, or push_only", RepoScoped: true},
		{Name: "commit_message_template", Type: "string", Description: "Commit subject template (placeholders: {{host}}, {{repo}}, {{branch}}, {{count}}, {{files}}, {{summary}}, {{date}}, {{time}}, {{timestamp}})", RepoScoped: true},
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
		{Name: "sync_mode", Type: "string", Description: "Per-repo sync direction: two_way, pull_only, or push_only", RepoScoped: true},
		{Name: "commit_message_template", Type: "string", Description: "Per-repo commit subject template override", RepoScoped: true},
		{Name: "pre_commit_hook", Type: "string", Description: "Optional shell command run in repo before staging/committing", RepoScoped: true},
		{Name: "post_pull_hook", Type: "string", Description: "Optional shell command run in repo after pulling remote commits", RepoScoped: true},
		{Name: "auto_lfs", Type: "bool", Description: "Enable or disable automatic .gitattributes LFS tracking", RepoScoped: true},
		{Name: "extra_ignore_globs", Type: "list", Description: "Additional ignore globs merged with global ignore_globs", RepoScoped: true},
	}
}

// GetValue reads a global or repo-scoped key. The bool indicates whether a repo
// override is explicitly set in global config.toml (always true for global keys and core repo fields).
func GetValue(cfg Config, repoTarget, key string) (any, bool, error) {
	val, src, err := GetValueWithSource(cfg, repoTarget, key)
	if err != nil {
		return nil, false, err
	}
	return val, src == "global" || src == "repo", nil
}

// GetValueWithSource reads a global or repo-scoped key (including any repo-local .repokeep.toml)
// and returns the source label: "global", "repo", ".repokeep.toml", or "inherited".
func GetValueWithSource(cfg Config, repoTarget, key string) (any, string, error) {
	k := strings.ToLower(strings.TrimSpace(key))
	if strings.TrimSpace(repoTarget) == "" {
		switch k {
		case "debounce_sec":
			return cfg.DebounceSec, "global", nil
		case "max_wait_sec":
			return cfg.MaxWaitSec, "global", nil
		case "min_push_interval_sec":
			return cfg.MinPushIntervalSec, "global", nil
		case "pull_interval_sec":
			return cfg.PullIntervalSec, "global", nil
		case "lfs_threshold_mb":
			return cfg.LFSThresholdMB, "global", nil
		case "max_file_mb":
			return cfg.MaxFileMB, "global", nil
		case "oversized_policy":
			return cfg.OversizedPolicy, "global", nil
		case "sync_mode":
			return cfg.SyncMode, "global", nil
		case "commit_message_template":
			return cfg.CommitMessageTemplate, "global", nil
		case "lfs_extensions":
			return append([]string(nil), cfg.LFSExtensions...), "global", nil
		case "ignore_globs":
			return append([]string(nil), cfg.IgnoreGlobs...), "global", nil
		default:
			return nil, "", fmt.Errorf("unknown global config key %q", key)
		}
	}

	_, repo, err := cfg.FindRepo(repoTarget)
	if err != nil {
		return nil, "", err
	}
	eff, autoLFS, local, hasLocal, err := cfg.resolveEffectiveWithLocal(*repo)
	if err != nil {
		return nil, "", err
	}

	pickSrc := func(repoSet, localSet bool) string {
		if repoSet {
			return "repo"
		}
		if localSet {
			return RepoConfigFileName
		}
		return "inherited"
	}

	switch k {
	case "name":
		if repo.Name != "" {
			return repo.Name, "repo", nil
		}
		return "", "inherited", nil
	case "path":
		return repo.Path, "repo", nil
	case "branch":
		return repo.Branch, "repo", nil
	case "remote":
		return repo.Remote, "repo", nil
	case "paused":
		return repo.Paused, "repo", nil
	case "debounce_sec":
		return eff.DebounceSec, pickSrc(repo.DebounceSec != nil, hasLocal && local.DebounceSec != nil), nil
	case "max_wait_sec":
		return eff.MaxWaitSec, pickSrc(repo.MaxWaitSec != nil, hasLocal && local.MaxWaitSec != nil), nil
	case "min_push_interval_sec":
		return eff.MinPushIntervalSec, pickSrc(repo.MinPushIntervalSec != nil, hasLocal && local.MinPushIntervalSec != nil), nil
	case "pull_interval_sec":
		return eff.PullIntervalSec, pickSrc(repo.PullIntervalSec != nil, hasLocal && local.PullIntervalSec != nil), nil
	case "lfs_threshold_mb":
		return eff.LFSThresholdMB, pickSrc(repo.LFSThresholdMB != nil, hasLocal && local.LFSThresholdMB != nil), nil
	case "max_file_mb":
		return eff.MaxFileMB, pickSrc(repo.MaxFileMB != nil, hasLocal && local.MaxFileMB != nil), nil
	case "oversized_policy":
		return eff.OversizedPolicy, pickSrc(strings.TrimSpace(repo.OversizedPolicy) != "", hasLocal && strings.TrimSpace(local.OversizedPolicy) != ""), nil
	case "sync_mode":
		return eff.SyncMode, pickSrc(strings.TrimSpace(repo.SyncMode) != "", hasLocal && strings.TrimSpace(local.SyncMode) != ""), nil
	case "commit_message_template":
		return eff.CommitMessageTemplate, pickSrc(strings.TrimSpace(repo.CommitMessageTemplate) != "", hasLocal && strings.TrimSpace(local.CommitMessageTemplate) != ""), nil
	case "pre_commit_hook":
		return repo.PreCommitHook, pickSrc(strings.TrimSpace(repo.PreCommitHook) != "", false), nil
	case "post_pull_hook":
		return repo.PostPullHook, pickSrc(strings.TrimSpace(repo.PostPullHook) != "", false), nil
	case "auto_lfs":
		return autoLFS, pickSrc(repo.AutoLFS != nil, hasLocal && local.AutoLFS != nil), nil
	case "extra_ignore_globs":
		merged := mergeUniqueStrings(local.ExtraIgnoreGlobs, repo.ExtraIgnoreGlobs)
		return merged, pickSrc(len(repo.ExtraIgnoreGlobs) > 0, hasLocal && len(local.ExtraIgnoreGlobs) > 0), nil
	default:
		return nil, "", fmt.Errorf("unknown repo config key %q", key)
	}
}

// SetValue updates a single global or repo-scoped key and validates the resulting Config.
func SetValue(cfg *Config, repoTarget, key, rawVal string) error {
	return SetValues(cfg, repoTarget, [][2]string{{key, rawVal}})
}

// SetValues applies multiple key/value updates atomically and validates the resulting Config.
func SetValues(cfg *Config, repoTarget string, pairs [][2]string) error {
	if len(pairs) == 0 {
		return fmt.Errorf("at least one key=value pair is required")
	}
	copyCfg := cloneConfig(*cfg)

	repoIdx := -1
	if strings.TrimSpace(repoTarget) != "" {
		idx, _, err := copyCfg.FindRepo(repoTarget)
		if err != nil {
			return err
		}
		repoIdx = idx
	}

	for _, pair := range pairs {
		if err := applyValue(&copyCfg, repoIdx, pair[0], pair[1]); err != nil {
			return err
		}
	}

	if err := Validate(&copyCfg); err != nil {
		return err
	}
	if err := validateAffectedEffective(&copyCfg, repoIdx); err != nil {
		return err
	}
	*cfg = copyCfg
	return nil
}

func applyValue(copyCfg *Config, repoIdx int, key, rawVal string) error {
	k := strings.ToLower(strings.TrimSpace(key))
	val := strings.TrimSpace(rawVal)

	if repoIdx < 0 {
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
		case "sync_mode":
			copyCfg.SyncMode = strings.ToLower(val)
		case "commit_message_template":
			copyCfg.CommitMessageTemplate = val
		case "lfs_extensions":
			exts, err := normalizeLFSExtensionList(splitCSVList(val))
			if err != nil {
				return err
			}
			copyCfg.LFSExtensions = exts
		case "ignore_globs":
			copyCfg.IgnoreGlobs = splitCSVList(val)
		default:
			return fmt.Errorf("unknown global config key %q", key)
		}
		return nil
	}

	repo := &copyCfg.Repos[repoIdx]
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
	case "sync_mode":
		repo.SyncMode = strings.ToLower(val)
	case "commit_message_template":
		repo.CommitMessageTemplate = val
	case "pre_commit_hook":
		repo.PreCommitHook = val
	case "post_pull_hook":
		repo.PostPullHook = val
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
	if k == "lfs_extensions" {
		norm, err := normalizeLFSExtension(item)
		if err != nil {
			return false, err
		}
		item = norm
		for _, existing := range *listPtr {
			if normExisting, err := normalizeLFSExtension(existing); err == nil && normExisting == item {
				return false, nil
			}
		}
	} else {
		for _, existing := range *listPtr {
			if existing == item {
				return false, nil
			}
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
	if k == "lfs_extensions" {
		norm, err := normalizeLFSExtension(item)
		if err != nil {
			return false, err
		}
		item = norm
		for i, existing := range *listPtr {
			if normExisting, err := normalizeLFSExtension(existing); err == nil && normExisting == item {
				*listPtr = append((*listPtr)[:i], (*listPtr)[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	}
	for i, existing := range *listPtr {
		if existing == item {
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
	repoIdx := -1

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
			case "sync_mode":
				copyCfg.SyncMode = def.SyncMode
			case "commit_message_template":
				copyCfg.CommitMessageTemplate = def.CommitMessageTemplate
			case "lfs_extensions":
				copyCfg.LFSExtensions = def.LFSExtensions
			case "ignore_globs":
				copyCfg.IgnoreGlobs = def.IgnoreGlobs
			default:
				return fmt.Errorf("unknown global config key %q", key)
			}
		}
	} else {
		idx, repo, err := copyCfg.FindRepo(repoTarget)
		if err != nil {
			return err
		}
		repoIdx = idx
		if k == "" {
			repo.DebounceSec = nil
			repo.MaxWaitSec = nil
			repo.MinPushIntervalSec = nil
			repo.PullIntervalSec = nil
			repo.LFSThresholdMB = nil
			repo.MaxFileMB = nil
			repo.OversizedPolicy = ""
			repo.SyncMode = ""
			repo.CommitMessageTemplate = ""
			repo.PreCommitHook = ""
			repo.PostPullHook = ""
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
			case "sync_mode":
				repo.SyncMode = ""
			case "commit_message_template":
				repo.CommitMessageTemplate = ""
			case "pre_commit_hook":
				repo.PreCommitHook = ""
			case "post_pull_hook":
				repo.PostPullHook = ""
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
	if err := validateAffectedEffective(&copyCfg, repoIdx); err != nil {
		return err
	}
	*cfg = copyCfg
	return nil
}

func validateAffectedEffective(c *Config, repoIdx int) error {
	if repoIdx >= 0 {
		r := c.Repos[repoIdx]
		if _, _, _, err := c.ResolveEffective(r); err != nil {
			return fmt.Errorf("repos[%d] (%s): %w", repoIdx, r.DisplayName(), err)
		}
		return nil
	}
	for i, r := range c.Repos {
		if _, _, _, err := c.ResolveEffective(r); err != nil {
			return fmt.Errorf("repos[%d] (%s): %w", i, r.DisplayName(), err)
		}
	}
	return nil
}

func normalizeLFSExtension(raw string) (string, error) {
	ext := strings.ToLower(strings.TrimSpace(raw))
	if ext == "" || ext == "." {
		return "", fmt.Errorf("invalid lfs extension %q", raw)
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	if ext == "." {
		return "", fmt.Errorf("invalid lfs extension %q", raw)
	}
	return ext, nil
}

func normalizeLFSExtensionList(items []string) ([]string, error) {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, raw := range items {
		ext, err := normalizeLFSExtension(raw)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[ext]; ok {
			continue
		}
		seen[ext] = struct{}{}
		out = append(out, ext)
	}
	return out, nil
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

func cloneStringSlice(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func cloneConfig(c Config) Config {
	out := c
	out.LFSExtensions = cloneStringSlice(c.LFSExtensions)
	out.IgnoreGlobs = cloneStringSlice(c.IgnoreGlobs)
	if c.Repos != nil {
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
			rCopy.ExtraIgnoreGlobs = cloneStringSlice(r.ExtraIgnoreGlobs)
			out.Repos[i] = rCopy
		}
	}
	return out
}
