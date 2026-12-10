package main

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/platform/containerapps"
	"github.com/different-ai/differently/internal/platform/ecs"
)

// A stack that runs on a cloud's container service has no cluster and no
// nodes: the plan cards say what runs it there instead. Each container
// service is one entry of servicePlans, so Cloud Run and Container Apps
// arrive as entries; one with no entry is said in general words
// (genericServicePlan) until it gets its own.

// servicePlan is how the plan cards say one container service.
type servicePlan struct {
	// compute is the Compute card (part service): what runs the
	// application's services on target t of the installation inst, and who
	// looks after them.
	compute func(inst, target string, t manifest.Target) planPart
	// runs is where the application's services run, ending a sentence that
	// starts "Runs the Den web app and API": "as tasks on AWS Fargate".
	runs string
	// public is the card for what puts the application on its public
	// address host, "" for none: a load balancer (part balancer) or the
	// service's own ingress (part ingress). Nil when the plan says nothing
	// of it.
	public func(t manifest.Target, host string) planPart
	// needDetails are what the service adds to a need's details, nil
	// for nothing.
	needDetails func(n chart.NeedUse) []string
	// secret is where the stack's settings and credentials are kept on
	// target, for the details: "the Secrets Manager secret …".
	secret func(inst, target string, t manifest.Target, stack string) string
	// registry is where the registry sign-in its images are pulled with is
	// kept on target.
	registry func(inst, target string, t manifest.Target, stack string) string
	// taskCost is what the Compute row says the estimate leaves out, in a
	// few words: the card's notes say how it is billed.
	taskCost string
	// network is the card for the network Differently creates for target
	// t, nil when the target names its own or the service needs none.
	network func(t manifest.Target) *planPart
	// unpriced names what the estimate leaves out on this service, in the
	// order the costs note lists it. priced is true when the services
	// themselves are priced (price).
	unpriced func(priced bool) []string
	// price prices the application's services from what the chart would
	// run there, nil when nothing does or it is not known.
	price func(s stackSizes) *cloudEstimate
	// balancer prices the load balancer the public card creates, nil when
	// it creates none.
	balancer func() *cloudEstimate
}

// stackSizes is what the chart would run on each container service, read
// for the estimate: nil where it could not be read here.
type stackSizes struct {
	ecs  *ecs.Translation
	run  []cloudrun.Service
	apps []containerapps.AppSize
}

// estimate is the price of the application's services on sp, nil when it
// is not known.
func (sp servicePlan) estimate(s stackSizes) *cloudEstimate {
	if sp.price == nil {
		return nil
	}
	return sp.price(s)
}

