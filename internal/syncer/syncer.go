package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/gitexec"
	"github.com/modhanami/repokeep/internal/lfsguard"
)

// RepoState represents the current sync state of a repository.
type RepoState string

const (
	StateIdle           RepoState = "idle"
	StateSynced         RepoState = "synced"
	StateSyncing        RepoState = "syncing"
	StatePaused         RepoState = "paused"
	StateOffline        RepoState = "offline"
	StateNeedsAttention RepoState = "needs_attention"
)

// SyncReport summarizes the result of a single sync cycle (or dry-run preview).
type SyncReport struct {
	RepoPath         string    `json:"repo_path"`
	SyncMode         string    `json:"sync_mode,omitempty"`
	DryRun           bool      `json:"dry_run,omitempty"`
	State            RepoState `json:"state"`
	Message          string    `json:"message"`
	CommitMessage    string    `json:"commit_message,omitempty"`
	CommittedFiles   int       `json:"committed_files"`
	Pulled           bool      `json:"pulled"`
	Pushed           bool      `json:"pushed"`
	ConflictBranch   string    `json:"conflict_branch,omitempty"`
	AddedLFSRules    []string  `json:"added_lfs_rules,omitempty"`
	SkippedOversized []string  `json:"skipped_oversized,omitempty"`
	WouldCommitFiles []string  `json:"would_commit_files,omitempty"`
	WouldPullCommits int       `json:"would_pull_commits,omitempty"`
	WouldPushCommits int       `json:"would_push_commits,omitempty"`
	HooksRun         []string  `json:"hooks_run,omitempty"`
	WouldRunHooks    []string  `json:"would_run_hooks,omitempty"`
	Warnings         []string  `json:"warnings,omitempty"`
	CompletedAt      time.Time `json:"completed_at"`
}

// Syncer runs serialized sync cycles per repository.
type Syncer struct {
	Git         *gitexec.Runner
	Hostname    string
	Now         func() time.Time
	HookTimeout time.Duration

	mu        sync.Mutex
	repoLocks map[string]*sync.Mutex
}

// New constructs a Syncer with default git runner and hostname.
func New(runner *gitexec.Runner) *Syncer {
	if runner == nil {
		runner = gitexec.NewRunner()
	}
	host, _ := os.Hostname()
	return &Syncer{
		Git:         runner,
		Hostname:    sanitizeHost(host),
		Now:         time.Now,
		HookTimeout: defaultHookTimeout,
		repoLocks:   make(map[string]*sync.Mutex),
	}
}

func (s *Syncer) canonicalLockKey(ctx context.Context, p string) string {
	target := p
	if s.Git != nil {
		if root, err := s.Git.RepoRoot(ctx, p); err == nil && strings.TrimSpace(root) != "" {
			target = root
		}
	}
	if abs, err := filepath.Abs(target); err == nil {
		target = abs
	}
	if eval, err := filepath.EvalSymlinks(target); err == nil {
		target = eval
	}
	key := filepath.ToSlash(filepath.Clean(target))
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}

func (s *Syncer) lockRepo(ctx context.Context, path string) func() {
	key := s.canonicalLockKey(ctx, path)
	s.mu.Lock()
	m, ok := s.repoLocks[key]
	if !ok {
		m = &sync.Mutex{}
		s.repoLocks[key] = m
	}
	s.mu.Unlock()

	m.Lock()
	return m.Unlock
}

