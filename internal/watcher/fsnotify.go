package watcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/fsnotify/fsnotify"
	"github.com/modhanami/repokeep/internal/config"
)

// FSNotifyBackend watches a directory tree recursively using OS filesystem events.
type FSNotifyBackend struct {
	IgnoreGlobs []string
	// IgnoreCheck optionally filters repo-relative paths (e.g. via `git check-ignore`).
	IgnoreCheck func(relPaths []string) map[string]bool
	// OnReady is optionally invoked once initial recursive watch registration succeeds.
	OnReady func()
	// OnError is optionally invoked when asynchronous watcher or registration errors occur.
	OnError func(error)
}

// Watch registers recursive watches on root (excluding .git and gitignored dirs) and invokes onEvent on changes.
func (b FSNotifyBackend) Watch(ctx context.Context, root string, onEvent func()) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close()

	absRoot, err := filepath.Abs(root)
	if err != nil {
		absRoot = root
	}
	if err := b.addRecursive(w, absRoot, absRoot); err != nil {
		return err
	}
	if b.OnReady != nil {
		b.OnReady()
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			if isInsideGitDir(absRoot, ev.Name) {
				continue
			}

			rel := relSlash(absRoot, ev.Name)
			if rel != "" && config.MatchesAnyIgnoreGlob(rel, b.IgnoreGlobs) {
				continue
			}

			if ev.Has(fsnotify.Create) {
				if info, statErr := os.Stat(ev.Name); statErr == nil && info.IsDir() {
					if rel != "" && b.isIgnored(rel+"/") {
						continue
					}
					if addErr := b.addRecursive(w, absRoot, ev.Name); addErr != nil && !errors.Is(addErr, os.ErrNotExist) {
						if b.OnError != nil {
							b.OnError(fmt.Errorf("watch newly created dir %s: %w", ev.Name, addErr))
						} else {
							return fmt.Errorf("watch newly created dir %s: %w", ev.Name, addErr)
						}
					}
					onEvent()
					continue
				}
			}

			if rel != "" && b.isIgnored(rel) {
				continue
			}

			if ev.Has(fsnotify.Create | fsnotify.Write | fsnotify.Remove | fsnotify.Rename) {
				onEvent()
			}
		case watchErr, ok := <-w.Errors:
			if !ok {
				return nil
			}
			if errors.Is(watchErr, fsnotify.ErrEventOverflow) {
				if b.OnError != nil {
					b.OnError(fmt.Errorf("fsnotify event overflow (reconciling): %w", watchErr))
					onEvent()
					continue
				}
				return fmt.Errorf("fsnotify event overflow: %w", watchErr)
			}
			if b.OnError != nil {
				b.OnError(fmt.Errorf("fsnotify watcher error: %w", watchErr))
			}
			return fmt.Errorf("fsnotify watcher error: %w", watchErr)
		}
	}
}

func (b FSNotifyBackend) isIgnored(rel string) bool {
	if b.IgnoreCheck == nil || rel == "" || rel == "." {
		return false
	}
	res := b.IgnoreCheck([]string{rel})
	trimmed := strings.TrimSuffix(rel, "/")
	return res[rel] || res[trimmed]
}

func (b FSNotifyBackend) addRecursive(w *fsnotify.Watcher, absRoot, startDir string) error {
	return filepath.WalkDir(startDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == startDir {
				return fmt.Errorf("walk watch root %s: %w", p, err)
			}
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("walk watch path %s: %w", p, err)
		}
		if d == nil || !d.IsDir() {
			return nil
		}
		if d.Name() == ".git" {
			return filepath.SkipDir
		}
		if p != absRoot {
			rel := relSlash(absRoot, p)
			if rel != "" && b.isIgnored(rel+"/") {
				return filepath.SkipDir
			}
		}
		if addErr := w.Add(p); addErr != nil {
			if p != startDir && errors.Is(addErr, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("register watch on %s: %w", p, addErr)
		}
		return nil
	})
}

func relSlash(root, target string) string {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return ""
	}
	slash := filepath.ToSlash(rel)
	if slash == "." || slash == ".." || strings.HasPrefix(slash, "../") {
		return ""
	}
	return slash
}

func isInsideGitDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	slash := filepath.ToSlash(rel)
	return slash == ".git" || strings.HasPrefix(slash, ".git/")
}
