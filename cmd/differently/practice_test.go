package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// practiceClock is the simulation's time in a test: a wait returns at once
// and moves the clock, so the seconds a person watches pass instantly.
type practiceClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *practiceClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *practiceClock) wait(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
	time.Sleep(time.Millisecond)
	return nil
}

// practiceTraps are the real tools' names as scripts that leave a mark when
// they run. With PATH holding nothing else, a real tool that starts is seen.
var practiceTraps = []string{"gcloud", "az", "aws", "kubectl", "helm", "tofu", "terraform", "gke-gcloud-auth-plugin", "docker", "npx", "wrangler", "git", "open", "xdg-open"}

type practiceRig struct {
	t              *testing.T
	p              *practice
	a              *localConsole
	base           string
	client         *http.Client
	userHome, mark string
}

// startPractice is `differently console --practice` on a machine whose home
// is empty and whose PATH holds only traps.
func startPractice(t *testing.T) *practiceRig {
	t.Helper()
	userHome, traps := t.TempDir(), t.TempDir()
	mark := filepath.Join(traps, "RAN")
	for _, name := range practiceTraps {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> '" + mark + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(traps, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", traps)
	t.Setenv("HOME", userHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(userHome, ".config"))
	t.Setenv("KUBECONFIG", "")
	t.Setenv(homeEnv, "")
	os.Unsetenv(homeEnv)
	for name := range practiceReferences {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	p, restore, err := enablePractice(practiceHome())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	clock := &practiceClock{at: time.Now()}
	p.now, p.wait = clock.now, clock.wait
	a, base := startLocalConsole(t, load())
	return &practiceRig{t: t, p: p, a: a, base: base, client: signedIn(t, a, base), userHome: userHome, mark: mark}
}

// call sends one request the page would and returns the status and the body.
func (r *practiceRig) call(method, path string, in any) (int, string) {
	r.t.Helper()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			r.t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, r.base+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// ok is call for a request that must succeed, decoded into out.
func (r *practiceRig) ok(method, path string, in, out any) string {
	r.t.Helper()
	code, text := r.call(method, path, in)
	if code != http.StatusOK && code != http.StatusCreated && code != http.StatusAccepted {
		r.t.Fatalf("%s %s: status %d: %s", method, path, code, text)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(text), out); err != nil {
			r.t.Fatalf("%s %s: %v in %s", method, path, err, text)
		}
	}
	return text
}

// project makes a project on the practice server and returns it with the
// installation the plans are saved for.
func (r *practiceRig) project(name string) (project, installation string) {
	r.t.Helper()
	var org struct {
		Organization struct{ ID string } `json:"organization"`
	}
	r.ok("POST", "/v1/admin/organizations", map[string]string{"name": "acme"}, &org)
	var prj struct{ ID string }
	r.ok("POST", "/v1/projects", map[string]string{"name": name, "orgId": org.Organization.ID}, &prj)
	var version struct{ Installation string }
	r.ok("GET", "/version", nil, &version)
	if prj.ID == "" || version.Installation == "" {
		r.t.Fatalf("project %q, installation %q", prj.ID, version.Installation)
	}
	return prj.ID, version.Installation
}

type practicePlanStatus struct {
	Deployment string `json:"deployment"`
	Ready      int    `json:"ready"`
	Desired    int    `json:"desired"`
	Workloads  bool   `json:"workloads"`
}

func (r *practiceRig) status(file string) practicePlanStatus {
	r.t.Helper()
	var s practicePlanStatus
	r.ok("GET", "/local/projects/plan-status?file="+url.QueryEscape(file), nil, &s)
	return s
}

func (r *practiceRig) save(req map[string]any) string {
	r.t.Helper()
	r.ok("POST", "/local/environment/save", req, nil)
	file := filepath.Join(r.p.home, "installations", req["name"].(string), "differently.yaml")
	if _, err := os.Stat(file); err != nil {
		r.t.Fatalf("the plan was not saved in the practice folder: %v", err)
	}
	return file
}

// noRealTool fails the test if a real tool ran, if the simulation was asked
// something it has no answer for, or if anything was written to the person's
// home outside the practice folder.
func (r *practiceRig) noRealTool() {
	r.t.Helper()
	if b, err := os.ReadFile(r.mark); err == nil {
		r.t.Errorf("practice mode started a real tool:\n%s", b)
	}
	r.p.mu.Lock()
	missed, ran := append([]string(nil), r.p.missed...), len(r.p.ran)
	r.p.mu.Unlock()
	if len(missed) > 0 {
		r.t.Errorf("the simulation had no answer for:\n%s", strings.Join(missed, "\n"))
	}
	if ran == 0 {
		r.t.Error("the simulation answered no command, so this proved nothing")
	}
	_ = filepath.WalkDir(r.userHome, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasPrefix(path, r.p.home+string(filepath.Separator)) {
			r.t.Errorf("practice mode wrote outside its folder: %s", path)
		}
		return nil
	})
}

func (r *practiceRig) customPlan(project, installation, name string) map[string]any {
	return map[string]any{"projectId": project, "installation": installation, "name": name, "preset": "custom", "destination": "context",
		"computers": false, "chartDir": "", "address": "", "context": practiceContext, "account": "", "location": "", "adminEmail": "",
		"database": "container", "cache": "container"}
}

// The readiness a person watches: nothing at first, then one replica after
// another, and never any for a workload that is stuck.
func TestPracticeWorkloadBecomesReadyOverSeconds(t *testing.T) {
	start := time.Now()
	w := practiceWorkload{Replicas: 3, Started: start}
	var seen []int
	for s := 0; s <= 14; s += 2 {
		seen = append(seen, w.ready(start.Add(time.Duration(s)*time.Second), 0))
	}
	if seen[0] != 0 || seen[len(seen)-1] != 3 {
		t.Fatalf("replicas ready over time: %v, want 0 first and 3 last", seen)
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] < seen[i-1] || seen[i]-seen[i-1] > 1 {
			t.Fatalf("replicas ready over time: %v, want one more at a time", seen)
		}
	}
	if later := w.ready(start.Add(4*time.Second), 2); later != 0 {
		t.Errorf("the third workload has %d ready when the first has just started", later)
	}
	w.Stuck = true
	if n := w.ready(start.Add(time.Hour), 0); n != 0 {
		t.Errorf("a stuck workload has %d ready", n)
	}
}

