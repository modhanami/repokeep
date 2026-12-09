package gitexec

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepos(t *testing.T) (bareDir, workDir string, runner *Runner) {
	t.Helper()
	ctx := context.Background()
	runner = NewRunner()
	base := t.TempDir()
	bareDir = filepath.Join(base, "remote.git")
	workDir = filepath.Join(base, "work")

	if _, err := runner.Run(ctx, base, 0, "init", "--bare", "-b", "main", bareDir); err != nil {
		t.Fatalf("init bare: %v", err)
	}
	if _, err := runner.Run(ctx, base, 0, "clone", bareDir, workDir); err != nil {
		t.Fatalf("clone: %v", err)
	}
	if _, err := runner.Run(ctx, workDir, 0, "config", "user.name", "Repokeep Test"); err != nil {
		t.Fatalf("config user.name: %v", err)
	}
	if _, err := runner.Run(ctx, workDir, 0, "config", "user.email", "test@example.com"); err != nil {
		t.Fatalf("config user.email: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	if err := runner.StagePath(ctx, workDir, "README.md"); err != nil {
		t.Fatalf("stage README: %v", err)
	}
	if err := runner.Commit(ctx, workDir, "initial"); err != nil {
		t.Fatalf("initial commit: %v", err)
	}
	if _, err := runner.Push(ctx, workDir, "origin", "main"); err != nil {
		t.Fatalf("initial push: %v", err)
	}
	return bareDir, workDir, runner
}

func TestGitExecFlow(t *testing.T) {
	ctx := context.Background()
	_, workDir, r := initTestRepos(t)

	branch, err := r.CurrentBranch(ctx, workDir)
	if err != nil || branch != "main" {
		t.Fatalf("expected branch main, got %q (err=%v)", branch, err)
	}

	if op, err := r.InProgressOperation(ctx, workDir); err != nil || op != "" {
		t.Fatalf("expected no in-progress op, got %q (err=%v)", op, err)
	}

	// File with space + temp file that should be excluded from staging.
	notePath := filepath.Join(workDir, "sql notes.md")
	tmpPath := filepath.Join(workDir, "scratch.tmp")
	if err := os.WriteFile(notePath, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatalf("write note: %v", err)
	}
	if err := os.WriteFile(tmpPath, []byte("temp"), 0o644); err != nil {
		t.Fatalf("write tmp: %v", err)
	}

	entries, err := r.StatusPaths(ctx, workDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 status entries, got %+v (err=%v)", entries, err)
	}

	if err := r.StageAllExcluding(ctx, workDir, []string{"*.tmp"}, nil); err != nil {
		t.Fatalf("StageAllExcluding: %v", err)
	}

	staged, err := r.StagedFiles(ctx, workDir)
	if err != nil {
		t.Fatalf("StagedFiles: %v", err)
	}
	if len(staged) != 1 || staged[0] != "sql notes.md" {
		t.Fatalf("expected only 'sql notes.md' staged, got %v", staged)
	}

	if err := r.Commit(ctx, workDir, "add sql notes"); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	ahead, behind, err := r.AheadBehind(ctx, workDir, "origin", "main")
	if err != nil || ahead != 1 || behind != 0 {
		t.Fatalf("expected ahead=1 behind=0, got ahead=%d behind=%d err=%v", ahead, behind, err)
	}

	if _, err := r.Push(ctx, workDir, "origin", "main"); err != nil {
		t.Fatalf("Push: %v", err)
	}

	ahead, behind, err = r.AheadBehind(ctx, workDir, "origin", "main")
	if err != nil || ahead != 0 || behind != 0 {
		t.Fatalf("expected ahead=0 behind=0 after push, got ahead=%d behind=%d err=%v", ahead, behind, err)
	}
}

func TestIsNetworkError(t *testing.T) {
	if !IsNetworkError("fatal: unable to access 'https://github.com/a/b.git/': Could not resolve host: github.com") {
		t.Fatal("expected DNS error to classify as network error")
	}
	if !IsNetworkError("ssh: connect to host github.com port 22: Operation timed out") {
		t.Fatal("expected SSH timeout to classify as network error")
	}
	if !IsNetworkError("kex_exchange_identification: read: Connection reset by peer") {
		t.Fatal("expected kex_exchange_identification to classify as network error")
	}
	if !IsNetworkError("error: RPC failed; HTTP 503 curl 22") {
		t.Fatal("expected HTTP 503 to classify as network error")
	}
	if !IsNetworkError("fatal: unable to access 'https://github.com/a/b.git/': The requested URL returned error: 502") {
		t.Fatal("expected returned error 502 to classify as network error")
	}
	if IsNetworkError("remote: Repository not found.") {
		t.Fatal("did not expect auth/not-found error to classify as network error")
	}
	if IsNetworkError("From /var/folders/T/Test1503008451/remote\nerror: could not apply a18c630... sync(win): 1 file (proxy-ssl-tls.md)") {
		t.Fatal("did not expect rebase conflict mentioning 503/proxy/ssl/tls in path or filename to classify as network error")
	}
}

func TestRepoHelpersAndCheckIgnore(t *testing.T) {
	ctx := context.Background()
	_, workDir, r := initTestRepos(t)

	sub := filepath.Join(workDir, "nested", "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	root, err := r.RepoRoot(ctx, sub)
	if err != nil {
		t.Fatalf("RepoRoot: %v", err)
	}
	if filepath.Base(root) != filepath.Base(workDir) {
		t.Fatalf("expected repo root %s, got %s", workDir, root)
	}

	remotes, err := r.Remotes(ctx, workDir)
	if err != nil || len(remotes) != 1 || remotes[0] != "origin" {
		t.Fatalf("Remotes: %v err=%v", remotes, err)
	}

	hasCommits, err := r.HasCommits(ctx, workDir)
	if err != nil || !hasCommits {
		t.Fatalf("HasCommits: %v err=%v", hasCommits, err)
	}

	if err := os.WriteFile(filepath.Join(workDir, ".gitignore"), []byte("node_modules/\n*.log\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	ignored, err := r.CheckIgnore(ctx, workDir, []string{"node_modules/", "debug.log", "notes.md"})
	if err != nil {
		t.Fatalf("CheckIgnore: %v", err)
	}
	if !ignored["node_modules"] || !ignored["debug.log"] || ignored["notes.md"] {
		t.Fatalf("unexpected CheckIgnore result: %+v", ignored)
	}
}

func TestStageAllExcludingNegationRenameAndRedact(t *testing.T) {
	ctx := context.Background()
	_, workDir, r := initTestRepos(t)

	// Commit initial ignored.txt and keep.txt.
	if err := os.WriteFile(filepath.Join(workDir, "ignored.txt"), []byte("old"), 0o644); err != nil {
		t.Fatalf("write ignored.txt: %v", err)
	}
	if err := r.StagePath(ctx, workDir, "ignored.txt"); err != nil {
		t.Fatalf("stage ignored.txt: %v", err)
	}
	if err := r.Commit(ctx, workDir, "init"); err != nil {
		t.Fatalf("commit init: %v", err)
	}

	// Stage a rename of excluded ignored.txt -> keep.txt; StageAllExcluding must unstage ignored.txt deletion.
	if _, err := r.Run(ctx, workDir, 0, "mv", "ignored.txt", "keep.txt"); err != nil {
		t.Fatalf("git mv: %v", err)
	}

	// Also verify negated bracket glob [!a]*.txt does NOT exclude apple.txt.
	nested := filepath.Join(workDir, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nested, "apple.txt"), []byte("a"), 0o644); err != nil {
		t.Fatalf("write apple.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nested, "berry.txt"), []byte("b"), 0o644); err != nil {
		t.Fatalf("write berry.txt: %v", err)
	}

	if err := r.StageAllExcluding(ctx, workDir, []string{"nested/[!a]*.txt", "ignored.txt"}, nil); err != nil {
		t.Fatalf("StageAllExcluding: %v", err)
	}

	staged, err := r.StagedFiles(ctx, workDir)
	if err != nil {
		t.Fatalf("StagedFiles: %v", err)
	}
	joined := strings.Join(staged, ",")
	if !strings.Contains(joined, "nested/apple.txt") {
		t.Fatalf("expected nested/apple.txt staged with [!a]*.txt, got %v", staged)
	}
	if strings.Contains(joined, "nested/berry.txt") {
		t.Fatalf("expected nested/berry.txt excluded, got %v", staged)
	}
	if strings.Contains(joined, "ignored.txt") {
		t.Fatalf("expected renamed ignored.txt unstaged, got %v", staged)
	}

	redacted := redactURLCredentials("fatal: unable to access 'https://alice:secret@example.com/repo.git/': failed")
	if strings.Contains(redacted, "secret") || strings.Contains(redacted, "alice") {
		t.Fatalf("credential not redacted: %q", redacted)
	}
	if !strings.Contains(redacted, "https://<redacted>@example.com/repo.git/") {
		t.Fatalf("unexpected redacted URL: %q", redacted)
	}
}
