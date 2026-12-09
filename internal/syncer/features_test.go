package syncer

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modhanami/repokeep/internal/config"
)

func TestSyncOnceCommitMessageTemplate(t *testing.T) {
	ctx := context.Background()
	_, cloneA, _, r := setupTwoClones(t)

	s := New(r)
	s.Hostname = "work-pc"
	s.Now = func() time.Time {
		return time.Date(2026, 12, 8, 19, 55, 0, 0, time.UTC)
	}

	cfg := config.DefaultConfig()
	cfg.CommitMessageTemplate = "chore({{repo}}): {{summary}} [skip ci]"
	repo := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}

	if err := os.WriteFile(filepath.Join(cloneA, "todo.md"), []byte("- ship it\n"), 0o644); err != nil {
		t.Fatalf("write todo.md: %v", err)
	}

	rep, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("SyncOnce failed: %v", err)
	}
	want := "chore(notes): 1 file (todo.md) [skip ci]"
	if rep.CommitMessage != want {
		t.Fatalf("report commit message = %q, want %q", rep.CommitMessage, want)
	}

	res, err := r.Run(ctx, cloneA, 0, "log", "-1", "--pretty=%s")
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	if got := strings.TrimSpace(res.Stdout); got != want {
		t.Fatalf("git commit subject = %q, want %q", got, want)
	}
}