// A cloud starts signed out, signs in through the console's own route, and
// an expired sign-in reads as one until the person signs in again.
func TestPracticeSignInStates(t *testing.T) {
	r := startPractice(t)
	connections := func() string { return r.ok("GET", "/local/connections", nil, nil) }
	check := func() string {
		_, text := r.call("POST", "/local/connections/check", map[string]string{"provider": "gcp"})
		return text
	}
	if _, err := toolRun(context.Background(), "gcloud", "auth", "list", "--format=json"); err != nil {
		t.Fatalf("the simulated gcloud: %v", err)
	}
	if text := check(); strings.Contains(text, `"state":"verified"`) {
		t.Fatalf("signed in before any sign-in: %s", text)
	}
	// Signed out reads as a sign-in to do, not as a check that failed.
	if text := connections(); !strings.Contains(text, `{"tool":"az","state":"no-account"}`) || !strings.Contains(text, `{"tool":"aws","state":"no-account"}`) {
		t.Errorf("connections before any sign-in: %s", text)
	}
	r.ok("POST", "/local/install/login/gcp", map[string]string{}, nil)
	// The page follows the sign-in through its own route until the CLI is done.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var login cloudLogin
		r.ok("GET", "/local/install/login/gcp", nil, &login)
		if login.Status == "done" {
			break
		}
		if login.Status != "running" || time.Now().After(deadline) {
			t.Fatalf("the sign-in reads %+v", login)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !r.p.view().SignedIn["gcp"] {
		t.Fatal("the sign-in finished and gcp is not signed in")
	}
	var none cloudLogin
	r.ok("GET", "/local/install/login/azure", nil, &none)
	if none.Status != "none" {
		t.Errorf("a cloud with no sign-in started reads %+v", none)
	}
	if text := check(); !strings.Contains(text, `"state":"verified"`) {
		t.Fatalf("after sign-in the check says: %s", text)
	}
	if text := connections(); !strings.Contains(text, `{"tool":"gcloud","state":"selected"}`) || !strings.Contains(text, `{"tool":"az","state":"no-account"}`) {
		t.Errorf("connections after sign-in: %s", text)
	}
	if r.p.view().SignedIn["azure"] || r.p.view().SignedIn["aws"] {
		t.Error("signing in to one cloud signed in another")
	}

	r.ok("POST", "/local/practice/sign-in", map[string]any{"expire": true}, nil)
	if !r.p.view().Expired["gcp"] || r.p.view().Expired["azure"] {
		t.Fatalf("after expiring: %+v", r.p.view())
	}
	if _, err := toolRun(context.Background(), "gcloud", "container", "clusters", "list", "--project", practiceProject, "--format=json"); err == nil {
		t.Error("an expired sign-in still lists clusters")
	}
	if text := check(); strings.Contains(text, `"state":"verified"`) || strings.Contains(text, `"state":"connected"`) {
		t.Errorf("an expired sign-in checks as connected: %s", text)
	}
	r.ok("POST", "/local/practice/sign-in", map[string]any{"cloud": "gcp"}, nil)
	if text := check(); !strings.Contains(text, `"state":"verified"`) {
		t.Errorf("after signing in again: %s", text)
	}
	// AWS signs in from the console in practice, as aws sso login would.
	if text := func() string {
		_, t := r.call("POST", "/local/connections/check", map[string]string{"provider": "aws"})
		return t
	}(); !strings.Contains(text, `"signIn":true`) {
		t.Errorf("the AWS sign-in step offers no sign-in in practice: %s", text)
	}
	r.ok("POST", "/local/install/login/aws", map[string]string{}, nil)
	for deadline := time.Now().Add(5 * time.Second); !r.p.view().SignedIn["aws"]; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the AWS sign-in never finished")
		}
	}
	if code, _ := r.call("POST", "/local/practice/sign-in", map[string]any{"cloud": "elsewhere"}); code != http.StatusBadRequest {
		t.Errorf("an unknown cloud: status %d", code)
	}

	// No CLI: the tool is missing, and signing in is refused for that reason.
	r.ok("POST", "/local/practice/scenario", practiceScenario{NoCLI: true}, nil)
	if _, err := toolLook("gcloud"); err == nil {
		t.Error("gcloud is found when the scenario says it is not installed")
	}
	if _, err := toolLook("kubectl"); err != nil {
		t.Errorf("kubectl: %v", err)
	}
	if code, _ := r.call("POST", "/local/install/login/gcp", map[string]string{}); code == http.StatusOK {
		t.Error("sign-in started without the CLI")
	}
	var env struct{ Tools map[string]bool }
	r.ok("GET", "/local/environment", nil, &env)
	if env.Tools["gcloud"] || env.Tools["az"] || env.Tools["aws"] || !env.Tools["helm"] {
		t.Errorf("tools with no cloud CLI: %v", env.Tools)
	}
	r.noRealTool()
}

