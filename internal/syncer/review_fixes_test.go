package syncer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/gitexec"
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

	t.Run("InterruptedPullRecovery", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}

		if err := os.WriteFile(filepath.Join(cloneA, "incoming.txt"), []byte("hello\n"), 0o644); err != nil {
			t.Fatalf("write incoming.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A: %v", err)
		}

		// Install a slow post-merge hook in cloneB that signals when fast-forward merge advances HEAD.
		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		hooksDir := filepath.Join(gitDirB, "test-hooks")
		if err := os.MkdirAll(hooksDir, 0o755); err != nil {
			t.Fatalf("mkdir hooks: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "config", "core.hooksPath", hooksDir); err != nil {
			t.Fatalf("set core.hooksPath: %v", err)
		}
		markerPath := filepath.ToSlash(filepath.Join(gitDirB, "post-merge.started"))
		hookScript := "#!/bin/sh\necho started > \"" + markerPath + "\"\nsleep 2\n"
		postMergeHook := filepath.Join(hooksDir, "post-merge")
		if err := os.WriteFile(postMergeHook, []byte(hookScript), 0o755); err != nil {
			t.Fatalf("write post-merge hook: %v", err)
		}

		repoB := config.RepoConfig{
			Name:         "notes",
			Path:         cloneB,
			Branch:       "main",
			Remote:       "origin",
			PostPullHook: "echo ok > post_pull_recovered.txt",
		}
		pullCtx, cancelPull := context.WithCancel(ctx)
		type syncOut struct {
			rep SyncReport
			err error
		}
		doneCh := make(chan syncOut, 1)
		go func() {
			rep, err := sB.SyncOnce(pullCtx, repoB, cfg)
			doneCh <- syncOut{rep: rep, err: err}
		}()

		deadline := time.Now().Add(10 * time.Second)
		started := false
		for time.Now().Before(deadline) {
			if _, statErr := os.Stat(markerPath); statErr == nil {
				started = true
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !started {
			cancelPull()
			<-doneCh
			t.Fatal("timed out waiting for post-merge hook marker")
		}
		cancelPull()
		res := <-doneCh
		if res.err == nil {
			t.Fatalf("expected canceled pull error, got nil (rep=%+v)", res.rep)
		}

		// Remove native slow hook, then verify next sync runs PostPullHook even though behind==0 now.
		_ = os.Remove(postMergeHook)
		_, _ = r.Run(ctx, cloneB, r.LocalTimeout, "config", "--unset", "core.hooksPath")
		rep2, err := sB.SyncOnce(ctx, repoB, cfg)
		if err != nil || rep2.State != StateSynced {
			t.Fatalf("recovery SyncOnce failed: rep=%+v err=%v", rep2, err)
		}
		if !containsString(rep2.HooksRun, "post_pull") {
			t.Fatalf("expected post_pull hook on recovery, got HooksRun=%v", rep2.HooksRun)
		}
	})

	t.Run("ManualCommitSkipsPostPullHook", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfgA := config.DefaultConfig()
		cfgB := config.DefaultConfig()
		cfgB.SyncMode = config.SyncModePullOnly
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}

		if err := os.WriteFile(filepath.Join(cloneA, "remote.txt"), []byte("remote\n"), 0o644); err != nil {
			t.Fatalf("write remote.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfgA); err != nil {
			t.Fatalf("sync A: %v", err)
		}
		if _, err := r.Fetch(ctx, cloneB, "origin", "main"); err != nil {
			t.Fatalf("fetch B: %v", err)
		}
		fromHead, err := r.RevParseHead(ctx, cloneB)
		if err != nil {
			t.Fatalf("RevParseHead B: %v", err)
		}
		targetHead, err := r.RevParse(ctx, cloneB, "refs/remotes/origin/main")
		if err != nil {
			t.Fatalf("RevParse target: %v", err)
		}
		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		if _, err := updatePendingState(ctx, gitDirB, func(st *pendingSyncState) {
			st.PullAttemptID = "attempt-manual-commit"
			st.PullAttemptFromHead = fromHead
			st.PullAttemptTargetHead = targetHead
			st.PullAttemptWantPostPull = true
		}); err != nil {
			t.Fatalf("updatePendingState: %v", err)
		}

		// Simulate manual local commit on pinned branch without incorporating targetHead.
		if err := os.WriteFile(filepath.Join(cloneB, "manual.txt"), []byte("local\n"), 0o644); err != nil {
			t.Fatalf("write manual.txt: %v", err)
		}
		if err := r.StagePath(ctx, cloneB, "manual.txt"); err != nil {
			t.Fatalf("StagePath manual.txt: %v", err)
		}
		if err := r.Commit(ctx, cloneB, "manual local commit"); err != nil {
			t.Fatalf("Commit manual.txt: %v", err)
		}
		// Keep a dirty untracked file so pull_only pauses before pulling remote.txt.
		if err := os.WriteFile(filepath.Join(cloneB, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
			t.Fatalf("write dirty.txt: %v", err)
		}
		repoB := config.RepoConfig{
			Name:         "notes",
			Path:         cloneB,
			Branch:       "main",
			Remote:       "origin",
			PostPullHook: "echo spurious > spurious_hook.txt",
		}
		rep, err := sB.SyncOnce(ctx, repoB, cfgB)
		if err != nil || rep.State != StatePaused {
			t.Fatalf("expected auto-paused pull_only without running post_pull, got rep=%+v err=%v", rep, err)
		}
		if containsString(rep.HooksRun, "post_pull") {
			t.Fatalf("expected no post_pull hook after manual commit, got HooksRun=%v", rep.HooksRun)
		}
	})

	t.Run("ResolveKeepLocalMetadata", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("base\n"), 0o644); err != nil {
			t.Fatalf("write doc.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A: %v", err)
		}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("remote version\n"), 0o644); err != nil {
			t.Fatalf("write remote version: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A2: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneB, "doc.txt"), []byte("local version\n"), 0o644); err != nil {
			t.Fatalf("write local version: %v", err)
		}
		rep, err := sB.SyncOnce(ctx, repoB, cfg)
		if err != nil || rep.ConflictBranch == "" {
			t.Fatalf("expected conflict branch, got rep=%+v err=%v", rep, err)
		}

		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		conflictSHA, err := r.RevParse(ctx, cloneB, "refs/heads/"+rep.ConflictBranch)
		if err != nil {
			t.Fatalf("RevParse conflict branch: %v", err)
		}
		pushURLs, err := r.RemotePushURLs(ctx, cloneB, repoB.Remote)
		if err != nil || len(pushURLs) != 1 {
			t.Fatalf("RemotePushURLs: urls=%v err=%v", pushURLs, err)
		}
		pushDestID := gitexec.RemoteDestinationID(pushURLs[0])

		// Verify conditional lease refuses deleting a modified remote conflict branch
		// while preserving PendingPostPull.
		if _, err := updatePendingState(ctx, gitDirB, func(st *pendingSyncState) {
			st.PendingPostPull = true
			st.PendingDeleteConflict = &pendingConflictCleanup{
				Branch:     rep.ConflictBranch,
				Remote:     repoB.Remote,
				PushDestID: pushDestID,
				BranchSHA:  conflictSHA,
				PinnedRef:  repoB.Branch,
			}
		}); err != nil {
			t.Fatalf("updatePendingState exact: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.NetworkTimeout, "push", "-f", repoB.Remote, "HEAD:refs/heads/"+rep.ConflictBranch); err != nil {
			t.Fatalf("tamper remote conflict branch: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, rep.ConflictBranch); err == nil {
			t.Fatal("expected ResolveKeepLocal to refuse deleting remote conflict branch whose SHA changed")
		}

		// Restore remote conflict branch to conflictSHA, mark stale PushDestID/BranchSHA so full
		// resolution re-applies local version instead of blind resume, and verify PendingPostPull survives.
		if _, err := r.Run(ctx, cloneB, r.NetworkTimeout, "push", "-f", repoB.Remote, "refs/heads/"+rep.ConflictBranch+":refs/heads/"+rep.ConflictBranch); err != nil {
			t.Fatalf("restore remote conflict branch: %v", err)
		}
		if _, err := updatePendingState(ctx, gitDirB, func(st *pendingSyncState) {
			st.PendingDeleteConflict = &pendingConflictCleanup{
				Branch:     rep.ConflictBranch,
				Remote:     repoB.Remote,
				PushDestID: pushDestID + "-stale",
				BranchSHA:  "0000000000000000000000000000000000000000",
				PinnedRef:  repoB.Branch,
			}
		}); err != nil {
			t.Fatalf("updatePendingState stale metadata: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, rep.ConflictBranch); err != nil {
			t.Fatalf("ResolveKeepLocal after stale metadata: %v", err)
		}
		gotDoc, err := os.ReadFile(filepath.Join(cloneB, "doc.txt"))
		if err != nil {
			t.Fatalf("read doc.txt: %v", err)
		}
		if strings.TrimSpace(string(gotDoc)) != "local version" {
			t.Fatalf("expected full resolution to apply local version, got %q", string(gotDoc))
		}
		gotSt, err := loadPendingState(ctx, gitDirB)
		if err != nil {
			t.Fatalf("loadPendingState: %v", err)
		}
		if !gotSt.PendingPostPull {
			t.Fatal("expected ResolveKeepLocal to preserve PendingPostPull=true")
		}
		if gotSt.PendingDeleteConflict != nil {
			t.Fatalf("expected PendingDeleteConflict cleared, got %+v", gotSt.PendingDeleteConflict)
		}
	})

	t.Run("LegacyPendingCleanup", func(t *testing.T) {
		dir := t.TempDir()
		raw := `{"pending_post_pull":true,"pending_delete_conflict":"sync-conflict/legacy-branch"}`
		if err := os.WriteFile(filepath.Join(dir, pendingStateFileName), []byte(raw), 0o644); err != nil {
			t.Fatalf("write legacy state: %v", err)
		}
		st, err := loadPendingState(ctx, dir)
		if err != nil {
			t.Fatalf("loadPendingState legacy: %v", err)
		}
		if !st.PendingPostPull {
			t.Fatal("expected PendingPostPull=true preserved")
		}
		if st.PendingDeleteConflict == nil || st.PendingDeleteConflict.Branch != "sync-conflict/legacy-branch" {
			t.Fatalf("unexpected decoded legacy cleanup: %+v", st.PendingDeleteConflict)
		}
		if st.PendingDeleteConflict.matches(pendingConflictCleanup{
			Branch:     "sync-conflict/legacy-branch",
			Remote:     "origin",
			PushDestID: "sha256:abc",
			BranchSHA:  "123",
			PinnedRef:  "main",
		}) {
			t.Fatal("legacy string cleanup state must never authorize blind delete")
		}

		// Legacy remote_url object format: resumes safely on matching single-URL remote without replaying tree.
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}
		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("base\n"), 0o644); err != nil {
			t.Fatalf("write doc.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A: %v", err)
		}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("remote\n"), 0o644); err != nil {
			t.Fatalf("write remote: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A2: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneB, "doc.txt"), []byte("local-old\n"), 0o644); err != nil {
			t.Fatalf("write local-old: %v", err)
		}
		rep, err := sB.SyncOnce(ctx, repoB, cfg)
		if err != nil || rep.ConflictBranch == "" {
			t.Fatalf("expected conflict branch, got rep=%+v err=%v", rep, err)
		}
		// Advance pinned branch after conflict so replaying local-old would clobber newer remote work.
		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("newer-main\n"), 0o644); err != nil {
			t.Fatalf("write newer-main: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A3: %v", err)
		}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B2: %v", err)
		}
		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		conflictSHA, err := r.RevParse(ctx, cloneB, "refs/heads/"+rep.ConflictBranch)
		if err != nil {
			t.Fatalf("RevParse conflict: %v", err)
		}
		fetchURL, err := r.RemoteURL(ctx, cloneB, repoB.Remote)
		if err != nil {
			t.Fatalf("RemoteURL: %v", err)
		}
		// Write legacy object containing remote_url (mismatching first -> refuses replay and preserves backup).
		badLegacy := `{"pending_delete_conflict":{"branch":"` + rep.ConflictBranch + `","remote":"origin","remote_url":"https://other.invalid/repo.git","branch_sha":"` + conflictSHA + `","pinned_ref":"main"}}`
		if err := os.WriteFile(filepath.Join(gitDirB, pendingStateFileName), []byte(badLegacy), 0o644); err != nil {
			t.Fatalf("write mismatched legacy state: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, rep.ConflictBranch); err == nil {
			t.Fatal("expected mismatched legacy record to refuse replay and keep backup")
		}
		// Now write matching legacy remote_url record -> resumes cleanup without replaying local-old over newer-main.
		goodLegacy := `{"pending_delete_conflict":{"branch":"` + rep.ConflictBranch + `","remote":"origin","remote_url":"` + strings.ReplaceAll(fetchURL, `\`, `\\`) + `","branch_sha":"` + conflictSHA + `","pinned_ref":"main"}}`
		if err := os.WriteFile(filepath.Join(gitDirB, pendingStateFileName), []byte(goodLegacy), 0o644); err != nil {
			t.Fatalf("write matching legacy state: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, rep.ConflictBranch); err != nil {
			t.Fatalf("expected matching legacy remote_url cleanup to succeed: %v", err)
		}
		docAfter, err := os.ReadFile(filepath.Join(cloneB, "doc.txt"))
		if err != nil {
			t.Fatalf("read doc.txt: %v", err)
		}
		if strings.TrimSpace(string(docAfter)) != "newer-main" {
			t.Fatalf("expected resumed legacy cleanup NOT to overwrite newer-main, got %q", string(docAfter))
		}
	})

	t.Run("DestIDAndHiddenRefDenyDeletes", func(t *testing.T) {
		bareDir, cloneA, cloneB, r := setupTwoClones(t)
		_ = cloneA
		secretURL := "https://alice:super-secret-token@example.com/org/repo.git?token=secret#frag"
		idWithSecret := gitexec.RemoteDestinationID(secretURL)
		idPlain := gitexec.RemoteDestinationID("https://example.com/org/repo.git")
		if strings.Contains(idWithSecret, "super-secret-token") || strings.Contains(idWithSecret, "alice") {
			t.Fatalf("destination ID leaked credential: %q", idWithSecret)
		}
		if idWithSecret != idPlain {
			t.Fatalf("expected credential-stripped HTTP IDs to match: %q vs %q", idWithSecret, idPlain)
		}
		if gitexec.RemoteDestinationID("ssh://alice:pw@host/repo.git") != gitexec.RemoteDestinationID("ssh://alice@host/repo.git") {
			t.Fatal("expected ssh:// URL to keep username and strip password")
		}
		if gitexec.RemoteDestinationID("alice@host:repo.git") == gitexec.RemoteDestinationID("bob@host:repo.git") {
			t.Fatal("expected distinct IDs for different SSH accounts")
		}
		if gitexec.RemoteDestinationID("git@github.com:org/repo.git") == gitexec.RemoteDestinationID("github.com:org/repo.git") {
			t.Fatal("expected SSH account-prefixed SCP URL to differ from host-only SCP URL")
		}

		// Hidden refs + receive.denyDeletes on remote must fail ResolveKeepLocal and retain local backup.
		sB := New(r)
		cfg := config.DefaultConfig()
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B: %v", err)
		}
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "receive.denyDeletes", "true"); err != nil {
			t.Fatalf("set denyDeletes: %v", err)
		}
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "uploadpack.hideRefs", "refs/heads/sync-conflict/"); err != nil {
			t.Fatalf("set hideRefs: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "branch", "sync-conflict/deny-test"); err != nil {
			t.Fatalf("create local branch: %v", err)
		}
		if _, err := r.Push(ctx, cloneB, "origin", "sync-conflict/deny-test"); err != nil {
			t.Fatalf("push conflict branch: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, "sync-conflict/deny-test"); err == nil {
			t.Fatal("expected ResolveKeepLocal to fail when remote denies deletes even if ref is hidden")
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, "sync-conflict/deny-test"); err != nil || !exists {
			t.Fatalf("expected local conflict branch retained on failed remote delete (exists=%v err=%v)", exists, err)
		}

		// Multi-pushurl remote refuses ambiguous cleanup.
		secondBare := filepath.Join(t.TempDir(), "second.git")
		if _, err := r.Run(ctx, "", r.LocalTimeout, "init", "--bare", secondBare); err != nil {
			t.Fatalf("init second bare: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "remote", "set-url", "--push", "--add", "origin", bareDir); err != nil {
			t.Fatalf("add pushurl 1: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "remote", "set-url", "--push", "--add", "origin", secondBare); err != nil {
			t.Fatalf("add pushurl 2: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, "sync-conflict/deny-test"); err == nil || !strings.Contains(err.Error(), "push URLs") {
			t.Fatalf("expected ambiguous multi-pushurl error, got %v", err)
		}
	})

	t.Run("AttemptOwnershipAndForkPoint", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		headB, err := r.RevParseHead(ctx, cloneB)
		if err != nil {
			t.Fatalf("RevParseHead B: %v", err)
		}
		if _, err := updatePendingState(ctx, gitDirB, func(st *pendingSyncState) {
			st.PullAttemptID = "attempt-2"
			st.PullAttemptFromHead = headB
			st.PullAttemptTargetHead = headB
			st.PullAttemptWantPostPull = true
		}); err != nil {
			t.Fatalf("seed attempt-2: %v", err)
		}
		var out pendingSyncState
		if err := sB.reconcilePullAttempt(ctx, cloneB, gitDirB, &out, "attempt-1", headB, headB, true); err != nil {
			t.Fatalf("reconcilePullAttempt mismatch ID: %v", err)
		}
		st, err := loadPendingState(ctx, gitDirB)
		if err != nil {
			t.Fatalf("loadPendingState: %v", err)
		}
		if st.PullAttemptID != "attempt-2" {
			t.Fatalf("expected attempt-2 to remain untouched, got %+v", st)
		}
		if _, err := updatePendingState(ctx, gitDirB, func(s *pendingSyncState) {
			s.PullAttemptID = ""
			s.PullAttemptFromHead = ""
			s.PullAttemptTargetHead = ""
			s.PullAttemptWantPostPull = false
		}); err != nil {
			t.Fatalf("clear seeded attempt: %v", err)
		}

		// Fork-point rebase: A -> B pushed, B adds local L, A rewrites B -> C with reset --hard + push -f.
		// SyncOnce in B must replay only L onto C without resurrecting dropped commit B.
		if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
			t.Fatalf("write b.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A (B): %v", err)
		}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B (B): %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneB, "local.txt"), []byte("local L\n"), 0o644); err != nil {
			t.Fatalf("write local.txt: %v", err)
		}
		if err := r.StagePath(ctx, cloneB, "local.txt"); err != nil {
			t.Fatalf("stage local.txt: %v", err)
		}
		if err := r.Commit(ctx, cloneB, "local L"); err != nil {
			t.Fatalf("commit local L: %v", err)
		}
		if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
			t.Fatalf("reset cloneA back to A: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "c.txt"), []byte("new C\n"), 0o644); err != nil {
			t.Fatalf("write c.txt: %v", err)
		}
		if err := r.StagePath(ctx, cloneA, "c.txt"); err != nil {
			t.Fatalf("stage c.txt: %v", err)
		}
		if err := r.Commit(ctx, cloneA, "new C"); err != nil {
			t.Fatalf("commit C: %v", err)
		}
		if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main"); err != nil {
			t.Fatalf("force push C: %v", err)
		}
		repFP, err := sB.SyncOnce(ctx, repoB, cfg)
		if err != nil || repFP.State != StateSynced {
			t.Fatalf("fork-point SyncOnce failed: rep=%+v err=%v", repFP, err)
		}
		if _, err := os.Stat(filepath.Join(cloneB, "b.txt")); !os.IsNotExist(err) {
			t.Fatalf("expected dropped commit b.txt not to be replayed, stat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(cloneB, "c.txt")); err != nil {
			t.Fatalf("expected c.txt present, err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(cloneB, "local.txt")); err != nil {
			t.Fatalf("expected local.txt replayed, err=%v", err)
		}

		// InitUnbornBranch refuses to reset a branch that already acquired a commit.
		if _, err := r.InitUnbornBranch(ctx, cloneB, "main", headB); err == nil {
			t.Fatal("expected InitUnbornBranch to refuse existing branch")
		}
	})

	t.Run("StateLockCancel", func(t *testing.T) {
		dir := t.TempDir()
		canceledCtx, cancelNow := context.WithCancel(ctx)
		cancelNow()
		callbackRan := false
		_, err := updatePendingState(canceledCtx, dir, func(s *pendingSyncState) {
			callbackRan = true
			s.PendingPostPull = true
		})
		if !errors.Is(err, context.Canceled) || callbackRan {
			t.Fatalf("expected context.Canceled without running callback, err=%v ran=%v", err, callbackRan)
		}

		errCh := make(chan error, 1)
		releaseCh := make(chan struct{})
		readyCh := make(chan struct{})
		go func() {
			errCh <- withStateLock(ctx, dir, true, func() error {
				close(readyCh)
				<-releaseCh
				return nil
			})
		}()
		select {
		case <-readyCh:
		case holderErr := <-errCh:
			t.Fatalf("holder failed to acquire state lock: %v", holderErr)
		}

		start := time.Now()
		waitCtx, cancelWait := context.WithTimeout(ctx, 150*time.Millisecond)
		defer cancelWait()
		_, waitErr := updatePendingState(waitCtx, dir, func(s *pendingSyncState) {
			s.PendingPostPull = true
		})
		elapsed := time.Since(start)
		close(releaseCh)
		if holderErr := <-errCh; holderErr != nil {
			t.Fatalf("holder unlock/execution error: %v", holderErr)
		}
		if !errors.Is(waitErr, context.DeadlineExceeded) {
			t.Fatalf("expected wrapped context.DeadlineExceeded, got %v", waitErr)
		}
		if elapsed >= 2*time.Second {
			t.Fatalf("expected bounded deadline wait < 2s, took %v", elapsed)
		}
	})
}
