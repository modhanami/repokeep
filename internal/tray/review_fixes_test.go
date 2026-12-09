package tray

import (
	"errors"
	"testing"

	"github.com/modhanami/repokeep/internal/syncer"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("broken pipe")
}

func TestConsoleUINotifyReturnsError(t *testing.T) {
	ui := NewConsoleUI(failingWriter{})
	if err := ui.Notify("title", "body"); err == nil {
		t.Fatal("expected ConsoleUI.Notify to return write error")
	}
}

func TestNativeUIAggregatesBeyondTenSlots(t *testing.T) {
	ui := NewNativeUI()
	repos := make([]RepoMenuSpec, 11)
	for i := 0; i < 11; i++ {
		p := "/repo/" + string(rune('a'+i))
		repos[i] = RepoMenuSpec{Name: "r", Path: p}
		ui.snapshots[p] = StatusSnapshot{
			RepoPath: p,
			State:    syncer.StateSynced,
			Color:    ColorGreen,
			Message:  "synced",
		}
	}
	// Repository #11 (index 10, outside 10 visible slots) is red.
	ui.snapshots[repos[10].Path] = StatusSnapshot{
		RepoPath: repos[10].Path,
		State:    syncer.StateNeedsAttention,
		Color:    ColorRed,
		Message:  "conflict on repo 11",
	}
	ui.repos = repos

	color, tip := ui.aggregateStatusLocked()
	if color != ColorRed {
		t.Fatalf("expected aggregate ColorRed from 11th repo, got %s (tip=%q)", color, tip)
	}
}
