// Package needs supplies what an application needs and does not bring, such
// as a MySQL database, from a reviewed recipe per need and cloud.
//
// A recipe is a small Terraform configuration over a maintained module, with
// its inputs chosen per profile (evaluation, small, production) and a few
// named overrides. The package renders that configuration as generated
// output, runs the OpenTofu or Terraform the person has installed, and
// returns what a caller needs to show and to connect: a plan as structured
// changes, and connection values with secrets as references, never values.
//
// It runs no tool of its own and creates nothing outside what a caller asks
// to plan and apply. The design is docs/research/need-recipes.md.
package needs

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/different-ai/differently/internal/platform"
)

// Profiles a stack may choose. A recipe gives every override a value in each
// profile it supports.
const (
	ProfileEvaluation = "evaluation"
	ProfileSmall      = "small"
	ProfileProduction = "production"
)

// Who supplies a need.
const (
	ProviderManaged   = "managed"   // the recipe for the target's cloud
	ProviderContainer = "container" // one that runs in the cluster, deployed by the caller; no Terraform
	ProviderExisting  = "existing"  // one the customer already runs; reported, never set
)

// Target is the cloud account and location that receives the resources: a
// `targets` entry of the setup file.
type Target struct {
	Name     string
	Cloud    string // aws, gcp or azure
	Account  string // the AWS account, Google Cloud project or Azure subscription
	Location string
	// Tenant is the Entra tenant on Azure, for people signed in to several.
	Tenant string
	// ResourceGroup is the Azure resource group the needs are created in.
	ResourceGroup string
	// CLIProfile is the cloud CLI's profile on this machine (aws --profile).
	// It is never written into generated files.
	CLIProfile string
}

// Network is the cluster's private network, which a recipe joins so that the
// need is reachable from the cluster and from nowhere else.
type Network struct {
	ID string // the VPC or virtual network
	// PrivateSubnets are subnets in at least two zones on AWS. The database
	// has no public address in any subnet; choose the cluster's private ones
	// (tagged kubernetes.io/role/internal-elb=1) so it has no route out either.
	PrivateSubnets []string
	// ClientSecurityGroups are the groups the cluster's nodes carry (AWS):
	// the cluster security group, and the node group's own where it has one.
	// Each is let in on the need's port.
	ClientSecurityGroups []string
	// PrivateDNSZones are the target's private DNS zones on Azure, by zone
	// name ("privatelink.mysql.database.azure.com") to resource ID, already
	// linked to the virtual network. A resource group holds one zone of a
	// name, so they belong with the target. A zone that is not given is
	// created by the recipe, which only one stack per resource group can do.
	PrivateDNSZones map[string]string
	// ServiceConnectionPolicies are the service classes ("gcp-memorystore")
	// that already have a service connection policy on the network in the
	// target's region, on Google Cloud. A network holds one policy per
	// class, so they belong with the target. For a class that is not listed
	// the recipe creates the policy, which only one stack on a network can do.
	ServiceConnectionPolicies []string
	// DelegatedSubnets are the target's subnets delegated to one service, by
	// the delegation's service name ("Microsoft.DBforMySQL/flexibleServers")
	// to the subnet's resource ID, on Azure. With one for MySQL, a managed
	// MySQL server joins the virtual network in that subnet, with a private
	// DNS zone of its own linked to the network, and has no private endpoint.
	DelegatedSubnets map[string]string
}

// Need is one `needs` entry of a stack, merged with what the release declares.
type Need struct {
	Type     string // mysql, redis
	Version  string // the major the release asks for, such as "8.4"
	Provider string // managed, container, or "" for the profile's default
	Existing string // a credential reference; excludes Provider and Overrides
	Database string // the database to create (mysql); default: the stack's name
	// Overrides are the recipe's named overrides, as read from YAML.
	Overrides map[string]any
	// APIs are the protocols the application speaks for an objectStorage
	// need, as its chart's api lists them: s3 when empty. A managed bucket
	// on Azure is given natively over azure-blob where it can be
	// (BucketPath).
	APIs []string
}

