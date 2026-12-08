package logging

import (
	"bufio"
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
	path     string
	maxBytes int64
	mirror   io.Writer
	file     *os.File
	size     int64

	ring     []Entry
	ringCap  int
	subs     map[int]chan Entry
	nextSub  int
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

// Close closes the underlying log file and all active subscriber channels.
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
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
	entry := Entry{
		Time:    time.Now(),
		Level:   strings.ToLower(strings.TrimSpace(level)),
		Repo:    repo,
		Message: msg,
	}
	if entry.Level == "" {
		entry.Level = "info"
	}
	line := entry.Format() + "\n"

	l.mu.Lock()
	if len(l.ring) >= l.ringCap {
		copy(l.ring, l.ring[1:])
		l.ring[len(l.ring)-1] = entry
	} else {
		l.ring = append(l.ring, entry)
	}

	if l.file != nil {
		if l.size+int64(len(line)) > l.maxBytes && l.maxBytes > 0 {
			_ = l.rotateLocked()
		}
		if l.file != nil {
			n, _ := l.file.WriteString(line)
			l.size += int64(n)
		}
	}
	if l.mirror != nil {
		_, _ = io.WriteString(l.mirror, line)
	}

	for _, ch := range l.subs {
		select {
		case ch <- entry:
		default:
		}
	}
	l.mu.Unlock()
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

func (l *Logger) rotateLocked() error {
	// Close before renaming so Windows permits file replacement cleanly.
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	rot2 := l.path + ".2"
	rot1 := l.path + ".1"
	_ = os.Remove(rot2)
	if _, err := os.Stat(rot1); err == nil {
		_ = os.Rename(rot1, rot2)
	}
	if _, err := os.Stat(l.path); err == nil {
		_ = os.Rename(l.path, rot1)
	}
	return l.openFileLocked()
}

// ReadTail reads the last n lines from a log file on disk (for offline `repokeep logs`).
func ReadTail(path string, n int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}
