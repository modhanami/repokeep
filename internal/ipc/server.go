package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modhanami/repokeep/internal/logging"
)

// Handler connects the IPC HTTP server to the daemon implementation.
type Handler interface {
	Ping() PingResponse
	Status(ctx context.Context) StatusResponse
	Sync(ctx context.Context, req TargetRequest) (SyncResponse, error)
	Reload() (ActionResponse, error)
	SetPaused(req TargetRequest, paused bool) (ActionResponse, error)
	Shutdown()
	Logger() *logging.Logger
}

// Server serves JSON-over-HTTP requests on the local IPC endpoint.
type Server struct {
	ln           net.Listener
	cleanup      func()
	srv          *http.Server
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
	cleanupOnce  sync.Once
}

// NewServer binds the local IPC listener (failing with ErrAlreadyRunning if another daemon is active).
func NewServer(configPath string, h Handler) (*Server, error) {
	ln, cleanup, err := listenLocal(configPath)
	if err != nil {
		return nil, err
	}
	shutdownCh := make(chan struct{})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		resp := h.Ping()
		resp.SupportsPathTarget = true
		writeJSON(w, http.StatusOK, resp)
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, h.Status(r.Context()))
	})
	mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) {
		req, err := decodeTargetRequest(r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := h.Sync(r.Context(), req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, r *http.Request) {
		res, err := h.Reload()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /pause", func(w http.ResponseWriter, r *http.Request) {
		req, err := decodeTargetRequest(r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := h.SetPaused(req, true)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) {
		req, err := decodeTargetRequest(r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := h.SetPaused(req, false)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /shutdown", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, ActionResponse{OK: true, Message: "shutting down"})
		go func() {
			time.Sleep(50 * time.Millisecond)
			h.Shutdown()
		}()
	})
	mux.HandleFunc("GET /logs", func(w http.ResponseWriter, r *http.Request) {
		logger := h.Logger()
		if logger == nil {
			writeJSON(w, http.StatusOK, []logging.Entry{})
			return
		}
		tail := 50
		if raw := r.URL.Query().Get("tail"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
				tail = n
			}
		}
		follow := r.URL.Query().Get("follow") == "1" || r.URL.Query().Get("follow") == "true"
		if !follow {
			writeJSON(w, http.StatusOK, logger.Recent(tail))
			return
		}

		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		recent, ch, unsub := logger.RecentAndSubscribe(tail)
		defer unsub()

		enc := json.NewEncoder(w)
		for _, entry := range recent {
			if err := enc.Encode(entry); err != nil {
				return
			}
		}
		if flusher != nil {
			flusher.Flush()
		}

		for {
			select {
			case <-shutdownCh:
				return
			case <-r.Context().Done():
				return
			case entry, ok := <-ch:
				if !ok {
					return
				}
				if err := enc.Encode(entry); err != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
		}
	})

	return &Server{
		ln:         ln,
		cleanup:    cleanup,
		shutdownCh: shutdownCh,
		srv: &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		},
	}, nil
}

func decodeTargetRequest(r *http.Request) (TargetRequest, error) {
	var req TargetRequest
	if r.Body == nil {
		return req, nil
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		if errors.Is(err, io.EOF) {
			return TargetRequest{}, nil
		}
		return TargetRequest{}, fmt.Errorf("invalid JSON request body: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return TargetRequest{}, errors.New("unexpected trailing data in JSON request body")
	}
	if strings.TrimSpace(req.Target) != "" && strings.TrimSpace(req.Path) != "" {
		return TargetRequest{}, errors.New("target and path are mutually exclusive")
	}
	return req, nil
}

// Serve runs the IPC HTTP server until Close is called.
func (s *Server) Serve() error {
	err := s.srv.Serve(s.ln)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Close gracefully stops the server, cancels active log streams, releases the listener,
// and runs transport cleanup.
func (s *Server) Close(ctx context.Context) error {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
	})
	defer s.cleanupOnce.Do(func() {
		if s.cleanup != nil {
			s.cleanup()
		}
	})

	shutErr := s.srv.Shutdown(ctx)
	if shutErr != nil {
		_ = s.srv.Close()
	}
	if s.ln != nil {
		if lnErr := s.ln.Close(); lnErr != nil && !errors.Is(lnErr, net.ErrClosed) {
			if shutErr == nil {
				shutErr = lnErr
			}
		}
	}
	return shutErr
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		_, _ = fmt.Fprintf(w, `{"error":%q}`, err.Error())
	}
}
