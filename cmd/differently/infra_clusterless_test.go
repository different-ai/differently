package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// cloudRun runs differently cloud with args against the setup folder dir.
func cloudRun(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"cloud"}, append(args, "-f", dir)...))
	err := root.Execute()
	return out.String(), err
}

// setupFolder writes body as a setup folder's differently.yaml.
func setupFolder(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	writeSetupFile(t, dir, body)
	return dir
}

func writeSetupFile(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, manifest.FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A target nothing needs a cluster on gets its network and state bucket,
// and no cluster, on every cloud whose container service is built.
func TestCloudApplyGivesATargetWithoutAClusterItsNetwork(t *testing.T) {
	cases := []struct {
		cloud, target string
		service       platform.Name
		wants         []string
	}{
		{"aws", `{cloud: aws, account: "123456789012", location: us-east-1}`, platform.ECS,
			[]string{"prod (aws 123456789012): no cluster", "> create network (VPC) 10.42.0.0/16", "s3://differently-acme-prod-123456789012-state"}},
		{"gcp", `{cloud: gcp, account: demo-project, location: us-central1}`, platform.CloudRun,
			[]string{"prod (gcp demo-project): no cluster", "Turn on the APIs the target's network needs (they stay on)", "gcloud services enable compute.googleapis.com --project=demo-project"}},
		{"azure", `{cloud: azure, account: demo-subscription, location: eastus}`, platform.ContainerApps,
			[]string{"prod (azure demo-subscription): no cluster", "Register the resource providers the target's network needs",
				"az provider register --namespace Microsoft.App --subscription demo-subscription"}},
	}
	for _, c := range cases {
		t.Run(c.cloud, func(t *testing.T) {
			withPlatform(t, newFakePlatform(c.service))
			clouds := newFakeClouds(t)
			tf := newFakeTerraform(t, clouds)
			t.Setenv("DIFFERENTLY_HOME", t.TempDir())
			dir := setupFolder(t, "version: 2\ninstallation: acme\ntargets:\n  prod: "+c.target+"\n")

			wants := append(c.wants, "  gets its network and state bucket, and no cluster: no stack names target prod, and nothing else needs a cluster there")
			for _, command := range []string{"diff", "apply"} {
				// apply without --yes plans and exits 3, having changed
				// nothing.
				out, err := cloudRun(t, dir, command)
				if command == "diff" && err != nil || command == "apply" && exitCodeOf(err) != exitNotApplied {
					t.Fatalf("%s: %v\n%s", command, err, out)
				}
				for _, want := range wants {
					if !strings.Contains(out, want) {
						t.Errorf("%s lacks %q:\n%s", command, want, out)
					}
				}
				if strings.Contains(out, "kubectl") || strings.Contains(out, "OpenSandbox\n") {
					t.Errorf("%s: a target without a cluster connects no kubectl and installs nothing:\n%s", command, out)
				}
				if tf.applied() != 0 || len(clouds.ran) != 0 {
					t.Fatalf("%s changed something: %v %v", command, tf.ran, clouds.ran)
				}
			}
			if out, err := cloudRun(t, dir, "apply", "--add-only"); err == nil || !strings.Contains(out, "which --add-only does not deploy") {
				t.Errorf("--add-only on a target without a cluster: %v\n%s", err, out)
			}

			out, err := cloudRun(t, dir, "apply", "--yes")
			if err != nil {
				t.Fatalf("apply --yes: %v\n%s", err, out)
			}
			if tf.applied() != 1 || len(clouds.clusters) != 0 || len(clouds.contexts) != 0 || len(clouds.runtimes) != 0 {
				t.Fatalf("one apply of the network, and no cluster: %v clusters %v contexts %v\n%s", tf.ran, clouds.clusters, clouds.contexts, out)
			}
			for key, s := range tf.states {
				if !s.Network {
					t.Errorf("state %s holds a cluster", key)
				}
			}
			if out, err := cloudRun(t, dir, "apply", "--yes"); err != nil || tf.applied() != 1 || !strings.Contains(out, "Nothing to do.") {
				t.Fatalf("a second apply: %v %v\n%s", err, tf.ran, out)
			}
		})
	}
}

// A cluster that exists stays, though no rule needs it, and a target
// whose state holds one is never planned without it.
func TestCloudApplyNeverRemovesAClusterAsASideEffect(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ECS))
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	target := "targets:\n  prod: {cloud: aws, account: \"123456789012\", location: us-east-1}\n"
	dir := setupFolder(t, "version: 2\ninstallation: acme\nruntime: {opensandbox: true}\n"+target)
	if out, err := cloudRun(t, dir, "apply", "--yes"); err != nil || len(clouds.clusters) != 1 {
		t.Fatalf("OpenSandbox gives the target a cluster: %v\n%s", err, out)
	}
	if out, _ := cloudRun(t, dir, "diff"); !strings.Contains(out, "  gets a cluster: rule 2: the installation runs OpenSandbox") {
		t.Errorf("diff says why the target has a cluster:\n%s", out)
	}

	// Without OpenSandbox no rule needs it, and it stays.
	writeSetupFile(t, dir, "version: 2\ninstallation: acme\n"+target)
	out, err := cloudRun(t, dir, "apply", "--yes")
	if err != nil || tf.applied() != 1 || len(clouds.clusters) != 1 || !strings.Contains(out, "Nothing to do.") {
		t.Fatalf("a cluster no rule needs is kept: %v %v\n%s", err, tf.ran, out)
	}
	for _, want := range []string{
		"prod (aws 123456789012): cluster differently present",
		"  gets a cluster: it has one, and Differently never removes a cluster as a side effect, though no rule needs one (no stack names target prod, and nothing else needs a cluster there)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("apply lacks %q:\n%s", want, out)
		}
	}

	// Another cluster name: the cloud has no cluster of that name, but the
	// target's state holds the old one, which the network's files would
	// remove. Nothing is applied.
	writeSetupFile(t, dir, "version: 2\ninstallation: acme\ncluster: {name: renamed}\n"+target)
	out, err = cloudRun(t, dir, "apply", "--yes")
	if err == nil || tf.applied() != 1 || len(clouds.clusters) != 1 {
		t.Fatalf("a plan that removes a cluster must be refused: %v %v\n%s", err, tf.ran, out)
	}
	if !strings.Contains(out, "The plan would remove module.x.aws_eks_cluster.cluster, which this target's Terraform state") ||
		!strings.Contains(out, "Differently never removes a cluster as a side effect") {
		t.Errorf("the refusal does not say why:\n%s", out)
	}
}

