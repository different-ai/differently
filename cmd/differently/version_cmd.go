package main

import (
	"fmt"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/version"
)

// versionAnswer is what differently version says with -o json.
type versionAnswer struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Go      string `json:"go"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// versionCmd is differently version: what --version prints, as a command
// too, because agents try the command first.
func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show this CLI's version (also --version)",
		Long: `Version prints this CLI's release version, the commit it was built from,
and the Go version, system and architecture it was built for. With -o json
it prints {version, commit, go, os, arch}. It reads nothing else and needs
no server.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a := versionAnswer{Version: version.Version, Commit: version.Commit, Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
			if flagOutput == "json" {
				return writeJSON(cmd.OutOrStdout(), a)
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "differently version %s (commit %s, %s %s/%s)\n", a.Version, a.Commit, a.Go, a.OS, a.Arch)
			return err
		},
	}
}
