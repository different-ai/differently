package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/healthjob"
	"github.com/different-ai/differently/internal/rights"
	"github.com/different-ai/differently/internal/updates"
	"github.com/different-ai/differently/internal/version"
)

const healthImage = "ghcr.io/different-ai/differently-updater@sha256:" + "7a1c0a9e5b7d2c4e6f8a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e"

var setupValueRE = regexp.MustCompile(`name  = "` + healthjob.SetupVariable + `"\n\s*value = ("(?:[^"\\]|\\.)*")`)

// jobSetup is the setup the job's configuration hands it, as the job reads
// it from its environment.
func jobSetup(t *testing.T, main string) string {
	t.Helper()
	m := setupValueRE.FindStringSubmatch(main)
	if m == nil {
		t.Fatalf("the job's configuration hands it no setup:\n%s", main)
	}
	s, err := strconv.Unquote(strings.ReplaceAll(m[1], "$${", "${"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// objectEnding is the one object of the fake bucket whose key ends so.
func objectEnding(t *testing.T, objects map[string]string, suffix string) (string, string) {
	t.Helper()
	for k, v := range objects {
		if strings.HasSuffix(k, suffix) {
			return k, v
		}
	}
	t.Fatalf("no object ends in %s: %v", suffix, sortedKeysOf(objects))
	return "", ""
}

func TestHealthJobOnECS(t *testing.T) {
	f := ecsSetup(t)
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", healthImage)
	file := setup(t, ecsNotesFile(notesChart(t), ""))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"+ health job/prod",
		"    an ECS task that EventBridge Scheduler runs, every 15 minutes, reads the health of stack notes on Amazon ECS on AWS Fargate and writes it beside each stack's state (s3://",
		"it calls nothing outside the account",
		"    it runs " + healthImage + " as an identity of its own, which may only:",
		"ecs:DescribeServices on arn:aws:ecs:eu-west-1:123456789012:service/acme-prod/*",
		"s3:PutObject on arn:aws:s3:::",
		"/stacks/notes/health.json",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}

	mustCLI(t, "apply", "-f", file)
	main := f.main[healthjob.StateKey]
	for _, want := range []string{`resource "aws_scheduler_schedule" "health"`, `"rate(15 minutes)"`, healthImage, `/stacks/notes/health.json`, `cluster_name = "acme-prod"`} {
		if !strings.Contains(main, want) {
			t.Errorf("the job's configuration lacks %q", want)
		}
	}
	_, approval := objectEnding(t, f.objects, "/"+healthjob.ApprovalKey)
	var a healthApproval
	if err := json.Unmarshal([]byte(approval), &a); err != nil || a.Image != healthImage || !slices.Equal(a.Stacks, []string{"notes"}) || a.Approved.Holder != rights.Health {
		t.Fatalf("the approval apply records: %v\n%s", err, approval)
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "health job") {
		t.Fatalf("an applied job is no change:\n%s", out)
	}

	// The job, with the setup its task definition carries.
	setup := jobSetup(t, main)
	for _, secret := range []string{"hunter2", "mysql://"} {
		if strings.Contains(setup, secret) {
			t.Fatalf("the job's setup holds %q: %s", secret, setup)
		}
	}
	f.ran = nil
	if err := runHealthJob(context.Background(), setup); err != nil {
		t.Fatal(err)
	}
	// It read the release record and the services, and wrote one object:
	// the stack's health. Each call is within the rights it was given.
	var calls []string
	for _, c := range f.ran {
		calls = append(calls, strings.Fields(c)[0]+" "+strings.Fields(c)[1]+" "+objectOf(c))
	}
	wantCalls := []string{"s3 cp stacks/notes/ecs-release.json", "ecs describe-services ", "s3 cp stacks/notes/health.json"}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("the job ran %q, want %q", calls, wantCalls)
	}
	_, raw := objectEnding(t, f.objects, "/stacks/notes/health.json")
	var r healthRecord
	if err := json.Unmarshal([]byte(raw), &r); err != nil || len(r.Services) == 0 || r.Problem != "" || r.Refused != "" || r.EveryMinutes != healthjob.EveryMinutes {
		t.Fatalf("the record: %v\n%s", err, raw)
	}

	out = mustCLI(t, "status", "-f", file)
	for _, want := range []string{"notes on target prod (ECS cluster acme-prod in eu-west-1): healthy:", "read by the health job", "of 1 ready"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if out := mustCLI(t, "status", "notes", "-f", file, "-o", "json"); !strings.Contains(out, `"source": "health job"`) || !strings.Contains(out, `"state": "healthy"`) {
		t.Errorf("status as JSON:\n%s", out)
	}

	// Three runs missed: the reading is stale, and status says where the
	// job's runs are.
	old := timeNow
	timeNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	out, _, err := runCLI(t, "", "status", "-f", file)
	timeNow = old
	if err == nil || !strings.Contains(out, "it has stopped writing") || !strings.Contains(out, "the CloudWatch log group /differently/acme/prod/health") {
		t.Errorf("a stale reading: %v\n%s", err, out)
	}

	// A release that needs more than was approved stops before it reads
	// anything, and says so where status reads.
	var s healthSetup
	if err := json.Unmarshal([]byte(setup), &s); err != nil {
		t.Fatal(err)
	}
	s.Approved.Grants = slices.DeleteFunc(s.Approved.Grants, func(g rights.Grant) bool { return slices.Contains(g.Actions, "ecs:DescribeServices") })
	narrower, _ := json.Marshal(s)
	f.ran = nil
	err = runHealthJob(context.Background(), string(narrower))
	if err == nil || !strings.Contains(err.Error(), "needs rights the health job's identity on target prod was not given") || !strings.Contains(err.Error(), "ecs:DescribeServices") || !strings.Contains(err.Error(), "running differently apply, which shows them under health job/prod") {
		t.Fatalf("a job whose rights grew ran: %v", err)
	}
	for _, c := range f.ran {
		if !strings.HasPrefix(c, "s3 cp /") {
			t.Errorf("the refused job ran %s", c)
		}
	}
	out, _, err = runCLI(t, "", "status", "-f", file)
	if err == nil || !strings.Contains(out, "the health job stopped, because this release") {
		t.Errorf("status after a refusal: %v\n%s", err, out)
	}

	// The same on a person's side: when the release needs more than the
	// recorded approval, diff shows what, and applying approves it.
	key, _ := objectEnding(t, f.objects, "/"+healthjob.ApprovalKey)
	a.Approved.Grants = slices.DeleteFunc(a.Approved.Grants, func(g rights.Grant) bool { return slices.Contains(g.Actions, "ecs:DescribeServices") })
	b, _ := json.Marshal(a)
	f.objects[key] = string(b)
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ health job/prod") || !strings.Contains(out, "    this release needs rights its approval did not give the job's identity; applying approves them:") ||
		!strings.Contains(out, "    ecs:DescribeServices on arn:aws:ecs:eu-west-1:123456789012:service/acme-prod/*") {
		t.Errorf("diff of rights that grew:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "health job") {
		t.Errorf("applying approved them, and diff still shows:\n%s", out)
	}
}

// objectOf is the key an aws s3 cp names, relative to the bucket.
func objectOf(command string) string {
	for _, f := range strings.Fields(command) {
		if strings.HasPrefix(f, "s3://") {
			parts := strings.SplitN(strings.TrimPrefix(f, "s3://"), "/", 2)
			if len(parts) == 2 {
				return parts[1]
			}
		}
	}
	return ""
}

// A target's job is planned from all of its stacks or not at all: one that
// was left out of the plan, or could not be read, would otherwise be
// dropped from the job and from its rights.
func TestNoHealthJobFromSomeOfATargetsStacks(t *testing.T) {
	m := &manifest.Manifest{Stacks: map[string]chart.Stack{"notes": {Target: "prod"}, "wiki": {Target: "prod"}}}
	notes := &stackWork{choice: platform.Choice{Platform: platform.ECS}, at: stackPlace{Platform: platform.ECS, Stack: "notes", Target: "prod"}}
	for _, works := range []map[string]*stackWork{
		{"notes": notes},
		{"notes": notes, "wiki": nil},
	} {
		if items := planHealthJobs(context.Background(), m, "differently.yaml", works); len(items) != 0 {
			t.Errorf("planned from %d of the target's 2 stacks: %+v", len(works), items)
		}
	}
}

// A development build has no published image: it makes no job, and says
// nothing that would block apply. The bootstrap's runner makes none either,
// for it may assign no role the job's identity takes.
func TestNoHealthJobWithoutAnImageOrFromTheRunner(t *testing.T) {
	ecsSetup(t)
	file := setup(t, ecsNotesFile(notesChart(t), ""))
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "health job") {
		t.Errorf("a development build planned a job:\n%s", out)
	}
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", healthImage)
	stackApplierHoldsSecretsRole = true
	t.Cleanup(func() { stackApplierHoldsSecretsRole = false })
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "+ health job") {
		t.Errorf("the runner planned a job:\n%s", out)
	}
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", "ghcr.io/different-ai/differently-updater:0.9.0-aws")
	stackApplierHoldsSecretsRole = false
	if out, _, _ := runCLI(t, "", "diff", "-f", file); !strings.Contains(out, "! health job/prod") || !strings.Contains(out, "fixed by tag only") {
		t.Errorf("an image by tag:\n%s", out)
	}
}

// fakeHealthCloud is a container service's CLI and a state bucket, as the job
// on Cloud Run or Container Apps reaches them.
type fakeHealthCloud struct {
	mu      sync.Mutex
	ran     []string
	objects map[string]string
	answer  func(name string, args []string) (string, error)
}

func (c *fakeHealthCloud) run(ctx context.Context, name string, args ...string) (string, error) {
	c.mu.Lock()
	c.ran = append(c.ran, name+" "+strings.Join(args, " "))
	c.mu.Unlock()
	if name == "gcloud" && len(args) > 2 && args[0] == "storage" && args[1] == "cp" {
		b, err := os.ReadFile(args[2])
		if err != nil {
			return "", err
		}
		c.objects[args[3]] = string(b)
		return "", nil
	}
	if name == "az" && len(args) > 2 && args[0] == "storage" && args[1] == "blob" && args[2] == "upload" {
		b, err := os.ReadFile(arg(args, "--file"))
		if err != nil {
			return "", err
		}
		c.objects[arg(args, "--name")] = string(b)
		return "", nil
	}
	return c.answer(name, args)
}

func (c *fakeHealthCloud) Run(ctx context.Context, cmd needs.Command) ([]byte, []byte, error) {
	out, err := c.run(ctx, cmd.Name, cmd.Args...)
	if err != nil {
		return nil, []byte(err.Error()), err
	}
	return []byte(out), nil, nil
}

func (c *fakeHealthCloud) LookPath(name string) (string, error) { return "/fake/" + name, nil }

func withHealthCloud(t *testing.T, answer func(name string, args []string) (string, error)) *fakeHealthCloud {
	t.Helper()
	c := &fakeHealthCloud{objects: map[string]string{}, answer: answer}
	oldRun, oldRunner := toolRun, toolRunner
	toolRun, toolRunner = c.run, c
	t.Cleanup(func() { toolRun, toolRunner = oldRun, oldRunner })
	return c
}

// setupFor is the setup apply would hand a job, approved as this release
// declares it.
func setupFor(t *testing.T, s healthSetup) string {
	t.Helper()
	s.Format = healthSetupFormat
	set, err := healthjob.Rights(s.spec())
	if err != nil {
		t.Fatal(err)
	}
	set.Release = version.Version
	s.Approved = set
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHealthJobOnCloudRun(t *testing.T) {
	c := withHealthCloud(t, func(name string, args []string) (string, error) {
		if name == "gcloud" && slices.Equal(args[:3], []string{"run", "services", "list"}) {
			return `[{"metadata":{"name":"notes-web","labels":{"differently-installation":"example","differently-stack":"notes"}},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"notes-worker","labels":{"differently-installation":"example","differently-stack":"notes"}},"status":{"conditions":[{"type":"Ready","status":"False","message":"Revision failed"}]}}]`, nil
		}
		return "", fmt.Errorf("unexpected %s %s", name, strings.Join(args, " "))
	})
	setup := setupFor(t, healthSetup{Installation: "example", Region: "us-central1", ProjectNumber: "123456789012",
		Target: healthTarget{Name: "prod", Cloud: "gcp", Account: "differently-example", Location: "us-central1"},
		Stacks: []healthStack{{Name: "notes", Platform: platform.CloudRun, Namespace: "notes"}}})
	if err := runHealthJob(context.Background(), setup); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"gcloud run services list --filter=metadata.labels.differently-stack=notes --format=json --region=us-central1 --project=differently-example --quiet",
		"gcloud storage cp",
	}
	if len(c.ran) != 2 || c.ran[0] != want[0] || !strings.HasPrefix(c.ran[1], want[1]) || !strings.Contains(c.ran[1], "gs://differently-example-prod-differently-example-state/stacks/notes/health.json --project=differently-example --quiet") {
		t.Errorf("the job ran:\n%s", strings.Join(c.ran, "\n"))
	}
	var r healthRecord
	if err := json.Unmarshal([]byte(c.objects["gs://differently-example-prod-differently-example-state/stacks/notes/health.json"]), &r); err != nil {
		t.Fatal(err)
	}
	if words := healthWords(r); words != "not healthy: service/notes-worker (0 of 1 ready)" {
		t.Errorf("the record says %q", words)
	}
}

func TestHealthJobOnContainerApps(t *testing.T) {
	t.Setenv("AZURE_CLIENT_ID", "11111111-2222-3333-4444-555555555555")
	record := `{"status":"deployed","version":"1.4.0","attempt":"1.4.0","chart":"notes","vault":"kv","apps":{"notes-web":{"revision":"notes-web--abc","min":2}},"environment":"x"}`
	c := withHealthCloud(t, func(name string, args []string) (string, error) {
		command := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(command, "login --identity --client-id 11111111-2222-3333-4444-555555555555"):
			return "", nil
		case strings.HasPrefix(command, "storage account show"):
			return "/subscriptions/x/resourceGroups/acme-prod/providers/Microsoft.Storage/storageAccounts/dfy", nil
		case strings.HasPrefix(command, "storage blob exists") && arg(args, "--name") == "stacks/notes/container-apps.json":
			return "true", nil
		case strings.HasPrefix(command, "storage blob download") && arg(args, "--name") == "stacks/notes/container-apps.json":
			return "", os.WriteFile(arg(args, "--file"), []byte(record), 0o600)
		case strings.HasPrefix(command, "containerapp revision show --name notes-web --resource-group acme-prod --revision notes-web--abc"):
			return `{"properties":{"active":true,"replicas":1,"healthState":"Healthy","provisioningState":"Provisioned","runningState":"Running"}}`, nil
		}
		return "", fmt.Errorf("unexpected %s %s", name, command)
	})
	setup := setupFor(t, healthSetup{Installation: "acme",
		Target: healthTarget{Name: "prod", Cloud: "azure", Account: "00000000-0000-0000-0000-000000000001", Location: "westeurope", ResourceGroup: "acme-prod"},
		Stacks: []healthStack{{Name: "notes", Platform: platform.ContainerApps, Namespace: "notes"}}})
	if err := runHealthJob(context.Background(), setup); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c.ran[0], "az login --identity") {
		t.Errorf("the job did not sign in as its identity first: %s", c.ran[0])
	}
	var r healthRecord
	if err := json.Unmarshal([]byte(c.objects["stacks/notes/health.json"]), &r); err != nil {
		t.Fatalf("%v: %v", err, sortedKeysOf(c.objects))
	}
	if words := healthWords(r); words != "not healthy: app/notes-web (1 of 2 ready)" {
		t.Errorf("the record says %q", words)
	}
	// Every call it made is one its rights cover: the read actions in the
	// group, the release record's read and the health record's write.
	for _, call := range c.ran {
		ok := false
		for _, allowed := range []string{"az login --identity", "az storage account show", "az storage blob exists", "az storage blob download", "az containerapp revision show", "az storage blob upload"} {
			ok = ok || strings.HasPrefix(call, allowed)
		}
		if !ok {
			t.Errorf("the job ran %s, which its rights do not name", call)
		}
	}
}

