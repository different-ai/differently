package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/platform"
)

// fakeStateBucket answers aws s3 cp for objects in a target's state bucket,
// in memory, and hands every other command to the fake it wraps.
type fakeStateBucket struct{ objects map[string]string }

func withFakeStateBucket(t *testing.T) *fakeStateBucket {
	t.Helper()
	b := &fakeStateBucket{objects: map[string]string{}}
	prev := toolRun
	t.Cleanup(func() { toolRun = prev })
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name != "aws" || len(args) < 4 || args[0] != "s3" || args[1] != "cp" {
			return prev(ctx, name, args...)
		}
		src, dst := args[2], args[3]
		switch {
		case strings.HasPrefix(src, "s3://") && dst == "-":
			v, ok := b.objects[src]
			if !ok {
				return "", errors.New("fatal error: An error occurred (404) when calling the HeadObject operation: Not Found")
			}
			return v, nil
		case strings.HasPrefix(dst, "s3://"):
			data, err := os.ReadFile(src)
			if err != nil {
				return "", err
			}
			b.objects[dst] = string(data)
			return "", nil
		}
		return "", errors.New("fake: no answer for aws " + strings.Join(args, " "))
	}
	return b
}

const ecsUpdateRecord = "s3://differently-acme-prod-123456789012-state/stacks/notes/updates.json"

func (b *fakeStateBucket) record(t *testing.T) updateStore {
	t.Helper()
	raw, ok := b.objects[ecsUpdateRecord]
	if !ok {
		t.Fatalf("no update record in the state bucket: %v", b.objects)
	}
	var st updateStore
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// ecsRangedStack is notes on ECS with a version range.
func ecsRangedStack(version, rest string) string {
	return "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: eu-west-1}\n" +
		"stacks:\n  notes:\n    target: prod\n    release: " + testRef + "\n    version: \"" + version + "\"\n" + evaluation + rest
}

// A stack on a container service is updated within its range by a person
// or by an external runner, with the checks an update on a cluster has: the
// signed feed and the chart's digest in it, the range and the window, and
// a person's word for downtime. The record is kept beside the stack's
// state in the target's bucket, and nothing asks a cluster. Rule 4 chooses
// the container service for a ranged stack: its chart is read at the
// newest version the range allows.
func TestUpdateAStackOnAContainerService(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "differently-prod")
	f.cloud = awsCloud(false)
	ecs := newFakePlatform(platform.ECS)
	withPlatform(t, ecs)
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	bucket := withFakeStateBucket(t)
	file := setup(t, ecsRangedStack("^1.4.0", p.updatesBlock("      auto: true\n      runner: external\n      window: {days: [sun], start: \"03:00\", hours: 2}\n")))

	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "runs on: ecs (rule 4: target prod has no cluster that rule 1, 2 or 3 needs, so AWS's container service)") {
		t.Fatalf("a ranged stack on a target without a cluster:\n%s", out)
	}
	out = mustCLI(t, "apply", "-f", file)
	if st := ecs.stacks["notes"]; st == nil || st.version != "1.4.2" || !strings.Contains(out, "^1.4.0 resolves to 1.4.2, the newest it allows, from the signed feed") {
		t.Fatalf("first apply installs the newest in range on ECS:\n%s", out)
	}
	if st := bucket.record(t); st.Last == nil || st.Last.Result != "applied" || len(st.Asks) == 0 {
		t.Fatalf("apply records what it deployed beside the stack's state: %+v", st)
	}

	p.release("1.5.0", nil)
	p.release("2.0.0", nil)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Fatalf("a new release is not a change to the file:\n%s", out)
	}
	if out := mustCLI(t, "update", "-f", file, "--check"); !strings.Contains(out, "would update 1.4.2 → 1.5.0") || !strings.Contains(out, "2.0.0: outside the range ^1.4.0") || ecs.stacks["notes"].version != "1.4.2" {
		t.Fatalf("check:\n%s", out)
	}
	// Saturday 02:30 is outside a Sunday window.
	if out := mustCLI(t, "update", "-f", file, "--due"); ecs.stacks["notes"].version != "1.4.2" || !strings.Contains(out, "outside its window") {
		t.Fatalf("outside the window:\n%s", out)
	}
	p.clock = time.Date(2026, 12, 6, 3, 15, 0, 0, time.UTC)
	out = mustCLI(t, "update", "-f", file, "--due")
	if ecs.stacks["notes"].version != "1.5.0" || !strings.Contains(out, "updated 1.4.2 → 1.5.0, and it stayed healthy") {
		t.Fatalf("update --due to %q:\n%s", ecs.stacks["notes"].version, out)
	}
	st := bucket.record(t)
	if st.Last == nil || st.Last.Result != "updated" || st.Last.By != "an external runner, with differently update --due" || st.Checked == nil || st.Sequence != 3 {
		t.Fatalf("record after the update: %+v", st)
	}
	if got := strings.Join(ecs.steps, "; "); got != "resources notes 1.4.2; migration notes 1.4.2; services notes 1.4.2; resources notes 1.5.0; migration notes 1.5.0; services notes 1.5.0" {
		t.Errorf("rollout steps: %s", got)
	}

	// A chart that is not the one signed is never deployed.
	other, _ := packageChart("../../examples/stacks/notes", "1.5.1", func(name string, b []byte) []byte {
		if name == "values.yaml" {
			return append(b, []byte("\n# changed after signing\n")...)
		}
		return b
	})
	p.release("1.5.1", nil)
	f.archives["1.5.1"] = other
	if out := mustCLI(t, "update", "-f", file); ecs.stacks["notes"].version != "1.5.0" || !strings.Contains(out, "it is not the chart its author signed") {
		t.Fatalf("a tampered chart is refused, at %q:\n%s", ecs.stacks["notes"].version, out)
	}

	// A version whose rollout cannot keep the old one serving waits for
	// a person, who takes it with --accept-downtime.
	p.release("1.5.2", nil)
	ecs.rollout = "the fake platform replaces every task at once"
	if out := mustCLI(t, "update", "-f", file, "--due"); ecs.stacks["notes"].version != "1.5.0" || !strings.Contains(out, "needs downtime") || !strings.Contains(out, "a person decides") {
		t.Fatalf("downtime waits for a person:\n%s", out)
	}
	if out := mustCLI(t, "update", "-f", file, "--accept-downtime"); ecs.stacks["notes"].version != "1.5.2" {
		t.Fatalf("a person takes the downtime:\n%s", out)
	}
	ecs.rollout = ""

	// A version that does not stay healthy is rolled back where the chart
	// says its migration can be undone, or left, and held.
	p.release("1.5.3", nil)
	wentDown := false
	oldSleep := watchSleep
	t.Cleanup(func() { watchSleep = oldSleep })
	watchSleep = func(ctx context.Context, d time.Duration) error {
		if s := ecs.stacks["notes"]; s != nil && s.version == "1.5.3" && !wentDown {
			for _, svc := range s.services {
				s.down[svc] = true
			}
			wentDown = true
		}
		return oldSleep(ctx, d)
	}
	_, _, err := runCLI(t, "", "update", "-f", file, "--due")
	st = bucket.record(t)
	if err == nil || !wentDown || st.Last == nil || st.Last.To != "1.5.3" || st.Last.Result == "updated" || !slices.Contains(st.Held, "1.5.3") {
		t.Fatalf("an update that does not stay healthy: %v, record %+v", err, st)
	}

	// Nothing asked the cluster: no kubectl object, no Helm release.
	if f.upgrades != 0 || len(f.applied) != 0 {
		t.Errorf("a stack on ECS changed a cluster: %v", f.applied)
	}
	for _, command := range f.ran {
		if strings.HasPrefix(command, "kubectl") && !strings.HasPrefix(command, "kubectl config get-contexts") {
			t.Errorf("a stack on ECS ran %s", command)
		}
	}
}

