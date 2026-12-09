package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfigValid(t *testing.T) {
	cfg := DefaultConfig()
	if err := Validate(&cfg); err != nil {
		t.Fatalf("DefaultConfig failed Validate: %v", err)
	}
	if cfg.DebounceSec != 10 || cfg.MaxWaitSec != 120 || cfg.MinPushIntervalSec != 20 {
		t.Fatalf("unexpected timing defaults: %+v", cfg)
	}
	if cfg.LFSThresholdMB != 1 || cfg.MaxFileMB != 50 || cfg.OversizedPolicy != OversizedPolicyBlock {
		t.Fatalf("unexpected LFS defaults: %+v", cfg)
	}
}

func TestValidateFloors(t *testing.T) {
	badDebounce := 2
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"debounce too low", func(c *Config) { c.DebounceSec = 2 }},
		{"min push interval too low", func(c *Config) { c.MinPushIntervalSec = 9 }},
		{"max wait below debounce", func(c *Config) { c.DebounceSec = 15; c.MaxWaitSec = 10 }},
		{"pull interval too low", func(c *Config) { c.PullIntervalSec = 15 }},
		{"max file below threshold", func(c *Config) { c.LFSThresholdMB = 10; c.MaxFileMB = 5 }},
		{"invalid oversized policy", func(c *Config) { c.OversizedPolicy = "ignore" }},
		{"empty repo path", func(c *Config) { c.Repos = []RepoConfig{{Path: ""}} }},
		{"invalid repo debounce override", func(c *Config) { c.Repos = []RepoConfig{{Path: "/tmp/a", DebounceSec: &badDebounce}} }},
		{"duplicate repo names", func(c *Config) {
			c.Repos = []RepoConfig{{Name: "notes", Path: "/tmp/a"}, {Name: "Notes", Path: "/tmp/b"}}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tc.mutate(&cfg)
			if err := Validate(&cfg); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestTOMLRoundTripAndWindowsPaths(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")

	customDebounce := 6
	autoLFS := false
	cfg := DefaultConfig()
	cfg.DebounceSec = 5
	cfg.OversizedPolicy = OversizedPolicySkip
	cfg.Repos = []RepoConfig{
		{Name: "work", Path: filepath.Join(dir, "notes-work"), Branch: "main", Remote: "origin", Paused: false, DebounceSec: &customDebounce, AutoLFS: &autoLFS, ExtraIgnoreGlobs: []string{"*.bak"}},
		{Path: filepath.Join(dir, "notes-personal"), Branch: "notes", Remote: "upstream", Paused: true, OversizedPolicy: OversizedPolicyBlock},
	}

	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.DebounceSec != 5 || loaded.OversizedPolicy != OversizedPolicySkip {
		t.Fatalf("unexpected loaded global config: %+v", loaded)
	}
	if len(loaded.Repos) != 2 {
		t.Fatalf("expected 2 repos, got %d", len(loaded.Repos))
	}
	if loaded.Repos[0].Name != "work" || loaded.Repos[0].DebounceSec == nil || *loaded.Repos[0].DebounceSec != 6 || loaded.Repos[0].AutoLFSEnabled() {
		t.Fatalf("unexpected first repo: %+v", loaded.Repos[0])
	}
	if loaded.Repos[1].Branch != "notes" || loaded.Repos[1].Remote != "upstream" || !loaded.Repos[1].Paused {
		t.Fatalf("unexpected second repo: %+v", loaded.Repos[1])
	}

	// Verify literal Windows backslash escaping parses cleanly.
	raw := `
debounce_sec = 10 # comment
[[repos]]
path = "C:\\Users\\me\\notes-work"
branch = "main"
remote = "origin"
paused = false
`
	parsed, err := UnmarshalTOML([]byte(raw))
	if err != nil {
		t.Fatalf("UnmarshalTOML failed: %v", err)
	}
	if len(parsed.Repos) != 1 || strings.ReplaceAll(parsed.Repos[0].Path, `\`, "/") != "C:/Users/me/notes-work" {
		t.Fatalf("unexpected parsed Windows path: %+v", parsed.Repos)
	}

	// Unknown keys must fail.
	if _, err := UnmarshalTOML([]byte("unknown_setting = 123\n")); err == nil {
		t.Fatal("expected error for unknown config key")
	}
}

func TestRepoHelpersAndFindRepo(t *testing.T) {
	dir := t.TempDir()
	repoA := filepath.Join(dir, "a", "notes")
	repoB := filepath.Join(dir, "b", "notes")
	repoC := filepath.Join(dir, "c", "docs")

	cfg := DefaultConfig()
	if err := cfg.AddRepo(RepoConfig{Name: "work-notes", Path: repoA}); err != nil {
		t.Fatalf("AddRepo A: %v", err)
	}
	if err := cfg.AddRepo(RepoConfig{Path: repoB, Branch: "personal"}); err != nil {
		t.Fatalf("AddRepo B: %v", err)
	}
	if err := cfg.AddRepo(RepoConfig{Path: repoC}); err != nil {
		t.Fatalf("AddRepo C: %v", err)
	}

	// Match by alias
	if _, r, err := cfg.FindRepo("work-notes"); err != nil || !samePath(r.Path, repoA) {
		t.Fatalf("FindRepo by alias failed: r=%+v err=%v", r, err)
	}
	// Match by unique basename
	if _, r, err := cfg.FindRepo("docs"); err != nil || !samePath(r.Path, repoC) {
		t.Fatalf("FindRepo by basename failed: r=%+v err=%v", r, err)
	}
	// Ambiguous basename must error
	if _, _, err := cfg.FindRepo("notes"); err == nil {
		t.Fatal("expected ambiguous basename error for 'notes'")
	}

	n, err := cfg.SetPaused("work-notes", true)
	if err != nil || n != 1 || !cfg.Repos[0].Paused {
		t.Fatalf("SetPaused by alias failed: n=%d err=%v paused=%v", n, err, cfg.Repos[0].Paused)
	}

	removed, err := cfg.RemoveRepo("work-notes")
	if err != nil || !removed || len(cfg.Repos) != 2 {
		t.Fatalf("RemoveRepo by alias failed: removed=%v err=%v len=%d", removed, err, len(cfg.Repos))
	}
}

func TestCLIConfigOperations(t *testing.T) {
	dir := t.TempDir()
	repoPath := filepath.Join(dir, "vault")

	cfg := DefaultConfig()
	if err := cfg.AddRepo(RepoConfig{Name: "vault", Path: repoPath}); err != nil {
		t.Fatalf("AddRepo: %v", err)
	}

	if err := SetValue(&cfg, "", "debounce_sec", "5"); err != nil {
		t.Fatalf("SetValue global debounce_sec: %v", err)
	}
	if err := SetValue(&cfg, "", "oversized_policy", "skip"); err != nil {
		t.Fatalf("SetValue global oversized_policy: %v", err)
	}
	if err := SetValue(&cfg, "", "debounce_sec", "1"); err == nil {
		t.Fatal("expected validation failure for debounce_sec=1")
	}

	if err := SetValue(&cfg, "vault", "max_file_mb", "100"); err != nil {
		t.Fatalf("SetValue repo max_file_mb: %v", err)
	}
	if err := SetValue(&cfg, "vault", "oversized_policy", "block"); err != nil {
		t.Fatalf("SetValue repo oversized_policy: %v", err)
	}

	val, isSet, err := GetValue(cfg, "vault", "max_file_mb")
	if err != nil || !isSet || val != 100 {
		t.Fatalf("GetValue repo max_file_mb: val=%v isSet=%v err=%v", val, isSet, err)
	}

	added, err := ListAdd(&cfg, "", "ignore_globs", "*.bak")
	if err != nil || !added {
		t.Fatalf("ListAdd ignore_globs: added=%v err=%v", added, err)
	}
	added2, err := ListAdd(&cfg, "", "ignore_globs", "*.bak")
	if err != nil || added2 {
		t.Fatalf("expected duplicate ListAdd to return false, got added=%v err=%v", added2, err)
	}
	removed, err := ListRemove(&cfg, "", "ignore_globs", "*.bak")
	if err != nil || !removed {
		t.Fatalf("ListRemove ignore_globs: removed=%v err=%v", removed, err)
	}

	if err := ResetValue(&cfg, "vault", ""); err != nil {
		t.Fatalf("ResetValue repo: %v", err)
	}
	if cfg.Repos[0].MaxFileMB != nil || cfg.Repos[0].OversizedPolicy != "" {
		t.Fatalf("expected repo overrides cleared, got %+v", cfg.Repos[0])
	}

	// Atomic multi-key SetValues: valid batch succeeds.
	if err := SetValues(&cfg, "vault", [][2]string{
		{"debounce_sec", "6"},
		{"oversized_policy", "skip"},
		{"max_file_mb", "75"},
	}); err != nil {
		t.Fatalf("SetValues batch failed: %v", err)
	}
	if cfg.Repos[0].DebounceSec == nil || *cfg.Repos[0].DebounceSec != 6 || cfg.Repos[0].OversizedPolicy != "skip" || *cfg.Repos[0].MaxFileMB != 75 {
		t.Fatalf("unexpected repo after SetValues: %+v", cfg.Repos[0])
	}

	// Atomic multi-key SetValues: invalid pair rolls back entire batch.
	if err := SetValues(&cfg, "vault", [][2]string{
		{"max_file_mb", "200"},
		{"debounce_sec", "1"}, // invalid (< 3)
	}); err == nil {
		t.Fatal("expected SetValues batch with invalid debounce_sec to fail")
	}
	if *cfg.Repos[0].MaxFileMB != 75 {
		t.Fatalf("expected rollback on failed SetValues batch, got max_file_mb=%d", *cfg.Repos[0].MaxFileMB)
	}
}

func TestRepoLocalConfigPrecedenceAndValidation(t *testing.T) {
	repoDir := t.TempDir()
	localContent := `
debounce_sec = 7
max_file_mb = 80
oversized_policy = "skip"
auto_lfs = false
extra_ignore_globs = ["*.cache"]
`
	if err := os.WriteFile(filepath.Join(repoDir, RepoConfigFileName), []byte(localContent), 0o644); err != nil {
		t.Fatalf("write .repokeep.toml: %v", err)
	}

	cfg := DefaultConfig()
	localDebounceOverride := 4
	if err := cfg.AddRepo(RepoConfig{
		Name:             "notes",
		Path:             repoDir,
		DebounceSec:      &localDebounceOverride, // overrides .repokeep.toml (7)
		ExtraIgnoreGlobs: []string{"*.bak"},
	}); err != nil {
		t.Fatalf("AddRepo: %v", err)
	}

	eff, autoLFS, hasLocal, err := cfg.ResolveEffective(cfg.Repos[0])
	if err != nil {
		t.Fatalf("ResolveEffective: %v", err)
	}
	if !hasLocal {
		t.Fatal("expected hasLocal=true")
	}
	// Precedence: config.toml per-repo (4) > .repokeep.toml (7) > global (10)
	if eff.DebounceSec != 4 {
		t.Fatalf("expected debounce_sec=4 (repo override), got %d", eff.DebounceSec)
	}
	// From .repokeep.toml
	if eff.MaxFileMB != 80 || eff.OversizedPolicy != OversizedPolicySkip || autoLFS {
		t.Fatalf("expected .repokeep.toml overrides applied, got max=%d policy=%q autoLFS=%v", eff.MaxFileMB, eff.OversizedPolicy, autoLFS)
	}
	// Verify GetValueWithSource reports exact tier
	if v, src, err := GetValueWithSource(cfg, "notes", "debounce_sec"); err != nil || v != 4 || src != "repo" {
		t.Fatalf("debounce_sec source: v=%v src=%q err=%v", v, src, err)
	}
	if v, src, err := GetValueWithSource(cfg, "notes", "oversized_policy"); err != nil || v != "skip" || src != RepoConfigFileName {
		t.Fatalf("oversized_policy source: v=%v src=%q err=%v", v, src, err)
	}
	if v, src, err := GetValueWithSource(cfg, "notes", "pull_interval_sec"); err != nil || v != 120 || src != "inherited" {
		t.Fatalf("pull_interval_sec source: v=%v src=%q err=%v", v, src, err)
	}

	// Disallowed structural keys in .repokeep.toml must fail.
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, RepoConfigFileName), []byte("branch = \"dev\"\n"), 0o644); err != nil {
		t.Fatalf("write bad .repokeep.toml: %v", err)
	}
	if _, _, err := LoadRepoLocal(badDir); err == nil {
		t.Fatal("expected disallowed key 'branch' in .repokeep.toml to fail")
	}
}

func TestValidateAliasPathCollisionCaseFoldingAndByPathLookup(t *testing.T) {
	base := t.TempDir()
	repoA := filepath.Join(base, "repoA")
	repoB := filepath.Join(base, "notes")

	cfg := DefaultConfig()
	if err := cfg.AddRepo(RepoConfig{Name: strings.ToUpper(repoB), Path: repoA}); err != nil {
		t.Fatalf("AddRepo A: %v", err)
	}
	if err := cfg.AddRepo(RepoConfig{Name: "notes-alias", Path: repoB}); err != nil {
		t.Fatalf("AddRepo B: %v", err)
	}
	if err := Validate(&cfg); err == nil {
		t.Fatal("expected Validate to reject alias colliding with another repo path regardless of case")
	}

	// Verify FindRepoByPath and SetPausedByPath match only Path, ignoring aliases.
	cfg2 := DefaultConfig()
	if err := cfg2.AddRepo(RepoConfig{Name: repoB, Path: repoA}); err != nil {
		t.Fatalf("AddRepo2 A: %v", err)
	}
	if err := cfg2.AddRepo(RepoConfig{Name: "work", Path: repoB}); err != nil {
		t.Fatalf("AddRepo2 B: %v", err)
	}
	if _, r, err := cfg2.FindRepoByPath(repoB); err != nil || !samePath(r.Path, repoB) {
		t.Fatalf("FindRepoByPath(%q) got r=%+v err=%v, want %q", repoB, r, err, repoB)
	}
	if _, _, err := cfg2.FindRepoByPath("work"); err == nil {
		t.Fatal("expected FindRepoByPath not to match alias 'work'")
	}
	n, err := cfg2.SetPausedByPath(repoB, true)
	if err != nil || n != 1 || cfg2.Repos[0].Paused || !cfg2.Repos[1].Paused {
		t.Fatalf("SetPausedByPath(%q) unexpected result n=%d err=%v repos=%+v", repoB, n, err, cfg2.Repos)
	}
}
