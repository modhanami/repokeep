package gitexec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/modhanami/repokeep/internal/config"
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
	return r.runWithEnv(ctx, dir, timeout, nil, nil, args...)
}

func (r *Runner) runWithEnv(ctx context.Context, dir string, timeout time.Duration, extraEnv []string, stdinData []byte, args ...string) (Result, error) {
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
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if len(extraEnv) > 0 {
		env = append(env, extraEnv...)
	}
	cmd.Env = env
	if len(stdinData) > 0 {
		cmd.Stdin = bytes.NewReader(stdinData)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	res := Result{
		Stdout: stdout.String(),
		Stderr: redactURLCredentials(stderr.String()),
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
	safeArgs := make([]string, len(args))
	for i, a := range args {
		safeArgs[i] = redactURLCredentials(a)
	}
	return res, fmt.Errorf("git %s: %w (stderr: %s)", strings.Join(safeArgs, " "), err, strings.TrimSpace(res.Stderr))
}

func redactURLCredentials(s string) string {
	// Redact scheme://user[:pass]@host without disturbing normal ssh user@host if no scheme,
	// and also redact embedded URLs inside git error lines.
	var b strings.Builder
	rest := s
	for {
		idx := strings.Index(rest, "://")
		if idx == -1 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:idx+3])
		afterScheme := rest[idx+3:]
		end := strings.IndexAny(afterScheme, " \t\r\n\"'<>")
		var urlBody string
		if end == -1 {
			urlBody = afterScheme
			rest = ""
		} else {
			urlBody = afterScheme[:end]
			rest = afterScheme[end:]
		}
		slash := strings.IndexByte(urlBody, '/')
		authority := urlBody
		tail := ""
		if slash != -1 {
			authority = urlBody[:slash]
			tail = urlBody[slash:]
		}
		if at := strings.LastIndexByte(authority, '@'); at != -1 {
			b.WriteString("<redacted>@")
			b.WriteString(authority[at+1:])
			b.WriteString(tail)
		} else {
			b.WriteString(urlBody)
		}
		if rest == "" {
			break
		}
	}
	return b.String()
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
	args := []string{"config", "--get", key}
	if strings.TrimSpace(dir) == "" {
		args = []string{"config", "--global", "--get", key}
	}
	res, err := r.Run(ctx, dir, r.LocalTimeout, args...)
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

// CheckoutTree replaces index and working tree files with those from ref,
// including removing files deleted on ref, without moving HEAD.
func (r *Runner) CheckoutTree(ctx context.Context, dir, ref string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "read-tree", "-m", "-u", "HEAD", ref)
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

// DeleteLocalBranchIfMatch atomically deletes refs/heads/<branch> only if it still points at expectedSHA
// and is not currently checked out in any worktree.
func (r *Runner) DeleteLocalBranchIfMatch(ctx context.Context, dir, branch, expectedSHA string) error {
	s := strings.TrimSpace(expectedSHA)
	if !isValidHexSHA(s) || strings.Trim(s, "0") == "" {
		return fmt.Errorf("invalid expected OID %q for atomic delete of %q", expectedSHA, branch)
	}
	wtRes, err := r.Run(ctx, dir, r.LocalTimeout, "worktree", "list", "--porcelain")
	if err != nil {
		return fmt.Errorf("inspect worktrees before deleting %s: %w", branch, err)
	}
	wantLine := "branch refs/heads/" + branch
	for _, line := range strings.Split(wtRes.Stdout, "\n") {
		if strings.TrimRight(line, "\r") == wantLine {
			return fmt.Errorf("branch %q is checked out in a worktree", branch)
		}
	}
	_, err = r.Run(ctx, dir, r.LocalTimeout, "update-ref", "--no-deref", "-d", "refs/heads/"+branch, s)
	return err
}

// DeleteRemoteBranch deletes a branch on remote.
func (r *Runner) DeleteRemoteBranch(ctx context.Context, dir, remote, branch string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "push", remote, "--delete", branch)
}

// DeleteRemoteBranchIfMatchAtURL deletes refs/heads/<branch> at pushURL only if it still points at expectedSHA.
func (r *Runner) DeleteRemoteBranchIfMatchAtURL(ctx context.Context, dir, pushURL, branch, expectedSHA, receivePack string) (Result, error) {
	lease := fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", branch, expectedSHA)
	args := []string{"push", lease}
	if rp := strings.TrimSpace(receivePack); rp != "" {
		args = append(args, "--receive-pack="+rp)
	}
	args = append(args, pushURL, ":refs/heads/"+branch)
	return r.Run(ctx, dir, r.NetworkTimeout, args...)
}

// DeleteRemoteBranchIfAbsentAtURL probes genuine absence on pushURL using an empty expected lease.
// It succeeds (or reports remote ref does not exist) only when the server confirms the ref is absent,
// rejecting hidden refs and existing refs cleanly.
func (r *Runner) DeleteRemoteBranchIfAbsentAtURL(ctx context.Context, dir, pushURL, branch, receivePack string) (Result, error) {
	lease := fmt.Sprintf("--force-with-lease=refs/heads/%s:", branch)
	args := []string{"push", lease}
	if rp := strings.TrimSpace(receivePack); rp != "" {
		args = append(args, "--receive-pack="+rp)
	}
	args = append(args, pushURL, ":refs/heads/"+branch)
	return r.Run(ctx, dir, r.NetworkTimeout, args...)
}

