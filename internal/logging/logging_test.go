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

func TestLoggerCloseLatchAndAtomicRecentSubscribe(t *testing.T) {
	l, err := New("", nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	l.Info("r1", "first")
	recent, ch, unsub := l.RecentAndSubscribe(10)
	if len(recent) != 1 || recent[0].Message != "first" {
		t.Fatalf("unexpected recent: %+v", recent)
	}
	l.Info("r1", "second")
	select {
	case e := <-ch:
		if e.Message != "second" {
			t.Fatalf("expected second, got %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for live entry")
	}
	unsub()
	unsub() // double unsub must be safe

	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	l.Info("r1", "after-close")
	if got := len(l.Recent(10)); got != 2 {
		t.Fatalf("expected Log after Close to be ignored, got %d entries", got)
	}
	closedCh, closedUnsub := l.Subscribe()
	defer closedUnsub()
	select {
	case _, ok := <-closedCh:
		if ok {
			t.Fatal("expected already-closed channel from Subscribe after Close")
		}
	case <-time.After(time.Second):
		t.Fatal("Subscribe after Close returned open channel")
	}
}

func TestReadTailLongLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "long.log")
	longLine := strings.Repeat("x", 1200*1024)
	content := "first\n" + longLine + "\nlast\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	lines, err := ReadTail(p, 2)
	if err != nil {
		t.Fatalf("ReadTail long line: %v", err)
	}
	if len(lines) != 2 || len(lines[0]) != len(longLine) || lines[1] != "last" {
		t.Fatalf("unexpected ReadTail output: count=%d len0=%d line1=%q", len(lines), len(lines[0]), lines[1])
	}
	hugeTail, err := ReadTail(p, 1<<30)
	if err != nil || len(hugeTail) != 3 {
		t.Fatalf("ReadTail with large n failed: len=%d err=%v", len(hugeTail), err)
	}
}