// Services on a cluster the person already has: saved, reviewed, deployed
// and running, with a sandbox on the simulated capacity.
func TestPracticeCustomServicesAndSandbox(t *testing.T) {
	r := startPractice(t)
	project, installation := r.project("Acme support")
	file := r.save(r.customPlan(project, installation, "acme-services"))
	if s := r.status(file); s.Deployment != "none" || s.Workloads {
		t.Fatalf("a saved plan reads as %+v", s)
	}
	var review struct{ Description, Digest string }
	r.ok("POST", "/local/environment/review-services", map[string]string{"file": file}, &review)
	if review.Digest == "" || !strings.Contains(review.Description, practiceContext) {
		t.Fatalf("review: %+v", review)
	}
	if s := r.status(file); s.Deployment != "none" {
		t.Fatalf("a reviewed plan reads as %+v", s)
	}
	r.ok("POST", "/local/environment/deploy-services", map[string]string{"file": file, "digest": review.Digest}, nil)
	if s := r.status(file); s.Deployment != "deployed" || s.Desired != 2 || s.Ready != 2 {
		t.Fatalf("after the deployment: %+v, want deployed with 2 of 2", s)
	}
	// The Health tab reads the simulated cluster like a real one.
	var health struct {
		Level   string
		Metrics struct{ Available bool }
		Nodes   []struct{ Name string }
	}
	r.ok("GET", "/local/projects/health?"+url.Values{"project": {project}, "environment": {"acme-services"}}.Encode(), nil, &health)
	if health.Level != "healthy" || !health.Metrics.Available || len(health.Nodes) != 2 || health.Nodes[0].Name == "" {
		t.Fatalf("health of the practice cluster: %+v", health)
	}

	var sandbox struct{ ID, Status string }
	r.ok("POST", "/v1/sandboxes", map[string]string{"projectId": project, "classification": "public"}, &sandbox)
	deadline := time.Now().Add(10 * time.Second)
	var got struct{ Status, Pool, Adapter string }
	for got.Status != "running" {
		if time.Now().After(deadline) {
			t.Fatalf("the sandbox is %q", got.Status)
		}
		time.Sleep(20 * time.Millisecond)
		r.ok("GET", "/v1/sandboxes/"+sandbox.ID, nil, &got)
	}
	if got.Pool != "practice" || got.Adapter != "fake" {
		t.Errorf("the sandbox runs on pool %q, adapter %q", got.Pool, got.Adapter)
	}
	r.noRealTool()
}

