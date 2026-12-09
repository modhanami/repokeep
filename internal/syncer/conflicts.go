package syncer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
	if conflictBranch == repo.Branch {
		return fmt.Errorf("conflict branch %q matches pinned branch on %s", conflictBranch, repo.DisplayName())
	}

	gitDir, err := runner.GitDir(ctx, repo.Path)
	if err != nil {
		return fmt.Errorf("resolve git dir for %s: %w", repo.DisplayName(), err)
	}
	conflictSHA, err := runner.RevParse(ctx, repo.Path, "refs/heads/"+conflictBranch)
	if err != nil {
		return fmt.Errorf("resolve local conflict branch %s: %w", conflictBranch, err)
	}
	pushURLs, err := runner.RemotePushURLs(ctx, repo.Path, repo.Remote)
	if err != nil {
		return fmt.Errorf("resolve push url for %s: %w", repo.Remote, err)
	}
	if len(pushURLs) == 0 {
		return fmt.Errorf("remote %s has no push URL configured", repo.Remote)
	}
	if len(pushURLs) > 1 {
		return fmt.Errorf("remote %s has %d push URLs; refusing ambiguous conflict cleanup", repo.Remote, len(pushURLs))
	}
	pushURL := pushURLs[0]
	receivePack, err := runner.ConfigGet(ctx, repo.Path, "remote."+repo.Remote+".receivepack")
	if err != nil {
		return fmt.Errorf("read remote.%s.receivepack: %w", repo.Remote, err)
	}
	uploadPack, err := runner.ConfigGet(ctx, repo.Path, "remote."+repo.Remote+".uploadpack")
	if err != nil {
		return fmt.Errorf("read remote.%s.uploadpack: %w", repo.Remote, err)
	}
	expectedCleanup := pendingConflictCleanup{
		Branch:     conflictBranch,
		Remote:     repo.Remote,
		PushDestID: gitexec.RemoteDestinationID(pushURL),
		BranchSHA:  conflictSHA,
		PinnedRef:  repo.Branch,
	}

	st, err := loadPendingState(ctx, gitDir)
	if err != nil {
		return err
	}

	resumedCleanup := st.PendingDeleteConflict.matches(expectedCleanup)
	if resumedCleanup {
		if err := verifyBranchPublishedAtURL(ctx, runner, repo, pushURL, uploadPack, conflictSHA); err != nil {
			return fmt.Errorf("pending cleanup record unverified for %s: %w", conflictBranch, err)
		}
	}
	var verifiedLegacy *pendingConflictCleanup
	if !resumedCleanup && st.PendingDeleteConflict.isLegacyV2ForBranch(conflictBranch) {
		if gitexec.IsSCPStyleRemote(pushURL) {
			return fmt.Errorf("unverified legacy v2 SCP pending cleanup record for %s; refusing to replay conflict tree or delete backup", conflictBranch)
		}
		expectedV2 := expectedCleanup
		expectedV2.PushDestID = gitexec.RemoteDestinationIDLegacyV2(pushURL)
		if st.PendingDeleteConflict.matches(expectedV2) {
			if err := verifyBranchPublishedAtURL(ctx, runner, repo, pushURL, uploadPack, conflictSHA); err != nil {
				return fmt.Errorf("legacy v2 cleanup record unverified for %s: %w", conflictBranch, err)
			}
			resumedCleanup = true
			copied := *st.PendingDeleteConflict
			verifiedLegacy = &copied
		} else {
			return fmt.Errorf("unverified legacy v2 pending cleanup record for %s; refusing to replay conflict tree or delete backup", conflictBranch)
		}
	} else if !resumedCleanup && st.PendingDeleteConflict.isLegacyV1ForBranch(conflictBranch) {
		if !gitexec.IsHTTPOrHTTPSRemoteURL(pushURL) && !gitexec.IsUnambiguousLocalRemote(pushURL) {
			return fmt.Errorf("unverified legacy v1 pending cleanup record for %s; refusing to replay conflict tree or delete backup", conflictBranch)
		}
		expectedV1 := expectedCleanup
		expectedV1.PushDestID = gitexec.RemoteDestinationIDLegacyV1(pushURL)
		if st.PendingDeleteConflict.matches(expectedV1) {
			if err := verifyBranchPublishedAtURL(ctx, runner, repo, pushURL, uploadPack, conflictSHA); err != nil {
				return fmt.Errorf("legacy v1 cleanup record unverified for %s: %w", conflictBranch, err)
			}
			resumedCleanup = true
			copied := *st.PendingDeleteConflict
			verifiedLegacy = &copied
		} else {
			return fmt.Errorf("unverified legacy v1 pending cleanup record for %s; refusing to replay conflict tree or delete backup", conflictBranch)
		}
	} else if !resumedCleanup && st.PendingDeleteConflict.isLegacyForBranch(conflictBranch) {
		fetchURL, fetchErr := runner.RemoteURL(ctx, repo.Path, repo.Remote)
		if fetchErr != nil {
			return fmt.Errorf("resolve fetch url for legacy cleanup check on %s: %w", conflictBranch, fetchErr)
		}
		v3Match := st.PendingDeleteConflict.matchesLegacySingleURL(conflictBranch, repo.Remote, gitexec.RemoteDestinationID(fetchURL), conflictSHA, repo.Branch)
		v2Match := !gitexec.IsSCPStyleRemote(fetchURL) &&
			st.PendingDeleteConflict.matchesLegacySingleURL(conflictBranch, repo.Remote, gitexec.RemoteDestinationIDLegacyV2(fetchURL), conflictSHA, repo.Branch)
		v1Match := (gitexec.IsHTTPOrHTTPSRemoteURL(fetchURL) || gitexec.IsUnambiguousLocalRemote(fetchURL)) &&
			st.PendingDeleteConflict.matchesLegacySingleURL(conflictBranch, repo.Remote, gitexec.RemoteDestinationIDLegacyV1(fetchURL), conflictSHA, repo.Branch)
		if fetchURL == pushURL && (v3Match || v2Match || v1Match) {
			if err := verifyBranchPublishedAtURL(ctx, runner, repo, pushURL, uploadPack, conflictSHA); err != nil {
				return fmt.Errorf("legacy pending cleanup record unverified for %s: %w", conflictBranch, err)
			}
			resumedCleanup = true
			copied := *st.PendingDeleteConflict
			verifiedLegacy = &copied
		} else {
			return fmt.Errorf("unverified legacy pending cleanup record for %s; refusing to replay conflict tree or delete backup", conflictBranch)
		}
	}

	// If a prior attempt already pushed the exact resolution for this push destination/SHA and failed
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
		// Always confirm publication to the exact resolved push endpoint before removing backups.
		refSpec := "refs/heads/" + repo.Branch + ":refs/heads/" + repo.Branch
		if _, err := runner.PushRefToURL(ctx, repo.Path, pushURL, refSpec, receivePack); err != nil {
			return fmt.Errorf("push conflict resolution: %w", err)
		}
		cleanupCopy := expectedCleanup
		if _, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
			cur.PendingDeleteConflict = &cleanupCopy
		}); err != nil {
			return fmt.Errorf("persist conflict cleanup state: %w", err)
		}
	}

	remoteAlreadyDeleted := resumedCleanup && st.PendingDeleteConflict != nil && st.PendingDeleteConflict.RemoteDeleted
	if !remoteAlreadyDeleted {
		if err := deleteRemoteConflictBranchIfMatch(ctx, runner, repo, pushURL, conflictBranch, conflictSHA, receivePack, uploadPack, resumedCleanup); err != nil {
			return err
		}
		remoteDeletedCleanup := expectedCleanup
		remoteDeletedCleanup.RemoteDeleted = true
		if _, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
			if cur.PendingDeleteConflict == nil || cur.PendingDeleteConflict.matches(expectedCleanup) || (verifiedLegacy != nil && cur.PendingDeleteConflict.equalsExact(*verifiedLegacy)) {
				cur.PendingDeleteConflict = &remoteDeletedCleanup
			}
		}); err != nil {
			return fmt.Errorf("persist remote conflict deletion state: %w", err)
		}
		verifiedLegacy = nil
	}
	if err := runner.DeleteLocalBranchIfMatch(ctx, repo.Path, conflictBranch, conflictSHA); err != nil {
		return fmt.Errorf("delete local conflict branch %s: %w", conflictBranch, err)
	}
	if _, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
		if cur.PendingDeleteConflict.matches(expectedCleanup) || (verifiedLegacy != nil && cur.PendingDeleteConflict.equalsExact(*verifiedLegacy)) {
			cur.PendingDeleteConflict = nil
		}
	}); err != nil {
		return fmt.Errorf("clear conflict cleanup state: %w", err)
	}
	return nil
}

