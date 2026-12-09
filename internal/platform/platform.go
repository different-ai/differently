// Package platform names where a stack runs and chooses it
// (docs/stacks/platforms.md). A stack's chart runs on the target's
// Kubernetes cluster or on the target's cloud's container service; this
// package holds the four names, the cloud each container service belongs
// to, and the rules that pick one when the setup file does not say.
//
// It decides nothing about a chart: whether a chart can run on a platform is
// internal/chart's portable form. And it runs nothing: the platforms
// themselves are in cmd/differently.
package platform

import (
	"fmt"
	"sort"
	"strings"
)

// Name is a platform, as a stack's runsOn writes it.
type Name string

// The four platforms.
const (
	// Cluster is the target's Kubernetes cluster (EKS, GKE, AKS) or the
	// cluster a stack's kubectl context names.
	Cluster Name = "cluster"
	// ECS is Amazon ECS on AWS Fargate.
	ECS Name = "ecs"
	// CloudRun is Google Cloud Run.
	CloudRun Name = "cloud-run"
	// ContainerApps is Azure Container Apps.
	ContainerApps Name = "container-apps"
)

// All are the platforms in the order the docs give them.
var All = []Name{Cluster, ECS, CloudRun, ContainerApps}

// Design is where the platforms are described, for messages that send a
// person there.
const Design = "https://different-ai.github.io/differently/docs/stacks/platforms/"

// Parse reads a runsOn value. An error lists the four.
func Parse(s string) (Name, error) {
	for _, n := range All {
		if string(n) == s {
			return n, nil
		}
	}
	return "", fmt.Errorf("%q is not a platform: %s", s, names())
}

func names() string {
	var out []string
	for _, n := range All {
		out = append(out, string(n))
	}
	return strings.Join(out, ", ")
}

// Cloud is the cloud whose container service the platform is, as a
// target's cloud is written: aws, gcp or azure. The cluster belongs to no
// one cloud and has "".
func (n Name) Cloud() string {
	switch n {
	case ECS:
		return "aws"
	case CloudRun:
		return "gcp"
	case ContainerApps:
		return "azure"
	}
	return ""
}

// Service is the container service of a target's cloud, "" for a cloud
// that has none Differently knows.
func Service(cloud string) Name {
	for _, n := range All {
		if n != Cluster && n.Cloud() == cloud {
			return n
		}
	}
	return ""
}

// Title is the platform in words.
func (n Name) Title() string {
	switch n {
	case Cluster:
		return "the target's Kubernetes cluster"
	case ECS:
		return "Amazon ECS on AWS Fargate"
	case CloudRun:
		return "Google Cloud Run"
	case ContainerApps:
		return "Azure Container Apps"
	}
	return string(n)
}

// CloudTitle is a cloud in words.
func CloudTitle(cloud string) string {
	switch cloud {
	case "aws":
		return "AWS"
	case "gcp":
		return "Google Cloud"
	case "azure":
		return "Azure"
	}
	return cloud
}

// Stack is what the choice reads of one stack in the setup file.
type Stack struct {
	// Target is the setup file's target; Cloud is its cloud.
	Target, Cloud string
	// Context is the kubectl context the stack names, "" for none.
	Context string
	// RunsOn is the platform the stack names, "" when it leaves the
	// choice to the rules.
	RunsOn Name
}

// Facts are what the rules read beyond the stacks themselves.
type Facts struct {
	// Stacks are every stack of the setup file, by name.
	Stacks map[string]Stack
	// OpenSandbox says the installation runs OpenSandbox
	// (runtime.opensandbox), which needs a cluster in every target.
	OpenSandbox bool
	// Built says whether a platform can deploy a stack in this build. The
	// rules never choose one that cannot.
	Built func(Name) bool
	// ClusterOnly says why a stack cannot run on its target's container
	// service, so only Kubernetes runs it: its chart, or what its entry asks
	// that only a cluster keeps. "" when it can. It is asked only when the answer could change
	// the choice: when the target's container service is built.
	ClusterOnly func(stack string) string
	// HasCluster says whether a target has a Kubernetes cluster now, and
	// what is known of it as words that follow the target's name ("has EKS
	// cluster differently in us-east-1"). A target that has
	// one keeps its stacks on it unless their runsOn says otherwise, so
	// building a container service never moves a stack that runs today. An
	// answer that could not be read must be true: when unsure, cluster.
	// Like ClusterOnly, it is asked only when the target's container service
	// is built. nil means no target has one.
	HasCluster func(target string) (bool, string)
}

