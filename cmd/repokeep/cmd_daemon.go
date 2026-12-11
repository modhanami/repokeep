package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/daemon"
	"github.com/modhanami/repokeep/internal/ipc"
	"github.com/modhanami/repokeep/internal/logging"
	"github.com/modhanami/repokeep/internal/service"
	"github.com/modhanami/repokeep/internal/tray"
)

func newDaemonCmd(opts *cliOptions) *cobra.Command {
	var noTray bool

	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Run the background watcher, sync loop, IPC server, and tray icon",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfgPath, _, err := loadConfig(opts)
			if err != nil {
				return err
			}
			autoHeadless := false
			if !noTray && runtime.GOOS == "linux" && !hasLinuxTraySession() {
				autoHeadless = true
				noTray = true
			}
			logPath, logPathErr := logging.DefaultLogPath()
			var mirror io.Writer
			if noTray {
				mirror = os.Stdout
			}
			var logger *logging.Logger
			var fileLogErr error
			if logPathErr != nil {
				fileLogErr = logPathErr
			} else {
				logger, fileLogErr = logging.New(logPath, mirror)
			}
			if fileLogErr != nil {
				fmt.Fprintf(os.Stderr, "warning: file logging disabled (%s): %v\n", logPath, fileLogErr)
				logger, _ = logging.New("", mirror)
				logger.Warn("", "file logging disabled (%s): %v", logPath, fileLogErr)
			}
			defer logger.Close()
			if autoHeadless {
				logger.Info("", "no graphical/D-Bus session detected; running daemon in headless mode")
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			if noTray {
				consoleUI := tray.NewConsoleUI(os.Stdout)
				d, err := daemon.New(daemon.Options{
					ConfigPath: cfgPath,
					Version:    buildVersion(),
					Logger:     logger,
					UI:         consoleUI,
					Notifier:   consoleUI,
					OnShutdown: stop,
				})
				if err != nil {
					return err
				}
				if err := d.Start(ctx); err != nil {
					if errors.Is(err, ipc.ErrAlreadyRunning) {
						return fmt.Errorf("repokeep daemon is already running (run `repokeep status`)")
					}
					return err
				}
				<-ctx.Done()
				d.Stop()
				return nil
			}

			runtime.LockOSThread()
			nativeUI := tray.NewNativeUI()
			d, err := daemon.New(daemon.Options{
				ConfigPath: cfgPath,
				Version:    buildVersion(),
				Logger:     logger,
				UI:         nativeUI,
				Notifier:   nativeUI,
				OnReposChanged: func(repos []config.RepoConfig) {
					nativeUI.SyncRepos(toTraySpecs(repos))
				},
				OnShutdown: func() {
					stop()
					nativeUI.Quit()
				},
			})
			if err != nil {
				return err
			}
			if err := d.Start(ctx); err != nil {
				if errors.Is(err, ipc.ErrAlreadyRunning) {
					return fmt.Errorf("repokeep daemon is already running (run `repokeep status`)")
				}
				return err
			}

			nativeUI.Run(ctx, toTraySpecs(d.Repos()), tray.NativeCallbacks{
				OnSyncRepo: func(repoPath string) {
					d.TriggerSyncRepo(repoPath)
				},
				OnTogglePauseRepo: func(repoPath string) {
					for _, r := range d.Repos() {
						if config.SamePath(r.Path, repoPath) {
							_, _ = d.SetPaused(ipc.TargetRequest{Path: r.Path}, !r.Paused)
							return
						}
					}
				},
				OnSyncAll: func() {
					d.TriggerSyncAll()
				},
				OnTogglePauseAll: func() bool {
					next := !d.AllPaused()
					_, _ = d.SetPaused(ipc.TargetRequest{}, next)
					return d.AllPaused()
				},
				OnToggleAutoStart: func(enable bool) error {
					if enable {
						exe, err := os.Executable()
						if err != nil {
							return err
						}
						svcCfg, err := serviceConfigArg(opts)
						if err != nil {
							return err
						}
						return service.Install(exe, svcCfg)
					}
					return service.Uninstall()
				},
				IsAutoStartEnabled: service.IsInstalled,
				ConfigPath:         cfgPath,
				LogPath:            logPath,
				OnQuit: func() {
					stop()
				},
			})

			stop()
			d.Stop()
			return nil
		},
	}

	cmd.Flags().BoolVar(&noTray, "no-tray", false, "run headless in console without system tray icon")
	return cmd
}

func newStartCmd(opts *cliOptions) *cobra.Command {
	var noTray bool
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the background repokeep daemon detached",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runStartDaemon(cmd.Context(), opts, noTray)
		},
	}
	cmd.Flags().BoolVar(&noTray, "no-tray", false, "start daemon without system tray icon")
	return cmd
}

func newStopCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the running repokeep daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runStopDaemon(cmd.Context(), opts)
		},
	}
}

