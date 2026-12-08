<img src="assets/logo.png" width="64" alt="repokeep">

# repokeep

Automatic background Git and Git LFS folder sync for macOS and Windows. Auto-commit, pull, and push Markdown notes, attachments, or any local Git repo without manual commits, WSL, or keeping Obsidian open.

> Early side project (not yet battle-tested on long daily mileage). Built to keep a folder of AI agent notes, work SQL queries, and LFS attachments synced to GitHub from any editor. Things may still change or break.

## Why not a 6-line script or gitwatch?

If you only need push-only sync on Linux, `gitwatch` or a cron job is simpler. `repokeep` fills the gap for native Windows and macOS users syncing folders across machines with large attachments:

| Feature | repokeep | [gitwatch](https://github.com/gitwatch/gitwatch) | [Obsidian Git](https://github.com/Vinzent03/obsidian-git) | 6-line script |
| --- | --- | --- | --- | --- |
| Native Windows + macOS binary | Yes (no WSL) | Bash (needs WSL on Windows) | Inside Obsidian desktop | Per-OS script |
| Two-way sync (`pull --rebase` + `lfs pull`) | Yes | Push-only | Yes | Manual |
| Non-blocking conflict recovery | Conflict branch + CLI resolve | Fails until fixed | Manual resolve | Halts |
| Auto Git LFS + `50 MB` quota cap | Yes (block or skip) | No | Manual `.gitattributes` | No |
| Works with any editor or AI agent | Yes | Yes | Only while Obsidian runs | Yes |
| Tray status + auto-pause on manual git | Yes | No | Inside Obsidian | No |

## Install

**Runtime requirements:** `git` **2.13+** and `git-lfs` **2.1+** (3.x recommended) on your `PATH`.
- **Windows:** [Git for Windows](https://git-scm.com/download/win) bundles `git-lfs` by default (leave the Git LFS option checked during install).
- **macOS:** Xcode Command Line Tools includes `git`, but **not** `git-lfs` — install it via `brew install git-lfs`.
- Run `repokeep doctor` after installing to verify both tools are detected (use `repokeep doctor --fix` to auto-install missing per-repo Git LFS hooks or set missing global git identity).

### Option A: Prebuilt binary (no Go needed)

Download `repokeep-windows-amd64.exe`, `repokeep-darwin-arm64`, or `repokeep-darwin-amd64` from [GitHub Releases](https://github.com/modhanami/repokeep/releases) and put it in a folder on your `PATH` so you can run `repokeep` from anywhere:

- **Windows (PowerShell):**
  ```powershell
  $binDir = "$env:USERPROFILE\.local\bin"
  New-Item -ItemType Directory -Force -Path $binDir | Out-Null
  Move-Item .\repokeep-windows-amd64.exe "$binDir\repokeep.exe" -Force

  # Add to User PATH (once), then open a new terminal:
  $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
  if ($userPath -notlike "*$binDir*") {
    [Environment]::SetEnvironmentVariable("Path", "$userPath;$binDir", "User")
  }
  ```
- **macOS (Terminal):**
  ```sh
  chmod +x ./repokeep-darwin-*
  sudo mv ./repokeep-darwin-* /usr/local/bin/repokeep
  ```

### Option B: With Go 1.23+ (`go install`)

```sh
go install github.com/modhanami/repokeep/cmd/repokeep@latest
```

Make sure Go's bin folder (`$(go env GOPATH)/bin`) is on your `PATH` (open a new terminal afterward):

- **Windows (PowerShell):**
  ```powershell
  $goBin = "$(go env GOPATH)\bin"
  $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
  if ($userPath -notlike "*$goBin*") {
    [Environment]::SetEnvironmentVariable("Path", "$userPath;$goBin", "User")
  }
  ```
- **macOS (zsh):**
  ```sh
  echo 'export PATH="$(go env GOPATH)/bin:$PATH"' >> ~/.zshrc && source ~/.zshrc
  ```

### From source

```sh
go install ./cmd/repokeep   # installs `repokeep` to $(go env GOPATH)/bin
go test ./...
```

## Quick start

```sh
repokeep add .                   # auto-detects repo root, branch & remote; enables login startup & starts daemon
repokeep                         # live status summary (or `repokeep status -w` to watch live)
repokeep logs -f                 # tail live daemon activity
```

Pass `--no-autostart` to `repokeep add` if you prefer to manage `repokeep start` and `repokeep service install` manually.

![repokeep tray states](assets/tray-states.png)

Config lives at `<UserConfigDir>/repokeep/config.toml` (`~/Library/Application Support/repokeep/config.toml` on macOS, `%AppData%\repokeep\config.toml` on Windows), or override with `--config` / `REPOKEEP_CONFIG`.

## Configuring via CLI

```sh
repokeep config show
repokeep config set debounce_sec=5 oversized_policy=skip
repokeep config set --repo notes \
  debounce_sec=5 \
  oversized_policy=skip \
  max_file_mb=100 \
  auto_lfs=false
repokeep config set --repo playbooks sync_mode pull_only
repokeep config set commit_message_template "chore({{repo}}): {{summary}} [skip ci]"
repokeep config set --repo notes pre_commit_hook "python scripts/gen_index.py"
repokeep config add ignore_globs "*.bak"
repokeep config edit                                   # edit config.toml in $EDITOR with validation + live daemon reload
repokeep sync --dry-run                                # preview LFS rules, commit message, pull/push counts, and hooks
```

### Commit message templates

`commit_message_template` (global or per-repo) supports `{{host}}`, `{{repo}}`, `{{branch}}`, `{{count}}`, `{{files}}`, `{{summary}}`, `{{date}}`, `{{time}}`, and `{{timestamp}}`:

| Template | Example rendered commit message |
| --- | --- |
| `sync({{host}}): {{summary}}` _(default)_ | `sync(work-pc): 2 files (notes/todo.md, assets/arch.png)` |
| `chore({{repo}}): {{summary}} [skip ci]` | `chore(notes): 2 files (notes/todo.md, assets/arch.png) [skip ci]` |
| `docs({{date}}): update {{count}} file(s) on {{host}}` | `docs(2026-12-08): update 2 file(s) on work-pc` |

Setting `commit_message_template` via `repokeep config set` prints a live preview immediately, and `repokeep sync --dry-run` previews the exact commit message, LFS rules, files, and hooks without modifying Git state.

### Repo-local `.repokeep.toml`

You can optionally commit a `.repokeep.toml` in a repository root so repo-specific rules travel across machines automatically:

```toml
debounce_sec = 5
max_file_mb = 100
oversized_policy = "skip"
sync_mode = "two_way"
commit_message_template = "notes({{host}}): {{summary}}"
auto_lfs = true
extra_ignore_globs = ["*.cache", "*.bak"]
```

- **Precedence:** global `config.toml` per-repo override > repo `.repokeep.toml` > global `config.toml` defaults (check active sources anytime with `repokeep config show --repo <name>`).
- **Safety:** machine-specific fields (`path`, `name`, `paused`, `branch`, `remote`) and shell hooks (`pre_commit_hook`, `post_pull_hook`) are disallowed in `.repokeep.toml` and stay strictly in your local `config.toml`.

### Sync modes & optional hooks

- **`sync_mode`** (`two_way` default, `pull_only`, or `push_only`, global or per-repo): use `pull_only` for read-only shared playbooks/docs (auto-pauses if uncommitted local edits exist) or `push_only` for one-way archive folders.
- **`pre_commit_hook` / `post_pull_hook`** (per-repo, opt-in): runs a shell command in the repo directory (`30s` timeout, hidden window on Windows) with `REPOKEEP_HOOK`, `REPOKEEP_REPO_PATH`, `REPOKEEP_REPO_NAME`, `REPOKEEP_BRANCH`, and `REPOKEEP_REMOTE` set.

## How it handles edge cases

- **Burst writes, temp files, and `.gitignore`:** watches folders recursively via `fsnotify` with `10s` debounce, `120s` max-wait, and `20s` push cooldown; skips `.gitignore`d directories/files (`node_modules`, `.venv`, etc.) and temp patterns (`*.tmp`, `*.part`, `*.crdownload`, `~$*`, `*.swp`, `.DS_Store`, `Thumbs.db`).
- **Auto Git LFS guardrails:** tracks common binary extensions (`*.png`, `*.pdf`, `*.xlsx`, `*.zip`, etc.) by extension and non-binary files `> 1 MB` by exact path in `.gitattributes` before staging; enforces `max_file_mb` (`50 MB`) with configurable `oversized_policy` (`block` by default, or `skip` to warn and keep syncing other files).
- **Multi-machine conflicts:** runs `git pull --rebase` before push; on conflict, aborts rebase, pushes local work to `sync-conflict/<host>-<YYYYMMDD-HHMMSS>`, fast-forwards the pinned branch, and sends a deduplicated desktop alert. Resolve directly via `repokeep conflicts list|diff|keep-local|keep-remote`.
- **Manual Git safety:** calls your system `git` and `git-lfs` with `GIT_TERMINAL_PROMPT=0` (and hidden windows on Windows), and auto-pauses if you switch branches or start a manual merge or rebase.
- **Live daemon control plane:** CLI commands talk to the running daemon over local IPC (Unix socket on macOS / named pipe on Windows) for single-instance enforcement, live config/repo reload, serialized `sync`, live `status`, and `logs -f`.

## Commands

- **Repos & Sync:** `add [path] [--name] [--branch] [--remote] [--mode] [--no-autostart]`, `remove <repo>`, `pause [repo]`, `resume [repo]`, `sync [repo] [--dry-run]`
- **Observability:** `status [--watch]`, `logs [--follow]`, `doctor [--fix]`, `version`
- **Config & Conflicts:** `config <path|show|get|set|add|remove|reset|edit> [--repo <name>]`, `conflicts <list|diff|keep-local|keep-remote>`
- **Lifecycle:** `start`, `stop`, `restart`, `daemon [--no-tray]`, `service <install|uninstall|status>`, `completion <bash|zsh|fish|powershell>`

All inspection commands support `--json`.

## When to use something else

- [**git-sync-rs**](https://github.com/colonelpanic8/git-sync-rs) if you are on Linux/NixOS and want a Rust auto-sync daemon without automatic Git LFS guardrails.
- [**Obsidian Git**](https://github.com/Vinzent03/obsidian-git) if you already keep Obsidian open all day.
- [**gitwatch**](https://github.com/gitwatch/gitwatch) if you want a tiny bash script on Linux/macOS/WSL.
- [**Syncthing**](https://syncthing.net/) if you want peer-to-peer folder sync without Git history or GitHub.
- A short **Task Scheduler** or **cron** script if you prefer zero extra binaries.

Working design notes: [docs/notes.md](docs/notes.md).
