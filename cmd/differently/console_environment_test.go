package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

func TestEnvironmentPreviewAndSaveUseTheSameInstallation(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	req := change{"name": "team-demo", "destination": "context", "context": "kind-team", "adminEmail": "owner@example.test", "database": "container", "cache": "container"}
	var preview struct{ File, YAML, Context string }
	if code, msg := postStack(t, c, base+"/local/environment/preview", req, &preview); code != 200 {
		t.Fatalf("preview %d: %s", code, msg)
	}
	if _, err := os.Stat(filepath.Dir(preview.File)); !os.IsNotExist(err) {
		t.Fatal("preview created an installation")
	}
	if preview.Context != "kind-team" {
		t.Fatal(preview)
	}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, nil); code != 200 {
		t.Fatalf("save %d: %s", code, msg)
	}
	if got := read(t, preview.File); got != preview.YAML {
		t.Fatal("saved a different plan")
	}
	m, err := manifest.Load(preview.File)
	if err != nil {
		t.Fatal(err)
	}
	if saved := savedEnvironment(preview.File); saved == nil || saved.Database != "container" || saved.Cache != "container" {
		t.Fatalf("reopened preset lost its services: %+v", saved)
	}
	s := m.Stacks["openwork"]
	d := descriptionAlone(filepath.Join(filepath.Dir(preview.File), s.Description), s.Version)
	if d == nil {
		t.Fatal("saved description cannot be read")
	}
	p := d.Plan("openwork", s, platform.Cluster)
	if len(p.Problems) != 0 || len(p.Needs) != 2 || s.Context != preview.Context || s.Values["redis.allowInsecureInternal"] != true {
		t.Fatalf("invalid deployment: %+v", p)
	}
	for _, n := range p.Needs {
		if n.How != chart.Container {
			t.Fatal(n)
		}
	}
	if a.currentInstallation().File != preview.File {
		t.Fatal("stacks would open another installation")
	}
	if code, message := postStack(t, c, base+"/local/environment/save", req, nil); code != 409 || !strings.Contains(message, `"field":"name"`) {
		t.Fatal("a collision should return to the environment name", code, message)
	}
}

func TestEnvironmentCloudPlanAndInvalidChoices(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	req := change{"name": "team-demo", "destination": "gcp", "account": "demo-project", "location": "us-central1", "adminEmail": "owner@example.test", "database": "managed", "cache": "existing"}
	var out struct{ File, Context string }
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &out); code != 200 {
		t.Fatalf("save %d: %s", code, msg)
	}
	m, err := manifest.Load(out.File)
	if err != nil {
		t.Fatal(err)
	}
	f, err := infraFromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	s := m.Stacks["openwork"]
	if !f.Runtime.OpenSandbox || out.Context != f.infraContext(f.Targets[0]) || s.Needs["cache"].Existing != "env:OPENWORK_REDIS_URL" || s.Needs["database"].Provider != chart.Managed || s.Values["redis.allowInsecureInternal"] != nil || s.Target != "gcp" {
		t.Fatal(f, s, out)
	}
	fakeTools(t, nil, nil)
	statusPath := base + "/local/environment/cluster-status?" + url.Values{"file": {out.File}, "target": {"gcp"}}.Encode()
	toolRun = func(_ context.Context, command string, args ...string) (string, error) {
		if command != "kubectl" || !slices.Equal(args, []string{"--context", out.Context, "get", "--raw=/readyz"}) {
			t.Fatalf("wrong cluster readiness check: %s %v", command, args)
		}
		return "ok", nil
	}
	if code, msg := body(t)(c.Get(statusPath)); code != 200 || !strings.Contains(msg, `"reachable":true`) {
		t.Fatalf("missing cluster reading: %d %s", code, msg)
	}
	if code, _ := body(t)(c.Get(statusPath + "-other")); code != 404 {
		t.Fatal("accepted a different target", code)
	}
	req["destination"] = "context"
	req["context"] = "kind-test"
	if code, msg := postStack(t, c, base+"/local/environment/preview", req, nil); code != 400 || !strings.Contains(msg, "managed") {
		t.Fatal(code, msg)
	}
	req["name"] = "../escape"
	if code, _ := postStack(t, c, base+"/local/environment/save", req, nil); code != 400 {
		t.Fatal(code)
	}
	a.setupFile = out.File
	req["name"] = "another-demo"
	req["database"] = "existing"
	if code, _ := postStack(t, c, base+"/local/environment/save", req, nil); code != 409 {
		t.Fatal("changed pinned installation", code)
	}
}

