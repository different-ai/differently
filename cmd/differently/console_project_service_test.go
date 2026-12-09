package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
)

// ecsAccount answers the aws CLI the way an AWS account holding a stack on
// ECS does: the release record in the target's state bucket, each
// service's tasks, and the sign-in. record and services are read at each
// call, so a test changes what is deployed between looks. Any other tool
// is refused and noted: the page must not ask kubectl or Helm.
type ecsAccount struct {
	record, services string
	// health is what the target's health job wrote of the stack: "" when
	// it wrote nothing.
	health   string
	signedIn bool
	others   []string
}

func newECSAccount(t *testing.T) *ecsAccount {
	t.Helper()
	f := &ecsAccount{signedIn: true}
	run, look := toolRun, toolLook
	t.Cleanup(func() { toolRun, toolLook = run, look })
	toolLook = func(name string) (string, error) {
		if name == "aws" {
			return "/fake/aws", nil
		}
		return "", errors.New("not installed")
	}
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		line := name + " " + strings.Join(args, " ")
		switch {
		case name != "aws":
		case strings.HasPrefix(line, "aws s3 cp s3://") && strings.Contains(line, "/stacks/openwork/ecs-release.json - "):
			if strings.HasPrefix(f.record, "ERR:") {
				return "", errors.New(strings.TrimPrefix(f.record, "ERR:"))
			}
			return f.record, nil
		case strings.HasPrefix(line, "aws s3 cp s3://") && strings.Contains(line, "/stacks/openwork/health.json - "):
			if f.health == "" {
				return "", errors.New(strings.TrimPrefix(ecsNotFound, "ERR:"))
			}
			return f.health, nil
		case strings.HasPrefix(line, "aws ecs describe-services --cluster shared-apps --services "):
			return f.services, nil
		case strings.HasPrefix(line, "aws sts get-caller-identity"):
			if !f.signedIn {
				return "", errors.New("Unable to locate credentials")
			}
			return "123456789012", nil
		}
		f.others = append(f.others, line)
		return "", errors.New("fake: no answer for " + line)
	}
	return f
}