var servicePlans = map[platform.Name]servicePlan{
	platform.ECS: {
		compute: func(inst, target string, t manifest.Target) planPart {
			part := planPart{ID: "service", Title: "Compute", Group: "infrastructure", Billable: true,
				State: "Amazon ECS · AWS Fargate", Supply: "create"}
			where := fmt.Sprintf("in the ECS cluster %s-%s, which apply creates for the target", inst, target)
			if t.Existing != nil && t.Existing.ECSCluster != "" {
				part.State, part.Supply = "Your ECS cluster", "existing"
				where = "in your ECS cluster " + t.Existing.ECSCluster
			}
			part.Summary = "Runs the application's services as tasks on AWS Fargate, " + where + ". There are no servers to look after."
			part.Details = []string{"Fargate bills each running task for the vCPU and memory it asks for, by the second. An ECS cluster costs nothing of its own.",
				"Logs go to CloudWatch Logs, which bills for what it stores."}
			return part
		},
		network: func(t manifest.Target) *planPart {
			if t.Network != nil {
				return nil
			}
			return &planPart{ID: "network", Title: "Network", Group: "infrastructure", Billable: true, State: "New VPC · 1 NAT gateway", Supply: "create",
				Summary: "A VPC across two zones with public and private subnets and one NAT gateway, which cloud apply creates for the target. The target's stacks share it.",
				Details: []string{"The NAT gateway is billed for every hour it exists and for the data it processes. The VPC and subnets cost nothing of their own."}}
		},
		runs: "as tasks on AWS Fargate",
		public: func(t manifest.Target, host string) planPart {
			part := planPart{ID: "balancer", Title: "Load balancer", Group: "infrastructure"}
			switch {
			case host == "":
				part.State, part.Off = "Not in this plan", true
				part.Summary = "It has no public address. Nothing is put behind a load balancer, and the services are reachable only inside the target's VPC."
			case t.Existing != nil && t.Existing.Listener != "":
				part.State, part.Supply = "Your load balancer", "existing"
				name := strings.TrimPrefix(existingOn(t, platform.ECS, func(w serviceWords) func(manifest.Existing) string { return w.behind }), "behind your load balancer ")
				if name == "" {
					name = "the one your target names"
				}
				part.Summary = fmt.Sprintf("Adds rules for https://%s to the HTTPS listener of your load balancer %s. It changes nothing else there.", host, name)
				if from, to, ok := t.Existing.Priorities(); ok {
					part.Summary = fmt.Sprintf("Adds rules for https://%s to the HTTPS listener of your load balancer %s, at priorities %d to %d. It changes nothing else there.", host, name, from, to)
				}
				part.Details = []string{"Its TLS certificate comes from AWS Certificate Manager, validated through DNS, and is added to your listener."}
			default:
				part.State, part.Supply, part.Billable = "New Application Load Balancer", "create", true
				part.Summary = "Creates an Application Load Balancer that answers https://" + host + " and sends each request to the service it is for. Your cloud bills for it once it exists."
				part.Details = []string{"Billed for every hour it exists, plus capacity units for the traffic it carries.",
					"Its TLS certificate comes from AWS Certificate Manager, validated through DNS."}
			}
			return part
		},
		secret: func(inst, target string, _ manifest.Target, stack string) string {
			return "the Secrets Manager secret differently/" + inst + "/" + target + "/" + stack
		},
		registry: func(inst, target string, _ manifest.Target, stack string) string {
			return "the Secrets Manager secret differently/" + inst + "/" + target + "/" + stack + "/registry, which ECS reads to pull the images"
		},
		taskCost: "the Fargate tasks",
		unpriced: func(priced bool) []string {
			if priced {
				return []string{"CloudWatch Logs"}
			}
			return []string{"the Fargate tasks", "CloudWatch Logs"}
		},
		price:    func(s stackSizes) *cloudEstimate { return fargateEstimate(s.ecs) },
		balancer: balancerEstimate,
	},
	platform.CloudRun: {
		compute: func(_, _ string, t manifest.Target) planPart {
			return planPart{ID: "service", Title: "Compute", Group: "infrastructure", Billable: true, State: "Google Cloud Run", Supply: "create",
				Summary: "Runs the application's services as Cloud Run services in the project " + t.Account + ", each reaching the target's network directly. There are no servers to look after.",
				Details: []string{"Cloud Run bills each instance for the vCPU and memory it is given, by the second, for as long as it runs. Each service keeps its CPU between requests, for its background work.",
					"Logs go to Cloud Logging, which bills for what it takes in past its free allotment."}}
		},
		runs: "as services on Google Cloud Run",
		public: func(_ manifest.Target, host string) planPart {
			part := planPart{ID: "balancer", Title: "Load balancer", Group: "infrastructure"}
			if host == "" {
				part.State, part.Off = "Not in this plan", true
				part.Summary = "It has no public address. Nothing is put behind a load balancer, and the services take requests only from inside the target's network."
				return part
			}
			part.State, part.Supply, part.Billable = "New external Application Load Balancer", "create", true
			part.Summary = "Creates an external Application Load Balancer that answers https://" + host + " and sends each request to the service it is for. Your cloud bills for it once it exists."
			part.Details = []string{"Billed for every hour its forwarding rules exist, plus the data it processes.",
				"Its TLS certificate is a Google-managed certificate, issued once the host's DNS records point at the load balancer."}
			return part
		},
		secret: func(_, _ string, t manifest.Target, stack string) string {
			return "Secret Manager in the project " + t.Account + ", one secret per key, each named " + stack + "-<secret>-<key>"
		},
		registry: func(_, _ string, t manifest.Target, stack string) string {
			return "the Secret Manager secret " + cloudrun.RegistrySecret(stack) + " in the project " + t.Account + ", which the Artifact Registry repository in front of the registry reads to pull the images"
		},
		taskCost: "the Cloud Run services",
		unpriced: func(priced bool) []string {
			if priced {
				return []string{"Cloud Logging"}
			}
			return []string{"the Cloud Run services", "Cloud Logging"}
		},
		price:    func(s stackSizes) *cloudEstimate { return cloudRunEstimate(s.run) },
		balancer: cloudRunBalancerEstimate,
	},
	platform.ContainerApps: {
		compute: func(_, target string, t manifest.Target) planPart {
			part := planPart{ID: "service", Title: "Compute", Group: "infrastructure", Billable: true,
				State: "Azure Container Apps", Supply: "create"}
			where := fmt.Sprintf("in the Container Apps environment %s, which apply creates for the target", containerapps.EnvironmentName(target))
			part.Details = []string{"Container Apps bills each app for the vCPU and memory it is given while it runs, and for the requests it serves.",
				"Logs go to a Log Analytics workspace, which bills for what it takes in."}
			if t.Existing != nil && t.Existing.ContainerAppsEnvironment != "" {
				part.State, part.Supply = "Your Container Apps environment", "existing"
				where = "in your Container Apps environment " + path.Base(t.Existing.ContainerAppsEnvironment)
				part.Details = part.Details[:1]
			}
			part.Summary = "Runs the application's services as container apps, " + where + ", on its serverless Consumption profile. There are no servers to look after."
			return part
		},
		runs: "as container apps on Azure Container Apps",
		public: func(_ manifest.Target, host string) planPart {
			part := planPart{ID: "ingress", Title: "Public address", Group: "infrastructure"}
			if host == "" {
				part.State, part.Off = "Not in this plan", true
				part.Summary = "It has no public address. The apps are reachable only inside the environment."
				return part
			}
			part.State, part.Supply = "Container Apps ingress", "create"
			part.Summary = "Answers https://" + host + " on the environment's own ingress and sends each path to the app it is for. It adds no load balancer of its own."
			part.Details = []string{"Its TLS certificate is a managed certificate that Container Apps issues and renews, once the host's DNS records point at the environment."}
			return part
		},
		needDetails: func(n chart.NeedUse) []string {
			if n.Type == chart.ObjectStorage && n.How == chart.Managed && !slices.Contains(n.API, chart.APIAzureBlob) {
				return []string{"Served over S3 by a gateway that runs as one more app of the stack, reachable only inside the environment."}
			}
			return nil
		},
		secret: func(inst, target string, t manifest.Target, stack string) string {
			return "the stack's Key Vault " + containerapps.VaultName(inst, target, t.Account, stack)
		},
		registry: func(inst, target string, t manifest.Target, stack string) string {
			return "the secret " + containerapps.RegistrySecret + " in the stack's Key Vault " + containerapps.VaultName(inst, target, t.Account, stack) + ", which Container Apps reads to pull the images"
		},
		taskCost: "what the apps use",
		unpriced: func(priced bool) []string {
			if priced {
				return []string{"requests", "job executions", "the Log Analytics workspace", "Key Vault"}
			}
			return []string{"what the apps use", "the Log Analytics workspace", "Key Vault"}
		},
		price: func(s stackSizes) *cloudEstimate { return containerAppsEstimate(s.apps) },
	},
}

