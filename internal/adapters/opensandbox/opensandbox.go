// Package opensandbox adapts an OpenSandbox lifecycle server
// (github.com/opensandbox-group/OpenSandbox, Apache-2.0).
//
// OpenSandbox can be self-hosted, so unlike Daytona and Freestyle the pool's
// trust boundary is whatever the operator declares: private when they run
// the OpenSandbox server and its runtime, external when someone else does.
// Its isolation depends on the runtime behind the server (Docker or
// Kubernetes containers, Docker containers under gVisor, or Firecracker
// microVMs with Fast Sandbox), so the pool declares that too.
//
// Two APIs are involved:
//
//   - the lifecycle API (sandbox-lifecycle.yml): create, get, list, delete,
//     pause, resume, snapshots and port endpoints, authenticated with the
//     OPEN-SANDBOX-API-KEY header;
//   - execd (execd-api.yaml), the agent inside each sandbox: commands and
//     files. Its address and per-sandbox headers come from the lifecycle
//     endpoint for port 44772, by default through the server's proxy.
//
// Written against the published specs of release 1.2.0 (2026-10-28). Exec
// output arrives as a stream of typed, line-based events (newline-delimited
// JSON in practice, SSE "data:" framing also accepted). execd takes no stdin,
// so the adapter stages stdin in a file the command reads.
// Checked live against the release 1.2.0 server with the Docker runtime and
// execd release-1.2.0 (lineEndings: kept) and v1.1.0 (see test/opensandbox).
package opensandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/internal/adapters/httpx"
	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

const (
	// ExecdPort is execd's port inside every OpenSandbox sandbox.
	ExecdPort = 44772
	// APIKeyHeader authenticates lifecycle (and server-proxied) requests.
	APIKeyHeader = "OPEN-SANDBOX-API-KEY"

	// Metadata keys. Plain keys keep the server's metadata filter simple.
	metaSandbox      = "differently-sandbox-id"
	metaInstallation = "differently-installation"
)

// DefaultFeatures are advertised unless the pool overrides config.features.
// ports.expose is opt-in: the direct endpoints OpenSandbox returns are
// addresses only its runtime host can use (host.docker.internal:<port> on
// Docker, the pod IP on Kubernetes), so a pool lists it only when tenants
// can reach those addresses.
var DefaultFeatures = []string{
	adapter.FeatureExec, adapter.FeatureExecStream, adapter.FeatureFiles,
	adapter.FeaturePauseResume, adapter.FeatureSnapshotDisk, adapter.FeatureFork,
}

// GVisorFeatures are the defaults with isolation: gvisor. Snapshots and fork
// are left out: OpenSandbox refuses them unless runsc runs with
// --overlay2=none, and even then a copy lacks the files in /tmp, which gVisor
// keeps in memory. A pool that accepts that lists them in config.features.
var GVisorFeatures = []string{
	adapter.FeatureExec, adapter.FeatureExecStream, adapter.FeatureFiles, adapter.FeaturePauseResume,
}

// KubernetesFeatures are the defaults with runtime: kubernetes. There,
// OpenSandbox's pause commits the root filesystem to the snapshot registry
// and releases the pod; memory and processes are not kept. That is stop/start
// with the disk kept, so the pool offers it as such and not as pause/resume.
// Both it and snapshots need the controller's snapshot registry.
var KubernetesFeatures = []string{
	adapter.FeatureExec, adapter.FeatureExecStream, adapter.FeatureFiles,
	adapter.FeatureStopStart, adapter.FeaturePersistDisk, adapter.FeatureSnapshotDisk, adapter.FeatureFork,
}

// FastSandboxFeatures are the defaults with runtime: fastsandbox. Fast Sandbox
// runs each sandbox in a Firecracker microVM, and its pause checkpoints the VM,
// so memory and processes survive a pause and resume, and a paused microVM
// leaves the host (lifecycle.pause-checkpoint). snapshots.memory is not
// advertised: restoring a new sandbox from a memory snapshot is not verified.
var FastSandboxFeatures = []string{
	adapter.FeatureExec, adapter.FeatureExecStream, adapter.FeatureFiles,
	adapter.FeaturePauseResume, adapter.FeaturePauseCheckpoint, adapter.FeatureSnapshotDisk, adapter.FeatureFork,
}

// Options configures the adapter. Pool config keys: apiURL (required, the
// lifecycle base URL ending in /v1), image (default image URI), templateId,
// isolation (container|gvisor|microvm), features (comma list), useServerProxy
// (true|false, default true), lineEndings (kept|stripped, default stripped),
// runtime (docker|kubernetes|fastsandbox, default docker), timeoutSeconds
// (fastsandbox: the expiry sent when a sandbox has no TTL, default 86400),
// poolCPU and poolMemory (fastsandbox: the SandboxPool's fixed size, e.g. 2
// and 4Gi, which a restore from a snapshot must send), checkpointTimeoutSeconds
// (fastsandbox: how long a pause or snapshot may take, default 900),
// dns (gvisor: a comma list of resolver addresses), egress (none|public|allowlist,
// with egressAllow a comma list of hosts), ports (signed: tenant URLs
// through OpenSandbox's ingress gateway), portScheme (https|http: the scheme
// for gateway endpoints that come back without one, default https with signed
// ports, else http) and portURLSeconds (default 3600).
type Options struct {
	APIURL         string
	APIKey         string
	Trust          string
	Image          string
	TemplateID     string
	Isolation      string
	Features       []string
	UseServerProxy bool
	// LineEndingsKept passes exec output through byte for byte. execd
	// release-1.2.0 and later keep each line's terminator; execd 1.1 strips
	// it, so without this the adapter restores a newline after every line.
	LineEndingsKept bool
	// Runtime is what the OpenSandbox server runs sandboxes on. It decides
	// what pause means: a memory freeze on Docker, a root filesystem commit
	// on Kubernetes (offered as stop/start).
	Runtime string
	// SignedPorts creates sandboxes with OpenSandbox's Secure Access and
	// answers ports.expose with the ingress gateway's signed, time-limited
	// URLs (route mode uri), which need no header and so carry no secret.
	SignedPorts bool
	// PortScheme is the scheme for gateway endpoints the server returns
	// without one: port URLs, and execd reached past the server proxy. A
	// gateway behind TLS (Fast Sandbox in uri route mode) needs https.
	PortScheme string
	PortURLTTL time.Duration
	// NetworkPolicy is OpenSandbox's per-sandbox egress policy, enforced by
	// its egress sidecar; nil leaves egress open.
	NetworkPolicy *networkPolicy
	ReadyTimeout  time.Duration
	// DNS are the resolvers written to each sandbox's /etc/resolv.conf. On a
	// Docker network of its own a container is told to ask 127.0.0.11, which
	// Docker answers outside gVisor's network stack, so names do not resolve.
	DNS []string
	// CheckpointTimeout bounds a pause or a snapshot. Fast Sandbox writes a
	// full checkpoint of disk and memory, about three minutes for a 4 GiB
	// desktop, so it gets longer than ReadyTimeout.
	CheckpointTimeout time.Duration
	// PauseStartTimeout bounds how long a pause may show no progress. Some
	// runtimes accept a pause they cannot perform (the Kubernetes runtime
	// without a snapshot registry) and leave the sandbox running.
	PauseStartTimeout time.Duration
	// DefaultTimeout is sent as the sandbox timeout when a sandbox has no
	// TTL, for runtimes that require one (Fast Sandbox's template mode).
	DefaultTimeout int
	// PoolCPU and PoolMemory are the Fast Sandbox SandboxPool's fixed size.
	// A restore from a snapshot has no template to size it, so OpenSandbox
	// requires resourceLimits equal to the pool's.
	PoolCPU, PoolMemory string
}