// PushRefToURL pushes refSpec directly to pushURL.
func (r *Runner) PushRefToURL(ctx context.Context, dir, pushURL, refSpec, receivePack string) (Result, error) {
	args := []string{"push"}
	if rp := strings.TrimSpace(receivePack); rp != "" {
		args = append(args, "--receive-pack="+rp)
	}
	args = append(args, pushURL, refSpec)
	return r.Run(ctx, dir, r.NetworkTimeout, args...)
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

// GitDir returns the absolute path to the repository's per-worktree git directory.
func (r *Runner) GitDir(ctx context.Context, dir string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "--git-dir")
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(res.Stdout)
	if raw == "" {
		return filepath.Abs(filepath.Join(dir, ".git"))
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(dir, raw)
	}
	return filepath.Abs(raw)
}

// GitCommonDir returns the absolute path to the shared git directory (same as GitDir for main worktrees).
func (r *Runner) GitCommonDir(ctx context.Context, dir string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "--git-common-dir")
	if err != nil {
		return r.GitDir(ctx, dir)
	}
	raw := strings.TrimSpace(res.Stdout)
	if raw == "" {
		return r.GitDir(ctx, dir)
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(dir, raw)
	}
	return filepath.Abs(raw)
}

// InProgressOperation returns the name of an active manual git operation or lock, or "".
func (r *Runner) InProgressOperation(ctx context.Context, dir string) (string, error) {
	gitDir, err := r.GitDir(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("resolve git dir for %s: %w", dir, err)
	}

	checks := []struct {
		file string
		name string
	}{
		{"MERGE_HEAD", "merge"},
		{"rebase-merge", "rebase"},
		{"rebase-apply", "rebase"},
		{"CHERRY_PICK_HEAD", "cherry-pick"},
		{"REVERT_HEAD", "revert"},
		{"sequencer", "sequencer"},
		{"index.lock", "index.lock"},
	}
	for _, c := range checks {
		if _, err := os.Stat(filepath.Join(gitDir, c.file)); err == nil {
			return c.name, nil
		}
	}
	return "", nil
}

