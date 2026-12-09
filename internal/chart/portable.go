package chart

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/platform"
)

// The portable form of a chart (docs/stacks/platforms.md, "What a chart may
// contain"): what each rendered object is to a stack, in terms no runtime
// owns, and whether each platform can run it. A cluster runs whatever Helm
// renders. A container service runs the objects the design's table lists
// and refuses the rest, naming the object: nothing is dropped.

// Roles of a rendered object.
const (
	// RoleService is a Deployment: an ECS service, a Cloud Run service, a
	// container app.
	RoleService = "service"
	// RoleAddress is a ClusterIP Service: the name the others reach a
	// service by.
	RoleAddress = "address"
	// RoleIngress is an Ingress: the way in from outside.
	RoleIngress = "ingress"
	// RoleMigration is the Job a pre-upgrade hook runs: a one-off job run
	// and waited for before the services change.
	RoleMigration = "migration"
	// RoleSchedule is a CronJob.
	RoleSchedule = "schedule"
	// RoleConfig is a ConfigMap.
	RoleConfig = "config"
	// RoleSecret is a Secret the chart reads: one Differently writes, or one
	// the chart renders.
	RoleSecret = "secret"
	// RolePullSecret is an image pull Secret.
	RolePullSecret = "pull secret"
	// RoleVolume is a PersistentVolumeClaim.
	RoleVolume = "volume"
	// RoleIdentity is a ServiceAccount: the identity the tasks run as.
	RoleIdentity = "identity"
	// RoleAutoscale is a HorizontalPodAutoscaler: how many replicas a
	// Deployment runs, between a minimum and a maximum, following its CPU.
	RoleAutoscale = "autoscale"
	// RoleTest is a helm test hook, which only `helm test` runs.
	RoleTest = "test"
	// RoleClusterOnly is an object only Kubernetes runs.
	RoleClusterOnly = "cluster only"
)

// Fit is whether one platform can run an object.
type Fit struct {
	Runs bool `json:"runs"`
	// Why says why it cannot.
	Why string `json:"why,omitempty"`
}

// Portable is one render of a chart in portable form.
type Portable struct {
	// Namespace is the namespace the chart was rendered for, which its
	// Services' long addresses carry.
	Namespace string           `json:"namespace"`
	Objects   []PortableObject `json:"objects"`
	// Rewrites are the values that name one of the chart's Services, with
	// what Cloud Run's address rewrite makes of each. A value with no To
	// cannot be rewritten, and keeps the chart off Cloud Run.
	Rewrites []Rewrite `json:"rewrites,omitempty"`
	// Platforms say, in platform.All's order, whether the whole chart runs
	// on each.
	Platforms []PlatformFit `json:"platforms"`
}

// PlatformFit is whether a chart can run on one platform, and why not.
type PlatformFit struct {
	Platform platform.Name `json:"platform"`
	Runs     bool          `json:"runs"`
	// Reasons name each object or value the platform cannot run.
	Reasons []string `json:"reasons,omitempty"`
	// Notes are worth knowing and do not keep the chart off the platform.
	Notes []string `json:"notes,omitempty"`
}

// Fit is the chart's fit on one platform.
func (p *Portable) Fit(n platform.Name) PlatformFit {
	for _, f := range p.Platforms {
		if f.Platform == n {
			return f
		}
	}
	return PlatformFit{Platform: n}
}

// PortableObject is one rendered object.
type PortableObject struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Role string `json:"role"`
	// One of these says what the object holds, by its role.
	Workload *PortableWorkload `json:"workload,omitempty"`
	Address  *PortableAddress  `json:"address,omitempty"`
	Route    *PortableRoute    `json:"route,omitempty"`
	Data     *PortableData     `json:"data,omitempty"`
	Volume   *PortableVolume   `json:"volume,omitempty"`
	// Autoscale is a HorizontalPodAutoscaler's, also on the workload it
	// scales.
	Autoscale *PortableAutoscale `json:"autoscale,omitempty"`
	// On says whether each platform runs it.
	On map[platform.Name]Fit `json:"on"`
}

func (o PortableObject) String() string { return o.Kind + " " + o.Name }

// AzureWorkloadIdentityLabel is the pod label AKS's Microsoft Entra
// Workload ID webhook reads: "true" gives the pod's containers a token for
// the identity its service account names.
const AzureWorkloadIdentityLabel = "azure.workload.identity/use"

// PortableWorkload is what runs: a service, the migration, a schedule.
type PortableWorkload struct {
	// Replicas is the chart's count, nil when it leaves it out.
	Replicas *int `json:"replicas,omitempty"`
	// Autoscale is the HorizontalPodAutoscaler that scales a Deployment,
	// nil when none does. With it the count follows the CPU between its
	// minimum and maximum, and Replicas is only where it starts.
	Autoscale *PortableAutoscale `json:"autoscale,omitempty"`
	Hook      string             `json:"hook,omitempty"`
	Schedule  string             `json:"schedule,omitempty"`
	// TimeZone is the zone a CronJob's schedule is read in, "" for UTC.
	TimeZone string `json:"timeZone,omitempty"`
	// Suspended says a CronJob is suspended (suspend: true): it keeps its
	// place and its schedule starts nothing, on every platform.
	Suspended bool `json:"suspended,omitempty"`
	// Concurrency is a CronJob's concurrencyPolicy when it is Forbid or
	// Replace, "" for Allow. No container service keeps it: each starts a
	// scheduled run whether or not the last one ended, and says so.
	Concurrency string `json:"concurrency,omitempty"`
	// Recreate says a Deployment's strategy is Recreate: its pods stop
	// before the new ones start, so the old and the new never run
	// together. A platform keeps that, as downtime, or says it cannot.
	Recreate bool `json:"recreate,omitempty"`
	// Identity is the service account the pod runs as, "" for the
	// namespace's default one.
	Identity string `json:"identity,omitempty"`
	// AzureWorkloadIdentity says the pod carries the label
	// azure.workload.identity/use: "true", without which AKS's Microsoft
	// Entra Workload ID webhook gives its containers no token for the
	// service account's identity.
	AzureWorkloadIdentity bool                `json:"azureWorkloadIdentity,omitempty"`
	Containers            []PortableContainer `json:"containers"`
	// Init are the containers that run to their end before the others.
	Init        []PortableContainer `json:"init,omitempty"`
	PullSecrets []string            `json:"pullSecrets,omitempty"`
}