// The two deployments that go wrong: Helm refuses, and replicas that never
// answer. Each reads as failed, and turning the option off and deploying
// again recovers.
func TestPracticeDeploymentsThatFail(t *testing.T) {
	for _, tc := range []struct {
		name     string
		scenario practiceScenario
		says     string
	}{
		{"helm refuses", practiceScenario{FailDeploy: true}, "simulated"},
		{"never ready", practiceScenario{NeverReady: true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := startPractice(t)
			project, installation := r.project("Acme support")
			file := r.save(r.customPlan(project, installation, "acme-services"))
			r.ok("POST", "/local/practice/scenario", tc.scenario, nil)
			var review struct{ Digest string }
			r.ok("POST", "/local/environment/review-services", map[string]string{"file": file}, &review)
			code, text := r.call("POST", "/local/environment/deploy-services", map[string]string{"file": file, "digest": review.Digest})
			if code == http.StatusOK {
				t.Fatalf("the deployment succeeded: %s", text)
			}
			if !strings.Contains(text, tc.says) {
				t.Errorf("the failure says %s, want %q in it", text, tc.says)
			}
			s := r.status(file)
			if s.Deployment != "failed" || s.Ready != 0 {
				t.Fatalf("after the failure: %+v, want failed with none ready", s)
			}
			if tc.scenario.NeverReady && s.Desired != 2 {
				t.Errorf("replicas that never answer: %+v, want 0 of 2", s)
			}
			if tc.scenario.FailDeploy {
				for i := 0; i < 20; i++ {
					_ = r.p.wait(context.Background(), 2*time.Second)
				}
				if s := r.status(file); s.Ready != 0 || s.Desired != 0 {
					t.Errorf("a refused release has workloads: %+v", s)
				}
			}

			// As with the real Helm, a failed release keeps its name: deploying
			// again is refused until it is cleared, which Start over does here.
			r.ok("POST", "/local/practice/scenario", practiceScenario{}, nil)
			r.ok("POST", "/local/environment/review-services", map[string]string{"file": file}, &review)
			if code, text := r.call("POST", "/local/environment/deploy-services", map[string]string{"file": file, "digest": review.Digest}); code == http.StatusOK || !strings.Contains(text, "still in use") {
				t.Fatalf("deploying over a failed release: status %d: %s", code, text)
			}
			r.noRealTool()
			r.ok("POST", "/local/practice/reset", map[string]string{}, nil)
			file = r.save(r.customPlan(project, installation, "acme-services"))
			r.ok("POST", "/local/environment/review-services", map[string]string{"file": file}, &review)
			r.ok("POST", "/local/environment/deploy-services", map[string]string{"file": file, "digest": review.Digest}, nil)
			if s := r.status(file); s.Deployment != "deployed" || s.Ready != 2 {
				t.Fatalf("after deploying again: %+v", s)
			}
			r.noRealTool()
		})
	}
}

