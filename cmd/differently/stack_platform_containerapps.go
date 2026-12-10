package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/containerapps"
)

// containerAppsPlatform runs a stack on Azure Container Apps
// (docs/stacks/platforms.md): its chart, translated by
// internal/platform/containerapps, planned and applied with OpenTofu or
// Terraform against a state in the target's bucket, beside the needs. The
// stack's secrets are in a Key Vault of its own, written with the Azure CLI
// from a file only this user can read. What it deployed is recorded beside
// the state, as a cluster keeps a Helm release.
type containerAppsPlatform struct{}

func (containerAppsPlatform) Name() platform.Name { return platform.ContainerApps }

func (containerAppsPlatform) Tools() []string { return []string{"az"} }

// The part of the stack's own state, and its record.
const containerAppsPart = "container-apps"

// containerAppsProviders are the resource providers the environment and a
// stack's recipe use: registered before the first apply, as `differently
// cloud apply` registers the cluster's.
var containerAppsProviders = []string{"Microsoft.App", "Microsoft.OperationalInsights", "Microsoft.Insights", "Microsoft.KeyVault",
	"Microsoft.Storage", "Microsoft.RecoveryServices", "Microsoft.ManagedIdentity"}

// Seams the tests replace.
var (
	// caExistingEnvironment is the Container Apps environment a target
	// names as its own (existing.containerAppsEnvironment): its resource
	// ID, "" for none. Differently adds the stacks' apps to it and never
	// changes it.
	caExistingEnvironment = func(m *manifest.Manifest, target string) string {
		if t, ok := m.Targets[target]; ok && t.Existing != nil {
			return t.Existing.ContainerAppsEnvironment
		}
		return ""
	}
	// caSubnetOf is the subnet Differently's environment runs in: the
	// container_apps_subnet_id of the target's network, as differently
	// cloud apply recorded it.
	caSubnetOf = readContainerAppsSubnet
	// caResolver answers whether a host's DNS records are there.
	caResolver interface {
		LookupTXT(ctx context.Context, name string) ([]string, error)
		LookupCNAME(ctx context.Context, host string) (string, error)
		LookupHost(ctx context.Context, host string) ([]string, error)
	} = net.DefaultResolver
	// caEvery is how often a revision or a job's run is read while waiting.
	caEvery = 10 * time.Second
	// How long a migration, and a revision becoming healthy, may take: the
	// job's own timeout is an hour, as on every platform.
	caMigrationTimeout = 65 * time.Minute
	caRevisionTimeout  = 10 * time.Minute
)

// caFound is what Locate found: where on Azure the stack runs.
type caFound struct {
	target infraTarget
	file   string
	engine *needs.Engine
	// req is the stack as the needs engine knows it, with no need: what
	// its part's state and record are kept under.
	req needs.Request
	env containerapps.Environment
	// envID is the environment's resource ID; for Differently's own, ""
	// until it is made.
	envID string
}

func (f *caFound) part(main []byte) needs.Part {
	return needs.Part{Name: containerAppsPart, Main: main}
}

func (f *caFound) spec() containerapps.Target {
	return containerapps.Target{Name: f.target.Name, Subscription: f.target.Account, ResourceGroup: f.target.ResourceGroup, Location: f.target.Location}
}

// az runs the Azure CLI against the target's subscription.
func (f *caFound) az(ctx context.Context, args ...string) (string, error) {
	return toolRun(ctx, "az", append(args, "--subscription", f.target.Account, "--only-show-errors")...)
}

// manifestFile is the setup file a stack is defined in.
func manifestFile(m *manifest.Manifest, name string) string {
	if s, ok := m.Sources["stack/"+name]; ok && s.File != "" {
		return s.File
	}
	for _, s := range m.Sources {
		if s.File != "" {
			return s.File
		}
	}
	return ""
}

func (p containerAppsPlatform) Locate(ctx context.Context, m *manifest.Manifest, name string, s chart.Stack) (stackPlace, error) {
	if s.Target == "" {
		return stackPlace{}, errors.New("Azure Container Apps runs a stack on a target's subscription, and this stack names no target")
	}
	f, err := infraFromManifest(m)
	if err != nil {
		return stackPlace{}, err
	}
	i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == s.Target })
	if i < 0 {
		return stackPlace{}, fmt.Errorf("target %s is not one of the file's targets", s.Target)
	}
	t := f.Targets[i]
	if t.Cloud != "azure" {
		return stackPlace{}, fmt.Errorf("target %s is on %s, and Container Apps is Azure's", t.Name, t.Cloud)
	}
	if t.ResourceGroup == "" {
		return stackPlace{}, fmt.Errorf("target %s names no resourceGroup, which a stack's apps are made in", t.Name)
	}
	file := manifestFile(m, name)
	cache, err := manifest.CacheDir(file)
	if err != nil {
		return stackPlace{}, err
	}
	found := &caFound{target: t, file: file,
		engine: &needs.Engine{CacheDir: cache, Run: toolRunner, Tool: cliTerraformTool(), Progress: stackProgress, Edit: editsHook},
		req: needs.Request{Installation: m.Installation, Stack: name, Platform: platform.ContainerApps,
			Target: needs.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location, ResourceGroup: t.ResourceGroup, Tenant: t.Tenant}},
		env: containerapps.Environment{Name: containerapps.EnvironmentName(t.Name), ResourceGroup: t.ResourceGroup},
	}
	if id := caExistingEnvironment(m, t.Name); id != "" {
		sub, group, envName, err := containerapps.ParseEnvironmentID(id)
		if err != nil {
			return stackPlace{}, fmt.Errorf("target %s: existing.containerAppsEnvironment: %w", t.Name, err)
		}
		if !strings.EqualFold(sub, t.Account) {
			return stackPlace{}, fmt.Errorf("target %s: existing.containerAppsEnvironment is in subscription %s, and the target is %s", t.Name, sub, t.Account)
		}
		found.env, found.envID = containerapps.Environment{Name: envName, ResourceGroup: group, Existing: true}, id
	}
	where := fmt.Sprintf("target %s (Azure Container Apps, environment %s)", t.Name, found.env.Name)
	return stackPlace{Platform: platform.ContainerApps, Stack: name, Namespace: stackNamespace(name, s), Target: s.Target, Where: where, ContainerApps: found}, nil
}

func caFoundOf(at stackPlace) (*caFound, error) {
	f := at.ContainerApps
	if f == nil {
		return nil, fmt.Errorf("stack %s was not located on Azure Container Apps", at.Stack)
	}
	return f, nil
}

// caRecord is what the platform deployed for a stack, kept beside its
// state. It holds no secret value: the values are the chart values, which
// never are, and the Secrets' values are in Key Vault.
type caRecord struct {
	// Status is deployed, or failed when the last apply stopped.
	Status string `json:"status"`
	// Version is the chart version serving; Attempt the last one applied;
	// Previous the one before Version, which Rollback goes back to.
	Version  string `json:"version,omitempty"`
	Attempt  string `json:"attempt"`
	Previous string `json:"previous,omitempty"`
	Chart    string `json:"chart"`
	Source   string `json:"source,omitempty"`
	// Reversible says going back is safe: the chart has no migration, or
	// says its migration can be undone.
	Reversible bool              `json:"reversible,omitempty"`
	Values     map[string]string `json:"values,omitempty"`
	// Made are the keys Differently generated in each Secret, and Written
	// those it wrote from the description (writtenAnnotation): a Secret
	// it names, even with no key, has the record kept. Notes are what a
	// cluster keeps in a Secret's other annotations.
	Made    map[string][]string `json:"made,omitempty"`
	Written map[string][]string `json:"written,omitempty"`
	Notes   map[string]string   `json:"notes,omitempty"`
	Vault   string              `json:"vault"`
	Apps    map[string]caApp    `json:"apps,omitempty"`
	// Storage is the volume's mount on the environment, "" for none, and
	// BackupDays how many days its daily backups are kept as applied: the
	// file's storage.backupDays is no chart value, and diff compares it
	// here.
	Storage    string `json:"storage,omitempty"`
	BackupDays *int   `json:"backupDays,omitempty"`
	// RouteConfigs are the route configurations that send a host's paths
	// to their apps, which Rollback points back at the earlier revisions.
	RouteConfigs []string `json:"routeConfigs,omitempty"`
	// Environment is the environment's resource ID.
	Environment string `json:"environment"`
	// Hosts are the public hosts and what takes each, as the last apply
	// translated them: what a DNS entry naming the stack makes records for.
	Hosts []caHost `json:"hosts,omitempty"`
}

// caHost is one public host as the record keeps it: the app that takes it
// whole, or the route configuration that sends its paths, and whether it
// is a domain's own name, which takes an A record.
type caHost struct {
	Host   string `json:"host"`
	App    string `json:"app,omitempty"`
	Config string `json:"config,omitempty"`
	Apex   bool   `json:"apex,omitempty"`
}

