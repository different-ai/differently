package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/tfrun"
)

// infrastructure.yaml describes the Kubernetes clusters an installation runs
// on in one shape for every cloud: the cluster, its nodes and its sandbox
// runtime once, then one target per cloud account and location. Only the
// targets name a cloud. `differently cloud diff` reads each target through the
// signed-in cloud CLI and lists what is missing. `differently cloud apply`
// deploys each target's rendered native file (infra_render.go); with
// --add-only it creates only what is missing and never resizes, replaces
// or deletes anything: a cluster that differs from the file is reported, and
// left as it is.
type infraFile struct {
	Version      int           `json:"version"`
	Installation string        `json:"installation"`
	Cluster      infraCluster  `json:"cluster"`
	Runtime      infraRuntime  `json:"runtime"`
	Targets      []infraTarget `json:"targets"`

	// clusterNeed says whether a target needs a cluster by the rules, and
	// why (infra_clusterless.go). nil for the older infrastructure.yaml,
	// which describes clusters and holds no stacks: each target has one.
	clusterNeed func(ctx context.Context, t infraTarget) (bool, string)
	// addOnly is apply --add-only: the create commands make no snapshot
	// registry, so OpenSandbox is installed without one.
	addOnly bool
	// offCluster says what to write so that a target needs no cluster,
	// when only what its stacks ask needs one: "" otherwise.
	offCluster func(ctx context.Context, t infraTarget) string
	// serviceParts prices what the stacks on a target's cloud's container
	// service add to the month, and says what each service bills by use
	// (cloud_estimate.go). nil for the older infrastructure.yaml, which
	// holds no stacks.
	serviceParts func(ctx context.Context, t infraTarget) ([]estimatePart, []string)
}

// needsCluster is whether the rules give a target a cluster, and why.
func (f infraFile) needsCluster(ctx context.Context, t infraTarget) (bool, string) {
	if f.clusterNeed == nil {
		return true, ""
	}
	return f.clusterNeed(ctx, t)
}

type infraCluster struct {
	Name  string     `json:"name,omitempty"`
	Nodes infraNodes `json:"nodes,omitempty"`
}

type infraNodes struct {
	// Size is a class every cloud maps to a machine type: small, standard
	// or large.
	Size  string `json:"size,omitempty"`
	Count int    `json:"count,omitempty"`
}

type infraRuntime struct {
	// OpenSandbox installs the private sandbox runtime into each cluster.
	OpenSandbox bool `json:"opensandbox,omitempty"`
	// Ingress installs the ingress controller and the certificate issuer
	// into each cluster (install_ingress.go).
	Ingress *infraIngress `json:"ingress,omitempty"`
}

type infraTarget struct {
	Name     string `json:"name"`
	Cloud    string `json:"cloud"`
	Account  string `json:"account"`
	Location string `json:"location"`
	// Identity is the gcloud account to use; default: the active one.
	Identity      string `json:"identity,omitempty"`
	ResourceGroup string `json:"resourceGroup,omitempty"`
	// Profile is the aws CLI profile to use; default: the CLI's own choice.
	Profile string `json:"profile,omitempty"`
	// Tenant is the Entra tenant of an Azure target, for people signed in
	// to several; default: the subscription's own.
	Tenant string `json:"tenant,omitempty"`
	// MachineType replaces the size class on this target only.
	MachineType string `json:"machineType,omitempty"`
	// Network is an existing network the cluster, or the stacks on the
	// cloud's container service, join instead of the one the rendered files
	// create (infra_network.go). It is the setup file's own type, which
	// checks it.
	Network *manifest.Network `json:"network,omitempty"`
	// Existing names pieces of the cloud the stacks on its container
	// service join (infra_clusterless_check.go).
	Existing *manifest.Existing `json:"existing,omitempty"`

	// placement is whether the target has a cluster, as far as the file
	// says (infraFromManifest): the older infrastructure.yaml describes
	// clusters, so each of its targets has one.
	placement manifest.Placement
	// clusterless renders the target without a cluster: the state bucket's
	// configuration holds its network only. Set from the plan
	// (infraTargetPlan.Gets), never from the file.
	clusterless bool
}

const infraFileVersion = 1

// infraSizes maps a size class to each cloud's machine type. standard is the
// install wizard's default.
var infraSizes = map[string]map[string]string{
	"small":    {"gcp": "e2-standard-2", "azure": "Standard_D2s_v5", "aws": "m6i.large"},
	"standard": {"gcp": "e2-standard-4", "azure": "Standard_D4s_v5", "aws": "m6i.xlarge"},
	"large":    {"gcp": "e2-standard-8", "azure": "Standard_D8s_v5", "aws": "m6i.2xlarge"},
}

// infraKinds names each cloud's managed Kubernetes and the CLI that reads it.
var infraKinds = map[string]struct{ Kind, Tool string }{
	"gcp": {"GKE", "gcloud"}, "azure": {"AKS", "az"}, "aws": {"EKS", "aws"},
}

// infraTools are the only programs apply runs: the wizard's, plus the aws
// CLI. The program always comes from this table, never from the file.
var infraTools = map[string]string{"gcloud": "gcloud", "az": "az", "helm": "helm", "kubectl": "kubectl", "aws": "aws"}

