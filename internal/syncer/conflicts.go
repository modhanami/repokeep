package syncer

import (
	"context"
	"fmt"
	"strings"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/gitexec"
)

// ConflictInfo summarizes an unresolved sync-conflict/* branch in a repo.
type ConflictInfo struct {
	RepoName     string `json:"repo_name"`
	RepoPath     string `json:"repo_path"`
	Branch       string `json:"branch"`
	PinnedBranch string `json:"pinned_branch"`
	Summary      string `json:"summary"`
}

// ListConflicts collects all local sync-conflict/* branches across repos.
func ListConflicts(ctx context.Context, runner *gitexec.Runner, repos []config.RepoConfig) ([]ConflictInfo, error) {
	if runner == nil {
		runner = gitexec.NewRunner()
	}
	var out []ConflictInfo
	for _, r := range repos {
		branches, err := runner.ConflictBranches(ctx, r.Path)
		if err != nil {
			return nil, fmt.Errorf("list conflicts in %s: %w", r.DisplayName(), err)
		}
		for _, b := range branches {
			summary, err := runner.BranchCommitSummary(ctx, r.Path, b)
			if err != nil {
				exists, checkErr := runner.LocalBranchExists(ctx, r.Path, b)
				if checkErr == nil && !exists {
					continue
				}
				return nil, fmt.Errorf("read summary for conflict branch %s in %s (%s): %w", b, r.DisplayName(), r.Path, err)
			}
			out = append(out, ConflictInfo{
				RepoName:     r.DisplayName(),
				RepoPath:     r.Path,
				Branch:       b,
				PinnedBranch: r.Branch,
				Summary:      summary,
			})
		}
	}
	return out, nil
}

// ResolveConflictBranch picks the conflict branch in repo when branchArg is empty
// (if exactly one exists) or validates branchArg exists.
func ResolveConflictBranch(ctx context.Context, runner *gitexec.Runner, repo config.RepoConfig, branchArg string) (string, error) {
	if runner == nil {
		runner = gitexec.NewRunner()
	}
	branches, err := runner.ConflictBranches(ctx, repo.Path)
	if err != nil {
		return "", err
	}
	if len(branches) == 0 {
		return "", fmt.Errorf("no sync-conflict branches found in %s", repo.DisplayName())
	}
	if strings.TrimSpace(branchArg) == "" {
		if len(branches) == 1 {
			return branches[0], nil
		}
		return "", fmt.Errorf("multiple conflict branches in %s (%s); specify branch name", repo.DisplayName(), strings.Join(branches, ", "))
	}
	for _, b := range branches {
		if b == branchArg {
			return b, nil
		}
	}
	return "", fmt.Errorf("conflict branch %q not found in %s", branchArg, repo.DisplayName())
}

// DiffConflict returns diff --stat (or full patch when patch=true) between repo.Branch and conflictBranch.
func DiffConflict(ctx context.Context, runner *gitexec.Runner, repo config.RepoConfig, conflictBranch string, patch bool) (string, error) {
	if runner == nil {
		runner = gitexec.NewRunner()
	}
	if patch {
		return runner.DiffPatch(ctx, repo.Path, repo.Branch, conflictBranch)
	}
	return runner.DiffStat(ctx, repo.Path, repo.Branch, conflictBranch)
}

// ResolveKeepRemote discards the conflict branch on remote and locally (keeping the current pinned branch state).
func ResolveKeepRemote(ctx context.Context, runner *gitexec.Runner, repo config.RepoConfig, conflictBranch string) error {
	if runner == nil {
		runner = gitexec.NewRunner()
	}
	if err := deleteRemoteConflictBranch(ctx, runner, repo, conflictBranch); err != nil {
		return err
	}
	if err := runner.DeleteBranch(ctx, repo.Path, conflictBranch, true); err != nil {
		return fmt.Errorf("delete local conflict branch %s: %w", conflictBranch, err)
	}
	return nil
}