func caHostsOf(routes []containerapps.Route) []caHost {
	var out []caHost
	for _, r := range routes {
		out = append(out, caHost{Host: r.Host, App: r.App, Config: r.Config, Apex: r.Apex})
	}
	return out
}

// caApp is one container app as the record keeps it.
type caApp struct {
	// Revision serves now; Previous served before the last update.
	Revision string `json:"revision,omitempty"`
	Previous string `json:"previous,omitempty"`
	Min      int    `json:"min"`
	Ingress  bool   `json:"ingress,omitempty"`
}

func (f *caFound) record(ctx context.Context) (*caRecord, error) {
	data, ok, err := f.engine.ReadRecord(ctx, f.req, f.part(nil))
	if err != nil || !ok {
		return nil, err
	}
	var r caRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("the record of stack %s on Container Apps is not what Differently wrote: %w", f.req.Stack, err)
	}
	return &r, nil
}

func (f *caFound) writeRecord(ctx context.Context, r *caRecord) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return f.engine.WriteRecord(ctx, f.req, f.part(nil), data)
}

func (containerAppsPlatform) Installed(ctx context.Context, at stackPlace, _ string) (*installedRelease, error) {
	f, err := caFoundOf(at)
	if err != nil {
		return nil, err
	}
	r, err := f.record(ctx)
	if err != nil || r == nil {
		return nil, err
	}
	return &installedRelease{version: r.Version, status: r.Status, attempt: r.Attempt, source: r.Source}, nil
}

// --- Reading what is there: the stackReader of the shared Diff.

type caStack struct {
	f   *caFound
	rec *caRecord
	// vault holds the names of the secrets the vault has, nil when there
	// is no vault yet.
	vault map[string]bool
	w     *stackWork
}

func (c *caStack) release(ctx context.Context) (*installedRelease, error) {
	if c.rec == nil {
		return nil, nil
	}
	return &installedRelease{version: c.rec.Version, status: c.rec.Status, attempt: c.rec.Attempt, source: c.rec.Source}, nil
}

func (c *caStack) values(context.Context) (map[string]string, error) {
	if c.rec == nil {
		return map[string]string{}, nil
	}
	return c.rec.Values, nil
}

// vaultSecrets lists the vault's secrets once: names only.
func (c *caStack) vaultSecrets(ctx context.Context) (map[string]bool, error) {
	if c.vault != nil || c.rec == nil {
		return c.vault, nil
	}
	out, err := c.f.az(ctx, "keyvault", "secret", "list", "--vault-name", c.rec.Vault, "--query", "[].name", "--output", "json")
	if err != nil {
		// A refusal first: Azure's says "Assignment: (not found)", which
		// is not the vault missing.
		if needs.AccessDenied("azure", err.Error()) {
			return nil, fmt.Errorf("%w: az could not list the secrets of key vault %s: %v", errSecretsDenied, c.rec.Vault, err)
		}
		if caNotFound(err) {
			c.vault = map[string]bool{}
			return c.vault, nil
		}
		return nil, fmt.Errorf("az could not list the secrets of key vault %s: %w", c.rec.Vault, err)
	}
	var names []string
	if err := json.Unmarshal([]byte(out), &names); err != nil {
		return nil, fmt.Errorf("az listed the secrets of key vault %s as something other than JSON", c.rec.Vault)
	}
	c.vault = map[string]bool{}
	for _, n := range names {
		c.vault[n] = true
	}
	return c.vault, nil
}

// secret reads one of the stack's Secrets from Key Vault: each key's value,
// in memory only, and the records of the keys generated and written in
// it. It reads the keys the description reads and those the records name,
// which may be stale.
func (c *caStack) secret(ctx context.Context, name string) (map[string][]byte, map[string]string, error) {
	if c.rec == nil {
		return nil, nil, nil
	}
	have, err := c.vaultSecrets(ctx)
	if err != nil {
		return nil, nil, err
	}
	var keys []string
	for _, s := range c.w.dep.AllSecrets() {
		if s.Name == name {
			for _, k := range s.Keys {
				keys = append(keys, k.Key)
			}
		}
	}
	for _, g := range c.w.needs.plannedGateways() {
		if g.Name == name {
			keys = append(keys, caGatewayKey)
		}
	}
	keys = append(keys, c.rec.Written[name]...)
	keys = append(keys, c.rec.Made[name]...)
	slices.Sort(keys)
	var data map[string][]byte
	for _, key := range slices.Compact(keys) {
		kv := containerapps.SecretName(name, key)
		if !have[kv] {
			continue
		}
		v, found, err := c.f.vaultValue(ctx, c.rec.Vault, kv)
		if err != nil {
			return nil, nil, err
		}
		if !found {
			continue
		}
		if data == nil {
			data = map[string][]byte{}
		}
		data[key] = []byte(v)
	}
	notes := map[string]string{}
	if made := c.rec.Made[name]; len(made) > 0 {
		notes[madeAnnotation] = strings.Join(made, ",")
	}
	if written, ok := c.rec.Written[name]; ok {
		notes[writtenAnnotation] = strings.Join(written, ",")
	}
	if i := slices.IndexFunc(c.w.dep.AllSecrets(), func(s chart.SecretUse) bool { return s.Name == name }); i == 0 {
		for k, v := range c.rec.Notes {
			notes[k] = v
		}
	}
	return data, notes, nil
}

func (c *caStack) unfinished(r *installedRelease) error {
	return fmt.Errorf("the record of stack %s on Container Apps says %s, which differently does not write; apply again to replace it", c.f.req.Stack, r.status)
}

func (c *caStack) restore(secret string) string {
	vault := "the stack's key vault"
	if c.rec != nil {
		vault = "key vault " + c.rec.Vault
	}
	return fmt.Sprintf("Put the old value back in %s (az keyvault secret list --vault-name shows what is there; a deleted secret is kept 7 days and az keyvault secret recover brings it back). If that data is gone for good, set a value of your own for the key in the Secret %s", vault, secret)
}

// caNotFound says an az error is about something that is not there.
func caNotFound(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "not found") || strings.Contains(s, "notfound") || strings.Contains(s, "was not found") || strings.Contains(s, "could not be found")
}

// --- Translating.

// caRender renders the chart as the stack's own release, in its namespace,
// with the values given: the names Container Apps gives the apps are the
// Services' names, so they must be the stack's.
func caRender(ctx context.Context, w *stackWork, values map[string]any) (*chart.Portable, error) {
	b, err := yaml.Marshal(values)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp("", "differently-stack-values-*.yaml")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	args := []string{"template", w.name, w.chartDir, "--namespace", w.dep.Namespace, "--values", tmp.Name()}
	for _, file := range w.files {
		args = append(args, "--values", file)
	}
	out, err := toolRun(ctx, "helm", args...)
	if err != nil {
		return nil, fmt.Errorf("helm could not render the chart %s %s as stack %s: %w", w.chartName, w.chartVersion, w.name, err)
	}
	form, err := chart.PortableOf([]byte(out), w.dep.Namespace)
	if err != nil {
		return nil, err
	}
	// Every image by the digest it was resolved to when the stack was
	// read, never its tag; one not resolved is refused.
	for i := range form.Objects {
		wl := form.Objects[i].Workload
		if wl == nil {
			continue
		}
		for _, list := range [][]chart.PortableContainer{wl.Containers, wl.Init} {
			for j := range list {
				if list[j].Image, err = w.pinnedImage(list[j].Image); err != nil {
					return nil, err
				}
			}
		}
	}
	// The S3 gateways of managed buckets on Azure, whose image Differently
	// fixes by digest itself.
	if err := withGateways(form, w.dep.AllSecrets(), w.needs.plannedGateways()); err != nil {
		return nil, err
	}
	return form, nil
}

// caHosts says, for each public host, whether its DNS records point at its
// app and its certificate exists, from the part's outputs.
func (f *caFound) caHosts(ctx context.Context, routes []containerapps.Route, outputs map[string]json.RawMessage) []containerapps.Host {
	var apps map[string]struct {
		FQDN         string `json:"fqdn"`
		Verification string `json:"verification"`
	}
	var certs map[string]string
	var env caEnvOutputs
	_ = json.Unmarshal(outputs["apps"], &apps)
	_ = json.Unmarshal(outputs["certificates"], &certs)
	_ = json.Unmarshal(outputs["environment"], &env)
	var out []containerapps.Host
	for _, r := range routes {
		h := containerapps.Host{Name: r.Host, Bound: certs[r.Host] != ""}
		switch a := apps[r.App]; {
		case r.Config != "":
			// A route configuration's host is the environment's.
			if env.Verification != "" && env.StaticIP != "" {
				h.Ready = caTXT(ctx, "asuid."+r.Host, env.Verification) && caPoints(ctx, r, "", env.StaticIP)
			}
		case a.Verification != "" && a.FQDN != "":
			h.Ready = caTXT(ctx, "asuid."+r.Host, a.Verification) && caPoints(ctx, r, a.FQDN, env.StaticIP)
		}
		out = append(out, h)
	}
	return out
}

