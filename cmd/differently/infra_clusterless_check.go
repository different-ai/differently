package main

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// A target without a cluster gets its state bucket and a network from the
// rendered files, and no cluster: its stacks run on the cloud's container
// service. When it names a network of the customer's, or pieces of theirs
// the stacks join (manifest.Existing), diff reads them back with read-only
// CLI calls before anything is created and refuses with the fix, which is
// their owner's to make: Differently never changes them, only adds to them.
//
// Each check cites the page it follows, read on 2026-12-07.

// planClusterlessTarget is the plan of a target that gets no cluster.
func planClusterlessTarget(ctx context.Context, host installHost, f infraFile, t infraTarget, p infraTargetPlan, why string) infraTargetPlan {
	p.Status, p.Gets, p.Why, p.Context, p.clusterless = "none", "network", why, "", true
	service := platform.Service(t.Cloud)
	// Rules 2 and 3 of docs/stacks/platforms.md, the only ones a target
	// without a cluster can still meet: rule 3 holds a stack on a cluster
	// for its runsOn, for what only a cluster keeps (onlyOnACluster), and
	// for a chart that cannot run on the container service.
	p.ClusterWhen = "A cluster is made only once a stack on target " + t.Name + " says runsOn: cluster, asks for egress, or has a chart that cannot run on " +
		service.Title() + ", or the file turns on runtime.opensandbox; then run diff again."
	t.clusterless = true
	if problems := t.networkProblems(manifest.WithoutCluster); len(problems) > 0 {
		lines := make([]string, len(problems))
		for i, problem := range problems {
			lines[i] = problem.String()
		}
		p.Problem = "The target's fields do not fit a target without a cluster: " + strings.Join(lines, "; ")
		return p
	}
	if t.Network == nil {
		p.Network = &infraNetworkPlan{Uses: "its own network, created without a cluster, for " + service.Title() + " and the stacks' needs"}
	} else {
		network := checkServiceNetwork(ctx, host, t)
		p.Network = &network
		if len(network.Problems) > 0 {
			p.Problem = "The network is not ready for " + service.Title() + " (above), so nothing is created in it. Its owner makes the changes listed; then run diff again."
			return p
		}
	}
	if t.Existing != nil {
		existing := checkExistingPieces(ctx, f, t)
		p.Existing = &existing
		if len(existing.Problems) > 0 {
			p.Problem = "An existing piece the target names is not ready (above), so nothing is added to it. Its owner makes the changes listed; then run diff again."
			return p
		}
	}
	if f.Runtime.Ingress != nil {
		p.Network.Notes = append(p.Network.Notes, "runtime.ingress goes into a cluster, and this target has none: "+service.Title()+" gives the stacks' public addresses its own load balancer or ingress.")
	}
	// Only the rendered files create a network; diff and apply without
	// --add-only clear this and plan them.
	p.Problem, p.filesOnly = "A target without a cluster gets its network and state bucket from the rendered files, which --add-only does not deploy: run diff or apply without --add-only.", true
	return p
}

// checkServiceNetwork checks a target's existing network for the cloud's
// container service.
func checkServiceNetwork(ctx context.Context, host installHost, t infraTarget) infraNetworkPlan {
	plan := infraNetworkPlan{Uses: infraNetworkWords(t)}
	c := &networkCheck{}
	switch t.Cloud {
	case "aws":
		checkECSNetwork(ctx, c, t)
	case "gcp":
		checkCloudRunNetwork(ctx, c, host, t)
	case "azure":
		checkContainerAppsNetwork(ctx, c, t)
	}
	plan.Checked, plan.Notes, plan.Problems = c.checked, c.notes, c.problems
	return plan
}

// ---- AWS: ECS on Fargate ----

