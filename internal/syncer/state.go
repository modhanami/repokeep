package syncer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const pendingStateFileName = "repokeep-state.json"

type pendingConflictCleanup struct {
	Branch    string `json:"branch,omitempty"`
	Remote    string `json:"remote,omitempty"`
	RemoteURL string `json:"remote_url,omitempty"`
	BranchSHA string `json:"branch_sha,omitempty"`
	PinnedRef string `json:"pinned_ref,omitempty"`
}

func (c *pendingConflictCleanup) matches(other pendingConflictCleanup) bool {
	if c == nil {
		return false
	}
	return c.Branch == other.Branch &&
		c.Remote == other.Remote &&
		c.RemoteURL == other.RemoteURL &&
		c.BranchSHA == other.BranchSHA &&
		c.PinnedRef == other.PinnedRef
}

type pendingSyncState struct {
	PendingLFSPull          bool                    `json:"pending_lfs_pull,omitempty"`
	PendingPostPull         bool                    `json:"pending_post_pull,omitempty"`
	PullAttemptFromHead     string                  `json:"pull_attempt_from_head,omitempty"`
	PullAttemptTargetHead   string                  `json:"pull_attempt_target_head,omitempty"`
	PullAttemptWantPostPull bool                    `json:"pull_attempt_want_post_pull,omitempty"`
	PendingDeleteConflict   *pendingConflictCleanup `json:"pending_delete_conflict,omitempty"`
}

func (s pendingSyncState) empty() bool {
	return !s.PendingLFSPull &&
		!s.PendingPostPull &&
		s.PullAttemptFromHead == "" &&
		s.PullAttemptTargetHead == "" &&
		!s.PullAttemptWantPostPull &&
		s.PendingDeleteConflict == nil
}

func loadPendingState(gitDir string) (pendingSyncState, error) {
	if gitDir == "" {
		return pendingSyncState{}, nil
	}
	var st pendingSyncState
	err := withStateLock(gitDir, false, func() error {
		var readErr error
		st, readErr = loadPendingStateLocked(gitDir)
		return readErr
	})
	return st, err
}

func loadPendingStateLocked(gitDir string) (pendingSyncState, error) {
	p := filepath.Join(gitDir, pendingStateFileName)
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return pendingSyncState{}, nil
		}
		return pendingSyncState{}, fmt.Errorf("read pending sync state %s: %w", p, err)
	}
	var st pendingSyncState
	if err := json.Unmarshal(data, &st); err != nil {
		return pendingSyncState{}, fmt.Errorf("parse pending sync state %s: %w", p, err)
	}
	return st, nil
}

func updatePendingState(gitDir string, mutate func(*pendingSyncState)) (pendingSyncState, error) {
	if gitDir == "" {
		var st pendingSyncState
		if mutate != nil {
			mutate(&st)
		}
		return st, nil
	}
	var updated pendingSyncState
	err := withStateLock(gitDir, true, func() error {
		st, err := loadPendingStateLocked(gitDir)
		if err != nil {
			return err
		}
		if mutate != nil {
			mutate(&st)
		}
		if err := savePendingStateLocked(gitDir, st); err != nil {
			return err
		}
		updated = st
		return nil
	})
	return updated, err
}

func savePendingStateLocked(gitDir string, st pendingSyncState) error {
	p := filepath.Join(gitDir, pendingStateFileName)
	if st.empty() {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove pending sync state %s: %w", p, err)
		}
		return nil
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(gitDir, pendingStateFileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp pending state: %w", err)
	}
	tmpName := f.Name()
	cleanup := func(origErr error) error {
		if rmErr := os.Remove(tmpName); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return errors.Join(origErr, rmErr)
		}
		return origErr
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return cleanup(err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return cleanup(err)
	}
	if err := f.Close(); err != nil {
		return cleanup(err)
	}
	if err := os.Rename(tmpName, p); err != nil {
		return cleanup(err)
	}
	return nil
}