// caEnvOutputs are the environment's, as the stack's recipe reads them.
type caEnvOutputs struct {
	StaticIP     string `json:"static_ip"`
	Verification string `json:"verification"`
}

func caTXT(ctx context.Context, name, want string) bool {
	txt, err := caResolver.LookupTXT(ctx, name)
	return err == nil && slices.Contains(txt, want)
}

func caPoints(ctx context.Context, r containerapps.Route, fqdn, ip string) bool {
	if r.ARecord() {
		addrs, err := caResolver.LookupHost(ctx, r.Host)
		return err == nil && ip != "" && slices.Contains(addrs, ip)
	}
	cname, err := caResolver.LookupCNAME(ctx, r.Host)
	return err == nil && strings.EqualFold(strings.TrimSuffix(cname, "."), fqdn)
}

// caDNS are the records a person makes for each host whose records are not
// there yet.
func caDNS(routes []containerapps.Route, hosts []containerapps.Host, outputs map[string]json.RawMessage) []string {
	var apps map[string]struct {
		FQDN         string `json:"fqdn"`
		Verification string `json:"verification"`
	}
	var env caEnvOutputs
	_ = json.Unmarshal(outputs["apps"], &apps)
	_ = json.Unmarshal(outputs["environment"], &env)
	ready := map[string]bool{}
	for _, h := range hosts {
		ready[h.Name] = h.Ready
	}
	var lines []string
	for _, r := range routes {
		if ready[r.Host] {
			continue
		}
		a := apps[r.App]
		to, kind, verification, what := a.FQDN, "CNAME", a.Verification, "app "+r.App
		if r.ARecord() {
			to, kind = env.StaticIP, "A"
		}
		if r.Config != "" {
			verification, what = env.Verification, "route configuration "+r.Config
		}
		if to == "" || verification == "" {
			lines = append(lines, fmt.Sprintf("host %s: its DNS records are known once %s exists; apply again after this one to see them", r.Host, what))
			continue
		}
		lines = append(lines, fmt.Sprintf("host %s: make DNS records %s %s → %s and TXT asuid.%s → %s (a dns entry that names the stack makes them), then apply again to add the host and its managed certificate", r.Host, kind, r.Host, to, r.Host, verification))
	}
	return lines
}

// caSpec is what Translate is given for the stack, with the chart rendered.
func (f *caFound) caSpec(w *stackWork, form *chart.Portable, identity needs.AttachedIdentity, hosts []containerapps.Host, hold map[string]string) containerapps.Spec {
	s := containerapps.Spec{
		Installation: w.m.Installation, Stack: w.name, Target: f.spec(), Environment: f.env,
		Identity: containerapps.Identity{ID: identity.ID, ClientID: identity.ClientID, PrincipalID: identity.PrincipalID},
		Portable: form, Hosts: hosts, Hold: hold,
	}
	for _, sec := range w.dep.AllSecrets() {
		cs := containerapps.Secret{Name: sec.Name}
		for _, k := range sec.Keys {
			cs.Keys = append(cs.Keys, k.Key)
		}
		s.Secrets = append(s.Secrets, cs)
	}
	gateways := w.needs.plannedGateways()
	for _, role := range sortedKeysOf(gateways) {
		s.Secrets = append(s.Secrets, containerapps.Secret{Name: gateways[role].Name, Keys: []string{caGatewayKey}})
	}
	if w.dep.PullSecret != "" && w.stack.Registry != nil {
		s.Registry = &containerapps.Registry{Secret: w.dep.PullSecret, Server: w.stack.RegistryHost()}
		if r := w.stack.Registry; r != nil {
			if _, user, _, err := registrySignIn(w.stack); err == nil {
				s.Registry.Username = user
			}
		}
	}
	if st := w.stack.Storage; st != nil {
		s.BackupDays = st.BackupDays
	}
	return s
}

// identityFor is the stack identity diff translates with: the one in the
// needs' state, or, when the needs' plan makes it, its resource ID with
// the client and principal IDs Azure gives it at apply standing in.
func identityFor(ctx context.Context, w *stackWork) (needs.AttachedIdentity, bool, error) {
	if w.needs == nil {
		return needs.AttachedIdentity{}, false, errors.New("the stack identity is not known: its needs were not read")
	}
	if w.needs.plan.MakesStackIdentity(w.needs.req) {
		sid, _, err := w.needs.stackIdentity()
		if err != nil {
			return needs.AttachedIdentity{}, false, err
		}
		return needs.AttachedIdentity{ID: sid.Name, ClientID: "(made at apply)", PrincipalID: "(made at apply)"}, false, nil
	}
	id, err := w.needs.attachedIdentity(ctx)
	return id, err == nil, err
}

// --- Diff.

func (p containerAppsPlatform) Diff(ctx context.Context, w *stackWork) ([]string, error) {
	f, err := caFoundOf(w.at)
	if err != nil {
		return nil, err
	}
	if st := w.stack.Storage; st != nil && st.BackupDays != nil && (*st.BackupDays < 0 || *st.BackupDays > maxBackupDays) {
		return nil, fmt.Errorf("storage.backupDays: %d; give 0 to keep no backups, or up to %d days", *st.BackupDays, maxBackupDays)
	}
	needLines, err := w.diffNeeds(ctx)
	if err != nil {
		return nil, err
	}
	envLines, err := f.checkEnvironment(ctx, false)
	if err != nil {
		return nil, err
	}
	values, err := w.dep.HelmValues(standInConnections(w.dep))
	if err != nil {
		return nil, err
	}
	form, err := caRender(ctx, w, values)
	if err != nil {
		return nil, err
	}
	identity, _, err := identityFor(ctx, w)
	if err != nil {
		return nil, err
	}
	outputs, err := f.engine.PartOutputs(ctx, f.req, f.part(nil))
	if err != nil {
		return nil, err
	}
	recipe, err := containerapps.Translate(f.caSpec(w, form, identity, nil, nil))
	if err != nil {
		return nil, err
	}
	routes := recipe.Routes
	hosts := f.caHosts(ctx, routes, outputs)
	rec, err := f.record(ctx)
	if err != nil {
		return nil, err
	}
	// What apply would change; the shared half counts each line as one.
	var lines []string
	lines = append(lines, envLines...)
	if rec == nil {
		lines = append(lines, caRecipeLines(recipe)...)
		lines = append(lines, "before you apply: whoever applies needs "+caWriterRight(f.target.ResourceGroup))
	}
	if v := recipe.Volume; rec != nil && rec.Version != "" && v != nil {
		lines = append(lines, backupDaysLines(rec.BackupDays, v.BackupDays)...)
	}
	// The registry's password, which the stack's vault keeps: the user
	// name is in each app, and changes with it.
	if w.dep.PullSecret != "" {
		registry, err := w.registryLines(ctx, rec != nil && rec.Version != "" && rec.Vault != "", func(ctx context.Context) (string, string, bool, error) {
			kept, found, err := f.vaultValue(ctx, rec.Vault, containerapps.RegistrySecret)
			return "", kept, found, err
		})
		if err != nil {
			return nil, err
		}
		lines = append(lines, registry...)
	}
	lines = append(lines, caBind(routes, hosts)...)
	details, err := w.diffInstalled(ctx, &caStack{f: f, rec: rec, w: w}, append(needLines, lines...))
	if err != nil || len(details) == 0 {
		return details, err
	}
	// What only explains: the translation's notes, and the DNS records a
	// host still waits for, which apply cannot make.
	for _, n := range recipe.Notes {
		details = append(details, "note: "+n)
	}
	return append(details, caDNS(routes, hosts, outputs)...), nil
}

// caBind are the hosts whose DNS records are there and that apply adds,
// each with its managed certificate.
func caBind(routes []containerapps.Route, hosts []containerapps.Host) []string {
	var lines []string
	for i, r := range routes {
		if h := hosts[i]; h.Ready && !h.Bound {
			to := "app " + r.App
			if r.Config != "" {
				to = "route configuration " + r.Config
			}
			lines = append(lines, fmt.Sprintf("host %s: its DNS records are there; apply adds it to %s with a managed certificate", r.Host, to))
		}
	}
	return lines
}

// caRecipeLines say what a first apply makes.
// caWriterRight is the right whoever applies needs to write the stack's
// secrets: the recipe grants none to the principal running it.
func caWriterRight(group string) string {
	return "Key Vault Secrets Officer on resource group " + group + ", to write the stack's secrets to its vault (Owner alone does not give it)"
}

