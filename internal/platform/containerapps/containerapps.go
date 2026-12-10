// Package containerapps turns a stack's chart, in its portable form
// (internal/chart), into the Terraform that runs it on Azure Container Apps
// (docs/stacks/platforms.md). It decides what each rendered object becomes
// and refuses, with the reason, what it cannot keep. It runs nothing:
// cmd/differently plans and applies what it writes, writes the stack's
// secrets to Key Vault, runs the migration and moves the services.
//
// What each object becomes:
//
//   - A Deployment is a container app, named after the Service that sends to
//     it, so the chart's addresses keep working: apps in one environment
//     reach each other by name. A Service no Ingress routes to gets internal
//     ingress that allows plain HTTP; one an Ingress routes to gets external
//     ingress, HTTPS only, with a managed certificate for each host. Each
//     Service port other than 80 is also exposed inside the environment as
//     an additional TCP port, so NAME:PORT reaches the same container.
//   - The migration hook is a job with a manual trigger, and each CronJob a
//     job with a schedule trigger.
//   - The stack's Secrets are Key Vault secrets, which every app and job
//     reads through Key Vault references with the stack's managed identity.
//     Terraform creates the vault and who may read it, never a value.
//   - The one PersistentVolumeClaim is an Azure file share, backed up every
//     day by Azure Backup.
//   - The image pull Secret is the registry's sign-in, its password in Key
//     Vault.
//   - A Deployment runs its replicas; one the chart's HorizontalPodAutoscaler
//     scales runs between its minimum and maximum, with a CPU scale rule.
package containerapps

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// API versions of the resources written through azapi: the GA versions
// whose schema the azapi provider checks the bodies against at validate.
const (
	appsAPI         = "Microsoft.App/containerApps@2025-01-01"
	jobsAPI         = "Microsoft.App/jobs@2025-01-01"
	certificatesAPI = "Microsoft.App/managedEnvironments/managedCertificates@2025-01-01"
	// routesAPI is rule-based routing's, generally available since November
	// 2025: the newest stable version, which azapi 2.14 knows.
	routesAPI = "Microsoft.App/managedEnvironments/httpRouteConfigs@" + RoutesAPIVersion
	// RoutesAPIVersion is the version Rollback reads and writes a route
	// configuration with.
	RoutesAPIVersion = "2026-07-01"
	storageAPI       = "Microsoft.Storage/storageAccounts@2023-05-01"
	workspaceAPI     = "Microsoft.OperationalInsights/workspaces@2023-09-01"
	// EnvironmentStorageAPI is the API version Differently writes the
	// volume's mount on the environment with, outside Terraform, because
	// it carries the storage account's key.
	EnvironmentStorageAPI = "2025-01-01"
)

// Provider pins, the same the needs' Azure recipes use.
const (
	toolFloor       = "1.11.1"
	azurermProvider = "~> 4.55"
	azapiProvider   = "~> 2.14"
	timeProvider    = "~> 0.11"
)

// The workload profile every app and job runs on: the serverless one a
// workload-profiles environment always has.
const consumption = "Consumption"

// Defaults Differently chooses where the chart says nothing a platform
// takes.
const (
	// DefaultBackupDays is how long a daily backup of the volume is kept.
	DefaultBackupDays = 7
	// jobTimeout is how long a job's run may take, in seconds: the hour a
	// migration is given on every platform.
	jobTimeout = 3600
	// maxPorts is how many additional ports an app may expose.
	maxPorts = 5
	// probeFailures is the most failures in a row a probe may wait for.
	probeFailures = 10
)

// Spec is everything one stack's recipe is made from.
type Spec struct {
	Installation string
	Stack        string
	Target       Target
	// Environment is where the apps and jobs run.
	Environment Environment
	// Identity is the stack's one user-assigned managed identity, which the
	// needs' recipes make and grant to; every app and job takes it.
	Identity Identity
	// Portable is the chart as rendered for this stack.
	Portable *chart.Portable
	// Secrets are the Secrets Differently writes, by name, with their keys:
	// the stack's own and its parts'.
	Secrets []Secret
	// Registry is the sign-in to the registry of a private image, nil for
	// none. Its password is the Key Vault secret RegistrySecret.
	Registry *Registry
	// Hosts say, for each host an Ingress routes, whether its DNS records
	// exist and whether its certificate is bound. A host not here has
	// neither yet.
	Hosts []Host
	// BackupDays is how long a daily backup of the volume is kept: nil for
	// DefaultBackupDays, 0 for no backup.
	BackupDays *int
	// Hold keeps an app's traffic on the revision it serves now, by app
	// name, while its new revision starts: the rollout's first apply. An
	// app not here sends its traffic to its latest revision.
	Hold map[string]string
	// SecretVersions pin each Key Vault reference to a version, by Key
	// Vault secret name: the one apply just wrote or found. A reference
	// with no version follows the latest, which Container Apps reads again
	// only every 30 minutes, so a restarted or new revision could start on
	// a value apply has replaced. Diff, which writes nothing, leaves it out.
	SecretVersions map[string]string
}

// Target is the Azure subscription, resource group and region the stack
// deploys to.
type Target struct {
	Name, Subscription, ResourceGroup, Location string
}

// Environment is a Container Apps environment: the target's own, which
// Differently makes in its own state, or the customer's, which Differently
// never changes. Either way the stack's recipe only reads it.
type Environment struct {
	Name, ResourceGroup string
	// Existing says it is the customer's.
	Existing bool
}

// Identity is the stack's managed identity.
type Identity struct {
	// ID is its resource ID; ClientID is what the Azure SDKs take it by;
	// PrincipalID is what a role is assigned to.
	ID, ClientID, PrincipalID string
}

// Secret is one Kubernetes Secret Differently writes, and its keys.
type Secret struct {
	Name string
	Keys []string
}

// Registry is a private registry's sign-in.
type Registry struct {
	// Secret is the image pull Secret the chart names for it.
	Secret           string
	Server, Username string
}

// Host is one public host name and how far its custom domain has come.
type Host struct {
	Name string
	// Ready says its DNS records point at the app: Azure checks them when
	// the name is added.
	Ready bool
	// Bound says its managed certificate exists and serves the name.
	Bound bool
}

// Recipe is what Translate writes for a stack, and what the steps around
// Terraform need to know of it.
type Recipe struct {
	// Main is main.tf.
	Main []byte
	Apps []App
	// Migration is the migration's job, nil when the chart has none.
	Migration *Job
	Schedules []Job
	// Vault is the stack's key vault.
	Vault string
	// VaultSecrets are the Key Vault secrets the apps and jobs read.
	VaultSecrets []VaultSecret
	// Volume is the stack's file share, nil when the chart has no volume.
	Volume *Volume
	// Routes are the public hosts and the apps they reach.
	Routes []Route
	// VaultTargets are the resources a first, targeted apply makes before
	// the secrets are written: the vault and who may use it.
	VaultTargets []string
	// ResourceTargets are what the rollout's first step applies: the vault,
	// the volume, its backups and the migration's job. The apps keep the
	// revision they run, and the scheduled jobs their images, until the
	// migration has run, as Helm runs its pre-upgrade hook before it
	// changes anything else.
	ResourceTargets []string
	// Notes are worth saying and change nothing.
	Notes []string
}

// App is one container app.
type App struct {
	Name string
	// Deployment is the chart's Deployment it runs.
	Deployment string
	// Public says an Ingress routes to it.
	Public bool
	// Ingress says other apps or people reach it at all.
	Ingress bool
	// MinReplicas and MaxReplicas are its scale.
	MinReplicas, MaxReplicas int
	// Address is its Terraform address.
	Address string
}

// Job is one Container Apps job.
type Job struct {
	Name string
	// From is the chart's Job or CronJob.
	From string
	// Schedule is the cron expression, "" for the migration.
	Schedule string
	Address  string
}

// VaultSecret is one Key Vault secret and what it holds: one key of one of
// the stack's Secrets, or the registry's password.
type VaultSecret struct {
	Name        string
	Secret, Key string
}

// Volume is the stack's Azure file share and its mount.
type Volume struct {
	// Claim is the chart's PersistentVolumeClaim.
	Claim string
	// Account and Share are the storage account and the share.
	Account, Share string
	// Storage is the mount's name on the environment.
	Storage string
	// AccessMode is ReadWrite or ReadOnly.
	AccessMode string
	SizeGiB    int
	// BackupDays is how long a daily backup is kept, 0 for none.
	BackupDays int
}

