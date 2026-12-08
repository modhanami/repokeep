package syncer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/gitexec"
)

func setupTwoClones(t *testing.T) (bare, cloneA, cloneB string, r *gitexec.Runner) {
	t.Helper()
	ctx := context.Background()
	r = gitexec.NewRunner()
	base := t.TempDir()
	bare = filepath.Join(base, "remote.git")
	cloneA = filepath.Join(base, "clone-a")
	cloneB = filepath.Join(base, "clone-b")

	if _, err := r.Run(ctx, base, 0, "init", "--bare", "-b", "main", bare); err != nil {
		t.Fatalf("init bare: %v", err)
	}
	if _, err := r.Run(ctx, base, 0, "clone", bare, cloneA); err != nil {
		t.Fatalf("clone A: %v", err)
	}
	configureIdentity(t, r, cloneA)

	if err := os.WriteFile(filepath.Join(cloneA, "notes.md"), []byte("line 1\n"), 0o644); err != nil {
		t.Fatalf("write notes.md: %v", err)
	}
	if err := r.StagePath(ctx, cloneA, "notes.md"); err != nil {
		t.Fatalf("stage notes.md: %v", err)
	}
	if err := r.Commit(ctx, cloneA, "initial"); err != nil {
		t.Fatalf("commit initial: %v", err)
	}
	if _, err := r.Push(ctx, cloneA, "origin", "main"); err != nil {
		t.Fatalf("push initial: %v", err)
	}

	if _, err := r.Run(ctx, base, 0, "clone", bare, cloneB); err != nil {
		t.Fatalf("clone B: %v", err)
	}
	configureIdentity(t, r, cloneB)
	return bare, cloneA, cloneB, r
}

func configureIdentity(t *testing.T, r *gitexec.Runner, dir string) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.Run(ctx, dir, 0, "config", "user.name", "Repokeep Test"); err != nil {
		t.Fatalf("config user.name: %v", err)
	}
	if _, err := r.Run(ctx, dir, 0, "config", "user.email", "test@example.com"); err != nil {
		t.Fatalf("config user.email: %v", err)
	}
}

func TestSyncOnceCleanAndAutoLFS(t *testing.T) {
	ctx := context.Background()
	_, cloneA, _, r := setupTwoClones(t)

	s := New(r)
	s.Hostname = "win-dev"
	cfg := config.DefaultConfig()
	repo := config.RepoConfig{Path: cloneA, Branch: "main", Remote: "origin"}

	// Add a markdown note and a PNG binary.
	if err := os.WriteFile(filepath.Join(cloneA, "topic.md"), []byte("# SQL tips\n"), 0o644); err != nil {
		t.Fatalf("write topic.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneA, "diagram.png"), []byte("fake-png-bytes"), 0o644); err != nil {
		t.Fatalf("write diagram.png: %v", err)
	}

	rep, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("SyncOnce failed: %v", err)
	}
	if rep.State != StateSynced || !rep.Pushed {
		t.Fatalf("expected StateSynced + Pushed, got %+v", rep)
	}
	if len(rep.AddedLFSRules) == 0 {
		t.Fatalf("expected *.png LFS rule to be added, got %+v", rep)
	}

	attrBytes, err := os.ReadFile(filepath.Join(cloneA, ".gitattributes"))
	if err != nil || !strings.Contains(string(attrBytes), "*.png filter=lfs") {
		t.Fatalf("expected .gitattributes to track *.png, got %q (err=%v)", string(attrBytes), err)
	}
}

func TestSyncOnceAutoPauseOnNonPinnedBranch(t *testing.T) {
	ctx := context.Background()
	_, cloneA, _, r := setupTwoClones(t)

	if _, err := r.Run(ctx, cloneA, 0, "checkout", "-b", "feature/wip"); err != nil {
		t.Fatalf("checkout feature branch: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneA, "wip.md"), []byte("wip\n"), 0o644); err != nil {
		t.Fatalf("write wip.md: %v", err)
	}

	s := New(r)
	cfg := config.DefaultConfig()
	repo := config.RepoConfig{Path: cloneA, Branch: "main", Remote: "origin"}

	rep, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("SyncOnce on feature branch: %v", err)
	}
	if rep.State != StatePaused || rep.CommittedFiles != 0 {
		t.Fatalf("expected StatePaused with 0 commits, got %+v", rep)
	}
}

func TestSyncOnceRebaseConflictCreatesConflictBranch(t *testing.T) {
	ctx := context.Background()
	_, cloneA, cloneB, r := setupTwoClones(t)

	sA := New(r)
	sA.Hostname = "mac-work"
	sB := New(r)
	sB.Hostname = "win-home"
	sB.Now = func() time.Time { return time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC) }

	cfg := config.DefaultConfig()
	repoA := config.RepoConfig{Path: cloneA, Branch: "main", Remote: "origin"}
	repoB := config.RepoConfig{Path: cloneB, Branch: "main", Remote: "origin"}

	// Machine A edits line 1 and syncs first.
	if err := os.WriteFile(filepath.Join(cloneA, "notes.md"), []byte("from mac\n"), 0o644); err != nil {
		t.Fatalf("write A: %v", err)
	}
	if rep, err := sA.SyncOnce(ctx, repoA, cfg); err != nil || rep.State != StateSynced {
		t.Fatalf("sync A failed: rep=%+v err=%v", rep, err)
	}

	// Machine B edits the same line before pulling -> rebase conflict.
	if err := os.WriteFile(filepath.Join(cloneB, "notes.md"), []byte("from win\n"), 0o644); err != nil {
		t.Fatalf("write B: %v", err)
	}
	rep, err := sB.SyncOnce(ctx, repoB, cfg)
	if err != nil {
		t.Fatalf("sync B returned unexpected error: %v", err)
	}
	if rep.State != StateNeedsAttention {
		t.Fatalf("expected StateNeedsAttention, got %+v", rep)
	}
	expectedBranch := "sync-conflict/win-home-20261208-100000"
	if rep.ConflictBranch != expectedBranch {
		t.Fatalf("expected conflict branch %q, got %q", expectedBranch, rep.ConflictBranch)
	}

	// Main on machine B should now match remote ("from mac\n") so future syncs are unblocked.
	got, err := os.ReadFile(filepath.Join(cloneB, "notes.md"))
	if err != nil || strings.TrimSpace(string(got)) != "from mac" {
		t.Fatalf("expected clone B main reset to remote content, got %q (err=%v)", string(got), err)
	}

	branches, err := r.ConflictBranches(ctx, cloneB)
	if err != nil || len(branches) != 1 || branches[0] != expectedBranch {
		t.Fatalf("expected conflict branch listed locally, got %v (err=%v)", branches, err)
	}
}

