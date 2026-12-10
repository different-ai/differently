package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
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

// estimatePart is one thing a target adds to the month: its cluster, the
// network cloud apply creates for a target without one, or what a stack
// on the cloud's container service runs. Missing says why a part has no
// price here: it is never guessed.
type estimatePart struct {
	// Part is cluster, network, compute or balancer; Stack is the stack a
	// compute or balancer part is for.
	Part     string         `json:"part"`
	Stack    string         `json:"stack,omitempty"`
	Title    string         `json:"title"`
	Estimate *cloudEstimate `json:"estimate,omitempty"`
	Missing  string         `json:"missing,omitempty"`
}

// targetEstimate is what one target adds to the month at reference rates,
// placed as differently cloud apply places it.
type targetEstimate struct {
	Target   string `json:"target"`
	Location string `json:"location"`
	// Cluster is whether the target gets a Kubernetes cluster, and Why the
	// rule that says so ("" for the older infrastructure.yaml, where every
	// target has one). Machine is the cluster's node type.
	Cluster bool           `json:"cluster"`
	Why     string         `json:"why,omitempty"`
	Machine string         `json:"machine,omitempty"`
	Parts   []estimatePart `json:"parts"`
	// Estimate is the sum of the parts that have a price, nil when none
	// has. With a part Missing it is a subtotal.
	Estimate *cloudEstimate `json:"estimate"`
	// LeavesOut says what the parts leave out: what each container service
	// bills by use, and the stacks' managed needs.
	LeavesOut []string `json:"leavesOut,omitempty"`
}

// estimateTarget prices target t as cloud apply places it: a target that
// gets a cluster is priced for its nodes, and one that gets none for the
// network apply creates for it (a NAT gateway on AWS). The stacks that run
// on the cloud's container service add what the local console's Costs tab
// prices for them (serviceParts), on either kind of target.
func (f infraFile) estimateTarget(ctx context.Context, t infraTarget) targetEstimate {
	need, why := f.needsCluster(ctx, t)
	r := targetEstimate{Target: t.Name, Location: t.Location, Cluster: need, Why: why, Parts: []estimatePart{}}
	if need {
		r.Machine = f.machineType(t)
		part := estimatePart{Part: "cluster", Title: "Cluster", Estimate: f.clusterEstimate(t)}
		if part.Estimate == nil {
			part.Missing = "no reference rate for " + r.Machine + " nodes"
		}
		r.Parts = append(r.Parts, part)
	} else if sp := planFor(platform.Service(t.Cloud)); sp.network != nil {
		mt := manifest.Target{Cloud: t.Cloud, Account: t.Account, Location: t.Location, Network: t.Network, Existing: t.Existing}
		if sp.network(mt) != nil {
			r.Parts = append(r.Parts, estimatePart{Part: "network", Title: "Network", Estimate: natEstimate()})
		}
	}
	if f.serviceParts != nil {
		parts, leavesOut := f.serviceParts(ctx, t)
		r.Parts = append(r.Parts, parts...)
		r.LeavesOut = leavesOut
	}
	r.Estimate = sumParts(r.Parts)
	return r
}

// sumParts is the month of every part that has a price: the part itself
// when it is the only one.
func sumParts(parts []estimatePart) *cloudEstimate {
	priced, missing := 0, 0
	sum := 0.0
	var only *cloudEstimate
	for _, p := range parts {
		if p.Estimate == nil {
			missing++
			continue
		}
		v, _ := strconv.ParseFloat(p.Estimate.Monthly, 64)
		sum += v
		priced++
		only = p.Estimate
	}
	switch {
	case priced == 0:
		return nil
	case priced == 1 && missing == 0:
		return only
	}
	basis := fmt.Sprintf("The sum of the target's %s, each at its reference rates for 730 hours.", plural(priced, "priced part", "priced parts"))
	if missing > 0 {
		basis += fmt.Sprintf(" A subtotal: %s no price here.", plural(missing, "part has", "parts have"))
	}
	return referenceEstimate(sum, basis)
}

