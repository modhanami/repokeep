package ipc

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/modhanami/repokeep/internal/logging"
	"github.com/modhanami/repokeep/internal/syncer"
)

type stubHandler struct {
	cfgPath string
	logger  *logging.Logger
}

func (s *stubHandler) Ping() PingResponse {
	return PingResponse{PID: 42, Version: "test", StartedAt: time.Now(), ConfigPath: s.cfgPath}
}
func (s *stubHandler) Status(ctx context.Context) StatusResponse {
	return StatusResponse{
		PID:        42,
		Version:    "test",
		ConfigPath: s.cfgPath,
		Repos: []RepoStatus{
			{Name: "notes", Path: "/tmp/notes", State: syncer.StateSynced, Color: "green", Message: "synced"},
		},
	}
}
func (s *stubHandler) Sync(ctx context.Context, req TargetRequest) (SyncResponse, error) {
	return SyncResponse{
		Results: []SyncItem{{RepoName: "notes", Report: syncer.SyncReport{State: syncer.StateSynced, Message: "synced"}}},
	}, nil
}
func (s *stubHandler) Reload() (ActionResponse, error) {
	return ActionResponse{OK: true, Message: "reloaded"}, nil
}
func (s *stubHandler) SetPaused(req TargetRequest, paused bool) (ActionResponse, error) {
	return ActionResponse{OK: true, Count: 1}, nil
}
func (s *stubHandler) Shutdown() {}
func (s *stubHandler) Logger() *logging.Logger {
	return s.logger
}

func TestIPCRoundTripAndSingleInstance(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	logger, err := logging.New("", nil)
	if err != nil {
		t.Fatalf("new logger: %v", err)
	}
	defer logger.Close()
	logger.Info("notes", "hello initial")

	h := &stubHandler{cfgPath: cfgPath, logger: logger}
	srv, err := NewServer(cfgPath, h)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	}()

	go func() {
		_ = srv.Serve()
	}()

	// Second server for the same config path must fail with ErrAlreadyRunning.
	if _, err := NewServer(cfgPath, h); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}

	client := NewClient(cfgPath)
	ctx := context.Background()

	ping, err := client.Ping(ctx)
	if err != nil || ping.PID != 42 {
		t.Fatalf("Ping failed: %+v err=%v", ping, err)
	}

	st, err := client.Status(ctx)
	if err != nil || len(st.Repos) != 1 || st.Repos[0].Name != "notes" {
		t.Fatalf("Status failed: %+v err=%v", st, err)
	}

	syncRes, err := client.Sync(ctx, "")
	if err != nil || len(syncRes.Results) != 1 {
		t.Fatalf("Sync failed: %+v err=%v", syncRes, err)
	}

	// Verify live log streaming.
	streamCtx, cancel := context.WithCancel(ctx)
	gotCh := make(chan logging.Entry, 4)
	go func() {
		_ = client.StreamLogs(streamCtx, 10, func(e logging.Entry) {
			gotCh <- e
		})
	}()

	select {
	case e := <-gotCh:
		if e.Message != "hello initial" {
			t.Fatalf("unexpected initial log entry: %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial streamed log")
	}

	logger.Info("notes", "live event")
	select {
	case e := <-gotCh:
		if e.Message != "live event" {
			t.Fatalf("unexpected live log entry: %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live streamed log")
	}
	cancel()
}