func verifyBranchPublishedAtURL(ctx context.Context, runner *gitexec.Runner, repo config.RepoConfig, pushURL, uploadPack, conflictSHA string) (retErr error) {
	conflictTree, err := runner.RevParse(ctx, repo.Path, conflictSHA+"^{tree}")
	if err != nil || strings.TrimSpace(conflictTree) == "" {
		return fmt.Errorf("resolve conflict tree for %s: %w", conflictSHA, err)
	}
	localHead, err := runner.RevParseHead(ctx, repo.Path)
	if err != nil {
		return fmt.Errorf("resolve local HEAD on %s: %w", repo.Branch, err)
	}
	exists, remoteHead, _, err := runner.RemoteBranchExistsAtURL(ctx, repo.Path, pushURL, repo.Branch, uploadPack)
	if err != nil {
		return fmt.Errorf("check remote %s/%s: %w", repo.Remote, repo.Branch, err)
	}
	if !exists || remoteHead == "" {
		return fmt.Errorf("remote branch %s/%s not found at push URL", repo.Remote, repo.Branch)
	}
	ancTarget := remoteHead
	if remoteHead != localHead {
		hasRemote, err := runner.HasCommit(ctx, repo.Path, remoteHead)
		if err != nil {
			return fmt.Errorf("inspect remote commit %s for %s/%s: %w", remoteHead, repo.Remote, repo.Branch, err)
		}
		if !hasRemote {
			verifyRef := "refs/repokeep/verify/" + newAttemptID()
			if _, fetchErr := runner.FetchRefFromURL(ctx, repo.Path, pushURL, "refs/heads/"+repo.Branch, verifyRef, uploadPack); fetchErr != nil {
				return fmt.Errorf("fetch remote %s/%s tip %s for publication check: %w", repo.Remote, repo.Branch, remoteHead, fetchErr)
			}
			defer func() {
				timeout := runner.LocalTimeout
				if timeout <= 0 {
					timeout = 10 * time.Second
				}
				delCtx, delCancel := context.WithTimeout(context.Background(), timeout)
				defer delCancel()
				if delErr := runner.DeleteRef(delCtx, repo.Path, verifyRef); delErr != nil {
					retErr = errors.Join(retErr, fmt.Errorf("cleanup temporary verify ref %s: %w", verifyRef, delErr))
				}
			}()
			ancTarget = verifyRef
		}
		ok, ancErr := runner.IsAncestor(ctx, repo.Path, localHead, ancTarget)
		if ancErr != nil {
			return fmt.Errorf("verify publication ancestry on %s/%s: %w", repo.Remote, repo.Branch, ancErr)
		}
		if !ok {
			return fmt.Errorf("local HEAD %s is not published on remote %s/%s (%s)", localHead, repo.Remote, repo.Branch, remoteHead)
		}
	}
	hasTree, treeErr := runner.HasCommitWithTree(ctx, repo.Path, ancTarget, conflictTree)
	if treeErr != nil {
		return fmt.Errorf("verify resolved conflict tree in %s/%s lineage: %w", repo.Remote, repo.Branch, treeErr)
	}
	if !hasTree {
		return fmt.Errorf("resolved conflict tree %s not present in published %s/%s history", conflictTree, repo.Remote, repo.Branch)
	}
	return nil
}