func TestEnvironmentPlansComputersOnlyWithACompatibleChart(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("name: openwork-ee\nversion: 0.2.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	req := change{"name": "team-bots", "destination": "context", "context": "kind-demo", "adminEmail": "owner@example.test", "database": "container", "cache": "container", "chartDir": dir, "address": "team.example.test", "computers": true, "model": "gwm_01j0000000000000000000000a_01j0000000000000000000000b_01j0000000000000000000000c", "protocol": "anthropic", "organization": "org_demo", "sandboxURL": "https://sandbox.example.test", "template": "workbot-computer"}
	if code, msg := postStack(t, c, base+"/local/environment/preview", req, nil); code != 400 || !strings.Contains(msg, "stack.yaml") {
		t.Fatal(code, msg)
	}
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), mustRead(t, "../../examples/stacks/openwork/stack.yaml"), 0600); err != nil {
		t.Fatal(err)
	}
	var plan struct {
		File, Address string
		Computers     bool
	}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &plan); code != 200 {
		t.Fatal(code, msg)
	}
	m, err := manifest.Load(plan.File)
	if err != nil {
		t.Fatal(err)
	}
	s := m.Stacks["openwork"]
	d := descriptionAlone(filepath.Join(dir, "stack.yaml"), s.Version)
	dep := d.Plan("openwork", s, platform.Cluster)
	if len(dep.Problems) > 0 || strings.Join(dep.Parts, ",") != "gateway,runner,workbot,computers" || s.Needs["sandboxes"].URL != "https://sandbox.example.test" || s.Registry.Host != "ghcr.io" || !plan.Computers || plan.Address != "team.example.test" {
		t.Fatal(dep.Problems, dep.Parts, s, plan)
	}
	current := savedEnvironment(plan.File)
	if current == nil || current.Address != plan.Address || !current.Computers {
		t.Fatal(current)
	}
	req["chartDir"] = ""
	if code, _ := postStack(t, c, base+"/local/environment/preview", req, nil); code != 400 {
		t.Fatal("accepted Workbot on pinned Den chart", code)
	}
}

func TestEnvironmentReviewKeepsCloudIdentityAndTarget(t *testing.T) {
	isolate(t)
	clusterFixture(t)
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	code, msg := body(t)(c.Get(base + "/local/environment/access?cloud=gcp&account=off-project"))
	if code != 200 || !strings.Contains(msg, "Turn on Kubernetes Engine API") || !strings.Contains(msg, "--project=off-project") {
		t.Fatal(code, msg)
	}
	for _, tc := range []struct{ cloud, account, region string }{{"azure", "fixture-subscription", "eastus"}, {"aws", "123456789012", "us-east-1"}} {
		req := change{"name": "team-" + tc.cloud, "destination": tc.cloud, "account": tc.account, "location": tc.region, "adminEmail": "owner@example.test", "database": "managed", "cache": "managed"}
		var plan environmentPlan
		if code, msg := postStack(t, c, base+"/local/environment/save", req, &plan); code != 200 {
			t.Fatal(code, msg)
		}
		if saved := savedEnvironment(plan.File); saved == nil || saved.Context != plan.Context || saved.Target != tc.cloud || saved.Account != tc.account {
			t.Fatal(saved)
		}
		if code, _ := postStack(t, c, base+"/local/environment/cloud-review", change{"file": "other", "target": tc.cloud}, nil); code != 409 {
			t.Fatal("reviewed a different file", code)
		}
	}
	fakeTools(t, nil, nil)
	file, _ := a.currentSetupFile()
	if code, msg := postStack(t, c, base+"/local/environment/cloud-review", change{"file": file, "target": "aws"}, nil); code != 200 || !strings.Contains(msg, "Install aws and sign in") {
		t.Fatal(code, msg)
	}
}

