<div align="center">
  <img src="assets/logo.png" alt="repokeep logo" width="96">
  <h1>repokeep</h1>
  <p><b>Background Git + Git LFS folder sync for macOS, Windows, and Linux.</b> Auto-commit, pull, and push notes, attachments, or any local Git repo. No manual commits, no WSL, no Obsidian required.</p>

  <a href="https://github.com/modhanami/repokeep/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/modhanami/repokeep/ci.yml?branch=main&style=flat-square&label=CI" alt="CI Status"></a>
  <a href="https://github.com/modhanami/repokeep/releases"><img src="https://img.shields.io/github/v/release/modhanami/repokeep?style=flat-square&logo=github" alt="Latest Release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/modhanami/repokeep?style=flat-square&logo=go&logoColor=white" alt="Go Version"></a>
  <img src="https://img.shields.io/badge/platform-macOS%20%7C%20Windows%20%7C%20Linux-lightgrey?style=flat-square" alt="Platforms: macOS, Windows, and Linux">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/modhanami/repokeep?style=flat-square" alt="License"></a>

  <p>
    <a href="#quick-start">Quick Start</a> |
    <a href="#installation">Installation</a> |
    <a href="#configuration">Configuration</a> |
    <a href="#cli-reference">CLI Reference</a> |
    <a href="#comparison">Comparison</a>
  </p>
</div>

---

> [!NOTE]
> **Early side project:** Not battle-tested on long daily mileage yet. Built for AI agent notes, work SQL queries, and LFS attachments synced to GitHub from any editor. Expect breaking changes.

## Table of Contents