// Choice is the platform a stack runs on, and why.
type Choice struct {
	Platform Name `json:"platform"`
	// Rule is the rule that chose it: 0 when the stack's runsOn did, else
	// 1 to 4 as docs/stacks/platforms.md numbers them.
	Rule int `json:"rule"`
	// Why says in words what chose it.
	Why string `json:"why"`
}

// Line is the choice as differently diff prints it.
func (c Choice) Line() string {
	return fmt.Sprintf("runs on: %s (%s)", c.Platform, c.Why)
}

// Choose applies the rules to one stack (docs/stacks/platforms.md, "How the
// platform is chosen"):
//
//  0. The stack's runsOn, when it gives one.
//  1. The stack names a kubectl context: cluster.
//  2. The installation runs OpenSandbox, so every target has a cluster:
//     cluster.
//  3. Another stack on the same target says runsOn: cluster, or it or this
//     stack can only run on Kubernetes (Facts.ClusterOnly), or the target
//     already has a cluster (Facts.HasCluster): cluster.
//  4. Otherwise the target's cloud's container service.
//
// Rule 4 never chooses a platform that is not built: the stack stays on the
// target's cluster, as before there was a choice, and Why says so. Choose
// does not check a runsOn the stack gives; Refusal does.
func Choose(name string, f Facts) Choice {
	s := f.Stacks[name]
	if s.RunsOn != "" {
		return Choice{s.RunsOn, 0, "runsOn"}
	}
	if s.Context != "" {
		return Choice{Cluster, 1, "rule 1: the stack names the kubectl context " + s.Context}
	}
	if f.OpenSandbox {
		return Choice{Cluster, 2, "rule 2: the installation runs OpenSandbox, so every target has a cluster"}
	}
	others := otherStacks(name, f)
	for _, other := range others {
		if f.Stacks[other].RunsOn == Cluster {
			return Choice{Cluster, 3, fmt.Sprintf("rule 3: stack %s on target %s says runsOn: cluster", other, s.Target)}
		}
	}
	service := Service(s.Cloud)
	if service == "" {
		return Choice{Cluster, 4, fmt.Sprintf("rule 4: target %s is on %s, which has no container service Differently knows", s.Target, CloudTitle(s.Cloud))}
	}
	if f.Built == nil || !f.Built(service) {
		return Choice{Cluster, 4, fmt.Sprintf("rule 4 would choose %s, %s, which is not built yet: the target's cluster, as before", service, service.Title())}
	}
	if f.HasCluster != nil {
		if has, where := f.HasCluster(s.Target); has {
			return Choice{Cluster, 3, fmt.Sprintf("rule 3: target %s %s, so its stacks stay on it; runsOn: %s moves this one", s.Target, where, service)}
		}
	}
	if f.ClusterOnly != nil {
		if why := f.ClusterOnly(name); why != "" {
			return Choice{Cluster, 3, "rule 3: this stack can only run on Kubernetes: " + why}
		}
		for _, other := range others {
			if why := f.ClusterOnly(other); why != "" {
				return Choice{Cluster, 3, fmt.Sprintf("rule 3: stack %s on target %s can only run on Kubernetes: %s", other, s.Target, why)}
			}
		}
	}
	return Choice{service, 4, fmt.Sprintf("rule 4: no earlier rule puts target %s's stacks on a cluster, so they run on %s's container service", s.Target, CloudTitle(s.Cloud))}
}

