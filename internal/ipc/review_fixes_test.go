package ipc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modhanami/repokeep/internal/logging"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

type reviewFakeHandler struct {
	logger   *logging.Logger
	lastSync TargetRequest
	lastPause TargetRequest
	lastPaused bool
}

func (f *reviewFakeHandler) Ping() PingResponse                            { return PingResponse{PID: 1} }
func (f *reviewFakeHandler) Status(context.Context) StatusResponse         { return StatusResponse{} }
func (f *reviewFakeHandler) Sync(_ context.Context, req TargetRequest) (SyncResponse, error) {
	f.lastSync = req
	return SyncResponse{}, nil
}
func (f *reviewFakeHandler) Reload() (ActionResponse, error) { return ActionResponse{OK: true}, nil }
func (f *reviewFakeHandler) SetPaused(req TargetRequest, paused bool) (ActionResponse, error) {
	f.lastPause = req
	f.lastPaused = paused
	return ActionResponse{OK: true}, nil
}
func (f *reviewFakeHandler) Shutdown()                                     {}
func (f *reviewFakeHandler) Logger() *logging.Logger                       { return f.logger }

func TestReviewFixesIPC(t *testing.T) {
	t.Run("Invalid JSON rejected with 400 before dispatching handler", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		logger, _ := logging.New("", nil)
		defer logger.Close()

		h := &reviewFakeHandler{logger: logger}
		srv, err := NewServer(cfgPath, h)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		go func() { _ = srv.Serve() }()
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = srv.Close(ctx)
		}()

		c := NewClient(cfgPath)
		for _, path := range []string{"/sync", "/pause", "/resume"} {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://repokeep.local"+path, strings.NewReader(`{"target":123}`))
			if err != nil {
				t.Fatalf("NewRequest %s: %v", path, err)
			}
			resp, err := c.httpClient.Do(req)
			if err != nil {
				t.Fatalf("Do %s: %v", path, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s invalid JSON status = %d, want 400", path, resp.StatusCode)
			}

			bothReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://repokeep.local"+path, strings.NewReader(`{"target":"notes","path":"/tmp/b"}`))
			if err != nil {
				t.Fatalf("NewRequest both %s: %v", path, err)
			}
			bothResp, err := c.httpClient.Do(bothReq)
			if err != nil {
				t.Fatalf("Do both %s: %v", path, err)
			}
			_ = bothResp.Body.Close()
			if bothResp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s target+path status = %d, want 400", path, bothResp.StatusCode)
			}
		}

		if _, err := c.SyncPath(context.Background(), "/tmp/repo-b"); err != nil {
			t.Fatalf("SyncPath: %v", err)
		}
		if h.lastSync.Path != "/tmp/repo-b" || h.lastSync.Target != "" {
			t.Fatalf("unexpected lastSync: %+v", h.lastSync)
		}
		if _, err := c.PausePath(context.Background(), "/tmp/repo-b"); err != nil {
			t.Fatalf("PausePath: %v", err)
		}
		if h.lastPause.Path != "/tmp/repo-b" || h.lastPause.Target != "" || !h.lastPaused {
			t.Fatalf("unexpected lastPause (pause): %+v paused=%v", h.lastPause, h.lastPaused)
		}
		if _, err := c.ResumePath(context.Background(), "/tmp/repo-b"); err != nil {
			t.Fatalf("ResumePath: %v", err)
		}
		if h.lastPause.Path != "/tmp/repo-b" || h.lastPause.Target != "" || h.lastPaused {
			t.Fatalf("unexpected lastPause (resume): %+v paused=%v", h.lastPause, h.lastPaused)
		}
	})

	t.Run("Close stops active follow-log stream promptly", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		logger, _ := logging.New("", nil)
		defer logger.Close()

		srv, err := NewServer(cfgPath, &reviewFakeHandler{logger: logger})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		go func() { _ = srv.Serve() }()

		c := NewClient(cfgPath)
		streamDone := make(chan error, 1)
		streamReady := make(chan struct{})
		logger.Info("r", "seed")
		go func() {
			streamDone <- c.StreamLogs(context.Background(), 10, func(logging.Entry) {
				select {
				case <-streamReady:
				default:
					close(streamReady)
				}
			})
		}()

		select {
		case <-streamReady:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for log stream to start")
		}

		closeDone := make(chan error, 1)
		go func() {
			closeDone <- srv.Close(context.Background())
		}()

		select {
		case err := <-closeDone:
			if err != nil {
				t.Fatalf("Close returned error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Close hung with active follow-log stream")
		}
		<-streamDone
	})

	t.Run("Close before Serve releases listener cleanly", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		srv, err := NewServer(cfgPath, &reviewFakeHandler{})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		if err := srv.Close(context.Background()); err != nil {
			t.Fatalf("Close before Serve: %v", err)
		}
	})

	t.Run("Path-targeted requests reject legacy daemon without SupportsPathTarget", func(t *testing.T) {
		postCalled := false
		c := &Client{
			configPath: "legacy.toml",
			httpClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet && r.URL.Path == "/ping" {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(`{"pid":99,"version":"0.1.0","config_path":"legacy.toml"}`)),
							Header:     make(http.Header),
						}, nil
					}
					postCalled = true
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{}`)),
						Header:     make(http.Header),
					}, nil
				}),
			},
		}
		if _, err := c.SyncPath(context.Background(), "/tmp/repo-b"); !errors.Is(err, ErrPathTargetUnsupported) {
			t.Fatalf("SyncPath err = %v, want ErrPathTargetUnsupported", err)
		}
		if _, err := c.PausePath(context.Background(), "/tmp/repo-b"); !errors.Is(err, ErrPathTargetUnsupported) {
			t.Fatalf("PausePath err = %v, want ErrPathTargetUnsupported", err)
		}
		if _, err := c.ResumePath(context.Background(), "/tmp/repo-b"); !errors.Is(err, ErrPathTargetUnsupported) {
			t.Fatalf("ResumePath err = %v, want ErrPathTargetUnsupported", err)
		}
		if postCalled {
			t.Fatal("expected no POST request when daemon lacks SupportsPathTarget")
		}
	})
}