// Nor does it remove anything else its files do not declare: an identity
// or a key the state holds may still serve what runs there. What the files
// declare it changes as the plan says.
func TestCloudApplyNeverRemovesWhatTheNetworkDoesNotDeclare(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ECS))
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	dir := setupFolder(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: us-east-1}\n")
	if out, err := cloudRun(t, dir, "apply", "--yes"); err != nil || tf.applied() != 1 {
		t.Fatalf("the network: %v\n%s", err, out)
	}

	tf.strays = []string{"module.vpc.aws_subnet.private[2]"}
	if out, err := cloudRun(t, dir, "apply", "--yes"); err != nil || tf.applied() != 2 {
		t.Fatalf("a subnet of the VPC the files declare is the plan's to change: %v %v\n%s", err, tf.ran, out)
	}

	for _, stray := range []string{"aws_kms_key.stacks", `module.old_vpc["a"].aws_vpc.this[0]`} {
		tf.strays = []string{"module.vpc.aws_subnet.private[2]", stray}
		out, err := cloudRun(t, dir, "apply", "--yes")
		if err == nil || tf.applied() != 2 {
			t.Fatalf("a plan that removes %s must be refused: %v %v\n%s", stray, err, tf.ran, out)
		}
		for _, want := range []string{
			"The plan would remove " + stray + ", which this target's Terraform state (s3://differently-acme-prod-123456789012-state/cluster/cluster.tfstate) holds and its files no longer declare.",
			"never removes what it does not describe",
			"state rm '" + stray + "'",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("the refusal lacks %q:\n%s", want, out)
			}
		}
	}
}

// Each root a plan's address comes from, and the roots the network files of
// every cloud declare.
func TestInfraRootAddressAndDeclaredRoots(t *testing.T) {
	for address, root := range map[string]string{
		"aws_vpc.this":                           "aws_vpc.this",
		"aws_subnet.private[0]":                  "aws_subnet.private",
		`aws_route.r["a.b[1]"]`:                  "aws_route.r",
		"module.vpc.aws_subnet.private[0]":       "module.vpc",
		`module.vpc["a.b"].aws_vpc.this`:         "module.vpc",
		"module.eks.module.nodes.aws_iam_role.x": "module.eks",
	} {
		if got := infraRootAddress(address); got != root {
			t.Errorf("infraRootAddress(%q) = %q, want %q", address, got, root)
		}
	}
	for cloud, want := range map[string][]string{
		"aws":   {"module.vpc"},
		"azure": {"azurerm_private_dns_zone.mysql", "azurerm_private_dns_zone_virtual_network_link.mysql", "azurerm_private_dns_zone.blob", "azurerm_private_dns_zone_virtual_network_link.blob"},
		"gcp":   {},
	} {
		b, err := os.ReadFile(filepath.Join("..", "..", "examples", "infrastructure", "without-a-cluster", "infra", cloud, "main.tf"))
		if err != nil {
			t.Fatal(err)
		}
		got := infraDeclaredRoots(string(b))
		if len(got) != len(want) {
			t.Errorf("%s declares %v, want %v", cloud, got, want)
		}
		for _, root := range want {
			if !got[root] {
				t.Errorf("%s declares %v, want %v", cloud, got, want)
			}
		}
	}
}

const (
	piecesListener = "arn:aws:elasticloadbalancing:us-east-1:123456789012:listener/app/shared/50dc6c495c0c9188/f2f7dc8efc522ab2"
	piecesLB       = "arn:aws:elasticloadbalancing:us-east-1:123456789012:loadbalancer/app/shared/50dc6c495c0c9188"
	piecesEnv      = "/subscriptions/demo-subscription/resourceGroups/apps/providers/Microsoft.App/managedEnvironments/shared"
	piecesAppsNet  = "/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus"
)