// StatusPaths returns all changed and untracked paths in dir without writing optional index locks.
func (r *Runner) StatusPaths(ctx context.Context, dir string) ([]StatusEntry, error) {
	res, err := r.runWithEnv(ctx, dir, r.LocalTimeout, []string{"GIT_OPTIONAL_LOCKS=0"}, nil, "status", "--porcelain", "-z", "-uall")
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

// StageAllExcluding stages all changes while excluding files matching ignoreGlobs
// and exact literalExcludes paths (which are never whitespace-trimmed).
// Any already-staged index entries matching the exclusions are unstaged without
// touching the working tree so excluded/oversized files cannot be committed accidentally.
func (r *Runner) StageAllExcluding(ctx context.Context, dir string, ignoreGlobs []string, literalExcludes []string) error {
	args := []string{"add", "-A", "--", "."}
	for _, raw := range ignoreGlobs {
		g := config.NormalizeIgnoreGlob(raw)
		if g == "" {
			continue
		}
		if strings.Contains(g, "/") {
			args = append(args, ":(top,exclude,glob)"+g)
		} else {
			args = append(args, ":(top,exclude,glob)**/"+g)
		}
	}
	literalSet := make(map[string]struct{}, len(literalExcludes))
	for _, raw := range literalExcludes {
		if raw == "" {
			continue
		}
		norm := strings.TrimPrefix(filepath.ToSlash(raw), "./")
		if norm == "" {
			continue
		}
		literalSet[norm] = struct{}{}
		args = append(args, ":(top,exclude,literal)"+norm)
	}
	if _, err := r.Run(ctx, dir, r.LocalTimeout, args...); err != nil {
		return err
	}

	if len(ignoreGlobs) == 0 && len(literalSet) == 0 {
		return nil
	}
	staged, err := r.stagedFilesNoRenames(ctx, dir)
	if err != nil {
		return err
	}
	var toUnstage []string
	for _, p := range staged {
		norm := strings.TrimPrefix(filepath.ToSlash(p), "./")
		if _, isLit := literalSet[norm]; isLit || config.MatchesAnyIgnoreGlob(norm, ignoreGlobs) {
			toUnstage = append(toUnstage, ":(top,literal)"+norm)
		}
	}
	if len(toUnstage) == 0 {
		return nil
	}
	hasCommits, err := r.HasCommits(ctx, dir)
	if err != nil {
		return err
	}
	if hasCommits {
		unstageArgs := append([]string{"reset", "-q", "HEAD", "--"}, toUnstage...)
		_, err = r.Run(ctx, dir, r.LocalTimeout, unstageArgs...)
		return err
	}
	rmArgs := append([]string{"rm", "-q", "--cached", "--"}, toUnstage...)
	_, err = r.Run(ctx, dir, r.LocalTimeout, rmArgs...)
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

// StagedFiles returns the list of staged relative paths (preserving exact filenames).
func (r *Runner) StagedFiles(ctx context.Context, dir string) ([]string, error) {
	return r.stagedFilesWithArgs(ctx, dir, "diff", "--cached", "--name-only", "-z")
}

func (r *Runner) stagedFilesNoRenames(ctx context.Context, dir string) ([]string, error) {
	return r.stagedFilesWithArgs(ctx, dir, "diff", "--cached", "--name-only", "--no-renames", "-z")
}

func (r *Runner) stagedFilesWithArgs(ctx context.Context, dir string, args ...string) ([]string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, args...)
	if err != nil {
		return nil, err
	}
	if res.Stdout == "" {
		return nil, nil
	}
	var out []string
	for _, entry := range strings.Split(res.Stdout, "\x00") {
		if entry != "" {
			out = append(out, filepath.ToSlash(entry))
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

// FetchToRef fetches remote/branch into both destRef (for this invocation) and the remote tracking ref.
func (r *Runner) FetchToRef(ctx context.Context, dir, remote, branch, destRef string) (Result, error) {
	refSpec1 := fmt.Sprintf("+refs/heads/%s:%s", branch, destRef)
	refSpec2 := fmt.Sprintf("+refs/heads/%s:refs/remotes/%s/%s", branch, remote, branch)
	return r.Run(ctx, dir, r.NetworkTimeout, "fetch", remote, refSpec1, refSpec2)
}

// FetchRefFromURL fetches srcRef directly from remoteURL into destRef without mutating FETCH_HEAD or tags.
func (r *Runner) FetchRefFromURL(ctx context.Context, dir, remoteURL, srcRef, destRef, uploadPack string) (Result, error) {
	args := []string{"fetch", "--no-tags", "--no-write-fetch-head"}
	if up := strings.TrimSpace(uploadPack); up != "" {
		args = append(args, "--upload-pack="+up)
	}
	args = append(args, remoteURL, "+"+srcRef+":"+destRef)
	return r.Run(ctx, dir, r.NetworkTimeout, args...)
}

// HasCommit reports whether sha exists locally as a commit object.
func (r *Runner) HasCommit(ctx context.Context, dir, sha string) (bool, error) {
	if strings.TrimSpace(sha) == "" {
		return false, nil
	}
	res, err := r.Run(ctx, dir, r.LocalTimeout, "cat-file", "-e", sha+"^{commit}")
	if err == nil {
		return true, nil
	}
	if ctx.Err() == nil && (res.ExitCode == 1 || res.ExitCode == 128) {
		return false, nil
	}
	return false, err
}

// DeleteRef deletes a local git ref if present.
func (r *Runner) DeleteRef(ctx context.Context, dir, ref string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "update-ref", "-d", ref)
	return err
}

// AheadBehindRev returns (ahead, behind) commit counts of HEAD relative to targetRev.
func (r *Runner) AheadBehindRev(ctx context.Context, dir, targetRev string) (int, int, error) {
	return r.revListLeftRight(ctx, dir, targetRev+"...HEAD")
}

// MergeFastForward fast-forwards the current branch to targetRev without invoking rebase.
func (r *Runner) MergeFastForward(ctx context.Context, dir, targetRev string) (Result, error) {
	return r.Run(ctx, dir, r.LocalTimeout, "merge", "--ff-only", targetRev)
}

// MergeBase returns the common ancestor commit of revA and revB if one exists.
func (r *Runner) MergeBase(ctx context.Context, dir, revA, revB string) (string, bool, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "merge-base", revA, revB)
	if err == nil {
		return strings.TrimSpace(res.Stdout), true, nil
	}
	if res.ExitCode == 1 {
		return "", false, nil
	}
	return "", false, err
}

// MergeBaseForkPoint resolves the fork point between trackingRef's reflog and headRef.
func (r *Runner) MergeBaseForkPoint(ctx context.Context, dir, trackingRef, headRef string) (string, bool, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "merge-base", "--fork-point", trackingRef, headRef)
	if err == nil {
		return strings.TrimSpace(res.Stdout), true, nil
	}
	if res.ExitCode == 1 {
		return "", false, nil
	}
	return "", false, err
}

// HasCommitWithTree reports whether tipRef's commit history contains any commit whose tree matches expectedTreeSHA.
func (r *Runner) HasCommitWithTree(ctx context.Context, dir, tipRef, expectedTreeSHA string) (bool, error) {
	want := strings.TrimSpace(expectedTreeSHA)
	if want == "" {
		return false, nil
	}
	res, err := r.Run(ctx, dir, r.LocalTimeout, "log", "--format=%T", tipRef)
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if strings.TrimSpace(line) == want {
			return true, nil
		}
	}
	return false, nil
}

// CherryEntry represents one commit reported by git cherry ("+" unapplied, "-" integrated).
type CherryEntry struct {
	Symbol string
	SHA    string
}

// Cherry runs `git cherry <upstream> <head> [limit]` to detect patches already applied upstream.
func (r *Runner) Cherry(ctx context.Context, dir, upstream, head, limit string) ([]CherryEntry, error) {
	args := []string{"cherry", upstream, head}
	if strings.TrimSpace(limit) != "" {
		args = append(args, limit)
	}
	res, err := r.Run(ctx, dir, r.LocalTimeout, args...)
	if err != nil {
		return nil, err
	}
	var out []CherryEntry
	for _, line := range strings.Split(res.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && (fields[0] == "+" || fields[0] == "-") {
			out = append(out, CherryEntry{Symbol: fields[0], SHA: fields[1]})
		}
	}
	return out, nil
}

