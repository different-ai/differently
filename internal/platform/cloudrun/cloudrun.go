// Package cloudrun turns a chart's portable form into the OpenTofu or
// Terraform configuration that runs it on Google Cloud Run
// (docs/stacks/platforms.md). It decides what each rendered object becomes
// and writes it; it runs nothing. cmd/differently's cloud-run platform
// plans and applies what it writes, writes the secrets' values, runs the
// migration and moves the traffic.
//
// What each object becomes:
//
//   - A Deployment is a Cloud Run service, with Direct VPC egress into the
//     target's network for all of its traffic. One an Ingress reaches takes
//     requests from the stack's load balancer only; every other takes
//     internal requests only. The invoker IAM check is off on both: the
//     ingress setting is what keeps others out, and the stack's services
//     call each other without tokens, as they do in a cluster.
//   - A Service is that Cloud Run service's own internal address: the
//     values that name it are rewritten to it (chart.Rewrite).
//   - The Ingresses are one external Application Load Balancer: one URL map
//     routing every host through a serverless network endpoint group per
//     service, and one Google-managed certificate for every host.
//   - The migration Job is a Cloud Run job, and each CronJob a Cloud Run job
//     that Cloud Scheduler starts.
//   - Each key of each Secret is a Secret Manager secret, created here with
//     no version; its values are written apart, never through Terraform.
//     The configuration keeps the secret of a key no container reads only
//     while Settings.Keep names it, and destroys any other: for good,
//     since Secret Manager keeps no deleted secret, every version gone.
//   - An image on a registry Cloud Run cannot pull from goes through an
//     Artifact Registry remote repository in front of that registry.
//   - A claim one pod writes is a Filestore share over NFS, backed up daily;
//     a claim several pods share is a Cloud Storage bucket.
//   - Every service and job runs as the stack's one identity, whatever
//     ServiceAccount the chart names.
package cloudrun

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// GoogleProvider is the provider the recipe is written for: the one the
// needs' recipes pin.
const GoogleProvider = "~> 7.46"

// ToolFloor is the oldest OpenTofu or Terraform the recipe works with.
const ToolFloor = "1.11.1"

// DefaultBackupDays is how long a Filestore share's daily backups are kept
// when the stack does not say.
const DefaultBackupDays = 7

// MaxBackupDays is the longest the stack may ask them kept.
const MaxBackupDays = 90

// Settings are what the recipe needs beyond the chart: where the stack runs
// and what it runs as.
type Settings struct {
	Installation, Target, Stack string
	// Project is the project's ID, ProjectNumber its number, which every
	// Cloud Run service's address carries.
	Project, ProjectNumber string
	// Region is where the services, jobs and secrets are; Zone is where a
	// Filestore share is, since a basic instance is zonal.
	Region, Zone string
	// Network and Subnet are the VPC network and the subnet in Region that
	// Direct VPC egress uses: names or self links.
	Network, Subnet string
	// Identity is the email of the stack's one service account, which the
	// stack's needs make (one per stack).
	Identity string
	// Chart, Version and Source are what is deployed, kept on every
	// revision and execution as annotations.
	Chart, Version, Source string
	// Registry is the stack's sign-in to a private registry, nil for none.
	Registry *Registry
	// SecretKeys are the keys of each Secret, by its name: what Differently
	// writes into the stack's Secrets, and what the chart renders into its
	// own. A container that reads a whole Secret gets these keys.
	SecretKeys map[string][]string
	// SecretVersions are the version of each secret the services and jobs
	// read, by its ID. A secret with none reads "latest", which only a
	// preview made before anything was written does.
	SecretVersions map[string]string
	// Keep are keys of Secrets, by the Secret's name, whose secrets stay
	// whether a container reads them or not: every key whose secret
	// Differently made, of a Secret the description has or no longer
	// has, until it takes one away. Without them the configuration would
	// destroy a key's secret for good, every version with it, as soon as
	// no container named it, before the services move.
	Keep map[string][]string
	// Images are the reference each image of the chart is deployed as,
	// name@sha256:…, by the reference the chart renders. Cloud Run runs an
	// image by its digest only: one missing here is refused.
	Images map[string]string
	// BackupDays is how long each Filestore share's daily backups are kept;
	// 0 keeps none.
	BackupDays int
}

