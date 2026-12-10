package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/containerapps"
	"github.com/different-ai/differently/internal/tfrun"
)

// caFake is Azure as the Container Apps platform reaches it: the Terraform
// tool and the az CLI through the needs engine, and az through toolRun. It
// keeps the states, the records and the vault's values, and gives each
// app a new revision whenever an apply changes its template.
type caFake struct {
	t  *testing.T
	mu sync.Mutex
	// denyVault makes Key Vault refuse to list or show a secret, as it
	// does an identity that may read everything else.
	denyVault bool
	// ran is every command, in order, one line each, with no file content.
	ran []string
	// states are the parts with a state, by folder; outputs what each
	// gives.
	states  map[string]bool
	records map[string][]byte
	vault   map[string]string
	// deleted are the vault's deleted secrets it still keeps, which hold
	// their names until they are recovered.
	deleted map[string]string
	// generation is the revision number each app's next change gets;
	// revisions what the latest revision of each app is.
	generation int
	revisions  map[string]string
	templates  map[string]string
	unhealthy  map[string]bool
	// migration is how the next migration ends: Succeeded or Failed.
	migration string
	// envLocation is where the customer's environment says it is.
	envLocation string
	// helm runs the real Helm, for a test that renders a chart.
	helm func(ctx context.Context, name string, args ...string) (string, error)
	// bucket says the needs' state holds a managed bucket on Azure.
	bucket bool
	// versions count each vault secret's writes: its version is that
	// number, in hexadecimal, 32 digits long.
	versions map[string]int
	// applied is the main.tf of each part's last whole apply, and
	// destroyed what a removal took away of the stack's.
	applied   map[string]string
	destroyed []string
	// routes are the route configurations as Azure gives them, by name.
	routes map[string]string
}

func newCAFake(t *testing.T) *caFake {
	c := &caFake{t: t, states: map[string]bool{}, records: map[string][]byte{}, vault: map[string]string{}, deleted: map[string]string{}, generation: 1,
		revisions: map[string]string{}, templates: map[string]string{}, unhealthy: map[string]bool{}, migration: "Succeeded", envLocation: "West Europe",
		versions: map[string]int{}, applied: map[string]string{}, routes: map[string]string{}}
	oldRun, oldEvery, oldInfra := toolRun, caEvery, infraTerraformRunner
	infraTerraformRunner = caTfrun{c}
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "helm" && c.helm != nil {
			c.mu.Lock()
			c.did("helm " + args[0])
			c.mu.Unlock()
			return c.helm(ctx, name, args...)
		}
		out, stderr, err := c.answer(needs.Command{Name: name, Args: args})
		if err != nil {
			return "", errors.New(string(stderr))
		}
		return string(out), nil
	}
	caEvery = time.Millisecond
	t.Cleanup(func() { toolRun, caEvery, infraTerraformRunner = oldRun, oldEvery, oldInfra })
	return c
}

// caTfrun is the fake as the runner of differently cloud apply's engine,
// which reads what the target recorded.
type caTfrun struct{ c *caFake }

func (f caTfrun) Run(ctx context.Context, cmd tfrun.Command) ([]byte, []byte, error) {
	return f.c.Run(ctx, needs.Command(cmd))
}

func (f caTfrun) LookPath(name string) (string, error) { return f.c.LookPath(name) }

func (c *caFake) LookPath(name string) (string, error) { return "/usr/bin/" + name, nil }

func (c *caFake) Run(_ context.Context, cmd needs.Command) ([]byte, []byte, error) {
	return c.answer(cmd)
}

func (c *caFake) did(line string) {
	c.ran = append(c.ran, line)
}

var appResource = regexp.MustCompile(`resource "azapi_resource" "app_([a-z0-9-]+)" \{`)

// planned is what a fake plan file holds: what an apply of it does.
type caPlanned struct {
	Dir     string   `json:"dir"`
	Targets []string `json:"targets"`
	Main    string   `json:"main"`
}

var caResourceRE = regexp.MustCompile(`(?m)^resource "(\w+)" "([\w-]+)"`)

// removes is what applying the stack's plan destroys of the state: every
// resource of the last whole apply that the configuration neither makes
// nor leaves (a removed block), as the tool reads a configuration.
func (c *caFake) removes(p caPlanned) []string {
	var gone []string
	for _, m := range caResourceRE.FindAllStringSubmatch(c.applied[containerAppsPart], -1) {
		address := m[1] + "." + m[2]
		if !strings.Contains(p.Main, m[0]) && !strings.Contains(p.Main, "from = "+address+"\n") {
			gone = append(gone, address)
		}
	}
	return gone
}

func (c *caFake) answer(cmd needs.Command) ([]byte, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	args := cmd.Args
	switch cmd.Name {
	case "tofu":
		return c.tofu(cmd)
	case "az":
		c.did("az " + strings.Join(args, " "))
		return c.az(args)
	}
	return nil, []byte("not faked: " + cmd.Name), errors.New("exit status 1")
}

func (c *caFake) tofu(cmd needs.Command) ([]byte, []byte, error) {
	args := cmd.Args
	part := filepath.Base(cmd.Dir)
	switch args[0] {
	case "version":
		return []byte(`{"terraform_version":"1.13.11"}`), nil, nil
	case "init":
		return nil, nil, nil
	case "output":
		return []byte(c.outputs(cmd.Dir)), nil, nil
	case "plan":
		main, _ := os.ReadFile(filepath.Join(cmd.Dir, "main.tf"))
		p := caPlanned{Dir: cmd.Dir, Main: string(main)}
		for _, a := range args {
			if t, ok := strings.CutPrefix(a, "-target="); ok {
				p.Targets = append(p.Targets, t)
			}
		}
		line := "tofu plan " + part
		if len(p.Targets) > 0 {
			line += " targets " + strings.Join(p.Targets, ",")
		}
		c.did(line)
		b, _ := json.Marshal(p)
		return nil, nil, os.WriteFile(strings.TrimPrefix(argWith(args, "-out="), "-out="), b, 0o600)
	case "show":
		b, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return nil, nil, err
		}
		var p caPlanned
		_ = json.Unmarshal(b, &p)
		// A configuration of the stack's that makes nothing is a removal.
		if part == containerAppsPart && !caResourceRE.MatchString(p.Main) {
			var changes []string
			for _, address := range c.removes(p) {
				kind, name, _ := strings.Cut(address, ".")
				changes = append(changes, fmt.Sprintf(`{"address":%q,"mode":"managed","type":%q,"name":%q,"change":{"actions":["delete"]}}`, address, kind, name))
			}
			return []byte(`{"resource_changes":[` + strings.Join(changes, ",") + `]}`), nil, nil
		}
		if part != containerAppsPart && part != containerapps.EnvironmentPart {
			if c.states[p.Dir] {
				return []byte(`{"resource_changes":[]}`), nil, nil
			}
			// The needs' first plan makes the stack identity.
			return []byte(`{"resource_changes":[{"address":"azurerm_user_assigned_identity.differently_application","mode":"managed","type":"azurerm_user_assigned_identity","name":"differently_application","change":{"actions":["create"],"after":{"name":"acme-prod-notes-app"}}}]}`), nil, nil
		}
		return []byte(`{"resource_changes":[{"address":"x.y","mode":"managed","type":"x","name":"y","change":{"actions":["update"]}}]}`), nil, nil
	case "apply":
		b, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return nil, nil, err
		}
		var p caPlanned
		_ = json.Unmarshal(b, &p)
		c.did("tofu apply " + part)
		if part == containerAppsPart && !caResourceRE.MatchString(p.Main) {
			c.destroyed = append(c.destroyed, c.removes(p)...)
			c.states[p.Dir] = false
			delete(c.applied, part)
			return nil, nil, nil
		}
		c.states[p.Dir] = true
		if len(p.Targets) > 0 || part != containerAppsPart {
			return nil, nil, nil
		}
		c.applied[part] = p.Main
		// A full apply of the stack: an app whose template changed gets a
		// new revision. Traffic is no part of the template.
		bumped := false
		for _, m := range appResource.FindAllStringSubmatchIndex(p.Main, -1) {
			name := p.Main[m[2]:m[3]]
			body := p.Main[m[1]:]
			if end := strings.Index(body, "\nresource "); end > 0 {
				body = body[:end]
			}
			template := body[strings.Index(body, "template = {"):]
			if c.templates[name] != template {
				c.templates[name] = template
				c.revisions[name] = fmt.Sprintf("%s--%d", name, c.generation)
				bumped = true
			}
		}
		if bumped {
			c.generation++
		}
		return nil, nil, nil
	}
	return nil, []byte("not faked: tofu " + args[0]), errors.New("exit status 1")
}

