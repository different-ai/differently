package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// A target has a Kubernetes cluster only when something needs one
// (docs/stacks/platforms.md, "What the customer writes"): the installation
// runs OpenSandbox, the target's cloud has no container service Differently
// knows, or a stack on it runs on the cluster by the rules
// (platform.TargetNeed). Otherwise `differently cloud apply` gives it the
// state bucket and a network, Differently's or the customer's, and the
// cloud's container service runs its stacks there.
//
// Whether a target has a cluster now is the cloud's to say: one read-only
// call that describes the cluster the file names (targetHasCluster). It
// holds the target's stacks on the cluster unless their runsOn says
// otherwise, and cloud apply keeps it: a cluster is never removed as a
// side effect. Whatever cannot be read counts as a cluster.

// filePlacement is what the file alone says of a target on cloud: it has a
// cluster when the runtime puts one in every target, or when its cloud's
// container service is not built, so the cluster is the only platform
// there. Otherwise only diff and apply can tell.
func filePlacement(m *manifest.Manifest, cloud string) manifest.Placement {
	service := platform.Service(cloud)
	if (m.Runtime != nil && m.Runtime.OpenSandbox) || service == "" || !platformBuilt(service) {
		return manifest.WithCluster
	}
	return manifest.EitherWay
}

// networkProblems is what is wrong with the target's network and existing
// pieces, known from the file and the placement.
func (t infraTarget) networkProblems(p manifest.Placement) []manifest.Problem {
	mt := manifest.Target{Cloud: t.Cloud, Account: t.Account, Location: t.Location, Network: t.Network, Existing: t.Existing}
	return slices.Concat(manifest.NetworkProblems(t.Cloud, t.Network, p), manifest.ExistingProblems(mt, p))
}

// stackFacts are what the platform rules read of the setup file. chartOf
// reads a stack's chart; it and the cloud are asked only when the answer
// could change a choice.
func stackFacts(ctx context.Context, m *manifest.Manifest, chartOf func(stack string) (*stackWork, error)) platform.Facts {
	facts := platform.Facts{Stacks: map[string]platform.Stack{}, Built: platformBuilt}
	for n, s := range m.Stacks {
		facts.Stacks[n] = manifest.PlatformStack(m, s)
	}
	facts.OpenSandbox = m.Runtime != nil && m.Runtime.OpenSandbox
	facts.ClusterOnly = func(stack string) string {
		// What only a cluster keeps in this build holds the stack there,
		// before any chart is read. A range's chart is read at the newest
		// version the range allows (newestInRange).
		if why := onlyOnACluster(m.Stacks[stack]); why != "" {
			return why
		}
		service := platform.Service(facts.Stacks[stack].Cloud)
		w, err := chartOf(stack)
		if err != nil {
			return "its chart could not be read (" + firstLine(err.Error()) + ")"
		}
		if fit := w.report.StackFit(service); !fit.Runs {
			return fmt.Sprintf("its chart cannot run on %s: %s", service.Title(), strings.Join(fit.Reasons, "; "))
		}
		return ""
	}
	facts.HasCluster = func(target string) (bool, string) { return targetHasCluster(ctx, m, target) }
	return facts
}

// targetClusterNeed is whether `differently cloud apply` gives a target a
// cluster by the rules, and why.
func targetClusterNeed(ctx context.Context, m *manifest.Manifest, file string, t infraTarget) (bool, string) {
	facts := stackFacts(ctx, m, func(stack string) (*stackWork, error) {
		return readStackChart(ctx, m, file, stack, nil, nil, nil)
	})
	return platform.TargetNeed(t.Name, t.Cloud, facts)
}

