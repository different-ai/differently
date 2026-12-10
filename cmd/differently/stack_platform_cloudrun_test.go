package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/tfrun"
)

// fakeGoogle is a Google Cloud project kept in memory: what gcloud and
// OpenTofu answer for a stack on Cloud Run. Nothing reaches a cloud.
type fakeGoogle struct {
	t  *testing.T
	mu sync.Mutex
	// ran is every gcloud and tofu command, in order.
	ran []string
	// steps are what changed the project, in order: "apply secrets",
	// "secret ID", "record", "apply resources", "migration NAME", "apply
	// services", "traffic NAME REV", "remove".
	steps []string
	// secrets are each secret's versions, by ID.
	secrets map[string][]string
	// modes are the modes of the files values were read from.
	modes  []os.FileMode
	record string
	bucket bool
	// applied is the last main.tf applied in full.
	applied string
	// state is what else the stack's state holds, by address: a plan
	// destroys each one its configuration neither makes nor leaves (a
	// removed block), and destroyed is what an apply took away of them.
	state, destroyed []string
	// keepsNothing makes the tool destroy even what a removed block leaves.
	keepsNothing bool
	// keys are the IDs of the keys' secrets in the state: an apply of
	// them destroys each one the configuration no longer has, and every
	// version of it.
	keys []string
	// denySecrets makes Secret Manager refuse every secret's value, as it
	// does an identity that may read everything else.
	denySecrets bool
	services    map[string]*fakeRunService
	jobs        map[string]string // job → version
	revisions   []fakeRevision
	// failMigration makes the next migration fail; notReady makes every
	// service report it is not ready.
	failMigration, notReady bool
	// apiOff makes Cloud Run answer that its API is off in the project.
	apiOff bool
	// needsBucket, identity and needsPlanned are the stack's needs: their
	// state bucket, whether apply made the stack identity, and the last
	// configuration planned.
	needsBucket, identity bool
	needsPlanned          string
	// targetOutputs are the target's state outputs: its network, as cloud
	// apply records it.
	targetOutputs string
	// hmacKeys are the stack identity's active HMAC access IDs, and
	// hmacMade how many apply made.
	hmacKeys []string
	hmacMade int
	lastRun  string // "succeeded" or "failed"
	now      time.Time
}

type fakeRunService struct{ serving, latest string }

type fakeRevision struct {
	name, service, version string
	created                time.Time
}

const cloudRunTestNetwork = "projects/acme-prod/global/networks/differently"

// cloudRunTestOutputs are a Google Cloud target's outputs without a
// cluster: its network.
const cloudRunTestOutputs = `{"network":{"value":{"network":"projects/acme-prod/global/networks/differently","subnetwork":"projects/acme-prod/regions/us-central1/subnetworks/differently","region":"us-central1"}}}`

func newFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()
	g := &fakeGoogle{t: t, secrets: map[string][]string{}, services: map[string]*fakeRunService{}, jobs: map[string]string{},
		now: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	oldRun, oldExec, oldTF, oldNet, oldProgress, oldTools := toolRun, runInstallCommand, infraTerraformRunner, cloudRunNetwork, stackProgress, toolRunner
	t.Cleanup(func() {
		toolRun, runInstallCommand, infraTerraformRunner, cloudRunNetwork, stackProgress, toolRunner = oldRun, oldExec, oldTF, oldNet, oldProgress, oldTools
	})
	toolRunner = fakeGoogleNeeds{g}
	toolRun = func(_ context.Context, name string, args ...string) (string, error) { return g.read(name, args) }
	runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		out, err := g.change(name, args)
		return []byte(out), err
	}
	infraTerraformRunner = fakeTofu{g}
	cloudRunNetwork = func(context.Context, *stackWork) (string, string, error) {
		return cloudRunTestNetwork, "projects/acme-prod/regions/us-central1/subnetworks/differently", nil
	}
	return g
}

func argValue(args []string, prefix string) string {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, prefix); ok {
			return v
		}
	}
	return ""
}

