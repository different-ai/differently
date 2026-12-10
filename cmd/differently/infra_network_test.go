package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
)

// fakeNetworks is each cloud's existing network as its CLI describes it,
// ready for a cluster. A test breaks one requirement and expects the
// refusal that names it.
type fakeNetworks struct {
	// AWS: the VPC, its DNS attributes, subnets, route tables, endpoints.
	vpcMissing bool
	dns        map[string]bool
	subnets    []map[string]any
	routes     []map[string]any
	endpoints  []map[string]any
	// Google Cloud: the subnetwork (nil: not found) and the Shared VPC.
	subnetwork    map[string]any
	attachedTo    string
	hostAPIOn     bool
	projectPolicy map[string][]string
	subnetPolicy  map[string][]string
	policyErr     string
	// Azure: the virtual network (nil: not found).
	vnet map[string]any
	// reads are the commands answered, in order.
	reads []string
}

const (
	netVPC      = "vpc-0123456789abcdef0"
	netPrivateA = "subnet-0aaaaaaaaaaaaaaa1"
	netPrivateB = "subnet-0bbbbbbbbbbbbbbb2"
	netPublicA  = "subnet-0ccccccccccccccc3"
	netPublicB  = "subnet-0ddddddddddddddd4"
	gkeAgent    = "serviceAccount:service-424242@container-engine-robot.iam.gserviceaccount.com"
	apisAgent   = "serviceAccount:424242@cloudservices.gserviceaccount.com"
)

func awsSubnetFake(id, zone, zoneID, role, value string, free int) map[string]any {
	return map[string]any{"SubnetId": id, "VpcId": netVPC, "AvailabilityZone": zone, "AvailabilityZoneId": zoneID,
		"AvailableIpAddressCount": free, "Tags": []map[string]string{{"Key": role, "Value": value}, {"Key": "Name", "Value": id}}}
}

func newFakeNetworks() *fakeNetworks {
	return &fakeNetworks{
		dns: map[string]bool{"enableDnsSupport": true, "enableDnsHostnames": true},
		subnets: []map[string]any{
			awsSubnetFake(netPrivateA, "us-east-1a", "use1-az1", "kubernetes.io/role/internal-elb", "1", 4000),
			awsSubnetFake(netPrivateB, "us-east-1b", "use1-az2", "kubernetes.io/role/internal-elb", "1", 4000),
			awsSubnetFake(netPublicA, "us-east-1a", "use1-az1", "kubernetes.io/role/elb", "1", 250),
			// The load balancer controller takes an empty value too.
			awsSubnetFake(netPublicB, "us-east-1b", "use1-az2", "kubernetes.io/role/elb", "", 250),
		},
		routes: []map[string]any{
			{"RouteTableId": "rtb-main", "Associations": []map[string]any{{"Main": true}, {"SubnetId": netPublicA}, {"SubnetId": netPublicB}},
				"Routes": []map[string]any{{"DestinationCidrBlock": "10.0.0.0/16", "GatewayId": "local", "State": "active"},
					{"DestinationCidrBlock": "0.0.0.0/0", "GatewayId": "igw-0123", "State": "active"}}},
			{"RouteTableId": "rtb-private", "Associations": []map[string]any{{"SubnetId": netPrivateA}, {"SubnetId": netPrivateB}},
				"Routes": []map[string]any{{"DestinationCidrBlock": "10.0.0.0/16", "GatewayId": "local", "State": "active"},
					{"DestinationCidrBlock": "0.0.0.0/0", "NatGatewayId": "nat-0123", "State": "active"}}},
		},
		subnetwork: map[string]any{"network": "https://www.googleapis.com/compute/v1/projects/host-project-1/global/networks/shared-vpc",
			"ipCidrRange": "10.10.0.0/22", "privateIpGoogleAccess": true,
			"secondaryIpRanges": []map[string]string{{"rangeName": "gke-pods", "ipCidrRange": "10.20.0.0/21"}, {"rangeName": "gke-services", "ipCidrRange": "10.30.0.0/24"}}},
		attachedTo: "host-project-1", hostAPIOn: true,
		projectPolicy: map[string][]string{"roles/container.hostServiceAgentUser": {gkeAgent}, "roles/compute.securityAdmin": {gkeAgent}},
		subnetPolicy:  map[string][]string{"roles/compute.networkUser": {gkeAgent, apisAgent}},
		vnet: map[string]any{"location": "eastus", "addressSpace": map[string]any{"addressPrefixes": []string{"10.1.0.0/16"}},
			"subnets": []map[string]any{
				{"name": "aks-nodes", "addressPrefix": "10.1.0.0/24", "ipConfigurations": []map[string]string{{"id": "nic1"}, {"id": "nic2"}}},
				{"name": "private-endpoints", "addressPrefix": "10.1.1.0/27"},
			},
			"virtualNetworkPeerings": []map[string]any{{"name": "hub", "remoteAddressSpace": map[string]any{"addressPrefixes": []string{"10.100.0.0/16"}}}}},
	}
}

func policyJSON(roles map[string][]string) string {
	var bindings []map[string]any
	for role, members := range roles {
		bindings = append(bindings, map[string]any{"role": role, "members": members})
	}
	raw, _ := json.Marshal(map[string]any{"bindings": bindings})
	return string(raw)
}

