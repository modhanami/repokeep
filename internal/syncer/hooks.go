package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/modhanami/repokeep/internal/config"
)

const (
	defaultHookTimeout   = 30 * time.Second
	hookOutputLimitBytes = 8 * 1024
	hookWaitDelay        = 2 * time.Second
)

type limitedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
		}
	}
	// Always report full write so verbose hooks do not hit SIGPIPE/EPIPE.
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (s *Syncer) runHook(ctx context.Context, hookName, command string, repo config.RepoConfig) error {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil
	}
	timeout := s.HookTimeout
	if timeout <= 0 {
		timeout = defaultHookTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	shell, args := hookShellArgs(command)
	cmd := exec.CommandContext(runCtx, shell, args...)
	cleanupTree := configureHookCmd(cmd, command)
	cmd.WaitDelay = hookWaitDelay
	cmd.Dir = repo.Path
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"REPOKEEP_HOOK="+hookName,
		"REPOKEEP_REPO_PATH="+repo.Path,
		"REPOKEEP_REPO_NAME="+repo.DisplayName(),
		"REPOKEEP_BRANCH="+repo.Branch,
		"REPOKEEP_REMOTE="+repo.Remote,
	)

	out := &limitedBuffer{limit: hookOutputLimitBytes}
	cmd.Stdout = out
	cmd.Stderr = out

	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrWaitDelay) || runCtx.Err() != nil {
			if cleanupErr := cleanupTree(); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("process tree cleanup: %w", cleanupErr))
			}
		}
		detail := strings.TrimSpace(out.String())
		if len(detail) > 240 {
			detail = detail[:240] + "..."
		}
		if detail != "" {
			return fmt.Errorf("%s hook failed: %w (output: %s)", hookName, err, detail)
		}
		return fmt.Errorf("%s hook failed: %w", hookName, err)
	}
	return nil
}