// planFor is the entry for platform n, or general words for a container
// service with none yet.
func planFor(n platform.Name) servicePlan {
	if sp, ok := servicePlans[n]; ok {
		return sp
	}
	return genericServicePlan(n)
}

// genericServicePlan says a container service that has no entry of its own:
// what is true of every one, and nothing it does not know.
func genericServicePlan(n platform.Name) servicePlan {
	return servicePlan{
		compute: func(_, _ string, t manifest.Target) planPart {
			return planPart{ID: "service", Title: "Compute", Group: "infrastructure", Billable: true, State: n.Title(), Supply: "create",
				Summary: fmt.Sprintf("Runs the application's services on %s, %s's managed container service. There are no servers to look after.", n.Title(), platform.CloudTitle(t.Cloud)),
				Details: []string{n.Title() + " bills for what the services use while they run."}}
		},
		runs: "on " + n.Title(),
		secret: func(_, _ string, _ manifest.Target, _ string) string {
			return "the secret Differently keeps for the stack on " + n.Title()
		},
		registry: func(_, _ string, _ manifest.Target, _ string) string {
			return "the secret " + n.Title() + " reads to pull the images"
		},
		taskCost: "what " + n.Title() + " bills",
		unpriced: func(bool) []string { return []string{"what " + n.Title() + " bills"} },
	}
}