func (n *fakeNetworks) read(command string, args []string) (string, error, bool) {
	answer := func(v any) (string, error, bool) {
		n.reads = append(n.reads, command)
		raw, _ := json.Marshal(v)
		return string(raw), nil, true
	}
	fail := func(msg string) (string, error, bool) {
		n.reads = append(n.reads, command)
		return "", errors.New(msg), true
	}
	switch {
	case strings.HasPrefix(command, "aws ec2 describe-vpcs "):
		if n.vpcMissing || flag(args, "--vpc-ids") != netVPC {
			return fail("An error occurred (InvalidVpcID.NotFound) when calling the DescribeVpcs operation: The vpc ID '" + flag(args, "--vpc-ids") + "' does not exist")
		}
		return answer(map[string]any{"Vpcs": []map[string]any{{"VpcId": netVPC, "CidrBlock": "10.0.0.0/16"}}})
	case strings.HasPrefix(command, "aws ec2 describe-vpc-attribute "):
		attr := flag(args, "--attribute")
		return answer(map[string]any{strings.ToUpper(attr[:1]) + attr[1:]: map[string]bool{"Value": n.dns[attr]}})
	case strings.HasPrefix(command, "aws ec2 describe-subnets "):
		var found []map[string]any
		for _, id := range args[slices.Index(args, "--subnet-ids")+1:] {
			if strings.HasPrefix(id, "--") {
				break
			}
			i := slices.IndexFunc(n.subnets, func(s map[string]any) bool { return s["SubnetId"] == id })
			if i < 0 {
				return fail("An error occurred (InvalidSubnetID.NotFound) when calling the DescribeSubnets operation: The subnet ID '" + id + "' does not exist")
			}
			found = append(found, n.subnets[i])
		}
		return answer(map[string]any{"Subnets": found})
	case strings.HasPrefix(command, "aws ec2 describe-route-tables "):
		return answer(map[string]any{"RouteTables": n.routes})
	case strings.HasPrefix(command, "aws ec2 describe-vpc-endpoints "):
		return answer(map[string]any{"VpcEndpoints": n.endpoints})
	case strings.HasPrefix(command, "gcloud compute networks subnets describe "):
		if n.subnetwork == nil || args[4] != "gke-us-central1" || flag(args, "--project") != "host-project-1" || flag(args, "--region") != "us-central1" {
			return fail("ERROR: (gcloud.compute.networks.subnets.describe) Could not fetch resource:\n - The resource 'projects/x/regions/y/subnetworks/z' was not found")
		}
		return answer(n.subnetwork)
	case strings.HasPrefix(command, "gcloud compute shared-vpc get-host-project "):
		n.reads = append(n.reads, command)
		return n.attachedTo + "\n", nil, true
	case strings.HasPrefix(command, "gcloud services list --enabled --project=host-project-1"):
		n.reads = append(n.reads, command)
		if n.hostAPIOn {
			return "container.googleapis.com\n", nil, true
		}
		return "", nil, true
	case strings.HasPrefix(command, "gcloud projects describe svc-project-1 "):
		n.reads = append(n.reads, command)
		return "424242\n", nil, true
	case strings.HasPrefix(command, "gcloud projects get-iam-policy host-project-1 "):
		if n.policyErr != "" {
			return fail(n.policyErr)
		}
		n.reads = append(n.reads, command)
		return policyJSON(n.projectPolicy), nil, true
	case strings.HasPrefix(command, "gcloud compute networks subnets get-iam-policy "):
		n.reads = append(n.reads, command)
		return policyJSON(n.subnetPolicy), nil, true
	case strings.HasPrefix(command, "az network vnet show "):
		if n.vnet == nil || flag(args, "--resource-group") != "network" || flag(args, "--name") != "corp-eastus" {
			return fail("(ResourceNotFound) The Resource 'Microsoft.Network/virtualNetworks/corp-eastus' under resource group 'network' was not found.")
		}
		return answer(n.vnet)
	}
	return "", nil, false
}

// existingNetworks is a setup file whose three targets name existing
// networks: a VPC, a Shared VPC subnetwork, a virtual network in another
// resource group.
const existingNetworks = `version: 2
installation: sandbox-eu
cluster:
  nodes: {size: standard, count: 2}
runtime: {opensandbox: true}
targets:
  aws:
    cloud: aws
    account: "123456789012"
    location: us-east-1
    network:
      vpc: vpc-0123456789abcdef0
      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]
      publicSubnets: [subnet-0ccccccccccccccc3, subnet-0ddddddddddddddd4]
  gcp:
    cloud: gcp
    account: svc-project-1
    location: us-central1-a
    network:
      hostProject: host-project-1
      network: shared-vpc
      subnetwork: gke-us-central1
      podRange: gke-pods
      serviceRange: gke-services
  azure:
    cloud: azure
    account: demo-subscription
    location: eastus
    resourceGroup: differently
    network:
      resourceGroup: network
      virtualNetwork: corp-eastus
      nodeSubnet: aks-nodes
      endpointSubnet: private-endpoints
      podCIDR: 100.64.0.0/16
      serviceCIDR: 100.65.0.0/16
`

