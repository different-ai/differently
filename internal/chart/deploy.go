package chart

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/platform"
)

// Stack is one entry of the setup file's `stacks`: an application from one
// chart, on one target.
type Stack struct {
	// Release is the chart: an oci:// address, or a folder beside the
	// setup file.
	Release string `json:"release"`
	// Version is the chart version.
	Version string `json:"version,omitempty"`
	// Target is the setup file's target whose cluster runs it.
	Target string `json:"target"`
	// RunsOn is where the stack runs on its target: cluster, ecs,
	// cloud-run or container-apps (docs/stacks/platforms.md). Left out,
	// the rules there choose.
	RunsOn platform.Name `json:"runsOn,omitempty"`
	// Namespace defaults to the stack's name.
	Namespace string `json:"namespace,omitempty"`
	// Profile is evaluation, small or production.
	Profile string `json:"profile,omitempty"`
	// Parts are the description's optional pieces to turn on.
	Parts []string `json:"parts,omitempty"`
	// Inputs answer what the description asks.
	Inputs map[string]string `json:"inputs,omitempty"`
	// Needs change how a need is met.
	Needs map[string]StackNeed `json:"needs,omitempty"`
	// Values are chart values by dotted path, never a secret.
	Values map[string]any `json:"values,omitempty"`
	// Secrets give the Secret keys the description leaves to the person
	// installing, each as a credential reference.
	Secrets map[string]string `json:"secrets,omitempty"`
	// Files are Helm values files, merged last.
	Files []string `json:"files,omitempty"`
	// Description is the chart's description file, for a chart that does
	// not carry its own stack.yaml yet.
	Description string `json:"description,omitempty"`
	// Context is a kubectl context to deploy to instead of the target's
	// cluster: a cluster Differently did not create.
	Context string `json:"context,omitempty"`
	// Registry signs in to a private registry, to pull the chart and for
	// the cluster to pull its images.
	Registry *Registry `json:"registry,omitempty"`
	// Ingress changes how the application is reached, for a cluster with
	// an ingress controller or a certificate issuer of its own.
	Ingress *StackIngress `json:"ingress,omitempty"`
	Egress  *StackEgress  `json:"egress,omitempty"`
	// Storage is how the files of the chart's claims are kept off a
	// cluster (docs/stacks/platforms.md).
	Storage *StackStorage `json:"storage,omitempty"`
	// Updates move the stack to newer versions within its range
	// (docs/stacks/updates.md).
	Updates *StackUpdates `json:"updates,omitempty"`
	// CI deploys the stack from a repository's workflow when a change
	// merges, instead of the updater (docs/stacks/ci.md).
	CI *StackCI `json:"ci,omitempty"`
}

// StackCI is the repository and branch whose workflow deploys a stack:
// differently diff on each pull request, differently apply on each merge.
type StackCI struct {
	// GitHub is the repository, as owner/name.
	GitHub string `json:"github"`
	// Branch is the branch whose merges are applied; default main.
	Branch string `json:"branch,omitempty"`
}

// DefaultCIBranch is the branch a stack's CI applies when it names none.
const DefaultCIBranch = "main"

// BranchOf is the branch whose merges are applied.
func (c *StackCI) BranchOf() string {
	if c == nil || c.Branch == "" {
		return DefaultCIBranch
	}
	return c.Branch
}

// StackStorage is how a container service keeps the files of the
// chart's claims.
type StackStorage struct {
	// BackupDays is how many days the daily backups of each claim's share
	// are kept, as a bucket's backupDays: 0 keeps none, and Differently's
	// default is 7.
	BackupDays *int `json:"backupDays,omitempty"`
}

// StackUpdates is how a stack is kept up to date.
type StackUpdates struct {
	// Auto updates without a person, inside the window, from a signed feed.
	Auto bool `json:"auto,omitempty"`
	// Channel is the feed's channel to follow; default stable.
	Channel string `json:"channel,omitempty"`
	// Window is when an update may start.
	Window *UpdateWindow `json:"window,omitempty"`
	// Watch is how long the application must stay healthy after an
	// update, as a Go duration; default 5m.
	Watch string `json:"watch,omitempty"`
	// Runner is cluster (a CronJob beside the application) or external
	// (anything that runs differently update --due).
	Runner string `json:"runner,omitempty"`
	// Cluster is how the in-cluster updater runs.
	Cluster *UpdateRunner `json:"cluster,omitempty"`
	// Feed replaces the chart's feed address, for a mirror.
	Feed string `json:"feed,omitempty"`
	// Keys replace the chart's keys.
	Keys []string `json:"keys,omitempty"`
}

// UpdateWindow is when an update may start.
type UpdateWindow struct {
	Days     []string `json:"days,omitempty"`
	Start    string   `json:"start,omitempty"`
	Hours    int      `json:"hours,omitempty"`
	TimeZone string   `json:"timeZone,omitempty"`
}

// UpdateRunner is what the in-cluster updater's pod looks like.
type UpdateRunner struct {
	Image          string                `json:"image,omitempty"`
	ServiceAccount *UpdateServiceAccount `json:"serviceAccount,omitempty"`
	Resources      map[string]any        `json:"resources,omitempty"`
	NodeSelector   map[string]string     `json:"nodeSelector,omitempty"`
	Tolerations    []map[string]any      `json:"tolerations,omitempty"`
}

// UpdateServiceAccount carries annotations for a cloud's workload
// identity.
type UpdateServiceAccount struct {
	Annotations map[string]string `json:"annotations,omitempty"`
}

// Runners of a stack's updater.
const (
	RunnerCluster  = "cluster"
	RunnerExternal = "external"
)

// RunnerOf is who runs the stack's updater: cluster unless it says
// external.
func (u *StackUpdates) RunnerOf() string {
	if u == nil || u.Runner == "" {
		return RunnerCluster
	}
	return u.Runner
}

// InCluster says whether apply installs the updater beside the stack.
func (u *StackUpdates) InCluster() bool {
	return u != nil && u.Auto && u.RunnerOf() == RunnerCluster
}

// What `differently cloud apply` installs on every cluster: one ingress
// controller under this IngressClass and one cert-manager ClusterIssuer.
const (
	DefaultIngressClass = "differently"
	DefaultIssuer       = "differently"
	// IssuerAnnotation is how an Ingress asks cert-manager for a certificate.
	IssuerAnnotation = "cert-manager.io/cluster-issuer"
)

// StackIngress replaces the cluster's own ingress class or issuer.
type StackIngress struct {
	// Class is the IngressClass; default: differently.
	Class string `json:"class,omitempty"`
	// Issuer is the cert-manager ClusterIssuer; default: differently. Set
	// to "" for no certificate: no annotation and no tls on the Ingress.
	// An Ingress whose chart writes its tls entry itself (tlsSecret) still
	// names its certificate Secret, which nothing then writes.
	Issuer *string `json:"issuer,omitempty"`
}

