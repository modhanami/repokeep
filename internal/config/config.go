package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	// OversizedPolicyBlock halts syncing a repo when any file exceeds max_file_mb.
	OversizedPolicyBlock = "block"
	// OversizedPolicySkip skips oversized files with a warning and continues syncing other files.
	OversizedPolicySkip = "skip"

	// SyncModeTwoWay commits local changes, pulls remote changes, and pushes local commits.
	SyncModeTwoWay = "two_way"
	// SyncModePullOnly fetches and pulls remote changes without committing or pushing local edits.
	SyncModePullOnly = "pull_only"
	// SyncModePushOnly commits and pushes local changes without pulling remote changes.
	SyncModePushOnly = "push_only"

	// DefaultCommitMessageTemplate is the default commit subject template.
	DefaultCommitMessageTemplate = "sync({{host}}): {{summary}}"
)

// RepoConfig holds per-repository sync settings and optional global overrides.
type RepoConfig struct {
	Name   string `toml:"name,omitempty" json:"name,omitempty"`
	Path   string `toml:"path" json:"path"`
	Branch string `toml:"branch" json:"branch"`
	Remote string `toml:"remote" json:"remote"`
	Paused bool   `toml:"paused" json:"paused"`

	SyncMode              string   `toml:"sync_mode,omitempty" json:"sync_mode,omitempty"`
	CommitMessageTemplate string   `toml:"commit_message_template,omitempty" json:"commit_message_template,omitempty"`
	PreCommitHook         string   `toml:"pre_commit_hook,omitempty" json:"pre_commit_hook,omitempty"`
	PostPullHook          string   `toml:"post_pull_hook,omitempty" json:"post_pull_hook,omitempty"`
	DebounceSec           *int     `toml:"debounce_sec,omitempty" json:"debounce_sec,omitempty"`
	MaxWaitSec            *int     `toml:"max_wait_sec,omitempty" json:"max_wait_sec,omitempty"`
	MinPushIntervalSec    *int     `toml:"min_push_interval_sec,omitempty" json:"min_push_interval_sec,omitempty"`
	PullIntervalSec       *int     `toml:"pull_interval_sec,omitempty" json:"pull_interval_sec,omitempty"`
	LFSThresholdMB        *int     `toml:"lfs_threshold_mb,omitempty" json:"lfs_threshold_mb,omitempty"`
	MaxFileMB             *int     `toml:"max_file_mb,omitempty" json:"max_file_mb,omitempty"`
	OversizedPolicy       string   `toml:"oversized_policy,omitempty" json:"oversized_policy,omitempty"`
	AutoLFS               *bool    `toml:"auto_lfs,omitempty" json:"auto_lfs,omitempty"`
	ExtraIgnoreGlobs      []string `toml:"extra_ignore_globs,omitempty" json:"extra_ignore_globs,omitempty"`
}

// DisplayName returns the repo's configured alias, falling back to its directory basename.
func (r RepoConfig) DisplayName() string {
	if n := strings.TrimSpace(r.Name); n != "" {
		return n
	}
	return filepath.Base(r.Path)
}

// AutoLFSEnabled reports whether automatic .gitattributes LFS tracking is enabled for this repo.
func (r RepoConfig) AutoLFSEnabled() bool {
	if r.AutoLFS == nil {
		return true
	}
	return *r.AutoLFS
}

// Config holds global and per-repository settings for repokeep.
type Config struct {
	DebounceSec           int          `toml:"debounce_sec" json:"debounce_sec"`
	MaxWaitSec            int          `toml:"max_wait_sec" json:"max_wait_sec"`
	MinPushIntervalSec    int          `toml:"min_push_interval_sec" json:"min_push_interval_sec"`
	PullIntervalSec       int          `toml:"pull_interval_sec" json:"pull_interval_sec"`
	LFSThresholdMB        int          `toml:"lfs_threshold_mb" json:"lfs_threshold_mb"`
	MaxFileMB             int          `toml:"max_file_mb" json:"max_file_mb"`
	OversizedPolicy       string       `toml:"oversized_policy" json:"oversized_policy"`
	SyncMode              string       `toml:"sync_mode" json:"sync_mode"`
	CommitMessageTemplate string       `toml:"commit_message_template" json:"commit_message_template"`
	LFSExtensions         []string     `toml:"lfs_extensions" json:"lfs_extensions"`
	IgnoreGlobs           []string     `toml:"ignore_globs" json:"ignore_globs"`
	Repos                 []RepoConfig `toml:"repos,omitempty" json:"repos"`
}

