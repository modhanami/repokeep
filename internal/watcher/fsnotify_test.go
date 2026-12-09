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
	ready := make(chan struct{})
	backend := FSNotifyBackend{
		IgnoreGlobs: []string{"*.tmp", "~$*"},
		OnReady:     func() { close(ready) },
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

	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fsnotify ready signal")
	}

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
	// Wait for the mkdir event (emitted after addRecursive registers the new dir), then drain extras.
	select {
	case <-events:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for nested dir creation event")
	}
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
	ready := make(chan struct{})
	backend := FSNotifyBackend{
		OnReady: func() { close(ready) },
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

	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fsnotify ready signal")
	}

	// Writing inside ignored dir or an ignored file must not trigger.
	if err := os.WriteFile(filepath.Join(ignoredDir, "pkg.js"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write ignored pkg.js: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "debug.log"), []byte("log"), 0o644); err != nil {
		t.Fatalf("write ignored debug.log: %v", err)
	}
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
