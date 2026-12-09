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
		// Simulate a prior published conflict resolution so the resolved tree is in origin/main history,
		// then advance pinned branch further with newer-main.
		if err := r.CheckoutTree(ctx, cloneB, rep.ConflictBranch); err != nil {
			t.Fatalf("checkout conflict tree: %v", err)
		}
		if err := r.Commit(ctx, cloneB, "resolve(conflict): prior publish"); err != nil {
			t.Fatalf("commit conflict resolution: %v", err)
		}
		if _, err := r.Push(ctx, cloneB, repoB.Remote, repoB.Branch); err != nil {
			t.Fatalf("push conflict resolution: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A pull resolution: %v", err)
		}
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

	t.Run("DestIDLocalPathAndV1SSH", func(t *testing.T) {
		for _, pair := range [][2]string{
			{"./mirror:one@disk/repo.git", "./mirror@disk/repo.git"},
			{"../mirror:one@disk/repo.git", "../mirror@disk/repo.git"},
			{"/tmp/mirror:one@disk/repo.git", "/tmp/mirror@disk/repo.git"},
		} {
			if gitexec.IsSSHRemoteURL(pair[0]) {
				t.Fatalf("expected local path %q not to classify as SSH remote", pair[0])
			}
			idA := gitexec.RemoteDestinationID(pair[0])
			idB := gitexec.RemoteDestinationID(pair[1])
			if !strings.HasPrefix(idA, "v3:sha256:") {
				t.Fatalf("expected v3:sha256 prefix, got %q", idA)
			}
			if idA == idB {
				t.Fatalf("local path colon stripped: %q matched %q", pair[0], pair[1])
			}
		}
		for _, pair := range [][2]string{
			{"mirror:one@disk/repo.git", "mirror@disk/repo.git"},
			{"mirror:dir@sub:repo.git", "mirror@sub:repo.git"},
		} {
			if !gitexec.IsSSHRemoteURL(pair[0]) {
				t.Fatalf("expected SCP remote %q to classify as SSH", pair[0])
			}
			idA := gitexec.RemoteDestinationID(pair[0])
			idB := gitexec.RemoteDestinationID(pair[1])
			if idA == idB {
				t.Fatalf("SCP path mutated across destinations: %q matched %q", pair[0], pair[1])
			}
		}
		if !gitexec.IsSSHRemoteURL("ssh://alice@host/repo.git") || !gitexec.IsSSHRemoteURL("git@github.com:org/repo.git") {
			t.Fatal("expected ssh:// and SCP remotes to be recognized as SSH")
		}
		v1Secret := gitexec.RemoteDestinationIDLegacyV1("https://alice:pw@example.com/org/repo.git?x=1#y")
		v1Plain := gitexec.RemoteDestinationIDLegacyV1("https://example.com/org/repo.git")
		if !strings.HasPrefix(v1Plain, "sha256:") || v1Secret != v1Plain {
			t.Fatalf("unexpected v1 HTTP IDs: %q vs %q", v1Secret, v1Plain)
		}

		// Legacy v1 (sha256:...) SSH cleanup record must be refused and keep local backup intact.
		bareDir, cloneA, cloneB, r := setupTwoClones(t)
		sshURL := "ssh://git@example.invalid/org/repo.git"
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "remote", "set-url", "--push", "origin", sshURL); err != nil {
			t.Fatalf("set ssh push url: %v", err)
		}
		conflictBranch := "sync-conflict/v1-ssh"
		if err := r.CreateBranch(ctx, cloneB, conflictBranch); err != nil {
			t.Fatalf("create conflict branch: %v", err)
		}
		conflictSHA, err := r.RevParse(ctx, cloneB, "refs/heads/"+conflictBranch)
		if err != nil {
			t.Fatalf("RevParse conflict branch: %v", err)
		}
		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		if _, err := updatePendingState(ctx, gitDirB, func(st *pendingSyncState) {
			st.PendingDeleteConflict = &pendingConflictCleanup{
				Branch:     conflictBranch,
				Remote:     "origin",
				PushDestID: gitexec.RemoteDestinationIDLegacyV1(sshURL),
				BranchSHA:  conflictSHA,
				PinnedRef:  "main",
			}
		}); err != nil {
			t.Fatalf("seed legacy v1 ssh state: %v", err)
		}
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err == nil {
			t.Fatal("expected legacy v1 SSH cleanup record to be refused")
		}
		// Legacy v2 SCP cleanup record must also be refused before replay.
		scpPushURL := "mirror:dir@sub:repo.git"
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "remote", "set-url", "--push", "origin", scpPushURL); err != nil {
			t.Fatalf("set scp push url: %v", err)
		}
		if _, err := updatePendingState(ctx, gitDirB, func(st *pendingSyncState) {
			st.PendingDeleteConflict = &pendingConflictCleanup{
				Branch:     conflictBranch,
				Remote:     "origin",
				PushDestID: gitexec.RemoteDestinationIDLegacyV2("mirror@sub:repo.git"),
				BranchSHA:  conflictSHA,
				PinnedRef:  "main",
			}
		}); err != nil {
			t.Fatalf("seed legacy v2 scp state: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err == nil {
			t.Fatal("expected legacy v2 SCP cleanup record to be refused")
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, conflictBranch); err != nil || !exists {
			t.Fatalf("expected local conflict backup preserved (exists=%v err=%v)", exists, err)
		}

		// Local v1 record with replacement branch history (resolved tree absent) must be refused and keep backup.
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "remote", "set-url", "--push", "origin", bareDir); err != nil {
			t.Fatalf("restore bare push url: %v", err)
		}
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("newer-after-v1\n"), 0o644); err != nil {
			t.Fatalf("write newer-after-v1: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A newer: %v", err)
		}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B newer: %v", err)
		}
		if _, err := r.Push(ctx, cloneB, "origin", conflictBranch); err != nil {
			t.Fatalf("push local conflict branch: %v", err)
		}
		if _, err := r.Run(ctx, cloneA, r.LocalTimeout, "checkout", "--orphan", "replacement"); err != nil {
			t.Fatalf("create orphan replacement: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("replaced\n"), 0o644); err != nil {
			t.Fatalf("write replaced: %v", err)
		}
		if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
			t.Fatalf("stage replaced: %v", err)
		}
		if err := r.Commit(ctx, cloneA, "replacement root"); err != nil {
			t.Fatalf("commit replacement: %v", err)
		}
		if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "replacement:main"); err != nil {
			t.Fatalf("force-push replacement: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.NetworkTimeout, "fetch", "origin", "main"); err != nil {
			t.Fatalf("fetch replacement: %v", err)
		}
		if err := r.ResetHard(ctx, cloneB, "origin/main"); err != nil {
			t.Fatalf("reset cloneB to replacement: %v", err)
		}
		if _, err := updatePendingState(ctx, gitDirB, func(st *pendingSyncState) {
			st.PendingDeleteConflict = &pendingConflictCleanup{
				Branch:     conflictBranch,
				Remote:     "origin",
				PushDestID: gitexec.RemoteDestinationIDLegacyV1(bareDir),
				BranchSHA:  conflictSHA,
				PinnedRef:  "main",
			}
		}); err != nil {
			t.Fatalf("seed replacement v1 state: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err == nil {
			t.Fatal("expected replacement branch without conflict tree in lineage to refuse v1 cleanup")
		}

		// Now restore published lineage containing the conflict tree -> local bare v1 migration completes cleanly.
		if _, err := r.Run(ctx, cloneA, r.LocalTimeout, "checkout", "main"); err != nil {
			t.Fatalf("checkout main on cloneA: %v", err)
		}
		if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main:main"); err != nil {
			t.Fatalf("restore origin/main: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.NetworkTimeout, "fetch", "origin", "main"); err != nil {
			t.Fatalf("fetch restored origin/main: %v", err)
		}
		if err := r.ResetHard(ctx, cloneB, "origin/main"); err != nil {
			t.Fatalf("reset cloneB to restored main: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err != nil {
			t.Fatalf("expected unambiguous local bare v1 migration to finish cleanup: %v", err)
		}
		docAfter, err := os.ReadFile(filepath.Join(cloneB, "doc.txt"))
		if err != nil {
			t.Fatalf("read doc.txt: %v", err)
		}
		if strings.TrimSpace(string(docAfter)) != "newer-after-v1" {
			t.Fatalf("expected migrated local v1 cleanup NOT to replay old conflict tree, got %q", string(docAfter))
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, conflictBranch); err != nil || exists {
			t.Fatalf("expected conflict branch deleted after v1 migration (exists=%v err=%v)", exists, err)
		}
	})

	t.Run("ResumedDeleteAlreadyGone", func(t *testing.T) {
		bareDir, cloneA, cloneB, r := setupTwoClones(t)
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}
		conflictBranch := "sync-conflict/gone"
		if err := r.CreateBranch(ctx, cloneB, conflictBranch); err != nil {
			t.Fatalf("create conflict branch: %v", err)
		}
		conflictSHA, err := r.RevParse(ctx, cloneB, "refs/heads/"+conflictBranch)
		if err != nil {
			t.Fatalf("RevParse conflict branch: %v", err)
		}
		if _, err := r.Push(ctx, cloneB, "origin", conflictBranch); err != nil {
			t.Fatalf("push conflict branch: %v", err)
		}
		pushURLs, err := r.RemotePushURLs(ctx, cloneB, repoB.Remote)
		if err != nil || len(pushURLs) != 1 {
			t.Fatalf("RemotePushURLs: %v %v", pushURLs, err)
		}
		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		if _, err := updatePendingState(ctx, gitDirB, func(st *pendingSyncState) {
			st.PendingDeleteConflict = &pendingConflictCleanup{
				Branch:     conflictBranch,
				Remote:     repoB.Remote,
				PushDestID: gitexec.RemoteDestinationID(pushURLs[0]),
				BranchSHA:  conflictSHA,
				PinnedRef:  repoB.Branch,
			}
		}); err != nil {
			t.Fatalf("seed resumed cleanup state: %v", err)
		}

		// With denyDeletes + hideRefs enabled and branch still present on remote, even resumed cleanup must fail.
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "receive.denyDeletes", "true"); err != nil {
			t.Fatalf("set denyDeletes: %v", err)
		}
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "uploadpack.hideRefs", "refs/heads/sync-conflict/"); err != nil {
			t.Fatalf("set hideRefs: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err == nil {
			t.Fatal("expected resumed ResolveKeepLocal to fail when remote denies delete with hidden refs")
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, conflictBranch); err != nil || !exists {
			t.Fatalf("expected local conflict backup retained (exists=%v err=%v)", exists, err)
		}

		// Restore delete permission, verify hidden ref with stale info does NOT count as proof of deletion when RemoteDeleted==false.
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "--unset", "receive.denyDeletes"); err != nil {
			t.Fatalf("unset denyDeletes: %v", err)
		}
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "--unset", "uploadpack.hideRefs"); err != nil {
			t.Fatalf("unset hideRefs: %v", err)
		}
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "receive.hideRefs", "refs/heads/sync-conflict/"); err != nil {
			t.Fatalf("set receive.hideRefs: %v", err)
		}
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "uploadpack.hideRefs", "refs/heads/sync-conflict/"); err != nil {
			t.Fatalf("set uploadpack.hideRefs: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err == nil {
			t.Fatal("expected hidden ref producing stale info + !exists NOT to clear local backup when RemoteDeleted is false")
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, conflictBranch); err != nil || !exists {
			t.Fatalf("expected local conflict backup preserved under hidden ref (exists=%v err=%v)", exists, err)
		}
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "--unset", "receive.hideRefs"); err != nil {
			t.Fatalf("unset receive.hideRefs: %v", err)
		}
		if _, err := r.Run(ctx, bareDir, r.LocalTimeout, "config", "--unset", "uploadpack.hideRefs"); err != nil {
			t.Fatalf("unset uploadpack.hideRefs: %v", err)
		}

		// Force-replacing origin/main without conflictBranch tree causes even exact v3 resume to refuse deleting local backup.
		if err := r.DeleteRef(ctx, bareDir, "refs/heads/"+conflictBranch); err != nil {
			t.Fatalf("delete bare conflict ref: %v", err)
		}
		if _, err := r.Run(ctx, cloneA, r.LocalTimeout, "checkout", "--orphan", "replacement"); err != nil {
			t.Fatalf("create orphan replacement: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("withdrawn\n"), 0o644); err != nil {
			t.Fatalf("write withdrawn: %v", err)
		}
		if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
			t.Fatalf("stage withdrawn: %v", err)
		}
		if err := r.Commit(ctx, cloneA, "withdrawn root"); err != nil {
			t.Fatalf("commit withdrawn: %v", err)
		}
		if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "replacement:main"); err != nil {
			t.Fatalf("force-push replacement: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.NetworkTimeout, "fetch", "origin", "main"); err != nil {
			t.Fatalf("fetch replacement: %v", err)
		}
		if err := r.ResetHard(ctx, cloneB, "origin/main"); err != nil {
			t.Fatalf("reset cloneB to replacement: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err == nil {
			t.Fatal("expected exact v3 resume to refuse cleanup when resolved tree was withdrawn from pinned branch")
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, conflictBranch); err != nil || !exists {
			t.Fatalf("expected local conflict backup preserved after withdrawn resolution (exists=%v err=%v)", exists, err)
		}
		if _, err := r.Run(ctx, cloneA, r.LocalTimeout, "checkout", "main"); err != nil {
			t.Fatalf("checkout main on cloneA: %v", err)
		}
		if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main:main"); err != nil {
			t.Fatalf("restore origin/main: %v", err)
		}
		if _, err := r.Run(ctx, cloneB, r.NetworkTimeout, "fetch", "origin", "main"); err != nil {
			t.Fatalf("fetch restored origin/main: %v", err)
		}
		if err := r.ResetHard(ctx, cloneB, "origin/main"); err != nil {
			t.Fatalf("reset cloneB to restored main: %v", err)
		}

		// Genuine out-of-band remote deletion with RemoteDeleted==false and valid publication recovers via absence-conditioned lease probe.
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err != nil {
			t.Fatalf("expected absence-conditioned lease retry to complete when remote branch is genuinely gone: %v", err)
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, conflictBranch); err != nil || exists {
			t.Fatalf("expected local conflict branch deleted (exists=%v err=%v)", exists, err)
		}
		st, err := loadPendingState(ctx, gitDirB)
		if err != nil {
			t.Fatalf("loadPendingState: %v", err)
		}
		if st.PendingDeleteConflict != nil {
			t.Fatalf("expected PendingDeleteConflict cleared, got %+v", st.PendingDeleteConflict)
		}
		movedBranch := "sync-conflict/moved"
		if err := r.CreateBranch(ctx, cloneB, movedBranch); err != nil {
			t.Fatalf("create moved branch: %v", err)
		}
		movedSHA, err := r.RevParse(ctx, cloneB, "refs/heads/"+movedBranch)
		if err != nil {
			t.Fatalf("RevParse moved branch: %v", err)
		}
		if err := r.DeleteLocalBranchIfMatch(ctx, cloneB, movedBranch, "0000000000000000000000000000000000000000"); err == nil {
			t.Fatal("expected DeleteLocalBranchIfMatch to refuse zero null OID")
		}
		if err := r.DeleteLocalBranchIfMatch(ctx, cloneB, movedBranch, "1111111111111111111111111111111111111111"); err == nil {
			t.Fatal("expected DeleteLocalBranchIfMatch to refuse mismatched local OID")
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, movedBranch); err != nil || !exists {
			t.Fatalf("expected moved branch retained after OID mismatch (exists=%v err=%v)", exists, err)
		}
		wtDir := filepath.Join(t.TempDir(), "wt")
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "worktree", "add", wtDir, movedBranch); err != nil {
			t.Fatalf("add linked worktree: %v", err)
		}
		if err := r.DeleteLocalBranchIfMatch(ctx, cloneB, movedBranch, movedSHA); err == nil {
			t.Fatal("expected DeleteLocalBranchIfMatch to refuse deleting branch checked out in linked worktree")
		}
		if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "worktree", "remove", "--force", wtDir); err != nil {
			t.Fatalf("remove linked worktree: %v", err)
		}
		if err := r.DeleteLocalBranchIfMatch(ctx, cloneB, movedBranch, movedSHA); err != nil {
			t.Fatalf("DeleteLocalBranchIfMatch matching OID failed: %v", err)
		}
	})

	t.Run("LegacyRemoteURLVerifyPub", func(t *testing.T) {
		_, _, cloneB, r := setupTwoClones(t)
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}
		conflictBranch := "sync-conflict/unpub"
		if err := r.CreateBranch(ctx, cloneB, conflictBranch); err != nil {
			t.Fatalf("create conflict branch: %v", err)
		}
		conflictSHA, err := r.RevParse(ctx, cloneB, "refs/heads/"+conflictBranch)
		if err != nil {
			t.Fatalf("RevParse conflict branch: %v", err)
		}
		// Add an unpublished commit on cloneB main so local HEAD is ahead of bare origin/main.
		if err := os.WriteFile(filepath.Join(cloneB, "unpushed.txt"), []byte("unpushed\n"), 0o644); err != nil {
			t.Fatalf("write unpushed: %v", err)
		}
		if err := r.StagePath(ctx, cloneB, "unpushed.txt"); err != nil {
			t.Fatalf("stage unpushed: %v", err)
		}
		if err := r.Commit(ctx, cloneB, "unpushed commit"); err != nil {
			t.Fatalf("commit unpushed: %v", err)
		}
		fetchURL, err := r.RemoteURL(ctx, cloneB, repoB.Remote)
		if err != nil {
			t.Fatalf("RemoteURL: %v", err)
		}
		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		legacyRaw := `{"pending_delete_conflict":{"branch":"` + conflictBranch + `","remote":"origin","remote_url":"` + strings.ReplaceAll(fetchURL, `\`, `\\`) + `","branch_sha":"` + conflictSHA + `","pinned_ref":"main"}}`
		if err := os.WriteFile(filepath.Join(gitDirB, pendingStateFileName), []byte(legacyRaw), 0o644); err != nil {
			t.Fatalf("write legacy state: %v", err)
		}
		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err == nil {
			t.Fatal("expected legacy remote_url record to refuse cleanup when local HEAD is not published")
		}
		if exists, err := r.LocalBranchExists(ctx, cloneB, conflictBranch); err != nil || !exists {
			t.Fatalf("expected backup retained when publication unverified (exists=%v err=%v)", exists, err)
		}
	})

	t.Run("SkipIntegratedPatchRebase", func(t *testing.T) {
		runCase := func(t *testing.T, withExtraLocal bool) {
			t.Helper()
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			// Remote has A -> B; cloneB syncs B, then adds L1 (and optional L2) locally.
			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneB, "l1.txt"), []byte("patch L1\n"), 0o644); err != nil {
				t.Fatalf("write l1: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "l1.txt"); err != nil {
				t.Fatalf("stage l1: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1"); err != nil {
				t.Fatalf("commit l1: %v", err)
			}
			if withExtraLocal {
				if err := os.WriteFile(filepath.Join(cloneB, "l2.txt"), []byte("patch L2\n"), 0o644); err != nil {
					t.Fatalf("write l2: %v", err)
				}
				if err := r.StagePath(ctx, cloneB, "l2.txt"); err != nil {
					t.Fatalf("stage l2: %v", err)
				}
				if err := r.Commit(ctx, cloneB, "local L2"); err != nil {
					t.Fatalf("commit l2: %v", err)
				}
			}

			// Remote resets back to A and applies L1' (same patch, different commit) + C, then force-pushes.
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "l1.txt"), []byte("patch L1\n"), 0o644); err != nil {
				t.Fatalf("write l1': %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "l1.txt"); err != nil {
				t.Fatalf("stage l1': %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream reapplied L1 prime"); err != nil {
				t.Fatalf("commit l1': %v", err)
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
			headC, err := r.RevParseHead(ctx, cloneA)
			if err != nil {
				t.Fatalf("RevParseHead A: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil || rep.State != StateSynced || rep.ConflictBranch != "" {
				t.Fatalf("SyncOnce failed on integrated patch: rep=%+v err=%v", rep, err)
			}
			if _, err := os.Stat(filepath.Join(cloneB, "b.txt")); !os.IsNotExist(err) {
				t.Fatalf("expected dropped b.txt absent, err=%v", err)
			}
			if _, err := os.Stat(filepath.Join(cloneB, "c.txt")); err != nil {
				t.Fatalf("expected c.txt present, err=%v", err)
			}
			if _, err := os.Stat(filepath.Join(cloneB, "l1.txt")); err != nil {
				t.Fatalf("expected l1.txt present, err=%v", err)
			}
			headB, err := r.RevParseHead(ctx, cloneB)
			if err != nil {
				t.Fatalf("RevParseHead B: %v", err)
			}
			if !withExtraLocal {
				if headB != headC {
					t.Fatalf("expected cloneB HEAD (%s) == upstream C (%s) with zero duplicate commits", headB, headC)
				}
			} else {
				if _, err := os.Stat(filepath.Join(cloneB, "l2.txt")); err != nil {
					t.Fatalf("expected l2.txt replayed, err=%v", err)
				}
				aheadAfter, behindAfter, err := r.AheadBehindRev(ctx, cloneB, headC)
				if err != nil || aheadAfter != 1 || behindAfter != 0 {
					t.Fatalf("expected 1 commit (L2) ahead of C and 0 behind, got ahead=%d behind=%d err=%v", aheadAfter, behindAfter, err)
				}
			}
		}

		t.Run("SingleIntegrated", func(t *testing.T) { runCase(t, false) })
		t.Run("MixedIntegratedAndNew", func(t *testing.T) { runCase(t, true) })

		t.Run("IntegratedThenEdited", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("v0\n"), 0o644); err != nil {
				t.Fatalf("write doc v0: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A0: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneB, "doc.txt"), []byte("v1\n"), 0o644); err != nil {
				t.Fatalf("write local doc v1: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "doc.txt"); err != nil {
				t.Fatalf("stage doc v1: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1"); err != nil {
				t.Fatalf("commit L1: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneB, "l2.txt"), []byte("L2\n"), 0o644); err != nil {
				t.Fatalf("write l2: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "l2.txt"); err != nil {
				t.Fatalf("stage l2: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L2"); err != nil {
				t.Fatalf("commit L2: %v", err)
			}

			// Upstream rewrites B -> L1' (doc=v1) -> E (doc=v2).
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("v1\n"), 0o644); err != nil {
				t.Fatalf("write upstream doc v1: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
				t.Fatalf("stage upstream doc v1: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream L1 prime"); err != nil {
				t.Fatalf("commit L1': %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("v2\n"), 0o644); err != nil {
				t.Fatalf("write upstream doc v2: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
				t.Fatalf("stage upstream doc v2: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream edit E"); err != nil {
				t.Fatalf("commit E: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main"); err != nil {
				t.Fatalf("force push E: %v", err)
			}
			headE, err := r.RevParseHead(ctx, cloneA)
			if err != nil {
				t.Fatalf("RevParseHead E: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil || rep.State != StateSynced || rep.ConflictBranch != "" {
				t.Fatalf("SyncOnce failed on integrated-then-edited patch: rep=%+v err=%v", rep, err)
			}
			if _, err := os.Stat(filepath.Join(cloneB, "b.txt")); !os.IsNotExist(err) {
				t.Fatalf("expected dropped b.txt absent, err=%v", err)
			}
			docBytes, err := os.ReadFile(filepath.Join(cloneB, "doc.txt"))
			if err != nil || strings.TrimSpace(string(docBytes)) != "v2" {
				t.Fatalf("expected upstream doc v2 preserved, got %q (err=%v)", string(docBytes), err)
			}
			if _, err := os.Stat(filepath.Join(cloneB, "l2.txt")); err != nil {
				t.Fatalf("expected l2.txt replayed, err=%v", err)
			}
			aheadAfter, behindAfter, err := r.AheadBehindRev(ctx, cloneB, headE)
			if err != nil || aheadAfter != 1 || behindAfter != 0 {
				t.Fatalf("expected only L2 (1 commit) ahead of E, got ahead=%d behind=%d err=%v", aheadAfter, behindAfter, err)
			}
		})

		t.Run("RevertedUpstreamPreserved", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneB, "l1.txt"), []byte("patch L1\n"), 0o644); err != nil {
				t.Fatalf("write l1: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "l1.txt"); err != nil {
				t.Fatalf("stage l1: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1"); err != nil {
				t.Fatalf("commit l1: %v", err)
			}

			// Remote resets back to A, applies L1', reverts L1', commits C, and force-pushes.
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "l1.txt"), []byte("patch L1\n"), 0o644); err != nil {
				t.Fatalf("write l1': %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "l1.txt"); err != nil {
				t.Fatalf("stage l1': %v", err)
			}
			if err := r.Commit(ctx, cloneA, "apply L1 prime"); err != nil {
				t.Fatalf("commit l1': %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.LocalTimeout, "revert", "--no-edit", "HEAD"); err != nil {
				t.Fatalf("revert L1 prime: %v", err)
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

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil || rep.State != StateSynced || rep.ConflictBranch != "" {
				t.Fatalf("SyncOnce failed on reverted upstream patch: rep=%+v err=%v", rep, err)
			}
			if _, err := os.Stat(filepath.Join(cloneB, "l1.txt")); err != nil {
				t.Fatalf("expected l1.txt preserved because upstream reverted it, stat err=%v", err)
			}
		})

		t.Run("PreRebaseVetoRespected", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("remote B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneB, "l1.txt"), []byte("local L1\n"), 0o644); err != nil {
				t.Fatalf("write l1.txt: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "l1.txt"); err != nil {
				t.Fatalf("stage l1.txt: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1"); err != nil {
				t.Fatalf("commit l1: %v", err)
			}
			preHeadB, err := r.RevParseHead(ctx, cloneB)
			if err != nil {
				t.Fatalf("RevParseHead B: %v", err)
			}

			gitDirB, err := r.GitDir(ctx, cloneB)
			if err != nil {
				t.Fatalf("GitDir B: %v", err)
			}
			hooksDir := filepath.Join(gitDirB, "veto-hooks")
			if err := os.MkdirAll(hooksDir, 0o755); err != nil {
				t.Fatalf("mkdir hooks: %v", err)
			}
			if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "config", "core.hooksPath", hooksDir); err != nil {
				t.Fatalf("set hooksPath: %v", err)
			}
			if err := os.WriteFile(filepath.Join(hooksDir, "pre-rebase"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatalf("write pre-rebase hook: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err == nil || rep.State != StateNeedsAttention || rep.Pushed {
				t.Fatalf("expected pre-rebase veto to abort without push, got rep=%+v err=%v", rep, err)
			}
			postHeadB, err := r.RevParseHead(ctx, cloneB)
			if err != nil {
				t.Fatalf("RevParseHead B after veto: %v", err)
			}
			if postHeadB != preHeadB {
				t.Fatalf("expected HEAD unchanged (%s) after pre-rebase veto, got %s", preHeadB, postHeadB)
			}
		})

		t.Run("CombinedUndoSameFileKept", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			baseDoc := "line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\norig\n"
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(baseDoc), 0o644); err != nil {
				t.Fatalf("write base doc: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A0: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}

			localDoc := "line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nlocal1\n"
			if err := os.WriteFile(filepath.Join(cloneB, "doc.txt"), []byte(localDoc), 0o644); err != nil {
				t.Fatalf("write local doc: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "doc.txt"); err != nil {
				t.Fatalf("stage local doc: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1"); err != nil {
				t.Fatalf("commit L1: %v", err)
			}

			// Upstream resets back to A, applies L1', then commits a combined undo of line9 + edit on line1.
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(localDoc), 0o644); err != nil {
				t.Fatalf("write L1' doc: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
				t.Fatalf("stage L1' doc: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream L1 prime"); err != nil {
				t.Fatalf("commit L1': %v", err)
			}
			combinedUndo := "other1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\norig\n"
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(combinedUndo), 0o644); err != nil {
				t.Fatalf("write combined undo doc: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
				t.Fatalf("stage combined undo: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "undo line9 + edit line1"); err != nil {
				t.Fatalf("commit combined undo: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main"); err != nil {
				t.Fatalf("force push combined undo: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil || rep.State != StateSynced || rep.ConflictBranch != "" {
				t.Fatalf("SyncOnce failed on combined undo: rep=%+v err=%v", rep, err)
			}
			got, err := os.ReadFile(filepath.Join(cloneB, "doc.txt"))
			if err != nil {
				t.Fatalf("read doc.txt: %v", err)
			}
			if !strings.Contains(string(got), "other1") || !strings.Contains(string(got), "local1") {
				t.Fatalf("expected both upstream line1 edit (other1) and replayed line9 (local1), got %q", string(got))
			}
		})

		t.Run("PartialMultiFileRevertKept", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			if err := os.WriteFile(filepath.Join(cloneA, "f1.txt"), []byte("a0\n"), 0o644); err != nil {
				t.Fatalf("write f1: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "f2.txt"), []byte("b0\n"), 0o644); err != nil {
				t.Fatalf("write f2: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A0: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}

			if err := os.WriteFile(filepath.Join(cloneB, "f1.txt"), []byte("a1\n"), 0o644); err != nil {
				t.Fatalf("write local f1: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneB, "f2.txt"), []byte("b1\n"), 0o644); err != nil {
				t.Fatalf("write local f2: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "f1.txt"); err != nil {
				t.Fatalf("stage f1: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "f2.txt"); err != nil {
				t.Fatalf("stage f2: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1 multi"); err != nil {
				t.Fatalf("commit L1 multi: %v", err)
			}

			// Upstream resets to A, applies L1', edits f1->a2, reverts f2->b0.
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "f1.txt"), []byte("a1\n"), 0o644); err != nil {
				t.Fatalf("write L1' f1: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "f2.txt"), []byte("b1\n"), 0o644); err != nil {
				t.Fatalf("write L1' f2: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "f1.txt"); err != nil {
				t.Fatalf("stage L1' f1: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "f2.txt"); err != nil {
				t.Fatalf("stage L1' f2: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream L1 prime"); err != nil {
				t.Fatalf("commit L1': %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "f1.txt"), []byte("a2\n"), 0o644); err != nil {
				t.Fatalf("write f1 a2: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "f2.txt"), []byte("b0\n"), 0o644); err != nil {
				t.Fatalf("write f2 b0: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "f1.txt"); err != nil {
				t.Fatalf("stage f1 a2: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "f2.txt"); err != nil {
				t.Fatalf("stage f2 b0: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "edit f1 and revert f2"); err != nil {
				t.Fatalf("commit partial revert: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main"); err != nil {
				t.Fatalf("force push partial revert: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil {
				t.Fatalf("SyncOnce partial revert err=%v rep=%+v", err, rep)
			}
			if rep.ConflictBranch == "" {
				t.Fatalf("expected conflict backup branch instead of silently dropping partially reverted commit, got %+v", rep)
			}
			showRes, err := r.Run(ctx, cloneB, r.LocalTimeout, "show", rep.ConflictBranch+":f2.txt")
			if err != nil || strings.TrimSpace(showRes.Stdout) != "b1" {
				t.Fatalf("expected conflict branch to preserve f2.txt=b1, got %q (err=%v)", showRes.Stdout, err)
			}
		})

		t.Run("LocalRevertThenReapplyKept", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}

			// Local commits L1 -> R1 (revert L1) -> L1_again.
			if err := os.WriteFile(filepath.Join(cloneB, "l1.txt"), []byte("v1\n"), 0o644); err != nil {
				t.Fatalf("write L1: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "l1.txt"); err != nil {
				t.Fatalf("stage L1: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1"); err != nil {
				t.Fatalf("commit L1: %v", err)
			}
			if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "revert", "--no-edit", "HEAD"); err != nil {
				t.Fatalf("local revert R1: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneB, "l1.txt"), []byte("v1\n"), 0o644); err != nil {
				t.Fatalf("write L1_again: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "l1.txt"); err != nil {
				t.Fatalf("stage L1_again: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1 again"); err != nil {
				t.Fatalf("commit L1_again: %v", err)
			}

			// Upstream only integrated L1' once + C.
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "l1.txt"), []byte("v1\n"), 0o644); err != nil {
				t.Fatalf("write L1': %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "l1.txt"); err != nil {
				t.Fatalf("stage L1': %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream L1 prime"); err != nil {
				t.Fatalf("commit L1': %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "c.txt"), []byte("C\n"), 0o644); err != nil {
				t.Fatalf("write C: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "c.txt"); err != nil {
				t.Fatalf("stage C: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream C"); err != nil {
				t.Fatalf("commit C: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main"); err != nil {
				t.Fatalf("force push C: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil || rep.State != StateSynced || rep.ConflictBranch != "" {
				t.Fatalf("SyncOnce failed on local revert+reapply: rep=%+v err=%v", rep, err)
			}
			l1Bytes, err := os.ReadFile(filepath.Join(cloneB, "l1.txt"))
			if err != nil || strings.TrimSpace(string(l1Bytes)) != "v1" {
				t.Fatalf("expected reapplied l1.txt=v1 preserved, got %q (err=%v)", string(l1Bytes), err)
			}
		})

		t.Run("LiteralGlobFilename", func(t *testing.T) {
			dir := t.TempDir()
			r := gitexec.NewRunner()
			if _, err := r.Run(ctx, dir, r.LocalTimeout, "init", "-b", "main"); err != nil {
				t.Fatalf("init repo: %v", err)
			}
			configureIdentity(t, r, dir)
			if err := os.WriteFile(filepath.Join(dir, "a1.txt"), []byte("one\n"), 0o644); err != nil {
				t.Fatalf("write a1.txt: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "a[1].txt"), []byte("lit\n"), 0o644); err != nil {
				t.Fatalf("write a[1].txt: %v", err)
			}
			if err := r.StagePath(ctx, dir, "a1.txt"); err != nil {
				t.Fatalf("stage a1: %v", err)
			}
			if err := r.StagePath(ctx, dir, "a[1].txt"); err != nil {
				t.Fatalf("stage a[1]: %v", err)
			}
			if err := r.Commit(ctx, dir, "base"); err != nil {
				t.Fatalf("commit base: %v", err)
			}
			revBase, err := r.RevParseHead(ctx, dir)
			if err != nil {
				t.Fatalf("RevParseHead base: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "a1.txt"), []byte("changed\n"), 0o644); err != nil {
				t.Fatalf("modify a1.txt: %v", err)
			}
			if err := r.StagePath(ctx, dir, "a1.txt"); err != nil {
				t.Fatalf("stage changed a1: %v", err)
			}
			if err := r.Commit(ctx, dir, "edit sibling a1"); err != nil {
				t.Fatalf("commit sibling: %v", err)
			}
			revSibling, err := r.RevParseHead(ctx, dir)
			if err != nil {
				t.Fatalf("RevParseHead sibling: %v", err)
			}
			changed, err := r.DiffChangedPaths(ctx, dir, revBase, revSibling)
			if err != nil {
				t.Fatalf("DiffChangedPaths: %v", err)
			}
			if !changed["a1.txt"] || changed["a[1].txt"] {
				t.Fatalf("expected only a1.txt changed without matching a[1].txt glob, got %v", changed)
			}
		})

		t.Run("ConflictMaskingUndoKept", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			baseDoc := "a0\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nb0\n"
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(baseDoc), 0o644); err != nil {
				t.Fatalf("write base doc: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A0: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}

			localDoc := "a1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nb1\n"
			if err := os.WriteFile(filepath.Join(cloneB, "doc.txt"), []byte(localDoc), 0o644); err != nil {
				t.Fatalf("write local L1: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "doc.txt"); err != nil {
				t.Fatalf("stage L1: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1 two-hunk"); err != nil {
				t.Fatalf("commit L1: %v", err)
			}

			// Upstream resets to A, applies L1', then edits line1 (a1->a2, conflict) AND undoes line9 (b1->b0).
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(localDoc), 0o644); err != nil {
				t.Fatalf("write L1': %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
				t.Fatalf("stage L1': %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream L1 prime"); err != nil {
				t.Fatalf("commit L1': %v", err)
			}
			conflictMaskUndo := "a2\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nb0\n"
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(conflictMaskUndo), 0o644); err != nil {
				t.Fatalf("write E: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
				t.Fatalf("stage E: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "edit line1 and undo line9"); err != nil {
				t.Fatalf("commit E: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main"); err != nil {
				t.Fatalf("force push E: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil {
				t.Fatalf("SyncOnce failed on conflict-masking undo: rep=%+v err=%v", rep, err)
			}
			if rep.ConflictBranch == "" {
				t.Fatalf("expected conflict backup branch instead of silently dropping unapplied line9 hunk, got %+v", rep)
			}
			showRes, err := r.Run(ctx, cloneB, r.LocalTimeout, "show", rep.ConflictBranch+":doc.txt")
			if err != nil || !strings.Contains(showRes.Stdout, "b1") {
				t.Fatalf("expected conflict branch to preserve b1, got %q (err=%v)", showRes.Stdout, err)
			}
		})

		t.Run("IndependentSameFileEditDrops", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			baseDoc := "a0\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nb0\n"
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(baseDoc), 0o644); err != nil {
				t.Fatalf("write base doc: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A0: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}

			// Local commits R1 (retained edit on line1) then L1 (integrated edit on line9).
			r1Doc := "localA\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nb0\n"
			if err := os.WriteFile(filepath.Join(cloneB, "doc.txt"), []byte(r1Doc), 0o644); err != nil {
				t.Fatalf("write R1 doc: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "doc.txt"); err != nil {
				t.Fatalf("stage R1: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "retained R1 on line1"); err != nil {
				t.Fatalf("commit R1: %v", err)
			}
			l1Doc := "localA\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nb1\n"
			if err := os.WriteFile(filepath.Join(cloneB, "doc.txt"), []byte(l1Doc), 0o644); err != nil {
				t.Fatalf("write L1 doc: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "doc.txt"); err != nil {
				t.Fatalf("stage L1: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "integrated L1 on line9"); err != nil {
				t.Fatalf("commit L1: %v", err)
			}

			// Upstream resets to A, integrates L1' (b0->b1 on line9), then edits line9 further (b1->b2).
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			upL1 := "a0\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nb1\n"
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(upL1), 0o644); err != nil {
				t.Fatalf("write upstream L1': %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
				t.Fatalf("stage L1': %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream L1 prime"); err != nil {
				t.Fatalf("commit L1': %v", err)
			}
			upE := "a0\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nb2\n"
			if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte(upE), 0o644); err != nil {
				t.Fatalf("write upstream E: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "doc.txt"); err != nil {
				t.Fatalf("stage E: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream edit b2"); err != nil {
				t.Fatalf("commit E: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main"); err != nil {
				t.Fatalf("force push E: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil || rep.State != StateSynced || rep.ConflictBranch != "" {
				t.Fatalf("expected independent same-file R1 + integrated L1 to sync without conflict, got rep=%+v err=%v", rep, err)
			}
			got, err := os.ReadFile(filepath.Join(cloneB, "doc.txt"))
			if err != nil {
				t.Fatalf("read doc.txt: %v", err)
			}
			if !strings.Contains(string(got), "localA") || !strings.Contains(string(got), "b2") {
				t.Fatalf("expected both retained line1 (localA) and upstream line9 (b2), got %q", string(got))
			}
		})

		t.Run("ModeChangeRevertedKept", func(t *testing.T) {
			_, cloneA, cloneB, r := setupTwoClones(t)
			sA := New(r)
			sB := New(r)
			cfg := config.DefaultConfig()
			repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
			repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

			if err := os.WriteFile(filepath.Join(cloneA, "run.sh"), []byte("echo v0\n"), 0o644); err != nil {
				t.Fatalf("write run.sh base: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A0: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "b.txt"), []byte("dropped B\n"), 0o644); err != nil {
				t.Fatalf("write b.txt: %v", err)
			}
			if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
				t.Fatalf("sync A (B): %v", err)
			}
			if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
				t.Fatalf("sync B (B): %v", err)
			}

			// Local commits L1 updating run.sh content (v1) AND executable mode (+x -> 100755).
			if err := os.WriteFile(filepath.Join(cloneB, "run.sh"), []byte("echo v1\n"), 0o755); err != nil {
				t.Fatalf("write local run.sh v1: %v", err)
			}
			if err := os.Chmod(filepath.Join(cloneB, "run.sh"), 0o755); err != nil {
				t.Fatalf("chmod 0755 local run.sh: %v", err)
			}
			if err := r.StagePath(ctx, cloneB, "run.sh"); err != nil {
				t.Fatalf("stage local run.sh: %v", err)
			}
			if _, err := r.Run(ctx, cloneB, r.LocalTimeout, "update-index", "--chmod=+x", "run.sh"); err != nil {
				t.Fatalf("chmod +x local run.sh: %v", err)
			}
			if err := r.Commit(ctx, cloneB, "local L1 content + chmod +x"); err != nil {
				t.Fatalf("commit local L1: %v", err)
			}

			// Upstream resets to A, applies L1' (v1 + 100755), then commits E updating content (v2) AND reverting mode (-x -> 100644).
			if err := r.ResetHard(ctx, cloneA, "HEAD~1"); err != nil {
				t.Fatalf("reset cloneA to A: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "run.sh"), []byte("echo v1\n"), 0o755); err != nil {
				t.Fatalf("write upstream run.sh v1: %v", err)
			}
			if err := os.Chmod(filepath.Join(cloneA, "run.sh"), 0o755); err != nil {
				t.Fatalf("chmod 0755 upstream run.sh: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "run.sh"); err != nil {
				t.Fatalf("stage upstream run.sh: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.LocalTimeout, "update-index", "--chmod=+x", "run.sh"); err != nil {
				t.Fatalf("chmod +x upstream run.sh: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream L1 prime"); err != nil {
				t.Fatalf("commit upstream L1': %v", err)
			}
			if err := os.WriteFile(filepath.Join(cloneA, "run.sh"), []byte("echo v2\n"), 0o644); err != nil {
				t.Fatalf("write upstream run.sh v2: %v", err)
			}
			if err := os.Chmod(filepath.Join(cloneA, "run.sh"), 0o644); err != nil {
				t.Fatalf("chmod 0644 upstream run.sh: %v", err)
			}
			if err := r.StagePath(ctx, cloneA, "run.sh"); err != nil {
				t.Fatalf("stage upstream run.sh v2: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.LocalTimeout, "update-index", "--chmod=-x", "run.sh"); err != nil {
				t.Fatalf("chmod -x upstream run.sh: %v", err)
			}
			if err := r.Commit(ctx, cloneA, "upstream edit v2 + revert chmod"); err != nil {
				t.Fatalf("commit E: %v", err)
			}
			if _, err := r.Run(ctx, cloneA, r.NetworkTimeout, "push", "-f", "origin", "main"); err != nil {
				t.Fatalf("force push E: %v", err)
			}

			rep, err := sB.SyncOnce(ctx, repoB, cfg)
			if err != nil {
				t.Fatalf("SyncOnce failed on mode revert: rep=%+v err=%v", rep, err)
			}
			if rep.ConflictBranch == "" {
				t.Fatalf("expected conflict backup branch instead of silently losing 100755 mode, got %+v", rep)
			}
			_, mode, exists, err := r.BlobAtRev(ctx, cloneB, rep.ConflictBranch, "run.sh")
			if err != nil || !exists || mode != "100755" {
				t.Fatalf("expected conflict branch to preserve run.sh mode 100755, got mode=%q exists=%v err=%v", mode, exists, err)
			}
		})
	})

	t.Run("LegacyVerifyRemoteTipFetch", func(t *testing.T) {
		bareDir, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

		conflictBranch := "sync-conflict/fetch-tip"
		if err := r.CreateBranch(ctx, cloneB, conflictBranch); err != nil {
			t.Fatalf("create conflict branch: %v", err)
		}
		conflictSHA, err := r.RevParse(ctx, cloneB, "refs/heads/"+conflictBranch)
		if err != nil {
			t.Fatalf("RevParse conflict branch: %v", err)
		}
		if _, err := r.Push(ctx, cloneB, "origin", conflictBranch); err != nil {
			t.Fatalf("push conflict branch: %v", err)
		}

		// Advance bareDir via cloneA WITHOUT fetching into cloneB so remoteHead is absent locally in cloneB.
		if err := os.WriteFile(filepath.Join(cloneA, "unfetched.txt"), []byte("newer\n"), 0o644); err != nil {
			t.Fatalf("write unfetched.txt: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A: %v", err)
		}
		gitDirB, err := r.GitDir(ctx, cloneB)
		if err != nil {
			t.Fatalf("GitDir B: %v", err)
		}
		legacyRaw := `{"pending_delete_conflict":{"branch":"` + conflictBranch + `","remote":"origin","remote_url":"` + strings.ReplaceAll(bareDir, `\`, `\\`) + `","branch_sha":"` + conflictSHA + `","pinned_ref":"main"}}`
		if err := os.WriteFile(filepath.Join(gitDirB, pendingStateFileName), []byte(legacyRaw), 0o644); err != nil {
			t.Fatalf("write legacy state: %v", err)
		}

		if err := ResolveKeepLocal(ctx, r, repoB, conflictBranch); err != nil {
			t.Fatalf("expected ResolveKeepLocal to fetch remote tip and verify ancestry: %v", err)
		}
		refsRes, err := r.Run(ctx, cloneB, r.LocalTimeout, "for-each-ref", "refs/repokeep/verify/")
		if err != nil {
			t.Fatalf("list verify refs: %v", err)
		}
		if strings.TrimSpace(refsRes.Stdout) != "" {
			t.Fatalf("expected isolated verify refs cleaned up, got %q", refsRes.Stdout)
		}
	})

	t.Run("ConflictFallbackResetKeep", func(t *testing.T) {
		_, cloneA, cloneB, r := setupTwoClones(t)
		sA := New(r)
		sB := New(r)
		cfg := config.DefaultConfig()
		repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
		repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("base-doc\n"), 0o644); err != nil {
			t.Fatalf("write base-doc: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "side.txt"), []byte("base-side\n"), 0o644); err != nil {
			t.Fatalf("write base-side: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A base: %v", err)
		}
		if _, err := sB.SyncOnce(ctx, repoB, cfg); err != nil {
			t.Fatalf("sync B base: %v", err)
		}

		// Remote updates both doc.txt (conflict trigger) and side.txt (ResetKeep check).
		if err := os.WriteFile(filepath.Join(cloneA, "doc.txt"), []byte("remote-doc\n"), 0o644); err != nil {
			t.Fatalf("write remote-doc: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cloneA, "side.txt"), []byte("remote-side\n"), 0o644); err != nil {
			t.Fatalf("write remote-side: %v", err)
		}
		if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
			t.Fatalf("sync A conflict setup: %v", err)
		}

		// Install pre-push hook on cloneB that modifies side.txt when pushing conflict backup.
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
		prePush := filepath.Join(hooksDir, "pre-push")
		hookScript := "#!/bin/sh\necho hook-dirty > side.txt\necho staged > staged.txt\ngit add staged.txt\nexit 0\n"
		if err := os.WriteFile(prePush, []byte(hookScript), 0o755); err != nil {
			t.Fatalf("write pre-push hook: %v", err)
		}

		if err := os.WriteFile(filepath.Join(cloneB, "doc.txt"), []byte("local-doc\n"), 0o644); err != nil {
			t.Fatalf("write local-doc: %v", err)
		}
		rep, err := sB.SyncOnce(ctx, repoB, cfg)
		if err == nil || rep.State != StateNeedsAttention || rep.ConflictBranch == "" {
			t.Fatalf("expected worktree/index check after push to halt reset, got rep=%+v err=%v", rep, err)
		}
		sideBytes, readErr := os.ReadFile(filepath.Join(cloneB, "side.txt"))
		if readErr != nil {
			t.Fatalf("read side.txt: %v", readErr)
		}
		if strings.TrimSpace(string(sideBytes)) != "hook-dirty" {
			t.Fatalf("expected hook-dirty in side.txt to be preserved, got %q", string(sideBytes))
		}
		if staged, err := r.HasStagedChanges(ctx, cloneB); err != nil || !staged {
			t.Fatalf("expected hook-staged change to remain in index (staged=%v err=%v)", staged, err)
		}
	})
}
