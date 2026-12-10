package manifest

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const networks = `version: 2
installation: acme
targets:
  aws:
    cloud: aws
    account: "123456789012"
    location: us-east-1
    network:
      vpc: vpc-0123456789abcdef0
      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]
      publicSubnets: [subnet-0ccccccccccccccc3]
  gcp:
    cloud: gcp
    account: svc-project-1
    location: us-central1
    network:
      hostProject: host-project-1
      network: shared-vpc
      subnetwork: gke-us-central1
      podRange: gke-pods
      serviceRange: gke-services
  azure:
    cloud: azure
    account: sub
    location: eastus
    network:
      resourceGroup: network
      virtualNetwork: corp-eastus
      nodeSubnet: aks-nodes
      endpointSubnet: aks-nodes
`

func TestATargetNamesAnExistingNetwork(t *testing.T) {
	dir := t.TempDir()
	m := load(t, write(t, dir, FileName, networks))
	if n := m.Targets["aws"].Network; n == nil || n.VPC != "vpc-0123456789abcdef0" || len(n.PrivateSubnets) != 2 || n.PublicSubnets[0] != "subnet-0ccccccccccccccc3" {
		t.Fatalf("aws: %+v", n)
	}
	if n := m.Targets["gcp"].Network; n == nil || n.HostProject != "host-project-1" || n.ServiceRange != "gke-services" {
		t.Fatalf("gcp: %+v", n)
	}
	// Azure's overlay takes AKS's own defaults, and one subnet may serve
	// nodes and private endpoints.
	pods, services, dns := AzureOverlay(m.Targets["azure"].Network)
	if pods != "10.244.0.0/16" || services != "10.0.0.0/16" || dns != "10.0.0.10" {
		t.Fatalf("azure defaults: %s %s %s", pods, services, dns)
	}
	if _, _, dns := AzureOverlay(&Network{ServiceCIDR: "172.20.16.0/20"}); dns != "172.20.16.10" {
		t.Fatalf("the DNS service's address is the range's tenth: %s", dns)
	}
	if m.Targets["gcp"].Network.VPC != "" || m.Targets["gcp"].Network.PrivateSubnets != nil {
		t.Fatal("a cloud reads only its own fields")
	}
	// Split into a folder, nothing is lost, and a problem names the line
	// in the target's own file.
	if _, err := Split(dir); err != nil {
		t.Fatal(err)
	}
	same(t, m, load(t, dir))
	if changed, err := Format(dir, true); err != nil || len(changed) != 0 {
		t.Fatalf("the split folder is canonical: %v %v", changed, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "targets", "gcp.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, filepath.Join("targets", "gcp.yaml"), strings.Replace(string(b), "serviceRange: gke-services", "serviceRange: gke-pods", 1))
	want := filepath.Join(dir, "targets", "gcp.yaml") + ":" + lineOf(t, string(b), "serviceRange") + ": target/gcp: network.serviceRange: Pods and Services"
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func lineOf(t *testing.T, body, key string) string {
	t.Helper()
	for i, line := range strings.Split(body, "\n") {
		if strings.Contains(line, key+":") {
			return strconv.Itoa(i + 1)
		}
	}
	t.Fatalf("no %s in\n%s", key, body)
	return ""
}

func TestANetworkProblemNamesItsLine(t *testing.T) {
	head := "version: 2\ntargets:\n  t1:\n    cloud: %s\n    account: a1\n    location: us-east-1\n    network:\n"
	cases := map[string]struct{ cloud, network, want string }{
		"another cloud's field": {"aws", "      vpc: vpc-0123456789abcdef0\n      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]\n      subnetwork: s1\n",
			":10: target/t1: network.subnetwork: is for Google Cloud targets; a AWS target's network takes vpc, privateSubnets, publicSubnets"},
		"bad vpc":             {"aws", "      vpc: my-vpc\n      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]\n", `:8: target/t1: network.vpc: "my-vpc" is not a VPC ID`},
		"one subnet":          {"aws", "      vpc: vpc-0123456789abcdef0\n      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1]\n", ":9: target/t1: network.privateSubnets: name at least two subnets"},
		"no vpc":              {"aws", "      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]\n", "network.vpc: is required"},
		"bad subnet":          {"aws", "      vpc: vpc-0123456789abcdef0\n      privateSubnets:\n        - subnet-0aaaaaaaaaaaaaaa1\n        - sub2\n", `network.privateSubnets: "sub2" is not a subnet ID`},
		"listed twice":        {"aws", "      vpc: vpc-0123456789abcdef0\n      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]\n      publicSubnets: [subnet-0aaaaaaaaaaaaaaa1]\n", ":10: target/t1: network.publicSubnets: subnet-0aaaaaaaaaaaaaaa1 is also listed in privateSubnets"},
		"gcp missing":         {"gcp", "      network: n1\n      podRange: p1\n", "network.subnetwork: is required"},
		"gcp same range":      {"gcp", "      network: n1\n      subnetwork: s1\n      podRange: r1\n      serviceRange: r1\n", ":11: target/t1: network.serviceRange: Pods and Services each need a secondary range of their own"},
		"gcp bad name":        {"gcp", "      network: Net_1\n      subnetwork: s1\n      podRange: p1\n      serviceRange: r1\n", `:8: target/t1: network.network: "Net_1" is not a Compute Engine name`},
		"gcp bad host":        {"gcp", "      hostProject: X\n      network: n1\n      subnetwork: s1\n      podRange: p1\n      serviceRange: r1\n", `network.hostProject: "X" is not a Google Cloud project ID`},
		"azure missing":       {"azure", "      virtualNetwork: v1\n      nodeSubnet: s1\n", "network.endpointSubnet: is required"},
		"azure bad cidr":      {"azure", "      virtualNetwork: v1\n      nodeSubnet: s1\n      endpointSubnet: s2\n      podCIDR: 10.244.0.1/16\n", ":11: target/t1: network.podCIDR: 10.244.0.1/16 is not where a range starts; write 10.244.0.0/16"},
		"azure not a cidr":    {"azure", "      virtualNetwork: v1\n      nodeSubnet: s1\n      endpointSubnet: s2\n      serviceCIDR: lots\n", `network.serviceCIDR: "lots" is not an IPv4 range`},
		"azure overlap":       {"azure", "      virtualNetwork: v1\n      nodeSubnet: s1\n      endpointSubnet: s2\n      podCIDR: 100.64.0.0/10\n      serviceCIDR: 100.65.0.0/16\n", "network.serviceCIDR: 100.65.0.0/16 overlaps podCIDR 100.64.0.0/10"},
		"azure reserved":      {"azure", "      virtualNetwork: v1\n      nodeSubnet: s1\n      endpointSubnet: s2\n      serviceCIDR: 172.16.0.0/12\n", "network.serviceCIDR: 172.16.0.0/12 overlaps 172.30.0.0/16, which AKS reserves"},
		"azure reserved pods": {"azure", "      virtualNetwork: v1\n      nodeSubnet: s1\n      endpointSubnet: s2\n      podCIDR: 169.254.0.0/16\n", "network.podCIDR: 169.254.0.0/16 overlaps 169.254.0.0/16, which AKS reserves"},
		"azure too large":     {"azure", "      virtualNetwork: v1\n      nodeSubnet: s1\n      endpointSubnet: s2\n      serviceCIDR: 100.64.0.0/12\n      podCIDR: 192.168.0.0/16\n", "network.serviceCIDR: 100.64.0.0/12 is too large: AKS takes a service range smaller than a /12"},
		"azure too small":     {"azure", "      virtualNetwork: v1\n      nodeSubnet: s1\n      endpointSubnet: s2\n      serviceCIDR: 100.65.0.0/29\n", "network.serviceCIDR: 100.65.0.0/29 is too small to hold the DNS service's address"},
		"azure group":         {"azure", "      resourceGroup: bad/group\n      virtualNetwork: v1\n      nodeSubnet: s1\n      endpointSubnet: s2\n", `network.resourceGroup: "bad/group" is not a resource group name`},
		"unknown field":       {"azure", "      virtualNetwork: v1\n      vnetName: v1\n", `:9: unknown field "vnetName"`},
		"apps subnet shared":  {"azure", "      virtualNetwork: v1\n      endpointSubnet: s2\n      containerAppsSubnet: s2\n", ":10: target/t1: network.containerAppsSubnet: is also endpointSubnet: it is delegated to Container Apps"},
		"mysql subnet shared": {"azure", "      virtualNetwork: v1\n      endpointSubnet: s2\n      containerAppsSubnet: s3\n      mysqlSubnet: s3\n", ":11: target/t1: network.mysqlSubnet: is also containerAppsSubnet: it is delegated to Azure Database for MySQL"},
		"existing elsewhere":  {"gcp", "      network: n1\n      subnetwork: s1\n    existing:\n      ecsCluster: apps\n", ":11: target/t1: existing.ecsCluster: is for AWS targets; a Google Cloud target's existing pieces are nothing yet"},
		"listener in another region": {"aws", "      vpc: vpc-0123456789abcdef0\n      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]\n    existing:\n      listener: arn:aws:elasticloadbalancing:eu-west-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2\n      listenerPriorities: 100-199\n",
			":11: target/t1: existing.listener: is in region eu-west-1, and the target is in us-east-1"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, FileName, strings.Replace(head, "%s", c.cloud, 1)+c.network)
			_, err := Load(dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

// Some fields only a cluster uses: required with one, refused without one,
// and checked only for their form while that is not known.
func TestNetworkProblemsFollowThePlacement(t *testing.T) {
	gke := &Network{Network: "n1", Subnetwork: "s1"}
	aks := &Network{VirtualNetwork: "v1", EndpointSubnet: "pe"}
	for _, tc := range []struct {
		name      string
		cloud     string
		n         *Network
		placement Placement
		want      []string
	}{
		{"gke ranges unknown yet", "gcp", gke, EitherWay, nil},
		{"gke ranges with a cluster", "gcp", gke, WithCluster, []string{"network.podRange: is required with a cluster", "network.serviceRange: is required with a cluster"}},
		{"cloud run's subnetwork", "gcp", gke, WithoutCluster, nil},
		{"gke ranges without a cluster", "gcp", &Network{Network: "n1", Subnetwork: "s1", PodRange: "p", ServiceRange: "s"}, WithoutCluster,
			[]string{"network.podRange: is for a cluster, and this target has none: its stacks run on Google Cloud's container service. Remove it", "network.serviceRange: is for a cluster"}},
		{"aks without nodes", "azure", aks, WithCluster, []string{"network.nodeSubnet: is required with a cluster"}},
		{"container apps", "azure", &Network{VirtualNetwork: "v1", EndpointSubnet: "pe", ContainerAppsSubnet: "aca"}, WithoutCluster, nil},
		{"aks fields without a cluster", "azure", &Network{VirtualNetwork: "v1", EndpointSubnet: "pe", NodeSubnet: "n", PodCIDR: "100.64.0.0/16"}, WithoutCluster,
			[]string{"network.nodeSubnet: is for a cluster", "network.podCIDR: is for a cluster"}},
		{"bad overlay checked either way", "azure", &Network{VirtualNetwork: "v1", EndpointSubnet: "pe", PodCIDR: "lots"}, EitherWay, []string{`network.podCIDR: "lots" is not an IPv4 range`}},
		{"aws either way", "aws", &Network{VPC: "vpc-0123456789abcdef0", PrivateSubnets: []string{"subnet-0aaaaaaaaaaaaaaa1", "subnet-0bbbbbbbbbbbbbbb2"}}, WithoutCluster, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, p := range NetworkProblems(tc.cloud, tc.n, tc.placement) {
				got = append(got, p.String())
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			for i := range got {
				if !strings.HasPrefix(got[i], tc.want[i]) {
					t.Errorf("got %q, want %q", got[i], tc.want[i])
				}
			}
		})
	}
}

func TestExistingProblems(t *testing.T) {
	vpc := &Network{VPC: "vpc-0123456789abcdef0", PrivateSubnets: []string{"subnet-0aaaaaaaaaaaaaaa1", "subnet-0bbbbbbbbbbbbbbb2"}}
	listener := "arn:aws:elasticloadbalancing:us-east-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2"
	env := "/subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/apps/providers/Microsoft.App/managedEnvironments/prod"
	aws := Target{Cloud: "aws", Account: "123456789012", Location: "us-east-1"}
	azure := Target{Cloud: "azure", Account: "00000000-0000-0000-0000-000000000001", Location: "eastus"}
	with := func(t Target, n *Network, e *Existing) Target { t.Network, t.Existing = n, e; return t }
	for _, tc := range []struct {
		name      string
		target    Target
		placement Placement
		want      []string
	}{
		{"an ECS cluster and a listener", with(aws, vpc, &Existing{ECSCluster: "apps", Listener: listener, ListenerPriorities: "1000-1099"}), WithoutCluster, nil},
		{"an ECS cluster alone, in Differently's network", with(aws, nil, &Existing{ECSCluster: "apps"}), WithoutCluster, nil},
		{"an ARN for a name", with(aws, nil, &Existing{ECSCluster: "arn:aws:ecs:us-east-1:123456789012:cluster/apps"}), WithoutCluster, []string{`existing.ecsCluster: "arn:aws:ecs`}},
		{"a listener without its network", with(aws, nil, &Existing{Listener: listener, ListenerPriorities: "1-10"}), WithoutCluster, []string{"existing.listener: needs network"}},
		{"a listener without priorities", with(aws, vpc, &Existing{Listener: listener}), WithoutCluster, []string{"existing.listenerPriorities: is required with existing.listener"}},
		{"priorities past 50000", with(aws, vpc, &Existing{Listener: listener, ListenerPriorities: "49000-51000"}), WithoutCluster, []string{`existing.listenerPriorities: "49000-51000" is not a range`}},
		{"priorities backwards", with(aws, vpc, &Existing{Listener: listener, ListenerPriorities: "20-10"}), WithoutCluster, []string{"existing.listenerPriorities"}},
		{"priorities alone", with(aws, vpc, &Existing{ListenerPriorities: "1-10"}), WithoutCluster, []string{"existing.listenerPriorities: is for existing.listener"}},
		{"a network load balancer", with(aws, vpc, &Existing{Listener: strings.Replace(listener, "/app/", "/net/", 1), ListenerPriorities: "1-10"}), WithoutCluster, []string{"existing.listener: \"arn:aws:elasticloadbalancing:us-east-1:123456789012:listener/net/"}},
		{"another account", with(Target{Cloud: "aws", Account: "210987654321", Location: "us-east-1"}, vpc, &Existing{Listener: listener, ListenerPriorities: "1-10"}), WithoutCluster, []string{"existing.listener: is in account 123456789012, and the target is account 210987654321"}},
		{"an environment", with(azure, &Network{VirtualNetwork: "v1", EndpointSubnet: "pe"}, &Existing{ContainerAppsEnvironment: env}), WithoutCluster, nil},
		{"no subnet and no environment", with(azure, &Network{VirtualNetwork: "v1", EndpointSubnet: "pe"}, nil), WithoutCluster, []string{"network.containerAppsSubnet: is required without a cluster"}},
		{"a cluster needs no apps subnet", with(azure, &Network{VirtualNetwork: "v1", EndpointSubnet: "pe", NodeSubnet: "n"}, nil), WithCluster, nil},
		{"an environment and a subnet", with(azure, &Network{VirtualNetwork: "v1", EndpointSubnet: "pe", ContainerAppsSubnet: "aca"}, &Existing{ContainerAppsEnvironment: env}), WithoutCluster, []string{"network.containerAppsSubnet: is for an environment Differently creates"}},
		{"an environment without a network", with(azure, nil, &Existing{ContainerAppsEnvironment: env}), WithoutCluster, []string{"existing.containerAppsEnvironment: needs network"}},
		{"an environment in another subscription", with(Target{Cloud: "azure", Account: "00000000-0000-0000-0000-000000000002", Location: "eastus"}, &Network{VirtualNetwork: "v1", EndpointSubnet: "pe"}, &Existing{ContainerAppsEnvironment: env}), WithoutCluster, []string{"existing.containerAppsEnvironment: is in subscription 00000000-0000-0000-0000-000000000001, and the target is subscription 00000000-0000-0000-0000-000000000002"}},
		{"AWS pieces on Azure", with(azure, &Network{VirtualNetwork: "v1", EndpointSubnet: "pe", ContainerAppsSubnet: "aca"}, &Existing{ECSCluster: "apps"}), WithoutCluster, []string{"existing.ecsCluster: is for AWS targets; a Azure target's existing pieces are containerAppsEnvironment"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, p := range ExistingProblems(tc.target, tc.placement) {
				got = append(got, p.String())
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			for i := range got {
				if !strings.HasPrefix(got[i], tc.want[i]) {
					t.Errorf("got %q, want %q", got[i], tc.want[i])
				}
			}
		})
	}
	if lb := ListenerLoadBalancer(listener); lb != "arn:aws:elasticloadbalancing:us-east-1:123456789012:loadbalancer/app/web/50dc6c495c0c9188" {
		t.Errorf("load balancer = %q", lb)
	}
	if lb := ListenerLoadBalancer("nonsense"); lb != "" {
		t.Errorf("load balancer = %q", lb)
	}
}
