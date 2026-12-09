package syncer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modhanami/repokeep/internal/gitexec"
)

const pendingStateFileName = "repokeep-state.json"

type pendingConflictCleanup struct {
	Branch            string `json:"branch,omitempty"`
	Remote            string `json:"remote,omitempty"`
	PushDestID        string `json:"push_dest_id,omitempty"`
	LegacyFetchDestID string `json:"legacy_fetch_dest_id,omitempty"`
	BranchSHA         string `json:"branch_sha,omitempty"`
	PinnedRef         string `json:"pinned_ref,omitempty"`
	RemoteDeleted     bool   `json:"remote_deleted,omitempty"`
}

func (c *pendingConflictCleanup) matches(other pendingConflictCleanup) bool {
	if c == nil || c.Branch == "" || c.Remote == "" || c.PushDestID == "" || c.BranchSHA == "" || c.PinnedRef == "" {
		return false
	}
	return c.Branch == other.Branch &&
		c.Remote == other.Remote &&
		c.PushDestID == other.PushDestID &&
		c.BranchSHA == other.BranchSHA &&
		c.PinnedRef == other.PinnedRef
}

func (c *pendingConflictCleanup) isLegacyForBranch(branch string) bool {
	return c != nil && c.Branch == branch && c.PushDestID == ""
}

func (c *pendingConflictCleanup) isLegacyV1ForBranch(branch string) bool {
	return c != nil && c.Branch == branch && strings.HasPrefix(c.PushDestID, "sha256:")
}

func (c *pendingConflictCleanup) isLegacyV2ForBranch(branch string) bool {
	return c != nil && c.Branch == branch && strings.HasPrefix(c.PushDestID, "v2:sha256:")
}

func (c *pendingConflictCleanup) equalsExact(other pendingConflictCleanup) bool {
	return c != nil && *c == other
}

func (c *pendingConflictCleanup) matchesLegacySingleURL(branch, remote, fetchDestID, branchSHA, pinnedRef string) bool {
	if c == nil || c.Branch == "" || c.Remote == "" || c.LegacyFetchDestID == "" || c.BranchSHA == "" || c.PinnedRef == "" {
		return false
	}
	return c.Branch == branch &&
		c.Remote == remote &&
		c.LegacyFetchDestID == fetchDestID &&
		c.BranchSHA == branchSHA &&
		c.PinnedRef == pinnedRef
}

type pendingSyncState struct {
	PendingLFSPull          bool                    `json:"pending_lfs_pull,omitempty"`
	PendingPostPull         bool                    `json:"pending_post_pull,omitempty"`
	PullAttemptID           string                  `json:"pull_attempt_id,omitempty"`
	PullAttemptFromHead     string                  `json:"pull_attempt_from_head,omitempty"`
	PullAttemptTargetHead   string                  `json:"pull_attempt_target_head,omitempty"`
	PullAttemptWantPostPull bool                    `json:"pull_attempt_want_post_pull,omitempty"`
	PendingDeleteConflict   *pendingConflictCleanup `json:"pending_delete_conflict,omitempty"`
}

func (s *pendingSyncState) UnmarshalJSON(data []byte) error {
	type pendingSyncStateWire struct {
		PendingLFSPull          bool            `json:"pending_lfs_pull,omitempty"`
		PendingPostPull         bool            `json:"pending_post_pull,omitempty"`
		PullAttemptID           string          `json:"pull_attempt_id,omitempty"`
		PullAttemptFromHead     string          `json:"pull_attempt_from_head,omitempty"`
		PullAttemptTargetHead   string          `json:"pull_attempt_target_head,omitempty"`
		PullAttemptWantPostPull bool            `json:"pull_attempt_want_post_pull,omitempty"`
		PendingDeleteConflict   json.RawMessage `json:"pending_delete_conflict,omitempty"`
	}
	var w pendingSyncStateWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	var cleanup *pendingConflictCleanup
	trimmed := bytes.TrimSpace(w.PendingDeleteConflict)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var legacyBranch string
		if err := json.Unmarshal(trimmed, &legacyBranch); err == nil {
			if legacyBranch != "" {
				cleanup = &pendingConflictCleanup{Branch: legacyBranch}
			}
		} else {
			type pendingConflictCleanupWire struct {
				Branch            string `json:"branch,omitempty"`
				Remote            string `json:"remote,omitempty"`
				PushDestID        string `json:"push_dest_id,omitempty"`
				LegacyFetchDestID string `json:"legacy_fetch_dest_id,omitempty"`
				RemoteURL         string `json:"remote_url,omitempty"`
				BranchSHA         string `json:"branch_sha,omitempty"`
				PinnedRef         string `json:"pinned_ref,omitempty"`
				RemoteDeleted     bool   `json:"remote_deleted,omitempty"`
			}
			var obj pendingConflictCleanupWire
			if err := json.Unmarshal(trimmed, &obj); err != nil {
				return err
			}
			legacyID := obj.LegacyFetchDestID
			if obj.PushDestID == "" && legacyID == "" && obj.RemoteURL != "" {
				legacyID = gitexec.RemoteDestinationID(obj.RemoteURL)
			}
			cleanup = &pendingConflictCleanup{
				Branch:            obj.Branch,
				Remote:            obj.Remote,
				PushDestID:        obj.PushDestID,
				LegacyFetchDestID: legacyID,
				BranchSHA:         obj.BranchSHA,
				PinnedRef:         obj.PinnedRef,
				RemoteDeleted:     obj.RemoteDeleted,
			}
		}
	}
	*s = pendingSyncState{
		PendingLFSPull:          w.PendingLFSPull,
		PendingPostPull:         w.PendingPostPull,
		PullAttemptID:           w.PullAttemptID,
		PullAttemptFromHead:     w.PullAttemptFromHead,
		PullAttemptTargetHead:   w.PullAttemptTargetHead,
		PullAttemptWantPostPull: w.PullAttemptWantPostPull,
		PendingDeleteConflict:   cleanup,
	}
	return nil
}

func (s pendingSyncState) empty() bool {
	return !s.PendingLFSPull &&
		!s.PendingPostPull &&
		s.PullAttemptID == "" &&
		s.PullAttemptFromHead == "" &&
		s.PullAttemptTargetHead == "" &&
		!s.PullAttemptWantPostPull &&
		s.PendingDeleteConflict == nil
}

func newAttemptID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

func loadPendingState(ctx context.Context, gitDir string) (pendingSyncState, error) {
	if gitDir == "" {
		return pendingSyncState{}, nil
	}
	var st pendingSyncState
	err := withStateLock(ctx, gitDir, false, func() error {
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

func updatePendingState(ctx context.Context, gitDir string, mutate func(*pendingSyncState)) (pendingSyncState, error) {
	if gitDir == "" {
		var st pendingSyncState
		if mutate != nil {
			mutate(&st)
		}
		return st, nil
	}
	var updated pendingSyncState
	err := withStateLock(ctx, gitDir, true, func() error {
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
