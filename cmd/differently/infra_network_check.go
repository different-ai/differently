package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/manifest"
)

// Before a cluster is created in an existing network, diff and apply read
// the network through the cloud's CLI and check what the cloud's own
// documentation says the cluster needs from it. A requirement that is not
// met refuses the target, with the fix: a command for the network's owner,
// because Differently never changes the network itself. What the signed-in
// account cannot read is a note, not a refusal.
//
// Each check cites the page it follows, read on 2026-12-07.

// infraNetworkPlan is what diff says about a target's existing network.
type infraNetworkPlan struct {
	// Uses names the network the cluster joins.
	Uses string `json:"uses"`
	// Checked are the requirements diff found met.
	Checked []string `json:"checked,omitempty"`
	// Notes are what diff could not check, or what holds only with care.
	Notes []string `json:"notes,omitempty"`
	// Problems are the requirements not met, each with its fix; any one
	// refuses the target.
	Problems []string `json:"problems,omitempty"`
}

// checkInfraNetwork checks a target's existing network before a cluster is
// created in it.
func checkInfraNetwork(ctx context.Context, host installHost, f infraFile, t infraTarget) (plan infraNetworkPlan) {
	plan.Uses = infraNetworkWords(t)
	c := &networkCheck{}
	switch t.Cloud {
	case "aws":
		checkEKSNetwork(ctx, c, f, t)
	case "gcp":
		checkGKENetwork(ctx, c, host, f, t)
	case "azure":
		checkAKSNetwork(ctx, c, f, t)
	}
	plan.Checked, plan.Notes, plan.Problems = c.checked, c.notes, c.problems
	return plan
}

// networkCheck collects one target's findings.
type networkCheck struct{ checked, notes, problems []string }

