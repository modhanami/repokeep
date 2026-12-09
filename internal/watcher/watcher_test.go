package watcher

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchedulerDebounceAndCooldown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := NewScheduler(80*time.Millisecond, 300*time.Millisecond, 120*time.Millisecond)
	var triggers atomic.Int32
	done := make(chan time.Time, 4)

	go s.Run(ctx, func(context.Context) {
		triggers.Add(1)
		done <- time.Now()
	})

	// Rapid burst well within debounce window should coalesce into a single trigger.
	s.NotifyChange()
	time.Sleep(10 * time.Millisecond)
	s.NotifyChange()
	time.Sleep(10 * time.Millisecond)
	s.NotifyChange()

	var first time.Time
	select {
	case first = <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for first trigger")
	}

	if got := triggers.Load(); got != 1 {
		t.Fatalf("expected 1 trigger after burst, got %d", got)
	}

	// Immediate follow-up change must respect MinPushInterval (120ms).
	s.NotifyChange()
	var second time.Time
	select {
	case second = <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for second trigger")
	}

	gap := second.Sub(first)
	if gap < 95*time.Millisecond {
		t.Fatalf("expected cooldown gap >= ~120ms, got %v", gap)
	}
}

func TestSchedulerMaxWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := NewScheduler(40*time.Millisecond, 70*time.Millisecond, 0)
	fired := make(chan struct{}, 2)

	go s.Run(ctx, func(context.Context) {
		fired <- struct{}{}
	})

	// Continuously notify faster than Debounce so MaxWait forces a flush.
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				s.NotifyChange()
			}
		}
	}()

	select {
	case <-fired:
		close(stop)
	case <-time.After(400 * time.Millisecond):
		close(stop)
		t.Fatal("expected MaxWait to force a trigger under continuous writes")
	}
}