// caTargetNetwork is what differently cloud apply records about a target
// without a cluster on Azure.
const caTargetNetwork = `{"network":{"value":{` +
	`"network_id":"/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently",` +
	`"private_endpoint_subnet_id":"/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/private-endpoints",` +
	`"container_apps_subnet_id":"/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps",` +
	`"private_dns_zones":{"privatelink.blob.core.windows.net":"/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/privateDnsZones/privatelink.blob.core.windows.net"}}}}`

func (c *caFake) outputs(dir string) string {
	if strings.Contains(dir, "differently-target-outputs-") {
		return caTargetNetwork
	}
	if !c.states[dir] {
		return `{}`
	}
	switch filepath.Base(dir) {
	case containerapps.EnvironmentPart:
		return `{"environment":{"value":{"id":"/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.App/managedEnvironments/differently-prod","static_ip":"20.1.2.3"}}}`
	case containerAppsPart:
		apps := map[string]any{}
		for name, rev := range c.revisions {
			apps[name] = map[string]string{"fqdn": name + ".example.azurecontainerapps.io", "verification": "VERIFY", "latest": rev, "ready": rev}
		}
		b, _ := json.Marshal(map[string]any{"apps": map[string]any{"value": apps}, "certificates": map[string]any{"value": map[string]string{}}})
		return string(b)
	}
	bucket := ""
	if c.bucket {
		bucket = `,"files":{"value":{"account":"notesfiles1","container":"files","account_url":"https://notesfiles1.blob.core.windows.net/"}}`
	}
	return `{"differently_tool":{"value":"tofu"},"stack_identity":{"value":{"id":"/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.ManagedIdentity/userAssignedIdentities/acme-prod-check-app","client_id":"client-1","principal_id":"principal-1","name":"acme-prod-check-app"}}` + bucket + `}`
}

func (c *caFake) az(args []string) ([]byte, []byte, error) {
	words := strings.Join(args, " ")
	switch {
	case strings.HasPrefix(words, "storage account show"), strings.HasPrefix(words, "provider register"):
		return []byte("ok"), nil, nil
	case strings.HasPrefix(words, "storage blob exists"):
		key := argAfter(args, "--name")
		_, record := c.records[key]
		for dir, ok := range c.states {
			if ok && strings.HasSuffix(key, filepath.Base(dir)+".tfstate") {
				record = true
			}
		}
		return []byte(fmt.Sprint(record)), nil, nil
	case strings.HasPrefix(words, "storage blob download"):
		return nil, nil, os.WriteFile(argAfter(args, "--file"), c.records[argAfter(args, "--name")], 0o600)
	case strings.HasPrefix(words, "storage blob upload"):
		b, err := os.ReadFile(argAfter(args, "--file"))
		c.records[argAfter(args, "--name")] = b
		return nil, nil, err
	case strings.HasPrefix(words, "storage blob delete"):
		delete(c.records, argAfter(args, "--name"))
		return nil, nil, nil
	case strings.HasPrefix(words, "storage account keys list"):
		return []byte("ACCOUNT-KEY\n"), nil, nil
	case strings.HasPrefix(words, "keyvault secret set") && c.deleted[argAfter(args, "--name")] != "":
		name := argAfter(args, "--name")
		return nil, []byte("(Conflict) Secret " + name + " is currently in a deleted but recoverable state, and its name cannot be reused; in this state, the secret can only be recovered or purged.\nCode: Conflict\nInner error: {\"code\": \"ObjectIsDeletedButRecoverable\"}"), errors.New("exit status 1")
	case strings.HasPrefix(words, "keyvault secret delete"):
		name := argAfter(args, "--name")
		v, ok := c.vault[name]
		if !ok {
			return nil, []byte("(SecretNotFound) A secret with (name/id) " + name + " was not found in this key vault."), errors.New("exit status 3")
		}
		c.deleted[name] = v
		delete(c.vault, name)
		return nil, nil, nil
	case strings.HasPrefix(words, "keyvault secret recover"):
		name := argAfter(args, "--name")
		c.vault[name] = c.deleted[name]
		delete(c.deleted, name)
		return nil, nil, nil
	case strings.HasPrefix(words, "keyvault secret set"):
		file := argAfter(args, "--file")
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0o600 {
			c.t.Errorf("a secret's file is %v (%v), want 0600", info.Mode().Perm(), err)
		}
		b, _ := os.ReadFile(file)
		c.vault[argAfter(args, "--name")] = string(b)
		c.versions[argAfter(args, "--name")]++
		return nil, nil, nil
	case c.denyVault && (strings.HasPrefix(words, "keyvault secret list") || strings.HasPrefix(words, "keyvault secret show")):
		// Key Vault's own refusal, "Assignment: (not found)" included.
		return nil, []byte("(Forbidden) Caller is not authorized to perform action on resource.\nIf role assignments, deny assignments or role definitions were changed recently, please observe propagation time.\n" +
			"Caller: appid=11111111-1111-1111-1111-111111111111;oid=22222222-2222-2222-2222-222222222222\nAction: 'Microsoft.KeyVault/vaults/secrets/readMetadata/action'\n" +
			"Resource: '/subscriptions/sub-1/resourcegroups/acme-prod/providers/microsoft.keyvault/vaults/" + argAfter(args, "--vault-name") + "'\nAssignment: (not found)\nDenyAssignmentId: null\nCode: Forbidden\nInner error: {\"code\": \"ForbiddenByRbac\"}"), errors.New("exit status 1")
	case strings.HasPrefix(words, "keyvault secret list"):
		names := []string{}
		for n := range c.vault {
			names = append(names, n)
		}
		b, _ := json.Marshal(names)
		return b, nil, nil
	case strings.HasPrefix(words, "keyvault secret show"):
		name := argAfter(args, "--name")
		v, ok := c.vault[name]
		if !ok {
			return nil, []byte("(SecretNotFound) A secret with (name/id) " + name + " was not found in this key vault."), errors.New("exit status 3")
		}
		if argAfter(args, "--query") == "id" {
			return []byte(fmt.Sprintf("https://%s.vault.azure.net/secrets/%s/%s\n", argAfter(args, "--vault-name"), name, caFakeVersion(c.versions[name]))), nil, nil
		}
		b, _ := json.Marshal(v)
		return b, nil, nil
	case strings.HasPrefix(words, "containerapp job start"):
		return []byte(`{"name":"` + argAfter(args, "--name") + `-run1"}`), nil, nil
	case strings.HasPrefix(words, "containerapp job execution show"):
		return []byte(`{"properties":{"status":"` + c.migration + `"}}`), nil, nil
	case strings.HasPrefix(words, "containerapp revision show"):
		rev := argAfter(args, "--revision")
		if c.unhealthy[rev] {
			return []byte(`{"properties":{"active":true,"replicas":0,"healthState":"Unhealthy","provisioningState":"Provisioned","runningState":"Failed"}}`), nil, nil
		}
		return []byte(`{"properties":{"active":true,"replicas":2,"healthState":"Healthy","provisioningState":"Provisioned","runningState":"Running"}}`), nil, nil
	case strings.HasPrefix(words, "containerapp env show"):
		return []byte(`{"location":"` + c.envLocation + `","properties":{"provisioningState":"Succeeded","workloadProfiles":[{"name":"Consumption"}]}}`), nil, nil
	case strings.HasPrefix(words, "rest --method get") && strings.Contains(words, "/httpRouteConfigs/"):
		if b, ok := c.routes[caRouteConfigOf(words)]; ok {
			return []byte(b), nil, nil
		}
		return nil, []byte("(ResourceNotFound) not found"), errors.New("exit status 3")
	case strings.HasPrefix(words, "rest --method put") && strings.Contains(words, "/httpRouteConfigs/"):
		i := slices.Index(args, "--body")
		b, err := os.ReadFile(strings.TrimPrefix(args[i+1], "@"))
		if err != nil {
			return nil, []byte(err.Error()), err
		}
		c.routes[caRouteConfigOf(words)] = string(b)
		return nil, nil, nil
	case strings.HasPrefix(words, "containerapp revision"), strings.HasPrefix(words, "containerapp ingress traffic set"), strings.HasPrefix(words, "rest "):
		return nil, nil, nil
	}
	return nil, []byte("not faked: az " + words), errors.New("exit status 1")
}