func caRecipeLines(r *containerapps.Recipe) []string {
	lines := []string{"key vault " + r.Vault + ": made for the stack's secrets, read by its apps through Key Vault references"}
	for _, a := range r.Apps {
		how := "no ingress"
		switch {
		case a.Public:
			how = "public, HTTPS only"
		case a.Ingress:
			how = "reached by the other apps by its name"
		}
		scale := fmt.Sprintf("%d replicas", a.MinReplicas)
		if a.MaxReplicas > a.MinReplicas {
			scale = fmt.Sprintf("%d to %d replicas on CPU", a.MinReplicas, a.MaxReplicas)
		}
		lines = append(lines, fmt.Sprintf("app %s: made from %s, %s, %s", a.Name, a.Deployment, how, scale))
	}
	for _, route := range r.Routes {
		if route.Config != "" {
			lines = append(lines, fmt.Sprintf("route configuration %s: made for host %s, sending %s", route.Config, route.Host, caPaths(route)))
		}
	}
	if r.Migration != nil {
		lines = append(lines, fmt.Sprintf("job %s: made from %s, run before the apps change", r.Migration.Name, r.Migration.From))
	}
	for _, j := range r.Schedules {
		lines = append(lines, fmt.Sprintf("job %s: made from %s, on schedule %s (UTC)", j.Name, j.From, j.Schedule))
	}
	if v := r.Volume; v != nil {
		backup := fmt.Sprintf("backed up daily, kept %d days", v.BackupDays)
		if v.BackupDays == 0 {
			backup = "not backed up (storage.backupDays: 0)"
		}
		lines = append(lines, fmt.Sprintf("file share %s/%s: made for %s, %dGi, %s", v.Account, v.Share, v.Claim, v.SizeGiB, backup))
	}
	return lines
}

// caPaths says where a route configuration sends a host's paths, in the
// order it tries them.
func caPaths(r containerapps.Route) string {
	var parts []string
	for _, p := range r.Paths {
		what := p.Path + " and below"
		switch {
		case p.Exact:
			what = p.Path + " exactly"
		case p.Path == "/":
			what = "every other path"
		}
		parts = append(parts, what+" to app "+p.App)
	}
	return strings.Join(parts, ", ")
}

// checkEnvironment reads the environment the stack runs in. The customer's
// is read back and must be ready, in the target's region, with workload
// profiles; it is never changed. Differently's own is made at apply when
// it is not there; make does it now.
func (f *caFound) checkEnvironment(ctx context.Context, make bool) ([]string, error) {
	if f.env.Existing {
		out, err := f.az(ctx, "containerapp", "env", "show", "--ids", f.envID, "--output", "json")
		if err != nil {
			return nil, fmt.Errorf("Container Apps environment %s: az could not read it (%w). Check existing.containerAppsEnvironment", f.envID, err)
		}
		var env struct {
			Location   string `json:"location"`
			Properties struct {
				ProvisioningState string `json:"provisioningState"`
				WorkloadProfiles  []struct {
					Name string `json:"name"`
				} `json:"workloadProfiles"`
			} `json:"properties"`
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			return nil, fmt.Errorf("az gave Container Apps environment %s as something other than JSON", f.envID)
		}
		norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, " ", "")) }
		switch {
		case env.Properties.ProvisioningState != "Succeeded":
			return nil, fmt.Errorf("Container Apps environment %s is %s, not Succeeded: nothing is added to it until it is", f.env.Name, env.Properties.ProvisioningState)
		case norm(env.Location) != norm(f.target.Location):
			return nil, fmt.Errorf("Container Apps environment %s is in %s, and target %s is in %s", f.env.Name, env.Location, f.target.Name, f.target.Location)
		case !slices.ContainsFunc(env.Properties.WorkloadProfiles, func(p struct {
			Name string `json:"name"`
		}) bool {
			return p.Name == "Consumption"
		}):
			return nil, fmt.Errorf("Container Apps environment %s has no Consumption workload profile, which the stack's apps run on: it is a Consumption-only environment, or its profiles leave it out", f.env.Name)
		}
		return nil, nil
	}
	envPart := needs.Part{Name: containerapps.EnvironmentPart, Shared: true}
	outputs, err := f.engine.PartOutputs(ctx, f.req, envPart)
	if err != nil {
		return nil, err
	}
	var env struct {
		ID string `json:"id"`
	}
	if raw, ok := outputs["environment"]; ok && json.Unmarshal(raw, &env) == nil && env.ID != "" {
		f.envID = env.ID
		return nil, nil
	}
	subnet, err := caSubnetOf(ctx, f.target, f.file)
	if err != nil {
		return nil, err
	}
	main, err := containerapps.RenderEnvironment(containerapps.EnvironmentSpec{Installation: f.req.Installation, Target: f.spec(), Subnet: subnet})
	if err != nil {
		return nil, err
	}
	if !make {
		return []string{fmt.Sprintf("Container Apps environment %s: made for target %s in subnet %s, shared by its stacks", f.env.Name, f.target.Name, subnet)}, nil
	}
	envPart.Main = main
	plan, err := f.engine.PlanPart(ctx, f.req, envPart, needs.PartOptions{PlanOptions: needs.PlanOptions{CreateState: true}})
	if err != nil {
		return nil, err
	}
	if err := f.engine.ApplyPart(ctx, f.req, plan); err != nil {
		return nil, fmt.Errorf("Container Apps environment %s: %w", f.env.Name, err)
	}
	if outputs, err = f.engine.PartOutputs(ctx, f.req, envPart); err != nil {
		return nil, err
	}
	if raw, ok := outputs["environment"]; !ok || json.Unmarshal(raw, &env) != nil || env.ID == "" {
		return nil, fmt.Errorf("Container Apps environment %s was applied and its state has no ID", f.env.Name)
	}
	f.envID = env.ID
	return nil, nil
}

// readContainerAppsSubnet is the subnet a Container Apps environment
// Differently creates goes in. In an existing network it is the one the
// file names, known from the file alone; in Differently's own network it
// is the container_apps_subnet_id of the state differently cloud apply
// keeps.
func readContainerAppsSubnet(ctx context.Context, t infraTarget, file string) (string, error) {
	if n := t.Network; n != nil {
		if _, _, apps := containerAppsNetworkIDs(t.Account, t.ResourceGroup, n); apps != "" {
			return apps, nil
		}
		return "", errors.New(noContainerAppsSubnet(t))
	}
	m, err := manifest.Load(file)
	if err != nil {
		return "", err
	}
	f, err := infraFromManifest(m)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "differently-target-outputs-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	out, ok, err := readInfraTargetOutputs(ctx, f, t, file, dir)
	if err != nil {
		return "", fmt.Errorf("target %s: could not read what differently cloud apply recorded about its network: %w", t.Name, err)
	}
	if !ok || out.Azure == nil || out.Azure.Network.ContainerAppsSubnetID == "" {
		return "", errors.New(noContainerAppsSubnet(t))
	}
	return out.Azure.Network.ContainerAppsSubnetID, nil
}

// noContainerAppsSubnet says why target t has no subnet for a Container
// Apps environment, and what gives it one. An existing network has the
// subnet the file names, so a file that names none is the reason, and no
// command changes that. Differently's own network has the subnet on every
// target, with a cluster or without, so there differently cloud apply has
// not run, or last ran before the network had it, and running it adds the
// subnet; the one target it cannot add it to is a cluster made another way
// (apply --add-only), whose network cloud apply does not manage, and the
// sentence says the way on for that too.
func noContainerAppsSubnet(t infraTarget) string {
	if n := t.Network; n != nil {
		return fmt.Sprintf("target %s names its own virtual network, %s, and no subnet of it for Container Apps: name one in network.containerAppsSubnet (a /%d or larger, delegated to %s), or name in existing.containerAppsEnvironment an environment that is in that network already",
			t.Name, n.VirtualNetwork, containerAppsSmallestSubnet, containerAppsDelegation)
	}
	return fmt.Sprintf("target %s has no Container Apps subnet in its network yet: run differently cloud apply for the target, which adds it. A cluster made with apply --add-only has a network cloud apply does not manage: run the stack on it (runsOn: cluster)", t.Name)
}

// --- Apply.