func (c *networkCheck) ok(format string, args ...any) {
	c.checked = append(c.checked, fmt.Sprintf(format, args...))
}
func (c *networkCheck) note(format string, args ...any) {
	c.notes = append(c.notes, fmt.Sprintf(format, args...))
}
func (c *networkCheck) fail(format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

// ---- AWS ----

// eksMinFreeAddresses is what EKS needs free in each cluster subnet: "at
// least six IP addresses", sixteen recommended.
// https://docs.aws.amazon.com/eks/latest/userguide/network-reqs.html#cluster-subnets
const eksMinFreeAddresses = 6

// eksRefusedZoneIDs are the Availability Zone IDs EKS does not place a
// cluster's network interfaces in (same page).
var eksRefusedZoneIDs = []string{"use1-az3", "usw1-az2", "cac1-az3"}

// eksEndpointServices are the VPC endpoints nodes need when their subnets
// have no route out: the private-cluster list without the ones only some
// clusters use (CloudWatch Logs, IRSA set up from inside the VPC, X-Ray,
// SSM). S3 must be a gateway endpoint.
// https://docs.aws.amazon.com/eks/latest/userguide/private-clusters.html#private-clusters-pod
var eksEndpointServices = []string{"ec2", "ecr.api", "ecr.dkr", "elasticloadbalancing", "sts", "eks-auth", "eks"}

type awsSubnet struct {
	SubnetID                string `json:"SubnetId"`
	VpcID                   string `json:"VpcId"`
	AvailabilityZone        string
	AvailabilityZoneID      string `json:"AvailabilityZoneId"`
	AvailableIPAddressCount int    `json:"AvailableIpAddressCount"`
	Tags                    []struct{ Key, Value string }
}

func (s awsSubnet) tag(key string) (string, bool) {
	for _, t := range s.Tags {
		if t.Key == key {
			return t.Value, true
		}
	}
	return "", false
}

func checkEKSNetwork(ctx context.Context, c *networkCheck, f infraFile, t infraTarget) {
	n := t.Network
	ec2 := func(args ...string) (string, error) {
		return toolRun(ctx, "aws", awsArgs(t, append(append([]string{"ec2"}, args...), "--output", "json")...)...)
	}
	where := " in " + t.Location + " of account " + t.Account

	raw, err := ec2("describe-vpcs", "--vpc-ids", n.VPC)
	if err != nil {
		if strings.Contains(err.Error(), "InvalidVpcID.NotFound") {
			c.fail("VPC %s does not exist%s. Check network.vpc and the target's location.", n.VPC, where)
			return
		}
		c.fail("Could not read VPC %s: %s", n.VPC, infraAWSProblem(err))
		return
	}
	var vpcs struct{ Vpcs []struct{ CidrBlock string } }
	if json.Unmarshal([]byte(raw), &vpcs) != nil || len(vpcs.Vpcs) != 1 {
		c.fail("aws returned an unreadable description of VPC %s.", n.VPC)
		return
	}

	// Nodes register only in a VPC with DNS resolution and DNS hostnames.
	// https://docs.aws.amazon.com/eks/latest/userguide/network-reqs.html#network-requirements-vpc
	for _, attr := range []struct{ name, key, flag string }{
		{"enableDnsSupport", "EnableDnsSupport", "--enable-dns-support"},
		{"enableDnsHostnames", "EnableDnsHostnames", "--enable-dns-hostnames"},
	} {
		raw, err := ec2("describe-vpc-attribute", "--vpc-id", n.VPC, "--attribute", attr.name)
		if err != nil {
			c.fail("Could not read %s of VPC %s: %s", attr.name, n.VPC, infraAWSProblem(err))
			return
		}
		var got map[string]struct{ Value bool }
		if json.Unmarshal([]byte(raw), &got) != nil {
			c.fail("aws returned an unreadable %s for VPC %s.", attr.name, n.VPC)
			return
		}
		if !got[attr.key].Value {
			c.fail("VPC %s has %s off, and EKS nodes cannot register without it. The VPC's owner turns it on: aws ec2 modify-vpc-attribute --vpc-id %s %s '{\"Value\":true}' --region %s",
				n.VPC, attr.name, n.VPC, attr.flag, t.Location)
		}
	}
	c.ok("VPC %s (%s) with DNS resolution and DNS hostnames", n.VPC, vpcs.Vpcs[0].CidrBlock)

	ids := append(slices.Clone(n.PrivateSubnets), n.PublicSubnets...)
	raw, err = ec2(append([]string{"describe-subnets", "--subnet-ids"}, ids...)...)
	if err != nil {
		if strings.Contains(err.Error(), "InvalidSubnetID.NotFound") {
			c.fail("A subnet the file names does not exist%s: %s", where, toolProblem(err))
			return
		}
		c.fail("Could not read the subnets: %s", infraAWSProblem(err))
		return
	}
	var described struct{ Subnets []awsSubnet }
	if json.Unmarshal([]byte(raw), &described) != nil {
		c.fail("aws returned an unreadable list of subnets.")
		return
	}
	byID := map[string]awsSubnet{}
	for _, s := range described.Subnets {
		byID[s.SubnetID] = s
	}
	for _, id := range ids {
		s, ok := byID[id]
		switch {
		case !ok:
			c.fail("aws did not describe subnet %s%s.", id, where)
		case s.VpcID != n.VPC:
			c.fail("Subnet %s is in VPC %s, not %s. Name subnets of network.vpc.", id, s.VpcID, n.VPC)
		}
	}
	if len(c.problems) > 0 {
		return
	}

	// Cluster subnets: two Availability Zones at least, room for the
	// cluster's network interfaces, and none in a zone EKS refuses.
	// https://docs.aws.amazon.com/eks/latest/userguide/network-reqs.html#cluster-subnets
	zones := map[string]bool{}
	least := -1
	for _, id := range n.PrivateSubnets {
		s := byID[id]
		zones[s.AvailabilityZone] = true
		if slices.Contains(eksRefusedZoneIDs, s.AvailabilityZoneID) {
			c.fail("Subnet %s is in Availability Zone %s (%s), where EKS does not place a cluster. Name a subnet in another zone.", id, s.AvailabilityZone, s.AvailabilityZoneID)
		}
		if s.AvailableIPAddressCount < eksMinFreeAddresses {
			c.fail("Subnet %s has %d free addresses, and EKS needs at least %d in each cluster subnet (16 recommended). Name a larger subnet.", id, s.AvailableIPAddressCount, eksMinFreeAddresses)
		}
		if least < 0 || s.AvailableIPAddressCount < least {
			least = s.AvailableIPAddressCount
		}
	}
	if len(zones) < 2 {
		c.fail("The private subnets are all in %s, and EKS needs subnets in at least two Availability Zones. Add a private subnet in another zone to network.privateSubnets.",
			strings.Join(slices.Sorted(maps.Keys(zones)), ", "))
	} else {
		c.ok("private subnets in %s, the smallest with %d free addresses", strings.Join(slices.Sorted(maps.Keys(zones)), ", "), least)
	}

	// Load balancers find their subnets by these tags, value 1 or empty.
	// https://docs.aws.amazon.com/eks/latest/userguide/network-reqs.html#node-subnet-reqs
	// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/deploy/subnet_discovery/#subnet-role-tag
	tagged := true
	for _, group := range []struct {
		ids          []string
		tag, purpose string
	}{
		{n.PrivateSubnets, "kubernetes.io/role/internal-elb", "internal load balancers"},
		{n.PublicSubnets, "kubernetes.io/role/elb", "internet-facing load balancers"},
	} {
		var untagged []string
		for _, id := range group.ids {
			if v, ok := byID[id].tag(group.tag); !ok || (v != "1" && v != "") {
				untagged = append(untagged, id)
			}
		}
		if len(untagged) > 0 {
			tagged = false
			c.fail("Subnets %s lack the tag %s=1, which %s find their subnets by. The VPC's owner adds it: aws ec2 create-tags --resources %s --tags Key=%s,Value=1 --region %s",
				strings.Join(untagged, ", "), group.tag, group.purpose, strings.Join(untagged, " "), group.tag, t.Location)
		}
	}
	if tagged {
		c.ok("load balancer tags on every subnet")
	}
	if len(n.PublicSubnets) == 0 {
		c.note("No public subnets: an internet-facing load balancer, which runtime.ingress puts in front of the cluster, has nowhere to go.")
	}

	checkEKSEgress(ctx, c, ec2, f, t)
}

// checkEKSEgress checks that nodes in the private subnets reach what they
// need: a route to a NAT device (or another way out that is not an internet
// gateway), or the VPC endpoints.
// https://docs.aws.amazon.com/eks/latest/userguide/network-reqs.html#node-subnet-reqs
// https://docs.aws.amazon.com/eks/latest/userguide/managed-node-groups.html#managed-node-group-concepts
func checkEKSEgress(ctx context.Context, c *networkCheck, ec2 func(...string) (string, error), f infraFile, t infraTarget) {
	if checkPrivateEgress(c, ec2, t, eksEndpointServices, "EKS nodes") && (f.Runtime.OpenSandbox || f.Runtime.Ingress != nil) {
		c.note("Without a route out, nodes reach only AWS: the images of OpenSandbox and the ingress controller come from public registries, so mirror them into ECR first.")
	}
}

// checkPrivateEgress checks that what runs in the private subnets (who)
// reaches what it needs: a route to a NAT device (or another way out that
// is not an internet gateway), or the VPC endpoints of services (S3 among
// them, as a gateway). It says whether the subnets have no route out and
// rely on the endpoints.
func checkPrivateEgress(c *networkCheck, ec2 func(...string) (string, error), t infraTarget, services []string, who string) (endpointsOnly bool) {
	n := t.Network
	raw, err := ec2("describe-route-tables", "--filters", "Name=vpc-id,Values="+n.VPC)
	if err != nil {
		c.fail("Could not read the route tables of %s: %s", n.VPC, infraAWSProblem(err))
		return false
	}
	var tables struct {
		RouteTables []struct {
			RouteTableID string `json:"RouteTableId"`
			Associations []struct {
				Main     bool
				SubnetID string `json:"SubnetId"`
			}
			Routes []struct {
				DestinationCidrBlock string
				GatewayID            string `json:"GatewayId"`
				NatGatewayID         string `json:"NatGatewayId"`
				TransitGatewayID     string `json:"TransitGatewayId"`
				NetworkInterfaceID   string `json:"NetworkInterfaceId"`
				InstanceID           string `json:"InstanceId"`
				CoreNetworkArn       string
				State                string
			}
		}
	}
	if json.Unmarshal([]byte(raw), &tables) != nil {
		c.fail("aws returned unreadable route tables for %s.", n.VPC)
		return false
	}
	tableOf := map[string]int{}
	main := -1
	for i, rt := range tables.RouteTables {
		for _, a := range rt.Associations {
			if a.Main {
				main = i
			}
			if a.SubnetID != "" {
				tableOf[a.SubnetID] = i
			}
		}
	}
	var closed, public []string
	ways := map[string]bool{}
	tableIDs := map[string]bool{}
	for _, id := range n.PrivateSubnets {
		i, ok := tableOf[id]
		if !ok {
			i = main
		}
		if i < 0 {
			closed = append(closed, id)
			continue
		}
		rt := tables.RouteTables[i]
		tableIDs[rt.RouteTableID] = true
		way := ""
		for _, r := range rt.Routes {
			if r.DestinationCidrBlock != "0.0.0.0/0" || r.State == "blackhole" {
				continue
			}
			switch {
			case strings.HasPrefix(r.GatewayID, "igw-"):
				way = "igw"
			case r.NatGatewayID != "":
				way = "NAT gateway " + r.NatGatewayID
			case r.TransitGatewayID != "":
				way = "transit gateway " + r.TransitGatewayID
			case r.NetworkInterfaceID != "" || r.InstanceID != "":
				way = "a NAT instance or firewall (" + r.NetworkInterfaceID + r.InstanceID + ")"
			case r.CoreNetworkArn != "":
				way = "Cloud WAN core network"
			case strings.HasPrefix(r.GatewayID, "vgw-"):
				way = "virtual private gateway " + r.GatewayID
			}
		}
		switch way {
		case "":
			closed = append(closed, id)
		case "igw":
			public = append(public, id)
		default:
			ways[way] = true
		}
	}
	if len(public) > 0 {
		// A node there would need a public address of its own.
		c.fail("Subnets %s route to an internet gateway, so they are public, not private. List them under network.publicSubnets, and name private subnets (with a NAT route) under privateSubnets.",
			strings.Join(public, ", "))
		return false
	}
	if len(closed) == 0 {
		c.ok("a route out through %s", strings.Join(slices.Sorted(maps.Keys(ways)), ", "))
		return false
	}

	// No way out: the VPC must have the endpoints nodes use instead.
	raw, err = ec2("describe-vpc-endpoints", "--filters", "Name=vpc-id,Values="+n.VPC)
	if err != nil {
		c.fail("Subnets %s have no route out, and the VPC's endpoints could not be read: %s", strings.Join(closed, ", "), infraAWSProblem(err))
		return false
	}
	var endpoints struct {
		VpcEndpoints []struct {
			ServiceName       string
			VpcEndpointType   string
			State             string
			PrivateDNSEnabled bool     `json:"PrivateDnsEnabled"`
			RouteTableIDs     []string `json:"RouteTableIds"`
		}
	}
	if json.Unmarshal([]byte(raw), &endpoints) != nil {
		c.fail("aws returned an unreadable list of VPC endpoints for %s.", n.VPC)
		return false
	}
	prefix := "com.amazonaws." + t.Location + "."
	have := map[string]bool{}
	for _, e := range endpoints.VpcEndpoints {
		if !strings.EqualFold(e.State, "available") {
			continue
		}
		service := strings.TrimPrefix(e.ServiceName, prefix)
		switch {
		case service == "s3" && e.VpcEndpointType == "Gateway":
			reaches := true
			for id := range tableIDs {
				reaches = reaches && slices.Contains(e.RouteTableIDs, id)
			}
			have["s3"] = have["s3"] || reaches
		case e.VpcEndpointType == "Interface" && e.PrivateDNSEnabled:
			have[service] = true
		}
	}
	var missing []string
	for _, service := range append([]string{"s3"}, services...) {
		if !have[service] {
			missing = append(missing, prefix+service)
		}
	}
	if len(missing) > 0 {
		c.fail("Subnets %s have no route to the internet (no NAT gateway, transit gateway or NAT instance), and the VPC lacks endpoints %s need without one: %s. The VPC's owner adds a NAT route to those subnets' route tables, or creates the endpoints (interface endpoints with private DNS; S3 as a gateway endpoint on those route tables).",
			strings.Join(closed, ", "), who, strings.Join(missing, ", "))
		return false
	}
	c.ok("no route out, and the VPC endpoints %s need", who)
	return true
}

// ---- Google Cloud ----

// gkeNodePrefix is the Pod range each node takes at GKE's default of 110
// Pods per node, a /24: a /21 holds eight nodes.
// https://docs.cloud.google.com/kubernetes-engine/docs/how-to/flexible-pod-cidr#cidr_ranges_for_clusters
const gkeNodePrefix = 24

// gkeRegionalZones is how many zones a regional cluster's nodes are in by
// default. https://docs.cloud.google.com/kubernetes-engine/docs/concepts/regional-clusters
const gkeRegionalZones = 3

func checkGKENetwork(ctx context.Context, c *networkCheck, host installHost, f infraFile, t infraTarget) {
	n := t.Network
	project := gkeHostProject(t.Account, n)
	region := infraRegion(t)
	gcloud := func(args ...string) (string, error) {
		return toolRun(ctx, "gcloud", append(args, "--account="+host.Identity)...)
	}
	raw, err := gcloud("compute", "networks", "subnets", "describe", n.Subnetwork, "--region="+region, "--project="+project, "--format=json")
	if err != nil {
		if infraNotFound(err) {
			c.fail("Subnetwork %s does not exist in region %s of project %s. GKE puts a cluster's nodes in a subnetwork of the cluster's own region; check network.subnetwork, network.hostProject and the target's location.",
				n.Subnetwork, region, project)
			return
		}
		c.fail("Could not read subnetwork %s in project %s: %s. Ask the network's owner for roles/compute.networkViewer on %s, so diff can check it.",
			n.Subnetwork, project, toolProblem(err), project)
		return
	}
	var subnet struct {
		Network               string
		IPCidrRange           string `json:"ipCidrRange"`
		PrivateIPGoogleAccess bool   `json:"privateIpGoogleAccess"`
		SecondaryIPRanges     []struct {
			RangeName   string `json:"rangeName"`
			IPCidrRange string `json:"ipCidrRange"`
		} `json:"secondaryIpRanges"`
	}
	if json.Unmarshal([]byte(raw), &subnet) != nil {
		c.fail("gcloud returned an unreadable description of subnetwork %s.", n.Subnetwork)
		return
	}
	if !strings.HasSuffix(subnet.Network, "/projects/"+project+"/global/networks/"+n.Network) {
		c.fail("Subnetwork %s belongs to network %s, not %s. Check network.network.", n.Subnetwork, subnet.Network[strings.LastIndex(subnet.Network, "/")+1:], n.Network)
		return
	}
	c.ok("subnetwork %s (%s) of network %s in %s", n.Subnetwork, subnet.IPCidrRange, n.Network, region)

	ranges := map[string]netip.Prefix{}
	var names []string
	for _, r := range subnet.SecondaryIPRanges {
		if p, err := netip.ParsePrefix(r.IPCidrRange); err == nil {
			ranges[r.RangeName] = p
			names = append(names, r.RangeName)
		}
	}
	have := "it has none"
	if len(names) > 0 {
		have = "it has " + strings.Join(names, ", ")
	}
	addRange := func(name, size string) string {
		return fmt.Sprintf("gcloud compute networks subnets update %s --region=%s --project=%s --add-secondary-ranges=%s=CIDR (a %s or larger, unused in the network)",
			n.Subnetwork, region, project, name, size)
	}

	// The Pod range holds a /24 per node: every node the file asks for, in
	// each of a regional cluster's zones, and one more for a surge upgrade.
	zones := 1
	if !infraZone.MatchString(t.Location) {
		zones = gkeRegionalZones
	}
	nodes := f.Cluster.Nodes.Count*zones + 1
	if pods, ok := ranges[n.PodRange]; !ok {
		c.fail("Subnetwork %s has no secondary range %s for Pods (%s). The network's owner adds it: %s", n.Subnetwork, n.PodRange, have, addRange(n.PodRange, "/21"))
	} else if room := gkeNodesIn(pods); room < nodes {
		c.fail("Secondary range %s (%s) holds Pods for %d nodes at 110 Pods each, and the cluster needs %d: %d per zone in %d zone(s), and one for a surge upgrade. Name a range of /%d or larger.",
			n.PodRange, pods, room, nodes, f.Cluster.Nodes.Count, zones, gkePrefixFor(nodes))
	} else {
		c.ok("Pod range %s (%s), room for %d nodes", n.PodRange, pods, room)
	}

	// The Service range: /28 at the smallest, /16 at the largest.
	// https://docs.cloud.google.com/kubernetes-engine/docs/concepts/alias-ips#cluster_sizing_secondary_range_svcs
	switch services, ok := ranges[n.ServiceRange]; {
	case !ok:
		c.fail("Subnetwork %s has no secondary range %s for Services (%s). The network's owner adds it: %s", n.Subnetwork, n.ServiceRange, have, addRange(n.ServiceRange, "/28"))
	case services.Bits() > 28:
		c.fail("Secondary range %s (%s) is smaller than the /28 GKE takes for Services. Name a range from /28 to /16.", n.ServiceRange, services)
	case services.Bits() < 16:
		c.fail("Secondary range %s (%s) is larger than the /16 GKE takes for Services. Name a range from /28 to /16.", n.ServiceRange, services)
	default:
		c.ok("Service range %s (%s)", n.ServiceRange, services)
		c.note("A Service range serves one cluster: if another cluster uses %s, creation fails.", n.ServiceRange)
	}

	// Nodes without an external address reach Google's APIs only with
	// Private Google Access. GKE would turn it on at creation, except in a
	// Shared VPC; it is checked instead, so nothing changes the subnetwork.
	// https://docs.cloud.google.com/vpc/docs/private-google-access
	// https://docs.cloud.google.com/kubernetes-engine/docs/how-to/latest/network-isolation#cluster-networking
	if !subnet.PrivateIPGoogleAccess {
		c.fail("Subnetwork %s has Private Google Access off, which nodes without an external address need to reach Google's APIs. The network's owner turns it on: gcloud compute networks subnets update %s --region=%s --project=%s --enable-private-ip-google-access",
			n.Subnetwork, n.Subnetwork, region, project)
	} else {
		c.ok("Private Google Access on")
	}

	if project != t.Account {
		checkGKESharedVPC(c, gcloud, t, project, region)
	}
}

// gkeNodesIn is how many nodes a Pod range holds at 110 Pods per node.
func gkeNodesIn(p netip.Prefix) int {
	if p.Bits() > gkeNodePrefix {
		return 0
	}
	return 1 << (gkeNodePrefix - p.Bits())
}

// gkePrefixFor is the smallest Pod range that holds nodes.
func gkePrefixFor(nodes int) int {
	prefix := gkeNodePrefix
	for 1<<(gkeNodePrefix-prefix) < nodes {
		prefix--
	}
	return prefix
}

// checkGKESharedVPC checks what a cluster in a service project needs from a
// Shared VPC host project.
// https://docs.cloud.google.com/kubernetes-engine/docs/how-to/cluster-shared-vpc
func checkGKESharedVPC(c *networkCheck, gcloud func(...string) (string, error), t infraTarget, host, region string) {
	n := t.Network
	raw, err := gcloud("compute", "shared-vpc", "get-host-project", t.Account, "--format=value(name)")
	switch {
	case err != nil:
		c.note("Could not read whether %s is attached to host project %s (%s).", t.Account, host, toolProblem(err))
	case strings.TrimSpace(raw) != host:
		c.fail("Project %s is not attached to Shared VPC host project %s. Its Shared VPC Admin attaches it: gcloud compute shared-vpc associated-projects add %s --host-project=%s",
			t.Account, host, t.Account, host)
		return
	default:
		c.ok("%s attached to Shared VPC host project %s", t.Account, host)
	}
	// The GKE API must be on in the host project too (#enable_the_api_in_your_projects).
	raw, err = gcloud("services", "list", "--enabled", "--project="+host, "--filter=config.name=container.googleapis.com", "--format=value(config.name)")
	switch {
	case err != nil:
		c.note("Could not read whether the Kubernetes Engine API is on in host project %s (%s).", host, toolProblem(err))
	case !strings.Contains(raw, "container.googleapis.com"):
		c.fail("The Kubernetes Engine API is off in host project %s, and a Shared VPC cluster needs it on in both projects. Its owner turns it on: gcloud services enable container.googleapis.com --project=%s", host, host)
	}

	raw, err = gcloud("projects", "describe", t.Account, "--format=value(projectNumber)")
	number := strings.TrimSpace(raw)
	if err != nil || number == "" || strings.Trim(number, "0123456789") != "" {
		c.note("Could not read the project number of %s, so the host project's roles were not checked.", t.Account)
		return
	}
	gke := "serviceAccount:service-" + number + "@container-engine-robot.iam.gserviceaccount.com"
	apis := "serviceAccount:" + number + "@cloudservices.gserviceaccount.com"

	projectRoles, err := gcloudPolicy(gcloud("projects", "get-iam-policy", host, "--format=json"))
	if err != nil {
		c.note("Could not read the IAM policy of host project %s (%s). Creation fails unless %s has roles/container.hostServiceAgentUser on it, and it and %s have roles/compute.networkUser on subnetwork %s.",
			host, toolProblem(err), strings.TrimPrefix(gke, "serviceAccount:"), strings.TrimPrefix(apis, "serviceAccount:"), n.Subnetwork)
		return
	}
	subnetRoles, err := gcloudPolicy(gcloud("compute", "networks", "subnets", "get-iam-policy", n.Subnetwork, "--region="+region, "--project="+host, "--format=json"))
	if err != nil {
		subnetRoles = map[string][]string{}
	}
	firstAPI := " If the Kubernetes Engine API is not on in " + t.Account + " yet, turn it on first (gcloud services enable container.googleapis.com --project=" + t.Account + "): that creates the GKE service agent."
	granted := true
	if !slices.Contains(projectRoles["roles/container.hostServiceAgentUser"], gke) {
		granted = false
		c.fail("GKE's service agent of %s lacks roles/container.hostServiceAgentUser on host project %s. Its admin grants it: gcloud projects add-iam-policy-binding %s --member=%s --role=roles/container.hostServiceAgentUser.%s",
			t.Account, host, host, gke, firstAPI)
	}
	for _, member := range []string{gke, apis} {
		if slices.Contains(projectRoles["roles/compute.networkUser"], member) || slices.Contains(subnetRoles["roles/compute.networkUser"], member) {
			continue
		}
		granted = false
		c.fail("%s lacks roles/compute.networkUser on subnetwork %s of host project %s. Its admin grants it: gcloud compute networks subnets add-iam-policy-binding %s --region=%s --project=%s --member=%s --role=roles/compute.networkUser.%s",
			strings.TrimPrefix(member, "serviceAccount:"), n.Subnetwork, host, n.Subnetwork, region, host, member, firstAPI)
	}
	if granted {
		c.ok("the GKE and Google APIs service agents of %s have the roles they need in %s", t.Account, host)
	}
	// Without it GKE cannot add the cluster's firewall rules; its events
	// name the rules to add instead (#manage_firewall_resources).
	if !slices.Contains(projectRoles["roles/compute.securityAdmin"], gke) {
		c.note("GKE's service agent cannot manage firewall rules in %s (no roles/compute.securityAdmin there): the cluster's events name the rules the network's owner adds.", host)
	}
}

// gcloudPolicy reads an IAM policy as role → members.
func gcloudPolicy(raw string, err error) (map[string][]string, error) {
	if err != nil {
		return nil, err
	}
	var policy struct {
		Bindings []struct {
			Role    string
			Members []string
		}
	}
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		return nil, fmt.Errorf("unreadable policy")
	}
	out := map[string][]string{}
	for _, b := range policy.Bindings {
		out[b.Role] = append(out[b.Role], b.Members...)
	}
	return out, nil
}

