package manifest

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Network is an existing network a target's cluster, or the stacks its
// cloud's container service runs, join instead of the one `differently
// cloud apply` creates for it. Each cloud reads its own fields, in its own
// words; the others are refused. Differently never changes or deletes this
// network: it puts the cluster and its nodes, or the container service's
// tasks, apps or egress, and their own security groups, firewall rules or
// load balancers in it, and checks it through the cloud's CLI before
// anything is created (docs/guides/infrastructure-file.md#an-existing-network).
// Some fields only a cluster uses (ClusterFields): they are required with a
// cluster and refused without one.
type Network struct {
	// VPC is an AWS VPC's ID (vpc-...).
	VPC string `json:"vpc,omitempty"`
	// PrivateSubnets are the subnets the nodes and the cluster's network
	// interfaces go in, in at least two Availability Zones, tagged
	// kubernetes.io/role/internal-elb.
	PrivateSubnets []string `json:"privateSubnets,omitempty"`
	// PublicSubnets are where an internet-facing load balancer goes, tagged
	// kubernetes.io/role/elb. Optional for a cluster nobody reaches from
	// the internet.
	PublicSubnets []string `json:"publicSubnets,omitempty"`

	// HostProject is the Shared VPC host project that holds the network on
	// Google Cloud; default: the target's own project.
	HostProject string `json:"hostProject,omitempty"`
	// Network is a Google Cloud VPC network's name.
	Network string `json:"network,omitempty"`
	// Subnetwork is the subnetwork the nodes go in, in the target's region.
	Subnetwork string `json:"subnetwork,omitempty"`
	// PodRange and ServiceRange name the subnetwork's secondary ranges that
	// Pods and Services take their addresses from.
	PodRange     string `json:"podRange,omitempty"`
	ServiceRange string `json:"serviceRange,omitempty"`

	// ResourceGroup holds the Azure virtual network; default: the target's
	// resource group.
	ResourceGroup string `json:"resourceGroup,omitempty"`
	// VirtualNetwork is an Azure virtual network's name.
	VirtualNetwork string `json:"virtualNetwork,omitempty"`
	// NodeSubnet is the subnet the nodes go in; EndpointSubnet is where a
	// stack's managed database or cache gets its private endpoint. They may
	// be the same subnet.
	NodeSubnet     string `json:"nodeSubnet,omitempty"`
	EndpointSubnet string `json:"endpointSubnet,omitempty"`
	// PodCIDR and ServiceCIDR are the cluster's overlay ranges, which must
	// not overlap the virtual network; default: AzurePodCIDR and
	// AzureServiceCIDR.
	PodCIDR     string `json:"podCIDR,omitempty"`
	ServiceCIDR string `json:"serviceCIDR,omitempty"`
	// ContainerAppsSubnet is the subnet a Container Apps environment
	// Differently creates goes in: at least a /27, delegated to
	// Microsoft.App/environments. A target without a cluster needs it,
	// unless it names an existing environment (Existing).
	ContainerAppsSubnet string `json:"containerAppsSubnet,omitempty"`
	// MySQLSubnet is the subnet a stack's managed Azure Database for MySQL
	// goes in instead of a private endpoint: delegated to
	// Microsoft.DBforMySQL/flexibleServers. Without it the server gets a
	// private endpoint in EndpointSubnet, with a cluster or without one.
	MySQLSubnet string `json:"mysqlSubnet,omitempty"`
}

// Placement is what a target's network holds, as far as it is known.
type Placement int

const (
	// EitherWay: only the file has been read, and whether the target has a
	// cluster is not known yet. The fields every network needs are
	// required; the ones only a cluster uses are checked for their form.
	EitherWay Placement = iota
	// WithCluster: the target has, or gets, a Kubernetes cluster.
	WithCluster
	// WithoutCluster: the target has no cluster; the cloud's container
	// service runs its stacks.
	WithoutCluster
)

// ClusterFields are each cloud's network fields that only a cluster uses.
var ClusterFields = map[string][]string{
	"gcp":   {"podRange", "serviceRange"},
	"azure": {"nodeSubnet", "podCIDR", "serviceCIDR"},
}

// The overlay ranges an AKS cluster gets when the file names none: AKS's own
// defaults, which a generated network (10.224.0.0/12) never overlaps.
const (
	AzurePodCIDR     = "10.244.0.0/16"
	AzureServiceCIDR = "10.0.0.0/16"
)

