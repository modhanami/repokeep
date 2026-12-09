package main

import (
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/modhanami/repokeep/internal/config"
	"github.com/modhanami/repokeep/internal/gitexec"
	"github.com/modhanami/repokeep/internal/syncer"
)

func newConflictsCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "conflicts",
		Short: "Inspect and resolve sync-conflict/* branches",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runConflictsList(cmd, opts, "")
		},
	}

	listCmd := &cobra.Command{
		Use:   "list [repo]",
		Short: "List unresolved sync-conflict branches",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := ""
			if len(args) > 0 {
				target = args[0]
			}
			return runConflictsList(cmd, opts, target)
		},
	}

	var patch bool
	diffCmd := &cobra.Command{
		Use:   "diff <repo> [branch]",
		Short: "Show diff between the pinned branch and a conflict branch",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			_, repo, err := cfg.FindRepo(args[0])
			if err != nil {
				return err
			}
			branchArg := ""
			if len(args) > 1 {
				branchArg = args[1]
			}
			runner := gitexec.NewRunner()
			branch, err := syncer.ResolveConflictBranch(cmd.Context(), runner, *repo, branchArg)
			if err != nil {
				return err
			}
			out, err := syncer.DiffConflict(cmd.Context(), runner, *repo, branch, patch)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return printJSON(map[string]any{
					"repo":   repo.DisplayName(),
					"path":   repo.Path,
					"branch": branch,
					"patch":  patch,
					"diff":   out,
				})
			}
			fmt.Print(out)
			return nil
		},
	}
	diffCmd.Flags().BoolVarP(&patch, "patch", "p", false, "show full patch diff instead of --stat")

	keepRemoteCmd := &cobra.Command{
		Use:     "keep-remote <repo> [branch]",
		Aliases: []string{"drop"},
		Short:   "Keep remote changes and delete the conflict branch locally and on remote",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			_, repo, err := cfg.FindRepo(args[0])
			if err != nil {
				return err
			}
			branchArg := ""
			if len(args) > 1 {
				branchArg = args[1]
			}
			runner := gitexec.NewRunner()
			branch, err := syncer.ResolveConflictBranch(cmd.Context(), runner, *repo, branchArg)
			if err != nil {
				return err
			}
			if err := syncer.ResolveKeepRemote(cmd.Context(), runner, *repo, branch); err != nil {
				return err
			}
			fmt.Printf("kept remote state and deleted conflict branch %s\n", branch)
			return nil
		},
	}

	keepLocalCmd := &cobra.Command{
		Use:   "keep-local <repo> [branch]",
		Short: "Apply the conflict branch's files onto the pinned branch, commit, push, and clean up",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, cfg, err := loadConfig(opts)
			if err != nil {
				return err
			}
			_, repo, err := cfg.FindRepo(args[0])
			if err != nil {
				return err
			}
			branchArg := ""
			if len(args) > 1 {
				branchArg = args[1]
			}
			runner := gitexec.NewRunner()
			branch, err := syncer.ResolveConflictBranch(cmd.Context(), runner, *repo, branchArg)
			if err != nil {
				return err
			}
			if err := syncer.ResolveKeepLocal(cmd.Context(), runner, *repo, branch); err != nil {
				return err
			}
			fmt.Printf("applied local changes from %s onto %s, pushed, and cleaned up\n", branch, repo.Branch)
			return nil
		},
	}

	cmd.AddCommand(listCmd, diffCmd, keepRemoteCmd, keepLocalCmd)
	return cmd
}

func runConflictsList(cmd *cobra.Command, opts *cliOptions, target string) error {
	_, cfg, err := loadConfig(opts)
	if err != nil {
		return err
	}
	repos := cfg.Repos
	if target != "" {
		_, repo, err := cfg.FindRepo(target)
		if err != nil {
			return err
		}
		repos = []config.RepoConfig{*repo}
	}

	conflicts, err := syncer.ListConflicts(cmd.Context(), gitexec.NewRunner(), repos)
	if err != nil {
		return err
	}
	if opts.jsonOut {
		if conflicts == nil {
			conflicts = []syncer.ConflictInfo{}
		}
		return printJSON(conflicts)
	}
	if len(conflicts) == 0 {
		fmt.Println("no unresolved sync-conflict branches")
		return nil
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tBRANCH\tSUMMARY")
	for _, c := range conflicts {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", c.RepoName, c.Branch, c.Summary)
	}
	return tw.Flush()
}