// fakePieces is a target's existing pieces as the AWS and Azure CLIs
// describe them: an ECS cluster, an HTTPS listener and its rules, a
// Container Apps environment. A test breaks one and expects the refusal.
type fakePieces struct {
	ecsStatus string
	protocol  string
	lbVPC     string
	// rules are the listener's rules by priority, and the installation
	// each is tagged with.
	rules     map[string]string
	envSubnet string
	envState  string
	reads     []string
}

func newFakePieces() *fakePieces {
	return &fakePieces{ecsStatus: "ACTIVE", protocol: "HTTPS", lbVPC: netVPC, rules: map[string]string{"default": "", "10": "", "120": "acme"},
		envSubnet: piecesAppsNet + "/subnets/apps", envState: "Succeeded"}
}

func (p *fakePieces) read(command string, args []string) (string, error, bool) {
	answer := func(v any) (string, error, bool) {
		p.reads = append(p.reads, command)
		raw, _ := json.Marshal(v)
		return string(raw), nil, true
	}
	switch {
	case strings.HasPrefix(command, "aws ecs describe-clusters "):
		if flag(args, "--clusters") != "shared" {
			return answer(map[string]any{"clusters": []any{}, "failures": []map[string]string{{"reason": "MISSING"}}})
		}
		return answer(map[string]any{"clusters": []map[string]any{{"clusterName": "shared", "status": p.ecsStatus, "capacityProviders": []string{"FARGATE"}}}})
	case strings.HasPrefix(command, "aws elbv2 describe-listeners "):
		if flag(args, "--listener-arns") != piecesListener {
			p.reads = append(p.reads, command)
			return "", errors.New("An error occurred (ListenerNotFound) when calling the DescribeListeners operation"), true
		}
		return answer(map[string]any{"Listeners": []map[string]any{{"Protocol": p.protocol, "Port": 443, "LoadBalancerArn": piecesLB}}})
	case strings.HasPrefix(command, "aws elbv2 describe-load-balancers "):
		return answer(map[string]any{"LoadBalancers": []map[string]any{{"LoadBalancerName": "shared", "Type": "application", "Scheme": "internet-facing",
			"VpcId": p.lbVPC, "State": map[string]string{"Code": "active"}}}})
	case strings.HasPrefix(command, "aws elbv2 describe-rules "):
		var rules []map[string]string
		for priority := range p.rules {
			rules = append(rules, map[string]string{"RuleArn": "rule-" + priority, "Priority": priority})
		}
		return answer(map[string]any{"Rules": rules})
	case strings.HasPrefix(command, "aws elbv2 describe-tags "):
		var tags []map[string]any
		for priority, installation := range p.rules {
			if installation != "" {
				tags = append(tags, map[string]any{"ResourceArn": "rule-" + priority, "Tags": []map[string]string{{"Key": "differently-installation", "Value": installation}}})
			}
		}
		return answer(map[string]any{"TagDescriptions": tags})
	case strings.HasPrefix(command, "az resource show "):
		return answer(map[string]any{"name": "shared", "location": "eastus", "properties": map[string]any{
			"provisioningState": p.envState, "vnetConfiguration": map[string]any{"infrastructureSubnetId": p.envSubnet, "internal": false},
			"workloadProfiles": []map[string]string{{"name": "Consumption"}}}})
	}
	return "", nil, false
}

const piecesFile = `version: 2
installation: acme
targets:
  aws:
    cloud: aws
    account: "123456789012"
    location: us-east-1
    network:
      vpc: vpc-0123456789abcdef0
      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]
      publicSubnets: [subnet-0ccccccccccccccc3, subnet-0ddddddddddddddd4]
    existing:
      ecsCluster: shared
      listener: ` + piecesListener + `
      listenerPriorities: 100-199
  azure:
    cloud: azure
    account: demo-subscription
    location: eastus
    resourceGroup: differently
    network:
      resourceGroup: network
      virtualNetwork: corp-eastus
      endpointSubnet: private-endpoints
    existing:
      containerAppsEnvironment: ` + piecesEnv + `
`

