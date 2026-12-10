package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// projectPageFixture saves an OpenWork plan on a new Google Cloud cluster for
// a project, and returns the console, the plan and the commands the page runs
// against its cluster.
func projectPageFixture(t *testing.T, cache string) (*localConsole, environmentPlan, map[string]string) {
	t.Helper()
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	server := fakeProjectServer(t, "inst_one", "prj_one")
	a, base := startLocalConsole(t, settings{URL: server.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)
	var p environmentPlan
	req := change{"name": "shop", "preset": "openwork", "destination": "gcp", "account": "demo-project", "location": "us-central1",
		"adminEmail": "owner@example.test", "database": "container", "cache": cache, "installation": "inst_one", "projectId": "prj_one"}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &p); code != 200 {
		t.Fatalf("save: %d %s", code, msg)
	}
	kubectl := "kubectl --context " + p.Context + " -n " + p.Namespace + " "
	return a, p, map[string]string{
		"contexts": "kubectl config get-contexts -o name",
		"list":     "helm list --kube-context " + p.Context + " --namespace " + p.Namespace + " --filter ^openwork$ --deployed --failed --pending --uninstalling -o json",
		"history":  "helm history openwork --kube-context " + p.Context + " --namespace " + p.Namespace + " --max 20 -o json",
		"release":  kubectl + "get deployments,statefulsets -l app.kubernetes.io/instance=openwork -o json",
		"services": kubectl + "get deployments,statefulsets -l differently.dev/stack=openwork -o json",
		"runtime":  "kubectl --context " + p.Context + " -n opensandbox-system get service --ignore-not-found -o name",
		"events":   kubectl + "get events -o json",
		"logs":     kubectl + "logs deployment/openwork-api --tail=30 --timestamps --all-containers=true",
	}
}

