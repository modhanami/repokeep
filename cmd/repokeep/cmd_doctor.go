package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/modhanami/repokeep/internal/gitexec"
	"github.com/modhanami/repokeep/internal/ipc"
	"github.com/modhanami/repokeep/internal/logging"
	"github.com/modhanami/repokeep/internal/service"
)

type doctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func newDoctorCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check git, git-lfs, identity, config, repos, remote auth, daemon, and login service",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			runner := gitexec.NewRunner()
			var checks []doctorCheck
			hasFailure := false

			addCheck := func(name string, ok bool, detail string) {
				checks = append(checks, doctorCheck{Name: name, OK: ok, Detail: detail})
				if !ok {
					hasFailure = true
				}
			}

			// 1. Tools
			vers, toolErr := runner.CheckTools(ctx)
			if toolErr != nil {
				addCheck("tools", false, toolErr.Error())
			} else {
				addCheck("git", true, vers.Git)
				addCheck("git-lfs", true, vers.GitLFS)
			}

			// 2. Global git identity
			userName, _ := runner.ConfigGet(ctx, "", "user.name")
			userEmail, _ := runner.ConfigGet(ctx, "", "user.email")
			if userName != "" && userEmail != "" {
				addCheck("git identity", true, fmt.Sprintf("%s <%s>", userName, userEmail))
			} else {
				addCheck("git identity", false, "global git user.name or user.email not set (commits may fail unless set per-repo)")
			}

			// 3. Config & per-repo checks
			cfgPath, cfg, cfgErr := loadConfig(opts)
			if cfgErr != nil {
				addCheck("config", false, cfgErr.Error())
			} else {
				addCheck("config", true, fmt.Sprintf("%s (%d repo(s))", cfgPath, len(cfg.Repos)))
				for _, r := range cfg.Repos {
					label := fmt.Sprintf("repo:%s", r.DisplayName())
					if !runner.IsGitRepo(ctx, r.Path) {
						addCheck(label, false, fmt.Sprintf("%s is not a git repository", r.Path))
						continue
					}
					lfsOK := runner.IsLFSInstalledLocal(ctx, r.Path)
					_, _, remoteErr := runner.RemoteRefExists(ctx, r.Path, r.Remote, r.Branch)
					if remoteErr != nil {
						addCheck(label, false, fmt.Sprintf("remote %q unreachable or auth failed: %v", r.Remote, remoteErr))
						continue
					}
					lfsNote := "LFS hooks OK"
					if !lfsOK {
						lfsNote = "LFS hooks missing (run: git lfs install --local)"
					}
					addCheck(label, lfsOK, fmt.Sprintf("%s (branch=%s remote=%s, %s)", r.Path, r.Branch, r.Remote, lfsNote))
				}
			}

			// 4. Daemon status
			if cfgPath != "" {
				if ping, err := ipc.NewClient(cfgPath).Ping(ctx); err == nil {
					addCheck("daemon", true, fmt.Sprintf("running (pid %d)", ping.PID))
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
					addCheck("logs", false, fmt.Sprintf("cannot create %s: %v", filepath.Dir(logPath), mkErr))
				} else {
					addCheck("logs", true, logPath)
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
				}
			}

			if hasFailure {
				return fmt.Errorf("one or more doctor checks failed")
			}
			return nil
		},
	}
}