// Route is one public host: the app it reaches, or the route
// configuration that sends its paths to their apps, and the DNS records it
// needs.
type Route struct {
	Host string
	// App takes every path of the host, "" when Config sends them.
	App string
	// Config is the route configuration (Container Apps' rule-based
	// routing) that sends the host's paths to their apps, "" when App
	// takes the host whole.
	Config string
	// Paths are what Config sends where, most specific first.
	Paths []RoutePath
	// Apex says the host is a domain's own name, which takes an A record
	// to the environment instead of a CNAME to the app.
	Apex bool
	// Ready and Bound are the host's state as the spec gave it.
	Ready, Bound bool
}

// RoutePath is one rule of a route configuration.
type RoutePath struct {
	// Path is matched by path segment, as Kubernetes matches a Prefix, or
	// whole with Exact; "/" without Exact is every path.
	Path  string
	Exact bool
	App   string
}

// ARecord says the host's DNS record is an A record to the environment's
// address: a domain's own name, or a host a route configuration takes.
func (r Route) ARecord() bool { return r.Apex || r.Config != "" }

// RouteConfigs are the names of the recipe's route configurations.
func (r *Recipe) RouteConfigs() []string {
	var out []string
	for _, route := range r.Routes {
		if route.Config != "" {
			out = append(out, route.Config)
		}
	}
	return out
}

// stack's objects, read from the portable form.
type stack struct {
	s Spec
	p *chart.Portable
	// services by name, deployments by name.
	services    map[string]*service
	deployments map[string]*deployment
	configs     map[string]map[string]string
	secrets     map[string][]string
	volume      *chart.PortableObject
	problems    []string
	notes       []string
	// used are the Key Vault secrets some app or job reads.
	used map[string]VaultSecret
	// hosts are the public hosts and their Ingress rules.
	hosts map[string]*hostRoute
}

// hostRoute is one public host and the rules the Ingresses give it.
type hostRoute struct {
	host  string
	rules []hostRule
}

// hostRule is one Ingress rule of a host, as a route configuration
// matches it.
type hostRule struct {
	ingress string
	path    string
	exact   bool
	svc     *service
}

// app is the one app that takes every path of the host, nil when its
// paths go to more than one, or not every path goes anywhere.
func (h *hostRoute) app() *deployment {
	var whole bool
	for _, r := range h.rules {
		if r.svc.to != h.rules[0].svc.to {
			return nil
		}
		whole = whole || (r.path == "/" && !r.exact)
	}
	if !whole {
		return nil
	}
	return h.rules[0].svc.to
}

type service struct {
	name   string
	ports  []chart.PortablePort
	public bool
	// ingressPort is the Service port an Ingress routes to, 0 when none
	// says: the port the app takes requests from outside on.
	ingressPort int
	// to is the Deployment it sends to.
	to *deployment
}

type deployment struct {
	o *chart.PortableObject
	// app is the container app's name.
	app      string
	services []*service
	public   bool
	// extra are the container ports to expose under their own number,
	// because a value calls a public service on port 80 by name.
	extra map[int]bool
}

func (st *stack) refuse(format string, a ...any) {
	st.problems = append(st.problems, fmt.Sprintf(format, a...))
}

// Translate writes the stack's recipe, or says every reason it cannot.
func Translate(s Spec) (*Recipe, error) {
	if s.Portable == nil {
		return nil, errors.New("the chart has no portable form")
	}
	for what, v := range map[string]string{"the subscription": s.Target.Subscription, "the resource group": s.Target.ResourceGroup,
		"the region": s.Target.Location, "the environment": s.Environment.Name, "the stack's identity": s.Identity.ID} {
		if v == "" {
			return nil, fmt.Errorf("%s is not known", what)
		}
	}
	st := &stack{s: s, p: s.Portable, services: map[string]*service{}, deployments: map[string]*deployment{},
		configs: map[string]map[string]string{}, secrets: map[string][]string{}, used: map[string]VaultSecret{}}
	// What the chart's check notes for Container Apps, which a person who
	// never ran chart check reads here.
	st.notes = append(st.notes, s.Portable.Fit(platform.ContainerApps).Notes...)
	for _, sec := range s.Secrets {
		st.secrets[sec.Name] = sec.Keys
	}
	st.read()
	if len(st.problems) > 0 {
		return nil, st.err()
	}
	r := &Recipe{Vault: VaultName(s.Installation, s.Target.Name, s.Target.Subscription, s.Stack)}
	main := st.write(r)
	if len(st.problems) > 0 {
		return nil, st.err()
	}
	r.Main = []byte(main)
	r.Notes = st.notes
	for _, name := range sortedKeys(st.used) {
		r.VaultSecrets = append(r.VaultSecrets, st.used[name])
	}
	return r, nil
}

func (st *stack) err() error {
	lines := []string{fmt.Sprintf("the chart cannot run on Azure Container Apps as stack %s:", st.s.Stack)}
	for _, p := range st.problems {
		lines = append(lines, "- "+p)
	}
	return errors.New(strings.Join(lines, "\n"))
}

// read indexes the portable form and refuses what this platform cannot
// keep, beyond what the chart's fit already says.
func (st *stack) read() {
	for i := range st.p.Objects {
		o := &st.p.Objects[i]
		if fit := o.On["container-apps"]; !fit.Runs && o.Role != chart.RoleTest {
			st.refuse("%s: %s", o, fit.Why)
			continue
		}
		switch o.Role {
		case chart.RoleService:
			st.deployments[o.Name] = &deployment{o: o, extra: map[int]bool{}}
		case chart.RoleConfig:
			if o.Data != nil {
				st.configs[o.Name] = o.Data.Values
			}
		case chart.RoleVolume:
			if st.volume != nil {
				st.refuse("%s: the chart has another PersistentVolumeClaim, %s, and Differently gives a stack on Container Apps one Azure file share", o, st.volume.Name)
				continue
			}
			st.volume = o
		case chart.RoleSecret:
			if o.Data != nil && !o.Data.Given && len(o.Data.ReadBy) > 0 {
				st.refuse("%s: the chart renders this Secret itself, and on Container Apps the apps read their secrets from Key Vault, which Differently writes from the stack's description", o)
			}
		case chart.RolePullSecret:
			if o.Data != nil && !o.Data.Given {
				st.refuse("%s: the chart renders this image pull Secret itself; give the registry's sign-in in the stack (registry.username and registry.password) instead", o)
			}
		}
	}
	for i := range st.p.Objects {
		o := &st.p.Objects[i]
		if o.Role != chart.RoleAddress || o.Address == nil {
			continue
		}
		svc := &service{name: o.Name, ports: o.Address.Ports}
		st.services[strings.ToLower(o.Name)] = svc
		switch len(o.Address.Workloads) {
		case 0:
			st.refuse("%s sends to none of the chart's Deployments, and on Container Apps a name is a container app", o)
			continue
		case 1:
		default:
			st.refuse("%s sends to %s, and on Container Apps a name reaches one container app", o, strings.Join(o.Address.Workloads, ", "))
			continue
		}
		name, ok := strings.CutPrefix(o.Address.Workloads[0], "Deployment ")
		d := st.deployments[name]
		if !ok || d == nil {
			st.refuse("%s sends to %s, which is not a Deployment that runs on Container Apps", o, o.Address.Workloads[0])
			continue
		}
		svc.to = d
		d.services = append(d.services, svc)
	}
	for _, d := range st.sortedDeployments() {
		switch len(d.services) {
		case 0:
			d.app = fit(d.o.Name, appNameLimit)
		case 1:
			d.app = d.services[0].name
			if why := appNameProblem(d.app); why != "" {
				st.refuse("Service %s: the container app that runs %s is named after the Service, which is how the others reach it, and %s; give the stack or the Service a shorter name", d.app, d.o, why)
			}
		default:
			var names []string
			for _, s := range d.services {
				names = append(names, s.name)
			}
			st.refuse("%s: Services %s send to it, and a container app has one name", d.o, strings.Join(names, ", "))
		}
	}
	st.routes()
}