// ---- Azure ----

// azureReservedAddresses are the addresses Azure keeps in every subnet.
// https://learn.microsoft.com/azure/virtual-network/virtual-networks-faq#are-there-any-restrictions-on-using-ip-addresses-within-these-subnets
const azureReservedAddresses = 5

// azureFreeRanges are ranges suggested for a cluster's overlay when its own
// overlaps the network: RFC 6598 first, which AKS's docs name beside RFC
// 1918. https://learn.microsoft.com/azure/aks/concepts-network-azure-cni-overlay#pods
var azureFreeRanges = []string{"100.64.0.0/16", "100.65.0.0/16", "100.66.0.0/16", "100.67.0.0/16", "192.168.0.0/16", "10.244.0.0/16", "10.0.0.0/16"}

func checkAKSNetwork(ctx context.Context, c *networkCheck, f infraFile, t infraTarget) {
	n := t.Network
	group := aksNetworkGroup(t.ResourceGroup, n)
	raw, err := toolRun(ctx, "az", "network", "vnet", "show", "--resource-group", group, "--name", n.VirtualNetwork, "--subscription", t.Account, "--output", "json", "--only-show-errors")
	if err != nil {
		if infraNotFound(err) {
			c.fail("Virtual network %s does not exist in resource group %s of subscription %s. Check network.virtualNetwork and network.resourceGroup.", n.VirtualNetwork, group, t.Account)
			return
		}
		c.fail("Could not read virtual network %s: %s. Ask the network's owner for the Reader role on it, so diff can check it.", n.VirtualNetwork, toolProblem(err))
		return
	}
	type subnet struct {
		Name             string
		AddressPrefix    string
		AddressPrefixes  []string
		Delegations      []struct{ ServiceName string }
		IPConfigurations []struct{ ID string } `json:"ipConfigurations"`
	}
	var vnet struct {
		Location     string
		AddressSpace struct{ AddressPrefixes []string }
		Subnets      []subnet
		Peerings     []struct {
			Name               string
			RemoteAddressSpace struct{ AddressPrefixes []string }
		} `json:"virtualNetworkPeerings"`
	}
	if json.Unmarshal([]byte(raw), &vnet) != nil {
		c.fail("az returned an unreadable description of virtual network %s.", n.VirtualNetwork)
		return
	}
	// The network must be in the cluster's region and subscription.
	// https://learn.microsoft.com/azure/aks/concepts-network-legacy-cni#deployment-parameters
	if !strings.EqualFold(strings.ReplaceAll(vnet.Location, " ", ""), t.Location) {
		c.fail("Virtual network %s is in %s, and the cluster goes in %s: AKS needs both in one region. Name a network in %s, or change the target's location.", n.VirtualNetwork, vnet.Location, t.Location, t.Location)
		return
	}
	c.ok("virtual network %s (%s) in %s", n.VirtualNetwork, strings.Join(vnet.AddressSpace.AddressPrefixes, ", "), vnet.Location)

	find := func(name string) (subnet, bool) {
		i := slices.IndexFunc(vnet.Subnets, func(s subnet) bool { return strings.EqualFold(s.Name, name) })
		if i < 0 {
			return subnet{}, false
		}
		return vnet.Subnets[i], true
	}
	var names []string
	for _, s := range vnet.Subnets {
		names = append(names, s.Name)
	}
	for _, role := range []struct{ field, name, what string }{
		{"nodeSubnet", n.NodeSubnet, "AKS cannot put nodes in a delegated subnet"},
		{"endpointSubnet", n.EndpointSubnet, "a delegated subnet cannot hold private endpoints"},
	} {
		s, ok := find(role.name)
		if !ok {
			c.fail("Virtual network %s has no subnet %s (it has %s). Check network.%s.", n.VirtualNetwork, role.name, strings.Join(names, ", "), role.field)
			continue
		}
		// https://learn.microsoft.com/azure/aks/concepts-network-cni-overview#aks-cni-networking-prerequisites
		// https://learn.microsoft.com/azure/virtual-network/subnet-delegation-overview#effect-of-subnet-delegation-on-your-subnet
		if len(s.Delegations) > 0 {
			c.fail("Subnet %s is delegated to %s, and %s. Name another subnet, or its owner removes the delegation.", role.name, s.Delegations[0].ServiceName, role.what)
		}
	}
	if n.MySQLSubnet != "" {
		s, ok := find(n.MySQLSubnet)
		var delegated []string
		for _, d := range s.Delegations {
			delegated = append(delegated, d.ServiceName)
		}
		checkMySQLSubnet(c, t, aksNetworkGroup(t.ResourceGroup, n), ok, delegated, func(field, name string) {
			c.fail("Virtual network %s has no subnet %s (it has %s). Check network.%s.", n.VirtualNetwork, name, strings.Join(names, ", "), field)
		})
	}
	if n.ContainerAppsSubnet != "" {
		// A stack of the target may run on Container Apps beside the
		// cluster, in an environment Differently puts in this subnet.
		s, ok := find(n.ContainerAppsSubnet)
		var delegated []string
		for _, d := range s.Delegations {
			delegated = append(delegated, d.ServiceName)
		}
		checkContainerAppsSubnet(c, t, ok, cmp.Or(s.AddressPrefix, firstOf(s.AddressPrefixes)), delegated, len(s.IPConfigurations), func(field, name string) {
			c.fail("Virtual network %s has no subnet %s (it has %s). Check network.%s.", n.VirtualNetwork, name, strings.Join(names, ", "), field)
		})
	}
	if len(c.problems) > 0 {
		return
	}
	if strings.EqualFold(n.NodeSubnet, n.EndpointSubnet) {
		c.ok("subnet %s for nodes and private endpoints, not delegated", n.NodeSubnet)
	} else {
		c.ok("subnets %s and %s, neither delegated", n.NodeSubnet, n.EndpointSubnet)
	}
	nodes, _ := find(n.NodeSubnet)

	// With overlay networking the subnet holds one address per node, less
	// the five Azure keeps. A machine-type change moves the nodes through a
	// temporary pool of the same size, so it needs room for twice the nodes
	// (an upgrade's surge node fits in that).
	// https://learn.microsoft.com/azure/aks/concepts-network-azure-cni-overlay#cluster-nodes
	prefix := cmp.Or(nodes.AddressPrefix, firstOf(nodes.AddressPrefixes))
	p, err := netip.ParsePrefix(prefix)
	if err != nil || !p.Addr().Is4() {
		c.fail("Subnet %s has no IPv4 range az could report (%q).", n.NodeSubnet, prefix)
		return
	}
	free := 1<<(32-p.Bits()) - azureReservedAddresses - len(nodes.IPConfigurations)
	need := 2 * f.Cluster.Nodes.Count
	if free < need {
		c.fail("Subnet %s (%s) has %d free addresses, and the cluster needs %d: one per node, and as many again while a machine-type change moves the nodes through a temporary pool. Name a larger subnet.",
			n.NodeSubnet, p, free, need)
	} else {
		c.ok("node subnet %s (%s), %d addresses free", n.NodeSubnet, p, free)
	}

	// The overlay ranges must not overlap the network or what it is peered
	// with: an address in both could not be told apart.
	// https://learn.microsoft.com/azure/aks/concepts-network-azure-cni-overlay#pods
	var taken []netip.Prefix
	var where []string
	for _, s := range vnet.AddressSpace.AddressPrefixes {
		if q, err := netip.ParsePrefix(s); err == nil {
			taken, where = append(taken, q), append(where, "virtual network "+n.VirtualNetwork)
		}
	}
	for _, peer := range vnet.Peerings {
		for _, s := range peer.RemoteAddressSpace.AddressPrefixes {
			if q, err := netip.ParsePrefix(s); err == nil {
				taken, where = append(taken, q), append(where, "peering "+peer.Name)
			}
		}
	}
	pods, services, _ := manifest.AzureOverlay(n)
	overlapping := func(r netip.Prefix) (string, bool) {
		for i, q := range taken {
			if r.Overlaps(q) {
				return fmt.Sprintf("%s (%s)", q, where[i]), true
			}
		}
		return "", false
	}
	clear := true
	for _, r := range []struct{ field, value, other string }{{"podCIDR", pods, services}, {"serviceCIDR", services, pods}} {
		q := netip.MustParsePrefix(r.value)
		hit, overlaps := overlapping(q)
		if !overlaps {
			continue
		}
		clear = false
		suggest := ""
		for _, s := range azureFreeRanges {
			candidate := netip.MustParsePrefix(s)
			if _, busy := overlapping(candidate); !busy && !candidate.Overlaps(netip.MustParsePrefix(r.other)) {
				suggest = ", such as " + s
				break
			}
		}
		c.fail("The cluster's %s %s overlaps %s. Set network.%s to a range outside the network and anything peered with it%s.", r.field, q, hit, r.field, suggest)
	}
	if clear {
		c.ok("overlay ranges %s (Pods) and %s (Services) apart from the network and its peerings", pods, services)
	}
	c.note("The cluster links a private DNS zone named %s to %s; a network already linked to a zone of that name (a hub's, say) refuses the link.", infraAKSMySQLZone, n.VirtualNetwork)
}

