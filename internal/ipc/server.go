package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/modhanami/repokeep/internal/logging"
)

// Handler connects the IPC HTTP server to the daemon implementation.
type Handler interface {
	Ping() PingResponse
	Status(ctx context.Context) StatusResponse
	Sync(ctx context.Context, target string) (SyncResponse, error)
	Reload() (ActionResponse, error)
	SetPaused(target string, paused bool) (ActionResponse, error)
	Shutdown()
	Logger() *logging.Logger
}

// Server serves JSON-over-HTTP requests on the local IPC endpoint.
type Server struct {
	ln      net.Listener
	cleanup func()
	srv     *http.Server
}

// NewServer binds the local IPC listener (failing with ErrAlreadyRunning if another daemon is active).
func NewServer(configPath string, h Handler) (*Server, error) {
	ln, cleanup, err := listenLocal(configPath)
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, h.Ping())
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, h.Status(r.Context()))
	})
	mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) {
		var req TargetRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, err := h.Sync(r.Context(), req.Target)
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
		var req TargetRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, err := h.SetPaused(req.Target, true)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) {
		var req TargetRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, err := h.SetPaused(req.Target, false)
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

		ch, unsub := logger.Subscribe()
		defer unsub()

		enc := json.NewEncoder(w)
		for _, entry := range logger.Recent(tail) {
			if err := enc.Encode(entry); err != nil {
				return
			}
		}
		if flusher != nil {
			flusher.Flush()
		}

		for {
			select {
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
		ln:      ln,
		cleanup: cleanup,
		srv: &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		},
	}, nil
}

// Serve runs the IPC HTTP server until Close is called.
func (s *Server) Serve() error {
	err := s.srv.Serve(s.ln)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Close gracefully stops the server and removes any socket file.
func (s *Server) Close(ctx context.Context) error {
	defer func() {
		if s.cleanup != nil {
			s.cleanup()
		}
	}()
	return s.srv.Shutdown(ctx)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		_, _ = fmt.Fprintf(w, `{"error":%q}`, err.Error())
	}
}