// routes reads the Ingresses: which Services are public, and which paths
// of which host reach them. A host whose every path goes to one app is
// that app's custom domain; any other becomes a route configuration, whose
// rules Container Apps tries in order, so the most specific comes first.
func (st *stack) routes() {
	st.hosts = map[string]*hostRoute{}
	for _, o := range st.p.Objects {
		if o.Role != chart.RoleIngress || o.Route == nil {
			continue
		}
		for _, p := range o.Route.Paths {
			svc := st.services[strings.ToLower(p.Service)]
			if svc == nil || svc.to == nil {
				continue // refused above, or by the chart's fit
			}
			if p.Host == "" {
				st.refuse("Ingress %s routes requests for any host to Service %s; on Container Apps each public address is a host the stack names", o.Name, p.Service)
				continue
			}
			match, exact, why := p.Match()
			if why != "" {
				st.refuse("Ingress %s routes %s%s to Service %s, and %s", o.Name, p.Host, p.Path, p.Service, why)
				continue
			}
			if p.Port != "" {
				port := 0
				for _, sp := range svc.ports {
					if sp.Name == p.Port || strconv.Itoa(sp.Port) == p.Port {
						port = sp.Port
					}
				}
				switch {
				case port == 0:
					st.refuse("Ingress %s routes to port %s of Service %s, which it does not have", o.Name, p.Port, p.Service)
					continue
				case svc.ingressPort != 0 && svc.ingressPort != port:
					st.refuse("the Ingresses route to ports %d and %d of Service %s, and a container app takes requests from outside on one port", svc.ingressPort, port, p.Service)
					continue
				}
				svc.ingressPort = port
			}
			h := st.hosts[p.Host]
			if h == nil {
				h = &hostRoute{host: p.Host}
				st.hosts[p.Host] = h
			}
			same := false
			for _, r := range h.rules {
				if r.path == match && r.exact == exact {
					same = true
					if r.svc != svc {
						st.refuse("Ingresses %s and %s route %s%s to Services %s and %s, and which one wins is left to each Ingress controller", r.ingress, o.Name, p.Host, p.Path, r.svc.name, svc.name)
					}
				}
			}
			if same {
				continue
			}
			h.rules = append(h.rules, hostRule{ingress: o.Name, path: match, exact: exact, svc: svc})
			svc.public, svc.to.public = true, true
		}
	}
	for _, h := range st.hosts {
		// Kubernetes takes the longest match, and an exact one before a
		// prefix of the same length; Container Apps takes the first.
		sort.SliceStable(h.rules, func(i, j int) bool {
			a, b := h.rules[i], h.rules[j]
			if len(a.path) != len(b.path) {
				return len(a.path) > len(b.path)
			}
			return a.exact && !b.exact
		})
	}
}

func (st *stack) sortedDeployments() []*deployment {
	out := make([]*deployment, 0, len(st.deployments))
	for _, name := range sortedKeys(st.deployments) {
		out = append(out, st.deployments[name])
	}
	return out
}

// --- Writing main.tf.

func (st *stack) write(r *Recipe) string {
	s := st.s
	w := &hcl{}
	w.raw("# Generated by differently from the setup file. Do not edit: it is written again on every render.\n")
	w.raw(fmt.Sprintf("# Stack %s of installation %s on target %s, on Azure Container Apps.\n\n", s.Stack, s.Installation, s.Target.Name))
	w.open("terraform")
	w.attr("required_version", ">= "+toolFloor)
	w.open("required_providers")
	w.raw(w.indent() + "azapi   = { source = \"azure/azapi\", version = " + quote(azapiProvider) + " }\n")
	w.raw(w.indent() + "azurerm = { source = \"hashicorp/azurerm\", version = " + quote(azurermProvider) + " }\n")
	w.raw(w.indent() + "time    = { source = \"hashicorp/time\", version = " + quote(timeProvider) + " }\n")
	w.close()
	w.raw(w.indent() + "backend \"azurerm\" {}\n")
	w.close()
	w.blank()
	w.open(`provider "azurerm"`)
	w.attr("subscription_id", s.Target.Subscription)
	w.attr("resource_provider_registrations", "none")
	w.raw(w.indent() + "features {}\n")
	w.close()
	w.blank()
	w.open(`provider "azapi"`)
	w.attr("subscription_id", s.Target.Subscription)
	w.close()
	w.blank()
	w.comment("Which tool wrote this state. Read back before every plan: the other tool is refused.")
	w.open(`variable "differently_tool"`)
	w.attr("type", expr("string"))
	w.close()
	w.blank()
	w.open(`output "differently_tool"`)
	w.attr("value", expr("var.differently_tool"))
	w.close()
	w.blank()

	w.open("locals")
	w.attr("group", s.Target.ResourceGroup)
	w.attr("group_id", fmt.Sprintf("/subscriptions/%s/resourceGroups/%s", s.Target.Subscription, s.Target.ResourceGroup))
	w.attr("location", s.Target.Location)
	w.comment("The stack's managed identity, made by its needs' recipe: every app and job takes it.")
	w.attr("identity_id", s.Identity.ID)
	w.attr("identity_client_id", s.Identity.ClientID)
	w.attr("identity_principal_id", s.Identity.PrincipalID)
	w.attr("tags", st.tags())
	w.close()
	w.blank()

	w.open(`data "azurerm_client_config" "current"`)
	w.close()
	w.blank()
	if s.Environment.Existing {
		w.comment("The customer's environment: read, never changed. Only the stack's apps and jobs are added to it.")
	} else {
		w.comment("The target's environment, which Differently keeps in a state of its own: every stack on the target shares it.")
	}
	w.open(`data "azurerm_container_app_environment" "stack"`)
	w.attr("name", s.Environment.Name)
	w.attr("resource_group_name", s.Environment.ResourceGroup)
	w.close()
	w.blank()

	st.writeVault(w, r)
	st.writeVolume(w, r)
	for _, d := range st.sortedDeployments() {
		st.writeApp(w, r, d)
	}
	st.writeJobs(w, r)
	r.Routes = st.routeList()
	st.writeRouteConfigs(w, r)
	st.writeDomains(w, r)
	st.writeOutputs(w, r)
	return w.String()
}

func (st *stack) tags() map[string]string {
	return map[string]string{
		"managed-by":               "differently",
		"differently-installation": st.s.Installation,
		"differently-stack":        st.s.Stack,
	}
}

func (st *stack) writeVault(w *hcl, r *Recipe) {
	w.comment("The stack's secrets. Terraform makes the vault and who may use it; Differently writes the values")
	w.comment("with the Azure CLI from a file only it can read, so no value is in this state.")
	w.open(`resource "azurerm_key_vault" "stack"`)
	w.attr("name", r.Vault)
	w.attr("location", expr("local.location"))
	w.attr("resource_group_name", expr("local.group"))
	w.attr("tenant_id", expr("data.azurerm_client_config.current.tenant_id"))
	w.attr("sku_name", "standard")
	w.attr("rbac_authorization_enabled", true)
	w.attr("purge_protection_enabled", false)
	w.attr("soft_delete_retention_days", 7)
	w.attr("tags", expr("local.tags"))
	w.close()
	w.blank()
	// Whoever applies writes the values with a right of their own (Key
	// Vault Secrets Officer on the resource group): the recipe grants
	// nothing to the principal running it, which a deployer limited to
	// the roles it may hand out could not do.
	w.comment("The apps and jobs read them, through Key Vault references, as the stack's identity.")
	w.open(`resource "azurerm_role_assignment" "vault_reader"`)
	w.attr("scope", expr("azurerm_key_vault.stack.id"))
	w.attr("role_definition_name", "Key Vault Secrets User")
	w.attr("principal_id", expr("local.identity_principal_id"))
	w.attr("principal_type", "ServicePrincipal")
	w.close()
	w.blank()
	w.comment("A new role assignment takes a while to take effect; using the vault at once is refused.")
	w.open(`resource "time_sleep" "vault"`)
	w.attr("create_duration", "120s")
	w.attr("depends_on", []expr{"azurerm_role_assignment.vault_reader"})
	w.close()
	w.blank()
	r.VaultTargets = []string{"azurerm_key_vault.stack", "azurerm_role_assignment.vault_reader", "time_sleep.vault"}
	r.ResourceTargets = append(r.ResourceTargets, r.VaultTargets...)
}