// healthJobWrote is a record the target's health job wrote of the stack
// openwork, ago before now.
func healthJobWrote(t *testing.T, ago time.Duration, refused string, services ...serviceHealth) string {
	t.Helper()
	b, err := json.Marshal(healthRecord{Format: 1, Stack: "openwork", Checked: time.Now().UTC().Add(-ago).Format(time.RFC3339),
		Release: "0.18.75", EveryMinutes: 15, Services: services, Refused: refused})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const ecsNotFound = "ERR:fatal error: An error occurred (404) when calling the HeadObject operation: Not Found"

func activityTitles(events []activityEvent) []string {
	var out []string
	for _, e := range events {
		if e.Kind != "plan" {
			out = append(out, e.Source+": "+e.Title)
		}
	}
	return out
}

// The project page reads a stack on ECS from its release record and its
// services' tasks: the status, the release running and the one tried, the
// application's state and a timeline of what this machine saw, without
// asking kubectl or Helm.
func TestProjectPageReadsAStackOnECS(t *testing.T) {
	a, _, _ := ecsPlanFixture(t, false)
	aws := newECSAccount(t)
	aws.record = `{"version":"0.18.75","attempt":"0.18.75","status":"deployed","services":{"web":"openwork-web","worker":"openwork-worker"},"at":"2026-12-07T10:00:00Z"}`
	aws.services = `[["openwork-web",2,2],["openwork-worker",1,1]]`

	page := a.projectPage(context.Background(), "prj_one")
	st := page.Status
	if st.Deployment != "deployed" || st.Ready != 3 || st.Desired != 3 || st.Headline != (pageState{"good", "Running version 0.18.75: 3 of 3 tasks running."}) {
		t.Fatalf("status = %+v", st)
	}
	if st.Latest == nil || st.Latest.Version != "0.18.75" || st.Latest.Revision != 0 || st.Running == nil || st.Running.Version != "0.18.75" {
		t.Errorf("latest %+v, running %+v", st.Latest, st.Running)
	}
	app := pageComponentByID(t, page, "app")
	if app.State != (pageState{"good", "Running · 3 of 3 tasks running"}) || len(app.Workloads) != 2 || app.Workloads[0].Kind != "ECS service" {
		t.Errorf("app = %+v", app)
	}
	if got := strings.Join(activityTitles(page.Activity), " | "); got != "Amazon ECS: Deployed · version 0.18.75" {
		t.Errorf("timeline = %s", got)
	}
	if !page.Environment.Locked || page.Environment.Line != "Deployed to AWS · us-east-1" {
		t.Errorf("environment = %+v", page.Environment)
	}
	if page.Pending == nil || page.Pending.State != "matches" || page.Pending.Text != "The saved plan matches version 0.18.75, which is running." {
		t.Errorf("pending = %+v", page.Pending)
	}
	if !strings.HasPrefix(page.Costs.DeployedNote, "The plan as it was saved when version 0.18.75 was first seen deployed") || page.Costs.Deployed == nil {
		t.Errorf("deployed costs: %q %+v", page.Costs.DeployedNote, page.Costs.Deployed)
	}

	// The same record seen again adds nothing to the timeline.
	page = a.projectPage(context.Background(), "prj_one")
	if n := len(activityTitles(page.Activity)); n != 1 {
		t.Errorf("a second look recorded the deployment again: %v", activityTitles(page.Activity))
	}

	// An update that did not take over: the version before keeps serving.
	aws.record = `{"version":"0.18.75","attempt":"0.18.76","status":"failed","services":{"web":"openwork-web","worker":"openwork-worker"},"previous":{"web":"arn:aws:ecs:us-east-1:123456789012:task-definition/openwork-web:1"},"at":"2026-12-07T11:00:00Z"}`
	page = a.projectPage(context.Background(), "prj_one")
	st = page.Status
	if st.Headline != (pageState{"bad", "Update failed at version 0.18.76. Version 0.18.75 is still the running release: 3 of 3 tasks running."}) {
		t.Errorf("headline = %+v", st.Headline)
	}
	if st.Running == nil || st.Running.Version != "0.18.75" || st.Latest.Version != "0.18.76" {
		t.Errorf("latest %+v, running %+v", st.Latest, st.Running)
	}
	var last activityEvent
	for _, e := range page.Activity {
		if e.Kind == "deployment" {
			last = e
			break
		}
	}
	if last.Title != "Update failed · version 0.18.76" || last.Detail != "Version 0.18.76 did not take over, and version 0.18.75 kept serving." || last.Version != "0.18.76" {
		t.Errorf("newest event = %+v", last)
	}

	// Removed: the record is gone, and the project stays where it ran.
	aws.record = ecsNotFound
	page = a.projectPage(context.Background(), "prj_one")
	if page.Status.Deployment != "none" || page.Activity[0].Title != "Release removed" || page.Activity[0].Detail != "Nothing of the stack is deployed on Amazon ECS any more." {
		t.Errorf("after removal: %+v, newest %+v", page.Status, page.Activity[0])
	}
	if !page.Environment.Locked {
		t.Error("a project deployed once stays where it ran")
	}
	if len(aws.others) > 0 {
		t.Errorf("the page asked other tools: %v", aws.others)
	}
}

// Where a stack on ECS runs can change until something was deployed there,
// and stays fixed while whether it was cannot be read.
func TestProjectOnECSLocksWhereItRunsOnceDeployed(t *testing.T) {
	a, _, post := ecsPlanFixture(t, false)
	aws := newECSAccount(t)
	aws.record = "ERR:An error occurred (NoSuchBucket) when calling the GetObject operation: The specified bucket does not exist"

	page := a.projectPage(context.Background(), "prj_one")
	if page.Status.Deployment != "none" || page.Environment.Locked || page.Environment.Line != "Planned for AWS · us-east-1" {
		t.Fatalf("nothing deployed: %+v %+v", page.Status, page.Environment)
	}
	if code, msg := post("/local/projects/where", map[string]string{"project": "prj_one", "account": "123456789012", "location": "us-east-1"}); code == 409 {
		t.Errorf("nothing is deployed, yet where it runs is fixed: %s", msg)
	}

	// Signed out: whether it was deployed is not known, so it stays put.
	aws.record, aws.signedIn = "ERR:An error occurred (ExpiredToken) when calling the GetObject operation", false
	page = a.projectPage(context.Background(), "prj_one")
	st := page.Status
	if st.Deployment != "unknown" || st.SignIn != "aws" || st.Headline.Text != "Couldn't check. Sign in to AWS to read Amazon ECS on AWS Fargate." {
		t.Errorf("status = %+v", st)
	}
	if !page.Environment.Locked || !strings.Contains(page.Environment.LockedWhy, "could not be read") || page.Environment.Line != "Planned for AWS · us-east-1 · what runs there could not be read" {
		t.Errorf("environment = %+v", page.Environment)
	}
	if code, _ := post("/local/projects/where", map[string]string{"project": "prj_one", "account": "123456789012", "location": "us-west-2"}); code != 409 {
		t.Errorf("moving a project whose deployment cannot be read answered %d", code)
	}
	if len(aws.others) > 0 {
		t.Errorf("the page asked other tools: %v", aws.others)
	}
}

// The Health tab of a stack on ECS counts each service's running tasks
// against what it asks for, says what it does not read, and shows the aws
// commands it read with.
func TestHealthOfAStackOnECS(t *testing.T) {
	a, _, _ := ecsPlanFixture(t, false)
	aws := newECSAccount(t)
	aws.record = `{"version":"0.18.75","attempt":"0.18.75","status":"deployed","services":{"web":"openwork-web","worker":"openwork-worker"},"at":"2026-12-07T10:00:00Z"}`
	aws.services = `[["openwork-web",1,2],["openwork-worker",1,1]]`
	// The Health tab reads the plan as the console lists it.
	p := a.projectPlans(context.Background(), "prj_one")[0].environmentPlan

	h := a.projectHealth(context.Background(), "shop", p)
	if h.Platform != "Amazon ECS on AWS Fargate" || h.Level != "strain" || len(h.Components) != 1 {
		t.Fatalf("health = %+v", h)
	}
	c := h.Components[0]
	if c.ID != "app" || c.Ready != 2 || c.Desired != 3 || len(c.Services) != 2 || c.Services[0].State != (pageState{"warn", "Not all running"}) {
		t.Errorf("component = %+v", c)
	}
	if !strings.HasSuffix(h.Verdict.Text, "has 1 of the 2 tasks of its service openwork-web running.") || h.NextComponent != "" {
		t.Errorf("verdict %q, next component %q", h.Verdict.Text, h.NextComponent)
	}
	if len(h.Commands) != 2 || !strings.HasPrefix(h.Commands[0], "aws s3 cp s3://") || h.Commands[1] != "aws ecs describe-services --cluster shared-apps --services openwork-web openwork-worker --region us-east-1" {
		t.Errorf("commands = %q", h.Commands)
	}
	var gaps []string
	for _, g := range h.NotMeasured {
		gaps = append(gaps, g.Title)
	}
	if !strings.Contains(strings.Join(gaps, ","), "CPU and memory in use") || len(h.Nodes) != 0 {
		t.Errorf("not measured %v, nodes %+v", gaps, h.Nodes)
	}

	// Beside what it reads now, the tab says what the target's health job
	// last wrote: nothing yet, then what it read.
	if h.Job == nil || h.Job.Tone != "idle" || h.Job.Text != "No reading yet from the health job of target aws, which writes one every 15 minutes once differently apply has made it." {
		t.Errorf("job = %+v", h.Job)
	}
	aws.health = healthJobWrote(t, 5*time.Minute, "", serviceHealth{Name: "openwork-web", Ready: 1, Desired: 2}, serviceHealth{Name: "openwork-worker", Ready: 1, Desired: 1})
	if h := a.projectHealth(context.Background(), "shop", p); h.Job == nil || *h.Job != (pageState{"warn", "Not healthy: openwork-web (1 of 2 ready). Read by the health job 5 minutes ago."}) {
		t.Errorf("job = %+v", h.Job)
	}

	aws.services = `[["openwork-web",2,2],["openwork-worker",1,1]]`
	aws.health = healthJobWrote(t, 5*time.Minute, "", serviceHealth{Name: "openwork-web", Ready: 2, Desired: 2}, serviceHealth{Name: "openwork-worker", Ready: 1, Desired: 1})
	if h := a.projectHealth(context.Background(), "shop", p); h.Level != "healthy" || h.Verdict.Text != "Healthy: every service runs all the tasks it asks for." {
		t.Errorf("all running: %+v", h.Verdict)
	} else if h.Job == nil || *h.Job != (pageState{"good", "Healthy: 2 services, all ready. Read by the health job 5 minutes ago."}) {
		t.Errorf("job = %+v", h.Job)
	}
	aws.services = `[["openwork-web",0,2],["openwork-worker",1,1]]`
	if h := a.projectHealth(context.Background(), "shop", p); h.Level != "failing" || h.Components[0].Services[0].State.Tone != "bad" {
		t.Errorf("none running: %+v", h.Verdict)
	}

	// Events and logs are in CloudWatch, which the page does not read.
	if ev := a.planEvidence(context.Background(), p, "app", 0); !strings.Contains(ev.Unavailable, "Amazon CloudWatch") {
		t.Errorf("evidence = %+v", ev)
	}
	if len(aws.others) > 0 {
		t.Errorf("the Health tab asked other tools: %v", aws.others)
	}
}

// azureAccount answers the az CLI the way an Azure subscription holding a
// stack on Container Apps does: the release record in the target's state
// storage account, through the needs engine, and each app's serving
// revision, through the platform's Health. record and revisions are read at
// each call; any other tool is refused and noted.
type azureAccount struct {
	t *testing.T
	// record is the release record, "" when there is none and "ERR:..."
	// when the storage account cannot be read.
	record string
	// revisions are each revision's properties as az shows them, by name.
	revisions map[string]string
	// health is what the target's health job wrote of the stack: "" when
	// it wrote nothing.
	health   string
	signedIn bool
	others   []string
}

func newAzureAccount(t *testing.T) *azureAccount {
	t.Helper()
	f := &azureAccount{t: t, signedIn: true, revisions: map[string]string{}}
	run, look, runner := toolRun, toolLook, toolRunner
	t.Cleanup(func() { toolRun, toolLook, toolRunner = run, look, runner })
	toolLook = f.LookPath
	toolRunner = f
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		line := name + " " + strings.Join(args, " ")
		switch {
		case name != "az":
		case strings.HasPrefix(line, "az containerapp revision show --name "):
			if out, ok := f.revisions[argAfter(args, "--revision")]; ok && argAfter(args, "--resource-group") == "differently" {
				return out, nil
			}
			return "", errors.New("ERROR: (ResourceNotFound) the revision was not found")
		case strings.HasPrefix(line, "az storage blob download ") && argAfter(args, "--name") == "stacks/openwork/health.json":
			if f.health == "" {
				return "", errors.New("ERROR: The specified blob does not exist. ErrorCode: BlobNotFound")
			}
			return "", os.WriteFile(argAfter(args, "--file"), []byte(f.health), 0o600)
		case strings.HasPrefix(line, "az account get-access-token"):
			if !f.signedIn {
				return "", errors.New("ERROR: Please run 'az login' to setup account.")
			}
			return "2026-12-07 12:00:00.000000", nil
		}
		f.others = append(f.others, line)
		return "", errors.New("fake: no answer for " + line)
	}
	return f
}