func firstOf(s []string) string {
	if len(s) > 0 {
		return s[0]
	}
	return ""
}

// ---- What diff reads back from a cluster that exists ----

// infraObservedNetwork is the network a cluster is in, as its cloud reports
// it: AWS's VPC and subnets, GKE's network and subnetwork paths and range
// names, AKS's node subnets and overlay ranges.
type infraObservedNetwork struct {
	ID                     string
	Subnets                []string
	PodRange, ServiceRange string
}

// infraNetworkDrift compares the network a cluster is in with the one the
// file names. A cluster cannot move networks in place, so apply never
// changes this: the rendered files would replace the cluster.
func infraNetworkDrift(t infraTarget, o infraObservedNetwork) []string {
	n := t.Network
	if n == nil {
		return nil
	}
	var drift []string
	differs := func(what, want, have string, fold bool) {
		same := want == have || (fold && strings.EqualFold(want, have))
		if !same {
			drift = append(drift, fmt.Sprintf("network: the file says %s %s, the cluster has %s", what, want, orNone(have)))
		}
	}
	switch t.Cloud {
	case "aws":
		differs("VPC", n.VPC, o.ID, false)
		differs("subnets", strings.Join(slices.Sorted(slices.Values(n.PrivateSubnets)), ", "), strings.Join(slices.Sorted(slices.Values(o.Subnets)), ", "), false)
	case "gcp":
		network, subnetwork := gkeNetworkPaths(t.Account, t.Location, n)
		differs("network", network, gcpPath(o.ID), false)
		differs("subnetwork", subnetwork, gcpPath(firstOf(o.Subnets)), false)
		differs("Pod range", n.PodRange, o.PodRange, false)
		differs("Service range", n.ServiceRange, o.ServiceRange, false)
	case "azure":
		_, nodes, _ := aksNetworkIDs(t.Account, t.ResourceGroup, n)
		have := slices.Compact(slices.Sorted(slices.Values(o.Subnets)))
		if len(have) != 1 {
			differs("node subnet", nodes, strings.Join(have, ", "), true)
		} else {
			differs("node subnet", nodes, have[0], true)
		}
		pods, services, _ := manifest.AzureOverlay(n)
		differs("podCIDR", pods, o.PodRange, false)
		differs("serviceCIDR", services, o.ServiceRange, false)
	}
	return drift
}

// gcpPath trims a Compute Engine URL to its projects/... path.
func gcpPath(s string) string {
	if i := strings.Index(s, "projects/"); i > 0 {
		return s[i:]
	}
	return s
}

func orNone(s string) string {
	if s == "" {
		return "none reported"
	}
	return s
}
