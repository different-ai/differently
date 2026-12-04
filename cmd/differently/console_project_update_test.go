package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A project has one environment. Before anything exists there, where it runs
// can change; once it is deployed it cannot. Each update says what it changed,
// and the page says whether what is saved is what runs.
func TestProjectHasOneEnvironmentAndUpdatesIt(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	server := fakeProjectServer(t, "inst_one", "prj_one", "prj_two")
	a, base := startLocalConsole(t, settings{URL: server.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)
	ctx := context.Background()
	req := change{"name": "shop", "preset": "openwork", "destination": "gcp", "account": "demo-project", "location": "us-central1",
		"adminEmail": "owner@example.test", "database": "container", "cache": "off", "installation": "inst_one", "projectId": "prj_one"}
	var p environmentPlan
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &p); code != 200 {
		t.Fatalf("save: %d %s", code, msg)
	}
	second := change{}
	for k, v := range req {
		second[k] = v
	}
	second["name"], second["location"] = "shop-eu", "europe-west1"
	if code, msg := postStack(t, c, base+"/local/environment/save", second, nil); code != 409 || !strings.Contains(msg, "a project of its own") {
		t.Fatalf("a second environment for the same project must be refused: %d %s", code, msg)
	}

	fakeTools(t, []string{"kubectl", "helm"}, map[string]string{"kubectl config get-contexts -o name": "kind-other"})
	page := a.projectPage(ctx, "prj_one")
	if env := page.Environment; env == nil || env.Locked || env.Line != "Planned for Google Cloud · us-central1 · cluster shop" {
		t.Fatalf("before the first deployment it is planned there, and can move: %+v", env)
	}
	if page.Pending == nil || page.Pending.State != "none" {
		t.Fatalf("nothing runs to compare with: %+v", page.Pending)
	}

	// Moving it before anything exists keeps the rest of the file.
	before, _ := os.ReadFile(p.File)
	if code, msg := postStack(t, c, base+"/local/projects/where", change{"project": "prj_one", "account": "demo-project", "location": "europe-west1", "cluster": "shop-eu"}, nil); code != 200 {
		t.Fatalf("move: %d %s", code, msg)
	}
	after, _ := os.ReadFile(p.File)
	if !strings.Contains(string(after), "location: europe-west1") || !strings.Contains(string(after), "name: shop-eu") || !strings.Contains(string(after), "adminEmail: owner@example.test") {
		t.Fatalf("the move rewrites where it runs and nothing else:\n%s\n---\n%s", before, after)
	}
	page = a.projectPage(ctx, "prj_one")
	if page.Environment.Line != "Planned for Google Cloud · europe-west1 · cluster shop-eu" {
		t.Fatalf("line after the move: %q", page.Environment.Line)
	}
	if changes := page.Activity[0].Changes; page.Activity[0].Title != "Plan changed" || !hasChange(changes, "Region", "us-central1", "europe-west1") || !hasChange(changes, "Cluster", "shop", "shop-eu") {
		t.Fatalf("the move is recorded with what it changed: %+v", page.Activity[0])
	}
	if code, _ := postStack(t, c, base+"/local/projects/where", change{"project": "prj_one", "account": "demo-project", "location": "europe west", "cluster": "shop-eu"}, nil); code != 400 {
		t.Fatalf("a region that is not one word is refused, got %d", code)
	}

	// A plan saved for the project before it had one environment is shown
	// apart, and can become another project's.
	extra := filepath.Join(filepath.Dir(filepath.Dir(p.File)), "shop-staging")
	if err := os.MkdirAll(extra, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"differently.yaml", "stack.yaml", environmentProjectFile} {
		b, _ := os.ReadFile(filepath.Join(filepath.Dir(p.File), name))
		if name == "differently.yaml" {
			b = []byte(strings.NewReplacer("installation: shop", "installation: shop-staging", "namespace: shop", "namespace: shop-staging").Replace(string(b)))
		}
		if err := os.WriteFile(filepath.Join(extra, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(filepath.Join(extra, environmentProjectFile), later, later)
	page = a.projectPage(ctx, "prj_one")
	if page.Environment.Name != "shop" || len(page.Others) != 1 || page.Others[0].Name != "shop-staging" {
		t.Fatalf("the first plan saved is the environment, the other is apart: %+v %+v", page.Environment, page.Others)
	}
	if code, msg := postStack(t, c, base+"/local/projects/plan-move", change{"file": filepath.Join(extra, "differently.yaml"), "projectId": "prj_one"}, nil); code != 409 {
		t.Fatalf("a project that has its environment takes no other: %d %s", code, msg)
	}
	if code, msg := postStack(t, c, base+"/local/projects/plan-move", change{"file": filepath.Join(extra, "differently.yaml"), "projectId": "prj_two"}, nil); code != 200 {
		t.Fatalf("move to its own project: %d %s", code, msg)
	}
	if page = a.projectPage(ctx, "prj_one"); len(page.Others) != 0 {
		t.Fatalf("the plan now belongs to the other project: %+v", page.Others)
	}
	if other := a.projectPage(ctx, "prj_two"); other.Environment == nil || other.Environment.Name != "shop-staging" {
		t.Fatalf("and is that project's environment: %+v", other.Environment)
	}

	// Deployed: revision 1 runs what is saved, and where it runs is fixed.
	p = page2plan(t, a, "prj_one", "shop")
	kubectl := "kubectl --context " + p.Context + " -n " + p.Namespace + " "
	history := func(revisions ...string) string { return "[" + strings.Join(revisions, ",") + "]" }
	revision := func(n int, status, chart string) string {
		b, _ := json.Marshal(map[string]any{"revision": n, "updated": time.Now().Add(time.Second).UTC().Format(time.RFC3339), "status": status, "chart": chart, "description": status})
		return string(b)
	}
	tools := map[string]string{
		"kubectl config get-contexts -o name": p.Context,
		"helm list --kube-context " + p.Context + " --namespace " + p.Namespace + " --filter ^openwork$ --deployed --failed --pending --uninstalling -o json": `[{"name":"openwork","status":"deployed"}]`,
		"helm history openwork --kube-context " + p.Context + " --namespace " + p.Namespace + " --max 20 -o json":                                             history(revision(1, "deployed", "openwork-ee-0.18.75")),
		kubectl + "get deployments,statefulsets -l app.kubernetes.io/instance=openwork -o json":                                                               `{"items":[]}`,
		kubectl + "get deployments,statefulsets -l differently.dev/stack=openwork -o json":                                                                    `{"items":[]}`,
		"kubectl --context " + p.Context + " -n opensandbox-system get service --ignore-not-found -o name":                                                    "service/opensandbox-server",
	}
	fakeTools(t, []string{"kubectl", "helm"}, tools)
	page = a.projectPage(ctx, "prj_one")
	if env := page.Environment; !env.Locked || env.Line != "Deployed to Google Cloud · europe-west1 · cluster shop-eu" || !strings.Contains(env.LockedWhy, "new project") {
		t.Fatalf("deployed, it is fixed where it runs: %+v", env)
	}
	if page.Pending.State != "matches" || page.Pending.Revision != 1 {
		t.Fatalf("the saved plan is what runs: %+v", page.Pending)
	}
	if code, msg := postStack(t, c, base+"/local/projects/where", change{"project": "prj_one", "account": "demo-project", "location": "us-east1", "cluster": "shop-eu"}, nil); code != 409 || !strings.Contains(msg, "new project") {
		t.Fatalf("a deployed project cannot move: %d %s", code, msg)
	}

	// A change saved in Configuration is not deployed until it is.
	setVersion := func(v string) {
		file, _ := os.ReadFile(p.File)
		next := regexp.MustCompile(`version: 0\.18\.[0-9]+`).ReplaceAll(file, []byte("version: "+v))
		if err := os.WriteFile(p.File, next, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setVersion("0.18.76")
	page = a.projectPage(ctx, "prj_one")
	if pd := page.Pending; pd.State != "changed" || !hasChange(pd.Changes, "Chart version", "0.18.75", "0.18.76") || pd.Revision != 1 || !strings.Contains(pd.Text, "not deployed yet") {
		t.Fatalf("the saved change is pending: %+v", pd)
	}
	if !hasChange(page.Activity[0].Changes, "Chart version", "0.18.75", "0.18.76") {
		t.Fatalf("the saved change is in the timeline: %+v", page.Activity[0])
	}

	// It is deployed as revision 2: the revision says what it changed.
	tools["helm history openwork --kube-context "+p.Context+" --namespace "+p.Namespace+" --max 20 -o json"] = history(revision(1, "superseded", "openwork-ee-0.18.75"), revision(2, "deployed", "openwork-ee-0.18.76"))
	fakeTools(t, []string{"kubectl", "helm"}, tools)
	page = a.projectPage(ctx, "prj_one")
	if page.Pending.State != "matches" || page.Pending.Revision != 2 {
		t.Fatalf("once deployed, the saved plan is what runs again: %+v", page.Pending)
	}
	if e := page.Activity[0]; e.Title != "Updated · revision 2" || !hasChange(e.Changes, "Chart version", "0.18.75", "0.18.76") {
		t.Fatalf("the update names what it changed: %+v", e)
	}

	// The next update fails: revision 2 still runs, and the change is still pending.
	setVersion("0.18.77")
	a.projectPage(ctx, "prj_one")
	tools["helm list --kube-context "+p.Context+" --namespace "+p.Namespace+" --filter ^openwork$ --deployed --failed --pending --uninstalling -o json"] = `[{"name":"openwork","status":"failed"}]`
	tools["helm history openwork --kube-context "+p.Context+" --namespace "+p.Namespace+" --max 20 -o json"] = history(revision(1, "superseded", "openwork-ee-0.18.75"), revision(2, "deployed", "openwork-ee-0.18.76"), revision(3, "failed", "openwork-ee-0.18.77"))
	fakeTools(t, []string{"kubectl", "helm"}, tools)
	page = a.projectPage(ctx, "prj_one")
	if pd := page.Pending; pd.State != "changed" || pd.Revision != 2 || pd.Failed != 3 || !hasChange(pd.Changes, "Chart version", "0.18.76", "0.18.77") {
		t.Fatalf("the failed update leaves its change pending, against revision 2: %+v", pd)
	}
	if e := page.Activity[0]; e.Title != "Update failed · revision 3" || !hasChange(e.Changes, "Chart version", "0.18.76", "0.18.77") {
		t.Fatalf("the failed update names what it tried to change: %+v", e)
	}
	if st := page.Status; st.Running == nil || st.Running.Revision != 2 {
		t.Fatalf("revision 2 stays the running release: %+v", st)
	}
}

func hasChange(changes []activityChange, title, from, to string) bool {
	for _, c := range changes {
		if c.Title == title && c.From == from && c.To == to {
			return true
		}
	}
	return false
}

// A project's page shows only an apply of its own setup file.
func TestAnApplyBelongsToItsSetupFile(t *testing.T) {
	var s consoleStacks
	if _, ok := s.startRun(consoleStackPlan{Stack: "openwork", ID: "p1"}, "/a/differently.yaml"); !ok {
		t.Fatal("the run did not start")
	}
	if r := s.runFor("/b/differently.yaml"); r != nil {
		t.Fatalf("another project's apply is not this one's: %+v", r)
	}
	if r := s.runFor("/a/differently.yaml"); r == nil || r.State != "running" || r.Stack != "openwork" {
		t.Fatalf("its own apply is shown while it runs: %+v", r)
	}
}