const (
	runtimeFastSandbox = "fastsandbox"
	isolationGVisor    = "gvisor"
)

// backstopGrace keeps OpenSandbox's own timeout behind Differently's audited
// expiry. The timeout starts at the create request and Differently's TTL only
// when the sandbox is ready, so without it the backend deletes first and the
// sandbox ends as "failed: backend instance disappeared" instead of expired.
const backstopGrace = 5 * 60

// FromConfig maps pool config to options.
func FromConfig(cfg map[string]string, trust, apiKey string) (Options, error) {
	o := Options{
		APIURL: strings.TrimRight(cfg["apiURL"], "/"), APIKey: apiKey, Trust: trust,
		Image: cfg["image"], TemplateID: cfg["templateId"], Isolation: cfg["isolation"],
		UseServerProxy: cfg["useServerProxy"] != "false", Features: slices.Clone(DefaultFeatures),
		LineEndingsKept: cfg["lineEndings"] == "kept", Runtime: cfg["runtime"],
	}
	switch cfg["egress"] {
	case "", "public":
	case "none":
		o.NetworkPolicy = &networkPolicy{DefaultAction: "deny", Egress: []networkRule{}}
	case "allowlist":
		var rules []networkRule
		for _, d := range strings.Split(cfg["egressAllow"], ",") {
			if d = strings.TrimSpace(d); d != "" {
				rules = append(rules, networkRule{Action: "allow", Target: d})
			}
		}
		if len(rules) == 0 {
			return o, errors.New("opensandbox config.egress=allowlist needs config.egressAllow, a comma list of hosts")
		}
		o.NetworkPolicy = &networkPolicy{DefaultAction: "deny", Egress: rules}
	default:
		return o, fmt.Errorf("opensandbox config.egress must be none, public or allowlist, not %q", cfg["egress"])
	}
	switch s := cfg["portScheme"]; s {
	case "", "https", "http":
		o.PortScheme = s
	default:
		return o, fmt.Errorf("opensandbox config.portScheme must be https or http, not %q", s)
	}
	switch cfg["ports"] {
	case "":
	case "signed":
		o.SignedPorts, o.PortURLTTL = true, time.Hour
		if o.PortScheme == "" {
			o.PortScheme = "https"
		}
		if v := cfg["portURLSeconds"]; v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 60 {
				return o, fmt.Errorf("opensandbox config.portURLSeconds must be a number of seconds, at least 60, not %q", v)
			}
			o.PortURLTTL = time.Duration(n) * time.Second
		}
	default:
		return o, fmt.Errorf("opensandbox config.ports must be signed (OpenSandbox's ingress gateway in uri route mode with secure access keys), not %q", cfg["ports"])
	}
	switch o.Runtime {
	case "":
		o.Runtime = "docker"
	case "docker":
	case "kubernetes":
		o.Features = slices.Clone(KubernetesFeatures)
	case runtimeFastSandbox:
		// Template mode: the golden image fixes the workload, so there is no
		// default image, and secure access (signed ports) is rejected.
		o.Features = slices.Clone(FastSandboxFeatures)
		if o.TemplateID == "" {
			return o, errors.New("opensandbox config.runtime=fastsandbox needs config.templateId, a Fast Sandbox template (Succeeded, in the server's tenant)")
		}
		if o.SignedPorts {
			return o, errors.New("opensandbox config.ports=signed needs secure access, which Fast Sandbox templates reject; leave ports unset")
		}
		switch o.Isolation {
		case "":
			o.Isolation = "microvm"
		case "microvm":
		default:
			return o, fmt.Errorf("opensandbox config.isolation must be microvm with runtime fastsandbox, not %q", o.Isolation)
		}
		// Only traffic through the ingress gateway counts as activity and
		// wakes a paused sandbox, so execd is reached directly by default:
		// through the server proxy, Differently's own calls would neither
		// keep a sandbox awake nor wake it.
		o.UseServerProxy = cfg["useServerProxy"] == "true"
		o.PoolCPU, o.PoolMemory = cfg["poolCPU"], cfg["poolMemory"]
		if (o.PoolCPU == "") != (o.PoolMemory == "") {
			return o, errors.New("opensandbox config.poolCPU and config.poolMemory go together: the Fast Sandbox pool's size, e.g. 2 and 4Gi")
		}
		o.DefaultTimeout = 86400
		if v := cfg["timeoutSeconds"]; v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 60 {
				return o, fmt.Errorf("opensandbox config.timeoutSeconds must be a number of seconds, at least 60, not %q", v)
			}
			o.DefaultTimeout = n
		}
		o.CheckpointTimeout = 15 * time.Minute
		if v := cfg["checkpointTimeoutSeconds"]; v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 30 {
				return o, fmt.Errorf("opensandbox config.checkpointTimeoutSeconds must be a number of seconds, at least 30, not %q", v)
			}
			o.CheckpointTimeout = time.Duration(n) * time.Second
		}
	default:
		return o, fmt.Errorf("opensandbox config.runtime must be docker, kubernetes or fastsandbox, not %q", o.Runtime)
	}
	if le := cfg["lineEndings"]; le != "" && le != "kept" && le != "stripped" {
		return o, fmt.Errorf("opensandbox config.lineEndings must be kept (execd release-1.2.0 or later) or stripped (execd 1.1), not %q", le)
	}
	if o.APIURL == "" {
		return o, errors.New("opensandbox pools need config.apiURL (the lifecycle API, e.g. http://opensandbox:8090/v1)")
	}
	if o.Image == "" && o.TemplateID == "" {
		o.Image = "ubuntu:24.04"
	}
	if o.Isolation == isolationGVisor {
		o.Features = slices.Clone(GVisorFeatures)
	}
	if dns := cfg["dns"]; dns != "" {
		if o.Isolation != isolationGVisor {
			return o, errors.New("opensandbox config.dns is only for isolation gvisor, where Docker's own resolver does not answer")
		}
		for _, v := range strings.Split(dns, ",") {
			addr, err := netip.ParseAddr(strings.TrimSpace(v))
			if err != nil || addr.Zone() != "" {
				return o, fmt.Errorf("opensandbox config.dns must be a comma list of resolver IP addresses, not %q", dns)
			}
			o.DNS = append(o.DNS, addr.String())
		}
	}
	if f := strings.TrimSpace(cfg["features"]); f != "" {
		o.Features = nil
		for _, v := range strings.Split(f, ",") {
			if v = strings.TrimSpace(v); v != "" {
				o.Features = append(o.Features, v)
			}
		}
	}
	// These capabilities depend on how this adapter calls the lifecycle server.
	// A manually supplied features list cannot enable the corresponding operation.
	o.Features = slices.DeleteFunc(o.Features, func(f string) bool {
		return (f == adapter.FeaturePorts && !o.SignedPorts) || (f == adapter.FeatureEgressControl && o.NetworkPolicy == nil) || f == adapter.FeatureLocalPorts
	})
	if o.NetworkPolicy != nil && !slices.Contains(o.Features, adapter.FeatureEgressControl) {
		o.Features = append(o.Features, adapter.FeatureEgressControl)
	}
	if o.SignedPorts && !slices.Contains(o.Features, adapter.FeaturePorts) {
		o.Features = append(o.Features, adapter.FeaturePorts)
	}
	switch o.Isolation {
	case "":
	case "microvm":
		o.Features = append(o.Features, adapter.FeatureMicroVM)
	case "container":
		o.Features = append(o.Features, adapter.FeatureContainer)
	case isolationGVisor:
		if o.Runtime != "docker" {
			return o, fmt.Errorf("opensandbox config.isolation=gvisor needs runtime docker, not %q", o.Runtime)
		}
		// OpenSandbox's egress sidecar needs nftables inside the sandbox's
		// network, which gVisor does not have. Refuse the setting, "public"
		// included: what the host's own rules allow is not known here.
		if cfg["egress"] != "" {
			return o, errors.New("opensandbox config.egress cannot be set with isolation gvisor: OpenSandbox's egress rules do not work under gVisor. Block networks on the Docker host instead")
		}
		o.Features = slices.DeleteFunc(o.Features, func(f string) bool { return strings.HasPrefix(f, "isolation.") })
		o.Features = append(o.Features, adapter.FeatureGVisor)
	default:
		return o, fmt.Errorf("opensandbox config.isolation must be container, gvisor or microvm, not %q", o.Isolation)
	}
	return o, nil
}