// ResolveKeepLocal applies the conflict branch's file tree onto the pinned branch as a new commit,
// pushes it, and deletes the conflict branch on remote and locally.
func ResolveKeepLocal(ctx context.Context, runner *gitexec.Runner, repo config.RepoConfig, conflictBranch string) error {
	if runner == nil {
		runner = gitexec.NewRunner()
	}
	cur, err := runner.CurrentBranch(ctx, repo.Path)
	if err != nil {
		return err
	}
	if cur != repo.Branch {
		return fmt.Errorf("repo %s is on branch %q, expected pinned branch %q", repo.DisplayName(), cur, repo.Branch)
	}

	gitDir, err := runner.GitDir(ctx, repo.Path)
	if err != nil {
		return fmt.Errorf("resolve git dir for %s: %w", repo.DisplayName(), err)
	}
	conflictSHA, err := runner.RevParse(ctx, repo.Path, "refs/heads/"+conflictBranch)
	if err != nil {
		return fmt.Errorf("resolve local conflict branch %s: %w", conflictBranch, err)
	}
	remoteURL, err := runner.RemoteURL(ctx, repo.Path, repo.Remote)
	if err != nil {
		return fmt.Errorf("resolve remote url for %s: %w", repo.Remote, err)
	}
	expectedCleanup := pendingConflictCleanup{
		Branch:    conflictBranch,
		Remote:    repo.Remote,
		RemoteURL: remoteURL,
		BranchSHA: conflictSHA,
		PinnedRef: repo.Branch,
	}

	st, err := loadPendingState(gitDir)
	if err != nil {
		return err
	}

	resumedCleanup := st.PendingDeleteConflict.matches(expectedCleanup)
	if resumedCleanup {
		exists, remoteSHA, _, err := runner.RemoteBranchExists(ctx, repo.Path, repo.Remote, conflictBranch)
		if err != nil {
			return fmt.Errorf("inspect remote conflict branch %s/%s: %w", repo.Remote, conflictBranch, err)
		}
		if exists && remoteSHA != conflictSHA {
			return fmt.Errorf("remote conflict branch %s/%s changed since publication (expected %s, got %s); refusing blind delete", repo.Remote, conflictBranch, conflictSHA, remoteSHA)
		}
	}

	// If a prior attempt already pushed the exact resolution for this remote/SHA and failed
	// only during branch cleanup, resume cleanup without re-applying over newer commits.
	if !resumedCleanup {
		entries, err := runner.StatusPaths(ctx, repo.Path)
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			return fmt.Errorf("repo %s has uncommitted changes; commit or sync before resolving conflict", repo.DisplayName())
		}

		if err := runner.CheckoutTree(ctx, repo.Path, conflictBranch); err != nil {
			return fmt.Errorf("checkout tree from %s: %w", conflictBranch, err)
		}
		hasStaged, err := runner.HasStagedChanges(ctx, repo.Path)
		if err != nil {
			return err
		}
		if hasStaged {
			msg := fmt.Sprintf("resolve(conflict): keep local changes from %s", conflictBranch)
			if err := runner.Commit(ctx, repo.Path, msg); err != nil {
				return fmt.Errorf("commit conflict resolution: %w", err)
			}
		}
		// Always confirm publication to remote before removing conflict backup branches
		// (including retries where the resolution commit already existed locally).
		if _, err := runner.Push(ctx, repo.Path, repo.Remote, repo.Branch); err != nil {
			return fmt.Errorf("push conflict resolution: %w", err)
		}
		cleanupCopy := expectedCleanup
		if _, err := updatePendingState(gitDir, func(cur *pendingSyncState) {
			cur.PendingDeleteConflict = &cleanupCopy
		}); err != nil {
			return fmt.Errorf("persist conflict cleanup state: %w", err)
		}
	}

	if err := deleteRemoteConflictBranch(ctx, runner, repo, conflictBranch); err != nil {
		return err
	}
	if err := runner.DeleteBranch(ctx, repo.Path, conflictBranch, true); err != nil {
		return fmt.Errorf("delete local conflict branch %s: %w", conflictBranch, err)
	}
	if _, err := updatePendingState(gitDir, func(cur *pendingSyncState) {
		if cur.PendingDeleteConflict.matches(expectedCleanup) {
			cur.PendingDeleteConflict = nil
		}
	}); err != nil {
		return fmt.Errorf("clear conflict cleanup state: %w", err)
	}
	return nil
}

func deleteRemoteConflictBranch(ctx context.Context, runner *gitexec.Runner, repo config.RepoConfig, conflictBranch string) error {
	res, err := runner.DeleteRemoteBranch(ctx, repo.Path, repo.Remote, conflictBranch)
	if err == nil {
		return nil
	}
	stderr := strings.ToLower(res.Stderr)
	if strings.Contains(stderr, "remote ref does not exist") {
		return nil
	}
	return fmt.Errorf("delete remote conflict branch %s/%s: %w", repo.Remote, conflictBranch, err)
}