// SyncOnce executes one full sync cycle for repo.
func (s *Syncer) SyncOnce(ctx context.Context, repo config.RepoConfig, cfg config.Config) (report SyncReport, retErr error) {
	unlock := s.lockRepo(ctx, repo.Path)
	defer unlock()

	nowFn := s.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	effCfg, autoLFS, _, effErr := cfg.ResolveEffective(repo)
	if effErr != nil {
		report = SyncReport{
			RepoPath:    repo.Path,
			SyncMode:    normalizeSyncMode(cfg.EffectiveFor(repo).SyncMode),
			State:       StateNeedsAttention,
			Message:     fmt.Sprintf("invalid %s: %v", config.RepoConfigFileName, effErr),
			CompletedAt: nowFn(),
		}
		return report, effErr
	}
	mode := normalizeSyncMode(effCfg.SyncMode)

	report = SyncReport{
		RepoPath:    repo.Path,
		SyncMode:    mode,
		State:       StateSynced,
		CompletedAt: nowFn(),
	}

	if stopped, err := s.checkPreconditions(ctx, repo, &report); stopped || err != nil {
		return report, err
	}

	gitDir, err := s.Git.GitDir(ctx, repo.Path)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to resolve git directory"
		return report, err
	}
	pending, err := loadPendingState(ctx, gitDir)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to load pending sync state"
		return report, err
	}

	// Reconcile any interrupted pull attempt where HEAD may already have advanced.
	if pending.PullAttemptFromHead != "" {
		if err := s.reconcilePullAttempt(ctx, repo.Path, gitDir, &pending, pending.PullAttemptID, pending.PullAttemptFromHead, pending.PullAttemptTargetHead, pending.PullAttemptWantPostPull); err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to update recovered sync state"
			return report, err
		}
	}

	// Complete any pending post-pull LFS hydration or hook BEFORE staging/committing/pushing new work.
	if pending.PendingLFSPull || pending.PendingPostPull {
		if err := s.completePendingPostPull(ctx, repo, gitDir, &pending, &report); err != nil {
			return report, err
		}
	}

	// Step 2 & 3: Local LFS guardrails, pre_commit_hook, stage, and commit (skipped in pull_only mode).
	if mode != config.SyncModePullOnly {
		entries, err := s.Git.StatusPaths(ctx, repo.Path)
		if err != nil {
			report.State = StateNeedsAttention
			report.Message = "git status failed"
			return report, err
		}

		if len(entries) > 0 && strings.TrimSpace(repo.PreCommitHook) != "" {
			if err := s.runHook(ctx, "pre_commit", repo.PreCommitHook, repo); err != nil {
				report.State = StateNeedsAttention
				report.Message = "pre_commit hook failed"
				return report, err
			}
			report.HooksRun = append(report.HooksRun, "pre_commit")
			entries, err = s.Git.StatusPaths(ctx, repo.Path)
			if err != nil {
				report.State = StateNeedsAttention
				report.Message = "git status failed after pre_commit hook"
				return report, err
			}
		}

		relPaths := statusRelPaths(entries)
		checkAttrFn := func(paths []string) (map[string]string, error) {
			return s.Git.CheckAttr(ctx, repo.Path, "filter", paths)
		}
		lfsOut, err := lfsguard.InspectAndTrack(repo.Path, relPaths, lfsguard.Options{
			ThresholdMB:     effCfg.LFSThresholdMB,
			MaxFileMB:       effCfg.MaxFileMB,
			OversizedPolicy: effCfg.OversizedPolicy,
			AutoLFS:         &autoLFS,
			Extensions:      effCfg.LFSExtensions,
			IgnoreGlobs:     effCfg.IgnoreGlobs,
			CheckFilterAttr: checkAttrFn,
		})
		if err != nil {
			var tooLarge *lfsguard.FileTooLargeError
			if errors.As(err, &tooLarge) {
				report.State = StateNeedsAttention
				report.Message = tooLarge.Error()
				return report, err
			}
			report.State = StateNeedsAttention
			report.Message = "LFS guardrail failed"
			return report, err
		}
		report.AddedLFSRules = lfsOut.AddedRules
		report.SkippedOversized = lfsOut.SkippedOversized

		stageable := filterStageablePaths(relPaths, effCfg.IgnoreGlobs, lfsOut.SkippedOversized)
		needsLFSFilter := lfsOut.AttributesUpdated || len(lfsOut.TrackedFiles) > 0
		if !needsLFSFilter && len(stageable) > 0 {
			attrs, attrErr := checkAttrFn(stageable)
			if attrErr != nil {
				report.State = StateNeedsAttention
				report.Message = "failed to inspect gitattributes filter"
				return report, fmt.Errorf("check gitattributes filter: %w", attrErr)
			}
			for _, p := range stageable {
				if attrs[p] == "lfs" {
					needsLFSFilter = true
					break
				}
			}
		}
		if needsLFSFilter {
			if err := s.ensureLFSCleanFilter(ctx, repo.Path); err != nil {
				report.State = StateNeedsAttention
				report.Message = "Git LFS clean filter is not configured"
				return report, err
			}
		}

		// Stage .gitattributes first so Git LFS clean filters apply on first commit.
		if lfsOut.AttributesUpdated {
			if err := s.Git.StagePath(ctx, repo.Path, ".gitattributes"); err != nil {
				report.State = StateNeedsAttention
				report.Message = "failed to stage .gitattributes"
				return report, err
			}
		}

		if len(entries) > 0 || lfsOut.AttributesUpdated {
			if err := s.Git.StageAllExcluding(ctx, repo.Path, effCfg.IgnoreGlobs, lfsOut.SkippedOversized); err != nil {
				report.State = StateNeedsAttention
				report.Message = "git add failed"
				return report, err
			}
			hasStaged, err := s.Git.HasStagedChanges(ctx, repo.Path)
			if err != nil {
				report.State = StateNeedsAttention
				report.Message = "failed to inspect staged changes"
				return report, err
			}
			if hasStaged {
				staged, err := s.Git.StagedFiles(ctx, repo.Path)
				if err != nil {
					report.State = StateNeedsAttention
					report.Message = "failed to list staged files"
					return report, err
				}
				msg := config.RenderCommitMessage(effCfg.CommitMessageTemplate, config.CommitTemplateData{
					Host:   s.host(),
					Repo:   repo.DisplayName(),
					Branch: repo.Branch,
					Files:  staged,
					Now:    nowFn(),
				})
				if err := s.Git.Commit(ctx, repo.Path, msg); err != nil {
					report.State = StateNeedsAttention
					report.Message = "git commit failed"
					return report, err
				}
				report.CommitMessage = msg
				report.CommittedFiles = len(staged)
			}
		}
	}

	// Handle brand-new repositories with no local commits yet.
	hasCommits, err := s.Git.HasCommits(ctx, repo.Path)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to inspect repository HEAD"
		return report, err
	}
	if !hasCommits {
		if mode == config.SyncModePushOnly {
			report.State = StateIdle
			report.Message = finalizeMessage("empty repository", report.SkippedOversized)
			report.CompletedAt = nowFn()
			return report, nil
		}
		fetchID := newAttemptID()
		fetchRef := "refs/repokeep/fetch/" + fetchID
		defer s.cleanupFetchRef(repo.Path, fetchRef, &report)
		if res, err := s.Git.FetchToRef(ctx, repo.Path, repo.Remote, repo.Branch, fetchRef); err != nil {
			if gitexec.IsNetworkError(res.Stderr) {
				report.State = StateOffline
				report.Message = "offline: remote fetch failed"
				return report, err
			}
			if isMissingRemoteRef(res.Stderr) {
				report.State = StateIdle
				report.Message = finalizeMessage("empty repository", report.SkippedOversized)
				report.CompletedAt = nowFn()
				return report, nil
			}
			report.State = StateNeedsAttention
			report.Message = "remote fetch failed"
			return report, err
		}
		// Remote branch exists while local HEAD is unborn: initialize from remote.
		if mode == config.SyncModePullOnly {
			entries, err := s.Git.StatusPaths(ctx, repo.Path)
			if err != nil {
				report.State = StateNeedsAttention
				report.Message = "git status failed"
				return report, err
			}
			if len(entries) > 0 {
				report.State = StatePaused
				report.Message = "auto-paused (pull_only): uncommitted local changes prevent pull"
				report.CompletedAt = nowFn()
				return report, nil
			}
		}
		targetHead, revErr := s.Git.RevParse(ctx, repo.Path, fetchRef)
		if revErr != nil || targetHead == "" {
			report.State = StateNeedsAttention
			report.Message = "failed to resolve fetched remote commit"
			if revErr == nil {
				revErr = errors.New("fetched remote target commit unavailable")
			}
			return report, revErr
		}
		// Re-check branch ref existence right before initialization so we never reset a concurrently committed local branch.
		existsNow, existsErr := s.Git.LocalBranchExists(ctx, repo.Path, repo.Branch)
		if existsErr != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to inspect local branch state"
			return report, existsErr
		}
		if existsNow {
			report.State = StateNeedsAttention
			report.Message = "local branch acquired commits concurrently; retry sync"
			return report, fmt.Errorf("branch %q already exists", repo.Branch)
		}
		attemptID := fetchID
		wantPostPull := strings.TrimSpace(repo.PostPullHook) != ""
		if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
			cur.PullAttemptID = attemptID
			cur.PullAttemptFromHead = "<unborn>"
			cur.PullAttemptTargetHead = targetHead
			cur.PullAttemptWantPostPull = wantPostPull
		}); err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to persist pull intent"
			return report, err
		} else {
			pending = st
		}
		if _, err := s.Git.InitUnbornBranch(ctx, repo.Path, repo.Branch, targetHead); err != nil {
			if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, "<unborn>", targetHead, wantPostPull); recErr != nil {
				err = errors.Join(err, fmt.Errorf("reconcile pull intent: %w", recErr))
			}
			report.State = StateNeedsAttention
			report.Message = "initial pull failed"
			return report, err
		}
		report.Pulled = true
		if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
			if cur.PullAttemptID == attemptID {
				cur.PullAttemptID = ""
				cur.PullAttemptFromHead = ""
				cur.PullAttemptTargetHead = ""
				cur.PullAttemptWantPostPull = false
			}
			cur.PendingLFSPull = true
			if wantPostPull {
				cur.PendingPostPull = true
			}
		}); err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to persist pending sync state"
			return report, err
		} else {
			pending = st
		}
		if err := s.completePendingPostPull(ctx, repo, gitDir, &pending, &report); err != nil {
			return report, err
		}
		report.State = StateSynced
		if mode == config.SyncModePullOnly {
			report.Message = "synced (pull_only)"
		} else {
			report.Message = finalizeMessage("synced", report.SkippedOversized)
		}
		report.CompletedAt = nowFn()
		return report, nil
	}

	// Step 4: Capture pre-fetch fork point before updating remote-tracking reflog, then fetch into attempt ref.
	trackingRef := "refs/remotes/" + repo.Remote + "/" + repo.Branch
	var preFetchForkPoint string
	var hasPreFetchForkPoint bool
	var preFetchForkErr error
	if hasTrackingRef, trErr := s.Git.RefExists(ctx, repo.Path, trackingRef); trErr != nil {
		preFetchForkErr = trErr
	} else if hasTrackingRef {
		preFetchForkPoint, hasPreFetchForkPoint, preFetchForkErr = s.Git.MergeBaseForkPoint(ctx, repo.Path, trackingRef, "HEAD")
	}
	fetchID := newAttemptID()
	fetchRef := "refs/repokeep/fetch/" + fetchID
	defer s.cleanupFetchRef(repo.Path, fetchRef, &report)
	if res, err := s.Git.FetchToRef(ctx, repo.Path, repo.Remote, repo.Branch, fetchRef); err != nil {
		if gitexec.IsNetworkError(res.Stderr) {
			report.State = StateOffline
			report.Message = "offline: remote fetch failed"
			return report, err
		}
		// Brand-new remote where pinned branch does not exist yet.
		if isMissingRemoteRef(res.Stderr) {
			if mode == config.SyncModePullOnly {
				report.State = StateIdle
				report.Message = "pull_only: remote branch not yet created"
				report.CompletedAt = nowFn()
				return report, nil
			}
			pushRes, pErr := s.Git.PushSetUpstream(ctx, repo.Path, repo.Remote, repo.Branch)
			if pErr != nil {
				if gitexec.IsNetworkError(pushRes.Stderr) {
					report.State = StateOffline
					report.Message = "offline: initial push failed"
					return report, pErr
				}
				report.State = StateNeedsAttention
				report.Message = "initial push failed"
				return report, pErr
			}
			report.Pushed = true
			report.State = StateSynced
			report.Message = finalizeMessage("synced (initial push)", report.SkippedOversized)
			report.CompletedAt = nowFn()
			return report, nil
		}
		report.State = StateNeedsAttention
		report.Message = "remote fetch failed"
		return report, err
	}

	targetHead, err := s.Git.RevParse(ctx, repo.Path, fetchRef)
	if err != nil || targetHead == "" {
		report.State = StateNeedsAttention
		report.Message = "failed to resolve fetched remote commit"
		if err == nil {
			err = errors.New("fetched remote target commit unavailable")
		}
		return report, err
	}

	ahead, behind, err := s.Git.AheadBehindRev(ctx, repo.Path, targetHead)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to compute ahead/behind"
		return report, err
	}

	// Pull-only mode: pull cleanly when remote is ahead, never commit or push.
	if mode == config.SyncModePullOnly {
		if behind > 0 {
			entries, err := s.Git.StatusPaths(ctx, repo.Path)
			if err != nil {
				report.State = StateNeedsAttention
				report.Message = "git status failed"
				return report, err
			}
			if len(entries) > 0 {
				report.State = StatePaused
				report.Message = "auto-paused (pull_only): uncommitted local changes prevent pull"
				report.CompletedAt = nowFn()
				return report, nil
			}
			prePullHead, headErr := s.Git.RevParseHead(ctx, repo.Path)
			if headErr != nil {
				report.State = StateNeedsAttention
				report.Message = "failed to capture HEAD before pull"
				return report, headErr
			}
			attemptID := fetchID
			wantPostPull := strings.TrimSpace(repo.PostPullHook) != ""
			if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
				cur.PullAttemptID = attemptID
				cur.PullAttemptFromHead = prePullHead
				cur.PullAttemptTargetHead = targetHead
				cur.PullAttemptWantPostPull = wantPostPull
			}); err != nil {
				report.State = StateNeedsAttention
				report.Message = "failed to persist pull intent"
				return report, err
			} else {
				pending = st
			}
			if ahead == 0 {
				if _, err := s.Git.MergeFastForward(ctx, repo.Path, targetHead); err != nil {
					if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
						err = errors.Join(err, fmt.Errorf("reconcile pull intent: %w", recErr))
					}
					report.State = StateNeedsAttention
					report.Message = "pull_only: pull failed"
					return report, err
				}
			} else {
				outcome, rErr := s.applyRebase(ctx, repo, targetHead, preFetchForkPoint, hasPreFetchForkPoint, preFetchForkErr)
				if rErr != nil {
					if outcome != rebaseDirtyInProgress {
						if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
							rErr = errors.Join(rErr, fmt.Errorf("reconcile pull intent: %w", recErr))
						}
					}
					report.State = StateNeedsAttention
					switch {
					case ctx.Err() != nil:
						report.Message = "pull_only: pull canceled"
					case outcome == rebaseConflictAborted:
						report.Message = "pull_only: local commits diverge from remote"
					default:
						report.Message = "pull_only: pull failed"
					}
					return report, rErr
				}
			}
			report.Pulled = true
			if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
				if cur.PullAttemptID == attemptID {
					cur.PullAttemptID = ""
					cur.PullAttemptFromHead = ""
					cur.PullAttemptTargetHead = ""
					cur.PullAttemptWantPostPull = false
				}
				cur.PendingLFSPull = true
				if wantPostPull {
					cur.PendingPostPull = true
				}
			}); err != nil {
				report.State = StateNeedsAttention
				report.Message = "failed to persist pending sync state"
				return report, err
			} else {
				pending = st
			}
		}
		if err := s.completePendingPostPull(ctx, repo, gitDir, &pending, &report); err != nil {
			return report, err
		}
		report.State = StateSynced
		report.Message = "synced (pull_only)"
		report.CompletedAt = nowFn()
		return report, nil
	}

	// Push-only mode: never pull; push local commits if remote is not ahead.
	if mode == config.SyncModePushOnly {
		if ahead > 0 && behind > 0 {
			report.State = StateNeedsAttention
			report.Message = fmt.Sprintf("push_only: remote is ahead by %d commit(s) (manual pull required)", behind)
			return report, fmt.Errorf("push_only: remote %s/%s is ahead by %d commit(s)", repo.Remote, repo.Branch, behind)
		}
		if ahead > 0 {
			pushRes, err := s.Git.Push(ctx, repo.Path, repo.Remote, repo.Branch)
			if err != nil {
				if gitexec.IsNetworkError(pushRes.Stderr) {
					report.State = StateOffline
					report.Message = "offline: push failed"
					return report, err
				}
				report.State = StateNeedsAttention
				report.Message = "push failed"
				return report, err
			}
			report.Pushed = true
		}
		report.State = StateSynced
		report.Message = finalizeMessage("synced (push_only)", report.SkippedOversized)
		report.CompletedAt = nowFn()
		return report, nil
	}

	// Two-way mode: fast-forward or fork-point rebase onto fetched remote commit, pull LFS, run post_pull_hook, and push.
	if behind > 0 {
		prePullHead, headErr := s.Git.RevParseHead(ctx, repo.Path)
		if headErr != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to capture HEAD before pull"
			return report, headErr
		}
		statusEntries, stErr := s.Git.StatusPaths(ctx, repo.Path)
		if stErr != nil {
			report.State = StateNeedsAttention
			report.Message = "git status failed before pull"
			return report, stErr
		}
		hasTrackedDirty := false
		for _, e := range statusEntries {
			if e.Code != "??" {
				hasTrackedDirty = true
				break
			}
		}
		attemptID := fetchID
		wantPostPull := strings.TrimSpace(repo.PostPullHook) != ""
		if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
			cur.PullAttemptID = attemptID
			cur.PullAttemptFromHead = prePullHead
			cur.PullAttemptTargetHead = targetHead
			cur.PullAttemptWantPostPull = wantPostPull
		}); err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to persist pull intent"
			return report, err
		} else {
			pending = st
		}
		if ahead == 0 && !hasTrackedDirty {
			if _, err := s.Git.MergeFastForward(ctx, repo.Path, targetHead); err != nil {
				if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
					err = errors.Join(err, fmt.Errorf("reconcile pull intent: %w", recErr))
				}
				report.State = StateNeedsAttention
				report.Message = "pull failed (worktree preserved)"
				return report, err
			}
		} else {
			outcome, rErr := s.applyRebase(ctx, repo, targetHead, preFetchForkPoint, hasPreFetchForkPoint, preFetchForkErr)
			if rErr != nil {
				if outcome != rebaseConflictAborted {
					if outcome != rebaseDirtyInProgress {
						if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
							rErr = errors.Join(rErr, fmt.Errorf("reconcile pull intent: %w", recErr))
						}
					}
					report.State = StateNeedsAttention
					if ctx.Err() != nil {
						report.Message = "pull canceled"
					} else {
						report.Message = "pull failed (worktree preserved)"
					}
					return report, rErr
				}
				// Rebase conflict: abort already restored prePullHead, verify clean worktree, preserve local work on conflict branch, then advance safely.
				if dirtyAfterAbort, stErr := s.Git.StatusPaths(ctx, repo.Path); stErr != nil {
					report.State = StateNeedsAttention
					report.Message = "rebase conflict: failed to inspect worktree after abort"
					return report, fmt.Errorf("inspect worktree after rebase abort: %w", stErr)
				} else if len(dirtyAfterAbort) > 0 {
					workErr := fmt.Errorf("worktree has %d uncommitted path(s) after rebase abort", len(dirtyAfterAbort))
					if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
						workErr = errors.Join(workErr, fmt.Errorf("reconcile pull intent: %w", recErr))
					}
					report.State = StateNeedsAttention
					report.Message = "rebase conflict aborted with uncommitted worktree changes (reset skipped to prevent data loss)"
					return report, workErr
				}
				conflictBranch := fmt.Sprintf("sync-conflict/%s-%s", s.host(), nowFn().UTC().Format("20060102-150405"))
				if bErr := s.Git.CreateBranchAt(ctx, repo.Path, conflictBranch, prePullHead); bErr != nil {
					if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
						bErr = errors.Join(bErr, fmt.Errorf("reconcile pull intent: %w", recErr))
					}
					report.State = StateNeedsAttention
					report.Message = "failed to create conflict branch"
					return report, bErr
				}
				if _, pErr := s.Git.Push(ctx, repo.Path, repo.Remote, conflictBranch); pErr != nil {
					if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
						pErr = errors.Join(pErr, fmt.Errorf("reconcile pull intent: %w", recErr))
					}
					report.State = StateNeedsAttention
					report.ConflictBranch = conflictBranch
					report.Message = fmt.Sprintf("conflict branch %s created locally (push failed)", conflictBranch)
					return report, pErr
				}
				if dirtyAfterPush, stErr := s.Git.StatusPaths(ctx, repo.Path); stErr != nil {
					if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
						stErr = errors.Join(stErr, fmt.Errorf("reconcile pull intent: %w", recErr))
					}
					report.State = StateNeedsAttention
					report.ConflictBranch = conflictBranch
					report.Message = "conflict branch pushed; failed to inspect worktree before reset"
					return report, fmt.Errorf("inspect worktree after conflict backup push: %w", stErr)
				} else if len(dirtyAfterPush) > 0 {
					workErr := fmt.Errorf("worktree or index has %d uncommitted path(s) after conflict backup push", len(dirtyAfterPush))
					if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, attemptID, prePullHead, targetHead, wantPostPull); recErr != nil {
						workErr = errors.Join(workErr, fmt.Errorf("reconcile pull intent: %w", recErr))
					}
					report.State = StateNeedsAttention
					report.ConflictBranch = conflictBranch
					report.Message = "conflict branch pushed; worktree or index modified during push (reset skipped to prevent data loss)"
					return report, workErr
				}
				resetAttemptID := newAttemptID()
				if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
					cur.PullAttemptID = resetAttemptID
					cur.PullAttemptFromHead = prePullHead
					cur.PullAttemptTargetHead = targetHead
					cur.PullAttemptWantPostPull = false
				}); err != nil {
					report.State = StateNeedsAttention
					report.ConflictBranch = conflictBranch
					report.Message = "failed to persist conflict reset intent"
					return report, err
				} else {
					pending = st
				}
				if rErr := s.Git.ResetKeep(ctx, repo.Path, targetHead); rErr != nil {
					if recErr := s.reconcilePullAttemptOnError(repo.Path, gitDir, &pending, resetAttemptID, prePullHead, targetHead, false); recErr != nil {
						rErr = errors.Join(rErr, fmt.Errorf("reconcile reset intent: %w", recErr))
					}
					report.State = StateNeedsAttention
					report.ConflictBranch = conflictBranch
					report.Message = "failed to fast-forward after conflict"
					return report, rErr
				}
				if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
					if cur.PullAttemptID == resetAttemptID {
						cur.PullAttemptID = ""
						cur.PullAttemptFromHead = ""
						cur.PullAttemptTargetHead = ""
						cur.PullAttemptWantPostPull = false
					}
					cur.PendingLFSPull = true
				}); err != nil {
					report.State = StateNeedsAttention
					report.ConflictBranch = conflictBranch
					report.Message = "failed to persist pending LFS state after conflict"
					return report, err
				} else {
					pending = st
				}
				if lfsRes, lfsErr := s.Git.LFSPull(ctx, repo.Path); lfsErr != nil {
					report.Pulled = true
					report.ConflictBranch = conflictBranch
					if gitexec.IsNetworkError(lfsRes.Stderr) {
						report.State = StateOffline
						report.Message = fmt.Sprintf("conflict preserved on %s, but offline during git lfs pull", conflictBranch)
						return report, lfsErr
					}
					report.State = StateNeedsAttention
					report.Message = fmt.Sprintf("conflict preserved on %s, but git lfs pull failed", conflictBranch)
					return report, lfsErr
				}
				if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
					cur.PendingLFSPull = false
				}); err != nil {
					report.State = StateNeedsAttention
					report.ConflictBranch = conflictBranch
					report.Message = "failed to update pending sync state"
					return report, err
				} else {
					pending = st
				}
				report.State = StateNeedsAttention
				report.Pulled = true
				report.ConflictBranch = conflictBranch
				report.Message = fmt.Sprintf("conflict preserved on branch %s", conflictBranch)
				report.CompletedAt = nowFn()
				return report, nil
			}
		}

		report.Pulled = true
		if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
			if cur.PullAttemptID == attemptID {
				cur.PullAttemptID = ""
				cur.PullAttemptFromHead = ""
				cur.PullAttemptTargetHead = ""
				cur.PullAttemptWantPostPull = false
			}
			cur.PendingLFSPull = true
			if wantPostPull {
				cur.PendingPostPull = true
			}
		}); err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to persist pending sync state"
			return report, err
		} else {
			pending = st
		}
	}

	if err := s.completePendingPostPull(ctx, repo, gitDir, &pending, &report); err != nil {
		return report, err
	}

	// Recompute ahead count after pull and post_pull_hook so any hook-created commits are pushed.
	ahead, _, err = s.Git.AheadBehind(ctx, repo.Path, repo.Remote, repo.Branch)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to recompute ahead count"
		return report, err
	}

	// Step 5: Push local commits.
	if ahead > 0 {
		pushRes, err := s.Git.Push(ctx, repo.Path, repo.Remote, repo.Branch)
		if err != nil {
			if gitexec.IsNetworkError(pushRes.Stderr) {
				report.State = StateOffline
				report.Message = "offline: push failed"
				return report, err
			}
			report.State = StateNeedsAttention
			report.Message = "push failed"
			return report, err
		}
		report.Pushed = true
	}

	report.State = StateSynced
	report.Message = finalizeMessage("synced", report.SkippedOversized)
	report.CompletedAt = nowFn()
	return report, nil
}