// ecsEndpointServices are the VPC endpoints Fargate tasks need when their
// subnets have no route out: ECR's two (images), Secrets Manager (the
// stacks' secrets), CloudWatch Logs (the awslogs driver), with S3 as a
// gateway for ECR's image layers.
// https://docs.aws.amazon.com/AmazonECR/latest/userguide/vpc-endpoints.html#ecr-setting-up-vpc-create
// https://docs.aws.amazon.com/AmazonECS/latest/developerguide/vpc-endpoints.html
var ecsEndpointServices = []string{"ecr.api", "ecr.dkr", "secretsmanager", "logs"}

// ecsFewAddresses is where diff notes that a subnet is small: each Fargate
// task takes an address of its own in it.
// https://docs.aws.amazon.com/AmazonECS/latest/developerguide/fargate-task-networking.html
const ecsFewAddresses = 16

func checkECSNetwork(ctx context.Context, c *networkCheck, t infraTarget) {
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
	// Interface endpoints' private names, and Service Connect, resolve only
	// with the VPC's DNS resolution on.
	// https://docs.aws.amazon.com/vpc/latest/privatelink/privatelink-access-aws-services.html#interface-endpoint-private-dns
	raw, err = ec2("describe-vpc-attribute", "--vpc-id", n.VPC, "--attribute", "enableDnsSupport")
	var dns map[string]struct{ Value bool }
	switch {
	case err != nil:
		c.fail("Could not read enableDnsSupport of VPC %s: %s", n.VPC, infraAWSProblem(err))
		return
	case json.Unmarshal([]byte(raw), &dns) != nil:
		c.fail("aws returned an unreadable enableDnsSupport for VPC %s.", n.VPC)
		return
	case !dns["EnableDnsSupport"].Value:
		c.fail("VPC %s has DNS resolution off, and the tasks find each other and AWS's endpoints by name. The VPC's owner turns it on: aws ec2 modify-vpc-attribute --vpc-id %s --enable-dns-support '{\"Value\":true}' --region %s", n.VPC, n.VPC, t.Location)
	default:
		c.ok("VPC %s (%s) with DNS resolution", n.VPC, vpcs.Vpcs[0].CidrBlock)
	}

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
		switch s, ok := byID[id]; {
		case !ok:
			c.fail("aws did not describe subnet %s%s.", id, where)
		case s.VpcID != n.VPC:
			c.fail("Subnet %s is in VPC %s, not %s. Name subnets of network.vpc.", id, s.VpcID, n.VPC)
		}
	}
	if len(c.problems) > 0 {
		return
	}
	// Two zones, so a service keeps running when one fails, and so the
	// stacks' managed databases have the two zones they need.
	zones := map[string]bool{}
	least := -1
	for _, id := range n.PrivateSubnets {
		s := byID[id]
		zones[s.AvailabilityZone] = true
		if least < 0 || s.AvailableIPAddressCount < least {
			least = s.AvailableIPAddressCount
		}
		if s.AvailableIPAddressCount < ecsFewAddresses {
			c.note("Subnet %s has %d free addresses, and each Fargate task takes one.", id, s.AvailableIPAddressCount)
		}
	}
	if len(zones) < 2 {
		c.fail("The private subnets are all in %s, and the tasks and the stacks' databases need subnets in at least two Availability Zones. Add a private subnet in another zone to network.privateSubnets.",
			strings.Join(slices.Sorted(maps.Keys(zones)), ", "))
	} else {
		c.ok("private subnets in %s, the smallest with %d free addresses", strings.Join(slices.Sorted(maps.Keys(zones)), ", "), least)
	}
	if len(n.PublicSubnets) == 0 && (t.Existing == nil || t.Existing.Listener == "") {
		c.note("No public subnets and no existing.listener: an internet-facing load balancer for the stacks' public addresses has nowhere to go.")
	}
	if checkPrivateEgress(c, ec2, t, ecsEndpointServices, "ECS tasks") {
		c.note("Without a route out, tasks reach only AWS: images on another registry, such as ghcr.io, must be mirrored into ECR first.")
	}
}