func (st *stack) writeVolume(w *hcl, r *Recipe) {
	o := st.volume
	if o == nil || o.Volume == nil {
		return
	}
	s := st.s
	size, err := gib(o.Volume.Size)
	if err != nil {
		st.refuse("%s: %v", o, err)
		return
	}
	if o.Volume.Size == "" {
		st.refuse("%s gives no size, and an Azure file share needs one", o)
		return
	}
	days := DefaultBackupDays
	if s.BackupDays != nil {
		days = *s.BackupDays
	}
	if days < 0 || days > 200 {
		st.refuse("backupDays is %d; Azure Backup keeps a file share's daily backups for 1 to 200 days, or 0 for none", days)
		return
	}
	mode := "ReadWrite"
	if len(o.Volume.AccessModes) == 1 && o.Volume.AccessModes[0] == "ReadOnlyMany" {
		mode = "ReadOnly"
	}
	v := &Volume{Claim: o.Name, Account: FilesAccount(s.Installation, s.Target.Name, s.Target.Subscription, s.Stack), Share: "files",
		Storage: fit("files-"+s.Stack, appNameLimit), AccessMode: mode, SizeGiB: size, BackupDays: days}
	r.Volume = v

	w.comment("PersistentVolumeClaim %s: an Azure file share. The account is made through azapi, which never reads its keys,", o.Name)
	w.comment("so no key is in this state; Differently mounts the share on the environment with the key, outside Terraform.")
	w.open(`resource "azapi_resource" "files"`)
	w.attr("type", storageAPI)
	w.attr("name", v.Account)
	w.attr("parent_id", expr("local.group_id"))
	w.attr("location", expr("local.location"))
	w.attr("tags", expr("local.tags"))
	w.attr("body", obj{
		{"kind", "StorageV2"},
		{"sku", obj{{"name", "Standard_LRS"}}},
		{"properties", obj{
			{"minimumTlsVersion", "TLS1_2"},
			{"supportsHttpsTrafficOnly", true},
			{"allowBlobPublicAccess", false},
			{"allowSharedKeyAccess", true},
		}},
	})
	w.close()
	w.blank()
	w.open(`resource "azurerm_storage_share" "files"`)
	w.attr("name", v.Share)
	w.attr("storage_account_id", expr("azapi_resource.files.id"))
	w.attr("quota", size)
	w.attr("enabled_protocol", "SMB")
	w.close()
	w.blank()
	r.ResourceTargets = append(r.ResourceTargets, "azapi_resource.files", "azurerm_storage_share.files")
	if days == 0 {
		st.notes = append(st.notes, fmt.Sprintf("the file share of %s is not backed up: backupDays is 0", o.Name))
		return
	}
	w.comment("A backup of the share every day, kept %d days.", days)
	w.open(`resource "azurerm_recovery_services_vault" "files"`)
	w.attr("name", fit(s.Stack+"-backups", 50))
	w.attr("location", expr("local.location"))
	w.attr("resource_group_name", expr("local.group"))
	w.attr("sku", "Standard")
	w.attr("storage_mode_type", "LocallyRedundant")
	w.attr("tags", expr("local.tags"))
	w.close()
	w.blank()
	w.open(`resource "azurerm_backup_policy_file_share" "files"`)
	w.attr("name", "daily")
	w.attr("resource_group_name", expr("local.group"))
	w.attr("recovery_vault_name", expr("azurerm_recovery_services_vault.files.name"))
	w.attr("timezone", "UTC")
	w.open("backup")
	w.attr("frequency", "Daily")
	w.attr("time", "03:00")
	w.close()
	w.open("retention_daily")
	w.attr("count", days)
	w.close()
	w.close()
	w.blank()
	w.open(`resource "azurerm_backup_container_storage_account" "files"`)
	w.attr("resource_group_name", expr("local.group"))
	w.attr("recovery_vault_name", expr("azurerm_recovery_services_vault.files.name"))
	w.attr("storage_account_id", expr("azapi_resource.files.id"))
	w.close()
	w.blank()
	w.open(`resource "azurerm_backup_protected_file_share" "files"`)
	w.attr("resource_group_name", expr("local.group"))
	w.attr("recovery_vault_name", expr("azurerm_recovery_services_vault.files.name"))
	w.attr("source_storage_account_id", expr("azapi_resource.files.id"))
	w.attr("source_file_share_name", expr("azurerm_storage_share.files.name"))
	w.attr("backup_policy_id", expr("azurerm_backup_policy_file_share.files.id"))
	w.attr("depends_on", []expr{"azurerm_backup_container_storage_account.files"})
	w.close()
	w.blank()
	r.ResourceTargets = append(r.ResourceTargets, "azurerm_recovery_services_vault.files", "azurerm_backup_policy_file_share.files",
		"azurerm_backup_container_storage_account.files", "azurerm_backup_protected_file_share.files")
}

// --- Apps.

// containerPort is the container port a Service port sends to: its target
// by number or by the name a container gives it, or the port itself.
func (st *stack) containerPort(d *deployment, p chart.PortablePort) (int, bool) {
	if p.Target == "" {
		return p.Port, true
	}
	if n, err := strconv.Atoi(p.Target); err == nil {
		return n, true
	}
	for _, c := range d.o.Workload.Containers {
		if n, ok := c.NamedPorts[p.Target]; ok {
			return n, true
		}
	}
	return 0, false
}

// ingress is an app's ingress: external and HTTPS only when an Ingress
// routes to it, internal with plain HTTP allowed otherwise, and each
// Service port other than 80 also exposed under its own number inside the
// environment.
func (st *stack) ingress(d *deployment) obj {
	if len(d.services) == 0 {
		return nil
	}
	svc := d.services[0]
	// The port requests from outside reach: the one the Ingress routes to.
	// Inside, the app's name answers on port 80 at that same port, so a
	// Service that also has a port 80 must be routed to there.
	if svc.ingressPort != 0 && svc.ingressPort != 80 {
		for _, p := range svc.ports {
			if p.Port == 80 {
				st.refuse("Service %s: an Ingress routes to its port %d, and it also has port 80, the one a container app takes requests on; route the Ingress to port 80", svc.name, svc.ingressPort)
				return nil
			}
		}
	}
	target, mapped := 0, map[int]int{}
	for i, p := range svc.ports {
		cp, ok := st.containerPort(d, p)
		if !ok {
			st.refuse("Service %s port %d sends to the port named %s, which no container of %s names", svc.name, p.Port, p.Target, d.o)
			return nil
		}
		if p.Port == 80 || p.Port == svc.ingressPort || (i == 0 && target == 0 && svc.ingressPort == 0) {
			target = cp
		}
		if p.Port != 80 {
			mapped[p.Port] = cp
		}
	}
	for cp := range d.extra {
		if was, ok := mapped[cp]; ok && was != cp {
			st.refuse("Service %s: a value calls it on port 80, which Differently gives the container's port %d, and the Service already uses port %d for its port %d", svc.name, cp, cp, was)
			return nil
		}
		mapped[cp] = cp
	}
	if len(mapped) > maxPorts {
		st.refuse("Service %s has %d ports besides 80, and a container app exposes at most %d more", svc.name, len(mapped), maxPorts)
		return nil
	}
	var ports []obj
	for _, p := range sortedInts(mapped) {
		ports = append(ports, obj{{"external", false}, {"targetPort", mapped[p]}, {"exposedPort", p}})
	}
	in := obj{
		{"external", d.public},
		{"targetPort", target},
		{"transport", "auto"},
		{"allowInsecure", !d.public},
	}
	if len(ports) > 0 {
		in = in.with("additionalPortMappings", ports)
	}
	traffic := []obj{{{"latestRevision", true}, {"weight", 100}}}
	if rev := st.s.Hold[d.app]; rev != "" {
		// The new revision starts with no traffic, and gets it once it is
		// healthy.
		traffic = []obj{{{"revisionName", rev}, {"weight", 100}}}
	}
	in = in.with("traffic", traffic)
	if domains := st.customDomains(d); len(domains) > 0 {
		in = in.with("customDomains", domains)
	}
	return in
}

