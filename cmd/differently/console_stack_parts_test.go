package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// notesWithParts is the example chart with two more parts. "disk" is a
// Deployment that stops before its next version starts and keeps its files
// on a volume, which Cloud Run and Container Apps refuse and a cluster and
// ECS keep. "banner" changes a value no object reads, so it runs anywhere.
func notesWithParts(t *testing.T) string {
	t.Helper()
	dir := notesChart(t)
	add := func(name, text string) {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	add("values.yaml", "\ndisk:\n  enabled: false\nbanner:\n  enabled: false\n")
	description, err := os.ReadFile(filepath.Join(dir, "stack.yaml"))
	if err != nil || !strings.Contains(string(description), "\nparts:\n") {
		t.Fatalf("the example's description has no parts: %v", err)
	}
	with := strings.Replace(string(description), "\nparts:\n", "\nparts:\n  disk:\n    description: Keeps files on a disk.\n    values:\n      disk.enabled: true\n  banner:\n    description: Shows a banner.\n    values:\n      banner.enabled: true\n", 1)
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), []byte(with), 0o644); err != nil {
		t.Fatal(err)
	}
	add("templates/disk.yaml", `{{- if .Values.disk.enabled }}
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: {{ include "notes.name" . }}-disk
spec:
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "notes.name" . }}-disk
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector:
    matchLabels: {app.kubernetes.io/component: disk}
  template:
    metadata:
      labels: {app.kubernetes.io/component: disk}
    spec:
      {{- with .Values.imagePullSecrets }}
      imagePullSecrets:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      containers:
        - name: disk
          image: {{ include "notes.image" . | quote }}
          args: [disk]
          readinessProbe:
            httpGet: {path: /ready, port: 8082}
          volumeMounts:
            - {name: files, mountPath: /files}
      volumes:
        - name: files
          persistentVolumeClaim: {claimName: {{ include "notes.name" . }}-disk}
{{- end }}
`)
	return dir
}

const notesOnGCP = "version: 2\ninstallation: acme\ntargets:\n  gcp-prod: {cloud: gcp, account: acme-prod-1234, location: us-central1}\nstacks:\n  notes:\n    target: gcp-prod\n    release: "

