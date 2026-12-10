package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// awsStack is a setup file with one stack on an AWS target, which no
// kubectl context names.
func awsStack(chartDir, rest string) string {
	return "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: eu-west-1}\n" +
		"stacks:\n  notes:\n    target: prod\n    release: " + chartDir + "\n" + evaluation + rest
}

// withPlatform registers p for the test, as if it were built.
func withPlatform(t *testing.T, p stackPlatform) {
	t.Helper()
	old, had := stackPlatforms[p.Name()]
	stackPlatforms[p.Name()] = p
	t.Cleanup(func() {
		if had {
			stackPlatforms[p.Name()] = old
		} else {
			delete(stackPlatforms, p.Name())
		}
	})
}

// withoutPlatform takes a built platform out for one test, to show what a
// platform that is not built does.
func withoutPlatform(t *testing.T, n platform.Name) {
	t.Helper()
	old, had := stackPlatforms[n]
	delete(stackPlatforms, n)
	t.Cleanup(func() {
		if had {
			stackPlatforms[n] = old
		}
	})
}

func TestDiffSaysWhereAStackRunsAndWhy(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "lab", "differently-prod")
	out := mustCLI(t, "diff", "-f", setup(t, stackFile(notesChart(t), evaluation)))
	if !strings.Contains(out, "+ stack/notes\n    runs on: cluster (rule 1: the stack names the kubectl context lab)\n") {
		t.Errorf("diff does not say where the stack runs first:\n%s", out)
	}

	// A target on AWS in a build without ECS: rule 4 would choose it, so
	// the stack stays on the target's cluster and diff says why.
	withoutPlatform(t, platform.ECS)
	out = mustCLI(t, "diff", "-f", setup(t, awsStack(notesChart(t), "")))
	if !strings.Contains(out, "runs on: cluster (rule 4 would choose ecs, Amazon ECS on AWS Fargate, which is not built yet: the target's cluster, as before)") {
		t.Errorf("diff on an AWS target:\n%s", out)
	}
	if !strings.Contains(out, "on target prod (kubectl context differently-prod)") {
		t.Errorf("the stack does not go to the target's cluster:\n%s", out)
	}

	// --json carries the same.
	out = mustCLI(t, "diff", "-f", setup(t, stackFile(notesChart(t), evaluation)), "-o", "json")
	if !strings.Contains(out, `"runsOn": {`) || !strings.Contains(out, `"rule": 1`) {
		t.Errorf("diff --json:\n%s", out)
	}
}

func TestAStackThatNamesAnUnbuiltPlatformIsRefused(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	withoutPlatform(t, platform.ECS)
	out, _, err := runCLI(t, "", "apply", "-f", setup(t, awsStack(notesChart(t), "    runsOn: ecs\n")))
	if err == nil {
		t.Fatalf("apply must refuse a stack on a platform that is not built:\n%s", out)
	}
	for _, want := range []string{"! stack/notes", "runsOn: ecs, Amazon ECS on AWS Fargate, is not built yet", platform.Design} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal lacks %q:\n%s", want, out)
		}
	}
	if f.upgrades != 0 || len(f.applied) != 0 {
		t.Errorf("a refused stack reached the cluster: %v", f.applied)
	}

	// runsOn: cluster is today's path, said as the stack's own choice.
	out = mustCLI(t, "diff", "-f", setup(t, awsStack(notesChart(t), "    runsOn: cluster\n")))
	if !strings.Contains(out, "runs on: cluster (runsOn)") {
		t.Errorf("diff with runsOn: cluster:\n%s", out)
	}
}

// awsCloud answers the AWS CLI for the account awsStack names: signed in,
// and an EKS cluster named differently in eu-west-1 when cluster is true,
// none otherwise. The node groups are read only to describe the cluster.
func awsCloud(cluster bool) func(string) (string, error) {
	return func(command string) (string, error) {
		switch {
		case strings.HasPrefix(command, "aws sts get-caller-identity"):
			return `{"Account":"123456789012","Arn":"arn:aws:iam::123456789012:user/operator"}`, nil
		case strings.HasPrefix(command, "aws eks describe-cluster ") && cluster:
			return `{"cluster":{"name":"differently","status":"ACTIVE","arn":"arn:aws:eks:eu-west-1:123456789012:cluster/differently"}}`, nil
		case strings.HasPrefix(command, "aws eks describe-cluster "):
			return "", errors.New("An error occurred (ResourceNotFoundException) when calling the DescribeCluster operation: No cluster found for name: differently.")
		case strings.HasPrefix(command, "aws eks list-nodegroups "):
			return `{"nodegroups":[]}`, nil
		}
		return "", errors.New("the fake cloud does not answer " + command)
	}
}

