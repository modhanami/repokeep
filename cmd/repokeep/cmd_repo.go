package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/gitexec"
	"github.com/modhanami/repokeep/internal/ipc"
	"github.com/modhanami/repokeep/internal/service"
	"github.com/modhanami/repokeep/internal/syncer"
)

func newAddCmd(opts *cliOptions) *cobra.Command {
	var (
		branch      string
		remote      string
		name        string
		mode        string
		noAutostart bool
	)

	cmd := &cobra.Command{
		Use:   "add [path]",
		Short: "Register a Git repository (defaults to current directory)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			rawPath := "."
			if len(args) > 0 {
				rawPath = args[0]
			}
			absInput, err := filepath.Abs(rawPath)
			if err != nil {
				return err
			}

			runner := gitexec.NewRunner()
			if !runner.IsGitRepo(ctx, absInput) {
				return fmt.Errorf("%s is not a Git repository", absInput)
			}
			repoRoot, err := runner.RepoRoot(ctx, absInput)
			if err != nil {
				return fmt.Errorf("resolve git repository root: %w", err)
			}

			// Auto-detect branch when --branch is not provided.
			if strings.TrimSpace(branch) == "" {
				detected, err := runner.CurrentBranch(ctx, repoRoot)
				if err == nil && detected != "" {
					branch = detected
				} else {
					branch = "main"
				}
			}

			// Auto-detect remote when --remote is not provided.
			if strings.TrimSpace(remote) == "" {
				remotes, err := runner.Remotes(ctx, repoRoot)
				if err == nil && len(remotes) > 0 {
					chosen := ""
					for _, rm := range remotes {
						if rm == "origin" {
							chosen = "origin"
							break
						}
					}
					if chosen != "" {
						remote = chosen
					} else if len(remotes) == 1 {
						remote = remotes[0]
					} else {
						return fmt.Errorf("multiple remotes found (%s); specify --remote", strings.Join(remotes, ", "))
					}
				} else {
					remote = "origin"
				}
			}

			if err := runner.EnsureLFSLocal(ctx, repoRoot); err != nil {
				return fmt.Errorf("git lfs install --local failed: %w", err)
			}

			cfgPath, err := config.ResolvePath(opts.configPath)
			if err != nil {
				return err
			}
			var wasEmpty bool
			if _, err := config.Update(cfgPath, func(cfg *config.Config) error {
				wasEmpty = len(cfg.Repos) == 0
				return cfg.AddRepo(config.RepoConfig{
					Name:     strings.TrimSpace(name),
					Path:     repoRoot,
					Branch:   branch,
					Remote:   remote,
					SyncMode: strings.TrimSpace(mode),
					Paused:   false,
				})
			}); err != nil {
				return err
			}

			client := ipc.NewClient(cfgPath)
			daemonReloaded := false
			daemonStarted := false
			serviceInstalled := false
			var warnings []string

			if _, err := client.Ping(ctx); err == nil {
				if _, rErr := client.Reload(ctx); rErr == nil {
					daemonReloaded = true
				} else {
					warnings = append(warnings, fmt.Sprintf("daemon reload failed (run `repokeep restart`): %v", rErr))
				}
			} else if !noAutostart {
				exe, exeErr := os.Executable()
				if exeErr != nil {
					warnings = append(warnings, fmt.Sprintf("could not locate repokeep binary for autostart (run `repokeep start`): %v", exeErr))
				} else {
					if wasEmpty && !service.IsInstalled() {
						svcCfg, cfgArgErr := serviceConfigArg(opts)
						if cfgArgErr != nil {
							warnings = append(warnings, fmt.Sprintf("login service install skipped (run `repokeep service install`): %v", cfgArgErr))
						} else if sErr := service.Install(exe, svcCfg); sErr == nil {
							serviceInstalled = true
						} else {
							warnings = append(warnings, fmt.Sprintf("login service install failed (run `repokeep service install`): %v", sErr))
						}
					}
					// On macOS/Linux, service.Install may already start the daemon (launchd RunAtLoad / systemd restart).
					if serviceInstalled && (runtime.GOOS == "darwin" || runtime.GOOS == "linux") && waitForDaemon(ctx, client, 2*time.Second) {
						daemonStarted = true
					}
					if !daemonStarted {
						daemonArgs := []string{"daemon"}
						if opts.configPath != "" {
							daemonArgs = append(daemonArgs, "--config", cfgPath)
						}
						if dErr := service.StartDetached(exe, daemonArgs...); dErr != nil {
							warnings = append(warnings, fmt.Sprintf("daemon startup failed (run `repokeep start`): %v", dErr))
						} else if waitForDaemon(ctx, client, 3*time.Second) {
							daemonStarted = true
						} else {
							warnings = append(warnings, "daemon launched but did not respond to IPC ping within 3s (check `repokeep logs`)")
						}
					}
				}
			}

			if opts.jsonOut {
				payload := map[string]any{
					"path":              repoRoot,
					"name":              strings.TrimSpace(name),
					"branch":            branch,
					"remote":            remote,
					"sync_mode":         strings.TrimSpace(mode),
					"daemon_reloaded":   daemonReloaded,
					"daemon_started":    daemonStarted,
					"service_installed": serviceInstalled,
				}
				if len(warnings) > 0 {
					payload["warnings"] = warnings
				}
				return printJSON(payload)
			}

			label := repoRoot
			if name != "" {
				label = fmt.Sprintf("%s (%s)", name, repoRoot)
			}
			if strings.TrimSpace(mode) != "" {
				fmt.Printf("added %s (branch=%s remote=%s mode=%s)\n", label, branch, remote, strings.ToLower(strings.TrimSpace(mode)))
			} else {
				fmt.Printf("added %s (branch=%s remote=%s)\n", label, branch, remote)
			}
			if daemonReloaded {
				fmt.Println("reloaded running daemon")
			} else if daemonStarted {
				if serviceInstalled {
					fmt.Println("enabled login auto-start and started background daemon")
				} else {
					fmt.Println("started background daemon")
				}
			} else if noAutostart {
				fmt.Println("autostart skipped (--no-autostart); run `repokeep start` when ready")
			}
			for _, w := range warnings {
				fmt.Fprintf(os.Stderr, "warning: %s\n", w)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&branch, "branch", "", "pinned branch name (default: current branch)")
	cmd.Flags().StringVar(&remote, "remote", "", "remote name (default: auto-detected)")
	cmd.Flags().StringVar(&name, "name", "", "short alias for CLI and tray display")
	cmd.Flags().StringVar(&mode, "mode", "", "sync direction: two_way, pull_only, or push_only (default: global sync_mode)")
	cmd.Flags().BoolVar(&noAutostart, "no-autostart", false, "do not auto-install login service or start daemon")
	return cmd
}

func newRemoveCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:     "remove <repo>",
		Aliases: []string{"rm"},
		Short:   "Unregister a Git repository (by path, alias, or folder name)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfgPath, err := config.ResolvePath(opts.configPath)
			if err != nil {
				return err
			}
			if _, err := config.Update(cfgPath, func(cfg *config.Config) error {
				removed, rmErr := cfg.RemoveRepo(args[0])
				if rmErr != nil {
					return rmErr
				}
				if !removed {
					return fmt.Errorf("repo not registered: %s", args[0])
				}
				return nil
			}); err != nil {
				return err
			}
			if _, reloadErr := notifyReload(cmd.Context(), cfgPath); reloadErr != nil {
				fmt.Fprintf(os.Stderr, "warning: removed %s from config, but daemon reload failed: %v\n", args[0], reloadErr)
			}
			fmt.Printf("removed %s\n", args[0])
			return nil
		},
	}
}

func newPauseCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "pause [repo]",
		Short: "Pause one repo (by path, alias, or folder name) or all repos",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := ""
			if len(args) > 0 {
				target = args[0]
			}
			return runPauseToggle(cmd.Context(), opts, target, true)
		},
	}
}

func newResumeCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "resume [repo]",
		Short: "Resume one repo (by path, alias, or folder name) or all repos",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := ""
			if len(args) > 0 {
				target = args[0]
			}
			return runPauseToggle(cmd.Context(), opts, target, false)
		},
	}
}

func runPauseToggle(ctx context.Context, opts *cliOptions, target string, paused bool) error {
	cfgPath, cfg, err := loadConfig(opts)
	if err != nil {
		return err
	}

	resolvedPath := ""
	if strings.TrimSpace(target) != "" {
		_, repo, findErr := cfg.FindRepo(target)
		if findErr != nil {
			return findErr
		}
		resolvedPath = repo.Path
	}

	// Prefer IPC when daemon is running so config and live workers stay synchronized.
	client := ipc.NewClient(cfgPath)
	if _, err := client.Ping(ctx); err == nil {
		var res ipc.ActionResponse
		switch {
		case resolvedPath != "" && paused:
			res, err = client.PausePath(ctx, resolvedPath)
		case resolvedPath != "" && !paused:
			res, err = client.ResumePath(ctx, resolvedPath)
		case paused:
			res, err = client.Pause(ctx, "")
		default:
			res, err = client.Resume(ctx, "")
		}
		if err != nil {
			return err
		}
		if opts.jsonOut {
			return printJSON(res)
		}
		fmt.Println(res.Message)
		return nil
	}

	var count int
	if _, err := config.Update(cfgPath, func(c *config.Config) error {
		var (
			n      int
			setErr error
		)
		if resolvedPath != "" {
			n, setErr = c.SetPausedByPath(resolvedPath, paused)
		} else {
			n, setErr = c.SetPaused("", paused)
		}
		if setErr != nil {
			return setErr
		}
		if n == 0 {
			return fmt.Errorf("no matching repository found")
		}
		count = n
		return nil
	}); err != nil {
		return err
	}
	action := "resumed"
	if paused {
		action = "paused"
	}
	if opts.jsonOut {
		return printJSON(map[string]any{"ok": true, "count": count, "action": action})
	}
	fmt.Printf("%s %d repo(s)\n", action, count)
	return nil
}

