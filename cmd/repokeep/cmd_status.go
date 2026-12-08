package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/modhanami/repokeep/internal/gitexec"
	"github.com/modhanami/repokeep/internal/ipc"
	"github.com/modhanami/repokeep/internal/logging"
	"github.com/modhanami/repokeep/internal/service"
	"github.com/modhanami/repokeep/internal/syncer"
)

func newStatusCmd(opts *cliOptions) *cobra.Command {
	var (
		watch    bool
		interval time.Duration
	)

	cmd := &cobra.Command{
		Use:     "status",
		Aliases: []string{"st"},
		Short:   "Show daemon status, watched repositories, and sync state",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !watch {
				return runStatusOnce(cmd.Context(), opts, false)
			}
			if interval < 500*time.Millisecond {
				interval = 500 * time.Millisecond
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			ticker := time.NewTicker(interval)
			defer ticker.Stop()

			for {
				if err := runStatusOnce(ctx, opts, true); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
				}
			}
		},
	}

	cmd.Flags().BoolVarP(&watch, "watch", "w", false, "live-refresh status in the terminal")
	cmd.Flags().DurationVar(&interval, "interval", 2*time.Second, "refresh interval for --watch")
	return cmd
}

func runStatusOnce(ctx context.Context, opts *cliOptions, clearScreen bool) error {
	cfgPath, cfg, err := loadConfig(opts)
	if err != nil {
		return err
	}

	client := ipc.NewClient(cfgPath)
	var (
		daemonRunning bool
		statusResp    ipc.StatusResponse
	)
	if resp, err := client.Status(ctx); err == nil {
		daemonRunning = true
		statusResp = resp
	} else {
		// Offline fallback: inspect config + local git status directly.
		runner := gitexec.NewRunner()
		logPath, _ := logging.DefaultLogPath()
		statusResp = ipc.StatusResponse{
			ConfigPath:       cfgPath,
			LogPath:          logPath,
			ServiceInstalled: service.IsInstalled(),
			Repos:            make([]ipc.RepoStatus, 0, len(cfg.Repos)),
		}
		for _, r := range cfg.Repos {
			cur, err := runner.CurrentBranch(ctx, r.Path)
			if err != nil {
				cur = "ERR"
			} else if cur == "" {
				cur = "(detached)"
			}
			dirty := 0
			if entries, err := runner.StatusPaths(ctx, r.Path); err == nil {
				dirty = len(entries)
			}
			ahead, behind, _ := runner.AheadBehind(ctx, r.Path, r.Remote, r.Branch)
			conflicts, _ := runner.ConflictBranches(ctx, r.Path)

			st := syncer.StateIdle
			msg := "daemon stopped"
			if r.Paused {
				st = syncer.StatePaused
				msg = "paused"
			}
			statusResp.Repos = append(statusResp.Repos, ipc.RepoStatus{
				Name:             r.DisplayName(),
				Path:             r.Path,
				Branch:           r.Branch,
				CurrentBranch:    cur,
				Remote:           r.Remote,
				Paused:           r.Paused,
				State:            st,
				Color:            stateColor(st),
				Message:          msg,
				ConflictBranches: conflicts,
				Ahead:            ahead,
				Behind:           behind,
				DirtyCount:       dirty,
			})
		}
	}

	if opts.jsonOut {
		return printJSON(map[string]any{
			"daemon_running": daemonRunning,
			"status":         statusResp,
		})
	}

	if clearScreen {
		fmt.Print("\x1b[H\x1b[2J")
	}

	col := useColor(opts)
	daemonLabel := colorize(col, "red", "stopped")
	if daemonRunning {
		uptime := time.Since(statusResp.StartedAt).Round(time.Second)
		daemonLabel = colorize(col, "green", fmt.Sprintf("running (pid %d, up %s)", statusResp.PID, uptime))
	}
	autoLabel := colorize(col, "grey", "off")
	if statusResp.ServiceInstalled {
		autoLabel = colorize(col, "green", "on")
	}
	fmt.Printf("Daemon: %s   Auto-start: %s   Repos: %d\n\n", daemonLabel, autoLabel, len(statusResp.Repos))

	if len(statusResp.Repos) == 0 {
		fmt.Println("no repositories registered (run: repokeep add .)")
		return nil
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tBRANCH\tSTATE\tSYNC\tDIRTY\tLAST SYNC\tDETAIL")
	for _, r := range statusResp.Repos {
		branchStr := r.Branch
		if r.CurrentBranch != "" && r.CurrentBranch != r.Branch {
			branchStr = fmt.Sprintf("%s (on %s)", r.Branch, r.CurrentBranch)
		}
		stateStr := colorize(col, r.Color, string(r.State))
		aheadBehind := fmt.Sprintf("↑%d ↓%d", r.Ahead, r.Behind)
		lastSync := "-"
		if r.LastSyncAt != nil {
			lastSync = formatRelativeTime(*r.LastSyncAt)
		}
		detail := r.Message
		if len(r.ConflictBranches) > 0 {
			detail = fmt.Sprintf("conflicts: %s", strings.Join(r.ConflictBranches, ", "))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			r.Name, branchStr, stateStr, aheadBehind, r.DirtyCount, lastSync, detail)
	}
	return tw.Flush()
}

func formatRelativeTime(t time.Time) string {
	d := time.Since(t)
	if d < time.Minute {
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return t.Format("2006-01-02")
}

func newLogsCmd(opts *cliOptions) *cobra.Command {
	var (
		follow bool
		tail   int
	)

	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Show or live-tail daemon logs",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfgPath, _, err := loadConfig(opts)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			client := ipc.NewClient(cfgPath)
			if _, pingErr := client.Ping(ctx); pingErr == nil {
				if follow {
					return client.StreamLogs(ctx, tail, func(e logging.Entry) {
						if opts.jsonOut {
							_ = printJSON(e)
						} else {
							fmt.Println(e.Format())
						}
					})
				}
				entries, err := client.Logs(ctx, tail)
				if err != nil {
					return err
				}
				if opts.jsonOut {
					return printJSON(entries)
				}
				for _, e := range entries {
					fmt.Println(e.Format())
				}
				return nil
			}

			// Fallback: read from rotating log file when daemon is not running.
			logPath, err := logging.DefaultLogPath()
			if err != nil {
				return err
			}
			lines, err := logging.ReadTail(logPath, tail)
			if err != nil {
				if os.IsNotExist(err) {
					fmt.Printf("no log file yet (%s)\n", logPath)
					return nil
				}
				return err
			}
			if opts.jsonOut {
				return printJSON(lines)
			}
			for _, line := range lines {
				fmt.Println(line)
			}
			return nil
		},
	}

	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream live log entries from running daemon")
	cmd.Flags().IntVarP(&tail, "tail", "n", 50, "number of recent log lines to show")
	return cmd
}