// DryRun previews what SyncOnce would do without mutating .gitattributes, index, commits, branches, or remote.
func (s *Syncer) DryRun(ctx context.Context, repo config.RepoConfig, cfg config.Config) (SyncReport, error) {
	unlock := s.lockRepo(ctx, repo.Path)
	defer unlock()

	nowFn := s.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	effCfg, autoLFS, _, effErr := cfg.ResolveEffective(repo)
	if effErr != nil {
		return SyncReport{
			RepoPath:    repo.Path,
			SyncMode:    normalizeSyncMode(cfg.EffectiveFor(repo).SyncMode),
			DryRun:      true,
			State:       StateNeedsAttention,
			Message:     fmt.Sprintf("invalid %s: %v", config.RepoConfigFileName, effErr),
			CompletedAt: nowFn(),
		}, effErr
	}
	mode := normalizeSyncMode(effCfg.SyncMode)

	report := SyncReport{
		RepoPath:    repo.Path,
		SyncMode:    mode,
		DryRun:      true,
		State:       StateSynced,
		CompletedAt: nowFn(),
	}

	if stopped, err := s.checkPreconditions(ctx, repo, &report); stopped || err != nil {
		return report, err
	}

	entries, err := s.Git.StatusPaths(ctx, repo.Path)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "git status failed"
		return report, err
	}
	relPaths := statusRelPaths(entries)

	if mode != config.SyncModePullOnly {
		lfsOut, err := lfsguard.InspectAndTrack(repo.Path, relPaths, lfsguard.Options{
			ThresholdMB:     effCfg.LFSThresholdMB,
			MaxFileMB:       effCfg.MaxFileMB,
			OversizedPolicy: effCfg.OversizedPolicy,
			AutoLFS:         &autoLFS,
			DryRun:          true,
			Extensions:      effCfg.LFSExtensions,
			IgnoreGlobs:     effCfg.IgnoreGlobs,
			CheckFilterAttr: func(paths []string) (map[string]string, error) {
				return s.Git.CheckAttr(ctx, repo.Path, "filter", paths)
			},
		})
		if err != nil {
			var tooLarge *lfsguard.FileTooLargeError
			if errors.As(err, &tooLarge) {
				report.State = StateNeedsAttention
				report.Message = "dry-run: blocked - " + tooLarge.Error()
				return report, err
			}
			report.State = StateNeedsAttention
			report.Message = "dry-run: LFS guardrail failed"
			return report, err
		}
		report.AddedLFSRules = lfsOut.AddedRules
		report.SkippedOversized = lfsOut.SkippedOversized

		wouldCommit := filterStageablePaths(relPaths, effCfg.IgnoreGlobs, lfsOut.SkippedOversized)
		if len(lfsOut.AddedRules) > 0 && !containsString(wouldCommit, ".gitattributes") {
			wouldCommit = append([]string{".gitattributes"}, wouldCommit...)
		}
		if len(wouldCommit) > 0 {
			report.WouldCommitFiles = wouldCommit
			report.CommittedFiles = len(wouldCommit)
			report.CommitMessage = config.RenderCommitMessage(effCfg.CommitMessageTemplate, config.CommitTemplateData{
				Host:   s.host(),
				Repo:   repo.DisplayName(),
				Branch: repo.Branch,
				Files:  wouldCommit,
				Now:    nowFn(),
			})
			if strings.TrimSpace(repo.PreCommitHook) != "" {
				report.WouldRunHooks = append(report.WouldRunHooks, "pre_commit")
			}
		}
	}

	hasCommits, err := s.Git.HasCommits(ctx, repo.Path)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to inspect repository HEAD"
		return report, err
	}
	if !hasCommits && mode == config.SyncModePushOnly {
		if len(report.WouldCommitFiles) > 0 {
			report.WouldPushCommits = 1
			report.State = StateSynced
			report.Message = finalizeMessage(formatDryRunSummary(report), report.SkippedOversized)
		} else {
			report.State = StateIdle
			report.Message = finalizeMessage("dry-run: empty repository", report.SkippedOversized)
		}
		report.CompletedAt = nowFn()
		return report, nil
	}

	// Isolated remote inspection without mutating local refs, FETCH_HEAD, or index.
	ahead, behind, remoteExists, res, err := s.Git.InspectRemoteAheadBehind(ctx, repo.Path, repo.Remote, repo.Branch, hasCommits)
	if err != nil {
		if gitexec.IsNetworkError(res.Stderr) {
			report.State = StateOffline
			report.Message = "dry-run: offline (remote inspect failed)"
			return report, err
		}
		report.State = StateNeedsAttention
		report.Message = "dry-run: remote inspect failed"
		return report, err
	}

	if !hasCommits && !remoteExists {
		if len(report.WouldCommitFiles) > 0 {
			if mode != config.SyncModePullOnly {
				report.WouldPushCommits = 1
			}
			report.State = StateSynced
			report.Message = finalizeMessage(formatDryRunSummary(report), report.SkippedOversized)
		} else {
			report.State = StateIdle
			report.Message = finalizeMessage("dry-run: empty repository", report.SkippedOversized)
		}
		report.CompletedAt = nowFn()
		return report, nil
	}

	if !remoteExists {
		if mode != config.SyncModePullOnly && hasCommits {
			ahead = 1
		}
	}

	pendingCommit := 0
	if len(report.WouldCommitFiles) > 0 {
		pendingCommit = 1
	}

	switch mode {
	case config.SyncModePullOnly:
		report.WouldPullCommits = behind
		if behind > 0 && len(entries) > 0 {
			report.State = StatePaused
			report.Message = "dry-run: auto-paused (pull_only) - uncommitted local changes prevent pull"
			report.CompletedAt = nowFn()
			return report, nil
		}
		if behind > 0 && strings.TrimSpace(repo.PostPullHook) != "" {
			report.WouldRunHooks = append(report.WouldRunHooks, "post_pull")
		}
	case config.SyncModePushOnly:
		wouldPush := ahead + pendingCommit
		if wouldPush > 0 && behind > 0 {
			report.WouldPushCommits = wouldPush
			report.State = StateNeedsAttention
			report.Message = fmt.Sprintf("dry-run: push_only would fail - remote is ahead by %d commit(s)", behind)
			report.CompletedAt = nowFn()
			return report, fmt.Errorf("push_only: remote %s/%s is ahead by %d commit(s)", repo.Remote, repo.Branch, behind)
		}
		report.WouldPushCommits = wouldPush
	default:
		report.WouldPullCommits = behind
		report.WouldPushCommits = ahead + pendingCommit
		if behind > 0 && strings.TrimSpace(repo.PostPullHook) != "" {
			report.WouldRunHooks = append(report.WouldRunHooks, "post_pull")
		}
	}

	report.State = StateSynced
	report.Message = finalizeMessage(formatDryRunSummary(report), report.SkippedOversized)
	report.CompletedAt = nowFn()
	return report, nil
}