func (f *azureAccount) LookPath(name string) (string, error) {
	if name == "az" {
		return "/fake/az", nil
	}
	return "", errors.New("not installed")
}

// Run is what the needs engine runs: the record's storage account, whether
// the record is there, and the record.
func (f *azureAccount) Run(_ context.Context, cmd needs.Command) ([]byte, []byte, error) {
	line := cmd.Name + " " + strings.Join(cmd.Args, " ")
	if strings.HasPrefix(f.record, "ERR:") && cmd.Name == "az" {
		msg := strings.TrimPrefix(f.record, "ERR:")
		return nil, []byte(msg), errors.New(msg)
	}
	key := "stacks/openwork/container-apps.json"
	switch {
	case cmd.Name != "az" || argAfter(cmd.Args, "--subscription") != "00000000-0000-0000-0000-000000000000":
	case strings.HasPrefix(line, "az storage account show "):
		return []byte("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/differently/providers/Microsoft.Storage/storageAccounts/" + argAfter(cmd.Args, "--name")), nil, nil
	case strings.HasPrefix(line, "az storage blob exists ") && argAfter(cmd.Args, "--name") == key:
		return []byte(fmt.Sprint(f.record != "")), nil, nil
	case strings.HasPrefix(line, "az storage blob download ") && argAfter(cmd.Args, "--name") == key:
		return nil, nil, os.WriteFile(argAfter(cmd.Args, "--file"), []byte(f.record), 0o600)
	}
	f.others = append(f.others, line)
	return nil, nil, errors.New("fake: no answer for " + line)
}