// TargetNeed is whether a target needs a Kubernetes cluster, and why: what
// `differently cloud apply` creates there. A target needs one when the
// installation runs OpenSandbox, when its cloud has no container service
// built in this build (its stacks then run on the cluster, as before), or
// when one of its stacks is chosen for the cluster with no cluster assumed:
// runsOn: cluster, or rule 3 (Choose). A target whose stacks all run on the
// container service, or that has none, needs no cluster. Facts.HasCluster
// is not asked: whether a cluster already there is kept is cloud apply's
// to say, and it keeps it.
func TargetNeed(target, cloud string, f Facts) (bool, string) {
	if f.OpenSandbox {
		return true, "rule 2: the installation runs OpenSandbox, so every target has a cluster"
	}
	service := Service(cloud)
	if service == "" {
		return true, fmt.Sprintf("%s has no container service Differently knows, so its stacks run on a cluster", CloudTitle(cloud))
	}
	if f.Built == nil || !f.Built(service) {
		return true, fmt.Sprintf("%s, %s's container service, is not built yet, so its stacks run on the target's cluster, as before", service.Title(), CloudTitle(cloud))
	}
	f.HasCluster = nil
	var stacks, services []string
	for name, s := range f.Stacks {
		// A stack that names a kubectl context runs on that cluster, not
		// on one of the target's.
		if s.Target == target && s.Context == "" {
			stacks = append(stacks, name)
		}
	}
	sort.Strings(stacks)
	for _, name := range stacks {
		c := Choose(name, f)
		if c.Platform == Cluster {
			return true, fmt.Sprintf("stack %s runs on the cluster (%s)", name, c.Why)
		}
		services = append(services, name)
	}
	if len(services) == 0 {
		return false, fmt.Sprintf("no stack names target %s, and nothing else needs a cluster there", target)
	}
	return false, fmt.Sprintf("its stacks (%s) run on %s, and no rule needs a cluster", strings.Join(services, ", "), service.Title())
}

// otherStacks are the other stacks on the same target, sorted. A stack
// with only a kubectl context shares no target.
func otherStacks(name string, f Facts) []string {
	s := f.Stacks[name]
	var out []string
	if s.Target == "" {
		return nil
	}
	for other, o := range f.Stacks {
		if other != name && o.Target == s.Target {
			out = append(out, other)
		}
	}
	sort.Strings(out)
	return out
}

// Problem says why a stack cannot name a platform, known from the setup
// file alone: a container service of another cloud than its target's, or a
// container service for a stack that names only a kubectl context. "" when
// it may.
func Problem(s Stack) string {
	if s.RunsOn == "" || s.RunsOn == Cluster {
		return ""
	}
	if s.Target == "" {
		return fmt.Sprintf("runsOn: %s is %s's container service, and the stack names no target, only the kubectl context %s; a stack on a context runs on its cluster", s.RunsOn, CloudTitle(s.RunsOn.Cloud()), s.Context)
	}
	if s.Context != "" {
		return fmt.Sprintf("runsOn: %s runs no kubectl context; the stack names %s, which is a cluster: remove one of the two", s.RunsOn, s.Context)
	}
	if s.Cloud != s.RunsOn.Cloud() {
		want := Service(s.Cloud)
		hint := "only cluster"
		if want != "" {
			hint = fmt.Sprintf("cluster or %s", want)
		}
		return fmt.Sprintf("runsOn: %s is %s's container service and target %s is on %s: %s", s.RunsOn, CloudTitle(s.RunsOn.Cloud()), s.Target, CloudTitle(s.Cloud), hint)
	}
	return ""
}

// Refusal says why a stack cannot run on the platform it was given in this
// build, "" when it can: a platform not built yet is refused, never
// imitated.
func Refusal(c Choice, built func(Name) bool) string {
	if built != nil && built(c.Platform) {
		return ""
	}
	return fmt.Sprintf("runsOn: %s, %s, is not built yet, so this stack cannot run there: leave runsOn out or write runsOn: cluster to run it on the target's cluster. %s says how each platform is being built", c.Platform, c.Platform.Title(), Design)
}
