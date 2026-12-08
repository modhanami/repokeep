package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/modhanami/repokeep/internal/config"
)

func newConfigCmd(opts *cliOptions) *cobra.Command {
	var repoTarget string

	cmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect and update repokeep configuration",
	}
	cmd.PersistentFlags().StringVar(&repoTarget, "repo", "", "target repository (path, alias, or folder name) for per-repo overrides")

	cmd.AddCommand(
		&cobra.Command{
			Use:   "path",
			Short: "Print the active config.toml path",
			RunE: func(cmd *cobra.Command, args []string) error {
				p, err := config.ResolvePath(opts.configPath)
				if err != nil {
					return err
				}
				fmt.Println(p)
				return nil
			},
		},
		&cobra.Command{
			Use:   "show",
			Short: "Show effective global or per-repo configuration",
			RunE: func(cmd *cobra.Command, args []string) error {
				cfgPath, cfg, err := loadConfig(opts)
				if err != nil {
					return err
				}
				if repoTarget != "" {
					_, repo, err := cfg.FindRepo(repoTarget)
					if err != nil {
						return err
					}
					if opts.jsonOut {
						return printJSON(map[string]any{
							"repo":      repo,
							"effective": cfg.EffectiveFor(*repo),
						})
					}
					fmt.Printf("Repo: %s (%s)\n", repo.DisplayName(), repo.Path)
					tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
					fmt.Fprintln(tw, "KEY\tVALUE\tSOURCE")
					for _, spec := range config.RepoKeys() {
						val, isSet, _ := config.GetValue(cfg, repoTarget, spec.Name)
						src := "inherited"
						if isSet {
							src = "repo"
						}
						fmt.Fprintf(tw, "%s\t%s\t%s\n", spec.Name, formatConfigVal(val), src)
					}
					return tw.Flush()
				}

				if opts.jsonOut {
					return printJSON(cfg)
				}
				fmt.Printf("Config file: %s\n\n", cfgPath)
				tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "KEY\tVALUE")
				for _, spec := range config.GlobalKeys() {
					val, _, _ := config.GetValue(cfg, "", spec.Name)
					fmt.Fprintf(tw, "%s\t%s\n", spec.Name, formatConfigVal(val))
				}
				if err := tw.Flush(); err != nil {
					return err
				}
				fmt.Printf("\nRegistered repos: %d\n", len(cfg.Repos))
				return nil
			},
		},
		&cobra.Command{
			Use:   "get <key>",
			Short: "Read a single config key",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				_, cfg, err := loadConfig(opts)
				if err != nil {
					return err
				}
				val, _, err := config.GetValue(cfg, repoTarget, args[0])
				if err != nil {
					return err
				}
				if opts.jsonOut {
					return printJSON(val)
				}
				fmt.Println(formatConfigVal(val))
				return nil
			},
		},
		&cobra.Command{
			Use:   "set <key> <value>",
			Short: "Set a global or per-repo config key and reload the daemon",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				cfgPath, cfg, err := loadConfig(opts)
				if err != nil {
					return err
				}
				if err := config.SetValue(&cfg, repoTarget, args[0], args[1]); err != nil {
					return err
				}
				if err := config.Save(cfgPath, cfg); err != nil {
					return err
				}
				notifyReloadBestEffort(cmd.Context(), cfgPath)
				if repoTarget != "" {
					fmt.Printf("set [%s] %s = %s\n", repoTarget, args[0], args[1])
				} else {
					fmt.Printf("set %s = %s\n", args[0], args[1])
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "add <list-key> <item>",
			Short: "Add an item to a list key (lfs_extensions, ignore_globs, extra_ignore_globs)",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				cfgPath, cfg, err := loadConfig(opts)
				if err != nil {
					return err
				}
				added, err := config.ListAdd(&cfg, repoTarget, args[0], args[1])
				if err != nil {
					return err
				}
				if !added {
					fmt.Printf("%s already contains %q\n", args[0], args[1])
					return nil
				}
				if err := config.Save(cfgPath, cfg); err != nil {
					return err
				}
				notifyReloadBestEffort(cmd.Context(), cfgPath)
				fmt.Printf("added %q to %s\n", args[1], args[0])
				return nil
			},
		},
		&cobra.Command{
			Use:   "remove <list-key> <item>",
			Short: "Remove an item from a list key",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				cfgPath, cfg, err := loadConfig(opts)
				if err != nil {
					return err
				}
				removed, err := config.ListRemove(&cfg, repoTarget, args[0], args[1])
				if err != nil {
					return err
				}
				if !removed {
					return fmt.Errorf("%q not found in %s", args[1], args[0])
				}
				if err := config.Save(cfgPath, cfg); err != nil {
					return err
				}
				notifyReloadBestEffort(cmd.Context(), cfgPath)
				fmt.Printf("removed %q from %s\n", args[1], args[0])
				return nil
			},
		},
		&cobra.Command{
			Use:   "reset [key]",
			Short: "Reset one key or all keys back to defaults",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				key := ""
				if len(args) > 0 {
					key = args[0]
				}
				cfgPath, cfg, err := loadConfig(opts)
				if err != nil {
					return err
				}
				if err := config.ResetValue(&cfg, repoTarget, key); err != nil {
					return err
				}
				if err := config.Save(cfgPath, cfg); err != nil {
					return err
				}
				notifyReloadBestEffort(cmd.Context(), cfgPath)
				if key == "" {
					fmt.Println("reset configuration to defaults")
				} else {
					fmt.Printf("reset %s to default\n", key)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "edit",
			Short: "Open config.toml in your editor, validate on exit, and reload daemon",
			RunE: func(cmd *cobra.Command, args []string) error {
				cfgPath, cfg, err := loadConfig(opts)
				if err != nil {
					return err
				}
				if _, statErr := os.Stat(cfgPath); os.IsNotExist(statErr) {
					if err := config.Save(cfgPath, cfg); err != nil {
						return err
					}
				}
				editor := os.Getenv("VISUAL")
				if editor == "" {
					editor = os.Getenv("EDITOR")
				}
				var editCmd *exec.Cmd
				if editor != "" {
					parts := strings.Fields(editor)
					editCmd = exec.Command(parts[0], append(parts[1:], cfgPath)...)
				} else if runtime.GOOS == "windows" {
					editCmd = exec.Command("notepad.exe", cfgPath)
				} else if runtime.GOOS == "darwin" {
					editCmd = exec.Command("open", "-W", "-t", cfgPath)
				} else {
					editCmd = exec.Command("vi", cfgPath)
				}
				editCmd.Stdin = os.Stdin
				editCmd.Stdout = os.Stdout
				editCmd.Stderr = os.Stderr
				if err := editCmd.Run(); err != nil {
					return fmt.Errorf("editor failed: %w", err)
				}
				if _, err := config.Load(cfgPath); err != nil {
					return fmt.Errorf("edited config is invalid: %w", err)
				}
				notifyReloadBestEffort(cmd.Context(), cfgPath)
				fmt.Println("config validated and reloaded")
				return nil
			},
		},
	)

	return cmd
}

func formatConfigVal(v any) string {
	switch x := v.(type) {
	case []string:
		return "[" + strings.Join(x, ", ") + "]"
	default:
		return fmt.Sprintf("%v", x)
	}
}