// Request is everything the engine needs to know about one stack's needs.
type Request struct {
	Installation string
	Stack        string
	StackVersion string // the release version, used in snapshot names
	Profile      string
	Target       Target
	Network      Network
	Needs        map[string]Need // keyed by role: database, cache
	// Application is the application's Kubernetes service account in its
	// cluster, which the stack identity is federated to; nil for none. It
	// is part of the needs' own files.
	Application *Workload
	// Platform is where the stack runs, as runsOn writes it. On a container
	// service (ecs, cloud-run, container-apps) the platform attaches the
	// stack identity to every task, service and job, so it is made whether
	// or not a need grants to it, and it is federated to nothing. "" and
	// cluster are the cluster, where Application says who takes it.
	Platform platform.Name
	// Gateway is, on a cluster on Azure, where the S3 gateway of each
	// managed bucket runs: the stack's namespace and the cluster's OIDC
	// issuer. Each gateway runs as the Kubernetes service account
	// <stack>-<need> (GatewayAccount), which the stack identity is
	// federated to; ServiceAccount is not read. On a container service the
	// gateway is a service of the platform's, with the identity attached.
	Gateway *Workload
	// Updater is the stack's updater in its cluster, when it gets a cloud
	// identity (PlanUpdater). It is no part of the needs' own files.
	Updater *Workload
	// SecretsRoleHeld says whoever applies holds Key Vault Secrets Officer
	// on the target's resource group already: a bootstrap's runner, whose
	// approval gives it that role and no right to assign one. The Azure
	// recipes then give the applier no role on the vaults they create.
	SecretsRoleHeld bool
}

// Engine renders, plans and applies the needs of a stack. The zero value
// uses the real tools; tests set Run.
type Engine struct {
	// CacheDir is the setup folder's cache (manifest.CacheDir). Generated
	// files go under it and are always safe to delete.
	CacheDir string
	// Run executes the installed tool and the cloud CLI. Default: os/exec.
	Run Runner
	// Tool is "tofu" or "terraform" when the person chose one; "" picks the
	// one that is installed.
	Tool string
	// Progress receives the tool's own output while it works. It never
	// carries a secret: no recipe output is one.
	Progress io.Writer
	// InCluster is the stack's updater in its cluster: it plans, applies and
	// creates nothing, reads the needs' outputs from their state object with
	// the cloud's CLI, and takes the cluster's workload identity (updater.go).
	InCluster bool
	// HTTP asks a bucket's endpoint whether it accepts a key
	// (CheckAccessKey). Default: a client with a timeout.
	HTTP *http.Client
	// Edit, when set, is given the files of each configuration this
	// engine plans (the needs' and each part's), by the key of its state,
	// and returns the files to plan instead: differently apply --from's
	// edits of a rendered configuration. Render and the outputs read the
	// files as rendered.
	Edit func(key string, files map[string][]byte) (map[string][]byte, error)
}

// Refusal is an error a person can act on: what was refused and the one
// thing to do about it.
type Refusal struct {
	Message string
	Fix     string
}

func (r *Refusal) Error() string {
	if r.Fix == "" {
		return r.Message
	}
	return r.Message + " " + r.Fix
}

func refuse(fix, format string, args ...any) *Refusal {
	return &Refusal{Message: fmt.Sprintf(format, args...), Fix: fix}
}

// Resolution is what a stack's needs come to before any tool runs: the
// console's one line and reason per need, and `differently diff` offline.
type Resolution struct {
	Needs []ResolvedNeed // sorted by role
}

// Managed reports whether any need has Terraform to plan.
func (r Resolution) Managed() bool {
	for _, n := range r.Needs {
		if n.Provider == ProviderManaged {
			return true
		}
	}
	return false
}

// ResolvedNeed is one need with its recipe applied.
type ResolvedNeed struct {
	Role     string
	Type     string
	Version  string
	Provider string // managed, container or existing
	Existing string // the reference, when Provider is existing

	// The rest is set for managed needs.
	Product      string
	Summary      string         // "Amazon RDS for MySQL 8.4, db.m7g.large, 50 GiB, …"
	Reason       string         // why this product
	Values       map[string]any // every override, resolved
	Overridden   []string       // overrides the customer set, sorted
	Overrides    []Override     // the form: type, limits, help, effect
	Fixed        []Fixed        // settings that are not offered, with why
	Creates      []Resource     // what will exist, with Terraform's type names
	Irreversible []string       // what cannot be undone
	// Protection says whether the cloud refuses to delete it, and how:
	// "protected against deletion by RDS deletion protection".
	Protection string
}

