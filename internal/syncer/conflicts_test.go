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

func TestConflictHelpersKeepLocalAndKeepRemote(t *testing.T) {
	ctx := context.Background()
	_, cloneA, cloneB, r := setupTwoClones(t)

	sA := New(r)
	sA.Hostname = "mac"
	sB := New(r)
	sB.Hostname = "win"
	sB.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }

	cfg := config.DefaultConfig()
	repoA := config.RepoConfig{Name: "notes", Path: cloneA, Branch: "main", Remote: "origin"}
	repoB := config.RepoConfig{Name: "notes", Path: cloneB, Branch: "main", Remote: "origin"}

	// Create a conflict on cloneB.
	if err := os.WriteFile(filepath.Join(cloneA, "notes.md"), []byte("remote version\n"), 0o644); err != nil {
		t.Fatalf("write cloneA notes.md: %v", err)
	}
	if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
		t.Fatalf("sync A: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneB, "notes.md"), []byte("local version\n"), 0o644); err != nil {
		t.Fatalf("write cloneB notes.md: %v", err)
	}
	rep, err := sB.SyncOnce(ctx, repoB, cfg)
	if err != nil || rep.ConflictBranch == "" {
		t.Fatalf("expected conflict branch, got rep=%+v err=%v", rep, err)
	}

	// ListConflicts finds it.
	conflicts, err := ListConflicts(ctx, r, []config.RepoConfig{repoB})
	if err != nil || len(conflicts) != 1 || conflicts[0].Branch != rep.ConflictBranch {
		t.Fatalf("ListConflicts: %+v err=%v", conflicts, err)
	}

	// DiffConflict shows notes.md.
	stat, err := DiffConflict(ctx, r, repoB, rep.ConflictBranch, false)
	if err != nil || !strings.Contains(stat, "notes.md") {
		t.Fatalf("DiffConflict stat=%q err=%v", stat, err)
	}

	// ResolveKeepLocal restores "local version" on main and deletes the conflict branch.
	if err := ResolveKeepLocal(ctx, r, repoB, rep.ConflictBranch); err != nil {
		t.Fatalf("ResolveKeepLocal: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(cloneB, "notes.md"))
	if err != nil || strings.TrimSpace(string(got)) != "local version" {
		t.Fatalf("expected local version after ResolveKeepLocal, got %q err=%v", string(got), err)
	}
	conflictsAfter, err := ListConflicts(ctx, r, []config.RepoConfig{repoB})
	if err != nil || len(conflictsAfter) != 0 {
		t.Fatalf("expected 0 conflicts after ResolveKeepLocal, got %+v err=%v", conflictsAfter, err)
	}

	// Create a second conflict and resolve via KeepRemote.
	sB.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 5, 0, 0, time.UTC) }
	if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
		t.Fatalf("sync A catchup: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneA, "notes.md"), []byte("remote v2\n"), 0o644); err != nil {
		t.Fatalf("write cloneA notes.md v2: %v", err)
	}
	if _, err := sA.SyncOnce(ctx, repoA, cfg); err != nil {
		t.Fatalf("sync A v2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneB, "notes.md"), []byte("local v2\n"), 0o644); err != nil {
		t.Fatalf("write cloneB notes.md v2: %v", err)
	}
	rep2, err := sB.SyncOnce(ctx, repoB, cfg)
	if err != nil || rep2.ConflictBranch == "" {
		t.Fatalf("expected second conflict branch, got rep=%+v err=%v", rep2, err)
	}

	if err := ResolveKeepRemote(ctx, r, repoB, rep2.ConflictBranch); err != nil {
		t.Fatalf("ResolveKeepRemote: %v", err)
	}
	got2, err := os.ReadFile(filepath.Join(cloneB, "notes.md"))
	if err != nil || strings.TrimSpace(string(got2)) != "remote v2" {
		t.Fatalf("expected remote v2 after ResolveKeepRemote, got %q err=%v", string(got2), err)
	}
	conflictsFinal, err := ListConflicts(ctx, r, []config.RepoConfig{repoB})
	if err != nil || len(conflictsFinal) != 0 {
		t.Fatalf("expected 0 conflicts after ResolveKeepRemote, got %+v err=%v", conflictsFinal, err)
	}
}
