package main

import (
	"fmt"
	"math"
	"strconv"

	"github.com/spf13/cobra"
)

// Published on-demand Linux rates checked 2026-12-04. The provider sources and
// exclusions are in docs/guides/infrastructure-file.md. Match the actual SKU,
// including overrides, so an unfamiliar machine never inherits a size-class price.
type clusterRates struct {
	region, tier string
	management   float64
	hourly       map[string]float64
}

var referenceClusterRates = map[string]clusterRates{
	"aws":   {"us-east-1", "EKS standard support", .10, map[string]float64{"m6i.large": .096, "m6i.xlarge": .192, "m6i.2xlarge": .384}},
	"azure": {"eastus", "AKS Free tier", 0, map[string]float64{"Standard_D2s_v5": .096, "Standard_D4s_v5": .192, "Standard_D8s_v5": .384}},
	"gcp":   {"us-central1", "GKE Standard", .10, map[string]float64{"e2-standard-2": .06701142, "e2-standard-4": .13402284, "e2-standard-8": .26804568}},
}

type cloudEstimate struct {
	componentEstimate
	// Quantity is what is counted, Rate what each costs, and Basis the whole
	// calculation with what it leaves out.
	Quantity string `json:"quantity,omitempty"`
	Rate     string `json:"rate,omitempty"`
	Basis    string `json:"basis"`
}

func (f infraFile) clusterEstimate(t infraTarget) *cloudEstimate {
	rates := referenceClusterRates[t.Cloud]
	machine := f.machineType(t)
	hourly, ok := rates.hourly[machine]
	if !ok {
		return nil
	}
	nodes := f.Cluster.Nodes.Count
	topology := ""
	if t.Cloud == "gcp" && !infraZone.MatchString(t.Location) {
		nodes *= 3
		topology = fmt.Sprintf(" (%d per zone across 3 zones)", f.Cluster.Nodes.Count)
	}
	monthly := 730 * (float64(nodes)*hourly + rates.management)
	basis := fmt.Sprintf("%d × %s%s at USD %g/hour each plus USD %.2f/hour for %s. Assumes 730 hours using %s reference rates (Dec 2026). Excludes disks, networking, other services, discounts and tax.", nodes, machine, topology, hourly, rates.management, rates.tier, rates.region)
	e := referenceEstimate(monthly, basis)
	e.Quantity = fmt.Sprintf("%d × %s%s", nodes, machine, topology)
	e.Rate = fmt.Sprintf("USD %s/hour per node", strconv.FormatFloat(math.Round(hourly*10000)/10000, 'f', -1, 64))
	if rates.management > 0 {
		e.Rate += fmt.Sprintf(" + USD %.2f/hour %s", rates.management, rates.tier)
	}
	return e
}

func cloudEstimateCmd(load func(*cobra.Command) (infraFile, error), target *string) *cobra.Command {
	return &cobra.Command{Use: "estimate", Short: "Estimate monthly cluster compute at public reference rates, offline", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := load(cmd)
			if err != nil {
				return err
			}
			type row struct {
				Target   string         `json:"target"`
				Location string         `json:"location"`
				Machine  string         `json:"machine"`
				Estimate *cloudEstimate `json:"estimate"`
			}
			var rows []row
			for _, t := range f.Targets {
				if *target == "" || t.Name == *target {
					rows = append(rows, row{t.Name, t.Location, f.machineType(t), f.clusterEstimate(t)})
				}
			}
			if len(rows) == 0 {
				return fmt.Errorf("no target named %s in the file", *target)
			}
			if flagOutput == "json" {
				return cloudJSON(cmd.OutOrStdout(), rows)
			}
			for _, r := range rows {
				if r.Estimate == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "%s (%s): enter a rate for %s\n", r.Target, r.Location, r.Machine)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "%s (%s): about %s %s/month\n  %s\n", r.Target, r.Location, r.Estimate.Currency, r.Estimate.Monthly, r.Estimate.Basis)
				}
			}
			return nil
		},
	}
}