func TestDryRunDoesNotMutateRepo(t *testing.T) {
	ctx := context.Background()
	_, cloneA, cloneB, r := setupTwoClones(t)

	// Advance remote from cloneB before previewing cloneA.
	if err := os.WriteFile(filepath.Join(cloneB, "remote-ahead.md"), []byte("ahead\n"), 0o644); err != nil {
		t.Fatalf("write remote-ahead.md: %v", err)
	}
	if err := r.StagePath(ctx, cloneB, "remote-ahead.md"); err != nil {
		t.Fatalf("stage remote-ahead.md: %v", err)
	}
	if err := r.Commit(ctx, cloneB, "remote advance"); err != nil {
		t.Fatalf("commit remote advance: %v", err)
	}
	if _, err := r.Push(ctx, cloneB, "origin", "main"); err != nil {
		t.Fatalf("push remote advance: %v", err)
	}

	s := New(r)
	s.Hostname = "work-pc"
	cfg := config.DefaultConfig()
	cfg.CommitMessageTemplate = "chore({{repo}}): {{summary}} [skip ci]"
	repo := config.RepoConfig{
		Name:          "notes",
		Path:          cloneA,
		Branch:        "main",
		Remote:        "origin",
		PreCommitHook: "echo hi",
	}

	if err := os.WriteFile(filepath.Join(cloneA, "diagram.png"), []byte("png"), 0o644); err != nil {
		t.Fatalf("write diagram.png: %v", err)
	}

	beforeHead, err := r.Run(ctx, cloneA, 0, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	beforeOrigin, err := r.Run(ctx, cloneA, 0, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("rev-parse origin/main: %v", err)
	}
	beforeIndex, err := os.ReadFile(filepath.Join(cloneA, ".git", "index"))
	if err != nil {
		t.Fatalf("read .git/index before: %v", err)
	}
	beforeFetchHead, beforeFetchHeadErr := os.ReadFile(filepath.Join(cloneA, ".git", "FETCH_HEAD"))

	rep, err := s.DryRun(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("DryRun failed: %v", err)
	}
	if !rep.DryRun || rep.State != StateSynced {
		t.Fatalf("unexpected dry-run report: %+v", rep)
	}
	if len(rep.AddedLFSRules) != 1 {
		t.Fatalf("expected 1 preview LFS rule, got %+v", rep.AddedLFSRules)
	}
	if len(rep.WouldCommitFiles) != 2 {
		t.Fatalf("expected .gitattributes + diagram.png, got %+v", rep.WouldCommitFiles)
	}
	if !strings.Contains(rep.CommitMessage, "[skip ci]") {
		t.Fatalf("expected rendered template in dry-run, got %q", rep.CommitMessage)
	}
	if rep.WouldPullCommits != 1 {
		t.Fatalf("expected WouldPullCommits=1, got %d", rep.WouldPullCommits)
	}
	if rep.WouldPushCommits != 1 {
		t.Fatalf("expected WouldPushCommits=1, got %d", rep.WouldPushCommits)
	}
	if len(rep.WouldRunHooks) != 1 || rep.WouldRunHooks[0] != "pre_commit" {
		t.Fatalf("expected WouldRunHooks=[pre_commit], got %+v", rep.WouldRunHooks)
	}

	// Verify zero mutations occurred to .gitattributes, HEAD, origin/main, FETCH_HEAD, and index.
	if _, statErr := os.Stat(filepath.Join(cloneA, ".gitattributes")); !os.IsNotExist(statErr) {
		t.Fatalf("dry-run must not write .gitattributes")
	}
	afterHead, err := r.Run(ctx, cloneA, 0, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD after: %v", err)
	}
	if strings.TrimSpace(beforeHead.Stdout) != strings.TrimSpace(afterHead.Stdout) {
		t.Fatalf("dry-run mutated HEAD: %s -> %s", beforeHead.Stdout, afterHead.Stdout)
	}
	afterOrigin, err := r.Run(ctx, cloneA, 0, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("rev-parse origin/main after: %v", err)
	}
	if strings.TrimSpace(beforeOrigin.Stdout) != strings.TrimSpace(afterOrigin.Stdout) {
		t.Fatalf("dry-run mutated origin/main: %s -> %s", beforeOrigin.Stdout, afterOrigin.Stdout)
	}
	afterIndex, err := os.ReadFile(filepath.Join(cloneA, ".git", "index"))
	if err != nil {
		t.Fatalf("read .git/index after: %v", err)
	}
	if string(beforeIndex) != string(afterIndex) {
		t.Fatalf("dry-run mutated .git/index")
	}
	afterFetchHead, afterFetchHeadErr := os.ReadFile(filepath.Join(cloneA, ".git", "FETCH_HEAD"))
	if (beforeFetchHeadErr == nil) != (afterFetchHeadErr == nil) || string(beforeFetchHead) != string(afterFetchHead) {
		t.Fatalf("dry-run mutated .git/FETCH_HEAD")
	}
}

func TestSyncModePullOnly(t *testing.T) {
	ctx := context.Background()
	_, cloneA, cloneB, r := setupTwoClones(t)

	// Push a remote commit from cloneB.
	if err := os.WriteFile(filepath.Join(cloneB, "remote.md"), []byte("from remote\n"), 0o644); err != nil {
		t.Fatalf("write remote.md: %v", err)
	}
	if err := r.StagePath(ctx, cloneB, "remote.md"); err != nil {
		t.Fatalf("stage remote.md: %v", err)
	}
	if err := r.Commit(ctx, cloneB, "remote change"); err != nil {
		t.Fatalf("commit remote.md: %v", err)
	}
	if _, err := r.Push(ctx, cloneB, "origin", "main"); err != nil {
		t.Fatalf("push remote.md: %v", err)
	}

	s := New(r)
	cfg := config.DefaultConfig()
	repo := config.RepoConfig{
		Name:     "playbooks",
		Path:     cloneA,
		Branch:   "main",
		Remote:   "origin",
		SyncMode: config.SyncModePullOnly,
	}

	// Dirty local edit should auto-pause pull_only instead of committing or clobbering.
	if err := os.WriteFile(filepath.Join(cloneA, "scratch.md"), []byte("local scratch\n"), 0o644); err != nil {
		t.Fatalf("write scratch.md: %v", err)
	}
	rep, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("pull_only with dirty tree error: %v", err)
	}
	if rep.State != StatePaused || rep.CommittedFiles != 0 || rep.Pushed {
		t.Fatalf("expected paused with 0 commits/push, got %+v", rep)
	}

	// Clean local tree allows pull_only to pull remote.md.
	if err := os.Remove(filepath.Join(cloneA, "scratch.md")); err != nil {
		t.Fatalf("remove scratch.md: %v", err)
	}
	rep, err = s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("pull_only clean sync failed: %v", err)
	}
	if rep.State != StateSynced || !rep.Pulled || rep.Pushed || rep.CommittedFiles != 0 {
		t.Fatalf("expected clean pull_only sync, got %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(cloneA, "remote.md")); err != nil {
		t.Fatalf("expected remote.md to be pulled: %v", err)
	}
}