func loadNetworkFile(t *testing.T, body string) infraFile {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, manifest.FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f, _, err := loadInfra(dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func planNetworkTarget(t *testing.T, f infraFile, name string) infraTargetPlan {
	t.Helper()
	plan, err := planInfra(t.Context(), f, name)
	if err != nil {
		t.Fatal(err)
	}
	return plan.Targets[0]
}

func TestInfraExistingNetworkComesFromTheSetupFile(t *testing.T) {
	f := loadNetworkFile(t, existingNetworks)
	byName := map[string]infraTarget{}
	for _, target := range f.Targets {
		byName[target.Name] = target
	}
	if n := byName["aws"].Network; n == nil || n.VPC != netVPC || len(n.PrivateSubnets) != 2 || len(n.PublicSubnets) != 2 {
		t.Fatalf("aws network: %+v", n)
	}
	if n := byName["gcp"].Network; n == nil || n.HostProject != "host-project-1" || n.PodRange != "gke-pods" {
		t.Fatalf("gcp network: %+v", n)
	}
	if n := byName["azure"].Network; n == nil || n.ResourceGroup != "network" || n.ServiceCIDR != "100.65.0.0/16" {
		t.Fatalf("azure network: %+v", n)
	}
	// The older infrastructure.yaml takes the same block, checked by the
	// same rules.
	old := strings.Replace(twoClouds, "    location: eastus\n", "    location: eastus\n    network: {virtualNetwork: v1, nodeSubnet: a}\n", 1)
	if _, err := readInfraFile(writeInfra(t, old)); err == nil || !strings.Contains(err.Error(), "targets.azure: network.endpointSubnet: is required") {
		t.Fatalf("infrastructure.yaml: %v", err)
	}
}

func TestInfraRendersTheClusterIntoAnExistingNetwork(t *testing.T) {
	f := loadNetworkFile(t, existingNetworks)
	files, _, err := renderInfra(f, manifest.FileName, "")
	if err != nil {
		t.Fatal(err)
	}
	eks, gke, aks := string(files["aws/main.tf"]), string(files["gcp/main.tf"]), string(files["azure/main.tf"])
	for module, refused := range map[string][]string{
		eks: {`module "vpc"`, "aws_availability_zones", "enable_nat_gateway"},
		gke: {`resource "google_compute_network"`, `resource "google_compute_subnetwork"`},
		aks: {`resource "azurerm_virtual_network"`, `resource "azurerm_subnet"`},
	} {
		for _, r := range refused {
			if strings.Contains(module, r) {
				t.Errorf("a configuration for an existing network must not create one (%s):\n%s", r, module)
			}
		}
	}
	wants := map[string][]string{
		eks: {`vpc_id     = "vpc-0123456789abcdef0"`, `private_subnets = ["subnet-0aaaaaaaaaaaaaaa1", "subnet-0bbbbbbbbbbbbbbb2"]`,
			"subnet_ids = local.private_subnets", "private_subnets      = local.private_subnets", `vpc_id               = "vpc-0123456789abcdef0"`},
		gke: {`network    = "projects/host-project-1/global/networks/shared-vpc"`,
			`subnetwork = "projects/host-project-1/regions/us-central1/subnetworks/gke-us-central1"`,
			"network    = local.network", `cluster_secondary_range_name  = "gke-pods"`, `services_secondary_range_name = "gke-services"`,
			`project = "svc-project-1"`, `workload_pool = "svc-project-1.svc.id.goog"`},
		aks: {`network_id          = "/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus"`,
			`nodes_subnet_id     = "/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus/subnets/aks-nodes"`,
			`endpoints_subnet_id = "/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus/subnets/private-endpoints"`,
			// The cluster's identity may use only the nodes' subnet.
			"scope                = local.nodes_subnet_id", "vnet_subnet_id = local.nodes_subnet_id",
			`pod_cidr            = "100.64.0.0/16"`, `service_cidr        = "100.65.0.0/16"`, `dns_service_ip      = "100.65.0.10"`,
			"virtual_network_id  = local.network_id", "private_endpoint_subnet_id = local.endpoints_subnet_id",
			// The cluster itself stays in the target's own group.
			`group    = "differently"`},
	}
	for module, want := range wants {
		for _, w := range want {
			if !strings.Contains(module, w) {
				t.Errorf("configuration lacks %q:\n%s", w, module)
			}
		}
	}
}

// renderedNetwork reads back the network a configuration puts the cluster
// in, in the shape each cloud's CLI describes a cluster's network.
var (
	renderedEKSVPC     = regexp.MustCompile(`(?m)^  vpc_id\s+= "([^"]+)"$`)
	renderedEKSSubnets = regexp.MustCompile(`(?m)^  private_subnets = \[(.*)\]$`)
	renderedEKSMachine = regexp.MustCompile(`instance_types = \["([^"]+)"\]`)
	renderedEKSCount   = regexp.MustCompile(`desired_size\s+= (\d+)`)
	renderedGKENetwork = regexp.MustCompile(`(?m)^  network\s+= "([^"]+)"\n  subnetwork = "([^"]+)"$`)
	renderedGKERanges  = regexp.MustCompile(`cluster_secondary_range_name\s+= "([^"]+)"\n\s+services_secondary_range_name = "([^"]+)"`)
	renderedAKSSubnet  = regexp.MustCompile(`(?m)^  nodes_subnet_id\s+= "([^"]+)"$`)
	renderedAKSRanges  = regexp.MustCompile(`pod_cidr\s+= "([^"]+)"\n\s+service_cidr\s+= "([^"]+)"`)
)

// After tofu apply, diff must find the cluster in the file's network: no
// drift, and nothing to do but connect kubectl and install OpenSandbox.
func TestInfraClustersRenderedIntoAnExistingNetworkMatchWhatDiffExpects(t *testing.T) {
	clouds := newFakeClouds(t)
	f := loadNetworkFile(t, existingNetworks)
	files, _, err := renderInfra(f, manifest.FileName, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range f.Targets {
		module := string(files[filepath.Join(target.Name, infraRenderFile)])
		switch target.Cloud {
		case "aws":
			subnets := strings.Split(strings.NewReplacer(`"`, "", " ", "").Replace(renderedEKSSubnets.FindStringSubmatch(module)[1]), ",")
			count, _ := strconv.Atoi(renderedEKSCount.FindStringSubmatch(module)[1])
			clouds.clusters["aws/us-east-1/differently"] = map[string]any{
				"cluster": map[string]any{"arn": "arn:aws:eks:us-east-1:123456789012:cluster/differently", "status": "ACTIVE", "endpoint": "https://differently.eks.test",
					"tags":               map[string]string{"managed-by": "differently", "differently-installation": "sandbox-eu"},
					"resourcesVpcConfig": map[string]any{"vpcId": renderedEKSVPC.FindStringSubmatch(module)[1], "subnetIds": subnets}},
				"nodegroup": map[string]any{"instanceTypes": []string{renderedEKSMachine.FindStringSubmatch(module)[1]}, "scalingConfig": map[string]any{"desiredSize": count}},
			}
		case "gcp":
			_, _, cluster := renderedCluster(t, "gcp", module)
			network, ranges := renderedGKENetwork.FindStringSubmatch(module), renderedGKERanges.FindStringSubmatch(module)
			cluster["networkConfig"] = map[string]any{"network": network[1], "subnetwork": network[2]}
			cluster["ipAllocationPolicy"] = map[string]any{"clusterSecondaryRangeName": ranges[1], "servicesSecondaryRangeName": ranges[2]}
			clouds.clusters["gcp/svc-project-1/differently"] = cluster
		case "azure":
			_, _, cluster := renderedCluster(t, "azure", module)
			ranges := renderedAKSRanges.FindStringSubmatch(module)
			cluster["agentPoolProfiles"].([]any)[0].(map[string]any)["vnetSubnetId"] = renderedAKSSubnet.FindStringSubmatch(module)[1]
			cluster["networkProfile"] = map[string]any{"podCidr": ranges[1], "serviceCidr": ranges[2]}
			clouds.clusters["azure/demo-subscription/differently"] = cluster
		}
	}
	plan, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range plan.Targets {
		if target.Status != "present" || len(target.Drift) != 0 || target.Problem != "" || len(target.Actions) != 2 ||
			target.Network == nil || !strings.Contains(target.Network.Uses, map[string]string{"aws": netVPC, "gcp": "shared-vpc", "azure": "corp-eastus"}[target.Cloud]) {
			t.Fatalf("%s after tofu apply: %+v", target.Target, target)
		}
	}

	// A cluster in another network is drift, which apply never moves.
	clouds.clusters["aws/us-east-1/differently"]["cluster"].(map[string]any)["resourcesVpcConfig"] = map[string]any{"vpcId": "vpc-0fffffffffffffff9", "subnetIds": []string{netPrivateA}}
	gke := clouds.clusters["gcp/svc-project-1/differently"]
	gke["networkConfig"] = map[string]any{"network": "projects/svc-project-1/global/networks/default", "subnetwork": "projects/svc-project-1/regions/us-central1/subnetworks/default"}
	gke["ipAllocationPolicy"] = map[string]any{"clusterSecondaryRangeName": "gke-pods", "servicesSecondaryRangeName": "other"}
	aks := clouds.clusters["azure/demo-subscription/differently"]
	aks["agentPoolProfiles"].([]any)[0].(map[string]any)["vnetSubnetId"] = ""
	aks["networkProfile"] = map[string]any{"podCidr": "10.244.0.0/16", "serviceCidr": "100.65.0.0/16"}
	plan, err = planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"aws":   {"network: the file says VPC vpc-0123456789abcdef0, the cluster has vpc-0fffffffffffffff9", "network: the file says subnets subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2, the cluster has subnet-0aaaaaaaaaaaaaaa1"},
		"gcp":   {"network: the file says network projects/host-project-1/global/networks/shared-vpc, the cluster has projects/svc-project-1/global/networks/default", "subnetwork", "network: the file says Service range gke-services, the cluster has other"},
		"azure": {"network: the file says node subnet /subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus/subnets/aks-nodes, the cluster has none reported", "network: the file says podCIDR 100.64.0.0/16, the cluster has 10.244.0.0/16"},
	}
	for _, target := range plan.Targets {
		drift := strings.Join(driftWhats(target.Drift), "\n")
		if len(target.Drift) != len(want[target.Cloud]) {
			t.Errorf("%s: drift %q", target.Target, driftWhats(target.Drift))
		}
		for _, w := range want[target.Cloud] {
			if !strings.Contains(drift, w) {
				t.Errorf("%s: drift lacks %q:\n%s", target.Target, w, drift)
			}
		}
		if slices.ContainsFunc(target.Actions, func(a infraAction) bool {
			return len(a.Commands) > 0 && strings.Contains(strings.Join(a.Commands[0], " "), "create")
		}) {
			t.Errorf("%s: drift in the network must never create or replace anything: %+v", target.Target, target.Actions)
		}
	}
}

func TestInfraAddOnlyCreatesTheClusterInAnExistingNetwork(t *testing.T) {
	clouds := newFakeClouds(t)
	clouds.networks = newFakeNetworks()
	clouds.groups["demo-subscription/differently"] = true
	f := loadNetworkFile(t, existingNetworks)
	plan, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]infraTargetPlan{}
	for _, target := range plan.Targets {
		byName[target.Target] = target
		if target.Status != "missing" || target.Network == nil || len(target.Network.Problems) != 0 || len(target.Network.Checked) < 4 {
			t.Fatalf("%s: a ready network is checked and passes: %+v %+v", target.Target, target, target.Network)
		}
	}
	// An EKS cluster still comes only from the rendered files; the network
	// passed, so that is all diff says.
	if aws := byName["aws"]; !aws.filesOnly || !strings.Contains(aws.Problem, "only from the rendered Terraform files") ||
		!slices.Contains(aws.Network.Checked, "a route out through NAT gateway nat-0123") {
		t.Fatalf("aws: %+v %+v", aws, aws.Network)
	}
	gcpCreate := strings.Join(byName["gcp"].Actions[0].Commands[1], " ")
	for _, want := range []string{"--enable-ip-alias", "--network=projects/host-project-1/global/networks/shared-vpc",
		"--subnetwork=projects/host-project-1/regions/us-central1/subnetworks/gke-us-central1",
		"--cluster-secondary-range-name=gke-pods", "--services-secondary-range-name=gke-services", "--project=svc-project-1"} {
		if !strings.Contains(gcpCreate, want) {
			t.Errorf("GKE create lacks %s: %s", want, gcpCreate)
		}
	}
	azureCreate := strings.Join(byName["azure"].Actions[0].Commands[1], " ")
	for _, want := range []string{"--vnet-subnet-id /subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus/subnets/aks-nodes",
		"--pod-cidr 100.64.0.0/16", "--service-cidr 100.65.0.0/16", "--dns-service-ip 100.65.0.10", "--resource-group differently"} {
		if !strings.Contains(azureCreate, want) {
			t.Errorf("AKS create lacks %s: %s", want, azureCreate)
		}
	}
	var out strings.Builder
	writeInfraPlan(&out, plan)
	for _, want := range []string{"  network: VPC vpc-0123456789abcdef0", "    checked: private subnets in us-east-1a, us-east-1b",
		"    checked: GKE and Google APIs service agents", "    checked: overlay ranges 100.64.0.0/16 (Pods) and 100.65.0.0/16 (Services)"} {
		if !strings.Contains(out.String(), strings.TrimPrefix(want, "    checked: ")) {
			t.Errorf("diff's output lacks %q:\n%s", want, out.String())
		}
	}

	// Nothing the checks run changes a network: they only read.
	for _, read := range clouds.networks.reads {
		for _, verb := range []string{" create", " update", " modify", " add-", " delete", " set-", " tag "} {
			if strings.Contains(read, verb) {
				t.Errorf("a network check ran a change: %s", read)
			}
		}
	}

	only := infraPlan{Installation: plan.Installation, Targets: []infraTargetPlan{byName["gcp"], byName["azure"]}}
	if err := applyInfra(t.Context(), only, func(string) {}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gcp", "azure"} {
		again := planNetworkTarget(t, f, name)
		if again.Status != "present" || len(again.Drift) != 0 || again.Problem != "" || len(again.Actions) != 0 {
			t.Fatalf("%s after add-only: %+v", name, again)
		}
	}
	for _, ran := range clouds.ran {
		if strings.Contains(ran, "network vnet") || strings.Contains(ran, "compute networks") || strings.HasPrefix(ran, "aws ec2") {
			t.Errorf("apply changed the network: %s", ran)
		}
	}
}

// Each requirement a cloud's documentation states, broken one at a time:
// the target is refused, with the fix, and nothing is created.
// withAppsSubnet names a Container Apps subnet in the Azure target's
// existing network.
func withAppsSubnet(body string) string {
	return strings.Replace(body, "      endpointSubnet: private-endpoints\n      podCIDR", "      endpointSubnet: private-endpoints\n      containerAppsSubnet: apps\n      podCIDR", 1)
}

func TestInfraRefusesANetworkThatIsNotReady(t *testing.T) {
	subnet := func(n *fakeNetworks, id string) map[string]any {
		return n.subnets[slices.IndexFunc(n.subnets, func(s map[string]any) bool { return s["SubnetId"] == id })]
	}
	vnetSubnet := func(n *fakeNetworks, name string) map[string]any {
		subnets := n.vnet["subnets"].([]map[string]any)
		return subnets[slices.IndexFunc(subnets, func(s map[string]any) bool { return s["name"] == name })]
	}
	cases := []struct {
		name, target string
		breakIt      func(*fakeNetworks)
		body         func(string) string
		want         string
	}{
		// AWS
		{"vpc missing", "aws", func(n *fakeNetworks) { n.vpcMissing = true }, nil, "VPC vpc-0123456789abcdef0 does not exist in us-east-1 of account 123456789012"},
		{"dns hostnames off", "aws", func(n *fakeNetworks) { n.dns["enableDnsHostnames"] = false }, nil,
			`has enableDnsHostnames off, and EKS nodes cannot register without it. The VPC's owner turns it on: aws ec2 modify-vpc-attribute --vpc-id vpc-0123456789abcdef0 --enable-dns-hostnames '{"Value":true}' --region us-east-1`},
		{"dns resolution off", "aws", func(n *fakeNetworks) { n.dns["enableDnsSupport"] = false }, nil, "has enableDnsSupport off"},
		{"subnet missing", "aws", func(n *fakeNetworks) { n.subnets = n.subnets[1:] }, nil, "A subnet the file names does not exist in us-east-1"},
		{"subnet of another vpc", "aws", func(n *fakeNetworks) { subnet(n, netPublicB)["VpcId"] = "vpc-0fffffffffffffff9" }, nil,
			"Subnet subnet-0ddddddddddddddd4 is in VPC vpc-0fffffffffffffff9, not vpc-0123456789abcdef0"},
		{"one zone", "aws", func(n *fakeNetworks) { subnet(n, netPrivateB)["AvailabilityZone"] = "us-east-1a" }, nil,
			"The private subnets are all in us-east-1a, and EKS needs subnets in at least two Availability Zones"},
		{"refused zone", "aws", func(n *fakeNetworks) { subnet(n, netPrivateB)["AvailabilityZoneId"] = "use1-az3" }, nil,
			"is in Availability Zone us-east-1b (use1-az3), where EKS does not place a cluster"},
		{"full subnet", "aws", func(n *fakeNetworks) { subnet(n, netPrivateA)["AvailableIpAddressCount"] = 5 }, nil,
			"Subnet subnet-0aaaaaaaaaaaaaaa1 has 5 free addresses, and EKS needs at least 6"},
		{"private untagged", "aws", func(n *fakeNetworks) { subnet(n, netPrivateA)["Tags"] = []map[string]string{} }, nil,
			"Subnets subnet-0aaaaaaaaaaaaaaa1 lack the tag kubernetes.io/role/internal-elb=1, which internal load balancers find their subnets by. The VPC's owner adds it: aws ec2 create-tags --resources subnet-0aaaaaaaaaaaaaaa1 --tags Key=kubernetes.io/role/internal-elb,Value=1 --region us-east-1"},
		{"public untagged", "aws", func(n *fakeNetworks) {
			subnet(n, netPublicA)["Tags"] = []map[string]string{{"Key": "kubernetes.io/role/elb", "Value": "0"}}
		}, nil, "Subnets subnet-0ccccccccccccccc3 lack the tag kubernetes.io/role/elb=1"},
		{"private is public", "aws", func(n *fakeNetworks) {
			n.routes[1]["Routes"] = []map[string]any{{"DestinationCidrBlock": "0.0.0.0/0", "GatewayId": "igw-0123", "State": "active"}}
		}, nil, "Subnets subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2 route to an internet gateway, so they are public"},
		{"no egress, no endpoints", "aws", func(n *fakeNetworks) {
			n.routes[1]["Routes"] = []map[string]any{{"DestinationCidrBlock": "0.0.0.0/0", "NatGatewayId": "nat-0123", "State": "blackhole"}}
			n.endpoints = []map[string]any{{"ServiceName": "com.amazonaws.us-east-1.ecr.dkr", "VpcEndpointType": "Interface", "State": "available", "PrivateDnsEnabled": false}}
		}, nil, "have no route to the internet (no NAT gateway, transit gateway or NAT instance), and the VPC lacks endpoints EKS nodes need without one: com.amazonaws.us-east-1.s3, com.amazonaws.us-east-1.ec2, com.amazonaws.us-east-1.ecr.api, com.amazonaws.us-east-1.ecr.dkr"},
		// Google Cloud
		{"subnetwork missing", "gcp", func(n *fakeNetworks) { n.subnetwork = nil }, nil, "Subnetwork gke-us-central1 does not exist in region us-central1 of project host-project-1"},
		{"another network", "gcp", func(n *fakeNetworks) {
			n.subnetwork["network"] = "https://www.googleapis.com/compute/v1/projects/host-project-1/global/networks/other"
		}, nil, "Subnetwork gke-us-central1 belongs to network other, not shared-vpc"},
		{"no pod range", "gcp", func(n *fakeNetworks) {
			n.subnetwork["secondaryIpRanges"] = []map[string]string{{"rangeName": "gke-services", "ipCidrRange": "10.30.0.0/24"}}
		}, nil, "Subnetwork gke-us-central1 has no secondary range gke-pods for Pods (it has gke-services). The network's owner adds it: gcloud compute networks subnets update gke-us-central1 --region=us-central1 --project=host-project-1 --add-secondary-ranges=gke-pods=CIDR (a /21 or larger"},
		{"pod range too small", "gcp", func(n *fakeNetworks) {
			n.subnetwork["secondaryIpRanges"] = []map[string]string{{"rangeName": "gke-pods", "ipCidrRange": "10.20.0.0/23"}, {"rangeName": "gke-services", "ipCidrRange": "10.30.0.0/24"}}
		}, func(b string) string { return strings.Replace(b, "count: 2", "count: 4", 1) },
			"Secondary range gke-pods (10.20.0.0/23) holds Pods for 2 nodes at 110 Pods each, and the cluster needs 5: 4 per zone in 1 zone(s), and one for a surge upgrade. Name a range of /21 or larger."},
		{"regional pod range", "gcp", nil, func(b string) string {
			return strings.NewReplacer("location: us-central1-a", "location: us-central1", "count: 2", "count: 3").Replace(b)
		}, "holds Pods for 8 nodes at 110 Pods each, and the cluster needs 10: 3 per zone in 3 zone(s), and one for a surge upgrade. Name a range of /20 or larger."},
		{"no service range", "gcp", func(n *fakeNetworks) {
			n.subnetwork["secondaryIpRanges"] = []map[string]string{{"rangeName": "gke-pods", "ipCidrRange": "10.20.0.0/21"}}
		}, nil, "has no secondary range gke-services for Services"},
		{"service range too small", "gcp", func(n *fakeNetworks) {
			n.subnetwork["secondaryIpRanges"] = []map[string]string{{"rangeName": "gke-pods", "ipCidrRange": "10.20.0.0/21"}, {"rangeName": "gke-services", "ipCidrRange": "10.30.0.0/29"}}
		}, nil, "Secondary range gke-services (10.30.0.0/29) is smaller than the /28 GKE takes for Services"},
		{"service range too large", "gcp", func(n *fakeNetworks) {
			n.subnetwork["secondaryIpRanges"] = []map[string]string{{"rangeName": "gke-pods", "ipCidrRange": "10.20.0.0/21"}, {"rangeName": "gke-services", "ipCidrRange": "10.128.0.0/15"}}
		}, nil, "is larger than the /16 GKE takes for Services"},
		{"private google access off", "gcp", func(n *fakeNetworks) { n.subnetwork["privateIpGoogleAccess"] = false }, nil,
			"has Private Google Access off, which nodes without an external address need to reach Google's APIs. The network's owner turns it on: gcloud compute networks subnets update gke-us-central1 --region=us-central1 --project=host-project-1 --enable-private-ip-google-access"},
		{"not attached", "gcp", func(n *fakeNetworks) { n.attachedTo = "" }, nil,
			"Project svc-project-1 is not attached to Shared VPC host project host-project-1. Its Shared VPC Admin attaches it: gcloud compute shared-vpc associated-projects add svc-project-1 --host-project=host-project-1"},
		{"host api off", "gcp", func(n *fakeNetworks) { n.hostAPIOn = false }, nil,
			"The Kubernetes Engine API is off in host project host-project-1"},
		{"no host service agent user", "gcp", func(n *fakeNetworks) { delete(n.projectPolicy, "roles/container.hostServiceAgentUser") }, nil,
			"GKE's service agent of svc-project-1 lacks roles/container.hostServiceAgentUser on host project host-project-1. Its admin grants it: gcloud projects add-iam-policy-binding host-project-1 --member=serviceAccount:service-424242@container-engine-robot.iam.gserviceaccount.com --role=roles/container.hostServiceAgentUser"},
		{"gke agent not network user", "gcp", func(n *fakeNetworks) { n.subnetPolicy["roles/compute.networkUser"] = []string{apisAgent} }, nil,
			"service-424242@container-engine-robot.iam.gserviceaccount.com lacks roles/compute.networkUser on subnetwork gke-us-central1 of host project host-project-1. Its admin grants it: gcloud compute networks subnets add-iam-policy-binding gke-us-central1 --region=us-central1 --project=host-project-1"},
		{"apis agent not network user", "gcp", func(n *fakeNetworks) { n.subnetPolicy["roles/compute.networkUser"] = []string{gkeAgent} }, nil,
			"424242@cloudservices.gserviceaccount.com lacks roles/compute.networkUser"},
		// Azure
		{"vnet missing", "azure", func(n *fakeNetworks) { n.vnet = nil }, nil, "Virtual network corp-eastus does not exist in resource group network of subscription demo-subscription"},
		{"another region", "azure", func(n *fakeNetworks) { n.vnet["location"] = "westeurope" }, nil,
			"Virtual network corp-eastus is in westeurope, and the cluster goes in eastus: AKS needs both in one region"},
		{"no node subnet", "azure", func(n *fakeNetworks) { vnetSubnet(n, "aks-nodes")["name"] = "other" }, nil,
			"Virtual network corp-eastus has no subnet aks-nodes (it has other, private-endpoints). Check network.nodeSubnet."},
		{"no endpoint subnet", "azure", func(n *fakeNetworks) { vnetSubnet(n, "private-endpoints")["name"] = "other" }, nil, "has no subnet private-endpoints"},
		{"node subnet delegated", "azure", func(n *fakeNetworks) {
			vnetSubnet(n, "aks-nodes")["delegations"] = []map[string]string{{"serviceName": "Microsoft.DBforMySQL/flexibleServers"}}
		}, nil, "Subnet aks-nodes is delegated to Microsoft.DBforMySQL/flexibleServers, and AKS cannot put nodes in a delegated subnet"},
		{"endpoint subnet delegated", "azure", func(n *fakeNetworks) {
			vnetSubnet(n, "private-endpoints")["delegations"] = []map[string]string{{"serviceName": "Microsoft.Web/serverFarms"}}
		}, nil, "Subnet private-endpoints is delegated to Microsoft.Web/serverFarms, and a delegated subnet cannot hold private endpoints"},
		{"node subnet too small", "azure", func(n *fakeNetworks) { vnetSubnet(n, "aks-nodes")["addressPrefix"] = "10.1.0.0/29" }, nil,
			"Subnet aks-nodes (10.1.0.0/29) has 1 free addresses, and the cluster needs 4: one per node, and as many again while a machine-type change moves the nodes through a temporary pool"},
		{"pods overlap the network", "azure", func(n *fakeNetworks) {
			n.vnet["addressSpace"] = map[string]any{"addressPrefixes": []string{"10.1.0.0/16", "100.64.0.0/10"}}
		}, nil, "The cluster's podCIDR 100.64.0.0/16 overlaps 100.64.0.0/10 (virtual network corp-eastus). Set network.podCIDR to a range outside the network and anything peered with it, such as 192.168.0.0/16."},
		{"services overlap a peering", "azure", nil, func(b string) string { return strings.Replace(b, "100.65.0.0/16", "10.100.0.0/16", 1) },
			"The cluster's serviceCIDR 10.100.0.0/16 overlaps 10.100.0.0/16 (peering hub). Set network.serviceCIDR to a range outside the network and anything peered with it, such as 100.65.0.0/16."},
		// A target with a cluster may name the subnet its stacks on
		// Container Apps run in: it is checked as on a target without one.
		{"no container apps subnet", "azure", nil, withAppsSubnet,
			"Virtual network corp-eastus has no subnet apps (it has aks-nodes, private-endpoints). Check network.containerAppsSubnet."},
		{"container apps subnet not delegated", "azure", func(n *fakeNetworks) {
			n.vnet["subnets"] = append(n.vnet["subnets"].([]map[string]any), map[string]any{"name": "apps", "addressPrefix": "10.1.4.0/23"})
		}, withAppsSubnet, "Subnet apps is not delegated, and a Container Apps environment needs its subnet delegated to Microsoft.App/environments alone. Its owner delegates it: az network vnet subnet update --resource-group network --vnet-name corp-eastus --name apps"},
		{"container apps subnet too small", "azure", func(n *fakeNetworks) {
			n.vnet["subnets"] = append(n.vnet["subnets"].([]map[string]any), map[string]any{"name": "apps", "addressPrefix": "10.1.4.0/28",
				"delegations": []map[string]string{{"serviceName": "Microsoft.App/environments"}}})
		}, withAppsSubnet, "Subnet apps (10.1.4.0/28) is smaller than the /27 a Container Apps environment with workload profiles needs"},
	}
	for _, c := range cases {
		t.Run(c.target+"/"+c.name, func(t *testing.T) {
			clouds := newFakeClouds(t)
			clouds.networks = newFakeNetworks()
			clouds.groups["demo-subscription/differently"] = true
			if c.breakIt != nil {
				c.breakIt(clouds.networks)
			}
			body := existingNetworks
			if c.body != nil {
				body = c.body(body)
			}
			f := loadNetworkFile(t, body)
			p := planNetworkTarget(t, f, c.target)
			problems := ""
			if p.Network != nil {
				problems = strings.Join(p.Network.Problems, "\n")
			}
			if !strings.Contains(problems, c.want) || !strings.Contains(p.Problem, "The network is not ready") || len(p.Actions) != 0 || p.filesOnly {
				t.Fatalf("want a refusal with %q; got problem %q, network problems:\n%s\nactions %v", c.want, p.Problem, problems, p.Actions)
			}
			var out strings.Builder
			writeInfraPlan(&out, infraPlan{Targets: []infraTargetPlan{p}})
			if !strings.Contains(out.String(), "    ! ") || !strings.Contains(out.String(), c.want) {
				t.Fatalf("diff's output does not list the refusal:\n%s", out.String())
			}
			// apply deploys nothing for a refused target: planInfraFiles
			// keeps the refusal and never asks the Terraform tool.
			files := planInfraFiles(t.Context(), f, infraPlan{Targets: []infraTargetPlan{p}}, infraFilesOptions{Dir: t.TempDir(), Source: manifest.FileName})
			if files.Targets[0].Problem == "" || len(files.Targets[0].Actions) != 0 {
				t.Fatalf("apply would deploy into a network that is not ready: %+v", files.Targets[0])
			}
		})
	}
}

// What the signed-in account cannot read is said, and does not refuse.
func TestInfraNetworkNotesWhatItCannotCheck(t *testing.T) {
	clouds := newFakeClouds(t)
	clouds.networks = newFakeNetworks()
	clouds.networks.policyErr = "ERROR: (gcloud.projects.get-iam-policy) [operator@example.test] does not have permission to access projects instance [host-project-1:getIamPolicy]"
	f := loadNetworkFile(t, existingNetworks)
	p := planNetworkTarget(t, f, "gcp")
	if p.Problem != "" || len(p.Network.Problems) != 0 || len(p.Actions) == 0 ||
		!slices.ContainsFunc(p.Network.Notes, func(n string) bool {
			return strings.Contains(n, "Could not read the IAM policy of host project host-project-1")
		}) {
		t.Fatalf("an unreadable policy is a note: %+v %+v", p, p.Network)
	}
	clouds.networks.policyErr = ""
	delete(clouds.networks.projectPolicy, "roles/compute.securityAdmin")
	p = planNetworkTarget(t, f, "gcp")
	if p.Problem != "" || !slices.ContainsFunc(p.Network.Notes, func(n string) bool { return strings.Contains(n, "cannot manage firewall rules in host-project-1") }) {
		t.Fatalf("firewall rules are a note: %+v", p.Network)
	}

	// Endpoints instead of a route out pass, with a note about images.
	n := clouds.networks
	n.routes[1]["Routes"] = []map[string]any{{"DestinationCidrBlock": "10.0.0.0/16", "GatewayId": "local", "State": "active"}}
	for _, service := range append([]string{"s3"}, eksEndpointServices...) {
		kind := "Interface"
		if service == "s3" {
			kind = "Gateway"
		}
		n.endpoints = append(n.endpoints, map[string]any{"ServiceName": "com.amazonaws.us-east-1." + service, "VpcEndpointType": kind, "State": "available",
			"PrivateDnsEnabled": kind == "Interface", "RouteTableIds": []string{"rtb-private"}})
	}
	p = planNetworkTarget(t, f, "aws")
	if !p.filesOnly || len(p.Network.Problems) != 0 || !slices.Contains(p.Network.Checked, "no route out, and the VPC endpoints EKS nodes need") ||
		!slices.ContainsFunc(p.Network.Notes, func(n string) bool { return strings.Contains(n, "mirror them into ECR") }) {
		t.Fatalf("endpoints instead of NAT: %+v %+v", p, p.Network)
	}
	// An S3 gateway that does not reach the subnets' route table does not count.
	n.endpoints[0]["RouteTableIds"] = []string{"rtb-main"}
	if p = planNetworkTarget(t, f, "aws"); p.Network == nil || !strings.Contains(strings.Join(p.Network.Problems, " "), "com.amazonaws.us-east-1.s3") {
		t.Fatalf("an S3 gateway on another route table: %+v", p.Network)
	}
}

// A managed need joins the network the file names, when the cluster's own
// outputs are not there to say so (a cluster made with --add-only).
func TestStackNeedsJoinTheExistingNetwork(t *testing.T) {
	clouds := newFakeClouds(t)
	clouds.networks = newFakeNetworks()
	f := loadNetworkFile(t, existingNetworks)
	byName := map[string]infraTarget{}
	for _, target := range f.Targets {
		byName[target.Name] = target
	}
	clouds.clusters["aws/us-east-1/differently"] = map[string]any{"cluster": map[string]any{"arn": "arn:aws:eks:us-east-1:123456789012:cluster/differently", "status": "ACTIVE"}}
	old := toolRun
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case strings.Contains(command, "eks describe-cluster") && strings.Contains(command, "resourcesVpcConfig"):
			return `{"vpcId":"` + netVPC + `","clusterSecurityGroupId":"sg-0cluster"}`, nil
		case strings.Contains(command, "ec2 describe-subnets"):
			t.Errorf("the file names the private subnets; no tag lookup is needed: %s", command)
		case strings.Contains(command, "ec2 describe-instances"):
			return `["sg-0nodes"]`, nil
		case strings.HasPrefix(command, "az aks show"):
			return "/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus/subnets/aks-nodes\n", nil
		}
		return old(ctx, name, args...)
	}
	t.Cleanup(func() { toolRun = old })
	n, err := stackNetwork(t.Context(), "differently", byName["aws"])
	if err != nil || n.ID != netVPC || !slices.Equal(n.PrivateSubnets, []string{netPrivateA, netPrivateB}) || !slices.Equal(n.ClientSecurityGroups, []string{"sg-0cluster", "sg-0nodes"}) {
		t.Fatalf("aws: %+v %v", n, err)
	}
	n, err = stackNetwork(t.Context(), "differently", byName["azure"])
	if err != nil || n.ID != "/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus" ||
		!slices.Equal(n.PrivateSubnets, []string{"/subscriptions/demo-subscription/resourceGroups/network/providers/Microsoft.Network/virtualNetworks/corp-eastus/subnets/private-endpoints"}) {
		t.Fatalf("azure: a private endpoint goes in the endpoint subnet: %+v %v", n, err)
	}
	// The rendered configuration's outputs say the same.
	out := infraTargetOutputs{GCP: &infraGCPOutputs{}}
	out.GCP.Network.Network, out.GCP.Network.Subnetwork = gkeNetworkPaths("svc-project-1", "us-central1-a", byName["gcp"].Network)
	if n, ok := networkFromOutputs(out); !ok || n.ID != "projects/host-project-1/global/networks/shared-vpc" ||
		n.PrivateSubnets[0] != "projects/host-project-1/regions/us-central1/subnetworks/gke-us-central1" {
		t.Fatalf("gcp: %+v", n)
	}
}