// targetServiceParts are what the stacks on target t that run on its
// cloud's container service add to the month, priced by the code the local
// console's Costs tab runs: each stack's services from its chart as Helm
// renders it, and the load balancer a public address creates. A chart that
// cannot be rendered here (no helm, a chart that cannot be read) leaves its
// services named as unpriced. leavesOut says what each service bills by
// use.
func targetServiceParts(ctx context.Context, m *manifest.Manifest, file string, t infraTarget) (parts []estimatePart, leavesOut []string) {
	stacks := targetServiceStacks(ctx, m, file, t)
	if len(stacks) == 0 {
		return nil, nil
	}
	// The console's chart engine: the same code diff renders a chart with.
	a := &localConsole{}
	var services []platform.Name
	for _, name := range sortedMapKeys(stacks) {
		on, s := stacks[name], m.Stacks[name]
		sp := planFor(on)
		var sizes stackSizes
		switch on {
		case platform.ECS:
			sizes.ecs = ecsTasksOf(a, ctx, file, m, name)
		case platform.CloudRun:
			sizes.run = cloudRunSizesOf(a, ctx, file, m, name)
		case platform.ContainerApps:
			sizes.apps = containerAppsSizesOf(a, ctx, file, m, name)
		}
		compute := estimatePart{Part: "compute", Stack: name, Title: "Stack " + name + " on " + on.Title(), Estimate: sp.estimate(sizes)}
		if compute.Estimate == nil {
			compute.Missing = "sizing " + sp.taskCost + " renders the stack's chart with Helm, which did not work here (no helm, a chart that cannot be read, or a stack entry with a problem: differently diff says which)"
		}
		parts = append(parts, compute)
		if !slices.Contains(services, on) {
			services = append(services, on)
		}
		if sp.public != nil && sp.balancer != nil {
			if pub := sp.public(m.Targets[s.Target], s.Inputs[chart.AddressInput]); !pub.Off && pub.Supply == "create" {
				parts = append(parts, estimatePart{Part: "balancer", Stack: name, Title: "Load balancer of stack " + name, Estimate: sp.balancer()})
			}
		}
	}
	// A compute part that has no price says so itself.
	for _, on := range services {
		leavesOut = append(leavesOut, unpricedNote(on, t.Cloud, planFor(on).unpriced(true)))
	}
	leavesOut = append(leavesOut, "The stacks' managed needs, such as a database or a cache, are not counted here. A project's Costs tab in differently console prices them.")
	return parts, leavesOut
}

func cloudEstimateCmd(load func(*cobra.Command) (infraFile, error), target *string) *cobra.Command {
	return &cobra.Command{Use: "estimate", Short: "Estimate each target's monthly cost at public reference rates: its cluster, or what runs its stacks without one", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := load(cmd)
			if err != nil {
				return err
			}
			var rows []targetEstimate
			for _, t := range f.Targets {
				if *target == "" || t.Name == *target {
					rows = append(rows, f.estimateTarget(cmd.Context(), t))
				}
			}
			if len(rows) == 0 {
				return fmt.Errorf("no target named %s in the file", *target)
			}
			if flagOutput == "json" {
				return cloudJSON(cmd.OutOrStdout(), estimateAnswers(rows, fileArgs(cmd, "")))
			}
			out := cmd.OutOrStdout()
			for _, r := range rows {
				writeTargetEstimate(out, r)
			}
			return nil
		},
	}
}

// writeTargetEstimate prints one target's month: the total, why it does or
// does not get a cluster, then each part.
func writeTargetEstimate(out io.Writer, r targetEstimate) {
	missing := slices.ContainsFunc(r.Parts, func(p estimatePart) bool { return p.Estimate == nil })
	switch {
	case r.Estimate == nil:
		fmt.Fprintf(out, "%s (%s): not priced\n", r.Target, r.Location)
	case missing:
		fmt.Fprintf(out, "%s (%s): at least %s %s/month\n", r.Target, r.Location, r.Estimate.Currency, r.Estimate.Monthly)
	default:
		fmt.Fprintf(out, "%s (%s): about %s %s/month\n", r.Target, r.Location, r.Estimate.Currency, r.Estimate.Monthly)
	}
	switch {
	case r.Why != "" && r.Cluster:
		fmt.Fprintf(out, "  Gets a cluster: %s.\n", r.Why)
	case r.Why != "":
		fmt.Fprintf(out, "  Gets no cluster: %s.\n", r.Why)
	}
	for _, p := range r.Parts {
		if p.Estimate == nil {
			fmt.Fprintf(out, "  %s: not priced: %s.\n", p.Title, p.Missing)
			continue
		}
		fmt.Fprintf(out, "  %s: %s %s/month. %s\n", p.Title, p.Estimate.Currency, p.Estimate.Monthly, p.Estimate.Basis)
	}
	for _, note := range r.LeavesOut {
		fmt.Fprintf(out, "  %s\n", note)
	}
}
