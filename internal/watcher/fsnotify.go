package watcher

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/fsnotify/fsnotify"
)

// FSNotifyBackend watches a directory tree recursively using OS filesystem events.
type FSNotifyBackend struct {
	IgnoreGlobs []string
	// IgnoreCheck optionally filters repo-relative paths (e.g. via `git check-ignore`).
	IgnoreCheck func(relPaths []string) map[string]bool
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

			base := filepath.Base(ev.Name)
			if matchesIgnoreGlob(base, b.IgnoreGlobs) {
				continue
			}

			rel := relSlash(absRoot, ev.Name)
			if ev.Has(fsnotify.Create) {
				if info, statErr := os.Stat(ev.Name); statErr == nil && info.IsDir() {
					if b.isIgnored(rel + "/") {
						continue
					}
					_ = b.addRecursive(w, absRoot, ev.Name)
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
		case _, ok := <-w.Errors:
			if !ok {
				return nil
			}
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
			return nil
		}
		if !d.IsDir() {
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
		return w.Add(p)
	})
}

func relSlash(root, target string) string {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.ToSlash(rel)
}

func isInsideGitDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	slash := filepath.ToSlash(rel)
	return slash == ".git" || strings.HasPrefix(slash, ".git/")
}

func matchesIgnoreGlob(name string, globs []string) bool {
	for _, g := range globs {
		if ok, err := filepath.Match(g, name); err == nil && ok {
			return true
		}
	}
	return false
}