func TestABuiltContainerServiceIsChosenByRule4(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	f.cloud = awsCloud(false)
	ecs := newFakePlatform(platform.ECS)
	withPlatform(t, ecs)
	file := setup(t, awsStack(notesChart(t), ""))
	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"runs on: ecs (rule 4: no earlier rule puts target prod's stacks on a cluster, so they run on AWS's container service)",
		"install notes 1.4.2 on target prod (Amazon ECS on AWS Fargate)",
		"service/notes-web: started",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	// A trial on ECS takes a managed database at its smallest tier: there
	// is no cluster to run the chart's bundled one beside the application.
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	w, _, err := readStack(t.Context(), m, file, "notes", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range w.dep.Needs {
		if n.Name == "database" && n.How != chart.Managed {
			t.Errorf("a trial on ECS planned its database as %s", n.How)
		}
	}
	mustCLI(t, "apply", "-f", file)
	if got := strings.Join(ecs.steps, "; "); got != "resources notes 1.4.2; migration notes 1.4.2; services notes 1.4.2" {
		t.Errorf("rollout steps: %s", got)
	}
	// It reads whether the stack runs on the cluster (a move would be
	// downtime) and whether the target has a cluster, and changes nothing
	// there.
	for _, command := range f.ran {
		switch {
		case strings.HasPrefix(command, "kubectl config get-contexts"), strings.HasPrefix(command, "helm list "):
		case strings.HasPrefix(command, "aws sts get-caller-identity"), strings.HasPrefix(command, "aws eks describe-cluster"):
		default:
			t.Errorf("a stack on ECS ran %s", command)
		}
	}
	if f.upgrades != 0 || len(f.applied) != 0 {
		t.Errorf("a stack on ECS changed the cluster: %v", f.applied)
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply still shows the stack:\n%s", out)
	}

	// A target that has a cluster keeps its stacks on it (rule 3), and
	// runsOn moves one off.
	f.cloud = awsCloud(true)
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, awsStack(notesChart(t), "")))
	if !strings.Contains(out, "runs on: cluster (rule 3: target prod has EKS cluster differently in eu-west-1, so its stacks stay on it; runsOn: ecs moves this one)") {
		t.Errorf("a target with a cluster:\n%s", out)
	}
	// notes is on ECS already, from the apply above, so it stays there.
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, awsStack(notesChart(t), "    runsOn: ecs\n")))
	if strings.Contains(out, "stack/notes") {
		t.Errorf("runsOn: ecs on a target with a cluster moved the stack:\n%s", out)
	}

	// One the cloud cannot answer for counts as a cluster.
	f.cloud = func(string) (string, error) { return "", errors.New("Unable to locate credentials.") }
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, awsStack(notesChart(t), "")))
	if !strings.Contains(out, "runs on: cluster (rule 3: target prod may have a cluster, which Differently could not read") {
		t.Errorf("a target the cloud cannot read:\n%s", out)
	}
	f.cloud = awsCloud(false)

	// Another stack on the target that says runsOn: cluster keeps this one
	// on the cluster too (rule 3).
	body := awsStack(notesChart(t), "") + "  other:\n    target: prod\n    runsOn: cluster\n    release: " + notesChart(t) + "\n" + evaluation
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, body))
	if !strings.Contains(out, "runs on: cluster (rule 3: stack other on target prod says runsOn: cluster)") {
		t.Errorf("rule 3:\n%s", out)
	}

	// Egress kept by a NetworkPolicy holds the stack on the cluster, and
	// a stack that names ECS with it is refused, not deployed without it.
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, awsStack(notesChart(t), "    egress: {scope: namespace, allow: []}\n")))
	if !strings.Contains(out, "runs on: cluster (rule 3: this stack can only run on Kubernetes: its egress is kept by a NetworkPolicy, which only a cluster has)") {
		t.Errorf("egress chooses the cluster:\n%s", out)
	}
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, awsStack(notesChart(t), "    runsOn: ecs\n    egress: {scope: namespace, allow: []}\n")))
	if !strings.Contains(out, "the stack runs on Amazon ECS on AWS Fargate (runsOn), and its egress is kept by a NetworkPolicy, which only a cluster has: on Amazon ECS on AWS Fargate that is not built yet") {
		t.Errorf("egress on ECS:\n%s", out)
	}
}