func TestHealthJobRefusesASetupItCannotRead(t *testing.T) {
	for what, raw := range map[string]string{
		"nothing":       "",
		"another field": `{"format":1,"installation":"a","target":{"name":"p","cloud":"aws","account":"1","location":"eu-west-1"},"stacks":[{"name":"s","platform":"ecs","namespace":"s"}],"approved":{},"extra":1}`,
		"a format":      `{"format":2}`,
		"no stack":      `{"format":1,"stacks":[]}`,
	} {
		if err := runHealthJob(context.Background(), raw); err == nil {
			t.Errorf("%s: the job ran", what)
		}
	}
	// A stack on a platform its target's cloud does not have.
	c := withHealthCloud(t, func(string, []string) (string, error) { return "", errors.New("unexpected") })
	setup := setupFor(t, healthSetup{Installation: "acme", ECSCluster: "acme-prod",
		Target: healthTarget{Name: "prod", Cloud: "aws", Account: "123456789012", Location: "eu-west-1"},
		Stacks: []healthStack{{Name: "notes", Platform: platform.Cluster, Namespace: "notes"}}})
	if err := runHealthJob(context.Background(), setup); err == nil || !strings.Contains(err.Error(), "does not read") {
		t.Errorf("a stack on a cluster: %v", err)
	}
	for _, call := range c.ran {
		if !strings.Contains(call, "s3 cp /") {
			t.Errorf("it ran %s", call)
		}
	}
}