func TestCustomEnvironmentSavesIndependentServices(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	req := change{"preset": "custom", "name": "team-data", "destination": "context", "context": "kind-team", "database": "container", "cache": "off"}
	var plan environmentPlan
	if code, msg := postStack(t, c, base+"/local/environment/preview", req, &plan); code != 200 {
		t.Fatalf("preview: %d %s", code, msg)
	}
	if _, err := os.Stat(filepath.Dir(plan.File)); !os.IsNotExist(err) {
		t.Fatal("preview wrote files")
	}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &plan); code != 200 {
		t.Fatalf("save: %d %s", code, msg)
	}
	if strings.Contains(plan.YAML, "openwork") || savedEnvironment(plan.File) == nil {
		t.Fatal("custom plan did not survive reopening")
	}
	data := read(t, filepath.Join(filepath.Dir(plan.File), "services", "templates", "workloads.yaml"))
	if !strings.Contains(data, "mysql:8.4") || strings.Contains(data, "redis:7") {
		t.Fatal("wrong services generated")
	}
}

func TestEnvironmentServiceDeploymentMatchesReviewAndReportsLiveReadings(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	var p environmentPlan
	if code, msg := postStack(t, c, base+"/local/environment/save", change{"preset": "custom", "name": "team-cache", "destination": "context", "context": "kind-team", "database": "off", "cache": "container"}, &p); code != 200 {
		t.Fatal(code, msg)
	}
	var review struct{ Description, Digest string }
	if code, msg := postStack(t, c, base+"/local/environment/review-services", change{"file": p.File}, &review); code != 200 || !strings.Contains(review.Description, "Redis") || strings.Contains(review.Description, "MySQL") || review.Digest == "" {
		t.Fatal(code, msg)
	}
	fakeTools(t, nil, nil)
	statusURL := base + "/local/environment/service-status?" + url.Values{"file": {p.File}, "namespace": {p.Namespace}, "release": {"environment-services"}}.Encode()
	if code, msg := body(t)(c.Get(statusURL)); code != 200 || !strings.Contains(msg, `"state":"Unknown"`) || !strings.Contains(msg, `"partial":true`) {
		t.Fatal(code, msg)
	}
	toolRun = func(_ context.Context, command string, args ...string) (string, error) {
		if !slices.Contains(args, "kind-team") || !slices.Contains(args, "team-cache") {
			t.Errorf("unscoped query %s %v", command, args)
		}
		switch command {
		case "helm":
			return `[{"name":"environment-services","status":"deployed"}]`, nil
		case "kubectl":
			return `{"items":[{"kind":"Deployment","metadata":{"name":"team-cache-cache"},"spec":{"replicas":2},"status":{"readyReplicas":1}}]}`, nil
		}
		return "", errors.New("unexpected tool")
	}
	if code, msg := body(t)(c.Get(statusURL)); code != 200 || !strings.Contains(msg, `"state":"deployed"`) || !strings.Contains(msg, `"ready":1,"desired":2`) || strings.Count(msg, "Deployment/team-cache-cache") != 1 {
		t.Fatal(code, msg)
	}
	if code, msg := body(t)(c.Get(base + "/local/environment/inventory")); code != 200 || !strings.Contains(msg, "Redis") || strings.Contains(msg, "MySQL") || strings.Contains(msg, "password") {
		t.Fatal(code, msg)
	}
	var inventory struct {
		Scope      string
		Components []struct{ ID, Name, Workload string }
	}
	_, raw := body(t)(c.Get(base + "/local/environment/inventory"))
	if err := json.Unmarshal([]byte(raw), &inventory); err != nil {
		t.Fatal(err)
	}
	if inventory.Scope == "" || len(inventory.Components) != 1 || inventory.Components[0].Name != "Redis" || inventory.Components[0].Workload != "Deployment/team-cache-cache" {
		t.Fatalf("unexpected cost or workload scope: %+v", inventory)
	}
	estimate := change{"scope": inventory.Scope, "component": inventory.Components[0].ID, "currency": "USD", "monthly": "12.50"}
	if code, msg := postStack(t, c, base+"/local/environment/estimate", estimate, nil); code != 200 {
		t.Fatalf("save estimate %d: %s", code, msg)
	}
	if _, msg := body(t)(c.Get(base + "/local/environment/inventory")); !strings.Contains(msg, `"monthly":"12.50"`) {
		t.Fatal("saved estimate missing")
	}
	estimate["currency"] = "?"
	if code, _ := postStack(t, c, base+"/local/environment/estimate", estimate, nil); code != 400 {
		t.Fatal("accepted invalid currency", code)
	}
	estimate["monthly"] = ""
	if code, _ := postStack(t, c, base+"/local/environment/estimate", estimate, nil); code != 200 {
		t.Fatal("could not remove estimate", code)
	}
	if _, msg := body(t)(c.Get(base + "/local/environment/inventory")); strings.Contains(msg, `"estimate":`) {
		t.Fatal("removed estimate still present")
	}
	estimate["scope"] = "old-scope"
	if code, _ := postStack(t, c, base+"/local/environment/estimate", estimate, nil); code != 409 {
		t.Fatal("accepted stale environment")
	}
	calls := 0
	old := runInstallCommand
	t.Cleanup(func() { runInstallCommand = old })
	runInstallCommand = func(_ context.Context, _ []byte, command string, args ...string) ([]byte, error) {
		calls++
		if command != "helm" || args[0] != "install" || args[1] != "environment-services" || !slices.Contains(args, "kind-team") || !slices.Contains(args, "team-cache") || !slices.Contains(args, "--wait") {
			t.Errorf("wrong deployment %s %v", command, args)
		}
		if !strings.Contains(read(t, filepath.Join(args[2], "templates", "workloads.yaml")), "redis:7") {
			t.Error("missing chart")
		}
		return nil, nil
	}
	for _, r := range []change{{"file": "other", "digest": review.Digest}, {"file": p.File, "digest": "stale"}} {
		if code, _ := postStack(t, c, base+"/local/environment/deploy-services", r, nil); code != 409 {
			t.Fatal(code)
		}
	}
	if code, msg := postStack(t, c, base+"/local/environment/deploy-services", change{"file": p.File, "digest": review.Digest}, nil); code != 200 {
		t.Fatal(code, msg)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(p.File), "services", "values.yaml"), []byte("changed: true"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, _ := postStack(t, c, base+"/local/environment/deploy-services", change{"file": p.File, "digest": review.Digest}, nil); code != 409 {
		t.Fatal(code)
	}
	if calls != 1 {
		t.Fatal("unexpected number of deployments", calls)
	}
}

func TestEnvironmentSummaryRecognizesCompletedDeploymentWithoutSetupFile(t *testing.T) {
	isolate(t)
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	plan := installPlan{ID: "reviewed", Request: installRequest{Name: "team-host", Cloud: "azure", Context: "team-aks"}, Storage: "persistent volume"}
	state := a.install
	state.mu.Lock()
	state.ready = &plan
	state.completedPlans = map[string]*completedInstall{plan.ID: {plan: plan, openWorkNamespace: "team-app"}}
	state.mu.Unlock()
	code, msg := body(t)(c.Get(base + "/local/environment/inventory"))
	if code != 200 || !strings.Contains(msg, "OpenWork Den web and API") || !strings.Contains(msg, "team-aks") || !strings.Contains(msg, `"source":"deployment"`) {
		t.Fatal(code, msg)
	}
	code, msg = body(t)(c.Get(base + "/local/install/deployment"))
	if code != 200 || !strings.Contains(msg, `"latest":{"name":"team-host"`) || !strings.Contains(msg, `"current":null`) {
		t.Fatal(code, msg)
	}
	fakeTools(t, nil, nil)
	if code, _ := body(t)(c.Get(base + "/local/environment/service-status?source=deployment&release=openwork-ee&namespace=team-app")); code != 200 {
		t.Fatal(code)
	}
	if code, _ := body(t)(c.Get(base + "/local/environment/service-status?source=deployment&release=openwork-ee&namespace=other")); code != 404 {
		t.Fatal(code)
	}
	// An open operator console remains bound to its own completed plan.
	child := localConsole{parentSession: state, managedPlan: plan}
	state.mu.Lock()
	state.ready = &installPlan{ID: "later"}
	state.mu.Unlock()
	got, err := child.environmentInventory()
	if err != nil || len(got.Releases) != 2 || got.Releases[1].Namespace != "team-app" {
		t.Fatal(got, err)
	}
}

func TestEnvironmentDeploymentHandoffOpensTheConnectedSummary(t *testing.T) {
	isolate(t)
	upstream := newFakeUpstream(t, "test-operator")
	a, base := startLocalConsole(t, settings{URL: upstream.URL, APIKey: "test-operator"})
	client := signedIn(t, a, base)
	if code, _ := postStack(t, client, base+"/local/install/open-deployment", change{}, nil); code != 409 {
		t.Fatal(code)
	}
	p := installPlan{ID: "connected", Request: installRequest{Cloud: "existing", Name: "team-runtime", Execution: "daytona"}}
	state := a.install
	state.mu.Lock()
	state.ready = &p
	state.completedPlans = map[string]*completedInstall{p.ID: {plan: p}}
	state.mu.Unlock()
	var handoff struct{ URL string }
	if code, _ := postStack(t, client, base+"/local/install/open-deployment", change{}, &handoff); code != 200 {
		t.Fatal(code)
	}
	u, err := url.Parse(handoff.URL)
	if err != nil || u.Host == "" || u.Host == strings.TrimPrefix(base, "http://") || u.Query().Get("token") == "" {
		t.Fatal("did not open a separate local operator console")
	}
	res, err := client.Get(u.String())
	if err != nil {
		t.Fatal("operator console unreachable")
	}
	res.Body.Close()
	if res.StatusCode != 200 || res.Request.URL.Path != "/" || res.Request.URL.RawQuery != "" {
		t.Fatal("operator handoff did not land on Summary")
	}
	target := "http://" + u.Host
	if code, msg := body(t)(client.Get(target + "/local/install/deployment")); code != 200 || !strings.Contains(msg, `"current":{"name":"team-runtime"`) {
		t.Fatal(code, msg)
	}
	if code, msg := body(t)(client.Get(target + "/local/server")); code != 200 || !strings.Contains(msg, "inst_1") {
		t.Fatal(code, msg)
	}
}

func TestProjectEnvironmentsStayWithTheirInstallationAndProject(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	p, err := planEnvironment(environmentRequest{Name: "team-cache", Preset: "custom", Destination: "context", Context: "local", Database: "off", Cache: "container"})
	if err != nil {
		t.Fatal(err)
	}
	a := localConsole{}
	scope := environmentProject{Installation: "inst_one", ProjectID: "prj_one"}
	p.project = &scope
	if err := a.saveEnvironment(p); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		scope environmentProject
		count int
	}{
		{scope, 1}, {environmentProject{Installation: "inst_two", ProjectID: "prj_one"}, 0}, {environmentProject{Installation: "inst_one", ProjectID: "prj_other"}, 0},
	} {
		items, err := projectEnvironments(check.scope)
		if err != nil || len(items) != check.count {
			t.Fatalf("scope %+v: got %v, %v", check.scope, items, err)
		}
	}
}

