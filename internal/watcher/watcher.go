package watcher

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// FSBackend abstracts filesystem change detection so native fsnotify can
// replace PollBackend later without changing scheduler or syncer logic.
type FSBackend interface {
	Watch(ctx context.Context, root string, onEvent func()) error
}

// Scheduler coalesces bursts of file changes using Debounce, MaxWait, and MinPushInterval.
type Scheduler struct {
	Debounce        time.Duration
	MaxWait         time.Duration
	MinPushInterval time.Duration

	events chan struct{}
}

// NewScheduler constructs a Scheduler with sane fallback durations.
func NewScheduler(debounce, maxWait, minPushInterval time.Duration) *Scheduler {
	if debounce <= 0 {
		debounce = 10 * time.Second
	}
	if maxWait < debounce {
		maxWait = debounce
	}
	if minPushInterval < 0 {
		minPushInterval = 0
	}
	return &Scheduler{
		Debounce:        debounce,
		MaxWait:         maxWait,
		MinPushInterval: minPushInterval,
		events:          make(chan struct{}, 1),
	}
}

// NotifyChange signals that at least one file changed in the watched repo.
func (s *Scheduler) NotifyChange() {
	select {
	case s.events <- struct{}{}:
	default:
	}
}

// Run loops until ctx is canceled, invoking onTrigger according to the configured timers.
func (s *Scheduler) Run(ctx context.Context, onTrigger func(context.Context)) {
	var (
		dirty       bool
		firstDirty  time.Time
		lastEvent   time.Time
		lastSyncEnd time.Time
		timer       *time.Timer
		timerC      <-chan time.Time
	)

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerC = nil
		}
	}

	armTimer := func(now time.Time) {
		stopTimer()
		if !dirty {
			return
		}
		target := lastEvent.Add(s.Debounce)
		maxAt := firstDirty.Add(s.MaxWait)
		if maxAt.Before(target) {
			target = maxAt
		}
		if !lastSyncEnd.IsZero() && s.MinPushInterval > 0 {
			coolAt := lastSyncEnd.Add(s.MinPushInterval)
			if coolAt.After(target) {
				target = coolAt
			}
		}
		wait := time.Until(target)
		if wait < 0 {
			wait = 0
		}
		timer = time.NewTimer(wait)
		timerC = timer.C
	}

	defer stopTimer()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.events:
			now := time.Now()
			if !dirty {
				dirty = true
				firstDirty = now
			}
			lastEvent = now
			armTimer(now)
		case <-timerC:
			timer = nil
			timerC = nil
			if !dirty {
				continue
			}
			dirty = false
			onTrigger(ctx)
			lastSyncEnd = time.Now()
		}
	}
}

// PollBackend is a stdlib-only polling FSBackend used until fsnotify is wired.
type PollBackend struct {
	Interval time.Duration
}

// Watch polls root for file additions, modifications, and deletions (excluding .git).
func (p PollBackend) Watch(ctx context.Context, root string, onEvent func()) error {
	interval := p.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}

	lastSnap, err := snapshotTree(root)
	if err != nil {
		return err
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var mu sync.Mutex
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			mu.Lock()
			snap, err := snapshotTree(root)
			mu.Unlock()
			if err != nil {
				continue
			}
			if snap != lastSnap {
				lastSnap = snap
				onEvent()
			}
		}
	}
}

func snapshotTree(root string) (string, error) {
	var lines []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		lines = append(lines, fmt.Sprintf("%s|%d|%d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n"), nil
}