func TestSyncModePushOnly(t *testing.T) {
	ctx := context.Background()
	_, cloneA, cloneB, r := setupTwoClones(t)

	s := New(r)
	cfg := config.DefaultConfig()
	repo := config.RepoConfig{
		Name:     "archive",
		Path:     cloneA,
		Branch:   "main",
		Remote:   "origin",
		SyncMode: config.SyncModePushOnly,
	}

	// Local edit commits and pushes cleanly.
	if err := os.WriteFile(filepath.Join(cloneA, "dump.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write dump.md: %v", err)
	}
	rep, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("push_only sync failed: %v", err)
	}
	if rep.State != StateSynced || !rep.Pushed || rep.Pulled || rep.CommittedFiles != 1 {
		t.Fatalf("unexpected push_only report: %+v", rep)
	}

	// Remote moves ahead -> push_only refuses to auto-pull when local also commits.
	if _, err := r.PullRebase(ctx, cloneB, "origin", "main"); err != nil {
		t.Fatalf("cloneB pull: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneB, "other.md"), []byte("remote\n"), 0o644); err != nil {
		t.Fatalf("write other.md: %v", err)
	}
	if err := r.StagePath(ctx, cloneB, "other.md"); err != nil {
		t.Fatalf("stage other.md: %v", err)
	}
	if err := r.Commit(ctx, cloneB, "remote ahead"); err != nil {
		t.Fatalf("commit other.md: %v", err)
	}
	if _, err := r.Push(ctx, cloneB, "origin", "main"); err != nil {
		t.Fatalf("push other.md: %v", err)
	}

	if err := os.WriteFile(filepath.Join(cloneA, "dump2.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("write dump2.md: %v", err)
	}
	rep, err = s.SyncOnce(ctx, repo, cfg)
	if err == nil || rep.State != StateNeedsAttention || rep.Pulled || rep.Pushed {
		t.Fatalf("expected push_only needs_attention when remote ahead, got rep=%+v err=%v", rep, err)
	}
}

func TestSyncOnceHooks(t *testing.T) {
	ctx := context.Background()
	_, cloneA, cloneB, r := setupTwoClones(t)

	preCmd := `echo generated-by-%REPOKEEP_HOOK% > hook_index.md`
	postCmd := `echo pulled-%REPOKEEP_REPO_NAME% > .post_pull_marker`
	if runtime.GOOS != "windows" {
		preCmd = `echo "generated-by-$REPOKEEP_HOOK" > hook_index.md`
		postCmd = `echo "pulled-$REPOKEEP_REPO_NAME" > .post_pull_marker`
	}

	s := New(r)
	cfg := config.DefaultConfig()
	repo := config.RepoConfig{
		Name:          "notes",
		Path:          cloneA,
		Branch:        "main",
		Remote:        "origin",
		PreCommitHook: preCmd,
		PostPullHook:  postCmd,
	}

	// Trigger pre_commit_hook on local edit; generated hook_index.md should be committed too.
	if err := os.WriteFile(filepath.Join(cloneA, "entry.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write entry.md: %v", err)
	}
	rep, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("SyncOnce with pre_commit_hook failed: %v", err)
	}
	if len(rep.HooksRun) != 1 || rep.HooksRun[0] != "pre_commit" {
		t.Fatalf("expected HooksRun=[pre_commit], got %+v", rep.HooksRun)
	}
	if rep.CommittedFiles != 2 {
		t.Fatalf("expected entry.md + hook_index.md to be committed, got %d", rep.CommittedFiles)
	}
	genBytes, err := os.ReadFile(filepath.Join(cloneA, "hook_index.md"))
	if err != nil || !strings.Contains(string(genBytes), "generated-by-pre_commit") {
		t.Fatalf("unexpected hook_index.md content: %q (err=%v)", string(genBytes), err)
	}

	// Push remote change from cloneB so cloneA triggers post_pull_hook.
	if _, err := r.PullRebase(ctx, cloneB, "origin", "main"); err != nil {
		t.Fatalf("cloneB pull: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneB, "from_b.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write from_b.md: %v", err)
	}
	if err := r.StagePath(ctx, cloneB, "from_b.md"); err != nil {
		t.Fatalf("stage from_b.md: %v", err)
	}
	if err := r.Commit(ctx, cloneB, "from B"); err != nil {
		t.Fatalf("commit from_b.md: %v", err)
	}
	if _, err := r.Push(ctx, cloneB, "origin", "main"); err != nil {
		t.Fatalf("push from_b.md: %v", err)
	}

	rep, err = s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("SyncOnce with post_pull_hook failed: %v", err)
	}
	if !rep.Pulled || len(rep.HooksRun) != 1 || rep.HooksRun[0] != "post_pull" {
		t.Fatalf("expected post_pull hook to run, got %+v", rep)
	}
	marker, err := os.ReadFile(filepath.Join(cloneA, ".post_pull_marker"))
	if err != nil || !strings.Contains(string(marker), "pulled-notes") {
		t.Fatalf("unexpected .post_pull_marker: %q (err=%v)", string(marker), err)
	}

	// Failing pre_commit_hook aborts commit and marks needs_attention.
	repo.PreCommitHook = "exit 1"
	if err := os.WriteFile(filepath.Join(cloneA, "fail.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatalf("write fail.md: %v", err)
	}
	rep, err = s.SyncOnce(ctx, repo, cfg)
	if err == nil || rep.State != StateNeedsAttention || rep.CommittedFiles != 0 {
		t.Fatalf("expected failing hook to abort commit, got rep=%+v err=%v", rep, err)
	}
}