func TestProjectEnvironmentSaveChecksCurrentConnection(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			writeLocalJSON(w, change{"installation": "inst_one"})
		case "/v1/projects/prj_one":
			writeLocalJSON(w, change{"id": "prj_one"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a, base := startLocalConsole(t, settings{URL: server.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)
	req := change{"name": "project-cache", "preset": "custom", "destination": "context", "context": "test", "database": "off", "cache": "container"}
	for _, scope := range [][2]string{{"inst_other", "prj_one"}, {"inst_one", "prj_other"}, {"inst_one", ""}} {
		req["installation"], req["projectId"] = scope[0], scope[1]
		if code, msg := postStack(t, c, base+"/local/environment/save", req, nil); code != http.StatusForbidden {
			t.Fatalf("wrong project or installation accepted: %d %s", code, msg)
		}
	}
	req["installation"], req["projectId"] = "inst_one", "prj_one"
	var plan environmentPlan
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &plan); code != http.StatusOK {
		t.Fatalf("save: %d %s", code, msg)
	}
	if strings.Contains(plan.YAML, "prj_one") || strings.Contains(plan.YAML, "inst_one") {
		t.Fatal("local project association leaked into the exported plan")
	}
	if code, msg := body(t)(c.Get(base + "/local/projects/prj_one/environments?installation=inst_one")); code != http.StatusOK || !strings.Contains(msg, plan.File) {
		t.Fatalf("owner could not find saved plan: %d %s", code, msg)
	}
	if code, _ := body(t)(c.Get(base + "/local/projects/prj_other/environments?installation=inst_one")); code != http.StatusForbidden {
		t.Fatalf("unavailable project received %d", code)
	}
}

func TestSavedEnvironmentReadsThePublishedChartsOwnDescription(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	file := filepath.Join(t.TempDir(), manifest.FileName)
	setup := `version: 2
installation: team-ow
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/charts/openwork-ee
    version: 0.18.77
    context: kind-team
    namespace: team-ow
    profile: evaluation
    parts: [gateway, runner, workbot, computers]
    needs:
      sandboxes: {organization: openwork, project: workbot, template: workbot-computer, url: https://sandbox.example.test}
    inputs:
      address: team.example.test
      adminEmail: owner@example.test
      runnerModel: gwm_01j0000000000000000000000a_01j0000000000000000000000b_01j0000000000000000000000c
      runnerModelProtocol: anthropic
      openworkOrganization: org_demo
`
	if err := os.WriteFile(file, []byte(setup), 0600); err != nil {
		t.Fatal(err)
	}
	app := func() *planPart {
		p := describeSaved(file)
		if p == nil || p.Address != "team.example.test" || !p.Computers || p.Context != "kind-team" || p.Version != "0.18.77" {
			t.Fatalf("not recognised: %+v", p)
		}
		for i := range p.Outline.Parts {
			if p.Outline.Parts[i].ID == "app" {
				return &p.Outline.Parts[i]
			}
		}
		t.Fatal("no app part")
		return nil
	}
	// Before diff pulls the chart, the plan is recognised and described plainly.
	if got := app().Summary; strings.Contains(got, "Workbot") {
		t.Fatal(got)
	}

	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	_, into, err := stackChartCache(file, "openwork", m.Stacks["openwork"])
	if err != nil {
		t.Fatal(err)
	}
	pulled := filepath.Join(into, "openwork-ee")
	if err := os.MkdirAll(pulled, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(version string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(pulled, "Chart.yaml"), []byte("name: openwork-ee\nversion: "+version+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pulled, "stack.yaml"), mustRead(t, "../../examples/stacks/openwork/stack.yaml"), 0600); err != nil {
		t.Fatal(err)
	}
	// A pulled chart that is another release is not read.
	write("0.18.76")
	if got := app().Summary; strings.Contains(got, "Workbot") {
		t.Fatal(got)
	}
	// The release the file names is: its own stack.yaml describes the plan.
	write("0.18.77")
	if got := app().Summary; !strings.Contains(got, "the runner that starts Workbot computers") || !strings.Contains(got, "https://team.example.test") {
		t.Fatal(got)
	}

	// A description beside the file is not the published chart's.
	if err := os.WriteFile(file, []byte(strings.Replace(setup, "    version: 0.18.77\n", "    version: 0.18.77\n    description: ./other.yaml\n", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if p := savedEnvironment(file); p != nil {
		t.Fatalf("recognised a plan with another description: %+v", p)
	}
}
