package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/registry"
	"github.com/different-ai/differently/internal/registry/registrytest"
)

// withRegistry points image resolution at a registry in memory for the
// test: the real resolver, talking to a fake registry.
func withRegistry(t *testing.T) *registrytest.Registry {
	t.Helper()
	reg := registrytest.New(t)
	old := newImageResolver
	t.Cleanup(func() { newImageResolver = old })
	newImageResolver = func(c registry.Credentials) imageResolver {
		return &registry.Resolver{Client: reg.Client(), Credentials: c}
	}
	return reg
}

// taggedNotes is the example chart with its image named by tag.
func taggedNotes(t *testing.T) string {
	t.Helper()
	dir := notesChart(t)
	editChart(t, dir, "templates/_helpers.tpl", "{{ .Values.image.repository }}@{{ .Values.image.digest }}", "{{ .Values.image.repository }}:{{ .Values.image.tag }}")
	editChart(t, dir, "values.yaml", "  repository: registry.example.com/notes\n", "  repository: registry.example.com/notes\n  tag: \"1.0\"\n")
	return dir
}

// imageValues are the stack's values that point the chart at an image.
func imageValues(repository, tag string) string {
	return "    values: {image.repository: \"" + repository + "\", image.tag: \"" + tag + "\"}\n"
}

// answer makes askAtTerminal answer as a person at a terminal would.
func answer(t *testing.T, yes bool) *[]string {
	t.Helper()
	var asked []string
	old := askAtTerminal
	t.Cleanup(func() { askAtTerminal = old })
	askAtTerminal = func(_ *cobra.Command, q string) (bool, bool) {
		asked = append(asked, q)
		return true, yes
	}
	return &asked
}

func TestDiffResolvesEveryImageToADigest(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	reg := withRegistry(t)
	d := reg.Image("notes", "1.0", "linux/amd64")
	image := reg.Host() + "/notes:1.0"
	file := setup(t, stackFile(taggedNotes(t), evaluation+imageValues(reg.Host()+"/notes", "1.0")))

	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "    image "+image+" is "+d+" today; the cluster pulls it by tag\n") {
		t.Errorf("diff does not say the digest the tag gives:\n%s", out)
	}
	out = mustCLI(t, "diff", "-f", file, "-o", "json")
	for _, want := range []string{`"images": [`, `"image": "` + image + `"`, `"digest": "` + d + `"`, `"ref": "` + reg.Host() + `/notes@` + d + `"`} {
		if !strings.Contains(out, want) {
			t.Errorf("diff -o json lacks %s:\n%s", want, out)
		}
	}
	mustCLI(t, "apply", "-f", file)
	if f.upgrades != 1 {
		t.Errorf("apply ran helm %d times", f.upgrades)
	}
}

func TestAnImageThatCannotBePulledStopsApply(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	reg := withRegistry(t)
	reg.Image("notes", "1.0", "linux/amd64")

	// A tag the registry does not have.
	image := reg.Host() + "/notes:9.9"
	file := setup(t, stackFile(taggedNotes(t), evaluation+imageValues(reg.Host()+"/notes", "9.9")))
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil {
		t.Fatalf("apply deployed a missing image:\n%s", out)
	}
	for _, want := range []string{"! stack/notes", "images: nothing is deployed until every image of the chart can be pulled:", "image " + image + " (", "it is not in its registry: " + reg.Host() + " has no tag 9.9 in notes"} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal lacks %q:\n%s", want, out)
		}
	}
	if f.upgrades != 0 || len(f.applied) != 0 {
		t.Errorf("a missing image changed the cluster: %v", f.applied)
	}

	// A registry that cannot be reached.
	file = setup(t, stackFile(taggedNotes(t), evaluation+imageValues("127.0.0.1:1/notes", "1.0")))
	out, _, err = runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "image 127.0.0.1:1/notes:1.0 (") || !strings.Contains(out, "could not reach the registry 127.0.0.1:1") {
		t.Errorf("an unreachable registry: %v\n%s", err, out)
	}

	// A registry that refuses the stack's sign-in: the password is never
	// shown, and it is sent to that registry alone.
	reg.User, reg.Password = "robot", "right-password"
	t.Setenv("REG_USER", "robot")
	t.Setenv("REG_PASSWORD", "wrong-password")
	signIn := "    registry: {host: \"" + reg.Host() + "\", username: env:REG_USER, password: env:REG_PASSWORD}\n"
	file = setup(t, stackFile(taggedNotes(t), evaluation+imageValues(reg.Host()+"/notes", "1.0")+signIn))
	out, stderr, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "refused registry.username and registry.password") || strings.Contains(out+stderr, "wrong-password") {
		t.Errorf("a refused sign-in: %v\n%s", err, out)
	}
	if f.upgrades != 0 {
		t.Error("a refused sign-in deployed")
	}
	t.Setenv("REG_PASSWORD", "right-password")
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "image "+reg.Host()+"/notes:1.0 is sha256:") {
		t.Errorf("with the right sign-in:\n%s", out)
	}
}