func TestSyncOnceSkipOversizedAndPushOthers(t *testing.T) {
	ctx := context.Background()
	_, cloneA, _, r := setupTwoClones(t)

	if err := os.WriteFile(filepath.Join(cloneA, "small.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write small.md: %v", err)
	}
	huge := make([]byte, 2*1024*1024+16)
	if err := os.WriteFile(filepath.Join(cloneA, "huge.dat"), huge, 0o644); err != nil {
		t.Fatalf("write huge.dat: %v", err)
	}

	maxMB := 2
	s := New(r)
	cfg := config.DefaultConfig()
	repo := config.RepoConfig{
		Path:            cloneA,
		Branch:          "main",
		Remote:          "origin",
		MaxFileMB:       &maxMB,
		OversizedPolicy: config.OversizedPolicySkip,
	}

	rep, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("SyncOnce with skip policy failed: %v", err)
	}
	if rep.State != StateSynced || !rep.Pushed || rep.CommittedFiles != 1 {
		t.Fatalf("expected StateSynced + Pushed + 1 committed file, got %+v", rep)
	}
	if len(rep.SkippedOversized) != 1 || rep.SkippedOversized[0] != "huge.dat" {
		t.Fatalf("expected huge.dat skipped, got %+v", rep.SkippedOversized)
	}
	// Verify huge.dat remains untracked in working tree.
	entries, err := r.StatusPaths(ctx, cloneA)
	if err != nil || len(entries) != 1 || entries[0].Path != "huge.dat" {
		t.Fatalf("expected huge.dat to remain untracked, got %+v err=%v", entries, err)
	}
}

func TestSyncOnceBrandNewUnpushedRepo(t *testing.T) {
	ctx := context.Background()
	r := gitexec.NewRunner()
	base := t.TempDir()
	bare := filepath.Join(base, "empty-remote.git")
	local := filepath.Join(base, "local")

	if _, err := r.Run(ctx, base, 0, "init", "--bare", "-b", "main", bare); err != nil {
		t.Fatalf("init bare: %v", err)
	}
	if _, err := r.Run(ctx, base, 0, "init", "-b", "main", local); err != nil {
		t.Fatalf("init local: %v", err)
	}
	configureIdentity(t, r, local)
	if _, err := r.Run(ctx, local, 0, "remote", "add", "origin", bare); err != nil {
		t.Fatalf("remote add: %v", err)
	}

	s := New(r)
	cfg := config.DefaultConfig()
	repo := config.RepoConfig{Path: local, Branch: "main", Remote: "origin"}

	// 1. Completely empty repo -> StateIdle, no error.
	repEmpty, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil || repEmpty.State != StateIdle {
		t.Fatalf("expected StateIdle for empty repo, got %+v err=%v", repEmpty, err)
	}

	// 2. First file -> initial commit + PushSetUpstream to empty bare remote.
	if err := os.WriteFile(filepath.Join(local, "first.md"), []byte("# First\n"), 0o644); err != nil {
		t.Fatalf("write first.md: %v", err)
	}
	repPush, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil || repPush.State != StateSynced || !repPush.Pushed {
		t.Fatalf("expected initial push to succeed, got %+v err=%v", repPush, err)
	}
}

func TestSyncOnceHonorsRepoLocalConfigFile(t *testing.T) {
	ctx := context.Background()
	_, cloneA, _, r := setupTwoClones(t)

	// Configure skip policy and 2 MB cap via committed .repokeep.toml inside the repo.
	if err := os.WriteFile(filepath.Join(cloneA, config.RepoConfigFileName), []byte("max_file_mb = 2\noversized_policy = \"skip\"\n"), 0o644); err != nil {
		t.Fatalf("write .repokeep.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneA, "ok.md"), []byte("ok\n"), 0o644); err != nil {
		t.Fatalf("write ok.md: %v", err)
	}
	huge := make([]byte, 2*1024*1024+16)
	if err := os.WriteFile(filepath.Join(cloneA, "huge.bin"), huge, 0o644); err != nil {
		t.Fatalf("write huge.bin: %v", err)
	}

	s := New(r)
	cfg := config.DefaultConfig() // global default is "block" / 50 MB
	repo := config.RepoConfig{Path: cloneA, Branch: "main", Remote: "origin"}

	rep, err := s.SyncOnce(ctx, repo, cfg)
	if err != nil {
		t.Fatalf("SyncOnce with .repokeep.toml failed: %v", err)
	}
	if rep.State != StateSynced || !rep.Pushed {
		t.Fatalf("expected StateSynced + Pushed, got %+v", rep)
	}
	if len(rep.SkippedOversized) != 1 || rep.SkippedOversized[0] != "huge.bin" {
		t.Fatalf("expected huge.bin skipped via .repokeep.toml, got %+v", rep.SkippedOversized)
	}
}