func (r *Runner) patchIDsFromDiff(ctx context.Context, dir string, diffBytes []byte) ([]string, error) {
	if len(bytes.TrimSpace(diffBytes)) == 0 {
		return nil, nil
	}
	pidRes, err := r.runWithEnv(ctx, dir, r.LocalTimeout, nil, diffBytes, "patch-id", "--stable")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range strings.Split(pidRes.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 {
			ids = append(ids, fields[0])
		}
	}
	return ids, nil
}

// CommitParents returns the parent commit OIDs of sha (empty for root commits, >1 for merges).
func (r *Runner) CommitParents(ctx context.Context, dir, sha string) ([]string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-list", "--parents", "-n", "1", sha)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(res.Stdout)
	if len(fields) <= 1 {
		return nil, nil
	}
	return fields[1:], nil
}

// CommitPatchID returns the stable patch-id of commitSHA (or its inverse patch via swapped operands when reverse is true).
func (r *Runner) CommitPatchID(ctx context.Context, dir, commitSHA string, reverse bool) (string, error) {
	args := []string{"diff", "--binary"}
	if reverse {
		args = append(args, commitSHA, commitSHA+"^")
	} else {
		args = append(args, commitSHA+"^", commitSHA)
	}
	diffRes, err := r.Run(ctx, dir, r.LocalTimeout, args...)
	if err != nil {
		return "", err
	}
	ids, err := r.patchIDsFromDiff(ctx, dir, []byte(diffRes.Stdout))
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// UpstreamPatchIDs returns stable patch-ids in chronological order for non-merge commits in baseRev..tipRev.
func (r *Runner) UpstreamPatchIDs(ctx context.Context, dir, baseRev, tipRev string) ([]string, error) {
	revRange := tipRev
	if strings.TrimSpace(baseRev) != "" {
		revRange = baseRev + ".." + tipRev
	}
	logRes, err := r.Run(ctx, dir, r.LocalTimeout, "log", "-p", "--binary", "--reverse", "--no-merges", revRange)
	if err != nil {
		return nil, err
	}
	return r.patchIDsFromDiff(ctx, dir, []byte(logRes.Stdout))
}

// CommitTouchedPaths returns the list of file paths modified by non-root commitSHA.
func (r *Runner) CommitTouchedPaths(ctx context.Context, dir, commitSHA string) ([]string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "diff-tree", "--no-commit-id", "--name-only", "-r", "-z", commitSHA+"^", commitSHA)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(res.Stdout, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// DiffChangedPaths returns the set of repository-relative paths whose content or mode differs between revA and revB.
func (r *Runner) DiffChangedPaths(ctx context.Context, dir, revA, revB string) (map[string]bool, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "diff", "--no-renames", "--name-only", "-z", revA, revB)
	if err != nil {
		return nil, err
	}
	changed := make(map[string]bool)
	for _, p := range strings.Split(res.Stdout, "\x00") {
		if p != "" {
			changed[p] = true
		}
	}
	return changed, nil
}

// BlobAtRev retrieves the raw object bytes and mode of path at rev using a literal root-relative pathspec.
func (r *Runner) BlobAtRev(ctx context.Context, dir, rev, path string) ([]byte, string, bool, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "ls-tree", "-z", rev, "--", ":(top,literal)"+path)
	if err != nil {
		return nil, "", false, err
	}
	if res.Stdout == "" {
		return nil, "", false, nil
	}
	first := strings.SplitN(res.Stdout, "\x00", 2)[0]
	tab := strings.IndexByte(first, '\t')
	if tab == -1 {
		return nil, "", false, fmt.Errorf("unexpected ls-tree output for %s at %s: %q", path, rev, res.Stdout)
	}
	meta := strings.Fields(first[:tab])
	if len(meta) < 3 {
		return nil, "", false, fmt.Errorf("unexpected ls-tree metadata for %s at %s: %q", path, rev, res.Stdout)
	}
	mode, objType, oid := meta[0], meta[1], meta[2]
	if objType != "blob" {
		return nil, mode, true, nil
	}
	catRes, err := r.Run(ctx, dir, r.LocalTimeout, "cat-file", "blob", oid)
	if err != nil {
		return nil, "", false, err
	}
	return []byte(catRes.Stdout), mode, true, nil
}

// MergeFile runs a pure content 3-way merge using `git merge-file -p [--ours]` without touching index or worktree.
func (r *Runner) MergeFile(ctx context.Context, dir string, ours, base, theirs []byte, favorOurs bool) (merged []byte, clean bool, retErr error) {
	tmpDir, err := os.MkdirTemp("", "repokeep-mf-*")
	if err != nil {
		return nil, false, fmt.Errorf("create merge-file temp dir: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(tmpDir); rmErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("remove merge-file temp dir: %w", rmErr))
		}
	}()

	oursPath := filepath.Join(tmpDir, "ours")
	basePath := filepath.Join(tmpDir, "base")
	theirsPath := filepath.Join(tmpDir, "theirs")
	for _, f := range []struct {
		p string
		b []byte
	}{
		{oursPath, ours},
		{basePath, base},
		{theirsPath, theirs},
	} {
		if err := os.WriteFile(f.p, f.b, 0o600); err != nil {
			return nil, false, fmt.Errorf("write merge-file input: %w", err)
		}
	}
	args := []string{"merge-file", "-p"}
	if favorOurs {
		args = append(args, "--ours")
	}
	args = append(args, oursPath, basePath, theirsPath)
	res, err := r.Run(ctx, dir, r.LocalTimeout, args...)
	if err == nil {
		return []byte(res.Stdout), true, nil
	}
	if res.ExitCode >= 1 && res.ExitCode < 128 {
		return []byte(res.Stdout), false, nil
	}
	return nil, false, err
}