func newSyncCmd(opts *cliOptions) *cobra.Command {
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "sync [repo]",
		Short: "Run an immediate sync cycle (or --dry-run preview) for one repo or all repos",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			target := ""
			if len(args) > 0 {
				target = args[0]
			}

			cfgPath, cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			if len(cfg.Repos) == 0 {
				if opts.jsonOut {
					return printJSON(ipc.SyncResponse{Results: []ipc.SyncItem{}})
				}
				fmt.Println("no repositories registered")
				return nil
			}

			var items []ipc.SyncItem
			if dryRun {
				var selected []config.RepoConfig
				if target == "" {
					selected = cfg.Repos
				} else {
					_, repo, err := cfg.FindRepo(target)
					if err != nil {
						return err
					}
					selected = []config.RepoConfig{*repo}
				}
				s := syncer.New(gitexec.NewRunner())
				for _, repo := range selected {
					rep, syncErr := s.DryRun(ctx, repo, cfg)
					item := ipc.SyncItem{RepoName: repo.DisplayName(), Report: rep}
					if syncErr != nil {
						item.Error = syncErr.Error()
					}
					items = append(items, item)
				}
			} else {
				resolvedPath := ""
				var selected []config.RepoConfig
				if strings.TrimSpace(target) == "" {
					selected = cfg.Repos
				} else {
					_, repo, findErr := cfg.FindRepo(target)
					if findErr != nil {
						return findErr
					}
					resolvedPath = repo.Path
					selected = []config.RepoConfig{*repo}
				}
				client := ipc.NewClient(cfgPath)
				if _, pingErr := client.Ping(ctx); pingErr == nil {
					var (
						res ipc.SyncResponse
						err error
					)
					if resolvedPath != "" {
						res, err = client.SyncPath(ctx, resolvedPath)
					} else {
						res, err = client.Sync(ctx, "")
					}
					if err != nil {
						return err
					}
					items = res.Results
				} else {
					s := syncer.New(gitexec.NewRunner())
					for _, repo := range selected {
						rep, syncErr := s.SyncOnce(ctx, repo, cfg)
						item := ipc.SyncItem{RepoName: repo.DisplayName(), Report: rep}
						if syncErr != nil {
							item.Error = syncErr.Error()
						}
						items = append(items, item)
					}
				}
			}

			if opts.jsonOut {
				if err := printJSON(ipc.SyncResponse{Results: items}); err != nil {
					return err
				}
			} else {
				col := useColor(opts)
				for _, item := range items {
					rep := item.Report
					if dryRun {
						tag := colorize(col, stateColor(rep.State), "dry-run")
						fmt.Printf("[%s] %s (mode=%s): %s\n", tag, item.RepoName, rep.SyncMode, rep.Message)
						if rep.CommitMessage != "" {
							fmt.Printf("  commit msg: %s\n", rep.CommitMessage)
						}
						if len(rep.AddedLFSRules) > 0 {
							fmt.Printf("  lfs rules:  %s\n", strings.Join(rep.AddedLFSRules, "; "))
						}
						if len(rep.WouldCommitFiles) > 0 {
							fmt.Printf("  files:      %s\n", formatFilePreview(rep.WouldCommitFiles, 5))
						}
						if len(rep.SkippedOversized) > 0 {
							fmt.Printf("  skipped:    %s\n", formatFilePreview(rep.SkippedOversized, 5))
						}
						if len(rep.WouldRunHooks) > 0 {
							fmt.Printf("  hooks:      %s\n", strings.Join(rep.WouldRunHooks, ", "))
						}
					} else {
						stateStr := colorize(col, stateColor(rep.State), string(rep.State))
						fmt.Printf("[%s] %s: %s (committed=%d pulled=%t pushed=%t)\n",
							stateStr, item.RepoName, rep.Message, rep.CommittedFiles, rep.Pulled, rep.Pushed)
						if rep.CommitMessage != "" {
							fmt.Printf("  commit msg: %s\n", rep.CommitMessage)
						}
						if len(rep.HooksRun) > 0 {
							fmt.Printf("  hooks:      %s\n", strings.Join(rep.HooksRun, ", "))
						}
					}
					for _, w := range rep.Warnings {
						if _, err := fmt.Printf("  warning:    %s\n", w); err != nil {
							return err
						}
					}
					if item.Error != "" {
						fmt.Fprintf(os.Stderr, "  detail: %s\n", item.Error)
					}
				}
			}

			var failures int
			for _, item := range items {
				if item.Error != "" || item.Report.State == syncer.StateNeedsAttention {
					failures++
				}
			}
			if failures > 0 {
				return fmt.Errorf("%d repo(s) failed or need attention", failures)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview LFS rules, commit message, pull/push counts, and configured hooks (hooks are not executed) without modifying git state")
	return cmd
}

func formatFilePreview(files []string, limit int) string {
	if len(files) <= limit {
		return strings.Join(files, ", ")
	}
	return fmt.Sprintf("%s, +%d more", strings.Join(files[:limit], ", "), len(files)-limit)
}

func notifyReload(ctx context.Context, cfgPath string) (bool, error) {
	client := ipc.NewClient(cfgPath)
	if _, err := client.Ping(ctx); err != nil {
		return false, nil
	}
	if _, err := client.Reload(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func waitForDaemon(ctx context.Context, client *ipc.Client, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := client.Ping(ctx); err == nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(150 * time.Millisecond):
		}
	}
	return false
}

func stateColor(s syncer.RepoState) string {
	switch s {
	case syncer.StateSynced, syncer.StateIdle:
		return "green"
	case syncer.StateSyncing, syncer.StateOffline:
		return "amber"
	case syncer.StateNeedsAttention:
		return "red"
	default:
		return "grey"
	}
}