// moveAfter moves a tag once n images have been resolved: between the
// plan and the change.
type moveAfter struct {
	inner imageResolver
	mu    sync.Mutex
	n     int
	move  func()
}

func (m *moveAfter) Resolve(ctx context.Context, image string, want *registry.Platform) (registry.Resolved, error) {
	m.mu.Lock()
	if m.n == 0 && m.move != nil {
		m.move()
		m.move = nil
	}
	m.n--
	m.mu.Unlock()
	return m.inner.Resolve(ctx, image, want)
}

func TestATagThatMovedAfterThePlanStopsApply(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	reg := withRegistry(t)
	first := reg.Image("notes", "1.0", "linux/amd64")
	var moved string
	real := newImageResolver
	m := &moveAfter{n: 1, move: func() { moved = reg.Image("notes", "1.0", "linux/amd64") }}
	newImageResolver = func(c registry.Credentials) imageResolver {
		m.inner = real(c)
		return m
	}
	file := setup(t, stackFile(taggedNotes(t), evaluation+imageValues(reg.Host()+"/notes", "1.0")))
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil {
		t.Fatalf("apply went on after the tag moved:\n%s", out)
	}
	want := "image " + reg.Host() + "/notes:1.0 was " + first + " when the plan was made and is " + moved + " now: its tag moved"
	if !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Nothing of it was changed") {
		t.Errorf("apply's error = %v, want %q", err, want)
	}
	if f.upgrades != 0 || len(f.applied) != 0 {
		t.Errorf("a moved tag changed the cluster: %v", f.applied)
	}
}

func TestAnImagePinnedByDigestIsCheckedNotResolvedAgain(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "lab")
	reg := withRegistry(t)
	d := reg.Image("notes", "1.0", "linux/amd64")
	reg.Image("notes", "1.0", "linux/amd64") // the tag moves on; the chart keeps its digest
	values := "    values: {image.repository: \"" + reg.Host() + "/notes\", image.digest: \"" + d + "\"}\n"
	file := setup(t, stackFile(notesChart(t), evaluation+values))
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "image "+reg.Host()+"/notes@"+d+": fixed by digest in the chart, and in the registry") {
		t.Errorf("a pinned image:\n%s", out)
	}
	for _, p := range reg.Requests() {
		if strings.HasSuffix(p, "/manifests/1.0") {
			t.Errorf("the tag of a pinned image was read: %s", p)
		}
	}
	// A digest the registry does not have is refused.
	missing := "sha256:" + strings.Repeat("0", 64)
	values = "    values: {image.repository: \"" + reg.Host() + "/notes\", image.digest: \"" + missing + "\"}\n"
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, stackFile(notesChart(t), evaluation+values)))
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "has no digest "+missing) {
		t.Errorf("a pinned digest the registry lacks:\n%s", out)
	}
}