func (p containerAppsPlatform) Apply(ctx context.Context, w *stackWork) error {
	if err := w.secretsRead(); err != nil {
		return err
	}
	f, err := caFoundOf(w.at)
	if err != nil {
		return err
	}
	dep := w.dep
	say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }
	rec, err := f.record(ctx)
	if err != nil {
		return err
	}

	// A snapshot of each managed database before anything of this update
	// touches it, as on a cluster.
	snapshots := ""
	if w.needs != nil && w.installed != "" && dep.Profile != "evaluation" && (w.sourceChanged || w.installed != w.chartVersion || w.needs.changesDatabase()) {
		taken, err := w.needs.snapshot(ctx, say)
		if err != nil {
			return err
		}
		for _, role := range sortedKeysOf(taken) {
			snapshots += fmt.Sprintf(". The %s as it was before this update is in the snapshot %s", role, taken[role])
		}
	}

	// The needs, with the stack identity the apps take.
	connections := map[string]chart.Connection{}
	if w.needs == nil {
		return errors.New("the stack's needs were not read: diff first")
	}
	managed, err := w.needs.apply(ctx, say, wantsCertificate(dep))
	if err != nil {
		return fmt.Errorf("needs: %w%s", err, snapshots)
	}
	for role, c := range managed {
		connections[role] = c
	}
	for _, n := range dep.Needs {
		switch n.How {
		case "cloudflare", "vercel":
			c, err := w.applyEdge(ctx, n, say)
			if err != nil {
				return err
			}
			connections[n.Name] = c
		case chart.Existing:
			c, err := existingConnection(n)
			if err != nil {
				return err
			}
			connections[n.Name] = c
		case chart.Container:
			return containerNeedOffACluster(n.Name, n.Type, platform.ContainerApps)
		}
	}
	// A managed bucket on Azure served through an S3 gateway: the
	// gateway's address now, its key once the vault exists.
	gateways := w.needs.plannedGateways()
	for role, g := range gateways {
		connections[role] = gatewayConnection(g, caGatewayEndpoint(g), "")
	}
	identity, err := w.needs.attachedIdentity(ctx)
	if err != nil {
		return err
	}

	// The environment, then the vault and who may use it, before any value
	// is written.
	if err := f.engine.RegisterProviders(ctx, f.req, containerAppsProviders...); err != nil {
		return err
	}
	if _, err := f.checkEnvironment(ctx, true); err != nil {
		return err
	}
	values, err := dep.HelmValues(connections)
	if err != nil {
		return err
	}
	form, err := caRender(ctx, w, values)
	if err != nil {
		return err
	}
	outputs, err := f.engine.PartOutputs(ctx, f.req, f.part(nil))
	if err != nil {
		return err
	}
	probe, err := containerapps.Translate(f.caSpec(w, form, identity, nil, nil))
	if err != nil {
		return err
	}
	hosts := f.caHosts(ctx, probe.Routes, outputs)
	hold := map[string]string{}
	if rec != nil {
		for name, a := range rec.Apps {
			if a.Ingress && a.Revision != "" {
				hold[name] = a.Revision
			}
		}
	}
	// versions pin each Key Vault reference once the values are written.
	versions := map[string]string{}
	translate := func(hold map[string]string, hosts []containerapps.Host) (*containerapps.Recipe, error) {
		s := f.caSpec(w, form, identity, hosts, hold)
		s.SecretVersions = versions
		return containerapps.Translate(s)
	}
	recipe, err := translate(hold, hosts)
	if err != nil {
		return err
	}
	if err := f.applyRecipe(ctx, recipe, recipe.VaultTargets, "Key vault "+recipe.Vault, say); err != nil {
		return err
	}

	// The Secrets, as Key Vault secrets. Read again: one may have changed
	// since the plan.
	reader := &caStack{f: f, rec: &caRecord{Vault: recipe.Vault}, w: w}
	if rec != nil {
		reader.rec = rec
		reader.rec.Vault = recipe.Vault
	}
	type current struct {
		data  map[string][]byte
		notes map[string]string
	}
	now := map[string]current{}
	for _, secret := range dep.AllSecrets() {
		data, notes, err := reader.secret(ctx, secret.Name)
		if err != nil {
			return err
		}
		if lost := chart.Lost(secret.Keys, data, madeKeys(notes)); w.installed != "" && len(lost) > 0 && !(data == nil && w.newSecrets[secret.Name]) {
			return fmt.Errorf("the Secret %s no longer holds %s in key vault %s, which the chart says must never be replaced (rotate: never). Nothing was changed", secret.Name, strings.Join(lost, ", "), recipe.Vault)
		}
		now[secret.Name] = current{data, notes}
	}
	readKey := func(slot bucketKeySlot) []byte { return now[slot.secret].data[slot.key] }
	if err := w.needs.bucketKeys(ctx, dep, readKey, connections, true, say); err != nil {
		return err
	}
	if err := f.caGatewayKeys(ctx, reader, recipe.Vault, gateways, connections, say); err != nil {
		return err
	}
	provided, keyIDs, err := w.sandboxes.apply(ctx, say)
	if err != nil {
		return err
	}
	for need, c := range provided {
		connections[need] = c
	}
	next := &caRecord{Status: "deployed", Version: w.chartVersion, Attempt: w.chartVersion, Chart: w.chartName, Vault: recipe.Vault,
		Made: map[string][]string{}, Written: map[string][]string{}, Notes: map[string]string{}, Apps: map[string]caApp{}, Environment: f.envID}
	if strings.HasPrefix(w.stack.Release, "oci://") {
		next.Source = w.stack.Release
	}
	next.Reversible = reversible(w.desc)
	if rec != nil {
		next.Previous = rec.Version
		if rec.Version == w.chartVersion {
			next.Previous = rec.Previous
		}
	}
	var changed []string
	// stale are the Secrets whose keys the description no longer reads:
	// they go once the apps run without them.
	var stale []stackSecret
	for i, secret := range dep.AllSecrets() {
		have := now[secret.Name].data
		if w.sandboxes != nil {
			for _, k := range secret.Keys {
				if _, gone := w.sandboxes.revoke[k.Need]; gone && k.From == chart.Empty && k.Field == "key" {
					delete(have, k.Key)
				}
			}
		}
		data, differs, err := chart.SecretData(secret.Keys, have, connections, readCredential)
		if err != nil {
			return err
		}
		next.Made[secret.Name] = chart.Made(secret.Keys, data)
		written, keys, _ := w.keysWritten(secret, data, have, now[secret.Name].notes, say)
		next.Written[secret.Name] = append([]string{}, written...)
		if len(keys) > 0 {
			stale = append(stale, stackSecret{name: secret.Name, written: written, stale: keys})
		}
		if i == 0 && w.sandboxes != nil && len(keyIDs) > 0 {
			b, err := json.Marshal(keyIDs)
			if err != nil {
				return err
			}
			next.Notes[sandboxKeysAnnotation] = string(b)
		}
		var write []string
		for _, k := range sortedKeysOf(data) {
			if have == nil || slices.Contains(differs, k) || have[k] == nil {
				write = append(write, k)
			}
		}
		if len(write) == 0 {
			continue
		}
		say("Writing Secret %s to key vault %s (%s)", secret.Name, recipe.Vault, strings.Join(write, ", "))
		for _, k := range write {
			if err := f.setSecret(ctx, recipe.Vault, containerapps.SecretName(secret.Name, k), data[k]); err != nil {
				return err
			}
		}
		changed = append(changed, differs...)
	}
	if dep.PullSecret != "" && w.stack.Registry != nil {
		_, _, password, err := registrySignIn(w.stack)
		if err != nil {
			return err
		}
		have, found, err := f.vaultValue(ctx, recipe.Vault, containerapps.RegistrySecret)
		if err != nil {
			return err
		}
		if !found || have != password {
			if err := f.setSecret(ctx, recipe.Vault, containerapps.RegistrySecret, []byte(password)); err != nil {
				return err
			}
		}
	}
	// Every reference names the version the vault holds now, so no
	// revision starts on a value this apply replaced.
	for _, v := range recipe.VaultSecrets {
		if versions[v.Name], err = f.secretVersion(ctx, recipe.Vault, v.Name); err != nil {
			return err
		}
	}
	if recipe, err = translate(hold, hosts); err != nil {
		return err
	}
	if next.Values, err = w.givenValues(values); err != nil {
		return err
	}

	r := &caRollout{f: f, translate: translate, recipe: recipe, rec: rec, next: next, changed: len(changed) > 0,
		installed: w.installed, attempt: w.chartVersion, chart: w.chartName, snapshots: snapshots, say: say}
	if err := r.steps().run(ctx); err != nil {
		return err
	}
	// The keys the description no longer reads go once the apps run
	// without them, or, in an update, once they stayed healthy.
	w.stale, w.staleAt = stale, caRolledOut(next)
	if !w.holdStale {
		if err := w.removeStaleKeys(ctx); err != nil {
			return err
		}
	}
	// A bucket's old access keys go once the apps run with the new one.
	return w.needs.retireKeys(ctx, say)
}

// removeStaleFromContainerApps deletes the Key Vault secret of each stale
// key that the record, read again, still names as written and not
// generated, and records the keys that are left. The vault keeps a deleted
// secret for its retention days, 7, and az keyvault secret recover brings
// it back; setSecret recovers one a later version writes again.
func (w *stackWork) removeStaleFromContainerApps(ctx context.Context) error {
	f, err := caFoundOf(w.at)
	if err != nil {
		return err
	}
	rec, err := f.record(ctx)
	if err != nil || rec == nil {
		return err
	}
	if caRolledOut(rec) != w.staleAt {
		sayChanged(w.stale)
		return nil
	}
	removed := false
	for _, s := range w.stale {
		written, ok := rec.Written[s.name]
		if !ok {
			continue
		}
		gone := stillWritten(s.stale, map[string]string{writtenAnnotation: strings.Join(written, ","), madeAnnotation: strings.Join(rec.Made[s.name], ",")})
		if len(gone) == 0 {
			continue
		}
		sayTaking(s.name, gone)
		for _, k := range gone {
			name := containerapps.SecretName(s.name, k)
			if _, err := f.az(ctx, "keyvault", "secret", "delete", "--vault-name", rec.Vault, "--name", name, "--output", "none"); err != nil && !caNotFound(err) {
				return fmt.Errorf("az could not delete secret %s of key vault %s: %w", name, rec.Vault, err)
			}
		}
		rec.Written[s.name] = without(written, gone)
		removed = true
	}
	if !removed {
		return nil
	}
	return f.writeRecord(ctx, rec)
}

