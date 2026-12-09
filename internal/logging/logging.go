package logging

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxBytes = 5 * 1024 * 1024 // 5 MB
	defaultRingSize = 500
	retryBackoff    = 5 * time.Second
)

// Entry represents a single structured log record.
type Entry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Repo    string    `json:"repo,omitempty"`
	Message string    `json:"message"`
}

// Format renders Entry as a single human-readable log line.
func (e Entry) Format() string {
	ts := e.Time.Format("2006-01-02 15:04:05")
	lvl := strings.ToUpper(e.Level)
	if lvl == "" {
		lvl = "INFO"
	}
	if e.Repo != "" {
		return fmt.Sprintf("%s [%s] [%s] %s", ts, lvl, e.Repo, e.Message)
	}
	return fmt.Sprintf("%s [%s] %s", ts, lvl, e.Message)
}

// DefaultLogPath returns the OS-appropriate rotating log file path.
func DefaultLogPath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		dir, err = os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("resolve log dir: %w", err)
		}
	}
	return filepath.Join(dir, "repokeep", "repokeep.log"), nil
}

// Logger writes rotating logs to disk, retains a ring buffer of recent entries,
// and fans out live entries to subscribers (for `repokeep logs -f`).
type Logger struct {
	mu       sync.Mutex
	mirrorMu sync.Mutex
	path     string
	maxBytes int64
	mirror   io.Writer
	file     *os.File
	size     int64
	closed   bool

	lastErr         error
	nextOpenRetry   time.Time
	nextRotateRetry time.Time

	ring    []Entry
	ringCap int
	subs    map[int]chan Entry
	nextSub int
}

// New opens or creates a rotating Logger at path. If path is empty, logging is in-memory/mirror only.
func New(path string, mirror io.Writer) (*Logger, error) {
	l := &Logger{
		path:     path,
		maxBytes: defaultMaxBytes,
		mirror:   mirror,
		ringCap:  defaultRingSize,
		subs:     make(map[int]chan Entry),
	}
	if strings.TrimSpace(path) != "" {
		if err := l.openFileLocked(); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// Path returns the configured log file path.
func (l *Logger) Path() string {
	return l.path
}

// LastErr returns the most recent disk or mirror logging error, if any.
func (l *Logger) LastErr() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastErr
}

// Close closes the underlying log file and all active subscriber channels.
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	for id, ch := range l.subs {
		close(ch)
		delete(l.subs, id)
	}
	if l.file != nil {
		err := l.file.Close()
		l.file = nil
		return err
	}
	return nil
}

// Log records an entry at the given level ("info", "warn", "error").
func (l *Logger) Log(level, repo, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	now := time.Now()
	entry := Entry{
		Time:    now,
		Level:   strings.ToLower(strings.TrimSpace(level)),
		Repo:    repo,
		Message: msg,
	}
	if entry.Level == "" {
		entry.Level = "info"
	}
	line := entry.Format() + "\n"

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	if len(l.ring) >= l.ringCap {
		copy(l.ring, l.ring[1:])
		l.ring[len(l.ring)-1] = entry
	} else {
		l.ring = append(l.ring, entry)
	}

	if strings.TrimSpace(l.path) != "" {
		if l.file == nil && !now.Before(l.nextOpenRetry) {
			if err := l.openFileLocked(); err != nil {
				l.lastErr = err
				l.nextOpenRetry = now.Add(retryBackoff)
			}
		}
		if l.file != nil && l.maxBytes > 0 && l.size+int64(len(line)) > l.maxBytes && !now.Before(l.nextRotateRetry) {
			if err := l.rotateLocked(now); err != nil {
				l.lastErr = err
			}
		}
		if l.file != nil {
			n, err := l.file.WriteString(line)
			l.size += int64(n)
			if err != nil {
				l.lastErr = fmt.Errorf("write log %s: %w", l.path, err)
				_ = l.file.Close()
				l.file = nil
				l.nextOpenRetry = now.Add(retryBackoff)
			}
		}
	}

	mirror := l.mirror
	for _, ch := range l.subs {
		select {
		case ch <- entry:
		default:
		}
	}
	l.mu.Unlock()

	if mirror != nil {
		l.mirrorMu.Lock()
		_, err := io.WriteString(mirror, line)
		l.mirrorMu.Unlock()
		if err != nil {
			l.mu.Lock()
			l.lastErr = fmt.Errorf("write log mirror: %w", err)
			l.mu.Unlock()
		}
	}
}

// Info logs an informational entry.
func (l *Logger) Info(repo, format string, args ...any) {
	l.Log("info", repo, format, args...)
}