// Adapter talks to one OpenSandbox server.
type Adapter struct {
	opts Options
	c    *httpx.Client

	mu    sync.Mutex
	execd map[string]endpoint // sandbox id -> resolved execd endpoint
}

type endpoint struct {
	URL     string
	Headers map[string]string
}

// New returns an adapter.
func New(o Options) *Adapter {
	if o.ReadyTimeout == 0 {
		o.ReadyTimeout = 3 * time.Minute
	}
	if o.PauseStartTimeout == 0 {
		o.PauseStartTimeout = 30 * time.Second
	}
	if o.CheckpointTimeout == 0 {
		o.CheckpointTimeout = o.ReadyTimeout
	}
	c := httpx.New("opensandbox", o.APIURL, "")
	return &Adapter{opts: o, c: c, execd: map[string]endpoint{}}
}

// Endpoint is reported in the trust report.
func (a *Adapter) Endpoint() string { return a.opts.APIURL }

func (a *Adapter) lifecycle() http.Header {
	h := http.Header{}
	if a.opts.APIKey != "" {
		h.Set(APIKeyHeader, a.opts.APIKey)
	}
	return h
}

// call sends a lifecycle request with the API key header.
func (a *Adapter) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	ct := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, ct = bytes.NewReader(b), "application/json"
	}
	resp, err := a.c.Do(ctx, method, path, body, ct, a.lifecycle())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusAccepted && resp.ContentLength == 0 {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

type status struct {
	State            string `json:"state"`
	Reason           string `json:"reason"`
	Message          string `json:"message"`
	LastTransitionAt string `json:"lastTransitionAt"`
}

type sandbox struct {
	ID       string            `json:"id"`
	Status   status            `json:"status"`
	Metadata map[string]string `json:"metadata"`
}

func (a *Adapter) Info() adapter.Info {
	iso := "depends on the OpenSandbox runtime"
	switch a.opts.Isolation {
	case "microvm":
		iso = "Firecracker microVM (OpenSandbox Fast Sandbox)"
		if a.opts.Runtime != runtimeFastSandbox {
			iso += ", as declared by the pool"
		}
	case "container":
		iso = "container (OpenSandbox Docker or Kubernetes runtime)"
	case isolationGVisor:
		iso = "gVisor container (OpenSandbox Docker runtime with runsc), as declared by the pool"
	}
	return adapter.Info{Kind: "opensandbox", Version: "1", Trust: a.opts.Trust, Isolation: iso, Protocol: adapter.ProtocolVersion, Description: "OpenSandbox at " + a.opts.APIURL}
}

func (a *Adapter) Capabilities(context.Context) (adapter.Capabilities, error) {
	var templates []string
	if a.opts.TemplateID != "" {
		templates = []string{a.opts.TemplateID}
	}
	features := a.opts.Features
	if a.opts.UseServerProxy && a.opts.APIKey != "" && !slices.Contains(features, adapter.FeatureLocalPorts) {
		features = append(slices.Clone(features), adapter.FeatureLocalPorts)
	}
	return adapter.Capabilities{Features: features, Templates: templates}, nil
}

func (a *Adapter) Capacity(context.Context) (adapter.Capacity, error) { return adapter.Capacity{}, nil }

func (a *Adapter) Health(ctx context.Context) error {
	return a.call(ctx, http.MethodGet, "/sandboxes?page=1&pageSize=1", nil, nil)
}

func state(s sandbox) string {
	switch s.Status.State {
	case "Running":
		return adapter.StateRunning
	case "Paused":
		return adapter.StatePaused
	case "Failed":
		return adapter.StateError
	}
	return adapter.StatePending
}

// gone reports a sandbox that has ended or is being deleted. The Kubernetes
// runtime keeps a deleted sandbox for a few seconds as Stopping/DELETING.
func gone(s sandbox) bool { return s.Status.State == "Terminated" || s.Status.Reason == "DELETING" }

func (a *Adapter) inst(s sandbox) adapter.Instance {
	st := state(s)
	if st == adapter.StatePaused && a.opts.Runtime == "kubernetes" {
		st = adapter.StateStopped // a filesystem commit with the pod released
	}
	return adapter.Instance{Ref: s.ID, SandboxID: s.Metadata[metaSandbox], State: st, Message: strings.TrimSpace(s.Status.Reason + " " + s.Status.Message)}
}

// metadataFilter encodes the server's metadata query: url-encoded k=v pairs.
func metadataFilter(k, v string) string { return url.QueryEscape(k + "=" + v) }

func (a *Adapter) find(ctx context.Context, key, value string) ([]sandbox, error) {
	var out []sandbox
	for page := 1; page < 1000; page++ {
		var resp struct {
			Items      []sandbox `json:"items"`
			Pagination struct {
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pagination"`
		}
		path := fmt.Sprintf("/sandboxes?metadata=%s&page=%d&pageSize=100", metadataFilter(key, value), page)
		if err := a.call(ctx, http.MethodGet, path, nil, &resp); err != nil {
			return nil, err
		}
		for _, s := range resp.Items {
			if s.Metadata[key] == value && !gone(s) { // never trust a filter we did not write
				out = append(out, s)
			}
		}
		if !resp.Pagination.HasNextPage {
			break
		}
	}
	return out, nil
}

func (a *Adapter) get(ctx context.Context, ref string) (sandbox, error) {
	var s sandbox
	if err := a.call(ctx, http.MethodGet, "/sandboxes/"+url.PathEscape(ref), nil, &s); err != nil {
		return s, err
	}
	if gone(s) {
		return s, adapter.NotFound(ref)
	}
	return s, nil
}

func (a *Adapter) waitFor(ctx context.Context, ref, want string) (sandbox, error) {
	var s sandbox
	err := httpx.Poll(ctx, 500*time.Millisecond, a.opts.ReadyTimeout, func() (bool, error) {
		var err error
		if s, err = a.get(ctx, ref); err != nil {
			return false, err
		}
		if s.Status.State == "Failed" {
			return false, adapter.SandboxFailed(fmt.Errorf("opensandbox sandbox %s failed: %s %s", ref, s.Status.Reason, s.Status.Message))
		}
		return s.Status.State == want, nil
	})
	return s, err
}

// Create implements adapter.ExecutionAdapter. It is idempotent on req.ID:
// a sandbox carrying the same Differently ID in its metadata is reused.
func (a *Adapter) Create(ctx context.Context, req adapter.CreateRequest) (adapter.Instance, error) {
	existing, err := a.find(ctx, metaSandbox, req.ID)
	if err != nil {
		return adapter.Instance{}, err
	}
	var s sandbox
	if len(existing) > 0 {
		s = existing[0]
	} else if a.opts.Runtime == runtimeFastSandbox {
		body, err := a.fastSandboxBody(req)
		if err != nil {
			return adapter.Instance{}, err
		}
		if err := a.call(ctx, http.MethodPost, "/sandboxes", body, &s); err != nil {
			return adapter.Instance{}, createError(err)
		}
	} else {
		body := map[string]any{
			"env":      req.Env,
			"metadata": map[string]string{metaSandbox: req.ID, metaInstallation: req.Installation, "name": req.ID},
			"resourceLimits": map[string]string{
				"cpu": strconv.Itoa(max(req.Resources.CPU, 1)), "memory": strconv.Itoa(max(req.Resources.MemoryMiB, 128)) + "Mi",
			},
		}
		if a.opts.SignedPorts {
			body["secureAccess"] = true // the gateway checks every caller
		}
		if a.opts.NetworkPolicy != nil {
			body["networkPolicy"] = a.opts.NetworkPolicy
		}
		switch {
		case req.FromSnapshot != "":
			body["snapshotId"] = req.FromSnapshot
		case a.opts.TemplateID != "" && (req.Template == "" || req.Template == a.opts.TemplateID):
			body["templateId"] = a.opts.TemplateID
		default:
			image := a.opts.Image
			if req.Template != "" {
				image = req.Template
			}
			body["image"] = map[string]string{"uri": image}
			body["entrypoint"] = []string{"tail", "-f", "/dev/null"}
		}
		if req.TTLSeconds > 0 {
			body["timeout"] = req.TTLSeconds + backstopGrace // provider-side backstop
		}
		if err := a.call(ctx, http.MethodPost, "/sandboxes", body, &s); err != nil {
			return adapter.Instance{}, createError(err)
		}
	}
	if s, err = a.waitFor(ctx, s.ID, "Running"); err != nil {
		return adapter.Instance{}, err
	}
	if err := a.waitExecd(ctx, s.ID); err != nil {
		return adapter.Instance{}, err
	}
	a.stepClock(ctx, s.ID)
	if err := a.setDNS(ctx, s.ID); err != nil {
		return adapter.Instance{}, err
	}
	return a.inst(s), nil
}

// setDNS points the sandbox at the pool's resolvers. It fails the sandbox
// when the image's user cannot write the file, instead of handing out one
// where no name resolves.
func (a *Adapter) setDNS(ctx context.Context, ref string) error {
	if len(a.opts.DNS) == 0 {
		return nil
	}
	cmd := "printf 'nameserver %s\\n' " + strings.Join(a.opts.DNS, " ") + " > /etc/resolv.conf"
	code, err := a.run(ctx, ref, api.ExecRequest{Command: cmd, TimeoutSeconds: 10}, func(api.ExecEvent) error { return nil })
	if err != nil {
		return err
	}
	if code != 0 {
		return adapter.SandboxFailed(errors.New("could not write the pool's config.dns to /etc/resolv.conf: the image must run as root"))
	}
	return nil
}

// stepClock sets a Fast Sandbox microVM's clock to now. Every sandbox is
// restored from a memory snapshot and starts with the time the template or
// checkpoint was written; an NTP client in the guest corrects it only at its
// next poll, so the first commands would see a clock minutes or days behind.
// Best effort: a guest whose command user cannot set the clock keeps it.
func (a *Adapter) stepClock(ctx context.Context, ref string) {
	if a.opts.Runtime != runtimeFastSandbox {
		return
	}
	cmd := fmt.Sprintf("date -u -s @%d >/dev/null 2>&1 || true", time.Now().Unix())
	_, _ = a.run(ctx, ref, api.ExecRequest{Command: cmd, TimeoutSeconds: 10}, func(api.ExecEvent) error { return nil })
}

// fastSandboxBody is a template-mode create. The template's golden image
// fixes the workload shape, so env, resource limits, entrypoint and secure
// access are rejected by the server, and a timeout is required. Env is
// refused here rather than dropped. An idle timeout becomes OpenSandbox's
// native idle policy: the server pauses the microVM (memory kept) and its
// ingress gateway wakes it on the next request.
func (a *Adapter) fastSandboxBody(req adapter.CreateRequest) (map[string]any, error) {
	if len(req.Env) > 0 {
		return nil, api.Errorf(api.CodeInvalidRequest, "Fast Sandbox templates fix the workload, so env cannot be set at create; bake it into the template")
	}
	body := map[string]any{
		"metadata": map[string]string{metaSandbox: req.ID, metaInstallation: req.Installation, "name": req.ID},
		"timeout":  a.opts.DefaultTimeout,
	}
	if req.TTLSeconds > 0 {
		body["timeout"] = req.TTLSeconds + backstopGrace
	}
	switch {
	case req.FromSnapshot != "":
		body["snapshotId"] = req.FromSnapshot
		if a.opts.PoolCPU != "" {
			body["resourceLimits"] = map[string]string{"cpu": a.opts.PoolCPU, "memory": a.opts.PoolMemory}
		}
	case req.Template != "":
		body["templateId"] = req.Template
	default:
		body["templateId"] = a.opts.TemplateID
	}
	if a.opts.NetworkPolicy != nil {
		body["networkPolicy"] = a.opts.NetworkPolicy
	}
	if req.IdleTimeoutSeconds > 0 {
		body["lifecycle"] = map[string]any{"idlePolicy": map[string]any{
			"idleTimeoutSeconds": max(req.IdleTimeoutSeconds, 30), // OpenSandbox's floor
			"onIdle":             "pause",
			"wakeOnAccess":       true,
		}}
	}
	return body, nil
}

// CancelsPause reports that a resume during a Fast Sandbox pause calls it off:
// the runtime serves until the checkpoint is durable, and a resume before it is
// released keeps that runtime.
func (a *Adapter) CancelsPause() bool { return a.opts.Runtime == runtimeFastSandbox }

// IdlesNatively reports that OpenSandbox pauses idle sandboxes itself and
// wakes them on access, which Fast Sandbox does when given an idle policy.
func (a *Adapter) IdlesNatively() bool { return a.opts.Runtime == runtimeFastSandbox }

// createError reclassifies create failures that concern this one sandbox
// rather than the server. An image that cannot be pulled is the request's
// fault (the Docker runtime says so at once). A pod that did not become ready
// in time is worth retrying, since a first pull can be slow, but on the
// Kubernetes runtime it is also how a missing image shows up. A container
// the Docker runtime could not start is this sandbox's failure too: Docker
// answering 400 refused the request itself (more CPUs than the host has,
// found by the acid test, L0.06), anything else is retried. None of these
// means the server is unhealthy.
func createError(err error) error {
	var e *api.Error
	if !errors.As(err, &e) {
		return err
	}
	code := e.Details["providerCode"]
	switch {
	case strings.HasSuffix(code, "IMAGE_PULL_FAILED"):
		return &api.Error{Code: api.CodeInvalidRequest, Message: e.Message, Details: e.Details}
	case strings.HasSuffix(code, "SANDBOX_START_FAILED") && strings.Contains(e.Message, "400 Client Error"):
		return &api.Error{Code: api.CodeInvalidRequest, Message: e.Message, Details: e.Details}
	case strings.HasSuffix(code, "SANDBOX_START_FAILED"):
		return &api.Error{Code: adapter.CodeSandboxFailed, Message: e.Message, Details: e.Details}
	case strings.HasSuffix(code, "POD_READY_TIMEOUT"):
		return &api.Error{Code: adapter.CodeSandboxFailed, Message: e.Message + "; the image may still be pulling, or may not exist", Details: e.Details}
	}
	return err
}

// waitExecd pings execd until the sandbox's agent answers.
func (a *Adapter) waitExecd(ctx context.Context, ref string) error {
	return httpx.Poll(ctx, 200*time.Millisecond, a.opts.ReadyTimeout, func() (bool, error) {
		resp, err := a.execdDo(ctx, ref, http.MethodGet, "/ping", nil, "")
		if err != nil {
			return false, nil // not ready yet
		}
		resp.Body.Close()
		return true, nil
	})
}

func (a *Adapter) Get(ctx context.Context, ref string) (adapter.Instance, error) {
	s, err := a.get(ctx, ref)
	return a.inst(s), err
}

func (a *Adapter) List(ctx context.Context, installation string) ([]adapter.Instance, error) {
	items, err := a.find(ctx, metaInstallation, installation)
	if err != nil {
		return nil, err
	}
	out := make([]adapter.Instance, 0, len(items))
	for _, s := range items {
		out = append(out, a.inst(s))
	}
	return out, nil
}

func (a *Adapter) Delete(ctx context.Context, ref string) error {
	err := a.call(ctx, http.MethodDelete, "/sandboxes/"+url.PathEscape(ref), nil, nil)
	a.mu.Lock()
	delete(a.execd, ref)
	a.mu.Unlock()
	if api.IsCode(err, api.CodeNotFound) {
		return nil
	}
	return err
}

// resolve returns execd's address and headers for a sandbox. Through the
// server proxy the tenant-facing credential is our API key, sent in the
// proxy's own header; the server never forwards it to the sandbox.
func (a *Adapter) resolve(ctx context.Context, ref string, refresh bool) (endpoint, error) {
	a.mu.Lock()
	ep, ok := a.execd[ref]
	a.mu.Unlock()
	if ok && !refresh {
		return ep, nil
	}
	var out struct {
		Endpoint string            `json:"endpoint"`
		Headers  map[string]string `json:"headers"`
	}
	path := fmt.Sprintf("/sandboxes/%s/endpoints/%d?use_server_proxy=%t", url.PathEscape(ref), ExecdPort, a.opts.UseServerProxy)
	if err := a.call(ctx, http.MethodGet, path, nil, &out); err != nil {
		return ep, err
	}
	ep = endpoint{URL: out.Endpoint, Headers: out.Headers}
	if !strings.HasPrefix(ep.URL, "http://") && !strings.HasPrefix(ep.URL, "https://") {
		scheme := "http"
		switch {
		case !a.opts.UseServerProxy && a.opts.PortScheme != "":
			scheme = a.opts.PortScheme // the ingress gateway's scheme
		case strings.HasPrefix(a.opts.APIURL, "https://"):
			scheme = "https"
		}
		ep.URL = scheme + "://" + ep.URL
	}
	ep.URL = strings.TrimRight(ep.URL, "/")
	if ep.Headers == nil {
		ep.Headers = map[string]string{}
	}
	if a.opts.UseServerProxy && a.opts.APIKey != "" {
		if _, set := ep.Headers[APIKeyHeader]; !set {
			ep.Headers[APIKeyHeader] = a.opts.APIKey
		}
	}
	a.mu.Lock()
	a.execd[ref] = ep
	a.mu.Unlock()
	return ep, nil
}

// execdDo calls execd. A failed GET re-resolves the endpoint once in case it
// went stale; other methods are never repeated, so a command never runs twice.
func (a *Adapter) execdDo(ctx context.Context, ref, method, path string, body []byte, contentType string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		ep, err := a.resolve(ctx, ref, attempt > 0)
		if err != nil {
			return nil, err
		}
		h := http.Header{}
		for k, v := range ep.Headers {
			h.Set(k, v)
		}
		var r io.Reader
		if body != nil {
			r = bytes.NewReader(body)
		}
		resp, err := a.c.Do(ctx, method, ep.URL+path, r, contentType, h)
		if err != nil && attempt == 0 && api.IsCode(err, api.CodeProviderUnavailable) && a.woke(ctx, ref) {
			continue // the sandbox was paused, so the request never ran
		}
		if err != nil && attempt == 0 && method == http.MethodGet && (api.IsCode(err, api.CodeNotFound) || api.IsCode(err, api.CodeProviderUnavailable)) {
			continue
		}
		return resp, err
	}
}

// woke resumes a Fast Sandbox that its idle policy paused, after a call to
// it failed: the gateway wakes sandboxes itself but gives up after its park
// budget, and the server proxy path never wakes them. A paused sandbox runs
// nothing, so the failed request is safe to send again.
func (a *Adapter) woke(ctx context.Context, ref string) bool {
	if a.opts.Runtime != runtimeFastSandbox {
		return false
	}
	s, err := a.get(ctx, ref)
	if err != nil || s.Status.State != "Paused" && s.Status.State != "Resuming" {
		return false
	}
	return a.Resume(ctx, ref) == nil
}

type event struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ExitCode *int   `json:"exit_code"`
	Error    *struct {
		Ename    string `json:"ename"`
		Evalue   string `json:"evalue"`
		ExitCode *int   `json:"exit_code"`
	} `json:"error"`
}