// Registry is the sign-in to a private registry. Username and Password are
// credential references (env:NAME or file:/path), never the values.
type Registry struct {
	// Host is the registry, such as ghcr.io. It defaults to the host of an
	// oci:// release.
	Host     string `json:"host,omitempty"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// RegistryHost is the registry a stack signs in to: the one it names, or
// the host of its oci:// release.
func (s Stack) RegistryHost() string {
	if s.Registry == nil {
		return ""
	}
	if s.Registry.Host != "" {
		return s.Registry.Host
	}
	if rest, ok := strings.CutPrefix(s.Release, "oci://"); ok {
		host, _, _ := strings.Cut(rest, "/")
		return host
	}
	return ""
}

// StackNeed changes how one need is met.
type StackNeed struct {
	Cloudflare *Cloudflare `json:"cloudflare,omitempty"`
	Vercel     *Vercel     `json:"vercel,omitempty"`

	// Provider is managed (the cloud's own service) or container (in the
	// cluster). Empty takes the profile's default.
	Provider string `json:"provider,omitempty"`
	// Existing is a credential reference to the connection of one that is
	// already running. Nothing is created.
	// For an objectStorage need it is written as a mapping instead, and is
	// read into Bucket.
	Existing string `json:"existing,omitempty"`
	// Bucket is the bucket an objectStorage need's `existing` describes.
	Bucket *Bucket `json:"-"`

	Size               string `json:"size,omitempty"`
	StorageGiB         int    `json:"storageGiB,omitempty"`
	BackupDays         *int   `json:"backupDays,omitempty"`
	HighAvailability   *bool  `json:"highAvailability,omitempty"`
	DeletionProtection *bool  `json:"deletionProtection,omitempty"`
	MaintenanceWindow  string `json:"maintenanceWindow,omitempty"`

	// What a sandboxes need takes instead. Organization and Project name
	// where the application's sandboxes are kept, each found by name and
	// created when missing; the defaults are "applications" and the
	// stack's name.
	Organization string `json:"organization,omitempty"`
	Project      string `json:"project,omitempty"`
	// Template is the template the application asks sandboxes from.
	Template string `json:"template,omitempty"`
	// URL is the address the application's pods reach this installation
	// at, when it is not the one the command line uses.
	URL string `json:"url,omitempty"`
}

func (n StackNeed) hasSandboxSettings() bool {
	return n.Organization != "" || n.Project != "" || n.Template != "" || n.URL != ""
}

func (n StackNeed) hasSettings() bool {
	return n.Size != "" || n.StorageGiB != 0 || n.BackupDays != nil || n.HighAvailability != nil || n.DeletionProtection != nil || n.MaintenanceWindow != ""
}

// How a need is met.
const (
	Managed   = "managed"   // the cloud's own service, created for this stack
	Container = "container" // a container Differently runs in the cluster
	Existing  = "existing"  // one that is already running, given by reference
	Unused    = "unused"    // an optional need this stack does without
	// Provided is a sandboxes need: this installation gives the application
	// a project of its own and a key for it.
	Provided = "installation"
)

// Deployment is what deploying a stack takes, worked out from the chart's
// description and the setup file's entry alone. Nothing in it is a secret
// value: a Secret key is described by where its value will come from.
type Deployment struct {
	Name      string `json:"name"`
	Release   string `json:"release"`
	Version   string `json:"version,omitempty"`
	Namespace string `json:"namespace"`
	// Secret is the name of the Kubernetes Secret written before Helm runs.
	Secret string `json:"secret"`
	// PullSecret is the name of the image pull Secret written for a stack
	// with a registry sign-in, "" when it has none.
	PullSecret string `json:"pullSecret,omitempty"`
	// ServiceAccount is the name of the Kubernetes service account written
	// before Helm runs, "" when the description names none.
	ServiceAccount string `json:"serviceAccount,omitempty"`
	// IngressClass is the IngressClass the application's Ingress names, and
	// the Ingress of each part turned on that has one of its own; "" when
	// the chart describes no ingress or the stack has no address.
	// The cluster must have it.
	IngressClass string `json:"ingressClass,omitempty"`
	// Hosts are the names the application answers on, sorted.
	Hosts   []string `json:"hosts,omitempty"`
	Profile string   `json:"profile,omitempty"`
	Parts   []string `json:"parts,omitempty"`

	Needs  []NeedUse  `json:"needs,omitempty"`
	Values []ValueUse `json:"values,omitempty"`
	// Keys are the keys of the main Secret.
	Keys []KeyUse `json:"keys,omitempty"`
	// Secrets are the chart's other Secrets, sorted by name.
	Secrets   []SecretUse       `json:"secrets,omitempty"`
	Addresses map[string]string `json:"addresses,omitempty"`
	Files     []string          `json:"files,omitempty"`
	// Trial says the planner was asked about a stack with inputs.address:
	// trial before the ingress controller's address was read, so the
	// addresses stand for the names diff and apply will give it.
	Trial bool `json:"trial,omitempty"`
	// FirstRun are the chart's first-run steps for the parts turned on,
	// with each address made a URL and each key its Secret's name.
	FirstRun []FirstRunUse `json:"firstRun,omitempty"`

	// Problems are why the stack cannot be deployed as written.
	Problems []string `json:"problems,omitempty"`
}

// NeedUse is one need and how this stack meets it.
type NeedUse struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Version string `json:"version,omitempty"`
	How     string `json:"how"`
	// Existing is the credential reference when How is existing.
	Existing string `json:"existing,omitempty"`
	// Bucket is the customer's own bucket when How is existing and the need
	// is object storage. Its two keys are references.
	Bucket *Bucket `json:"bucket,omitempty"`
	// API is what an objectStorage need's application speaks, as the
	// description lists it: s3 when empty.
	API      APIs      `json:"api,omitempty"`
	Settings StackNeed `json:"settings,omitempty"`
}

// ValueUse is one chart value Differently sets.
type ValueUse struct {
	Path string `json:"path"`
	// Value is set unless the value is only known once a need exists.
	Value any `json:"value,omitempty"`
	// Need and Field say which part of which need's connection it takes.
	Need  string `json:"need,omitempty"`
	Field string `json:"field,omitempty"`
	// From says in a word where the value comes from: the description, the
	// profile, a part, the setup file, or Differently itself.
	From string `json:"from"`
}

// Where a Secret key's value comes from.
const (
	Generated = "generated" // made once by Differently and kept
	FromNeed  = "need"      // a need's connection
	FromInput = "input"     // an input or an address: not a secret, set for convenience
	Supplied  = "supplied"  // the person installing gave a credential reference
	Empty     = "empty"     // written empty: an optional need or key this stack does without
)

// KeyUse is one key of the Secret.
type KeyUse struct {
	Key  string `json:"key"`
	From string `json:"from"`
	Need string `json:"need,omitempty"`
	// Needs are several needs whose certificate authorities make one
	// bundle (field caCertificate).
	Needs  []string `json:"needs,omitempty"`
	Field  string   `json:"field,omitempty"`
	Bytes  int      `json:"bytes,omitempty"`
	Rotate string   `json:"rotate,omitempty"`
	// TLSQuery is added to the need's URL when its connection requires TLS.
	TLSQuery string `json:"tlsQuery,omitempty"`
	// Ref is the credential reference of a supplied key.
	Ref string `json:"ref,omitempty"`
	// Value is set for inputs and addresses only.
	Value string `json:"value,omitempty"`
}

// SecretUse is one of the chart's other Secrets, written before Helm runs.
type SecretUse struct {
	// ID is its name in the description; Name is the Kubernetes Secret.
	ID   string   `json:"id"`
	Name string   `json:"name"`
	Keys []KeyUse `json:"keys,omitempty"`
}

// FirstRunUse is one first-run step as this stack reads it.
type FirstRunUse struct {
	Text string `json:"text"`
	// URL is the address the step opens, with its path.
	URL string `json:"url,omitempty"`
	// Secret and Key are the Secret key the step reads. Differently never
	// reads it: it says the person's own command that does.
	Secret string `json:"secret,omitempty"`
	Key    string `json:"key,omitempty"`
}

// AllSecrets is every Secret the stack writes for the chart: the main one
// first, then the others.
func (p *Deployment) AllSecrets() []SecretUse {
	return append([]SecretUse{{Name: p.Secret, Keys: p.Keys}}, p.Secrets...)
}

// Plan works out what deploying the stack takes on the platform it runs
// on. It reads no cluster and no cloud; what it cannot know yet, a managed
// need's host for example, it leaves named. The description must already
// be valid.
//
// A container service runs nothing beside the application: there the
// evaluation profile's needs default to managed ones, which the recipes
// size at their smallest tier for that profile, and provider: container is
// refused.
func (d *Description) Plan(name string, s Stack, on platform.Name) *Deployment {
	p := &Deployment{Name: name, Release: s.Release, Version: s.Version, Namespace: s.Namespace, Secret: name, Profile: s.Profile, Files: s.Files}
	bad := func(format string, a ...any) { p.Problems = append(p.Problems, fmt.Sprintf(format, a...)) }
	if p.Namespace == "" {
		p.Namespace = name
	}
	if s.Release == "" {
		bad("release: name the chart, as an oci:// address or a folder")
	}
	if strings.HasPrefix(s.Release, "oci://") && s.Version == "" {
		bad("version: say which chart version to deploy")
	}
	if s.Target == "" && s.Context == "" {
		bad("target: say which of the setup file's targets runs it")
	}
	if s.Target != "" && s.Context != "" {
		bad("context: give target or context, not both: the chart would go to the context's cluster while a managed need joined the target's network")
	}

	switch {
	case len(d.Profiles) > 0 && s.Profile == "":
		bad("profile: choose one of %s", strings.Join(sortedKeys(d.Profiles), ", "))
	case len(d.Profiles) > 0:
		if _, ok := d.Profiles[s.Profile]; !ok {
			bad("profile: the chart has no profile %s; it has %s", s.Profile, strings.Join(sortedKeys(d.Profiles), ", "))
		}
	case s.Profile != "" && !profileNames[s.Profile]:
		bad("profile: %s is not evaluation, small or production", s.Profile)
	}

	// Parts, with what each requires first.
	seen := map[string]bool{}
	var turnOn func(part, wantedBy string)
	turnOn = func(part, wantedBy string) {
		if seen[part] {
			return
		}
		seen[part] = true
		def, ok := d.Parts[part]
		if !ok {
			if wantedBy == "" {
				bad("parts: the chart has no part %s; it has %s", part, orNone(sortedKeys(d.Parts)))
			}
			return
		}
		for _, r := range def.Requires {
			turnOn(r, part)
		}
		p.Parts = append(p.Parts, part)
	}
	for _, part := range s.Parts {
		turnOn(part, "")
	}
	eff := d.with(p.Parts)

	// Inputs and addresses.
	for _, in := range sortedKeys(s.Inputs) {
		if _, ok := eff.Inputs[in]; !ok {
			bad("inputs.%s: the chart asks for no such input; it asks for %s", in, orNone(sortedKeys(eff.Inputs)))
		}
	}
	for _, in := range sortedKeys(eff.Inputs) {
		if def := eff.Inputs[in]; s.Inputs[in] == "" && !def.Optional {
			example := ""
			if def.Example != "" {
				example = fmt.Sprintf(" For example: %s: %q", in, def.Example)
			}
			bad("inputs.%s: not given, and the chart needs it: %s%s", in, sentenceEnd(def.Description), example)
		}
	}
	if len(eff.Addresses) > 0 {
		p.Addresses = map[string]string{}
		base := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(s.Inputs[AddressInput], "https://"), "http://"), "/")
		if s.AsksTrial() {
			// differently diff and apply put the trial address in the
			// input before they plan (WithAddress). Asked of the planner
			// alone, as a page that previews the stack does, it stands for
			// the address it will be: a name no cluster accepts as a host.
			p.Trial = true
			base = name + "." + TrialPending + "." + TrialDomain
			if why := TrialRefusal(on, s); why != "" {
				bad("inputs.%s: %s", AddressInput, why)
			}
		}
		for _, a := range sortedKeys(eff.Addresses) {
			host := base
			if sub := eff.Addresses[a].Subdomain; sub != "" && base != "" {
				host = sub + "." + base
			}
			p.Addresses[a] = host
		}
	}
	p.FirstRun = firstRunUses(eff, name, p.Addresses)

	// Needs.
	how := map[string]NeedUse{}
	for _, n := range sortedKeys(s.Needs) {
		if _, ok := eff.Needs[n]; !ok {
			bad("needs.%s: the chart has no such need; it has %s", n, orNone(sortedKeys(eff.Needs)))
		}
	}
	required := map[string]bool{}
	for _, n := range d.Profiles[s.Profile].Needs {
		required[n] = true
	}
	for _, n := range sortedKeys(eff.Needs) {
		def := eff.Needs[n]
		ask, asked := s.Needs[n]
		use := NeedUse{Name: n, Type: def.Type, Version: def.Version, API: def.API, Settings: ask}
		if !IsEdgeNeed(def.Type) && (ask.Cloudflare != nil || ask.Vercel != nil) {
			bad("needs.%s: cloudflare and vercel settings belong to an edge need", n)
		}
		if def.Type != "sandboxes" && ask.hasSandboxSettings() {
			bad("needs.%s: organization, project, template and url belong to a sandboxes need; this one is %s", n, def.Type)
		}
		switch {
		case def.Optional && !asked && !required[n]:
			// Left out, whatever its type: an application that runs
			// without sandboxes of its own is deployed without them.
			use.How = Unused
		case IsEdgeNeed(def.Type):
			var err error
			use.How, err = ask.edgeProvider(def.Type)
			use.Existing = ask.Existing
			if err != nil {
				bad("needs.%s: %s", n, err)
			}
		case def.Type == "sandboxes":
			use.How = Provided
			if ask.Provider != "" || ask.Existing != "" || ask.Bucket != nil || ask.hasSettings() {
				bad("needs.%s: sandboxes come from this installation: say organization, project, template or url, and nothing else", n)
			}
			for field, v := range map[string]string{"organization": ask.Organization, "project": ask.Project} {
				if v != "" && !tenantName.MatchString(v) {
					bad("needs.%s.%s: %q is not a name: letters, digits, hyphens, dots and underscores, at most 63", n, field, v)
				}
			}
			if u, err := url.Parse(ask.URL); ask.URL != "" && (err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "") {
				bad("needs.%s.url: give the address the application's pods reach this installation at, such as https://differently.acme.com", n)
			}
		case ask.Existing != "" || ask.Bucket != nil:
			use.How, use.Existing, use.Bucket = Existing, ask.Existing, ask.Bucket
			if ask.Provider != "" {
				bad("needs.%s: give existing or provider, not both", n)
			}
			if ask.hasSettings() {
				bad("needs.%s: size, storage, backups and the like belong to one Differently creates; an existing one keeps its own", n)
			}
			switch {
			case def.Type == ObjectStorage && ask.Bucket == nil:
				bad("needs.%s.existing: a bucket is not one URL; write a mapping with endpoint, bucket, region, accessKey and secretKey, the two keys as credential references (env:NAME or file:/path)", n)
			case def.Type == ObjectStorage:
				for _, problem := range ask.Bucket.Problems() {
					bad("needs.%s.existing.%s", n, problem)
				}
			case ask.Bucket != nil:
				bad("needs.%s.existing: a %s is given as one credential reference to its connection URL (env:NAME or file:/path); the mapping form is for object storage", n, def.Type)
			case !IsReference(ask.Existing):
				bad("needs.%s.existing: give a credential reference to its connection (secret:NAME, env:NAME or file:/path), never the connection itself", n)
			}
		default:
			use.How = ask.Provider
			if use.How == "" {
				use.How = Managed
				if s.Profile == "evaluation" && on == platform.Cluster {
					use.How = Container
				}
			}
			switch use.How {
			case Managed:
			case Container:
				if on != platform.Cluster {
					bad("needs.%s: provider: container runs the %s beside the application on its Kubernetes cluster, and this stack runs on %s, which runs nothing beside it. Leave provider out (the evaluation profile then takes a managed one at its smallest tier), give existing, or set runsOn: cluster", n, def.Type, on.Title())
					break
				}
				if (databaseTypes[def.Type] || def.Type == ObjectStorage) && s.Profile != "evaluation" {
					bad("needs.%s: a %s container is for the evaluation profile only: it has no backups and its data lives on one node. Use provider: managed, or existing", n, def.Type)
				}
				if ask.hasSettings() {
					bad("needs.%s: size, storage, backups and the like belong to a managed one", n)
				}
			default:
				bad("needs.%s.provider: %s is not managed or container", n, ask.Provider)
			}
		}
		how[n] = use
		p.Needs = append(p.Needs, use)
	}

	// Chart values, a later layer replacing an earlier one.
	values := map[string]ValueUse{}
	layer := func(from string, m map[string]Source) {
		for _, path := range sortedKeys(m) {
			src := m[path]
			v := ValueUse{Path: path, From: from}
			switch src.kind() {
			case "plain":
				v.Value = src.Literal
			case "input":
				if s.Inputs[src.Input] == "" {
					continue
				}
				v.Value = s.Inputs[src.Input]
			case "address":
				host := p.Addresses[src.Address]
				if host == "" {
					continue
				}
				v.Value = "https://" + host
				if src.Field == "host" {
					v.Value = host
				}
			case "need":
				if src.Field == HasCACertificate {
					// Known from the plan: whether the bundle holds any.
					v.Value = hasAuthorities(src, how)
					break
				}
				if how[src.Need].How == Unused {
					continue
				}
				v.Need, v.Field = src.Need, src.Field
			default:
				continue
			}
			values[path] = v
		}
	}
	layer("the description", d.Values)
	if s.Profile != "" {
		layer("profile "+s.Profile, d.Profiles[s.Profile].Values)
	}
	for _, part := range p.Parts {
		layer("part "+part, d.Parts[part].Values)
	}
	own := map[string]string{} // the paths Differently sets itself
	for _, path := range d.Secret.paths() {
		own[path] = "the Secret's name"
	}
	for _, id := range sortedKeys(eff.Secrets) {
		for _, path := range eff.Secrets[id].paths() {
			own[path] = "the name of the Secret " + name + "-" + id
		}
	}
	if d.ServiceAccount != nil {
		p.ServiceAccount = name
	}
	for _, path := range d.ServiceAccount.paths() {
		own[path] = "the application's service account"
	}
	// How the application is reached: the same on every cluster.
	ingress := map[string]any{}
	for _, a := range sortedKeys(p.Addresses) {
		if h := p.Addresses[a]; h != "" && !slices.Contains(p.Hosts, h) {
			p.Hosts = append(p.Hosts, h)
		}
	}
	sort.Strings(p.Hosts)
	switch in := d.Ingress; {
	case s.Ingress != nil && on != platform.Cluster:
		// As storage is refused on a cluster: a setting that would be
		// ignored is never taken in silence.
		bad("ingress is for a stack on a cluster, where it names the IngressClass and the certificate issuer; on %s the way in and its certificate are the platform's own: take ingress out", on.Title())
	case in == nil && s.Ingress != nil:
		bad("ingress: the chart's description names no chart values for its Ingress (ingress.class), so there is nothing to set")
	case in != nil && len(p.Hosts) > 0:
		class, issuer := DefaultIngressClass, DefaultIssuer
		if s.Ingress != nil {
			if s.Ingress.Class != "" {
				class = s.Ingress.Class
			}
			if s.Ingress.Issuer != nil {
				issuer = *s.Ingress.Issuer
			}
		}
		p.IngressClass = class
		// Each Ingress the same way: the application's own, then that of
		// each part turned on, each with a certificate Secret of its own.
		set := func(in *IngressValues, of, secret string) {
			ingress[in.Class] = class
			own[in.Class] = "the cluster's ingress class" + of + "; change ingress.class in the stack instead"
			if in.Annotations != "" {
				own[in.Annotations] = "the certificate issuer" + of + "; change ingress.issuer in the stack instead"
				if issuer != "" {
					ingress[in.Annotations] = map[string]any{IssuerAnnotation: issuer}
				}
			}
			if in.TLS != "" {
				own[in.TLS] = "the certificate's names" + of + "; change ingress.issuer in the stack instead"
				if issuer != "" {
					hosts := make([]any, len(p.Hosts))
					for i, h := range p.Hosts {
						hosts[i] = h
					}
					ingress[in.TLS] = []any{map[string]any{"secretName": secret, "hosts": hosts}}
				}
			}
			if in.TLSSecret != "" {
				// The chart writes the tls entry itself and may not render
				// the Ingress without a Secret's name (OpenWork's Workbot
				// does not), so it is given one even with no issuer.
				// Nothing then writes that Secret: the person puts a
				// certificate there, or the controller serves what it
				// serves for a Secret that is missing.
				own[in.TLSSecret] = "the certificate's Secret" + of + "; change ingress.issuer in the stack instead"
				ingress[in.TLSSecret] = secret
			}
		}
		set(in, "", name+"-tls")
		for _, part := range p.Parts {
			if pin := d.Parts[part].Ingress; pin != nil {
				set(pin, ", for part "+part+"'s Ingress", partTLSSecret(name, part))
			}
		}
	}
	if r := s.Registry; r != nil {
		switch {
		case d.PullSecrets.Value == "":
			bad("registry: the chart's description names no chart value for image pull Secrets (pullSecrets.value), so the cluster could not be told to use this sign-in")
		default:
			p.PullSecret = name + "-pull"
			own[d.PullSecrets.Value] = "the image pull Secret"
		}
		if s.RegistryHost() == "" {
			bad("registry.host: name the registry, such as ghcr.io; only an oci:// release says it by itself")
		}
		for field, ref := range map[string]string{"username": r.Username, "password": r.Password} {
			if !IsReference(ref) || strings.HasPrefix(ref, "secret:") {
				bad("registry.%s: give a credential reference (env:NAME or file:/path), never the value", field)
			}
		}
	}
	for _, n := range sortedKeys(eff.Needs) {
		if b := eff.Needs[n].Bundled; b != nil {
			own[b.Value] = "whether the chart runs its own " + eff.Needs[n].Type
		}
	}
	for _, path := range sortedKeys(s.Values) {
		if what, ok := own[path]; ok {
			if strings.HasPrefix(what, "whether") {
				what += "; change needs." + needFor(eff, path) + " instead"
			}
			bad("values.%s: Differently sets this (%s)", path, what)
			continue
		}
		if !pathForm.MatchString(path) {
			bad("values: %q is not a chart value path such as ingress.host; put structured values in a file under files", path)
			continue
		}
		values[path] = ValueUse{Path: path, Value: s.Values[path], From: "the setup file"}
	}
	for _, n := range sortedKeys(eff.Needs) {
		if b := eff.Needs[n].Bundled; b != nil {
			// The chart's own copy stays off: a container is one Differently
			// runs, so its connection is known and goes in the Secret.
			values[b.Value] = ValueUse{Path: b.Value, Value: false, From: "Differently"}
		}
	}
	for _, path := range d.Secret.paths() {
		values[path] = ValueUse{Path: path, Value: p.Secret, From: "Differently"}
	}
	for _, id := range sortedKeys(eff.Secrets) {
		for _, path := range eff.Secrets[id].paths() {
			values[path] = ValueUse{Path: path, Value: name + "-" + id, From: "Differently"}
		}
	}
	for _, path := range d.ServiceAccount.paths() {
		values[path] = ValueUse{Path: path, Value: p.ServiceAccount, From: "Differently"}
	}
	for _, path := range sortedKeys(ingress) {
		values[path] = ValueUse{Path: path, Value: ingress[path], From: "Differently"}
	}
	if p.PullSecret != "" {
		values[d.PullSecrets.Value] = ValueUse{Path: d.PullSecrets.Value, Value: []any{map[string]any{"name": p.PullSecret}}, From: "Differently"}
	}
	for _, path := range sortedKeys(values) {
		p.Values = append(p.Values, values[path])
	}

	// The Secrets' keys. A key belongs to one Secret, so the setup file
	// gives a supplied one by its name alone.
	every := copyMap(eff.Secret.Keys)
	for _, id := range sortedKeys(eff.Secrets) {
		for key, src := range eff.Secrets[id].Keys {
			every[key] = src
		}
	}
	for _, key := range sortedKeys(s.Secrets) {
		src, ok := every[key]
		switch {
		case !ok:
			bad("secrets.%s: the chart reads no such key", key)
		case src.kind() != "":
			bad("secrets.%s: the chart's description already says where this comes from", key)
		case !IsReference(s.Secrets[key]):
			bad("secrets.%s: give a credential reference (secret:NAME, env:NAME or file:/path), never the value", key)
		}
	}
	planKeys := func(keys map[string]Source) []KeyUse {
		var out []KeyUse
		for _, key := range sortedKeys(keys) {
			src := keys[key]
			k := KeyUse{Key: key}
			switch src.kind() {
			case "generate":
				k.From, k.Rotate = Generated, src.Rotate
				if m := generateForm.FindStringSubmatch(src.Generate); m != nil {
					k.Bytes, _ = strconv.Atoi(m[1])
				}
			case "need":
				if len(src.Needs) > 0 {
					// One bundle of the needs this stack uses; one it does
					// without adds nothing, and none leaves the key empty.
					for _, n := range src.Needs {
						if how[n].How != Unused {
							k.Needs = append(k.Needs, n)
						}
					}
					k.From, k.Field = FromNeed, src.Field
					if len(k.Needs) == 0 {
						k.From, k.Needs = Empty, src.Needs
					}
					break
				}
				if how[src.Need].How == Unused {
					// Still named, so a key the need once had can be
					// taken out of the Secret.
					k.From, k.Need, k.Field = Empty, src.Need, src.Field
					break
				}
				k.From, k.Need, k.Field, k.TLSQuery = FromNeed, src.Need, src.Field, src.TLSQuery
				if k.Field == "" {
					k.Field = "url"
				}
			case "input":
				k.From, k.Value = FromInput, s.Inputs[src.Input]
			case "address":
				host := p.Addresses[src.Address]
				if host == "" {
					// No address given: an empty key, not "https://".
					k.From = Empty
					break
				}
				k.From, k.Value = FromInput, "https://"+host
				if src.Field == "host" {
					k.Value = host
				}
			default:
				switch ref := s.Secrets[key]; {
				case ref != "":
					k.From, k.Ref = Supplied, ref
				case src.Optional:
					k.From = Empty
				default:
					k.From = Empty
					what := src.Description
					if what == "" {
						what = "the chart needs it and only you have it"
					}
					bad("secrets.%s: %s Give a credential reference (secret:NAME, env:NAME or file:/path)", key, strings.TrimSuffix(what, ".")+".")
				}
			}
			out = append(out, k)
		}
		return out
	}
	p.Keys = planKeys(eff.Secret.Keys)
	for _, id := range sortedKeys(eff.Secrets) {
		p.Secrets = append(p.Secrets, SecretUse{ID: id, Name: name + "-" + id, Keys: planKeys(eff.Secrets[id].Keys)})
	}
	return p
}

// tenantName is what an organization or a project may be called.
var tenantName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// AddressInput is the input every address is built from: the name people
// will open the application at.
const AddressInput = "address"

// A trial address is a name for a stack nobody has a domain for yet:
// inputs.address: trial. differently diff and apply make it
// STACK.ADDRESS.sslip.io, where ADDRESS is the IP address of the cluster's
// ingress controller, and each address with a subdomain gets that
// subdomain in front. sslip.io is a public DNS service run by a third
// party that answers every such name with the IP address written in it, so
// the application is reached, and cert-manager gets its certificate, with
// no DNS of the person's own. It is opt-in and for trials only: the names
// depend on that service, and they change with the load balancer's address.
const (
	// TrialAddress is the value of inputs.address that asks for one.
	TrialAddress = "trial"
	// TrialDomain is the public DNS service the names are under.
	TrialDomain = "sslip.io"
	// TrialPending stands for the ingress controller's address in a plan
	// made before it was read. Upper case: no cluster takes it as a host.
	TrialPending = "INGRESS-ADDRESS"
)

// AsksTrial reports whether the stack asks for a trial address.
func (s Stack) AsksTrial() bool {
	return strings.EqualFold(strings.TrimSpace(s.Inputs[AddressInput]), TrialAddress)
}

// TrialBase is the trial address of a stack whose cluster's ingress
// controller answers at ip: STACK.1.2.3.4.sslip.io. An IPv6 address is
// written as sslip.io reads one, with dashes: STACK.2001-db8--1.sslip.io.
func TrialBase(stack string, ip netip.Addr) string {
	ip = ip.Unmap()
	if ip.Is4() {
		return stack + "." + ip.String() + "." + TrialDomain
	}
	return stack + "." + strings.ReplaceAll(ip.String(), ":", "-") + "." + TrialDomain
}

// WithAddress is the stack with its address input replaced by base, the
// trial address once it is known. The stack's own inputs are not changed.
func (s Stack) WithAddress(base string) Stack {
	in := make(map[string]string, len(s.Inputs))
	for k, v := range s.Inputs {
		in[k] = v
	}
	in[AddressInput] = base
	s.Inputs = in
	return s
}

// firstRunUses are the description's first-run steps with the named parts
// on (eff), for the stack name: a step that opens an address no part turned
// on gives, or reads a key of a Secret this stack does not write, is left
// out.
func firstRunUses(eff *Description, name string, addresses map[string]string) []FirstRunUse {
	var out []FirstRunUse
	for _, step := range eff.FirstRun {
		use := FirstRunUse{Text: step.Text}
		if step.Address != "" {
			host := addresses[step.Address]
			if host == "" {
				continue
			}
			use.URL = "https://" + host + step.Path
		}
		if step.Key != "" {
			use.Secret, use.Key = name, step.Key
			keys := eff.Secret.Keys
			if step.Secret != "" {
				use.Secret = name + "-" + step.Secret
				keys = eff.Secrets[step.Secret].Keys
			}
			if _, ok := keys[step.Key]; !ok {
				continue
			}
		}
		out = append(out, use)
	}
	return out
}

// TrialRefusal is why a stack on platform on cannot have a trial address,
// "" when it can. Only a cluster has an ingress controller whose address
// is known before the stack is deployed, and a certificate issuer that
// needs no record of the person's own.
func TrialRefusal(on platform.Name, s Stack) string {
	switch on {
	case platform.ECS:
		return "a trial address is the address of a cluster's ingress controller, and this stack runs on Amazon ECS: its certificate comes from ACM, which waits for a validation record in a DNS zone you control, and a name under " + TrialDomain + " cannot carry one. Give the address of a domain you control and a DNS entry that names the stack"
	case platform.CloudRun:
		return "a trial address is the address of a cluster's ingress controller, and this stack runs on Cloud Run: its load balancer, whose address the name would carry, is made by the stack's own apply, after the chart's values name the address, and the services' own run.app addresses take traffic only through it. Give the address of a domain you control and a DNS entry that names the stack"
	case platform.ContainerApps:
		return "a trial address is the address of a cluster's ingress controller, and this stack runs on Azure Container Apps: a name is bound to an app only after an asuid TXT record proves it, which a name under " + TrialDomain + " cannot carry, and giving the chart each app's own azurecontainerapps.io address instead is not built. Give the address of a domain you control and a DNS entry that names the stack"
	}
	if s.Ingress != nil && s.Ingress.Class != "" && s.Ingress.Class != DefaultIngressClass {
		return fmt.Sprintf("a trial address is the address of the ingress controller differently cloud apply installs (IngressClass %s), and this stack names its own class, %s, whose address Differently does not read. Take ingress.class out, or give the address of a domain you control", DefaultIngressClass, s.Ingress.Class)
	}
	if s.Profile == "production" {
		return "a trial address is for a trial, and this stack asks for profile production: its names change with the load balancer's address and resolve through a public DNS service run by a third party. Give the address of a domain you control and a DNS entry that names the stack, or choose profile evaluation or small for the trial"
	}
	if u := s.Updates; u != nil && u.Auto && u.Runner != RunnerExternal {
		return "a trial address is read from the cluster's ingress controller at each update, and the updater in the cluster may not read it. Take updates.auto out for the trial, give updates.runner: external, or give the address of a domain you control"
	}
	return ""
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func needFor(d *Description, path string) string {
	for _, n := range sortedKeys(d.Needs) {
		if b := d.Needs[n].Bundled; b != nil && b.Value == path {
			return n
		}
	}
	return "<name>"
}

// IsReference reports whether s is a credential reference: where a secret
// is, not the secret.
func IsReference(s string) bool {
	for _, prefix := range []string{"secret:", "env:", "file:"} {
		if strings.HasPrefix(s, prefix) && len(s) > len(prefix) {
			return true
		}
	}
	return false
}

// Connection is what a need hands the application once it exists.
type Connection struct {
	URL           string
	Host          string
	Port          int
	Database      string
	Username      string
	Password      string
	CACertificate string
	TLS           bool
	// TLSQuery is set for a managed need, whose server is reached only
	// with its certificate and name verified: the query its URL carries
	// unless the description gives its driver's own (VerifiedTLSQuery).
	TLSQuery string

	// What a sandboxes need hands out instead.
	Key, Organization, Project, Template string

	// What an objectStorage need hands out instead: where the S3 API
	// answers, the bucket, and the two keys of a credential for it.
	Endpoint, Bucket, Region string
	PathStyle                bool
	AccessKey, SecretKey     string
	// API is the protocol the application is given for the bucket, s3
	// when empty. With azure-blob it reaches the storage account at
	// AccountURL and its Container with the stack identity, and the S3
	// fields are empty.
	API, AccountURL, Container string
}

// ParseConnection reads a connection URL such as
// mysql://user:password@host:3306/database, which is how an existing need
// is given.
func ParseConnection(raw string) (Connection, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		// The URL holds a password: never repeat it in the error.
		return Connection{}, fmt.Errorf("the connection is not a URL such as mysql://user:password@host:3306/database")
	}
	c := Connection{URL: strings.TrimSpace(raw), Host: u.Hostname(), Database: strings.TrimPrefix(u.Path, "/"), Username: u.User.Username()}
	c.Password, _ = u.User.Password()
	if port := u.Port(); port != "" {
		c.Port, _ = strconv.Atoi(port)
	} else {
		c.Port = map[string]int{"mysql": 3306, "postgres": 5432, "postgresql": 5432, "redis": 6379, "rediss": 6379}[u.Scheme]
	}
	q := u.Query()
	c.TLS = u.Scheme == "rediss" || q.Get("ssl") == "true" || q.Get("sslmode") == "require" || q.Get("sslmode") == "verify-full" || q.Get("ssl-mode") == "REQUIRED"
	return c, nil
}

// fromNeed is the value a key takes from its need's connection, as it is
// written into the Secret.
func (k KeyUse) fromNeed(c Connection) (string, error) {
	value, err := c.Field(k.Field)
	if err != nil {
		return "", fmt.Errorf("%s: %w", k.Key, err)
	}
	// A need with no certificate authority of its own (a container, or a
	// cloud whose certificates every trust store holds) gives none, and a
	// bucket gives none of the other protocol's fields: the key is written
	// empty.
	if value == "" && k.Field != "caCertificate" && !c.otherProtocol(k.Field) {
		return "", fmt.Errorf("%s: the need %s gives no %s", k.Key, k.Need, k.Field)
	}
	if k.Field == "url" {
		switch {
		case c.TLSQuery != "" && k.TLSQuery != "":
			// Checked as a verifying form when the description was read.
			value = withTLSQuery(value, k.TLSQuery)
		case c.TLSQuery != "":
			value = withTLSQuery(value, c.TLSQuery)
		case k.TLSQuery != "" && c.TLS:
			value = withTLSQuery(value, k.TLSQuery)
		}
	}
	return value, nil
}

// fromNeeds is the value of a key that takes one bundle from several
// needs' certificate authorities. known is false while one of them has no
// connection yet.
func (k KeyUse) fromNeeds(connections map[string]Connection) (value string, known bool) {
	var pems []string
	for _, n := range k.Needs {
		c, ok := connections[n]
		if !ok {
			return "", false
		}
		pems = append(pems, c.CACertificate)
	}
	return caBundle(pems), true
}

// withTLSQuery adds a description's tlsQuery to a connection URL, unless
// the URL already names one of its keys: an existing database given with
// its own TLS settings keeps them.
func withTLSQuery(raw, query string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	have := u.Query()
	add, _ := url.ParseQuery(query)
	for key := range add {
		if have.Has(key) {
			return raw
		}
	}
	if u.RawQuery != "" {
		u.RawQuery += "&"
	}
	u.RawQuery += query
	return u.String()
}

// Field returns one part of the connection, by the name a description uses.
func (c Connection) Field(name string) (string, error) {
	switch name {
	case "", "url":
		return c.URL, nil
	case "host":
		return c.Host, nil
	case "port":
		if c.Port == 0 {
			return "", nil
		}
		return strconv.Itoa(c.Port), nil
	case "database":
		return c.Database, nil
	case "username":
		return c.Username, nil
	case "password":
		return c.Password, nil
	case "caCertificate":
		return c.CACertificate, nil
	case "tls":
		return strconv.FormatBool(c.TLS), nil
	case "key":
		return c.Key, nil
	case "organization":
		return c.Organization, nil
	case "project":
		return c.Project, nil
	case "template":
		return c.Template, nil
	}
	if v, ok := c.objectStorageField(name); ok {
		return v, nil
	}
	return "", fmt.Errorf("a need gives no %s", name)
}

// HelmValues builds the chart values Helm is given, from the connections of
// the needs that now exist. No value in it is a secret: a description
// cannot put a password or a whole connection in a chart value.
func (p *Deployment) HelmValues(connections map[string]Connection) (map[string]any, error) {
	out := map[string]any{}
	for _, v := range p.Values {
		value := v.Value
		if v.Need != "" {
			c, ok := connections[v.Need]
			if !ok {
				return nil, fmt.Errorf("values.%s: the need %s has no connection yet", v.Path, v.Need)
			}
			switch v.Field {
			case "port":
				value = c.Port
			case "tls":
				value = c.TLS
			case "pathStyle":
				value = c.PathStyle
			default:
				s, err := c.Field(v.Field)
				if err != nil {
					return nil, fmt.Errorf("values.%s: %w", v.Path, err)
				}
				value = s
			}
		}
		setPath(out, v.Path, value)
	}
	return out, nil
}

// SecretData builds the Secret's contents. existing is what the Secret
// holds now: a generated key that is already there is kept, whatever its
// rotate rule, so applying twice changes nothing. read turns a credential
// reference into its value. It returns the data and the keys whose value is
// new or different, by name only.
func (p *Deployment) SecretData(existing map[string][]byte, connections map[string]Connection, read func(ref string) (string, error)) (data map[string][]byte, changed []string, err error) {
	return SecretData(p.Keys, existing, connections, read)
}

// SecretData is the same for the keys of any one of the chart's Secrets.
func SecretData(keys []KeyUse, existing map[string][]byte, connections map[string]Connection, read func(ref string) (string, error)) (data map[string][]byte, changed []string, err error) {
	data = map[string][]byte{}
	for k, v := range existing {
		data[k] = v
	}
	for _, k := range keys {
		var value string
		switch k.From {
		case Generated:
			if _, ok := existing[k.Key]; ok {
				continue
			}
			if value, err = random(k.Bytes); err != nil {
				return nil, nil, err
			}
		case FromNeed:
			if len(k.Needs) > 0 {
				var known bool
				if value, known = k.fromNeeds(connections); !known {
					return nil, nil, fmt.Errorf("%s: one of the needs %s has no connection yet", k.Key, strings.Join(k.Needs, ", "))
				}
				break
			}
			c, ok := connections[k.Need]
			if !ok {
				return nil, nil, fmt.Errorf("%s: the need %s has no connection yet", k.Key, k.Need)
			}
			if value, err = k.fromNeed(c); err != nil {
				return nil, nil, err
			}
		case FromInput:
			value = k.Value
		case Supplied:
			if value, err = read(k.Ref); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", k.Key, err)
			}
		case Empty:
			// Kept if someone put a value there by hand.
			if _, ok := existing[k.Key]; ok {
				continue
			}
		}
		if old, ok := existing[k.Key]; !ok || string(old) != value {
			changed = append(changed, k.Key)
		}
		data[k.Key] = []byte(value)
	}
	sort.Strings(changed)
	return data, changed, nil
}

// Made names the generated keys the Secret holds, sorted: the record kept
// beside the Secret of what was made here.
func (p *Deployment) Made(data map[string][]byte) []string {
	return Made(p.Keys, data)
}

// Made is the same for the keys of any one of the chart's Secrets.
func Made(keys []KeyUse, data map[string][]byte) []string {
	var made []string
	for _, k := range keys {
		if _, ok := data[k.Key]; ok && k.From == Generated {
			made = append(made, k.Key)
		}
	}
	sort.Strings(made)
	return made
}

// Lost names the generated keys of an installed stack that are gone and
// may not be made again: the description says rotate: never, so a new
// value loses what the old one protects. existing is the Secret as it is
// (nil when the Secret itself is gone) and made the record of what was
// made before. A never key the record does not hold is one this chart
// version adds, and is not lost.
func (p *Deployment) Lost(existing map[string][]byte, made []string) []string {
	return Lost(p.Keys, existing, made)
}

// Lost is the same for the keys of any one of the chart's Secrets.
func Lost(keys []KeyUse, existing map[string][]byte, made []string) []string {
	var lost []string
	for _, k := range keys {
		if k.From != Generated || k.Rotate != "never" {
			continue
		}
		if _, ok := existing[k.Key]; ok {
			continue
		}
		if existing == nil || slices.Contains(made, k.Key) {
			lost = append(lost, k.Key)
		}
	}
	sort.Strings(lost)
	return lost
}

// Written names the keys of a Secret that Differently writes from the
// description, sorted: a need's connection, an input or an address, a
// credential the person supplied. It is the record kept beside the Secret
// that tells a key Differently wrote, and may take away once a later
// description stops reading it, from one someone else put there. A
// generated key is in Made's record instead, and a key written empty is in
// neither: what it holds may be a person's.
func Written(keys []KeyUse, data map[string][]byte) []string {
	var written []string
	for _, k := range keys {
		if _, ok := data[k.Key]; ok && (k.From == FromNeed || k.From == FromInput || k.From == Supplied) {
			written = append(written, k.Key)
		}
	}
	sort.Strings(written)
	return slices.Compact(written)
}

// Stale names the keys a Secret holds that the description no longer
// reads, from the records kept beside it, each sorted. stale are those
// Differently wrote (written), which apply takes away; kept are those it
// generated (made), which it never takes away, because a later version may
// read one again and a new value would lose what the old one protects. A
// key in neither record was put there by someone else, and neither list
// names it.
func Stale(keys []KeyUse, data map[string][]byte, written, made []string) (stale, kept []string) {
	read := map[string]bool{}
	for _, k := range keys {
		read[k.Key] = true
	}
	for _, k := range made {
		if _, ok := data[k]; ok && !read[k] {
			kept = append(kept, k)
		}
	}
	for _, k := range written {
		if _, ok := data[k]; ok && !read[k] && !slices.Contains(made, k) {
			stale = append(stale, k)
		}
	}
	sort.Strings(stale)
	sort.Strings(kept)
	return slices.Compact(stale), slices.Compact(kept)
}

// Unread names the keys a Secret holds that the description does not read
// and neither record names, sorted: keys from before Differently kept the
// record of what it wrote, or keys someone else put there. Differently
// leaves them.
func Unread(keys []KeyUse, data map[string][]byte, records ...[]string) []string {
	known := map[string]bool{}
	for _, k := range keys {
		known[k.Key] = true
	}
	for _, r := range records {
		for _, k := range r {
			known[k] = true
		}
	}
	var unread []string
	for k := range data {
		if !known[k] {
			unread = append(unread, k)
		}
	}
	sort.Strings(unread)
	return unread
}

// SecretChanges names the keys already in the Secret whose value would be
// replaced: a need's connection that changed (a rotated password), an
// address, or a value the person supplies. A key the Secret lacks is not
// listed, and neither is one whose need has no connection in connections
// yet. It returns names only.
func (p *Deployment) SecretChanges(existing map[string][]byte, connections map[string]Connection, read func(ref string) (string, error)) ([]string, error) {
	return SecretChanges(p.Keys, existing, connections, read)
}

// SecretChanges is the same for the keys of any one of the chart's Secrets.
func SecretChanges(keys []KeyUse, existing map[string][]byte, connections map[string]Connection, read func(ref string) (string, error)) ([]string, error) {
	var changed []string
	for _, k := range keys {
		old, ok := existing[k.Key]
		if !ok {
			continue
		}
		var value string
		var err error
		switch k.From {
		case FromNeed:
			if len(k.Needs) > 0 {
				var known bool
				if value, known = k.fromNeeds(connections); !known {
					continue
				}
				break
			}
			c, known := connections[k.Need]
			if !known {
				continue
			}
			if value, err = k.fromNeed(c); err != nil {
				return nil, err
			}
		case FromInput:
			value = k.Value
		case Supplied:
			if value, err = read(k.Ref); err != nil {
				return nil, fmt.Errorf("secrets.%s: %w", k.Key, err)
			}
		default:
			continue
		}
		if string(old) != value {
			changed = append(changed, k.Key)
		}
	}
	sort.Strings(changed)
	return changed, nil
}

// random returns n random bytes as text safe in a URL, a shell and YAML.
func random(n int) (string, error) {
	if n < 16 {
		n = 32
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// sentenceEnd ends words with a full stop when they end with none.
func sentenceEnd(words string) string {
	words = strings.TrimSpace(words)
	if words == "" || strings.HasSuffix(words, ".") || strings.HasSuffix(words, "?") || strings.HasSuffix(words, "!") {
		return words
	}
	return words + "."
}