// caFakeVersion is the fake vault's version of a secret written n times.
func caFakeVersion(n int) string { return fmt.Sprintf("%032x", n) }

func caRouteConfigOf(words string) string {
	_, after, _ := strings.Cut(words, "/httpRouteConfigs/")
	name, _, _ := strings.Cut(after, "?")
	return name
}

// lines are the commands run whose line starts with one of prefixes.
func (c *caFake) lines(prefixes ...string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, l := range c.ran {
		for _, p := range prefixes {
			if strings.HasPrefix(l, p) {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

func (c *caFake) record(t *testing.T, f *caFound) *caRecord {
	t.Helper()
	r, err := f.record(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// caPlace is the stack check located on target prod, with the fake.
func caPlace(t *testing.T, c *caFake) (stackPlace, *caFound) {
	t.Helper()
	tgt := infraTarget{Name: "prod", Cloud: "azure", Account: "sub-1", Location: "westeurope", ResourceGroup: "acme-prod"}
	f := &caFound{target: tgt,
		engine: &needs.Engine{CacheDir: t.TempDir(), Run: c, Tool: "tofu"},
		req: needs.Request{Installation: "acme", Stack: "check", Platform: platform.ContainerApps,
			Target: needs.Target{Name: "prod", Cloud: "azure", Account: "sub-1", Location: "westeurope", ResourceGroup: "acme-prod"}},
		env:   containerapps.Environment{Name: "differently-prod", ResourceGroup: "acme-prod"},
		envID: "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.App/managedEnvironments/differently-prod",
	}
	return stackPlace{Platform: platform.ContainerApps, Stack: "check", Namespace: "check", Target: "prod", ContainerApps: f}, f
}

// platformsForm is the synthetic platforms chart's portable form, with an
// image that changes with version, as a new chart version's would.
func platformsForm(t *testing.T, version string) *chart.Portable {
	t.Helper()
	b, err := os.ReadFile("../../internal/chart/testdata/portable/platforms.json")
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.ReplaceAll(string(b), "registry.example.com/platforms@sha256:", "registry.example.com/platforms-"+version+"@sha256:"))
	var p chart.Portable
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

// rollout is the rollout of the platforms chart at version over rec, with
// the stack's Secrets already written.
func caRolloutOf(t *testing.T, f *caFound, rec *caRecord, version string) *caRollout {
	t.Helper()
	return caRolloutForm(t, f, rec, version, platformsForm(t, version))
}

func caRolloutForm(t *testing.T, f *caFound, rec *caRecord, version string, form *chart.Portable) *caRollout {
	t.Helper()
	translate := func(hold map[string]string, hosts []containerapps.Host) (*containerapps.Recipe, error) {
		s := containerapps.Spec{Installation: "acme", Stack: "check", Target: f.spec(), Environment: f.env,
			Identity: containerapps.Identity{ID: "/subscriptions/sub-1/x", ClientID: "client-1", PrincipalID: "principal-1"},
			Portable: form, Hosts: hosts, Hold: hold,
			Registry: &containerapps.Registry{Secret: "differently-check-pull", Server: "registry.example.com", Username: "deploy"},
			Secrets:  []containerapps.Secret{{Name: "differently-check", Keys: []string{"DATABASE_URL", "SESSION_SECRET"}}}}
		return containerapps.Translate(s)
	}
	hold := map[string]string{}
	if rec != nil {
		for name, a := range rec.Apps {
			if a.Ingress {
				hold[name] = a.Revision
			}
		}
	}
	recipe, err := translate(hold, nil)
	if err != nil {
		t.Fatal(err)
	}
	next := &caRecord{Status: "deployed", Version: version, Attempt: version, Chart: "platforms", Vault: recipe.Vault, Apps: map[string]caApp{}, Environment: f.envID}
	if rec != nil {
		next.Previous = rec.Version
	}
	return &caRollout{f: f, translate: translate, recipe: recipe, rec: rec, next: next, installed: orWords(versionOf(rec), ""),
		attempt: version, chart: "platforms", say: func(string, ...any) {}}
}

func versionOf(r *caRecord) string {
	if r == nil {
		return ""
	}
	return r.Version
}

// A first install, in the design's order: the file share and its mount,
// the migration's job, the migration run and waited for, then the apps,
// each waited for until healthy, and the version recorded last.
func TestContainerAppsRolloutOrder(t *testing.T) {
	c := newCAFake(t)
	_, f := caPlace(t, c)
	r := caRolloutOf(t, f, nil, "0.4.0")
	if err := r.steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := c.lines("tofu plan", "az rest", "az containerapp", "az storage blob upload", "az storage account keys")
	var want []string
	want = append(want,
		"tofu plan container-apps targets "+strings.Join(r.recipe.ResourceTargets[:len(r.recipe.VaultTargets)+volumeTargets(r.recipe)], ","),
		"az storage account keys list --resource-group acme-prod --account-name "+r.recipe.Volume.Account+" --query [0].value --output tsv --subscription sub-1 --only-show-errors",
	)
	if !strings.HasPrefix(got[2], "az rest --method put --url https://management.azure.com"+f.envID+"/storages/files-check?api-version=") || !strings.Contains(got[2], "--body @") {
		t.Errorf("the share is not mounted from a file: %s", got[2])
	}
	want = append(want, got[2],
		"tofu plan container-apps targets "+strings.Join(r.recipe.ResourceTargets, ","),
		"az containerapp job start --name check-migrate --resource-group acme-prod --output json --subscription sub-1 --only-show-errors",
		"az containerapp job execution show --name check-migrate --resource-group acme-prod --job-execution-name check-migrate-run1 --output json --subscription sub-1 --only-show-errors",
		"tofu plan container-apps",
	)
	for _, app := range []string{"check-api", "check-router", "check-web", "check-worker"} {
		want = append(want, "az containerapp revision show --name "+app+" --resource-group acme-prod --revision "+app+"--1 --output json --subscription sub-1 --only-show-errors")
	}
	want = append(want, "tofu plan container-apps", "az storage blob upload")
	for i := range want {
		if i >= len(got) || !strings.HasPrefix(got[i], want[i]) {
			t.Fatalf("step %d:\n got %v\nwant %s\nall:\n%s", i, at(got, i), want[i], strings.Join(got, "\n"))
		}
	}
	if len(got) != len(want) {
		t.Errorf("more was run:\n%s", strings.Join(got[len(want):], "\n"))
	}
	rec := c.record(t, f)
	if rec.Status != "deployed" || rec.Version != "0.4.0" || rec.Apps["check-web"].Revision != "check-web--1" || !rec.Apps["check-web"].Ingress || rec.Apps["check-api"].Min != 1 {
		t.Errorf("record: %+v", rec)
	}
	if strings.Contains(strings.Join(c.ran, "\n"), "ACCOUNT-KEY") {
		t.Error("the storage account's key is on a command line")
	}
}

func at(s []string, i int) string {
	if i < len(s) {
		return s[i]
	}
	return "(nothing)"
}

// An update holds each public app's traffic on the revision serving while
// the new one starts, moves it once the new one is healthy, and keeps the
// old revision, inactive, for a rollback.
func TestContainerAppsUpdateMovesTrafficOnlyOnceHealthy(t *testing.T) {
	c := newCAFake(t)
	_, f := caPlace(t, c)
	if err := caRolloutOf(t, f, nil, "0.4.0").steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := c.record(t, f)
	before.Reversible = true
	c.ran = nil

	r := caRolloutOf(t, f, before, "0.5.0")
	if !strings.Contains(squashSpaces(string(r.recipe.Main)), `revisionName = "check-web--1"`) {
		t.Fatalf("the first apply does not hold web's traffic on check-web--1")
	}
	if err := r.steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	deactivated := c.lines("az containerapp revision deactivate")
	if len(deactivated) != 4 || !strings.Contains(deactivated[0], "--revision check-api--1") {
		t.Errorf("old revisions deactivated:\n%s", strings.Join(deactivated, "\n"))
	}
	rec := c.record(t, f)
	if rec.Version != "0.5.0" || rec.Previous != "0.4.0" || rec.Apps["check-web"].Revision != "check-web--2" || rec.Apps["check-web"].Previous != "check-web--1" {
		t.Errorf("record: %+v", rec)
	}

	// A new revision that never becomes healthy keeps the traffic where
	// it was, and the record says the update failed.
	c.ran = nil
	c.unhealthy["check-web--3"] = true
	r = caRolloutOf(t, f, rec, "0.6.0")
	err := r.steps().run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "revision check-web--3 of app check-web is failed") || !strings.Contains(err.Error(), "traffic stays") {
		t.Fatalf("an unhealthy revision: %v", err)
	}
	if plans := c.lines("tofu plan container-apps"); len(plans) != 3 || strings.Contains(plans[2], "targets") {
		t.Errorf("after the held apply nothing more is planned: %v", plans)
	}
	if len(c.lines("az containerapp revision deactivate")) != 0 {
		t.Error("a revision was deactivated after a failed update")
	}
	if got := c.record(t, f); got.Status != "failed" || got.Version != "0.5.0" || got.Attempt != "0.6.0" || got.Apps["check-web"].Revision != "check-web--2" {
		t.Errorf("record after a failed update: %+v", got)
	}
}

// A failed migration stops the rollout before any app changes: the old
// revisions keep serving, and the record says the attempt failed.
func TestContainerAppsFailedMigrationLeavesTheOldVersionServing(t *testing.T) {
	c := newCAFake(t)
	_, f := caPlace(t, c)
	if err := caRolloutOf(t, f, nil, "0.4.0").steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := c.record(t, f)
	c.ran = nil
	c.migration = "Failed"
	err := caRolloutOf(t, f, before, "0.5.0").steps().run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "the migration, run check-migrate-run1 of job check-migrate, ended failed") || !strings.Contains(err.Error(), "The apps still run 0.4.0") {
		t.Fatalf("a failed migration: %v", err)
	}
	for _, l := range c.lines("tofu plan container-apps") {
		if !strings.Contains(l, " targets ") {
			t.Errorf("the apps were planned after a failed migration: %s", l)
		}
	}
	rec := c.record(t, f)
	if rec.Status != "failed" || rec.Version != "0.4.0" || rec.Attempt != "0.5.0" || rec.Apps["check-api"].Revision != "check-api--1" {
		t.Errorf("record: %+v", rec)
	}
}

// A secret's value goes to Key Vault from a file only this user can read,
// never on a command line.
func TestContainerAppsSecretsAreWrittenFromAFile(t *testing.T) {
	c := newCAFake(t)
	_, f := caPlace(t, c)
	if err := f.setSecret(t.Context(), "dfy-vault", "differently-check-session-secret-abc123", []byte("hunter2-very-secret")); err != nil {
		t.Fatal(err)
	}
	if c.vault["differently-check-session-secret-abc123"] != "hunter2-very-secret" {
		t.Errorf("vault: %v", c.vault)
	}
	if strings.Contains(strings.Join(c.ran, "\n"), "hunter2") {
		t.Errorf("the value is on a command line:\n%s", strings.Join(c.ran, "\n"))
	}
	if err := f.setSecret(t.Context(), "dfy-vault", "binary", []byte{0xff, 0xfe}); err == nil {
		t.Error("a value that is not text was written")
	}
}

// The customer's environment is read back before anything is made, and
// nothing is planned or applied for it.
func TestContainerAppsExistingEnvironmentIsOnlyRead(t *testing.T) {
	c := newCAFake(t)
	_, f := caPlace(t, c)
	f.env = containerapps.Environment{Name: "corp-apps", ResourceGroup: "corp", Existing: true}
	f.envID = "/subscriptions/sub-1/resourceGroups/corp/providers/Microsoft.App/managedEnvironments/corp-apps"
	if _, err := f.checkEnvironment(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.ran, "\n"); got != "az containerapp env show --ids "+f.envID+" --output json --subscription sub-1 --only-show-errors" {
		t.Errorf("ran:\n%s", got)
	}
	c.envLocation = "North Europe"
	if _, err := f.checkEnvironment(t.Context(), true); err == nil || !strings.Contains(err.Error(), "is in North Europe, and target prod is in westeurope") {
		t.Errorf("an environment in another region: %v", err)
	}

	// Differently's own is made in its shared state, once.
	c.ran = nil
	_, f = caPlace(t, c)
	f.envID = ""
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/v/subnets/aca", nil
	}
	t.Cleanup(func() { caSubnetOf = readContainerAppsSubnet })
	if _, err := f.checkEnvironment(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if got := c.lines("tofu plan", "tofu apply"); strings.Join(got, "\n") != "tofu plan container-apps-environment\ntofu apply container-apps-environment" || !strings.HasSuffix(f.envID, "/differently-prod") {
		t.Errorf("ran %v, environment %s", got, f.envID)
	}
	c.ran = nil
	if _, err := f.checkEnvironment(t.Context(), true); err != nil || len(c.lines("tofu plan")) != 0 {
		t.Errorf("made again: %v %v", err, c.ran)
	}
}

// Rollback goes back only when the chart says its migration can be undone:
// the earlier revisions, active and healthy again, take the traffic.
func TestContainerAppsRollbackOnlyWhenReversible(t *testing.T) {
	c := newCAFake(t)
	at, f := caPlace(t, c)
	if err := caRolloutOf(t, f, nil, "0.4.0").steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := (containerAppsPlatform{}).Rollback(t.Context(), at); err == nil || !strings.Contains(err.Error(), "no earlier version") {
		t.Errorf("rollback with nothing before: %v", err)
	}
	if err := caRolloutOf(t, f, c.record(t, f), "0.5.0").steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := (containerAppsPlatform{}).Rollback(t.Context(), at); err == nil || !strings.Contains(err.Error(), "does not say the migration of check can be undone") {
		t.Errorf("rollback over a migration that cannot be undone: %v", err)
	}
	rec := c.record(t, f)
	rec.Reversible = true
	if err := f.writeRecord(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	c.ran = nil
	if err := (containerAppsPlatform{}).Rollback(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"az containerapp revision activate --name check-web --resource-group acme-prod --revision check-web--1",
		"az containerapp ingress traffic set --name check-web --resource-group acme-prod --revision-weight check-web--1=100",
		"az containerapp revision deactivate --name check-web --resource-group acme-prod --revision check-web--2",
	} {
		if !slices.ContainsFunc(c.ran, func(l string) bool { return strings.HasPrefix(l, want) }) {
			t.Errorf("rollback did not run %s:\n%s", want, strings.Join(c.ran, "\n"))
		}
	}
	if len(c.lines("tofu")) != 0 {
		t.Error("rollback planned or applied Terraform")
	}
	if got := c.record(t, f); got.Version != "0.4.0" || got.Apps["check-web"].Revision != "check-web--1" || got.Previous != "" {
		t.Errorf("record after rollback: %+v", got)
	}
}

// A host whose paths go to two apps is a route configuration: an update
// holds its rules on the revisions serving, the record names it, and a
// rollback points its rules back at the earlier revisions before the
// newer ones are deactivated.
func TestContainerAppsRouteConfigurationsFollowTheRollout(t *testing.T) {
	c := newCAFake(t)
	at, f := caPlace(t, c)
	form := func(version string) *chart.Portable {
		p := platformsForm(t, version)
		for i := range p.Objects {
			if o := &p.Objects[i]; o.Role == chart.RoleIngress && o.Name == "check" {
				o.Route.Paths = append(o.Route.Paths, chart.PortablePath{Host: "api.check.example.com", Path: "/v1", PathType: "Prefix", Service: "check-router", Port: "http"})
			}
		}
		return p
	}
	name := containerapps.RouteConfigName("check", "api.check.example.com")
	if err := caRolloutForm(t, f, nil, "0.4.0", form("0.4.0")).steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	rec := c.record(t, f)
	if !slices.Equal(rec.RouteConfigs, []string{name}) {
		t.Fatalf("record names route configurations %v, want %s", rec.RouteConfigs, name)
	}
	if lines := caRecipeLines(caRolloutForm(t, f, nil, "0.4.0", form("0.4.0")).recipe); !slices.Contains(lines, "route configuration "+name+": made for host api.check.example.com, sending /v1/stream and below to app check-api, /v1 and below to app check-router, every other path to app check-api") {
		t.Errorf("diff does not say what the route configuration sends where:\n%s", strings.Join(lines, "\n"))
	}

	update := caRolloutForm(t, f, rec, "0.5.0", form("0.5.0"))
	for _, app := range []string{"check-api", "check-router"} {
		if pin := regexp.MustCompile(`revision\s+=\s+"` + regexp.QuoteMeta(rec.Apps[app].Revision) + `"`); !pin.Match(update.recipe.Main) {
			t.Errorf("the update's first apply does not hold the rule for %s on %s", app, rec.Apps[app].Revision)
		}
	}
	if err := update.steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	rec = c.record(t, f)
	rec.Reversible = true
	if err := f.writeRecord(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	// As Azure gives it after the update: the rules name no revision.
	c.routes[name] = `{"id":"x","properties":{"provisioningState":"Succeeded","fqdn":"x.example","customDomains":[],"rules":[` +
		`{"description":"a","routes":[{"match":{"pathSeparatedPrefix":"/v1"}}],"targets":[{"containerApp":"check-router","label":"blue"}]},` +
		`{"description":"b","routes":[{"match":{"prefix":"/"}}],"targets":[{"containerApp":"check-api"}]}]}}`
	c.ran = nil
	if err := (containerAppsPlatform{}).Rollback(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	var put struct {
		Properties struct {
			CustomDomains []any `json:"customDomains"`
			Rules         []struct {
				Targets []map[string]string `json:"targets"`
			} `json:"rules"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(c.routes[name]), &put); err != nil {
		t.Fatal(err)
	}
	if len(put.Properties.Rules) != 2 || put.Properties.CustomDomains == nil ||
		!maps.Equal(put.Properties.Rules[0].Targets[0], map[string]string{"containerApp": "check-router", "revision": rec.Apps["check-router"].Previous}) ||
		!maps.Equal(put.Properties.Rules[1].Targets[0], map[string]string{"containerApp": "check-api", "revision": rec.Apps["check-api"].Previous}) {
		t.Errorf("route configuration after rollback: %s", c.routes[name])
	}
	at1 := slices.IndexFunc(c.ran, func(l string) bool {
		return strings.HasPrefix(l, "az containerapp ingress traffic set --name check-web")
	})
	at2 := slices.IndexFunc(c.ran, func(l string) bool {
		return strings.HasPrefix(l, "az rest --method put") && strings.Contains(l, "/httpRouteConfigs/"+name)
	})
	at3 := slices.IndexFunc(c.ran, func(l string) bool { return strings.HasPrefix(l, "az containerapp revision deactivate") })
	if at1 < 0 || at2 < at1 || at3 < at2 {
		t.Errorf("rollback order: traffic %d, route configuration %d, deactivate %d:\n%s", at1, at2, at3, strings.Join(c.ran, "\n"))
	}
}

// A route configuration's host takes an A record to the environment and
// the environment's verification ID, and diff says so.
func TestContainerAppsRouteConfigurationHostDNS(t *testing.T) {
	route := containerapps.Route{Host: "api.check.example.com", Config: "routescheck1", Paths: []containerapps.RoutePath{{Path: "/v1", App: "check-router"}, {Path: "/", App: "check-api"}}}
	routes := []containerapps.Route{route}
	outputs := map[string]json.RawMessage{
		"apps":         json.RawMessage(`{"check-api":{"fqdn":"check-api.env.example","verification":"APPID"}}`),
		"environment":  json.RawMessage(`{"static_ip":"20.1.2.3","verification":"ENVID"}`),
		"certificates": json.RawMessage(`{}`),
	}
	hosts := []containerapps.Host{{Name: route.Host}}
	if got := caDNS(routes, hosts, outputs); len(got) != 1 || got[0] != "host api.check.example.com: make DNS records A api.check.example.com → 20.1.2.3 and TXT asuid.api.check.example.com → ENVID (a dns entry that names the stack makes them), then apply again to add the host and its managed certificate" {
		t.Errorf("DNS lines: %q", got)
	}
	if got := caDNS(routes, hosts, map[string]json.RawMessage{}); len(got) != 1 || !strings.Contains(got[0], "known once route configuration routescheck1 exists") {
		t.Errorf("DNS lines before the first apply: %q", got)
	}
	old := caResolver
	t.Cleanup(func() { caResolver = old })
	caResolver = fakeDNS{txt: map[string]string{"asuid.api.check.example.com": "ENVID"}, hosts: map[string]string{"api.check.example.com": "20.1.2.3"}}
	f := &caFound{}
	got := f.caHosts(t.Context(), routes, outputs)
	if len(got) != 1 || !got[0].Ready || got[0].Bound {
		t.Errorf("hosts: %+v", got)
	}
	if lines := caBind(routes, got); len(lines) != 1 || lines[0] != "host api.check.example.com: its DNS records are there; apply adds it to route configuration routescheck1 with a managed certificate" {
		t.Errorf("bind lines: %q", lines)
	}
	caResolver = fakeDNS{txt: map[string]string{"asuid.api.check.example.com": "APPID"}, hosts: map[string]string{"api.check.example.com": "20.1.2.3"}}
	if got := f.caHosts(t.Context(), routes, outputs); got[0].Ready {
		t.Errorf("the app's verification ID made a route configuration's host ready")
	}
}

func TestContainerAppsHealth(t *testing.T) {
	c := newCAFake(t)
	at, f := caPlace(t, c)
	if h, err := (containerAppsPlatform{}).Health(t.Context(), at); err != nil || len(h.Services) != 0 {
		t.Fatalf("health with nothing installed: %+v %v", h, err)
	}
	if err := caRolloutOf(t, f, nil, "0.4.0").steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.unhealthy["check-worker--1"] = true
	h, err := (containerAppsPlatform{}).Health(t.Context(), at)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Services) != 4 || h.Services[0] != (serviceHealth{Name: "app/check-api", Ready: 2, Desired: 1}) {
		t.Errorf("health: %+v", h)
	}
	if down := h.Down(); len(down) != 1 || down[0] != "app/check-worker (0 of 1 ready)" {
		t.Errorf("down: %v", down)
	}
}

// Remove destroys the apps, the jobs and what gave them access, unmounts
// the share and forgets the record. What holds the stack's data stays, as
// on every platform: the vault, the file share and its backups. The
// environment and the needs are not touched.
func TestContainerAppsRemoveLeavesTheDataTheEnvironmentAndTheNeeds(t *testing.T) {
	c := newCAFake(t)
	at, f := caPlace(t, c)
	if err := caRolloutOf(t, f, nil, "0.4.0").steps().run(t.Context()); err != nil {
		t.Fatal(err)
	}
	// What the stack's state holds of its data, so the test sees it left.
	held := c.applied[containerAppsPart]
	data := []string{"azurerm_key_vault.stack", "azapi_resource.files", "azurerm_storage_share.files", "azurerm_recovery_services_vault.files",
		"azurerm_backup_policy_file_share.files", "azurerm_backup_container_storage_account.files", "azurerm_backup_protected_file_share.files"}
	for _, address := range data {
		kind, name, _ := strings.Cut(address, ".")
		if !strings.Contains(held, fmt.Sprintf("resource %q %q", kind, name)) {
			t.Fatalf("the stack was applied without %s, so its removal shows nothing about it", address)
		}
	}
	c.ran = nil
	if err := (containerAppsPlatform{}).Remove(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	for _, address := range data {
		if slices.Contains(c.destroyed, address) {
			t.Errorf("remove destroyed %s, which holds the stack's data", address)
		}
	}
	for _, address := range []string{"azapi_resource.app_check-api", "azapi_resource.job_check-migrate", "azurerm_role_assignment.vault_reader"} {
		if !slices.Contains(c.destroyed, address) {
			t.Errorf("remove left %s: it destroyed %v", address, c.destroyed)
		}
	}
	got := c.lines("tofu", "az rest", "az storage blob delete")
	want := []string{"tofu plan container-apps", "tofu apply container-apps", "az rest --method delete --url https://management.azure.com" + f.envID + "/storages/files-check", "az storage blob delete"}
	for i := range want {
		if i >= len(got) || !strings.HasPrefix(got[i], want[i]) {
			t.Fatalf("remove ran:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	for _, l := range c.ran {
		if strings.Contains(l, "container-apps-environment") || strings.Contains(l, "managedEnvironments/differently-prod ") || strings.Contains(l, "stacks/check/needs") {
			t.Errorf("remove reached the environment or the needs: %s", l)
		}
	}
	if r := c.record(t, f); r != nil {
		t.Errorf("the record is left: %+v", r)
	}
}

// The file's loader refuses container-apps on another cloud. On Azure the
// stack is placed in the target's resource group, the cluster's name when
// the target names none, and in the environment Differently makes there.
func TestContainerAppsLocate(t *testing.T) {
	file := filepath.Join(t.TempDir(), "differently.yaml")
	if err := os.WriteFile(file, []byte("version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope}\n"+
		"stacks:\n  notes:\n    target: prod\n    release: ./notes\n    runsOn: container-apps\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	at, err := (containerAppsPlatform{}).Locate(t.Context(), m, "notes", m.Stacks["notes"])
	if err != nil {
		t.Fatal(err)
	}
	f, err := caFoundOf(at)
	if err != nil {
		t.Fatal(err)
	}
	if f.env != (containerapps.Environment{Name: "differently-prod", ResourceGroup: "differently"}) || f.envID != "" || f.req.Platform != platform.ContainerApps {
		t.Errorf("located %+v, environment id %q, platform %q", f.env, f.envID, f.req.Platform)
	}
}

func squashSpaces(s string) string { return regexp.MustCompile(`[ \t]+`).ReplaceAllString(s, " ") }

// noDNS is DNS before anyone created the records Differently prints.
type noDNS struct{}

func (noDNS) LookupTXT(context.Context, string) ([]string, error) {
	return nil, errors.New("no such host")
}
func (noDNS) LookupCNAME(context.Context, string) (string, error) {
	return "", errors.New("no such host")
}
func (noDNS) LookupHost(context.Context, string) ([]string, error) {
	return nil, errors.New("no such host")
}

// differently diff and apply of the example notes chart on Container Apps,
// with the real Helm and a fake Azure: diff changes nothing and says what
// apply makes and which DNS records to create; apply makes the stack
// identity, the environment, the vault and the apps, writes the Secret's
// values to Key Vault only, runs the migration, and records the version.
func TestContainerAppsDiffAndApplyTheNotesChart(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+notesChart(t)+"\n"+
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")

	out := mustCLI(t, "diff", "-f", file)
	if applied := c.lines("tofu apply", "az keyvault secret set", "az containerapp job start", "az rest", "az storage blob upload"); len(applied) != 0 {
		t.Errorf("diff changed something: %v", applied)
	}
	for _, want := range []string{
		"+ stack/notes",
		"runs on: container-apps (runsOn)",
		"on target prod (Azure Container Apps, environment differently-prod)\n",
		"stack identity /subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.ManagedIdentity/userAssignedIdentities/acme-prod-notes-app: made for the stack",
		"Container Apps environment differently-prod: made for target prod in subnet",
		"key vault dfy-",
		"app notes-web: made from notes-web, public, HTTPS only, 2 replicas",
		"job notes-migrate: made from Job notes-migrate, run before the apps change",
		"host notes.acme.com: its DNS records are known once app notes-web exists",
		"before you apply: whoever applies needs Key Vault Secrets Officer on resource group acme-prod",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}

	c.ran = nil
	var progress strings.Builder
	oldProgress := stackProgress
	stackProgress = &progress
	t.Cleanup(func() { stackProgress = oldProgress })
	applied := mustCLI(t, "apply", "-f", file)
	// In order: the stack identity, the environment, the vault, the values
	// in it, the migration, the apps, the record.
	order := []string{"tofu apply notes", "tofu apply container-apps-environment", "tofu plan container-apps targets azurerm_key_vault.stack",
		"az keyvault secret set", "az containerapp job start --name notes-migrate", "tofu plan container-apps\x00", "az containerapp revision show --name notes-web",
		"az storage blob upload --account-name dfye7631a7c546257a810618 --container-name tfstate --name stacks/notes/container-apps.json"}
	at := 0
	for _, want := range order {
		i := slices.IndexFunc(c.ran[at:], func(l string) bool {
			if w, exact := strings.CutSuffix(want, "\x00"); exact {
				return l == w
			}
			return strings.HasPrefix(l, want)
		})
		if i < 0 {
			t.Fatalf("apply did not run %q after step %d:\n%s", want, at, strings.Join(c.ran, "\n"))
		}
		at += i + 1
	}
	// Every app runs its image by the digest resolved when the stack was
	// read, never by tag.
	if len(c.templates) == 0 {
		t.Error("no app was applied")
	}
	for app, tpl := range c.templates {
		if !regexp.MustCompile(`image += "[^"]+@sha256:[0-9a-f]{64}"`).MatchString(tpl) || regexp.MustCompile(`image += "[^"@]+"`).MatchString(tpl) {
			t.Errorf("app %s does not run its images by digest:\n%s", app, tpl)
		}
	}
	if c.vault["notes-database-url-6355fd"] != "mysql://notes:hunter2@db.acme.internal:3306/notes" || len(c.vault) != 3 {
		t.Errorf("key vault holds %d values, DATABASE_URL right: %v", len(c.vault), c.vault["notes-database-url-6355fd"] != "")
	}
	if strings.Contains(out+applied+progress.String()+strings.Join(c.ran, "\n"), "hunter2") {
		t.Error("the password is in the output or a command line")
	}
	if !strings.Contains(progress.String(), "host notes.acme.com: make DNS records CNAME notes.acme.com → notes-web.example.azurecontainerapps.io and TXT asuid.notes.acme.com → VERIFY") {
		t.Errorf("apply does not say which DNS records to make:\n%s", progress.String())
	}
	_, f := caPlace(t, c)
	f.req.Stack = "notes"
	// The notes chart says its migration cannot be undone.
	if rec := c.record(t, f); rec == nil || rec.Version != "1.4.2" || rec.Status != "deployed" || rec.Apps["notes-web"].Revision != "notes-web--1" || rec.Reversible {
		t.Errorf("record: %+v", rec)
	}

	// Again: nothing to do while the host waits for its records. Once
	// they are there, adding the host is the change.
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply still shows the stack:\n%s", out)
	}
	caResolver = fakeDNS{txt: map[string]string{"asuid.notes.acme.com": "VERIFY"}, cname: map[string]string{"notes.acme.com": "notes-web.example.azurecontainerapps.io."}}
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, "host notes.acme.com: its DNS records are there; apply adds it to app notes-web with a managed certificate") {
		t.Errorf("diff once the records are there:\n%s", out)
	}
}

// A chart with no migration (it has no database) can always go back, as
// every platform reads it (reversible): the record Apply writes says so,
// and Rollback brings the earlier revisions back.
func TestContainerAppsGoesBackWhenTheChartHasNoMigration(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	stack := func(dir string) string {
		return setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
			"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+dir+"\n    profile: production\n    inputs: {address: notes.acme.com}\n")
	}
	mustCLI(t, "apply", "-f", stack(statelessNotesChart(t, notesChart(t), "")))
	at, f := caPlace(t, c)
	at.Stack, f.req.Stack = "notes", "notes"
	if rec := c.record(t, f); rec == nil || rec.Version != "1.4.2" || !rec.Reversible {
		t.Fatalf("a chart with no migration can go back: %+v", rec)
	}

	// 1.5.0 changes what the web app runs, so it gets a new revision.
	newer := statelessNotesChart(t, newerNotes(t, "1.5.0", ""), "")
	web := filepath.Join(newer, "templates", "web.yaml")
	b, err := os.ReadFile(web)
	if err != nil {
		t.Fatal(err)
	}
	line := "              value: {{ .Values.publicUrl | quote }}\n"
	if !strings.Contains(string(b), line) {
		t.Fatalf("web.yaml has no %q", line)
	}
	if err := os.WriteFile(web, []byte(strings.Replace(string(b), line, line+"            - name: NOTES_FEATURES\n              value: \"search\"\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "apply", "-f", stack(newer))
	if rec := c.record(t, f); rec.Version != "1.5.0" || rec.Previous != "1.4.2" || !rec.Reversible || rec.Apps["notes-web"].Previous != "notes-web--1" {
		t.Fatalf("the record after the update: %+v", rec)
	}
	c.ran = nil
	if err := (containerAppsPlatform{}).Rollback(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(c.ran, func(l string) bool {
		return strings.HasPrefix(l, "az containerapp ingress traffic set --name notes-web --resource-group acme-prod --revision-weight notes-web--1=100")
	}) {
		t.Errorf("the rollback did not send the traffic back to notes-web--1:\n%s", strings.Join(c.ran, "\n"))
	}
	if rec := c.record(t, f); rec.Version != "1.4.2" || rec.Apps["notes-web"].Revision != "notes-web--1" {
		t.Errorf("the record after the rollback: %+v", rec)
	}
}

// A secret's value is no part of an app's template, so changing it alone
// makes no new revision. Apply writes the new value, pins every reference
// to the version it wrote, restarts the revision serving and waits for it
// to be healthy before the record, which comes before a bucket's old key
// goes (retireKeys). An apply with nothing new writes and restarts nothing.
func TestContainerAppsASecretChangeRestartsTheServingRevision(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+notesChart(t)+"\n"+
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")
	mustCLI(t, "apply", "-f", file)
	name := containerapps.SecretName("notes", "DATABASE_URL")
	pinned := func(n int) bool {
		return strings.Contains(c.applied[containerAppsPart], "secrets/"+name+"/"+caFakeVersion(n)+`"`)
	}
	if !pinned(1) {
		t.Fatalf("the reference does not name the version written:\n%s", c.applied[containerAppsPart])
	}
	revision := c.revisions["notes-web"]

	c.ran = nil
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:rotated@db.acme.internal:3306/notes")
	mustCLI(t, "apply", "-f", file)
	if c.revisions["notes-web"] != revision {
		t.Errorf("the template changed with the secret: revision %s, was %s", c.revisions["notes-web"], revision)
	}
	if !pinned(2) {
		t.Errorf("the apps still name the old version:\n%s", c.applied[containerAppsPart])
	}
	index := func(from int, prefix, has string) int {
		for i := from; i < len(c.ran); i++ {
			if strings.HasPrefix(c.ran[i], prefix) && strings.Contains(c.ran[i], has) {
				return i
			}
		}
		return -1
	}
	set := index(0, "az keyvault secret set", "--name "+name+" ")
	restart := index(0, "az containerapp revision restart", "--name notes-web ")
	apps := -1
	for i := 0; i >= 0 && i < restart; i++ {
		if c.ran[i] == "tofu apply container-apps" {
			apps = i
		}
	}
	wait := -1
	if restart >= 0 {
		wait = index(restart, "az containerapp revision show", "--name notes-web --resource-group acme-prod --revision "+revision+" ")
	}
	record := -1
	for i, l := range c.ran {
		if strings.HasPrefix(l, "az storage blob upload") {
			record = i
		}
	}
	if set < 0 || apps < set || restart < apps || wait < restart || record < wait {
		t.Errorf("want the value written, the apps applied, the revision restarted and waited for, then the record; got set %d, apps %d, restart %d, wait %d, record %d:\n%s",
			set, apps, restart, wait, record, strings.Join(c.ran, "\n"))
	}

	c.ran = nil
	mustCLI(t, "apply", "-f", file)
	if again := c.lines("az keyvault secret set", "az containerapp revision restart"); len(again) != 0 {
		t.Errorf("an apply with nothing new wrote or restarted:\n%s", strings.Join(again, "\n"))
	}
}

// A managed bucket on Azure, for a chart that speaks S3 only: Container
// Apps runs its S3 gateway as one more app of the stack, reached by name
// inside the environment and signed in to the account as the stack
// identity, keeps the gateway's access key in the stack's vault and gives
// the application the same key; nothing of it reaches a command line or
// the output, and a second diff changes nothing.
func TestContainerAppsRunsTheS3GatewayOfABucketOnAzure(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm, c.bucket = execTool, true
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+notesWithFiles(t)+"\n"+
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"gateway: the chart speaks S3 only, so Versity Gateway notes-files serves it over S3 to one access key, signed in to the account as the stack identity",
		"app notes-files: made from notes-files, reached by the other apps by its name, 1 replicas",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if applied := c.lines("tofu apply", "az keyvault secret set"); len(applied) != 0 {
		t.Errorf("diff changed something: %v", applied)
	}

	var progress strings.Builder
	oldProgress := stackProgress
	stackProgress = &progress
	t.Cleanup(func() { stackProgress = oldProgress })
	applied := mustCLI(t, "apply", "-f", file)
	key := c.vault[containerapps.SecretName("notes-files", caGatewayKey)]
	if len(key) < 20 {
		t.Fatalf("the gateway's key is not in the vault: %d characters", len(key))
	}
	if c.vault[containerapps.SecretName("notes", "S3_ACCESS_KEY_ID")] != "notes-files" || c.vault[containerapps.SecretName("notes", "S3_SECRET_ACCESS_KEY")] != key {
		t.Error("the application's Secret does not hold the gateway's access key")
	}
	flat := func(s string) string { return squashSpaces(strings.ReplaceAll(s, "\n", " ")) }
	gateway, web := flat(c.templates["notes-files"]), flat(c.templates["notes-web"])
	for _, want := range []string{
		`image = "versity/versitygw:v1.11.0@sha256:`,
		`args = ["--health", "/health", "azure"]`,
		`name = "ROOT_ACCESS_KEY" value = "notes-files"`,
		`name = "AZ_ACCOUNT_NAME" value = "notesfiles`,
		`name = "AZ_ENDPOINT" value = "https://notesfiles`,
		`name = "ROOT_SECRET_KEY" secretRef = "`,
		`name = "AZURE_CLIENT_ID" value = "client-1"`,
		`path = "/health"`,
	} {
		if !strings.Contains(gateway, want) {
			t.Errorf("the gateway's app lacks %s:\n%s", want, c.templates["notes-files"])
		}
	}
	if !strings.Contains(web, `name = "S3_ENDPOINT" value = "http://notes-files"`) {
		t.Errorf("the application is not given the gateway's address:\n%s", c.templates["notes-web"])
	}
	if strings.Contains(out+applied+progress.String()+strings.Join(c.ran, "\n"), key) {
		t.Error("the gateway's key is in the output or a command line")
	}
	if !strings.Contains(progress.String(), "Making the access key of the S3 gateway of files (app notes-files)") {
		t.Errorf("apply does not say it made the gateway's key:\n%s", progress.String())
	}

	// Again: the key is read back from the vault, so nothing changes.
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply still shows the stack:\n%s", out)
	}
	c.ran = nil
	mustCLI(t, "apply", "-f", file)
	if c.vault[containerapps.SecretName("notes-files", caGatewayKey)] != key {
		t.Error("a second apply made the gateway a new key")
	}
	for _, l := range c.lines("az keyvault secret set") {
		if strings.Contains(l, "--name "+containerapps.SecretName("notes-files", caGatewayKey)+" ") {
			t.Errorf("a second apply wrote the gateway's key again: %s", l)
		}
	}
}

// A chart that lists azure-blob reaches the bucket natively on Container
// Apps, which attaches the stack identity: diff says so, and no gateway
// app is made.
func TestContainerAppsReachesABucketNativelyWhenTheChartSpeaksAzureBlob(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm, c.bucket = execTool, true
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	dir := notesWithFiles(t)
	edit := func(name, old, new string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !strings.Contains(string(b), old) {
			t.Fatalf("%s has no %q (%v)", name, old, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	edit("stack.yaml", "files: {type: objectStorage}", "files: {type: objectStorage, api: [s3, azure-blob]}")
	edit("stack.yaml", "  storage.pathStyle: {need: files, field: pathStyle}\n",
		"  storage.pathStyle: {need: files, field: pathStyle}\n  storage.api: {need: files, field: api}\n  storage.accountUrl: {need: files, field: accountURL}\n  storage.container: {need: files, field: container}\n")
	edit("values.yaml", "storage:\n", "storage:\n  api: \"\"\n  accountUrl: \"\"\n  container: \"\"\n")
	edit("templates/web.yaml", "            - name: S3_ENDPOINT\n",
		"            - name: STORAGE_API\n              value: {{ .Values.storage.api | quote }}\n"+
			"            - name: AZURE_STORAGE_ACCOUNT_URL\n              value: {{ .Values.storage.accountUrl | quote }}\n"+
			"            - name: AZURE_STORAGE_CONTAINER\n              value: {{ .Values.storage.container | quote }}\n"+
			"            - name: S3_ENDPOINT\n")
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+dir+"\n"+
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")

	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "native Azure Blob") {
		t.Errorf("diff does not say the bucket is reached natively:\n%s", out)
	}
	if strings.Contains(out, "app notes-files") || strings.Contains(out, "Versity Gateway") {
		t.Errorf("diff makes a gateway for a chart that speaks Azure Blob:\n%s", out)
	}
}

// A chart object with the name a gateway runs as is refused rather than
// merged into one app.
func TestAGatewayNameTheChartUsesIsRefused(t *testing.T) {
	g := needs.Gateway{Name: "notes-files", Image: "versity/versitygw@sha256:" + strings.Repeat("a", 64), Port: 7070, HealthPath: "/health", SecretKeyEnv: "ROOT_SECRET_KEY"}
	form := &chart.Portable{Objects: []chart.PortableObject{{Kind: "Service", Name: "notes-files"}}}
	if err := withGateways(form, nil, map[string]needs.Gateway{"files": g}); err == nil || !strings.Contains(err.Error(), "the chart's Service notes-files takes the name notes-files") {
		t.Errorf("a Service of the gateway's name: %v", err)
	}
	form = &chart.Portable{}
	if err := withGateways(form, []chart.SecretUse{{Name: "notes-files"}}, map[string]needs.Gateway{"files": g}); err == nil || !strings.Contains(err.Error(), "Secret notes-files") {
		t.Errorf("a Secret of the gateway's name: %v", err)
	}
	if err := withGateways(form, nil, map[string]needs.Gateway{"files": g}); err != nil || len(form.Objects) != 2 || form.Objects[1].Address.Ports[0].Port != 80 {
		t.Errorf("the gateway's objects: %v %+v", err, form.Objects)
	}
}

// fakeDNS answers the records it holds.
type fakeDNS struct{ txt, cname, hosts map[string]string }

func (d fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	if v, ok := d.txt[name]; ok {
		return []string{v}, nil
	}
	return nil, errors.New("no such host")
}

func (d fakeDNS) LookupCNAME(_ context.Context, host string) (string, error) {
	if v, ok := d.cname[host]; ok {
		return v, nil
	}
	return "", errors.New("no such host")
}

func (d fakeDNS) LookupHost(_ context.Context, host string) ([]string, error) {
	if v, ok := d.hosts[host]; ok {
		return []string{v}, nil
	}
	return nil, errors.New("no such host")
}

// storage says how a container service keeps the chart's volume; on a
// cluster it would promise backups nobody takes, so it is refused.
func TestStorageIsRefusedOnACluster(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), evaluation+"    storage: {backupDays: 14}\n"))
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "storage is for a stack on a container service") {
		t.Errorf("storage on a cluster:\n%s", out)
	}
}

// The identity a pull request takes reads everything of a stack but its
// secrets: Key Vault refuses it the list and every value. diff goes on
// without them and names the stack after its list of changes, on the path
// the CI job runs too; apply refuses before anything changes.
func TestContainerAppsDiffGoesOnWithoutTheSecrets(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	chartDir := notesChart(t)
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+chartDir+"\n"+
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") || strings.Contains(out, "were not compared") {
		t.Fatalf("a diff after apply, as the identity that applied:\n%s", out)
	}

	// Only a secret differs: the stack is not a change, and diff says it
	// did not look.
	c.denyVault = true
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:rotated-secret@db.acme.internal:3306/notes")
	for _, args := range [][]string{{"diff", "-f", file}, {"diff", "-f", file, "--stack", "notes", "--no-state-lock"}} {
		out := mustCLI(t, args...)
		if strings.Contains(out, "stack/notes") || !strings.HasSuffix(out, secretsLine) {
			t.Errorf("%v, with only a secret changed:\n%s", args[2:], out)
		}
	}

	// With something else to change the stack is listed for that alone,
	// and apply refuses before anything changes.
	setChartVersion(t, chartDir, "1.5.0")
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, "1.5.0") || strings.Contains(out, "changed where they come from") || !strings.HasSuffix(out, secretsLine) {
		t.Errorf("the update's diff:\n%s", out)
	}
	for _, leak := range []string{"hunter2-secret", "rotated-secret"} {
		if strings.Contains(out, leak) {
			t.Errorf("the diff holds %q", leak)
		}
	}
	c.ran = nil
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "may not read the secrets of stack notes on Azure Container Apps, and only differently diff goes on without them") {
		t.Errorf("apply without the secrets: %v\n%s", err, out)
	}
	if changed := c.lines("tofu apply", "az keyvault secret set", "az containerapp job start", "az rest", "az storage blob upload"); len(changed) != 0 {
		t.Errorf("apply without the secrets changed something: %v", changed)
	}

	// As an identity that may read them, diff compares them again.
	c.denyVault = false
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "changed where they come from") || strings.Contains(out, "were not compared") {
		t.Errorf("the diff as an identity that reads the secrets:\n%s", out)
	}
}

// As on ECS: how long the file share's backups are kept is no chart value,
// and the record keeps the days applied so that diff shows a change.
func TestContainerAppsDiffSeesTheBackupDaysChange(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	chartDir := notesWithAVolume(t)
	with := func(storage string) string {
		return setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
			"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+chartDir+"\n    parts: [disk]\n"+storage+
			"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")
	}
	file := with("")
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Fatalf("a diff after apply:\n%s", out)
	}
	for _, days := range []struct{ days, line string }{
		{"30", "storage.backupDays: 7 → 30"},
		{"0", "storage.backupDays: 30 → 0 (no backups)"},
	} {
		changed := with("    storage: {backupDays: " + days.days + "}\n")
		if out := mustCLI(t, "diff", "-f", changed); !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, days.line) {
			t.Errorf("backupDays %s, the diff lacks %q:\n%s", days.days, days.line, out)
		}
		mustCLI(t, "apply", "-f", changed)
		if out := mustCLI(t, "diff", "-f", changed); strings.Contains(out, "stack/notes") {
			t.Errorf("backupDays %s, a diff after apply:\n%s", days.days, out)
		}
	}
}

