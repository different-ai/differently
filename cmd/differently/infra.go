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
)

// infrastructure.yaml describes the Kubernetes clusters an installation runs
// on in one shape for every cloud: the cluster, its nodes and its sandbox
// runtime once, then one target per cloud account and location. Only the
// targets name a cloud. `differently cloud diff` reads each target through the
// signed-in cloud CLI and lists what is missing; `differently cloud apply`
// creates only that. Apply never resizes, replaces or deletes anything: a
// cluster that differs from the file is reported, and left as it is.
type infraFile struct {
	Version      int           `json:"version"`
	Installation string        `json:"installation"`
	Cluster      infraCluster  `json:"cluster"`
	Runtime      infraRuntime  `json:"runtime"`
	Targets      []infraTarget `json:"targets"`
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
	// MachineType replaces the size class on this target only.
	MachineType string `json:"machineType,omitempty"`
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

// infraTools are the only programs apply runs: the wizard's, plus the AWS
// CLIs. The program always comes from this table, never from the file.
var infraTools = map[string]string{"gcloud": "gcloud", "az": "az", "helm": "helm", "kubectl": "kubectl", "aws": "aws", "eksctl": "eksctl"}

var (
	infraLabelValue  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	infraMachineType = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,63}$`)
	infraIdentity    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@+-]{0,253}$`)
	infraZone        = regexp.MustCompile(`-[a-z]$`)
	infraAWSAccount  = regexp.MustCompile(`^[0-9]{12}$`)
	infraAWSRegion   = regexp.MustCompile(`^[a-z]{2}(-gov|-iso[a-z]?)?-[a-z]+-[0-9]$`)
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
	if len(f.Targets) == 0 {
		return errors.New("add at least one target under targets")
	}
	seen, clusters := map[string]bool{}, map[string]string{}
	for i := range f.Targets {
		t := &f.Targets[i]
		where := fmt.Sprintf("targets[%d]", i)
		if !infraLabelValue.MatchString(t.Name) {
			return fmt.Errorf("%s: name must be 2–63 lowercase letters, digits or hyphens, starting with a letter", where)
		}
		if seen[t.Name] {
			return fmt.Errorf("%s: target %s is listed twice", where, t.Name)
		}
		seen[t.Name] = true
		if t.Profile != "" && t.Cloud != "aws" {
			return fmt.Errorf("%s: profile is for AWS targets", where)
		}
		switch t.Cloud {
		case "gcp":
			if t.ResourceGroup != "" {
				return fmt.Errorf("%s: resourceGroup is for Azure targets", where)
			}
		case "aws":
			if t.ResourceGroup != "" || t.Identity != "" {
				return fmt.Errorf("%s: resourceGroup and identity are for Azure and Google Cloud targets; AWS uses profile", where)
			}
			if !infraAWSAccount.MatchString(t.Account) {
				return fmt.Errorf("%s: account must be the 12-digit AWS account ID", where)
			}
			if !infraAWSRegion.MatchString(t.Location) {
				return fmt.Errorf("%s: location must be an AWS region such as us-east-1", where)
			}
			if t.Profile != "" && !infraAWSProfile.MatchString(t.Profile) {
				return fmt.Errorf("%s: profile must be an aws CLI profile name", where)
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
		default:
			return fmt.Errorf("%s: cloud must be gcp, azure or aws", where)
		}
		if t.Account == "" || !installNamePart.MatchString(t.Account) {
			return fmt.Errorf("%s: account must be the Google Cloud project ID or Azure subscription ID", where)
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
		// Two targets naming one cluster would create it, label it and
		// connect it twice under two names.
		where2 := t.Location
		if t.Cloud == "azure" {
			where2 = t.ResourceGroup
		}
		key := strings.Join([]string{t.Cloud, t.Account, where2}, "/")
		if other, ok := clusters[key]; ok {
			return fmt.Errorf("%s: targets %s and %s name the same cluster", where, other, t.Name)
		}
		clusters[key] = t.Name
	}
	return nil
}

// infraContext is the kubectl context a target's cluster gets. GKE's
// generated name is unique; AKS and EKS would otherwise both take the
// cluster name, so two targets would share one context.
func (f infraFile) infraContext(t infraTarget) string {
	if t.Cloud == "gcp" {
		return strings.Join([]string{"gke", t.Account, t.Location, f.Cluster.Name}, "_")
	}
	return f.Cluster.Name + "-" + t.Name
}

// awsArgs scopes an aws or eksctl command to the target's region and profile.
func awsArgs(t infraTarget, args ...string) []string {
	args = append(args, "--region", t.Location)
	if t.Profile != "" {
		args = append(args, "--profile", t.Profile)
	}
	return args
}

// eksClusterConfig is the eksctl ClusterConfig for a new EKS cluster: one
// managed node group of the file's size and count, OIDC for workload
// identity, and the VPC CNI with NetworkPolicy enforced, as GKE's
// Dataplane V2 and AKS's Cilium enforce it.
func eksClusterConfig(f infraFile, t infraTarget) string {
	n := f.Cluster.Nodes.Count
	cfg := map[string]any{
		"apiVersion": "eksctl.io/v1alpha5",
		"kind":       "ClusterConfig",
		"metadata":   map[string]any{"name": f.Cluster.Name, "region": t.Location, "tags": f.labels()},
		"iam":        map[string]any{"withOIDC": true},
		"addons": []any{map[string]any{"name": "vpc-cni", "version": "latest",
			"configurationValues": `{"enableNetworkPolicy":"true"}`}},
		"managedNodeGroups": []any{map[string]any{"name": "differently", "instanceType": f.machineType(t),
			"desiredCapacity": n, "minSize": n, "maxSize": n, "tags": f.labels()}},
	}
	raw, _ := yaml.Marshal(cfg)
	return string(raw)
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
// names the kubectl context the runtime goes into instead.
type infraAction struct {
	Description string     `json:"description"`
	Commands    [][]string `json:"commands,omitempty"`
	// Stdin is what a command reads, by its index in Commands: eksctl's
	// ClusterConfig. It is shown for review and holds no secret.
	Stdin       map[int]string `json:"stdin,omitempty"`
	OpenSandbox string         `json:"openSandbox,omitempty"`
}

type infraTargetPlan struct {
	Target  string `json:"target"`
	Cloud   string `json:"cloud"`
	Account string `json:"account"`
	Cluster string `json:"cluster"`
	Context string `json:"context"`
	// Status is missing, present or unknown (Problem says why).
	Status  string        `json:"status"`
	Problem string        `json:"problem,omitempty"`
	Drift   []string      `json:"drift,omitempty"`
	Actions []infraAction `json:"actions"`
}

type infraPlan struct {
	Installation string            `json:"installation"`
	Targets      []infraTargetPlan `json:"targets"`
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
	host := installHost{Platform: t.Cloud, Account: t.Account, Identity: t.Identity}
	tool := infraKinds[t.Cloud].Tool
	if _, err := toolLook(tool); err != nil {
		p.Status, p.Problem = "unknown", "Install "+tool+" and sign in to read this target."
		return p
	}
	if t.Cloud == "gcp" && host.Identity == "" {
		active, _ := toolRun(ctx, "gcloud", "config", "get-value", "account")
		host.Identity = strings.TrimSpace(active)
		if host.Identity == "" || host.Identity == "(unset)" || !infraIdentity.MatchString(host.Identity) {
			p.Status, p.Problem = "unknown", "Sign in with gcloud auth login, or set identity on the target."
			return p
		}
	}
	if t.Cloud == "aws" {
		if problem := infraAWSAccountProblem(ctx, t); problem != "" {
			p.Status, p.Problem = "unknown", problem
			return p
		}
	}
	p.Context = f.infraContext(t)
	observed, missing, problem := readInfraCluster(ctx, host, f.Cluster.Name, t)
	switch {
	case problem != "":
		p.Status, p.Problem = "unknown", problem
		return p
	case missing:
		p.Status = "missing"
		description := fmt.Sprintf("Create %s cluster %s in %s with %d × %s, then connect kubectl as %s", infraKinds[t.Cloud].Kind, f.Cluster.Name,
			t.Location, f.Cluster.Nodes.Count, f.machineType(t), p.Context)
		if t.Cloud == "aws" {
			if _, err := toolLook("eksctl"); err != nil {
				p.Problem = "Install eksctl (https://eksctl.io) to create EKS clusters: it creates the VPC, IAM roles and node group the cluster needs."
				return p
			}
			p.Actions = append(p.Actions, infraAction{Description: description,
				Commands: [][]string{
					awsArgs(t, "eksctl", "create", "cluster", "-f", "-"),
					awsArgs(t, "aws", "eks", "update-kubeconfig", "--name", f.Cluster.Name, "--alias", p.Context),
				},
				Stdin: map[int]string{0: eksClusterConfig(f, t)}})
			if f.Runtime.OpenSandbox {
				p.Actions = append(p.Actions, infraOpenSandboxAction(p.Context))
			}
			return p
		}
		shape := clusterShape{Name: f.Cluster.Name, Location: t.Location, Group: t.ResourceGroup, MachineType: f.machineType(t),
			Nodes: f.Cluster.Nodes.Count, Labels: f.labels(), Context: p.Context}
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
		p.Actions = append(p.Actions, infraAction{Description: description, Commands: clusterCreateCommands(host, shape)})
		if f.Runtime.OpenSandbox {
			p.Actions = append(p.Actions, infraOpenSandboxAction(p.Context))
		}
		return p
	}
	p.Status = "present"
	if !slices.ContainsFunc([]string{"RUNNING", "Succeeded", "ACTIVE"}, func(s string) bool { return strings.EqualFold(s, observed.State) }) {
		p.Problem = "Cluster " + f.Cluster.Name + " is " + describeState(observed.State) + ". Wait for it to finish, or fix it in the cloud, then run diff again."
		return p
	}
	p.Drift = infraDrift(f, t, observed)
	missingLabels, conflicts := infraMissingLabels(f.labels(), observed.Labels)
	if owner := observed.Labels["differently-installation"]; owner != "" && owner != f.Installation {
		// Another installation's cluster: nothing is relabelled or installed.
		p.Problem = "Cluster " + f.Cluster.Name + " belongs to installation " + owner + ", not " + f.Installation +
			". Use another cluster name, or change installation if the file should own it."
		return p
	}
	for _, c := range conflicts {
		p.Drift = append(p.Drift, "label "+c)
	}
	if len(missingLabels) > 0 {
		if command := infraLabelCommand(host, f.Cluster.Name, t, observed.ID, missingLabels); command != nil {
			p.Actions = append(p.Actions, infraAction{Description: "Add the ownership labels " + strings.Join(missingLabels, ", ") + " so cloud inventory finds the cluster",
				Commands: [][]string{command}})
		}
	}
	connected := infraContextMatches(ctx, p.Context, observed.Endpoints)
	if !connected {
		p.Actions = append(p.Actions, infraAction{Description: "Connect kubectl to " + f.Cluster.Name + " as context " + p.Context,
			Commands: [][]string{infraConnectCommand(host, f, t, p.Context)}})
	}
	if !f.Runtime.OpenSandbox {
		return p
	}
	if !connected {
		p.Actions = append(p.Actions, infraOpenSandboxAction(p.Context))
		return p
	}
	switch runtime, err := infraOpenSandboxPresent(ctx, p.Context); {
	case err != nil:
		p.Problem = "Could not check OpenSandbox on " + p.Context + ": " + toolProblem(err)
	case !runtime:
		p.Actions = append(p.Actions, infraOpenSandboxAction(p.Context))
	}
	return p
}

// infraConnectCommand adds the cluster's credentials under the target's
// context name.
func infraConnectCommand(host installHost, f infraFile, t infraTarget, kubeContext string) []string {
	switch t.Cloud {
	case "aws":
		return awsArgs(t, "aws", "eks", "update-kubeconfig", "--name", f.Cluster.Name, "--alias", kubeContext)
	case "azure":
		return append(installConnectCommand(host, f.Cluster.Name, t.Location, t.ResourceGroup), "--context", kubeContext)
	}
	return installConnectCommand(host, f.Cluster.Name, t.Location, t.ResourceGroup)
}

// infraAWSAccountProblem checks that the aws CLI is signed in to the
// target's account: a profile pointed elsewhere would create the cluster in
// someone else's account.
func infraAWSAccountProblem(ctx context.Context, t infraTarget) string {
	args := []string{"sts", "get-caller-identity", "--output", "json"}
	if t.Profile != "" {
		args = append(args, "--profile", t.Profile)
	}
	raw, err := toolRun(ctx, "aws", args...)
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

func describeState(state string) string {
	if state == "" {
		return "in an unreported state"
	}
	return strings.ToLower(state)
}

func infraOpenSandboxAction(kubeContext string) infraAction {
	return infraAction{
		Description: "Install OpenSandbox " + openSandboxRelease.Version + " on " + kubeContext + " (skipped if its server is already there)",
		Commands:    openSandboxReview(kubeContext),
		OpenSandbox: kubeContext,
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
				VMSize string
				Count  int
			}
		}
		if json.Unmarshal([]byte(raw), &cluster) != nil {
			return o, false, "az returned an unreadable description of " + name + "."
		}
		o = infraObserved{State: cluster.ProvisioningState, Location: cluster.Location, ID: cluster.ID, Labels: cluster.Tags, Zones: 1,
			Endpoints: []string{cluster.FQDN, cluster.PrivateFQDN}}
		for _, pool := range cluster.AgentPoolProfiles {
			o.Nodes += pool.Count
			o.Machines = append(o.Machines, pool.VMSize)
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
	}
	if json.Unmarshal([]byte(raw), &cluster) != nil {
		return o, false, "gcloud returned an unreadable description of " + name + "."
	}
	o = infraObserved{State: cluster.Status, Location: cluster.Location, ID: cluster.SelfLink, Labels: cluster.ResourceLabels,
		Nodes: cluster.CurrentNodeCount, Zones: max(1, len(cluster.Locations)), Endpoints: []string{cluster.Endpoint}}
	for _, pool := range cluster.NodePools {
		o.Machines = append(o.Machines, pool.Config.MachineType)
	}
	return o, false, ""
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
		}
	}
	if json.Unmarshal([]byte(raw), &described) != nil {
		return o, false, "aws returned an unreadable description of " + name + "."
	}
	c := described.Cluster
	endpoint := strings.TrimPrefix(c.Endpoint, "https://")
	o = infraObserved{State: c.Status, Location: t.Location, ID: c.ARN, Labels: c.Tags, Zones: 1, Endpoints: []string{endpoint}}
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

func infraDrift(f infraFile, t infraTarget, o infraObserved) []string {
	var drift []string
	if t.Cloud == "azure" && !strings.EqualFold(o.Location, t.Location) {
		drift = append(drift, fmt.Sprintf("location: the file says %s, the cluster is in %s", t.Location, o.Location))
	}
	if want := f.machineType(t); !slices.ContainsFunc(o.Machines, func(m string) bool { return strings.EqualFold(m, want) }) {
		drift = append(drift, fmt.Sprintf("machine type: the file says %s, the node pools use %s", want, strings.Join(slices.Compact(slices.Sorted(slices.Values(o.Machines))), ", ")))
	}
	want := f.Cluster.Nodes.Count
	if t.Cloud == "gcp" && !infraZone.MatchString(t.Location) {
		// A regional GKE cluster puts count nodes in each of its zones.
		want *= o.Zones
	}
	if o.Nodes != want {
		drift = append(drift, fmt.Sprintf("nodes: the file says %d, the cluster has %d", want, o.Nodes))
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
	if action.OpenSandbox != "" {
		present, err := infraOpenSandboxPresent(ctx, action.OpenSandbox)
		if err != nil {
			return err
		}
		if present {
			progress("OpenSandbox is already installed")
			return nil
		}
		return installOpenSandbox(ctx, action.OpenSandbox, progress)
	}
	for i, command := range action.Commands {
		if len(command) == 0 {
			return errors.New("empty command")
		}
		tool, ok := infraTools[command[0]]
		if !ok {
			return fmt.Errorf("apply cannot run %s", command[0])
		}
		var input []byte
		if stdin, ok := action.Stdin[i]; ok {
			input = []byte(stdin)
		}
		progress(installFixStep(command))
		if _, err := installExec(ctx, installFixStep(command), input, tool, command[1:]...); err != nil {
			return err
		}
	}
	return nil
}

func writeInfraPlan(w io.Writer, plan infraPlan) {
	for _, t := range plan.Targets {
		fmt.Fprintf(w, "%s (%s %s): cluster %s %s\n", t.Target, t.Cloud, t.Account, t.Cluster, t.Status)
		if t.Problem != "" {
			fmt.Fprintf(w, "  ! %s\n", t.Problem)
		}
		for _, d := range t.Drift {
			fmt.Fprintf(w, "  ~ %s (apply leaves this as it is)\n", d)
		}
		for _, a := range t.Actions {
			fmt.Fprintf(w, "  + %s\n", a.Description)
			for i, c := range a.Commands {
				fmt.Fprintf(w, "      %s\n", strings.Join(c, " "))
				if stdin, ok := a.Stdin[i]; ok {
					for _, line := range strings.Split(strings.TrimRight(stdin, "\n"), "\n") {
						fmt.Fprintf(w, "        | %s\n", line)
					}
				}
			}
		}
		if len(t.Actions) == 0 && t.Problem == "" {
			fmt.Fprintln(w, "  Nothing to do.")
		}
	}
}

func infraCmds() []*cobra.Command {
	var file, target string
	var yes bool
	addFlags := func(cmd *cobra.Command) {
		cmd.Flags().StringVarP(&file, "file", "f", "infrastructure.yaml", "the infrastructure file")
		cmd.Flags().StringVar(&target, "target", "", "only this target")
	}
	read := func(cmd *cobra.Command) (infraPlan, error) {
		f, err := readInfraFile(file)
		if err != nil {
			return infraPlan{}, err
		}
		return planInfra(cmd.Context(), f, target)
	}
	diff := &cobra.Command{Use: "diff", Short: "Compare infrastructure.yaml with the clusters the signed-in cloud CLIs can see", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			plan, err := read(cmd)
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				return cloudJSON(cmd.OutOrStdout(), plan)
			}
			writeInfraPlan(cmd.OutOrStdout(), plan)
			return nil
		}}
	apply := &cobra.Command{Use: "apply", Short: "Create what infrastructure.yaml lists and the clouds lack; never resizes or deletes", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			plan, err := read(cmd)
			if err != nil {
				return err
			}
			out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
			writeInfraPlan(out, plan)
			if !slices.ContainsFunc(plan.Targets, func(t infraTargetPlan) bool { return len(t.Actions) > 0 }) {
				if plan.pending() {
					return errors.New("nothing can be applied until the problems above are fixed")
				}
				return nil
			}
			if !yes {
				fmt.Fprintln(errOut, "Review the steps above, then run again with --yes. Creating clusters is billed by the cloud.")
				return nil
			}
			run, cancel := context.WithTimeout(cmd.Context(), time.Duration(len(plan.Targets))*45*time.Minute)
			defer cancel()
			applyErr := applyInfra(run, plan, func(step string) { fmt.Fprintln(errOut, step) })
			after, err := read(cmd)
			if err != nil {
				return errors.Join(applyErr, err)
			}
			fmt.Fprintln(out, "\nAfter apply:")
			writeInfraPlan(out, after)
			if applyErr == nil && after.pending() {
				applyErr = errors.New("some targets still list problems or steps above. Fix the problems, or run diff again in a few minutes if the cloud is still catching up")
			}
			return applyErr
		}}
	addFlags(diff)
	addFlags(apply)
	apply.Flags().BoolVar(&yes, "yes", false, "run the listed steps")
	return []*cobra.Command{diff, apply}
}