// run executes a command and feeds stdout/stderr chunks to emit. execd
// reports success with an execution_complete event (exit code 0) and a
// non-zero exit as an error event named CommandExecError.
func (a *Adapter) run(ctx context.Context, ref string, req api.ExecRequest, emit func(api.ExecEvent) error) (int, error) {
	// execd's argv field is newer than the execd images servers deploy
	// (v1.1.0 requires command), so argument lists go as a quoted command.
	command := req.Command
	if len(req.Args) > 0 {
		command = httpx.ShellQuote(req.Args)
	}
	if req.Stdin != "" {
		// execd's command API takes no stdin: stage it in a file the command
		// reads, and remove the file whatever the command's exit code.
		file := "/tmp/.differently-stdin-" + id.New("in")
		if err := a.WriteFile(ctx, ref, file, []byte(req.Stdin)); err != nil {
			return -1, err
		}
		q := httpx.ShellQuote([]string{file})
		command = "(" + command + ") < " + q + "; rc=$?; rm -f " + q + "; exit $rc"
	}
	body := map[string]any{"command": command}
	if req.Cwd != "" {
		body["cwd"] = req.Cwd
	}
	if len(req.Env) > 0 {
		body["envs"] = req.Env
	}
	if req.TimeoutSeconds > 0 {
		body["timeout"] = req.TimeoutSeconds * 1000
	}
	b, _ := json.Marshal(body)
	resp, err := a.execdDo(ctx, ref, http.MethodPost, "/command", b, "application/json")
	if err != nil {
		return -1, err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if line == "" || !strings.HasPrefix(line, "{") {
			continue // SSE comments, event names, keep-alives
		}
		var ev event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return -1, fmt.Errorf("opensandbox: decode exec event: %w", err)
		}
		switch ev.Type {
		case "stdout", "stderr":
			// Events are line-based. execd release-1.2.0 keeps each line's
			// terminator, so the output is exact. execd 1.1 strips it; with
			// lineEndings: stripped a newline is restored after each line, and
			// a final fragment without one gains one.
			text := ev.Text
			if !a.opts.LineEndingsKept && !strings.HasSuffix(text, "\n") && !strings.HasSuffix(text, "\r") {
				text += "\n"
			}
			if err := emit(api.ExecEvent{Stream: ev.Type, Data: text}); err != nil {
				return -1, err
			}
		case "execution_complete":
			code := 0
			if ev.ExitCode != nil {
				code = *ev.ExitCode
			}
			return code, nil
		case "error":
			if ev.Error != nil && ev.Error.Ename == "CommandExecError" {
				if ev.Error.ExitCode != nil {
					return *ev.Error.ExitCode, nil
				}
				if n, err := strconv.Atoi(strings.TrimSpace(ev.Error.Evalue)); err == nil {
					return n, nil
				}
			}
			msg := "command failed"
			if ev.Error != nil {
				msg = ev.Error.Ename + ": " + ev.Error.Evalue
			}
			return -1, api.Errorf(api.CodeInvalidRequest, "opensandbox: %s", msg)
		}
	}
	if err := sc.Err(); err != nil {
		return -1, err
	}
	return -1, adapter.Unavailable(errors.New("opensandbox: exec stream ended without a completion event"))
}