// applyRecipe plans the stack's part, limited to targets when there are
// any, and applies the plan.
func (f *caFound) applyRecipe(ctx context.Context, r *containerapps.Recipe, targets []string, what string, say func(string, ...any)) error {
	plan, err := f.engine.PlanPart(ctx, f.req, f.part(r.Main), needs.PartOptions{PlanOptions: needs.PlanOptions{CreateState: true}, Targets: targets})
	if err != nil {
		return err
	}
	if plan.Empty() {
		return nil
	}
	say("%s: %d change(s)", what, len(plan.Changes))
	return f.engine.ApplyPart(ctx, f.req, plan)
}

// caRollout is Apply after the Secrets are written.
type caRollout struct {
	f *caFound
	// translate writes the recipe with traffic held on the given
	// revisions, and the hosts as they are.
	translate func(hold map[string]string, hosts []containerapps.Host) (*containerapps.Recipe, error)
	// recipe is the first apply's: traffic held on the revisions serving.
	recipe *containerapps.Recipe
	// rec is what was deployed, nil for a first install; next is what is
	// recorded once the services moved.
	rec, next *caRecord
	// changed says a Secret's value changed.
	changed                              bool
	installed, attempt, chart, snapshots string
	say                                  func(string, ...any)
}

// fail records that the apply stopped, keeping what serves, and returns
// err.
func (r *caRollout) fail(ctx context.Context, err error) error {
	rec := &caRecord{Status: "failed", Attempt: r.attempt, Chart: r.chart, Vault: r.recipe.Vault, Environment: r.f.envID}
	if r.rec != nil {
		*rec = *r.rec
		rec.Status, rec.Attempt = "failed", r.attempt
	}
	if werr := r.f.writeRecord(ctx, rec); werr != nil {
		return fmt.Errorf("%w; and the record of the failure could not be written: %v", err, werr)
	}
	return err
}

func (r *caRollout) steps() stackRollout {
	f, recipe, say := r.f, r.recipe, r.say
	return stackRollout{
		// The volume and its backups, its mount on the environment, then
		// the migration's job with the new image. The apps keep the
		// revision they run.
		Resources: func(ctx context.Context) error {
			if v := recipe.Volume; v != nil {
				if err := f.applyRecipe(ctx, recipe, recipe.ResourceTargets[:len(recipe.VaultTargets)+volumeTargets(recipe)], "File share "+v.Share, say); err != nil {
					return r.fail(ctx, err)
				}
				if err := f.mountShare(ctx, v); err != nil {
					return r.fail(ctx, err)
				}
				r.next.Storage, r.next.BackupDays = v.Storage, &v.BackupDays
			}
			if err := f.applyRecipe(ctx, recipe, recipe.ResourceTargets, "Resources", say); err != nil {
				return r.fail(ctx, err)
			}
			return nil
		},
		// The migration, run and waited for. A failure leaves the old
		// revisions serving.
		Migrate: func(ctx context.Context) error {
			if recipe.Migration == nil {
				return nil
			}
			say("Running the migration, job %s", recipe.Migration.Name)
			if err := f.runJob(ctx, recipe.Migration.Name); err != nil {
				return r.fail(ctx, fmt.Errorf("%w. The apps still run %s%s", err, orWords(r.installed, "nothing yet"), r.snapshots))
			}
			return nil
		},
		Services: r.services,
	}
}

// services starts the new revisions with traffic held on the ones serving,
// waits until each new one is healthy, moves the traffic, binds the
// certificates made, deactivates the old revisions (kept for a rollback)
// and records the version.
func (r *caRollout) services(ctx context.Context) error {
	f, recipe, say := r.f, r.recipe, r.say
	if err := f.applyRecipe(ctx, recipe, nil, "Apps and jobs", say); err != nil {
		return r.fail(ctx, err)
	}
	outputs, err := f.engine.PartOutputs(ctx, f.req, f.part(recipe.Main))
	if err != nil {
		return r.fail(ctx, err)
	}
	latest := caLatest(outputs)
	group := f.target.ResourceGroup
	// A secret's value is no part of the template, so an app whose
	// template stayed the same keeps its revision, which reads the new
	// value only when it starts again: it is restarted, then waited for
	// like a new one, before the record, and a bucket's old key goes.
	if r.changed && r.rec != nil {
		for _, a := range recipe.Apps {
			if rev := r.rec.Apps[a.Name].Revision; rev != "" && rev == latest[a.Name] {
				say("Restarting app %s, revision %s, so it reads the new secrets", a.Name, rev)
				if _, err := f.az(ctx, "containerapp", "revision", "restart", "--name", a.Name, "--resource-group", group, "--revision", rev); err != nil {
					return r.fail(ctx, fmt.Errorf("az could not restart revision %s of app %s: %w", rev, a.Name, err))
				}
			}
		}
	}
	for _, a := range recipe.Apps {
		rev := latest[a.Name]
		if rev == "" {
			return r.fail(ctx, fmt.Errorf("app %s has no latest revision in the state", a.Name))
		}
		say("Waiting for app %s, revision %s, to be healthy", a.Name, rev)
		if err := f.waitRevision(ctx, a.Name, rev); err != nil {
			return r.fail(ctx, fmt.Errorf("%w. Its traffic stays on the revision that served before", err))
		}
	}
	hosts := f.caHosts(ctx, recipe.Routes, outputs)
	moved, err := r.translate(nil, hosts)
	if err != nil {
		return r.fail(ctx, err)
	}
	if err := f.applyRecipe(ctx, moved, nil, "Traffic to the new revisions", say); err != nil {
		return r.fail(ctx, err)
	}
	// A certificate this apply made is bound to its host.
	if outputs, err = f.engine.PartOutputs(ctx, f.req, f.part(moved.Main)); err != nil {
		return r.fail(ctx, err)
	}
	if bound := f.caHosts(ctx, moved.Routes, outputs); !slices.Equal(bound, hosts) {
		final, err := r.translate(nil, bound)
		if err != nil {
			return r.fail(ctx, err)
		}
		if err := f.applyRecipe(ctx, final, nil, "Certificates bound to their hosts", say); err != nil {
			return r.fail(ctx, err)
		}
		hosts = bound
	}
	for _, a := range recipe.Apps {
		ca := caApp{Revision: latest[a.Name], Min: a.MinReplicas, Ingress: a.Ingress}
		var old caApp
		if r.rec != nil {
			old = r.rec.Apps[a.Name]
		}
		switch {
		case old.Revision != "" && old.Revision != ca.Revision:
			ca.Previous = old.Revision
			say("Deactivating app %s's revision %s; it is kept for a rollback", a.Name, old.Revision)
			if _, err := f.az(ctx, "containerapp", "revision", "deactivate", "--name", a.Name, "--resource-group", group, "--revision", old.Revision); err != nil && !caNotFound(err) {
				return r.fail(ctx, fmt.Errorf("az could not deactivate revision %s of app %s: %w", old.Revision, a.Name, err))
			}
		case old.Revision != "":
			ca.Previous = old.Previous
		}
		r.next.Apps[a.Name] = ca
	}
	r.next.RouteConfigs = moved.RouteConfigs()
	r.next.Hosts = caHostsOf(moved.Routes)
	if err := f.writeRecord(ctx, r.next); err != nil {
		return err
	}
	for _, line := range caDNS(moved.Routes, hosts, outputs) {
		say("%s", line)
	}
	return nil
}

// volumeTargets is how many of the resource targets, after the vault's,
// are the volume's.
func volumeTargets(r *containerapps.Recipe) int {
	n := 0
	for _, t := range r.ResourceTargets[len(r.VaultTargets):] {
		if !strings.HasPrefix(t, "azapi_resource.job_") {
			n++
		}
	}
	return n
}

// givenValues are the values the chart was rendered with, flattened: the
// stack's, then its values files, as Helm keeps a release's.
func (w *stackWork) givenValues(values map[string]any) (map[string]string, error) {
	nested := map[string]any{}
	mergeValues(nested, values)
	for _, file := range w.files {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var more map[string]any
		if err := yaml.Unmarshal(b, &more); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		mergeValues(nested, more)
	}
	out := map[string]string{}
	flattenValues("", nested, out)
	return out, nil
}

