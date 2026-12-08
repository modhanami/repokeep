package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// SyncReport summarizes the result of a single sync cycle.
type SyncReport struct {
	RepoPath         string    `json:"repo_path"`
	State            RepoState `json:"state"`
	Message          string    `json:"message"`
	CommittedFiles   int       `json:"committed_files"`
	Pulled           bool      `json:"pulled"`
	Pushed           bool      `json:"pushed"`
	ConflictBranch   string    `json:"conflict_branch,omitempty"`
	AddedLFSRules    []string  `json:"added_lfs_rules,omitempty"`
	SkippedOversized []string  `json:"skipped_oversized,omitempty"`
	CompletedAt      time.Time `json:"completed_at"`
}

// Syncer runs serialized sync cycles per repository.
type Syncer struct {
	Git      *gitexec.Runner
	Hostname string
	Now      func() time.Time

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
		Git:       runner,
		Hostname:  sanitizeHost(host),
		Now:       time.Now,
		repoLocks: make(map[string]*sync.Mutex),
	}
}

func (s *Syncer) lockRepo(path string) func() {
	s.mu.Lock()
	m, ok := s.repoLocks[path]
	if !ok {
		m = &sync.Mutex{}
		s.repoLocks[path] = m
	}
	s.mu.Unlock()

	m.Lock()
	return m.Unlock
}

