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
		"gcp missing":         {"gcp", "      network: n1\n      subnetwork: s1\n      podRange: p1\n", "network.serviceRange: is required"},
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
