package main

import (
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

func setupLine(t *testing.T, s consoleStackView, id string) consoleSetupLine {
	t.Helper()
	if s.Setup == nil {
		t.Fatalf("stack %s has no setup", s.Name)
	}
	for _, l := range s.Setup.Lines {
		if l.ID == id {
			return l
		}
	}
	t.Fatalf("stack %s has no %s line: %+v", s.Name, id, s.Setup.Lines)
	return consoleSetupLine{}
}

func placeOf(t *testing.T, s consoleStackView, value string) consoleSetupPlace {
	t.Helper()
	for _, p := range s.Setup.Places {
		if p.Value == value {
			return p
		}
	}
	t.Fatalf("no place %q in %+v", value, s.Setup.Places)
	return consoleSetupPlace{}
}

// The page leads with how the stack runs, worked out by the rules diff
// applies, each with one reason. A container service this build has not got
// is named as coming and never offered.
func TestStackSetupSaysHowItRunsAndWhy(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	withoutPlatform(t, platform.ECS)
	c, base, _ := stackConsole(t, notesTargets+notesChart(t)+"\n    profile: production\n", nil)
	st, _ := getStacks(t, c, base)
	s := st.Stacks[0]

	runs := setupLine(t, s, "runs")
	if runs.Text != "On the Kubernetes cluster differently (EKS) in us-east-1, in target aws-prod" ||
		runs.Why != "Amazon ECS on AWS Fargate is not available in this build yet, so it runs on the target's cluster." ||
		!strings.HasPrefix(runs.Detail, "runs on: cluster (rule 4 would choose ecs") || runs.Problem || runs.Unknown {
		t.Errorf("runs = %+v", runs)
	}
	if !s.Setup.Cluster || s.Setup.RunsOn != "" {
		t.Errorf("setup = %+v", s.Setup)
	}
	if l := setupLine(t, s, "services"); l.Text != "The cloud's own MySQL 8.4, made for this stack" || l.Why != "The production profile's choice." {
		t.Errorf("services = %+v", l)
	}
	if l := setupLine(t, s, "network"); l.Text != "A network of its own, made by Differently for target aws-prod" || l.Detail != "targets.aws-prod.network in the setup file" {
		t.Errorf("network = %+v", l)
	}
	if l := setupLine(t, s, "identity"); l.Text != "None needed" {
		t.Errorf("identity = %+v", l)
	}
	if p := placeOf(t, s, ""); p.Off != "" || p.Title != "Let Differently choose" {
		t.Errorf("the rules = %+v", p)
	}
	if p := placeOf(t, s, "cluster"); p.Off != "" {
		t.Errorf("cluster = %+v", p)
	}
	if p := placeOf(t, s, "ecs"); !p.Coming || p.Off == "" {
		t.Errorf("ECS is offered before it is built: %+v", p)
	}
	if len(s.Setup.Places) != 3 || !strings.Contains(strings.Join(s.Setup.Coming, " "), "Running it on Amazon ECS on AWS Fargate, with no cluster.") {
		t.Errorf("places %+v, coming %v", s.Setup.Places, s.Setup.Coming)
	}
	if strings.Join(s.Setup.Scaling, "; ") != "web: 2 copies, fixed" || s.Setup.ScalingNote != "Set by the chart's own values." {
		t.Errorf("scaling %q, note %q", s.Setup.Scaling, s.Setup.ScalingNote)
	}

	// The evaluation profile's containers, with a change of the person's
	// own named in the reason.
	code, text, st := setStack(t, c, base, "notes", st, []string{"profile"}, "evaluation")
	if code != 200 {
		t.Fatalf("set profile: %d %s", code, text)
	}
	if l := setupLine(t, st.Stacks[0], "services"); l.Text != "MySQL 8.4 in containers in its cluster, for trying it out: no backups" ||
		l.Why != "The evaluation profile's choice, for trying the application out cheaply." {
		t.Errorf("services on evaluation = %+v", l)
	}
	if code, text, st = setStack(t, c, base, "notes", st, []string{"needs", "database", "existing"}, "env:NOTES_DATABASE_URL"); code != 200 {
		t.Fatalf("set existing: %d %s", code, text)
	}
	if l := setupLine(t, st.Stacks[0], "services"); l.Text != "Your own MySQL 8.4" || !strings.HasSuffix(l.Why, "with your changes to database.") {
		t.Errorf("services with an existing database = %+v", l)
	}
}

// With ECS built, the page offers it as a place, and lists neither it nor
// its backups as coming. A target whose cluster cannot be read keeps the
// stack on it (rule 3), and the reason says so.
func TestStackSetupOffersECSOnceItIsBuilt(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	c, base, _ := stackConsole(t, notesTargets+notesChart(t)+"\n    profile: production\n", nil)
	st, _ := getStacks(t, c, base)
	s := st.Stacks[0]
	if p := placeOf(t, s, "ecs"); p.Coming || p.Off != "" {
		t.Errorf("ECS is not offered once it is built: %+v", p)
	}
	if coming := strings.Join(s.Setup.Coming, " "); strings.Contains(coming, "Running it on Amazon ECS") || strings.Contains(coming, "on disk, on Amazon ECS") {
		t.Errorf("ECS is still coming: %v", s.Setup.Coming)
	}
	if runs := setupLine(t, s, "runs"); !strings.HasPrefix(runs.Detail, "runs on: cluster (rule 3: target aws-prod may have a cluster, which Differently could not read") || runs.Problem {
		t.Errorf("runs = %+v", runs)
	}
}

// runsOn is written only where this build can run the stack: a platform
// that is not built, a container service of another cloud, or a name that
// is no platform is refused and nothing is written. Leaving it to the rules
// takes the key out.
func TestRunsOnIsWrittenOnlyWhereThisBuildCanRunIt(t *testing.T) {
	withoutPlatform(t, platform.ECS)
	c, base, file := stackConsole(t, stackSetup, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	before := read(t, file)
	for _, bad := range []struct {
		value any
		want  string
	}{
		{"ecs", "is not built yet"},
		{"cloud-run", "Google Cloud's container service and target aws-prod is on AWS"},
		{"kubernetes", "is not a platform"},
		{42, "runsOn is the name of a platform"},
	} {
		code, text, _ := setStack(t, c, base, "openwork", st, []string{"runsOn"}, bad.value)
		if code != 400 || !strings.Contains(text, bad.want) || read(t, file) != before {
			t.Errorf("runsOn %v: status %d %s", bad.value, code, text)
		}
	}

	code, text, st := setStack(t, c, base, "openwork", st, []string{"runsOn"}, "cluster")
	if code != 200 || !strings.Contains(read(t, file), "runsOn: cluster") || st.Stacks[0].Setup.RunsOn != "cluster" {
		t.Fatalf("runsOn cluster: %d %s\n%s", code, text, read(t, file))
	}
	if l := setupLine(t, st.Stacks[0], "runs"); l.Why != "Chosen in the setup file (runsOn: cluster)." || l.Detail != "runs on: cluster (runsOn)" {
		t.Errorf("runs after runsOn: cluster = %+v", l)
	}
	if _, err := manifest.Load(file); err != nil {
		t.Errorf("the file the page wrote does not load: %v", err)
	}
	if code, text, st = setStack(t, c, base, "openwork", st, []string{"runsOn"}, nil); code != 200 || strings.Contains(read(t, file), "runsOn") || st.Stacks[0].Setup.RunsOn != "" {
		t.Fatalf("back to the rules: %d %s\n%s", code, text, read(t, file))
	}

	// Once the container service is built it is offered, and written; a
	// stack that asks what only a cluster keeps is refused it.
	withPlatform(t, newFakePlatform(platform.ECS))
	st, _ = getStacks(t, c, base)
	if p := placeOf(t, st.Stacks[0], "ecs"); p.Off != "" || p.Coming {
		t.Errorf("a built ECS = %+v", p)
	}
	if code, text, st = setStack(t, c, base, "openwork", st, []string{"runsOn"}, "ecs"); code != 200 || !strings.Contains(read(t, file), "runsOn: ecs") {
		t.Fatalf("runsOn ecs once built: %d %s", code, text)
	}
	if l := setupLine(t, st.Stacks[0], "runs"); l.Text != "On Amazon ECS on AWS Fargate in us-east-1, in target aws-prod" || st.Stacks[0].Setup.Cluster {
		t.Errorf("runs on ECS = %+v", l)
	}
	for _, l := range st.Stacks[0].Setup.Lines {
		if l.ID == "identity" {
			t.Errorf("an identity line for a stack off a cluster, before its platform attaches one: %+v", l)
		}
	}
	if code, text, st = setStack(t, c, base, "openwork", st, []string{"updates", "auto"}, true); code != 200 {
		t.Fatalf("updates: %d %s", code, text)
	}
	if code, text, _ = setStack(t, c, base, "openwork", st, []string{"runsOn"}, "ecs"); code != 400 || !strings.Contains(text, "keep their record and their runner in the cluster") {
		t.Errorf("runsOn ecs with updates: %d %s", code, text)
	}
}

// A network of the person's own is named; a setup file that does not load
// says so, and where the stack runs is not guessed.
func TestStackSetupNamesTheNetworkAndNeverGuesses(t *testing.T) {
	withNetwork := strings.Replace(stackSetup, `aws-prod: {cloud: aws, account: "123456789012", location: us-east-1}`,
		"aws-prod:\n    cloud: aws\n    account: \"123456789012\"\n    location: us-east-1\n    network:\n      vpc: vpc-0123456789abcdef0\n      privateSubnets: [subnet-0123456789abcdef0, subnet-0123456789abcdef1]", 1)
	c, base, _ := stackConsole(t, withNetwork, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	if l := setupLine(t, st.Stacks[0], "network"); l.Text != "Your VPC vpc-0123456789abcdef0, 2 private subnets" || l.Why != "The target names it, so Differently adds to it and never changes it." {
		t.Errorf("network = %+v", l)
	}
	// The sample engine reads no chart, so the identity is not known.
	if l := setupLine(t, st.Stacks[0], "identity"); !l.Unknown || !strings.HasPrefix(l.Text, "Not known") {
		t.Errorf("identity from the sample = %+v", l)
	}

	broken := strings.Replace(stackSetup, "    target: aws-prod\n", "    target: aws-prod\n    runsOn: kubernetes\n", 1)
	c, base, _ = stackConsole(t, broken, &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if l := setupLine(t, st.Stacks[0], "runs"); !l.Problem || !l.Unknown || !strings.Contains(l.Why, "is not a platform") || st.Stacks[0].Setup.Cluster {
		t.Errorf("runs with a file that does not load = %+v", l)
	}
}

// The stack identity is said from what the stack uses, by the needs
// package's own rule: a Cloud Storage bucket grants to it on Google Cloud,
// and it is made whether or not the chart names a service account.
func TestStackIdentityFactsFollowTheNeeds(t *testing.T) {
	f := &consoleStackFile{Installation: "acme", Targets: map[string]consoleStackTarget{
		"gcp-prod": {Name: "gcp-prod", Cloud: "gcp", Account: "acme-prod-1234", Location: "us-central1"},
		"aws-prod": {Name: "aws-prod", Cloud: "aws", Account: "123456789012", Location: "us-east-1"},
	}}
	bucket := []chart.NeedUse{{Name: "files", Type: chart.ObjectStorage, How: chart.Managed}}
	for _, c := range []struct {
		target, serviceAccount string
		needs                  []chart.NeedUse
		grants, made           bool
		text                   string
	}{
		{"gcp-prod", "openwork", bucket, true, true, "Its own Google service account"},
		{"gcp-prod", "", bucket, true, true, "Its own Google service account"},
		{"aws-prod", "openwork", bucket, true, true, "Its own IAM role"},
		{"aws-prod", "", bucket, true, false, "None: it reaches its bucket with S3 keys"},
		{"aws-prod", "openwork", nil, false, false, "None needed"},
	} {
		e := consoleStackEntry{Name: "openwork", Stack: chart.Stack{Target: c.target, Profile: "small"}}
		grants, made, problem := stackIdentityFacts(f, e, &chart.Deployment{Profile: "small", ServiceAccount: c.serviceAccount, Needs: c.needs})
		if grants != c.grants || made != c.made || problem != "" {
			t.Errorf("%s with %q: grants %v, made %v, %s", c.target, c.serviceAccount, grants, made, problem)
		}
		facts := stackSetupFacts{read: true, serviceAccount: c.serviceAccount, grants: grants, identity: made}
		if l := identityLine(facts, e.Stack, f.Targets[c.target].Cloud, true); l == nil || l.Text != c.text {
			t.Errorf("%s with %q: line %+v", c.target, c.serviceAccount, l)
		}
	}
}

// The card gives the project page's reason for where a stack runs, so the
// two never word one rule differently, and shows a runsOn this build cannot
// deploy as refused, never as where the stack runs.
func TestRunsLineGivesTheProjectPagesReason(t *testing.T) {
	withoutPlatform(t, platform.ECS)
	m := &manifest.Manifest{
		Targets: map[string]manifest.Target{"prod": {Cloud: "aws", Account: "123456789012", Location: "us-east-1"}},
		Stacks:  map[string]chart.Stack{"app": {Target: "prod"}, "pinned": {Target: "prod", RunsOn: platform.ECS}},
	}
	c := platform.Choice{Platform: platform.Cluster, Rule: 4, Why: "rule 4: ecs is not built"}
	l := runsLine(m, "app", c)
	page := runsOnOf(c, manifest.PlatformStack(m, m.Stacks["app"]), platformBuilt)
	if l.Why != page.Why || l.Detail != c.Line() || l.Problem || !strings.HasPrefix(l.Text, "On the Kubernetes cluster ") {
		t.Errorf("runs = %+v, the page says %q", l, page.Why)
	}
	pinned := platform.Choice{Platform: platform.ECS, Rule: 0, Why: "runsOn"}
	l = runsLine(m, "pinned", pinned)
	if !l.Problem || strings.Contains(l.Text, "ECS") || !strings.Contains(l.Why, "Remove runsOn") || !strings.Contains(l.Detail, "not built") {
		t.Errorf("a refused runsOn = %+v", l)
	}
}

// Scaling names each service as the stack will, not by the release the
// chart check renders as, and names the autoscaler only when one scales a
// service.
func TestScalingWordsNameServicesWithoutTheCheckRelease(t *testing.T) {
	two := 2
	f := stackSetupFacts{profile: "small", report: &chart.Report{Portable: map[string]*chart.Portable{
		"profile small": {Namespace: "check", Objects: []chart.PortableObject{
			{Name: "check-web", Workload: &chart.PortableWorkload{Replicas: &two, Autoscale: &chart.PortableAutoscale{Min: 2, Max: 6, CPU: 70}}},
			{Name: "check-worker", Workload: &chart.PortableWorkload{Replicas: &two}},
			{Name: "check-migrate", Workload: &chart.PortableWorkload{Replicas: &two, Hook: "pre-install"}},
		}},
	}}}
	got, scales := scalingWords(f)
	if strings.Join(got, "; ") != "web: 2 to 6 copies, added and removed to keep CPU near 70%; worker: 2 copies, fixed" || !scales {
		t.Errorf("scaling %q, autoscaled %v", got, scales)
	}
	if got, scales := scalingWords(stackSetupFacts{}); len(got) != 0 || scales {
		t.Errorf("an unchecked chart: %q %v", got, scales)
	}
}