func isValidHexSHA(s string) bool {
	if len(s) < 7 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// RebaseOnto replays commits after upstreamRev onto ontoRev without fetching.
func (r *Runner) RebaseOnto(ctx context.Context, dir, ontoRev, upstreamRev string) (Result, error) {
	return r.Run(ctx, dir, r.LocalTimeout, "rebase", "--onto", ontoRev, upstreamRev)
}

// RebaseOntoDropping runs native interactive rebase --onto while turning confirmed integrated dropSHAs into drop lines.
func (r *Runner) RebaseOntoDropping(ctx context.Context, dir, ontoRev, upstreamRev string, dropSHAs []string) (res Result, retErr error) {
	if len(dropSHAs) == 0 {
		return r.RebaseOnto(ctx, dir, ontoRev, upstreamRev)
	}
	var normalized []string
	for _, raw := range dropSHAs {
		s := strings.ToLower(strings.TrimSpace(raw))
		if !isValidHexSHA(s) {
			return Result{}, fmt.Errorf("invalid commit SHA %q for rebase drop", raw)
		}
		normalized = append(normalized, s)
	}
	seqFile, err := os.CreateTemp("", "repokeep-seq-*.sh")
	if err != nil {
		return Result{}, fmt.Errorf("create rebase sequence script: %w", err)
	}
	seqPath := seqFile.Name()
	defer func() {
		if rmErr := os.Remove(seqPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("remove rebase sequence script: %w", rmErr))
		}
	}()

	dropList := strings.Join(normalized, " ")
	script := "#!/bin/sh\n" +
		"f=\"$1\"\n" +
		"tmp=\"${f}.tmp\"\n" +
		": > \"$tmp\" || exit 1\n" +
		"while IFS= read -r line || [ -n \"$line\" ]; do\n" +
		"  drop=0\n" +
		"  rest=\"\"\n" +
		"  case \"$line\" in\n" +
		"    \"pick \"*)\n" +
		"      rest=\"${line#pick }\"\n" +
		"      ;;\n" +
		"    \"p \"*)\n" +
		"      rest=\"${line#p }\"\n" +
		"      ;;\n" +
		"  esac\n" +
		"  if [ -n \"$rest\" ]; then\n" +
		"    set -- $line\n" +
		"    sha=$(printf '%s' \"$2\" | tr '[:upper:]' '[:lower:]')\n" +
		"    if [ \"${#sha}\" -ge 7 ]; then\n" +
		"      for full in " + dropList + "; do\n" +
		"        case \"$full\" in\n" +
		"          \"$sha\"*) drop=1; break ;;\n" +
		"        esac\n" +
		"      done\n" +
		"    fi\n" +
		"  fi\n" +
		"  if [ \"$drop\" -eq 1 ]; then\n" +
		"    printf 'drop %s\\n' \"$rest\" >> \"$tmp\" || exit 1\n" +
		"  else\n" +
		"    printf '%s\\n' \"$line\" >> \"$tmp\" || exit 1\n" +
		"  fi\n" +
		"done < \"$f\"\n" +
		"mv \"$tmp\" \"$f\"\n"
	if _, err := seqFile.WriteString(script); err != nil {
		_ = seqFile.Close()
		return Result{}, fmt.Errorf("write rebase sequence script: %w", err)
	}
	if err := seqFile.Close(); err != nil {
		return Result{}, fmt.Errorf("close rebase sequence script: %w", err)
	}
	escapedPath := strings.ReplaceAll(filepath.ToSlash(seqPath), "'", `'\''`)
	editorCmd := fmt.Sprintf("sh '%s'", escapedPath)
	return r.Run(ctx, dir, r.LocalTimeout,
		"-c", "rebase.abbreviateCommands=false",
		"-c", "core.abbrev=40",
		"-c", "sequence.editor="+editorCmd,
		"rebase", "-i", "--onto", ontoRev, upstreamRev)
}

// Rebase runs `git rebase <upstream>` locally without fetching.
func (r *Runner) Rebase(ctx context.Context, dir, upstream string) (Result, error) {
	return r.Run(ctx, dir, r.LocalTimeout, "rebase", upstream)
}

// InitUnbornBranch creates branch at targetRev only if refs/heads/<branch> does not yet exist.
func (r *Runner) InitUnbornBranch(ctx context.Context, dir, branch, targetRev string) (Result, error) {
	exists, err := r.LocalBranchExists(ctx, dir, branch)
	if err != nil {
		return Result{}, err
	}
	if exists {
		return Result{}, fmt.Errorf("branch %q already exists", branch)
	}
	return r.Run(ctx, dir, r.LocalTimeout, "checkout", "-b", branch, targetRev)
}