// ---- Google Cloud: Cloud Run ----

// cloudRunSmallestSubnet is the smallest range Direct VPC egress takes.
// https://docs.cloud.google.com/run/docs/configuring/vpc-direct-vpc#direct-vpc-ip-allocation
const cloudRunSmallestSubnet = 26

func checkCloudRunNetwork(ctx context.Context, c *networkCheck, host installHost, t infraTarget) {
	n := t.Network
	project := gkeHostProject(t.Account, n)
	region := infraRegion(t)
	gcloud := func(args ...string) (string, error) {
		return toolRun(ctx, "gcloud", append(args, "--account="+host.Identity)...)
	}
	raw, err := gcloud("compute", "networks", "subnets", "describe", n.Subnetwork, "--region="+region, "--project="+project, "--format=json")
	if err != nil {
		if infraNotFound(err) {
			c.fail("Subnetwork %s does not exist in region %s of project %s. Cloud Run sends a service's traffic into a subnetwork of the service's own region; check network.subnetwork, network.hostProject and the target's location.",
				n.Subnetwork, region, project)
			return
		}
		c.fail("Could not read subnetwork %s in project %s: %s. Ask the network's owner for roles/compute.networkViewer on %s, so diff can check it.", n.Subnetwork, project, toolProblem(err), project)
		return
	}
	var subnet struct {
		Network     string
		IPCidrRange string `json:"ipCidrRange"`
	}
	if json.Unmarshal([]byte(raw), &subnet) != nil {
		c.fail("gcloud returned an unreadable description of subnetwork %s.", n.Subnetwork)
		return
	}
	if !strings.HasSuffix(subnet.Network, "/projects/"+project+"/global/networks/"+n.Network) {
		c.fail("Subnetwork %s belongs to network %s, not %s. Check network.network.", n.Subnetwork, subnet.Network[strings.LastIndex(subnet.Network, "/")+1:], n.Network)
		return
	}
	// "your subnet's IPv4 address range must be /26 or larger"
	switch p, err := netip.ParsePrefix(subnet.IPCidrRange); {
	case err != nil || !p.Addr().Is4():
		c.fail("Subnetwork %s has no IPv4 range gcloud could report (%q), and Direct VPC egress takes one.", n.Subnetwork, subnet.IPCidrRange)
	case p.Bits() > cloudRunSmallestSubnet:
		c.fail("Subnetwork %s (%s) is smaller than the /%d Cloud Run's Direct VPC egress needs: it takes addresses in blocks, about twice four per instance. Name a /%d or larger subnetwork.",
			n.Subnetwork, p, cloudRunSmallestSubnet, cloudRunSmallestSubnet)
	default:
		c.ok("subnetwork %s (%s) of network %s in %s, for Direct VPC egress", n.Subnetwork, p, n.Network, region)
	}
	if project != t.Account {
		checkCloudRunSharedVPC(c, gcloud, t, project, region)
	}
}

