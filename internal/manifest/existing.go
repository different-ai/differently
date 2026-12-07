package manifest

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Existing names pieces of a target's cloud, beyond its network, that the
// stacks on its container service join instead of ones Differently
// creates: an ECS cluster and an Application Load Balancer's HTTPS listener
// on AWS, a Container Apps environment on Azure. Differently adds to them
// (services, tasks, listener rules, apps) and never changes or deletes them
// or what others put in them. `differently cloud diff` and `apply` read
// each one back through the cloud's CLI, read-only, before anything is
// created (docs/guides/infrastructure-file.md#existing-pieces).
type Existing struct {
	// ECSCluster is the name of an ECS cluster in the target's account and
	// region, which the stacks' services and tasks run in.
	ECSCluster string `json:"ecsCluster,omitempty"`
	// Listener is the ARN of an HTTPS listener of an Application Load
	// Balancer in the target's network.vpc. The stacks' public addresses
	// become rules on it.
	Listener string `json:"listener,omitempty"`
	// ListenerPriorities is the range of rule priorities Differently may
	// use on Listener, such as 1000-1099: no rule of anyone else's may sit
	// in it.
	ListenerPriorities string `json:"listenerPriorities,omitempty"`
	// ContainerAppsEnvironment is the resource ID of a Container Apps
	// environment in the target's subscription and location, whose
	// infrastructure subnet is in the target's network.virtualNetwork.
	ContainerAppsEnvironment string `json:"containerAppsEnvironment,omitempty"`
}

// existingFields are each cloud's fields, for refusing another cloud's.
var existingFields = map[string][]string{
	"aws":   {"ecsCluster", "listener", "listenerPriorities"},
	"gcp":   nil,
	"azure": {"containerAppsEnvironment"},
}

func (e *Existing) set() []string {
	var out []string
	add := func(name string, given bool) {
		if given {
			out = append(out, name)
		}
	}
	add("ecsCluster", e.ECSCluster != "")
	add("listener", e.Listener != "")
	add("listenerPriorities", e.ListenerPriorities != "")
	add("containerAppsEnvironment", e.ContainerAppsEnvironment != "")
	return out
}

var (
	// An ECS cluster's name: "up to 255 letters (uppercase and lowercase),
	// numbers, underscores, and hyphens".
	ecsClusterName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
	// An Application Load Balancer listener's ARN.
	albListenerARN = regexp.MustCompile(`^arn:aws[a-z-]*:elasticloadbalancing:([a-z0-9-]+):([0-9]{12}):listener/app/[A-Za-z0-9-]{1,32}/[0-9a-f]{16}/[0-9a-f]{16}$`)
	priorityRange  = regexp.MustCompile(`^([0-9]{1,5})-([0-9]{1,5})$`)
	// A Container Apps environment's resource ID.
	containerAppsEnvironmentID = regexp.MustCompile(`(?i)^/subscriptions/([^/]+)/resourceGroups/([^/]{1,90})/providers/Microsoft\.App/managedEnvironments/([a-z0-9-]{2,60})$`)
)

// ListenerLoadBalancer is the ARN of the load balancer an ALB listener's
// ARN names: the listener's own path without its last part.
func ListenerLoadBalancer(listener string) string {
	i := strings.LastIndex(listener, "/")
	if i < 0 || !albListenerARN.MatchString(listener) {
		return ""
	}
	return strings.Replace(listener[:i], ":listener/app/", ":loadbalancer/app/", 1)
}

// Priorities reads ListenerPriorities: the first and last priority.
func (e *Existing) Priorities() (from, to int, ok bool) {
	m := priorityRange.FindStringSubmatch(e.ListenerPriorities)
	if m == nil {
		return 0, 0, false
	}
	from, _ = strconv.Atoi(m[1])
	to, _ = strconv.Atoi(m[2])
	// "Each rule has a priority from 1 to 50,000."
	return from, to, from >= 1 && from <= to && to <= 50000
}