// DefaultConfig returns the starting defaults.
func DefaultConfig() Config {
	return Config{
		DebounceSec:           10,
		MaxWaitSec:            120,
		MinPushIntervalSec:    20,
		PullIntervalSec:       120,
		LFSThresholdMB:        1,
		MaxFileMB:             50,
		OversizedPolicy:       OversizedPolicyBlock,
		SyncMode:              SyncModeTwoWay,
		CommitMessageTemplate: DefaultCommitMessageTemplate,
		LFSExtensions: []string{
			".png", ".jpg", ".jpeg", ".webp", ".gif",
			".pdf", ".zip", ".xlsx", ".docx", ".pptx",
			".mp4", ".mov", ".parquet", ".sqlite", ".db",
		},
		IgnoreGlobs: []string{
			"*.tmp", "*.part", "*.crdownload", "~$*",
			"*.swp", ".DS_Store", "Thumbs.db",
		},
	}
}

// DefaultPath returns the OS-specific config.toml location.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(dir, "repokeep", "config.toml"), nil
}

// ResolvePath resolves the active config path from an explicit flag override,
// the REPOKEEP_CONFIG environment variable, or DefaultPath().
func ResolvePath(override string) (string, error) {
	if strings.TrimSpace(override) != "" {
		return filepath.Abs(override)
	}
	if env := os.Getenv("REPOKEEP_CONFIG"); strings.TrimSpace(env) != "" {
		return filepath.Abs(env)
	}
	return DefaultPath()
}

// EffectiveFor merges per-repo overrides on top of the global Config.
func (c Config) EffectiveFor(repo RepoConfig) Config {
	eff := c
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
	eff.IgnoreGlobs = mergeUniqueStrings(c.IgnoreGlobs, repo.ExtraIgnoreGlobs)
	eff.LFSExtensions = append([]string(nil), c.LFSExtensions...)
	eff.Repos = nil
	return eff
}

// Validate normalizes repo defaults and checks all safety floors.
func Validate(c *Config) error {
	if c == nil {
		return errors.New("config is nil")
	}
	if strings.TrimSpace(c.OversizedPolicy) == "" {
		c.OversizedPolicy = OversizedPolicyBlock
	}
	c.OversizedPolicy = strings.ToLower(strings.TrimSpace(c.OversizedPolicy))

	if strings.TrimSpace(c.SyncMode) == "" {
		c.SyncMode = SyncModeTwoWay
	}
	c.SyncMode = strings.ToLower(strings.TrimSpace(c.SyncMode))

	if strings.TrimSpace(c.CommitMessageTemplate) == "" {
		c.CommitMessageTemplate = DefaultCommitMessageTemplate
	}
	c.CommitMessageTemplate = strings.TrimSpace(c.CommitMessageTemplate)

	if err := validateTunables(c.DebounceSec, c.MaxWaitSec, c.MinPushIntervalSec, c.PullIntervalSec, c.LFSThresholdMB, c.MaxFileMB, c.OversizedPolicy, c.SyncMode, c.CommitMessageTemplate, ""); err != nil {
		return err
	}

	for i := range c.Repos {
		r := &c.Repos[i]
		if strings.TrimSpace(r.Path) == "" {
			return fmt.Errorf("repos[%d].path must not be empty", i)
		}
		if strings.TrimSpace(r.Branch) == "" {
			r.Branch = "main"
		}
		if strings.TrimSpace(r.Remote) == "" {
			r.Remote = "origin"
		}
		r.Name = strings.TrimSpace(r.Name)
		if r.Name != "" {
			for prev := 0; prev < i; prev++ {
				if c.Repos[prev].Name != "" && strings.EqualFold(c.Repos[prev].Name, r.Name) {
					return fmt.Errorf("repos[%d].name %q duplicates repos[%d].name", i, r.Name, prev)
				}
			}
			for j := range c.Repos {
				if j != i && (strings.EqualFold(c.Repos[j].Path, r.Name) || samePathFold(c.Repos[j].Path, r.Name)) {
					return fmt.Errorf("repos[%d].name %q collides with repos[%d].path", i, r.Name, j)
				}
			}
		}
		if strings.TrimSpace(r.OversizedPolicy) != "" {
			r.OversizedPolicy = strings.ToLower(strings.TrimSpace(r.OversizedPolicy))
		}
		if strings.TrimSpace(r.SyncMode) != "" {
			r.SyncMode = strings.ToLower(strings.TrimSpace(r.SyncMode))
		}
		if strings.TrimSpace(r.CommitMessageTemplate) != "" {
			r.CommitMessageTemplate = strings.TrimSpace(r.CommitMessageTemplate)
		}
		r.PreCommitHook = strings.TrimSpace(r.PreCommitHook)
		r.PostPullHook = strings.TrimSpace(r.PostPullHook)
		eff := c.EffectiveFor(*r)
		prefix := fmt.Sprintf("repos[%d] (%s): ", i, r.DisplayName())
		if err := validateTunables(eff.DebounceSec, eff.MaxWaitSec, eff.MinPushIntervalSec, eff.PullIntervalSec, eff.LFSThresholdMB, eff.MaxFileMB, eff.OversizedPolicy, eff.SyncMode, eff.CommitMessageTemplate, prefix); err != nil {
			return err
		}
	}
	return nil
}