// checkCloudRunSharedVPC checks what Cloud Run in a service project needs
// from a Shared VPC host project: its service agent may use the subnet.
// https://docs.cloud.google.com/run/docs/configuring/shared-vpc-direct-vpc
func checkCloudRunSharedVPC(c *networkCheck, gcloud func(...string) (string, error), t infraTarget, host, region string) {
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
	raw, err = gcloud("projects", "describe", t.Account, "--format=value(projectNumber)")
	number := strings.TrimSpace(raw)
	if err != nil || number == "" || strings.Trim(number, "0123456789") != "" {
		c.note("Could not read the project number of %s, so the host project's roles were not checked.", t.Account)
		return
	}
	agent := "serviceAccount:service-" + number + "@serverless-robot-prod.iam.gserviceaccount.com"
	projectRoles, err := gcloudPolicy(gcloud("projects", "get-iam-policy", host, "--format=json"))
	if err != nil {
		c.note("Could not read the IAM policy of host project %s (%s). Cloud Run's service agent %s needs roles/compute.networkUser on it or on subnetwork %s.",
			host, toolProblem(err), strings.TrimPrefix(agent, "serviceAccount:"), n.Subnetwork)
		return
	}
	subnetRoles, err := gcloudPolicy(gcloud("compute", "networks", "subnets", "get-iam-policy", n.Subnetwork, "--region="+region, "--project="+host, "--format=json"))
	if err != nil {
		subnetRoles = map[string][]string{}
	}
	if slices.Contains(projectRoles["roles/compute.networkUser"], agent) || slices.Contains(subnetRoles["roles/compute.networkUser"], agent) {
		c.ok("Cloud Run's service agent of %s may use subnetwork %s", t.Account, n.Subnetwork)
		return
	}
	c.fail("Cloud Run's service agent of %s lacks roles/compute.networkUser on subnetwork %s of host project %s. Its admin grants it: gcloud compute networks subnets add-iam-policy-binding %s --region=%s --project=%s --member=%s --role=roles/compute.networkUser. If the Cloud Run API is not on in %s yet, turn it on first (gcloud services enable run.googleapis.com --project=%s): that creates the service agent.",
		t.Account, n.Subnetwork, host, n.Subnetwork, region, host, agent, t.Account, t.Account)
}

// ---- Azure: Container Apps ----

// containerAppsSmallestSubnet is the smallest subnet an environment with
// workload profiles takes.
// https://learn.microsoft.com/azure/container-apps/custom-virtual-networks#subnet
const containerAppsSmallestSubnet = 27

// containerAppsDelegation is the service a Container Apps environment's
// subnet is delegated to.
const containerAppsDelegation = "Microsoft.App/environments"

func checkContainerAppsNetwork(ctx context.Context, c *networkCheck, t infraTarget) {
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
	}
	if json.Unmarshal([]byte(raw), &vnet) != nil {
		c.fail("az returned an unreadable description of virtual network %s.", n.VirtualNetwork)
		return
	}
	// A Container Apps environment and its virtual network are in one
	// region. https://learn.microsoft.com/azure/container-apps/custom-virtual-networks
	if !strings.EqualFold(strings.ReplaceAll(vnet.Location, " ", ""), t.Location) {
		c.fail("Virtual network %s is in %s, and the stacks run in %s: Container Apps needs both in one region. Name a network in %s, or change the target's location.", n.VirtualNetwork, vnet.Location, t.Location, t.Location)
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
	missing := func(field, name string) {
		c.fail("Virtual network %s has no subnet %s (it has %s). Check network.%s.", n.VirtualNetwork, name, strings.Join(names, ", "), field)
	}
	// https://learn.microsoft.com/azure/virtual-network/subnet-delegation-overview#effect-of-subnet-delegation-on-your-subnet
	if s, ok := find(n.EndpointSubnet); !ok {
		missing("endpointSubnet", n.EndpointSubnet)
	} else if len(s.Delegations) > 0 {
		c.fail("Subnet %s is delegated to %s, and a delegated subnet cannot hold private endpoints. Name another subnet, or its owner removes the delegation.", n.EndpointSubnet, s.Delegations[0].ServiceName)
	} else {
		c.ok("subnet %s for private endpoints, not delegated", n.EndpointSubnet)
	}
	if n.MySQLSubnet != "" {
		s, ok := find(n.MySQLSubnet)
		var delegated []string
		for _, d := range s.Delegations {
			delegated = append(delegated, d.ServiceName)
		}
		checkMySQLSubnet(c, t, group, ok, delegated, missing)
	}
	if n.ContainerAppsSubnet == "" {
		return // an existing environment has its own (checkExistingPieces)
	}
	s, ok := find(n.ContainerAppsSubnet)
	var delegated []string
	for _, d := range s.Delegations {
		delegated = append(delegated, d.ServiceName)
	}
	checkContainerAppsSubnet(c, t, ok, cmp.Or(s.AddressPrefix, firstOf(s.AddressPrefixes)), delegated, len(s.IPConfigurations), missing)
	c.note("The stacks' network links a private DNS zone named %s to %s; a network already linked to a zone of that name (a hub's, say) refuses the link.", infraAKSMySQLZone, n.VirtualNetwork)
}

