package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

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
				if opts.jsonOut {
					return printJSON(map[string]string{"path": p})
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
					eff, _, hasLocal, effErr := cfg.ResolveEffective(*repo)
					if opts.jsonOut {
						if effErr != nil {
							return effErr
						}
						return printJSON(map[string]any{
							"repo":             repo,
							"has_local_config": hasLocal,
							"effective":        eff,
						})
					}
					fmt.Printf("Repo: %s (%s)\n", repo.DisplayName(), repo.Path)
					if effErr != nil {
						fmt.Printf("Local config: %s (INVALID: %v)\n", config.RepoConfigFileName, effErr)
						return effErr
					}
					if hasLocal {
						fmt.Printf("Local config: %s (loaded)\n", config.RepoConfigFileName)
					}
					tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
					fmt.Fprintln(tw, "KEY\tVALUE\tSOURCE")
					for _, spec := range config.RepoKeys() {
						val, src, err := config.GetValueWithSource(cfg, repoTarget, spec.Name)
						if err != nil {
							return err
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
			Use:   "set <key=value>... | <key> <value>",
			Short: "Set one or more global or per-repo config keys and reload the daemon",
			Args:  cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				pairs, err := parseSetPairs(args)
				if err != nil {
					return err
				}
				cfgPath, err := config.ResolvePath(opts.configPath)
				if err != nil {
					return err
				}
				var resolvedRepoPath string
				cfg, err := config.Update(cfgPath, func(c *config.Config) error {
					if strings.TrimSpace(repoTarget) != "" {
						_, r, findErr := c.FindRepo(repoTarget)
						if findErr != nil {
							return findErr
						}
						resolvedRepoPath = r.Path
					}
					return config.SetValues(c, repoTarget, pairs)
				})
				if err != nil {
					return err
				}
				if _, reloadErr := notifyReload(cmd.Context(), cfgPath); reloadErr != nil {
					fmt.Fprintf(os.Stderr, "warning: config saved, but daemon reload failed: %v\n", reloadErr)
				}
				for _, p := range pairs {
					if repoTarget != "" {
						fmt.Printf("set [%s] %s = %s\n", repoTarget, p[0], p[1])
					} else {
						fmt.Printf("set %s = %s\n", p[0], p[1])
					}
					if strings.EqualFold(strings.TrimSpace(p[0]), "commit_message_template") {
						host, _ := os.Hostname()
						if host == "" {
							host = "laptop"
						}
						repoName := "notes"
						branch := "main"
						if resolvedRepoPath != "" {
							if _, r, err := cfg.FindRepo(resolvedRepoPath); err == nil {
								repoName = r.DisplayName()
								branch = r.Branch
							}
						}
						sample := config.RenderCommitMessage(p[1], config.CommitTemplateData{
							Host:   strings.ToLower(host),
							Repo:   repoName,
							Branch: branch,
							Files:  []string{"notes/todo.md", "assets/arch.png"},
							Now:    time.Now(),
						})
						fmt.Printf("  preview: %s\n", sample)
					}
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "add <list-key> <item>",
			Short: "Add an item to a list key (lfs_extensions, ignore_globs, extra_ignore_globs)",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				cfgPath, err := config.ResolvePath(opts.configPath)
				if err != nil {
					return err
				}
				var added bool
				if _, err := config.Update(cfgPath, func(c *config.Config) error {
					var addErr error
					added, addErr = config.ListAdd(c, repoTarget, args[0], args[1])
					return addErr
				}); err != nil {
					return err
				}
				if !added {
					fmt.Printf("%s already contains %q\n", args[0], args[1])
					return nil
				}
				if _, reloadErr := notifyReload(cmd.Context(), cfgPath); reloadErr != nil {
					fmt.Fprintf(os.Stderr, "warning: config saved, but daemon reload failed: %v\n", reloadErr)
				}
				fmt.Printf("added %q to %s\n", args[1], args[0])
				return nil
			},
		},
		&cobra.Command{
			Use:   "remove <list-key> <item>",
			Short: "Remove an item from a list key",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				cfgPath, err := config.ResolvePath(opts.configPath)
				if err != nil {
					return err
				}
				if _, err := config.Update(cfgPath, func(c *config.Config) error {
					removed, rmErr := config.ListRemove(c, repoTarget, args[0], args[1])
					if rmErr != nil {
						return rmErr
					}
					if !removed {
						return fmt.Errorf("%q not found in %s", args[1], args[0])
					}
					return nil
				}); err != nil {
					return err
				}
				if _, reloadErr := notifyReload(cmd.Context(), cfgPath); reloadErr != nil {
					fmt.Fprintf(os.Stderr, "warning: config saved, but daemon reload failed: %v\n", reloadErr)
				}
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
				cfgPath, err := config.ResolvePath(opts.configPath)
				if err != nil {
					return err
				}
				if _, err := config.Update(cfgPath, func(c *config.Config) error {
					return config.ResetValue(c, repoTarget, key)
				}); err != nil {
					return err
				}
				if _, reloadErr := notifyReload(cmd.Context(), cfgPath); reloadErr != nil {
					fmt.Fprintf(os.Stderr, "warning: config saved, but daemon reload failed: %v\n", reloadErr)
				}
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
				cfgPath, err := config.ResolvePath(opts.configPath)
				if err != nil {
					return err
				}
				if _, statErr := os.Stat(cfgPath); statErr != nil {
					if errors.Is(statErr, os.ErrNotExist) {
						if err := config.Save(cfgPath, config.DefaultConfig()); err != nil {
							return err
						}
					} else {
						return fmt.Errorf("stat config %s: %w", cfgPath, statErr)
					}
				}
				editor := strings.TrimSpace(os.Getenv("VISUAL"))
				if editor == "" {
					editor = strings.TrimSpace(os.Getenv("EDITOR"))
				}
				var editCmd *exec.Cmd
				if editor != "" {
					parts, parseErr := splitEditorCommand(editor)
					if parseErr != nil {
						return parseErr
					}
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
				reloaded, reloadErr := notifyReload(cmd.Context(), cfgPath)
				if reloadErr != nil {
					fmt.Fprintf(os.Stderr, "warning: config validated, but daemon reload failed: %v\n", reloadErr)
					return nil
				}
				if reloaded {
					fmt.Println("config validated and reloaded")
				} else {
					fmt.Println("config validated (daemon not running)")
				}
				return nil
			},
		},
	)

	return cmd
}