func validateTunables(debounce, maxWait, minPush, pull, lfsThreshold, maxFile int, policy, syncMode, commitTpl, prefix string) error {
	if debounce < 3 {
		return fmt.Errorf("%sdebounce_sec must be >= 3 (got %d)", prefix, debounce)
	}
	if minPush < 10 {
		return fmt.Errorf("%smin_push_interval_sec must be >= 10 (got %d)", prefix, minPush)
	}
	if maxWait < debounce {
		return fmt.Errorf("%smax_wait_sec (%d) must be >= debounce_sec (%d)", prefix, maxWait, debounce)
	}
	if pull < 30 {
		return fmt.Errorf("%spull_interval_sec must be >= 30 (got %d)", prefix, pull)
	}
	if lfsThreshold < 1 {
		return fmt.Errorf("%slfs_threshold_mb must be >= 1 (got %d)", prefix, lfsThreshold)
	}
	if maxFile < lfsThreshold {
		return fmt.Errorf("%smax_file_mb (%d) must be >= lfs_threshold_mb (%d)", prefix, maxFile, lfsThreshold)
	}
	if policy != OversizedPolicyBlock && policy != OversizedPolicySkip {
		return fmt.Errorf("%soversized_policy must be %q or %q (got %q)", prefix, OversizedPolicyBlock, OversizedPolicySkip, policy)
	}
	if syncMode != SyncModeTwoWay && syncMode != SyncModePullOnly && syncMode != SyncModePushOnly {
		return fmt.Errorf("%ssync_mode must be %q, %q, or %q (got %q)", prefix, SyncModeTwoWay, SyncModePullOnly, SyncModePushOnly, syncMode)
	}
	if err := ValidateCommitMessageTemplate(commitTpl); err != nil {
		return fmt.Errorf("%s%w", prefix, err)
	}
	return nil
}

