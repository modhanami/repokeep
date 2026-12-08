# repokeep working notes

Rough notes on how this side project is supposed to work. Nothing here is final.

## Goal

Keep local Git + Git LFS folders synced to a remote (like GitHub) in the background on macOS and Windows, without manual commits and without being tied to one editor.

Original personal use case: a folder of AI agent notes by topic (steps, work SQL queries, and attachments in LFS so links do not rot) that does not fit inside AI rules or skills.

## Current behavior

- Single Go binary calling system `git` and `git-lfs` (`GIT_TERMINAL_PROMPT=0`, `HideWindow`/`CREATE_NO_WINDOW` on Windows so background runs never hang or flash console windows).
- One global `config.toml` (parsed via `BurntSushi/toml`, manageable via `repokeep config ...`) watching multiple repos with optional per-repo aliases (`name`), per-repo overrides, and optional committed repo-local `.repokeep.toml` files (precedence: `config.toml` repo override > `.repokeep.toml` > global `config.toml`; shell hooks and machine-specific fields are excluded from `.repokeep.toml`).
- Starting defaults:
  - `debounce_sec = 10` (minimum `3`)
  - `max_wait_sec = 120`
  - `min_push_interval_sec = 20` (minimum `10`, keeps aggressive debounce from spamming pushes)
  - `pull_interval_sec = 120`
  - `lfs_threshold_mb = 1`
  - `max_file_mb = 50`
  - `oversized_policy = "block"` (`"block"` halts repo sync until resolved; `"skip"` skips oversized files with a warning and continues syncing other files)
  - `lfs_extensions`: common images, PDFs, Office files, archives, videos, SQLite/Parquet
  - `ignore_globs`: `*.tmp`, `*.part`, `*.crdownload`, `~$*`, `*.swp`, `.DS_Store`, `Thumbs.db`
- Local IPC control plane (Unix domain socket on macOS / Windows named pipe via `go-winio`) enforcing single-instance daemon execution, live config/repo reload, unified pause state, serialized `repokeep sync`, real-time `repokeep status [--watch]`, and streaming `repokeep logs -f`.
- Rotating file logger (`<UserCacheDir>/repokeep/repokeep.log`, 5 MB rotation) and alert deduplication (30-minute cooldown per repo/state/message).

## Sync steps (per repo, one at a time)

1. Skip and mark paused if the repo is paused, has a manual merge/rebase/cherry-pick/index.lock active, or is not on the pinned branch.
2. Check changed/untracked files (skipping deleted files and `ignore_globs`):
   - If any file is over `max_file_mb` (`50 MB`): under `"block"`, stop without touching `.gitattributes` and flag red; under `"skip"`, exclude the file from staging/LFS, warn, and continue.
   - If `auto_lfs` is enabled: match `lfs_extensions` by `*.ext` and non-binary files `> lfs_threshold_mb` by exact path in `.gitattributes`.
   - Stage `.gitattributes` before staging other files.
3. Stage changes (excluding `ignore_globs` and any skipped oversized files) and commit if anything changed. Deletions are committed normally.
4. Handle empty repos (`StateIdle`) and brand-new unpushed remotes (`git push -u`).
5. Fetch remote. Network errors mark the repo offline and retry later. If remote is ahead, run `git pull --rebase`:
   - If rebase conflicts: abort rebase, create and push `sync-conflict/<host>-<YYYYMMDD-HHMMSS>`, reset local branch to remote, run `git lfs pull`, and alert.
   - If pull succeeds cleanly: run `git lfs pull`.
6. Push if local is ahead.

## Tray color states

- `green`: synced and idle
- `amber`: syncing or offline (retrying)
- `grey`: paused (manual or auto-paused for manual git work)
- `red`: needs attention (file over size cap, conflict branch created, auth or LFS quota error)

## Stuff skipped on purpose

- Linux support (macOS and Windows only for now).
- Full-screen Bubble Tea TUI (kept lean with colorized CLI + `status --watch` + `logs -f` + upgraded tray).
- Built-in secret scanning (assume private repos / external tools).
- Mass-delete confirmation prompts (Git history keeps deleted files).
- Auto-amending or force-pushing commits.
- `libgit2` or custom Git protocol code.
- Any forced Markdown structure or AI-specific file parsing.

## Wired libraries

- CLI & shell completions: `github.com/spf13/cobra`.
- Config TOML: `github.com/BurntSushi/toml`.
- Windows named pipe IPC: `github.com/Microsoft/go-winio`.
- Recursive directory watcher: `github.com/fsnotify/fsnotify` (`.gitignore`-aware via `git check-ignore`, falls back to polling if init fails).
- System tray icon and menu: `fyne.io/systray` (dynamic repo submenus, Open Config/Logs, Start at Login toggle; `--no-tray` runs console mode).
- Desktop notifications: `github.com/gen2brain/beeep`.