func splitEditorCommand(raw string) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("editor command is empty")
	}
	// If the entire string is an existing executable file path (e.g. unquoted path with spaces), use it directly.
	if info, err := os.Stat(s); err == nil && !info.IsDir() {
		return []string{s}, nil
	}
	var parts []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	hasToken := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '\'' && runtime.GOOS != "windows" && !inDouble:
			inSingle = !inSingle
			hasToken = true
		case ch == '"' && !inSingle:
			inDouble = !inDouble
			hasToken = true
		case ch == '\\' && !inSingle && i+1 < len(s) && (s[i+1] == '"' || (runtime.GOOS != "windows" && (s[i+1] == '\\' || s[i+1] == ' '))):
			i++
			cur.WriteByte(s[i])
			hasToken = true
		case (ch == ' ' || ch == '\t') && !inSingle && !inDouble:
			if hasToken {
				parts = append(parts, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in editor command %q", raw)
	}
	if hasToken {
		parts = append(parts, cur.String())
	}
	if len(parts) == 0 {
		return nil, errors.New("editor command is empty")
	}
	return parts, nil
}

func parseSetPairs(args []string) ([][2]string, error) {
	if len(args) == 2 && !strings.Contains(args[0], "=") {
		return [][2]string{{args[0], args[1]}}, nil
	}
	pairs := make([][2]string, 0, len(args))
	for _, arg := range args {
		eq := strings.IndexByte(arg, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("expected key=value (got %q); use `repokeep config set key value` or `repokeep config set k1=v1 k2=v2`", arg)
		}
		pairs = append(pairs, [2]string{arg[:eq], arg[eq+1:]})
	}
	return pairs, nil
}

func formatConfigVal(v any) string {
	switch x := v.(type) {
	case []string:
		return "[" + strings.Join(x, ", ") + "]"
	default:
		return fmt.Sprintf("%v", x)
	}
}