// Where a stack can run is judged with its own profile and parts, as diff
// judges it, not with every part its chart has. A part Cloud Run cannot run
// keeps off Cloud Run the stacks that turn it on, by name and with the one
// change that brings Cloud Run back, and no other stack of the same chart.
func TestWhereAStackRunsIsJudgedByItsOwnParts(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	const why = "Deployment check-disk: says strategy: Recreate and mounts PersistentVolumeClaim check-disk"
	c, base, file := stackConsole(t, notesOnGCP+notesWithParts(t)+"\n    profile: production\n", nil)
	st, _ := getStacks(t, c, base)

	// The part is off: Cloud Run is offered, though the chart has a part
	// it cannot run.
	if p := placeOf(t, st.Stacks[0], "cloud-run"); p.Off != "" || p.Change != "" {
		t.Fatalf("Cloud Run without the part = %+v", p)
	}

	// The part is on: Cloud Run is refused for this stack, and the part is
	// named with the one change after which it is offered.
	code, text, st := setStack(t, c, base, "notes", st, []string{"parts"}, []string{"disk"})
	if code != 200 {
		t.Fatalf("the disk part on a cluster: %d %s", code, text)
	}
	p := placeOf(t, st.Stacks[0], "cloud-run")
	if !strings.HasPrefix(p.Off, "Not for this stack. The disk part keeps this stack on a cluster, because "+why+", so its pods must stop before the new ones start; Cloud Run ") ||
		!strings.HasSuffix(p.Off, ".") || p.Change != "To run it here, turn off the disk part." || p.Coming {
		t.Errorf("Cloud Run with the part = %+v", p)
	}
	before := read(t, file)
	if code, text, _ := setStack(t, c, base, "notes", st, []string{"runsOn"}, "cloud-run"); code != 400 ||
		!strings.Contains(text, "runsOn: the disk part keeps this stack on a cluster, because "+why) || read(t, file) != before {
		t.Errorf("runsOn cloud-run with the part: %d %s", code, text)
	}

	// With a second part on that Cloud Run can run, each is checked alone
	// and only the one that keeps it off is named.
	if code, text, st = setStack(t, c, base, "notes", st, []string{"parts"}, []string{"banner", "disk"}); code != 200 {
		t.Fatalf("both parts on a cluster: %d %s", code, text)
	}
	if p := placeOf(t, st.Stacks[0], "cloud-run"); !strings.HasPrefix(p.Off, "Not for this stack. The disk part keeps this stack on a cluster, because ") || p.Change != "To run it here, turn off the disk part." {
		t.Errorf("Cloud Run with both parts = %+v", p)
	}

	// Without the disk part the stack is written onto Cloud Run.
	if code, text, st = setStack(t, c, base, "notes", st, []string{"parts"}, []string{"banner"}); code != 200 {
		t.Fatalf("the banner part alone: %d %s", code, text)
	}
	if p := placeOf(t, st.Stacks[0], "cloud-run"); p.Off != "" {
		t.Fatalf("Cloud Run with the banner part = %+v", p)
	}
	if code, text, st = setStack(t, c, base, "notes", st, []string{"runsOn"}, "cloud-run"); code != 200 || st.Stacks[0].Setup.RunsOn != "cloud-run" {
		t.Fatalf("runsOn cloud-run: %d %s", code, text)
	}
	if _, err := manifest.Load(file); err != nil {
		t.Errorf("the file the page wrote does not load: %v", err)
	}
}

// A stack that runs on a container service keeps to the parts and the
// profile that service can run. Turning on a part it cannot run would take
// the stack's place away as a side effect of a tick, so the page refuses
// it before it writes, with the part's name, the chart's reason and the
// way to turn it on. A part the service can run is written.
func TestAPartThatLeavesAContainerServiceIsRefusedBeforeTheWrite(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	c, base, file := stackConsole(t, notesOnGCP+notesWithParts(t)+"\n    runsOn: cloud-run\n    profile: production\n", nil)
	st, _ := getStacks(t, c, base)
	if l := setupLine(t, st.Stacks[0], "runs"); !strings.HasPrefix(l.Text, "On Google Cloud Run") || l.Problem {
		t.Fatalf("runs = %+v", l)
	}

	before := read(t, file)
	for _, parts := range [][]string{{"disk"}, {"banner", "disk"}} {
		code, text, _ := setStack(t, c, base, "notes", st, []string{"parts"}, parts)
		if code != 400 || read(t, file) != before ||
			!strings.Contains(text, "the disk part keeps this stack on a cluster, and it runs on Google Cloud Run, because Deployment check-disk: says strategy: Recreate") ||
			!strings.Contains(text, `To turn it on, first choose the target's Kubernetes cluster under \"Run it on\"`) {
			t.Errorf("parts %v on Cloud Run: %d %s", parts, code, text)
		}
	}

	// The other direction: a part Cloud Run can run is written, and the
	// stack stays where it is.
	code, text, st := setStack(t, c, base, "notes", st, []string{"parts"}, []string{"banner"})
	if code != 200 || !strings.Contains(read(t, file), "banner") || st.Stacks[0].Setup.RunsOn != "cloud-run" {
		t.Fatalf("the banner part on Cloud Run: %d %s\n%s", code, text, read(t, file))
	}
	if _, err := manifest.Load(file); err != nil {
		t.Errorf("the file the page wrote does not load: %v", err)
	}

	// On a cluster the same tick is written: the refusal is for the place
	// the stack runs, not for the part.
	if code, text, st = setStack(t, c, base, "notes", st, []string{"runsOn"}, "cluster"); code != 200 {
		t.Fatalf("runsOn cluster: %d %s", code, text)
	}
	if code, text, _ = setStack(t, c, base, "notes", st, []string{"parts"}, []string{"banner", "disk"}); code != 200 || !strings.Contains(read(t, file), "disk") {
		t.Errorf("the disk part on a cluster: %d %s", code, text)
	}
}

