package main

import (
	"context"
	"os"
	"strings"
	"testing"
)

// A project started from a sandbox template gets a cluster with the runtime
// and the template by name, says what it does not set up, and is read as
// installed from the runtime alone: it has no application to deploy.
func TestProjectStartsFromASandboxTemplate(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	server := fakeProjectServer(t, "inst_one", "prj_one")
	a, base := startLocalConsole(t, settings{URL: server.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)
	req := change{"name": "phones", "preset": "sandboxes", "template": "gallery-android", "destination": "gcp", "account": "demo-project",
		"location": "us-central1-a", "installation": "inst_one", "projectId": "prj_one"}
	var p environmentPlan
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &p); code != 200 {
		t.Fatalf("save: %d %s", code, msg)
	}
	written, err := os.ReadFile(p.File)
	if err != nil {
		t.Fatal(err)
	}
	if file := string(written); !strings.Contains(file, "gallery-android") || strings.Contains(file, "stacks") || strings.Contains(file, "images") {
		t.Fatalf("the file names the template, with no application and no image:\n%s", file)
	}
	for name, bad := range map[string]change{
		"an unknown template": {"name": "x1", "preset": "sandboxes", "template": "gallery-nope", "destination": "gcp", "account": "demo-project", "location": "us-central1-a"},
		"an existing cluster": {"name": "x2", "preset": "sandboxes", "template": "gallery-android", "destination": "context", "context": "kind-team"},
		"a database":          {"name": "x3", "preset": "sandboxes", "template": "gallery-android", "destination": "gcp", "account": "demo-project", "location": "us-central1-a", "database": "container"},
	} {
		if code, _ := postStack(t, c, base+"/local/environment/preview", bad, nil); code != 400 {
			t.Errorf("%s must be refused, got %d", name, code)
		}
	}

	fakeTools(t, []string{"kubectl", "helm"}, map[string]string{"kubectl config get-contexts -o name": "kind-other"})
	page := a.projectPage(context.Background(), "prj_one", "")
	if page.Environment == nil || page.Environment.Title != "Android sandboxes" {
		t.Fatalf("the plan is read back as the template it started from: %+v", page.Environment)
	}
	if want := "This project runs Android emulators that open in the browser, as sandboxes on a cluster of its own."; page.Summary != want {
		t.Fatalf("summary %q", page.Summary)
	}
	if len(page.Components) != 2 {
		t.Fatalf("sandboxes and compute, nothing else: %+v", page.Components)
	}
	s := pageComponentByID(t, page, "sandboxes")
	if notes := strings.Join(s.Notes, " "); !strings.Contains(notes, "4 vCPU, 8 GiB of memory and 20 GiB of disk") || len(s.Unknown) != 2 || !strings.Contains(s.Unknown[0], "none is published yet") {
		t.Errorf("the sandboxes say their size and exactly what is not set up: %+v", s)
	}
	if compute := pageComponentByID(t, page, "compute"); compute.Cost.Monthly != "268.67" || page.Costs.Proposed.Monthly != "268.67" {
		t.Errorf("the cluster is the whole estimate: %+v %+v", compute.Cost, page.Costs.Proposed)
	}
	if page.Status.Headline.Tone != "idle" || page.Status.Reason != "no-context" {
		t.Fatalf("nothing exists yet: %+v", page.Status)
	}

	// The cluster exists and has the runtime: that is all this plan installs.
	fakeTools(t, []string{"kubectl", "helm"}, map[string]string{
		"kubectl config get-contexts -o name": p.Context,
		"helm list --kube-context " + p.Context + " --namespace phones --filter ^$ --deployed --failed --pending --uninstalling -o json": "[]",
		"kubectl --context " + p.Context + " -n opensandbox-system get service --ignore-not-found -o name":                               "service/opensandbox-server",
	})
	page = a.projectPage(context.Background(), "prj_one", "")
	if st := page.Status; st.Headline.Tone != "good" || !strings.Contains(st.Headline.Text, "runtime is installed") || st.Running != nil {
		t.Fatalf("installed runtime, no release: %+v", st)
	}
	if s := pageComponentByID(t, page, "sandboxes"); s.State.Tone != "good" {
		t.Errorf("sandboxes: %+v", s.State)
	}
}