// Registry is a stack's sign-in to a private registry. Only the user name
// is here: the password is a secret, written apart.
type Registry struct {
	Host, Username string
}

// Recipe is what the translation makes.
type Recipe struct {
	// Main is main.tf.
	Main []byte
	// Services, Jobs, Secrets and Volumes are what main.tf makes, for the
	// platform to act on and diff to show.
	Services []Service
	Jobs     []Job
	Secrets  []Secret
	Volumes  []Volume
	// Repositories are the Artifact Registry remote repositories, by the
	// registry each stands in front of.
	Repositories map[string]string
	// Hosts are the names the load balancer answers, which must point at its
	// address; none when no Ingress is rendered. A URL map needs a service
	// for what it does not name, where a cluster answers 404: OtherHosts is
	// the service a request for any other name reaches, "" with no host.
	Hosts      []string
	OtherHosts string
	// APIs are the Google Cloud APIs the recipe uses, which must be on
	// before it is applied.
	APIs []string
	// SecretTargets are applied first: the secrets and who may read them, so
	// the values can be written before anything reads them.
	SecretTargets []string
	// ResourceTargets are what the rollout's first step applies: everything
	// but the services, which keep their revision until the migration ran.
	ResourceTargets []string
	// Notes are worth knowing and change nothing.
	Notes []string
}

// Service is one Cloud Run service.
type Service struct {
	// Name is the Cloud Run service; Workload the Deployment it runs.
	Name, Workload string
	// Public says an Ingress reaches it, through the load balancer.
	Public bool
	// Host is its internal address's host.
	Host string
	// Min and Max are its instances; Autoscaled says they are an
	// autoscaler's, not the replicas.
	Min, Max   int
	Autoscaled bool
	// CPU and MemoryMiB are what one instance is billed for: its
	// containers' sizes as Cloud Run takes them, summed.
	CPU, MemoryMiB int
}

// cloudRunCPU is the CPU use Cloud Run scales a service to keep.
const cloudRunCPU = 60

// Job is one Cloud Run job.
type Job struct {
	Name, Workload string
	// Migration says it is the migration, run before the services change.
	Migration bool
	// Schedule is a CronJob's, "" for the migration, and TimeZone the zone
	// it is read in.
	Schedule, TimeZone string
	// Suspended says the CronJob is suspended: its scheduler job is paused.
	Suspended bool
}

// Secret is one Secret Manager secret: one key of one of the stack's
// Secrets, or the password of the registry a remote repository signs in to.
type Secret struct {
	ID string
	// Secret and Key are the Kubernetes Secret and key it holds.
	Secret, Key string
	// Registry is the registry whose password it holds instead.
	Registry string
	// Kept says only Settings.Keep names it: no container reads it, so
	// nothing writes it, and the configuration only keeps it.
	Kept bool
}

// Volume is where one claim's files are.
type Volume struct {
	Claim string
	// Storage is chart.CloudRunFilestore or chart.CloudRunBucket.
	Storage string
	// Name is the Filestore instance or the bucket.
	Name string
	// CapacityGiB is the Filestore share's size.
	CapacityGiB int
	// BackupDays is how long its daily backups are kept.
	BackupDays int
}

var (
	projectRE = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	numberRE  = regexp.MustCompile(`^[0-9]{1,20}$`)
	regionRE  = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	zoneRE    = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+-[a-z]$`)
	emailRE   = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z0-9.-]+\.iam\.gserviceaccount\.com$`)
	stackRE   = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
	// expansion is Kubernetes's $(NAME), which it fills from the
	// container's variables and Cloud Run does not.
	expansion = regexp.MustCompile(`\$\(([A-Za-z_][A-Za-z0-9_]*)\)`)
)

