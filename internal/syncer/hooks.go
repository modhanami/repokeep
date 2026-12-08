package syncer

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/modhanami/repokeep/internal/config"
)

const defaultHookTimeout = 30 * time.Second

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
	configureHookCmd(cmd)
	cmd.Dir = repo.Path
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"REPOKEEP_HOOK="+hookName,
		"REPOKEEP_REPO_PATH="+repo.Path,
		"REPOKEEP_REPO_NAME="+repo.DisplayName(),
		"REPOKEEP_BRANCH="+repo.Branch,
		"REPOKEEP_REMOTE="+repo.Remote,
	)

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Run(); err != nil {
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