func deleteRemoteConflictBranchIfMatch(ctx context.Context, runner *gitexec.Runner, repo config.RepoConfig, pushURL, conflictBranch, expectedSHA, receivePack, uploadPack string, resumedCleanup bool) error {
	res, err := runner.DeleteRemoteBranchIfMatchAtURL(ctx, repo.Path, pushURL, conflictBranch, expectedSHA, receivePack)
	if err == nil {
		return nil
	}
	stderr := strings.ToLower(res.Stderr)
	if strings.Contains(stderr, "remote ref does not exist") {
		return nil
	}
	if !gitexec.IsNetworkError(res.Stderr) {
		exists, remoteSHA, _, checkErr := runner.RemoteBranchExistsAtURL(ctx, repo.Path, pushURL, conflictBranch, uploadPack)
		if checkErr == nil && exists && remoteSHA != expectedSHA {
			return fmt.Errorf("remote conflict branch %s/%s changed (expected %s, got %s); keeping local backup: %w", repo.Remote, conflictBranch, expectedSHA, remoteSHA, err)
		}
		if resumedCleanup && strings.Contains(stderr, "stale info") {
			absRes, absErr := runner.DeleteRemoteBranchIfAbsentAtURL(ctx, repo.Path, pushURL, conflictBranch, receivePack)
			if absErr == nil || strings.Contains(strings.ToLower(absRes.Stderr), "remote ref does not exist") {
				return nil
			}
			err = errors.Join(err, absErr)
		}
	}
	return fmt.Errorf("delete remote conflict branch %s/%s: %w", repo.Remote, conflictBranch, err)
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