func (g *fakeGoogle) read(name string, args []string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	command := name + " " + strings.Join(args, " ")
	g.ran = append(g.ran, command)
	if name != "gcloud" {
		return "", fmt.Errorf("unexpected %s", command)
	}
	switch {
	case strings.HasPrefix(command, "gcloud projects describe acme-prod"):
		return "123456789012\n", nil
	case command == "gcloud config get-value account":
		return "deploy@acme-prod.iam.gserviceaccount.com\n", nil
	case strings.HasPrefix(command, "gcloud container clusters describe "):
		return "", errors.New("ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/acme-prod/locations/us-central1/clusters/differently.")
	case strings.HasPrefix(command, "gcloud storage cat "):
		if g.record == "" {
			return "", errors.New("ERROR: (gcloud.storage.cat) The following URLs matched no objects or files: No URLs matched")
		}
		return g.record, nil
	case strings.HasPrefix(command, "gcloud secrets versions access latest"):
		if g.denySecrets {
			return "", errors.New("ERROR: (gcloud.secrets.versions.access) PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied for resource 'projects/acme-prod/secrets/" + argValue(args, "--secret=") + "/versions/latest' (or it may not exist). This command is authenticated as dfy-ci-1a2b3c4d-diff@acme-prod.iam.gserviceaccount.com")
		}
		v := g.secrets[argValue(args, "--secret=")]
		if len(v) == 0 {
			return "", errors.New("ERROR: (gcloud.secrets.versions.access) NOT_FOUND: Secret Version [latest] not found.")
		}
		return v[len(v)-1], nil
	case strings.HasPrefix(command, "gcloud secrets versions describe latest"):
		id := argValue(args, "--secret=")
		return fmt.Sprintf("projects/123456789012/secrets/%s/versions/%d\n", id, len(g.secrets[id])), nil
	case strings.HasPrefix(command, "gcloud run services list") && g.apiOff:
		return "", errors.New("ERROR: (gcloud.run.services.list) PERMISSION_DENIED: Cloud Run Admin API has not been used in project 123456789012 before or it is disabled. This command is authenticated as deploy@acme-prod.iam.gserviceaccount.com. [SERVICE_DISABLED]")
	case strings.HasPrefix(command, "gcloud run services list"):
		return g.listServices(), nil
	case strings.HasPrefix(command, "gcloud run revisions list"):
		return g.listRevisions(), nil
	case strings.HasPrefix(command, "gcloud run jobs list"):
		var out []map[string]any
		for _, name := range sortedKeysOf(g.jobs) {
			out = append(out, map[string]any{"metadata": map[string]any{"name": name, "labels": g.labels()},
				"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]string{"differently.dev/version": g.jobs[name]}}}}})
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	case strings.HasPrefix(command, "gcloud run jobs executions list"):
		if g.lastRun == "succeeded" {
			return `[{"status":{"succeededCount":1,"conditions":[{"type":"Completed","status":"True"}]}}]`, nil
		}
		return `[{"status":{"failedCount":1,"conditions":[{"type":"Completed","status":"False","message":"Task migrate-0 failed with exit code 1"}]}}]`, nil
	}
	return "", fmt.Errorf("unexpected %s", command)
}

func (g *fakeGoogle) labels() map[string]string {
	return map[string]string{"differently-stack": "notes", "differently-installation": "acme", "managed-by": "differently"}
}

func (g *fakeGoogle) listServices() string {
	var out []map[string]any
	for _, name := range sortedKeysOf(g.services) {
		s := g.services[name]
		ready := "True"
		if g.notReady {
			ready = "False"
		}
		out = append(out, map[string]any{
			"metadata": map[string]any{"name": name, "labels": g.labels()},
			"status": map[string]any{"conditions": []map[string]string{{"type": "Ready", "status": ready}},
				"latestReadyRevisionName": s.latest, "latestCreatedRevisionName": s.latest,
				"traffic": []map[string]any{{"revisionName": s.serving, "percent": 100}}},
		})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func (g *fakeGoogle) listRevisions() string {
	var out []map[string]any
	for _, r := range g.revisions {
		labels := g.labels()
		labels["serving.knative.dev/service"] = r.service
		out = append(out, map[string]any{
			"metadata": map[string]any{"name": r.name, "labels": labels, "creationTimestamp": r.created.Format(time.RFC3339),
				"annotations": map[string]string{"differently.dev/version": r.version}},
			"status": map[string]any{"conditions": []map[string]string{{"type": "Ready", "status": "True"}}},
		})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// readPrivate reads a file a value was handed over in, and its mode.
func (g *fakeGoogle) readPrivate(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		g.t.Errorf("the file %s is not there: %v", path, err)
		return ""
	}
	g.modes = append(g.modes, info.Mode().Perm())
	b, _ := os.ReadFile(path)
	return string(b)
}

func (g *fakeGoogle) change(name string, args []string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	command := name + " " + strings.Join(args, " ")
	g.ran = append(g.ran, command)
	switch {
	case strings.HasPrefix(command, "gcloud services enable "):
		return "", nil
	case strings.HasPrefix(command, "gcloud secrets versions add "):
		id := args[3]
		g.secrets[id] = append(g.secrets[id], g.readPrivate(argValue(args, "--data-file=")))
		g.steps = append(g.steps, "secret "+id)
		return fmt.Sprintf("Created version [%d] of the secret [%s].\nprojects/123456789012/secrets/%s/versions/%d\n", len(g.secrets[id]), id, id, len(g.secrets[id])), nil
	case strings.HasPrefix(command, "gcloud storage cp "):
		g.record = g.readPrivate(args[2])
		g.steps = append(g.steps, "record")
		return "", nil
	case strings.HasPrefix(command, "gcloud run jobs execute "):
		g.steps = append(g.steps, "migration "+args[3])
		if g.failMigration {
			g.failMigration, g.lastRun = false, "failed"
			return "", errors.New("ERROR: (gcloud.run.jobs.execute) The execution failed.")
		}
		g.lastRun = "succeeded"
		return "", nil
	case strings.HasPrefix(command, "gcloud run services update-traffic "):
		to, _, _ := strings.Cut(argValue(args, "--to-revisions="), "=")
		g.services[args[3]].serving = to
		g.steps = append(g.steps, "traffic "+args[3]+" "+to)
		return "", nil
	}
	return "", fmt.Errorf("unexpected %s", command)
}

// fakeGoogleNeeds answers what the stack's needs run: on Cloud Run they
// make the stack identity, a service account, even with no managed need.
type fakeGoogleNeeds struct{ g *fakeGoogle }

var tfAccountRE = regexp.MustCompile(`account_id\s*=\s*"(dfy-app-[0-9a-f]{12})"`)

func (f fakeGoogleNeeds) LookPath(name string) (string, error) {
	if name == "terraform" {
		return "", errors.New("not installed")
	}
	return "/fake/" + name, nil
}

func (f fakeGoogleNeeds) Run(_ context.Context, cmd needs.Command) ([]byte, []byte, error) {
	g := f.g
	g.mu.Lock()
	defer g.mu.Unlock()
	line := filepath.Base(cmd.Name) + " " + strings.Join(cmd.Args, " ")
	g.ran = append(g.ran, line)
	has := func(words string) bool { return strings.Contains(line, words) }
	switch {
	case has("tofu version"):
		return []byte(`{"terraform_version":"1.13.11"}`), nil, nil
	case has("storage buckets describe"):
		if !g.needsBucket {
			return notFound("bucket")
		}
		return nil, nil, nil
	case has("storage buckets create"), has("storage buckets update"):
		g.needsBucket = true
		return nil, nil, nil
	case has("storage objects describe"):
		if !g.identity {
			return notFound("gs object")
		}
		return []byte("default.tfstate\n"), nil, nil
	case has("auth print-access-token"):
		return []byte("ya29.fake\n"), nil, nil
	case has("services enable"), has("tofu init"):
		return nil, nil, nil
	case has("tofu plan"):
		b, err := os.ReadFile(filepath.Join(cmd.Dir, "main.tf"))
		if err != nil {
			return nil, []byte(err.Error()), err
		}
		g.needsPlanned = string(b)
		return nil, nil, os.WriteFile(strings.TrimPrefix(argWith(cmd.Args, "-out="), "-out="), []byte("plan"), 0o600)
	case has("tofu show -json"):
		if g.identity {
			return []byte(`{"resource_changes":[]}`), nil, nil
		}
		bucket := ""
		if strings.Contains(g.needsPlanned, `resource "google_storage_bucket"`) {
			bucket = `{"address":"google_storage_bucket.files","mode":"managed","type":"google_storage_bucket","name":"files","change":{"actions":["create"],"after":{"name":"acme-prod-notes-files"}}},`
		}
		return []byte(`{"resource_changes":[` + bucket + `{"address":"google_service_account.differently_application","mode":"managed","type":"google_service_account","name":"differently_application","change":{"actions":["create"],"after":{"account_id":"dfy-app"}}}]}`), nil, nil
	case has("storage hmac list"):
		var listed []string
		for _, id := range g.hmacKeys {
			listed = append(listed, `{"accessId":"`+id+`","state":"ACTIVE"}`)
		}
		return []byte("[" + strings.Join(listed, ",") + "]"), nil, nil
	case has("storage hmac create"):
		g.hmacMade++
		id := fmt.Sprintf("GOOG1EMADE%08d", g.hmacMade)
		g.hmacKeys = append(g.hmacKeys, id)
		g.steps = append(g.steps, "make key "+id)
		return []byte(`{"metadata":{"accessId":"` + id + `","state":"ACTIVE"},"secret":"bGoaMade` + fmt.Sprint(g.hmacMade) + `"}`), nil, nil
	case has("storage hmac update"):
		return nil, nil, nil
	case has("storage hmac delete"):
		id := cmd.Args[slices.Index(cmd.Args, "delete")+1]
		g.hmacKeys = slices.DeleteFunc(g.hmacKeys, func(k string) bool { return k == id })
		g.steps = append(g.steps, "retire key "+id)
		return nil, nil, nil
	case has("tofu apply"):
		if !g.needsBucket {
			return nil, []byte("no state bucket"), errors.New("exit status 1")
		}
		g.identity = true
		g.steps = append(g.steps, "apply needs")
		return nil, nil, nil
	case has("tofu output -json"):
		m := tfAccountRE.FindStringSubmatch(g.needsPlanned)
		if !g.identity || m == nil {
			return []byte(`{}`), nil, nil
		}
		email := m[1] + "@acme-prod.iam.gserviceaccount.com"
		files := ""
		if strings.Contains(g.needsPlanned, `resource "google_storage_bucket"`) {
			files = `,"files":{"value":{"bucket":"acme-prod-notes-files","region":"us-central1","endpoint":"https://storage.googleapis.com","user":"` + email + `"}}`
		}
		return []byte(`{"differently_tool":{"value":"tofu"},"stack_identity":{"value":{"email":"` + email + `"}}` + files + `}`), nil, nil
	}
	return nil, []byte("the fake needs do not run " + line), errors.New("exit status 1")
}

// fakeTofu answers OpenTofu, and the gcloud calls internal/tfrun makes for
// the state bucket and the access token. A plan file holds the targets and
// the configuration it was made from; applying it changes the fake project
// the way the configuration says.
type fakeTofu struct{ g *fakeGoogle }

func (f fakeTofu) LookPath(name string) (string, error) {
	if name == "tofu" || name == "gcloud" {
		return "/fake/" + name, nil
	}
	return "", errors.New("not installed")
}

type fakePlanFile struct {
	Targets []string `json:"targets"`
	Main    string   `json:"main"`
	Changes []string `json:"changes"`
	// Keys are the keys' secrets the plan leaves, and Gone those it
	// destroys; Keys is nil when the plan does not touch them.
	Keys, Gone []string
}

var tfKeyTargetRE = regexp.MustCompile(`^google_secret_manager_secret\.key\["([^"]+)"\]$`)

var tfKeysRE = regexp.MustCompile(`resource "google_secret_manager_secret" "key" \{\n\s+for_each\s+= toset\(\[([^\]]*)\]\)`)

// keysPlanned are the keys' secrets a configuration has, and whether it
// has the resource at all.
func keysPlanned(main string) ([]string, bool) {
	m := tfKeysRE.FindStringSubmatch(main)
	if m == nil {
		return nil, false
	}
	var keys []string
	for _, k := range strings.Split(m[1], ",") {
		if k = strings.Trim(strings.TrimSpace(k), `"`); k != "" {
			keys = append(keys, k)
		}
	}
	return keys, true
}

var (
	tfServiceRE = regexp.MustCompile(`resource "google_cloud_run_v2_service" "(\w+)" \{\n\s+name\s+= "([^"]+)"`)
	tfJobRE     = regexp.MustCompile(`resource "google_cloud_run_v2_job" "(\w+)" \{\n\s+name\s+= "([^"]+)"`)
	tfVersionRE = regexp.MustCompile(`"differently.dev/version" = "([^"]+)"`)
)

func (f fakeTofu) Run(_ context.Context, cmd tfrun.Command) ([]byte, []byte, error) {
	g := f.g
	g.mu.Lock()
	defer g.mu.Unlock()
	name := filepath.Base(cmd.Name)
	g.ran = append(g.ran, name+" "+strings.Join(cmd.Args, " "))
	if name == "gcloud" {
		switch {
		case slices.Contains(cmd.Args, "describe"):
			if !g.bucket {
				return nil, []byte("ERROR: (gcloud.storage.buckets.describe) gs://x not found: 404."), errors.New("exit 1")
			}
		case slices.Contains(cmd.Args, "create"):
			g.bucket = true
		case slices.Contains(cmd.Args, "print-access-token"):
			return []byte("ya29.fake"), nil, nil
		}
		return nil, nil, nil
	}
	switch cmd.Args[0] {
	case "version":
		return []byte(`{"terraform_version":"1.13.11"}`), nil, nil
	case "init":
		return nil, nil, nil
	case "output":
		if strings.Contains(cmd.Dir, "differently-target-outputs-") {
			if g.targetOutputs == "" {
				return []byte(`{}`), nil, nil
			}
			return []byte(g.targetOutputs), nil, nil
		}
		if g.applied == "" {
			return []byte(`{}`), nil, nil
		}
		return []byte(`{"differently_tool":{"value":"tofu"},"address":{"value":"203.0.113.7"}}`), nil, nil
	case "plan":
		main, _ := os.ReadFile(filepath.Join(cmd.Dir, tfrun.MainFile))
		p := fakePlanFile{Main: string(main)}
		for _, a := range cmd.Args {
			if t, ok := strings.CutPrefix(a, "-target="); ok {
				p.Targets = append(p.Targets, t)
			}
		}
		// Every service and job the configuration has that the project
		// does not, or that runs another version, and every one the
		// project has that it does not.
		version := ""
		if m := tfVersionRE.FindStringSubmatch(p.Main); m != nil {
			version = m[1]
		}
		want := map[string]bool{}
		for _, m := range tfServiceRE.FindAllStringSubmatch(p.Main, -1) {
			want[m[2]] = true
			if s := g.services[m[2]]; s == nil || g.revisionVersion(s.latest) != version {
				p.Changes = append(p.Changes, "google_cloud_run_v2_service."+m[1])
			}
		}
		for _, m := range tfJobRE.FindAllStringSubmatch(p.Main, -1) {
			want[m[2]] = true
			if g.jobs[m[2]] != version {
				p.Changes = append(p.Changes, "google_cloud_run_v2_job."+m[1])
			}
		}
		for _, s := range append(sortedKeysOf(g.services), sortedKeysOf(g.jobs)...) {
			if !want[s] {
				p.Changes = append(p.Changes, "google_cloud_run_v2_service."+s+".destroy")
			}
		}
		for _, address := range g.state {
			kind, name, _ := strings.Cut(address, ".")
			if !strings.Contains(p.Main, fmt.Sprintf("resource %q %q", kind, name)) && (g.keepsNothing || !strings.Contains(p.Main, "from = "+address+"\n")) {
				p.Changes = append(p.Changes, address+".destroy")
			}
		}
		// The keys' secrets, when the plan reaches them: all of them, or
		// the instances it targets, of which it destroys those the
		// configuration does not have.
		var instances []string
		for _, t := range p.Targets {
			if m := tfKeyTargetRE.FindStringSubmatch(t); m != nil {
				instances = append(instances, m[1])
			}
		}
		keys, ok := keysPlanned(p.Main)
		whole := ok && (len(p.Targets) == 0 || slices.Contains(p.Targets, "google_secret_manager_secret.key"))
		if whole || len(instances) > 0 {
			p.Keys = append([]string{}, keys...)
			if !whole {
				p.Keys = slices.Clone(g.keys)
			}
			for _, k := range g.keys {
				if !slices.Contains(keys, k) && (whole || slices.Contains(instances, k)) {
					p.Gone = append(p.Gone, k)
					p.Keys = slices.DeleteFunc(p.Keys, func(x string) bool { return x == k })
					p.Changes = append(p.Changes, fmt.Sprintf("google_secret_manager_secret.key[%q].destroy", k))
				}
			}
		}
		if p.Main != g.applied && len(p.Changes) == 0 {
			p.Changes = append(p.Changes, "google_secret_manager_secret.key")
		}
		b, _ := json.Marshal(p)
		out := argValue(cmd.Args, "-out=")
		return nil, nil, os.WriteFile(out, b, 0o600)
	case "show":
		b, _ := os.ReadFile(cmd.Args[len(cmd.Args)-1])
		var p fakePlanFile
		_ = json.Unmarshal(b, &p)
		var changes []string
		for _, c := range p.Changes {
			address, action := c, "create"
			if a, ok := strings.CutSuffix(c, ".destroy"); ok {
				address, action = a, "delete"
			}
			kind, name, _ := strings.Cut(address, ".")
			changes = append(changes, fmt.Sprintf(`{"address":%q,"mode":"managed","type":%q,"name":%q,"change":{"actions":[%q]}}`, address, kind, name, action))
		}
		return []byte(`{"resource_changes":[` + strings.Join(changes, ",") + `]}`), nil, nil
	case "apply":
		b, _ := os.ReadFile(cmd.Args[len(cmd.Args)-1])
		var p fakePlanFile
		_ = json.Unmarshal(b, &p)
		g.apply(p)
		return nil, nil, nil
	}
	return nil, []byte("unexpected " + strings.Join(cmd.Args, " ")), errors.New("exit 2")
}

func (g *fakeGoogle) revisionVersion(name string) string {
	for _, r := range g.revisions {
		if r.name == name {
			return r.version
		}
	}
	return ""
}

// apply changes the project as the plan's configuration says: with
// targets, only the jobs; in full, the services too; an empty
// configuration takes both away.
func (g *fakeGoogle) apply(p fakePlanFile) {
	version := ""
	if m := tfVersionRE.FindStringSubmatch(p.Main); m != nil {
		version = m[1]
	}
	what := "apply services"
	switch {
	case !strings.Contains(p.Main, "google_cloud_run_v2"):
		what = "remove"
		g.services, g.jobs = map[string]*fakeRunService{}, map[string]string{}
		for _, c := range p.Changes {
			if address, ok := strings.CutSuffix(c, ".destroy"); ok && slices.Contains(g.state, address) {
				g.destroyed = append(g.destroyed, address)
			}
		}
		g.state = nil
	case len(p.Targets) > 0 && !slices.ContainsFunc(p.Targets, func(t string) bool { return strings.HasPrefix(t, "google_cloud_run_v2_job.") }):
		what = "apply secrets"
	case len(p.Targets) > 0:
		what = "apply resources"
		for _, t := range p.Targets {
			if strings.HasPrefix(t, "google_cloud_run_v2_service.") {
				g.t.Errorf("a targeted apply changes the service %s", t)
			}
		}
	}
	if what == "apply resources" || what == "apply services" {
		for _, m := range tfJobRE.FindAllStringSubmatch(p.Main, -1) {
			g.jobs[m[2]] = version
		}
	}
	defer func() {
		if p.Keys == nil {
			return
		}
		g.keys = p.Keys
		for _, k := range p.Gone {
			delete(g.secrets, k)
			g.steps = append(g.steps, "destroy secret "+k)
		}
	}()
	if what == "apply services" {
		g.applied = p.Main
		for _, m := range tfServiceRE.FindAllStringSubmatch(p.Main, -1) {
			s := g.services[m[2]]
			if s == nil {
				s = &fakeRunService{}
				g.services[m[2]] = s
			}
			if g.revisionVersion(s.latest) == version {
				continue
			}
			g.now = g.now.Add(time.Minute)
			rev := fmt.Sprintf("%s-%05d", m[2], len(g.revisions)+1)
			g.revisions = append(g.revisions, fakeRevision{name: rev, service: m[2], version: version, created: g.now})
			s.serving, s.latest = rev, rev
		}
	}
	g.steps = append(g.steps, what)
}

func cloudRunFile(chartDir string) string {
	return "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: gcp, account: acme-prod, location: us-central1}\n" +
		"stacks:\n  notes:\n    target: prod\n    runsOn: cloud-run\n    release: " + chartDir + "\n" +
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"
}

// setChartVersion gives the copied chart another version.
func setChartVersion(t *testing.T, dir, version string) {
	t.Helper()
	path := filepath.Join(dir, "Chart.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := regexp.MustCompile(`(?m)^version: .*$`).ReplaceAll(b, []byte("version: "+version))
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (g *fakeGoogle) stepsSoFar() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := strings.Join(g.steps, "; ")
	g.steps = nil
	return out
}

// The rollout on Cloud Run: the secrets, their values from files only the
// user can read, the rest with the services as they are, the migration,
// then the services. No value reaches an argument, the configuration or
// the output.
func TestCloudRunRollsOutInOrder(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	chartDir := notesChart(t)
	file := setup(t, cloudRunFile(chartDir))

	out := mustCLI(t, "diff", "-f", file)
	// The stack has no managed need, and its needs still make the stack
	// identity it runs as.
	for _, want := range []string{"runs on: cloud-run (runsOn)", "cloud run: create google_cloud_run_v2_service.notes_web", "addresses: notes.acme.com",
		"needs.shared: + google_service_account", "stack identity dfy-app-", "before you apply: whoever deploys the stack needs iam.serviceAccounts.actAs"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if g.identity {
		t.Fatal("diff made the stack identity")
	}
	g.stepsSoFar()

	var progress strings.Builder
	stackProgress = &progress
	out = mustCLI(t, "apply", "-f", file) + progress.String()
	steps := g.stepsSoFar()
	want := regexp.MustCompile(`^apply needs; apply secrets; (secret notes-[^;]+; )+record; apply resources; migration notes-migrate; apply services; record$`)
	if !want.MatchString(steps) {
		t.Fatalf("rollout steps:\n%s", steps)
	}
	// Every service and job runs as the identity the needs made.
	account := tfAccountRE.FindStringSubmatch(g.needsPlanned)
	if account == nil {
		t.Fatalf("the needs planned no stack identity:\n%s", g.needsPlanned)
	}
	email := account[1] + "@acme-prod.iam.gserviceaccount.com"
	accounts := regexp.MustCompile(`service_account\s+= "([^"]+)"`).FindAllStringSubmatch(g.applied, -1)
	if len(accounts) == 0 {
		t.Errorf("no service or job names the account it runs as:\n%s", g.applied)
	}
	for _, a := range accounts {
		if a[1] != email {
			t.Errorf("a service or job runs as %s, not the stack identity %s", a[1], email)
		}
	}
	if !strings.Contains(out, "notes.acme.com A 203.0.113.7") {
		t.Errorf("apply does not print the DNS record:\n%s", out)
	}
	for _, m := range g.modes {
		if m != 0o600 {
			t.Errorf("a value was handed over in a file of mode %o", m)
		}
	}
	// Every image runs by the digest resolved when the stack was read.
	for _, line := range strings.Split(g.applied, "\n") {
		if strings.Contains(line, "image ") && strings.Contains(line, "=") && !strings.Contains(line, "@sha256:") {
			t.Errorf("an image is deployed by its tag: %s", strings.TrimSpace(line))
		}
	}
	if !strings.Contains(g.applied, "@sha256:") {
		t.Error("the applied recipe deploys no image by digest")
	}
	if v := g.secrets["notes-notes-DATABASE_URL"]; len(v) != 1 || !strings.Contains(v[0], "hunter2-secret") {
		t.Errorf("the database URL's secret holds %q", v)
	}
	everything := strings.Join(g.ran, "\n") + out + g.record
	_ = filepath.Walk(filepath.Dir(file), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && filepath.Base(path) == tfrun.MainFile {
			b, _ := os.ReadFile(path)
			everything += string(b)
		}
		return nil
	})
	for _, secret := range []string{"hunter2-secret", g.secrets["notes-notes-SESSION_SECRET"][0]} {
		if strings.Contains(everything, secret) {
			t.Errorf("a secret's value reached a command, a file of the configuration, the record or the output")
		}
	}
	if rel, err := (cloudRunPlatform{}).Installed(context.Background(), cloudRunPlaceForTest(), ""); err != nil || rel == nil || rel.version != "1.4.2" || rel.status != "deployed" {
		t.Fatalf("installed %+v %v", rel, err)
	}

	// Applying again changes nothing.
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply still shows the stack:\n%s", out)
	}
	g.stepsSoFar()

	// An update whose migration fails leaves the old revision serving and
	// says so; the services were never applied.
	setChartVersion(t, chartDir, "1.5.0")
	g.failMigration = true
	out, errOut, err := runCLI(t, "", "apply", "-f", file)
	out += errOut
	if err == nil {
		t.Fatalf("apply after a failed migration succeeded:\n%s", out)
	}
	out += err.Error()
	if steps := g.stepsSoFar(); !strings.HasSuffix(steps, "apply resources; migration notes-migrate") || strings.Contains(steps, "apply services") {
		t.Errorf("steps after a failed migration: %s", steps)
	}
	out += progress.String()
	if !strings.Contains(out, "The services were not changed: 1.4.2 still serves") || !strings.Contains(out, "gcloud run jobs executions list --job=notes-migrate") {
		t.Errorf("the failure does not say the old version serves and where the log is:\n%s", out)
	}
	if rel, _ := (cloudRunPlatform{}).Installed(context.Background(), cloudRunPlaceForTest(), ""); rel.version != "1.4.2" {
		t.Errorf("after a failed migration %s serves", rel.version)
	}

	// The next apply runs it again and moves the services.
	mustCLI(t, "apply", "-f", file)
	if steps := g.stepsSoFar(); !strings.HasSuffix(steps, "migration notes-migrate; apply services; record") {
		t.Errorf("steps of the update: %s", steps)
	}
	if rel, _ := (cloudRunPlatform{}).Installed(context.Background(), cloudRunPlaceForTest(), ""); rel.version != "1.5.0" {
		t.Errorf("after the update %s serves", rel.version)
	}
}

// A note of the translation explains a change and is never one: a chart
// whose autoscaler Cloud Run follows in its own way says so with the first
// diff, and once the stack is applied its diff is empty.
func TestCloudRunNotesAreNoChange(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	chartDir := notesChart(t)
	autoscaler := `apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: {{ include "notes.name" . }}-web
spec:
  scaleTargetRef: {apiVersion: apps/v1, kind: Deployment, name: {{ include "notes.name" . }}-web}
  minReplicas: 1
  maxReplicas: 3
  metrics:
    - type: Resource
      resource: {name: cpu, target: {type: Utilization, averageUtilization: 80}}
`
	if err := os.WriteFile(filepath.Join(chartDir, "templates", "autoscaler.yaml"), []byte(autoscaler), 0o644); err != nil {
		t.Fatal(err)
	}
	file := setup(t, cloudRunFile(chartDir))

	note := "note: Deployment notes-web: its autoscaler keeps CPU near 80%"
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, note) {
		t.Fatalf("the first diff lacks %q:\n%s", note, out)
	}
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") || strings.Contains(out, "note: ") {
		t.Errorf("a note alone made a diff after apply:\n%s", out)
	}
}

func cloudRunPlaceForTest() stackPlace {
	return stackPlace{Platform: platform.CloudRun, Stack: "notes", Target: "prod",
		Cloud: &cloudPlace{Installation: "acme", Target: tfrun.Target{Name: "prod", Cloud: "gcp", Account: "acme-prod", Location: "us-central1"},
			Number: "123456789012", Region: "us-central1", Zone: "us-central1-b"}}
}

// Health is the services' Ready conditions; rollback sends each service
// back to the revision it served before; remove destroys what the stack
// made and leaves its secrets.
func TestCloudRunHealthRollbackAndRemove(t *testing.T) {
	g := newFakeGoogle(t)
	ctx := context.Background()
	at := cloudRunPlaceForTest()
	g.bucket = true
	g.jobs["notes-migrate"] = "2.0.0"
	g.secrets["notes-notes-ENCRYPTION_KEY"] = []string{"kept"}
	for i, v := range []string{"1.0.0", "2.0.0"} {
		for _, s := range []string{"notes-web", "notes-runner"} {
			rev := fmt.Sprintf("%s-%05d", s, i+1)
			g.revisions = append(g.revisions, fakeRevision{name: rev, service: s, version: v, created: g.now.Add(time.Duration(i) * time.Hour)})
			g.services[s] = &fakeRunService{serving: rev, latest: rev}
		}
	}
	g.applied = "resource \"google_cloud_run_v2_service\""

	h, err := cloudRunPlatform{}.Health(ctx, at)
	if err != nil || len(h.Services) != 2 || len(h.Down()) != 0 {
		t.Fatalf("health %+v %v", h, err)
	}
	g.notReady = true
	if h, _ := (cloudRunPlatform{}).Health(ctx, at); strings.Join(h.Down(), ", ") != "service/notes-runner (0 of 1 ready), service/notes-web (0 of 1 ready)" {
		t.Errorf("down: %v", h.Down())
	}
	g.notReady = false

	if err := (cloudRunPlatform{}).Rollback(ctx, at); err != nil {
		t.Fatal(err)
	}
	if steps := g.stepsSoFar(); steps != "traffic notes-runner notes-runner-00001; traffic notes-web notes-web-00001" {
		t.Errorf("rollback: %s", steps)
	}
	if rel, _ := (cloudRunPlatform{}).Installed(ctx, at, ""); rel.version != "1.0.0" || rel.status != "failed" || rel.attempt != "2.0.0" {
		t.Errorf("after the rollback: %+v", rel)
	}
	// Nothing older to go back to: nothing changes.
	if err := (cloudRunPlatform{}).Rollback(ctx, at); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("a second rollback: %v", err)
	}
	if steps := g.stepsSoFar(); steps != "" {
		t.Errorf("a refused rollback changed %s", steps)
	}

	if err := (cloudRunPlatform{}).Remove(ctx, at); err != nil {
		t.Fatal(err)
	}
	if steps := g.stepsSoFar(); steps != "remove" || len(g.services) != 0 || len(g.jobs) != 0 {
		t.Errorf("remove: %s, services %v, jobs %v", steps, g.services, g.jobs)
	}
	if len(g.secrets["notes-notes-ENCRYPTION_KEY"]) != 1 {
		t.Error("remove took a secret away")
	}
	var plan []string
	for _, r := range g.ran {
		if strings.HasPrefix(r, "tofu plan") {
			plan = append(plan, r)
		}
	}
	if len(plan) != 1 || strings.Contains(plan[0], "-target") {
		t.Errorf("remove plans %v", plan)
	}

	// With no state bucket nothing of the stack was ever applied.
	g.bucket = false
	before := len(g.ran)
	if err := (cloudRunPlatform{}).Remove(ctx, at); err != nil {
		t.Fatal(err)
	}
	for _, r := range g.ran[before:] {
		if strings.HasPrefix(r, "tofu apply") {
			t.Errorf("remove applied with no state: %s", r)
		}
	}
}

// Remove keeps the data, as on every platform: the Filestore share, the
// bucket and what backs them up leave the state and stay in the project;
// what gave access to them goes with the services.
func TestCloudRunRemoveLeavesTheData(t *testing.T) {
	g := newFakeGoogle(t)
	ctx := context.Background()
	at := cloudRunPlaceForTest()
	g.bucket = true
	g.services["notes-web"] = &fakeRunService{}
	g.applied = "resource \"google_cloud_run_v2_service\""
	data := []string{"google_backup_dr_backup_plan.files", "google_backup_dr_backup_plan_association.notes_data", "google_backup_dr_backup_vault.files",
		"google_filestore_instance.notes_data", "google_secret_manager_secret.key", "google_storage_bucket.notes_shared"}
	access := []string{"google_secret_manager_secret_iam_member.key", "google_storage_bucket_iam_member.notes_shared"}
	g.state = append(slices.Clone(data), access...)

	if err := (cloudRunPlatform{}).Remove(ctx, at); err != nil {
		t.Fatal(err)
	}
	if len(g.services) != 0 {
		t.Errorf("remove left the services %v", g.services)
	}
	if got := strings.Join(g.destroyed, " "); got != strings.Join(access, " ") {
		t.Errorf("remove destroyed %s, want only %s", got, strings.Join(access, " "))
	}
	for _, address := range data {
		if slices.Contains(g.destroyed, address) {
			t.Errorf("remove destroyed %s, which holds the stack's data", address)
		}
	}

	// A plan that would still destroy data is refused whole.
	g.services["notes-web"] = &fakeRunService{}
	g.state, g.destroyed = []string{"google_filestore_instance.notes_data"}, nil
	g.keepsNothing = true
	err := (cloudRunPlatform{}).Remove(ctx, at)
	if err == nil || err.Error() != "removing the stack would destroy google_filestore_instance.notes_data, which holds its data: nothing was changed" {
		t.Errorf("a removal that destroys data: %v", err)
	}
	if len(g.services) != 1 || len(g.destroyed) != 0 {
		t.Errorf("a refused removal changed the project: services %v, destroyed %v", g.services, g.destroyed)
	}
}

// TestCloudRunBackupDaysReachTheRecipe: storage.backupDays is what the
// translation checks, so diff says a value Backup and DR cannot keep cannot
// be applied, with the field's name, before anything is planned.
func TestCloudRunBackupDaysReachTheRecipe(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	file := setup(t, cloudRunFile(notesChart(t))+"    storage: {backupDays: 91}\n")
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "storage.backupDays is 91: keep backups 0 to 90 days") || !strings.Contains(out, "cannot be applied") {
		t.Fatalf("diff with backupDays 91:\n%s", out)
	}
}

// A project with Cloud Run's API off has nothing on Cloud Run: a stack on a
// cluster asks before its first install, and must not fail on it.
func TestCloudRunWithItsAPIOffHasNothingInstalled(t *testing.T) {
	g := newFakeGoogle(t)
	g.apiOff = true
	rel, err := cloudRunPlatform{}.Installed(context.Background(), cloudRunPlaceForTest(), "notes")
	if err != nil || rel != nil {
		t.Fatalf("installed with the API off: %+v, %v", rel, err)
	}
}

// A stack whose needs give no stack identity is refused: Cloud Run would
// run it as the project's default service account.
func TestCloudRunWithoutAStackIdentityIsRefused(t *testing.T) {
	_, err := cloudRunIdentity(&stackWork{name: "notes", stack: chart.Stack{Target: "prod"}})
	if err == nil || !strings.Contains(err.Error(), "no stack identity") || !strings.Contains(err.Error(), "default service account") {
		t.Errorf("err %v", err)
	}
}

// Direct VPC egress joins the target's network as cloud apply recorded it.
// On a target without a cluster that cloud apply has not applied there is
// none, and the stack is refused rather than given a network guessed from
// the file.
func TestCloudRunReadsTheTargetsNetwork(t *testing.T) {
	read := cloudRunNetwork
	g := newFakeGoogle(t)
	oldLook := toolLook
	t.Cleanup(func() { toolLook = oldLook })
	toolLook = func(name string) (string, error) { return "/fake/" + name, nil }
	clusterReads.Clear()
	t.Cleanup(clusterReads.Clear)
	file := filepath.Join(t.TempDir(), manifest.FileName)
	if err := os.WriteFile(file, []byte("version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: gcp, account: acme-prod, location: us-central1}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	w := &stackWork{m: m, file: file, name: "notes", stack: chart.Stack{Target: "prod"}}

	_, _, err = read(t.Context(), w)
	if err == nil || !strings.Contains(err.Error(), "no network recorded for Cloud Run's Direct VPC egress. Run differently cloud apply for target prod first") {
		t.Fatalf("a target never applied: %v", err)
	}

	g.bucket, g.targetOutputs = true, cloudRunTestOutputs
	network, subnet, err := read(t.Context(), w)
	if err != nil || network != "projects/acme-prod/global/networks/differently" || subnet != "projects/acme-prod/regions/us-central1/subnetworks/differently" {
		t.Errorf("network %q, subnet %q, %v", network, subnet, err)
	}
}

// A managed bucket on Cloud Run: apply makes the stack identity's new HMAC
// key before the rollout and writes it as a secret version, so the new
// revisions read it; the identity's old keys are retired only once every
// service runs on its new revision. A rollout that fails retires none.
func TestCloudRunRetiresABucketsOldKeysAfterTheRollout(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	g.hmacKeys = []string{"GOOG1EOLD000000001"}
	// The bucket's endpoint goes in the target's network.
	g.bucket, g.targetOutputs = true, cloudRunTestOutputs
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	file := setup(t, cloudRunFile(notesWithFiles(t)))

	g.failMigration = true
	out, errOut, err := runCLI(t, "", "apply", "-f", file)
	if err == nil {
		t.Fatalf("apply with a failing migration succeeded:\n%s%s", out, errOut)
	}
	steps := g.stepsSoFar()
	if !strings.Contains(steps, "make key GOOG1EMADE00000001") || strings.Contains(steps, "retire key") || strings.Contains(steps, "apply services") {
		t.Fatalf("a failed rollout: %s", steps)
	}
	if v := g.secrets["notes-notes-S3_SECRET_ACCESS_KEY"]; len(v) != 1 || v[0] != "bGoaMade1" {
		t.Errorf("the new key's secret holds %q", v)
	}

	mustCLI(t, "apply", "-f", file)
	steps = g.stepsSoFar()
	want := regexp.MustCompile(`^apply secrets; .*apply resources; migration notes-migrate; apply services; record; retire key GOOG1EOLD000000001$`)
	if !want.MatchString(steps) {
		t.Fatalf("the old key is not retired after the rollout: %s", steps)
	}
	if !slices.Equal(g.hmacKeys, []string{"GOOG1EMADE00000001"}) || g.hmacMade != 1 {
		t.Errorf("the identity's keys %v, made %d", g.hmacKeys, g.hmacMade)
	}
	if !strings.Contains(g.applied, "notes-notes-S3_SECRET_ACCESS_KEY") {
		t.Error("no service reads the key's secret")
	}
	for _, line := range g.ran {
		if strings.Contains(line, "bGoaMade") {
			t.Errorf("the key's secret is in a command: %s", line)
		}
	}
	if strings.Contains(g.applied, "bGoaMade") || strings.Contains(g.record, "bGoaMade") {
		t.Error("the key's secret is in the configuration or the record")
	}
}

// Services and jobs read the secret version apply wrote, never "latest": a
// changed value alone changes their template, so Cloud Run makes a new
// revision that reads it, and the old one keeps the value it started with.
func TestCloudRunASecretChangeAloneMakesANewRevision(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	file := setup(t, cloudRunFile(notesChart(t)))
	mustCLI(t, "apply", "-f", file)
	ref := regexp.MustCompile(`secret += google_secret_manager_secret\.key\["notes-notes-DATABASE_URL"\]\.secret_id\n\s+version = "([^"]+)"`)
	first := ref.FindAllStringSubmatch(g.applied, -1)
	if len(first) == 0 || strings.Contains(g.applied, `version = "latest"`) {
		t.Fatalf("the services do not read a version apply wrote:\n%s", g.applied)
	}
	g.stepsSoFar()

	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter3-secret@db.acme.internal:3306/notes")
	mustCLI(t, "apply", "-f", file)
	if steps := g.stepsSoFar(); !strings.Contains(steps, "secret notes-notes-DATABASE_URL") || !strings.Contains(steps, "apply services") {
		t.Fatalf("a changed secret did not reach the services: %s", steps)
	}
	if v := g.secrets["notes-notes-DATABASE_URL"]; len(v) != 2 {
		t.Fatalf("versions %q", v)
	}
	for _, m := range ref.FindAllStringSubmatch(g.applied, -1) {
		if m[1] != "2" || m[1] == first[0][1] {
			t.Errorf("a service or job reads version %s of the database URL, not the new one", m[1])
		}
	}
	if strings.Contains(g.applied, `version = "latest"`) {
		t.Error("a service or job reads the latest version, which a running revision never reads again")
	}
}

// notesWithADiskPart is the example chart with one more part, "disk": a
// Deployment that says strategy: Recreate and keeps its files on a volume,
// which Cloud Run and Container Apps refuse.
func notesWithADiskPart(t *testing.T) string {
	t.Helper()
	dir := notesChart(t)
	write := func(name string, change func(string) string) {
		t.Helper()
		path := filepath.Join(dir, name)
		b, _ := os.ReadFile(path)
		out := change(string(b))
		if out == string(b) {
			t.Fatalf("%s of the example chart is no longer what this test expects", name)
		}
		if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("values.yaml", func(s string) string { return s + "\ndisk:\n  enabled: false\n" })
	write("stack.yaml", func(s string) string {
		return strings.Replace(s, "\nparts:\n", "\nparts:\n  disk:\n    description: Keeps files on a disk.\n    values:\n      disk.enabled: true\n", 1)
	})
	write("templates/disk.yaml", func(string) string {
		return `{{- if .Values.disk.enabled }}
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: {{ include "notes.name" . }}-disk
spec:
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "notes.name" . }}-disk
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector:
    matchLabels: {app.kubernetes.io/component: disk}
  template:
    metadata:
      labels: {app.kubernetes.io/component: disk}
    spec:
      {{- with .Values.imagePullSecrets }}
      imagePullSecrets:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      containers:
        - name: disk
          image: {{ include "notes.image" . | quote }}
          args: [disk]
          readinessProbe:
            httpGet: {path: /ready, port: 8082}
          volumeMounts:
            - {name: files, mountPath: /files}
      volumes:
        - name: files
          persistentVolumeClaim: {claimName: {{ include "notes.name" . }}-disk}
{{- end }}
`
	})
	return dir
}

// A part Cloud Run cannot run keeps from it the stacks that turn the part
// on, and no other: a stack is judged with its own profile and parts, not
// with every part its chart has.
func TestCloudRunJudgesAStackByItsOwnParts(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	chartDir := notesWithADiskPart(t)

	// Without the part the stack is planned and deployed.
	file := setup(t, cloudRunFile(chartDir))
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "+ stack/notes") || !strings.Contains(out, "runs on: cloud-run (runsOn)") {
		t.Fatalf("the stack without the part is not planned on Cloud Run:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)

	// With it the stack is refused, by the part's reason.
	steps := len(g.steps)
	withPart := setup(t, cloudRunFile(chartDir)+"    parts: [disk]\n")
	out, _, err := runCLI(t, "", "apply", "-f", withPart)
	for _, want := range []string{
		"with this stack's profile and parts, cannot run on Google Cloud Run (runsOn), so this stack cannot run there:",
		"- Deployment check-disk: says strategy: Recreate and mounts PersistentVolumeClaim check-disk, so its pods must stop before the new ones start; Cloud Run starts the new revision while the old one runs, and both would write the volume",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal lacks %q:\n%s", want, out)
		}
	}
	if err == nil || len(g.steps) != steps {
		t.Errorf("a stack with the part was applied: %v, %v", err, g.steps[steps:])
	}
}

// secretsLine is what diff ends with when the cloud refused its identity
// the secrets of stack notes.
const secretsLine = "secrets of notes were not compared: this identity may not read them; apply compares them\n"

// The identity a pull request takes reads everything of a stack but its
// secrets. diff goes on without them: it compares the rest, lists the
// stack only for what else differs, and names it after the list, so a
// diff that found nothing reads differently from one that could not look.
// apply needs them and refuses before anything changes.
func TestCloudRunDiffGoesOnWithoutTheSecrets(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	chartDir := notesChart(t)
	file := setup(t, cloudRunFile(chartDir))

	// Before anything is installed Secret Manager answers the same.
	g.denySecrets = true
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "+ stack/notes") || !strings.HasSuffix(out, secretsLine) {
		t.Fatalf("the first diff does not plan the stack and end with the secrets line:\n%s", out)
	}
	g.denySecrets = false
	mustCLI(t, "apply", "-f", file)

	// Only a secret differs: the stack is not a change, and diff says it
	// did not look.
	g.denySecrets = true
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:rotated-secret@db.acme.internal:3306/notes")
	out := mustCLI(t, "diff", "-f", file)
	if strings.Contains(out, "stack/notes") || !strings.Contains(out, "The server matches") || !strings.HasSuffix(out, secretsLine) {
		t.Errorf("with only a secret changed, the diff is not \"matches\" followed by the secrets line:\n%s", out)
	}
	if _, _, err := runCLI(t, "", "diff", "-f", file, "--exit-code"); err != nil {
		t.Errorf("secrets that were not compared failed --exit-code: %v", err)
	}
	// What the CI job for pull requests runs.
	if out := mustCLI(t, "diff", "-f", file, "--stack", "notes", "--no-state-lock"); strings.Contains(out, "stack/notes") || !strings.HasSuffix(out, secretsLine) {
		t.Errorf("diff --stack notes --no-state-lock:\n%s", out)
	}
	asJSON, _, err := runCLI(t, "", "diff", "-f", file, "-o", "json")
	var answer struct {
		ToApply            int      `json:"toApply"`
		SecretsNotCompared []string `json:"secretsNotCompared"`
	}
	if err != nil || json.Unmarshal([]byte(asJSON), &answer) != nil || answer.ToApply != 0 || !slices.Equal(answer.SecretsNotCompared, []string{"notes"}) {
		t.Errorf("-o json: %v, %+v\n%s", err, answer, asJSON)
	}

	// With something else to change the stack is listed for that alone.
	setChartVersion(t, chartDir, "1.5.0")
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, "1.5.0") || strings.Contains(out, "changed where they come from") || !strings.HasSuffix(out, secretsLine) {
		t.Errorf("the update's diff:\n%s", out)
	}
	for _, leak := range []string{"hunter2-secret", "rotated-secret"} {
		if strings.Contains(out, leak) {
			t.Errorf("the diff holds %q", leak)
		}
	}

	// apply compares and writes the secrets: it refuses, and changes nothing.
	steps := len(g.steps)
	if out, _, err := runCLI(t, "", "apply", "-f", file); err == nil || !strings.Contains(out, "may not read the secrets of stack notes on Google Cloud Run, and only differently diff goes on without them") || len(g.steps) != steps {
		t.Errorf("apply without the secrets: %v, changed %v\n%s", err, g.steps[steps:], out)
	}

	// As an identity that may read them, diff compares them again.
	g.denySecrets = false
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "changed where they come from") || strings.Contains(out, "were not compared") {
		t.Errorf("the diff as an identity that reads the secrets:\n%s", out)
	}
}

// As on ECS: Secret Manager keeps the registry's password, and a rotated
// token is a change diff shows.
func TestCloudRunDiffSeesARotatedRegistryToken(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	file := setup(t, cloudRunFile(notesChart(t))+"    registry: {host: registry.example.com, username: env:REGISTRY_USER, password: env:REGISTRY_TOKEN}\n")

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
	g.denySecrets = true
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") || !strings.HasSuffix(out, secretsLine) {
		t.Errorf("the diff without the right to read the sign-in:\n%s", out)
	}
	g.denySecrets = false
	mustCLI(t, "apply", "-f", file)
	if kept := strings.Join(g.secrets[cloudrun.RegistrySecret("notes")], " "); !strings.Contains(kept, "token-two") {
		t.Errorf("apply did not write the new token: %d bytes kept", len(kept))
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("a diff after the new token was applied:\n%s", out)
	}
}
