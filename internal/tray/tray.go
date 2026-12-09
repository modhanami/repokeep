package tray

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/modhanami/repokeep/internal/syncer"
)

// Color represents the system tray status indicator color.
type Color string

const (
	ColorGreen Color = "green"
	ColorAmber Color = "amber"
	ColorGrey  Color = "grey"
	ColorRed   Color = "red"
)

// StatusSnapshot holds the latest sync status for one repository.
type StatusSnapshot struct {
	RepoPath       string
	State          syncer.RepoState
	Color          Color
	Message        string
	ConflictBranch string
	UpdatedAt      time.Time
}

// Notifier abstracts desktop toast notifications (planned: gen2brain/beeep).
type Notifier interface {
	Notify(title, body string) error
}

// UI abstracts the system tray icon and menu (planned: fyne.io/systray).
type UI interface {
	Update(snap StatusSnapshot)
}

// ColorForState maps a RepoState to its tray icon color.
func ColorForState(state syncer.RepoState) Color {
	switch state {
	case syncer.StateSynced, syncer.StateIdle:
		return ColorGreen
	case syncer.StateSyncing, syncer.StateOffline:
		return ColorAmber
	case syncer.StatePaused:
		return ColorGrey
	case syncer.StateNeedsAttention:
		return ColorRed
	default:
		return ColorGrey
	}
}

// ConsoleUI logs tray state updates and alerts to a writer until native tray UI is wired.
type ConsoleUI struct {
	Out io.Writer

	mu      sync.Mutex
	lastErr error
}

// NewConsoleUI creates a ConsoleUI writing to stdout by default.
func NewConsoleUI(w io.Writer) *ConsoleUI {
	if w == nil {
		w = os.Stdout
	}
	return &ConsoleUI{Out: w}
}

// LastErr returns the most recent output error recorded by ConsoleUI.
func (c *ConsoleUI) LastErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// Update prints a single structured status line.
func (c *ConsoleUI) Update(snap StatusSnapshot) {
	out := c.Out
	if out == nil {
		out = os.Stdout
	}
	ts := snap.UpdatedAt.Format("15:04:05")
	if _, err := fmt.Fprintf(out, "[%s] [%s] %s: %s (%s)\n", ts, snap.Color, snap.RepoPath, snap.State, snap.Message); err != nil {
		writeErr := fmt.Errorf("write status update: %w", err)
		c.mu.Lock()
		c.lastErr = writeErr
		c.mu.Unlock()
		if out != os.Stderr {
			_, _ = fmt.Fprintf(os.Stderr, "console status write failed: %v\n", err)
		}
	}
}

// Notify prints an alert line.
func (c *ConsoleUI) Notify(title, body string) error {
	out := c.Out
	if out == nil {
		out = os.Stdout
	}
	if _, err := fmt.Fprintf(out, "[ALERT] %s: %s\n", title, body); err != nil {
		writeErr := fmt.Errorf("write alert: %w", err)
		c.mu.Lock()
		c.lastErr = writeErr
		c.mu.Unlock()
		return writeErr
	}
	return nil
}
