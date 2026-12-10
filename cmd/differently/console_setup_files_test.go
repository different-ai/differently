package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A setup file written by hand, as an end-to-end run writes one: two
// OpenWork stacks on one Google Cloud target, neither a plan the console
// saved.
const handWrittenSetupFile = `version: 2
installation: ow-e2e
cluster:
  name: dly-e2e
  nodes: {size: standard, count: 2}
targets:
  gcp:
    cloud: gcp
    account: openwork-rnd
    location: us-central1-a
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/charts/openwork-ee
    version: "^0.18.78"
    target: gcp
    runsOn: cluster
    namespace: openwork-e2e
    profile: evaluation
    inputs:
      address: openwork.example.test
      adminEmail: admin@example.com
  openwork-managed:
    release: oci://ghcr.io/different-ai/charts/openwork-ee
    version: 0.18.79
    target: gcp
    runsOn: cluster
    namespace: openwork-e2e-managed
    profile: small
    inputs:
      address: managed.example.test
      adminEmail: admin@example.com
    needs:
      cache: {provider: managed}
`

const handWrittenContext = "gke_openwork-rnd_us-central1-a_dly-e2e"

// knownHandWritten puts the setup file where this machine knows it: a
// managed installation's folder.
func knownHandWritten(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(managedInstallationsDir(), "ow-e2e")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "differently.yaml")
	if err := os.WriteFile(file, []byte(handWrittenSetupFile), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func handWrittenHelm(namespace, release string) string {
	return "helm list --kube-context " + handWrittenContext + " --namespace " + namespace + " --filter ^" + release + "$ --deployed --failed --pending --uninstalling -o json"
}

func handWrittenWorkloads(namespace, selector string) string {
	return "kubectl --context " + handWrittenContext + " -n " + namespace + " get deployments,statefulsets -l " + selector + " -o json"
}

// The cluster of the end-to-end run: openwork is deployed and both of its
// services are ready; openwork-managed is not installed.
func handWrittenCluster() map[string]string {
	ready := `{"items":[{"kind":"Deployment","metadata":{"name":"openwork-api","labels":{"app.kubernetes.io/instance":"openwork"}},"spec":{"replicas":1},"status":{"readyReplicas":1}},` +
		`{"kind":"Deployment","metadata":{"name":"openwork-web","labels":{"app.kubernetes.io/instance":"openwork"}},"spec":{"replicas":1},"status":{"readyReplicas":1}}]}`
	return map[string]string{
		"kubectl config get-contexts -o name":                                       "kind-other\n" + handWrittenContext,
		handWrittenHelm("openwork-e2e", "openwork"):                                 `[{"name":"openwork","namespace":"openwork-e2e","revision":"2","status":"deployed","chart":"openwork-ee-0.18.79","app_version":"0.18.79"}]`,
		handWrittenWorkloads("openwork-e2e", "app.kubernetes.io/instance=openwork"): ready,
		handWrittenWorkloads("openwork-e2e", "differently.dev/stack=openwork"):      `{"items":[]}`,
		handWrittenHelm("openwork-e2e-managed", "openwork-managed"):                 "[]",
	}
}

// recordTools answers as fakeTools does and keeps every command run.
func recordTools(t *testing.T, installed []string, answers map[string]string) func() []string {
	t.Helper()
	fakeTools(t, installed, answers)
	var mu sync.Mutex
	var ran []string
	run := toolRun
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		mu.Lock()
		ran = append(ran, name+" "+strings.Join(args, " "))
		mu.Unlock()
		return run(ctx, name, args...)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ran...)
	}
}

func stackState(t *testing.T, st setupFileStatus, name string) setupStackState {
	t.Helper()
	for _, s := range st.Stacks {
		if s.Stack == name {
			return s
		}
	}
	t.Fatalf("no stack %q in %+v", name, st.Stacks)
	return setupStackState{}
}