const maxExecOutput = 16 << 20

type execOutput struct {
	stdout, stderr strings.Builder
}

func (o *execOutput) append(ev api.ExecEvent) error {
	if len(ev.Data) > maxExecOutput-o.stdout.Len()-o.stderr.Len() {
		return api.Errorf(api.CodeInvalidRequest, "opensandbox: synchronous exec output exceeds %d bytes; use streaming exec", maxExecOutput)
	}
	if ev.Stream == "stderr" {
		o.stderr.WriteString(ev.Data)
	} else {
		o.stdout.WriteString(ev.Data)
	}
	return nil
}

// Exec implements adapter.ExecutionAdapter.
func (a *Adapter) Exec(ctx context.Context, ref string, req api.ExecRequest) (api.ExecResult, error) {
	var output execOutput
	start := time.Now()
	code, err := a.run(ctx, ref, req, output.append)
	if err != nil {
		return api.ExecResult{}, err
	}
	return api.ExecResult{ExitCode: code, Stdout: output.stdout.String(), Stderr: output.stderr.String(), DurationMs: time.Since(start).Milliseconds()}, nil
}

// ExecStream implements adapter.Streamer.
func (a *Adapter) ExecStream(ctx context.Context, ref string, req api.ExecRequest, emit func(api.ExecEvent) error) (int, error) {
	return a.run(ctx, ref, req, emit)
}