func TestAContainerServiceDeploysTheDigestForItsPlatform(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "differently-prod").cloud = awsCloud(false)
	reg := withRegistry(t)
	_, per := reg.Index("notes", "1.0", "linux/amd64", "linux/arm64")
	ecs := newFakePlatform(platform.ECS)
	withPlatform(t, ecs)
	file := setup(t, awsStack(taggedNotes(t), imageValues(reg.Host()+"/notes", "1.0")))

	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "image "+reg.Host()+"/notes:1.0 is deployed as "+per["linux/amd64"]+" (linux/amd64)") {
		t.Errorf("diff on ECS:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if len(ecs.deployed) == 0 {
		t.Fatal("the platform deployed no image")
	}
	for _, ref := range ecs.deployed {
		if ref != reg.Host()+"/notes@"+per["linux/amd64"] {
			t.Errorf("deployed %s, not the amd64 digest", ref)
		}
	}

	// Tasks on arm64 get the arm64 image of the same index.
	ecs.arch = "arm64"
	delete(ecs.stacks, "notes")
	mustCLI(t, "apply", "-f", file)
	for _, ref := range ecs.deployed {
		if ref != reg.Host()+"/notes@"+per["linux/arm64"] {
			t.Errorf("deployed %s on arm64", ref)
		}
	}

	// An index without the platform the tasks run on is refused, named.
	ecs.arch = ""
	delete(ecs.stacks, "notes")
	reg.Index("notes", "1.0", "linux/arm64")
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "image "+reg.Host()+"/notes:1.0 (") || !strings.Contains(out, "it has no linux/amd64 image: it is built for linux/arm64") {
		t.Errorf("an index without amd64: %v\n%s", err, out)
	}

	// A platform never deploys an image it was not given a digest for.
	w := &stackWork{images: map[string]*stackImage{}}
	if _, err := w.pinnedImage("ghcr.io/acme/web:1.0"); err == nil || !strings.Contains(err.Error(), "was not resolved to a digest") {
		t.Errorf("pinnedImage of an unresolved image = %v", err)
	}
}

// notRolling is a newer notes chart whose migration the old version's code
// cannot run on.
func notRolling(t *testing.T, version string) string {
	t.Helper()
	dir := newerNotes(t, version, "")
	editChart(t, dir, "stack.yaml", "rolling: true", "rolling: false")
	return dir
}

func TestDowntimeIsShownAndApplyAsksForIt(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	mustCLI(t, "apply", "-f", setup(t, stackFile(notesChart(t), evaluation)))

	// An update whose migration is rolling takes no downtime.
	if out := mustCLI(t, "diff", "-f", setup(t, stackFile(newerNotes(t, "1.5.0", ""), evaluation))); strings.Contains(out, "downtime") {
		t.Errorf("a rolling migration shows downtime:\n%s", out)
	}

	file := setup(t, stackFile(notRolling(t, "1.5.0"), evaluation))
	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"    downtime: the chart says its migration is not rolling (update.migration.rolling: false): 1.4.2's code does not work on the schema 1.5.0 migrates to, so the application is down from the migration until 1.5.0 is ready\n",
		"stack/notes needs downtime, which apply asks a person to accept (--accept-downtime)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	out = mustCLI(t, "diff", "-f", file, "-o", "json")
	if !strings.Contains(out, `"downtime": [`) || !strings.Contains(out, `"kind": "migration"`) {
		t.Errorf("diff -o json lacks the downtime:\n%s", out)
	}

	// In CI there is no terminal to ask at: the flag is required, and
	// apply exits 3, having changed nothing.
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if exitCodeOf(err) != exitNotApplied || !strings.Contains(err.Error(), "stack/notes needs downtime, and there is no terminal to ask at: nothing was changed. differently apply --accept-downtime takes it") {
		t.Fatalf("apply without the flag: %v\n%s", err, out)
	}
	if !strings.Contains(out, "downtime: the chart says its migration is not rolling") || f.version != "1.4.2" || f.upgrades != 1 {
		t.Errorf("apply refused, and showed the plan, at %s after %d upgrades:\n%s", f.version, f.upgrades, out)
	}
	// With -o json the answer says so too.
	out, _, err = runCLI(t, "", "apply", "-f", file, "-o", "json")
	var refused applyAnswer
	if jerr := json.Unmarshal([]byte(out), &refused); exitCodeOf(err) != exitNotApplied || jerr != nil || refused.OK || refused.Exit != exitNotApplied ||
		len(refused.Reasons) == 0 || refused.Reasons[len(refused.Reasons)-1].Code != "downtime-not-accepted" || f.version != "1.4.2" {
		t.Fatalf("apply -o json without the flag: %v %v\n%s", err, jerr, out)
	}
	// A person who says no.
	asked := answer(t, false)
	if _, _, err := runCLI(t, "", "apply", "-f", file); exitCodeOf(err) != exitNotApplied || !strings.Contains(err.Error(), "the downtime was not accepted") || f.version != "1.4.2" {
		t.Fatalf("a person said no: %v, at %s", err, f.version)
	}
	if len(*asked) != 1 || !strings.Contains((*asked)[0], "stack/notes needs downtime, for the reasons above. Apply anyway? [y/N]") {
		t.Errorf("asked %q", *asked)
	}
	// A person who says yes.
	answer(t, true)
	mustCLI(t, "apply", "-f", file)
	if f.version != "1.5.0" {
		t.Fatalf("a person said yes, and %s runs", f.version)
	}
	// Once applied, nothing is left, and no downtime either.
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after apply:\n%s", out)
	}

	// The flag takes it without asking.
	askAtTerminal = func(*cobra.Command, string) (bool, bool) {
		t.Fatal("asked with --accept-downtime")
		return false, false
	}
	file = setup(t, stackFile(notRolling(t, "1.6.0"), evaluation))
	mustCLI(t, "apply", "-f", file, "--accept-downtime")
	if f.version != "1.6.0" {
		t.Errorf("--accept-downtime, and %s runs", f.version)
	}
}