// diff reads the pieces a target without a cluster names, read-only, and
// says what it adds to them; one that is not ready is refused before
// anything is created.
func TestCloudDiffChecksTheExistingPieces(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ECS))
	withPlatform(t, newFakePlatform(platform.ContainerApps))
	cases := []struct {
		name, target string
		breakIt      func(*fakePieces)
		want         string
	}{
		{"ready", "aws", nil, ""},
		{"ready", "azure", nil, ""},
		{"ecs cluster inactive", "aws", func(p *fakePieces) { p.ecsStatus = "INACTIVE" }, "ECS cluster shared is inactive, not ACTIVE"},
		{"http listener", "aws", func(p *fakePieces) { p.protocol = "HTTP" }, "takes HTTP on port 443, and the stacks' public addresses are served over HTTPS only"},
		{"load balancer elsewhere", "aws", func(p *fakePieces) { p.lbVPC = "vpc-0fffffffffffffff9" }, "Load balancer shared is in VPC vpc-0fffffffffffffff9, and the target's network is vpc-0123456789abcdef0"},
		{"someone else's rule", "aws", func(p *fakePieces) { p.rules["150"] = "" }, "has rules of someone else's at priorities 150, inside existing.listenerPriorities 100-199"},
		{"environment elsewhere", "azure", func(p *fakePieces) {
			p.envSubnet = "/subscriptions/demo-subscription/resourceGroups/other/providers/Microsoft.Network/virtualNetworks/other/subnets/apps"
		}, "is in subnet /subscriptions/demo-subscription/resourceGroups/other/providers/Microsoft.Network/virtualNetworks/other/subnets/apps, outside the target's network"},
		{"environment failed", "azure", func(p *fakePieces) { p.envState = "Failed" }, "Container Apps environment shared is failed, not Succeeded"},
	}
	for _, c := range cases {
		t.Run(c.target+"/"+c.name, func(t *testing.T) {
			clouds := newFakeClouds(t)
			clouds.networks = newFakeNetworks()
			pieces := newFakePieces()
			clouds.more = pieces.read
			clouds.groups["demo-subscription/differently"] = true
			if c.breakIt != nil {
				c.breakIt(pieces)
			}
			f := loadNetworkFile(t, piecesFile)
			p := planNetworkTarget(t, f, c.target)
			var out strings.Builder
			writeInfraPlan(&out, infraPlan{Targets: []infraTargetPlan{p}})
			if p.Gets != "network" || p.Existing == nil {
				t.Fatalf("a target without a cluster that names existing pieces:\n%s", out.String())
			}
			// What would give it a cluster, said where it gets none.
			if hint := "  A cluster is made only once a stack on target " + c.target + " says runsOn: cluster, asks for egress, or has a chart that cannot run on " +
				platform.Service(c.target).Title() + ", or the file turns on runtime.opensandbox; then run diff again.\n"; !strings.Contains(out.String(), "no cluster:") || !strings.Contains(out.String(), hint) {
				t.Fatalf("no hint of what makes a cluster:\n%s", out.String())
			}
			for _, r := range pieces.reads {
				if !strings.Contains(r, " describe-") && !strings.HasPrefix(r, "az resource show ") {
					t.Errorf("reading an existing piece ran more than a read: %s", r)
				}
			}
			if c.want == "" {
				for _, want := range map[string][]string{
					"aws": {"ECS cluster shared, active", "HTTPS listener on port 443 of load balancer shared (internet-facing) in vpc-0123456789abcdef0",
						"rule priorities 100-199 hold no one else's rules (1 of 100 taken by this installation)"},
					"azure": {"Container Apps environment shared in eastus, in subnet apps", "subnet private-endpoints for private endpoints, not delegated"},
				}[c.target] {
					if !strings.Contains(out.String(), want) {
						t.Errorf("diff lacks %q:\n%s", want, out.String())
					}
				}
				// Only --add-only's refusal remains, which the rendered files clear.
				if !p.filesOnly {
					t.Errorf("a ready target without a cluster: %q\n%s", p.Problem, out.String())
				}
				return
			}
			problems := strings.Join(p.Existing.Problems, "\n")
			if !strings.Contains(problems, c.want) || !strings.Contains(p.Problem, "An existing piece the target names is not ready") || p.filesOnly {
				t.Fatalf("want a refusal with %q; got %q:\n%s", c.want, p.Problem, out.String())
			}
			// apply never asks the Terraform tool for a refused target.
			files := planInfraFiles(t.Context(), f, infraPlan{Targets: []infraTargetPlan{p}}, infraFilesOptions{Dir: t.TempDir(), Source: manifest.FileName})
			if files.Targets[0].Problem == "" || len(files.Targets[0].Actions) != 0 {
				t.Fatalf("apply would deploy beside a piece that is not ready: %+v", files.Targets[0])
			}
		})
	}
}

