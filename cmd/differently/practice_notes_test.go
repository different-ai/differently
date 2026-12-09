package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// What practice says of the notes example is what the real check says of
// it: the chart this build carries is rendered by the real Helm and
// checked, and the record must be that, byte for byte. A change to the
// chart, its description or the check fails here until the record is
// written again.
func TestPracticeNotesCheckIsTheRealOne(t *testing.T) {
	needHelm(t)
	dir := t.TempDir()
	if err := writePracticeNotes(dir); err != nil {
		t.Fatal(err)
	}
	r, err := chart.Check(context.Background(), chart.Options{Dir: filepath.Join(dir, practiceNotesDir), Render: chart.Helm})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Met {
		t.Fatalf("the notes example does not meet the contract: %+v", r.Items)
	}
	got, err := recordCheck(r)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(practiceNotesCheckFile, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(got, practiceNotesRecord) {
		t.Fatalf("%s is not the check of examples/stacks/notes any more (rerun with DIFFERENTLY_UPDATE_GOLDEN=1, then read the diff)", practiceNotesCheckFile)
	}
}

// The record's widest render is the one the chart package's own golden
// keeps (internal/chart/testdata/portable/notes.json): the two are one
// check.
func TestPracticeNotesRecordHoldsTheChartPackagesGolden(t *testing.T) {
	want, err := os.ReadFile("../../internal/chart/testdata/portable/notes.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := practiceNotesCheck("", &chart.Selection{Profile: "evaluation"})
	if err != nil {
		t.Fatal(err)
	}
	form := r.Portable["profile evaluation and parts runner"]
	if form == nil {
		t.Fatalf("the record has no widest render: %v", r.Renders)
	}
	got, err := json.MarshalIndent(form, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Error("the record's widest render differs from internal/chart/testdata/portable/notes.json")
	}
	// What the practice plan deploys is the application without the part
	// that needs sandboxes: that render is on record too, it is the one
	// the check answers with for such a stack, and every container
	// service runs it.
	if r.StackRender != "profile evaluation" || r.Portable[r.StackRender] == nil {
		t.Errorf("the record has no render of the application alone: %q of %v", r.StackRender, r.Renders)
	}
	for _, n := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
		if !r.StackFit(n).Runs {
			t.Errorf("%s: %+v", n, r.StackFit(n))
		}
	}
	// With the part on, the record answers for that render.
	if with, _ := practiceNotesCheck("", &chart.Selection{Profile: "small", Parts: []string{"runner"}}); with.StackRender != "profile small and parts runner" {
		t.Errorf("the stack's render with the runner part: %q", with.StackRender)
	}
}

// applyPractice runs the practice apply of a target's infrastructure and
// waits for it.
func (r *practiceRig) applyPractice(file, target string) {
	r.t.Helper()
	r.ok("POST", "/local/practice/apply", map[string]string{"file": file, "target": target}, nil)
	var job practiceJob
	deadline := time.Now().Add(60 * time.Second)
	for {
		r.ok("GET", "/local/practice/apply", nil, &job)
		if job.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the apply is still running:\n%s", strings.Join(job.Steps, "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job.Status != "ready" {
		r.t.Fatalf("the apply ended %s: %s\n%s", job.Status, job.Error, strings.Join(job.Steps, "\n"))
	}
}

// deployStack reviews and applies one stack from the page and waits for
// the run to end; it returns what the run said.
func (r *practiceRig) deployStack(stack string) string {
	r.t.Helper()
	var plan struct{ ID string }
	r.ok("POST", "/local/stacks/plan", map[string]string{"stack": stack}, &plan)
	if plan.ID == "" {
		r.t.Fatal("the review has no id")
	}
	r.ok("POST", "/local/stacks/apply", map[string]any{"stack": stack, "plan": plan.ID, "understood": true}, nil)
	deadline := time.Now().Add(60 * time.Second)
	for {
		run := r.ok("GET", "/local/stacks/run?stack="+stack, nil, nil)
		if !strings.Contains(run, `"running"`) {
			return run
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the deployment is still running: %s", run)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *practiceRig) notesPlan(project, installation, name, cloud, account, location string) map[string]any {
	return map[string]any{"projectId": project, "installation": installation, "name": name, "preset": practiceNotesPreset, "destination": cloud,
		"computers": false, "chartDir": "", "address": "", "context": "", "account": account, "location": location, "adminEmail": "",
		"database": "managed", "cache": "off"}
}

// A practice project from the notes example runs on its cloud's container
// service: the place is offered because the chart's check is on record, the
// review and the apply go through the same code as a normal run, and the
// project's pages read what practice deployed. Nothing real is started.
func TestPracticeNotesOnAContainerService(t *testing.T) {
	for _, c := range []struct {
		cloud, account, location string
		service                  platform.Name
		kind                     string
		// before is the platform's own refusal while the target has no
		// network; after is "" where the infrastructure apply ends it.
		before, after string
	}{
		{"aws", practiceAWSAccount, "us-east-1", platform.ECS, "ECS service",
			"target aws has no network yet. Run differently cloud apply for it first", ""},
		{"gcp", practiceProject, "us-central1", platform.CloudRun, "Cloud Run service",
			"target gcp has no network recorded for Cloud Run's Direct VPC egress. Run differently cloud apply for target gcp first", ""},
		// On Azure a target with a cluster has no subnet for Container
		// Apps: only a target without one gets it (renderAKSTargetNetwork),
		// and this plan has a cluster, as every plan setup writes. The
		// product refuses there after cloud apply too, so practice does,
		// in the same words. When the cluster's network gains the subnet,
		// practiceOutputs gains container_apps_subnet_id and after is "".
		{"azure", practiceSubscription, "eastus", platform.ContainerApps, "container app",
			"target azure has no Container Apps subnet in its network yet", "target azure has no Container Apps subnet in its network yet"},
	} {
		t.Run(c.cloud, func(t *testing.T) {
			r := startPractice(t)
			project, installation := r.project("Notes")
			r.ok("POST", "/local/practice/sign-in", map[string]any{"cloud": c.cloud}, nil)
			file := r.save(r.notesPlan(project, installation, "acme-notes", c.cloud, c.account, c.location))
			if !isPracticeNotes(filepath.Join(filepath.Dir(file), practiceNotesDir)) {
				t.Fatal("the example chart is not beside the plan")
			}

			// The container service is offered, and nothing refuses it.
			st, _ := getStacks(t, r.client, r.base)
			if len(st.Stacks) != 1 || st.Stacks[0].Setup == nil {
				t.Fatalf("stacks: %+v", st)
			}
			var offered bool
			for _, p := range st.Stacks[0].Setup.Places {
				if p.Value == string(c.service) {
					offered = p.Off == ""
				}
			}
			if !offered {
				t.Fatalf("%s is not offered: %+v", c.service, st.Stacks[0].Setup.Places)
			}
			code, text, st := setStack(t, r.client, r.base, practiceNotesPreset, st, []string{"runsOn"}, string(c.service))
			if code != 200 {
				t.Fatalf("runsOn: status %d: %s", code, text)
			}

			// A container service runs nothing before the target's network
			// is there: the platform's own read of it refuses, in its own
			// words, as in a normal run.
			if code, text := r.call("POST", "/local/stacks/plan", map[string]string{"stack": practiceNotesPreset}); !strings.Contains(text, c.before) {
				t.Fatalf("the review before the infrastructure: status %d: %s", code, text)
			}
			// The page offers the infrastructure review first, and the
			// stack's once the apply has connected this machine.
			connected := func() bool {
				var s struct{ Connected bool }
				r.ok("GET", "/local/projects/plan-status?file="+url.QueryEscape(file), nil, &s)
				return s.Connected
			}
			if connected() {
				t.Fatal("the plan reads as connected before its infrastructure exists")
			}
			r.applyPractice(file, c.cloud)
			if s := r.status(file); s.Deployment != "none" {
				t.Fatalf("infrastructure alone reads as a deployment: %+v", s)
			}
			if !connected() {
				t.Fatal("the plan does not read as connected after the infrastructure apply")
			}
			if c.after != "" {
				if code, text := r.call("POST", "/local/stacks/plan", map[string]string{"stack": practiceNotesPreset}); !strings.Contains(text, c.after) {
					t.Fatalf("the review after the infrastructure: status %d: %s", code, text)
				}
				r.noRealTool()
				return
			}

			run := r.deployStack(practiceNotesPreset)
			s := r.status(file)
			if s.Deployment != "deployed" || s.Desired != 1 || s.Ready != 1 {
				t.Fatalf("after deploying: %+v (%s)", s, run)
			}
			var page struct {
				RunsOn struct{ Platform string } `json:"runsOn"`
				Status struct{ Platform string } `json:"status"`
			}
			body := r.ok("GET", "/local/projects/page?project="+project, nil, &page)
			if page.RunsOn.Platform != string(c.service) || page.Status.Platform != c.service.Title() {
				t.Errorf("the page says it runs on %q (%q)", page.RunsOn.Platform, page.Status.Platform)
			}
			// The project is the example's, in its own words, and the
			// example starts no sandbox.
			if want := "This project runs the notes example, a small web app. It stores application data in MySQL."; !strings.Contains(body, want) || strings.Contains(body, "OpenWork") {
				t.Errorf("the project's summary is not %q, or the page names OpenWork: %s", want, body)
			}
			// What runs is the application alone: the part that needs
			// sandboxes is off, and its service is not made up.
			if !strings.Contains(body, c.kind) || !strings.Contains(body, "notes-web") || strings.Contains(body, "notes-runner") {
				t.Errorf("the page does not show the %s notes-web alone: %s", c.kind, body)
			}

			// The practice options reach the container service too.
			r.ok("POST", "/local/practice/scenario", map[string]any{"failDeploy": true}, nil)
			held := practicePlatformFor(c.service).(*practiceService)
			err := held.Apply(context.Background(), &stackWork{name: practiceNotesPreset, chartVersion: "9.9.9"})
			if err == nil || !strings.Contains(err.Error(), "simulated") {
				t.Errorf("a deployment the practice option fails: %v", err)
			}
			if rel, _ := held.Installed(context.Background(), stackPlace{Stack: practiceNotesPreset}, ""); rel == nil || rel.status != "failed" || rel.version != practiceNotesVersion() || rel.attempt != "9.9.9" {
				t.Errorf("after a failed update: %+v", rel)
			}

			// And what is deployed is there when the console starts again.
			again := newPractice(r.p.home)
			if rel, _ := again.platforms[c.service].Installed(context.Background(), stackPlace{Stack: practiceNotesPreset}, ""); rel == nil || rel.version != practiceNotesVersion() {
				t.Errorf("after a restart: %+v", rel)
			}
			r.noRealTool()
		})
	}
}

// OpenWork's chart is not in this repository, so practice has no check of
// it: its container service stays greyed, with the reason and the way
// forward in the one shape every refused choice has.
func TestPracticeGreysAContainerServiceForAnUncheckedChart(t *testing.T) {
	r := startPractice(t)
	project, installation := r.project("Acme support")
	r.ok("POST", "/local/practice/sign-in", map[string]any{"cloud": "aws"}, nil)
	r.save(map[string]any{"projectId": project, "installation": installation, "name": "acme-openwork", "preset": "openwork", "destination": "aws",
		"computers": false, "chartDir": "", "address": "", "context": "", "account": practiceAWSAccount, "location": "us-east-1",
		"adminEmail": "me@example.com", "database": "managed", "cache": "off"})
	st, _ := getStacks(t, r.client, r.base)
	if len(st.Stacks) != 1 || st.Stacks[0].Setup == nil {
		t.Fatalf("stacks: %+v", st)
	}
	var place *consoleSetupPlace
	for i, p := range st.Stacks[0].Setup.Places {
		if p.Value == string(platform.ECS) {
			place = &st.Stacks[0].Setup.Places[i]
		}
	}
	if place == nil || place.Off != "Not in practice: practice has no copy of this chart to check." ||
		place.Change != "The notes example shows it here; a real run checks the chart." {
		t.Fatalf("ECS for OpenWork in practice: %+v", place)
	}
	if code, text, _ := setStack(t, r.client, r.base, "openwork", st, []string{"runsOn"}, "ecs"); code == 200 {
		t.Errorf("runsOn: ecs was written for a chart practice did not check: %s", text)
	}
}

// The notes template and the in-memory platform belong to a practice run
// of the local console alone. Outside one the planner knows no such
// template, a saved plan of it is not read back, and diff, apply, update
// and status get this build's real platforms: stackPlatformFor, which all
// four go through, hands out stackPlatforms and nothing else.
func TestOnlyAPracticeRunGetsTheInMemoryPlatform(t *testing.T) {
	if practiceRun != nil {
		t.Fatal("a practice run is on outside a practice test")
	}
	for _, n := range platform.All {
		if practicePlatformFor(n) != nil {
			t.Errorf("%s: a practice platform outside practice", n)
		}
		got, err := stackPlatformFor(platform.Choice{Platform: n, Why: "runsOn"})
		if err != nil {
			t.Fatal(err)
		}
		if got != stackPlatforms[n] {
			t.Errorf("%s: stackPlatformFor gave %T, not this build's platform", n, got)
		}
		if _, fake := got.(*fakePlatform); fake {
			t.Errorf("%s: this build's platform is the in-memory one", n)
		}
		if _, held := got.(*practiceService); held {
			t.Errorf("%s: this build's platform is practice's", n)
		}
	}
	if _, err := planEnvironment(environmentRequest{Preset: practiceNotesPreset, Name: "acme-notes", Destination: "aws", Account: practiceAWSAccount, Location: "us-east-1", Database: "managed"}); err == nil || err.Error() != "choose an environment preset" {
		t.Errorf("the notes template outside practice: %v", err)
	}
	if setupSteps([]string{practiceNotesPreset}) || setupSteps([]string{practiceNotesPreset, "provider"}) {
		t.Error("project setup has a notes start outside practice")
	}

	// Practice is turned on in one place, by one command: no environment
	// variable, flag of another command or setup file reaches it.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			code := strings.TrimSpace(line)
			if strings.HasPrefix(code, "//") {
				continue
			}
			at := fmt.Sprintf("%s:%d", name, i+1)
			if strings.Contains(code, "enablePractice(") && !strings.HasPrefix(code, "func enablePractice(") && name != "console.go" {
				t.Errorf("%s turns practice on; only `differently console --practice` may", at)
			}
			if (strings.Contains(code, "practiceRun = ") || strings.Contains(code, "practiceRun, ")) && name != "practice.go" {
				t.Errorf("%s sets the practice run; only enablePractice may", at)
			}
			if strings.Contains(code, "practicePlatformFor(") && !strings.HasPrefix(code, "func practicePlatformFor(") &&
				name != "stack_platform.go" && name != "console_project_service.go" {
				t.Errorf("%s asks for a practice platform; only stackPlatformFor and the project page's read may", at)
			}
			if strings.Contains(code, ".platforms[") && name != "practice_services.go" {
				t.Errorf("%s reads the practice run's platforms; only practicePlatformFor may", at)
			}
		}
	}
}

// The saved plan of the notes example is read back only in practice, and
// only while the chart beside it is the example as this build carries it.
func TestPracticeNotesPlanIsReadBackOnlyAsTheExample(t *testing.T) {
	r := startPractice(t)
	project, installation := r.project("Notes")
	r.ok("POST", "/local/practice/sign-in", map[string]any{"cloud": "aws"}, nil)
	file := r.save(r.notesPlan(project, installation, "acme-notes", "aws", practiceAWSAccount, "us-east-1"))
	p := savedEnvironment(file)
	if p == nil || p.Preset != practiceNotesPreset || p.Database != "managed" || p.Cloud != "aws" || p.Version != practiceNotesVersion() {
		t.Fatalf("the saved plan: %+v", p)
	}
	if o := p.Outline; o != nil {
		t.Fatalf("savedEnvironment gave an outline: %+v", o)
	}
	// An edited chart is another chart: practice checked nothing of it.
	values := filepath.Join(filepath.Dir(file), practiceNotesDir, "values.yaml")
	b, err := os.ReadFile(values)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(values, append(b, []byte("\n# edited\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if p := savedEnvironment(file); p != nil {
		t.Errorf("a plan with an edited chart is read back as the example: %+v", p)
	}
	report, err := practiceChartCheck(context.Background(), chart.Options{Dir: filepath.Dir(values)})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Platforms) != 0 || len(report.Portable) != 0 {
		t.Errorf("an edited chart got the example's check: %+v", report.Platforms)
	}
}
