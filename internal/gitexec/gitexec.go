package gitexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Result captures stdout, stderr, and exit code from a git subprocess.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// StatusEntry represents one entry from `git status --porcelain -z -uall`.
type StatusEntry struct {
	Code string
	Path string
}

// ToolVersions reports detected git and git-lfs versions.
type ToolVersions struct {
	Git    string
	GitLFS string
}

// Runner invokes the system git and git-lfs binaries non-interactively.
type Runner struct {
	GitBinary      string
	LocalTimeout   time.Duration
	NetworkTimeout time.Duration
}

// NewRunner returns a Runner with safe defaults.
func NewRunner() *Runner {
	return &Runner{
		GitBinary:      "git",
		LocalTimeout:   30 * time.Second,
		NetworkTimeout: 120 * time.Second,
	}
}

// Run executes a git command in dir with GIT_TERMINAL_PROMPT=0.
func (r *Runner) Run(ctx context.Context, dir string, timeout time.Duration, args ...string) (Result, error) {
	if timeout <= 0 {
		timeout = r.LocalTimeout
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bin := r.GitBinary
	if bin == "" {
		bin = "git"
	}

	cmd := exec.CommandContext(runCtx, bin, args...)
	configureCmd(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	res := Result{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if err == nil {
		return res, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
	} else {
		res.ExitCode = -1
	}
	return res, fmt.Errorf("git %s: %w (stderr: %s)", strings.Join(args, " "), err, strings.TrimSpace(res.Stderr))
}

// CheckTools verifies git and git-lfs exist on PATH.
func (r *Runner) CheckTools(ctx context.Context) (ToolVersions, error) {
	gitRes, err := r.Run(ctx, "", r.LocalTimeout, "--version")
	if err != nil {
		return ToolVersions{}, fmt.Errorf("git not available: %w", err)
	}
	lfsRes, err := r.Run(ctx, "", r.LocalTimeout, "lfs", "version")
	if err != nil {
		return ToolVersions{Git: strings.TrimSpace(gitRes.Stdout)}, fmt.Errorf("git-lfs not available: %w", err)
	}
	return ToolVersions{
		Git:    strings.TrimSpace(gitRes.Stdout),
		GitLFS: strings.TrimSpace(lfsRes.Stdout),
	}, nil
}

// IsGitRepo reports whether dir is inside a Git working tree.
func (r *Runner) IsGitRepo(ctx context.Context, dir string) bool {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(res.Stdout) == "true"
}

// RepoRoot returns the absolute top-level working tree directory for dir.
func (r *Runner) RepoRoot(ctx context.Context, dir string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	root := strings.TrimSpace(res.Stdout)
	if root == "" {
		return "", fmt.Errorf("empty git repo root for %s", dir)
	}
	return filepath.Clean(root), nil
}

// Remotes returns the configured git remote names in dir.
func (r *Runner) Remotes(ctx context.Context, dir string) ([]string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "remote")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out, nil
}

// HasCommits reports whether HEAD points to a valid commit.
func (r *Runner) HasCommits(ctx context.Context, dir string) (bool, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "--verify", "-q", "HEAD")
	if err != nil {
		if res.ExitCode == 1 || res.ExitCode == 128 {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(res.Stdout) != "", nil
}

// RemoteRefExists reports whether remote has heads/<branch>, also verifying non-interactive remote access.
func (r *Runner) RemoteRefExists(ctx context.Context, dir, remote, branch string) (bool, Result, error) {
	res, err := r.Run(ctx, dir, r.NetworkTimeout, "ls-remote", "--heads", remote, branch)
	if err != nil {
		return false, res, err
	}
	return strings.TrimSpace(res.Stdout) != "", res, nil
}

// PushSetUpstream pushes branch to remote and sets upstream tracking.
func (r *Runner) PushSetUpstream(ctx context.Context, dir, remote, branch string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "push", "-u", remote, branch)
}

// CheckIgnore queries `git check-ignore --stdin -z` for relPaths and returns the ignored set.
func (r *Runner) CheckIgnore(ctx context.Context, dir string, relPaths []string) (map[string]bool, error) {
	ignored := make(map[string]bool)
	if len(relPaths) == 0 {
		return ignored, nil
	}
	runCtx, cancel := context.WithTimeout(ctx, r.LocalTimeout)
	defer cancel()

	bin := r.GitBinary
	if bin == "" {
		bin = "git"
	}
	cmd := exec.CommandContext(runCtx, bin, "check-ignore", "--stdin", "-z")
	configureCmd(cmd)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")

	var stdinBuf bytes.Buffer
	for _, p := range relPaths {
		stdinBuf.WriteString(filepath.ToSlash(p))
		stdinBuf.WriteByte(0)
	}
	cmd.Stdin = &stdinBuf

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return ignored, nil
		}
		return nil, fmt.Errorf("git check-ignore: %w (stderr: %s)", err, strings.TrimSpace(stderr.String()))
	}

	for _, rec := range strings.Split(stdout.String(), "\x00") {
		if rec != "" {
			norm := strings.TrimSuffix(filepath.ToSlash(rec), "/")
			ignored[filepath.ToSlash(rec)] = true
			ignored[norm] = true
		}
	}
	return ignored, nil
}

