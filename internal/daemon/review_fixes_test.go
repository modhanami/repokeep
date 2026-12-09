package daemon

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/syncer"
)

type toggleFailNotifier struct {
	fail  bool
	calls int
}

func (n *toggleFailNotifier) Notify(title, body string) error {
	n.calls++
	if n.fail {
		return errors.New("toast unavailable")
	}
	return nil
}

func TestMaybeNotifyDoesNotSuppressAfterFailure(t *testing.T) {
	n := &toggleFailNotifier{fail: true}
	d := &Daemon{
		notifier: n,
		workers:  make(map[string]*repoWorker),
	}
	repo := config.RepoConfig{Name: "notes", Path: filepath.Join(t.TempDir(), "notes")}
	d.workers[workerKey(repo.Path)] = &repoWorker{repo: repo}

	rep := syncer.SyncReport{
		RepoPath: repo.Path,
		State:    syncer.StateNeedsAttention,
		Message:  "push failed",
	}

	// First attempt fails -> must NOT suppress second attempt.
	d.maybeNotify(repo, rep, nil)
	if n.calls != 1 {
		t.Fatalf("expected 1 notify call, got %d", n.calls)
	}

	// Recovery -> second attempt delivers and sets cooldown.
	n.fail = false
	d.maybeNotify(repo, rep, nil)
	if n.calls != 2 {
		t.Fatalf("expected failed alert to retry immediately, got %d calls", n.calls)
	}

	// Third identical attempt within cooldown -> suppressed.
	d.maybeNotify(repo, rep, nil)
	if n.calls != 2 {
		t.Fatalf("expected delivered alert to be suppressed, got %d calls", n.calls)
	}
}

func TestWorkerKeyCaseSensitivity(t *testing.T) {
	a := workerKey("/work/Notes")
	b := workerKey("/work/notes")
	if runtime.GOOS == "windows" {
		if a != b {
			t.Fatalf("expected case-insensitive workerKey on windows: %q vs %q", a, b)
		}
	} else {
		if a == b {
			t.Fatalf("expected case-distinct workerKey on %s: %q vs %q", runtime.GOOS, a, b)
		}
	}
}
