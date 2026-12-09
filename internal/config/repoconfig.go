package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// RepoConfigFileName is the optional repo-local config filename committed inside a repository.
const RepoConfigFileName = ".repokeep.toml"

// RepoLocalConfig holds the safe subset of sync/LFS tuning overrides allowed inside a repo's .repokeep.toml.
// Machine-specific fields (path, name, paused, branch, remote) and shell hooks (pre_commit_hook, post_pull_hook)
// are intentionally excluded from repo-local files for safety and portability.
type RepoLocalConfig struct {
	DebounceSec           *int     `toml:"debounce_sec,omitempty" json:"debounce_sec,omitempty"`
	MaxWaitSec            *int     `toml:"max_wait_sec,omitempty" json:"max_wait_sec,omitempty"`
	MinPushIntervalSec    *int     `toml:"min_push_interval_sec,omitempty" json:"min_push_interval_sec,omitempty"`
	PullIntervalSec       *int     `toml:"pull_interval_sec,omitempty" json:"pull_interval_sec,omitempty"`
	LFSThresholdMB        *int     `toml:"lfs_threshold_mb,omitempty" json:"lfs_threshold_mb,omitempty"`
	MaxFileMB             *int     `toml:"max_file_mb,omitempty" json:"max_file_mb,omitempty"`
	OversizedPolicy       string   `toml:"oversized_policy,omitempty" json:"oversized_policy,omitempty"`
	SyncMode              string   `toml:"sync_mode,omitempty" json:"sync_mode,omitempty"`
	CommitMessageTemplate string   `toml:"commit_message_template,omitempty" json:"commit_message_template,omitempty"`
	AutoLFS               *bool    `toml:"auto_lfs,omitempty" json:"auto_lfs,omitempty"`
	ExtraIgnoreGlobs      []string `toml:"extra_ignore_globs,omitempty" json:"extra_ignore_globs,omitempty"`
}

// LoadRepoLocal reads and parses <repoDir>/.repokeep.toml if present.
// When the file does not exist, it returns (zero, false, nil).
func LoadRepoLocal(repoDir string) (RepoLocalConfig, bool, error) {
	if strings.TrimSpace(repoDir) == "" {
		return RepoLocalConfig{}, false, nil
	}
	p := filepath.Join(repoDir, RepoConfigFileName)
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RepoLocalConfig{}, false, nil
		}
		return RepoLocalConfig{}, false, fmt.Errorf("read %s: %w", p, err)
	}

	var local RepoLocalConfig
	md, err := toml.Decode(string(data), &local)
	if err != nil {
		return RepoLocalConfig{}, true, fmt.Errorf("parse %s: %w", RepoConfigFileName, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return RepoLocalConfig{}, true, fmt.Errorf("unsupported key(s) in %s: %s", RepoConfigFileName, strings.Join(keys, ", "))
	}
	if strings.TrimSpace(local.OversizedPolicy) != "" {
		local.OversizedPolicy = strings.ToLower(strings.TrimSpace(local.OversizedPolicy))
	}
	if strings.TrimSpace(local.SyncMode) != "" {
		local.SyncMode = strings.ToLower(strings.TrimSpace(local.SyncMode))
	}
	if strings.TrimSpace(local.CommitMessageTemplate) != "" {
		local.CommitMessageTemplate = strings.TrimSpace(local.CommitMessageTemplate)
	}
	return local, true, nil
}