func (s *Syncer) ensureLFSCleanFilter(ctx context.Context, dir string) error {
	val, err := s.Git.ConfigGet(ctx, dir, "filter.lfs.clean")
	if err != nil {
		return fmt.Errorf("read filter.lfs.clean: %w", err)
	}
	if strings.TrimSpace(val) != "" {
		return nil
	}
	if err := s.Git.EnsureLFSLocal(ctx, dir); err != nil {
		return fmt.Errorf("configure local Git LFS filter: %w", err)
	}
	val, err = s.Git.ConfigGet(ctx, dir, "filter.lfs.clean")
	if err != nil {
		return fmt.Errorf("verify filter.lfs.clean: %w", err)
	}
	if strings.TrimSpace(val) == "" {
		return errors.New("filter.lfs.clean is still unset after git lfs install --local")
	}
	return nil
}

func (s *Syncer) localTimeout() time.Duration {
	if s.Git != nil && s.Git.LocalTimeout > 0 {
		return s.Git.LocalTimeout
	}
	return 10 * time.Second
}

func (s *Syncer) cleanupFetchRef(repoDir, fetchRef string, report *SyncReport) {
	if fetchRef == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.localTimeout())
	defer cancel()
	if err := s.Git.DeleteRef(ctx, repoDir, fetchRef); err != nil && report != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("cleanup temporary fetch ref %s: %v", fetchRef, err))
	}
}