// Each stack of a setup file no project owns is read on its own: one
// deployed and ready says its version and its ready replicas, the other is
// not deployed. The read changes nothing and writes nothing beside the
// file.
func TestSetupFileStacksAreReadEachOnItsOwn(t *testing.T) {
	isolate(t)
	file := knownHandWritten(t)
	ran := recordTools(t, []string{"kubectl", "helm", "gcloud"}, handWrittenCluster())

	got := observeSetupFile(context.Background(), file)
	if got.Problem != "" || len(got.Stacks) != 2 {
		t.Fatalf("want both stacks read, got %+v", got)
	}
	deployed := stackState(t, got, "openwork")
	if deployed.Deployment != "deployed" || !deployed.Workloads || deployed.Ready != 2 || deployed.Desired != 2 || deployed.Version != "0.18.79" {
		t.Fatalf("openwork: %+v", deployed)
	}
	if deployed.State != (pageState{"good", "Running: 2 of 2 replicas ready."}) {
		t.Fatalf("openwork reads %+v", deployed.State)
	}
	none := stackState(t, got, "openwork-managed")
	if none.Deployment != "none" || none.Reason != "" || none.Version != "" || none.Workloads {
		t.Fatalf("openwork-managed: %+v", none)
	}
	if none.State != (pageState{"idle", "Not deployed."}) {
		t.Fatalf("openwork-managed reads %+v", none.State)
	}

	// Only reads were run: no helm install, no kubectl apply.
	for _, line := range ran() {
		read := strings.HasPrefix(line, "helm list ") || strings.HasPrefix(line, "kubectl config get-contexts ") ||
			strings.Contains(line, " get deployments,statefulsets ")
		if !read {
			t.Errorf("reading a setup file's stacks ran %q", line)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil || len(entries) != 1 || entries[0].Name() != "differently.yaml" {
		t.Fatalf("reading wrote beside the setup file: %v %v", entries, err)
	}

	// The list names the stacks and where the file runs them, without
	// reading a cluster.
	before := len(ran())
	listed := describeSetupFile(file)
	if after := ran(); len(after) != before {
		t.Fatalf("listing the stacks ran %q", after[before:])
	}
	if listed.Installation != "ow-e2e" || len(listed.Stacks) != 2 || listed.Stacks[0].Name != "openwork" || listed.Stacks[1].Name != "openwork-managed" {
		t.Fatalf("listed %+v", listed)
	}
	if w := listed.Stacks[1].Where; w != "Google Cloud · us-central1-a · namespace openwork-e2e-managed" || listed.Stacks[1].Cloud != "gcp" {
		t.Fatalf("openwork-managed is said to run at %q", w)
	}
}

// What cannot be read is said with its reason. None of these is a stack
// that is not deployed: nothing here was deployed from a plan of this
// machine, so a missing context means a cluster it cannot read.
func TestSetupFileStackThatCannotBeReadSaysWhy(t *testing.T) {
	isolate(t)
	file := knownHandWritten(t)
	token := "gcloud auth print-access-token --quiet"
	for name, tc := range map[string]struct {
		tools   []string
		answers map[string]string
		reason  string
		signIn  string
		words   string
	}{
		"no kubectl or helm": {[]string{"kubectl"}, nil, "no-tools", "",
			"Couldn't check, because kubectl and helm are needed on this machine to read the cluster."},
		"no context for its cluster": {[]string{"kubectl", "helm"}, map[string]string{"kubectl config get-contexts -o name": "kind-other"}, "no-context", "",
			"Couldn't check, because this machine has no kubectl context for its cluster dly-e2e."},
		"the sign-in expired": {[]string{"kubectl", "helm", "gcloud"}, map[string]string{
			"kubectl config get-contexts -o name": handWrittenContext, token: "ERR:Reauthentication required"}, "unreachable", "gcp",
			"Couldn't check. Sign in to Google Cloud to read this cluster: run gcloud auth login."},
		"the cluster did not answer": {[]string{"kubectl", "helm", "gcloud"}, map[string]string{
			"kubectl config get-contexts -o name": handWrittenContext, token: "ya29.not-shown"}, "unreachable", "",
			"Couldn't check, because Google Cloud did not answer."},
	} {
		t.Run(name, func(t *testing.T) {
			fakeTools(t, tc.tools, tc.answers)
			got := observeSetupFile(context.Background(), file)
			for _, s := range got.Stacks {
				if s.Deployment != "unknown" || s.Reason != tc.reason || s.SignIn != tc.signIn {
					t.Fatalf("%s: %+v", s.Stack, s)
				}
				if s.State != (pageState{"warn", tc.words}) {
					t.Fatalf("%s reads %+v, want %q", s.Stack, s.State, tc.words)
				}
			}
			if data, _ := json.Marshal(got); strings.Contains(string(data), "ya29") {
				t.Fatalf("the answer repeats a token: %s", data)
			}
		})
	}
	// A stack that runs elsewhere is read through its own platform; one
	// this console cannot read says so, quietly.
	o := planObservation{Deployment: "unknown", Reason: "platform", Platform: "Somewhere else"}
	if got := setupStackWords(environmentPlan{stack: "notes"}, o); got.Tone != "idle" || !strings.Contains(got.Text, "Somewhere else") {
		t.Fatalf("a platform this console does not read: %+v", got)
	}
}

// One cluster that does not answer holds up only its own stack, and only
// for the bound: the other stack of the file is read meanwhile.
func TestSetupFileStackReadsAreBoundedAndConcurrent(t *testing.T) {
	isolate(t)
	file := knownHandWritten(t)
	answers := handWrittenCluster()
	answers["gcloud auth print-access-token --quiet"] = "ya29.not-shown"
	fakeTools(t, []string{"kubectl", "helm", "gcloud"}, answers)
	run := toolRun
	hung := handWrittenHelm("openwork-e2e", "openwork")
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name+" "+strings.Join(args, " ") == hung {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return run(ctx, name, args...)
	}
	bound := setupStackRead
	setupStackRead = 200 * time.Millisecond
	t.Cleanup(func() { setupStackRead = bound })

	start := time.Now()
	got := observeSetupFile(context.Background(), file)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the read took %s with a bound of %s", took, setupStackRead)
	}
	if s := stackState(t, got, "openwork"); s.Deployment != "unknown" || s.Reason != "unreachable" || s.State.Text != "Couldn't check, because Google Cloud did not answer." {
		t.Fatalf("the stack whose cluster hung: %+v", s)
	}
	if s := stackState(t, got, "openwork-managed"); s.Deployment != "none" {
		t.Fatalf("the other stack was not read: %+v", s)
	}
}

// While a release changes, its state says so with what is ready.
func TestSetupFileStackWordsFollowADeployment(t *testing.T) {
	p := environmentPlan{stack: "openwork", Cloud: "gcp"}
	for name, tc := range map[string]struct {
		o    planObservation
		want pageState
	}{
		"in progress":         {planObservation{Deployment: "in-progress", Workloads: true, Ready: 1, Desired: 2}, pageState{"wait", "A deployment is in progress: 1 of 2 replicas ready."}},
		"in progress, unread": {planObservation{Deployment: "in-progress"}, pageState{"wait", "A deployment is in progress."}},
		"not fully running":   {planObservation{Deployment: "deployed", Workloads: true, Ready: 1, Desired: 2}, pageState{"warn", "Deployed, not fully running: 1 of 2 replicas ready."}},
		"failed, still serving": {planObservation{Deployment: "failed", Workloads: true, Ready: 2, Desired: 2},
			pageState{"bad", "Deployment failed. Helm reports a failed release. 2 of 2 replicas ready."}},
		"replicas unread": {planObservation{Deployment: "deployed"}, pageState{"warn", "Deployed, but its services' replicas could not be read."}},
	} {
		if got := setupStackWords(p, tc.o); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
}

// Summary with no project on the server and a known setup file that names
// two stacks: the list gives the stacks at once, and the status route reads
// each, so the page can show them before it offers a new project. Only a
// file this machine lists is read.
func TestSummaryWithNoProjectsListsTheStacksOfSetupFiles(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			writeLocalJSON(w, change{"installation": "inst_empty"})
		case "/v1/projects":
			writeLocalJSON(w, change{"items": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	file := knownHandWritten(t)
	recordTools(t, []string{"kubectl", "helm", "gcloud"}, handWrittenCluster())
	a, base := startLocalConsole(t, settings{URL: upstream.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)

	code, text := body(t)(c.Get(base + "/v1/projects"))
	if code != 200 || !strings.Contains(text, `"items":[]`) {
		t.Fatalf("the server has projects: %d %s", code, text)
	}
	var list planList
	if code, text := body(t)(c.Get(base + "/local/projects/plans")); code != 200 || json.Unmarshal([]byte(text), &list) != nil {
		t.Fatalf("plans: %d %s", code, text)
	}
	if len(list.Plans) != 0 || len(list.SetupFiles) != 1 || list.SetupFiles[0].File != file {
		t.Fatalf("want one setup file and no plan, got %+v", list)
	}
	if s := list.SetupFiles[0].Stacks; len(s) != 2 || s[0].Name != "openwork" || s[1].Name != "openwork-managed" {
		t.Fatalf("the setup file's stacks are not listed: %+v", s)
	}

	var st setupFileStatus
	code, text = body(t)(c.Get(base + "/local/projects/setup-file-status?" + url.Values{"file": {file}}.Encode()))
	if code != 200 || json.Unmarshal([]byte(text), &st) != nil {
		t.Fatalf("status: %d %s", code, text)
	}
	if st.At.IsZero() || stackState(t, st, "openwork").State.Tone != "good" || stackState(t, st, "openwork-managed").Deployment != "none" {
		t.Fatalf("status of the setup file: %s", text)
	}
	for _, other := range []string{"", filepath.Join(t.TempDir(), "differently.yaml"), "../" + filepath.Base(file)} {
		if code, _ := body(t)(c.Get(base + "/local/projects/setup-file-status?" + url.Values{"file": {other}}.Encode())); code != http.StatusNotFound {
			t.Fatalf("read a setup file this machine does not list (%q): %d", other, code)
		}
	}
}