// The same part on ECS, which keeps a disk: nothing is refused.
func TestAPartAContainerServiceCanRunIsWrittenThere(t *testing.T) {
	needHelm(t)
	setup := strings.Replace(notesTargets, `aws-prod: {cloud: aws, account: "123456789012", location: us-east-1}`, ownECSTarget, 1) +
		notesWithParts(t) + "\n    runsOn: ecs\n    profile: evaluation\n"
	c, base, file := stackConsole(t, setup, nil)
	st, _ := getStacks(t, c, base)
	code, text, st := setStack(t, c, base, "notes", st, []string{"parts"}, []string{"disk"})
	if code != 200 || !strings.Contains(read(t, file), "disk") {
		t.Fatalf("the disk part on ECS: %d %s", code, text)
	}
	if p := placeOf(t, st.Stacks[0], "ecs"); p.Off != "" {
		t.Errorf("ECS with the disk part = %+v", p)
	}
}

const updatesFeed = "    updates:\n" +
	"      feed: https://updates.example.com/openwork/feed.json\n" +
	"      keys: [\"ed25519:fqdrPlNMbYXt0x0x/TJDwN7PewhrlWOZZLXjR2gVJHE=\"]\n"

// A stack its repository deploys says so on its card and before Apply, in
// diff's words, and cannot also be kept up to date by the updater: the
// switch is off with the loader's reason, and a request to turn it on
// writes nothing, because the file would no longer load.
func TestAStackItsRepositoryDeploysSaysSoAndKeepsTheUpdaterOff(t *testing.T) {
	setup := strings.Replace(stackSetup, "    profile: production\n", "    profile: production\n    ci: {github: acme/infra}\n"+updatesFeed, 1)
	c, base, file := stackConsole(t, setup, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	s := st.Stacks[0]
	const deploys = "Deploys: from GitHub Actions in acme/infra, when a change merges to main (ci); no updater."
	if s.Deploys != deploys {
		t.Errorf("deploys = %q", s.Deploys)
	}
	const off = "The stack is deployed from its repository, and updates.auto has the updater move it too; a stack uses one or the other: remove updates.auto, or remove ci."
	if s.Updates == nil || s.Updates.Auto || s.Updates.Off != off {
		t.Errorf("updates = %+v", s.Updates)
	}
	before := read(t, file)
	code, text := postStack(t, c, base+"/local/stacks/set", setBody(st,
		change{"path": []string{"version"}, "value": "^0.18.46"},
		change{"path": []string{"updates", "auto"}, "value": true}), nil)
	if code != 400 || !strings.Contains(text, "a stack uses one or the other: remove updates.auto, or remove ci") || read(t, file) != before {
		t.Errorf("the updater on a stack its repository deploys: %d %s", code, text)
	}
	if _, err := manifest.Load(file); err != nil {
		t.Errorf("the setup file does not load: %v", err)
	}

	// The review says who deploys it before anything is applied from here.
	var p consoleStackPlan
	if code, text := postStack(t, c, base+"/local/stacks/plan", change{"stack": "openwork"}, &p); code != 200 {
		t.Fatalf("review: %d %s", code, text)
	}
	if p.Deploys != deploys+" Applying from this machine still works, for example to fix something urgently. The next merge applies the file again." {
		t.Errorf("the review's deploys = %q", p.Deploys)
	}

	// A stack nothing else deploys says none of it.
	c, base, _ = stackConsole(t, strings.Replace(stackSetup, "    profile: production\n", "    profile: production\n"+updatesFeed, 1), &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if s := st.Stacks[0]; s.Deploys != "" || s.Updates == nil || s.Updates.Off != "" || s.Updates.Service != "" || s.Updates.ClusterOff != "" {
		t.Errorf("a stack without ci: deploys %q, updates %+v", s.Deploys, s.Updates)
	}
	if code, text := postStack(t, c, base+"/local/stacks/plan", change{"stack": "openwork"}, &p); code != 200 || p.Deploys != "" {
		t.Errorf("review without ci: %d %s %q", code, text, p.Deploys)
	}
}

// On a container service nothing runs the updater in a cluster, and diff
// refuses a stack that asks for it. So "Keep it up to date" there writes
// who runs the updates, updates.runner: external, with the switch, the
// file loads and diff takes it, and the page never writes the runner back
// to the cluster.
func TestKeepItUpToDateOnAContainerServiceWritesWhoRunsIt(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ECS))
	setup := strings.Replace(stackSetup, "    profile: production\n", "    profile: production\n    runsOn: ecs\n"+updatesFeed, 1)
	c, base, file := stackConsole(t, setup, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	up := st.Stacks[0].Updates
	if up == nil || up.Auto || up.Off != "" || up.Service != "Amazon ECS on AWS Fargate" ||
		!strings.HasPrefix(up.ClusterOff, "updates.auto runs its updater in a cluster (updates.runner: cluster, the default), and a stack on Amazon ECS on AWS Fargate is not on a cluster") ||
		!strings.HasSuffix(up.ClusterOff, "Set updates.runner: external and run differently update --due on a schedule of yours, or runsOn: cluster to run the stack on a cluster.") {
		t.Fatalf("updates before = %+v", up)
	}

	var out struct {
		Written string
		State   consoleStacksState
	}
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st,
		change{"path": []string{"version"}, "value": "^0.18.46"},
		change{"path": []string{"updates", "auto"}, "value": true}), &out); code != 200 {
		t.Fatalf("turn on: %d %s", code, text)
	}
	st = out.State
	if got := read(t, file); !strings.Contains(got, "auto: true") || !strings.Contains(got, "runner: external") {
		t.Fatalf("after turning on:\n%s", got)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatalf("the file the page wrote does not load: %v", err)
	}
	if why := updaterNeedsACluster(m.Stacks["openwork"], platform.ECS); why != "" {
		t.Errorf("diff would refuse what the page wrote: %s", why)
	}
	// The reason the cluster is not offered is said without its advice,
	// which the page has just followed.
	if up := st.Stacks[0].Updates; !up.Auto || up.Runner != "external" || up.Service == "" ||
		!strings.HasSuffix(up.ClusterOff, "is not on a cluster. The updater as Amazon ECS on AWS Fargate's scheduled job is not built yet.") {
		t.Errorf("updates after turning on = %+v", up)
	}

	// The runner is never written back to the cluster there.
	before := read(t, file)
	code, text, _ := setStack(t, c, base, "openwork", st, []string{"updates", "runner"}, "cluster")
	if code != 400 || !strings.Contains(text, "updates.auto runs its updater in a cluster") || read(t, file) != before {
		t.Errorf("the updater in a cluster on ECS: %d %s", code, text)
	}

	// On a cluster the switch writes what it always did: no runner.
	c, base, file = stackConsole(t, strings.Replace(stackSetup, "    profile: production\n", "    profile: production\n"+updatesFeed, 1), &sampleStackEngine{})
	st, _ = getStacks(t, c, base)
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st,
		change{"path": []string{"version"}, "value": "^0.18.46"},
		change{"path": []string{"updates", "auto"}, "value": true}), &out); code != 200 {
		t.Fatalf("turn on on a cluster: %d %s", code, text)
	}
	if got := read(t, file); !strings.Contains(got, "auto: true") || strings.Contains(got, "runner:") {
		t.Errorf("on a cluster:\n%s", got)
	}
}