type rebaseOutcome int

const (
	rebaseOK rebaseOutcome = iota
	rebaseConflictAborted
	rebaseRefusedOrCanceled
	rebaseDirtyInProgress
)

// applyRebase replays local commits onto targetHead using native git rebase and the pre-fetch fork point
// (refined by merge-base) so already-upstream commits are dropped while preserving reverted patches,
// pre-rebase hook vetoes, rebase.rebaseMerges topology, and clean branch state on failure.
func (s *Syncer) applyRebase(ctx context.Context, repo config.RepoConfig, targetHead, preFetchForkPoint string, hasPreFetchForkPoint bool, preFetchForkErr error) (rebaseOutcome, error) {
	if preFetchForkErr != nil {
		return rebaseRefusedOrCanceled, fmt.Errorf("compute pre-fetch fork point: %w", preFetchForkErr)
	}
	mb, hasMB, mbErr := s.Git.MergeBase(ctx, repo.Path, targetHead, "HEAD")
	if mbErr != nil {
		return rebaseRefusedOrCanceled, fmt.Errorf("compute merge base: %w", mbErr)
	}
	replayBase := ""
	if hasPreFetchForkPoint && preFetchForkPoint != "" {
		replayBase = preFetchForkPoint
		if hasMB && mb != "" && mb != preFetchForkPoint {
			isAnc, ancErr := s.Git.IsAncestor(ctx, repo.Path, preFetchForkPoint, mb)
			if ancErr != nil {
				return rebaseRefusedOrCanceled, fmt.Errorf("compare fork point with merge base: %w", ancErr)
			}
			if isAnc {
				replayBase = mb
			}
		}
	} else if hasMB && mb != "" {
		replayBase = mb
	}

	var rErr error
	if replayBase != "" {
		dropSHAs, dropErr := s.findConfirmedIntegratedCommits(ctx, repo.Path, targetHead, replayBase, mb)
		if dropErr != nil {
			return rebaseRefusedOrCanceled, dropErr
		}
		if len(dropSHAs) > 0 {
			_, rErr = s.Git.RebaseOntoDropping(ctx, repo.Path, targetHead, replayBase, dropSHAs)
		} else {
			_, rErr = s.Git.RebaseOnto(ctx, repo.Path, targetHead, replayBase)
		}
	} else {
		_, rErr = s.Git.Rebase(ctx, repo.Path, targetHead)
	}
	if rErr == nil {
		return rebaseOK, nil
	}

	recCtx, recCancel := context.WithTimeout(context.Background(), s.localTimeout())
	defer recCancel()
	op, opErr := s.Git.InProgressOperation(recCtx, repo.Path)
	if opErr != nil {
		return rebaseDirtyInProgress, fmt.Errorf("rebase failed (%v) and state inspection failed: %w", rErr, opErr)
	}
	if ctx.Err() != nil {
		if op == "rebase" {
			if abortErr := s.Git.RebaseAbort(recCtx, repo.Path); abortErr != nil {
				return rebaseDirtyInProgress, errors.Join(rErr, fmt.Errorf("abort canceled rebase: %w", abortErr))
			}
		}
		return rebaseRefusedOrCanceled, rErr
	}
	if op != "rebase" {
		return rebaseRefusedOrCanceled, rErr
	}
	if abortErr := s.Git.RebaseAbort(recCtx, repo.Path); abortErr != nil {
		return rebaseDirtyInProgress, fmt.Errorf("rebase conflict (%v) and rebase --abort failed: %w", rErr, abortErr)
	}
	return rebaseConflictAborted, rErr
}

