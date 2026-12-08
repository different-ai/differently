package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ecsAccount answers the aws CLI the way an AWS account holding a stack on
// ECS does: the release record in the target's state bucket, each
// service's tasks, and the sign-in. record and services are read at each
// call, so a test changes what is deployed between looks. Any other tool
// is refused and noted: the page must not ask kubectl or Helm.
type ecsAccount struct {
	record, services string
	signedIn         bool
	others           []string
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
	if st.Deployment != "deployed" || st.Ready != 3 || st.Desired != 3 || st.Headline != (pageState{"good", "Running version 0.18.75: 3 of 3 tasks."}) {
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
	if last.Title != "Update failed · version 0.18.76" || last.Detail != "Version 0.18.76 did not take over: version 0.18.75 kept serving." || last.Version != "0.18.76" {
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
	if st.Deployment != "unknown" || st.SignIn != "aws" || st.Headline.Text != "Couldn’t check: sign in to AWS to read Amazon ECS on AWS Fargate." {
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
	if c.ID != "app" || c.Ready != 2 || c.Desired != 3 || len(c.Services) != 2 || c.Services[0].State != (pageState{"warn", "1 of 2 tasks running"}) {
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

	aws.services = `[["openwork-web",2,2],["openwork-worker",1,1]]`
	if h := a.projectHealth(context.Background(), "shop", p); h.Level != "healthy" || h.Verdict.Text != "Healthy: every service runs all the tasks it asks for." {
		t.Errorf("all running: %+v", h.Verdict)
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