func orWords(s, otherwise string) string {
	if s == "" {
		return otherwise
	}
	return s
}

// caLatest is each app's latest revision, from the part's outputs.
func caLatest(outputs map[string]json.RawMessage) map[string]string {
	var apps map[string]struct {
		Latest string `json:"latest"`
	}
	_ = json.Unmarshal(outputs["apps"], &apps)
	out := map[string]string{}
	for name, a := range apps {
		out[name] = a.Latest
	}
	return out
}

// vaultValue is one Key Vault secret's value, false when the vault has no
// secret of that name.
func (f *caFound) vaultValue(ctx context.Context, vault, name string) (string, bool, error) {
	out, err := f.az(ctx, "keyvault", "secret", "show", "--vault-name", vault, "--name", name, "--query", "value", "--output", "json")
	if err != nil {
		if needs.AccessDenied("azure", err.Error()) {
			return "", false, fmt.Errorf("%w: az could not read secret %s of key vault %s: %v", errSecretsDenied, name, vault, err)
		}
		if caNotFound(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("az could not read secret %s of key vault %s: %w", name, vault, err)
	}
	var v string
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return "", false, fmt.Errorf("az gave secret %s of key vault %s as something other than a JSON string", name, vault)
	}
	return v, true, nil
}

// secretVersion is the version of a Key Vault secret's value now: the
// last part of its ID, which a reference names to read that value and no
// other.
func (f *caFound) secretVersion(ctx context.Context, vault, name string) (string, error) {
	out, err := f.az(ctx, "keyvault", "secret", "show", "--vault-name", vault, "--name", name, "--query", "id", "--output", "tsv")
	if err != nil {
		return "", fmt.Errorf("az could not read the version of secret %s of key vault %s: %w", name, vault, err)
	}
	id := strings.TrimSpace(out)
	parts := strings.Split(id, "/")
	if n := len(parts); n < 3 || parts[n-3] != "secrets" || !strings.EqualFold(parts[n-2], name) || !caVersion.MatchString(parts[n-1]) {
		return "", fmt.Errorf("az gave secret %s of key vault %s the ID %q, which names no version of it", name, vault, id)
	}
	return parts[len(parts)-1], nil
}

// caVersion is a Key Vault secret version: 32 hexadecimal digits.
var caVersion = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// setSecret writes one Key Vault secret from a file only this user can
// read: never a command argument, Terraform's state or a log.
func (f *caFound) setSecret(ctx context.Context, vault, name string, value []byte) error {
	if !utf8.Valid(value) {
		return fmt.Errorf("the value for key vault secret %s is not text, and a Key Vault reference hands an app text", name)
	}
	tmp, err := os.CreateTemp("", "differently-secret-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(value); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	set := func() error {
		_, err := f.az(ctx, "keyvault", "secret", "set", "--vault-name", vault, "--name", name, "--file", tmp.Name(), "--encoding", "utf-8", "--output", "none")
		return err
	}
	err = set()
	if err != nil && caDeletedButRecoverable(err) {
		// A key an earlier apply took away, which this version reads
		// again: its name is the deleted secret's until that is recovered
		// or purged. Recovering it keeps its old versions; the value is
		// set as a new one.
		if _, rerr := f.az(ctx, "keyvault", "secret", "recover", "--vault-name", vault, "--name", name, "--output", "none"); rerr != nil {
			return fmt.Errorf("az could not recover secret %s of key vault %s, deleted and still kept, to write it again: %w", name, vault, rerr)
		}
		// Key Vault may still refuse the name while the recovery
		// finishes: tried again a few times, a little apart.
		for try := 0; ; try++ {
			if err = set(); err == nil || try == 5 || !strings.Contains(err.Error(), "Conflict") {
				break
			}
			if serr := watchSleep(ctx, caEvery); serr != nil {
				return serr
			}
		}
	}
	if err != nil {
		if strings.Contains(err.Error(), "Forbidden") || strings.Contains(err.Error(), "does not have secrets set permission") {
			return fmt.Errorf("az could not write secret %s to key vault %s: whoever applies needs %s: %w", name, vault, caWriterRight(f.target.ResourceGroup), err)
		}
		return fmt.Errorf("az could not write secret %s to key vault %s: %w", name, vault, err)
	}
	return nil
}

// caRolledOut is what the record says runs: the version, and each app's
// revision, which another apply or a rollback changes.
func caRolledOut(r *caRecord) string {
	out := r.Status + " " + r.Version
	for _, name := range sortedKeysOf(r.Apps) {
		out += " " + name + "=" + r.Apps[name].Revision
	}
	return out
}

// caDeletedButRecoverable says Key Vault refused a name that a deleted
// secret it still keeps holds.
func caDeletedButRecoverable(err error) bool {
	s := err.Error()
	return strings.Contains(s, "ObjectIsDeletedButRecoverable") || strings.Contains(s, "deleted but recoverable state")
}

// mountShare gives the environment the file share's mount. Its body holds
// the storage account's key, so it is sent from a file only this user can
// read, outside Terraform. On the customer's environment it adds the
// stack's own mount and changes nothing else.
func (f *caFound) mountShare(ctx context.Context, v *containerapps.Volume) error {
	key, err := f.az(ctx, "storage", "account", "keys", "list", "--resource-group", f.target.ResourceGroup, "--account-name", v.Account, "--query", "[0].value", "--output", "tsv")
	if err != nil {
		return fmt.Errorf("az could not read the key of storage account %s: %w", v.Account, err)
	}
	body, err := json.Marshal(map[string]any{"properties": map[string]any{"azureFile": map[string]any{
		"accountName": v.Account, "accountKey": strings.TrimSpace(key), "shareName": v.Share, "accessMode": v.AccessMode}}})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "differently-storage-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	url := "https://management.azure.com" + f.envID + "/storages/" + v.Storage + "?api-version=" + containerapps.EnvironmentStorageAPI
	if _, err := f.az(ctx, "rest", "--method", "put", "--url", url, "--body", "@"+tmp.Name(), "--output", "none"); err != nil {
		return fmt.Errorf("az could not mount file share %s on the environment: %w", v.Share, err)
	}
	return nil
}

// runJob starts a manual job and waits for its run to end.
func (f *caFound) runJob(ctx context.Context, job string) error {
	out, err := f.az(ctx, "containerapp", "job", "start", "--name", job, "--resource-group", f.target.ResourceGroup, "--output", "json")
	if err != nil {
		return fmt.Errorf("az could not start job %s: %w", job, err)
	}
	var run struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(out), &run); err != nil || run.Name == "" {
		return fmt.Errorf("az started job %s and did not say which run", job)
	}
	deadline := timeNow().Add(caMigrationTimeout)
	for {
		out, err := f.az(ctx, "containerapp", "job", "execution", "show", "--name", job, "--resource-group", f.target.ResourceGroup, "--job-execution-name", run.Name, "--output", "json")
		if err != nil {
			return fmt.Errorf("az could not read run %s of job %s: %w", run.Name, job, err)
		}
		var ex struct {
			Properties struct {
				Status string `json:"status"`
			} `json:"properties"`
		}
		if err := json.Unmarshal([]byte(out), &ex); err != nil {
			return fmt.Errorf("az gave run %s of job %s as something other than JSON", run.Name, job)
		}
		switch ex.Properties.Status {
		case "Succeeded":
			return nil
		case "Failed", "Degraded", "Stopped":
			return fmt.Errorf("the migration, run %s of job %s, ended %s; its log is in the environment's Log Analytics workspace (az containerapp job logs show --name %s --resource-group %s --execution %s)",
				run.Name, job, strings.ToLower(ex.Properties.Status), job, f.target.ResourceGroup, run.Name)
		}
		if !timeNow().Before(deadline) {
			return fmt.Errorf("the migration, run %s of job %s, had not ended after %s", run.Name, job, caMigrationTimeout)
		}
		if err := watchSleep(ctx, caEvery); err != nil {
			return err
		}
	}
}

// caRevision is what Health and the waits read of a revision.
type caRevision struct {
	Properties struct {
		Active            bool   `json:"active"`
		Replicas          int    `json:"replicas"`
		HealthState       string `json:"healthState"`
		ProvisioningState string `json:"provisioningState"`
		RunningState      string `json:"runningState"`
	} `json:"properties"`
}

func (r caRevision) healthy() bool {
	p := r.Properties
	return p.ProvisioningState == "Provisioned" && p.HealthState == "Healthy" && (p.RunningState == "Running" || p.RunningState == "RunningAtMaxScale")
}

func (f *caFound) revision(ctx context.Context, app, rev string) (caRevision, error) {
	var r caRevision
	out, err := f.az(ctx, "containerapp", "revision", "show", "--name", app, "--resource-group", f.target.ResourceGroup, "--revision", rev, "--output", "json")
	if err != nil {
		return r, fmt.Errorf("az could not read revision %s of app %s: %w", rev, app, err)
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return r, fmt.Errorf("az gave revision %s of app %s as something other than JSON", rev, app)
	}
	return r, nil
}