// caRevisionJSON is a revision as az shows it.
func caRevisionJSON(replicas int, health, running string) string {
	return fmt.Sprintf(`{"properties":{"active":true,"replicas":%d,"healthState":%q,"provisioningState":"Provisioned","runningState":%q}}`, replicas, health, running)
}

// The project page reads a stack on Container Apps from the record apply
// keeps beside its state and from each app's serving revision, with the
// Azure CLI alone.
func TestProjectPageReadsAStackOnContainerApps(t *testing.T) {
	a, _ := containerAppsPlanFixture(t, "")
	az := newAzureAccount(t)
	az.record = `{"status":"deployed","version":"0.18.75","attempt":"0.18.75","chart":"openwork","vault":"kv","environment":"env",
		"apps":{"openwork-web":{"revision":"openwork-web--v1","min":2},"openwork-worker":{"revision":"openwork-worker--v1","min":1}}}`
	az.revisions["openwork-web--v1"] = caRevisionJSON(2, "Healthy", "Running")
	az.revisions["openwork-worker--v1"] = caRevisionJSON(1, "Healthy", "RunningAtMaxScale")

	page := a.projectPage(context.Background(), "prj_one")
	st := page.Status
	if st.Deployment != "deployed" || st.Ready != 3 || st.Desired != 3 || st.Headline != (pageState{"good", "Running version 0.18.75: 3 of 3 replicas ready."}) {
		t.Fatalf("status = %+v", st)
	}
	app := pageComponentByID(t, page, "app")
	if app.State != (pageState{"good", "Running · 3 of 3 replicas ready"}) || len(app.Workloads) != 2 || app.Workloads[0].Kind != "container app" || app.Workloads[0].Name != "openwork-web" {
		t.Errorf("app = %+v", app)
	}
	if got := strings.Join(activityTitles(page.Activity), " | "); got != "Azure Container Apps: Deployed · version 0.18.75" {
		t.Errorf("timeline = %s", got)
	}
	if !page.Environment.Locked {
		t.Errorf("environment = %+v", page.Environment)
	}

	// The same record seen again adds nothing: it keeps no time, so a
	// deployment is new only when it differs from the last one seen.
	page = a.projectPage(context.Background(), "prj_one")
	if n := len(activityTitles(page.Activity)); n != 1 {
		t.Errorf("a second look recorded the deployment again: %v", activityTitles(page.Activity))
	}

	// An update that did not take over: version 0.18.75 keeps serving, and
	// the app whose new revision failed has no replica ready.
	az.record = strings.Replace(strings.Replace(az.record, `"status":"deployed"`, `"status":"failed"`, 1), `"attempt":"0.18.75"`, `"attempt":"0.18.76"`, 1)
	az.revisions["openwork-web--v1"] = caRevisionJSON(0, "Unhealthy", "Degraded")
	page = a.projectPage(context.Background(), "prj_one")
	st = page.Status
	if st.Deployment != "failed" || st.Running == nil || st.Running.Version != "0.18.75" || st.Latest.Version != "0.18.76" || st.Ready != 1 {
		t.Errorf("status = %+v, latest %+v, running %+v", st, st.Latest, st.Running)
	}
	if st.Headline != (pageState{"bad", "Update failed at version 0.18.76. Version 0.18.75 is still the running release: 1 of 3 replicas ready."}) {
		t.Errorf("headline = %+v", st.Headline)
	}
	if app := pageComponentByID(t, page, "app"); app.State != (pageState{"warn", "Not all ready · 1 of 3 replicas ready"}) {
		t.Errorf("app = %+v", app.State)
	}
	if got := strings.Join(activityTitles(page.Activity), " | "); got != "Azure Container Apps: Update failed · version 0.18.76 | Azure Container Apps: Deployed · version 0.18.75" {
		t.Errorf("timeline = %s", got)
	}

	// Removed: the record is gone.
	az.record = ""
	page = a.projectPage(context.Background(), "prj_one")
	if page.Status.Deployment != "none" || page.Activity[0].Title != "Release removed" || page.Activity[0].Detail != "Nothing of the stack is deployed on Azure Container Apps any more." {
		t.Errorf("after removal: %+v, newest %+v", page.Status, page.Activity[0])
	}

	// Signed out: what is deployed is not known, and the page says so.
	az.record, az.signedIn = "ERR:ERROR: AADSTS700082: The refresh token has expired.", false
	page = a.projectPage(context.Background(), "prj_one")
	if st := page.Status; st.Deployment != "unknown" || st.SignIn != "azure" || st.Headline.Text != "Couldn't check. Sign in to Microsoft Azure to read Azure Container Apps." {
		t.Errorf("signed out: %+v", st)
	}
	if !page.Environment.Locked {
		t.Error("a project deployed once stays where it ran")
	}
	if len(az.others) > 0 {
		t.Errorf("the page asked other tools: %v", az.others)
	}
}