func TestAMoveBetweenPlatformsIsDowntime(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	ecs := newFakePlatform(platform.ECS)
	withPlatform(t, ecs)
	ecs.stacks["notes"] = &fakeStack{version: "1.4.2", down: map[string]bool{}}
	file := setup(t, awsStack(notesChart(t), "    runsOn: cluster\n"))
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "downtime: version 1.4.2 runs on Amazon ECS on AWS Fargate and this deploys the stack anew on the target's Kubernetes cluster: moving between platforms is a new deployment") {
		t.Errorf("a move to the cluster:\n%s", out)
	}
	// Nothing takes the old deployment down, and the line says so rather
	// than leave it to be found on a bill.
	if !strings.Contains(out, "The one on Amazon ECS on AWS Fargate keeps running, and is billed, until you take it down there: Differently has no command that removes a stack yet") {
		t.Errorf("a move does not say the old deployment keeps running:\n%s", out)
	}
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil || f.upgrades != 0 {
		t.Errorf("a move was applied without accepting its downtime: %v", err)
	}
	mustCLI(t, "apply", "-f", file, "--accept-downtime")
	if f.upgrades != 1 {
		t.Errorf("accepted, and helm ran %d times", f.upgrades)
	}
}

func TestAPlatformReportsARolloutThatCannotKeepTheOldVersion(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "differently-prod").cloud = awsCloud(false)
	ecs := newFakePlatform(platform.ECS)
	withPlatform(t, ecs)
	mustCLI(t, "apply", "-f", setup(t, awsStack(notesChart(t), "")))
	ecs.rollout = "the services' tasks are all replaced at once"
	file := setup(t, awsStack(newerNotes(t, "1.5.0", ""), ""))
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "    downtime: the services' tasks are all replaced at once\n") {
		t.Errorf("the platform's downtime:\n%s", out)
	}
	ecs.steps = nil
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil || len(ecs.steps) != 0 {
		t.Errorf("applied without accepting: %v %v", err, ecs.steps)
	}
	mustCLI(t, "apply", "-f", file, "--accept-downtime")
	if rel, _ := ecs.Installed(t.Context(), stackPlace{Stack: "notes"}, ""); rel == nil || rel.version != "1.5.0" {
		t.Errorf("after accepting: %+v", rel)
	}
}