func (a *Adapter) ReadFile(ctx context.Context, ref, path string) ([]byte, error) {
	resp, err := a.execdDo(ctx, ref, http.MethodGet, "/files/download?path="+url.QueryEscape(path), nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readFileContent(resp.Body, 100<<20)
}

func readFileContent(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, api.Errorf(api.CodeInvalidRequest, "opensandbox: file exceeds the download limit of %d bytes", limit)
	}
	return data, nil
}

func (a *Adapter) WriteFile(ctx context.Context, ref, path string, data []byte) error {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	// execd reads the metadata as a JSON file part (as the official SDKs send
	// it), not a plain form field.
	meta, _ := json.Marshal(map[string]any{"path": path, "mode": 644})
	mh := textproto.MIMEHeader{}
	mh.Set("Content-Disposition", `form-data; name="metadata"; filename="metadata"`)
	mh.Set("Content-Type", "application/json")
	mp, err := w.CreatePart(mh)
	if err != nil {
		return err
	}
	if _, err := mp.Write(meta); err != nil {
		return err
	}
	part, err := w.CreateFormFile("file", path[strings.LastIndex(path, "/")+1:])
	if err != nil {
		return err
	}
	if _, err := part.Write(data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	resp, err := a.execdDo(ctx, ref, http.MethodPost, "/files/upload", buf.Bytes(), w.FormDataContentType())
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (a *Adapter) ListFiles(ctx context.Context, ref, path string) ([]api.FileInfo, error) {
	resp, err := a.execdDo(ctx, ref, http.MethodGet, "/directories/list?depth=1&path="+url.QueryEscape(path), nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var items []struct {
		Path       string `json:"path"`
		Type       string `json:"type"`
		Size       int64  `json:"size"`
		ModifiedAt string `json:"modified_at"`
		Mode       int    `json:"mode"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&items); err != nil {
		return nil, err
	}
	dir := strings.TrimRight(path, "/")
	out := make([]api.FileInfo, 0, len(items))
	for _, it := range items {
		if strings.TrimRight(it.Path, "/") == dir {
			continue // some runtimes include the directory itself
		}
		mt, _ := time.Parse(time.RFC3339, it.ModifiedAt)
		out = append(out, api.FileInfo{Path: it.Path, Name: it.Path[strings.LastIndex(it.Path, "/")+1:], Size: it.Size,
			IsDir: it.Type == "directory" || it.Type == "dir", Mode: strconv.Itoa(it.Mode), ModTime: mt})
	}
	return out, nil
}

// SetExpiry moves OpenSandbox's own expiry (set from the TTL at create).
func (a *Adapter) SetExpiry(ctx context.Context, ref string, at time.Time) error {
	return a.call(ctx, http.MethodPost, "/sandboxes/"+url.PathEscape(ref)+"/renew-expiration", map[string]string{"expiresAt": at.UTC().Format(time.RFC3339)}, nil)
}

// Pause asks OpenSandbox to pause and waits for it. A pause the runtime
// accepts but never starts (the sandbox stays Running with no new
// transition) is reported as unsupported after PauseStartTimeout, rather than
// as an outage after ReadyTimeout.
func (a *Adapter) Pause(ctx context.Context, ref string) error {
	if a.opts.Runtime == "kubernetes" {
		return api.Errorf(api.CodeUnsupportedOperation, "the Kubernetes runtime does not keep memory across a pause; use stop/start, which keeps the disk").With("operation", adapter.FeaturePauseResume)
	}
	return a.pause(ctx, ref, adapter.FeaturePauseResume)
}

// Stop and Start serve runtime: kubernetes, where OpenSandbox's pause commits
// the root filesystem and releases the pod, and resume recreates it from that
// image: the disk is kept, memory is not.
func (a *Adapter) Stop(ctx context.Context, ref string) error {
	if a.opts.Runtime != "kubernetes" {
		return adapter.Unsupported(adapter.FeatureStopStart)
	}
	return a.pause(ctx, ref, adapter.FeatureStopStart)
}

func (a *Adapter) Start(ctx context.Context, ref string) error {
	if a.opts.Runtime != "kubernetes" {
		return adapter.Unsupported(adapter.FeatureStopStart)
	}
	return a.Resume(ctx, ref)
}

func (a *Adapter) pause(ctx context.Context, ref, feature string) error {
	before, err := a.get(ctx, ref)
	if err != nil {
		return err
	}
	if err := a.call(ctx, http.MethodPost, "/sandboxes/"+url.PathEscape(ref)+"/pause", nil, nil); err != nil {
		return err
	}
	stalled := time.Now().Add(a.opts.PauseStartTimeout)
	return httpx.Poll(ctx, 500*time.Millisecond, a.opts.CheckpointTimeout, func() (bool, error) {
		s, err := a.get(ctx, ref)
		switch {
		case err != nil:
			return false, err
		case s.Status.State == "Paused":
			return true, nil
		case s.Status.State == "Failed":
			return false, adapter.SandboxFailed(fmt.Errorf("opensandbox sandbox %s failed while pausing: %s %s", ref, s.Status.Reason, s.Status.Message))
		case s.Status.State == "Running" && s.Status.LastTransitionAt == before.Status.LastTransitionAt && time.Now().After(stalled):
			return false, api.Errorf(api.CodeUnsupportedOperation, "OpenSandbox accepted the pause, but sandbox %s did not start pausing within %s; its runtime may not support pause (the Kubernetes runtime needs a snapshot registry)", ref, a.opts.PauseStartTimeout).With("operation", feature)
		}
		return false, nil
	})
}

// Resume tolerates a sandbox that is already running or resuming: with an
// idle policy, OpenSandbox's gateway may have woken it first.
func (a *Adapter) Resume(ctx context.Context, ref string) error {
	if err := a.call(ctx, http.MethodPost, "/sandboxes/"+url.PathEscape(ref)+"/resume", nil, nil); err != nil {
		if !api.IsCode(err, api.CodeInvalidState) {
			return err
		}
		if s, gerr := a.get(ctx, ref); gerr != nil || s.Status.State != "Running" && s.Status.State != "Resuming" {
			return err
		}
	}
	if _, err := a.waitFor(ctx, ref, "Running"); err != nil {
		return err
	}
	if err := a.waitExecd(ctx, ref); err != nil {
		return err
	}
	a.stepClock(ctx, ref)
	return nil
}

// Snapshot captures a sandbox; what is captured (filesystem, or memory too)
// depends on the OpenSandbox runtime, so it is reported as the pool declares.
func (a *Adapter) Snapshot(ctx context.Context, ref, kind string) (adapter.Snapshot, error) {
	if kind == "memory" && !slices.Contains(a.opts.Features, adapter.FeatureSnapshotMem) {
		return adapter.Snapshot{}, adapter.Unsupported("snapshots.memory")
	}
	var snap struct {
		ID     string `json:"id"`
		Status status `json:"status"`
	}
	if err := a.call(ctx, http.MethodPost, "/sandboxes/"+url.PathEscape(ref)+"/snapshots", map[string]string{"name": "differently-" + ref}, &snap); err != nil {
		return adapter.Snapshot{}, err
	}
	err := httpx.Poll(ctx, 500*time.Millisecond, a.opts.CheckpointTimeout, func() (bool, error) {
		switch snap.Status.State {
		case "Ready":
			return true, nil
		case "Failed":
			if snap.Status.Reason == "RegistryNotConfigured" {
				return false, api.Errorf(api.CodeUnsupportedOperation, "this OpenSandbox deployment cannot take snapshots: %s", snap.Status.Message).With("operation", adapter.FeatureSnapshotDisk)
			}
			return false, adapter.SandboxFailed(fmt.Errorf("opensandbox snapshot failed: %s %s", snap.Status.Reason, snap.Status.Message))
		}
		return false, a.call(ctx, http.MethodGet, "/snapshots/"+url.PathEscape(snap.ID), nil, &snap)
	})
	if kind == "" {
		kind = "disk"
	}
	return adapter.Snapshot{Ref: snap.ID, Kind: kind}, err
}

func (a *Adapter) DeleteSnapshot(ctx context.Context, ref string) error {
	err := a.call(ctx, http.MethodDelete, "/snapshots/"+url.PathEscape(ref), nil, nil)
	if api.IsCode(err, api.CodeNotFound) {
		return nil
	}
	return err
}

// ExposePort returns a URL for a sandbox port. With ports: signed it is the
// ingress gateway's signed, time-limited URL, which carries no secret and
// needs no header. Otherwise it is the runtime's direct endpoint. Endpoints
// that need headers are always refused: they would hand tenants a credential
// (the server key, or the sandbox's secure-access token).
func (a *Adapter) ExposePort(ctx context.Context, ref string, port int) (string, error) {
	var out struct {
		Endpoint string            `json:"endpoint"`
		Headers  map[string]string `json:"headers"`
	}
	path := fmt.Sprintf("/sandboxes/%s/endpoints/%d?use_server_proxy=false", url.PathEscape(ref), port)
	if a.opts.SignedPorts {
		path += fmt.Sprintf("&expires=%d", time.Now().Add(a.opts.PortURLTTL).Unix())
	}
	if err := a.call(ctx, http.MethodGet, path, nil, &out); err != nil {
		return "", err
	}
	if len(out.Headers) > 0 {
		return "", api.Errorf(api.CodeUnsupportedOperation, "this OpenSandbox deployment only serves port %d with request headers, which Differently cannot hand out", port).With("operation", adapter.FeaturePorts)
	}
	if strings.HasPrefix(out.Endpoint, "http://") || strings.HasPrefix(out.Endpoint, "https://") {
		return out.Endpoint, nil
	}
	scheme := "http"
	if a.opts.PortScheme != "" {
		scheme = a.opts.PortScheme
	}
	return scheme + "://" + out.Endpoint, nil
}

var (
	_ adapter.ExecutionAdapter = (*Adapter)(nil)
	_ adapter.Streamer         = (*Adapter)(nil)
	_ adapter.FileSystem       = (*Adapter)(nil)
	_ adapter.Pauser           = (*Adapter)(nil)
	_ adapter.PauseCanceller   = (*Adapter)(nil)
	_ adapter.Lifecycle        = (*Adapter)(nil)
	_ adapter.Snapshotter      = (*Adapter)(nil)
	_ adapter.PortExposer      = (*Adapter)(nil)
	_ adapter.NativeIdler      = (*Adapter)(nil)
)