func isRegularTextBlob(data []byte, mode string, exists bool) bool {
	return exists && (mode == "100644" || mode == "100755") && bytes.IndexByte(data, 0) == -1
}

func (s *Syncer) commitsCommuteOnPath(ctx context.Context, repoDir, earlierSHA, candidateSHA, path string) (bool, error) {
	rPrev, rPrevMode, rPrevOK, err := s.Git.BlobAtRev(ctx, repoDir, earlierSHA+"^", path)
	if err != nil {
		return false, err
	}
	rCur, rCurMode, rCurOK, err := s.Git.BlobAtRev(ctx, repoDir, earlierSHA, path)
	if err != nil {
		return false, err
	}
	lPrev, lPrevMode, lPrevOK, err := s.Git.BlobAtRev(ctx, repoDir, candidateSHA+"^", path)
	if err != nil {
		return false, err
	}
	lCur, lCurMode, lCurOK, err := s.Git.BlobAtRev(ctx, repoDir, candidateSHA, path)
	if err != nil {
		return false, err
	}
	if !isRegularTextBlob(rPrev, rPrevMode, rPrevOK) ||
		!isRegularTextBlob(rCur, rCurMode, rCurOK) ||
		!isRegularTextBlob(lPrev, lPrevMode, lPrevOK) ||
		!isRegularTextBlob(lCur, lCurMode, lCurOK) {
		return false, nil
	}
	if rPrevMode != rCurMode && lPrevMode != lCurMode {
		return false, nil
	}
	// Apply candidate patch (lPrev->lCur) onto earlierSHA^ (rPrev); conflict or no-op means dependency.
	m1, clean1, err := s.Git.MergeFile(ctx, repoDir, rPrev, lPrev, lCur, false)
	if err != nil {
		return false, err
	}
	if !clean1 || bytes.Equal(m1, rPrev) {
		return false, nil
	}
	// Reapply earlier patch (rPrev->rCur) onto m1; it must apply cleanly and yield lCur.
	m2, clean2, err := s.Git.MergeFile(ctx, repoDir, m1, rPrev, rCur, false)
	if err != nil {
		return false, err
	}
	return clean2 && bytes.Equal(m2, lCur), nil
}