// ExistingProblems is what is wrong with a target's existing pieces, known
// from the file alone: their form, that they are in the target's account,
// region or subscription, and what they need of the target's network.
func ExistingProblems(t Target, p Placement) []Problem {
	var bad []Problem
	add := func(field, format string, args ...any) {
		bad = append(bad, Problem{field, fmt.Sprintf(format, args...)})
	}
	e, n := t.Existing, t.Network
	own, known := existingFields[t.Cloud]
	if !known {
		return nil
	}
	// A target without a cluster on Azure puts the environment it creates
	// in containerAppsSubnet, or uses one that exists.
	if t.Cloud == "azure" && p == WithoutCluster && n != nil && n.ContainerAppsSubnet == "" && (e == nil || e.ContainerAppsEnvironment == "") {
		add("network.containerAppsSubnet", "is required without a cluster: the subnet of network.virtualNetwork the stacks' Container Apps environment goes in (a /27 or larger, delegated to Microsoft.App/environments), unless existing.containerAppsEnvironment names one that exists")
	}
	if e == nil {
		return bad
	}
	for _, field := range e.set() {
		if slices.Contains(own, field) {
			continue
		}
		for other, fields := range existingFields {
			if slices.Contains(fields, field) {
				takes := "nothing yet"
				if len(own) > 0 {
					takes = strings.Join(own, ", ")
				}
				add("existing."+field, "is for %s targets; a %s target's existing pieces are %s", cloudNames[other], cloudNames[t.Cloud], takes)
			}
		}
	}
	switch t.Cloud {
	case "aws":
		if e.ECSCluster != "" && !ecsClusterName.MatchString(e.ECSCluster) {
			add("existing.ecsCluster", "%q is not an ECS cluster's name: up to 255 letters, digits, underscores and hyphens (the name, not the ARN)", e.ECSCluster)
		}
		switch m := albListenerARN.FindStringSubmatch(e.Listener); {
		case e.Listener == "":
			if e.ListenerPriorities != "" {
				add("existing.listenerPriorities", "is for existing.listener: name the listener its rules go on, or remove it")
			}
		case m == nil:
			add("existing.listener", "%q is not an Application Load Balancer listener's ARN, such as arn:aws:elasticloadbalancing:us-east-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2", e.Listener)
		default:
			if m[1] != t.Location {
				add("existing.listener", "is in region %s, and the target is in %s", m[1], t.Location)
			}
			if t.Account != "" && m[2] != t.Account {
				add("existing.listener", "is in account %s, and the target is account %s", m[2], t.Account)
			}
			if n == nil || n.VPC == "" {
				add("existing.listener", "needs network: a load balancer is in a VPC, and the stacks' tasks must be in the same one. Name it, and its subnets, under network")
			}
			if e.ListenerPriorities == "" {
				add("existing.listenerPriorities", "is required with existing.listener: the range of rule priorities Differently may use on it, such as 1000-1099, where no rule of anyone else's sits")
			} else if _, _, ok := e.Priorities(); !ok {
				add("existing.listenerPriorities", "%q is not a range of rule priorities such as 1000-1099, from 1 to 50000", e.ListenerPriorities)
			}
		}
	case "azure":
		if e.ContainerAppsEnvironment == "" {
			break
		}
		m := containerAppsEnvironmentID.FindStringSubmatch(e.ContainerAppsEnvironment)
		if m == nil {
			add("existing.containerAppsEnvironment", "%q is not a Container Apps environment's resource ID, such as /subscriptions/SUBSCRIPTION/resourceGroups/GROUP/providers/Microsoft.App/managedEnvironments/NAME", e.ContainerAppsEnvironment)
			break
		}
		if t.Account != "" && !strings.EqualFold(m[1], t.Account) {
			add("existing.containerAppsEnvironment", "is in subscription %s, and the target is subscription %s", m[1], t.Account)
		}
		switch {
		case n == nil || n.VirtualNetwork == "":
			add("existing.containerAppsEnvironment", "needs network: the stacks' databases and caches are private to a virtual network, which must be the environment's. Name it under network")
		case n.ContainerAppsSubnet != "":
			add("network.containerAppsSubnet", "is for an environment Differently creates, and existing.containerAppsEnvironment names one that has its own subnet: remove one of the two")
		}
	}
	return bad
}
