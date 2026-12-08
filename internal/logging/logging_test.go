package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoggerRotationAndSubscribe(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "repokeep.log")

	l, err := New(logPath, nil)
	if err != nil {
		t.Fatalf("New logger: %v", err)
	}
	defer l.Close()
	l.maxBytes = 180

	ch, unsub := l.Subscribe()
	defer unsub()

	for i := 0; i < 6; i++ {
		l.Info("notes", "sync cycle %d completed cleanly", i)
	}

	select {
	case got := <-ch:
		if got.Repo != "notes" || !strings.Contains(got.Message, "sync cycle") {
			t.Fatalf("unexpected subscribed entry: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for log subscription")
	}

	recent := l.Recent(3)
	if len(recent) != 3 {
		t.Fatalf("expected 3 recent entries, got %d", len(recent))
	}

	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated log %s.1 to exist: %v", logPath, err)
	}

	tail, err := ReadTail(logPath, 5)
	if err != nil || len(tail) == 0 {
		t.Fatalf("ReadTail failed: lines=%v err=%v", tail, err)
	}
}