// targetServiceStacks are the stacks on a target that run on its cloud's
// container service, by the same rules and read the same way as
// targetClusterNeed: the cloud is not asked whether a cluster is there now,
// and cloud apply keeps one that is. A stack that names a kubectl context
// runs on that cluster, and one whose platform this build refuses runs
// nowhere, so neither is listed.
func targetServiceStacks(ctx context.Context, m *manifest.Manifest, file string, t infraTarget) map[string]platform.Name {
	facts := stackFacts(ctx, m, func(stack string) (*stackWork, error) {
		return readStackChart(ctx, m, file, stack, nil, nil, nil)
	})
	facts.HasCluster = nil
	out := map[string]platform.Name{}
	for name, s := range m.Stacks {
		if s.Target != t.Name || s.Context != "" || platform.Problem(manifest.PlatformStack(m, s)) != "" {
			continue
		}
		if c := platform.Choose(name, facts); c.Platform != platform.Cluster && platform.Refusal(c, platformBuilt) == "" {
			out[name] = c.Platform
		}
	}
	return out
}

// targetOffCluster is what to write so that a target gets no cluster, when
// the only thing that needs one is what its stacks ask themselves (rule 3):
// which stack, what to take out, and where the stacks then run. It is ""
// when the installation or a runsOn asks for the cluster by name, and when
// this build knows no change that lifts every ask. cloud diff and apply say
// it under "gets a cluster" before the cluster is made: a cluster and its
// nodes are billed, and the person asked for neither by name.
func targetOffCluster(ctx context.Context, m *manifest.Manifest, file string, t infraTarget) string {
	service := platform.Service(t.Cloud)
	if (m.Runtime != nil && m.Runtime.OpenSandbox) || service == "" || !platformBuilt(service) {
		return ""
	}
	var changes []string
	for _, name := range sortedMapKeys(m.Stacks) {
		s := m.Stacks[name]
		switch {
		case s.Target != t.Name || s.Context != "":
			continue
		case s.RunsOn == platform.Cluster:
			return ""
		case s.RunsOn != "":
			continue
		}
		if onlyOnACluster(s) != "" {
			change := offClusterChange(name, s)
			if change == "" {
				return ""
			}
			changes = append(changes, change)
			continue
		}
		w, err := readStackChart(ctx, m, file, name, nil, nil, nil)
		if err != nil {
			return ""
		}
		if w.report.StackFit(service).Runs {
			continue
		}
		// The chart itself: without the stack's parts it may run there.
		bare := "default values"
		if s.Profile != "" {
			bare = "profile " + s.Profile
		}
		if p := w.report.Portable[bare]; len(s.Parts) == 0 || p == nil || !p.Fit(service).Runs {
			return ""
		}
		changes = append(changes, fmt.Sprintf("take out of stack %s the parts whose objects that reason names (it has %s; without parts its chart runs on %s)", name, strings.Join(s.Parts, ", "), service.Title()))
	}
	if len(changes) == 0 {
		return ""
	}
	return fmt.Sprintf("to stay off a cluster, which is billed with its nodes while it exists: %s. The target's stacks then run on %s, and the target gets its network and no cluster",
		strings.Join(changes, "; "), service.Title())
}

// offClusterChange is the change to a stack's entry after which nothing it
// asks holds it on a cluster, in the file's words: "" when this build
// knows none. It asks onlyOnACluster about the change instead of restating
// its rule, so it follows when that rule moves.
func offClusterChange(name string, s chart.Stack) string {
	if s.Egress != nil {
		without := s
		without.Egress = nil
		if onlyOnACluster(without) == "" {
			return "take egress out of stack " + name
		}
	}
	return ""
}

// clusterRead is what the cloud said of one target's cluster.
type clusterRead struct {
	has   bool
	words string
}

type clusterReadKey struct {
	m      *manifest.Manifest
	target string
}

// clusterReads keeps each answer for the file it was read for: a command
// reads every target's cluster once, however many stacks ask.
var clusterReads sync.Map

// targetHasCluster says whether a target has a Kubernetes cluster now, by
// asking its cloud for the cluster the file names, and what is known of it
// in words that follow the target's name. Anything that cannot be read (no
// CLI, no sign-in, another account, an error) counts as a cluster.
func targetHasCluster(ctx context.Context, m *manifest.Manifest, target string) (bool, string) {
	key := clusterReadKey{m, target}
	if r, ok := clusterReads.Load(key); ok {
		r := r.(clusterRead)
		return r.has, r.words
	}
	has, words := readTargetCluster(ctx, m, target)
	clusterReads.Store(key, clusterRead{has, words})
	return has, words
}