// Problem is one thing wrong with a field, named by its path from the
// resource ("network.vpc").
type Problem struct {
	Field   string
	Message string
}

func (p Problem) String() string { return p.Field + ": " + p.Message }

var (
	awsVPCID    = regexp.MustCompile(`^vpc-[0-9a-f]{8}([0-9a-f]{9})?$`)
	awsSubnetID = regexp.MustCompile(`^subnet-[0-9a-f]{8}([0-9a-f]{9})?$`)
	// A Compute Engine resource name (RFC 1035), the rule networks,
	// subnetworks and secondary ranges share.
	gcpName = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)
	// A Google Cloud project ID.
	gcpProject = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	// Azure's rules: a resource group 1–90 characters, a virtual network
	// 2–64, a subnet 1–80, of letters, digits, underscores, periods and
	// hyphens, starting with a letter or digit and not ending with a period.
	azureGroup   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.()-]{0,88}[A-Za-z0-9_()-]$|^[A-Za-z0-9]$`)
	azureNetwork = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}[A-Za-z0-9_]$`)
	azureSubnet  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]{0,78}[A-Za-z0-9_])?$`)
)

// networkFields are each cloud's fields, for refusing another cloud's.
var networkFields = map[string][]string{
	"aws":   {"vpc", "privateSubnets", "publicSubnets"},
	"gcp":   {"hostProject", "network", "subnetwork", "podRange", "serviceRange"},
	"azure": {"resourceGroup", "virtualNetwork", "nodeSubnet", "endpointSubnet", "podCIDR", "serviceCIDR", "containerAppsSubnet", "mysqlSubnet"},
}

var cloudNames = map[string]string{"aws": "AWS", "gcp": "Google Cloud", "azure": "Azure"}

// set lists the fields n gives, by their names in the file.
func (n *Network) set() []string {
	var out []string
	add := func(name string, given bool) {
		if given {
			out = append(out, name)
		}
	}
	add("vpc", n.VPC != "")
	add("privateSubnets", len(n.PrivateSubnets) > 0)
	add("publicSubnets", len(n.PublicSubnets) > 0)
	add("hostProject", n.HostProject != "")
	add("network", n.Network != "")
	add("subnetwork", n.Subnetwork != "")
	add("podRange", n.PodRange != "")
	add("serviceRange", n.ServiceRange != "")
	add("resourceGroup", n.ResourceGroup != "")
	add("virtualNetwork", n.VirtualNetwork != "")
	add("nodeSubnet", n.NodeSubnet != "")
	add("endpointSubnet", n.EndpointSubnet != "")
	add("podCIDR", n.PodCIDR != "")
	add("serviceCIDR", n.ServiceCIDR != "")
	add("containerAppsSubnet", n.ContainerAppsSubnet != "")
	add("mysqlSubnet", n.MySQLSubnet != "")
	return out
}

// NetworkProblems is what is wrong with a target's network, known from the
// file alone and from where the target runs its stacks (Placement). What
// only the cloud knows (that the subnets exist, their tags, ranges and
// routes) is checked by `differently cloud diff` and `apply` through the
// cloud's CLI. A nil network is the generated one.
func NetworkProblems(cloud string, n *Network, p Placement) []Problem {
	if n == nil {
		return nil
	}
	var bad []Problem
	add := func(field, format string, args ...any) {
		bad = append(bad, Problem{"network." + field, fmt.Sprintf(format, args...)})
	}
	own, known := networkFields[cloud]
	if !known {
		return nil // the target's cloud is refused on its own
	}
	for _, field := range n.set() {
		if slices.Contains(own, field) {
			continue
		}
		for other, fields := range networkFields {
			if slices.Contains(fields, field) {
				add(field, "is for %s targets; a %s target's network takes %s", cloudNames[other], cloudNames[cloud], strings.Join(own, ", "))
			}
		}
	}
	required := func(field, value, what string) bool {
		if value == "" {
			add(field, "is required: %s", what)
			return false
		}
		return true
	}
	// A field only a cluster uses is required with one, refused without
	// one, and checked for its form when that is not known yet.
	clusterField := func(field, value, what string) bool {
		switch {
		case value == "" && p == WithCluster:
			add(field, "is required with a cluster: %s", what)
			return false
		case value != "" && p == WithoutCluster:
			add(field, "is for a cluster, and this target has none: its stacks run on %s's container service. Remove it", cloudNames[cloud])
			return false
		}
		return value != ""
	}
	switch cloud {
	case "aws":
		if required("vpc", n.VPC, "the ID of the VPC the cluster joins, such as vpc-0123456789abcdef0") && !awsVPCID.MatchString(n.VPC) {
			add("vpc", "%q is not a VPC ID such as vpc-0123456789abcdef0", n.VPC)
		}
		if len(n.PrivateSubnets) < 2 {
			add("privateSubnets", "name at least two subnets of the VPC, in two Availability Zones: EKS places the cluster's network interfaces in two zones")
		}
		seen := map[string]string{}
		for _, list := range []struct {
			kind string
			ids  []string
		}{{"privateSubnets", n.PrivateSubnets}, {"publicSubnets", n.PublicSubnets}} {
			kind := list.kind
			for _, id := range list.ids {
				if !awsSubnetID.MatchString(id) {
					add(kind, "%q is not a subnet ID such as subnet-0123456789abcdef0", id)
					continue
				}
				if other, twice := seen[id]; twice {
					add(kind, "%s is also listed in %s; a subnet is private or public, and listed once", id, other)
				}
				seen[id] = kind
			}
		}
	case "gcp":
		if n.HostProject != "" && !gcpProject.MatchString(n.HostProject) {
			add("hostProject", "%q is not a Google Cloud project ID", n.HostProject)
		}
		for _, f := range []struct {
			field, value, what string
			cluster            bool
		}{
			{"network", n.Network, "the name of the VPC network the cluster or the stacks join", false},
			{"subnetwork", n.Subnetwork, "the subnetwork the nodes, or Cloud Run's outbound traffic, go in, in the target's region", false},
			{"podRange", n.PodRange, "the name of the subnetwork's secondary range for Pods", true},
			{"serviceRange", n.ServiceRange, "the name of the subnetwork's secondary range for Services", true},
		} {
			given := false
			if f.cluster {
				given = clusterField(f.field, f.value, f.what)
			} else {
				given = required(f.field, f.value, f.what)
			}
			if given && !gcpName.MatchString(f.value) {
				add(f.field, "%q is not a Compute Engine name: lowercase letters, digits and hyphens, starting with a letter, at most 63", f.value)
			}
		}
		if n.PodRange != "" && n.PodRange == n.ServiceRange {
			add("serviceRange", "Pods and Services each need a secondary range of their own")
		}
	case "azure":
		if n.ResourceGroup != "" && !azureGroup.MatchString(n.ResourceGroup) {
			add("resourceGroup", "%q is not a resource group name", n.ResourceGroup)
		}
		if required("virtualNetwork", n.VirtualNetwork, "the name of the virtual network the cluster or the stacks join") && !azureNetwork.MatchString(n.VirtualNetwork) {
			add("virtualNetwork", "%q is not a virtual network name: 2–64 letters, digits, underscores, periods or hyphens", n.VirtualNetwork)
		}
		subnetName := func(field, value string) {
			if !azureSubnet.MatchString(value) {
				add(field, "%q is not a subnet name: 1–80 letters, digits, underscores, periods or hyphens", value)
			}
		}
		if clusterField("nodeSubnet", n.NodeSubnet, "the subnet of the virtual network the nodes go in") {
			subnetName("nodeSubnet", n.NodeSubnet)
		}
		endpoints := "the subnet where a stack's managed database or cache gets its private endpoint"
		if p != WithoutCluster {
			endpoints += " (it may be nodeSubnet)"
		}
		if required("endpointSubnet", n.EndpointSubnet, endpoints) {
			subnetName("endpointSubnet", n.EndpointSubnet)
		}
		if n.ContainerAppsSubnet != "" {
			subnetName("containerAppsSubnet", n.ContainerAppsSubnet)
			// A delegated subnet holds nothing else.
			// https://learn.microsoft.com/azure/virtual-network/subnet-delegation-overview#effect-of-subnet-delegation-on-your-subnet
			for _, other := range []struct{ field, value string }{{"nodeSubnet", n.NodeSubnet}, {"endpointSubnet", n.EndpointSubnet}} {
				if strings.EqualFold(other.value, n.ContainerAppsSubnet) {
					add("containerAppsSubnet", "is also %s: it is delegated to Container Apps, and a delegated subnet holds nothing else. Name a subnet of its own", other.field)
				}
			}
		}
		if n.MySQLSubnet != "" {
			subnetName("mysqlSubnet", n.MySQLSubnet)
			for _, other := range []struct{ field, value string }{{"nodeSubnet", n.NodeSubnet}, {"endpointSubnet", n.EndpointSubnet}, {"containerAppsSubnet", n.ContainerAppsSubnet}} {
				if strings.EqualFold(other.value, n.MySQLSubnet) {
					add("mysqlSubnet", "is also %s: it is delegated to Azure Database for MySQL, and a delegated subnet holds nothing else. Name a subnet of its own", other.field)
				}
			}
		}
		if p == WithoutCluster && (n.PodCIDR != "" || n.ServiceCIDR != "") {
			// The overlay ranges are a cluster's.
			if n.PodCIDR != "" {
				clusterField("podCIDR", n.PodCIDR, "")
			}
			if n.ServiceCIDR != "" {
				clusterField("serviceCIDR", n.ServiceCIDR, "")
			}
			break
		}
		pods, podsOK := overlayRange(add, "podCIDR", n.PodCIDR, AzurePodCIDR)
		services, servicesOK := overlayRange(add, "serviceCIDR", n.ServiceCIDR, AzureServiceCIDR)
		if podsOK && servicesOK && pods.Overlaps(services) {
			add("serviceCIDR", "%s overlaps podCIDR %s; Pods and Services need ranges apart", services, pods)
		}
		// AKS refuses these in a pod, service or virtual network range:
		// https://learn.microsoft.com/azure/aks/concepts-network-cni-overview#aks-cni-networking-prerequisites
		for _, r := range []struct {
			field string
			p     netip.Prefix
			ok    bool
		}{{"podCIDR", pods, podsOK}, {"serviceCIDR", services, servicesOK}} {
			for _, reserved := range azureReservedRanges {
				if r.ok && r.p.Overlaps(reserved) {
					add(r.field, "%s overlaps %s, which AKS reserves; choose another range", r.p, reserved)
				}
			}
		}
		// "Must be smaller than /12", and the DNS service's address, the
		// tenth, must fall inside it:
		// https://learn.microsoft.com/azure/aks/concepts-network-azure-cni-overlay#kubernetes-service-address-range
		switch {
		case !servicesOK:
		case services.Bits() <= 12:
			add("serviceCIDR", "%s is too large: AKS takes a service range smaller than a /12", services)
		case services.Bits() > 28:
			add("serviceCIDR", "%s is too small to hold the DNS service's address, the range's tenth; use a /28 or larger", services)
		}
	}
	return bad
}

// azureReservedRanges are the ranges AKS refuses for Pods and Services.
var azureReservedRanges = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.30.0.0/16"),
	netip.MustParsePrefix("172.31.0.0/16"),
	netip.MustParsePrefix("192.0.2.0/24"),
}

// overlayRange reads one of an AKS cluster's overlay ranges, or its default.
func overlayRange(add func(string, string, ...any), field, value, fallback string) (netip.Prefix, bool) {
	if value == "" {
		value = fallback
	}
	p, err := netip.ParsePrefix(value)
	switch {
	case err != nil || !p.Addr().Is4():
		add(field, "%q is not an IPv4 range such as %s", value, fallback)
		return p, false
	case p != p.Masked():
		add(field, "%s is not where a range starts; write %s", value, p.Masked())
		return p, false
	}
	return p, true
}

// AzureOverlay is the cluster's pod range, service range and the DNS
// service's address (the service range's tenth address, as AKS's own
// default 10.0.0.10 is) for an Azure target's network, defaults included.
// It assumes NetworkProblems found nothing.
func AzureOverlay(n *Network) (pods, services, dns string) {
	pods, services = AzurePodCIDR, AzureServiceCIDR
	if n != nil && n.PodCIDR != "" {
		pods = n.PodCIDR
	}
	if n != nil && n.ServiceCIDR != "" {
		services = n.ServiceCIDR
	}
	p, err := netip.ParsePrefix(services)
	if err != nil {
		return pods, services, ""
	}
	a := p.Addr().As4()
	a[3] += 10
	return pods, services, netip.AddrFrom4(a).String()
}
