// Package manifest is the resource model of differently.yaml (version 2):
// one version-controlled description of an installation, as a single file
// or as a folder split by resource, from which the server config, the Helm
// values and each cloud's deployment files are generated.
//
// See docs/architecture/configuration.md.
package manifest

import (
	"fmt"

	"go.yaml.in/yaml/v3"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/dnsrecord"
	"github.com/different-ai/differently/pkg/api"
)

// Version is the manifest format this package reads and writes.
const Version = 2

// FileName is the root file of either layout.
const FileName = "differently.yaml"

// Manifest is the whole model. Collections are maps keyed by name; the
// entries' Name fields are filled from the keys when loaded and never
// written.
type Manifest struct {
	Version         int                           `json:"version"`
	Installation    string                        `json:"installation,omitempty"`
	Server          *Server                       `json:"server,omitempty"`
	Defaults        *config.Defaults              `json:"defaults,omitempty"`
	Classifications map[string]api.Classification `json:"classifications,omitempty"`
	Profiles        map[string]api.Profile        `json:"profiles,omitempty"`
	Cluster         *Cluster                      `json:"cluster,omitempty"`
	Runtime         *Runtime                      `json:"runtime,omitempty"`
	Targets         map[string]Target             `json:"targets,omitempty"`
	Pools           map[string]config.PoolConfig  `json:"pools,omitempty"`
	Policy          *api.PlacementPolicy          `json:"policy,omitempty"`
	Templates       map[string]Template           `json:"templates,omitempty"`
	Organizations   map[string]Organization       `json:"organizations,omitempty"`
	// Stacks are the applications deployed from a Helm chart beside the
	// sandboxes, each on one target's cluster.
	Stacks map[string]chart.Stack    `json:"stacks,omitempty"`
	DNS    map[string]dnsrecord.Spec `json:"dns,omitempty"`

	// Sources says where each resource was defined ("pool/daytona" →
	// pools/daytona.yaml:1).
	Sources map[string]Source `json:"-"`
	// PoolKeys holds, per pool, the keys its entry wrote, as JSON: a key
	// that is absent is not managed by apply, which a zero value cannot say.
	PoolKeys map[string]map[string][]byte `json:"-"`
	// Layout is "file" or "folder", as loaded.
	Layout string `json:"-"`

	// targetNodes and stackNodes are the targets and stacks as parsed, so
	// a problem in a field names that field's line.
	targetNodes map[string]entryNode
	stackNodes  map[string]entryNode
}

type entryNode struct {
	file string
	node *yaml.Node
}

// Server is what the server reads at start, apart from defaults,
// classifications and profiles.
type Server struct {
	Listen      string                  `json:"listen,omitempty"`
	PublicURL   string                  `json:"publicURL,omitempty"`
	Dev         bool                    `json:"dev,omitempty"`
	DataDir     string                  `json:"dataDir,omitempty"`
	Store       *config.StoreConfig     `json:"store,omitempty"`
	Auth        *config.AuthConfig      `json:"auth,omitempty"`
	Secrets     *config.SecretsConfig   `json:"secrets,omitempty"`
	Storage     *config.StorageConfig   `json:"storage,omitempty"`
	Workspaces  *config.WorkspaceConfig `json:"workspaces,omitempty"`
	DemoGallery *api.DemoConfig         `json:"demoGallery,omitempty"`
	Scheduler   *config.SchedulerConfig `json:"scheduler,omitempty"`
	RateLimit   *config.RateLimitConfig `json:"rateLimit,omitempty"`
	Audit       *config.AuditConfig     `json:"audit,omitempty"`
	Metrics     *config.MetricsConfig   `json:"metrics,omitempty"`
	Dashboard   *config.DashboardConfig `json:"dashboard,omitempty"`
	CORS        *config.CORSConfig      `json:"cors,omitempty"`
}

// Cluster is the Kubernetes cluster created in each target.
type Cluster struct {
	Name  string `json:"name,omitempty"`
	Nodes *Nodes `json:"nodes,omitempty"`
}