func (st *stack) writeApp(w *hcl, r *Recipe, d *deployment) {
	wl := d.o.Workload
	if wl == nil {
		return
	}
	min, max, raised, err := scale(wl)
	if err != nil {
		st.refuse("%s %v", d.o, err)
		return
	}
	if raised {
		st.notes = append(st.notes, fmt.Sprintf("%s: its HorizontalPodAutoscaler allows 0 replicas, and on Container Apps a CPU scale rule keeps at least 1", d.o))
	}
	if wl.Recreate {
		// With the volume it is refused by the fit; without one the
		// overlap is said.
		st.notes = append(st.notes, fmt.Sprintf("%s: it says strategy: Recreate, and on Container Apps the old and the new revision run together while an update moves the traffic", d.o))
	}
	var rules []obj
	if a := wl.Autoscale; a != nil {
		rules = append(rules, obj{{"name", "cpu"}, {"custom", obj{
			{"type", "cpu"},
			{"metadata", obj{{"type", "Utilization"}, {"value", strconv.Itoa(a.CPU)}}},
		}}})
	}
	ingress := st.ingress(d)
	containers, secrets, volumes := st.containers(d.o, false)
	init, initSecrets, initVolumes := st.containers(d.o, true)
	secrets = mergeNames(secrets, initSecrets)
	volumes = mergeVolumes(volumes, initVolumes)
	config := obj{{"activeRevisionsMode", "Multiple"}, {"maxInactiveRevisions", 10}}
	if ingress != nil {
		config = config.with("ingress", ingress)
	}
	config = st.secretsAndRegistry(config, wl, secrets)
	scale := obj{{"minReplicas", min}, {"maxReplicas", max}}
	if len(rules) > 0 {
		scale = scale.with("rules", rules)
	}
	template := obj{}
	if len(init) > 0 {
		template = template.with("initContainers", init)
	}
	template = template.with("containers", containers).with("scale", scale)
	if len(volumes) > 0 {
		template = template.with("volumes", volumes)
	}
	address := "azapi_resource.app_" + d.app
	r.Apps = append(r.Apps, App{Name: d.app, Deployment: d.o.Name, Public: d.public, Ingress: ingress != nil, MinReplicas: min, MaxReplicas: max, Address: address})

	what := "no Service reaches it"
	switch {
	case d.public:
		what = "public, through its Ingress"
	case ingress != nil:
		what = "reached by the other apps by its name"
	}
	w.comment("%s: %s.", d.o, what)
	w.open(`resource "azapi_resource" "app_` + d.app + `"`)
	w.attr("type", appsAPI)
	w.attr("name", d.app)
	w.attr("parent_id", expr("local.group_id"))
	w.attr("location", expr("data.azurerm_container_app_environment.stack.location"))
	w.attr("tags", expr("local.tags"))
	st.writeIdentity(w)
	w.attr("body", obj{{"properties", obj{
		{"environmentId", expr("data.azurerm_container_app_environment.stack.id")},
		{"workloadProfileName", consumption},
		{"configuration", config},
		{"template", template},
	}}})
	w.attr("response_export_values", []string{"properties.configuration.ingress.fqdn", "properties.customDomainVerificationId", "properties.latestRevisionName", "properties.latestReadyRevisionName"})
	deps := []expr{"time_sleep.vault"}
	if r.Volume != nil {
		deps = append(deps, "azurerm_storage_share.files")
	}
	w.attr("depends_on", deps)
	w.close()
	w.blank()
}

func (st *stack) writeIdentity(w *hcl) {
	w.open("identity")
	w.attr("type", "UserAssigned")
	w.attr("identity_ids", []expr{"local.identity_id"})
	w.close()
}

// secretsAndRegistry adds the Key Vault references a workload reads and,
// when it pulls a private image, the registry's sign-in.
func (st *stack) secretsAndRegistry(config obj, wl *chart.PortableWorkload, secrets []string) obj {
	var registries []obj
	for _, pull := range wl.PullSecrets {
		reg := st.s.Registry
		if reg == nil || reg.Secret != pull {
			st.refuse("the chart pulls its images with Secret %s, which the stack's registry sign-in does not give; set registry.username and registry.password in the stack", pull)
			continue
		}
		st.used[RegistrySecret] = VaultSecret{Name: RegistrySecret}
		secrets = mergeNames(secrets, []string{RegistrySecret})
		registries = append(registries, obj{{"server", reg.Server}, {"username", reg.Username}, {"passwordSecretRef", RegistrySecret}})
	}
	if len(secrets) > 0 {
		var refs []obj
		for _, name := range secrets {
			// The version is what Key Vault answered. It goes into the address
			// as a string literal that quote writes, never between quotes of
			// its own, so no character in it can end the string or start an
			// expression.
			ref := name
			if v := st.s.SecretVersions[name]; v != "" {
				ref += "/" + v
			}
			refs = append(refs, obj{
				{"name", name},
				{"keyVaultUrl", expr("join(\"\", [azurerm_key_vault.stack.vault_uri, " + quote("secrets/"+ref) + "])")},
				{"identity", expr("local.identity_id")},
			})
		}
		config = config.with("secrets", refs)
	}
	if len(registries) > 0 {
		config = config.with("registries", registries)
	}
	return config
}

// containers translates a workload's containers, or its init containers,
// and says which Key Vault secrets and volumes they read.
func (st *stack) containers(o *chart.PortableObject, initial bool) (out []obj, secrets []string, volumes []obj) {
	list := o.Workload.Containers
	if initial {
		list = o.Workload.Init
	}
	scratch := 0
	for _, c := range list {
		env, used := st.env(o, c)
		secrets = mergeNames(secrets, used)
		co := obj{{"name", c.Name}, {"image", c.Image}}
		if c.WorkingDir != "" {
			st.refuse("%s, container %s: sets workingDir %s, and Container Apps has no setting for the directory a container starts in; set WORKDIR in the image, or run the stack on a cluster", o, c.Name, c.WorkingDir)
		}
		if len(c.Command) > 0 {
			co = co.with("command", st.rewriteAll(o, c, "command", c.Command))
		}
		if len(c.Args) > 0 {
			co = co.with("args", st.rewriteAll(o, c, "args", c.Args))
		}
		if len(env) > 0 {
			co = co.with("env", env)
		}
		if !initial {
			cpu, err := sizeOf(c.CPU, c.Memory)
			if err != nil {
				st.refuse("%s, container %s: %v", o, c.Name, err)
				continue
			}
			co = co.with("resources", obj{{"cpu", cpu}, {"memory", memoryOf(cpu)}})
			if o.Role == chart.RoleService {
				if probes := st.probes(o, c); len(probes) > 0 {
					co = co.with("probes", probes)
				}
			}
		}
		var mounts []obj
		for _, m := range c.Mounts {
			switch {
			case st.volume != nil && m.Source == "PersistentVolumeClaim "+st.volume.Name:
				mounts = append(mounts, withSubPath(obj{{"volumeName", "files"}, {"mountPath", m.Path}}, m))
				volumes = mergeVolumes(volumes, []obj{{{"name", "files"}, {"storageType", "AzureFile"}, {"storageName", fit("files-"+st.s.Stack, appNameLimit)}}})
			case m.Source == "emptyDir":
				// The pod's own name for the volume: an init container and
				// the one it prepares files for mount one emptyDir, and two
				// emptyDirs stay two.
				scratch++
				name := fit("scratch-"+m.Volume, appNameLimit)
				if m.Volume == "" {
					name = fmt.Sprintf("scratch-%d", scratch)
					if initial {
						name = fmt.Sprintf("init-scratch-%d", scratch)
					}
				}
				mounts = append(mounts, withSubPath(obj{{"volumeName", name}, {"mountPath", m.Path}}, m))
				volumes = mergeVolumes(volumes, []obj{{{"name", name}, {"storageType", "EmptyDir"}}})
			case strings.HasPrefix(m.Source, "Secret "):
				volume, mount, used, ok := st.secretVolume(o, c, m)
				if !ok {
					continue
				}
				secrets = mergeNames(secrets, used)
				mounts = append(mounts, mount)
				volumes = mergeVolumes(volumes, []obj{volume})
			default:
				st.refuse("%s, container %s: mounts %s at %s, which Differently has no Container Apps volume for", o, c.Name, m.Source, m.Path)
			}
		}
		if len(mounts) > 0 {
			co = co.with("volumeMounts", mounts)
		}
		out = append(out, co)
	}
	if !initial {
		if total, err := replicaCPU(o); err == nil && total > maxCPU {
			st.refuse("%s", tooBig(o, total))
		}
	}
	return out, secrets, volumes
}

