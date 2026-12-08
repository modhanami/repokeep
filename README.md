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

Runtime requirements: `git` and `git-lfs` on your `PATH`.

- **Prebuilt binaries (no Go needed):** download `repokeep-windows-amd64.exe`, `repokeep-darwin-arm64`, or `repokeep-darwin-amd64` from [GitHub Releases](https://github.com/modhanami/repokeep/releases) (once a tag is published).
- **With Go 1.23+:**
  ```sh
  go install github.com/modhanami/repokeep/cmd/repokeep@latest
  ```
- **From source:**
  ```sh
  go build ./cmd/repokeep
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
repokeep config set debounce_sec 5
repokeep config set oversized_policy skip              # skip files > max_file_mb & warn instead of blocking sync
repokeep config set --repo notes max_file_mb 100       # per-repo override
repokeep config add ignore_globs "*.bak"
repokeep config edit                                   # edit in $EDITOR with validation + live daemon reload
```

## How it handles edge cases

- **Burst writes, temp files, and `.gitignore`:** watches folders recursively via `fsnotify` with `10s` debounce, `120s` max-wait, and `20s` push cooldown; skips `.gitignore`d directories/files (`node_modules`, `.venv`, etc.) and temp patterns (`*.tmp`, `*.part`, `*.crdownload`, `~$*`, `*.swp`, `.DS_Store`, `Thumbs.db`).
- **Auto Git LFS guardrails:** tracks common binary extensions (`*.png`, `*.pdf`, `*.xlsx`, `*.zip`, etc.) by extension and non-binary files `> 1 MB` by exact path in `.gitattributes` before staging; enforces `max_file_mb` (`50 MB`) with configurable `oversized_policy` (`block` by default, or `skip` to warn and keep syncing other files).
- **Multi-machine conflicts:** runs `git pull --rebase` before push; on conflict, aborts rebase, pushes local work to `sync-conflict/<host>-<YYYYMMDD-HHMMSS>`, fast-forwards the pinned branch, and sends a deduplicated desktop alert. Resolve directly via `repokeep conflicts list|diff|keep-local|keep-remote`.
- **Manual Git safety:** calls your system `git` and `git-lfs` with `GIT_TERMINAL_PROMPT=0` (and hidden windows on Windows), and auto-pauses if you switch branches or start a manual merge or rebase.
- **Live daemon control plane:** CLI commands talk to the running daemon over local IPC (Unix socket on macOS / named pipe on Windows) for single-instance enforcement, live config/repo reload, serialized `sync`, live `status`, and `logs -f`.

## Commands

- **Repos & Sync:** `add [path] [--name] [--branch] [--remote] [--no-autostart]`, `remove <repo>`, `pause [repo]`, `resume [repo]`, `sync [repo]`
- **Observability:** `status [--watch]`, `logs [--follow]`, `doctor`, `version`
- **Config & Conflicts:** `config <path|show|get|set|add|remove|reset|edit> [--repo <name>]`, `conflicts <list|diff|keep-local|keep-remote>`
- **Lifecycle:** `start`, `stop`, `restart`, `daemon [--no-tray]`, `service <install|uninstall|status>`, `completion <bash|zsh|fish|powershell>`

All inspection commands support `--json`.

## When to use something else

- [**Obsidian Git**](https://github.com/Vinzent03/obsidian-git) if you already keep Obsidian open all day.
- [**gitwatch**](https://github.com/gitwatch/gitwatch) if you want a tiny bash script on Linux/macOS/WSL.
- [**Syncthing**](https://syncthing.net/) if you want peer-to-peer folder sync without Git history or GitHub.
- A short **Task Scheduler** or **cron** script if you prefer zero extra binaries.

Working design notes: [docs/notes.md](docs/notes.md).