// OpenWork on Google Cloud from nothing: sign in, save, review the
// infrastructure, apply it from the page, then deploy the services.
func TestPracticeOpenWorkOnGoogleCloud(t *testing.T) {
	r := startPractice(t)
	project, installation := r.project("Acme support")
	r.ok("POST", "/local/practice/sign-in", map[string]any{"cloud": "gcp"}, nil)
	file := r.save(map[string]any{"projectId": project, "installation": installation, "name": "acme-openwork", "preset": "openwork", "destination": "gcp",
		"computers": false, "chartDir": "", "address": "", "context": "", "account": practiceProject, "location": "us-central1",
		"adminEmail": "me@example.com", "database": "container", "cache": "off"})

	var review struct{ Review string }
	text := r.ok("POST", "/local/environment/cloud-review", map[string]string{"file": file, "target": "gcp"}, &review)
	if !strings.Contains(review.Review, "create") && !strings.Contains(text, "create") {
		t.Fatalf("the infrastructure review lists nothing to create: %s", text)
	}
	if n := len(r.p.clustersForTest()); n != 0 {
		t.Fatalf("reviewing created %d clusters", n)
	}

	if code, text := r.call("POST", "/local/practice/apply", map[string]string{"file": filepath.Join(r.p.home, "other.yaml"), "target": "gcp"}); code != http.StatusConflict {
		t.Fatalf("applying a plan that is not open: status %d: %s", code, text)
	}
	r.ok("POST", "/local/practice/apply", map[string]string{"file": file, "target": "gcp"}, nil)
	var job practiceJob
	deadline := time.Now().Add(60 * time.Second)
	for {
		r.ok("GET", "/local/practice/apply", nil, &job)
		if job.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the apply is still running:\n%s", strings.Join(job.Steps, "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job.Status != "ready" {
		t.Fatalf("the apply ended %s: %s\n%s", job.Status, job.Error, strings.Join(job.Steps, "\n"))
	}
	if len(job.Steps) < 4 {
		t.Errorf("the apply showed %d steps: %v", len(job.Steps), job.Steps)
	}
	if n := len(r.p.clustersForTest()); n != 1 {
		t.Fatalf("after the apply there are %d clusters", n)
	}
	var again struct{ Review string }
	text = r.ok("POST", "/local/environment/cloud-review", map[string]string{"file": file, "target": "gcp"}, &again)
	if s := r.status(file); s.Deployment != "none" {
		t.Fatalf("infrastructure alone reads as a deployment: %+v", s)
	}

	var plan struct{ ID string }
	r.ok("POST", "/local/stacks/plan", map[string]string{"stack": "openwork"}, &plan)
	if plan.ID == "" {
		t.Fatal("the services plan has no id")
	}
	r.ok("POST", "/local/stacks/apply", map[string]any{"stack": "openwork", "plan": plan.ID, "understood": true}, nil)
	deadline = time.Now().Add(60 * time.Second)
	var run string
	for {
		run = r.ok("GET", "/local/stacks/run?stack=openwork", nil, nil)
		if !strings.Contains(run, `"running"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the deployment is still running: %s", run)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The replicas come up over the seconds after Helm returns.
	for i := 0; i < 20; i++ {
		_ = r.p.wait(context.Background(), 2*time.Second)
	}
	s := r.status(file)
	if s.Deployment != "deployed" || s.Desired == 0 || s.Ready != s.Desired {
		t.Fatalf("after deploying the services: %+v (%s)", s, run)
	}
	for name, secret := range practiceReferences {
		if name == "OPENWORK_REGISTRY_USERNAME" {
			continue
		}
		if strings.Contains(run, secret) || strings.Contains(text, secret) {
			t.Error("a practice credential reached the page")
		}
	}
	if b, err := os.ReadFile(r.p.stateFile()); err != nil || bytes.Contains(b, []byte("practice-registry-token")) {
		t.Errorf("the practice state file holds a credential, or cannot be read: %v", err)
	}
	r.noRealTool()
}

func (p *practice) clustersForTest() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for k := range p.st.Clusters {
		out = append(out, k)
	}
	return out
}

// The seams that start a real process refuse in practice mode, whoever
// calls them and whatever is on PATH.
func TestPracticeNeverStartsARealTool(t *testing.T) {
	installExec := runInstallCommand
	r := startPractice(t)
	ctx := context.Background()
	if _, err := execTool(ctx, "gcloud", "version"); !errors.Is(err, errPracticeOnly) {
		t.Errorf("the real tool runner: %v", err)
	}
	if _, err := installExec(ctx, nil, "kubectl", "version"); !errors.Is(err, errPracticeOnly) {
		t.Errorf("the real install runner: %v", err)
	}
	if _, err := chartRender(ctx, t.TempDir(), nil); !errors.Is(err, errPracticeOnly) {
		t.Errorf("the chart render: %v", err)
	}
	// A command the simulation does not know is refused and recorded, not run.
	if _, err := toolRun(ctx, "docker", "ps"); err == nil {
		t.Error("a tool the simulation does not have answered")
	}
	if _, err := toolRun(ctx, "kubectl", "frobnicate"); err == nil {
		t.Error("an unknown kubectl command answered")
	}
	if _, err := toolRun(ctx, "helm", "frobnicate"); err == nil {
		t.Error("an unknown helm command answered")
	}
	r.p.mu.Lock()
	missed := len(r.p.missed)
	r.p.missed = nil
	r.p.mu.Unlock()
	if missed != 2 {
		t.Errorf("%d unanswered commands recorded, want 2", missed)
	}
	// What a normal console would deploy for real is refused outright.
	if code, text := r.call("POST", "/local/install/deploy", map[string]any{}); code == http.StatusOK {
		t.Errorf("the install wizard's deploy ran in practice: %s", text)
	}
	if _, err := toolRun(ctx, "kubectl", "config", "get-contexts", "-o", "name"); err != nil {
		t.Errorf("the simulated kubectl: %v", err)
	}
	r.noRealTool()
}

// Every page carries the banner, in words; a normal run's pages do not, and
// have no practice routes.
func TestPracticeBannerOnEveryPage(t *testing.T) {
	// One path for each document the console serves, the dashboard, and a
	// path that is no page.
	pages := []string{"/", "/tour", "/projects", "/projects/new", "/projects/prj_1/plans/a-plan", "/plans", "/projects/prj_1/configuration",
		"/sandboxes/new", "/settings/setup-file", "/providers/setup", "/demos", "/dashboard/", "/no-such-page"}
	for _, page := range pages[:len(pages)-2] {
		if _, ok := consolePage(page); !ok {
			t.Fatalf("%s is not a console page any more: update this list", page)
		}
	}
	look := func(t *testing.T, client *http.Client, base string, want bool) {
		for _, page := range pages {
			res, err := client.Get(base + page)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if want := map[bool]int{false: http.StatusOK, true: http.StatusNotFound}[page == "/no-such-page"]; res.StatusCode != want {
				t.Errorf("%s: status %d, want %d", page, res.StatusCode, want)
				continue
			}
			text := string(b)
			has := strings.Contains(text, `id="practice-banner"`) && strings.Contains(text, "<strong>Practice mode</strong> Nothing here is real.") &&
				strings.Contains(text, `name="differently-practice"`)
			if has != want {
				t.Errorf("%s: practice banner present is %v, want %v", page, has, want)
			}
			if want && strings.Index(text, `id="practice-banner"`) > strings.Index(strings.ToLower(text), "<body")+400 {
				t.Errorf("%s: the banner is not the first thing in the body", page)
			}
			if !want && strings.Contains(strings.ToLower(text), "practice") {
				t.Errorf("%s: a normal page mentions practice", page)
			}
		}
	}
	t.Run("practice", func(t *testing.T) {
		r := startPractice(t)
		look(t, r.client, r.base, true)
		for _, asset := range []string{"/practice.css", "/practice.js"} {
			if code, _ := r.call("GET", asset, nil); code != http.StatusOK {
				t.Errorf("%s: status %d", asset, code)
			}
		}
		var view practiceView
		r.ok("GET", "/local/practice", nil, &view)
		if view.Home != r.p.home {
			t.Errorf("the practice folder shown is %q", view.Home)
		}
	})
	t.Run("normal", func(t *testing.T) {
		t.Setenv(homeEnv, t.TempDir())
		up := newFakeUpstream(t, "key")
		a, base := startLocalConsole(t, settings{URL: up.URL, APIKey: "key"})
		client := signedIn(t, a, base)
		look(t, client, base, false)
		for _, path := range []string{"/local/practice", "/local/practice/apply"} {
			res, err := client.Get(base + path)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusNotFound {
				t.Errorf("%s in a normal run: status %d", path, res.StatusCode)
			}
		}
	})
}

// What practice saves stays in practice, and what a normal run saved is not
// seen there.
func TestPracticeIsApartFromANormalRun(t *testing.T) {
	// A real plan and real settings, saved before practice starts.
	userHome := t.TempDir()
	real := filepath.Join(userHome, ".differently")
	realPlan := filepath.Join(real, "installations", "real-plan", "differently.yaml")
	if err := os.MkdirAll(filepath.Dir(realPlan), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realPlan, []byte("version: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	r := startPractice(t)
	// startPractice gave the run its own home; point it at the one above.
	_ = r
	if !strings.HasPrefix(r.p.home, r.userHome) || filepath.Base(r.p.home) != "practice" {
		t.Fatalf("the practice folder is %s", r.p.home)
	}
	if got := managedInstallationsDir(); got != filepath.Join(r.p.home, "installations") {
		t.Errorf("plans are saved in %s", got)
	}
	if got := configPath(); !strings.HasPrefix(got, r.p.home) {
		t.Errorf("the CLI's settings are read from %s", got)
	}
	project, installation := r.project("Acme support")
	file := r.save(r.customPlan(project, installation, "acme-services"))
	plans := r.ok("GET", "/local/projects/plans", nil, nil)
	if !strings.Contains(plans, "acme-services") || strings.Contains(plans, "real-plan") {
		t.Errorf("plans in practice: %s", plans)
	}
	var review struct{ Digest string }
	r.ok("POST", "/local/environment/review-services", map[string]string{"file": file}, &review)
	r.ok("POST", "/local/environment/deploy-services", map[string]string{"file": file, "digest": review.Digest}, nil)

	r.noRealTool()

	// Start over clears the plans and the simulated cluster's releases.
	r.ok("POST", "/local/practice/reset", map[string]string{}, nil)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("after starting over the plan is still there: %v", err)
	}
	r.p.mu.Lock()
	releases, signedIn := len(r.p.st.Releases), len(r.p.st.SignedIn)
	r.p.mu.Unlock()
	if releases != 0 || signedIn != 0 {
		t.Errorf("after starting over: %d releases, %d sign-ins", releases, signedIn)
	}
	r.save(r.customPlan(project, installation, "acme-services"))

	// The same machine, without --practice: its own folder, no simulation.
	home := r.p.home
	t.Run("a normal run afterwards", func(t *testing.T) {
		old := practiceRun
		practiceRun = nil
		os.Unsetenv(homeEnv)
		defer func() { practiceRun = old; os.Setenv(homeEnv, home) }()
		if got := differentlyHome(); got != filepath.Join(r.userHome, ".differently") {
			t.Fatalf("a normal run's folder is %s", got)
		}
		if got := configPath(); strings.HasPrefix(got, home) {
			t.Errorf("a normal run reads its settings from the practice folder: %s", got)
		}
		entries, _ := os.ReadDir(managedInstallationsDir())
		if len(entries) != 0 {
			t.Errorf("a normal run sees %d plans saved in practice", len(entries))
		}
		if _, err := os.Stat(filepath.Join(differentlyHome(), "practice.json")); err == nil {
			t.Error("simulated state is in a normal run's folder")
		}
	})
}

// The simulation's state survives a restart of the command, so a person
// can stop and carry on.
func TestPracticeStateIsKeptBetweenRuns(t *testing.T) {
	home := filepath.Join(t.TempDir(), "practice")
	p := newPractice(home)
	p.signIn("azure")
	p.mu.Lock()
	p.st.Scenario.NeverReady = true
	p.saveLocked()
	p.mu.Unlock()
	again := newPractice(home)
	if v := again.view(); !v.SignedIn["azure"] || v.SignedIn["gcp"] || !v.Scenario.NeverReady {
		t.Errorf("after a restart: %+v", v)
	}
	if err := os.WriteFile(again.stateFile(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := newPractice(home).view(); v.SignedIn["azure"] {
		t.Errorf("a damaged state file was read: %+v", v)
	}
}

// The other two clouds: a cluster planned, applied from the page and
// connected, with no command the simulation cannot answer.
func TestPracticeInfrastructureOnAzureAndAWS(t *testing.T) {
	for _, tc := range []struct{ cloud, account, location string }{
		{"azure", practiceSubscription, "eastus"},
		{"aws", practiceAWSAccount, "us-east-1"},
	} {
		t.Run(tc.cloud, func(t *testing.T) {
			r := startPractice(t)
			project, installation := r.project("Acme support")
			r.ok("POST", "/local/practice/sign-in", map[string]any{"cloud": tc.cloud}, nil)
			plan := r.customPlan(project, installation, "acme-"+tc.cloud)
			plan["destination"], plan["context"], plan["account"], plan["location"] = tc.cloud, "", tc.account, tc.location
			file := r.save(plan)
			var first struct {
				Actions int
				Problem string
			}
			r.ok("POST", "/local/environment/cloud-review", map[string]string{"file": file, "target": tc.cloud}, &first)
			if first.Problem != "" || first.Actions == 0 {
				t.Fatalf("the review: %+v", first)
			}
			r.ok("POST", "/local/practice/apply", map[string]string{"file": file, "target": tc.cloud}, nil)
			var job practiceJob
			deadline := time.Now().Add(60 * time.Second)
			for {
				r.ok("GET", "/local/practice/apply", nil, &job)
				if job.Status != "running" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the apply is still running:\n%s", strings.Join(job.Steps, "\n"))
				}
				time.Sleep(20 * time.Millisecond)
			}
			if job.Status != "ready" {
				t.Fatalf("the apply ended %s: %s\n%s", job.Status, job.Error, strings.Join(job.Steps, "\n"))
			}
			if n := len(r.p.clustersForTest()); n != 1 {
				t.Fatalf("after the apply there are %d clusters", n)
			}
			var review struct{ Digest string }
			r.ok("POST", "/local/environment/review-services", map[string]string{"file": file}, &review)
			r.ok("POST", "/local/environment/deploy-services", map[string]string{"file": file, "digest": review.Digest}, nil)
			if s := r.status(file); s.Deployment != "deployed" || s.Ready != 2 {
				t.Fatalf("after the deployment: %+v", s)
			}
			r.noRealTool()
		})
	}
}

// A simulated tool reads and writes only inside the practice folder and the
// temporary folder, whatever path its arguments name.
func TestPracticeToolsKeepToTheirFolders(t *testing.T) {
	r := startPractice(t)
	// The test's home is itself a temporary folder, so narrow what counts as one.
	old := practiceTempDir
	practiceTempDir = func() string { return filepath.Join(r.userHome, "tmp") }
	defer func() { practiceTempDir = old }()
	outside := filepath.Join(r.userHome, "elsewhere")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := toolRun(ctx, "helm", "pull", "oci://example.test/charts/app", "--version", "1.0.0", "--untar", "--untardir", outside); err == nil {
		t.Error("the simulated helm pulled a chart outside the practice folder")
	}
	_, _ = toolRun(ctx, "helm", "registry", "login", "example.test", "--registry-config", filepath.Join(outside, "config.json"))
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("a simulated tool wrote %d files outside its folders", len(entries))
	}
	inside := filepath.Join(r.p.home, "cache", "charts")
	if _, err := toolRun(ctx, "helm", "pull", "oci://example.test/charts/app", "--version", "1.0.0", "--untar", "--untardir", inside); err != nil {
		t.Errorf("pulling into the practice folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(inside, "app", "Chart.yaml")); err != nil {
		t.Errorf("the pulled chart: %v", err)
	}
	for _, name := range []string{filepath.Join(r.p.home, "..", "x"), "/etc/passwd", ""} {
		if _, ok := practiceFile(name); ok {
			t.Errorf("%q counts as inside the practice folders", name)
		}
	}
}

// Practice answers helm history as Helm does, with a number and a time for
// each revision, so the project page names a release the way it would on a
// real cluster.
func TestPracticeNumbersItsRevisions(t *testing.T) {
	r := startPractice(t)
	project, installation := r.project("Acme support")
	file := r.save(r.customPlan(project, installation, "acme-services"))
	deploy := func() {
		t.Helper()
		var review struct{ Digest string }
		r.ok("POST", "/local/environment/review-services", map[string]string{"file": file}, &review)
		r.ok("POST", "/local/environment/deploy-services", map[string]string{"file": file, "digest": review.Digest}, nil)
	}
	read := func() (page struct {
		Status struct {
			Headline  struct{ Text string }
			Latest    *pageRevision
			Running   *pageRevision
			Revisions []pageRevision
		}
		Activity []activityEvent
	}) {
		t.Helper()
		r.ok("GET", "/local/projects/page?project="+url.QueryEscape(project), nil, &page)
		return page
	}
	deploy()
	page := read()
	if page.Status.Latest == nil || page.Status.Latest.Revision != 1 || page.Status.Latest.Updated.IsZero() || page.Status.Running == nil || page.Status.Running.Revision != 1 {
		t.Fatalf("after the first deployment: latest %+v, running %+v, want revision 1 with its time", page.Status.Latest, page.Status.Running)
	}
	// An update, as the console's own would run it.
	r.p.mu.Lock()
	first := *r.p.st.Releases[0]
	r.p.mu.Unlock()
	if _, err := toolRun(context.Background(), "helm", "upgrade", first.Name, first.Chart, "--kube-context", first.Context, "--namespace", first.Namespace, "--version", "9.9.9"); err != nil {
		t.Fatalf("the update: %v", err)
	}
	page = read()
	if len(page.Status.Revisions) != 2 || page.Status.Latest.Revision != 2 || page.Status.Running.Revision != 2 || page.Status.Revisions[1].Status != "superseded" {
		t.Fatalf("after the second: %+v, want revision 2 deployed over a superseded revision 1", page.Status.Revisions)
	}
	deployed := 0
	for _, e := range page.Activity {
		if e.Kind != "deployment" {
			continue
		}
		deployed++
		if e.Revision == 0 || strings.HasSuffix(e.Title, "version ") {
			t.Errorf("a deployment in Activity has no revision: %+v", e)
		}
	}
	if deployed != 2 {
		t.Errorf("Activity records %d deployments, want 2: %+v", deployed, page.Activity)
	}
	r.noRealTool()
}

// AWS has one account per sign-in: setup reads it from the CLI, as it reads
// a Google Cloud project or an Azure subscription.
func TestPracticeSetupReadsTheAWSAccount(t *testing.T) {
	r := startPractice(t)
	var host installHost
	r.ok("GET", "/local/environment/access?cloud=aws", nil, &host)
	if !host.Installed || host.SignedIn || host.Account != "" {
		t.Fatalf("before any sign-in: %+v", host)
	}
	r.ok("POST", "/local/install/login/aws", map[string]string{}, nil)
	deadline := time.Now().Add(5 * time.Second)
	for !r.p.view().SignedIn["aws"] {
		if time.Now().After(deadline) {
			t.Fatal("the sign-in to AWS did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	host = installHost{}
	r.ok("GET", "/local/environment/access?cloud=aws", nil, &host)
	if !host.SignedIn || host.Account != practiceAWSAccount {
		t.Fatalf("the signed-in AWS account: %+v", host)
	}
	r.noRealTool()
}