// ConfigGet reads a git config key in dir (or globally if dir is empty).
func (r *Runner) ConfigGet(ctx context.Context, dir, key string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "config", "--get", key)
	if err != nil {
		if res.ExitCode == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

// ConfigSetGlobal sets a global git config key (`git config --global <key> <value>`).
func (r *Runner) ConfigSetGlobal(ctx context.Context, key, value string) error {
	_, err := r.Run(ctx, "", r.LocalTimeout, "config", "--global", key, value)
	return err
}

// IsLFSInstalledLocal reports whether git-lfs hooks or local filters are configured in dir.
func (r *Runner) IsLFSInstalledLocal(ctx context.Context, dir string) bool {
	if val, err := r.ConfigGet(ctx, dir, "filter.lfs.clean"); err == nil && val != "" {
		return true
	}
	gitDir := filepath.Join(dir, ".git")
	if res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "--git-dir"); err == nil {
		raw := strings.TrimSpace(res.Stdout)
		if raw != "" {
			if filepath.IsAbs(raw) {
				gitDir = raw
			} else {
				gitDir = filepath.Join(dir, raw)
			}
		}
	}
	hook, err := os.ReadFile(filepath.Join(gitDir, "hooks", "pre-push"))
	return err == nil && strings.Contains(string(hook), "git-lfs")
}

// DiffStat returns `git diff --stat baseRef..targetRef`.
func (r *Runner) DiffStat(ctx context.Context, dir, baseRef, targetRef string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "diff", "--stat", baseRef+".."+targetRef)
	if err != nil {
		return "", err
	}
	return res.Stdout, nil
}

// DiffPatch returns `git diff baseRef..targetRef`.
func (r *Runner) DiffPatch(ctx context.Context, dir, baseRef, targetRef string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "diff", baseRef+".."+targetRef)
	if err != nil {
		return "", err
	}
	return res.Stdout, nil
}

// CheckoutTree replaces working tree files with those from ref.
func (r *Runner) CheckoutTree(ctx context.Context, dir, ref string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "checkout", ref, "--", ".")
	return err
}

// DeleteBranch deletes a local branch.
func (r *Runner) DeleteBranch(ctx context.Context, dir, branch string, force bool) error {
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err := r.Run(ctx, dir, r.LocalTimeout, "branch", flag, branch)
	return err
}

// DeleteRemoteBranch deletes a branch on remote.
func (r *Runner) DeleteRemoteBranch(ctx context.Context, dir, remote, branch string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "push", remote, "--delete", branch)
}

// BranchCommitSummary returns a one-line date + subject summary for branch.
func (r *Runner) BranchCommitSummary(ctx context.Context, dir, branch string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "log", "-1", "--format=%ci %s", branch)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

// CurrentBranch returns the checked-out branch name, or "" on detached HEAD.
func (r *Runner) CurrentBranch(ctx context.Context, dir string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil {
		if res.ExitCode == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

// InProgressOperation returns the name of an active manual git operation or lock, or "".
func (r *Runner) InProgressOperation(ctx context.Context, dir string) (string, error) {
	gitDir := filepath.Join(dir, ".git")
	if res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "--git-dir"); err == nil {
		raw := strings.TrimSpace(res.Stdout)
		if raw != "" {
			if filepath.IsAbs(raw) {
				gitDir = raw
			} else {
				gitDir = filepath.Join(dir, raw)
			}
		}
	}

	checks := []struct {
		file string
		name string
	}{
		{"MERGE_HEAD", "merge"},
		{"rebase-merge", "rebase"},
		{"rebase-apply", "rebase"},
		{"CHERRY_PICK_HEAD", "cherry-pick"},
		{"index.lock", "index.lock"},
	}
	for _, c := range checks {
		if _, err := os.Stat(filepath.Join(gitDir, c.file)); err == nil {
			return c.name, nil
		}
	}
	return "", nil
}

// StatusPaths returns all changed and untracked paths in dir.
func (r *Runner) StatusPaths(ctx context.Context, dir string) ([]StatusEntry, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "status", "--porcelain", "-z", "-uall")
	if err != nil {
		return nil, err
	}
	if res.Stdout == "" {
		return nil, nil
	}

	parts := strings.Split(res.Stdout, "\x00")
	var entries []StatusEntry
	for i := 0; i < len(parts); i++ {
		rec := parts[i]
		if len(rec) < 4 {
			continue
		}
		code := rec[:2]
		path := filepath.ToSlash(rec[3:])
		entries = append(entries, StatusEntry{Code: code, Path: path})
		// Renames and copies include a second NUL-terminated source path.
		if code[0] == 'R' || code[0] == 'C' || code[1] == 'R' || code[1] == 'C' {
			i++
		}
	}
	return entries, nil
}

