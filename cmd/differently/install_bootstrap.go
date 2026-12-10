package main

import (
	"context"
	"io"
	"slices"
	"sync"
)

// fixBootstrap is the wizard's step for a target that can be installed from
// the cloud's console: sign in to the named account, review, approve. It
// runs nothing on this machine, so the server never runs it; the page shows
// its link, the setup to paste and the steps (infra_bootstrap.go).
const fixBootstrap = "bootstrap"

// installBootstrapFixes offers the approval step for each target of the
// setup file whose cloud has a bootstrap, on that cloud's host, unless
// discovery already lists the target's cluster in its account. It needs no
// cloud CLI: a host without one, or signed out, still gets the step.
func installBootstrapFixes(ctx context.Context, d *installDiscovery, file string) {
	if file == "" {
		return
	}
	f, _, err := loadInfra(file, io.Discard)
	if err != nil {
		return // the setup file's own page says what is wrong with it
	}
	for i := range d.Hosts {
		host := &d.Hosts[i]
		for _, t := range f.Targets {
			if t.Cloud != host.Platform || bootstrapBuilt(t) != nil {
				continue
			}
			if host.Account == t.Account && slices.ContainsFunc(host.Targets, func(c installTarget) bool { return c.Name == f.Cluster.Name }) {
				continue
			}
			host.Fixes = append(host.Fixes, installBootstrapFix(ctx, f, t))
		}
	}
}

// installBootstrapFix is target t's approval step. When the release cannot
// be named or checked, the step says why instead of offering a link.
func installBootstrapFix(ctx context.Context, f infraFile, t infraTarget) installFix {
	fix := installFix{ID: fixBootstrap, Label: "Create " + f.Cluster.Name + " from the Azure portal",
		Cluster: f.Cluster.Name, Location: t.Location}
	release, err := bootstrapRelease("")
	var sum string
	if err == nil {
		sum, err = installBootstrapChecksum(ctx, release)
	}
	var plan bootstrapPlan
	if err == nil {
		plan, err = makeBootstrapPlan(f, t, bootstrapWork{Kind: runnerCluster}, release, sum)
	}
	if err != nil {
		fix.Detail = "Target " + t.Name + " of the setup file can be installed from the Azure portal with nothing installed here, but " + err.Error() + "."
		return fix
	}
	fix.Detail = "Target " + t.Name + " of the setup file, with nothing installed on this machine. Someone who may assign roles in subscription " +
		t.Account + " approves it in the Azure portal, and Azure runs differently cloud apply " + release +
		" for it as an identity limited to resource group " + t.ResourceGroup + ". Azure bills the cluster's nodes until it is deleted."
	fix.Link, fix.Setup, fix.Steps = plan.Link, plan.Setup, plan.Steps
	return fix
}

// The wizard asks for discovery often; a release's checksum never changes.
var (
	bootstrapSumsMu sync.Mutex
	bootstrapSums   = map[string]string{}
)

func installBootstrapChecksum(ctx context.Context, release string) (string, error) {
	bootstrapSumsMu.Lock()
	sum, ok := bootstrapSums[release]
	bootstrapSumsMu.Unlock()
	if ok {
		return sum, nil
	}
	sum, err := bootstrapChecksum(ctx, release)
	if err != nil {
		return "", err
	}
	bootstrapSumsMu.Lock()
	bootstrapSums[release] = sum
	bootstrapSumsMu.Unlock()
	return sum, nil
}