// waitRevision waits until a revision is healthy, and fails as soon as it
// cannot become so.
func (f *caFound) waitRevision(ctx context.Context, app, rev string) error {
	deadline := timeNow().Add(caRevisionTimeout)
	for {
		r, err := f.revision(ctx, app, rev)
		if err != nil {
			return err
		}
		if r.healthy() {
			return nil
		}
		if p := r.Properties; p.ProvisioningState == "Failed" || p.RunningState == "Failed" || p.RunningState == "Degraded" {
			return fmt.Errorf("revision %s of app %s is %s (%s)", rev, app, strings.ToLower(orWords(p.RunningState, p.ProvisioningState)), orWords(p.HealthState, "no health"))
		}
		if !timeNow().Before(deadline) {
			return fmt.Errorf("revision %s of app %s was not healthy after %s", rev, app, caRevisionTimeout)
		}
		if err := watchSleep(ctx, caEvery); err != nil {
			return err
		}
	}
}

// --- Health, Rollback, Remove.

func (containerAppsPlatform) Health(ctx context.Context, at stackPlace) (stackHealth, error) {
	f, err := caFoundOf(at)
	if err != nil {
		return stackHealth{}, err
	}
	rec, err := f.record(ctx)
	if err != nil || rec == nil {
		return stackHealth{}, err
	}
	var h stackHealth
	for _, name := range sortedKeysOf(rec.Apps) {
		a := rec.Apps[name]
		r, err := f.revision(ctx, name, a.Revision)
		if err != nil {
			return stackHealth{}, err
		}
		ready := 0
		if r.healthy() {
			ready = r.Properties.Replicas
		}
		h.Services = append(h.Services, serviceHealth{Name: "app/" + name, Ready: ready, Desired: max(a.Min, 1)})
	}
	return h, nil
}

// Rollback sends each app's traffic back to the revision that served
// before the last update, once it is active and healthy again, and records
// the version before. update calls it only when the chart says its
// migration can be undone; the record says so too, or it refuses.
func (containerAppsPlatform) Rollback(ctx context.Context, at stackPlace) error {
	f, err := caFoundOf(at)
	if err != nil {
		return err
	}
	rec, err := f.record(ctx)
	if err != nil {
		return err
	}
	if rec == nil || rec.Previous == "" {
		return fmt.Errorf("%s has no earlier version on Container Apps to go back to", at.Stack)
	}
	if !rec.Reversible {
		return fmt.Errorf("the chart does not say the migration of %s can be undone, so its earlier version would run on a database the newer one changed. Going back means restoring a backup taken before the update, which a person decides", at.Stack)
	}
	for _, name := range sortedKeysOf(rec.Apps) {
		if rec.Apps[name].Previous == "" {
			return fmt.Errorf("app %s has no earlier revision kept, so the stack cannot go back as a whole", name)
		}
	}
	group := f.target.ResourceGroup
	for _, name := range sortedKeysOf(rec.Apps) {
		a := rec.Apps[name]
		if _, err := f.az(ctx, "containerapp", "revision", "activate", "--name", name, "--resource-group", group, "--revision", a.Previous); err != nil {
			return fmt.Errorf("az could not activate revision %s of app %s: %w", a.Previous, name, err)
		}
		if err := f.waitRevision(ctx, name, a.Previous); err != nil {
			return err
		}
	}
	previous := map[string]string{}
	for _, name := range sortedKeysOf(rec.Apps) {
		a := rec.Apps[name]
		previous[name] = a.Previous
		if a.Ingress {
			if _, err := f.az(ctx, "containerapp", "ingress", "traffic", "set", "--name", name, "--resource-group", group, "--revision-weight", a.Previous+"=100"); err != nil {
				return fmt.Errorf("az could not move app %s's traffic to revision %s: %w", name, a.Previous, err)
			}
		}
	}
	if err := f.pinRoutes(ctx, rec.RouteConfigs, previous); err != nil {
		return err
	}
	for _, name := range sortedKeysOf(rec.Apps) {
		a := rec.Apps[name]
		if _, err := f.az(ctx, "containerapp", "revision", "deactivate", "--name", name, "--resource-group", group, "--revision", a.Revision); err != nil && !caNotFound(err) {
			return fmt.Errorf("az could not deactivate revision %s of app %s: %w", a.Revision, name, err)
		}
		rec.Apps[name] = caApp{Revision: a.Previous, Min: a.Min, Ingress: a.Ingress}
	}
	rec.Version, rec.Attempt, rec.Previous, rec.Status = rec.Previous, rec.Previous, "", "deployed"
	return f.writeRecord(ctx, rec)
}

// pinRoutes points each route configuration's rules for the given apps at
// the given revisions, before the revisions they send to now are
// deactivated: a rule that names no revision might follow an app's newest.
// Each is read and written whole with az rest; the rest of it is kept as
// Azure gave it. Terraform sees the pins at the next apply, which sends
// the rules to the revisions serving and then to the new ones.
func (f *caFound) pinRoutes(ctx context.Context, names []string, revisions map[string]string) error {
	for _, name := range names {
		url := "https://management.azure.com" + f.envID + "/httpRouteConfigs/" + name + "?api-version=" + containerapps.RoutesAPIVersion
		out, err := f.az(ctx, "rest", "--method", "get", "--url", url, "--output", "json")
		if err != nil {
			return fmt.Errorf("az could not read route configuration %s: %w", name, err)
		}
		var got struct {
			Properties struct {
				CustomDomains []any            `json:"customDomains"`
				Rules         []map[string]any `json:"rules"`
			} `json:"properties"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return fmt.Errorf("route configuration %s as az gave it: %w", name, err)
		}
		for _, rule := range got.Properties.Rules {
			targets, _ := rule["targets"].([]any)
			for _, t := range targets {
				target, _ := t.(map[string]any)
				app, _ := target["containerApp"].(string)
				if rev := revisions[app]; rev != "" {
					target["revision"] = rev
					delete(target, "label")
				}
			}
		}
		domains := got.Properties.CustomDomains
		if domains == nil {
			domains = []any{}
		}
		body, err := json.Marshal(map[string]any{"properties": map[string]any{"customDomains": domains, "rules": got.Properties.Rules}})
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp("", "differently-routes-")
		if err != nil {
			return err
		}
		_, werr := tmp.Write(body)
		if cerr := tmp.Close(); werr == nil {
			werr = cerr
		}
		if werr == nil {
			_, werr = f.az(ctx, "rest", "--method", "put", "--url", url, "--body", "@"+tmp.Name(), "--output", "none")
			if werr != nil {
				werr = fmt.Errorf("az could not point route configuration %s at the earlier revisions: %w", name, werr)
			}
		}
		os.Remove(tmp.Name())
		if werr != nil {
			return werr
		}
	}
	return nil
}

// Remove takes away the stack's apps and jobs, what gave them access, and
// the share's mount on the environment. What holds the stack's data stays,
// as on every platform: the vault with its secrets, the file share and its
// backups leave the state and are left in the resource group. The
// environment, Differently's or the customer's, and the needs are left
// alone.
func (containerAppsPlatform) Remove(ctx context.Context, at stackPlace) error {
	f, err := caFoundOf(at)
	if err != nil {
		return err
	}
	rec, err := f.record(ctx)
	if err != nil {
		return err
	}
	exists, err := f.engine.PartExists(ctx, f.req, f.part(nil))
	if err != nil {
		return err
	}
	if exists {
		part := f.part(containerapps.RemovalMain(at.Stack, f.spec()))
		plan, err := f.engine.PlanPart(ctx, f.req, part, needs.PartOptions{})
		if err != nil {
			return err
		}
		for _, c := range plan.Changes {
			switch {
			case c.Action != needs.ActionDestroy:
				return fmt.Errorf("removing stack %s would %s %s, and a removal only deletes; nothing was changed", at.Stack, c.Action, c.Address)
			case containerapps.HoldsData(c.Address):
				return fmt.Errorf("removing stack %s would delete %s, which holds its data; nothing was changed", at.Stack, c.Address)
			}
		}
		if err := f.engine.ApplyPart(ctx, f.req, plan); err != nil {
			return err
		}
	}
	if rec != nil && rec.Storage != "" && rec.Environment != "" {
		url := "https://management.azure.com" + rec.Environment + "/storages/" + rec.Storage + "?api-version=" + containerapps.EnvironmentStorageAPI
		if _, err := f.az(ctx, "rest", "--method", "delete", "--url", url, "--output", "none"); err != nil && !caNotFound(err) {
			return fmt.Errorf("az could not remove the file share's mount %s from the environment: %w", rec.Storage, err)
		}
	}
	return f.engine.DeleteRecord(ctx, f.req, f.part(nil))
}