// PullRebase runs `git pull --rebase <remote> <branch>`.
func (r *Runner) PullRebase(ctx context.Context, dir, remote, branch string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "pull", "--rebase", remote, branch)
}

// PullFastForward runs `git pull --ff-only <remote> <branch>`.
func (r *Runner) PullFastForward(ctx context.Context, dir, remote, branch string) (Result, error) {
	return r.Run(ctx, dir, r.NetworkTimeout, "pull", "--ff-only", remote, branch)
}

// RebaseAbort aborts an in-progress rebase.
func (r *Runner) RebaseAbort(ctx context.Context, dir string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "rebase", "--abort")
	return err
}

// RevParse resolves rev via `git rev-parse --verify`.
func (r *Runner) RevParse(ctx context.Context, dir, rev string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "--verify", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

// RevParseHead returns the full commit hash of HEAD.
func (r *Runner) RevParseHead(ctx context.Context, dir string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

// RemoteURL returns the configured URL for remote via `git remote get-url`.
func (r *Runner) RemoteURL(ctx context.Context, dir, remote string) (string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "remote", "get-url", remote)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

// RemotePushURLs returns all effective push URLs for remote.
func (r *Runner) RemotePushURLs(ctx context.Context, dir, remote string) ([]string, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "remote", "get-url", "--push", "--all", remote)
	if err != nil {
		return nil, err
	}
	var urls []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		u := strings.TrimSpace(line)
		if u != "" {
			urls = append(urls, u)
		}
	}
	return urls, nil
}

