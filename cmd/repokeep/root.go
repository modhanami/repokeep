package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/modhanami/repokeep/internal/config"
)

type cliOptions struct {
	configPath string
	jsonOut    bool
	noColor    bool
	verbose    bool
}

func newRootCmd() *cobra.Command {
	opts := &cliOptions{}

	root := &cobra.Command{
		Use:           "repokeep",
		Short:         "Automatic background Git and Git LFS folder sync for macOS and Windows",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfgPath, cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			if len(cfg.Repos) == 0 && !opts.jsonOut {
				fmt.Println("repokeep - automatic background Git + Git LFS folder sync")
				fmt.Println()
				fmt.Println("No repositories registered yet. Quick start:")
				fmt.Println("  repokeep add .                 Register the current Git repo and start syncing")
				fmt.Println("  repokeep config show           View effective settings")
				fmt.Println("  repokeep doctor                Verify git, git-lfs, and login service")
				fmt.Println()
				fmt.Printf("Config: %s\n", cfgPath)
				fmt.Println("Run `repokeep help` for all commands.")
				return nil
			}
			if err := runStatusOnce(cmd.Context(), opts, false); err != nil {
				return err
			}
			if !opts.jsonOut {
				fmt.Println("\nTip: run `repokeep status -w` for live updates, `repokeep logs -f` to tail logs, or `repokeep help` for all commands.")
			}
			return nil
		},
	}

	root.PersistentFlags().StringVar(&opts.configPath, "config", "", "path to config.toml (overrides REPOKEEP_CONFIG)")
	root.PersistentFlags().BoolVar(&opts.jsonOut, "json", false, "output machine-readable JSON")
	root.PersistentFlags().BoolVar(&opts.noColor, "no-color", false, "disable ANSI color output")
	root.PersistentFlags().BoolVarP(&opts.verbose, "verbose", "v", false, "verbose output")

	root.AddCommand(
		newAddCmd(opts),
		newRemoveCmd(opts),
		newStatusCmd(opts),
		newLogsCmd(opts),
		newPauseCmd(opts),
		newResumeCmd(opts),
		newSyncCmd(opts),
		newConfigCmd(opts),
		newConflictsCmd(opts),
		newDoctorCmd(opts),
		newDaemonCmd(opts),
		newStartCmd(opts),
		newStopCmd(opts),
		newRestartCmd(opts),
		newServiceCmd(opts),
		newVersionCmd(opts),
	)

	return root
}

func loadConfig(opts *cliOptions) (string, config.Config, error) {
	cfgPath, err := config.ResolvePath(opts.configPath)
	if err != nil {
		return "", config.Config{}, err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return "", config.Config{}, err
	}
	return cfgPath, cfg, nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func useColor(opts *cliOptions) bool {
	if opts.noColor || opts.jsonOut || os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func colorize(enabled bool, color, text string) string {
	if !enabled {
		return text
	}
	switch strings.ToLower(color) {
	case "green":
		return "\x1b[32m" + text + "\x1b[0m"
	case "amber", "yellow":
		return "\x1b[33m" + text + "\x1b[0m"
	case "red":
		return "\x1b[31m" + text + "\x1b[0m"
	case "grey", "gray", "dim":
		return "\x1b[90m" + text + "\x1b[0m"
	case "cyan":
		return "\x1b[36m" + text + "\x1b[0m"
	case "bold":
		return "\x1b[1m" + text + "\x1b[0m"
	default:
		return text
	}
}
