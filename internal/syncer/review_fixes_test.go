package syncer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modhanami/repokeep/internal/config"
)

func TestReviewFixesSyncer(t *testing.T) {
	ctx := context.Background()

	t.Run("Oversized skip tracked edit is not wiped when remote is ahead", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		cfg.MaxFileMB = 1
		cfg.LFSThresholdMB = 1
		cfg.OversizedPolicy = config.OversizedPolicySkip
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

		// Track a small file first and sync both clones.
		if err := os.WriteFile(filepath.Join(cloneA, "big.txt"), []byte("small\n"), 0o644); err != nil {
			t.Fatalf("write big.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A: %v", err)
		}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B: %v", err)
		}

		// Advance remote from cloneA on another file.
		if err := os.WriteFile(filepath.Join(cloneA, "other.txt"), []byte("remote change\n"), 0o644); err != nil {
			t.Fatalf("write other.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A2: %v", err)
		}

		// Make big.txt oversized in cloneB so oversized_policy=skip leaves it unstaged.
		bigContent := strings.Repeat("A", 1200*1024)
		if err := os.WriteFile(filepath.Join(cloneB, "big.txt"), []byte(bigContent), 0o644); err != nil {
			t.Fatalf("write oversized big.txt: %v", err)
		}

		rep, err := sB.SyncOnce(ctx, repoB, cfg)
		if err == nil || rep.State != StateNeedsAttention || rep.ConflictBranch != "" {
			t.Fatalf("expected pull error without conflict fallback, got rep=%+v err=%v", rep, err)
		}
		got, err := os.ReadFile(filepath.Join(cloneB, "big.txt"))
		if err != nil {
			t.Fatalf("read big.txt after failed pull: %v", err)
		}
		if len(got) != len(bigContent) {
			t.Fatalf("oversized tracked edit was lost! len=%d want=%d", len(got), len(bigContent))
		}
	})

	t.Run("Unborn pull_only repo initializes from populated remote", func(t *testing.T) {
		remote, _, _, r := setupTwoClones(t)
		unborn := filepath.Join(t.TempDir(), "unborn")
		if err := os.MkdirAll(unborn, 0o755); err != nil {
			t.Fatalf("mkdir unborn: %v", err)
		}
		if _, err := r.Run(ctx, unborn, 0, "init", "-b", "main"); err != nil {
			t.Fatalf("git init unborn: %v", err)
		}
		if _, err := r.Run(ctx, unborn, 0, "remote", "add", "origin", remote); err != nil {
			t.Fatalf("remote add: %v", err)
		}

		s := New(r)
		cfg := config.DefaultConfig()
		repo := config.RepoConfig{
			Name:     "unborn",
			Path:     unborn,
			Branch:   "main",
			Remote:   "origin",
			SyncMode: config.SyncModePullOnly,
		}
		dryRep, err := s.DryRun(ctx, repo, cfg)
		if err != nil || dryRep.WouldPullCommits == 0 {
			t.Fatalf("expected DryRun to detect remote commits on unborn branch, got rep=%+v err=%v", dryRep, err)
		}
		rep, err := s.SyncOnce(ctx, repo, cfg)
		if err != nil || !rep.Pulled || rep.State != StateSynced {
			t.Fatalf("expected SyncOnce to pull unborn branch, got rep=%+v err=%v", rep, err)
		}
		if _, err := os.Stat(filepath.Join(unborn, "notes.md")); err != nil {
			t.Fatalf("expected notes.md from remote after unborn pull: %v", err)
		}
	})

	t.Run("Failed post_pull hook remains pending and retries when behind is 0", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}

		if err := os.WriteFile(filepath.Join(cloneA, "update.md"), []byte("v1\n"), 0o644); err != nil {
			t.Fatalf("write update.md: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A: %v", err)
		}

		repoB := config.RepoConfig{
			Name:         "notes",
			Path:         cloneB,
			Branch:       "main",
			Remote:       "origin",
			PostPullHook: "exit 1",
		}
		rep1, err := sB.SyncOnce(ctx, repoB, cfg)
		if err == nil || rep1.State != StateNeedsAttention {
			t.Fatalf("expected first sync to fail post_pull hook, got rep=%+v err=%v", rep1, err)
		}
		// Next cycle has behind == 0, but hook is still pending and must still fail until fixed.
		rep2, err := sB.SyncOnce(ctx, repoB, cfg)
		if err == nil || rep2.State != StateNeedsAttention {
			t.Fatalf("expected second sync with behind=0 to retry failing post_pull hook, got rep=%+v err=%v", rep2, err)
		}

		// Fix hook -> next cycle succeeds and clears pending flag.
		repoB.PostPullHook = `echo "ok" > "hook ok.txt"`
		rep3, err := sB.SyncOnce(ctx, repoB, cfg)
		if err != nil || rep3.State != StateSynced || len(rep3.HooksRun) != 1 || rep3.HooksRun[0] != "post_pull" {
			t.Fatalf("expected third sync to complete pending post_pull hook, got rep=%+v err=%v", rep3, err)
		}
		if _, err := os.Stat(filepath.Join(cloneB, "hook ok.txt")); err != nil {
			t.Fatalf("expected quoted-path hook output file to exist: %v", err)
		}
	})

	t.Run("Nested ignore_globs consistent across DryRun and SyncOnce and pre-staged files", func(t *testing.T) {
		_, cloneA, _, r := setupTwoClones(t)
		s := New(r)
		cfg := config.DefaultConfig()
		cfg.IgnoreGlobs = append(cfg.IgnoreGlobs, "nested/*.dat")
		repo := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}

		if err := os.MkdirAll(filepath.Join(cloneA, "nested"), 0o755); err != nil {
			t.Fatalf("mkdir nested: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "nested", "debug.dat"), []byte("secret"), 0o644); err != nil {
			t.Fatalf("write nested/debug.dat: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "keep.md"), []byte("ok\n"), 0o644); err != nil {
			t.Fatalf("write keep.md: %v", err)
		}
		// Pre-stage the excluded file to verify StageAllExcluding unstages it.
		if err := r.StagePath(ctx, cloneA, "nested/debug.dat"); err != nil {
			t.Fatalf("pre-stage nested/debug.dat: %v", err)
		}

		dryRep, err := s.DryRun(ctx, repo, cfg)
		if err != nil {
			t.Fatalf("DryRun: %v", err)
		}
		for _, f := range dryRep.WouldCommitFiles {
			if f == "nested/debug.dat" {
				t.Fatalf("DryRun included nested-ignored file: %v", dryRep.WouldCommitFiles)
			}
		}

		rep, err := s.SyncOnce(ctx, repo, cfg)
		if err != nil || rep.State != StateSynced {
			t.Fatalf("SyncOnce: rep=%+v err=%v", rep, err)
		}
		res, err := r.Run(ctx, cloneA, 0, "show", "--name-only", "--pretty=format:", "HEAD")
		if err != nil {
			t.Fatalf("git show: %v", err)
		}
		if strings.Contains(res.Stdout, "nested/debug.dat") {
			t.Fatalf("excluded pre-staged file was committed: %s", res.Stdout)
		}
	})

	t.Run("ResolveKeepLocal applies deletions from conflict branch", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		sB.Now = func() time.Time { return time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC) }
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

		if err := os.WriteFile(filepath.Join(cloneA, "gone.txt"), []byte("initial\n"), 0o644); err != nil {
			t.Fatalf("write gone.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A: %v", err)
		}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B: %v", err)
		}

		// Remote edits gone.txt while local deletes it -> rebase conflict.
		if err := os.WriteFile(filepath.Join(cloneA, "gone.txt"), []byte("remote edit\n"), 0o644); err != nil {
			t.Fatalf("write remote edit: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A2: %v", err)
		}
		if err := os.Remove(filepath.Join(cloneB, "gone.txt")); err != nil {
			t.Fatalf("remove gone.txt in B: %v", err)
		}
		rep, err := sB.SyncOnce(ctx, repoB, cfg)
		if err != nil || rep.ConflictBranch == "" {
			t.Fatalf("expected conflict branch, got rep=%+v err=%v", rep, err)
		}

		if err := ResolveKeepLocal(ctx, r, repoB, rep.ConflictBranch); err != nil {
			t.Fatalf("ResolveKeepLocal: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cloneB, "gone.txt")); !os.IsNotExist(err) {
			t.Fatalf("expected gone.txt to be deleted after ResolveKeepLocal, stat err=%v", err)
		}
	})

	t.Run("Failed post_pull partial tracked output is not committed before hook retry", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}

		if err := os.WriteFile(filepath.Join(cloneA, "trigger.md"), []byte("v1\n"), 0o644); err != nil {
			t.Fatalf("write trigger.md: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A: %v", err)
		}

		// Hook writes partial.txt then fails.
		repoB := config.RepoConfig{
			Name:         "notes",
			Path:         cloneB,
			Branch:       "main",
			Remote:       "origin",
			PostPullHook: `echo partial > partial.txt && exit 1`,
		}
		if rep, err := sB.SyncOnce(ctx, repoB, cfg); err == nil || rep.State != StateNeedsAttention {
			t.Fatalf("expected post_pull hook failure, got rep=%+v err=%v", rep, err)
		}

		// Retry with a still-failing hook: partial.txt must NOT be committed while hook is still failing.
		if rep, err := sB.SyncOnce(ctx, repoB, cfg); err == nil || rep.CommittedFiles != 0 {
			t.Fatalf("expected failed post_pull retry not to commit partial.txt, got rep=%+v err=%v", rep, err)
		}

		// Fix hook -> hook finishes, then partial.txt is committed and pushed cleanly.
		repoB.PostPullHook = `echo done > partial.txt`
		rep3, err := sB.SyncOnce(ctx, repoB, cfg)
		if err != nil || rep3.State != StateSynced || !rep3.Pushed {
			t.Fatalf("expected clean recovery and push after hook fix, got rep=%+v err=%v", rep3, err)
		}
	})
}
