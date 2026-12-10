package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// A trial address lets a person reach a stack on a cluster before they have
// a domain for it: inputs.address: trial. diff and apply read the address
// of the cluster's ingress controller, the load balancer differently cloud
// apply made with runtime.ingress, and give the stack STACK.ADDRESS.sslip.io,
// with each address's subdomain in front (chart.TrialBase). sslip.io answers
// every such name with the address written in it, so the names resolve, and
// cert-manager's ClusterIssuer gets a certificate for each, with no DNS of
// the person's own. It is never a default, and diff says what it rests on.

// trialAddress is the trial address diff and apply gave a stack.
type trialAddress struct {
	// From is the ingress controller's address as its load balancer gives
	// it: an IP address, or a host name (AWS) that IP resolves.
	From string
	IP   netip.Addr
	// Base is STACK.IP.sslip.io, the address input it stands for.
	Base string
}

// trialLookup resolves the host name an AWS load balancer is given, in at
// most trialLookupWait. Tests replace it: none reaches a real resolver.
var trialLookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, trialLookupWait)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

const trialLookupWait = 5 * time.Second

// readTrialAddress reads the address of the cluster's ingress controller and
// makes the stack's trial address from it. It refuses, with the reason,
// whatever leaves the controller with no single public address: none
// installed, a local cluster on node ports, or a load balancer still
// waiting for one.
func readTrialAddress(ctx context.Context, stack, kube string) (*trialAddress, error) {
	refuse := func(format string, a ...any) error {
		return fmt.Errorf("inputs.address: trial names the stack after the address of the cluster's ingress controller, and "+format, a...)
	}
	var st ingressState
	if err := st.readService(ctx, kube); err != nil {
		return nil, refuse("kubectl could not read it: %w", err)
	}
	switch {
	case st.NodePorts:
		return nil, refuse("on kubectl context %s it listens on its nodes' ports %d and %d, with no address of its own (a local cluster). Give inputs.address a name that reaches those ports", kube, clusterIngressHTTPPort, clusterIngressHTTPSPort)
	case !st.loadBalancer:
		return nil, refuse("kubectl context %s has none of Differently's (no Service %s/%s of type LoadBalancer). Add runtime.ingress to the setup file and run differently cloud apply; for a cluster Differently did not create, differently cloud ingress --context %s installs it", kube, clusterIngressNamespace, clusterIngressService, kube)
	case st.Address == "":
		return nil, refuse("its load balancer has no address yet: kubectl --context %s -n %s get service %s shows it once the cloud gives one. Run diff again in a minute", kube, clusterIngressNamespace, clusterIngressService)
	}
	t := &trialAddress{From: st.Address}
	if ip, err := netip.ParseAddr(st.Address); err == nil {
		t.IP = ip
	} else {
		// An AWS Network Load Balancer is given a host name, whose
		// addresses stay the same for the load balancer's life, one in
		// each zone. The lowest is taken, so diff and apply agree.
		addrs, err := trialLookup(ctx, st.Address)
		if err != nil || len(addrs) == 0 {
			why := "no address"
			if err != nil {
				why = err.Error()
			}
			return nil, refuse("its load balancer's name %s resolves to %s yet. Run diff again in a minute", st.Address, why)
		}
		t.IP = lowestAddress(addrs)
	}
	t.Base = chart.TrialBase(stack, t.IP)
	return t, nil
}

// planTrial gives a stack on a cluster that asks for a trial address the
// address of the cluster's ingress controller, and plans it with that.
// Only what deploys calls it (diff, apply, update, through readStackAt):
// remove plans with the placeholder, so a stack comes down whether or not
// the controller is still there. A refusal to read the controller's
// Service is said with the one permission it takes, get on that Service
// (kubeAccess), never a role in the controller's namespace.
func planTrial(ctx context.Context, w *stackWork) error {
	s := w.stack
	if !s.AsksTrial() || !w.onCluster() || len(w.desc.With(s.Parts).Addresses) == 0 || chart.TrialRefusal(platform.Cluster, s) != "" {
		return nil
	}
	t, err := readTrialAddress(ctx, w.name, w.at.Kube)
	if err != nil {
		if refused := asSignIn(kubeAccess(ctx, err, kubeUse{Namespace: w.dep.Namespace, Writes: kubeWrites(ctx)})); refused != nil {
			refused.Problem = "inputs.address: trial names the stack after the address of the cluster's ingress controller, and " + refused.Problem
			return refused
		}
		return err
	}
	w.trial = t
	w.dep = w.desc.Plan(w.name, s.WithAddress(t.Base), platform.Cluster)
	problems, files := stackProblems(w.dep, s, w.root)
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	w.files = files
	return nil
}

// lowestAddress is the lowest IPv4 address, or the lowest IPv6 address when
// there is no IPv4 one.
func lowestAddress(addrs []netip.Addr) netip.Addr {
	sorted := slices.Clone(addrs)
	for i := range sorted {
		sorted[i] = sorted[i].Unmap()
	}
	slices.SortFunc(sorted, func(a, b netip.Addr) int {
		if a.Is4() != b.Is4() {
			if a.Is4() {
				return -1
			}
			return 1
		}
		return a.Compare(b)
	})
	return sorted[0]
}

// line is what diff says of a trial address: the names, where they point,
// and that they rest on a third party's service, for a trial only.
func (t *trialAddress) line(dep *chart.Deployment) string {
	var urls []string
	for _, h := range dep.Hosts {
		urls = append(urls, "https://"+h)
	}
	from := t.IP.String()
	if t.From != from {
		from = t.From + ", " + from
	}
	return fmt.Sprintf("trial address: %s, the address of the cluster's ingress controller (%s) under %s. %s is a public DNS service run by a third party: use it for a trial only, never for real use, and expect the names to change if the load balancer's address does. For real use, give inputs.address a domain you control and a DNS entry that names the stack",
		strings.Join(urls, ", "), from, chart.TrialDomain, chart.TrialDomain)
}
