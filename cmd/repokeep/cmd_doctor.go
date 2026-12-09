package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/gitexec"
	"github.com/modhanami/repokeep/internal/ipc"
	"github.com/modhanami/repokeep/internal/logging"
	"github.com/modhanami/repokeep/internal/service"
)

type doctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

func newDoctorCmd(opts *cliOptions) *cobra.Command {
	var fix bool

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check git, git-lfs, identity, config, repos, remote auth, daemon, and login service",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			runner := gitexec.NewRunner()
			var checks []doctorCheck
			hasFailure := false
			hasFixable := false

			addCheck := func(name string, ok bool, detail, hint string) {
				checks = append(checks, doctorCheck{Name: name, OK: ok, Detail: detail, Hint: hint})
				if !ok {
					hasFailure = true
				}
			}

			// 1. Tools (git + git-lfs) with exact OS-specific install hints
			vers, toolErr := runner.CheckTools(ctx)
			if toolErr != nil {
				if vers.Git == "" {
					addCheck("git", false, toolErr.Error(), gitInstallHint())
				} else {
					addCheck("git", true, vers.Git, "")
					addCheck("git-lfs", false, toolErr.Error(), gitLFSInstallHint())
				}
			} else {
				addCheck("git", true, vers.Git, "")
				addCheck("git-lfs", true, vers.GitLFS, "")
			}

			// 2. Global git identity (auto-prompt with --fix when interactive TTY and not JSON mode)
			userName, nameErr := runner.ConfigGet(ctx, "", "user.name")
			userEmail, emailErr := runner.ConfigGet(ctx, "", "user.email")
			if nameErr != nil {
				addCheck("git identity", false, fmt.Sprintf("failed to read global git user.name: %v", nameErr), "")
			} else if emailErr != nil {
				addCheck("git identity", false, fmt.Sprintf("failed to read global git user.email: %v", emailErr), "")
			} else {
				if (userName == "" || userEmail == "") && fix && !opts.jsonOut && isStdinTTY() {
					reader := bufio.NewReader(os.Stdin)
					if userName == "" {
						fmt.Print("Enter global git user.name: ")
						if line, err := reader.ReadString('\n'); err == nil {
							val := strings.TrimSpace(line)
							if val != "" && runner.ConfigSetGlobal(ctx, "user.name", val) == nil {
								userName = val
							}
						}
					}
					if userEmail == "" {
						fmt.Print("Enter global git user.email: ")
						if line, err := reader.ReadString('\n'); err == nil {
							val := strings.TrimSpace(line)
							if val != "" && runner.ConfigSetGlobal(ctx, "user.email", val) == nil {
								userEmail = val
							}
						}
					}
				}
				if userName != "" && userEmail != "" {
					addCheck("git identity", true, fmt.Sprintf("%s <%s>", userName, userEmail), "")
				} else {
					hasFixable = true
					hint := `git config --global user.name "Your Name" && git config --global user.email "you@example.com"`
					if !fix {
						hint = "run `repokeep doctor --fix` or: " + hint
					}
					addCheck("git identity", false, "global git user.name or user.email not set", hint)
				}
			}

			// 3. Config & per-repo checks (including .repokeep.toml & LFS hooks)
			resolvedCfgPath, _ := config.ResolvePath(opts.configPath)
			cfgPath, cfg, cfgErr := loadConfig(opts)
			if cfgPath == "" {
				cfgPath = resolvedCfgPath
			}
			if cfgErr != nil {
				addCheck("config", false, cfgErr.Error(), "run `repokeep config edit` to fix syntax/validation errors")
			} else {
				addCheck("config", true, fmt.Sprintf("%s (%d repo(s))", cfgPath, len(cfg.Repos)), "")
				for _, r := range cfg.Repos {
					label := fmt.Sprintf("repo:%s", r.DisplayName())
					if !runner.IsGitRepo(ctx, r.Path) {
						addCheck(label, false, fmt.Sprintf("%s is not a git repository", r.Path), "")
						continue
					}

					// Validate optional repo-local .repokeep.toml if present or unreadable.
					_, _, hasLocal, localErr := cfg.ResolveEffective(r)
					localLabel := fmt.Sprintf("local:%s", r.DisplayName())
					if localErr != nil {
						addCheck(localLabel, false, localErr.Error(), "fix "+filepath.Join(r.Path, config.RepoConfigFileName))
					} else if hasLocal {
						addCheck(localLabel, true, config.RepoConfigFileName+" valid", "")
					}

					lfsOK := runner.IsLFSInstalledLocal(ctx, r.Path)
					lfsFixed := false
					if !lfsOK && fix && toolErr == nil {
						if err := runner.EnsureLFSLocal(ctx, r.Path); err == nil {
							lfsOK = runner.IsLFSInstalledLocal(ctx, r.Path)
							lfsFixed = lfsOK
						}
					}

					_, _, remoteErr := runner.RemoteRefExists(ctx, r.Path, r.Remote, r.Branch)
					if remoteErr != nil {
						addCheck(label, false, fmt.Sprintf("remote %q unreachable or auth failed: %v", r.Remote, remoteErr), "")
						continue
					}
					lfsNote := "LFS hooks OK"
					hint := ""
					if lfsFixed {
						lfsNote = "FIXED: installed local Git LFS hooks"
					} else if !lfsOK {
						hasFixable = true
						lfsNote = "LFS hooks missing"
						hint = fmt.Sprintf("run `repokeep doctor --fix` or `git -C %q lfs install --local`", r.Path)
					}
					addCheck(label, lfsOK, fmt.Sprintf("%s (branch=%s remote=%s, %s)", r.Path, r.Branch, r.Remote, lfsNote), hint)
				}
			}

			// 4. Daemon status
			if cfgPath != "" {
				if ping, err := ipc.NewClient(cfgPath).Ping(ctx); err == nil {
					addCheck("daemon", true, fmt.Sprintf("running (pid %d)", ping.PID), "")
				} else {
					checks = append(checks, doctorCheck{Name: "daemon", OK: true, Detail: "stopped (run `repokeep start`)"})
				}
			}

			// 5. Login service
			if svcStatus, svcErr := service.Status(); svcErr != nil {
				checks = append(checks, doctorCheck{Name: "service", OK: true, Detail: svcErr.Error()})
			} else {
				checks = append(checks, doctorCheck{Name: "service", OK: true, Detail: svcStatus})
			}

			// 6. Log directory writability
			if logPath, err := logging.DefaultLogPath(); err == nil {
				if mkErr := os.MkdirAll(filepath.Dir(logPath), 0o755); mkErr != nil {
					addCheck("logs", false, fmt.Sprintf("cannot create %s: %v", filepath.Dir(logPath), mkErr), "")
				} else {
					addCheck("logs", true, logPath, "")
				}
			}

			if opts.jsonOut {
				if err := printJSON(checks); err != nil {
					return err
				}
			} else {
				col := useColor(opts)
				for _, c := range checks {
					badge := colorize(col, "green", "OK  ")
					if !c.OK {
						badge = colorize(col, "red", "FAIL")
					}
					fmt.Printf("[%s] %-16s %s\n", badge, c.Name, c.Detail)
					if !c.OK && c.Hint != "" {
						fmt.Printf("       hint: %s\n", c.Hint)
					}
				}
				if hasFixable && !fix {
					fmt.Println("\nTip: run `repokeep doctor --fix` to fix local git/LFS setup automatically.")
				}
			}

			if hasFailure {
				return fmt.Errorf("one or more doctor checks failed")
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&fix, "fix", false, "automatically install missing local Git LFS hooks and prompt for missing git identity")
	return cmd
}

func isStdinTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func gitInstallHint() string {
	switch runtime.GOOS {
	case "windows":
		return "install Git for Windows (includes git-lfs): winget install -e --id Git.Git"
	case "darwin":
		return "install Git: xcode-select --install (or brew install git)"
	default:
		return "install git 2.13+ via your system package manager"
	}
}

func gitLFSInstallHint() string {
	switch runtime.GOOS {
	case "windows":
		return "install Git LFS: winget install -e --id GitHub.GitLFS"
	case "darwin":
		return "install Git LFS: brew install git-lfs"
	default:
		return "install git-lfs 2.1+ via your system package manager"
	}
}