// A network checked for a container service, not for a cluster: the
// checks each service needs, and none of a cluster's.
func TestCloudDiffChecksANetworkForTheContainerService(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ECS))
	withPlatform(t, newFakePlatform(platform.CloudRun))
	withPlatform(t, newFakePlatform(platform.ContainerApps))
	body := `version: 2
installation: acme
targets:
  aws:
    cloud: aws
    account: "123456789012"
    location: us-east-1
    network:
      vpc: vpc-0123456789abcdef0
      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]
  gcp:
    cloud: gcp
    account: svc-project-1
    location: us-central1
    network: {hostProject: host-project-1, network: shared-vpc, subnetwork: gke-us-central1}
  azure:
    cloud: azure
    account: demo-subscription
    location: eastus
    resourceGroup: differently
    network:
      resourceGroup: network
      virtualNetwork: corp-eastus
      endpointSubnet: private-endpoints
      containerAppsSubnet: apps
      mysqlSubnet: mysql
`
	serverless := "serviceAccount:service-424242@serverless-robot-prod.iam.gserviceaccount.com"
	withSubnet := func(n *fakeNetworks, name, prefix, delegation string) {
		subnet := map[string]any{"name": name, "addressPrefix": prefix}
		if delegation != "" {
			subnet["delegations"] = []map[string]string{{"serviceName": delegation}}
		}
		n.vnet["subnets"] = append(n.vnet["subnets"].([]map[string]any), subnet)
	}
	withApps := func(n *fakeNetworks, delegation string) {
		withSubnet(n, "apps", "10.1.2.0/23", delegation)
		withSubnet(n, "mysql", "10.1.4.0/28", "Microsoft.DBforMySQL/flexibleServers")
	}
	cases := []struct {
		name, target string
		breakIt      func(*fakeNetworks)
		want         string
	}{
		{"ready", "aws", nil, "private subnets in us-east-1a, us-east-1b"},
		{"ready", "gcp", func(n *fakeNetworks) {
			n.subnetPolicy["roles/compute.networkUser"] = append(n.subnetPolicy["roles/compute.networkUser"], serverless)
		}, "Cloud Run's service agent of svc-project-1 may use subnetwork gke-us-central1"},
		{"ready", "azure", func(n *fakeNetworks) { withApps(n, "Microsoft.App/environments") }, "subnet apps (10.1.2.0/23) delegated to Microsoft.App/environments"},
		{"mysql subnet ready", "azure", func(n *fakeNetworks) { withApps(n, "Microsoft.App/environments") }, "subnet mysql delegated to Microsoft.DBforMySQL/flexibleServers, for the stacks' managed MySQL"},
		{"no egress, no endpoints", "aws", func(n *fakeNetworks) {
			n.routes[1]["Routes"] = []map[string]any{}
		}, "the VPC lacks endpoints ECS tasks need without one: com.amazonaws.us-east-1.s3, com.amazonaws.us-east-1.ecr.api, com.amazonaws.us-east-1.ecr.dkr, com.amazonaws.us-east-1.secretsmanager, com.amazonaws.us-east-1.logs"},
		{"subnetwork too small", "gcp", func(n *fakeNetworks) { n.subnetwork["ipCidrRange"] = "10.10.0.0/27" }, "is smaller than the /26 Cloud Run's Direct VPC egress needs"},
		{"serverless agent not network user", "gcp", nil, "Cloud Run's service agent of svc-project-1 lacks roles/compute.networkUser on subnetwork gke-us-central1"},
		{"apps subnet missing", "azure", nil, "Virtual network corp-eastus has no subnet apps"},
		{"apps subnet not delegated", "azure", func(n *fakeNetworks) { withApps(n, "") }, "a Container Apps environment needs its subnet delegated to Microsoft.App/environments alone"},
		{"mysql subnet not delegated", "azure", func(n *fakeNetworks) {
			withSubnet(n, "apps", "10.1.2.0/23", "Microsoft.App/environments")
			withSubnet(n, "mysql", "10.1.4.0/28", "")
		}, "Subnet mysql is not delegated, and a stack's managed MySQL needs its subnet delegated to Microsoft.DBforMySQL/flexibleServers alone. Its owner delegates it: az network vnet subnet update --resource-group network --vnet-name corp-eastus --name mysql --delegations Microsoft.DBforMySQL/flexibleServers --subscription demo-subscription"},
	}
	for _, c := range cases {
		t.Run(c.target+"/"+c.name, func(t *testing.T) {
			clouds := newFakeClouds(t)
			clouds.networks = newFakeNetworks()
			clouds.groups["demo-subscription/differently"] = true
			if c.breakIt != nil {
				c.breakIt(clouds.networks)
			}
			f := loadNetworkFile(t, body)
			p := planNetworkTarget(t, f, c.target)
			var out strings.Builder
			writeInfraPlan(&out, infraPlan{Targets: []infraTargetPlan{p}})
			if p.Gets != "network" || p.Network == nil {
				t.Fatalf("a target without a cluster:\n%s", out.String())
			}
			if !strings.Contains(out.String(), c.want) {
				t.Errorf("diff lacks %q:\n%s", c.want, out.String())
			}
			// A cluster's checks are not asked of a network without one.
			for _, cluster := range []string{"kubernetes.io/role", "secondary range", "hostServiceAgentUser", "nodeSubnet"} {
				if strings.Contains(out.String(), cluster) {
					t.Errorf("a cluster's check (%s) on a target without one:\n%s", cluster, out.String())
				}
			}
			for _, r := range clouds.networks.reads {
				if !strings.Contains(r, " describe") && !strings.Contains(r, " show ") && !strings.Contains(r, "get-") && !strings.Contains(r, " list ") {
					t.Errorf("checking a network ran more than a read: %s", r)
				}
			}
			ready := strings.HasSuffix(c.name, "ready")
			if ready != p.filesOnly {
				t.Errorf("ready %v, problem %q:\n%s", ready, p.Problem, out.String())
			}
		})
	}
}