// checkContainerAppsSubnet checks the subnet an existing network gives a
// Container Apps environment Differently creates: that it is there, large
// enough, and delegated to Container Apps alone. A target with a cluster
// that names one is checked the same way as a target without.
func checkContainerAppsSubnet(c *networkCheck, t infraTarget, found bool, prefix string, delegated []string, used int, missing func(field, name string)) {
	n := t.Network
	if !found {
		missing("containerAppsSubnet", n.ContainerAppsSubnet)
		return
	}
	p, err := netip.ParsePrefix(prefix)
	switch {
	case err != nil || !p.Addr().Is4():
		c.fail("Subnet %s has no IPv4 range az could report (%q).", n.ContainerAppsSubnet, prefix)
	case p.Bits() > containerAppsSmallestSubnet:
		c.fail("Subnet %s (%s) is smaller than the /%d a Container Apps environment with workload profiles needs. Name a /%d or larger subnet.", n.ContainerAppsSubnet, p, containerAppsSmallestSubnet, containerAppsSmallestSubnet)
	case !slices.Equal(delegated, []string{containerAppsDelegation}):
		have := "is not delegated"
		if len(delegated) > 0 {
			have = "is delegated to " + strings.Join(delegated, ", ")
		}
		c.fail("Subnet %s %s, and a Container Apps environment needs its subnet delegated to %s alone. Its owner delegates it: az network vnet subnet update --resource-group %s --vnet-name %s --name %s --delegations %s --subscription %s",
			n.ContainerAppsSubnet, have, containerAppsDelegation, aksNetworkGroup(t.ResourceGroup, n), n.VirtualNetwork, n.ContainerAppsSubnet, containerAppsDelegation, t.Account)
	default:
		c.ok("subnet %s (%s) delegated to %s", n.ContainerAppsSubnet, p, containerAppsDelegation)
		if used > 0 {
			c.note("Subnet %s already has %d addresses in use: if another environment is in it, a new one cannot be.", n.ContainerAppsSubnet, used)
		}
	}
}

// ---- Existing pieces ----

// checkExistingPieces reads back the pieces a target names, read-only.
func checkExistingPieces(ctx context.Context, f infraFile, t infraTarget) infraNetworkPlan {
	e := t.Existing
	var uses []string
	if e.ECSCluster != "" {
		uses = append(uses, "ECS cluster "+e.ECSCluster)
	}
	if e.Listener != "" {
		uses = append(uses, "listener "+e.Listener+" (rule priorities "+e.ListenerPriorities+")")
	}
	if e.ContainerAppsEnvironment != "" {
		uses = append(uses, "Container Apps environment "+e.ContainerAppsEnvironment)
	}
	plan := infraNetworkPlan{Uses: strings.Join(uses, ", ") + "; Differently adds to them and never changes them"}
	c := &networkCheck{}
	if e.ECSCluster != "" {
		checkExistingECSCluster(ctx, c, t)
	}
	if e.Listener != "" {
		checkExistingListener(ctx, c, f, t)
	}
	if e.ContainerAppsEnvironment != "" {
		checkExistingEnvironment(ctx, c, t)
	}
	plan.Checked, plan.Notes, plan.Problems = c.checked, c.notes, c.problems
	return plan
}

