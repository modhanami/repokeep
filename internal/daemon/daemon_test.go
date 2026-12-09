package daemon

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/ipc"
	"github.com/modhanami/repokeep/internal/logging"
	"github.com/modhanami/repokeep/internal/syncer"
	"github.com/modhanami/repokeep/internal/tray"
)

type spyNotifier struct {
	mu     sync.Mutex
	alerts []string
}

func (s *spyNotifier) Notify(title, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alerts = append(s.alerts, title+": "+body)
	return nil
}

func (s *spyNotifier) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.alerts)
}

func TestDaemonAlertDeduplication(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	notif := &spyNotifier{}
	logger, _ := logging.New("", nil)
	defer logger.Close()

	d, err := New(Options{
		ConfigPath: cfgPath,
		Version:    "test",
		Logger:     logger,
		Notifier:   notif,
	})
	if err != nil {
		t.Fatalf("New daemon: %v", err)
	}

	repo := config.RepoConfig{Name: "notes", Path: filepath.Join(t.TempDir(), "notes"), Branch: "main", Remote: "origin"}
	d.workers[workerKey(repo.Path)] = &repoWorker{repo: repo}

	rep := syncer.SyncReport{
		RepoPath: repo.Path,
		State:    syncer.StateNeedsAttention,
		Message:  "file huge.bin exceeds limit",
	}

	// Same alert twice in a row should fire only once.
	d.maybeNotify(repo, rep, nil)
	d.maybeNotify(repo, rep, nil)
	if notif.count() != 1 {
		t.Fatalf("expected 1 deduplicated alert, got %d", notif.count())
	}

	// Returning to synced clears dedup state, so a subsequent failure alerts again.
	d.maybeNotify(repo, syncer.SyncReport{RepoPath: repo.Path, State: syncer.StateSynced, Message: "synced"}, nil)
	d.maybeNotify(repo, rep, nil)
	if notif.count() != 2 {
		t.Fatalf("expected 2 alerts after recovery, got %d", notif.count())
	}
}

func TestDaemonStartReloadStop(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := config.Save(cfgPath, config.DefaultConfig()); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	logger, _ := logging.New("", nil)
	defer logger.Close()

	d, err := New(Options{
		ConfigPath: cfgPath,
		Version:    "test",
		Logger:     logger,
		UI:         tray.NewConsoleUI(nil),
	})
	if err != nil {
		t.Fatalf("New daemon: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start daemon: %v", err)
	}
	defer d.Stop()

	client := ipc.NewClient(cfgPath)
	ping, err := client.Ping(ctx)
	if err != nil || ping.Version != "test" {
		t.Fatalf("Ping failed: %+v err=%v", ping, err)
	}

	if _, err := client.Reload(ctx); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}

	// Ensure Stop completes promptly.
	done := make(chan struct{})
	go func() {
		d.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("daemon Stop timed out")
	}
}

func TestDaemonPathTargetIgnoresSwappedAlias(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	repoA := filepath.Join(t.TempDir(), "repoA")
	repoB := filepath.Join(t.TempDir(), "repoB")

	cfg := config.DefaultConfig()
	if err := cfg.AddRepo(config.RepoConfig{Name: "notes", Path: repoA}); err != nil {
		t.Fatalf("AddRepo A: %v", err)
	}
	if err := cfg.AddRepo(config.RepoConfig{Name: "work", Path: repoB}); err != nil {
		t.Fatalf("AddRepo B: %v", err)
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	logger, _ := logging.New("", nil)
	defer logger.Close()
	d, err := New(Options{ConfigPath: cfgPath, Version: "test", Logger: logger})
	if err != nil {
		t.Fatalf("New daemon: %v", err)
	}

	// Simulate on-disk alias swap before daemon reloads: A becomes "archive", B becomes "notes".
	diskCfg := cfg
	diskCfg.Repos[0].Name = "archive"
	diskCfg.Repos[1].Name = "notes"
	if err := config.Save(cfgPath, diskCfg); err != nil {
		t.Fatalf("Save swapped config: %v", err)
	}

	// Sync with TargetRequest{Path: repoB} must still resolve repoB against daemon's loaded config, not repoA.
	syncRes, err := d.Sync(context.Background(), ipc.TargetRequest{Path: repoB})
	if err != nil {
		t.Fatalf("d.Sync by Path: %v", err)
	}
	if len(syncRes.Results) != 1 || !config.SamePath(syncRes.Results[0].Report.RepoPath, repoB) {
		t.Fatalf("expected Sync for repoB %q, got %+v", repoB, syncRes.Results)
	}

	// SetPaused with TargetRequest{Path: repoB} pauses only repoB in disk config.
	if _, err := d.SetPaused(ipc.TargetRequest{Path: repoB}, true); err != nil {
		t.Fatalf("d.SetPaused by Path: %v", err)
	}
	updated, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load updated config: %v", err)
	}
	if updated.Repos[0].Paused || !updated.Repos[1].Paused {
		t.Fatalf("expected only repoB paused, got repos=%+v", updated.Repos)
	}
}
