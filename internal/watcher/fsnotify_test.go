package watcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFSNotifyNestedCreateAndIgnoreGlob(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	events := make(chan struct{}, 16)
	backend := FSNotifyBackend{
		IgnoreGlobs: []string{"*.tmp", "~$*"},
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- backend.Watch(ctx, dir, func() {
			select {
			case events <- struct{}{}:
			default:
			}
		})
	}()

	// Brief settle time for watcher registration.
	time.Sleep(100 * time.Millisecond)

	// Ignored temp file must not trigger an event.
	if err := os.WriteFile(filepath.Join(dir, "scratch.tmp"), []byte("tmp"), 0o644); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	select {
	case <-events:
		t.Fatal("did not expect event for ignored *.tmp file")
	case <-time.After(150 * time.Millisecond):
	}

	// Creating a new nested topic folder and writing a markdown file must trigger.
	nested := filepath.Join(dir, "topics", "sql")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	// Drain any mkdir event, then verify write inside the newly watched nested dir triggers.
	time.Sleep(100 * time.Millisecond)
	for len(events) > 0 {
		<-events
	}

	if err := os.WriteFile(filepath.Join(nested, "query.md"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatalf("write nested md: %v", err)
	}

	select {
	case <-events:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for fsnotify event on nested file")
	}

	cancel()
	<-errCh
}

func TestFSNotifyRespectsIgnoreCheck(t *testing.T) {
	dir := t.TempDir()
	ignoredDir := filepath.Join(dir, "node_modules")
	if err := os.MkdirAll(ignoredDir, 0o755); err != nil {
		t.Fatalf("mkdir ignoredDir: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	events := make(chan struct{}, 16)
	backend := FSNotifyBackend{
		IgnoreCheck: func(relPaths []string) map[string]bool {
			out := make(map[string]bool)
			for _, p := range relPaths {
				if p == "node_modules/" || p == "node_modules" || p == "debug.log" {
					out[p] = true
				}
			}
			return out
		},
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- backend.Watch(ctx, dir, func() {
			select {
			case events <- struct{}{}:
			default:
			}
		})
	}()

	time.Sleep(100 * time.Millisecond)

	// Writing inside ignored dir or an ignored file must not trigger.
	_ = os.WriteFile(filepath.Join(ignoredDir, "pkg.js"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "debug.log"), []byte("log"), 0o644)
	select {
	case <-events:
		t.Fatal("did not expect event for gitignored dir/file")
	case <-time.After(150 * time.Millisecond):
	}

	// Normal file must trigger.
	if err := os.WriteFile(filepath.Join(dir, "ok.md"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("write ok.md: %v", err)
	}
	select {
	case <-events:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for non-ignored file event")
	}

	cancel()
	<-errCh
}