// https://docs.aws.amazon.com/AmazonECS/latest/APIReference/API_DescribeClusters.html
func checkExistingECSCluster(ctx context.Context, c *networkCheck, t infraTarget) {
	name := t.Existing.ECSCluster
	raw, err := toolRun(ctx, "aws", awsArgs(t, "ecs", "describe-clusters", "--clusters", name, "--output", "json")...)
	if err != nil {
		c.fail("Could not read ECS cluster %s: %s", name, infraAWSProblem(err))
		return
	}
	var described struct {
		Clusters []struct {
			ClusterName       string
			Status            string
			CapacityProviders []string
		}
		Failures []struct{ Reason string }
	}
	if json.Unmarshal([]byte(raw), &described) != nil {
		c.fail("aws returned an unreadable description of ECS cluster %s.", name)
		return
	}
	if len(described.Clusters) != 1 {
		c.fail("There is no ECS cluster %s in %s of account %s. Check existing.ecsCluster and the target's location.", name, t.Location, t.Account)
		return
	}
	cluster := described.Clusters[0]
	if cluster.Status != "ACTIVE" {
		c.fail("ECS cluster %s is %s, not ACTIVE, so no task can start in it.", name, describeState(cluster.Status))
		return
	}
	c.ok("ECS cluster %s, active", name)
	if len(cluster.CapacityProviders) > 0 && !slices.Contains(cluster.CapacityProviders, "FARGATE") {
		c.note("ECS cluster %s has the capacity providers %s and not FARGATE: tasks start with the Fargate launch type instead.", name, strings.Join(cluster.CapacityProviders, ", "))
	}
}