// render reads no cloud: a target no rule gives a cluster renders its
// network alone, with a note against applying it over a cluster.
func TestCloudRenderPlacesTargetsWithoutReadingTheCloud(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ECS))
	clouds := newFakeClouds(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	dir := setupFolder(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: us-east-1}\n")
	out, err := cloudRun(t, dir, "render", "--dir", filepath.Join(dir, "rendered"))
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "Target prod renders without a cluster: no stack names target prod, and nothing else needs a cluster there.") ||
		!strings.Contains(out, "applying them by hand over a state that holds a cluster would remove it") {
		t.Errorf("render does not say the target has no cluster:\n%s", out)
	}
	main, err := os.ReadFile(filepath.Join(dir, "rendered", "prod", "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(main), "aws_eks") || !strings.Contains(string(main), `module "vpc"`) || !strings.Contains(string(main), `output "network"`) {
		t.Errorf("the target's network alone:\n%s", main)
	}
	if len(clouds.ran) != 0 {
		t.Errorf("render ran %v", clouds.ran)
	}

	// Fields only a cluster uses are refused on a target without one.
	writeSetupFile(t, dir, "version: 2\ninstallation: acme\ntargets:\n  prod:\n    cloud: gcp\n    account: demo-project\n    location: us-central1\n"+
		"    network: {network: n, subnetwork: s, podRange: pods, serviceRange: services}\n")
	withPlatform(t, newFakePlatform(platform.CloudRun))
	if out, err := cloudRun(t, dir, "render", "--dir", filepath.Join(dir, "rendered")); err == nil || !strings.Contains(err.Error()+out, "network.podRange: is for a cluster, and this target has none") {
		t.Errorf("render with a cluster's field on a target without one: %v\n%s", err, out)
	}
}