func readTargetCluster(ctx context.Context, m *manifest.Manifest, target string) (bool, string) {
	unsure := func(why string) (bool, string) {
		return true, "may have a cluster, which Differently could not read (" + strings.TrimSuffix(why, ".") + ")"
	}
	f, err := infraFromManifest(m)
	if err != nil {
		return unsure(firstLine(err.Error()))
	}
	i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == target })
	if i < 0 {
		return unsure("it is not one of the file's targets")
	}
	t := f.Targets[i]
	host, problem := infraTargetHost(ctx, t)
	if problem != "" {
		return unsure(problem)
	}
	_, missing, problem := readInfraCluster(ctx, host, f.Cluster.Name, t)
	switch {
	case problem != "":
		return unsure(problem)
	case missing:
		return false, "has no cluster"
	}
	return true, fmt.Sprintf("has %s cluster %s in %s", infraKinds[t.Cloud].Kind, f.Cluster.Name, t.Location)
}

// infraTargetHost is how the cloud's CLI reads a target: the tool must be
// installed and signed in, as the target's account. A problem says why it
// cannot be read.
func infraTargetHost(ctx context.Context, t infraTarget) (installHost, string) {
	host := installHost{Platform: t.Cloud, Account: t.Account, Identity: t.Identity}
	tool := infraKinds[t.Cloud].Tool
	if _, err := toolLook(tool); err != nil {
		return host, "Install " + tool + " and sign in to read this target."
	}
	if t.Cloud == "gcp" && host.Identity == "" {
		active, _ := toolRun(ctx, "gcloud", "config", "get-value", "account")
		host.Identity = strings.TrimSpace(active)
		if host.Identity == "" || host.Identity == "(unset)" || !infraIdentity.MatchString(host.Identity) {
			return host, "Sign in with gcloud auth login, or set identity on the target."
		}
	}
	if t.Cloud == "aws" {
		if problem := infraAWSAccountProblem(ctx, t); problem != "" {
			return host, problem
		}
	}
	return host, ""
}

// withPlan is the file with each target placed as the plan decided, so its
// files render with a cluster or without one as apply deploys them.
func (f infraFile) withPlan(plan infraPlan) infraFile {
	clusterless := map[string]bool{}
	for _, p := range plan.Targets {
		clusterless[p.Target] = p.clusterless
	}
	targets := slices.Clone(f.Targets)
	for i := range targets {
		targets[i].clusterless = clusterless[targets[i].Name]
	}
	f.Targets = targets
	return f
}

// renderPlacement places each target for `differently cloud render`, which
// reads no cloud: a target renders without a cluster when no rule gives it
// one. cloud apply also keeps a cluster that exists, which only the cloud
// can say, so each such target gets a note against applying its files by
// hand over one. A target whose fields do not fit its placement is an
// error, as diff would report it.
func renderPlacement(ctx context.Context, f infraFile, only string) (infraFile, []string, error) {
	targets := slices.Clone(f.Targets)
	var notes []string
	for i, t := range targets {
		if only != "" && t.Name != only {
			continue
		}
		placement := manifest.WithCluster
		need, why := f.needsCluster(ctx, t)
		if !need {
			placement = manifest.WithoutCluster
			targets[i].clusterless = true
			notes = append(notes, fmt.Sprintf("Target %s renders without a cluster: %s. Its files hold its network alone, so applying them by hand over a state that holds a cluster would remove it; differently cloud apply keeps a cluster that exists.", t.Name, why))
		}
		if problems := t.networkProblems(placement); len(problems) > 0 {
			return f, nil, fmt.Errorf("target %s: %s", t.Name, problems[0])
		}
	}
	f.Targets = targets
	return f, notes, nil
}
