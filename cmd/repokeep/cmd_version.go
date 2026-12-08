package main

import (
	"fmt"
	"runtime/debug"

	"github.com/spf13/cobra"
)

// version can be overridden at build time via -ldflags "-X main.version=v1.2.3".
var version = "dev"

func newVersionCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print repokeep version and build revision",
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.jsonOut {
				return printJSON(map[string]string{"version": buildVersion()})
			}
			fmt.Println(buildVersion())
			return nil
		},
	}
}

func buildVersion() string {
	v := version
	if v == "" {
		v = "dev"
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "repokeep " + v
	}
	var rev string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "repokeep " + v
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		rev += "-dirty"
	}
	return fmt.Sprintf("repokeep %s (%s)", v, rev)
}