// PortableContainer is one container of a workload.
type PortableContainer struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	// Digest is the sha256 the image resolves to for the platform that
	// runs it, set when diff, apply and update read the stack: what a
	// container service deploys, never the tag. "" in the contract
	// check's forms, which no registry is asked about.
	Digest  string   `json:"digest,omitempty"`
	Command []string `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// WorkingDir is the directory the container starts in (workingDir),
	// "" for the image's own.
	WorkingDir string `json:"workingDir,omitempty"`
	Ports      []int  `json:"ports,omitempty"`
	// NamedPorts are the ports the container names, by name: what a
	// Service's targetPort or a probe's port may say instead of a number.
	NamedPorts map[string]int `json:"namedPorts,omitempty"`
	Env        []PortableEnv  `json:"env,omitempty"`
	// EnvFrom are the Secrets and ConfigMaps whose every key becomes a
	// variable, as "Secret NAME" and "ConfigMap NAME", and EnvPrefix what
	// an entry puts before each name (envFrom's prefix), by that entry.
	EnvFrom   []string          `json:"envFrom,omitempty"`
	EnvPrefix map[string]string `json:"envPrefix,omitempty"`
	Probes    []string          `json:"probes,omitempty"`
	// Checks are the same probes, field by field, for a platform to map.
	Checks []PortableProbe `json:"checks,omitempty"`
	// CPU and Memory are the requests, which are the limits when the chart
	// gives a limit alone, as Kubernetes takes them, and CPULimit and
	// MemoryLimit the limits: a platform that sizes an instance by what it
	// may use reads the limit when there is one.
	CPU         string          `json:"cpu,omitempty"`
	Memory      string          `json:"memory,omitempty"`
	CPULimit    string          `json:"cpuLimit,omitempty"`
	MemoryLimit string          `json:"memoryLimit,omitempty"`
	Mounts      []PortableMount `json:"mounts,omitempty"`
}

// PortableProbe is one probe of a container, with Kubernetes's defaults
// for the timings the chart leaves out.
type PortableProbe struct {
	// Kind is readiness, liveness or startup.
	Kind string `json:"kind"`
	// How is http, tcp, grpc or exec; "" for a kind Differently does not
	// know.
	How string `json:"how"`
	// Path and Scheme (HTTP or HTTPS) are an http probe's.
	Path   string `json:"path,omitempty"`
	Scheme string `json:"scheme,omitempty"`
	// Port is the container port asked, a name resolved to its number; 0
	// when the probe names a port the container does not have.
	Port int `json:"port,omitempty"`
	// Command is an exec probe's.
	Command             []string `json:"command,omitempty"`
	InitialDelaySeconds int      `json:"initialDelaySeconds"`
	PeriodSeconds       int      `json:"periodSeconds"`
	TimeoutSeconds      int      `json:"timeoutSeconds"`
	FailureThreshold    int      `json:"failureThreshold"`
}

// PortableEnv is one variable: a value, or one key of a Secret or a
// ConfigMap, or a field of the pod.
type PortableEnv struct {
	Name      string `json:"name"`
	Value     string `json:"value,omitempty"`
	Secret    string `json:"secret,omitempty"`
	ConfigMap string `json:"configMap,omitempty"`
	Key       string `json:"key,omitempty"`
	Field     string `json:"field,omitempty"`
}

// PortableMount is a volume a container mounts.
type PortableMount struct {
	Path string `json:"path"`
	// Volume is the pod's name for the volume, which tells two mounts of
	// one emptyDir from mounts of two.
	Volume string `json:"volume,omitempty"`
	// Source is "PersistentVolumeClaim NAME", "ConfigMap NAME", "Secret
	// NAME", "emptyDir", "hostPath /path" and the like.
	Source string `json:"source"`
	// SubPath is the one file or folder of the volume mounted at Path, ""
	// for the whole volume.
	SubPath string `json:"subPath,omitempty"`
	// Files are the files a Secret or ConfigMap puts there: each key and
	// the full path of its file. Empty means every key of it, each a file
	// named after the key under Path. A platform without Kubernetes puts
	// these files in place by its own means; a key that is one of the
	// stack's need files (Deployment.NeedFiles) is public, such as a
	// database's certificate authority.
	Files []PortableFile `json:"files,omitempty"`
}

// PortableFile is one key of a Secret or ConfigMap mounted as a file.
type PortableFile struct {
	Key  string `json:"key"`
	Path string `json:"path"`
}

// PortableAutoscale is a HorizontalPodAutoscaler: the Deployment it
// scales, kept between Min and Max replicas with their average CPU near CPU
// percent of what the containers request. Each container service maps it
// to its own: Application Auto Scaling on an ECS service, a Cloud Run
// service's instance limits, a container app's replica limits and scale
// rule.
type PortableAutoscale struct {
	// Target is the workload it scales: "Deployment web".
	Target string `json:"target"`
	Min    int    `json:"min"`
	Max    int    `json:"max"`
	// CPU is the average CPU use it keeps, in percent of the containers'
	// requests: the chart's, or Kubernetes's default of 80.
	CPU int `json:"cpu"`
}

// PortableAddress is a Service.
type PortableAddress struct {
	Type  string         `json:"type"`
	Ports []PortablePort `json:"ports"`
	// Workloads are the chart's workloads it sends to.
	Workloads []string `json:"workloads,omitempty"`
}

// PortablePort is one port of a Service and the container port it sends
// to.
type PortablePort struct {
	Name   string `json:"name,omitempty"`
	Port   int    `json:"port"`
	Target string `json:"target,omitempty"`
}

// PortableRoute is an Ingress.
type PortableRoute struct {
	Paths []PortablePath `json:"paths"`
	TLS   bool           `json:"tls,omitempty"`
}

// PortablePath is one rule of an Ingress.
type PortablePath struct {
	Host string `json:"host,omitempty"`
	Path string `json:"path,omitempty"`
	// PathType is the rule's pathType, as Kubernetes names it: Prefix,
	// Exact or ImplementationSpecific.
	PathType string `json:"pathType,omitempty"`
	Service  string `json:"service"`
	Port     string `json:"port,omitempty"`
}

// pathPatternChars mark an Ingress path that is a pattern, which only an
// Ingress controller reads.
const pathPatternChars = "*?[]()^$|{}+\\ "

// Match is how the rule matches a request's path off a cluster, as
// Kubernetes defines it: path is "/" for every path of the host, else the
// path without the trailing slash a Prefix ignores, and exact says it is
// matched whole (Exact) and not as a prefix by path element (Prefix). why
// says the rule has no one meaning without its Ingress controller: a path
// that is a pattern, or a pathType other than Prefix and Exact on a path
// other than "/".
func (p PortablePath) Match() (path string, exact bool, why string) {
	switch p.Path {
	case "", "/", "/*":
		return "/", p.PathType == "Exact" && p.Path != "/*", ""
	}
	if !strings.HasPrefix(p.Path, "/") || strings.ContainsAny(p.Path, pathPatternChars) {
		return "", false, "its path is a pattern, which a container service does not match: give the path as it is requested"
	}
	switch p.PathType {
	case "Exact":
		return p.Path, true, ""
	case "Prefix":
		if trimmed := strings.TrimRight(p.Path, "/"); trimmed != "" {
			return trimmed, false, ""
		}
		return "/", false, ""
	}
	pathType := p.PathType
	if pathType == "" {
		pathType = "not given"
	}
	return "", false, fmt.Sprintf("its pathType, %s, is read by each Ingress controller its own way; say Prefix or Exact", pathType)
}

// PortableData is a ConfigMap or a Secret. A Secret's values are never
// here, only its keys.
type PortableData struct {
	Keys []string `json:"keys,omitempty"`
	// Values are a ConfigMap's.
	Values map[string]string `json:"values,omitempty"`
	// Given says Differently writes it: the chart reads it and does not
	// render it.
	Given bool `json:"given,omitempty"`
	// ReadBy are the workloads that read it and how: "Deployment web, as
	// variables", "Deployment web, as files".
	ReadBy []string `json:"readBy,omitempty"`
}

// PortableVolume is a PersistentVolumeClaim.
type PortableVolume struct {
	AccessModes []string `json:"accessModes,omitempty"`
	Size        string   `json:"size,omitempty"`
	// Block says it is a block device, not a file system.
	Block  bool     `json:"block,omitempty"`
	UsedBy []string `json:"usedBy,omitempty"`
	// Pods is how many pods mount it at once: each user's replicas, at its
	// autoscaler's maximum, and one for a job.
	Pods int `json:"pods,omitempty"`
}

// What a claim becomes on Cloud Run (docs/stacks/platforms.md). A claim
// several pods share is ReadWriteMany, and becomes a Cloud Storage bucket
// mounted with Cloud Storage FUSE. Every other claim, ReadWriteOnce or used
// by one pod, is where something like SQLite keeps its files, and Cloud
// Storage has no file locks and no partial writes: such a claim is a
// Filestore share over NFS, and never a bucket.
const (
	CloudRunFilestore = "filestore"
	CloudRunBucket    = "cloud storage"
)

// FilestoreLargest is the largest claim a Filestore basic HDD instance
// holds, in bytes (63.9 TiB).
const FilestoreLargest = 639 * (1 << 40) / 10

// CloudRunStorage is what the claim becomes on Cloud Run.
func (v *PortableVolume) CloudRunStorage() string {
	if contains(v.AccessModes, "ReadWriteMany") && (len(v.UsedBy) > 1 || v.Pods > 1) {
		return CloudRunBucket
	}
	return CloudRunFilestore
}

// Rewrite is one value that names a Service of the chart.
type Rewrite struct {
	// Where is the value's place: "Deployment web, container web, env
	// API_URL".
	Where string `json:"where"`
	Value string `json:"value"`
	// Service is the Service it names.
	Service string `json:"service"`
	// To is the value on Cloud Run, in which {NAME} stands for the host of
	// that Cloud Run service's internal HTTPS address. "" when the value
	// names the Service in a form Cloud Run cannot rewrite.
	To string `json:"to,omitempty"`
}

// PortableOf reads what `helm template` printed, rendered for namespace,
// into its portable form.
func PortableOf(manifests []byte, namespace string) (*Portable, error) {
	objects, err := parseManifests(manifests)
	if err != nil {
		return nil, err
	}
	return portable(objects, namespace), nil
}

// containerPlatforms are the platforms that are not a cluster.
func containerPlatforms() []platform.Name {
	var out []platform.Name
	for _, n := range platform.All {
		if n != platform.Cluster {
			out = append(out, n)
		}
	}
	return out
}

// The API groups Kubernetes itself serves. An object of any other group is
// a custom resource, which only an operator in a cluster acts on.
var builtinGroups = map[string]bool{
	"": true, "apps": true, "batch": true, "networking.k8s.io": true, "policy": true, "autoscaling": true,
	"rbac.authorization.k8s.io": true, "storage.k8s.io": true, "scheduling.k8s.io": true, "coordination.k8s.io": true,
	"apiextensions.k8s.io": true, "admissionregistration.k8s.io": true, "discovery.k8s.io": true, "node.k8s.io": true,
	"certificates.k8s.io": true, "events.k8s.io": true, "flowcontrol.apiserver.k8s.io": true,
}

func group(apiVersion string) string {
	g, _, ok := strings.Cut(apiVersion, "/")
	if !ok {
		return ""
	}
	return g
}

// builder makes one portable form.
type builder struct {
	p         *Portable
	namespace string
	objects   []object
	ws        map[string]*workload // "Kind Name"
	rendered  map[string]bool      // "Kind Name"
	// public are the Services an Ingress routes to.
	public map[string]bool
	// servedBy are the workloads each Service sends to.
	servedBy map[string][]string
	// scales are the HorizontalPodAutoscalers that can be translated, by
	// the workload each scales ("Deployment web"), and scaledBy every
	// autoscaler that names each workload.
	scales   map[string]*PortableAutoscale
	scaledBy map[string][]string
	// notes are worth knowing on every container service, and keep the
	// chart off none.
	notes []string
}

func portable(objects []object, namespace string) *Portable {
	b := &builder{p: &Portable{Namespace: namespace, Objects: []PortableObject{}}, namespace: namespace, objects: objects,
		ws: map[string]*workload{}, rendered: map[string]bool{}, public: map[string]bool{}, servedBy: map[string][]string{},
		scales: map[string]*PortableAutoscale{}, scaledBy: map[string][]string{}}
	for _, w := range workloads(objects) {
		w := w
		b.ws[w.String()] = &w
	}
	for _, o := range objects {
		b.rendered[o.Kind+" "+o.Name] = true
	}
	for _, o := range objects {
		switch o.Kind {
		case "Service":
			b.servedBy[o.Name] = b.selected(asMap(asMap(o.raw["spec"])["selector"]))
		case "Ingress":
			for _, path := range routes(o) {
				b.public[path.Service] = true
			}
		case "HorizontalPodAutoscaler":
			a, _ := readAutoscale(o)
			b.scaledBy[a.Target] = append(b.scaledBy[a.Target], o.Name)
		}
	}
	// What an autoscaler gives its Deployment: only one that translates,
	// and only when it is the Deployment's one autoscaler.
	for _, o := range objects {
		if o.Kind == "HorizontalPodAutoscaler" {
			if a, why := readAutoscale(o); why == "" && b.scaleFit(a) == "" {
				b.scales[a.Target] = a
			}
		}
	}
	for _, o := range objects {
		b.p.Objects = append(b.p.Objects, b.object(o))
	}
	b.given()
	sort.SliceStable(b.p.Objects, func(i, j int) bool {
		a, c := b.p.Objects[i], b.p.Objects[j]
		if a.Kind != c.Kind {
			return a.Kind < c.Kind
		}
		return a.Name < c.Name
	})
	b.rewrites()
	b.fits()
	return b.p
}

// selected are the chart's workloads whose pods a selector matches.
func (b *builder) selected(selector map[string]any) []string {
	if len(selector) == 0 {
		return nil
	}
	var out []string
	for key, w := range b.ws {
		if w.Hook != "" || w.Kind == "CronJob" || w.Kind == "Job" {
			continue
		}
		match := true
		for k, v := range selector {
			match = match && w.Labels[k] == asString(v)
		}
		if match {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// runs is an object every platform runs.
func runs() map[platform.Name]Fit {
	on := map[platform.Name]Fit{}
	for _, n := range platform.All {
		on[n] = Fit{Runs: true}
	}
	return on
}

// only is an object a cluster runs and no container service does.
func only(why string) map[platform.Name]Fit {
	on := runs()
	for _, n := range containerPlatforms() {
		on[n] = Fit{Why: why}
	}
	return on
}

func (b *builder) object(o object) PortableObject {
	po := PortableObject{Kind: o.Kind, Name: o.Name}
	spec := asMap(o.raw["spec"])
	w := b.ws[o.Kind+" "+o.Name]
	if w != nil {
		po.Workload = b.workload(w)
	}
	hook := o.Annotations["helm.sh/hook"]
	switch o.Kind {
	case "Deployment":
		po.Role = RoleService
		if hook != "" {
			po.Role, po.On = RoleClusterOnly, only("a Deployment run as a Helm hook ("+hook+"), which a container service has no step for")
			return po
		}
		po.On = b.workloadFit(w)
	case "Job":
		switch {
		case hasHook(hook, "test"):
			po.Role, po.On = RoleTest, runs()
		case hasHook(hook, "pre-upgrade"):
			po.Role, po.On = RoleMigration, b.workloadFit(w)
		case hook != "":
			po.Role, po.On = RoleClusterOnly, only("a Job run by the Helm hook "+hook+": a container service runs a one-off job only as the migration, before an update (helm.sh/hook: pre-install,pre-upgrade)")
		default:
			po.Role, po.On = RoleClusterOnly, only("a Job that is not the migration hook: a container service runs a one-off job only as the migration, before an update (helm.sh/hook: pre-install,pre-upgrade)")
		}
	case "Pod":
		if hasHook(hook, "test") {
			po.Role, po.On = RoleTest, runs()
		} else {
			po.Role, po.On = RoleClusterOnly, only("a bare Pod, which nothing restarts; a container service runs a Deployment's pods")
		}
	case "CronJob":
		po.Role, po.On = RoleSchedule, b.workloadFit(w)
	case "StatefulSet":
		po.Role, po.On = RoleClusterOnly, only("a StatefulSet gives each pod a name and a disk of its own, which only Kubernetes does")
	case "DaemonSet":
		po.Role, po.On = RoleClusterOnly, only("a DaemonSet runs a pod on every node, and a container service has no nodes")
	case "Service":
		po.Role = RoleAddress
		po.Address = b.address(o)
		switch {
		case po.Address.Type != "ClusterIP":
			po.Role, po.On = RoleClusterOnly, only(fmt.Sprintf("a Service of type %s; on a container service the way in is an Ingress, and a Service is a ClusterIP name", po.Address.Type))
		case asString(spec["clusterIP"]) == "None":
			po.Role, po.On = RoleClusterOnly, only("a headless Service (clusterIP: None) names each pod, which only Kubernetes does")
		default:
			po.On = b.addressFit(o.Name, po.Address)
		}
	case "Ingress":
		po.Role = RoleIngress
		po.Route = &PortableRoute{Paths: routes(o), TLS: len(asList(spec["tls"])) > 0}
		po.On = runs()
		for _, path := range po.Route.Paths {
			if path.Service == "" || !b.rendered["Service "+path.Service] {
				what := "a backend that is not a Service"
				if path.Service != "" {
					what = "Service " + path.Service + ", which the chart does not render"
				}
				po.On = only(fmt.Sprintf("routes %s to %s; a container service routes only to the chart's own Services", orSlash(path.Host+path.Path), what))
				break
			}
		}
	case "ConfigMap":
		po.Role = RoleConfig
		data := &PortableData{Values: map[string]string{}}
		for k, v := range asMap(o.raw["data"]) {
			data.Values[k] = asString(v)
		}
		data.Keys = sortedKeys(data.Values)
		if len(data.Values) == 0 {
			data.Values = nil
		}
		for k := range asMap(o.raw["binaryData"]) {
			data.Keys = append(data.Keys, k)
		}
		data.ReadBy = b.readers("configMap", o.Name)
		po.Data, po.On = data, b.dataFit("ConfigMap", data)
	case "Secret":
		po.Role = RoleSecret
		switch asString(o.raw["type"]) {
		case "kubernetes.io/dockerconfigjson", "kubernetes.io/dockercfg":
			po.Role = RolePullSecret
		case "kubernetes.io/service-account-token":
			po.Role, po.Data, po.On = RoleClusterOnly, &PortableData{Keys: secretKeys(o)}, only("a service account token, for calling the Kubernetes API")
			return po
		}
		data := &PortableData{Keys: secretKeys(o), ReadBy: b.readers("secret", o.Name)}
		po.Data, po.On = data, b.dataFit("Secret", data)
	case "PersistentVolumeClaim":
		po.Role = RoleVolume
		v := &PortableVolume{AccessModes: asStrings(spec["accessModes"]), Size: asString(asMap(asMap(spec["resources"])["requests"])["storage"]),
			Block: asString(spec["volumeMode"]) == "Block", UsedBy: b.claimUsers(o.Name)}
		v.Pods = b.pods(v.UsedBy)
		po.Volume, po.On = v, b.volumeFit(v)
	case "ServiceAccount":
		po.Role, po.On = RoleIdentity, runs()
	case "HorizontalPodAutoscaler":
		a, why := readAutoscale(o)
		if why == "" {
			why = b.scaleFit(a)
		}
		po.Role, po.Autoscale, po.On = RoleAutoscale, a, runs()
		if why != "" {
			po.On = only(why)
		} else if asMap(spec["behavior"]) != nil {
			b.notes = append(b.notes, fmt.Sprintf("HorizontalPodAutoscaler %s: its behavior (how fast it scales up and down) is not carried over; the container service's own pace applies", o.Name))
		}
	case "CustomResourceDefinition":
		po.Role, po.On = RoleClusterOnly, only("a CustomResourceDefinition adds a kind to the Kubernetes API")
	case "NetworkPolicy":
		po.Role, po.On = RoleClusterOnly, only("a NetworkPolicy the chart ships itself; a stack's outbound rules are its egress, set in the setup file")
	case "Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding":
		po.Role, po.On = RoleClusterOnly, only(fmt.Sprintf("a %s lets the application call the Kubernetes API", o.Kind))
	default:
		po.Role = RoleClusterOnly
		if g := group(o.APIVersion); !builtinGroups[g] {
			po.On = only(fmt.Sprintf("a custom resource (%s), which only an operator in a cluster acts on", o.APIVersion))
		} else {
			po.On = only(fmt.Sprintf("Differently has no translation of %s for a container service", o.Kind))
		}
	}
	return po
}

func orSlash(s string) string {
	if s == "" {
		return "/"
	}
	return s
}

// given are the Secrets and ConfigMaps the workloads read and the chart does
// not render: the stack's own Secrets, which Differently writes.
func (b *builder) given() {
	seen := map[string]bool{}
	for _, key := range sortedKeys(b.ws) {
		w := b.ws[key]
		for _, name := range w.secrets() {
			if !b.rendered["Secret "+name] && !seen[name] {
				seen[name] = true
				data := &PortableData{Given: true, ReadBy: b.readers("secret", name)}
				for _, other := range b.ws {
					for _, c := range other.all() {
						for _, r := range c.Refs {
							if r.Secret == name && !contains(data.Keys, r.Key) {
								data.Keys = append(data.Keys, r.Key)
							}
						}
					}
					// The keys it mounts as files, where the volume names them.
					for _, v := range other.PodVolumes {
						if v.Kind != "secret" || v.Ref != name {
							continue
						}
						for _, it := range v.Items {
							if !contains(data.Keys, it.Key) {
								data.Keys = append(data.Keys, it.Key)
							}
						}
					}
				}
				sort.Strings(data.Keys)
				b.p.Objects = append(b.p.Objects, PortableObject{Kind: "Secret", Name: name, Role: RoleSecret, Data: data, On: b.dataFit("Secret", data)})
			}
		}
		for _, name := range w.PullSecrets {
			if !b.rendered["Secret "+name] && !seen[name] {
				seen[name] = true
				b.p.Objects = append(b.p.Objects, PortableObject{Kind: "Secret", Name: name, Role: RolePullSecret, Data: &PortableData{Given: true, ReadBy: b.readers("pull", name)}, On: runs()})
			}
		}
	}
}

// readers are the workloads that read a Secret, a ConfigMap or an image
// pull Secret, and how.
func (b *builder) readers(kind, name string) []string {
	var out []string
	for _, key := range sortedKeys(b.ws) {
		w := b.ws[key]
		vars, files := false, false
		for _, c := range w.all() {
			switch kind {
			case "secret":
				vars = vars || contains(c.EnvFrom, name) || slices.ContainsFunc(c.Refs, func(r secretRef) bool { return r.Secret == name })
			case "configMap":
				vars = vars || contains(c.ConfigFrom, name) || slices.ContainsFunc(c.Env, func(e envVar) bool { return e.ConfigMap == name })
			}
		}
		for _, v := range w.PodVolumes {
			files = files || (v.Kind == kind && v.Ref == name) || contains(v.Sources, kind+" "+name)
		}
		if kind == "pull" && contains(w.PullSecrets, name) {
			out = append(out, key+", to pull its images")
		}
		if vars {
			out = append(out, key+", as variables")
		}
		if files {
			out = append(out, key+", as files")
		}
	}
	return out
}

func (b *builder) claimUsers(claim string) []string {
	var out []string
	for _, key := range sortedKeys(b.ws) {
		for _, v := range b.ws[key].PodVolumes {
			if v.Kind == "persistentVolumeClaim" && v.Ref == claim {
				out = append(out, key)
				break
			}
		}
	}
	return out
}

func (b *builder) workload(w *workload) *PortableWorkload {
	pw := &PortableWorkload{Replicas: w.Replicas, Autoscale: b.scales[w.String()], Hook: w.Hook, Schedule: w.Schedule, TimeZone: w.TimeZone, Suspended: w.Suspended, Concurrency: w.Concurrency, Recreate: w.Recreate, Identity: w.Identity, PullSecrets: w.PullSecrets,
		AzureWorkloadIdentity: w.Labels[AzureWorkloadIdentityLabel] == "true"}
	if w.Concurrency != "" {
		b.notes = append(b.notes, fmt.Sprintf("%s: it says concurrencyPolicy: %s, and a container service starts a scheduled run whether or not the last one ended; only a cluster keeps the policy", w, w.Concurrency))
	}
	sources := map[string]string{}
	items := map[string][]volumeItem{}
	for _, v := range w.PodVolumes {
		if v.Kind == "secret" || v.Kind == "configMap" {
			items[v.Name] = v.Items
		}
		switch v.Kind {
		case "secret":
			sources[v.Name] = "Secret " + v.Ref
		case "configMap":
			sources[v.Name] = "ConfigMap " + v.Ref
		case "persistentVolumeClaim":
			sources[v.Name] = "PersistentVolumeClaim " + v.Ref
		case "hostPath":
			sources[v.Name] = "hostPath " + v.Ref
		case "projected":
			what := append([]string{}, v.Sources...)
			if v.Token {
				what = append(what, "serviceAccountToken")
			}
			sources[v.Name] = "projected " + strings.Join(what, ", ")
		default:
			sources[v.Name] = v.Kind
		}
	}
	convert := func(cs []container) []PortableContainer {
		var out []PortableContainer
		for _, c := range cs {
			pc := PortableContainer{Name: c.Name, Image: c.Image, Command: c.Command, Args: c.Args, WorkingDir: c.WorkingDir, EnvPrefix: c.Prefix, Probes: c.Probes, CPU: c.CPU, Memory: c.Memory, CPULimit: c.CPULimit, MemoryLimit: c.MemoryLimit}
			for _, p := range c.Ports {
				pc.Ports = append(pc.Ports, p.Port)
				if p.Name != "" {
					if pc.NamedPorts == nil {
						pc.NamedPorts = map[string]int{}
					}
					pc.NamedPorts[p.Name] = p.Port
				}
			}
			for _, p := range c.Checks {
				port, err := strconv.Atoi(p.Port)
				if err != nil {
					port = pc.NamedPorts[p.Port]
				}
				pc.Checks = append(pc.Checks, PortableProbe{Kind: p.Kind, How: p.How, Path: p.Path, Scheme: p.Scheme, Port: port, Command: p.Command,
					InitialDelaySeconds: p.InitialDelay, PeriodSeconds: p.Period, TimeoutSeconds: p.Timeout, FailureThreshold: p.Failures})
			}
			for _, e := range c.Env {
				pc.Env = append(pc.Env, PortableEnv{Name: e.Name, Value: e.Value, Secret: e.Secret, ConfigMap: e.ConfigMap, Key: e.Key, Field: e.Field})
			}
			for _, s := range c.EnvFrom {
				pc.EnvFrom = append(pc.EnvFrom, "Secret "+s)
			}
			for _, s := range c.ConfigFrom {
				pc.EnvFrom = append(pc.EnvFrom, "ConfigMap "+s)
			}
			for _, m := range c.Mounts {
				pc.Mounts = append(pc.Mounts, PortableMount{Path: m.Path, Volume: m.Volume, Source: sources[m.Volume], SubPath: m.SubPath, Files: mountFiles(m, items[m.Volume])})
			}
			out = append(out, pc)
		}
		return out
	}
	pw.Containers, pw.Init = convert(w.Containers), convert(w.Init)
	if pw.Containers == nil {
		pw.Containers = []PortableContainer{}
	}
	return pw
}

// workloadFit is what keeps a Deployment, the migration or a CronJob off a
// container service.
func (b *builder) workloadFit(w *workload) map[platform.Name]Fit {
	on := runs()
	if w == nil {
		return on
	}
	refuse := func(why string, platforms ...platform.Name) {
		if len(platforms) == 0 {
			platforms = containerPlatforms()
		}
		for _, n := range platforms {
			if on[n].Runs {
				on[n] = Fit{Why: why}
			}
		}
	}
	if len(w.Host) > 0 {
		refuse(fmt.Sprintf("shares the node's %s, and a container service has no node to share", strings.Join(w.Host, ", ")))
	}
	for _, c := range w.all() {
		if c.Privileged {
			refuse(fmt.Sprintf("container %s asks for the node's privileges", c.Name))
		}
		if c.WorkingDir != "" {
			refuse(fmt.Sprintf("container %s sets workingDir %s, and Container Apps has no setting for the directory a container starts in: set WORKDIR in the image", c.Name, c.WorkingDir), platform.ContainerApps)
		}
		for _, e := range c.Env {
			if e.Field != "" {
				refuse(fmt.Sprintf("container %s takes %s from the pod's own field %s, which a container service does not have", c.Name, e.Name, e.Field))
			}
		}
	}
	for _, v := range w.PodVolumes {
		switch v.Kind {
		case "hostPath":
			refuse(fmt.Sprintf("mounts the node's path %s", v.Ref))
		case "configMap":
			refuse(fmt.Sprintf("mounts ConfigMap %s as files, which a container service does not take for now: give its keys as variables", v.Ref))
		case "secret":
			if notYet := secretFilesNotYet(); len(notYet) > 0 {
				refuse(fmt.Sprintf("mounts Secret %s as files, which a container service does not take for now: give its keys as variables", v.Ref), notYet...)
			}
		case "projected":
			if v.Token {
				refuse("mounts a service account token, for calling the Kubernetes API")
			} else {
				refuse(fmt.Sprintf("mounts %s as files, which a container service does not take for now: give its keys as variables", strings.Join(v.Sources, ", ")))
			}
		case "persistentVolumeClaim", "emptyDir":
		default:
			refuse(fmt.Sprintf("mounts a %s volume, which Differently has no translation of", v.Kind))
		}
	}
	b.secretFilesFit(w, refuse)
	kinds := map[string]podVolume{}
	for _, v := range w.PodVolumes {
		kinds[v.Name] = v
	}
	for _, c := range w.all() {
		for _, m := range c.Mounts {
			// One folder of a claim or an emptyDir: Container Apps mounts
			// it; ECS and Cloud Run mount a volume whole, and the whole
			// volume at the path is not what the chart asks.
			if v := kinds[m.Volume]; m.SubPath != "" && (v.Kind == "persistentVolumeClaim" || v.Kind == "emptyDir") {
				why := fmt.Sprintf("container %s mounts %s of volume %s alone at %s (subPath), and %%s mounts a volume whole: mount the volume, and read %s in it", c.Name, m.SubPath, m.Volume, m.Path, m.SubPath)
				refuse(fmt.Sprintf(why, "ECS"), platform.ECS)
				refuse(fmt.Sprintf(why, "Cloud Run"), platform.CloudRun)
			}
		}
	}
	for _, c := range w.Init {
		if c.Sidecar {
			refuse(fmt.Sprintf("init container %s keeps running beside the others (restartPolicy: Always), and a container service runs an init container to its end before it starts them: make it one of the pod's containers", c.Name))
		}
	}
	if w.Recreate {
		// Stopping the old before the new is a setting on ECS. Cloud Run
		// and Container Apps start the new revision while the old one
		// runs, which a claim written by one pod at a time cannot take.
		for _, v := range w.PodVolumes {
			if v.Kind == "persistentVolumeClaim" {
				why := fmt.Sprintf("says strategy: Recreate and mounts PersistentVolumeClaim %s, so its pods must stop before the new ones start; %%s starts the new revision while the old one runs, and both would write the volume", v.Ref)
				refuse(fmt.Sprintf(why, "Cloud Run"), platform.CloudRun)
				refuse(fmt.Sprintf(why, "Container Apps"), platform.ContainerApps)
				break
			}
		}
	}
	if len(w.Init) > 0 {
		var names []string
		for _, c := range w.Init {
			names = append(names, c.Name)
		}
		refuse(fmt.Sprintf("has init containers (%s) that must finish before the others start, and Cloud Run cannot order containers that way", strings.Join(names, ", ")), platform.CloudRun)
	}
	if w.Kind == "Deployment" {
		var listening []string
		for _, c := range w.Containers {
			if len(c.Ports) > 0 {
				listening = append(listening, c.Name)
			}
		}
		if len(listening) > 1 {
			why := fmt.Sprintf("has %d containers that listen (%s), and %%s sends requests to one container of each service", len(listening), strings.Join(listening, ", "))
			refuse(fmt.Sprintf(why, "Cloud Run"), platform.CloudRun)
			refuse(fmt.Sprintf(why, "Container Apps"), platform.ContainerApps)
		}
	}
	return on
}

// secretFilesFit refuses on Cloud Run the Secret files it cannot mount.
// Cloud Run mounts each key of a Secret as a secret of its own, in a
// directory that holds that file alone: so every key must be named (items
// or subPath), each in a directory no other file or volume uses, and none
// in the directories Cloud Run mounts nothing in.
func (b *builder) secretFilesFit(w *workload, refuse func(string, ...platform.Name)) {
	volumes := map[string]podVolume{}
	for _, v := range w.PodVolumes {
		volumes[v.Name] = v
	}
	for _, c := range w.all() {
		dirs := map[string][]string{}
		for _, m := range c.Mounts {
			v := volumes[m.Volume]
			if v.Kind != "secret" {
				dirs[m.Path] = append(dirs[m.Path], "volume "+m.Volume)
				continue
			}
			files := mountFiles(m, v.Items)
			if len(files) == 0 {
				refuse(fmt.Sprintf("container %s mounts every key of Secret %s in %s, and Cloud Run mounts each key on its own: name the keys it reads, with items or subPath", c.Name, v.Ref, m.Path), platform.CloudRun)
				continue
			}
			for _, f := range files {
				dir := path.Dir(f.Path)
				if dir == "/" || slices.ContainsFunc([]string{"/dev", "/proc", "/sys"}, func(p string) bool { return dir == p || strings.HasPrefix(dir, p+"/") }) {
					refuse(fmt.Sprintf("container %s mounts key %s of Secret %s at %s, and Cloud Run mounts no secret in %s", c.Name, f.Key, v.Ref, f.Path, dir), platform.CloudRun)
				}
				dirs[dir] = append(dirs[dir], fmt.Sprintf("key %s of Secret %s", f.Key, v.Ref))
			}
		}
		for _, dir := range sortedKeys(dirs) {
			if len(dirs[dir]) > 1 {
				refuse(fmt.Sprintf("container %s puts %s in %s, and Cloud Run mounts one secret or volume in a directory", c.Name, strings.Join(dirs[dir], " and "), dir), platform.CloudRun)
			}
		}
	}
}

// mountFiles are the files a Secret or ConfigMap volume puts in a
// container: with subPath, the one item it names, at the mount's path.
func mountFiles(m mount, items []volumeItem) []PortableFile {
	var out []PortableFile
	for _, it := range items {
		file := it.Path
		if file == "" {
			file = it.Key
		}
		switch {
		case m.SubPath == "":
			out = append(out, PortableFile{Key: it.Key, Path: strings.TrimSuffix(m.Path, "/") + "/" + file})
		case m.SubPath == file:
			out = append(out, PortableFile{Key: it.Key, Path: m.Path})
		}
	}
	if len(items) == 0 && m.SubPath != "" {
		// Every key is a file of its own name; subPath picks one.
		out = append(out, PortableFile{Key: m.SubPath, Path: m.Path})
	}
	return out
}

func (b *builder) address(o object) *PortableAddress {
	spec := asMap(o.raw["spec"])
	a := &PortableAddress{Type: asString(spec["type"]), Workloads: b.servedBy[o.Name]}
	if a.Type == "" {
		a.Type = "ClusterIP"
	}
	for _, p := range asList(spec["ports"]) {
		pm := asMap(p)
		n, _ := asInt(pm["port"])
		a.Ports = append(a.Ports, PortablePort{Name: asString(pm["name"]), Port: n, Target: asString(pm["targetPort"])})
	}
	return a
}

func (b *builder) addressFit(name string, a *PortableAddress) map[platform.Name]Fit {
	on := runs()
	if len(a.Ports) > 1 {
		on[platform.CloudRun] = Fit{Why: fmt.Sprintf("has %d ports, and a Cloud Run service takes requests on one", len(a.Ports))}
	}
	return on
}

// dataFit is where a Secret or a ConfigMap (kind) runs: read as files, a
// ConfigMap keeps a chart on a cluster, and a Secret keeps it off the
// container services that do not put its files in place yet.
func (b *builder) dataFit(kind string, d *PortableData) map[platform.Name]Fit {
	on := runs()
	for _, r := range d.ReadBy {
		if !strings.HasSuffix(r, ", as files") {
			continue
		}
		why := fmt.Sprintf("%s reads it as files, which a container service does not take for now: give its keys as variables", strings.TrimSuffix(r, ", as files"))
		if kind != "Secret" {
			return only(why)
		}
		for _, n := range secretFilesNotYet() {
			on[n] = Fit{Why: why}
		}
		return on
	}
	return on
}

// secretFilesNotYet are the container services that do not put a Secret
// mounted as files in place yet. ECS writes the files into a task volume,
// from the stack's secret, before the containers start; Cloud Run mounts
// each key as a secret volume of its own (secretFilesFit says where it
// cannot); Container Apps mounts them as a secret volume from the stack's
// vault.
func secretFilesNotYet() []platform.Name {
	var out []platform.Name
	for _, n := range containerPlatforms() {
		if n != platform.ECS && n != platform.CloudRun && n != platform.ContainerApps {
			out = append(out, n)
		}
	}
	return out
}

// pods is how many pods the workloads run at once: each one's replicas, at
// its autoscaler's maximum, or one.
func (b *builder) pods(users []string) int {
	pods := 0
	for _, user := range users {
		w := b.ws[user]
		switch {
		case w == nil:
		case b.scales[user] != nil:
			pods += b.scales[user].Max
		case w.Replicas != nil:
			pods += *w.Replicas
		default:
			pods++
		}
	}
	return pods
}

func (b *builder) volumeFit(v *PortableVolume) map[platform.Name]Fit {
	if v.Block {
		return only("a block device (volumeMode: Block); a container service mounts file systems only")
	}
	on := runs()
	if !contains(v.AccessModes, "ReadWriteMany") && (len(v.UsedBy) > 1 || v.Pods > 1) {
		on = only(fmt.Sprintf("is %s and used by %s; on a container service a volume is shared by every task, so it must be ReadWriteMany or used by one pod", strings.Join(v.AccessModes, ", "), strings.Join(v.UsedBy, ", ")))
	}
	if on[platform.CloudRun].Runs && v.CloudRunStorage() == CloudRunFilestore {
		if size, ok := Quantity(v.Size); ok && size > FilestoreLargest {
			on[platform.CloudRun] = Fit{Why: fmt.Sprintf("asks for %s, and on Cloud Run a claim one pod writes is a Filestore share, which holds at most 63.9 TiB", v.Size)}
		}
	}
	return on
}

// cloudRunNotes say what each claim becomes on Cloud Run, and where each
// Secret file hides what the image has.
func (b *builder) cloudRunNotes() []string {
	var notes []string
	for _, o := range b.p.Objects {
		if o.Workload == nil || !o.On[platform.CloudRun].Runs {
			continue
		}
		for _, c := range o.Workload.Containers {
			for _, m := range c.Mounts {
				if !strings.HasPrefix(m.Source, "Secret ") {
					continue
				}
				for _, f := range m.Files {
					notes = append(notes, fmt.Sprintf("%s, container %s: key %s of %s is the file %s; on Cloud Run %s holds that file alone, and what the image has there is hidden", o, c.Name, f.Key, m.Source, f.Path, path.Dir(f.Path)))
				}
			}
		}
	}
	for _, o := range b.p.Objects {
		v := o.Volume
		if v == nil || !o.On[platform.CloudRun].Runs {
			continue
		}
		modes := strings.Join(v.AccessModes, ", ")
		if modes == "" {
			modes = "no access mode"
		}
		switch v.CloudRunStorage() {
		case CloudRunBucket:
			notes = append(notes, fmt.Sprintf("%s: %s and shared by %s, so on Cloud Run it is a Cloud Storage bucket mounted with Cloud Storage FUSE, which has no file locks: nothing like SQLite may keep its files there", o, modes, strings.Join(v.UsedBy, ", ")))
		default:
			notes = append(notes, fmt.Sprintf("%s: %s, used by one pod, so on Cloud Run it is a Filestore share over NFS, never a Cloud Storage bucket; Filestore's smallest instance holds 1 TiB, and the old and new revisions both mount it while an update moves traffic", o, modes))
		}
	}
	return notes
}

// readAutoscale reads a HorizontalPodAutoscaler of autoscaling/v1 or v2
// (and v2's betas): what it scales, its minimum and maximum, and its CPU
// target. why says what of it a container service cannot follow.
func readAutoscale(o object) (a *PortableAutoscale, why string) {
	spec := asMap(o.raw["spec"])
	ref := asMap(spec["scaleTargetRef"])
	a = &PortableAutoscale{Target: strings.TrimSpace(asString(ref["kind"]) + " " + asString(ref["name"])), Min: 1, CPU: 80}
	if n, ok := asInt(spec["minReplicas"]); ok {
		a.Min = n
	}
	a.Max, _ = asInt(spec["maxReplicas"])
	if n, ok := asInt(spec["targetCPUUtilizationPercentage"]); ok {
		a.CPU = n
	}
	var other []string
	for _, m := range asList(spec["metrics"]) {
		mm := asMap(m)
		r := asMap(mm["resource"])
		target := asMap(r["target"])
		utilization, ok := asInt(target["averageUtilization"])
		if !ok && target == nil {
			utilization, ok = asInt(r["targetAverageUtilization"]) // v2beta1
		}
		switch {
		case asString(mm["type"]) == "Resource" && asString(r["name"]) == "cpu" && ok && (target == nil || asString(target["type"]) == "Utilization"):
			a.CPU = utilization
		case asString(mm["type"]) == "Resource":
			other = append(other, fmt.Sprintf("%s as %s", asString(r["name"]), orWord(asString(target["type"]), "a value")))
		default:
			other = append(other, orWord(strings.ToLower(asString(mm["type"])), "an unnamed")+" metric")
		}
	}
	switch {
	case a.Target == "" || asString(ref["name"]) == "":
		return a, "names nothing to scale (spec.scaleTargetRef)"
	case len(other) > 0:
		return a, fmt.Sprintf("scales on %s, and a container service follows only the CPU's average use in percent of the request (resource cpu, type Utilization)", strings.Join(other, ", "))
	case a.Max < 1 || a.Min > a.Max:
		return a, fmt.Sprintf("asks for between %d and %d replicas", a.Min, a.Max)
	case a.Min < 0 || a.CPU < 1 || a.CPU > 100:
		return a, fmt.Sprintf("asks for %d replicas at least and a CPU target of %d%%, and a container service takes 0 or more replicas and a target from 1%% to 100%%", a.Min, a.CPU)
	}
	return a, ""
}

// scaleFit is why a container service cannot scale what an autoscaler
// names, "" when it can: one of the chart's Deployments, scaled by this
// autoscaler alone.
func (b *builder) scaleFit(a *PortableAutoscale) string {
	w := b.ws[a.Target]
	switch {
	case w == nil || w.Kind != "Deployment" || w.Hook != "":
		return fmt.Sprintf("scales %s, which is not one of the chart's Deployments; a container service scales only those", a.Target)
	case len(b.scaledBy[a.Target]) > 1:
		return fmt.Sprintf("%s is scaled by %d HorizontalPodAutoscalers (%s), which would fight over its count", a.Target, len(b.scaledBy[a.Target]), strings.Join(b.scaledBy[a.Target], ", "))
	}
	return ""
}

func orWord(s, otherwise string) string {
	if s == "" {
		return otherwise
	}
	return s
}

// routes are an Ingress's rules.
func routes(o object) []PortablePath {
	spec := asMap(o.raw["spec"])
	var out []PortablePath
	if d := asMap(spec["defaultBackend"]); d != nil {
		s := asMap(d["service"])
		out = append(out, PortablePath{Service: asString(s["name"]), Port: portName(asMap(s["port"]))})
	}
	for _, r := range asList(spec["rules"]) {
		rule := asMap(r)
		host := asString(rule["host"])
		for _, p := range asList(asMap(rule["http"])["paths"]) {
			pm := asMap(p)
			s := asMap(asMap(pm["backend"])["service"])
			out = append(out, PortablePath{Host: host, Path: asString(pm["path"]), PathType: asString(pm["pathType"]), Service: asString(s["name"]), Port: portName(asMap(s["port"]))})
		}
	}
	return out
}

func portName(p map[string]any) string {
	if n := asString(p["name"]); n != "" {
		return n
	}
	return asString(p["number"])
}

// --- Cloud Run's address rewrite.
//
// Cloud Run has no names between services: each has an internal HTTPS
// address of its own. A value that is an address of one of the chart's
// Services, as scheme://NAME:PORT, NAME.NAMESPACE or
// NAME.NAMESPACE.svc.cluster.local, becomes that service's address with
// the port dropped. A value that mentions a Service any other way keeps the
// chart off Cloud Run, and the value is named.

// hostToken finds the host names in a value.
var hostToken = regexp.MustCompile(`[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*`)

// urlForm is a value that is one URL: scheme, host, optional port and path.
var urlForm = regexp.MustCompile(`^([a-z][a-z0-9+.-]*)://([A-Za-z0-9.-]+)(?::([0-9]+))?(/.*)?$`)

// hostForm is a value that is one host, with an optional port.
var hostForm = regexp.MustCompile(`^([A-Za-z0-9.-]+)(?::([0-9]+))?$`)

// portNext is a port right after a host.
var portNext = regexp.MustCompile(`^:[0-9]`)

// rewriteSchemes are the schemes Cloud Run serves, and what each becomes.
var rewriteSchemes = map[string]string{"http": "https", "https": "https", "ws": "wss", "wss": "wss"}

// serviceOf says which Service a host names, and whether the host is one
// of the long forms: NAME.NAMESPACE, NAME.NAMESPACE.svc or
// NAME.NAMESPACE.svc.cluster.local.
func (b *builder) serviceOf(host string, services map[string]bool) (name string, long bool) {
	h := strings.ToLower(host)
	if services[h] {
		return h, false
	}
	for _, suffix := range []string{".svc.cluster.local", ".svc", ""} {
		if rest, ok := strings.CutSuffix(h, "."+b.namespace+suffix); ok && services[rest] {
			return rest, true
		}
	}
	return "", false
}

// mentions are the Services a value names as a host: a long form anywhere,
// or the short name after a scheme or an @, before a port, or as the whole
// value.
func (b *builder) mentions(value string, services map[string]bool) []string {
	var out []string
	for _, loc := range hostToken.FindAllStringIndex(value, -1) {
		host := value[loc[0]:loc[1]]
		name, long := b.serviceOf(host, services)
		if name == "" {
			continue
		}
		before, after := value[:loc[0]], value[loc[1]:]
		short := strings.HasSuffix(before, "//") || strings.HasSuffix(before, "@") || portNext.MatchString(after) || (before == "" && after == "")
		if (long || short) && !contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// rewrite is what Cloud Run makes of a value that names service: the new
// value, or "" when it cannot be rewritten.
func (b *builder) rewrite(value, service string, services map[string]bool) string {
	if m := urlForm.FindStringSubmatch(value); m != nil {
		scheme, ok := rewriteSchemes[strings.ToLower(m[1])]
		if name, _ := b.serviceOf(m[2], services); ok && name == service {
			return scheme + "://{" + service + "}" + m[4]
		}
		return ""
	}
	if m := hostForm.FindStringSubmatch(value); m != nil {
		if name, long := b.serviceOf(m[1], services); long && name == service {
			return "{" + service + "}"
		}
	}
	return ""
}

// values are every value of the chart a Service's address may be in, with
// where each is. A helm test hook's are left out: only `helm test` runs it,
// on a cluster, so no container service has to reach a Service from it.
func (b *builder) values() [][2]string {
	var out [][2]string
	for _, o := range b.objects {
		if hasHook(o.Annotations["helm.sh/hook"], "test") {
			continue
		}
		switch o.Kind {
		case "ConfigMap":
			data := asMap(o.raw["data"])
			for _, k := range sortedKeys(data) {
				out = append(out, [2]string{fmt.Sprintf("ConfigMap %s, key %s", o.Name, k), asString(data[k])})
			}
		}
		w := b.ws[o.Kind+" "+o.Name]
		if w == nil {
			continue
		}
		for _, c := range w.all() {
			at := fmt.Sprintf("%s, container %s", w, c.Name)
			for _, e := range c.Env {
				if e.Value != "" {
					out = append(out, [2]string{at + ", env " + e.Name, e.Value})
				}
			}
			for i, a := range c.Command {
				out = append(out, [2]string{fmt.Sprintf("%s, command[%d]", at, i), a})
			}
			for i, a := range c.Args {
				out = append(out, [2]string{fmt.Sprintf("%s, args[%d]", at, i), a})
			}
		}
	}
	return out
}

func (b *builder) rewrites() {
	services := map[string]bool{}
	for _, o := range b.p.Objects {
		if o.Kind == "Service" {
			services[strings.ToLower(o.Name)] = true
		}
	}
	if len(services) == 0 {
		return
	}
	for _, v := range b.values() {
		for _, name := range b.mentions(v[1], services) {
			b.p.Rewrites = append(b.p.Rewrites, Rewrite{Where: v[0], Value: v[1], Service: name, To: b.rewrite(v[1], name, services)})
		}
	}
	sort.SliceStable(b.p.Rewrites, func(i, j int) bool { return b.p.Rewrites[i].Where < b.p.Rewrites[j].Where })
}

// fits sums each platform up: every object it cannot run, for Cloud Run
// every value it cannot rewrite, and for ECS every Job that calls a
// Service.
func (b *builder) fits() {
	for _, n := range platform.All {
		f := PlatformFit{Platform: n, Runs: true}
		for _, o := range b.p.Objects {
			if fit := o.On[n]; !fit.Runs {
				f.Reasons = append(f.Reasons, o.String()+": "+fit.Why)
			}
		}
		if n == platform.CloudRun {
			for _, r := range b.p.Rewrites {
				if r.To == "" {
					f.Reasons = append(f.Reasons, fmt.Sprintf("%s: %q names Service %s in a form Cloud Run cannot rewrite; write it as scheme://%s:PORT or %s.%s.svc.cluster.local", r.Where, r.Value, r.Service, r.Service, r.Service, b.namespace))
				}
			}
		}
		switch n {
		case platform.ECS:
			f.Notes = b.ecsNotes()
			// Service Connect gives names to ECS services only: a task run
			// once, as the migration or a schedule is, has no name to call.
			for _, r := range b.p.Rewrites {
				if strings.HasPrefix(r.Where, "Job ") || strings.HasPrefix(r.Where, "CronJob ") {
					f.Reasons = append(f.Reasons, fmt.Sprintf("%s: %q calls Service %s, and on ECS a task that runs once reaches no service by its name: Service Connect names reach only from services. Call its public address, or keep the stack on a cluster", r.Where, r.Value, r.Service))
				}
			}
		case platform.CloudRun:
			f.Notes = b.cloudRunNotes()
		}
		if n != platform.Cluster {
			f.Notes = append(f.Notes, b.notes...)
		}
		f.Runs = len(f.Reasons) == 0
		b.p.Platforms = append(b.p.Platforms, f)
	}
}

// ecsNotes: on ECS a service no load balancer reaches is checked by a
// container health check, which runs a program in the image. An HTTP probe
// has none to run, so its readiness falls back to the task staying up.
func (b *builder) ecsNotes() []string {
	var notes []string
	for _, key := range sortedKeys(b.ws) {
		w := b.ws[key]
		if w.Kind != "Deployment" || w.Hook != "" {
			continue
		}
		public := false
		for service, served := range b.servedBy {
			public = public || (b.public[service] && contains(served, key))
		}
		if public {
			continue
		}
		for _, c := range w.Containers {
			for _, p := range c.Probes {
				if strings.HasPrefix(p, "readiness http ") {
					notes = append(notes, fmt.Sprintf("%s, container %s: no Ingress reaches it, so on ECS its HTTP readiness probe becomes a container health check, which needs a program in the image to run; the chart gives none, so readiness falls back to the task staying up", key, c.Name))
				}
			}
		}
	}
	return notes
}