// The Health tab of a stack on Container Apps counts each app's ready
// replicas against the least it keeps, and shows the az commands it read
// with.
func TestHealthOfAStackOnContainerApps(t *testing.T) {
	a, _ := containerAppsPlanFixture(t, "")
	az := newAzureAccount(t)
	az.record = `{"status":"deployed","version":"0.18.75","attempt":"0.18.75","chart":"openwork","vault":"kv","environment":"env",
		"apps":{"openwork-web":{"revision":"openwork-web--v1","min":2},"openwork-worker":{"revision":"openwork-worker--v1","min":0}}}`
	az.revisions["openwork-web--v1"] = caRevisionJSON(1, "Healthy", "Running")
	az.revisions["openwork-worker--v1"] = caRevisionJSON(1, "Healthy", "Running")
	p := a.projectPlans(context.Background(), "prj_one")[0].environmentPlan

	h := a.projectHealth(context.Background(), "shop", p)
	if h.Platform != "Azure Container Apps" || h.Level != "strain" || len(h.Components) != 1 || h.Unit != "replicas ready" || h.Tool != "the Azure CLI" {
		t.Fatalf("health = %+v", h)
	}
	c := h.Components[0]
	if c.Ready != 2 || c.Desired != 3 || len(c.Services) != 2 || c.Services[0].State != (pageState{"warn", "Not all ready"}) || c.Services[1].State.Tone != "good" {
		t.Errorf("component = %+v", c)
	}
	if !strings.HasSuffix(h.Verdict.Text, "has 1 of the 2 replicas its container app openwork-web keeps ready.") {
		t.Errorf("verdict %q", h.Verdict.Text)
	}
	if len(h.Commands) != 3 || !strings.HasPrefix(h.Commands[0], "az storage blob download --account-name dfy") ||
		h.Commands[1] != "az containerapp revision show --name openwork-web --resource-group differently --revision <its serving revision> --output json --subscription 00000000-0000-0000-0000-000000000000 --only-show-errors" {
		t.Errorf("commands = %q", h.Commands)
	}

	az.revisions["openwork-web--v1"] = caRevisionJSON(2, "Healthy", "Running")
	az.health = healthJobWrote(t, time.Minute, "it needs rights nobody approved")
	if h := a.projectHealth(context.Background(), "shop", p); h.Level != "healthy" || h.Verdict.Text != "Healthy: every container app has the replicas it keeps ready." {
		t.Errorf("all ready: %+v", h.Verdict)
	} else if h.Job == nil || *h.Job != (pageState{"bad", "Not read: the health job stopped, because it needs rights nobody approved."}) {
		t.Errorf("job = %+v", h.Job)
	}
	az.revisions["openwork-web--v1"] = caRevisionJSON(2, "Unhealthy", "Degraded")
	if h := a.projectHealth(context.Background(), "shop", p); h.Level != "failing" || h.Components[0].Services[0].State != (pageState{"bad", "No replica ready"}) {
		t.Errorf("none ready: %+v %+v", h.Verdict, h.Components[0].Services)
	}
	if ev := a.planEvidence(context.Background(), p, "app", 0); !strings.Contains(ev.Unavailable, "Azure Monitor") {
		t.Errorf("evidence = %+v", ev)
	}
	if len(az.others) > 0 {
		t.Errorf("the Health tab asked other tools: %v", az.others)
	}
}