// Load reads and validates a config.toml file. If the file does not exist,
// Load returns DefaultConfig with no error.
func Load(path string) (Config, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), nil
		}
		return Config{}, fmt.Errorf("stat config %s: %w", path, err)
	}
	var cfg Config
	err := tryWithSharedConfigLock(path, func() error {
		var loadErr error
		cfg, loadErr = loadUnlocked(path)
		return loadErr
	})
	if err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func loadUnlocked(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), nil
		}
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}
	cfg, err := UnmarshalTOML(data)
	if err != nil {
		return Config{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	absCfgPath, err := filepath.Abs(path)
	if err == nil {
		cfgDir := filepath.Dir(absCfgPath)
		for i := range cfg.Repos {
			if strings.TrimSpace(cfg.Repos[i].Path) != "" && !filepath.IsAbs(cfg.Repos[i].Path) {
				cfg.Repos[i].Path = filepath.Clean(filepath.Join(cfgDir, cfg.Repos[i].Path))
			}
		}
	}
	if err := Validate(&cfg); err != nil {
		return Config{}, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return cfg, nil
}

// Save validates and writes Config to path atomically under an exclusive lock.
func Save(path string, cfg Config) error {
	return withConfigLock(path, true, func() error {
		return saveUnlocked(path, cfg)
	})
}

// Update executes a serialized load-modify-save transaction on path across processes.
func Update(path string, fn func(*Config) error) (Config, error) {
	var saved Config
	err := withConfigLock(path, true, func() error {
		cfg, err := loadUnlocked(path)
		if err != nil {
			return err
		}
		if err := fn(&cfg); err != nil {
			return err
		}
		if err := saveUnlocked(path, cfg); err != nil {
			return err
		}
		saved = cfg
		return nil
	})
	if err != nil {
		return Config{}, err
	}
	return saved, nil
}

func saveUnlocked(path string, cfg Config) error {
	if err := Validate(&cfg); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	out := MarshalTOML(cfg)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := f.Name()
	cleanupTmp := func(origErr error) error {
		if rmErr := os.Remove(tmpName); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return errors.Join(origErr, fmt.Errorf("cleanup temp config %s: %w", tmpName, rmErr))
		}
		return origErr
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return cleanupTmp(fmt.Errorf("chmod temp config: %w", err))
	}
	if _, err := f.Write(out); err != nil {
		_ = f.Close()
		return cleanupTmp(fmt.Errorf("write temp config: %w", err))
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return cleanupTmp(fmt.Errorf("sync temp config: %w", err))
	}
	if err := f.Close(); err != nil {
		return cleanupTmp(fmt.Errorf("close temp config: %w", err))
	}
	if err := os.Rename(tmpName, path); err != nil {
		return cleanupTmp(fmt.Errorf("replace config file: %w", err))
	}
	return nil
}

// MarshalTOML encodes Config into standard TOML with forward-slash repo paths.
func MarshalTOML(c Config) []byte {
	normalized := c
	if len(c.Repos) > 0 {
		normalized.Repos = make([]RepoConfig, len(c.Repos))
		for i, r := range c.Repos {
			r.Path = filepath.ToSlash(filepath.Clean(r.Path))
			normalized.Repos[i] = r
		}
	}
	var b bytes.Buffer
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	_ = enc.Encode(normalized)
	return b.Bytes()
}

// UnmarshalTOML parses standard TOML on top of DefaultConfig and rejects unknown keys.
func UnmarshalTOML(data []byte) (Config, error) {
	cfg := DefaultConfig()
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return Config{}, err
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return Config{}, fmt.Errorf("unknown config key(s): %s", strings.Join(keys, ", "))
	}
	for i := range cfg.Repos {
		if strings.TrimSpace(cfg.Repos[i].Path) != "" {
			cfg.Repos[i].Path = filepath.Clean(cfg.Repos[i].Path)
		}
		if strings.TrimSpace(cfg.Repos[i].Branch) == "" {
			cfg.Repos[i].Branch = "main"
		}
		if strings.TrimSpace(cfg.Repos[i].Remote) == "" {
			cfg.Repos[i].Remote = "origin"
		}
	}
	return cfg, nil
}

// FindRepo resolves target by normalized path, exact case-insensitive Name alias,
// or unique case-insensitive directory basename.
func (c *Config) FindRepo(target string) (int, *RepoConfig, error) {
	t := strings.TrimSpace(target)
	if t == "" {
		return -1, nil, errors.New("repository target must not be empty")
	}

	// 1. Exact case-insensitive Name match.
	for i := range c.Repos {
		if c.Repos[i].Name != "" && strings.EqualFold(c.Repos[i].Name, t) {
			return i, &c.Repos[i], nil
		}
	}

	// 2. Normalized path match (preserve untrimmed target for paths with trailing spaces).
	if abs, err := normalizePath(target); err == nil {
		for i := range c.Repos {
			if samePath(c.Repos[i].Path, abs) {
				return i, &c.Repos[i], nil
			}
		}
	}

	// 3. Unique case-insensitive basename match.
	var matches []int
	for i := range c.Repos {
		if strings.EqualFold(filepath.Base(c.Repos[i].Path), t) {
			matches = append(matches, i)
		}
	}
	if len(matches) == 1 {
		idx := matches[0]
		return idx, &c.Repos[idx], nil
	}
	if len(matches) > 1 {
		paths := make([]string, len(matches))
		for i, idx := range matches {
			paths[i] = c.Repos[idx].Path
		}
		return -1, nil, fmt.Errorf("ambiguous repository %q matches multiple paths (%s); specify full path or set a unique name", target, strings.Join(paths, ", "))
	}

	return -1, nil, fmt.Errorf("repo not registered: %s", target)
}