// As on ECS: the stack's vault keeps the registry's password, and a
// rotated token is a change diff shows.
func TestContainerAppsDiffSeesARotatedRegistryToken(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+notesChart(t)+"\n    registry: {host: registry.example.com, username: env:REGISTRY_USER, password: env:REGISTRY_TOKEN}\n"+
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")

	t.Setenv("REGISTRY_USER", "acme-bot")
	t.Setenv("REGISTRY_TOKEN", "token-one")
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, registryWritten) {
		t.Errorf("the first diff lacks %q:\n%s", registryWritten, out)
	}
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Fatalf("a diff after apply:\n%s", out)
	}

	t.Setenv("REGISTRY_TOKEN", "token-two")
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, registryChanged) || strings.Contains(out, "token-") {
		t.Errorf("the diff after the token was rotated:\n%s", out)
	}
	// An identity that may not read it says so, and the stack is no change.
	c.denyVault = true
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") || !strings.HasSuffix(out, secretsLine) {
		t.Errorf("the diff without the right to read the sign-in:\n%s", out)
	}
	c.denyVault = false
	mustCLI(t, "apply", "-f", file)
	if kept := c.vault[containerapps.RegistrySecret]; !strings.Contains(kept, "token-two") {
		t.Errorf("apply did not write the new token: %d bytes kept", len(kept))
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("a diff after the new token was applied:\n%s", out)
	}
}