// filePlatform is where the platform rules run a stack, read from the
// setup file alone: a saved plan is described for every list without
// asking a cloud or reading a chart. Whether the target has a cluster now
// is the cloud's to say, so the rules count it as having one (when unsure,
// cluster): a stack is described on its container service when its runsOn
// asks for it, and the project page, which asks the cloud (runsOnFact),
// describes it where the rules put it. A place this build cannot deploy
// to, or a stack whose platform fields do not fit, is described on a
// cluster, as stackChoice plans it.
func filePlatform(m *manifest.Manifest, stack string) platform.Name {
	s, ok := m.Stacks[stack]
	if !ok {
		return platform.Cluster
	}
	facts := platform.Facts{Stacks: map[string]platform.Stack{}, Built: platformBuilt,
		OpenSandbox: m.Runtime != nil && m.Runtime.OpenSandbox,
		ClusterOnly: func(name string) string { return onlyOnACluster(m.Stacks[name]) },
		HasCluster:  func(string) (bool, string) { return true, "" }}
	for n, other := range m.Stacks {
		facts.Stacks[n] = manifest.PlatformStack(m, other)
	}
	c := platform.Choose(stack, facts)
	if platform.Problem(manifest.PlatformStack(m, s)) != "" || platform.Refusal(c, platformBuilt) != "" {
		return platform.Cluster
	}
	return c.Platform
}

// outlinePlatform is where the plan's outline describes its stack: a
// cluster when it has none.
func outlinePlatform(p environmentPlan) platform.Name {
	if p.Outline == nil || p.Outline.Platform == "" {
		return platform.Cluster
	}
	return p.Outline.Platform
}

// pagePlatform is where the project page describes the stack: where the
// rules run it (runsOnFact), or a cluster's planning when it has no stack
// or cannot be deployed where they put it.
func pagePlatform(r *pageRunsOn) platform.Name {
	if r == nil || r.Refused {
		return platform.Cluster
	}
	return platform.Name(r.Platform)
}

// blockedNeed is a need a container service cannot supply as asked: a
// container runs beside the application only on a cluster.
func blockedNeed(part *planPart, on platform.Name) {
	part.State, part.Supply = "Cannot run here", "blocked"
	part.Summary = fmt.Sprintf("A %s in a container runs beside the application only on a cluster, and this stack runs on %s. Choose the managed one, or give your own, under Configuration.",
		strings.ToLower(part.Title), on.Title())
	part.Notes, part.Details = nil, nil
}

// managedOn is where a managed need is created, ending a sentence.
func managedOn(on platform.Name) string {
	if on == platform.Cluster {
		return "on the cluster's network"
	}
	return "in the target's network, where " + on.Title() + " reaches it"
}

// unpricedNote says plainly what an estimate on container service on
// leaves out.
func unpricedNote(on platform.Name, cloud string, unpriced []string) string {
	list := unpriced[0]
	if len(unpriced) > 1 {
		list = strings.Join(unpriced[:len(unpriced)-1], ", ") + " and " + unpriced[len(unpriced)-1]
	}
	return fmt.Sprintf("On %s it leaves out %s, which %s bills by use.", on.Title(), list, platform.CloudTitle(cloud))
}

// alternativePlatform is where the rules would run a stack that runs on on
// if its target were on cloud: that cloud's container service when the
// stack runs on one here and this build can deploy there, a cluster
// otherwise.
func alternativePlatform(on platform.Name, cloud string) platform.Name {
	if on == platform.Cluster {
		return platform.Cluster
	}
	if service := platform.Service(cloud); service != "" && platformBuilt(service) {
		return service
	}
	return platform.Cluster
}

// alternativeWords says what runs the plan on cloud.
func alternativeWords(on platform.Name, cloud string) string {
	if on == platform.Cluster {
		return "On a new " + clusterKinds[cloud] + " cluster"
	}
	return "On " + on.Title()
}