// scale is the replicas a Deployment runs as a container app: its count,
// or its HorizontalPodAutoscaler's range. raised says the autoscaler
// allows 0 and the app keeps 1, since a CPU rule cannot wake an app that
// runs no replica. The error, said after the Deployment, is why it cannot
// run at all.
func scale(wl *chart.PortableWorkload) (min, max int, raised bool, err error) {
	min, max = 1, 1
	if wl.Replicas != nil {
		min, max = *wl.Replicas, *wl.Replicas
	}
	if min == 0 {
		return 0, 0, false, errors.New("asks for 0 replicas, and Container Apps would start one at the first request; leave the part out instead")
	}
	if a := wl.Autoscale; a != nil {
		min, max = a.Min, a.Max
		if min < 1 {
			min, raised = 1, true
		}
	}
	if max > 1000 {
		return 0, 0, false, fmt.Errorf("may run %d replicas, and a container app runs at most 1000", max)
	}
	return min, max, raised, nil
}

// replicaCPU is the vCPU one replica of o is given: each container's
// requests rounded up to an allowed share (sizeOf), summed. The replica
// gets twice that in GiB.
func replicaCPU(o *chart.PortableObject) (float64, error) {
	var total float64
	for _, c := range o.Workload.Containers {
		cpu, err := sizeOf(c.CPU, c.Memory)
		if err != nil {
			return 0, fmt.Errorf("%s, container %s: %v", o, c.Name, err)
		}
		total += cpu
	}
	return total, nil
}

// tooBig says that o asks for more than one container app is given.
func tooBig(o *chart.PortableObject, total float64) string {
	return fmt.Sprintf("%s asks for %s vCPU and %s across its containers, rounded up to Container Apps' sizes, and a container app on the Consumption profile has at most 4 vCPU and 8Gi", o, strconv.FormatFloat(total, 'f', -1, 64), memoryOf(total))
}

// env is a container's variables: the ConfigMaps and Secrets it takes
// whole, then its own, which win, as Kubernetes orders them. A Secret's
// key becomes a reference to its Key Vault secret; a ConfigMap's value is
// written in. Values that address one of the chart's Services are given the
// form Container Apps answers on.
func (st *stack) env(o *chart.PortableObject, c chart.PortableContainer) ([]obj, []string) {
	type entry struct {
		value  string
		secret string
	}
	order := []string{}
	vars := map[string]entry{}
	set := func(name string, e entry) {
		if _, ok := vars[name]; !ok {
			order = append(order, name)
		}
		vars[name] = e
	}
	ref := func(secret, key string) string {
		name := SecretName(secret, key)
		st.used[name] = VaultSecret{Name: name, Secret: secret, Key: key}
		return name
	}
	for _, from := range c.EnvFrom {
		kind, name, _ := strings.Cut(from, " ")
		switch kind {
		case "ConfigMap":
			values, ok := st.configs[name]
			if !ok {
				st.refuse("%s, container %s: takes ConfigMap %s, which the chart does not render", o, c.Name, name)
				continue
			}
			for _, k := range sortedKeys(values) {
				set(c.EnvPrefix[from]+k, entry{value: values[k]})
			}
		case "Secret":
			keys, ok := st.secrets[name]
			if !ok {
				st.refuse("%s, container %s: takes Secret %s, which is not one Differently writes for the stack", o, c.Name, name)
				continue
			}
			for _, k := range keys {
				set(c.EnvPrefix[from]+k, entry{secret: ref(name, k)})
			}
		}
	}
	for _, e := range c.Env {
		switch {
		case e.Secret != "":
			if !contains(st.secrets[e.Secret], e.Key) {
				st.refuse("%s, container %s: takes %s from key %s of Secret %s, which is not one Differently writes for the stack", o, c.Name, e.Name, e.Key, e.Secret)
				continue
			}
			set(e.Name, entry{secret: ref(e.Secret, e.Key)})
		case e.ConfigMap != "":
			values, ok := st.configs[e.ConfigMap]
			v, has := values[e.Key]
			if !ok || !has {
				st.refuse("%s, container %s: takes %s from key %s of ConfigMap %s, which the chart does not render", o, c.Name, e.Name, e.Key, e.ConfigMap)
				continue
			}
			set(e.Name, entry{value: v})
		default:
			set(e.Name, entry{value: e.Value})
		}
	}
	if _, ok := vars["AZURE_CLIENT_ID"]; !ok {
		// What the Azure SDKs, and the S3 gateway, take the stack's
		// identity by.
		set("AZURE_CLIENT_ID", entry{value: st.s.Identity.ClientID})
	}
	var out []obj
	var secrets []string
	for _, name := range order {
		e := vars[name]
		if e.secret != "" {
			out = append(out, obj{{"name", name}, {"secretRef", e.secret}})
			secrets = mergeNames(secrets, []string{e.secret})
			continue
		}
		out = append(out, obj{{"name", name}, {"value", st.rewrite(o, c, "env "+name, e.value)}})
	}
	return out, secrets
}

// probes translates a container's probes. Container Apps checks over HTTP
// or TCP only, and waits for at most 10 failures in a row, so a probe that
// waits for more checks less often and waits as long.
func (st *stack) probes(o *chart.PortableObject, c chart.PortableContainer) []obj {
	var out []obj
	for _, p := range c.Checks {
		if p.How != "http" && p.How != "tcp" {
			how := p.How
			if how == "" {
				how = "a kind Differently does not know"
			}
			st.refuse("%s, container %s: its %s probe is %s, and Container Apps checks a container over HTTP or TCP only", o, c.Name, p.Kind, how)
			continue
		}
		if p.Port == 0 {
			st.refuse("%s, container %s: its %s probe asks a port the container does not have", o, c.Name, p.Kind)
			continue
		}
		period, failures := orDefault(p.PeriodSeconds, 10), orDefault(p.FailureThreshold, 3)
		if failures > probeFailures {
			period = (period*failures + probeFailures - 1) / probeFailures
			failures = probeFailures
		}
		if p.InitialDelaySeconds > 60 {
			st.notes = append(st.notes, fmt.Sprintf("%s, container %s: its %s probe waits %ds before the first check, and Container Apps waits at most 60s", o, c.Name, p.Kind, p.InitialDelaySeconds))
		}
		po := obj{{"type", strings.ToUpper(p.Kind[:1]) + p.Kind[1:]}}
		if p.How == "http" {
			scheme := strings.ToUpper(p.Scheme)
			if scheme == "" {
				scheme = "HTTP"
			}
			po = po.with("httpGet", obj{{"path", orSlash(p.Path)}, {"port", p.Port}, {"scheme", scheme}})
		} else {
			po = po.with("tcpSocket", obj{{"port", p.Port}})
		}
		po = po.with("initialDelaySeconds", clamp(p.InitialDelaySeconds, 0, 60)).
			with("periodSeconds", clamp(period, 1, 240)).
			with("timeoutSeconds", clamp(orDefault(p.TimeoutSeconds, 1), 1, 240)).
			with("failureThreshold", failures)
		out = append(out, po)
	}
	return out
}

// --- Jobs.