var (
	infraLabelValue  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	infraMachineType = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,63}$`)
	infraIdentity    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@+-]{0,253}$`)
	infraZone        = regexp.MustCompile(`-[a-z]$`)
	infraAWSAccount  = regexp.MustCompile(`^[0-9]{12}$`)
	infraAWSRegion   = regexp.MustCompile(`^[a-z]{2}(-gov|-iso[a-z]?)?-[a-z]+-[0-9]$`)
	// infraAzureTenant is an Entra tenant's ID, which is what the provider,
	// the state backend and ARM_TENANT_ID all take.
	infraAzureTenant = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	infraAWSProfile  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+=@-]{0,63}$`)
	infraEKSARN      = regexp.MustCompile(`^arn:aws[a-z-]*:eks:[a-z0-9-]+:[0-9]{12}:cluster/[A-Za-z0-9-]+$`)
)

func readInfraFile(path string) (infraFile, error) {
	var f infraFile
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return f, fmt.Errorf("%s does not exist; name the file with -f, or create it (installation, cluster, runtime, targets)", path)
		}
		return f, err
	}
	if err := yaml.UnmarshalStrict(b, &f); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	for i := range f.Targets {
		f.Targets[i].placement = manifest.WithCluster
	}
	if err := f.normalize(); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// normalize fills the defaults and rejects anything the commands could not
// use as it is. Every value that reaches a command line is checked here, and
// none may begin with "-".
func (f *infraFile) normalize() error {
	if f.Version != infraFileVersion {
		return fmt.Errorf("set version: %d", infraFileVersion)
	}
	if !infraLabelValue.MatchString(f.Installation) {
		return errors.New("installation must be 2–63 lowercase letters, digits or hyphens, starting with a letter; it becomes the differently-installation label")
	}
	if f.Cluster.Name == "" {
		f.Cluster.Name = "differently"
	}
	if !installClusterName.MatchString(f.Cluster.Name) {
		return errors.New("cluster.name must be 2–40 lowercase letters, digits or hyphens, starting with a letter")
	}
	if f.Cluster.Nodes.Size == "" {
		f.Cluster.Nodes.Size = "standard"
	}
	if _, ok := infraSizes[f.Cluster.Nodes.Size]; !ok {
		return errors.New("cluster.nodes.size must be small, standard or large")
	}
	if f.Cluster.Nodes.Count == 0 {
		f.Cluster.Nodes.Count = 2
	}
	if f.Cluster.Nodes.Count < 1 || f.Cluster.Nodes.Count > 50 {
		return errors.New("cluster.nodes.count must be between 1 and 50")
	}
	if err := f.Runtime.Ingress.normalize(); err != nil {
		return err
	}
	if len(f.Targets) == 0 {
		return errors.New("add at least one target under targets")
	}
	seen, clusters := map[string]bool{}, map[string]string{}
	for i := range f.Targets {
		t := &f.Targets[i]
		if !infraLabelValue.MatchString(t.Name) {
			return fmt.Errorf("targets[%d]: name %q must be 2–63 lowercase letters, digits or hyphens, starting with a letter", i, t.Name)
		}
		// Targets are named by key (targets.<name>) in differently.yaml
		// version 2, so a message names the target, not its position.
		where := "targets." + t.Name
		if seen[t.Name] {
			return fmt.Errorf("%s is listed twice", where)
		}
		seen[t.Name] = true
		if t.Profile != "" && t.Cloud != "aws" {
			return fmt.Errorf("%s: profile is for AWS targets", where)
		}
		if t.Tenant != "" && t.Cloud != "azure" {
			return fmt.Errorf("%s: tenant is for Azure targets", where)
		}
		if t.Tenant != "" && !infraAzureTenant.MatchString(t.Tenant) {
			return fmt.Errorf("%s: tenant must be an Entra tenant ID, such as 00000000-0000-0000-0000-000000000000 (az account show --query tenantId)", where)
		}
		switch t.Cloud {
		case "gcp":
			if t.ResourceGroup != "" {
				return fmt.Errorf("%s: resourceGroup is for Azure targets", where)
			}
		case "azure":
			if t.Identity != "" {
				return fmt.Errorf("%s: identity is for Google Cloud targets; az uses the subscription", where)
			}
			if t.ResourceGroup == "" {
				t.ResourceGroup = f.Cluster.Name
			}
			if !installGroupName.MatchString(t.ResourceGroup) {
				return fmt.Errorf("%s: resourceGroup must use letters, digits, hyphens, underscores or periods", where)
			}
		case "aws":
			if t.ResourceGroup != "" || t.Identity != "" {
				return fmt.Errorf("%s: resourceGroup and identity are for Azure and Google Cloud targets; AWS uses profile", where)
			}
			if !infraAWSAccount.MatchString(t.Account) {
				return fmt.Errorf("%s: account must be the 12-digit AWS account ID, quoted so a leading zero is kept", where)
			}
			if !infraAWSRegion.MatchString(t.Location) {
				return fmt.Errorf("%s: location must be an AWS region such as us-east-1", where)
			}
			if t.Profile != "" && !infraAWSProfile.MatchString(t.Profile) {
				return fmt.Errorf("%s: profile must be an aws CLI profile name", where)
			}
		default:
			return fmt.Errorf("%s: cloud must be gcp, azure or aws", where)
		}
		if t.Account == "" || !installNamePart.MatchString(t.Account) {
			return fmt.Errorf("%s: account must be the Google Cloud project ID, Azure subscription ID or AWS account ID", where)
		}
		if !installLocation.MatchString(t.Location) {
			return fmt.Errorf("%s: location must be a zone or region such as us-central1-a or eastus", where)
		}
		if t.Identity != "" && !infraIdentity.MatchString(t.Identity) {
			return fmt.Errorf("%s: identity must be a gcloud account", where)
		}
		if t.MachineType != "" && !infraMachineType.MatchString(strings.ReplaceAll(t.MachineType, ".", "-")) {
			return fmt.Errorf("%s: machineType must be a machine type such as n2-standard-4, Standard_D4s_v5 or m6i.xlarge", where)
		}
		if problems := t.networkProblems(t.placement); len(problems) > 0 {
			return fmt.Errorf("%s: %s", where, problems[0])
		}
		// Two targets naming one cluster would deploy, label and connect it
		// twice under two names.
		scope := t.Location
		if t.Cloud == "azure" {
			scope = t.ResourceGroup
		}
		key := strings.Join([]string{t.Cloud, t.Account, scope}, "/")
		if other, ok := clusters[key]; ok {
			return fmt.Errorf("%s: targets.%s and targets.%s name the same cluster", where, other, t.Name)
		}
		clusters[key] = t.Name
	}
	return nil
}

// infraContext is the kubectl context a target's cluster gets: GKE's and
// AKS's usual names, and <cluster>-<target> on EKS, where the default would
// be the cluster's ARN.
func (f infraFile) infraContext(t infraTarget) string {
	switch t.Cloud {
	case "gcp":
		return strings.Join([]string{"gke", t.Account, t.Location, f.Cluster.Name}, "_")
	}
	// EKS and AKS contexts are named here, after the cluster and the target,
	// so two targets in one file never share a context.
	return f.Cluster.Name + "-" + t.Name
}

// awsArgs scopes an aws command to the target's region and profile.
func awsArgs(t infraTarget, args ...string) []string {
	args = append(args, "--region", t.Location)
	if t.Profile != "" {
		args = append(args, "--profile", t.Profile)
	}
	return args
}

func (f infraFile) machineType(t infraTarget) string {
	if t.MachineType != "" {
		return t.MachineType
	}
	return infraSizes[f.Cluster.Nodes.Size][t.Cloud]
}

func (f infraFile) labels() map[string]string {
	return map[string]string{"managed-by": "differently", "differently-installation": f.Installation}
}

// infraAction is one step apply takes. Commands run in order; OpenSandbox
// and Ingress name the kubectl context the runtime or the ingress goes into
// instead.
type infraAction struct {
	Description string     `json:"description"`
	Commands    [][]string `json:"commands,omitempty"`
	OpenSandbox string     `json:"openSandbox,omitempty"`
	Ingress     string     `json:"ingress,omitempty"`
	// snapshots is the registry the OpenSandbox step sets up pushing to.
	snapshots *openSandboxSnapshots
	// cloud and ingress are what the Ingress step installs with.
	cloud   string
	ingress infraIngress
	// run does the step itself (applying a saved Terraform plan); Commands
	// then only say what it does.
	run func(ctx context.Context, progress func(string)) error
}

type infraTargetPlan struct {
	Target  string `json:"target"`
	Cloud   string `json:"cloud"`
	Account string `json:"account"`
	Cluster string `json:"cluster"`
	Context string `json:"context"`
	// Gets is what the target gets: "cluster", or "network" for a target
	// without a cluster, whose stacks run on its cloud's container service.
	// Why says what decided it. Both are empty while the target cannot be
	// read.
	Gets string `json:"gets,omitempty"`
	Why  string `json:"why,omitempty"`
	// OffCluster is what to write so that the target gets no cluster, when
	// the cluster is not there yet and only what a stack asks needs it: a
	// cluster nobody asked for by name is said before it is made and
	// billed.
	OffCluster string `json:"offCluster,omitempty"`
	// Status is missing, present or unknown (Problem says why) for the
	// cluster, or none for a target without one.
	Status  string `json:"status"`
	Problem string `json:"problem,omitempty"`
	// ClusterWhen says, for a target that gets no cluster, what would give
	// it one: a cluster nobody asked for is not made, and a person who
	// expected one learns what to write.
	ClusterWhen string `json:"clusterWhen,omitempty"`
	// Drift is how a present cluster differs from the file, each with what
	// apply does about it.
	Drift []infraDrift `json:"drift,omitempty"`
	// Changes is the Terraform plan of the target's cluster in plain words.
	Changes []string `json:"changes,omitempty"`
	// Network is the existing network the target names, and what diff
	// checked of it before a cluster is created there, or before a target
	// without one is used.
	Network *infraNetworkPlan `json:"network,omitempty"`
	// Existing is what diff read back of the existing pieces the target
	// names (an ECS cluster, a load balancer's listener, a Container Apps
	// environment), which Differently adds to and never changes.
	Existing *infraNetworkPlan `json:"existing,omitempty"`
	Actions  []infraAction     `json:"actions"`
	// Ingress is the cluster's ingress when the file asks for one and the
	// cluster has it: the names a chart is given and the address for DNS.
	Ingress *ingressState `json:"ingress,omitempty"`
	// deploy marks a plan whose actions deploy the rendered files; apply
	// then finishes the target (kubectl, OpenSandbox) once the cluster is up.
	deploy bool
	// filesOnly marks a missing cluster only a rendered file can create (EKS):
	// --add-only reports Problem, and apply deploys the files instead.
	filesOnly bool
	// clusterless marks a target that gets no cluster: its rendered files
	// hold the network alone.
	clusterless bool
	// connected says kubectl's context for the target points at the
	// cluster the cloud describes, its endpoint being the context's server.
	connected bool
}

type infraPlan struct {
	Installation string            `json:"installation"`
	Targets      []infraTargetPlan `json:"targets"`
}

// What apply does about one line of drift (infraDrift.Apply).
const (
	driftChanges  = "changes"  // the rendered files' plan changes it to match the file
	driftReplaces = "replaces" // the rendered files' plan replaces the node pool or cluster that holds it
	driftCreates  = "creates"  // the rendered files' plan creates what is missing
	driftLeaves   = "leaves"   // apply leaves it as it is
)

// infraDrift is one way a present cluster differs from the file.
type infraDrift struct {
	// What says what differs, in words, with no empty value.
	What string `json:"what"`
	// Apply is what apply does about it: changes, replaces, creates or
	// leaves. Only the rendered files change a cluster, so drift --add-only
	// reads is left, and drift the files' plan does not touch is left too.
	Apply string `json:"apply"`
	// Replaced names what the files' plan replaces for it, as the plan's
	// own lines do: "the node pool differently".
	Replaced string `json:"replaced,omitempty"`
	// kind is what differs (infraDriftHeld), which says the resources and
	// attributes of the rendered files that hold it.
	kind string
	// missing marks a part that is not there at all, such as a node pool
	// deleted by hand.
	missing bool
	// addOnly marks a reading of --add-only, which never changes a
	// cluster: it says so in its own words.
	addOnly bool
	// after marks a reading of the cloud after apply ran: no plan is
	// asked then, so the line says only that the cloud still reports it.
	after bool
}

// infraDriftHeld says, for each kind of drift and each cloud, which
// resource types of the rendered files hold it and which of their
// top-level attributes: a plan that creates or replaces such a resource,
// or changes one of those attributes, changes the drift. AKS keeps its
// first node pool inside the cluster resource.
var infraDriftHeld = map[string]map[string]struct{ types, attrs []string }{
	"location": {"azure": {[]string{"azurerm_kubernetes_cluster"}, []string{"location"}}},
	"machine": {
		"aws":   {[]string{"aws_eks_node_group"}, []string{"instance_types"}},
		"gcp":   {[]string{"google_container_node_pool"}, []string{"node_config"}},
		"azure": {[]string{"azurerm_kubernetes_cluster"}, []string{"default_node_pool"}},
	},
	"nodes": {
		"aws":   {[]string{"aws_eks_node_group"}, []string{"scaling_config"}},
		"gcp":   {[]string{"google_container_node_pool"}, []string{"node_count"}},
		"azure": {[]string{"azurerm_kubernetes_cluster"}, []string{"default_node_pool"}},
	},
	// A pool that is gone: only a create brings it back.
	"pool": {
		"aws":   {[]string{"aws_eks_node_group"}, nil},
		"gcp":   {[]string{"google_container_node_pool"}, nil},
		"azure": {[]string{"azurerm_kubernetes_cluster"}, []string{"default_node_pool"}},
	},
	"label": {
		"aws":   {[]string{"aws_eks_cluster"}, []string{"tags"}},
		"gcp":   {[]string{"google_container_cluster"}, []string{"resource_labels"}},
		"azure": {[]string{"azurerm_kubernetes_cluster"}, []string{"tags"}},
	},
	"network": {
		"aws":   {[]string{"aws_eks_cluster"}, []string{"vpc_config"}},
		"gcp":   {[]string{"google_container_cluster"}, []string{"network", "subnetwork", "ip_allocation_policy"}},
		"azure": {[]string{"azurerm_kubernetes_cluster"}, []string{"default_node_pool", "network_profile"}},
	},
}

// line is the drift as diff prints it: what differs, and whether apply
// changes it, in one truthful line.
func (d infraDrift) line() string {
	apply := "apply"
	if d.addOnly {
		apply = "apply --add-only"
	}
	switch {
	case d.after:
		return d.What + " (the cloud still reports this after apply)"
	case d.Apply == driftReplaces:
		return d.What + " (apply replaces " + d.Replaced + ")"
	case d.Apply == driftCreates:
		return d.What + "; apply creates it"
	case d.Apply == driftChanges && d.missing:
		return d.What + "; apply makes it again from the file"
	case d.Apply == driftChanges:
		return d.What + " (apply changes this to match the file)"
	case d.missing:
		return d.What + "; " + apply + " does not create it"
	}
	return d.What + " (" + apply + " leaves this as it is)"
}

// infraNodePools are the names each cloud's rendered files give the
// cluster's nodes, and what the cloud calls them.
var infraNodePools = map[string][2]string{
	"aws":   {"node group", infraAWSNodeGroup},
	"gcp":   {"node pool", infraGKENodePool},
	"azure": {"node pool", infraAKSNodePool},
}

// driftOutcome sets what apply does about each line of a target's drift
// from the rendered files' plan: a line whose part the plan creates is
// created, one whose node pool or cluster it replaces is replaced, one
// whose attribute it changes is changed, and every other line is left as
// it is, since apply runs exactly that plan.
func driftOutcome(p *infraTargetPlan, changes []tfrun.ResourceChange) {
	for i, d := range p.Drift {
		d.Apply, d.Replaced, d.addOnly = driftLeaves, "", false
		held := infraDriftHeld[d.kind][p.Cloud]
		for _, c := range changes {
			if !slices.Contains(held.types, c.Type) {
				continue
			}
			switch {
			case c.Action == tfrun.ActionCreate && !d.missing:
				// A resource the cloud has and the state does not: the
				// target is refused before it is applied.
			case c.Action == tfrun.ActionCreate:
				d.Apply = driftCreates
			case d.Apply == driftCreates:
			case c.Action == tfrun.ActionReplace:
				d.Apply, d.Replaced = driftReplaces, "the "+strings.TrimSpace(infraPlanNouns[c.Type]+" "+infraPlanName(c))
			case d.Apply == driftReplaces:
			case c.Action == tfrun.ActionChange && (len(held.attrs) == 0 || slices.ContainsFunc(c.Changed(), func(a string) bool { return slices.Contains(held.attrs, a) })):
				d.Apply = driftChanges
			}
		}
		p.Drift[i] = d
	}
}

// withoutFilesOnly is the plan without the problems only --add-only has:
// what only the rendered files can create, which apply without it deploys.
func (p infraPlan) withoutFilesOnly() infraPlan {
	targets := slices.Clone(p.Targets)
	for i, t := range targets {
		if t.filesOnly {
			targets[i].Problem, targets[i].filesOnly = "", false
		}
		// The files were applied: drift left now is what they leave.
		targets[i].Drift = slices.Clone(t.Drift)
		for j := range targets[i].Drift {
			targets[i].Drift[j].addOnly = false
		}
	}
	p.Targets = targets
	return p
}

// readAfterApply marks the plan as read after apply ran: its drift is what
// the cloud still reports, read by the same CLI calls as diff, and no plan
// says what a further apply would do about it.
func (p infraPlan) readAfterApply() infraPlan {
	targets := slices.Clone(p.Targets)
	for i, t := range targets {
		targets[i].Drift = slices.Clone(t.Drift)
		for j := range targets[i].Drift {
			targets[i].Drift[j].after = true
		}
	}
	p.Targets = targets
	return p
}

// pending says whether apply has anything left to do or a target could not
// be read.
func (p infraPlan) pending() bool {
	return slices.ContainsFunc(p.Targets, func(t infraTargetPlan) bool { return len(t.Actions) > 0 || t.Problem != "" })
}

// infraObserved is what the cloud reports about a cluster, in one shape.
type infraObserved struct {
	State     string
	Location  string
	ID        string
	Endpoints []string
	Machines  []string
	Nodes     int
	Zones     int
	Labels    map[string]string
	Network   infraObservedNetwork
}

func planInfra(ctx context.Context, f infraFile, only string) (infraPlan, error) {
	plan := infraPlan{Installation: f.Installation, Targets: []infraTargetPlan{}}
	for _, t := range f.Targets {
		if only != "" && t.Name != only {
			continue
		}
		plan.Targets = append(plan.Targets, planInfraTarget(ctx, f, t))
	}
	if only != "" && len(plan.Targets) == 0 {
		return plan, fmt.Errorf("no target named %s in the file", only)
	}
	return plan, nil
}

func planInfraTarget(ctx context.Context, f infraFile, t infraTarget) infraTargetPlan {
	p := infraTargetPlan{Target: t.Name, Cloud: t.Cloud, Account: t.Account, Cluster: f.Cluster.Name, Actions: []infraAction{}}
	host, problem := infraTargetHost(ctx, t)
	if problem != "" {
		p.Status, p.Problem = "unknown", problem
		return p
	}
	p.Context = f.infraContext(t)
	need, why := f.needsCluster(ctx, t)
	observed, missing, problem := readInfraCluster(ctx, host, f.Cluster.Name, t)
	if problem == "" {
		switch {
		case !need && missing:
			return planClusterlessTarget(ctx, host, f, t, p, why)
		case !need:
			why = "it has one, and Differently never removes a cluster as a side effect, though no rule needs one (" + why +
				"). Its stacks stay on it unless their runsOn says otherwise. Once nothing runs on it, removing it is yours to do; apply then gives the target its network alone"
		}
		p.Gets, p.Why = "cluster", why
		if need && missing && f.offCluster != nil {
			p.OffCluster = f.offCluster(ctx, t)
		}
		if problems := t.networkProblems(manifest.WithCluster); len(problems) > 0 {
			p.Status, p.Problem = "unknown", problems[0].String()
			return p
		}
	}
	if t.Network != nil && problem == "" {
		p.Network = &infraNetworkPlan{Uses: infraNetworkWords(t)}
		if missing {
			// The cluster would be created in the network: check it first,
			// and create nothing in a network that is not ready.
			network := checkInfraNetwork(ctx, host, f, t)
			p.Network = &network
			if len(network.Problems) > 0 {
				p.Status, p.Problem = "missing", "The network is not ready for a cluster (above), so nothing is created in it. Its owner makes the changes listed; then run diff again."
				return p
			}
		}
	}
	switch {
	case problem != "":
		p.Status, p.Problem = "unknown", problem
		return p
	case missing && t.Cloud == "aws":
		// An EKS cluster needs a VPC, roles and a node group first: it is
		// created only from the rendered Terraform files, never by the
		// create commands --add-only runs.
		p.Status, p.filesOnly = "missing", true
		p.Problem = "An EKS cluster is created only from the rendered Terraform files, with its VPC, roles and node group; run apply without --add-only."
		return p
	case missing:
		p.Status = "missing"
		shape := clusterShape{Name: f.Cluster.Name, Location: t.Location, Group: t.ResourceGroup, MachineType: f.machineType(t),
			Nodes: f.Cluster.Nodes.Count, Labels: f.labels(), Network: t.Network}
		if t.Cloud == "azure" {
			// A resource group that exists may be shared: it is used as it
			// is, never re-created with this file's tags.
			exists, err := toolRun(ctx, "az", "group", "exists", "--name", t.ResourceGroup, "--subscription", t.Account, "--only-show-errors")
			if err != nil {
				p.Status, p.Problem = "unknown", "Could not check resource group "+t.ResourceGroup+": "+toolProblem(err)
				return p
			}
			shape.CreateGroup = strings.TrimSpace(exists) != "true"
		}
		kind := map[string]string{"gcp": "GKE", "azure": "AKS"}[t.Cloud]
		create := clusterCreateCommands(host, shape)
		// The sequence ends by connecting kubectl; connect it under the
		// target's own context name, as every later step expects.
		create[len(create)-1] = infraConnectCommand(host, f, t, p.Context)
		p.Actions = append(p.Actions, infraAction{
			Description: fmt.Sprintf("Create %s cluster %s in %s with %d × %s, then connect kubectl", kind, f.Cluster.Name, t.Location, f.Cluster.Nodes.Count, f.machineType(t)),
			Commands:    create,
		})
		if f.Runtime.OpenSandbox {
			p.Actions = append(p.Actions, infraOpenSandboxAction(p.Context, infraGKESnapshots(f, t)))
		}
		if f.Runtime.Ingress != nil {
			p.Actions = append(p.Actions, f.ingressAction(t, p.Context))
		}
		return p
	}
	p.Status = "present"
	if !slices.ContainsFunc([]string{"RUNNING", "Succeeded", "ACTIVE"}, func(s string) bool { return strings.EqualFold(s, observed.State) }) {
		p.Problem = "Cluster " + f.Cluster.Name + " is " + describeState(observed.State) + ". Wait for it to finish, or fix it in the cloud, then run diff again."
		return p
	}
	p.Drift = clusterDrift(f, t, observed)
	for _, d := range infraNetworkDrift(t, observed.Network) {
		p.Drift = append(p.Drift, infraDrift{What: d, Apply: driftLeaves, kind: "network", addOnly: true})
	}
	missingLabels, conflicts := infraMissingLabels(f.labels(), observed.Labels)
	if owner := observed.Labels["differently-installation"]; owner != "" && owner != f.Installation {
		// Another installation's cluster: nothing is relabelled or installed.
		p.Problem = "Cluster " + f.Cluster.Name + " belongs to installation " + owner + ", not " + f.Installation +
			". Use another cluster name, or change installation if the file should own it."
		return p
	}
	for _, c := range conflicts {
		p.Drift = append(p.Drift, infraDrift{What: "label " + c, Apply: driftLeaves, kind: "label", addOnly: true})
	}
	if len(missingLabels) > 0 {
		if command := infraLabelCommand(host, f.Cluster.Name, t, observed.ID, missingLabels); command != nil {
			p.Actions = append(p.Actions, infraAction{Description: "Add the ownership labels " + strings.Join(missingLabels, ", ") + " so cloud inventory finds the cluster",
				Commands: [][]string{command}})
		}
	}
	connected := infraContextMatches(ctx, p.Context, observed.Endpoints)
	p.connected = connected
	if _, err := toolLook("gke-gcloud-auth-plugin"); err != nil && !connected && t.Cloud == "gcp" {
		// Without it every kubectl and helm call against GKE fails.
		p.Actions = append(p.Actions, infraAction{Description: "Install gke-gcloud-auth-plugin, which kubectl needs to reach GKE (if gcloud came from a package manager, install the plugin with it instead)",
			Commands: [][]string{{"gcloud", "components", "install", "gke-gcloud-auth-plugin", "--quiet"}}})
	}
	if !connected {
		p.Actions = append(p.Actions, infraAction{Description: "Connect kubectl to " + f.Cluster.Name + " as context " + p.Context,
			Commands: [][]string{infraConnectCommand(host, f, t, p.Context)}})
	}
	if f.Runtime.OpenSandbox {
		if !connected {
			p.Actions = append(p.Actions, infraOpenSandboxAction(p.Context, infraGKESnapshots(f, t)))
		} else {
			switch runtime, err := infraOpenSandboxPresent(ctx, p.Context); {
			case err != nil:
				p.Problem = "Could not check OpenSandbox on " + p.Context + ": " + toolProblem(err)
			case !runtime:
				p.Actions = append(p.Actions, infraOpenSandboxAction(p.Context, infraGKESnapshots(f, t)))
			}
		}
	}
	if in := f.Runtime.Ingress; in != nil {
		if !connected {
			p.Actions = append(p.Actions, f.ingressAction(t, p.Context))
			return p
		}
		switch state, err := readIngress(ctx, p.Context); {
		case err != nil:
			p.Problem = "Could not check the ingress on " + p.Context + ": " + toolProblem(err)
		case !state.matches(*in, false):
			p.Actions = append(p.Actions, f.ingressAction(t, p.Context))
		default:
			p.Ingress = &state
		}
	}
	return p
}

// afterDeploy says what apply does on each cluster once its files are
// deployed: only what the file asks for.
func (f infraFile) afterDeploy() string {
	return "After each deploy, apply " + f.clusterSteps("connects kubectl", "installs") + "."
}

// afterHand is the same, as what to run apply for.
func (f infraFile) afterHand() string {
	return f.clusterSteps("connect kubectl", "install")
}

// clusterSteps lists what apply does on a cluster beyond its files:
// connect kubectl, then install what runtime asks for.
func (f infraFile) clusterSteps(connect, install string) string {
	steps := []string{connect}
	var installs []string
	if f.Runtime.OpenSandbox {
		installs = append(installs, "OpenSandbox")
	}
	if f.Runtime.Ingress != nil {
		installs = append(installs, "the ingress controller and certificate issuer")
	}
	if len(installs) > 0 {
		steps = append(steps, install+" "+strings.Join(installs, " and "))
	}
	return strings.Join(steps, " and ")
}

// ingressAction is the Install ingress step for one target's cluster.
func (f infraFile) ingressAction(t infraTarget, kubeContext string) infraAction {
	action := infraIngressAction(kubeContext, *f.Runtime.Ingress)
	action.cloud, action.ingress = t.Cloud, *f.Runtime.Ingress
	return action
}

// infraConnectCommand adds the cluster's credentials under the target's
// kubectl context.
func infraConnectCommand(host installHost, f infraFile, t infraTarget, kubeContext string) []string {
	if t.Cloud == "aws" {
		return awsArgs(t, "aws", "eks", "update-kubeconfig", "--name", f.Cluster.Name, "--alias", kubeContext)
	}
	connect := installConnectCommand(host, f.Cluster.Name, t.Location, t.ResourceGroup)
	if t.Cloud == "azure" {
		// az names the context after the cluster unless told otherwise.
		connect = append(connect, "--context", kubeContext)
	}
	return connect
}

// infraAWSAccountProblem checks that the aws CLI is signed in to the
// target's account: a profile pointed elsewhere would read, and then create, in
// someone else's account.
func infraAWSAccountProblem(ctx context.Context, t infraTarget) string {
	raw, err := toolRun(ctx, "aws", awsArgs(t, "sts", "get-caller-identity", "--output", "json")...)
	if err != nil {
		return infraAWSProblem(err)
	}
	var who struct{ Account string }
	if json.Unmarshal([]byte(raw), &who) != nil || who.Account == "" {
		return "aws sts get-caller-identity returned no account."
	}
	if who.Account != t.Account {
		return "The aws CLI is signed in to account " + who.Account + ", not " + t.Account + ". Set profile on the target, or sign in to that account."
	}
	return ""
}

// infraAWSProblem explains an aws CLI failure in the wizard's terms.
func infraAWSProblem(err error) string {
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "expiredtoken") || strings.Contains(lower, "token included in the request is expired") ||
		strings.Contains(lower, "sso session") || strings.Contains(lower, "token has expired"):
		return "Your aws sign-in expired. Sign in again (aws sso login, or refresh your credentials), then run diff again."
	case strings.Contains(lower, "unable to locate credentials") || strings.Contains(lower, "could not be found") && strings.Contains(lower, "profile"):
		return "The aws CLI has no credentials for this target. Sign in (aws configure sso, or aws configure), or set profile on the target."
	case strings.Contains(lower, "accessdenied") || strings.Contains(lower, "not authorized to perform"):
		return "Your aws identity cannot read EKS clusters in this account. Ask for eks:DescribeCluster and eks:ListNodegroups, or use another profile. The CLI said: " + toolProblem(err)
	}
	return "The aws CLI failed: " + toolProblem(err)
}

func readEKSCluster(ctx context.Context, name string, t infraTarget) (infraObserved, bool, string) {
	var o infraObserved
	raw, err := toolRun(ctx, "aws", awsArgs(t, "eks", "describe-cluster", "--name", name, "--output", "json")...)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "resourcenotfoundexception") {
			return o, true, ""
		}
		return o, false, infraAWSProblem(err)
	}
	var described struct {
		Cluster struct {
			ARN, Status, Endpoint string
			Tags                  map[string]string
			ResourcesVpcConfig    struct {
				VpcID     string   `json:"vpcId"`
				SubnetIDs []string `json:"subnetIds"`
			}
		}
	}
	if json.Unmarshal([]byte(raw), &described) != nil {
		return o, false, "aws returned an unreadable description of " + name + "."
	}
	c := described.Cluster
	o = infraObserved{State: c.Status, Location: t.Location, ID: c.ARN, Labels: c.Tags, Zones: 1,
		Endpoints: []string{strings.TrimPrefix(c.Endpoint, "https://")},
		Network:   infraObservedNetwork{ID: c.ResourcesVpcConfig.VpcID, Subnets: c.ResourcesVpcConfig.SubnetIDs}}
	raw, err = toolRun(ctx, "aws", awsArgs(t, "eks", "list-nodegroups", "--cluster-name", name, "--output", "json")...)
	if err != nil {
		return o, false, infraAWSProblem(err)
	}
	var groups struct{ Nodegroups []string }
	if json.Unmarshal([]byte(raw), &groups) != nil {
		return o, false, "aws returned an unreadable node group list for " + name + "."
	}
	for _, group := range groups.Nodegroups {
		if !installNamePart.MatchString(group) {
			continue
		}
		raw, err := toolRun(ctx, "aws", awsArgs(t, "eks", "describe-nodegroup", "--cluster-name", name, "--nodegroup-name", group, "--output", "json")...)
		if err != nil {
			return o, false, infraAWSProblem(err)
		}
		var described struct {
			Nodegroup struct {
				InstanceTypes []string
				ScalingConfig struct{ DesiredSize int }
			}
		}
		if json.Unmarshal([]byte(raw), &described) != nil {
			return o, false, "aws returned an unreadable description of node group " + group + "."
		}
		o.Nodes += described.Nodegroup.ScalingConfig.DesiredSize
		o.Machines = append(o.Machines, described.Nodegroup.InstanceTypes...)
	}
	return o, false, ""
}

func describeState(state string) string {
	if state == "" {
		return "in an unreported state"
	}
	return strings.ToLower(state)
}

func infraOpenSandboxAction(kubeContext string, snapshots *openSandboxSnapshots) infraAction {
	description := "Install OpenSandbox " + openSandboxRelease.Version + " on " + kubeContext
	if snapshots != nil {
		description += ", keeping stopped sandboxes and snapshots in " + snapshots.Registry
	}
	return infraAction{
		Description: description + " (skipped if its server is already there)",
		Commands:    openSandboxReview(kubeContext, snapshots),
		OpenSandbox: kubeContext,
		snapshots:   snapshots,
	}
}

// readInfraCluster describes one cluster. missing means the cloud said it does
// not exist (or cannot exist yet because the API or provider is off, which
// the create sequence turns on first); problem is anything else.
func readInfraCluster(ctx context.Context, host installHost, name string, t infraTarget) (infraObserved, bool, string) {
	var o infraObserved
	if t.Cloud == "aws" {
		return readEKSCluster(ctx, name, t)
	}
	if t.Cloud == "azure" {
		raw, err := toolRun(ctx, "az", "aks", "show", "--resource-group", t.ResourceGroup, "--name", name, "--subscription", t.Account, "--output", "json", "--only-show-errors")
		if err != nil {
			return o, infraNotFound(err), infraReadProblem(host, err)
		}
		var cluster struct {
			ID, Location, ProvisioningState, FQDN, PrivateFQDN string
			Tags                                               map[string]string
			AgentPoolProfiles                                  []struct {
				VMSize       string
				Count        int
				VnetSubnetID string `json:"vnetSubnetId"`
			}
			NetworkProfile struct{ PodCidr, ServiceCidr string }
		}
		if json.Unmarshal([]byte(raw), &cluster) != nil {
			return o, false, "az returned an unreadable description of " + name + "."
		}
		o = infraObserved{State: cluster.ProvisioningState, Location: cluster.Location, ID: cluster.ID, Labels: cluster.Tags, Zones: 1,
			Endpoints: []string{cluster.FQDN, cluster.PrivateFQDN},
			Network:   infraObservedNetwork{PodRange: cluster.NetworkProfile.PodCidr, ServiceRange: cluster.NetworkProfile.ServiceCidr}}
		for _, pool := range cluster.AgentPoolProfiles {
			o.Nodes += pool.Count
			o.Machines = append(o.Machines, pool.VMSize)
			o.Network.Subnets = append(o.Network.Subnets, pool.VnetSubnetID)
		}
		return o, false, ""
	}
	raw, err := toolRun(ctx, "gcloud", "container", "clusters", "describe", name, "--location="+t.Location, "--project="+t.Account,
		"--account="+host.Identity, "--format=json")
	if err != nil {
		return o, infraNotFound(err), infraReadProblem(host, err)
	}
	var cluster struct {
		Status, Location, Endpoint, SelfLink string
		CurrentNodeCount                     int
		Locations                            []string
		ResourceLabels                       map[string]string
		NodePools                            []struct {
			Config struct{ MachineType string }
		}
		NetworkConfig      struct{ Network, Subnetwork string }
		IPAllocationPolicy struct {
			ClusterSecondaryRangeName  string
			ServicesSecondaryRangeName string
		} `json:"ipAllocationPolicy"`
	}
	if json.Unmarshal([]byte(raw), &cluster) != nil {
		return o, false, "gcloud returned an unreadable description of " + name + "."
	}
	o = infraObserved{State: cluster.Status, Location: cluster.Location, ID: cluster.SelfLink, Labels: cluster.ResourceLabels,
		Nodes: cluster.CurrentNodeCount, Zones: max(1, len(cluster.Locations)), Endpoints: []string{cluster.Endpoint},
		Network: infraObservedNetwork{ID: cluster.NetworkConfig.Network, Subnets: []string{cluster.NetworkConfig.Subnetwork},
			PodRange: cluster.IPAllocationPolicy.ClusterSecondaryRangeName, ServiceRange: cluster.IPAllocationPolicy.ServicesSecondaryRangeName}}
	for _, pool := range cluster.NodePools {
		o.Machines = append(o.Machines, pool.Config.MachineType)
	}
	return o, false, ""
}

func infraNotFound(err error) bool {
	lower := strings.ToLower(err.Error())
	for _, s := range []string{"notfound", "not found", "could not be found", "was not found", "code=404",
		// The create sequence enables the GKE API or registers AKS first.
		"has not been used in project", "service_disabled", "missingsubscriptionregistration", "not registered to use namespace"} {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

// infraReadProblem explains a failure that is not "missing", reusing the
// wizard's reading of cloud errors (billing, permissions, expired sign-in).
func infraReadProblem(host installHost, err error) string {
	if infraNotFound(err) {
		return ""
	}
	installListProblem(&host, err)
	return host.Message
}

// clusterDrift compares a present cluster with the file. Each line is a
// reading of --add-only, which changes no cluster; planInfraFiles says
// which lines the rendered files' plan changes.
func clusterDrift(f infraFile, t infraTarget, o infraObserved) []infraDrift {
	var drift []infraDrift
	add := func(kind, what string) {
		drift = append(drift, infraDrift{What: what, Apply: driftLeaves, kind: kind, addOnly: true})
	}
	if t.Cloud == "azure" && !strings.EqualFold(o.Location, t.Location) {
		add("location", fmt.Sprintf("location: the file says %s, the cluster is in %s", t.Location, orNone(o.Location)))
	}
	machines := slices.Compact(slices.Sorted(slices.Values(slices.DeleteFunc(slices.Clone(o.Machines), func(m string) bool { return m == "" }))))
	if len(machines) == 0 {
		// No node pool reported at all: there is no machine type or count
		// to compare, only the pool to make again.
		pool := infraNodePools[t.Cloud]
		drift = append(drift, infraDrift{What: fmt.Sprintf("the %s %s is missing", pool[0], pool[1]), Apply: driftLeaves, kind: "pool", missing: true, addOnly: true})
		return drift
	}
	if want := f.machineType(t); !slices.ContainsFunc(machines, func(m string) bool { return strings.EqualFold(m, want) }) {
		add("machine", fmt.Sprintf("machine type: the file says %s, the %ss use %s", want, infraNodePools[t.Cloud][0], strings.Join(machines, ", ")))
	}
	want := f.Cluster.Nodes.Count
	if t.Cloud == "gcp" && !infraZone.MatchString(t.Location) {
		// A regional GKE cluster puts count nodes in each of its zones.
		want *= o.Zones
	}
	if o.Nodes != want {
		add("nodes", fmt.Sprintf("nodes: the file says %d, the cluster has %d", want, o.Nodes))
	}
	return drift
}

// infraMissingLabels lists the ownership labels a cluster lacks. A label set
// to another value (managed-by=terraform) is a conflict: apply adds labels,
// it never overwrites one.
func infraMissingLabels(want, have map[string]string) (missing, conflicts []string) {
	for _, key := range slices.Sorted(maps.Keys(want)) {
		switch value, ok := have[key]; {
		case !ok:
			missing = append(missing, key+"="+want[key])
		case value != want[key]:
			conflicts = append(conflicts, fmt.Sprintf("%s: the file says %s, the cluster has %s", key, want[key], value))
		}
	}
	return missing, conflicts
}

// infraLabelCommand adds labels without removing any: gcloud's
// --update-labels and az tag's Merge both keep the others.
func infraLabelCommand(host installHost, name string, t infraTarget, id string, labels []string) []string {
	if t.Cloud == "aws" {
		// tag-resource sets the keys it is given and keeps every other tag.
		if !infraEKSARN.MatchString(id) {
			return nil
		}
		return awsArgs(t, "aws", "eks", "tag-resource", "--resource-arn", id, "--tags", strings.Join(labels, ","))
	}
	if t.Cloud == "azure" {
		if !strings.HasPrefix(id, "/subscriptions/") || strings.ContainsAny(id, " \t\n") {
			return nil
		}
		return append([]string{"az", "tag", "update", "--resource-id", id, "--operation", "Merge", "--output", "none", "--only-show-errors", "--tags"}, labels...)
	}
	return []string{"gcloud", "container", "clusters", "update", name, "--location=" + t.Location, "--project=" + t.Account,
		"--account=" + host.Identity, "--update-labels=" + strings.Join(labels, ","), "--quiet"}
}

// infraContextMatches says kubectl has the context and that it points at
// this cluster, the check the wizard makes before it trusts a context.
func infraContextMatches(ctx context.Context, kubeContext string, endpoints []string) bool {
	contexts, err := toolRun(ctx, "kubectl", "config", "get-contexts", "-o", "name")
	if err != nil || !slices.Contains(strings.Fields(contexts), kubeContext) {
		return false
	}
	raw, err := toolRun(ctx, "kubectl", "config", "view", "--context", kubeContext, "--minify", "-o", "jsonpath={.clusters[0].cluster.server}")
	server, parseErr := url.Parse(strings.TrimSpace(raw))
	if err != nil || parseErr != nil || server.Hostname() == "" {
		return false
	}
	return slices.ContainsFunc(endpoints, func(e string) bool { return e != "" && strings.EqualFold(e, server.Hostname()) })
}

func infraOpenSandboxPresent(ctx context.Context, kubeContext string) (bool, error) {
	_, err := toolRun(ctx, "kubectl", "--context", kubeContext, "-n", openSandboxSystem, "get", "service", "opensandbox-server", "-o", "name")
	if err == nil {
		return true, nil
	}
	if lower := strings.ToLower(err.Error()); strings.Contains(lower, "notfound") || strings.Contains(lower, "not found") {
		return false, nil
	}
	return false, err
}

// applyInfra runs a plan's actions target by target. A failed target stops
// its own remaining steps and the others still run.
func applyInfra(ctx context.Context, plan infraPlan, progress func(string)) error {
	var failed []string
	for _, target := range plan.Targets {
		for _, action := range target.Actions {
			progress(target.Target + ": " + action.Description)
			if err := runInfraAction(ctx, action, func(step string) { progress(target.Target + ":   " + step) }); err != nil {
				progress(target.Target + ": failed: " + err.Error())
				failed = append(failed, target.Target)
				break
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("apply did not finish for %s. Run diff to see what completed, then apply again", strings.Join(failed, ", "))
	}
	return nil
}

func runInfraAction(ctx context.Context, action infraAction, progress func(string)) error {
	if action.run != nil {
		return action.run(ctx, progress)
	}
	if action.OpenSandbox != "" {
		present, err := infraOpenSandboxPresent(ctx, action.OpenSandbox)
		if err != nil {
			return err
		}
		if present {
			progress("OpenSandbox is already installed")
			return nil
		}
		return installOpenSandbox(ctx, action.OpenSandbox, action.snapshots, progress)
	}
	if action.Ingress != "" {
		return installIngress(ctx, action.Ingress, action.cloud, false, action.ingress, progress)
	}
	for _, command := range action.Commands {
		if len(command) == 0 {
			return errors.New("empty command")
		}
		tool, ok := infraTools[command[0]]
		if !ok {
			return fmt.Errorf("apply cannot run %s", command[0])
		}
		progress(installFixStep(command))
		if _, err := installExec(ctx, installFixStep(command), nil, tool, command[1:]...); err != nil {
			return err
		}
	}
	return nil
}

func writeInfraPlan(w io.Writer, plan infraPlan) {
	for _, t := range plan.Targets {
		if t.Gets == "network" {
			fmt.Fprintf(w, "%s (%s %s): no cluster\n", t.Target, t.Cloud, t.Account)
			fmt.Fprintf(w, "  gets its network and state bucket, and no cluster: %s\n", t.Why)
			if t.ClusterWhen != "" {
				fmt.Fprintf(w, "  %s\n", t.ClusterWhen)
			}
		} else {
			fmt.Fprintf(w, "%s (%s %s): cluster %s %s\n", t.Target, t.Cloud, t.Account, t.Cluster, t.Status)
			if t.Why != "" {
				fmt.Fprintf(w, "  gets a cluster: %s\n", t.Why)
			}
			if t.OffCluster != "" {
				fmt.Fprintf(w, "  %s\n", t.OffCluster)
			}
		}
		for _, n := range []struct {
			label string
			plan  *infraNetworkPlan
		}{{"network", t.Network}, {"existing", t.Existing}} {
			if n.plan == nil {
				continue
			}
			fmt.Fprintf(w, "  %s: %s\n", n.label, n.plan.Uses)
			for _, c := range n.plan.Checked {
				fmt.Fprintf(w, "    checked: %s\n", c)
			}
			for _, c := range n.plan.Notes {
				fmt.Fprintf(w, "    note: %s\n", c)
			}
			for _, c := range n.plan.Problems {
				fmt.Fprintf(w, "    ! %s\n", c)
			}
		}
		if t.Problem != "" {
			fmt.Fprintf(w, "  ! %s\n", t.Problem)
		}
		for _, d := range t.Drift {
			fmt.Fprintf(w, "  ~ %s\n", d.line())
		}
		for _, c := range t.Changes {
			fmt.Fprintf(w, "  > %s\n", c)
		}
		for _, a := range t.Actions {
			fmt.Fprintf(w, "  + %s\n", a.Description)
			for _, c := range a.Commands {
				fmt.Fprintf(w, "      %s\n", strings.Join(c, " "))
			}
		}
		if len(t.Actions) == 0 && t.Problem == "" {
			fmt.Fprintln(w, "  Nothing to do.")
		}
		if t.Ingress != nil {
			fmt.Fprintf(w, "  %s\n", ingressDNS(*t.Ingress))
		}
	}
}

func infraCmds() []*cobra.Command {
	var file, target, dir string
	var yes, addOnly bool
	addFlags := func(cmd *cobra.Command) {
		cmd.Flags().StringVarP(&file, "file", "f", "", "differently.yaml version 2 (a file or a setup folder), or an older infrastructure.yaml (default: whichever is here)")
		cmd.Flags().StringVar(&target, "target", "", "only this target")
	}
	var source string
	loaded := false
	load := func(cmd *cobra.Command) (infraFile, error) {
		if file == "" {
			file = infraDefaultSource()
		}
		warn := cmd.ErrOrStderr()
		if loaded {
			warn = io.Discard // apply reads the file again afterwards; one note is enough
		}
		f, label, err := loadInfra(file, warn)
		source, loaded = label, true
		return f, err
	}
	read := func(cmd *cobra.Command) (infraPlan, error) {
		f, err := load(cmd)
		if err != nil {
			return infraPlan{}, err
		}
		return planInfra(cmd.Context(), f, target)
	}
	diff := &cobra.Command{Use: "diff", Short: "Compare each target's cluster or network in differently.yaml with what the signed-in cloud CLIs can see", Args: cobra.NoArgs,
		Long: `Reads each target through the signed-in cloud CLI and lists what