// A cluster that only a stack's own ask needs is said before it is made:
// which stack, what to take out of it, and where the stacks then run. A
// cluster a person asks for by name gets no such line, and neither does one
// that is already there.
func TestCloudDiffSaysHowToStayOffAClusterAStackAsksFor(t *testing.T) {
	needHelm(t)
	clouds := newFakeClouds(t)
	newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	const stay = "  to stay off a cluster, which is billed with its nodes while it exists: "

	withPlatform(t, newFakePlatform(platform.ECS))
	dir := setupFolder(t, awsStack(notesChart(t), "    egress: {scope: namespace, allow: []}\n"))
	out, _ := cloudRun(t, dir, "diff")
	for _, want := range []string{
		"prod (aws 123456789012): cluster differently missing",
		"  gets a cluster: stack notes runs on the cluster (rule 3: this stack can only run on Kubernetes: its egress is kept by a NetworkPolicy, which only a cluster has)",
		stay + "take egress out of stack notes. The target's stacks then run on Amazon ECS on AWS Fargate, and the target gets its network and no cluster\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	// What the line says is true: without it the target gets no cluster.
	writeSetupFile(t, dir, awsStack(notesChart(t), ""))
	if out, _ := cloudRun(t, dir, "diff"); !strings.Contains(out, "prod (aws 123456789012): no cluster") || strings.Contains(out, "to stay off") {
		t.Errorf("without egress:\n%s", out)
	}
	// A cluster asked for by name is the person's choice.
	writeSetupFile(t, dir, awsStack(notesChart(t), "    runsOn: cluster\n    egress: {scope: namespace, allow: []}\n"))
	if out, _ := cloudRun(t, dir, "diff"); !strings.Contains(out, "  gets a cluster: stack notes runs on the cluster (runsOn)") || strings.Contains(out, "to stay off") {
		t.Errorf("runsOn: cluster:\n%s", out)
	}

	// A part of the chart that the container service cannot run: the stack
	// runs there without its parts, and the line says so.
	withPlatform(t, newFakePlatform(platform.CloudRun))
	chartDir := notesWithADiskPart(t)
	google := "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: gcp, account: demo-project, location: us-central1}\n" +
		"stacks:\n  notes:\n    target: prod\n    release: " + chartDir + "\n" + evaluation
	writeSetupFile(t, dir, google+"    parts: [disk]\n")
	out, _ = cloudRun(t, dir, "diff")
	for _, want := range []string{
		"  gets a cluster: stack notes runs on the cluster (rule 3: this stack can only run on Kubernetes: its chart cannot run on Google Cloud Run: Deployment check-disk: says strategy: Recreate",
		stay + "take out of stack notes the parts whose objects that reason names (it has disk; without parts its chart runs on Google Cloud Run). The target's stacks then run on Google Cloud Run, and the target gets its network and no cluster\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	writeSetupFile(t, dir, google)
	if out, _ := cloudRun(t, dir, "diff"); !strings.Contains(out, "prod (gcp demo-project): no cluster") {
		t.Errorf("without the part:\n%s", out)
	}
}

// azureBlocks are the blocks of a rendered Azure configuration, by their
// first line: `resource "azurerm_subnet" "endpoints"`, `output "network"`.
func azureBlocks(t *testing.T, main string) map[string]string {
	t.Helper()
	blocks := map[string]string{}
	lines := strings.Split(main, "\n")
	for i := 0; i < len(lines); i++ {
		if !strings.HasSuffix(lines[i], " {") || strings.HasPrefix(lines[i], " ") || strings.HasPrefix(lines[i], "#") {
			continue
		}
		head := strings.TrimSuffix(lines[i], " {")
		end := slices.Index(lines[i:], "}")
		if end < 0 {
			t.Fatalf("block %s does not close:\n%s", head, main)
		}
		blocks[head] = strings.Join(lines[i:i+end+1], "\n")
		i += end
	}
	return blocks
}

// renderAzureBothWays renders one Azure target of a setup file with a
// cluster and without.
func renderAzureBothWays(t *testing.T, target string) (cluster, network string) {
	t.Helper()
	dir := setupFolder(t, "version: 2\ninstallation: acme\ntargets:\n  prod: "+target+"\n")
	m, err := manifest.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err := infraFromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	at := f.Targets[0]
	at.clusterless = false
	cluster = renderAKS(f, at)
	at.clusterless = true
	return cluster, renderAKSTargetNetwork(f, at)
}

// A target without a cluster whose stacks run on Container Apps may gain a
// cluster: OpenSandbox is turned on, or a stack needs one. The two share
// one state, so everything of the network the environment runs in must be
// the same resource with the same arguments in both, or the plan would
// change or remove it under the environment. The other way round is the
// same test: a target with a cluster has the subnet a stack with runsOn:
// container-apps needs.
func TestAnAzureTargetKeepsItsNetworkWhenItGainsACluster(t *testing.T) {
	cluster, network := renderAzureBothWays(t, `{cloud: azure, account: demo-subscription, location: eastus}`)
	with, without := azureBlocks(t, cluster), azureBlocks(t, network)
	for _, block := range []string{
		`resource "azurerm_virtual_network" "network"`,
		`resource "azurerm_subnet" "endpoints"`,
		`resource "azurerm_subnet" "container_apps"`,
		`resource "azurerm_private_dns_zone" "mysql"`,
		`resource "azurerm_private_dns_zone_virtual_network_link" "mysql"`,
		`resource "azurerm_private_dns_zone" "blob"`,
		`resource "azurerm_private_dns_zone_virtual_network_link" "blob"`,
	} {
		switch {
		case without[block] == "":
			t.Errorf("a target without a cluster lacks %s:\n%s", block, network)
		case with[block] != without[block]:
			t.Errorf("%s differs once the target has a cluster, so the plan would change it under the environment:\nwithout a cluster:\n%s\nwith one:\n%s", block, without[block], with[block])
		}
	}
	// Every resource of the target without a cluster is in the one with:
	// gaining a cluster only adds.
	for block := range without {
		if strings.HasPrefix(block, "resource ") && with[block] == "" {
			t.Errorf("gaining a cluster would remove %s", block)
		}
	}
	// A stack reads the same subnet from either.
	for name, main := range map[string]string{"with a cluster": cluster, "without one": network} {
		for _, want := range []string{"container_apps_subnet_id   = azurerm_subnet.container_apps.id", "private_endpoint_subnet_id = azurerm_subnet.endpoints.id", `address_prefixes     = ["10.226.0.0/23"]`,
			`name    = "Microsoft.App/environments"`} {
			if !strings.Contains(main, want) {
				t.Errorf("the target %s lacks %q:\n%s", name, want, main)
			}
		}
	}
	// The ranges are apart: the nodes, the private endpoints, Container Apps.
	var ranges []netip.Prefix
	for _, m := range regexp.MustCompile(`address_prefixes\s+= \["([^"]+)"\]`).FindAllStringSubmatch(cluster, -1) {
		ranges = append(ranges, netip.MustParsePrefix(m[1]))
	}
	if len(ranges) != 3 {
		t.Fatalf("a cluster's own network has three subnets: %v", ranges)
	}
	for i, a := range ranges {
		for _, b := range ranges[i+1:] {
			if a.Overlaps(b) {
				t.Errorf("subnets %s and %s overlap", a, b)
			}
		}
	}
}

// In an existing network the subnet is the one the file names, with a
// cluster as without, and the configuration never creates one there. A
// file that names none gives a stack on Container Apps no subnet, and the
// refusal names the field.
func TestAnAzureTargetWithAClusterUsesTheContainerAppsSubnetTheFileNames(t *testing.T) {
	existing := `{cloud: azure, account: demo-subscription, location: eastus, resourceGroup: differently, network: {resourceGroup: network, virtualNetwork: corp-eastus, nodeSubnet: nodes, endpointSubnet: private-endpoints%s}}`
	named, _ := renderAzureBothWays(t, fmt.Sprintf(existing, ", containerAppsSubnet: apps"))
	for _, want := range []string{
		`container_apps_subnet_id = "/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus/subnets/apps"`,
		"container_apps_subnet_id   = local.container_apps_subnet_id",
	} {
		if !strings.Contains(named, want) {
			t.Errorf("a cluster in an existing network lacks %q:\n%s", want, named)
		}
	}
	unnamed, _ := renderAzureBothWays(t, fmt.Sprintf(existing, ""))
	if !strings.Contains(unnamed, "container_apps_subnet_id   = null") {
		t.Errorf("a file that names no Container Apps subnet gives none:\n%s", unnamed)
	}
	for _, main := range []string{named, unnamed} {
		if strings.Contains(main, `resource "azurerm_subnet"`) || strings.Contains(main, `resource "azurerm_virtual_network"`) {
			t.Errorf("an existing network is never changed:\n%s", main)
		}
	}

	// Differently's own network: cloud apply adds the subnet, except to a
	// cluster it does not manage, and the sentence says both.
	at := infraTarget{Name: "prod"}
	if got := noContainerAppsSubnet(at); got != "target prod has no Container Apps subnet in its network yet: run differently cloud apply for the target, which adds it. A cluster made with apply --add-only has a network cloud apply does not manage: run the stack on it (runsOn: cluster)" {
		t.Errorf("Differently's own network: %s", got)
	}
	// An existing network that names the subnet: the file is enough, with
	// no state to read, so a target whose cloud apply never ran answers too.
	at = infraTarget{Name: "prod", Account: "demo-subscription", ResourceGroup: "differently",
		Network: &manifest.Network{ResourceGroup: "network", VirtualNetwork: "corp-eastus", NodeSubnet: "nodes", EndpointSubnet: "private-endpoints", ContainerAppsSubnet: "apps"}}
	subnet, err := readContainerAppsSubnet(t.Context(), at, filepath.Join(t.TempDir(), "no-such-file"))
	if err != nil || subnet != "/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus/subnets/apps" {
		t.Errorf("the subnet the file names: %q, %v", subnet, err)
	}
	// One that names none: the refusal names the field, and no command.
	at.Network.ContainerAppsSubnet = ""
	_, err = readContainerAppsSubnet(t.Context(), at, filepath.Join(t.TempDir(), "no-such-file"))
	if err == nil {
		t.Fatal("a network that names no Container Apps subnet has none to give")
	}
	for _, want := range []string{"names its own virtual network, corp-eastus", "network.containerAppsSubnet (a /27 or larger, delegated to Microsoft.App/environments)", "existing.containerAppsEnvironment"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("an existing network without the field: the refusal lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "cloud apply") {
		t.Errorf("cloud apply adds no subnet to an existing network: %v", err)
	}
}

// A target with a cluster made before its network had the Container Apps
// subnet gains it at the next cloud apply. cloud diff says so in words:
// what the subnet is for, its range, that nothing else changes, and the
// provider that is registered first.
func TestCloudDiffSaysTheSubnetAnOlderAzureClusterGains(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ContainerApps))
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	dir := setupFolder(t, "version: 2\ninstallation: acme\nruntime: {opensandbox: true}\ntargets:\n  prod: {cloud: azure, account: demo-subscription, location: eastus}\n")
	out, err := cloudRun(t, dir, "apply", "--yes")
	if err != nil || len(clouds.clusters) != 1 {
		t.Fatalf("OpenSandbox gives the target a cluster: %v\n%s", err, out)
	}
	if !slices.Contains(clouds.ran, "az provider register --namespace Microsoft.App --subscription demo-subscription --wait --only-show-errors") {
		t.Errorf("a new cluster's target registers Microsoft.App with its other providers: %v", clouds.ran)
	}
	if out, err := cloudRun(t, dir, "diff"); err != nil || strings.Contains(out, "container-apps") {
		t.Fatalf("a target made with the subnet has nothing to gain: %v\n%s", err, out)
	}

	// The same target, made before the network had the subnet.
	for key, state := range tf.states {
		state.AppsSubnet = false
		tf.states[key] = state
	}
	ran, applied := len(clouds.ran), tf.applied()
	out, err = cloudRun(t, dir, "diff")
	if err != nil {
		t.Fatalf("diff: %v\n%s", err, out)
	}
	for _, want := range []string{
		"> create subnet container-apps (10.226.0.0/23), the one Azure Container Apps uses: a stack of this target that runs there gets its environment in it; nothing else changes",
		"Register the resource provider Microsoft.App, which the new subnet is delegated to (it stays registered)",
		"az provider register --namespace Microsoft.App --subscription demo-subscription --wait --only-show-errors",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "AKS cluster") || strings.Contains(out, "supporting resources") {
		t.Errorf("only the subnet changes:\n%s", out)
	}
	if len(clouds.ran) != ran || tf.applied() != applied {
		t.Fatalf("diff changed something: %v", clouds.ran[ran:])
	}

	out, err = cloudRun(t, dir, "apply", "--yes")
	if err != nil || tf.applied() != applied+1 {
		t.Fatalf("apply adds the subnet: %v %v\n%s", err, tf.ran, out)
	}
	if got := clouds.ran[ran:]; !slices.Contains(got, "az provider register --namespace Microsoft.App --subscription demo-subscription --wait --only-show-errors") {
		t.Errorf("apply registers the provider the subnet is delegated to: %v", got)
	}
	if out, err := cloudRun(t, dir, "diff"); err != nil || strings.Contains(out, "container-apps") {
		t.Fatalf("after the apply nothing is left: %v\n%s", err, out)
	}
}