// A platform whose Diff does not record the version it runs cannot skip
// the downtime check: the stack is refused, and nothing is deployed.
func TestAPlatformThatDoesNotRecordWhatRunsIsRefused(t *testing.T) {
	needHelm(t)
	realServer(t)
	// The target has no cluster, so rule 4 chooses the fake container service.
	newFakeCluster(t, "differently-prod").cloud = awsCloud(false)
	ecs := newFakePlatform(platform.ECS)
	withPlatform(t, ecs)
	mustCLI(t, "apply", "-f", setup(t, awsStack(notesChart(t), "")))
	ecs.forgetsInstalled = true
	file := setup(t, awsStack(newerNotes(t, "1.5.0", ""), ""))
	out, _, err := runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "the platform's diff did not record it") {
		t.Errorf("diff went on without knowing what runs: %v\n%s", err, out)
	}
	ecs.steps = nil
	out, _, err = runCLI(t, "", "apply", "-f", file, "--accept-downtime")
	if err == nil || len(ecs.steps) != 0 || !strings.Contains(out, "version 1.4.2 of the stack runs on Amazon ECS") {
		t.Errorf("applied without knowing what runs: %v %v\n%s", err, ecs.steps, out)
	}
	if rel, _ := ecs.Installed(t.Context(), stackPlace{Stack: "notes"}, ""); rel == nil || rel.version != "1.4.2" {
		t.Errorf("the stack changed: %+v", rel)
	}
}

