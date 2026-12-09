package ipc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/modhanami/repokeep/internal/logging"
)

// ErrPathTargetUnsupported indicates the running daemon predates path-targeted IPC support.
var ErrPathTargetUnsupported = errors.New("running repokeep daemon does not support path-targeted requests; restart the daemon (`repokeep stop && repokeep start`)")

// Client talks to a running repokeep daemon over local IPC.
type Client struct {
	configPath string
	httpClient *http.Client
}

// NewClient constructs an IPC client bound to configPath's local endpoint.
func NewClient(configPath string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialLocal(ctx, configPath)
		},
	}
	return &Client{
		configPath: configPath,
		httpClient: &http.Client{
			Transport: tr,
		},
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody, respBody any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://repokeep.local"+path, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(rawResp, &errObj) == nil && errObj.Error != "" {
			return fmt.Errorf("%s", errObj.Error)
		}
		return fmt.Errorf("ipc %s %s failed (%d): %s", method, path, resp.StatusCode, string(rawResp))
	}
	if respBody != nil && len(rawResp) > 0 {
		return json.Unmarshal(rawResp, respBody)
	}
	return nil
}

// Ping checks whether the daemon is alive.
func (c *Client) Ping(ctx context.Context) (PingResponse, error) {
	var out PingResponse
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := c.doJSON(pingCtx, http.MethodGet, "/ping", nil, &out)
	return out, err
}

// Status returns the daemon's live status snapshot.
func (c *Client) Status(ctx context.Context) (StatusResponse, error) {
	var out StatusResponse
	err := c.doJSON(ctx, http.MethodGet, "/status", nil, &out)
	return out, err
}

// Sync requests an immediate sync for target (or all repos if empty).
func (c *Client) Sync(ctx context.Context, target string) (SyncResponse, error) {
	var out SyncResponse
	err := c.doJSON(ctx, http.MethodPost, "/sync", TargetRequest{Target: target}, &out)
	return out, err
}

func (c *Client) ensurePathTargetSupport(ctx context.Context) error {
	ping, err := c.Ping(ctx)
	if err != nil {
		return err
	}
	if !ping.SupportsPathTarget {
		return ErrPathTargetUnsupported
	}
	return nil
}

// SyncPath requests an immediate sync for a specific normalized repository path.
func (c *Client) SyncPath(ctx context.Context, repoPath string) (SyncResponse, error) {
	if strings.TrimSpace(repoPath) == "" {
		return SyncResponse{}, errors.New("repository path must not be empty")
	}
	if err := c.ensurePathTargetSupport(ctx); err != nil {
		return SyncResponse{}, err
	}
	var out SyncResponse
	err := c.doJSON(ctx, http.MethodPost, "/sync", TargetRequest{Path: repoPath}, &out)
	return out, err
}

// Reload tells the daemon to reload config.toml and reconcile watchers.
func (c *Client) Reload(ctx context.Context) (ActionResponse, error) {
	var out ActionResponse
	err := c.doJSON(ctx, http.MethodPost, "/reload", nil, &out)
	return out, err
}

// Pause pauses target (or all repos if empty).
func (c *Client) Pause(ctx context.Context, target string) (ActionResponse, error) {
	var out ActionResponse
	err := c.doJSON(ctx, http.MethodPost, "/pause", TargetRequest{Target: target}, &out)
	return out, err
}

// PausePath pauses a specific repository path.
func (c *Client) PausePath(ctx context.Context, repoPath string) (ActionResponse, error) {
	if strings.TrimSpace(repoPath) == "" {
		return ActionResponse{}, errors.New("repository path must not be empty")
	}
	if err := c.ensurePathTargetSupport(ctx); err != nil {
		return ActionResponse{}, err
	}
	var out ActionResponse
	err := c.doJSON(ctx, http.MethodPost, "/pause", TargetRequest{Path: repoPath}, &out)
	return out, err
}

// Resume resumes target (or all repos if empty).
func (c *Client) Resume(ctx context.Context, target string) (ActionResponse, error) {
	var out ActionResponse
	err := c.doJSON(ctx, http.MethodPost, "/resume", TargetRequest{Target: target}, &out)
	return out, err
}

// ResumePath resumes a specific repository path.
func (c *Client) ResumePath(ctx context.Context, repoPath string) (ActionResponse, error) {
	if strings.TrimSpace(repoPath) == "" {
		return ActionResponse{}, errors.New("repository path must not be empty")
	}
	if err := c.ensurePathTargetSupport(ctx); err != nil {
		return ActionResponse{}, err
	}
	var out ActionResponse
	err := c.doJSON(ctx, http.MethodPost, "/resume", TargetRequest{Path: repoPath}, &out)
	return out, err
}

// Shutdown asks the daemon to exit cleanly.
func (c *Client) Shutdown(ctx context.Context) (ActionResponse, error) {
	var out ActionResponse
	err := c.doJSON(ctx, http.MethodPost, "/shutdown", nil, &out)
	return out, err
}

// Logs fetches the last tail log entries.
func (c *Client) Logs(ctx context.Context, tail int) ([]logging.Entry, error) {
	var out []logging.Entry
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/logs?tail=%d&follow=0", tail), nil, &out)
	return out, err
}

// StreamLogs streams recent + live NDJSON log entries until ctx is canceled.
func (c *Client) StreamLogs(ctx context.Context, tail int, onEntry func(logging.Entry)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://repokeep.local/logs?tail=%d&follow=1", tail), nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("ipc logs stream failed (%d)", resp.StatusCode)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var entry logging.Entry
		if err := json.Unmarshal(sc.Bytes(), &entry); err == nil {
			onEntry(entry)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return sc.Err()
}