func (st *stack) writeJobs(w *hcl, r *Recipe) {
	for i := range st.p.Objects {
		o := &st.p.Objects[i]
		if o.Workload == nil || (o.Role != chart.RoleMigration && o.Role != chart.RoleSchedule) {
			continue
		}
		if o.Role == chart.RoleSchedule && o.Workload.Suspended {
			// A schedule cannot be paused here, and a job's trigger cannot
			// change once made: a suspended CronJob has no job until the
			// chart stops suspending it.
			w.comment("%s is suspended (suspend: true): Container Apps cannot pause a schedule, so its job is made once the chart no longer suspends it.", o)
			w.blank()
			continue
		}
		name := fit(o.Name, appNameLimit)
		containers, secrets, volumes := st.containers(o, false)
		init, initSecrets, initVolumes := st.containers(o, true)
		secrets = mergeNames(secrets, initSecrets)
		volumes = mergeVolumes(volumes, initVolumes)
		config := obj{{"replicaTimeout", jobTimeout}, {"replicaRetryLimit", 0}}
		once := obj{{"parallelism", 1}, {"replicaCompletionCount", 1}}
		address := "azapi_resource.job_" + name
		job := Job{Name: name, From: o.String(), Address: address}
		if o.Role == chart.RoleMigration {
			config = append(obj{{"triggerType", "Manual"}}, config...).with("manualTriggerConfig", once)
			w.comment("%s, the migration: started by Differently and waited for before the apps change.", o)
		} else {
			job.Schedule = o.Workload.Schedule
			config = append(obj{{"triggerType", "Schedule"}}, config...).with("scheduleTriggerConfig", append(obj{{"cronExpression", o.Workload.Schedule}}, once...))
			w.comment("%s: on its schedule, in UTC.", o)
			if zone := o.Workload.TimeZone; zone != "" && zone != "UTC" && zone != "Etc/UTC" {
				st.notes = append(st.notes, fmt.Sprintf("%s: the chart reads its schedule %q in %s (timeZone), and Container Apps reads a job's schedule in UTC", o, o.Workload.Schedule, zone))
			}
		}
		config = st.secretsAndRegistry(config, o.Workload, secrets)
		template := obj{}
		if len(init) > 0 {
			template = template.with("initContainers", init)
		}
		template = template.with("containers", containers)
		if len(volumes) > 0 {
			template = template.with("volumes", volumes)
		}
		w.open(`resource "azapi_resource" "job_` + name + `"`)
		w.attr("type", jobsAPI)
		w.attr("name", name)
		w.attr("parent_id", expr("local.group_id"))
		w.attr("location", expr("data.azurerm_container_app_environment.stack.location"))
		w.attr("tags", expr("local.tags"))
		st.writeIdentity(w)
		w.attr("body", obj{{"properties", obj{
			{"environmentId", expr("data.azurerm_container_app_environment.stack.id")},
			{"workloadProfileName", consumption},
			{"configuration", config},
			{"template", template},
		}}})
		deps := []expr{"time_sleep.vault"}
		if r.Volume != nil {
			deps = append(deps, "azurerm_storage_share.files")
		}
		w.attr("depends_on", deps)
		w.close()
		w.blank()
		if o.Role == chart.RoleMigration {
			if r.Migration != nil {
				st.refuse("%s: the chart has another migration, %s, and Differently runs one before an update", o, r.Migration.From)
				continue
			}
			r.Migration = &job
			r.ResourceTargets = append(r.ResourceTargets, address)
		} else {
			r.Schedules = append(r.Schedules, job)
		}
	}
}

// --- Public hosts.

// customDomains are an app's hosts whose DNS records are there: bound to
// their managed certificate once it exists, added unbound before, as Azure
// asks a host to be added to an app before it issues the certificate.
func (st *stack) customDomains(d *deployment) []obj {
	var out []obj
	for _, route := range st.routeList() {
		if route.App == d.app && route.Ready {
			out = append(out, domainBinding(route))
		}
	}
	return out
}

// domainBinding is a host as an app or a route configuration takes it:
// without a certificate until the managed one exists, then bound to it.
func domainBinding(route Route) obj {
	if route.Bound {
		return obj{{"name", route.Host}, {"bindingType", "SniEnabled"}, {"certificateId", expr(certificateAddress(route.Host) + ".id")}}
	}
	return obj{{"name", route.Host}, {"bindingType", "Disabled"}}
}

func certificateAddress(host string) string {
	return "azapi_resource.certificate_" + strings.ReplaceAll(host, ".", "_")
}

func routesAddress(host string) string {
	return "azapi_resource.routes_" + strings.ReplaceAll(host, ".", "_")
}

// routeList is every public host and what takes it, sorted.
func (st *stack) routeList() []Route {
	state := map[string]Host{}
	for _, h := range st.s.Hosts {
		state[h.Name] = h
	}
	var out []Route
	for _, name := range sortedKeys(st.hosts) {
		h := st.hosts[name]
		state := state[name]
		route := Route{Host: name, Apex: strings.Count(name, ".") == 1, Ready: state.Ready, Bound: state.Ready && state.Bound}
		if d := h.app(); d != nil {
			route.App = d.app
		} else {
			route.Config = RouteConfigName(st.s.Stack, name)
			for _, r := range h.rules {
				route.Paths = append(route.Paths, RoutePath{Path: r.path, Exact: r.exact, App: r.svc.to.app})
			}
		}
		out = append(out, route)
	}
	return out
}

// writeRouteConfigs writes a route configuration for each host whose
// paths go to more than one app: its rules in order, each to the app that
// runs the Service, and the host once its DNS records are there. While a
// new revision starts, a rule sends to the revision serving, as the app's
// own traffic does.
func (st *stack) writeRouteConfigs(w *hcl, r *Recipe) {
	addresses := map[string]string{}
	for _, a := range r.Apps {
		addresses[a.Name] = a.Address
	}
	for _, route := range r.Routes {
		if route.Config == "" {
			continue
		}
		var rules []obj
		for _, p := range route.Paths {
			match := obj{{"pathSeparatedPrefix", p.Path}}
			switch {
			case p.Exact:
				match = obj{{"path", p.Path}}
			case p.Path == "/":
				match = obj{{"prefix", "/"}}
			}
			match = match.with("caseSensitive", true)
			target := obj{{"containerApp", expr(addresses[p.App] + ".name")}}
			if rev := st.s.Hold[p.App]; rev != "" {
				target = target.with("revision", rev)
			}
			what := p.Path
			if p.Exact {
				what += " exactly"
			} else if p.Path != "/" {
				what += " and below"
			} else {
				what = "every other path"
			}
			rules = append(rules, obj{{"description", fmt.Sprintf("%s: %s to app %s", route.Host, what, p.App)}, {"routes", []obj{{{"match", match}}}}, {"targets", []obj{target}}})
		}
		domains := []obj{}
		if route.Ready {
			domains = append(domains, domainBinding(route))
		}
		w.comment("Host %s: its paths go to their apps, the first rule that matches winning.", route.Host)
		w.open(`resource "azapi_resource" "` + strings.TrimPrefix(routesAddress(route.Host), "azapi_resource.") + `"`)
		w.attr("type", routesAPI)
		w.attr("name", route.Config)
		w.attr("parent_id", expr("data.azurerm_container_app_environment.stack.id"))
		w.attr("body", obj{{"properties", obj{{"customDomains", domains}, {"rules", rules}}}})
		w.close()
		w.blank()
	}
}

func (st *stack) writeDomains(w *hcl, r *Recipe) {
	for _, route := range r.Routes {
		if !route.Ready {
			continue
		}
		validation, on, after := "CNAME", "app "+route.App, "azapi_resource.app_"+route.App
		if route.ARecord() {
			validation = "HTTP"
		}
		if route.Config != "" {
			on, after = "route configuration "+route.Config, routesAddress(route.Host)
		}
		w.comment("The managed certificate for %s, on %s.", route.Host, on)
		w.open(`resource "azapi_resource" "` + strings.TrimPrefix(certificateAddress(route.Host), "azapi_resource.") + `"`)
		w.attr("type", certificatesAPI)
		w.attr("name", fit("cert-"+route.Host, 60))
		w.attr("parent_id", expr("data.azurerm_container_app_environment.stack.id"))
		w.attr("location", expr("data.azurerm_container_app_environment.stack.location"))
		w.attr("tags", expr("local.tags"))
		w.attr("body", obj{{"properties", obj{{"subjectName", route.Host}, {"domainControlValidation", validation}}}})
		if !route.Bound {
			w.comment("Azure issues it only for a host already added to %s.", on)
			w.attr("depends_on", []expr{expr(after)})
		}
		w.close()
		w.blank()
	}
}

func (st *stack) writeOutputs(w *hcl, r *Recipe) {
	w.open(`output "apps"`)
	w.raw(w.indent() + "value = {\n")
	for _, a := range r.Apps {
		out := a.Address + ".output.properties"
		w.raw(fmt.Sprintf("%s  %s = {\n", w.indent(), quote(a.Name)))
		w.raw(fmt.Sprintf("%s    fqdn         = try(%s.configuration.ingress.fqdn, \"\")\n", w.indent(), out))
		w.raw(fmt.Sprintf("%s    verification = try(%s.customDomainVerificationId, \"\")\n", w.indent(), out))
		w.raw(fmt.Sprintf("%s    latest       = try(%s.latestRevisionName, \"\")\n", w.indent(), out))
		w.raw(fmt.Sprintf("%s    ready        = try(%s.latestReadyRevisionName, \"\")\n", w.indent(), out))
		w.raw(w.indent() + "  }\n")
	}
	w.raw(w.indent() + "}\n")
	w.close()
	w.blank()
	w.open(`output "environment"`)
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  id             = data.azurerm_container_app_environment.stack.id\n")
	w.raw(w.indent() + "  default_domain = data.azurerm_container_app_environment.stack.default_domain\n")
	w.raw(w.indent() + "  static_ip      = data.azurerm_container_app_environment.stack.static_ip_address\n")
	w.raw(w.indent() + "  verification   = data.azurerm_container_app_environment.stack.custom_domain_verification_id\n")
	w.raw(w.indent() + "}\n")
	w.close()
	w.blank()
	w.open(`output "vault"`)
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  name = azurerm_key_vault.stack.name\n")
	w.raw(w.indent() + "  uri  = azurerm_key_vault.stack.vault_uri\n")
	w.raw(w.indent() + "}\n")
	w.close()
	w.blank()
	w.open(`output "certificates"`)
	ready := 0
	for _, route := range r.Routes {
		if route.Ready {
			ready++
		}
	}
	if ready == 0 {
		w.attr("value", obj{})
	} else {
		w.raw(w.indent() + "value = {\n")
		width := 0
		for _, route := range r.Routes {
			if route.Ready {
				width = max(width, len(quote(route.Host)))
			}
		}
		for _, route := range r.Routes {
			if route.Ready {
				w.raw(fmt.Sprintf("%s  %-*s = %s.id\n", w.indent(), width, quote(route.Host), certificateAddress(route.Host)))
			}
		}
		w.raw(w.indent() + "}\n")
	}
	w.close()
}