// SyncOnce executes one full sync cycle for repo.
func (s *Syncer) SyncOnce(ctx context.Context, repo config.RepoConfig, cfg config.Config) (SyncReport, error) {
	unlock := s.lockRepo(repo.Path)
	defer unlock()

	effCfg := cfg.EffectiveFor(repo)

	nowFn := s.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	report := SyncReport{
		RepoPath:    repo.Path,
		State:       StateSynced,
		CompletedAt: nowFn(),
	}

	if repo.Paused {
		report.State = StatePaused
		report.Message = "paused by config"
		return report, nil
	}

	// Step 1: Manual-git guard.
	if op, err := s.Git.InProgressOperation(ctx, repo.Path); err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to inspect git state"
		return report, err
	} else if op != "" {
		report.State = StatePaused
		report.Message = fmt.Sprintf("auto-paused: manual %s in progress", op)
		return report, nil
	}

	branch, err := s.Git.CurrentBranch(ctx, repo.Path)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to read current branch"
		return report, err
	}
	if branch == "" {
		report.State = StatePaused
		report.Message = "auto-paused: detached HEAD"
		return report, nil
	}
	if branch != repo.Branch {
		report.State = StatePaused
		report.Message = fmt.Sprintf("auto-paused: on branch %q (pinned: %q)", branch, repo.Branch)
		return report, nil
	}

	// Step 2: Status scan + Hybrid Auto-LFS guardrail.
	entries, err := s.Git.StatusPaths(ctx, repo.Path)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "git status failed"
		return report, err
	}

	relPaths := make([]string, 0, len(entries))
	for _, e := range entries {
		relPaths = append(relPaths, e.Path)
	}

	lfsOut, err := lfsguard.InspectAndTrack(repo.Path, relPaths, lfsguard.Options{
		ThresholdMB:     effCfg.LFSThresholdMB,
		MaxFileMB:       effCfg.MaxFileMB,
		OversizedPolicy: effCfg.OversizedPolicy,
		AutoLFS:         repo.AutoLFS,
		Extensions:      effCfg.LFSExtensions,
		IgnoreGlobs:     effCfg.IgnoreGlobs,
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

	// Stage .gitattributes first so Git LFS clean filters apply on first commit.
	if lfsOut.AttributesUpdated {
		if err := s.Git.StagePath(ctx, repo.Path, ".gitattributes"); err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to stage .gitattributes"
			return report, err
		}
	}

	// Step 3: Stage and commit local changes (deletes always committed; skipped oversized excluded).
	excludeSpecs := append([]string(nil), effCfg.IgnoreGlobs...)
	excludeSpecs = append(excludeSpecs, lfsOut.SkippedOversized...)
	if len(entries) > 0 || lfsOut.AttributesUpdated {
		if err := s.Git.StageAllExcluding(ctx, repo.Path, excludeSpecs); err != nil {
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
			msg := formatCommitMessage(s.host(), staged)
			if err := s.Git.Commit(ctx, repo.Path, msg); err != nil {
				report.State = StateNeedsAttention
				report.Message = "git commit failed"
				return report, err
			}
			report.CommittedFiles = len(staged)
		}
	}

	// Handle brand-new repositories with no commits yet.
	hasCommits, err := s.Git.HasCommits(ctx, repo.Path)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to inspect repository HEAD"
		return report, err
	}
	if !hasCommits {
		report.State = StateIdle
		report.Message = finalizeMessage("empty repository", report.SkippedOversized)
		report.CompletedAt = nowFn()
		return report, nil
	}

	// Step 4: Fetch, rebase, and non-blocking conflict branch recovery.
	if res, err := s.Git.Fetch(ctx, repo.Path, repo.Remote, repo.Branch); err != nil {
		if gitexec.IsNetworkError(res.Stderr) {
			report.State = StateOffline
			report.Message = "offline: remote fetch failed"
			return report, err
		}
		// Brand-new remote where pinned branch does not exist yet: push and set upstream.
		if isMissingRemoteRef(res.Stderr) {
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

	ahead, behind, err := s.Git.AheadBehind(ctx, repo.Path, repo.Remote, repo.Branch)
	if err != nil {
		report.State = StateNeedsAttention
		report.Message = "failed to compute ahead/behind"
		return report, err
	}

	if behind > 0 {
		pullRes, err := s.Git.PullRebase(ctx, repo.Path, repo.Remote, repo.Branch)
		if err != nil {
			op, _ := s.Git.InProgressOperation(ctx, repo.Path)
			if op != "rebase" && gitexec.IsNetworkError(pullRes.Stderr) {
				report.State = StateOffline
				report.Message = "offline: pull failed"
				return report, err
			}
			// Rebase conflict: preserve local work on a conflict branch and unblock main.
			_ = s.Git.RebaseAbort(ctx, repo.Path)
			conflictBranch := fmt.Sprintf("sync-conflict/%s-%s", s.host(), nowFn().UTC().Format("20060102-150405"))
			if bErr := s.Git.CreateBranch(ctx, repo.Path, conflictBranch); bErr != nil {
				report.State = StateNeedsAttention
				report.Message = "failed to create conflict branch"
				return report, bErr
			}
			if _, pErr := s.Git.Push(ctx, repo.Path, repo.Remote, conflictBranch); pErr != nil {
				report.State = StateNeedsAttention
				report.ConflictBranch = conflictBranch
				report.Message = fmt.Sprintf("conflict branch %s created locally (push failed)", conflictBranch)
				return report, pErr
			}
			if rErr := s.Git.ResetHard(ctx, repo.Path, repo.Remote+"/"+repo.Branch); rErr != nil {
				report.State = StateNeedsAttention
				report.ConflictBranch = conflictBranch
				report.Message = "failed to fast-forward after conflict"
				return report, rErr
			}
			_, _ = s.Git.LFSPull(ctx, repo.Path)
			report.State = StateNeedsAttention
			report.Pulled = true
			report.ConflictBranch = conflictBranch
			report.Message = fmt.Sprintf("conflict preserved on branch %s", conflictBranch)
			report.CompletedAt = nowFn()
			return report, nil
		}

		report.Pulled = true
		if lfsRes, err := s.Git.LFSPull(ctx, repo.Path); err != nil {
			if gitexec.IsNetworkError(lfsRes.Stderr) {
				report.State = StateOffline
				report.Message = "offline: git lfs pull failed"
				return report, err
			}
			report.State = StateNeedsAttention
			report.Message = "git lfs pull failed"
			return report, err
		}

		ahead, _, err = s.Git.AheadBehind(ctx, repo.Path, repo.Remote, repo.Branch)
		if err != nil {
			report.State = StateNeedsAttention
			report.Message = "failed to recompute ahead count"
			return report, err
		}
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
	n := len(files)
	if n == 0 {
		return fmt.Sprintf("sync(%s): update", host)
	}
	limit := 3
	if n < limit {
		limit = n
	}
	preview := strings.Join(files[:limit], ", ")
	if n > limit {
		preview += fmt.Sprintf(", +%d", n-limit)
	}
	unit := "files"
	if n == 1 {
		unit = "file"
	}
	return fmt.Sprintf("sync(%s): %d %s (%s)", host, n, unit, preview)
}