// https://docs.aws.amazon.com/elasticloadbalancing/latest/application/load-balancer-listeners.html
// https://docs.aws.amazon.com/elasticloadbalancing/latest/application/listener-update-rules.html
func checkExistingListener(ctx context.Context, c *networkCheck, f infraFile, t infraTarget) {
	e := t.Existing
	elb := func(args ...string) (string, error) {
		return toolRun(ctx, "aws", awsArgs(t, append(append([]string{"elbv2"}, args...), "--output", "json")...)...)
	}
	raw, err := elb("describe-listeners", "--listener-arns", e.Listener)
	if err != nil {
		if strings.Contains(err.Error(), "ListenerNotFound") {
			c.fail("Listener %s does not exist. Check existing.listener.", e.Listener)
			return
		}
		c.fail("Could not read listener %s: %s", e.Listener, infraAWSProblem(err))
		return
	}
	var listeners struct {
		Listeners []struct {
			Protocol        string
			Port            int
			LoadBalancerArn string
		}
	}
	if json.Unmarshal([]byte(raw), &listeners) != nil || len(listeners.Listeners) != 1 {
		c.fail("aws returned an unreadable description of listener %s.", e.Listener)
		return
	}
	l := listeners.Listeners[0]
	if l.Protocol != "HTTPS" {
		c.fail("Listener %s takes %s on port %d, and the stacks' public addresses are served over HTTPS only. Name an HTTPS listener of the load balancer.", e.Listener, l.Protocol, l.Port)
		return
	}
	raw, err = elb("describe-load-balancers", "--load-balancer-arns", l.LoadBalancerArn)
	if err != nil {
		c.fail("Could not read load balancer %s: %s", l.LoadBalancerArn, infraAWSProblem(err))
		return
	}
	var lbs struct {
		LoadBalancers []struct {
			LoadBalancerName, Type, Scheme string
			VpcID                          string `json:"VpcId"`
			State                          struct{ Code string }
		}
	}
	if json.Unmarshal([]byte(raw), &lbs) != nil || len(lbs.LoadBalancers) != 1 {
		c.fail("aws returned an unreadable description of load balancer %s.", l.LoadBalancerArn)
		return
	}
	lb := lbs.LoadBalancers[0]
	switch {
	case lb.Type != "application":
		c.fail("Load balancer %s is a %s load balancer, and the stacks' addresses are rules on an Application Load Balancer.", lb.LoadBalancerName, lb.Type)
		return
	case lb.VpcID != t.Network.VPC:
		c.fail("Load balancer %s is in VPC %s, and the target's network is %s: its targets, the stacks' tasks, must be in its VPC. Name the load balancer's VPC under network.", lb.LoadBalancerName, lb.VpcID, t.Network.VPC)
		return
	case lb.State.Code != "active":
		c.fail("Load balancer %s is %s, not active.", lb.LoadBalancerName, describeState(lb.State.Code))
		return
	}
	c.ok("HTTPS listener on port %d of load balancer %s (%s) in %s", l.Port, lb.LoadBalancerName, lb.Scheme, lb.VpcID)
	if lb.Scheme == "internal" {
		c.note("Load balancer %s is internal: the stacks' addresses on it are reached only from inside the network.", lb.LoadBalancerName)
	}

	// No rule of anyone else's may sit in the priorities Differently uses.
	from, to, _ := e.Priorities()
	raw, err = elb("describe-rules", "--listener-arn", e.Listener)
	if err != nil {
		c.fail("Could not read the rules of listener %s: %s", e.Listener, infraAWSProblem(err))
		return
	}
	var rules struct {
		Rules []struct {
			RuleArn  string
			Priority string
		}
	}
	if json.Unmarshal([]byte(raw), &rules) != nil {
		c.fail("aws returned unreadable rules for listener %s.", e.Listener)
		return
	}
	inRange := map[string]int{}
	var arns []string
	for _, r := range rules.Rules {
		n, err := strconv.Atoi(r.Priority) // the default rule's is "default"
		if err == nil && n >= from && n <= to {
			inRange[r.RuleArn] = n
			arns = append(arns, r.RuleArn)
		}
	}
	slices.Sort(arns)
	ours := map[string]bool{}
	// describe-tags takes at most 20 resources.
	for chunk := range slices.Chunk(arns, 20) {
		raw, err := elb(append([]string{"describe-tags", "--resource-arns"}, chunk...)...)
		if err != nil {
			c.fail("Could not read the tags of the rules at priorities %d-%d: %s", from, to, infraAWSProblem(err))
			return
		}
		var tags struct {
			TagDescriptions []struct {
				ResourceArn string
				Tags        []struct{ Key, Value string }
			}
		}
		if json.Unmarshal([]byte(raw), &tags) != nil {
			c.fail("aws returned unreadable tags for the listener's rules.")
			return
		}
		for _, d := range tags.TagDescriptions {
			for _, tag := range d.Tags {
				if tag.Key == "differently-installation" && tag.Value == f.Installation {
					ours[d.ResourceArn] = true
				}
			}
		}
	}
	var foreign []string
	for _, arn := range arns {
		if !ours[arn] {
			foreign = append(foreign, strconv.Itoa(inRange[arn]))
		}
	}
	if len(foreign) > 0 {
		c.fail("Listener %s has rules of someone else's at priorities %s, inside existing.listenerPriorities %s. Choose a range no other rule uses.", e.Listener, strings.Join(foreign, ", "), e.ListenerPriorities)
		return
	}
	c.ok("rule priorities %d-%d hold no one else's rules (%d of %d taken by this installation)", from, to, len(arns), to-from+1)
}