// Warn logs a warning entry.
func (l *Logger) Warn(repo, format string, args ...any) {
	l.Log("warn", repo, format, args...)
}

// Error logs an error entry.
func (l *Logger) Error(repo, format string, args ...any) {
	l.Log("error", repo, format, args...)
}

// Recent returns up to n most recent log entries (all if n <= 0).
func (l *Logger) Recent(n int) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recentLocked(n)
}

func (l *Logger) recentLocked(n int) []Entry {
	if n <= 0 || n >= len(l.ring) {
		out := make([]Entry, len(l.ring))
		copy(out, l.ring)
		return out
	}
	start := len(l.ring) - n
	out := make([]Entry, n)
	copy(out, l.ring[start:])
	return out
}

// Subscribe registers a live log stream subscriber and returns a channel plus unsubscribe func.
func (l *Logger) Subscribe() (<-chan Entry, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.subscribeLocked()
}

// RecentAndSubscribe atomically snapshots up to n recent entries and registers a live
// subscriber under the same lock so no entries are duplicated or missed.
func (l *Logger) RecentAndSubscribe(n int) ([]Entry, <-chan Entry, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.recentLocked(n)
	ch, unsub := l.subscribeLocked()
	return recent, ch, unsub
}

func (l *Logger) subscribeLocked() (<-chan Entry, func()) {
	if l.closed {
		ch := make(chan Entry)
		close(ch)
		return ch, func() {}
	}
	id := l.nextSub
	l.nextSub++
	ch := make(chan Entry, 64)
	l.subs[id] = ch
	unsub := func() {
		l.mu.Lock()
		if existing, ok := l.subs[id]; ok {
			delete(l.subs, id)
			close(existing)
		}
		l.mu.Unlock()
	}
	return ch, unsub
}

func (l *Logger) openFileLocked() error {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return fmt.Errorf("create log dir: %w", err)
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open log file %s: %w", l.path, err)
	}
	info, err := f.Stat()
	if err == nil {
		l.size = info.Size()
	} else {
		l.size = 0
	}
	l.file = f
	return nil
}

func (l *Logger) rotateLocked(now time.Time) error {
	rot2 := l.path + ".2"
	rot1 := l.path + ".1"
	if err := os.Remove(rot2); err != nil && !errors.Is(err, os.ErrNotExist) {
		l.nextRotateRetry = now.Add(retryBackoff)
		return fmt.Errorf("remove old log %s: %w", rot2, err)
	}
	if err := os.Rename(rot1, rot2); err != nil && !errors.Is(err, os.ErrNotExist) {
		l.nextRotateRetry = now.Add(retryBackoff)
		return fmt.Errorf("rotate %s to %s: %w", rot1, rot2, err)
	}
	// Close before renaming active file so Windows permits file replacement cleanly.
	if l.file != nil {
		if err := l.file.Close(); err != nil {
			l.file = nil
			l.nextOpenRetry = now.Add(retryBackoff)
			return fmt.Errorf("close log before rotate: %w", err)
		}
		l.file = nil
	}
	if err := os.Rename(l.path, rot1); err != nil && !errors.Is(err, os.ErrNotExist) {
		l.nextRotateRetry = now.Add(retryBackoff)
		if openErr := l.openFileLocked(); openErr != nil {
			l.nextOpenRetry = now.Add(retryBackoff)
			return errors.Join(fmt.Errorf("rotate %s to %s: %w", l.path, rot1, err), openErr)
		}
		return fmt.Errorf("rotate %s to %s: %w", l.path, rot1, err)
	}
	if err := l.openFileLocked(); err != nil {
		l.nextOpenRetry = now.Add(retryBackoff)
		return err
	}
	return nil
}

// ReadTail reads the last n lines from a log file on disk (for offline `repokeep logs`).
// If n <= 0, all lines are returned. Uses bufio.Reader so arbitrarily long lines are supported.
func ReadTail(path string, n int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 32*1024)
	if n <= 0 {
		var lines []string
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return nil, readErr
			}
			if line != "" {
				line = strings.TrimSuffix(line, "\n")
				line = strings.TrimSuffix(line, "\r")
				lines = append(lines, line)
			}
			if errors.Is(readErr, io.EOF) {
				break
			}
		}
		return lines, nil
	}

	ring := make([]string, 0, min(n, 256))
	count := 0
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		if line != "" {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			if len(ring) < n {
				ring = append(ring, line)
			} else {
				ring[count%n] = line
			}
			count++
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	if count == 0 {
		return nil, nil
	}
	if count <= n {
		return ring, nil
	}
	start := count % n
	out := make([]string, n)
	copied := copy(out, ring[start:])
	copy(out[copied:], ring[:start])
	return out, nil
}