func (s *Syncer) patchFullySubsumedOnPath(ctx context.Context, repoDir, candidateSHA, targetHead, path string) (bool, error) {
	parent, pMode, pOK, err := s.Git.BlobAtRev(ctx, repoDir, candidateSHA+"^", path)
	if err != nil {
		return false, err
	}
	commit, cMode, cOK, err := s.Git.BlobAtRev(ctx, repoDir, candidateSHA, path)
	if err != nil {
		return false, err
	}
	target, tMode, tOK, err := s.Git.BlobAtRev(ctx, repoDir, targetHead, path)
	if err != nil {
		return false, err
	}
	if !isRegularTextBlob(parent, pMode, pOK) ||
		!isRegularTextBlob(commit, cMode, cOK) ||
		!isRegularTextBlob(target, tMode, tOK) {
		return false, nil
	}
	if pMode != cMode && tMode != cMode {
		return false, nil
	}
	// --ours resolves conflicting hunks to target while still applying any non-conflicting hunk missing in target.
	merged, clean, err := s.Git.MergeFile(ctx, repoDir, target, parent, commit, true)
	if err != nil {
		return false, err
	}
	return clean && bytes.Equal(merged, target), nil
}

func (s *Syncer) findConfirmedIntegratedCommits(ctx context.Context, repoDir, targetHead, replayBase, mergeBase string) ([]string, error) {
	if replayBase == "" {
		return nil, nil
	}
	entries, err := s.Git.Cherry(ctx, repoDir, targetHead, "HEAD", replayBase)
	if err != nil {
		return nil, fmt.Errorf("inspect integrated patches via git cherry: %w", err)
	}
	hasCandidate := false
	for _, e := range entries {
		if e.Symbol == "-" {
			hasCandidate = true
			break
		}
	}
	if !hasCandidate {
		return nil, nil
	}
	upstreamIDs, err := s.Git.UpstreamPatchIDs(ctx, repoDir, mergeBase, targetHead)
	if err != nil {
		return nil, fmt.Errorf("compute upstream patch-ids: %w", err)
	}

	retainedByPath := make(map[string][]string)
	consumedFwd := make(map[string]int)
	markRetainedPaths := func(sha string, precomputed []string) error {
		if precomputed != nil {
			for _, p := range precomputed {
				retainedByPath[p] = append(retainedByPath[p], sha)
			}
			return nil
		}
		parents, err := s.Git.CommitParents(ctx, repoDir, sha)
		if err != nil {
			return fmt.Errorf("inspect parents of %s: %w", sha, err)
		}
		if len(parents) != 1 {
			return nil
		}
		paths, err := s.Git.CommitTouchedPaths(ctx, repoDir, sha)
		if err != nil {
			return fmt.Errorf("list touched paths for %s: %w", sha, err)
		}
		for _, p := range paths {
			retainedByPath[p] = append(retainedByPath[p], sha)
		}
		return nil
	}
	netUpstreamAvailable := func(fwdID, revID string) int {
		lastRev := -1
		if revID != "" {
			for idx, id := range upstreamIDs {
				if id == revID {
					lastRev = idx
				}
			}
		}
		fwdCount := 0
		for idx, id := range upstreamIDs {
			if idx > lastRev && id == fwdID {
				fwdCount++
			}
		}
		return fwdCount - consumedFwd[fwdID]
	}

	var dropSHAs []string
	for _, e := range entries {
		if e.Symbol != "-" {
			if err := markRetainedPaths(e.SHA, nil); err != nil {
				return nil, err
			}
			continue
		}
		parents, err := s.Git.CommitParents(ctx, repoDir, e.SHA)
		if err != nil {
			return nil, fmt.Errorf("inspect parents of %s: %w", e.SHA, err)
		}
		if len(parents) != 1 {
			continue
		}
		paths, err := s.Git.CommitTouchedPaths(ctx, repoDir, e.SHA)
		if err != nil {
			return nil, fmt.Errorf("list touched paths for %s: %w", e.SHA, err)
		}
		if len(paths) == 0 {
			continue
		}
		dependentOnRetained := false
		for _, p := range paths {
			for _, earlierSHA := range retainedByPath[p] {
				commutes, err := s.commitsCommuteOnPath(ctx, repoDir, earlierSHA, e.SHA, p)
				if err != nil {
					return nil, fmt.Errorf("check replay dependency for %s against %s on %q: %w", e.SHA, earlierSHA, p, err)
				}
				if !commutes {
					dependentOnRetained = true
					break
				}
			}
			if dependentOnRetained {
				break
			}
		}
		if dependentOnRetained {
			_ = markRetainedPaths(e.SHA, paths)
			continue
		}
		fwdID, err := s.Git.CommitPatchID(ctx, repoDir, e.SHA, false)
		if err != nil {
			return nil, fmt.Errorf("compute patch-id for %s: %w", e.SHA, err)
		}
		if fwdID == "" {
			_ = markRetainedPaths(e.SHA, paths)
			continue
		}
		revID, err := s.Git.CommitPatchID(ctx, repoDir, e.SHA, true)
		if err != nil {
			return nil, fmt.Errorf("compute reverse patch-id for %s: %w", e.SHA, err)
		}
		if netUpstreamAvailable(fwdID, revID) <= 0 {
			_ = markRetainedPaths(e.SHA, paths)
			continue
		}
		changedFromParent, err := s.Git.DiffChangedPaths(ctx, repoDir, e.SHA+"^", targetHead)
		if err != nil {
			return nil, fmt.Errorf("diff %s^ to target: %w", e.SHA, err)
		}
		changedFromCommit, err := s.Git.DiffChangedPaths(ctx, repoDir, e.SHA, targetHead)
		if err != nil {
			return nil, fmt.Errorf("diff %s to target: %w", e.SHA, err)
		}
		allSubsumed := true
		for _, p := range paths {
			if !changedFromParent[p] {
				allSubsumed = false
				break
			}
			if !changedFromCommit[p] {
				continue
			}
			subsumed, err := s.patchFullySubsumedOnPath(ctx, repoDir, e.SHA, targetHead, p)
			if err != nil {
				return nil, fmt.Errorf("verify subsumed patch on %q for %s: %w", p, e.SHA, err)
			}
			if !subsumed {
				allSubsumed = false
				break
			}
		}
		if !allSubsumed {
			_ = markRetainedPaths(e.SHA, paths)
			continue
		}
		consumedFwd[fwdID]++
		dropSHAs = append(dropSHAs, e.SHA)
	}
	return dropSHAs, nil
}

