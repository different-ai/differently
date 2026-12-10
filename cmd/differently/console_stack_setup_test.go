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
	if l := setupLine(t, st.Stacks[0], "services"); l.Text != "MySQL 8.4 in containers in its cluster, for trying it out, with no backups" ||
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
	// ECS attaches the stack identity to every task, whatever the needs
	// grant: no Kubernetes service account is named for it.
	if l := setupLine(t, st.Stacks[0], "identity"); l.Text != "Its own IAM role, which every task runs as" ||
		l.Why != "Amazon ECS on AWS Fargate gives every stack one, whatever its services grant." || l.Unknown || strings.Contains(l.Why+l.Detail, "service account") {
		t.Errorf("identity on ECS = %+v", l)
	}
	// The updater in a cluster, turned on while the stack runs on one,
	// keeps runsOn: ecs from being written. (Turned on while the stack
	// runs on ECS, the switch writes updates.runner: external instead:
	// TestKeepItUpToDateOnAContainerServiceWritesWhoRunsIt.)
	if code, text, st = setStack(t, c, base, "openwork", st, []string{"runsOn"}, "cluster"); code != 200 {
		t.Fatalf("back to a cluster: %d %s", code, text)
	}
	if code, text, st = setStack(t, c, base, "openwork", st, []string{"updates", "auto"}, true); code != 200 || strings.Contains(read(t, file), "runner:") {
		t.Fatalf("updates on a cluster: %d %s", code, text)
	}
	if code, text, _ = setStack(t, c, base, "openwork", st, []string{"runsOn"}, "ecs"); code != 400 || !strings.Contains(text, "updates.auto runs its updater in a cluster (updates.runner: cluster, the default)") {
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
		{"aws-prod", "", bucket, true, false, "None, because it reaches its bucket with S3 keys"},
		{"aws-prod", "openwork", nil, false, false, "None needed"},
	} {
		e := consoleStackEntry{Name: "openwork", Stack: chart.Stack{Target: c.target, Profile: "small"}}
		grants, made, problem := stackIdentityFacts(f, e, &chart.Deployment{Profile: "small", ServiceAccount: c.serviceAccount, Needs: c.needs})
		if grants != c.grants || made != c.made || problem != "" {
			t.Errorf("%s with %q: grants %v, made %v, %s", c.target, c.serviceAccount, grants, made, problem)
		}
		facts := stackSetupFacts{read: true, serviceAccount: c.serviceAccount, grants: grants, identity: made}
		if l := identityLine(facts, e.Stack, f.Targets[c.target].Cloud, platform.Cluster); l == nil || l.Text != c.text {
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

// ownECSTarget is a target whose stacks join an ECS cluster and a load
// balancer's listener of the customer's own.
const ownECSTarget = `aws-prod:
    cloud: aws
    account: "123456789012"
    location: us-east-1
    network:
      vpc: vpc-0123456789abcdef0
      privateSubnets: [subnet-0123456789abcdef0, subnet-0123456789abcdef1]
    existing:
      ecsCluster: shared-apps
      listener: arn:aws:elasticloadbalancing:us-east-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2
      listenerPriorities: 1000-1099`

// On ECS the page plans the stack's services for ECS, as diff does: the
// evaluation profile takes the cloud's own database, a container is never
// offered and one written is refused. Every task runs as the stack's own
// role, the ECS cluster and load balancer the target names are said, and no
// line names a Kubernetes thing.
func TestStackSetupOnECSIsPlannedForECS(t *testing.T) {
	needHelm(t)
	setup := strings.Replace(notesTargets, `aws-prod: {cloud: aws, account: "123456789012", location: us-east-1}`, ownECSTarget, 1) +
		notesChart(t) + "\n    runsOn: ecs\n    profile: evaluation\n"
	c, base, file := stackConsole(t, setup, nil)
	st, _ := getStacks(t, c, base)
	s := st.Stacks[0]

	if l := setupLine(t, s, "runs"); l.Text != "On Amazon ECS on AWS Fargate in us-east-1, in your ECS cluster shared-apps" ||
		l.Why != "Chosen in the setup file (runsOn: ecs)." || l.Detail != "runs on: ecs (runsOn); targets.aws-prod.existing in the setup file" || l.Problem || s.Setup.Cluster {
		t.Errorf("runs = %+v", l)
	}
	// The project page's header says the same, with what it runs in.
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if r := runsOnFact(t.Context(), m, file, "notes"); r == nil || r.Title != "Amazon ECS on AWS Fargate" || r.Joins != "in your ECS cluster shared-apps" || r.Kubernetes {
		t.Errorf("the header's runs on = %+v", r)
	}
	if l := setupLine(t, s, "services"); l.Text != "The cloud's own MySQL 8.4, made for this stack" || l.Problem {
		t.Errorf("services on ECS = %+v", l)
	}
	if l := setupLine(t, s, "network"); l.Text != "Your VPC vpc-0123456789abcdef0, 2 private subnets, behind your load balancer web" ||
		l.Detail != "targets.aws-prod.network and targets.aws-prod.existing in the setup file" {
		t.Errorf("network = %+v", l)
	}
	if l := setupLine(t, s, "identity"); l.Text != "Its own IAM role, which every task runs as" || l.Unknown {
		t.Errorf("identity = %+v", l)
	}
	for _, l := range s.Setup.Lines {
		for _, word := range []string{"Kubernetes", "namespace", "pod", "service account", "Helm"} {
			if strings.Contains(l.Text+" "+l.Why, word) {
				t.Errorf("line %s names %q off a cluster: %+v", l.ID, word, l)
			}
		}
	}
	if coming := strings.Join(s.Setup.Coming, " "); strings.Contains(coming, "Reusing an ECS cluster") {
		t.Errorf("reusing an ECS cluster is still coming: %v", s.Setup.Coming)
	}
	if p := placeOf(t, s, ""); p.Note != "Recommended. Amazon ECS on AWS Fargate, or a cluster when the stack or its target needs one." {
		t.Errorf("the rules = %+v", p)
	}
	if len(s.Needs) != 1 || s.Needs[0].How != chart.Managed || strings.Join(s.Needs[0].Providers, ",") != chart.Managed {
		t.Fatalf("the database on ECS = %+v", s.Needs)
	}

	before := read(t, file)
	code, text, _ := setStack(t, c, base, "notes", st, []string{"needs", "database", "provider"}, "container")
	if code != 400 || !strings.Contains(text, "a MySQL in a container runs beside the application on its cluster, and this stack runs on none") || read(t, file) != before {
		t.Errorf("a database in a container on ECS: %d %s", code, text)
	}
}

// A need written as provider: container holds the stack on a cluster: the
// page does not offer the container service, and does not write runsOn for
// it, because diff would refuse the stack there.
func TestAContainerNeedHoldsTheStackOnACluster(t *testing.T) {
	setup := strings.Replace(stackSetup, "        backupDays: 30 # the auditors asked\n", "        provider: container\n", 1)
	setup = strings.Replace(setup, "    profile: production\n", "    profile: evaluation\n", 1)
	withPlatform(t, newFakePlatform(platform.ECS))
	c, base, file := stackConsole(t, setup, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	// The refusal says why, the one setting to change, and that the cluster
	// this keeps it on is billed: nothing else on the target asks for one.
	p := placeOf(t, st.Stacks[0], "ecs")
	if p.Off != "Not for this stack, because its database runs in a container, which needs a cluster." || p.Coming ||
		p.Change != "To run it here, change its database under Services." || p.Cost != "A cluster on this target is billed." {
		t.Errorf("ECS with a database in a container = %+v", p)
	}
	before := read(t, file)
	if code, text, _ := setStack(t, c, base, "openwork", st, []string{"runsOn"}, "ecs"); code != 400 || !strings.Contains(text, "its database runs in a container") || read(t, file) != before {
		t.Errorf("runsOn ecs with a database in a container: %d %s", code, text)
	}
}

// A stack whose own entry holds it on a cluster is told the one change that
// lifts it. The change is found by asking the rule itself, so the page says
// nothing the rule does not, and the cluster is called billed only when
// nothing else in the setup file puts one on the target.
func TestARefusedPlaceSaysWhatToChange(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ECS))
	auto := &chart.StackUpdates{Auto: true}
	for _, c := range []struct {
		name  string
		stack chart.Stack
		want  string
	}{
		{"an exact version and nothing else", chart.Stack{Version: "0.18.46"}, ""},
		// A range and updates run on a container service: only egress holds
		// a stack on a cluster. updates.auto with the default runner is
		// refused there instead (updaterNeedsACluster), never held.
		{"a range", chart.Stack{Version: "^0.18.0"}, ""},
		{"the switch", chart.Stack{Version: "0.18.46", Updates: auto}, ""},
		{"a range and the switch", chart.Stack{Version: "^0.18.0", Updates: auto}, ""},
		{"an updates block with more in it", chart.Stack{Version: "0.18.46", Updates: &chart.StackUpdates{Auto: true, Channel: "beta"}}, ""},
		{"egress", chart.Stack{Version: "0.18.46", Egress: &chart.StackEgress{}}, "remove egress from the setup file"},
		{"a range, the switch and egress", chart.Stack{Version: "^0.18.0", Updates: auto, Egress: &chart.StackEgress{}}, "remove egress from the setup file"},
	} {
		got := clusterOnlyChange(c.stack)
		if got != c.want {
			t.Errorf("%s: change %q, want %q", c.name, got, c.want)
		}
		// Whatever the page says to change does lift the rule.
		if (got == "") != (onlyOnACluster(c.stack) == "") {
			t.Errorf("%s: change %q, but the rule says %q", c.name, got, onlyOnACluster(c.stack))
		}
	}

	ranged := strings.Replace(stackSetup, "version: 0.18.46", "version: ^0.18.0", 1)
	with := func(entry string) string {
		return strings.Replace(ranged, "    version: ^0.18.0\n", "    version: ^0.18.0\n"+entry, 1)
	}
	held := "Not for this stack, because "
	// A range alone runs on ECS: nothing refuses it.
	c, base, _ := stackConsole(t, ranged, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	if p := placeOf(t, st.Stacks[0], "ecs"); strings.HasPrefix(p.Off, held) || p.Change != "" || p.Cost != "" {
		t.Errorf("ECS with a version range = %+v", p)
	}
	// The updater in a cluster is refused with the way to run it here, and
	// no cluster is billed for it: none is given.
	c, base, _ = stackConsole(t, with("    updates: {auto: true}\n"), &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if p := placeOf(t, st.Stacks[0], "ecs"); p.Off != held+updaterNeedsACluster(chart.Stack{Updates: auto}, platform.ECS)+"." ||
		p.Change != "To run it here, set updates.runner: external." || p.Cost != "" {
		t.Errorf("ECS with updates.auto and the default runner = %+v", p)
	}
	c, base, _ = stackConsole(t, with("    updates: {auto: true, runner: external}\n"), &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if p := placeOf(t, st.Stacks[0], "ecs"); strings.HasPrefix(p.Off, held) || p.Change != "" {
		t.Errorf("ECS with an external runner = %+v", p)
	}
	// Egress holds it on a cluster, which is billed for it alone.
	egress := with("    egress: {scope: namespace, allow: []}\n")
	c, base, _ = stackConsole(t, egress, &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if p := placeOf(t, st.Stacks[0], "ecs"); p.Off != held+onlyOnACluster(chart.Stack{Egress: &chart.StackEgress{}})+"." ||
		p.Change != "To run it here, remove egress from the setup file." || p.Cost != "A cluster on this target is billed." {
		t.Errorf("ECS with egress = %+v", p)
	}

	// With sandboxes the target has a cluster whatever the stack asks, so
	// keeping the stack on it adds no cluster to the bill.
	c, base, _ = stackConsole(t, egress+"\nruntime:\n  opensandbox: true\ncluster:\n  name: acme\n", &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if p := placeOf(t, st.Stacks[0], "ecs"); p.Change != "To run it here, remove egress from the setup file." || p.Cost != "" {
		t.Errorf("ECS with egress beside sandboxes = %+v", p)
	}

	// The container service takes the stack off a cluster, not the cluster
	// off the bill: its note says so when the target keeps one anyway.
	c, base, _ = stackConsole(t, with("")+"\nruntime:\n  opensandbox: true\ncluster:\n  name: acme\n", &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if p := placeOf(t, st.Stacks[0], "ecs"); p.Off != "" || p.Note != "No cluster for this stack. Target aws-prod keeps its cluster, because this installation runs sandboxes on a cluster in every target." {
		t.Errorf("ECS beside sandboxes = %+v", p)
	}
	c, base, _ = stackConsole(t, with(""), &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if p := placeOf(t, st.Stacks[0], "ecs"); p.Off != "" || p.Note != "No cluster to create, run or pay for." {
		t.Errorf("ECS with nothing else on the target = %+v", p)
	}
}

// Each container service attaches the stack identity to what it runs, and
// says the existing pieces the target names; the console's words for a
// platform are there before it is built, so its arrival changes nothing
// here.
func TestEveryContainerServiceHasItsWords(t *testing.T) {
	for _, n := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
		w, ok := containerServices[n]
		if !ok || w.takes == "" {
			t.Errorf("%s has no words for its identity", n)
		}
		if l := identityLine(stackSetupFacts{}, chart.Stack{Target: "prod"}, n.Cloud(), n); l == nil || !strings.HasPrefix(l.Text, "Its own "+identityWords[n.Cloud()]+", which every ") {
			t.Errorf("identity on %s = %+v", n, l)
		}
	}
	apps := manifest.Target{Cloud: "azure", Existing: &manifest.Existing{ContainerAppsEnvironment: "/subscriptions/s/resourceGroups/g/providers/Microsoft.App/managedEnvironments/shared"}}
	if got := existingOn(apps, platform.ContainerApps, func(w serviceWords) func(manifest.Existing) string { return w.joins }); got != "in your Container Apps environment shared" {
		t.Errorf("a Container Apps environment = %q", got)
	}
	if got := existingOn(apps, platform.Cluster, func(w serviceWords) func(manifest.Existing) string { return w.joins }); got != "" {
		t.Errorf("existing pieces on a cluster = %q", got)
	}
	ecs := manifest.Target{Cloud: "aws", Existing: &manifest.Existing{Listener: "not an ARN"}}
	if got := existingOn(ecs, platform.ECS, func(w serviceWords) func(manifest.Existing) string { return w.behind }); got != "" {
		t.Errorf("a listener that is no ARN = %q", got)
	}
}

// The project's line names its cluster only when its stack runs on one:
// on a container service the line under it says where it runs.
func TestEnvironmentLineNamesAClusterOnlyOnOne(t *testing.T) {
	p := environmentPlan{Location: "us-east-1"}
	p.Cloud, p.Cluster = "aws", "differently"
	if got := environmentLine(pageEnvironment{}, p, pageStatus{}, true); got != "Planned for AWS · us-east-1 · cluster differently" {
		t.Errorf("on a cluster: %q", got)
	}
	if got := environmentLine(pageEnvironment{}, p, pageStatus{}, false); got != "Planned for AWS · us-east-1" {
		t.Errorf("on a container service: %q", got)
	}
}

// A chart that was not checked for a platform keeps the stack off it, and
// the page says so as such, not as a chart that cannot run there.
func TestChartKeepsOffSaysWhetherItWasChecked(t *testing.T) {
	off := func(r *chart.Report, parts ...string) consoleRefusal {
		return chartKeepsOff(stackSetupFacts{report: r, partsOff: parts}, platform.ECS)
	}
	if got := off(nil); got != (consoleRefusal{}) {
		t.Errorf("no check = %+v", got)
	}
	if got := off(&chart.Report{}); got.Off != "Offered once its chart is checked for Amazon ECS on AWS Fargate." || got.Change != "" {
		t.Errorf("not checked = %+v", got)
	}
	cannot := &chart.Report{Platforms: []chart.PlatformFit{{Platform: platform.ECS, Reasons: []string{"its web Deployment mounts a hostPath"}}}}
	if got := off(cannot); got.Off != "Its chart cannot run there, because its web Deployment mounts a hostPath." || got.Change != "" {
		t.Errorf("cannot = %+v", got)
	}
	runs := &chart.Report{Platforms: []chart.PlatformFit{{Platform: platform.ECS, Runs: true}}}
	if got := off(runs); got != (consoleRefusal{}) {
		t.Errorf("runs = %+v", got)
	}
	// A part the stack turns on is named, with the one change that
	// brings the platform back.
	if got := off(cannot, "runner"); got.Off != "Not for this stack. The runner part keeps this stack on a cluster, because its web Deployment mounts a hostPath." ||
		got.Change != "To run it here, turn off the runner part." {
		t.Errorf("one part = %+v", got)
	}
	if got := off(cannot, "disk", "runner"); !strings.HasPrefix(got.Off, "Not for this stack. The disk and runner parts keep this stack on a cluster, because ") ||
		got.Change != "To run it here, turn off the disk and runner parts." {
		t.Errorf("two parts = %+v", got)
	}
}

// On a container service the page offers storage.backupDays for a chart
// that claims a volume, shows the service's default until the file says,
// and writes only a number of days the platforms accept.
func TestBackupDaysIsASettingOnAContainerService(t *testing.T) {
	claims := &chart.Report{Portable: map[string]*chart.Portable{"default": {Objects: []chart.PortableObject{{Name: "data", Volume: &chart.PortableVolume{Size: "5Gi"}}}}}}
	none := &chart.Report{Portable: map[string]*chart.Portable{"default": {Objects: []chart.PortableObject{{Name: "web", Workload: &chart.PortableWorkload{}}}}}}
	three := 3
	for _, tc := range []struct {
		name string
		s    chart.Stack
		on   platform.Name
		r    *chart.Report
		want *consoleSetupFiles
	}{
		{"the default on ECS", chart.Stack{}, platform.ECS, claims, &consoleSetupFiles{Days: 7, Max: maxBackupDays}},
		{"what the file says", chart.Stack{Storage: &chart.StackStorage{BackupDays: &three}}, platform.CloudRun, claims, &consoleSetupFiles{Days: 3, Set: true, Max: maxBackupDays}},
		{"a cluster keeps its own volumes", chart.Stack{}, platform.Cluster, claims, nil},
		{"a chart that claims none", chart.Stack{}, platform.ContainerApps, none, nil},
		{"a chart not checked", chart.Stack{}, platform.ECS, nil, nil},
		{"where it runs is not known", chart.Stack{}, "", claims, nil},
	} {
		got := filesSetting(tc.s, tc.on, tc.r)
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	for _, n := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
		if backupDefault[n] == 0 {
			t.Errorf("no default backup days for %s", n)
		}
	}

	c, base, file := stackConsole(t, stackSetup, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	before := read(t, file)
	for _, bad := range []any{-1, 91, 2.5, "seven", true} {
		if code, text, _ := setStack(t, c, base, "openwork", st, []string{"storage", "backupDays"}, bad); code != 400 || !strings.Contains(text, "whole number of days") || read(t, file) != before {
			t.Errorf("backupDays %v: status %d %s", bad, code, text)
		}
	}
	code, text, st := setStack(t, c, base, "openwork", st, []string{"storage", "backupDays"}, 14)
	if code != 200 || !strings.Contains(read(t, file), "backupDays: 14") {
		t.Fatalf("backupDays 14: %d %s\n%s", code, text, read(t, file))
	}
	if m, err := manifest.Load(file); err != nil || m.Stacks["openwork"].Storage == nil || *m.Stacks["openwork"].Storage.BackupDays != 14 {
		t.Fatalf("the file the page wrote: %v\n%s", err, read(t, file))
	}
	if code, text, _ = setStack(t, c, base, "openwork", st, []string{"storage", "backupDays"}, 0); code != 200 || !strings.Contains(read(t, file), "backupDays: 0") {
		t.Fatalf("backupDays 0: %d %s", code, text)
	}
	st, _ = getStacks(t, c, base)
	if code, text, _ = setStack(t, c, base, "openwork", st, []string{"storage", "backupDays"}, nil); code != 200 || strings.Contains(read(t, file), "storage:") {
		t.Fatalf("back to the default: %d %s\n%s", code, text, read(t, file))
	}
	if _, err := manifest.Load(file); err != nil {
		t.Errorf("the file without backupDays does not load: %v\n%s", err, read(t, file))
	}
}

// How the app reaches its object storage is the chart's description's to
// say and is built: the page no longer lists it as coming.
func TestObjectStorageProtocolIsNotComing(t *testing.T) {
	d := consoleStackDescription{Needs: []consoleStackNeedV{{Role: "files", Type: chart.ObjectStorage}}}
	for _, cloud := range []string{"aws", "gcp", "azure"} {
		if coming := comingSettings(chart.Stack{Target: "t"}, cloud, d); len(coming) != 0 {
			t.Errorf("%s: coming %v", cloud, coming)
		}
	}
}