// FindRepoByPath resolves target strictly by normalized repository path without matching aliases or basenames.
func (c *Config) FindRepoByPath(repoPath string) (int, *RepoConfig, error) {
	abs, err := normalizePath(repoPath)
	if err != nil {
		return -1, nil, err
	}
	for i := range c.Repos {
		if samePath(c.Repos[i].Path, abs) {
			return i, &c.Repos[i], nil
		}
	}
	return -1, nil, fmt.Errorf("repo not registered: %s", repoPath)
}

// AddRepo inserts or updates a repo entry by normalized path, preserving existing
// per-repo overrides when updating an already-registered path.
func (c *Config) AddRepo(repo RepoConfig) error {
	abs, err := normalizePath(repo.Path)
	if err != nil {
		return err
	}
	repo.Path = abs
	if strings.TrimSpace(repo.Branch) == "" {
		repo.Branch = "main"
	}
	if strings.TrimSpace(repo.Remote) == "" {
		repo.Remote = "origin"
	}
	repo.Name = strings.TrimSpace(repo.Name)
	for i := range c.Repos {
		if samePath(c.Repos[i].Path, repo.Path) {
			existing := c.Repos[i]
			existing.Branch = repo.Branch
			existing.Remote = repo.Remote
			existing.Paused = repo.Paused
			if repo.Name != "" {
				existing.Name = repo.Name
			}
			if strings.TrimSpace(repo.SyncMode) != "" {
				existing.SyncMode = strings.ToLower(strings.TrimSpace(repo.SyncMode))
			}
			c.Repos[i] = existing
			return nil
		}
	}
	c.Repos = append(c.Repos, repo)
	return nil
}

// RemoveRepo deletes a repo entry matching target (path, name alias, or unique basename).
func (c *Config) RemoveRepo(target string) (bool, error) {
	if strings.TrimSpace(target) == "" {
		return false, errors.New("path must not be empty")
	}
	idx, _, err := c.FindRepo(target)
	if err != nil {
		if strings.HasPrefix(err.Error(), "repo not registered:") {
			return false, nil
		}
		return false, err
	}
	c.Repos = append(c.Repos[:idx], c.Repos[idx+1:]...)
	return true, nil
}

// SetPausedByPath updates the paused flag strictly by normalized repository path,
// or all repos if repoPath is empty.
func (c *Config) SetPausedByPath(repoPath string, paused bool) (int, error) {
	if strings.TrimSpace(repoPath) == "" {
		for i := range c.Repos {
			c.Repos[i].Paused = paused
		}
		return len(c.Repos), nil
	}
	idx, _, err := c.FindRepoByPath(repoPath)
	if err != nil {
		if strings.HasPrefix(err.Error(), "repo not registered:") {
			return 0, nil
		}
		return 0, err
	}
	c.Repos[idx].Paused = paused
	return 1, nil
}

// SetPaused updates the paused flag for a matching repo (path, name, or basename),
// or all repos if target is empty.
func (c *Config) SetPaused(target string, paused bool) (int, error) {
	if strings.TrimSpace(target) == "" {
		for i := range c.Repos {
			c.Repos[i].Paused = paused
		}
		return len(c.Repos), nil
	}
	idx, _, err := c.FindRepo(target)
	if err != nil {
		if strings.HasPrefix(err.Error(), "repo not registered:") {
			return 0, nil
		}
		return 0, err
	}
	c.Repos[idx].Paused = paused
	return 1, nil
}

func normalizePath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errors.New("path must not be empty")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

// SamePath compares two filesystem paths for equality (case-insensitive on Windows).
func SamePath(a, b string) bool {
	return samePath(a, b)
}

func samePath(a, b string) bool {
	ca := filepath.ToSlash(filepath.Clean(a))
	cb := filepath.ToSlash(filepath.Clean(b))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func samePathFold(a, b string) bool {
	ca := filepath.ToSlash(filepath.Clean(a))
	cb := filepath.ToSlash(filepath.Clean(b))
	return strings.EqualFold(ca, cb)
}

func mergeUniqueStrings(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]struct{}, len(base)+len(extra))
	for _, s := range base {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range extra {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
