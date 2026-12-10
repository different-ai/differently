package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/platform"
)

// fakeStateBucket answers the commands that read and write objects in a
// target's state bucket on each cloud (aws s3 cp, gcloud storage cat and
// cp, az storage blob download and upload), in memory, and hands every
// other command to the fake it wraps.
type fakeStateBucket struct{ objects map[string]string }

func withFakeStateBucket(t *testing.T) *fakeStateBucket {
	t.Helper()
	b := &fakeStateBucket{objects: map[string]string{}}
	prev := toolRun
	t.Cleanup(func() { toolRun = prev })
	flag := func(args []string, name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	get := func(at, missing string) (string, error) {
		v, ok := b.objects[at]
		if !ok {
			return "", errors.New(missing)
		}
		return v, nil
	}
	put := func(at, file string) (string, error) {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		b.objects[at] = string(data)
		return "", nil
	}
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		switch {
		case name == "aws" && len(args) >= 4 && args[0] == "s3" && args[1] == "cp" && strings.HasPrefix(args[2], "s3://") && args[3] == "-":
			return get(args[2], "fatal error: An error occurred (404) when calling the HeadObject operation: Not Found")
		case name == "aws" && len(args) >= 4 && args[0] == "s3" && args[1] == "cp" && strings.HasPrefix(args[3], "s3://"):
			return put(args[3], args[2])
		case name == "gcloud" && len(args) >= 3 && args[0] == "storage" && args[1] == "cat":
			return get(args[2], "ERROR: (gcloud.storage.cat) The following URLs matched no objects or files: "+args[2])
		case name == "gcloud" && len(args) >= 4 && args[0] == "storage" && args[1] == "cp" && strings.HasPrefix(args[3], "gs://"):
			return put(args[3], args[2])
		case name == "az" && len(args) >= 3 && args[0] == "storage" && args[1] == "blob" && (args[2] == "download" || args[2] == "upload"):
			at := "azure://" + flag(args, "--account-name") + "/" + flag(args, "--container-name") + "/" + flag(args, "--name")
			if args[2] == "upload" {
				return put(at, flag(args, "--file"))
			}
			v, err := get(at, "ERROR: The specified blob does not exist. ErrorCode:BlobNotFound")
			if err != nil {
				return "", err
			}
			return "", os.WriteFile(flag(args, "--file"), []byte(v), 0o600)
		}
		return prev(ctx, name, args...)
	}
	return b
}

const ecsUpdateRecord = "s3://differently-acme-prod-123456789012-state/stacks/notes/updates.json"