// cloudRunPlanFixture saves an OpenWork plan on Google Cloud for a project
// and makes its stack run on Cloud Run.
func cloudRunPlanFixture(t *testing.T) *localConsole {
	t.Helper()
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	server := fakeProjectServer(t, "inst_one", "prj_one")
	a, base := startLocalConsole(t, settings{URL: server.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)
	var p environmentPlan
	req := change{"name": "shop", "preset": "openwork", "destination": "gcp", "account": "acme-prod", "location": "us-central1",
		"adminEmail": "owner@example.test", "database": "managed", "cache": "off", "installation": "inst_one", "projectId": "prj_one"}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &p); code != 200 {
		t.Fatalf("save: %d %s", code, msg)
	}
	file, err := os.ReadFile(p.File)
	if err != nil {
		t.Fatal(err)
	}
	next := regexp.MustCompile(`(?m)^(\s+)target: (\S+)$`).ReplaceAllString(string(file), "${1}target: $2\n${1}runsOn: cloud-run")
	next = regexp.MustCompile(`(?m)^(\s+)adminEmail: (\S+)$`).ReplaceAllString(next, "${1}adminEmail: $2\n${1}address: shop.example.test")
	next = regexp.MustCompile(`(?m)^runtime:\n(\s+.*\n)+`).ReplaceAllString(next, "")
	if err := os.WriteFile(p.File, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Load(p.File); err != nil {
		t.Fatalf("the Cloud Run setup file does not load: %v\n%s", err, next)
	}
	return a
}

// googleProject answers gcloud the way a Google Cloud project holding a
// stack on Cloud Run does: the project's number, and the stack's services
// and revisions with the version each revision carries.
type googleProject struct {
	// services are name → [serving revision, latest created, latest ready].
	services map[string][3]string
	// versions are each revision's chart version; notReady the services
	// that report they are not ready.
	versions map[string]string
	notReady map[string]bool
	// health is what the target's health job wrote of the stack: "" when
	// it wrote nothing.
	health   string
	signedIn bool
	others   []string
}

func newGoogleProject(t *testing.T) *googleProject {
	t.Helper()
	f := &googleProject{signedIn: true, services: map[string][3]string{}, versions: map[string]string{}, notReady: map[string]bool{}}
	run, look := toolRun, toolLook
	t.Cleanup(func() { toolRun, toolLook = run, look })
	toolLook = func(name string) (string, error) {
		if name == "gcloud" {
			return "/fake/gcloud", nil
		}
		return "", errors.New("not installed")
	}
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		line := name + " " + strings.Join(args, " ")
		mine := strings.Contains(line, "--filter=metadata.labels.differently-stack=openwork --format=json --region=us-central1 --project=acme-prod --quiet")
		switch {
		case name != "gcloud":
		case strings.HasPrefix(line, "gcloud auth print-access-token"):
			if !f.signedIn {
				return "", errors.New("ERROR: (gcloud.auth.print-access-token) Reauthentication failed.")
			}
			return "ya29.token", nil
		case !f.signedIn:
			return "", errors.New("ERROR: (gcloud) There was a problem refreshing your current auth tokens: Reauthentication failed.")
		case line == "gcloud projects describe acme-prod --format=value(projectNumber) --project=acme-prod --quiet":
			return "123456789012\n", nil
		case strings.HasPrefix(line, "gcloud storage cat gs://") && strings.Contains(line, "/stacks/openwork/health.json "):
			if f.health == "" {
				return "", errors.New("ERROR: (gcloud.storage.cat) The following URLs matched no objects or files: No URLs matched")
			}
			return f.health, nil
		case strings.HasPrefix(line, "gcloud run services list ") && mine:
			return f.list("services"), nil
		case strings.HasPrefix(line, "gcloud run revisions list ") && mine:
			return f.list("revisions"), nil
		case strings.HasPrefix(line, "gcloud run jobs list ") && mine:
			return "[]", nil
		}
		f.others = append(f.others, line)
		return "", errors.New("fake: no answer for " + line)
	}
	return f
}

