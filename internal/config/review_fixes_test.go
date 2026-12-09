package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestReviewFixesConfig(t *testing.T) {
	t.Run("SetValues batch rename and edit hits same repo", func(t *testing.T) {
		tmp := t.TempDir()
		cfg := DefaultConfig()
		if err := cfg.AddRepo(RepoConfig{Name: "notes", Path: filepath.Join(tmp, "docs"), Branch: "main", Remote: "origin"}); err != nil {
			t.Fatalf("AddRepo A: %v", err)
		}
		if err := cfg.AddRepo(RepoConfig{Path: filepath.Join(tmp, "notes"), Branch: "main", Remote: "origin"}); err != nil {
			t.Fatalf("AddRepo B: %v", err)
		}
		if err := SetValues(&cfg, "notes", [][2]string{{"name", "renamed"}, {"paused", "true"}}); err != nil {
			t.Fatalf("SetValues: %v", err)
		}
		if cfg.Repos[0].Name != "renamed" || !cfg.Repos[0].Paused {
			t.Fatalf("expected repo 0 renamed+paused, got %+v", cfg.Repos[0])
		}
		if cfg.Repos[1].Paused {
			t.Fatalf("expected repo 1 untouched, got paused=true")
		}
	})

	t.Run("SetValues and ResetValue validate local overrides", func(t *testing.T) {
		repoDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(repoDir, RepoConfigFileName), []byte("max_wait_sec = 12\n"), 0o644); err != nil {
			t.Fatalf("write local config: %v", err)
		}
		cfg := DefaultConfig()
		if err := cfg.AddRepo(RepoConfig{Name: "notes", Path: repoDir, Branch: "main", Remote: "origin"}); err != nil {
			t.Fatalf("AddRepo: %v", err)
		}
		if err := SetValue(&cfg, "", "debounce_sec", "15"); err == nil {
			t.Fatal("expected global debounce_sec=15 to fail against local max_wait_sec=12")
		}
		if cfg.DebounceSec != DefaultConfig().DebounceSec {
			t.Fatalf("expected rollback on failed SetValue, got %d", cfg.DebounceSec)
		}

		// Valid per-repo max_wait_sec=20 masks local max_wait_sec=12.
		if err := SetValues(&cfg, "notes", [][2]string{{"max_wait_sec", "20"}, {"debounce_sec", "15"}}); err != nil {
			t.Fatalf("expected valid repo override, got: %v", err)
		}
		// Resetting max_wait_sec exposes local max_wait_sec=12 < repo debounce_sec=15.
		if err := ResetValue(&cfg, "notes", "max_wait_sec"); err == nil {
			t.Fatal("expected ResetValue max_wait_sec to fail against local max_wait_sec=12")
		}
	})

	t.Run("GetValueWithSource propagates invalid repo-local config", func(t *testing.T) {
		repoDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(repoDir, RepoConfigFileName), []byte("debounce_sec = 2\n"), 0o644); err != nil {
			t.Fatalf("write local config: %v", err)
		}
		cfg := DefaultConfig()
		if err := cfg.AddRepo(RepoConfig{Name: "notes", Path: repoDir, Branch: "main", Remote: "origin"}); err != nil {
			t.Fatalf("AddRepo: %v", err)
		}
		if _, _, err := GetValueWithSource(cfg, "notes", "debounce_sec"); err == nil {
			t.Fatal("expected GetValueWithSource error for invalid local debounce_sec=2")
		}
	})

	t.Run("LFS extensions normalized across set add remove", func(t *testing.T) {
		cfg := DefaultConfig()
		if err := SetValue(&cfg, "", "lfs_extensions", "png, JPG, .png"); err != nil {
			t.Fatalf("SetValue lfs_extensions: %v", err)
		}
		if len(cfg.LFSExtensions) != 2 || cfg.LFSExtensions[0] != ".png" || cfg.LFSExtensions[1] != ".jpg" {
			t.Fatalf("unexpected normalized lfs_extensions: %v", cfg.LFSExtensions)
		}
		removed, err := ListRemove(&cfg, "", "lfs_extensions", "PNG")
		if err != nil || !removed {
			t.Fatalf("expected PNG to be removed, got removed=%v err=%v", removed, err)
		}
		// Legacy unprefixed entry should also be removable.
		cfg.LFSExtensions = append(cfg.LFSExtensions, "webp")
		removed, err = ListRemove(&cfg, "", "lfs_extensions", "webp")
		if err != nil || !removed {
			t.Fatalf("expected legacy unprefixed webp to be removed, got removed=%v err=%v", removed, err)
		}
	})

	t.Run("ignore_globs uses exact equality", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.IgnoreGlobs = []string{"*.md", "*.MD"}
		removed, err := ListRemove(&cfg, "", "ignore_globs", "*.MD")
		if err != nil || !removed {
			t.Fatalf("expected *.MD removed, got removed=%v err=%v", removed, err)
		}
		if len(cfg.IgnoreGlobs) != 1 || cfg.IgnoreGlobs[0] != "*.md" {
			t.Fatalf("expected *.md preserved, got %v", cfg.IgnoreGlobs)
		}
	})

	t.Run("cloneConfig preserves explicitly empty slices", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		cfg := DefaultConfig()
		if err := SetValue(&cfg, "", "ignore_globs", ""); err != nil {
			t.Fatalf("SetValue empty ignore_globs: %v", err)
		}
		if err := SetValue(&cfg, "", "debounce_sec", "12"); err != nil {
			t.Fatalf("SetValue debounce_sec: %v", err)
		}
		if cfg.IgnoreGlobs == nil {
			t.Fatal("expected non-nil empty IgnoreGlobs after unrelated SetValue")
		}
		if err := Save(cfgPath, cfg); err != nil {
			t.Fatalf("Save: %v", err)
		}
		loaded, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(loaded.IgnoreGlobs) != 0 {
			t.Fatalf("expected empty IgnoreGlobs after reload, got %v", loaded.IgnoreGlobs)
		}
	})

	t.Run("Validate rejects EqualFold duplicate aliases", func(t *testing.T) {
		tmp := t.TempDir()
		cfg := DefaultConfig()
		cfg.Repos = []RepoConfig{
			{Name: "k", Path: filepath.Join(tmp, "a"), Branch: "main", Remote: "origin"},
			{Name: "\u212A", Path: filepath.Join(tmp, "b"), Branch: "main", Remote: "origin"},
		}
		if err := Validate(&cfg); err == nil {
			t.Fatal("expected EqualFold duplicate alias error")
		}
	})

	t.Run("Load resolves relative repo paths against config directory", func(t *testing.T) {
		cfgDir := t.TempDir()
		cfgPath := filepath.Join(cfgDir, "config.toml")
		tomlData := "[[repos]]\npath = \"vaults/notes\"\nbranch = \"main\"\nremote = \"origin\"\n"
		if err := os.WriteFile(cfgPath, []byte(tomlData), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		loaded, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		want := filepath.Join(cfgDir, "vaults", "notes")
		if !SamePath(loaded.Repos[0].Path, want) {
			t.Fatalf("expected resolved path %q, got %q", want, loaded.Repos[0].Path)
		}
	})

	t.Run("RenderCommitMessage single line and valid UTF-8", func(t *testing.T) {
		msg := RenderCommitMessage(DefaultCommitMessageTemplate, CommitTemplateData{
			Host:  "host\nline2",
			Files: []string{"draft\r\nnotes.md", strings.Repeat("\u00e9", 25)},
		})
		if strings.ContainsAny(msg, "\r\n") {
			t.Fatalf("commit message contains newline: %q", msg)
		}
		if !utf8.ValidString(msg) {
			t.Fatalf("commit message is invalid UTF-8: %q", msg)
		}
	})

	t.Run("Concurrent Update preserves all updates", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		var wg sync.WaitGroup
		const workers = 6
		errs := make(chan error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				repoPath := filepath.Join(filepath.Dir(cfgPath), "repo-"+string(rune('a'+idx)))
				_, err := Update(cfgPath, func(cfg *Config) error {
					return cfg.AddRepo(RepoConfig{
						Name:   "repo-" + string(rune('a'+idx)),
						Path:   repoPath,
						Branch: "main",
						Remote: "origin",
					})
				})
				if err != nil {
					errs <- err
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent Update error: %v", err)
		}
		loaded, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(loaded.Repos) != workers {
			t.Fatalf("expected %d repos, got %d", workers, len(loaded.Repos))
		}
	})
}
