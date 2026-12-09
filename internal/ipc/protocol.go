package ipc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/modhanami/repokeep/internal/syncer"
)

// ErrAlreadyRunning is returned by Listen when another daemon is already active for the same config.
var ErrAlreadyRunning = errors.New("repokeep daemon is already running")

// PingResponse is returned by GET /ping.
type PingResponse struct {
	PID                int       `json:"pid"`
	Version            string    `json:"version"`
	StartedAt          time.Time `json:"started_at"`
	ConfigPath         string    `json:"config_path"`
	SupportsPathTarget bool      `json:"supports_path_target,omitempty"`
}

// RepoStatus reports live runtime + git state for one watched repository.
type RepoStatus struct {
	Name             string           `json:"name"`
	Path             string           `json:"path"`
	Branch           string           `json:"branch"`
	CurrentBranch    string           `json:"current_branch"`
	Remote           string           `json:"remote"`
	Paused           bool             `json:"paused"`
	State            syncer.RepoState `json:"state"`
	Color            string           `json:"color"`
	Message          string           `json:"message"`
	ConflictBranches []string         `json:"conflict_branches,omitempty"`
	Ahead            int              `json:"ahead"`
	Behind           int              `json:"behind"`
	DirtyCount       int              `json:"dirty_count"`
	LastSyncAt       *time.Time       `json:"last_sync_at,omitempty"`
	LastError        string           `json:"last_error,omitempty"`
	SkippedOversized []string         `json:"skipped_oversized,omitempty"`
}

// StatusResponse is returned by GET /status.
type StatusResponse struct {
	PID              int          `json:"pid"`
	Version          string       `json:"version"`
	StartedAt        time.Time    `json:"started_at"`
	ConfigPath       string       `json:"config_path"`
	LogPath          string       `json:"log_path"`
	ServiceInstalled bool         `json:"service_installed"`
	PausedAll        bool         `json:"paused_all"`
	Repos            []RepoStatus `json:"repos"`
}

// TargetRequest targets either a single repo (by exact path or target lookup) or all repos when both are empty.
type TargetRequest struct {
	Target string `json:"target,omitempty"`
	Path   string `json:"path,omitempty"`
}

// SyncItem holds the result of syncing a single repo via POST /sync.
type SyncItem struct {
	RepoName string            `json:"repo_name"`
	Report   syncer.SyncReport `json:"report"`
	Error    string            `json:"error,omitempty"`
}

// SyncResponse is returned by POST /sync.
type SyncResponse struct {
	Results []SyncItem `json:"results"`
}

// ActionResponse is a generic response for reload/pause/resume/shutdown.
type ActionResponse struct {
	OK      bool   `json:"ok"`
	Count   int    `json:"count,omitempty"`
	Message string `json:"message,omitempty"`
}

func configHash(configPath string) string {
	norm := filepath.ToSlash(filepath.Clean(configPath))
	if runtime.GOOS == "windows" {
		norm = strings.ToLower(norm)
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:8])
}
