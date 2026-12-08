package tray

import (
	"fmt"
	"io"
	"os"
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
}

// NewConsoleUI creates a ConsoleUI writing to stdout by default.
func NewConsoleUI(w io.Writer) *ConsoleUI {
	if w == nil {
		w = os.Stdout
	}
	return &ConsoleUI{Out: w}
}

// Update prints a single structured status line.
func (c *ConsoleUI) Update(snap StatusSnapshot) {
	ts := snap.UpdatedAt.Format("15:04:05")
	fmt.Fprintf(c.Out, "[%s] [%s] %s: %s (%s)\n", ts, snap.Color, snap.RepoPath, snap.State, snap.Message)
}

// Notify prints an alert line.
func (c *ConsoleUI) Notify(title, body string) error {
	fmt.Fprintf(c.Out, "[ALERT] %s: %s\n", title, body)
	return nil
}