// Resolve applies profile, recipe and overrides to each need. It runs no
// tool and reads no cloud.
func (e *Engine) Resolve(req Request) (Resolution, error) {
	if err := req.validate(); err != nil {
		return Resolution{}, err
	}
	var out Resolution
	for _, role := range req.roles() {
		n, err := resolveNeed(req, role)
		if err != nil {
			return Resolution{}, err
		}
		out.Needs = append(out.Needs, n)
	}
	return out, nil
}

func (r Request) roles() []string {
	roles := make([]string, 0, len(r.Needs))
	for role := range r.Needs {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	return roles
}

func (r Request) validate() error {
	switch r.Profile {
	case ProfileEvaluation, ProfileSmall, ProfileProduction:
	case "":
		return refuse("Set `profile` to evaluation, small or production.", "Stack %s has no profile.", r.Stack)
	default:
		return refuse("Use evaluation, small or production.", "Stack %s: %q is not a profile.", r.Stack, r.Profile)
	}
	for _, v := range []struct{ name, value string }{
		{"installation", r.Installation}, {"stack", r.Stack}, {"target", r.Target.Name},
	} {
		if !nameRE.MatchString(v.value) || strings.Contains(v.value, "--") {
			return refuse("", "The %s name %q must be lower-case letters, digits and single hyphens, starting with a letter.", v.name, v.value)
		}
	}
	// What reaches the generated files and the command lines is checked
	// here, so nothing in them is free text.
	for _, v := range []struct{ name, value string }{
		{"account", r.Target.Account}, {"location", r.Target.Location}, {"CLI profile", r.Target.CLIProfile},
		{"network", r.Network.ID}, {"resource group", r.Target.ResourceGroup},
	} {
		if v.value != "" && !idRE.MatchString(v.value) {
			return refuse("", "The %s %q of target %s is not an identifier.", v.name, v.value, r.Target.Name)
		}
	}
	if err := r.validatePlatform(); err != nil {
		return err
	}
	for role := range r.Needs {
		// A need's output is named after it, beside these three.
		if role == attachedOutput || role == clientsOutput || role == "differently_tool" {
			return refuse("Give the need another name.", "Stack %s: %q is a name Differently keeps for itself, not one a need may have.", r.Stack, role)
		}
	}
	ids := append(append([]string{r.Target.Tenant}, r.Network.PrivateSubnets...), r.Network.ClientSecurityGroups...)
	ids = append(ids, r.Network.ServiceConnectionPolicies...)
	for name, id := range r.Network.PrivateDNSZones {
		ids = append(ids, name, id)
	}
	for service, id := range r.Network.DelegatedSubnets {
		if service != azureMySQLDelegation {
			return refuse("", "Target %s has a subnet delegated to %s, which no managed need joins.", r.Target.Name, service)
		}
		if id == "" {
			return refuse("", "Target %s names no subnet for %s.", r.Target.Name, service)
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if !idRE.MatchString(id) {
			return refuse("", "The subnet or security group %q of target %s is not an identifier.", id, r.Target.Name)
		}
	}
	return nil
}

// idRE is a cloud's own identifier: an account, a region, a resource ID.
var idRE = regexp.MustCompile(`^[A-Za-z0-9/][A-Za-z0-9._:/@+=-]{0,511}$`)

// Runner runs a program. Dir is the working directory; env is added to the
// process environment.
type Runner interface {
	Run(ctx context.Context, cmd Command) (stdout, stderr []byte, err error)
	LookPath(name string) (string, error)
}

// Command is one program run.
type Command struct {
	Dir  string
	Env  []string
	Name string
	Args []string
	// Progress, when set, also receives the program's output as it is written.
	Progress io.Writer
}