// EnsureLFSLocal installs Git LFS hooks for a repository.
func (r *Runner) EnsureLFSLocal(ctx context.Context, dir string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "lfs", "install", "--local")
	return err
}

// StagePath stages a single repository-relative path.
func (r *Runner) StagePath(ctx context.Context, dir, relPath string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "add", "--", filepath.ToSlash(relPath))
	return err
}

// StageAllExcluding stages all changes while excluding files matching ignoreGlobs.
func (r *Runner) StageAllExcluding(ctx context.Context, dir string, ignoreGlobs []string) error {
	args := []string{"add", "-A", "--", "."}
	for _, g := range ignoreGlobs {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		args = append(args, ":(exclude)"+g)
	}
	_, err := r.Run(ctx, dir, r.LocalTimeout, args...)
	return err
}

// HasStagedChanges reports whether the index has staged changes ready to commit.
func (r *Runner) HasStagedChanges(ctx context.Context, dir string) (bool, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "diff", "--cached", "--quiet")
	if err == nil {
		return false, nil
	}
	if res.ExitCode == 1 {
		return true, nil
	}
	return false, err
}

// StagedFiles returns the list of staged relative paths.
func (r *Runner) StagedFiles(ctx context.Context, dir string) ([]string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "diff", "--cached", "--name-only")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, filepath.ToSlash(line))
		}
	}
	return out, nil
}

// Commit creates a git commit with the given message.
func (r *Runner) Commit(ctx context.Context, dir, msg string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "commit", "-m", msg)
	return err
}

// Fetch fetches a single branch from remote.
func (r *Runner) Fetch(ctx context.Context, dir, remote, branch string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "fetch", remote, branch)
}

// AheadBehind returns (ahead, behind) commit counts of HEAD relative to remote/branch.
func (r *Runner) AheadBehind(ctx context.Context, dir, remote, branch string) (int, int, error) {
	ref := fmt.Sprintf("%s/%s...HEAD", remote, branch)
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-list", "--left-right", "--count", ref)
	if err != nil {
		return 0, 0, err
	}
	fields := strings.Fields(res.Stdout)
	if len(fields) != 2 {
		return 0, 0, fmt.Errorf("unexpected rev-list output %q", res.Stdout)
	}
	behind, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, 0, err
	}
	ahead, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, err
	}
	return ahead, behind, nil
}

// PullRebase runs `git pull --rebase <remote> <branch>`.
func (r *Runner) PullRebase(ctx context.Context, dir, remote, branch string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "pull", "--rebase", remote, branch)
}

// RebaseAbort aborts an in-progress rebase.
func (r *Runner) RebaseAbort(ctx context.Context, dir string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "rebase", "--abort")
	return err
}

// CreateBranch creates a branch at current HEAD without switching to it.
func (r *Runner) CreateBranch(ctx context.Context, dir, name string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "branch", name, "HEAD")
	return err
}

// ResetHard resets the current branch to ref.
func (r *Runner) ResetHard(ctx context.Context, dir, ref string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "reset", "--hard", ref)
	return err
}

// Push pushes a local branch to remote.
func (r *Runner) Push(ctx context.Context, dir, remote, branch string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "push", remote, branch)
}

// LFSPull downloads Git LFS objects for the current checkout.
func (r *Runner) LFSPull(ctx context.Context, dir string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "lfs", "pull")
}

// ConflictBranches returns local branches matching sync-conflict/*.
func (r *Runner) ConflictBranches(ctx context.Context, dir string) ([]string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "branch", "--list", "--format=%(refname:short)", "sync-conflict/*")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out, nil
}

// IsNetworkError classifies common transient network/offline stderr messages.
func IsNetworkError(stderr string) bool {
	s := strings.ToLower(stderr)
	patterns := []string{
		"could not resolve host",
		"failed to connect",
		"connection timed out",
		"connection reset",
		"network is unreachable",
		"temporary failure in name resolution",
		"operation timed out",
		"couldn't connect to server",
		"connection refused",
		"no route to host",
		"name or service not known",
		"kex_exchange_identification",
		"ssh: connect to host",
		"unable to access",
		"ssl certificate",
		"ssl_error",
		"gnutls",
		"tls handshake",
		"could not resolve proxy",
		"failed to connect to proxy",
		"proxy connect",
		"http 502",
		"http 503",
		"http 504",
		"returned error: 502",
		"returned error: 503",
		"returned error: 504",
		"bad gateway",
		"service unavailable",
		"gateway timeout",
		"broken pipe",
		"unexpected disconnect",
	}
	for _, p := range patterns {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}