// https://learn.microsoft.com/azure/container-apps/environment
// https://learn.microsoft.com/azure/container-apps/custom-virtual-networks
func checkExistingEnvironment(ctx context.Context, c *networkCheck, t infraTarget) {
	id := t.Existing.ContainerAppsEnvironment
	raw, err := toolRun(ctx, "az", "resource", "show", "--ids", id, "--output", "json", "--only-show-errors")
	if err != nil {
		if infraNotFound(err) {
			c.fail("Container Apps environment %s does not exist. Check existing.containerAppsEnvironment.", id)
			return
		}
		c.fail("Could not read Container Apps environment %s: %s. Ask its owner for the Reader role on it, so diff can check it.", id, toolProblem(err))
		return
	}
	var env struct {
		Name       string
		Location   string
		Properties struct {
			ProvisioningState string
			WorkloadProfiles  []struct{ Name string }
			VnetConfiguration *struct {
				InfrastructureSubnetID string `json:"infrastructureSubnetId"`
				Internal               bool
			}
		}
	}
	if json.Unmarshal([]byte(raw), &env) != nil {
		c.fail("az returned an unreadable description of Container Apps environment %s.", id)
		return
	}
	switch {
	case !strings.EqualFold(env.Properties.ProvisioningState, "Succeeded"):
		c.fail("Container Apps environment %s is %s, not Succeeded. Wait for it, or its owner fixes it, then run diff again.", env.Name, describeState(env.Properties.ProvisioningState))
		return
	case !strings.EqualFold(strings.ReplaceAll(env.Location, " ", ""), t.Location):
		c.fail("Container Apps environment %s is in %s, and the target is in %s. Name an environment in %s, or change the target's location.", env.Name, env.Location, t.Location, t.Location)
		return
	case env.Properties.VnetConfiguration == nil || env.Properties.VnetConfiguration.InfrastructureSubnetID == "":
		c.fail("Container Apps environment %s is in no virtual network, so the stacks' private databases and caches are out of its reach. Name an environment in network.virtualNetwork, or leave existing.containerAppsEnvironment out and name network.containerAppsSubnet.", env.Name)
		return
	}
	vnet, _, _ := aksNetworkIDs(t.Account, t.ResourceGroup, t.Network)
	subnetID := env.Properties.VnetConfiguration.InfrastructureSubnetID
	if !strings.HasPrefix(strings.ToLower(subnetID), strings.ToLower(vnet)+"/subnets/") {
		c.fail("Container Apps environment %s is in subnet %s, outside the target's network %s. Name the environment's virtual network under network.", env.Name, subnetID, vnet)
		return
	}
	c.ok("Container Apps environment %s in %s, in subnet %s", env.Name, env.Location, subnetID[strings.LastIndex(subnetID, "/")+1:])
	if len(env.Properties.WorkloadProfiles) == 0 {
		c.note("Container Apps environment %s has no workload profiles: it is a Consumption-only environment.", env.Name)
	}
	if env.Properties.VnetConfiguration.Internal {
		c.note("Container Apps environment %s is internal: the stacks' addresses on it are reached only from inside the network.", env.Name)
	}
}

// mysqlDelegation is the delegation of the subnet a stack's managed Azure
// Database for MySQL goes in instead of a private endpoint.
const mysqlDelegation = "Microsoft.DBforMySQL/flexibleServers"

// checkMySQLSubnet checks network.mysqlSubnet: it exists and is delegated to
// Azure Database for MySQL alone. found and delegated are what az said of
// it; missing reports a subnet the network does not have.
// https://learn.microsoft.com/azure/mysql/flexible-server/concepts-networking-vnet#virtual-network-concepts
func checkMySQLSubnet(c *networkCheck, t infraTarget, group string, found bool, delegated []string, missing func(field, name string)) {
	n := t.Network
	switch {
	case !found:
		missing("mysqlSubnet", n.MySQLSubnet)
	case !slices.Equal(delegated, []string{mysqlDelegation}):
		have := "is not delegated"
		if len(delegated) > 0 {
			have = "is delegated to " + strings.Join(delegated, ", ")
		}
		c.fail("Subnet %s %s, and a stack's managed MySQL needs its subnet delegated to %s alone. Its owner delegates it: az network vnet subnet update --resource-group %s --vnet-name %s --name %s --delegations %s --subscription %s",
			n.MySQLSubnet, have, mysqlDelegation, group, n.VirtualNetwork, n.MySQLSubnet, mysqlDelegation, t.Account)
	default:
		c.ok("subnet %s delegated to %s, for the stacks' managed MySQL", n.MySQLSubnet, mysqlDelegation)
	}
}