func (s Settings) check() error {
	var problems []string
	for _, f := range []struct {
		what, value string
		re          *regexp.Regexp
	}{
		{"stack", s.Stack, stackRE}, {"project", s.Project, projectRE}, {"project number", s.ProjectNumber, numberRE},
		{"region", s.Region, regionRE}, {"zone", s.Zone, zoneRE}, {"identity", s.Identity, emailRE},
	} {
		if !f.re.MatchString(f.value) {
			problems = append(problems, fmt.Sprintf("the %s %q is not one Google Cloud takes", f.what, f.value))
		}
	}
	if !strings.HasPrefix(s.Zone, s.Region+"-") {
		problems = append(problems, fmt.Sprintf("the zone %s is not in the region %s", s.Zone, s.Region))
	}
	if s.Network == "" || s.Subnet == "" {
		problems = append(problems, "the network and the subnet for Direct VPC egress are not known")
	}
	if s.BackupDays < 0 || s.BackupDays > MaxBackupDays {
		problems = append(problems, fmt.Sprintf("storage.backupDays is %d: keep backups 0 to %d days", s.BackupDays, MaxBackupDays))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// Host is a Cloud Run service's internal address, without its scheme: what
// {NAME} in a rewrite stands for.
func Host(service, projectNumber, region string) string {
	return service + "-" + projectNumber + "." + region + ".run.app"
}

// translation is one Translate call's work.
type translation struct {
	p *chart.Portable
	s Settings
	r *Recipe
	// problems are why the chart cannot run as rendered: all of them, so a
	// person fixes them in one go.
	problems []string

	objects map[string]*chart.PortableObject // "Kind Name"
	// runName is the Cloud Run service of each Deployment, by "Deployment
	// NAME"; behind each Service is one of them.
	runName map[string]string
	behind  map[string]string // Service name → "Deployment NAME"
	// rewrites are what Cloud Run makes of each value that names a Service,
	// by where it is and what it was.
	rewrites map[[2]string]string
	// secretIDs are the secrets, by Secret and key.
	secretIDs map[[2]string]string
	// unpinned are the images with no digest, each refused once.
	unpinned map[string]bool
	// repos are the remote repositories, by registry host.
	repos map[string]string
	// volumes are the claims' volumes, by claim.
	volumes map[string]*Volume
	apis    map[string]bool
}

// problem records why the chart cannot run, once: the recipe is walked
// more than once.
func (t *translation) problem(format string, a ...any) {
	if p := fmt.Sprintf(format, a...); !slices.Contains(t.problems, p) {
		t.problems = append(t.problems, p)
	}
}

// Translate writes the recipe that runs a chart's portable form on Cloud
// Run. An error names every object or value it cannot run, one per line.
func Translate(p *chart.Portable, s Settings) (*Recipe, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	fit := p.Fit(platform.CloudRun)
	if !fit.Runs {
		return nil, errors.New(strings.Join(append([]string{"the chart cannot run on Cloud Run:"}, fit.Reasons...), "\n"))
	}
	t := &translation{p: p, s: s, r: &Recipe{Repositories: map[string]string{}}, objects: map[string]*chart.PortableObject{},
		runName: map[string]string{}, behind: map[string]string{}, rewrites: map[[2]string]string{}, secretIDs: map[[2]string]string{}, unpinned: map[string]bool{},
		repos: map[string]string{}, volumes: map[string]*Volume{}, apis: map[string]bool{"run.googleapis.com": true, "compute.googleapis.com": true}}
	// What the chart's check notes for Cloud Run, which a person who never
	// ran chart check reads here: what a volume becomes and costs, and what
	// may not keep its files there.
	t.r.Notes = append(t.r.Notes, fit.Notes...)
	for i := range p.Objects {
		o := &p.Objects[i]
		t.objects[o.String()] = o
	}
	t.addresses()
	t.fillRewrites()
	t.claims()
	t.services()
	t.jobs()
	t.hosts()
	t.collect()
	for _, name := range slices.Sorted(maps.Keys(s.Keep)) {
		for _, key := range slices.Sorted(slices.Values(s.Keep[name])) {
			t.keep(name, key)
		}
	}
	t.r.Main = []byte(t.render())
	if len(t.problems) > 0 {
		return nil, errors.New(strings.Join(append([]string{"the chart cannot run on Cloud Run as rendered:"}, t.problems...), "\n"))
	}
	t.r.ResourceTargets = append(slices.Clone(t.r.SecretTargets), t.r.ResourceTargets...)
	for api := range t.apis {
		t.r.APIs = append(t.r.APIs, api)
	}
	sort.Strings(t.r.APIs)
	return t.r, nil
}

// collect reads every container once before anything is written: the
// secrets it reads and the registries its images come from are written
// before the services and jobs that use them.
func (t *translation) collect() {
	var owners []string
	for _, svc := range t.r.Services {
		owners = append(owners, svc.Workload)
	}
	for _, j := range t.r.Jobs {
		owners = append(owners, j.Workload)
	}
	for _, owner := range owners {
		for _, c := range t.objects[owner].Workload.Containers {
			t.image(c.Image)
			t.envOf(owner, c)
			t.mountsOf(owner, c)
		}
	}
}

// addresses names each Deployment's Cloud Run service and finds the one
// behind each Service.
func (t *translation) addresses() {
	for _, o := range t.p.Objects {
		if o.Role == chart.RoleService {
			t.runName[o.String()] = stackName(t.s.Stack, o.Name, runNameLimit)
		}
	}
	for _, o := range t.p.Objects {
		if o.Role != chart.RoleAddress {
			continue
		}
		switch ws := o.Address.Workloads; len(ws) {
		case 1:
			t.behind[o.Name] = ws[0]
		case 0:
			// A Service no Deployment is behind is a problem only when
			// something names it: a rewrite or an Ingress.
		default:
			t.problem("Service %s sends to %s, and a Cloud Run service's address reaches one service", o.Name, strings.Join(ws, " and "))
		}
	}
}

// hostOf is the internal host of the Cloud Run service behind a Service.
func (t *translation) hostOf(service string) (string, bool) {
	w, ok := t.behind[service]
	if !ok {
		return "", false
	}
	return Host(t.runName[w], t.s.ProjectNumber, t.s.Region), true
}

func (t *translation) fillRewrites() {
	for _, rw := range t.p.Rewrites {
		host, ok := t.hostOf(rw.Service)
		if !ok {
			t.problem("%s names Service %s, and no Deployment is behind it", rw.Where, rw.Service)
			continue
		}
		t.rewrites[[2]string{rw.Where, rw.Value}] = strings.ReplaceAll(rw.To, "{"+rw.Service+"}", host)
	}
}

// value is a value as Cloud Run gets it: rewritten when it names a Service.
func (t *translation) value(where, v string) string {
	if to, ok := t.rewrites[[2]string{where, v}]; ok {
		return to
	}
	return v
}

// claims decides where each claim's files are.
func (t *translation) claims() {
	for _, o := range t.p.Objects {
		v := o.Volume
		if v == nil || len(v.UsedBy) == 0 {
			continue
		}
		vol := &Volume{Claim: o.Name, Storage: v.CloudRunStorage()}
		switch vol.Storage {
		case chart.CloudRunFilestore:
			vol.Name = stackName(t.s.Stack, o.Name, resourceNameLimit)
			// A basic HDD instance holds 1 TiB at the least.
			vol.CapacityGiB = 1024
			if b, ok := chart.Quantity(v.Size); ok {
				vol.CapacityGiB = max(vol.CapacityGiB, int(math.Ceil(b/(1<<30))))
			}
			vol.BackupDays = t.s.BackupDays
			t.apis["file.googleapis.com"] = true
			if vol.BackupDays > 0 {
				t.apis["backupdr.googleapis.com"] = true
			}
		default:
			// A bucket's name is global, so it carries the project's hash.
			vol.Name = shorten("dfy-"+hash(t.s.Project + "/" + t.s.Stack + "/" + o.Name)[:10]+"-"+cloudName(o.Name, bucketNameLimit), bucketNameLimit)
			vol.BackupDays = t.s.BackupDays
			if vol.BackupDays > 0 && vol.BackupDays < 7 {
				// Cloud Storage keeps deleted objects 0 or 7 to 90 days.
				vol.BackupDays = 7
			}
			t.apis["storage.googleapis.com"] = true
		}
		t.volumes[o.Name] = vol
		t.r.Volumes = append(t.r.Volumes, *vol)
	}
}

// listening is a Deployment's container that takes requests, and the port.
func (t *translation) listening(o chart.PortableObject) (int, int) {
	for i, c := range o.Workload.Containers {
		if len(c.Ports) == 0 {
			continue
		}
		if len(c.Ports) == 1 {
			return i, c.Ports[0]
		}
		// Several ports: the one a Service sends to.
		for service, w := range t.behind {
			if w != o.String() {
				continue
			}
			for _, sp := range t.objects["Service "+service].Address.Ports {
				target := sp.Target
				if target == "" {
					target = fmt.Sprint(sp.Port)
				}
				if port := portFor(c, target); port != 0 {
					return i, port
				}
			}
		}
		t.problem("%s, container %s listens on %d ports and no Service says which takes requests; a Cloud Run service takes them on one", o, c.Name, len(c.Ports))
		return i, 0
	}
	t.problem("%s listens on no port, and a Cloud Run service must answer requests on one", o)
	return -1, 0
}

// portFor is the number of one of a container's ports, given as a number
// or as its name; 0 when it has no such port.
func portFor(c chart.PortableContainer, port string) int {
	if n, ok := c.NamedPorts[port]; ok {
		return n
	}
	if n, err := strconv.Atoi(port); err == nil && slices.Contains(c.Ports, n) {
		return n
	}
	return 0
}

// public are the Deployments an Ingress reaches, with their hosts.
func (t *translation) public() map[string][]string {
	out := map[string][]string{}
	for _, o := range t.p.Objects {
		if o.Route == nil {
			continue
		}
		for _, path := range o.Route.Paths {
			w, ok := t.behind[path.Service]
			if !ok {
				t.problem("%s routes %s to Service %s, and no Deployment is behind it", o, orSlash(path.Host+path.Path), path.Service)
				continue
			}
			if !slices.Contains(out[w], path.Host) {
				out[w] = append(out[w], path.Host)
			}
		}
	}
	return out
}

func orSlash(s string) string {
	if s == "" {
		return "/"
	}
	return s
}

func (t *translation) services() {
	public := t.public()
	for _, o := range t.p.Objects {
		if o.Role != chart.RoleService {
			continue
		}
		svc := Service{Name: t.runName[o.String()], Workload: o.String(), Public: len(public[o.String()]) > 0}
		svc.Host = Host(svc.Name, t.s.ProjectNumber, t.s.Region)
		svc.Min, svc.Max, svc.Autoscaled = instances(o)
		if a := o.Workload.Autoscale; a != nil && a.CPU != cloudRunCPU {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its autoscaler keeps CPU near %d%%, and Cloud Run scales near %d%% and on the requests each instance has; only the minimum and maximum are carried over", o, a.CPU, cloudRunCPU))
		}
		if o.Workload.Recreate {
			// With the volume it is refused by the fit; without one the
			// overlap is said.
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: it says strategy: Recreate, and on Cloud Run the old and the new revision run together while an update moves the traffic", o))
		}
		// A size Cloud Run has not is refused where the container is
		// written.
		svc.CPU, svc.MemoryMiB, _ = instanceSize(o)
		if svc.Max < 1 {
			t.problem("%s runs at most %d replicas, and a Cloud Run service with no instances is not one that stays stopped", o, svc.Max)
		}
		t.r.Services = append(t.r.Services, svc)
	}
}

// instances are a service's fewest and most instances. An autoscaler's
// minimum and maximum are the instances': Cloud Run scales on requests and
// on CPU near 60%, which no setting changes. Without an autoscaler a
// Deployment runs exactly its replicas.
func instances(o chart.PortableObject) (min, max int, autoscaled bool) {
	if a := o.Workload.Autoscale; a != nil {
		return a.Min, a.Max, true
	}
	replicas := 1
	if o.Workload.Replicas != nil {
		replicas = *o.Workload.Replicas
	}
	return replicas, replicas, false
}

// instanceSize is what one instance of a service is billed for: each
// container's limits, or its requests when it gives none, rounded up to a
// size Cloud Run takes, summed over the containers.
func instanceSize(o chart.PortableObject) (cpus, mib int, err error) {
	for _, c := range o.Workload.Containers {
		n, m, err := size(cmp.Or(c.CPULimit, c.CPU), cmp.Or(c.MemoryLimit, c.Memory))
		if err != nil {
			return 0, 0, fmt.Errorf("%s, container %s %w", o, c.Name, err)
		}
		cpus, mib = cpus+n, mib+m
	}
	return cpus, mib, nil
}

// Sizes are the chart's services as Cloud Run would run them, for an
// estimate: each one's instances and what one instance is billed for,
// read from the chart alone. Nothing else of a Service is filled in, and
// nothing is asked of a cloud.
func Sizes(p *chart.Portable) ([]Service, error) {
	if fit := p.Fit(platform.CloudRun); !fit.Runs {
		return nil, errors.New(strings.Join(append([]string{"the chart cannot run on Cloud Run:"}, fit.Reasons...), "\n"))
	}
	var out []Service
	for _, o := range p.Objects {
		if o.Role != chart.RoleService {
			continue
		}
		svc := Service{Workload: o.String()}
		svc.Min, svc.Max, svc.Autoscaled = instances(o)
		var err error
		if svc.CPU, svc.MemoryMiB, err = instanceSize(o); err != nil {
			return nil, err
		}
		out = append(out, svc)
	}
	return out, nil
}

func (t *translation) jobs() {
	for _, o := range t.p.Objects {
		switch o.Role {
		case chart.RoleMigration:
			t.r.Jobs = append(t.r.Jobs, Job{Name: stackName(t.s.Stack, o.Name, runNameLimit), Workload: o.String(), Migration: true})
		case chart.RoleSchedule:
			t.r.Jobs = append(t.r.Jobs, Job{Name: stackName(t.s.Stack, o.Name, runNameLimit), Workload: o.String(), Schedule: o.Workload.Schedule,
				TimeZone: cmp.Or(o.Workload.TimeZone, "Etc/UTC"), Suspended: o.Workload.Suspended})
			t.apis["cloudscheduler.googleapis.com"] = true
		}
	}
	migrations := 0
	for _, j := range t.r.Jobs {
		if j.Migration {
			migrations++
		}
	}
	if migrations > 1 {
		t.problem("the chart renders %d migration Jobs, and Cloud Run runs one before the services change", migrations)
	}
}

// hosts are the names the load balancer answers.
func (t *translation) hosts() {
	seen := map[string]bool{}
	for _, o := range t.p.Objects {
		if o.Route == nil {
			continue
		}
		for _, path := range o.Route.Paths {
			switch {
			case path.Host == "":
				t.problem("%s routes %s with no host name, and the load balancer's Google-managed certificate needs a name for every route", o, orSlash(path.Path))
			case strings.HasPrefix(path.Host, "*"):
				t.problem("%s routes the wildcard %s, and a Google-managed certificate covers no wildcard name", o, path.Host)
			case !seen[path.Host]:
				seen[path.Host] = true
				t.r.Hosts = append(t.r.Hosts, path.Host)
			}
			if _, _, why := path.Match(); why != "" {
				t.problem("%s routes %s%s to Service %s, and %s", o, path.Host, path.Path, path.Service, why)
			}
		}
	}
	sort.Strings(t.r.Hosts)
	if len(t.r.Hosts) > 100 {
		t.problem("the Ingresses name %d hosts, and a Google-managed certificate covers at most 100", len(t.r.Hosts))
	}
}

// image is where Cloud Run pulls an image from: as written from Artifact
// Registry, Container Registry or Docker Hub, and through a remote
// repository in front of any other registry.
func (t *translation) image(rendered string) string {
	ref, ok := t.s.Images[rendered]
	if !ok {
		if !t.unpinned[rendered] {
			t.unpinned[rendered] = true
			t.problem("image %s has no digest: Cloud Run runs an image by its digest, never by a tag that can move", rendered)
		}
		ref = rendered
	}
	host, rest, ok := strings.Cut(ref, "/")
	if !ok || !(strings.ContainsAny(host, ".:") || host == "localhost") {
		return ref // Docker Hub
	}
	switch {
	case host == "docker.io", host == "index.docker.io", host == "registry-1.docker.io",
		host == "gcr.io", strings.HasSuffix(host, ".gcr.io"), strings.HasSuffix(host, "-docker.pkg.dev"):
		return ref
	}
	repo, ok := t.repos[host]
	if !ok {
		repo = stackName(t.s.Stack, host, resourceNameLimit)
		t.repos[host] = repo
		t.r.Repositories[host] = repo
		t.apis["artifactregistry.googleapis.com"] = true
		if t.s.Registry != nil && t.s.Registry.Host == host {
			t.r.Secrets = append(t.r.Secrets, Secret{ID: RegistrySecret(t.s.Stack), Registry: host})
			t.apis["secretmanager.googleapis.com"] = true
		}
	}
	return t.s.Region + "-docker.pkg.dev/" + t.s.Project + "/" + repo + "/" + rest
}

// secret is the ID of the secret that holds one key of one Secret.
func (t *translation) secret(name, key string) string {
	return t.addSecret(name, key, false)
}

// keep is a key's secret that Settings.Keep names: kept in the
// configuration, read by no container unless one names it too.
func (t *translation) keep(name, key string) {
	t.addSecret(name, key, true)
}

func (t *translation) addSecret(name, key string, kept bool) string {
	k := [2]string{name, key}
	if id, ok := t.secretIDs[k]; ok {
		if !kept {
			for i := range t.r.Secrets {
				if t.r.Secrets[i].ID == id {
					t.r.Secrets[i].Kept = false
				}
			}
		}
		return id
	}
	id := SecretID(t.s.Stack, name, key)
	t.secretIDs[k] = id
	t.r.Secrets = append(t.r.Secrets, Secret{ID: id, Secret: name, Key: key, Kept: kept})
	t.apis["secretmanager.googleapis.com"] = true
	return id
}

// keysOf are the keys of a Secret a container reads whole.
func (t *translation) keysOf(name string) []string {
	if keys, ok := t.s.SecretKeys[name]; ok {
		return keys
	}
	if o := t.objects["Secret "+name]; o != nil && o.Data != nil {
		return o.Data.Keys
	}
	return nil
}

// env is one variable of a container on Cloud Run.
type env struct {
	name, value string
	// secret is the ID of the secret it reads instead of a value.
	secret string
}

// envOf is a container's variables, in Kubernetes's order: every key of
// each Secret and ConfigMap it reads whole, then its own variables, which
// win over them.
func (t *translation) envOf(owner string, c chart.PortableContainer) []env {
	at := owner + ", container " + c.Name
	var out []env
	index := map[string]int{}
	set := func(e env) {
		if i, ok := index[e.name]; ok {
			out[i] = e
			return
		}
		index[e.name] = len(out)
		out = append(out, e)
	}
	for _, from := range c.EnvFrom {
		kind, name, _ := strings.Cut(from, " ")
		switch kind {
		case "Secret":
			keys := t.keysOf(name)
			if len(keys) == 0 {
				t.problem("%s reads every key of Secret %s, and which keys it holds is not known", at, name)
			}
			for _, k := range keys {
				set(env{name: c.EnvPrefix[from] + k, secret: t.secret(name, k)})
			}
		case "ConfigMap":
			cm := t.objects["ConfigMap "+name]
			if cm == nil || cm.Data == nil {
				t.problem("%s reads ConfigMap %s, which the chart does not render", at, name)
				continue
			}
			for _, k := range cm.Data.Keys {
				set(env{name: c.EnvPrefix[from] + k, value: t.value(fmt.Sprintf("ConfigMap %s, key %s", name, k), cm.Data.Values[k])})
			}
		}
	}
	for _, e := range c.Env {
		switch {
		case e.Secret != "":
			set(env{name: e.Name, secret: t.secret(e.Secret, e.Key)})
		case e.ConfigMap != "":
			cm := t.objects["ConfigMap "+e.ConfigMap]
			if cm == nil || cm.Data == nil {
				t.problem("%s, env %s reads ConfigMap %s, which the chart does not render", at, e.Name, e.ConfigMap)
				continue
			}
			set(env{name: e.Name, value: t.value(fmt.Sprintf("ConfigMap %s, key %s", e.ConfigMap, e.Key), cm.Data.Values[e.Key])})
		default:
			set(env{name: e.Name, value: t.value(at+", env "+e.Name, e.Value)})
		}
	}
	// Kubernetes fills $(NAME) in a value from the variables before it;
	// Cloud Run passes it on as written.
	names := map[string]bool{}
	for _, e := range out {
		names[e.name] = true
	}
	check := func(where, v string) {
		for _, m := range expansion.FindAllStringSubmatch(v, -1) {
			if names[m[1]] {
				t.problem("%s: %q uses $(%s), which Kubernetes fills from the container's variables and Cloud Run does not", where, v, m[1])
			}
		}
	}
	for _, e := range out {
		if e.secret == "" {
			check(at+", env "+e.name, e.value)
		}
	}
	for i, a := range c.Command {
		check(fmt.Sprintf("%s, command[%d]", at, i), a)
	}
	for i, a := range c.Args {
		check(fmt.Sprintf("%s, args[%d]", at, i), a)
	}
	return out
}

// mounts are a container's mounts on Cloud Run: each claim's volume, and
// memory for an emptyDir.
type mount struct{ volume, path string }

func (t *translation) mountsOf(owner string, c chart.PortableContainer) []mount {
	var out []mount
	for i, m := range c.Mounts {
		kind, name, _ := strings.Cut(m.Source, " ")
		switch kind {
		case "PersistentVolumeClaim":
			v := t.volumes[name]
			if v == nil {
				t.problem("%s, container %s mounts PersistentVolumeClaim %s, which the chart does not render", owner, c.Name, name)
				continue
			}
			out = append(out, mount{volume: cloudName(name, resourceNameLimit), path: m.Path})
		case "emptyDir":
			out = append(out, mount{volume: scratchVolume(m, i), path: m.Path})
		case "Secret":
			// Each key is a secret of its own, mounted in the directory of
			// its file, which holds that file alone.
			if len(m.Files) == 0 {
				t.problem("%s, container %s mounts every key of Secret %s, and Cloud Run mounts each key on its own: name the keys it reads", owner, c.Name, name)
				continue
			}
			for _, f := range m.Files {
				out = append(out, mount{volume: secretVolume(t.secret(name, f.Key)), path: path.Dir(f.Path)})
			}
		default:
			t.problem("%s, container %s mounts %s, which Cloud Run has no volume for", owner, c.Name, m.Source)
		}
	}
	seen := map[string]bool{}
	for _, m := range out {
		if seen[m.path] {
			t.problem("%s, container %s mounts two volumes in %s, and Cloud Run mounts one in a directory", owner, c.Name, m.path)
		}
		seen[m.path] = true
	}
	return out
}

// scratchVolume is the name of an emptyDir's volume: the pod's own name
// for it, so that two containers that mount one emptyDir share it and two
// emptyDirs stay two. i tells apart mounts that carry no name.
func scratchVolume(m chart.PortableMount, i int) string {
	if m.Volume == "" {
		return fmt.Sprintf("scratch-%d", i)
	}
	return cloudName("scratch-"+m.Volume, resourceNameLimit)
}

// secretVolume is the name of the volume that mounts one secret as a file.
func secretVolume(id string) string { return "file-" + hash(id)[:12] }