// splitSCPAuthority splits Git SCP-style remotes ([user@]host:path) into authority and path.
// It follows Git's rule: a leading slash/dot/tilde or path separator before the host colon indicates a local path.
func splitSCPAuthority(raw string) (string, string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "://") {
		return "", "", false
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, `\`) || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") {
		return "", "", false
	}
	if len(s) >= 2 && s[1] == ':' && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) {
		return "", "", false
	}
	bracketStart := strings.IndexByte(s, '[')
	if bracketStart != -1 && !strings.ContainsAny(s[:bracketStart], `/\:`) {
		if bracketEndRel := strings.IndexByte(s[bracketStart:], ']'); bracketEndRel > 0 {
			closeIdx := bracketStart + bracketEndRel
			if closeIdx+1 < len(s) && s[closeIdx+1] == ':' && closeIdx+2 < len(s) {
				return s[:closeIdx+1], s[closeIdx+2:], true
			}
		}
		return "", "", false
	}
	colon := strings.IndexByte(s, ':')
	if colon <= 0 || colon+1 >= len(s) || strings.ContainsAny(s[:colon], `/\`) {
		return "", "", false
	}
	return s[:colon], s[colon+1:], true
}

// IsSCPStyleRemote reports whether raw uses Git's SCP-style remote syntax ([user@]host:path).
func IsSCPStyleRemote(raw string) bool {
	_, _, ok := splitSCPAuthority(raw)
	return ok
}

func isSCPStyleRemote(raw string) bool {
	return IsSCPStyleRemote(raw)
}

// IsSSHRemoteURL reports whether rawURL uses an SSH scheme or SCP-style remote syntax.
func IsSSHRemoteURL(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return false
		}
		return strings.EqualFold(parsed.Scheme, "ssh") || strings.EqualFold(parsed.Scheme, "git+ssh")
	}
	return isSCPStyleRemote(trimmed)
}

// IsHTTPOrHTTPSRemoteURL reports whether rawURL uses an http or https URL scheme.
func IsHTTPOrHTTPSRemoteURL(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if !strings.Contains(trimmed, "://") {
		return false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	return strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https")
}

// IsUnambiguousLocalRemote reports whether rawURL identifies an unambiguous local filesystem repository
// whose normalized identity matches across legacy v1 and current v2 normalizations.
func IsUnambiguousLocalRemote(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return false
	}
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		return err == nil && strings.EqualFold(parsed.Scheme, "file") && parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == ""
	}
	if !filepath.IsAbs(trimmed) || isSCPStyleRemote(trimmed) {
		return false
	}
	isWinDrive := len(trimmed) >= 2 && trimmed[1] == ':' && ((trimmed[0] >= 'a' && trimmed[0] <= 'z') || (trimmed[0] >= 'A' && trimmed[0] <= 'Z'))
	if !isWinDrive {
		if at := strings.IndexByte(trimmed, '@'); at != -1 && strings.IndexByte(trimmed[:at], ':') != -1 {
			return false
		}
	}
	return true
}

func normalizeDestinationURL(rawURL string, keepSSHUser bool) string {
	sanitized := strings.TrimSpace(rawURL)
	if strings.Contains(sanitized, "://") {
		if parsed, err := url.Parse(sanitized); err == nil && parsed.Scheme != "" {
			isSSH := strings.EqualFold(parsed.Scheme, "ssh") || strings.EqualFold(parsed.Scheme, "git+ssh")
			if keepSSHUser && isSSH {
				if parsed.User != nil {
					if u := parsed.User.Username(); u != "" {
						parsed.User = url.User(u)
					} else {
						parsed.User = nil
					}
				}
			} else {
				parsed.User = nil
			}
			parsed.RawQuery = ""
			parsed.Fragment = ""
			sanitized = parsed.String()
		}
		parsed, err := url.Parse(sanitized)
		hasPwd := parsed != nil && parsed.User != nil && func() bool { _, has := parsed.User.Password(); return has }()
		isSSH := parsed != nil && (strings.EqualFold(parsed.Scheme, "ssh") || strings.EqualFold(parsed.Scheme, "git+ssh"))
		if err != nil || hasPwd || !(keepSSHUser && isSSH) {
			sanitized = redactURLCredentials(sanitized)
		}
		return sanitized
	}
	// Preserve colons and '@' in SCP-style host/path forms and local filesystem paths verbatim.
	return sanitized
}

// RemoteDestinationID returns a versioned credential-free SHA-256 identifier for a Git remote URL.
// It strips HTTP/HTTPS userinfo/query/fragment and SSH passwords while keeping SSH usernames.
func RemoteDestinationID(rawURL string) string {
	sanitized := normalizeDestinationURL(rawURL, true)
	sum := sha256.Sum256([]byte(sanitized))
	return "v3:sha256:" + hex.EncodeToString(sum[:])
}

// RemoteDestinationIDLegacyV2 returns the Round 6 v2 destination identifier for non-SCP remotes.
func RemoteDestinationIDLegacyV2(rawURL string) string {
	sanitized := normalizeDestinationURL(rawURL, true)
	sum := sha256.Sum256([]byte(sanitized))
	return "v2:sha256:" + hex.EncodeToString(sum[:])
}

// RemoteDestinationIDLegacyV1 returns the unversioned Round 4 userless destination identifier.
func RemoteDestinationIDLegacyV1(rawURL string) string {
	sanitized := normalizeDestinationURL(rawURL, false)
	sum := sha256.Sum256([]byte(sanitized))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// RemoteBranchExistsAtURL queries a specific remote URL without modifying local refs.
func (r *Runner) RemoteBranchExistsAtURL(ctx context.Context, dir, remoteURL, branch, uploadPack string) (bool, string, Result, error) {
	args := []string{"ls-remote", "--heads"}
	if up := strings.TrimSpace(uploadPack); up != "" {
		args = append(args, "--upload-pack="+up)
	}
	args = append(args, remoteURL, "refs/heads/"+branch)
	res, err := r.Run(ctx, dir, r.NetworkTimeout, args...)
	if err != nil {
		return false, "", res, err
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "refs/heads/"+branch {
			return true, fields[0], res, nil
		}
	}
	return false, "", res, nil
}

// IsAncestor reports whether ancestor is an ancestor of descendant.
func (r *Runner) IsAncestor(ctx context.Context, dir, ancestor, descendant string) (bool, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if res.ExitCode == 1 {
		return false, nil
	}
	return false, err
}

// CreateBranch creates a branch at current HEAD without switching to it.
func (r *Runner) CreateBranch(ctx context.Context, dir, name string) error {
	return r.CreateBranchAt(ctx, dir, name, "HEAD")
}

// CreateBranchAt creates a branch at startPoint without switching to it.
func (r *Runner) CreateBranchAt(ctx context.Context, dir, name, startPoint string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "branch", name, startPoint)
	return err
}

// RefExists reports whether the exact full ref name exists locally.
func (r *Runner) RefExists(ctx context.Context, dir, ref string) (bool, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "show-ref", "--verify", "--quiet", ref)
	if err == nil {
		return true, nil
	}
	if res.ExitCode == 1 {
		return false, nil
	}
	return false, err
}

// LocalBranchExists reports whether refs/heads/<branch> exists locally.
func (r *Runner) LocalBranchExists(ctx context.Context, dir, branch string) (bool, error) {
	return r.RefExists(ctx, dir, "refs/heads/"+branch)
}

// RemoteBranchExists queries the remote without modifying local refs.
func (r *Runner) RemoteBranchExists(ctx context.Context, dir, remote, branch string) (bool, string, Result, error) {
	res, err := r.Run(ctx, dir, r.NetworkTimeout, "ls-remote", "--heads", remote, "refs/heads/"+branch)
	if err != nil {
		return false, "", res, err
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "refs/heads/"+branch {
			return true, fields[0], res, nil
		}
	}
	return false, "", res, nil
}

// CheckAttr runs `git check-attr --stdin -z <attr>` for relPaths and returns path -> value.
func (r *Runner) CheckAttr(ctx context.Context, dir, attr string, relPaths []string) (map[string]string, error) {
	out := make(map[string]string, len(relPaths))
	if len(relPaths) == 0 {
		return out, nil
	}
	var stdin bytes.Buffer
	for _, p := range relPaths {
		norm := strings.TrimPrefix(filepath.ToSlash(p), "./")
		if norm == "" {
			continue
		}
		stdin.WriteString(norm)
		stdin.WriteByte(0)
	}
	if stdin.Len() == 0 {
		return out, nil
	}
	res, err := r.runWithEnv(ctx, dir, r.LocalTimeout, []string{"GIT_OPTIONAL_LOCKS=0"}, stdin.Bytes(), "check-attr", "--stdin", "-z", attr)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(res.Stdout, "\x00")
	for i := 0; i+2 < len(parts); i += 3 {
		p := filepath.ToSlash(parts[i])
		val := parts[i+2]
		out[p] = val
	}
	return out, nil
}

// InspectRemoteAheadBehind computes (ahead, behind) relative to remote/branch without
// mutating local refs, FETCH_HEAD, index, or object store (safe for dry-run).
func (r *Runner) InspectRemoteAheadBehind(ctx context.Context, dir, remote, branch string, hasCommits bool) (ahead int, behind int, remoteExists bool, res Result, retErr error) {
	exists, remoteSHA, res, err := r.RemoteBranchExists(ctx, dir, remote, branch)
	if err != nil {
		return 0, 0, false, res, err
	}
	if !exists {
		return 0, 0, false, res, nil
	}

	var localHead string
	if hasCommits {
		localHead, err = r.RevParseHead(ctx, dir)
		if err != nil {
			return 0, 0, true, res, err
		}
		if localHead == remoteSHA {
			return 0, 0, true, res, nil
		}
	}

	// Fast path: remote commit already exists in local object database.
	if _, err := r.Run(ctx, dir, r.LocalTimeout, "cat-file", "-e", remoteSHA+"^{commit}"); err == nil {
		if !hasCommits {
			cntRes, err := r.Run(ctx, dir, r.LocalTimeout, "rev-list", "--count", remoteSHA)
			if err != nil {
				return 0, 0, true, cntRes, err
			}
			b, err := strconv.Atoi(strings.TrimSpace(cntRes.Stdout))
			return 0, b, true, cntRes, err
		}
		a, b, err := r.revListLeftRight(ctx, dir, remoteSHA+"...HEAD")
		return a, b, true, res, err
	}

	// Isolated fetch into a temporary bare repository using alternates to read local objects.
	commonDir, err := r.GitCommonDir(ctx, dir)
	if err != nil {
		return 0, 0, true, res, err
	}
	urlRes, err := r.Run(ctx, dir, r.LocalTimeout, "remote", "get-url", remote)
	if err != nil {
		return 0, 0, true, urlRes, err
	}
	remoteURL := strings.TrimSpace(urlRes.Stdout)
	if remoteURL != "" && !strings.Contains(remoteURL, "://") && !filepath.IsAbs(remoteURL) {
		// Resolve relative local remote path (including paths containing '@') against dir.
		candidate := filepath.Join(dir, remoteURL)
		if _, statErr := os.Stat(candidate); statErr == nil {
			remoteURL = candidate
		}
	}

	tmpDir, err := os.MkdirTemp("", "repokeep-dryrun-*")
	if err != nil {
		return 0, 0, true, res, fmt.Errorf("create dry-run temp dir: %w", err)
	}
	defer func() {
		if rmErr := removeAllWritable(tmpDir); rmErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("cleanup dry-run temp repo %s: %w", tmpDir, rmErr))
		}
	}()

	if _, err := r.Run(ctx, "", r.LocalTimeout, "init", "--bare", tmpDir); err != nil {
		return 0, 0, true, res, err
	}
	altPath := filepath.Join(tmpDir, "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(altPath), 0o755); err != nil {
		return 0, 0, true, res, err
	}
	if err := os.WriteFile(altPath, []byte(filepath.ToSlash(filepath.Join(commonDir, "objects"))+"\n"), 0o600); err != nil {
		return 0, 0, true, res, err
	}

	fetchRes, err := r.Run(ctx, "", r.NetworkTimeout, "--git-dir="+tmpDir, "fetch", "--no-tags", remoteURL, "refs/heads/"+branch+":refs/heads/remote-tip")
	if err != nil {
		return 0, 0, true, fetchRes, err
	}
	if !hasCommits {
		cntRes, err := r.Run(ctx, "", r.LocalTimeout, "--git-dir="+tmpDir, "rev-list", "--count", "refs/heads/remote-tip")
		if err != nil {
			return 0, 0, true, cntRes, err
		}
		b, err := strconv.Atoi(strings.TrimSpace(cntRes.Stdout))
		return 0, b, true, cntRes, err
	}
	revRes, err := r.Run(ctx, "", r.LocalTimeout, "--git-dir="+tmpDir, "rev-list", "--left-right", "--count", "refs/heads/remote-tip..."+localHead)
	if err != nil {
		return 0, 0, true, revRes, err
	}
	a, b, err := parseRevListLeftRight(revRes.Stdout)
	return a, b, true, revRes, err
}

func (r *Runner) revListLeftRight(ctx context.Context, dir, refSpec string) (int, int, error) {
	res, err := r.Run(ctx, dir, r.LocalTimeout, "rev-list", "--left-right", "--count", refSpec)
	if err != nil {
		return 0, 0, err
	}
	return parseRevListLeftRight(res.Stdout)
}

func parseRevListLeftRight(stdout string) (int, int, error) {
	fields := strings.Fields(stdout)
	if len(fields) != 2 {
		return 0, 0, fmt.Errorf("unexpected rev-list output %q", stdout)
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

func removeAllWritable(root string) error {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	return os.RemoveAll(root)
}

// ResetHard resets the current branch to ref.
func (r *Runner) ResetHard(ctx context.Context, dir, ref string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "reset", "--hard", ref)
	return err
}

// ResetKeep resets HEAD and index to ref while failing if local worktree changes would be overwritten.
func (r *Runner) ResetKeep(ctx context.Context, dir, ref string) error {
	_, err := r.Run(ctx, dir, r.LocalTimeout, "reset", "--keep", ref)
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