func newRestartCmd(opts *cliOptions) *cobra.Command {
	var noTray bool
	cmd := &cobra.Command{
		Use:   "restart",
		Short: "Restart the background repokeep daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := runStopDaemon(cmd.Context(), opts); err != nil {
				return err
			}
			return runStartDaemon(cmd.Context(), opts, noTray)
		},
	}
	cmd.Flags().BoolVar(&noTray, "no-tray", false, "restart daemon without system tray icon")
	return cmd
}

func runStartDaemon(ctx context.Context, opts *cliOptions, noTray bool) error {
	cfgPath, _, err := loadConfig(opts)
	if err != nil {
		return err
	}
	client := ipc.NewClient(cfgPath)
	if ping, err := client.Ping(ctx); err == nil {
		fmt.Printf("repokeep daemon is already running (pid %d)\n", ping.PID)
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"daemon"}
	if noTray {
		args = append(args, "--no-tray")
	}
	if opts.configPath != "" {
		args = append(args, "--config", cfgPath)
	}
	if err := service.StartDetached(exe, args...); err != nil {
		return fmt.Errorf("failed to launch daemon: %w", err)
	}
	if !waitForDaemon(ctx, client, 3*time.Second) {
		return fmt.Errorf("daemon launched but did not respond to IPC ping within 3s (check `repokeep logs`)")
	}
	ping, _ := client.Ping(ctx)
	fmt.Printf("repokeep daemon started (pid %d)\n", ping.PID)
	return nil
}

func runStopDaemon(ctx context.Context, opts *cliOptions) error {
	cfgPath, err := config.ResolvePath(opts.configPath)
	if err != nil {
		return err
	}
	client := ipc.NewClient(cfgPath)
	ping, err := client.Ping(ctx)
	if err != nil {
		fmt.Println("repokeep daemon is not running")
		return nil
	}
	var ownsService bool
	var defaultCfgPath string
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		var ownsErr error
		ownsService, ownsErr = service.OwnsPID(ping.PID)
		if ownsErr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not check login service ownership: %v\n", ownsErr)
		}
		defaultCfgPath, _ = config.DefaultPath()
	}
	if _, err := client.Shutdown(ctx); err != nil {
		return err
	}
	// On macOS/Linux, stop the loaded login service only if it owns this daemon PID/config.
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if stopErr := service.StopLoaded(ping.PID, cfgPath, defaultCfgPath, ownsService); stopErr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not stop login service: %v\n", stopErr)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := client.Ping(ctx); err != nil {
			fmt.Println("repokeep daemon stopped")
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not stop within 3s after shutdown request")
}

func serviceConfigArg(opts *cliOptions) (string, error) {
	if strings.TrimSpace(opts.configPath) == "" && strings.TrimSpace(os.Getenv("REPOKEEP_CONFIG")) == "" {
		return "", nil
	}
	return config.ResolvePath(opts.configPath)
}

func newServiceCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Manage OS login auto-start service (install, uninstall, status)",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "install",
			Short: "Install OS login auto-start service",
			RunE: func(cmd *cobra.Command, args []string) error {
				exe, err := os.Executable()
				if err != nil {
					return err
				}
				svcCfg, err := serviceConfigArg(opts)
				if err != nil {
					return err
				}
				if err := service.Install(exe, svcCfg); err != nil {
					return err
				}
				fmt.Printf("installed login service for %s\n", exe)
				return nil
			},
		},
		&cobra.Command{
			Use:   "uninstall",
			Short: "Remove OS login auto-start service",
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := service.Uninstall(); err != nil {
					return err
				}
				fmt.Println("uninstalled login service")
				return nil
			},
		},
		&cobra.Command{
			Use:   "status",
			Short: "Show OS login auto-start service status",
			RunE: func(cmd *cobra.Command, args []string) error {
				st, err := service.Status()
				if err != nil {
					return err
				}
				if opts.jsonOut {
					return printJSON(map[string]any{
						"installed": service.IsInstalled(),
						"status":    st,
					})
				}
				fmt.Println(st)
				return nil
			},
		},
	)
	return cmd
}

func hasLinuxTraySession() bool {
	return hasLinuxTraySessionEnv(os.Getenv, os.Stat)
}

func hasLinuxTraySessionEnv(getenv func(string) string, stat func(string) (os.FileInfo, error)) bool {
	hasDisplay := strings.TrimSpace(getenv("DISPLAY")) != "" || strings.TrimSpace(getenv("WAYLAND_DISPLAY")) != ""
	if !hasDisplay {
		return false
	}
	if strings.TrimSpace(getenv("DBUS_SESSION_BUS_ADDRESS")) != "" {
		return true
	}
	if xdgRuntime := strings.TrimSpace(getenv("XDG_RUNTIME_DIR")); xdgRuntime != "" {
		if _, err := stat(filepath.Join(xdgRuntime, "bus")); err == nil {
			return true
		}
	}
	return false
}

func toTraySpecs(repos []config.RepoConfig) []tray.RepoMenuSpec {
	out := make([]tray.RepoMenuSpec, len(repos))
	for i, r := range repos {
		out[i] = tray.RepoMenuSpec{
			Name:   r.DisplayName(),
			Path:   r.Path,
			Paused: r.Paused,
		}
	}
	return out
}