- [Overview](#overview)
- [Features](#features)
- [Installation](#installation)
- [Quick Start](#quick-start)
- [Configuration](#configuration)
- [How It Works](#how-it-works)
- [CLI Reference](#cli-reference)
- [Comparison](#comparison)
- [Contributing](#contributing)
- [License](#license)

---

## Overview

Tray daemon wrapping system `git` and `git-lfs`. Built for:

- **Notes & docs:** Sync Markdown, prompts, SQL, and repos from any editor or AI agent.
- **Attachments:** Auto-track binaries and large files in Git LFS with size caps.
- **Native macOS, Windows & Linux:** Single Go binary. No WSL, bash wrappers, or flashing console windows.
- **Manual Git safety:** Auto-pauses on branch switch, merge, or rebase. Pushes conflicts to separate branches.

<p align="center">
  <img src="assets/tray-states.png" alt="repokeep system tray states: Synced, Syncing/Offline, Paused, Needs Attention" width="680">
</p>

## Features

| Feature | Summary |
| --- | --- |
| **Native Binary** | Single Go binary for macOS, Windows, and Linux. Hidden background Git calls, no WSL. |
| **Sync Modes** | `two_way` (`pull --rebase` + `lfs pull` + `push`), `pull_only`, or `push_only`. |
| **Auto LFS Guard** | Tracks binary extensions and `> 1 MB` files in `.gitattributes`. `50 MB` cap (`block` or `skip`). |
| **Conflict Recovery** | Pushes local work to `sync-conflict/<host>-<timestamp>`, fast-forwards branch, resolves via CLI. |
| **Manual Git Safety** | Auto-pauses on branch switch, merge, rebase, cherry-pick, or `index.lock`. |
| **Tray & Alerts** | 4-state icon (green/amber/grey/red), per-repo menu, login toggle, deduplicated alerts. |
| **Local IPC** | Single-instance daemon (Unix socket / named pipe). Live reload, `status -w`, `logs -f`, `--json`. |
| **Config & Hooks** | CLI config, portable `.repokeep.toml`, commit templates, opt-in `pre_commit_hook` / `post_pull_hook`. |

---

## Installation

### Prerequisites

Requires `git` **2.13+** and `git-lfs` **2.1+** (3.x recommended) on `PATH`:

- **Windows:** [Git for Windows](https://git-scm.com/download/win) (bundles `git-lfs`) or `winget install -e --id Git.Git`.
- **macOS:** `git` via Xcode CLT; `git-lfs` via `brew install git-lfs`.
- **Linux:** Install `git` and `git-lfs` via your package manager (e.g. `sudo apt install git git-lfs` or `sudo dnf install git git-lfs`). Desktop tray uses D-Bus StatusNotifierItem/AppIndicator; headless sessions automatically fall back to `--no-tray` mode.

*After install, run `repokeep doctor --fix`, then [Quick Start](#quick-start).*

<details open>
<summary><b>Prebuilt Binary (macOS, Windows & Linux, no Go needed)</b></summary>

Download `repokeep-windows-amd64.exe`, `repokeep-darwin-arm64`, `repokeep-darwin-amd64`, `repokeep-linux-amd64`, or `repokeep-linux-arm64` from [GitHub Releases](https://github.com/modhanami/repokeep/releases) and put on `PATH`:

**Windows (PowerShell):**
```powershell
$binDir = "$env:USERPROFILE\.local\bin"
New-Item -ItemType Directory -Force -Path $binDir | Out-Null
Move-Item .\repokeep-windows-amd64.exe "$binDir\repokeep.exe" -Force

# Add to User PATH (once), then open new terminal:
$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($userPath -notlike "*$binDir*") {
  [Environment]::SetEnvironmentVariable("Path", "$userPath;$binDir", "User")
}
```

**macOS (Terminal):**
```sh
chmod +x ./repokeep-darwin-*
sudo mv ./repokeep-darwin-* /usr/local/bin/repokeep
```

**Linux (Terminal):**
```sh
chmod +x ./repokeep-linux-*
sudo mv ./repokeep-linux-* /usr/local/bin/repokeep
```

Checksums published per release in `SHA256SUMS.txt`.

</details>

<details>
<summary><b>Go Install (Go 1.23+)</b></summary>

```sh
go install github.com/modhanami/repokeep/cmd/repokeep@latest
```

Add `$(go env GOPATH)/bin` to `PATH` (open new terminal after):

**Windows (PowerShell):**
```powershell
$goBin = "$(go env GOPATH)\bin"
$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($userPath -notlike "*$goBin*") {
  [Environment]::SetEnvironmentVariable("Path", "$userPath;$goBin", "User")
}
```

**macOS (zsh):**
```sh
echo 'export PATH="$(GOBIN=$(go env GOBIN); echo "${GOBIN:-$(go env GOPATH | cut -d: -f1)/bin}"):$PATH"' >> ~/.zshrc && source ~/.zshrc
```

**Linux (bash):**
```sh
echo 'export PATH="$(GOBIN=$(go env GOBIN); echo "${GOBIN:-$(go env GOPATH | cut -d: -f1)/bin}"):$PATH"' >> ~/.bashrc && source ~/.bashrc
```

</details>

<details>
<summary><b>Build from Source</b></summary>

```sh
git clone https://github.com/modhanami/repokeep.git
cd repokeep
go install ./cmd/repokeep
go test ./...
```

</details>

---

## Quick Start

1. **Check setup:**
   ```sh
   repokeep doctor --fix
   ```

2. **Add repo & start daemon:**
   ```sh
   cd /path/to/your-repo
   repokeep add .
   ```
   Auto-detects repo root, branch, and remote. When no daemon is running, enables login auto-start on the first repo and launches the daemon (check `repokeep service status` or run `repokeep service install` if needed). Pass `--no-autostart` to manage `start` / `service install` manually.

3. **Monitor:**
   ```sh
   repokeep                  # status + help
   repokeep status -w        # live table
   repokeep logs -f          # stream daemon logs
   ```

4. **Dry-run preview:**
   ```sh
   repokeep sync --dry-run   # preview LFS rules, commit msg, files, hooks
   ```

---

## Configuration

- **macOS:** `~/Library/Application Support/repokeep/config.toml`
- **Windows:** `%AppData%\repokeep\config.toml`
- **Linux:** `~/.config/repokeep/config.toml` (respects `$XDG_CONFIG_HOME`)
- **Override:** `--config <path>` or `REPOKEEP_CONFIG`
- **Precedence:** `config.toml` repo override `>` `.repokeep.toml` `>` `config.toml` defaults (`repokeep config show --repo <name>`).

### Configuring via CLI

Validates and live-reloads running daemon:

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
repokeep config edit                   # edit in $EDITOR + validate + reload
```

### Repo-Local `.repokeep.toml`

Optional file at repo root so repo rules travel across machines:

```toml
debounce_sec = 5
max_file_mb = 100
oversized_policy = "skip"
sync_mode = "two_way"
commit_message_template = "notes({{host}}): {{summary}}"
auto_lfs = true
extra_ignore_globs = ["*.cache", "*.bak"]
```

> [!IMPORTANT]
> Rejected in `.repokeep.toml` (local `config.toml` only): `path`, `name`, `paused`, `branch`, `remote`, `pre_commit_hook`, `post_pull_hook`.

### Sync Modes

Set via `sync_mode` (global, per-repo, `.repokeep.toml`, or `add --mode`):

| Mode | Behavior | Use Case |
| --- | --- | --- |
| `two_way` *(default)* | Commit, `pull --rebase` + `lfs pull`, push | Multi-machine notes & repos |
| `pull_only` | Pull remote only; auto-pauses on local edits | Shared read-only playbooks/docs |
| `push_only` | Commit & push local changes; no pull | One-way backup/archive folders |

### Commit Message Templates

Placeholders: `{{host}}`, `{{repo}}`, `{{branch}}`, `{{count}}`, `{{files}}`, `{{summary}}`, `{{date}}`, `{{time}}`, `{{timestamp}}`.

| Template | Example Output |
| --- | --- |
| `sync({{host}}): {{summary}}` *(default)* | `sync(work-pc): 2 files (notes/todo.md, assets/arch.png)` |
| `chore({{repo}}): {{summary}} [skip ci]` | `chore(notes): 2 files (notes/todo.md, assets/arch.png) [skip ci]` |
| `docs({{date}}): update {{count}} file(s) on {{host}}` | `docs(2026-12-08): update 2 file(s) on work-pc` |

`repokeep config set` prints a live preview immediately.

### Optional Hooks

Per-repo opt-in commands (`pre_commit_hook`, `post_pull_hook`) in local `config.toml` only. Runs in repo dir, `30s` timeout, hidden window on Windows.

Env vars: `REPOKEEP_HOOK`, `REPOKEEP_REPO_PATH`, `REPOKEEP_REPO_NAME`, `REPOKEEP_BRANCH`, `REPOKEEP_REMOTE`.

### Configuration Keys

<details>
<summary><b>All keys, defaults, and bounds</b></summary>

| Key | Scope | Default | Bounds / Notes |
| --- | --- | --- | --- |
| `debounce_sec` | Global / Repo / Local | `10` | Quiet window after edits (`>= 3`) |
| `max_wait_sec` | Global / Repo / Local | `120` | Max wait under burst writes (`>= debounce_sec`) |
| `min_push_interval_sec` | Global / Repo / Local | `20` | Push cooldown (`>= 10`) |
| `pull_interval_sec` | Global / Repo / Local | `120` | Periodic pull interval (`>= 30`) |
| `lfs_threshold_mb` | Global / Repo / Local | `1` | Non-binary auto-LFS threshold (`>= 1`) |
| `max_file_mb` | Global / Repo / Local | `50` | Hard file cap (`>= lfs_threshold_mb`) |
| `oversized_policy` | Global / Repo / Local | `"block"` | `"block"` or `"skip"` |
| `sync_mode` | Global / Repo / Local | `"two_way"` | `"two_way"`, `"pull_only"`, `"push_only"` |
| `commit_message_template` | Global / Repo / Local | `"sync({{host}}): {{summary}}"` | Single line, valid placeholders |
| `lfs_extensions` | Global | `.png`, `.jpg`, `.pdf`, `.xlsx`, `.zip`, `.mp4`, `.sqlite`, etc. | Auto-tracked via `*.ext` |
| `ignore_globs` | Global | `*.tmp`, `*.part`, `*.crdownload`, `~$*`, `*.swp`, `.DS_Store`, `Thumbs.db` | Skipped by watcher & staging |
| `auto_lfs` | Repo / Local | `true` | Toggle `.gitattributes` auto-LFS |
| `extra_ignore_globs` | Repo / Local | `[]` | Merged with `ignore_globs` |
| `pre_commit_hook` | Repo *(local only)* | `""` | Runs before staging/commit |
| `post_pull_hook` | Repo *(local only)* | `""` | Runs after pulling commits |

</details>

---

## How It Works

```text
              +-----------------------+     +-------------------------+
              |   CLI Control Plane   |     |  System Tray & Alerts   |
              |  status -w | logs -f  |     |  4-state icon & menu    |
              |  sync | config | ...  |     |  desktop notifications  |
              +-----------+-----------+     +------------+------------+
                          ^                              ^
                Local IPC | (socket / pipe)              | live state
                          v                              v
                    +------------------------------------------+
                    |             repokeep daemon              |   +-----------------+
  Local Repo(s)     |                                          |<--|     Config      |
+-----------------+ |  +------------------------------------+  |   | config.toml     |
| Any Editor or   | |  | 1. Watch & Debounce                |  |   | .repokeep.toml  |
| AI Agent        |-|->|    fsnotify, .gitignore, globs     |  |   +-----------------+
| (notes, assets) | |  |    10s debounce / 120s pull tick   |  |
+-----------------+ |  +------------------+-----------------+  |
                    |                     |                    |
                    |                     v                    |
                    |  +------------------------------------+  |
                    |  | 2. Safety Gate & LFS Guard         |  |
                    |  |    manual git / branch -> pause    |  |
                    |  |    *.ext & >1MB -> .gitattributes  |  |
                    |  |    >50MB -> block or skip          |  |
                    |  +------------------+-----------------+  |   Remote (Git + LFS)
                    |                     |                    |   +-----------------+
                    |                     v                    |   | origin/<branch> |
                    |  +------------------------------------+  |   | pull --rebase,  |
                    |  | 3. Commit, Pull & Push             |<-|-->| lfs pull, push  |
                    |  |    pre_commit_hook -> commit       |  |   +-----------------+
                    |  |    pull --rebase + lfs pull        |  |
                    |  |    post_pull_hook -> push (20s)    |  |   +-----------------+
                    |  +------------------+-----------------+  |   | sync-conflict/* |
                    |                     | on conflict        |   | local copy kept |
                    |                     +--------------------|-->| resolve via CLI |
                    |                      abort, reset, alert |   +-----------------+
                    +------------------------------------------+
```

- **Watch & debounce:** Recursive `fsnotify` (`10s` debounce, `120s` max-wait, `20s` push cooldown). Skips `.gitignore`d paths and temp globs.
- **Auto LFS & size cap:** Stages `.gitattributes` first (`*.ext` for binaries, exact path for `> 1 MB` non-binaries). Enforces `50 MB` cap via `block` or `skip` (under `skip`, oversized tracked edits stay unstaged and are preserved; remote `pull --rebase` pauses with an attention error rather than resetting them).
- **Conflict recovery:** `pull --rebase` conflict -> abort rebase, push `sync-conflict/<host>-<YYYYMMDD-HHMMSS>`, fast-forward branch, `git lfs pull`, notify. Resolve via CLI:
  ```sh
  repokeep conflicts list
  repokeep conflicts diff notes -p
  repokeep conflicts keep-local notes    # or: keep-remote
  ```
- **Manual Git safety:** Calls system `git`/`git-lfs` with `GIT_TERMINAL_PROMPT=0` (hidden Windows console). Auto-pauses on branch switch, merge, rebase, or cherry-pick.
- **IPC control plane:** Unix socket (macOS/Linux) / named pipe (Windows) for single-instance lock, live reload, serialized `sync`, `status`, and `logs -f`.

---

## CLI Reference

```sh
repokeep --help
repokeep <command> --help
```

### Repositories & Sync

| Command | Description |
| --- | --- |
| `add [path]` | Register repo (`--name`, `--branch`, `--remote`, `--mode`, `--no-autostart`) |
| `remove <repo>` *(alias: `rm`)* | Unregister repo by path, alias, or folder name |
| `pause [repo]` | Pause one repo or all repos |
| `resume [repo]` | Resume one repo or all repos |
| `sync [repo]` | Run immediate sync (`--dry-run` to preview without mutating git state; hooks are listed, not executed) |

### Observability & Diagnostics

| Command | Description |
| --- | --- |
| `status` *(alias: `st`)* | Daemon & repo status (`-w`/`--watch`, `--interval`) |
| `logs` | Daemon logs (`-f`/`--follow`, `-n`/`--tail`) |
| `doctor` | Verify `git`, `git-lfs`, identity, config, remotes, daemon, service (`--fix`) |
| `version` | Print version and build revision |

### Configuration & Conflicts

| Command | Description |
| --- | --- |
| `config <subcommand>` | `path`, `show`, `get`, `set`, `add`, `remove`, `reset`, `edit` (`--repo <name>`) |
| `conflicts <subcommand>` | `list`, `diff [-p]`, `keep-local`, `keep-remote` *(alias: `drop`)* |

### Daemon, Service & Shell

| Command | Description |
| --- | --- |
| `start` / `stop` / `restart` | Detached daemon control (`--no-tray` on `start`/`restart`) |
| `daemon` | Foreground daemon (`--no-tray` for headless mode) |
| `service <install\|uninstall\|status>` | Login auto-start (LaunchAgent on macOS / Registry Run on Windows / systemd user unit on Linux) |
| `completion <bash\|zsh\|fish\|powershell>` | Shell completion scripts |

### Global Flags

| Flag | Description |
| --- | --- |
| `--config <path>` | Config file path (overrides `REPOKEEP_CONFIG`) |
| `--json` | JSON output on inspection/status commands |
| `--no-color` | Disable ANSI colors (also honors `NO_COLOR`) |
| `--verbose`, `-v` | Verbose output |

---

## Comparison

Push-only on Linux/macOS? `gitwatch` or cron works great. `repokeep` targets native macOS/Windows/Linux two-way sync with LFS guardrails:

| Feature | repokeep | [gitwatch](https://github.com/gitwatch/gitwatch) | [Obsidian Git](https://github.com/Vinzent03/obsidian-git) | 6-line script |
| --- | --- | --- | --- | --- |
| Native Windows + macOS + Linux | Yes (no WSL) | Bash (WSL on Windows) | Inside Obsidian | Per-OS script |
| Two-way sync (`rebase` + `lfs`) | Yes | Push-only | Yes | Manual |
| Non-blocking conflicts | Conflict branch + CLI | Fails until fixed | Manual | Halts |
| Auto Git LFS + `50 MB` cap | Yes (`block` / `skip`) | No | Manual `.gitattributes` | No |
| Any editor or AI agent | Yes | Yes | Obsidian open only | Yes |
| Tray + manual Git auto-pause | Yes | No | Inside Obsidian | No |

### When to use something else

- [**git-sync-rs**](https://github.com/colonelpanic8/git-sync-rs): Linux/NixOS Rust daemon, no auto-LFS guardrails.
- [**Obsidian Git**](https://github.com/Vinzent03/obsidian-git): Obsidian already open all day.
- [**gitwatch**](https://github.com/gitwatch/gitwatch): Tiny bash script on Linux/macOS/WSL.
- [**Syncthing**](https://syncthing.net/): Peer-to-peer sync, no Git history.
- **Task Scheduler / cron**: Zero extra binaries.

---

## Contributing

Design notes: [docs/notes.md](docs/notes.md).

1. Fork & branch (`git checkout -b feat/your-change`)
2. Edit & add tests
3. Check locally:
   ```sh
   go vet ./...
   go test ./...
   ```
4. Open a [PR](https://github.com/modhanami/repokeep/pulls) or [issue](https://github.com/modhanami/repokeep/issues)

## License

MIT. See [LICENSE](LICENSE).