// record is the stack's update record, wherever its target keeps it.
func (b *fakeStateBucket) record(t *testing.T) updateStore {
	t.Helper()
	var found []string
	for at := range b.objects {
		if strings.HasSuffix(at, "/stacks/notes/updates.json") {
			found = append(found, at)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one update record in the state bucket, found %v: %v", found, b.objects)
	}
	var st updateStore
	if err := json.Unmarshal([]byte(b.objects[found[0]]), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// statelessNotes edits the notes chart into one with no database: no need,
// no key that reads one, no migration Job and no bundled MySQL. migration
// takes the place of the description's update.migration: "" for none,
// which is what a chart with no database states.
func statelessNotes(migration string) func(name string, b []byte) []byte {
	return func(name string, b []byte) []byte {
		switch filepath.ToSlash(name) {
		case "templates/migrate.yaml", "templates/mysql.yaml":
			return nil
		case "templates/_helpers.tpl":
			return bytes.Replace(b, []byte(`list "DATABASE_URL" "SESSION_SECRET"`), []byte(`list "SESSION_SECRET"`), 1)
		case "templates/secret.yaml":
			return regexp.MustCompile(`(?m)^  DATABASE_URL: .*\n`).ReplaceAll(b, nil)
		case "stack.yaml":
			s := strings.Replace(string(b), "    DATABASE_URL: {need: database}\n", "", 1)
			s = regexp.MustCompile(`(?s)\nneeds:\n  database:\n.*?bundled: \{value: mysql\.enabled\}\n`).ReplaceAllString(s, "\n")
			s = regexp.MustCompile(`(?s)  migration:\n.*?reversible: false\n`).ReplaceAllString(s, migration)
			return []byte(s)
		}
		return b
	}
}

// statelessNotesChart edits the notes chart in dir, a copy, as
// statelessNotes does, and returns dir.
func statelessNotesChart(t *testing.T, dir, migration string) string {
	t.Helper()
	edit := statelessNotes(migration)
	for _, name := range []string{"stack.yaml", "templates/migrate.yaml", "templates/mysql.yaml", "templates/_helpers.tpl", "templates/secret.yaml"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, edit(name, b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// containerServiceTarget is a container service under test, on a target of
// its cloud, with where the stack's update record is kept.
type containerServiceTarget struct {
	on              platform.Name
	target, address string
}

var containerServiceTargets = []containerServiceTarget{
	{platform.ECS, `{cloud: aws, account: "123456789012", location: eu-west-1}`, ecsUpdateRecord},
	{platform.CloudRun, `{cloud: gcp, account: acme-prod, location: europe-west1}`, "gs://differently-acme-prod-acme-prod-state/stacks/notes/updates.json"},
	{platform.ContainerApps, `{cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}`, "azure://dfye7631a7c546257a810618/tfstate/stacks/notes/updates.json"},
}

// rangedOn is notes with a version range on c's target: chosen by rule 4
// on ECS, named by runsOn elsewhere.
func rangedOn(c containerServiceTarget, version, rest string) string {
	runsOn := ""
	if c.on != platform.ECS {
		runsOn = "    runsOn: " + string(c.on) + "\n"
	}
	return "version: 2\ninstallation: acme\ntargets:\n  prod: " + c.target + "\n" +
		"stacks:\n  notes:\n    target: prod\n" + runsOn + "    release: " + testRef + "\n    version: \"" + version + "\"\n" + evaluation + rest
}

// ecsRangedStack is notes on ECS with a version range.
func ecsRangedStack(version, rest string) string {
	return "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: eu-west-1}\n" +
		"stacks:\n  notes:\n    target: prod\n    release: " + testRef + "\n    version: \"" + version + "\"\n" + evaluation + rest
}

// A stack on each container service is updated within its range by a
// person or by an external runner, with the checks an update on a cluster
// has: the signed feed and the chart's digest in it, the range and the
// window, and a person's word for downtime. The record is kept beside the
// stack's state in the target's bucket, and nothing asks a cluster. On ECS
// no runsOn is written: rule 4 chooses the container service for a ranged
// stack, its chart read at the newest version the range allows.
func TestUpdateAStackOnAContainerService(t *testing.T) {
	needHelm(t)
	for _, c := range containerServiceTargets {
		t.Run(string(c.on), func(t *testing.T) {
			t.Setenv("DIFFERENTLY_HOME", t.TempDir())
			f := newFakeCluster(t, "differently-prod")
			f.cloud = awsCloud(false)
			svc := newFakePlatform(c.on)
			withPlatform(t, svc)
			p := newPublisher(t, f, testRef)
			p.release("1.4.2", nil)
			bucket := withFakeStateBucket(t)
			file := setup(t, rangedOn(c, "^1.4.0", p.updatesBlock("      auto: true\n      runner: external\n      window: {days: [sun], start: \"03:00\", hours: 2}\n")))

			out := mustCLI(t, "diff", "-f", file)
			if c.on == platform.ECS && !strings.Contains(out, "runs on: ecs (rule 4: no earlier rule puts target prod's stacks on a cluster, so they run on AWS's container service)") {
				t.Fatalf("a ranged stack on a target without a cluster:\n%s", out)
			}
			out = mustCLI(t, "apply", "-f", file)
			if st := svc.stacks["notes"]; st == nil || st.version != "1.4.2" || !strings.Contains(out, "^1.4.0 resolves to 1.4.2, the newest it allows, from the signed feed") {
				t.Fatalf("first apply installs the newest in range on %s:\n%s", c.on, out)
			}
			if _, ok := bucket.objects[c.address]; !ok {
				t.Fatalf("no record at %s: %v", c.address, bucket.objects)
			}
			if st := bucket.record(t); st.Last == nil || st.Last.Result != "applied" || len(st.Asks) == 0 {
				t.Fatalf("apply records what it deployed beside the stack's state: %+v", st)
			}

			p.release("1.5.0", nil)
			p.release("2.0.0", nil)
			if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
				t.Fatalf("a new release is not a change to the file:\n%s", out)
			}
			if out := mustCLI(t, "update", "-f", file, "--check"); !strings.Contains(out, "would update 1.4.2 → 1.5.0") || !strings.Contains(out, "2.0.0: outside the range ^1.4.0") || svc.stacks["notes"].version != "1.4.2" {
				t.Fatalf("check:\n%s", out)
			}
			// Saturday 02:30 is outside a Sunday window.
			if out := mustCLI(t, "update", "-f", file, "--due"); svc.stacks["notes"].version != "1.4.2" || !strings.Contains(out, "outside its window") {
				t.Fatalf("outside the window:\n%s", out)
			}
			p.clock = time.Date(2026, 12, 6, 3, 15, 0, 0, time.UTC)
			out = mustCLI(t, "update", "-f", file, "--due")
			if svc.stacks["notes"].version != "1.5.0" || !strings.Contains(out, "updated 1.4.2 → 1.5.0, and it stayed healthy") {
				t.Fatalf("update --due to %q:\n%s", svc.stacks["notes"].version, out)
			}
			st := bucket.record(t)
			if st.Last == nil || st.Last.Result != "updated" || st.Last.By != "an external runner, with differently update --due" || st.Checked == nil || st.Sequence != 3 {
				t.Fatalf("record after the update: %+v", st)
			}
			if got := strings.Join(svc.steps, "; "); got != "resources notes 1.4.2; migration notes 1.4.2; services notes 1.4.2; resources notes 1.5.0; migration notes 1.5.0; services notes 1.5.0" {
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
			if out := mustCLI(t, "update", "-f", file); svc.stacks["notes"].version != "1.5.0" || !strings.Contains(out, "it is not the chart its author signed") {
				t.Fatalf("a tampered chart is refused, at %q:\n%s", svc.stacks["notes"].version, out)
			}

			// A version whose rollout cannot keep the old one serving waits for
			// a person, who takes it with --accept-downtime.
			p.release("1.5.2", nil)
			svc.rollout = "the fake platform replaces every task at once"
			if out := mustCLI(t, "update", "-f", file, "--due"); svc.stacks["notes"].version != "1.5.0" || !strings.Contains(out, "1.5.2 is ready and needs your OK because its rollout stops the application") ||
				!strings.Contains(out, "downtime: the fake platform replaces every task at once") || !strings.Contains(out, "Take it now: differently update --accept-downtime notes") {
				t.Fatalf("downtime waits for a person:\n%s", out)
			}
			if out := mustCLI(t, "update", "-f", file, "--accept-downtime"); svc.stacks["notes"].version != "1.5.2" {
				t.Fatalf("a person takes the downtime:\n%s", out)
			}
			svc.rollout = ""

			// A version that does not stay healthy is rolled back where the chart
			// says its migration can be undone, or left, and held.
			p.release("1.5.3", nil)
			wentDown := false
			oldSleep := watchSleep
			t.Cleanup(func() { watchSleep = oldSleep })
			watchSleep = func(ctx context.Context, d time.Duration) error {
				if s := svc.stacks["notes"]; s != nil && s.version == "1.5.3" && !wentDown {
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
				t.Errorf("a stack on %s changed a cluster: %v", c.on, f.applied)
			}
			for _, command := range f.ran {
				if strings.HasPrefix(command, "kubectl") && !strings.HasPrefix(command, "kubectl config get-contexts") {
					t.Errorf("a stack on %s ran %s", c.on, command)
				}
			}
		})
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
		"updates.auto runs its updater in a cluster (updates.runner: cluster, the default), and a stack on Amazon ECS on AWS Fargate is not on a cluster",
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

// On each container service an update that does not stay healthy is
// rolled back when the chart has no migration (it has no database), the
// same rule as on a cluster (reversible), and left in place when its
// migration cannot be undone; either way the version is held, in the
// record each target keeps in its own state bucket.
func TestAnUnhealthyUpdateOnEachContainerService(t *testing.T) {
	needHelm(t)
	for _, c := range containerServiceTargets {
		t.Run(string(c.on), func(t *testing.T) {
			t.Setenv("DIFFERENTLY_HOME", t.TempDir())
			f := newFakeCluster(t, "differently-prod")
			f.cloud = awsCloud(false)
			fake := newFakePlatform(c.on)
			withPlatform(t, fake)
			p := newPublisher(t, f, testRef)
			release := func(version, migration string) {
				t.Helper()
				archive, err := packageChart("../../examples/stacks/notes", version, statelessNotes(migration))
				if err != nil {
					t.Fatal(err)
				}
				p.release(version, archive)
			}
			release("1.4.2", "")
			bucket := withFakeStateBucket(t)
			file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: "+c.target+"\n"+
				"stacks:\n  notes:\n    target: prod\n    runsOn: "+string(c.on)+"\n    release: "+testRef+"\n    version: \"^1.4.0\"\n"+evaluation+
				p.updatesBlock("      runner: external\n      watch: 1m\n"))
			mustCLI(t, "apply", "-f", file)
			if st := fake.stacks["notes"]; st == nil || st.version != "1.4.2" {
				t.Fatalf("apply did not install 1.4.2 on %s", c.on)
			}
			if _, ok := bucket.objects[c.address]; !ok {
				t.Fatalf("no record at %s: %v", c.address, bucket.objects)
			}

			// The services stop being ready once a bad version runs.
			bad := map[string]bool{}
			oldSleep := watchSleep
			t.Cleanup(func() { watchSleep = oldSleep })
			watchSleep = func(ctx context.Context, d time.Duration) error {
				if s := fake.stacks["notes"]; s != nil && bad[s.version] {
					for _, svc := range s.services {
						s.down[svc] = true
					}
				}
				return oldSleep(ctx, d)
			}
			healthy := func() {
				for svc := range fake.stacks["notes"].down {
					delete(fake.stacks["notes"].down, svc)
				}
			}

			// No migration: going back is safe, so it goes back.
			release("1.5.0", "")
			bad["1.5.0"] = true
			out, _, err := runCLI(t, "", "update", "-f", file)
			st := bucket.record(t)
			if err == nil || fake.stacks["notes"].version != "1.4.2" || st.Last == nil || st.Last.Result != "rolled-back" || !slices.Contains(st.Held, "1.5.0") {
				t.Fatalf("a chart with no migration that does not stay healthy is rolled back and held: at %s, %v, record %+v\n%s", fake.stacks["notes"].version, err, st, out)
			}
			healthy()

			// A migration that cannot be undone: the new version stays.
			release("1.5.1", "  migration: {rolling: true, reversible: false}\n")
			bad["1.5.1"] = true
			out, _, err = runCLI(t, "", "update", "-f", file)
			st = bucket.record(t)
			if err == nil || fake.stacks["notes"].version != "1.5.1" || st.Last == nil || st.Last.Result != "failed" || !slices.Contains(st.Held, "1.5.1") ||
				!strings.Contains(err.Error()+out, "cannot be undone") {
				t.Fatalf("a chart whose migration cannot be undone stays and is held: at %s, %v, record %+v\n%s", fake.stacks["notes"].version, err, st, out)
			}
		})
	}
}