func (f *googleProject) list(what string) string {
	labels := map[string]string{"differently-installation": "shop", "differently-stack": "openwork"}
	var out []map[string]any
	if what == "services" {
		for name, s := range f.services {
			ready := "True"
			if f.notReady[name] {
				ready = "False"
			}
			out = append(out, map[string]any{
				"metadata": map[string]any{"name": name, "labels": labels},
				"status": map[string]any{"conditions": []map[string]string{{"type": "Ready", "status": ready}},
					"traffic":                   []map[string]any{{"revisionName": s[0], "percent": 100}},
					"latestCreatedRevisionName": s[1], "latestReadyRevisionName": s[2]},
			})
		}
	} else {
		for name, v := range f.versions {
			out = append(out, map[string]any{"metadata": map[string]any{"name": name, "labels": labels,
				"annotations": map[string]string{"differently.dev/version": v, "differently.dev/source": "oci://ghcr.io/different-ai/charts/openwork"}}})
		}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// The project page reads a stack on Cloud Run from its services and the
// version their revisions carry, with gcloud alone.
func TestProjectPageReadsAStackOnCloudRun(t *testing.T) {
	a := cloudRunPlanFixture(t)
	g := newGoogleProject(t)

	page := a.projectPage(context.Background(), "prj_one")
	if page.Status.Deployment != "none" || page.Environment.Locked {
		t.Fatalf("nothing deployed: %+v %+v", page.Status, page.Environment)
	}

	g.services["openwork-web"] = [3]string{"openwork-web-00001", "openwork-web-00001", "openwork-web-00001"}
	g.services["openwork-worker"] = [3]string{"openwork-worker-00001", "openwork-worker-00001", "openwork-worker-00001"}
	g.versions["openwork-web-00001"], g.versions["openwork-worker-00001"] = "0.18.75", "0.18.75"
	page = a.projectPage(context.Background(), "prj_one")
	st := page.Status
	if st.Deployment != "deployed" || st.Ready != 2 || st.Desired != 2 || st.Headline != (pageState{"good", "Running version 0.18.75: 2 of 2 services ready."}) {
		t.Fatalf("status = %+v", st)
	}
	app := pageComponentByID(t, page, "app")
	if app.State != (pageState{"good", "Running · 2 of 2 services ready"}) || len(app.Workloads) != 2 || app.Workloads[0].Kind != "Cloud Run service" {
		t.Errorf("app = %+v", app)
	}
	if got := strings.Join(activityTitles(page.Activity), " | "); got != "Google Cloud Run: Deployed · version 0.18.75" {
		t.Errorf("timeline = %s", got)
	}
	if !page.Environment.Locked {
		t.Errorf("environment = %+v", page.Environment)
	}

	// An update whose new revision of web never became ready: Cloud Run
	// keeps sending its requests to the one before.
	g.services["openwork-web"] = [3]string{"openwork-web-00001", "openwork-web-00002", "openwork-web-00001"}
	g.versions["openwork-web-00002"] = "0.18.76"
	page = a.projectPage(context.Background(), "prj_one")
	st = page.Status
	if st.Deployment != "failed" || st.Running == nil || st.Running.Version != "0.18.75" || st.Latest.Version != "0.18.76" {
		t.Errorf("status = %+v, latest %+v, running %+v", st, st.Latest, st.Running)
	}
	if st.Headline != (pageState{"bad", "Update failed at version 0.18.76. Version 0.18.75 is still the running release: 2 of 2 services ready."}) {
		t.Errorf("headline = %+v", st.Headline)
	}

	// Signed out.
	g.signedIn = false
	page = a.projectPage(context.Background(), "prj_one")
	if st := page.Status; st.Deployment != "unknown" || st.SignIn != "gcp" || st.Headline.Text != "Couldn't check. Sign in to Google Cloud to read Google Cloud Run." {
		t.Errorf("signed out: %+v", st)
	}
	if len(g.others) > 0 {
		t.Errorf("the page asked other tools: %v", g.others)
	}
}

// The Health tab of a stack on Cloud Run says whether each service is
// ready, and what it does not read of instances.
func TestHealthOfAStackOnCloudRun(t *testing.T) {
	a := cloudRunPlanFixture(t)
	g := newGoogleProject(t)
	g.services["openwork-web"] = [3]string{"openwork-web-00001", "openwork-web-00001", "openwork-web-00001"}
	g.services["openwork-worker"] = [3]string{"openwork-worker-00001", "openwork-worker-00001", "openwork-worker-00001"}
	g.versions["openwork-web-00001"], g.versions["openwork-worker-00001"] = "0.18.75", "0.18.75"
	p := a.projectPlans(context.Background(), "prj_one")[0].environmentPlan

	h := a.projectHealth(context.Background(), "shop", p)
	if h.Platform != "Google Cloud Run" || h.Level != "healthy" || h.Verdict.Text != "Healthy: every Cloud Run service is ready." || h.Count != "" {
		t.Fatalf("health = %+v", h)
	}
	if len(h.Commands) != 3 || h.Commands[1] != "gcloud run services list --filter=metadata.labels.differently-stack=openwork --format=json --region=us-central1 --project=acme-prod --quiet" {
		t.Errorf("commands = %q", h.Commands)
	}
	var gaps []string
	for _, g := range h.NotMeasured {
		gaps = append(gaps, g.Title)
	}
	if !strings.Contains(strings.Join(gaps, ","), "Instances") {
		t.Errorf("not measured %v", gaps)
	}
	g.health = healthJobWrote(t, 2*time.Hour, "", serviceHealth{Name: "openwork-web", Ready: 1, Desired: 1})
	if h := a.projectHealth(context.Background(), "shop", p); h.Job == nil || h.Job.Tone != "warn" ||
		h.Job.Text != "The last reading is 2 hours old, and the health job runs every 15 minutes, so it has stopped writing. Its runs are in the Cloud Run job's executions." {
		t.Errorf("job = %+v", h.Job)
	}

	g.notReady["openwork-worker"] = true
	h = a.projectHealth(context.Background(), "shop", p)
	if h.Level != "failing" || !strings.HasSuffix(h.Verdict.Text, "has its Cloud Run service openwork-worker not ready.") || h.Components[0].Services[1].State != (pageState{"bad", "Not ready"}) {
		t.Errorf("not ready: %+v %+v", h.Verdict, h.Components[0].Services)
	}
	if ev := a.planEvidence(context.Background(), p, "app", 0); !strings.Contains(ev.Unavailable, "Cloud Logging") {
		t.Errorf("evidence = %+v", ev)
	}
	if len(g.others) > 0 {
		t.Errorf("the Health tab asked other tools: %v", g.others)
	}
}