func (s *Syncer) reconcilePullAttempt(ctx context.Context, repoDir, gitDir string, pending *pendingSyncState, attemptID, fromHead, targetHead string, wantPostPull bool) error {
	curHead := "<unborn>"
	hasCommitsNow, err := s.Git.HasCommits(ctx, repoDir)
	if err != nil {
		return err
	}
	if hasCommitsNow {
		h, err := s.Git.RevParseHead(ctx, repoDir)
		if err != nil {
			return err
		}
		curHead = h
	}
	landed := false
	if curHead != fromHead {
		if targetHead == "" || curHead == targetHead {
			landed = true
		} else {
			ok, err := s.Git.IsAncestor(ctx, repoDir, targetHead, curHead)
			if err != nil {
				return err
			}
			landed = ok
		}
	}
	st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
		if cur.PullAttemptID != attemptID || cur.PullAttemptFromHead != fromHead || cur.PullAttemptTargetHead != targetHead {
			return
		}
		if landed {
			cur.PendingLFSPull = true
			if wantPostPull {
				cur.PendingPostPull = true
			}
		}
		cur.PullAttemptID = ""
		cur.PullAttemptFromHead = ""
		cur.PullAttemptTargetHead = ""
		cur.PullAttemptWantPostPull = false
	})
	if err != nil {
		return err
	}
	*pending = st
	return nil
}

func (s *Syncer) reconcilePullAttemptOnError(repoDir, gitDir string, pending *pendingSyncState, attemptID, fromHead, targetHead string, wantPostPull bool) error {
	checkCtx, cancel := context.WithTimeout(context.Background(), s.localTimeout())
	defer cancel()
	return s.reconcilePullAttempt(checkCtx, repoDir, gitDir, pending, attemptID, fromHead, targetHead, wantPostPull)
}

func (s *Syncer) completePendingPostPull(ctx context.Context, repo config.RepoConfig, gitDir string, pending *pendingSyncState, report *SyncReport) error {
	if pending.PendingLFSPull {
		if lfsRes, err := s.Git.LFSPull(ctx, repo.Path); err != nil {
			if gitexec.IsNetworkError(lfsRes.Stderr) {
				report.State = StateOffline
				report.Message = "offline: git lfs pull failed"
				return err
			}
			report.State = StateNeedsAttention
			report.Message = "git lfs pull failed"
			return err
		}
		if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
			cur.PendingLFSPull = false
		}); err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to update pending sync state"
			return err
		} else {
			*pending = st
		}
	}
	if pending.PendingPostPull {
		if strings.TrimSpace(repo.PostPullHook) == "" {
			if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
				cur.PendingPostPull = false
			}); err != nil {
				report.State = StateNeedsAttention
				report.Message = "failed to update pending sync state"
				return err
			} else {
				*pending = st
			}
			return nil
		}
		if err := s.runHook(ctx, "post_pull", repo.PostPullHook, repo); err != nil {
			report.State = StateNeedsAttention
			report.Message = "post_pull hook failed"
			return err
		}
		report.HooksRun = append(report.HooksRun, "post_pull")
		if st, err := updatePendingState(ctx, gitDir, func(cur *pendingSyncState) {
			cur.PendingPostPull = false
		}); err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to update pending sync state"
			return err
		} else {
			*pending = st
		}
	}
	return nil
}

func (s *Syncer) checkPreconditions(ctx context.Context, repo config.RepoConfig, report *SyncReport) (bool, error) {
	if repo.Paused {
		report.State = StatePaused
		report.Message = "paused by config"
		return true, nil
	}

	if op, err := s.Git.InProgressOperation(ctx, repo.Path); err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to inspect git state"
		return true, err
	} else if op != "" {
		report.State = StatePaused
		report.Message = fmt.Sprintf("auto-paused: manual %s in progress", op)
		return true, nil
	}

	branch, err := s.Git.CurrentBranch(ctx, repo.Path)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to read current branch"
		return true, err
	}
	if branch == "" {
		report.State = StatePaused
		report.Message = "auto-paused: detached HEAD"
		return true, nil
	}
	if branch != repo.Branch {
		report.State = StatePaused
		report.Message = fmt.Sprintf("auto-paused: on branch %q (pinned: %q)", branch, repo.Branch)
		return true, nil
	}
	return false, nil
}

func normalizeSyncMode(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case config.SyncModePullOnly:
		return config.SyncModePullOnly
	case config.SyncModePushOnly:
		return config.SyncModePushOnly
	default:
		return config.SyncModeTwoWay
	}
}

func statusRelPaths(entries []gitexec.StatusEntry) []string {
	relPaths := make([]string, 0, len(entries))
	for _, e := range entries {
		relPaths = append(relPaths, e.Path)
	}
	return relPaths
}

func filterStageablePaths(relPaths, ignoreGlobs, skippedOversized []string) []string {
	skipSet := make(map[string]struct{}, len(skippedOversized))
	for _, s := range skippedOversized {
		skipSet[strings.TrimPrefix(filepath.ToSlash(s), "./")] = struct{}{}
	}
	out := make([]string, 0, len(relPaths))
	for _, raw := range relPaths {
		rel := strings.TrimPrefix(filepath.ToSlash(raw), "./")
		if rel == "" {
			continue
		}
		if _, skipped := skipSet[rel]; skipped {
			continue
		}
		if config.MatchesAnyIgnoreGlob(rel, ignoreGlobs) {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func formatDryRunSummary(rep SyncReport) string {
	var parts []string
	if len(rep.AddedLFSRules) > 0 {
		parts = append(parts, fmt.Sprintf("add %d LFS rule(s)", len(rep.AddedLFSRules)))
	}
	if len(rep.WouldCommitFiles) > 0 {
		parts = append(parts, fmt.Sprintf("commit %d file(s)", len(rep.WouldCommitFiles)))
	}
	if rep.WouldPullCommits > 0 {
		parts = append(parts, fmt.Sprintf("pull %d commit(s)", rep.WouldPullCommits))
	}
	if rep.WouldPushCommits > 0 {
		parts = append(parts, fmt.Sprintf("push %d commit(s)", rep.WouldPushCommits))
	}
	if len(parts) == 0 {
		return "dry-run: up to date (no changes)"
	}
	return "dry-run: would " + strings.Join(parts, ", ")
}

func isMissingRemoteRef(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "couldn't find remote ref") || strings.Contains(s, "could not find remote ref")
}

func finalizeMessage(base string, skipped []string) string {
	if len(skipped) == 0 {
		return base
	}
	if len(skipped) == 1 {
		return fmt.Sprintf("%s (warning: skipped oversized file %s)", base, skipped[0])
	}
	return fmt.Sprintf("%s (warning: skipped %d oversized files: %s, ...)", base, len(skipped), skipped[0])
}

func (s *Syncer) host() string {
	if s.Hostname == "" {
		return "local"
	}
	return s.Hostname
}

func sanitizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if h == "" {
		return "local"
	}
	var b strings.Builder
	for i := 0; i < len(h); i++ {
		ch := h[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' {
			b.WriteByte(ch)
		} else if ch == '.' || ch == '_' || ch == ' ' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "local"
	}
	return out
}

func formatCommitMessage(host string, files []string) string {
	return config.RenderCommitMessage(config.DefaultCommitMessageTemplate, config.CommitTemplateData{
		Host:  host,
		Files: files,
	})
}