func TestTheUpdaterLeavesDowntimeToAPerson(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      auto: true\n      runner: external\n")))
	mustCLI(t, "apply", "-f", file)
	notRollingAt := func(version string) []byte {
		archive, _ := packageChart("../../examples/stacks/notes", version, func(name string, b []byte) []byte {
			if name == "stack.yaml" {
				return bytes.Replace(b, []byte("rolling: true"), []byte("rolling: false"), 1)
			}
			return b
		})
		return archive
	}
	p.release("1.5.0", notRollingAt("1.5.0"))

	// The updater leaves it, and says why and what to run, in the words
	// every place that reports an update uses.
	out := mustCLI(t, "update", "-f", file, "--due")
	if f.version != "1.4.2" ||
		!strings.Contains(out, "1.5.0 is ready and needs your OK because it stops the application for its migration (rolling: false).") ||
		!strings.Contains(out, "  downtime: the chart says its migration is not rolling") ||
		!strings.Contains(out, "1. Take it now: differently update --accept-downtime notes") ||
		!strings.Contains(out, "2. Or let the updater take it inside its window (every day, 02:00 for 3 hours, UTC): differently update --accept-downtime --in-window notes") {
		t.Fatalf("the updater took downtime, or did not say why it waits, at %s:\n%s", f.version, out)
	}
	st := f.record(t)
	if st.Next != "1.5.0" || len(st.Waiting) != 1 || st.Waiting[0].Reason != holdDowntime || st.Waiting[0].Command != "differently update --accept-downtime notes" ||
		st.Waiting[0].InWindow != "differently update --accept-downtime --in-window notes" || len(st.Waiting[0].Downtime) != 1 || st.Waiting[0].Downtime[0].Kind != downtimeMigration {
		t.Fatalf("the record keeps the hold: %+v", st)
	}
	if _, _, err := runCLI(t, "", "update", "-f", file, "--due", "--accept-downtime"); err == nil {
		t.Error("the updater must not take --accept-downtime")
	}

	// differently status reads the record on a cluster and says the same.
	status, _, _ := runCLI(t, "", "status", "-f", file, "notes")
	if !strings.Contains(status, "  1.5.0 is ready and needs your OK because it stops the application for its migration (rolling: false).") ||
		!strings.Contains(status, "Take it now: differently update --accept-downtime notes") || !strings.Contains(status, "from the update record, as the last update or check left it") {
		t.Errorf("status:\n%s", status)
	}
	raw, _, _ := runCLI(t, "", "status", "-f", file, "-o", "json")
	var statuses []stackStatus
	if err := json.Unmarshal([]byte(raw), &statuses); err != nil || len(statuses) != 1 || len(statuses[0].Waiting) != 1 || statuses[0].Waiting[0].Command != "differently update --accept-downtime notes" || statuses[0].UpdateChecked == "" {
		t.Errorf("status -o json: %v\n%s", err, raw)
	}
	// An agent reads the hold as a reason with update's code, and the
	// commands that take it as next steps; the running version stays ok.
	var answers []statusAnswer
	if err := json.Unmarshal([]byte(raw), &answers); err != nil || len(answers) != 1 || !answers[0].OK ||
		!slices.ContainsFunc(answers[0].Reasons, func(r agentReason) bool { return r.Code == "downtime-not-accepted" && r.Subject == "notes" }) ||
		!slices.Contains(answers[0].Next, "differently update --accept-downtime notes") {
		t.Errorf("status -o json agent fields: %v\n%s", err, raw)
	}
	checkNextCommands(t, answers[0].Next)

	// --check shows the downtime lines, and the same hold.
	out = mustCLI(t, "update", "-f", file, "--check")
	if !strings.Contains(out, "would update 1.4.2 → 1.5.0") || !strings.Contains(out, "  downtime: the chart says its migration is not rolling") ||
		!strings.Contains(out, "1.5.0 is ready and needs your OK because it stops the application for its migration (rolling: false).") {
		t.Errorf("check:\n%s", out)
	}
	// -o json gives an agent the reason and the commands.
	raw = mustCLI(t, "update", "notes", "-f", file, "--check", "-o", "json")
	var outcomes []updateOutcome
	if err := json.Unmarshal([]byte(raw), &outcomes); err != nil || len(outcomes) != 1 || outcomes[0].Result != "would-update" || outcomes[0].To != "1.5.0" ||
		len(outcomes[0].Waiting) != 1 || outcomes[0].Waiting[0].Reason != holdDowntime || outcomes[0].Waiting[0].Command != "differently update --accept-downtime notes" {
		t.Errorf("update --check -o json: %v\n%s", err, raw)
	}
	// A person without a terminal gives the flag.
	if out, _, err := runCLI(t, "", "update", "-f", file); err == nil || !strings.Contains(out, "1.5.0 needs downtime (the chart says its migration is not rolling") || !strings.Contains(out, "no terminal to ask at: nothing was changed. differently update --accept-downtime notes takes it") || f.version != "1.4.2" {
		t.Fatalf("update without the flag: %v, at %s:\n%s", err, f.version, out)
	} else if exitCodeOf(err) != exitNotApplied {
		t.Errorf("update that waits for a yes exits %d, want %d", exitCodeOf(err), exitNotApplied)
	}
	// -o json never asks, and says so rather than blaming a terminal.
	raw, _, err := runCLI(t, "", "update", "notes", "-f", file, "-o", "json")
	if exitCodeOf(err) != exitNotApplied {
		t.Errorf("update -o json that waits for a yes exits %d, want %d", exitCodeOf(err), exitNotApplied)
	}
	if err := json.Unmarshal([]byte(raw), &outcomes); err != nil || len(outcomes) != 1 || !strings.Contains(outcomes[0].Error, "and -o json does not ask: nothing was changed") || f.version != "1.4.2" {
		t.Errorf("update -o json with downtime: %v\n%s", err, raw)
	}
	// With no stack to update, -o json prints an empty list.
	if out := mustCLI(t, "update", "-f", setup(t, rangedStack("1.4.2", "")), "-o", "json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("update -o json with nothing to update: %q", out)
	}

	// Accepted ahead of time, for the updater to take in its window:
	// nothing changes now, and the record holds that one version.
	if _, _, err := runCLI(t, "", "update", "notes", "-f", file, "--in-window"); err == nil {
		t.Error("--in-window without --accept-downtime must be refused")
	}
	out = mustCLI(t, "update", "notes", "-f", file, "--accept-downtime", "--in-window")
	if f.version != "1.4.2" || !strings.Contains(out, "accepted the downtime of 1.5.0") || !strings.Contains(out, "the updater takes 1.5.0 in its next window, Sun 6 Dec 02:00 UTC") {
		t.Fatalf("accept for the window, at %s:\n%s", f.version, out)
	}
	st = f.record(t)
	if a := st.DowntimeAccepted; a == nil || a.Version != "1.5.0" || a.Digest != p.feed.Releases[1].Digest || len(a.Reasons) != 1 || !strings.Contains(a.By, "a person") {
		t.Fatalf("the acceptance: %+v", st.DowntimeAccepted)
	}
	if status, _, _ := runCLI(t, "", "status", "-f", file, "notes"); !strings.Contains(status, "The downtime of 1.5.0 was accepted on 5 Dec 2026 02:30 UTC by a person, with differently update --accept-downtime --in-window: the updater takes 1.5.0 inside its window") || strings.Contains(status, "Take it now") {
		t.Errorf("status after the acceptance:\n%s", status)
	}

	// Accepted before any hold of the version is recorded, status says the
	// acceptance too.
	before := f.record(t)
	writeRecord(t, f, updateStore{Asks: before.Asks, Sequence: before.Sequence, Feed: before.Feed, Keys: before.Keys, DowntimeAccepted: before.DowntimeAccepted})
	if status, _, _ := runCLI(t, "", "status", "-f", file, "notes"); !strings.Contains(status, "The downtime of 1.5.0 was accepted on 5 Dec 2026 02:30 UTC") {
		t.Errorf("status with an acceptance and no hold yet:\n%s", status)
	}
	writeRecord(t, f, before)

	// A newer version that needs downtime is not covered: it waits, and the
	// updater takes the one accepted, and only once.
	p.release("1.5.1", notRollingAt("1.5.1"))
	out = mustCLI(t, "update", "-f", file, "--due")
	if f.version != "1.5.0" || !strings.Contains(out, "1.5.1 is ready and needs your OK") {
		t.Fatalf("the updater takes the version accepted, and leaves the newer one, at %s:\n%s", f.version, out)
	}
	// The acceptance was written spent before the update started.
	if strings.Contains(f.recordAtUpgrade, "downtimeAccepted") {
		t.Errorf("helm upgrade ran while the record still held the acceptance:\n%s", f.recordAtUpgrade)
	}
	st = f.record(t)
	if st.DowntimeAccepted != nil || st.Last == nil || st.Last.To != "1.5.0" || st.Last.By != "an external runner, with differently update --due, taking the downtime a person accepted on 5 Dec 2026 02:30 UTC" {
		t.Fatalf("after the update the acceptance is spent: %+v %+v", st.DowntimeAccepted, st.Last)
	}
	if out := mustCLI(t, "update", "-f", file, "--due"); f.version != "1.5.0" || !strings.Contains(out, "1.5.1 is ready and needs your OK") {
		t.Fatalf("1.5.1 still waits, at %s:\n%s", f.version, out)
	}

	// An acceptance for another chart, or another reason, covers nothing:
	// the updater withdraws it and says what changed, and status and the
	// console never say the updater takes the version.
	st = f.record(t)
	if st.Waiting[0].Digest != p.feed.Releases[2].Digest {
		t.Fatalf("the downtime hold does not carry the chart's sha256: %+v", st.Waiting[0])
	}
	why := st.Waiting[0].Downtime[0].Why
	for _, c := range []struct {
		a    *downtimeAcceptance
		says string
	}{
		{&downtimeAcceptance{Version: "1.5.1", Digest: "sha256:0000", Reasons: []string{why}, At: p.clock}, "its chart is now " + p.feed.Releases[2].Digest + ", and the acceptance was for sha256:0000"},
		{&downtimeAcceptance{Version: "1.5.1", Digest: p.feed.Releases[2].Digest, Reasons: []string{"another reason"}, At: p.clock}, "it now also needs downtime because it stops the application for its migration (rolling: false), which was not accepted"},
		{&downtimeAcceptance{Version: "1.5.1", Reasons: []string{why}, At: p.clock}, "and the acceptance was for no chart sha256"},
	} {
		st.DowntimeAccepted = c.a
		writeRecord(t, f, st)
		taken := "The downtime of 1.5.1 was accepted"
		if status, _, _ := runCLI(t, "", "status", "-f", file, "notes"); strings.Contains(status, taken) || !strings.Contains(status, "1.5.1 is ready and needs your OK") {
			t.Errorf("status says the updater takes a version it refuses (%+v):\n%s", c.a, status)
		}
		up := consoleStackUpdates{}
		if up.withRecord(&st, p.clock); up.Accepted != "" || len(up.Waiting) != 1 {
			t.Errorf("the console says the updater takes a version it refuses (%+v): %+v", c.a, up)
		}
		out := mustCLI(t, "update", "-f", file, "--due")
		if f.version != "1.5.0" || !strings.Contains(out, "1.5.1 is ready and needs your OK") || !strings.Contains(out, "A person accepted the downtime of 1.5.1 on 5 Dec 2026") ||
			!strings.Contains(out, c.says) || !strings.Contains(out, "that acceptance was withdrawn, and it waits for a person again") {
			t.Fatalf("an acceptance that does not match took downtime, or the hold does not say why (%+v), at %s:\n%s", c.a, f.version, out)
		}
		if f.record(t).DowntimeAccepted != nil {
			t.Fatalf("an acceptance that does not match was kept: %+v", f.record(t).DowntimeAccepted)
		}
	}

	// A stack the updater does not keep up to date has nothing to accept for.
	manual := setup(t, rangedStack("^1.4.0", p.updatesBlock("      runner: external\n")))
	if _, _, err := runCLI(t, "", "update", "notes", "-f", manual, "--accept-downtime", "--in-window"); err == nil {
		t.Error("--in-window without updates.auto must be refused")
	}
	if out := mustCLI(t, "update", "-f", file, "--accept-downtime"); f.version != "1.5.1" {
		t.Fatalf("a person takes it:\n%s", out)
	}

	// apply that installs the version accepted, or a later one, leaves no
	// acceptance behind.
	p.release("1.5.2", notRollingAt("1.5.2"))
	st = f.record(t)
	st.DowntimeAccepted = &downtimeAcceptance{Version: "1.5.2", Digest: p.feed.Find("1.5.2").Digest, Reasons: []string{"the chart says"}, At: p.clock}
	writeRecord(t, f, st)
	pinned := setup(t, rangedStack("^1.5.2", p.updatesBlock("      auto: true\n      runner: external\n")))
	if out := mustCLI(t, "apply", "-f", pinned, "--accept-downtime"); f.version != "1.5.2" || f.record(t).DowntimeAccepted != nil {
		t.Fatalf("apply to 1.5.2 kept the acceptance (%+v), at %s:\n%s", f.record(t).DowntimeAccepted, f.version, out)
	}
}

