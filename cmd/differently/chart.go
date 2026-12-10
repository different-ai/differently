package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
)

// differently chart check DIR reports where a Helm chart falls short of the
// chart contract (docs/stacks/chart-contract.md). It renders the chart with
// the helm on PATH and made-up values; it reads no cluster and no secret.

func chartCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "chart", Short: "Check a Helm chart against the chart contract"}
	var description string
	check := &cobra.Command{
		Use:   "check DIR",
		Short: "Report what a Helm chart is missing before Differently can deploy it",
		Long: `Report what a Helm chart is missing before Differently can deploy it.

DIR is the chart's folder, the one that holds Chart.yaml. The chart is rendered
with helm template, once for each profile and again with every part on, the way
Differently will deploy it: the Secret's name given, every bundled database and
cache switched off. Nothing is installed and no cluster is read.

The six items are in the chart contract: ` + docsBase + `stacks/chart-contract/
The command exits with status 1 when an item is not met.

It also says where the chart can run: on a Kubernetes cluster, which runs
whatever Helm renders, and on each cloud's container service (ECS on Fargate,
Cloud Run, Container Apps), with every object or value that keeps it off one.
Where it can run does not change the exit status: ` + docsBase + `stacks/platforms/`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := toolLook("helm"); err != nil {
				return errors.New("helm is not installed: the check renders the chart with helm template (https://helm.sh/docs/intro/install/)")
			}
			report, err := chart.Check(cmd.Context(), chart.Options{Dir: args[0], Description: description, Render: chart.Helm})
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				if err := writeJSON(cmd.OutOrStdout(), chartCheckAnswer(report, args[0])); err != nil {
					return err
				}
			} else {
				writeChartReport(cmd.OutOrStdout(), report)
			}
			if !report.Met {
				return errChartNotMet
			}
			return nil
		},
	}
	check.Flags().StringVar(&description, "description", "", "the description file, when it is not "+chart.DescriptionFile+" inside the chart")
	cmd.AddCommand(check)
	return cmd
}

// errChartNotMet makes the command exit 1 after the report said why.
var errChartNotMet = errors.New("the chart does not meet the chart contract yet")

func writeChartReport(out io.Writer, r *chart.Report) {
	fmt.Fprintf(out, "%s %s", r.Chart, r.Version)
	if r.AppVersion != "" {
		fmt.Fprintf(out, " (application %s)", r.AppVersion)
	}
	fmt.Fprintln(out)
	if r.Description != "" {
		fmt.Fprintf(out, "Described by %s\n", r.Description)
	}
	if len(r.Renders) > 0 {
		fmt.Fprintf(out, "Rendered with %s\n", strings.Join(r.Renders, "; "))
	}
	fmt.Fprintln(out)
	short := 0
	for _, it := range r.Items {
		if it.Status != chart.Met {
			short++
		}
		line := fmt.Sprintf("%d  %-49s %s", it.Number, it.Title, it.Status)
		if it.Summary != "" {
			line += ": " + it.Summary
		}
		fmt.Fprintln(out, line)
		for _, p := range it.Problems {
			fmt.Fprintf(out, "     - %s\n", p)
		}
		for _, n := range it.Notes {
			fmt.Fprintf(out, "     note: %s\n", n)
		}
	}
	fmt.Fprintln(out)
	if short == 0 {
		fmt.Fprintln(out, "The chart meets the contract.")
	} else {
		fmt.Fprintf(out, "%d of %d items are not met or could not be checked.\n", short, len(r.Items))
	}
	writeChartPlatforms(out, r)
}

// writeChartPlatforms says, for each platform, "can run" or why not.
func writeChartPlatforms(out io.Writer, r *chart.Report) {
	if len(r.Platforms) == 0 {
		return
	}
	fmt.Fprintf(out, "\nWhere it can run (%sstacks/platforms/):\n", docsBase)
	for _, f := range r.Platforms {
		state := "can run"
		if !f.Runs {
			state = "cannot run"
		}
		fmt.Fprintf(out, "  %-16s %s\n", f.Platform, state)
		for _, why := range f.Reasons {
			fmt.Fprintf(out, "     - %s\n", why)
		}
		for _, n := range f.Notes {
			fmt.Fprintf(out, "     note: %s\n", n)
		}
	}
}