// Nodes sizes the cluster's node pool.
type Nodes struct {
	Size  string `json:"size,omitempty"`
	Count int    `json:"count,omitempty"`
}

// Runtime says what runs inside each cluster.
type Runtime struct {
	OpenSandbox bool `json:"opensandbox,omitempty"`
	// Ingress, when present, gives each cluster the same ingress controller
	// and certificate issuer.
	Ingress *Ingress `json:"ingress,omitempty"`
}

// Ingress chooses where a cluster's certificates come from.
type Ingress struct {
	// Certificates is letsencrypt (the default) or self-signed.
	Certificates string `json:"certificates,omitempty"`
	// Email is where Let's Encrypt sends expiry notices; optional.
	Email string `json:"email,omitempty"`
}

// Target is a cloud account and location: a cluster is created in it when
// a stack or the runtime needs one, and otherwise the network the cloud's
// container service runs the stacks in.
type Target struct {
	Name          string `json:"name,omitempty"`
	Cloud         string `json:"cloud"`
	Account       string `json:"account"`
	Location      string `json:"location"`
	Identity      string `json:"identity,omitempty"`
	ResourceGroup string `json:"resourceGroup,omitempty"`
	MachineType   string `json:"machineType,omitempty"`
	// Profile is the AWS CLI profile (aws targets).
	Profile string `json:"profile,omitempty"`
	// Tenant is the Entra tenant (azure targets).
	Tenant string `json:"tenant,omitempty"`
	// Network is an existing network the cluster or the stacks join;
	// without it, `differently cloud apply` creates the target's own
	// (network.go).
	Network *Network `json:"network,omitempty"`
	// Existing names pieces of the cloud the stacks on its container
	// service join, beyond the network (existing.go).
	Existing *Existing `json:"existing,omitempty"`
}

// Template names each pool's own image. A field left out is not managed.
type Template struct {
	Name        string            `json:"name,omitempty"`
	Description *string           `json:"description,omitempty"`
	Pools       *[]string         `json:"pools,omitempty"`
	Images      map[string]string `json:"images,omitempty"`
}

// Organization is a tenant with its projects.
type Organization struct {
	Name     string               `json:"name,omitempty"`
	Quota    *api.Quota           `json:"quota,omitempty"`
	Policy   *api.PlacementPolicy `json:"policy,omitempty"`
	Projects map[string]Project   `json:"projects,omitempty"`
}

// Project belongs to an organization.
type Project struct {
	Name   string               `json:"name,omitempty"`
	Quota  *api.Quota           `json:"quota,omitempty"`
	Policy *api.PlacementPolicy `json:"policy,omitempty"`
}

// Source is where a resource is defined.
type Source struct {
	File string
	Line int
}

func (s Source) String() string { return fmt.Sprintf("%s:%d", s.File, s.Line) }

// kind is a resource that can live in its own file in the folder layout.
type kind struct {
	key      string // top-level key
	singular string // in messages and resource ids: pool/daytona
	file     string // the folder (collections) or file (singletons)
}

var collections = []kind{
	{"classifications", "classification", "classifications"},
	{"profiles", "profile", "profiles"},
	{"targets", "target", "targets"},
	{"pools", "pool", "pools"},
	{"templates", "template", "templates"},
	{"organizations", "organization", "organizations"},
	{"stacks", "stack", "stacks"},
	{"dns", "dnsRecord", "dns"},
}

var singletons = []kind{{"policy", "policy", "policy.yaml"}}

func collection(key string) (kind, bool) {
	for _, k := range collections {
		if k.key == key {
			return k, true
		}
	}
	return kind{}, false
}

func singleton(key string) (kind, bool) {
	for _, k := range singletons {
		if k.key == key {
			return k, true
		}
	}
	return kind{}, false
}

// Resource ids: "pool/daytona", "policy", "server".
func resourceID(k kind, name string) string {
	if name == "" {
		return k.singular
	}
	return k.singular + "/" + name
}

// Manages reports whether the model names a collection at all, even an
// empty one: "organizations: {}" manages organizations, a missing key does
// not.
func (m *Manifest) Manages(key string) bool {
	_, ok := m.Sources[key]
	return ok
}
