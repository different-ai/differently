package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func outlinePart(t *testing.T, o *planOutline, id string) planPart {
	t.Helper()
	for _, p := range o.Parts {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("outline has no %s part: %+v", id, o.Parts)
	return planPart{}
}

// What the review shows before saving is what the saved file says: the
// outline is worked out again from the files on disk and must be the same.
func TestPlanOutlineIsTheSameBeforeAndAfterSaving(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	t.Setenv("OPENWORK_DATABASE_URL", "mysql://den:hunter2-not-shown@db.example.test/den")
	a := localConsole{}
	for name, tc := range map[string]struct {
		req   environmentRequest
		check func(t *testing.T, o *planOutline)
	}{
		"openwork on an existing cluster": {
			environmentRequest{Name: "team-den", Destination: "context", Context: "kind-team", AdminEmail: "owner@example.test", Database: "container", Cache: "off"},
			func(t *testing.T, o *planOutline) {
				if o.Next != "services" || o.Where != "Existing cluster · kind-team" {
					t.Fatalf("next %q where %q", o.Next, o.Where)
				}
				if c := outlinePart(t, o, "compute"); c.Billable || c.State != "Existing cluster" {
					t.Fatalf("an existing cluster creates no nodes: %+v", c)
				}
				if c := outlinePart(t, o, "cache"); !c.Off {
					t.Fatalf("redis is off in this plan: %+v", c)
				}
				if s := outlinePart(t, o, "sandboxes"); !s.Off {
					t.Fatalf("no sandbox capacity is planned on an existing cluster: %+v", s)
				}
				if len(o.Connections) != 1 || o.Connections[0].To != "MySQL database" {
					t.Fatalf("only the database is used: %+v", o.Connections)
				}
			},
		},
		"openwork on a new regional cluster": {
			environmentRequest{Name: "team-cloud", Destination: "gcp", Account: "demo-project", Location: "us-central1", AdminEmail: "owner@example.test", Database: "existing", Cache: "managed"},
			func(t *testing.T, o *planOutline) {
				if o.Next != "infrastructure" || o.Provider != "gcp" || o.Where != "Google Cloud · us-central1" {
					t.Fatalf("next %q provider %q where %q", o.Next, o.Provider, o.Where)
				}
				if c := outlinePart(t, o, "compute"); !c.Billable || c.State != "New cluster · 2 nodes per zone" {
					t.Fatalf("a regional cluster's nodes are per zone and billed: %+v", c)
				}
				if c := outlinePart(t, o, "cache"); !c.Billable || c.State != "Managed service" {
					t.Fatalf("a managed cache is billed: %+v", c)
				}
				if d := outlinePart(t, o, "database"); d.Billable || d.State != "Your own" {
					t.Fatalf("an existing database creates nothing: %+v", d)
				}
				if s := outlinePart(t, o, "sandboxes"); s.Off || s.State != "Planned capacity" {
					t.Fatalf("the new cluster plans sandbox capacity: %+v", s)
				}
				if len(o.Connections) != 2 || o.Connections[0].To != "MySQL database" {
					t.Fatalf("the database comes first: %+v", o.Connections)
				}
				details := strings.Join(o.Details, "\n")
				for _, want := range []string{"DATABASE_URL", "env:OPENWORK_DATABASE_URL", "DATABASE_REDIS_URL", "No other workload receives it"} {
					if !strings.Contains(details, want) {
						t.Fatalf("connection details lack %q:\n%s", want, details)
					}
				}
			},
		},
		"openwork on a new zonal cluster": {
			environmentRequest{Name: "team-zone", Destination: "gcp", Account: "demo-project", Location: "us-central1-a", AdminEmail: "owner@example.test", Database: "container", Cache: "container"},
			func(t *testing.T, o *planOutline) {
				if c := outlinePart(t, o, "compute"); c.State != "New cluster · 2 nodes" {
					t.Fatalf("a zonal cluster has its nodes once: %+v", c)
				}
			},
		},
		"custom services": {
			environmentRequest{Name: "team-data", Preset: "custom", Destination: "context", Context: "kind-team", Database: "container", Cache: "off"},
			func(t *testing.T, o *planOutline) {
				if o.Title != "Custom environment" || len(o.Connections) != 0 {
					t.Fatalf("custom services connect to nothing: %+v", o)
				}
				if c := outlinePart(t, o, "cache"); !c.Off {
					t.Fatalf("redis was not chosen: %+v", c)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			preview, err := planEnvironment(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if preview.Outline == nil {
				t.Fatal("the preview has no outline")
			}
			tc.check(t, preview.Outline)
			if data, _ := json.Marshal(preview.Outline); strings.Contains(string(data), "hunter2") {
				t.Fatalf("the outline shows a credential's value: %s", data)
			}
			if err := a.saveEnvironment(preview); err != nil {
				t.Fatal(err)
			}
			saved := describeSaved(preview.File)
			if saved == nil || saved.Outline == nil {
				t.Fatalf("the saved plan was not recognized: %+v", saved)
			}
			if !reflect.DeepEqual(saved.Outline, preview.Outline) {
				before, _ := json.MarshalIndent(preview.Outline, "", " ")
				after, _ := json.MarshalIndent(saved.Outline, "", " ")
				t.Fatalf("the saved file describes another plan than the review showed.\nreview:\n%s\nsaved:\n%s", before, after)
			}
		})
	}
}

func fakeProjectServer(t *testing.T, installation string, projects ...string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			writeLocalJSON(w, change{"installation": installation})
			return
		}
		for _, id := range projects {
			if r.URL.Path == "/v1/projects/"+id {
				writeLocalJSON(w, change{"id": id, "name": "Project " + id})
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

// A plan saved for a project is that project's on that server only. Every
// other setup file on the machine is listed apart, owned by nothing.
func TestSavedPlansBelongOnlyToTheProjectTheyWereSavedFor(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	one := fakeProjectServer(t, "inst_one", "prj_one", "prj_two")
	a, base := startLocalConsole(t, settings{URL: one.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)

	var owned, loose environmentPlan
	req := change{"name": "one-cache", "preset": "custom", "destination": "context", "context": "kind-team", "database": "off", "cache": "container",
		"installation": "inst_one", "projectId": "prj_one"}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &owned); code != 200 {
		t.Fatalf("save for a project: %d %s", code, msg)
	}
	if owned.Project == nil || owned.Project.ProjectID != "prj_one" {
		t.Fatalf("the saved plan does not name its project: %+v", owned.Project)
	}
	if info, err := os.ReadFile(filepath.Join(filepath.Dir(owned.File), "services", "environment.json")); err != nil || strings.Contains(string(info), "prj_one") {
		t.Fatalf("the project is recorded beside the plan, never inside its chart: %v %s", err, info)
	}
	delete(req, "installation")
	delete(req, "projectId")
	req["name"] = "nobodys-cache"
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &loose); code != 200 {
		t.Fatalf("save without a project: %d %s", code, msg)
	}
	// A setup file the console did not write is not a plan at all.
	other := filepath.Join(managedInstallationsDir(), "by-hand")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "differently.yaml"), []byte("version: 1\ninstallation: by-hand\n"), 0600); err != nil {
		t.Fatal(err)
	}

	list := func(c *http.Client, base string) planList {
		t.Helper()
		var out planList
		code, text := body(t)(c.Get(base + "/local/projects/plans"))
		if code != 200 || json.Unmarshal([]byte(text), &out) != nil {
			t.Fatalf("plans: %d %s", code, text)
		}
		return out
	}
	got := list(c, base)
	if len(got.Plans) != 2 || len(got.SetupFiles) != 1 || !strings.HasSuffix(filepath.Dir(got.SetupFiles[0].File), "by-hand") {
		t.Fatalf("want two plans and one other setup file, got %+v", got)
	}
	for _, p := range got.Plans {
		switch p.Name {
		case "one-cache":
			if !p.Owned || p.Project.ProjectID != "prj_one" || p.Outline == nil {
				t.Fatalf("the project's plan is not shown as its own: %+v", p)
			}
		case "nobodys-cache":
			if p.Owned || p.Project != nil {
				t.Fatalf("a plan saved without a project gained one: %+v", p)
			}
		default:
			t.Fatalf("unexpected plan %q", p.Name)
		}
		if p.YAML != "" {
			t.Fatal("the list carries the setup file's text")
		}
	}

	// The same machine, talking to another server: the project ID means
	// nothing there, so the plan is nobody's.
	two := fakeProjectServer(t, "inst_two", "prj_one")
	a2, base2 := startLocalConsole(t, settings{URL: two.URL, APIKey: "local-test"})
	for _, p := range list(signedIn(t, a2, base2), base2).Plans {
		if p.Owned {
			t.Fatalf("a plan saved for another server's project is shown as this server's: %+v", p)
		}
	}

	// Only a plan this machine lists can be opened or observed.
	if code, _ := postStack(t, c, base+"/local/projects/plan-open", change{"file": filepath.Join(t.TempDir(), "differently.yaml")}, nil); code != http.StatusNotFound {
		t.Fatalf("opened a file the console does not know: %d", code)
	}
	var opened environmentPlan
	if code, msg := postStack(t, c, base+"/local/projects/plan-open", change{"file": owned.File}, &opened); code != 200 || opened.Project == nil || opened.Outline == nil {
		t.Fatalf("open the saved plan: %d %s", code, msg)
	}
	if file, _ := a.currentSetupFile(); file != owned.File {
		t.Fatalf("opening a plan makes it the installation other pages act on, got %q", file)
	}
}

// A saved file, a deployed release and ready services are three facts. Each
// is read on its own, and what cannot be read is said, not assumed.
func TestSavedDeployedAndRunningAreReadSeparately(t *testing.T) {
	isolate(t)
	plan := environmentPlan{Preset: "custom", Context: "kind-team", Namespace: "team-data"}
	helm := "helm list --kube-context kind-team --namespace team-data --filter ^environment-services$ --deployed --failed --pending --uninstalling -o json"
	workloads := func(selector string) string {
		return "kubectl --context kind-team -n team-data get deployments,statefulsets -l " + selector + " -o json"
	}
	items := `{"items":[{"kind":"StatefulSet","metadata":{"name":"mysql"},"spec":{"replicas":1},"status":{"readyReplicas":1}},{"kind":"Deployment","metadata":{"name":"redis"},"spec":{"replicas":1},"status":{}}]}`
	for name, tc := range map[string]struct {
		tools   []string
		answers map[string]string
		plan    environmentPlan
		want    planObservation
	}{
		"saved only: no tools to look with": {[]string{"kubectl"}, nil, plan, planObservation{Deployment: "unknown", Reason: "no-tools"}},
		"saved only: the cluster is not connected here": {[]string{"kubectl", "helm"}, map[string]string{"kubectl config get-contexts -o name": "other"}, plan,
			planObservation{Deployment: "unknown", Reason: "no-context"}},
		"saved, and the cluster has no release": {[]string{"kubectl", "helm"}, map[string]string{"kubectl config get-contexts -o name": "kind-team", helm: "[]"}, plan,
			planObservation{Deployment: "none"}},
		"deployed, with one of two replicas ready": {[]string{"kubectl", "helm"}, map[string]string{
			"kubectl config get-contexts -o name": "kind-team", helm: `[{"name":"environment-services","status":"deployed"}]`,
			workloads("app.kubernetes.io/instance=environment-services"): items, workloads("differently.dev/stack=team-data"): items,
		}, plan, planObservation{Deployment: "deployed", Workloads: true, Ready: 1, Desired: 2}},
		"deployed, but the services could not be read": {[]string{"kubectl", "helm"}, map[string]string{
			"kubectl config get-contexts -o name": "kind-team", helm: `[{"name":"environment-services","status":"deployed"}]`,
		}, plan, planObservation{Deployment: "deployed"}},
		"a failed release is not a deployment": {[]string{"kubectl", "helm"}, map[string]string{
			"kubectl config get-contexts -o name": "kind-team", helm: `[{"name":"environment-services","status":"failed"}]`,
		}, plan, planObservation{Deployment: "failed"}},
		"the cloud sign-in expired": {[]string{"kubectl", "helm", "gcloud"}, map[string]string{
			"kubectl config get-contexts -o name":    "gke_demo_us-central1_team-cloud",
			"gcloud auth print-access-token --quiet": "ERR:Reauthentication required",
		}, environmentPlan{Preset: "custom", Cloud: "gcp", Context: "gke_demo_us-central1_team-cloud", Namespace: "team-data"},
			planObservation{Deployment: "unknown", Reason: "unreachable", SignIn: "gcp"}},
	} {
		t.Run(name, func(t *testing.T) {
			fakeTools(t, tc.tools, tc.answers)
			if got := observePlan(context.Background(), tc.plan); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A selected account is a local setting. Connected is said only when the
// provider itself answered.
func TestConnectionCheckSaysConnectedOnlyWhenTheProviderAnswers(t *testing.T) {
	token := "gcloud auth print-access-token --quiet"
	accounts := "gcloud auth list --filter=status:ACTIVE --format=value(account) --quiet"
	for name, tc := range map[string]struct {
		provider string
		tools    []string
		answers  map[string]string
		want     string
	}{
		"not installed":              {"gcp", nil, nil, "missing"},
		"the cloud accepted it":      {"gcp", []string{"gcloud"}, map[string]string{token: "ya29.secret-token"}, "verified"},
		"an account, but no access":  {"gcp", []string{"gcloud"}, map[string]string{token: "ERR:expired", accounts: "dev@example.test"}, "unknown"},
		"no account":                 {"gcp", []string{"gcloud"}, map[string]string{token: "ERR:expired", accounts: ""}, "no-account"},
		"no cluster selected":        {"kubernetes", []string{"kubectl"}, map[string]string{"kubectl config view -o jsonpath={.current-context}": ""}, "no-context"},
		"the cluster answered":       {"kubernetes", []string{"kubectl"}, map[string]string{"kubectl config view -o jsonpath={.current-context}": "kind-team", "kubectl get --raw=/readyz --request-timeout=5s": "ok"}, "verified"},
		"the cluster did not answer": {"kubernetes", []string{"kubectl"}, map[string]string{"kubectl config view -o jsonpath={.current-context}": "kind-team"}, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			fakeTools(t, tc.tools, tc.answers)
			got, err := checkConnection(context.Background(), tc.provider)
			if err != nil || got != tc.want {
				t.Fatalf("got %q %v, want %q", got, err, tc.want)
			}
		})
	}
	if _, err := checkConnection(context.Background(), "elsewhere"); err == nil {
		t.Fatal("an unknown provider was checked")
	}
}

// The setup steps say how far a provider got: a step is done only when the
// machine or the provider showed it, a step that was tried and refused is
// failed, and a step waiting on an earlier one is still to do. Nothing a CLI
// printed (a token, an account) reaches a step.
func TestSetupStepsSayWhatIsDoneWhatFailedAndWhatIsLeft(t *testing.T) {
	token := "gcloud auth print-access-token --quiet"
	accounts := "gcloud auth list --filter=status:ACTIVE --format=value(account) --quiet"
	current := "kubectl config view -o jsonpath={.current-context}"
	for name, tc := range map[string]struct {
		provider string
		tools    []string
		answers  map[string]string
		want     string // the state of each step, in order
		signIn   string // the step that offers the console's own sign-in
	}{
		"not installed":                {"gcp", nil, nil, "todo todo todo", ""},
		"no account":                   {"gcp", []string{"gcloud"}, map[string]string{token: "ERR:expired", accounts: ""}, "done todo todo", "account"},
		"an account the cloud refused": {"gcp", []string{"gcloud"}, map[string]string{token: "ERR:expired", accounts: "dev@example.test"}, "done done failed", "access"},
		"the cloud accepted it":        {"gcp", []string{"gcloud"}, map[string]string{token: "ya29.secret-token"}, "done done done", ""},
		"aws has no sign-in to start":  {"aws", []string{"aws"}, map[string]string{"aws configure list-profiles": ""}, "done todo todo", ""},
		"no cluster selected":          {"kubernetes", []string{"kubectl"}, map[string]string{current: ""}, "done todo todo", ""},
		"the cluster did not answer":   {"kubernetes", []string{"kubectl"}, map[string]string{current: "kind-team"}, "done done failed", ""},
		"the cluster answered":         {"kubernetes", []string{"kubectl"}, map[string]string{current: "kind-team", "kubectl get --raw=/readyz --request-timeout=5s": "ok"}, "done done done", ""},
	} {
		t.Run(name, func(t *testing.T) {
			fakeTools(t, tc.tools, tc.answers)
			steps, err := connectionSteps(context.Background(), tc.provider)
			if err != nil {
				t.Fatal(err)
			}
			var states []string
			signIn := ""
			for _, s := range steps {
				states = append(states, s.State)
				if s.SignIn {
					signIn = s.ID
				}
				if s.Title == "" || s.Detail == "" {
					t.Errorf("step %q has no explanation: %+v", s.ID, s)
				}
				if s.State == "done" && (s.Command != "" || s.Link != "" || s.SignIn) {
					t.Errorf("a finished step still asks for something: %+v", s)
				}
			}
			if got := strings.Join(states, " "); got != tc.want {
				t.Errorf("states %q, want %q", got, tc.want)
			}
			if signIn != tc.signIn {
				t.Errorf("sign-in offered on %q, want %q", signIn, tc.signIn)
			}
			said, _ := json.Marshal(steps)
			for _, private := range []string{"ya29", "dev@example.test", "kind-team"} {
				if strings.Contains(string(said), private) {
					t.Errorf("the steps repeat %q from a CLI", private)
				}
			}
		})
	}
}