// writeRecord replaces a stack's update record in the fake cluster.
func writeRecord(t *testing.T, f *fakeCluster, st updateStore) {
	t.Helper()
	b, _ := json.Marshal(st)
	cm, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "notes-updates", "namespace": "notes"}, "data": map[string]string{"state.json": string(b)}})
	f.objects["ConfigMap notes/notes-updates"] = string(cm)
}

func TestNothingRunsWithDowntimeNotAccepted(t *testing.T) {
	ran := false
	items := []planned{{Kind: "stack", Name: "app", Action: actChange,
		Downtime: []downtimeReason{{Kind: downtimeRollout, Why: "the tasks are replaced at once"}},
		steps:    []step{{run: func(context.Context) error { ran = true; return nil }}}}}
	if err := readyToRun(t.Context(), items); err == nil || !strings.Contains(err.Error(), "stack/app needs downtime (the tasks are replaced at once)") {
		t.Errorf("readyToRun = %v", err)
	}
	if _, err := runPlan(t.Context(), nil, items, nil); err == nil || ran {
		t.Errorf("runPlan ran a step with downtime not accepted: %v", err)
	}
	items[0].downtimeAccepted = true
	checked := false
	items[0].checks = []func(context.Context) error{func(context.Context) error { checked = true; return nil }}
	if _, err := runPlan(t.Context(), nil, items, nil); err != nil || !ran || !checked {
		t.Errorf("accepted: %v, ran %v, checked %v", err, ran, checked)
	}
}

// On a cluster Kubernetes stops a Recreate Deployment's pods itself, as
// the chart asks, and diff does not call it downtime: an update of a chart
// that says Recreate is not left for a person there.
func TestARecreateDeploymentOnAClusterIsNotReportedAsDowntime(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	chartDir := recreateNotes(t)
	file := setup(t, awsStack(chartDir, "    runsOn: cluster\n"))
	mustCLI(t, "apply", "-f", file)
	setChartVersion(t, chartDir, "1.5.0")
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "downtime:") {
		t.Errorf("an update on a cluster says downtime:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if f.version != "1.5.0" {
		t.Errorf("the update was not applied: %s runs", f.version)
	}
}