func pageComponentByID(t *testing.T, page projectPage, id string) pageComponent {
	t.Helper()
	for _, c := range page.Components {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("the page has no %s component: %+v", id, page.Components)
	return pageComponent{}
}

// Before anything is deployed the page says what the project is for, what
// deploying creates, runs on shared compute or connects to, and what each
// part adds to the month. Shared compute is counted once.
func TestProjectPageExplainsThePlanBeforeDeployment(t *testing.T) {
	a, p, _ := projectPageFixture(t, "managed")
	fakeTools(t, []string{"kubectl", "helm"}, map[string]string{"kubectl config get-contexts -o name": "kind-other"})
	page := a.projectPage(context.Background(), "prj_one")
	if page.Environment == nil || page.Environment.Name != "shop" || len(page.Others) != 0 {
		t.Fatalf("the saved plan is the project's one environment: %+v %+v", page.Environment, page.Others)
	}
	if want := "This project runs the OpenWork web app and API. It starts sandboxes for jobs, stores application data in MySQL and uses Redis as a cache."; page.Summary != want {
		t.Fatalf("summary %q", page.Summary)
	}
	for id, want := range map[string]struct{ group, supply, monthly string }{
		"app":       {"apps", "create", ""},
		"sandboxes": {"sandboxes", "shared", ""},
		"database":  {"databases", "shared", "1.00"},
		"cache":     {"caches", "create", "22.48"},
		"compute":   {"infrastructure", "create", "660.02"},
	} {
		c := pageComponentByID(t, page, id)
		if c.Group != want.group || c.Supply != want.supply || c.Cost.Monthly != want.monthly || c.Purpose == "" || c.SupplyText == "" || c.Where == "" || c.State.Text == "" {
			t.Errorf("%s: %+v", id, c)
		}
		if want.monthly == "" && c.Cost.Included == "" {
			t.Errorf("%s runs on the cluster and must say it adds no charge of its own: %+v", id, c.Cost)
		}
		if want.monthly != "" && (c.Cost.Quantity == "" || c.Cost.Rate == "" || c.Cost.Basis == "") {
			t.Errorf("%s has a price without its quantity, rate and basis: %+v", id, c.Cost)
		}
	}
	if db := pageComponentByID(t, page, "database"); !strings.Contains(strings.Join(db.Notes, " "), "No backups are configured") || !strings.Contains(strings.Join(db.Details, " "), "10 GiB volume") {
		t.Errorf("an in-cluster database says that it has no backups, and under details where its data is: %q %q", db.Notes, db.Details)
	}
	if s := pageComponentByID(t, page, "sandboxes"); !strings.Contains(strings.Join(s.Details, " "), "Idle capacity still costs money") {
		t.Errorf("sandboxes say under details whether idle capacity costs money: %v", s.Details)
	}
	if app := pageComponentByID(t, page, "app"); !strings.Contains(strings.Join(app.Notes, " "), "No public endpoint") {
		t.Errorf("the application says how it is reached: %v", app.Notes)
	}
	notesLeaveBillingToDetails(t, page)
	st, costs := page.Status, page.Costs
	if st.Deployment != "unknown" || st.Reason != "no-context" || st.Headline.Tone != "idle" || st.Running != nil {
		t.Fatalf("nothing is deployed and the page must not guess: %+v", st)
	}
	if costs.Proposed.Monthly != "683.50" || len(costs.Proposed.Missing) != 0 || costs.Deployed != nil || costs.Difference != "" {
		t.Fatalf("683.50 = 660.02 compute + 1.00 disk + 22.48 cache, with nothing deployed: %+v", costs)
	}
	totals := map[string]string{}
	for _, alt := range costs.Alternatives {
		totals[alt.Cloud] = alt.Total.Monthly
		if alt.Current != (alt.Cloud == "gcp") {
			t.Errorf("the plan's own cloud is %s: %+v", p.Cloud, alt)
		}
	}
	if totals["gcp"] != "683.50" || totals["azure"] != "304.88" || totals["aws"] != "372.81" {
		t.Fatalf("the same plan on each cloud: %v", totals)
	}
	if len(page.Activity) != 1 || page.Activity[0].Title != "Plan saved" || page.Activity[0].Source != "Setup file" {
		t.Fatalf("the record starts with the saved plan: %+v", page.Activity)
	}
	said, _ := json.Marshal(page)
	if strings.Contains(string(said), "owner@example.test") {
		t.Fatal("the page repeats the administrator's email")
	}
	// A machine type with no reference rate leaves a named gap and a subtotal.
	file, _ := os.ReadFile(p.File)
	if err := os.WriteFile(p.File, regexp.MustCompile(`(?m)^(\s+)location: us-central1$`).ReplaceAll(file, []byte("${1}location: us-central1\n${1}machineType: c4-highcpu-96")), 0o600); err != nil {
		t.Fatal(err)
	}
	costs = a.projectPage(context.Background(), "prj_one").Costs
	if costs.Proposed.Monthly != "23.48" || len(costs.Proposed.Missing) != 1 || costs.Proposed.Missing[0] != "Compute" {
		t.Fatalf("a missing price keeps the known subtotal and names the component: %+v", costs.Proposed)
	}
}

// What is running, a change to the plan and a failed update are each read
// from their own source and kept in the record. A failed revision leaves the
// last deployed one as the running release, and points at its evidence.
func TestProjectPageFollowsADeploymentAndAFailedUpdate(t *testing.T) {
	a, p, run := projectPageFixture(t, "container")
	ctx := context.Background()
	// The plan's files carry the time of each change to it.
	savedAt := func(ago time.Duration) {
		t.Helper()
		for _, name := range []string{"differently.yaml", "stack.yaml"} {
			at := time.Now().Add(-ago)
			if err := os.Chtimes(filepath.Join(filepath.Dir(p.File), name), at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	savedAt(time.Hour)
	workload := func(kind, name, instance, app string, replicas, ready int) string {
		data, _ := json.Marshal(map[string]any{"kind": kind, "metadata": map[string]any{"name": name, "labels": map[string]string{"app.kubernetes.io/instance": instance, "app.kubernetes.io/name": app}},
			"spec": map[string]int{"replicas": replicas}, "status": map[string]int{"readyReplicas": ready}})
		return string(data)
	}
	workloads := func(apiReady int) string {
		return `{"items":[` + strings.Join([]string{workload("Deployment", "openwork-web", "openwork", "den-web", 2, 2), workload("Deployment", "openwork-api", "openwork", "den-api", 2, apiReady),
			workload("StatefulSet", "openwork-database", "openwork-database", "mysql", 1, 1), workload("Deployment", "openwork-cache", "openwork-cache", "redis", 1, 1)}, ",") + `]}`
	}
	first := time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	deployed := map[string]string{
		run["contexts"]: p.Context, run["list"]: `[{"name":"openwork","status":"deployed"}]`,
		run["history"]: `[{"revision":1,"updated":"` + first + `","status":"deployed","chart":"openwork-ee-0.18.75","description":"Install complete"}]`,
		run["release"]: workloads(2), run["services"]: workloads(2), run["runtime"]: "service/opensandbox-server\n",
	}
	fakeTools(t, []string{"kubectl", "helm"}, deployed)
	page := a.projectPage(ctx, "prj_one")
	if st := page.Status; st.Deployment != "deployed" || st.Running == nil || st.Running.Revision != 1 || st.Headline.Tone != "good" || st.Ready != 6 || st.Desired != 6 {
		t.Fatalf("revision 1 is running with every replica ready: %+v", st)
	}
	for id, want := range map[string]string{"app": "Running · 4 of 4 replicas ready", "database": "Running · 1 of 1 replicas ready", "cache": "Running · 1 of 1 replicas ready",
		"compute": "Cluster reachable from this machine", "sandboxes": "Runtime installed on the cluster"} {
		if c := pageComponentByID(t, page, id); c.State.Text != want {
			t.Errorf("%s: state %q, want %q", id, c.State.Text, want)
		}
	}
	if c := page.Costs; c.Deployed == nil || c.Deployed.Monthly != "661.02" || c.Proposed.Monthly != "661.02" || c.Difference != "" {
		t.Fatalf("what is deployed costs what the plan says: %+v", c)
	}

	// The plan changes: the cache moves to a managed service.
	file, _ := os.ReadFile(p.File)
	changed := regexp.MustCompile(`(cache:\s*\n\s*provider: )container`).ReplaceAll(file, []byte("${1}managed"))
	if string(changed) == string(file) {
		t.Fatalf("the saved plan has no in-cluster cache to change:\n%s", file)
	}
	if err := os.WriteFile(p.File, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	savedAt(10 * time.Minute)
	page = a.projectPage(ctx, "prj_one")
	c := page.Costs
	if c.Deployed.Monthly != "661.02" || c.Proposed.Monthly != "683.50" || c.Difference != "+22.48" {
		t.Fatalf("the change adds the managed cache to the plan, not to what is deployed: %+v", c)
	}
	for _, row := range c.Rows {
		if want := map[string]string{"cache": "+22.48"}[row.ID]; row.Delta != want {
			t.Errorf("%s: change %q, want %q: only the cache changed the estimate", row.ID, row.Delta, want)
		}
	}
	if cache := pageComponentByID(t, page, "cache"); cache.Supply != "create" || len(cache.Workloads) != 1 || !strings.Contains(cache.State.Text, "still running") {
		t.Errorf("the in-cluster cache is still there until the plan is applied: %+v", cache)
	}

	// The update fails. Revision 1 stays deployed in Helm's history.
	failed := map[string]string{}
	for k, v := range deployed {
		failed[k] = v
	}
	failed[run["list"]] = `[{"name":"openwork","status":"failed"}]`
	failed[run["history"]] = `[{"revision":1,"updated":"` + first + `","status":"deployed","description":"Install complete"},{"revision":2,"updated":"` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339) + `","status":"failed","description":"Upgrade \"openwork\" failed: timed out waiting for the condition"}]`
	failed[run["release"]], failed[run["services"]] = workloads(1), workloads(1)
	failed[run["events"]] = `{"items":[{"type":"Warning","reason":"BackOff","message":"Back-off restarting failed container api","lastTimestamp":"` + first + `","involvedObject":{"kind":"Pod","name":"openwork-api-6c9f7d-x2kqp"}},
		{"type":"Normal","reason":"Pulled","message":"Container image already present","lastTimestamp":"` + first + `","involvedObject":{"kind":"Pod","name":"openwork-api-6c9f7d-x2kqp"}},
		{"type":"Warning","reason":"FailedMount","message":"another application's pod","lastTimestamp":"` + first + `","involvedObject":{"kind":"Pod","name":"billing-7d9"}}]}`
	failed[run["logs"]] = first + ` level=error msg="cache unreachable"` + "\n"
	fakeTools(t, []string{"kubectl", "helm"}, failed)
	page = a.projectPage(ctx, "prj_one")
	st := page.Status
	if st.Deployment != "failed" || st.Latest.Revision != 2 || st.Running == nil || st.Running.Revision != 1 || st.Headline.Tone != "bad" || !strings.Contains(st.Headline.Text, "Revision 1 is still the running release") {
		t.Fatalf("a failed update keeps the last running release in view: %+v", st)
	}
	if page.Costs.Deployed == nil || page.Costs.Deployed.Monthly != "661.02" {
		t.Fatalf("what is deployed is still revision 1's plan: %+v", page.Costs)
	}
	var titles []string
	for _, e := range page.Activity {
		titles = append(titles, e.Source+": "+e.Title)
		if e.Parts != nil {
			t.Errorf("the page is sent the record without its plan snapshots: %+v", e)
		}
	}
	if got, want := strings.Join(titles, " | "), "Helm: Update failed · revision 2 | Setup file: Plan changed | Helm: Deployed · revision 1 | Setup file: Plan saved"; got != want {
		t.Fatalf("timeline, newest first:\n got %s\nwant %s", got, want)
	}
	if change := page.Activity[1].Changes; len(change) != 1 || change[0].Title != "Redis cache" || change[0].From != "In the cluster" || change[0].To != "Managed service" || change[0].Delta != "+22.48" {
		t.Fatalf("the plan change names the component and what it adds: %+v", change)
	}
	// Reading again adds nothing: the record holds each event once.
	if again := a.projectPage(ctx, "prj_one"); len(again.Activity) != 4 {
		t.Fatalf("a second look recorded %d events", len(again.Activity))
	}
	if kept, _ := os.ReadFile(filepath.Join(filepath.Dir(p.File), planActivityFile)); strings.Count(string(kept), "\n") != 4 {
		t.Fatalf("the record on disk:\n%s", kept)
	}

	ev := a.planEvidence(ctx, page2plan(t, a, "prj_one", "shop"), "", 2)
	if ev.Helm == nil || ev.Helm.Status != "failed" || len(ev.Events) != 1 || !strings.Contains(ev.Events[0].Text, "BackOff") || !strings.Contains(ev.Events[0].Source, "Pod/openwork-api-6c9f7d-x2kqp") || ev.Events[0].At.IsZero() {
		t.Fatalf("a failed revision shows Helm's error and the warnings of its own workloads, with time and source: %+v", ev)
	}
	if len(ev.Logs) != 1 || ev.Logs[0].Text != `level=error msg="cache unreachable"` || ev.Logs[0].Source != "Log · deployment/openwork-api" || ev.Logs[0].At.IsZero() {
		t.Fatalf("and the log of the workload that is not ready: %+v", ev.Logs)
	}
	if ev := a.planEvidence(ctx, page2plan(t, a, "prj_one", "shop"), "database", 0); ev.Title != "MySQL database" || ev.LogsNote == "" || ev.EventsNote == "" {
		t.Fatalf("a component with no events or readable logs says so: %+v", ev)
	}

	// The cluster stops answering: the page says why and what it last saw.
	fakeTools(t, []string{"kubectl", "helm"}, map[string]string{run["contexts"]: p.Context})
	page = a.projectPage(ctx, "prj_one")
	if st := page.Status; st.Deployment != "unknown" || st.LastSeen == nil || st.LastSeen.Deployment != "failed" || st.LastSeen.Revision != 2 || st.LastSeen.Ready != 5 {
		t.Fatalf("an unreachable cluster shows the last answer: %+v", st)
	}
	if ev := a.planEvidence(ctx, page2plan(t, a, "prj_one", "shop"), "app", 0); ev.Unavailable == "" || ev.LastSeen == nil {
		t.Fatalf("logs that cannot be read say why, with the last observation: %+v", ev)
	}
	if len(page.Activity) != 4 {
		t.Fatalf("a cluster that did not answer is not a removal: %+v", page.Activity)
	}
}

func page2plan(t *testing.T, a *localConsole, project, name string) environmentPlan {
	t.Helper()
	for _, plan := range a.projectPlans(context.Background(), project) {
		if plan.Name == name {
			return plan.environmentPlan
		}
	}
	t.Fatalf("no plan %s for %s", name, project)
	return environmentPlan{}
}

// notesLeaveBillingToDetails checks that no card says on its face how it is
// billed: the price beside it says what it adds, and how the cloud bills it
// is under How it is set up.
func notesLeaveBillingToDetails(t *testing.T, page projectPage) {
	t.Helper()
	for _, c := range page.Components {
		for _, n := range c.Notes {
			if strings.Contains(n, "bill") || strings.Contains(n, "charge") {
				t.Errorf("%s says how it is billed on its card: %q", c.ID, n)
			}
		}
	}
}

// A part the plan never had and still leaves out is not a change: Activity
// does not print "Not in the plan → Not in this plan".
func TestActivityLeavesOutAPartThatStaysOff(t *testing.T) {
	cost := func(monthly string) pageCost { return pageCost{Monthly: monthly} }
	before := []snapshotPart{{ID: "app", Title: "OpenWork", State: "0.18.75", Cost: cost("0")}, {ID: "cache", Title: "Cache", State: "Off"}}
	after := []snapshotPart{
		{ID: "app", Title: "OpenWork", State: "0.18.76", Cost: cost("0")},
		{ID: "balancer", Title: "Load balancer", State: "Not in this plan"},
		{ID: "sandboxes", Title: "Sandboxes", State: "Off"},
		{ID: "database", Title: "Database", State: "db.t4g.micro", Cost: cost("14.60")},
	}
	got := planChanges(before, after)
	var titles []string
	for _, c := range got {
		titles = append(titles, c.Title+": "+c.From+" → "+c.To)
	}
	want := []string{"OpenWork: 0.18.75 → 0.18.76", "Database: Not in the plan → db.t4g.micro"}
	if !slices.Equal(titles, want) {
		t.Fatalf("changes:\n%s\nwant:\n%s", strings.Join(titles, "\n"), strings.Join(want, "\n"))
	}
}