// --- Values that address a Service.
//
// Apps in one environment reach each other by name: http://NAME:PORT keeps
// working, through the app's ingress on port 80 or its additional port.
// What does not resolve on Container Apps is a Service's long form,
// NAME.NAMESPACE, NAME.NAMESPACE.svc and NAME.NAMESPACE.svc.cluster.local,
// which becomes NAME. And a public app answers plain HTTP on port 80 with a
// redirect to HTTPS, which a call by name cannot follow, so a call to it on
// port 80 goes to the container's own port instead, exposed under that
// number.

var (
	hostToken = regexp.MustCompile(`[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*`)
	portNext  = regexp.MustCompile(`^:([0-9]+)`)
	schemeEnd = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*)://$`)
)

// serviceOf says which Service a host names, and whether in a long form.
func (st *stack) serviceOf(host string) (*service, bool) {
	h := strings.ToLower(host)
	if s := st.services[h]; s != nil {
		return s, false
	}
	for _, suffix := range []string{".svc.cluster.local", ".svc", ""} {
		if rest, ok := strings.CutSuffix(h, "."+st.p.Namespace+suffix); ok && st.services[rest] != nil {
			return st.services[rest], true
		}
	}
	return nil, false
}

func (st *stack) rewriteAll(o *chart.PortableObject, c chart.PortableContainer, what string, values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = st.rewrite(o, c, fmt.Sprintf("%s[%d]", what, i), v)
	}
	return out
}

// rewrite gives one value the form Container Apps answers on.
func (st *stack) rewrite(o *chart.PortableObject, c chart.PortableContainer, where, value string) string {
	var b strings.Builder
	last := 0
	for _, loc := range hostToken.FindAllStringIndex(value, -1) {
		host := value[loc[0]:loc[1]]
		svc, long := st.serviceOf(host)
		if svc == nil || svc.to == nil {
			continue
		}
		before, after := value[:loc[0]], value[loc[1]:]
		short := strings.HasSuffix(before, "//") || strings.HasSuffix(before, "@") || portNext.MatchString(after) || (before == "" && after == "")
		if !long && !short {
			continue
		}
		b.WriteString(value[last:loc[0]])
		b.WriteString(svc.name)
		last = loc[1]
		if !svc.public {
			continue
		}
		port, explicit := 0, false
		if m := portNext.FindStringSubmatch(after); m != nil {
			port, _ = strconv.Atoi(m[1])
			explicit = true
		} else if m := schemeEnd.FindStringSubmatch(before); m != nil {
			switch strings.ToLower(m[1]) {
			case "http", "ws":
				port = 80
			}
		}
		if port != 80 {
			continue
		}
		cp := 0
		for _, p := range svc.ports {
			if p.Port == 80 {
				cp, _ = st.containerPort(svc.to, p)
			}
		}
		if cp == 0 || cp == 80 {
			st.refuse("%s, container %s, %s: %q calls Service %s on port 80, and on Container Apps a public app answers plain HTTP there with a redirect to HTTPS; give its container a port other than 80", o, c.Name, where, value, svc.name)
			continue
		}
		svc.to.extra[cp] = true
		fmt.Fprintf(&b, ":%d", cp)
		if explicit {
			last += len(":80")
		}
	}
	b.WriteString(value[last:])
	return b.String()
}

// --- Small helpers.

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedInts[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func mergeNames(a, b []string) []string {
	for _, s := range b {
		if !contains(a, s) {
			a = append(a, s)
		}
	}
	sort.Strings(a)
	return a
}

// secretVolume is a Secret mounted as files, such as a need's certificate
// authority: a Secret volume of the app's own secrets, each a Key Vault
// reference, every file at the path the chart gives it. A Secret
// Differently does not write is refused, as it is for variables.
func (st *stack) secretVolume(o *chart.PortableObject, c chart.PortableContainer, m chart.PortableMount) (volume, mount obj, used []string, ok bool) {
	secret := strings.TrimPrefix(m.Source, "Secret ")
	keys, written := st.secrets[secret]
	if !written {
		st.refuse("%s, container %s: mounts Secret %s at %s, which is not one Differently writes for the stack", o, c.Name, secret, m.Path)
		return nil, nil, nil, false
	}
	files := m.Files
	if len(files) == 0 {
		if m.SubPath != "" {
			st.refuse("%s, container %s: mounts %s of Secret %s at %s, and no key of it is a file of that name: mount one key's file, or the whole Secret", o, c.Name, m.SubPath, secret, m.Path)
			return nil, nil, nil, false
		}
		// Every key, each a file named after it.
		for _, k := range keys {
			files = append(files, chart.PortableFile{Key: k, Path: path.Join(m.Path, k)})
		}
	}
	dir, sub := m.Path, ""
	if m.SubPath != "" {
		// One key mounted at a file's path (subPath), which the portable
		// form gives at the mount's path: the volume holds it under its
		// file name, and the mount takes that file alone.
		sub = path.Base(m.Path)
	}
	var items []obj
	for _, f := range files {
		if !contains(keys, f.Key) {
			st.refuse("%s, container %s: mounts key %s of Secret %s, which is not one Differently writes for the stack", o, c.Name, f.Key, secret)
			return nil, nil, nil, false
		}
		rel := sub
		if rel == "" {
			// Paths in the container, so path, never the host's filepath.
			folder := strings.TrimSuffix(path.Clean(dir), "/") + "/"
			rel = strings.TrimPrefix(path.Clean(f.Path), folder)
			if rel == path.Clean(f.Path) || rel == "" {
				st.refuse("%s, container %s: mounts key %s of Secret %s at %s, outside the mount's folder %s", o, c.Name, f.Key, secret, f.Path, dir)
				return nil, nil, nil, false
			}
		}
		name := SecretName(secret, f.Key)
		st.used[name] = VaultSecret{Name: name, Secret: secret, Key: f.Key}
		used = mergeNames(used, []string{name})
		items = append(items, obj{{"secretRef", name}, {"path", rel}})
	}
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "%v=%v;", it[0].v, it[1].v)
	}
	vname := fit("secret-"+secret, 24) + "-" + sum(b.String(), 6)
	volume = obj{{"name", vname}, {"storageType", "Secret"}, {"secrets", items}}
	mount = obj{{"volumeName", vname}, {"mountPath", m.Path}}
	if sub != "" {
		mount = mount.with("subPath", sub)
	}
	return volume, mount, used, true
}

// withSubPath mounts one file or folder of a volume, when the chart asks
// for one (subPath): the rest of the volume stays out of the container.
func withSubPath(mount obj, m chart.PortableMount) obj {
	if m.SubPath == "" {
		return mount
	}
	return mount.with("subPath", m.SubPath)
}

func mergeVolumes(a, b []obj) []obj {
	for _, v := range b {
		name := v[0].v.(string)
		dup := false
		for _, have := range a {
			dup = dup || have[0].v.(string) == name
		}
		if !dup {
			a = append(a, v)
		}
	}
	return a
}

func orDefault(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}

func clamp(n, lo, hi int) int {
	switch {
	case n < lo:
		return lo
	case n > hi:
		return hi
	}
	return n
}

func orSlash(s string) string {
	if s == "" {
		return "/"
	}
	return s
}