differently cloud apply would do. It changes nothing in the clouds.

For a cluster that is missing or differs from its rendered Terraform files,
apply would apply those files. With --add-only it would create what is
missing and change nothing else. For a target whose stacks run on its
cloud's container service, apply would create only the network they run
in. Apply would then connect kubectl to each cluster and install what
runtime asks for: OpenSandbox with runtime.opensandbox, and the ingress
controller and certificate issuer with runtime.ingress. Once the ingress is
there, diff reports the address to point DNS at.

A present cluster that differs from the file is listed line by line, each
saying whether apply changes it: only the rendered files' plan changes a
cluster, and --add-only never does. A target that gets no cluster says what
would give it one.

Diff writes the generated files into the cache and shows the plan of the
installed OpenTofu or Terraform in plain words.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := load(cmd)
			if err != nil {
				return err
			}
			f.addOnly = addOnly
			plan, err := planInfra(cmd.Context(), f, target)
			if err != nil {
				return err
			}
			if !addOnly {
				if err := infraRequireTerraform(cmd, f, target); err != nil {
					return err
				}
				// What apply would deploy, from where it would render it.
				if dir == "" {
					if dir, err = infraRenderDir(file); err != nil {
						return err
					}
				}
				unlock, err := tfrun.LockDir(cmd.Context(), dir)
				if err != nil {
					return err
				}
				defer unlock()
				plan = planInfraFiles(cmd.Context(), f, plan, infraFilesOptions{Dir: dir, Source: source})
			}
			if flagOutput == "json" {
				return cloudJSON(cmd.OutOrStdout(), cloudDiffAnswer(plan, target, fileArgs(cmd, "")))
			}
			writeInfraPlan(cmd.OutOrStdout(), plan)
			return nil
		}}
	apply := &cobra.Command{Use: "apply", Short: "Create or change each target's cluster or network from its rendered files, then connect kubectl and install what runtime asks for",
		Long: `Makes the clouds match the targets in differently.yaml (version 2:
installation, cluster, runtime and targets) or an older infrastructure.yaml.
A target that needs a cluster gets the cluster, a kubectl context and,
with runtime.opensandbox, OpenSandbox. A target whose stacks run on its
cloud's container service gets only the network they run in.

Apply renders each target's files into the setup folder's cache, as
differently cloud render does. It plans and applies them with the OpenTofu
or Terraform you have installed, 1.11.1 or later. When both are installed,
DIFFERENTLY_TERRAFORM or differently tools use chooses. The state is in a
private bucket per target that the first apply --yes creates.

A target whose plan changes something is applied. The files own what they
create, so a cluster that differs is changed to match. A target whose plan
is empty is not applied again. Apply then connects kubectl and installs,
with runtime.opensandbox, OpenSandbox and, with runtime.ingress, the same
ingress controller and certificate issuer on every cloud (differently cloud
ingress --help).

Apply leaves alone a cluster labelled for another installation, and one
that is busy, failed, or not in this target's Terraform state. It creates
an Azure resource group when it is missing and otherwise uses it as it is.
It never changes the group's tags.

Before anything is deployed, apply shows the tool's plan in plain words,
with and without --yes. A target whose plan fails is not deployed, and
apply runs exactly the plan it showed. Without --yes it changes nothing
and exits 3 when there was something to apply, so a script never takes the
plan for a change.

With --add-only, apply creates what is missing with the cloud CLIs directly
instead, and only adds. It never resizes, replaces or deletes, and never
rewrites a resource group's tags. It reports drift and does not change it.
It cannot create an EKS cluster, which needs the rendered VPC, roles and
node group.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := load(cmd)
			if err != nil {
				return err
			}
			f.addOnly = addOnly
			plan, err := planInfra(cmd.Context(), f, target)
			if err != nil {
				return err
			}
			out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
			// With -o json the words go to standard error and the answer
			// alone to standard output, once apply has stopped.
			applied := false
			report := func(plan infraPlan, err error) error {
				if flagOutput != "json" {
					return err
				}
				if werr := cloudJSON(cmd.OutOrStdout(), cloudApplyAnswer(plan, applied, err, target, fileArgs(cmd, ""))); werr != nil {
					return werr
				}
				return err
			}
			if flagOutput == "json" {
				out = errOut
			}
			files := !addOnly
			if files {
				if err := infraRequireTerraform(cmd, f, target); err != nil {
					return err
				}
				if dir == "" {
					if dir, err = infraRenderDir(file); err != nil {
						return err
					}
				}
				unlock, err := tfrun.LockDir(cmd.Context(), dir)
				if err != nil {
					return err
				}
				defer unlock()
				rendered, notes, err := renderInfra(f.withPlan(plan), source, target)
				if err != nil {
					return err
				}
				for _, n := range notes {
					fmt.Fprintln(errOut, n)
				}
				if err := writeInfraRender(out, dir, rendered, target); err != nil {
					return err
				}
				fmt.Fprintln(out)
				// With --yes a Terraform target's state bucket is created, so the
				// plan shown is the one applied.
				plan = planInfraFiles(cmd.Context(), f, plan, infraFilesOptions{Dir: dir, Source: source, CreateState: yes, Progress: errOut})
			}
			writeInfraPlan(out, plan)
			if !slices.ContainsFunc(plan.Targets, func(t infraTargetPlan) bool { return len(t.Actions) > 0 }) {
				if plan.pending() {
					return report(plan, errors.New("nothing can be applied until the problems above are fixed"))
				}
				return report(plan, nil)
			}
			clusters := slices.ContainsFunc(plan.Targets, func(t infraTargetPlan) bool { return len(t.Actions) > 0 && !t.clusterless })
			if files && clusters {
				fmt.Fprintln(out, "\n"+f.afterDeploy())
			}
			if !yes {
				billed := "Creating clusters is billed by the cloud."
				if !clusters {
					billed = "What they create is billed by the cloud."
				}
				// Exit 3: a script that checks the status never takes the
				// plan for a change.
				return report(plan, notApplied(errors.New("nothing was applied: review the steps above, then run again with --yes. "+billed)))
			}
			applied = true
			run, cancel := context.WithTimeout(cmd.Context(), time.Duration(len(plan.Targets))*45*time.Minute)
			defer cancel()
			progress := func(step string) { fmt.Fprintln(errOut, step) }
			var applyErr error
			if files {
				applyErr = applyInfraFiles(run, f, plan, target, progress)
			} else {
				applyErr = applyInfra(run, plan, progress)
			}
			after, err := read(cmd)
			if err != nil {
				return report(plan, errors.Join(applyErr, err))
			}
			if files {
				// What only the rendered files create is not left to do.
				after = after.withoutFilesOnly()
			}
			after = after.readAfterApply()
			fmt.Fprintln(out, "\nAfter apply:")
			writeInfraPlan(out, after)
			if applyErr == nil && after.pending() {
				applyErr = errors.New("some targets still list problems or steps above. Fix the problems, or run diff again in a few minutes if the cloud is still catching up")
			}
			return report(after, applyErr)
		}}
	estimate := cloudEstimateCmd(load, &target)
	addFlags(estimate)
	addFlags(diff)
	addFlags(apply)
	apply.Flags().BoolVar(&yes, "yes", false, "run the listed steps")
	for _, c := range []*cobra.Command{diff, apply} {
		c.Flags().BoolVar(&addOnly, "add-only", false, "create what is missing with the cloud CLIs directly instead of deploying the rendered files; never resizes, deletes or rewrites a shared group's tags")
		c.Flags().StringVar(&dir, "dir", "", "render into this directory (default: ~/.differently/cache/<folder>/rendered)")
	}
	return []*cobra.Command{diff, apply, estimate, infraRenderCmd(), bootstrapCmd(), ingressCmd(), openSandboxCmd()}
}
