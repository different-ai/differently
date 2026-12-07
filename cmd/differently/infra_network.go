package main

import (
	"strings"

	"github.com/different-ai/differently/internal/manifest"
)

// A target may name an existing network (manifest.Network): a VPC and its
// subnets on AWS, a network and subnetwork with named secondary ranges on
// Google Cloud (possibly a Shared VPC host project's), a virtual network
// and its subnets on Azure (possibly in another resource group). The
// rendered files and the --add-only create commands then place the cluster
// in it instead of creating one, and refer to the network only by its IDs:
// nothing in them can change or delete it. Before a cluster is created
// there, diff and apply check the network through the cloud's CLI
// (infra_network_check.go) and refuse with the fix, which is the network's
// owner's to make.

// infraRegion is a target's region: its location without a zone's suffix.
func infraRegion(t infraTarget) string { return infraZone.ReplaceAllString(t.Location, "") }

// gkeHostProject is the project that holds a Google Cloud target's network:
// a Shared VPC host project, or the target's own.
func gkeHostProject(account string, n *manifest.Network) string {
	if n != nil && n.HostProject != "" {
		return n.HostProject
	}
	return account
}

// gkeNetworkPaths are the network and subnetwork as GKE and Terraform take
// them from another project: projects/HOST/global/networks/NAME and
// projects/HOST/regions/REGION/subnetworks/NAME.
func gkeNetworkPaths(account, location string, n *manifest.Network) (network, subnetwork string) {
	host := gkeHostProject(account, n)
	region := infraZone.ReplaceAllString(location, "")
	return "projects/" + host + "/global/networks/" + n.Network, "projects/" + host + "/regions/" + region + "/subnetworks/" + n.Subnetwork
}

// aksNetworkGroup is the resource group that holds an Azure target's
// virtual network.
func aksNetworkGroup(group string, n *manifest.Network) string {
	if n != nil && n.ResourceGroup != "" {
		return n.ResourceGroup
	}
	return group
}

// aksNetworkIDs are the resource IDs of an Azure target's virtual network
// and its two subnets.
func aksNetworkIDs(subscription, group string, n *manifest.Network) (network, nodes, endpoints string) {
	network = "/subscriptions/" + subscription + "/resourceGroups/" + aksNetworkGroup(group, n) +
		"/providers/Microsoft.Network/virtualNetworks/" + n.VirtualNetwork
	return network, network + "/subnets/" + n.NodeSubnet, network + "/subnets/" + n.EndpointSubnet
}

// containerAppsNetworkIDs are the resource IDs of an Azure target's virtual
// network, its subnet for private endpoints, and the subnet delegated to
// Container Apps ("" when the target names an existing environment
// instead).
func containerAppsNetworkIDs(subscription, group string, n *manifest.Network) (network, endpoints, apps string) {
	network, _, endpoints = aksNetworkIDs(subscription, group, n)
	if n.ContainerAppsSubnet != "" {
		apps = network + "/subnets/" + n.ContainerAppsSubnet
	}
	return network, endpoints, apps
}

// mysqlSubnetID is the resource ID of an Azure target's subnet for managed
// MySQL, "" when it names none.
func mysqlSubnetID(subscription, group string, n *manifest.Network) string {
	if n == nil || n.MySQLSubnet == "" {
		return ""
	}
	network, _, _ := aksNetworkIDs(subscription, group, n)
	return network + "/subnets/" + n.MySQLSubnet
}

// infraNetworkWords names a target's network the way its cloud does, for
// diff's output.
func infraNetworkWords(t infraTarget) string {
	n := t.Network
	if n == nil {
		return "its own network, created with the cluster"
	}
	if t.clusterless {
		return serviceNetworkWords(t)
	}
	switch t.Cloud {
	case "aws":
		words := "VPC " + n.VPC + ", private subnets " + strings.Join(n.PrivateSubnets, ", ")
		if len(n.PublicSubnets) > 0 {
			words += ", public subnets " + strings.Join(n.PublicSubnets, ", ")
		}
		return words
	case "gcp":
		words := "network " + n.Network + ", subnetwork " + n.Subnetwork + " (Pods: " + n.PodRange + ", Services: " + n.ServiceRange + ")"
		if n.HostProject != "" && n.HostProject != t.Account {
			words += " of Shared VPC host project " + n.HostProject
		}
		return words
	case "azure":
		pods, services, _ := manifest.AzureOverlay(n)
		return "virtual network " + n.VirtualNetwork + " in resource group " + aksNetworkGroup(t.ResourceGroup, n) +
			", node subnet " + n.NodeSubnet + ", endpoint subnet " + n.EndpointSubnet + " (overlay Pods " + pods + ", Services " + services + ")"
	}
	return ""
}

// serviceNetworkWords names the network of a target without a cluster: the
// fields only a cluster uses are not there.
func serviceNetworkWords(t infraTarget) string {
	n := t.Network
	switch t.Cloud {
	case "aws":
		words := "VPC " + n.VPC + ", private subnets " + strings.Join(n.PrivateSubnets, ", ")
		if len(n.PublicSubnets) > 0 {
			words += ", public subnets " + strings.Join(n.PublicSubnets, ", ")
		}
		return words
	case "gcp":
		words := "network " + n.Network + ", subnetwork " + n.Subnetwork + " for Cloud Run's outbound traffic"
		if n.HostProject != "" && n.HostProject != t.Account {
			words += " of Shared VPC host project " + n.HostProject
		}
		return words
	case "azure":
		words := "virtual network " + n.VirtualNetwork + " in resource group " + aksNetworkGroup(t.ResourceGroup, n) + ", endpoint subnet " + n.EndpointSubnet
		if n.ContainerAppsSubnet != "" {
			words += ", Container Apps subnet " + n.ContainerAppsSubnet
		}
		if n.MySQLSubnet != "" {
			words += ", MySQL subnet " + n.MySQLSubnet
		}
		return words
	}
	return ""
}