// What a stack's updates ask of a target without a cluster: a range and an
// external runner run on the container service; the updater in a cluster
// is refused there with the two ways on, and never given a cluster the
// person did not ask for; egress alone keeps a stack on a cluster.
func TestUpdatesOnATargetWithoutACluster(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "differently-prod")
	f.cloud = awsCloud(false)
	withPlatform(t, newFakePlatform(platform.ECS))
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	withFakeStateBucket(t)
	// A range with no feed in the setup file is read from the registry's
	// tags.
	oldTags := tagList
	t.Cleanup(func() { tagList = oldTags })
	tagList = func(context.Context, string, string, string) ([]string, error) { return []string{"1.4.2"}, nil }

	out := mustCLI(t, "diff", "-f", setup(t, ecsRangedStack("^1.4.0", "")))
	if !strings.Contains(out, "runs on: ecs (rule 4: ") {
		t.Errorf("a range alone:\n%s", out)
	}
	out = mustCLI(t, "diff", "-f", setup(t, ecsRangedStack("^1.4.0", p.updatesBlock("      auto: true\n      runner: external\n"))))
	if !strings.Contains(out, "runs on: ecs (rule 4: ") {
		t.Errorf("an external runner:\n%s", out)
	}
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, ecsRangedStack("^1.4.0", p.updatesBlock("      auto: true\n"))))
	for _, want := range []string{
		"! stack/notes",
		"the stack runs on Amazon ECS on AWS Fargate (rule 4: ",
		"updates.auto runs its updater in a cluster (updates.runner: cluster, the default), which a stack on Amazon ECS on AWS Fargate has none of",
		"Set updates.runner: external and run differently update --due on a schedule of yours, or runsOn: cluster to run the stack on a cluster",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the updater in a cluster, on a target without one, lacks %q:\n%s", want, out)
		}
	}
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, ecsRangedStack("^1.4.0", "    egress: {scope: namespace, allow: []}\n")))
	if !strings.Contains(out, "runs on: cluster (rule 3: this stack can only run on Kubernetes: its egress is kept by a NetworkPolicy, which only a cluster has)") {
		t.Errorf("egress:\n%s", out)
	}
}