// EffectiveForWithLocal merges configuration with precedence:
// global config.toml per-repo override > repo .repokeep.toml > global config.toml defaults.
// It returns the merged Config and the effective autoLFS setting.
func (c Config) EffectiveForWithLocal(repo RepoConfig, local *RepoLocalConfig) (Config, bool) {
	eff := c
	autoLFS := true
	var localGlobs []string

	if local != nil {
		if local.DebounceSec != nil {
			eff.DebounceSec = *local.DebounceSec
		}
		if local.MaxWaitSec != nil {
			eff.MaxWaitSec = *local.MaxWaitSec
		}
		if local.MinPushIntervalSec != nil {
			eff.MinPushIntervalSec = *local.MinPushIntervalSec
		}
		if local.PullIntervalSec != nil {
			eff.PullIntervalSec = *local.PullIntervalSec
		}
		if local.LFSThresholdMB != nil {
			eff.LFSThresholdMB = *local.LFSThresholdMB
		}
		if local.MaxFileMB != nil {
			eff.MaxFileMB = *local.MaxFileMB
		}
		if p := strings.TrimSpace(local.OversizedPolicy); p != "" {
			eff.OversizedPolicy = strings.ToLower(p)
		}
		if m := strings.TrimSpace(local.SyncMode); m != "" {
			eff.SyncMode = strings.ToLower(m)
		}
		if tpl := strings.TrimSpace(local.CommitMessageTemplate); tpl != "" {
			eff.CommitMessageTemplate = tpl
		}
		if local.AutoLFS != nil {
			autoLFS = *local.AutoLFS
		}
		localGlobs = local.ExtraIgnoreGlobs
	}

	if repo.DebounceSec != nil {
		eff.DebounceSec = *repo.DebounceSec
	}
	if repo.MaxWaitSec != nil {
		eff.MaxWaitSec = *repo.MaxWaitSec
	}
	if repo.MinPushIntervalSec != nil {
		eff.MinPushIntervalSec = *repo.MinPushIntervalSec
	}
	if repo.PullIntervalSec != nil {
		eff.PullIntervalSec = *repo.PullIntervalSec
	}
	if repo.LFSThresholdMB != nil {
		eff.LFSThresholdMB = *repo.LFSThresholdMB
	}
	if repo.MaxFileMB != nil {
		eff.MaxFileMB = *repo.MaxFileMB
	}
	if p := strings.TrimSpace(repo.OversizedPolicy); p != "" {
		eff.OversizedPolicy = strings.ToLower(p)
	}
	if m := strings.TrimSpace(repo.SyncMode); m != "" {
		eff.SyncMode = strings.ToLower(m)
	}
	if tpl := strings.TrimSpace(repo.CommitMessageTemplate); tpl != "" {
		eff.CommitMessageTemplate = tpl
	}
	if repo.AutoLFS != nil {
		autoLFS = *repo.AutoLFS
	}

	eff.IgnoreGlobs = mergeUniqueStrings(mergeUniqueStrings(c.IgnoreGlobs, localGlobs), repo.ExtraIgnoreGlobs)
	eff.LFSExtensions = append([]string(nil), c.LFSExtensions...)
	eff.Repos = nil
	return eff, autoLFS
}

// ResolveEffective loads any repo-local .repokeep.toml, merges overrides in precedence order,
// and validates the effective safety floors.
func (c Config) ResolveEffective(repo RepoConfig) (Config, bool, bool, error) {
	eff, autoLFS, _, hasLocal, err := c.resolveEffectiveWithLocal(repo)
	return eff, autoLFS, hasLocal, err
}

func (c Config) resolveEffectiveWithLocal(repo RepoConfig) (Config, bool, RepoLocalConfig, bool, error) {
	local, hasLocal, err := LoadRepoLocal(repo.Path)
	if err != nil {
		return Config{}, true, RepoLocalConfig{}, hasLocal, err
	}
	var localPtr *RepoLocalConfig
	if hasLocal {
		localPtr = &local
	}
	eff, autoLFS := c.EffectiveForWithLocal(repo, localPtr)
	prefix := ""
	if hasLocal {
		prefix = RepoConfigFileName + ": "
	}
	if err := validateTunables(
		eff.DebounceSec,
		eff.MaxWaitSec,
		eff.MinPushIntervalSec,
		eff.PullIntervalSec,
		eff.LFSThresholdMB,
		eff.MaxFileMB,
		eff.OversizedPolicy,
		eff.SyncMode,
		eff.CommitMessageTemplate,
		prefix,
	); err != nil {
		return Config{}, autoLFS, local, hasLocal, err
	}
	return eff, autoLFS, local, hasLocal, nil
}
