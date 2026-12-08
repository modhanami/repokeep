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
			if opts.jsonOut {
				return runStatusOnce(cmd.Context(), opts, false)
			}
			if len(cfg.Repos) == 0 {
				fmt.Printf("No repositories registered yet (config: %s).\n\n", cfgPath)
				return cmd.Help()
			}
			if err := runStatusOnce(cmd.Context(), opts, false); err != nil {
				return err
			}
			fmt.Println()
			return cmd.Help()
		},
	}

	root.PersistentFlags().StringVar(&opts.configPath, "config", "", "path to config.toml (overrides REPOKEEP_CONFIG)")
	root.PersistentFlags().BoolVar(&opts.jsonOut, "json", false, "output machine-readable JSON")
	root.PersistentFlags().BoolVar(&opts.noColor, "no-color", false, "disable ANSI color output")
	root.PersistentFlags().BoolVarP(&opts.verbose, "verbose", "v", false, "verbose output")

	const (
		groupRepos   = "repos"
		groupObserve = "observe"
		groupConfig  = "config"
		groupDaemon  = "daemon"
	)

	root.AddGroup(
		&cobra.Group{ID: groupRepos, Title: "Repositories & Sync:"},
		&cobra.Group{ID: groupObserve, Title: "Observability & Diagnostics:"},
		&cobra.Group{ID: groupConfig, Title: "Configuration & Conflicts:"},
		&cobra.Group{ID: groupDaemon, Title: "Daemon, Service & Shell:"},
	)
	root.SetCompletionCommandGroupID(groupDaemon)

	addGrouped := func(groupID string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = groupID
			root.AddCommand(c)
		}
	}

	addGrouped(groupRepos,
		newAddCmd(opts),
		newRemoveCmd(opts),
		newPauseCmd(opts),
		newResumeCmd(opts),
		newSyncCmd(opts),
	)
	addGrouped(groupObserve,
		newStatusCmd(opts),
		newLogsCmd(opts),
		newDoctorCmd(opts),
		newVersionCmd(opts),
	)
	addGrouped(groupConfig,
		newConfigCmd(opts),
		newConflictsCmd(opts),
	)
	addGrouped(groupDaemon,
		newStartCmd(opts),
		newStopCmd(opts),
		newRestartCmd(opts),
		newDaemonCmd(opts),
		newServiceCmd(opts),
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