func TestAFailedMigrationStopsTheRollout(t *testing.T) {
	ctx := context.Background()
	f := newFakePlatform(platform.CloudRun)
	at := stackPlace{Platform: platform.CloudRun, Stack: "app"}
	w := &stackWork{name: "app", chartVersion: "1.0.0", at: at}
	if err := f.Apply(ctx, w); err != nil {
		t.Fatal(err)
	}
	f.fail["migration"] = errors.New("the migration exited 1")
	w2 := &stackWork{name: "app", chartVersion: "2.0.0", at: at}
	err := f.Apply(ctx, w2)
	if err == nil || !strings.Contains(err.Error(), "the migration exited 1") {
		t.Fatalf("Apply = %v", err)
	}
	want := "resources app 1.0.0; migration app 1.0.0; services app 1.0.0; resources app 2.0.0; migration app 2.0.0"
	if got := strings.Join(f.steps, "; "); got != want {
		t.Errorf("steps %s, want %s", got, want)
	}
	rel, err := f.Installed(ctx, at, "")
	if err != nil || rel == nil || rel.version != "1.0.0" {
		t.Fatalf("after a failed migration the old version serves: %+v %v", rel, err)
	}

	// Update, a service goes down, the watch fails, and a rollback brings
	// the old version back.
	if err := f.Apply(ctx, w2); err != nil {
		t.Fatal(err)
	}
	f.stacks["app"].services = []string{"service/web"}
	f.stacks["app"].down["service/web"] = true
	oldSleep := watchSleep
	t.Cleanup(func() { watchSleep = oldSleep })
	watchSleep = func(context.Context, time.Duration) error { return nil }
	if err := watchStack(ctx, f, at, 0); err == nil || err.Error() != "service/web (0 of 1 ready) stopped being ready" {
		t.Fatalf("watch = %v", err)
	}
	if err := f.Rollback(ctx, at); err != nil {
		t.Fatal(err)
	}
	if rel, _ := f.Installed(ctx, at, ""); rel.version != "1.0.0" {
		t.Errorf("rolled back to %s", rel.version)
	}
	if err := f.Remove(ctx, at); err != nil {
		t.Fatal(err)
	}
	if rel, _ := f.Installed(ctx, at, ""); rel != nil {
		t.Errorf("removed, and still installed: %+v", rel)
	}
}

func TestTheClusterPlatformRunsHelm(t *testing.T) {
	var ran []string
	old, oldRead := runInstallCommand, toolRun
	t.Cleanup(func() { runInstallCommand, toolRun = old, oldRead })
	runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	// The release has two claims: one bound to a volume, one never bound.
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		switch line := name + " " + strings.Join(args, " "); {
		case line == "helm get manifest notes --kube-context lab --namespace apps":
			return "---\nkind: Deployment\nmetadata: {name: notes-web}\n---\nkind: PersistentVolumeClaim\nmetadata: {name: notes-data}\n" +
				"---\nkind: PersistentVolumeClaim\nmetadata: {name: notes-cache}\n", nil
		case line == "kubectl --context lab --namespace apps get persistentvolumeclaim/notes-data --ignore-not-found -o jsonpath={.spec.volumeName}":
			return "pvc-1f0c\n", nil
		case line == "kubectl --context lab --namespace apps get persistentvolumeclaim/notes-cache --ignore-not-found -o jsonpath={.spec.volumeName}":
			return "", nil
		default:
			return "", fmt.Errorf("unexpected %s", line)
		}
	}
	at := stackPlace{Platform: platform.Cluster, Stack: "notes", Namespace: "apps", Kube: "lab"}
	var p stackPlatform = clusterPlatform{}
	if err := p.Remove(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	if err := p.Rollback(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	// Remove keeps the data, as on every platform: helm uninstall deletes
	// the chart's claims, so the bound volume is told to stay first.
	want := []string{
		`kubectl --context lab patch persistentvolume pvc-1f0c --type merge --patch {"spec":{"persistentVolumeReclaimPolicy":"Retain"}}`,
		"helm uninstall notes --kube-context lab --namespace apps --wait --timeout 10m",
		"helm rollback notes --kube-context lab --namespace apps --wait --timeout 10m",
	}
	if strings.Join(ran, "\n") != strings.Join(want, "\n") {
		t.Errorf("ran:\n%s\nwant:\n%s", strings.Join(ran, "\n"), strings.Join(want, "\n"))
	}

	// A volume that cannot be told to stay stops the removal before helm.
	ran = nil
	runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		ran = append(ran, name+" "+args[0])
		if name == "kubectl" {
			return []byte("Error from server (Forbidden): persistentvolumes \"pvc-1f0c\" is forbidden"), errors.New("exit status 1")
		}
		return nil, nil
	}
	if err := p.Remove(t.Context(), at); err == nil || !strings.Contains(err.Error(), "nothing was removed") || strings.Join(ran, " ") != "kubectl --context" {
		t.Errorf("a volume that cannot be kept: %v, ran %v", err, ran)
	}
}

func TestPracticeHoldsTheContainerServicesAsFakes(t *testing.T) {
	got := practicePlatforms()
	if len(got) != 3 {
		t.Fatalf("practice platforms: %v", got)
	}
	for _, n := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
		if p, ok := got[n]; !ok || p.Name() != n {
			t.Errorf("%s: %v", n, p)
		}
		if _, fake := stackPlatforms[n].(*fakePlatform); fake {
			t.Errorf("practice made its fake %s a built platform", n)
		}
	}
	// Practice reaches no cloud: it holds a fake even for a built service.
	for n, built := range map[platform.Name]bool{platform.ECS: true, platform.CloudRun: true, platform.ContainerApps: true} {
		if platformBuilt(n) != built {
			t.Errorf("%s: built is %v, want %v", n, platformBuilt(n), built)
		}
	}
}