// Only a stack with a version range is given its feed: an update can be
// ready for no other.
func TestTheHealthJobReadsTheFeedOfARangedStackOnly(t *testing.T) {
	ranged := &stackWork{name: "notes", choice: platform.Choice{Platform: platform.ECS}, at: stackPlace{Namespace: "notes"},
		stack: chart.Stack{Release: testRef, Version: "^1.4.0", Updates: &chart.StackUpdates{Feed: testFeedAddress, Keys: []string{"ed25519:abc"}, Channel: "beta", Auto: true}}}
	hs := healthStackOf(ranged)
	if u := hs.Updates; u == nil || u.Range != "^1.4.0" || u.Release != testRef || u.Feed != testFeedAddress || !slices.Equal(u.Keys, []string{"ed25519:abc"}) || u.Channel != "beta" {
		t.Fatalf("a ranged stack's job setup: %+v", hs.Updates)
	}
	exact := *ranged
	exact.stack.Version = "1.4.2"
	if hs := healthStackOf(&exact); hs.Updates != nil {
		t.Errorf("a stack at one version is given a feed: %+v", hs.Updates)
	}
}

// For a stack with a version range the job reads its signed feed as
// differently update does, and says an update is ready in the record it
// writes: within the range, not held, and only once the feed's signature
// is checked. It reads the update record and writes nothing but the
// health record. status and the console say the update is ready and that
// differently update takes it. A job whose approval lacks the read of the
// update record refuses before it reads the feed.
func TestTheHealthJobSaysAnUpdateIsReady(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "differently-prod")
	f.cloud = awsCloud(false)
	ecs := newFakePlatform(platform.ECS)
	withPlatform(t, ecs)
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	bucket := withFakeStateBucket(t)
	file := setup(t, ecsRangedStack("^1.4.0", p.updatesBlock("      runner: external\n")))
	mustCLI(t, "apply", "-f", file)
	p.release("1.5.0", nil)
	p.release("2.0.0", nil)

	job := healthSetup{Format: healthSetupFormat, Installation: "acme", ECSCluster: "acme-prod",
		Target: healthTarget{Name: "prod", Cloud: "aws", Account: "123456789012", Location: "eu-west-1"},
		Stacks: []healthStack{{Name: "notes", Platform: platform.ECS, Namespace: "notes",
			Updates: &healthUpdates{Range: "^1.4.0", Release: testRef, Feed: testFeedAddress, Keys: []string{updates.FormatKey(p.pub)}}}}}
	approved, err := healthjob.Rights(job.spec())
	if err != nil {
		t.Fatal(err)
	}
	approved.Release = version.Version
	job.Approved = approved
	run := func(s healthSetup) (healthRecord, error) {
		t.Helper()
		raw, _ := json.Marshal(s)
		err := runHealthJob(context.Background(), string(raw))
		var r healthRecord
		if _, got := objectEnding(t, bucket.objects, "/stacks/notes/health.json"); got != "" {
			if jerr := json.Unmarshal([]byte(got), &r); jerr != nil {
				t.Fatal(jerr)
			}
		}
		return r, err
	}

	before := maps.Clone(bucket.objects)
	r, err := run(job)
	if err != nil {
		t.Fatal(err)
	}
	if r.Update == nil || r.Update.Version != "1.5.0" || r.Update.Installed != "1.4.2" || r.Update.Feed != testFeedAddress || r.UpdateProblem != "" {
		t.Fatalf("the job's record: update %+v, problem %q", r.Update, r.UpdateProblem)
	}
	if ecs.stacks["notes"].version != "1.4.2" {
		t.Fatalf("the job moved the stack to %s", ecs.stacks["notes"].version)
	}
	for k, v := range bucket.objects {
		if !strings.HasSuffix(k, "/stacks/notes/health.json") && before[k] != v {
			t.Errorf("the job wrote %s", k)
		}
	}

	// status and the console say it is ready, and who takes it.
	out := mustCLI(t, "status", "-f", file)
	if !strings.Contains(out, "  Update ready: 1.5.0 (1.4.2 runs), offered by its signed feed; differently update takes it, and nothing takes it on its own.") {
		t.Errorf("status:\n%s", out)
	}
	if out := mustCLI(t, "status", "notes", "-f", file, "-o", "json"); !strings.Contains(out, `"version": "1.5.0"`) {
		t.Errorf("status as JSON:\n%s", out)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	_, at, err := locateStack(context.Background(), m, file, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, update := healthJobLines(context.Background(), file, &at, timeNow()); update == nil || update.Tone != "idle" ||
		update.Text != "Update ready: 1.5.0 (1.4.2 runs), offered by its signed feed; differently update takes it, and nothing takes it on its own." {
		t.Errorf("the console's update line: %+v", update)
	}

	// A held version is not offered.
	key, _ := objectEnding(t, bucket.objects, "/stacks/notes/updates.json")
	var st updateStore
	if err := json.Unmarshal([]byte(bucket.objects[key]), &st); err != nil {
		t.Fatal(err)
	}
	st.Held = []string{"1.5.0"}
	held, _ := json.Marshal(st)
	bucket.objects[key] = string(held)
	if r, err := run(job); err != nil || r.Update != nil || r.UpdateProblem != "" {
		t.Errorf("a held version: update %+v, problem %q, %v", r.Update, r.UpdateProblem, err)
	}

	// A feed signed by another key is written as the reason, with no
	// version.
	other := job
	pub, _, _ := updates.GenerateKey()
	other.Stacks = []healthStack{job.Stacks[0]}
	u := *job.Stacks[0].Updates
	u.Keys = []string{updates.FormatKey(pub)}
	other.Stacks[0].Updates = &u
	r, err = run(other)
	if err != nil || r.Update != nil || !strings.Contains(r.UpdateProblem, "the update feed "+testFeedAddress) {
		t.Errorf("a feed signed by another key: update %+v, problem %q, %v", r.Update, r.UpdateProblem, err)
	}
	if out := mustCLI(t, "status", "-f", file); !strings.Contains(out, "  The health job could not read the stack's update feed: the update feed "+testFeedAddress) || strings.Contains(out, "Update ready") {
		t.Errorf("status with a feed it does not trust:\n%s", out)
	}

	// A feed that cannot be fetched is the reason too, never an update and
	// never "up to date".
	oldFetch := feedFetch
	t.Cleanup(func() { feedFetch = oldFetch })
	feedFetch = func(ctx context.Context, address string) ([]byte, error) {
		return nil, fmt.Errorf("could not read the feed %s: context deadline exceeded", address)
	}
	r, err = run(job)
	if err != nil || r.Update != nil || !strings.Contains(r.UpdateProblem, "could not read the feed "+testFeedAddress) {
		t.Errorf("a feed that cannot be fetched: update %+v, problem %q, %v", r.Update, r.UpdateProblem, err)
	}
	if out := mustCLI(t, "status", "-f", file); !strings.Contains(out, "  The health job could not read the stack's update feed: could not read the feed "+testFeedAddress) ||
		strings.Contains(out, "Update ready") || strings.Contains(out, "up to date") {
		t.Errorf("status with a feed it cannot fetch:\n%s", out)
	}
	feedFetch = oldFetch

	// An approval without the read of the update record stops the job
	// before it fetches the feed.
	narrower := job
	narrower.Approved.Grants = slices.DeleteFunc(slices.Clone(job.Approved.Grants), func(g rights.Grant) bool { return strings.HasSuffix(g.Scope, "/updates.json") })
	fetched := false
	feedFetch = func(ctx context.Context, address string) ([]byte, error) {
		fetched = true
		return oldFetch(ctx, address)
	}
	r, err = run(narrower)
	if err == nil || fetched || r.Refused == "" || !strings.Contains(err.Error(), "/stacks/notes/updates.json") {
		t.Errorf("a job without the approved read ran: fetched %v, %v", fetched, err)
	}
}
