package watcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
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
	Now             func() time.Time

	events chan struct{}

	coolMu      sync.Mutex
	lastSyncEnd time.Time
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
		Now:             time.Now,
		events:          make(chan struct{}, 1),
	}
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// RecordSyncEnd records the completion time of a sync run so both watcher and
// periodic sync paths enforce MinPushInterval consistently.
func (s *Scheduler) RecordSyncEnd(t time.Time) {
	s.coolMu.Lock()
	if t.After(s.lastSyncEnd) {
		s.lastSyncEnd = t
	}
	s.coolMu.Unlock()
}

// LastSyncEnd returns the most recent recorded sync completion timestamp.
func (s *Scheduler) LastSyncEnd() time.Time {
	s.coolMu.Lock()
	defer s.coolMu.Unlock()
	return s.lastSyncEnd
}

// CanRunPeriodic reports whether MinPushInterval has elapsed since the last sync.
func (s *Scheduler) CanRunPeriodic(now time.Time) bool {
	if s.MinPushInterval <= 0 {
		return true
	}
	last := s.LastSyncEnd()
	if last.IsZero() {
		return true
	}
	return !now.Before(last.Add(s.MinPushInterval))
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
		dirty      bool
		firstDirty time.Time
		lastEvent  time.Time
		timer      *time.Timer
		timerC     <-chan time.Time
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
		lastSyncEnd := s.LastSyncEnd()
		if !lastSyncEnd.IsZero() && s.MinPushInterval > 0 {
			coolAt := lastSyncEnd.Add(s.MinPushInterval)
			if coolAt.After(target) {
				target = coolAt
			}
		}
		wait := target.Sub(now)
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
			now := s.now()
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
			now := s.now()
			if !s.CanRunPeriodic(now) {
				armTimer(now)
				continue
			}
			dirty = false
			onTrigger(ctx)
			s.RecordSyncEnd(s.now())
		}
	}
}

// PollBackend is a stdlib-only polling FSBackend used as a fallback when fsnotify is unavailable.
type PollBackend struct {
	Interval time.Duration
	// OnError is optionally invoked on transient scan failures.
	OnError func(error)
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

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			snap, err := snapshotTree(root)
			if err != nil {
				if p.OnError != nil {
					p.OnError(err)
					continue
				}
				return err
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
			if p == root {
				return fmt.Errorf("walk poll root %s: %w", p, err)
			}
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("walk poll path %s: %w", p, err)
		}
		if d == nil {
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
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("stat poll path %s: %w", p, err)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return fmt.Errorf("relative poll path %s: %w", p, err)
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
