package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform/ecs"
	"github.com/different-ai/differently/internal/platform/healthjob"
)

// Goldens of a render per platform, refreshed with
//
//	DIFFERENTLY_UPDATE_GOLDEN=1 go test ./cmd/differently -run TestRender
//
// Each renders the example chart from a setup file beside it, so nothing in
// the render depends on this machine.

// besideChart writes a setup file with the example chart beside it, named
// by the relative release ./notes, and returns the file.
func besideChart(t *testing.T, body func(release string) string) string {
	t.Helper()
	dir := t.TempDir()
	if err := copyDir("../../examples/stacks/notes", filepath.Join(dir, "notes")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "differently.yaml")
	if err := os.WriteFile(file, []byte(body("./notes")), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// readTree is every file under dir, by its slash path.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// helmHash is the hash of Helm's own output in render.json, which another
// Helm version may write differently: the golden leaves it out.
var helmHash = regexp.MustCompile(`("helm/manifests.yaml": )"[0-9a-f]{64}"`)

// checkRenderGolden compares a rendered folder with testdata/render/name.
func checkRenderGolden(t *testing.T, dir, name string) {
	t.Helper()
	got := readTree(t, dir)
	golden := filepath.Join("testdata", "render", name)
	norm := func(path, s string) string {
		if path == renderManifestFile {
			return helmHash.ReplaceAllString(s, `$1"(Helm's)"`)
		}
		return s
	}
	if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
		if err := os.RemoveAll(golden); err != nil {
			t.Fatal(err)
		}
		for p, s := range got {
			if p == "helm/"+helmRenderedOut {
				continue
			}
			full := filepath.Join(golden, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(norm(p, s)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	want := readTree(t, golden)
	for p, s := range got {
		if p == "helm/"+helmRenderedOut {
			continue
		}
		if w, ok := want[p]; !ok {
			t.Errorf("%s: rendered and not in %s (rerun with DIFFERENTLY_UPDATE_GOLDEN=1)", p, golden)
		} else if norm(p, s) != w {
			t.Errorf("%s differs from %s (rerun with DIFFERENTLY_UPDATE_GOLDEN=1):\n%s", p, golden, norm(p, s))
		}
	}
	for p := range want {
		if _, ok := got[p]; !ok {
			t.Errorf("%s: in %s and not rendered", p, golden)
		}
	}
}

// checkRenderHoldsNoSecret fails when a file of the render holds one of
// the values.
func checkRenderHoldsNoSecret(t *testing.T, dir string, values ...string) {
	t.Helper()
	for p, s := range readTree(t, dir) {
		for _, v := range values {
			if strings.Contains(s, v) {
				t.Errorf("%s holds the secret value %q", p, v)
			}
		}
	}
}

func TestRenderECS(t *testing.T) {
	f := ecsSetup(t)
	file := besideChart(t, func(release string) string { return ecsNotesFile(release, "") })
	dir := filepath.Join(t.TempDir(), "notes")
	out := mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	if !strings.Contains(out, "Rendered stack notes on Amazon ECS") || !strings.Contains(out, "terraform/ecs hold a stand-in") {
		t.Errorf("render says:\n%s", out)
	}
	if len(f.events) > 0 {
		t.Fatalf("render changed something: %v", f.events)
	}
	checkRenderGolden(t, dir, "ecs")
	checkRenderHoldsNoSecret(t, dir, "hunter2")

	// The same stack renders the same bytes.
	again := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", again, "-f", file)
	if a, b := readTree(t, dir), readTree(t, again); !mapsEqual(a, b) {
		t.Error("two renders of the same stack differ")
	}
	// Rendering into the same folder again changes nothing.
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	checkRenderGolden(t, dir, "ecs")
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestRenderCluster(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := besideChart(t, func(release string) string {
		return stackFile(release, "    profile: small\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")
	})
	dir := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	if len(f.applied) > 0 || f.release != nil {
		t.Fatalf("render changed the cluster: %v", f.applied)
	}
	checkRenderGolden(t, dir, "cluster")
	checkRenderHoldsNoSecret(t, dir, "hunter2")
	manifests := readTree(t, dir)["helm/"+helmRenderedOut]
	for _, want := range []string{"kind: Deployment", "name: notes-web", "kind: Ingress", "notes.acme.com"} {
		if !strings.Contains(manifests, want) {
			t.Errorf("Helm's manifests lack %q:\n%s", want, manifests)
		}
	}
}

func TestRenderCloudRun(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	file := besideChart(t, cloudRunFile)
	dir := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	if steps := g.stepsSoFar(); steps != "" {
		t.Fatalf("render changed something: %s", steps)
	}
	checkRenderGolden(t, dir, "cloud-run")
	checkRenderHoldsNoSecret(t, dir, "hunter2")

	// After apply, the render is what apply applied in full.
	mustCLI(t, "apply", "-f", file)
	after := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", after, "-f", file)
	if got := readTree(t, after)["terraform/cloud-run/main.tf"]; got != g.applied {
		t.Errorf("the render is not what apply applied:\n%s\nwant:\n%s", got, g.applied)
	}
}

// caSetup is Azure with the Container Apps platform, as the notes chart's
// own test sets it up.
func caSetup(t *testing.T) *caFake {
	t.Helper()
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	return c
}

func caNotesFile(release string) string {
	return "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n" +
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: " + release + "\n" +
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"
}

func TestRenderContainerApps(t *testing.T) {
	c := caSetup(t)
	file := besideChart(t, caNotesFile)
	dir := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	if applied := c.lines("tofu apply", "az keyvault secret set", "az containerapp job start", "az rest", "az storage blob upload"); len(applied) != 0 {
		t.Errorf("render changed something: %v", applied)
	}
	checkRenderGolden(t, dir, "container-apps")
	checkRenderHoldsNoSecret(t, dir, "hunter2")
}

// TestApplyFromCarriesAnEdit renders a stack that runs, edits one value,
// and applies the folder: the edit reaches the configuration apply plans,
// in the same order as apply, and the next render shows it as the stack's
// own differs.
func TestApplyFromCarriesAnEdit(t *testing.T) {
	f := ecsSetup(t)
	file := besideChart(t, func(release string) string { return ecsNotesFile(release, "") })
	mustCLI(t, "apply", "-f", file)

	dir := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	if s := readTree(t, dir)[renderManifestFile]; strings.Contains(s, "standIns") {
		t.Errorf("a render of a stack that runs holds stand-ins:\n%s", s)
	}
	main := filepath.Join(dir, "terraform", "ecs", "main.tf")
	edit(t, main, "retention_in_days = 30", "retention_in_days = 90")
	// A file a person adds to a configuration is planned with it.
	if err := os.WriteFile(filepath.Join(dir, "terraform", "ecs", "alarms.tf"), []byte("# the team's alarms\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	f.events = nil
	out := mustCLI(t, "apply", "--from", dir, "-f", file)
	if !strings.Contains(out, "with your edits to terraform/ecs/alarms.tf, terraform/ecs/main.tf") || !strings.Contains(out, "Applied stack notes from") {
		t.Errorf("apply --from says:\n%s", out)
	}
	if !strings.Contains(f.main[ecs.StateKey("notes")], "retention_in_days = 90") {
		t.Errorf("the edit did not reach the configuration apply planned:\n%s", f.main[ecs.StateKey("notes")])
	}
	// The steps of apply when the stack changed, in apply's order: the
	// services first serve the running version, and move to the new
	// task definitions after the migration.
	var kinds []string
	for _, e := range f.events {
		if !strings.HasPrefix(e, "make access key") {
			kinds = append(kinds, strings.Join(strings.Fields(e)[:2], " "))
		}
	}
	if want := []string{"apply ecs-base.tfstate", "apply ecs-load-balancer.tfstate", "apply services", "run migration", "apply services", "wait for", "record deployed"}; !slices.Equal(kinds, want) {
		t.Errorf("apply --from took the steps:\n%s\nwant:\n%s", strings.Join(f.events, "\n"), strings.Join(want, "\n"))
	}
	// The services configuration was planned with the added file.
	if got := f.planned[ecs.StateKey("notes")]; !slices.Contains(got, "alarms.tf") {
		t.Errorf("the services configuration was planned with %v, not the added file", got)
	}
	// An edit stays until an apply changes the stack: that apply plans the
	// stack's own files alone.
	edit(t, file, "profile: small", "profile: production")
	clear(f.planned)
	mustCLI(t, "apply", "-f", file)
	if got := f.planned[ecs.StateKey("notes")]; len(got) == 0 || slices.Contains(got, "alarms.tf") {
		t.Errorf("a plain apply still plans the file apply --from added: %v", got)
	}
}

// apply --from deploys one stack and plans nothing else: no target's
// health job, which a plain apply plans from all of a target's stacks.
func TestApplyFromPlansNoHealthJob(t *testing.T) {
	f := ecsSetup(t)
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", healthImage)
	file := besideChart(t, func(release string) string { return ecsNotesFile(release, "") })
	dir := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	out := mustCLI(t, "apply", "--from", dir, "-f", file)
	if _, made := f.main[healthjob.StateKey]; made || strings.Contains(out, "health job") {
		t.Fatalf("apply --from planned the target's health job:\n%s", out)
	}
	if out := mustCLI(t, "apply", "-f", file); !strings.Contains(out, "health job/prod") || f.main[healthjob.StateKey] == "" {
		t.Errorf("the next plain apply makes the job:\n%s", out)
	}
}

func edit(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s lacks %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestApplyFromAFirstRender applies a render made before anything of the
// stack existed: the stand-ins are filled in with what the earlier steps
// made, and an edit away from them is carried.
func TestApplyFromAFirstRender(t *testing.T) {
	f := ecsSetup(t)
	file := besideChart(t, func(release string) string { return ecsNotesFile(release, "") })
	dir := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	edit(t, filepath.Join(dir, "terraform", "ecs", "main.tf"), "retention_in_days = 30", "retention_in_days = 14")
	mustCLI(t, "apply", "--from", dir, "-f", file)
	main := f.main[ecs.StateKey("notes")]
	if !strings.Contains(main, "retention_in_days = 14") || !strings.Contains(main, `"sg-0stack"`) || strings.Contains(main, standInGroup) {
		t.Errorf("the services configuration applied:\n%s", main)
	}
	if !slices.Contains(f.events, "record deployed 1.4.2") {
		t.Errorf("apply --from did not finish: %v", f.events)
	}
}

func TestApplyFromRefusesWhatItCannotCarry(t *testing.T) {
	f := ecsSetup(t)
	file := besideChart(t, func(release string) string { return ecsNotesFile(release, "") })
	render := func() string {
		dir := filepath.Join(t.TempDir(), "notes")
		mustCLI(t, "render", "notes", "--out", dir, "-f", file)
		return dir
	}
	refused := func(dir string, want ...string) {
		t.Helper()
		_, _, err := runCLI(t, "", "apply", "--from", dir, "-f", file)
		if err == nil {
			t.Fatal("apply --from was not refused")
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("the refusal lacks %q:\n%v", w, err)
			}
		}
		if len(f.events) > 0 {
			t.Errorf("a refused apply --from changed something: %v", f.events)
		}
	}

	// An edit next to a stand-in, which apply replaces.
	dir := render()
	edit(t, filepath.Join(dir, "terraform", "ecs", "main.tf"), `tasks = "`+standInGroup+`"`, `tasks = "sg-0mine"`)
	refused(dir, "next to a stand-in")

	// The steps, the state's place and Helm's output are not inputs.
	dir = render()
	edit(t, filepath.Join(dir, renderStepsFile), "Wait until every service", "Skip waiting for every service")
	edit(t, filepath.Join(dir, "terraform", "ecs", "backend.hcl"), "ecs.tfstate", "elsewhere.tfstate")
	refused(dir, "steps.yaml was edited", "terraform/ecs/backend.hcl was edited")

	// A removed file, and a file that is no configuration's.
	dir = render()
	if err := os.Remove(filepath.Join(dir, "terraform", "needs", "main.tf")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "terraform", "ecs", "extra.sh"), []byte("rm -rf /\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused(dir, "terraform/needs/main.tf was removed", "terraform/ecs/extra.sh is not a file of the render")

	// The stack changed since the folder was rendered.
	dir = render()
	edit(t, file, "address: notes.acme.com", "address: notes.example.com")
	refused(dir, "the stack renders differently now", "terraform/ecs-base/main.tf")
}

func TestApplyFromCarriesAnEditOfHelmsValues(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := besideChart(t, func(release string) string { return stackFile(release, evaluation) })
	dir := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	values := filepath.Join(dir, helmDir, helmValuesFile)
	b, err := os.ReadFile(values)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(values, append(b, []byte("teamNote: kept by apply --from\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "apply", "--from", dir, "-f", file)
	if f.release == nil || f.release["teamNote"] != "kept by apply --from" {
		t.Errorf("Helm was not given the edited values: %+v", f.release)
	}

	// Helm's manifests are what Helm renders: an edit there is refused.
	again := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", again, "-f", file)
	edit(t, filepath.Join(again, helmDir, helmRenderedOut), "notes-web", "notes-www")
	if _, _, err := runCLI(t, "", "apply", "--from", again, "-f", file); err == nil || !strings.Contains(err.Error(), "edit the values instead") {
		t.Errorf("an edit of Helm's manifests: %v", err)
	}
}

// A render that would hold a secret value is refused, and none is written.
func TestRenderRefusesASecretValue(t *testing.T) {
	ecsSetup(t)
	file := besideChart(t, func(release string) string { return ecsNotesFile(release, "") })
	w, err := readStackForRender(context.Background(), file, "notes")
	if err != nil {
		t.Fatal(err)
	}
	r, err := renderStack(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	r.files["terraform/ecs/main.tf"] = append(r.files["terraform/ecs/main.tf"], []byte(`# password = "hunter2"`+"\n")...)
	err = r.checkNoSecrets(context.Background())
	if err == nil || !strings.Contains(err.Error(), "terraform/ecs/main.tf") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a render holding the database's password: %v", err)
	}
}

func TestRenderRefusesToReplaceEdits(t *testing.T) {
	ecsSetup(t)
	file := besideChart(t, func(release string) string { return ecsNotesFile(release, "") })
	dir := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	edit(t, filepath.Join(dir, "terraform", "ecs", "main.tf"), "retention_in_days = 30", "retention_in_days = 90")
	if _, _, err := runCLI(t, "", "render", "notes", "--out", dir, "-f", file); err == nil || !strings.Contains(err.Error(), "--overwrite") {
		t.Errorf("rendering over an edit: %v", err)
	}
	mustCLI(t, "render", "notes", "--out", dir, "-f", file, "--overwrite")
	checkRenderGolden(t, dir, "ecs")

	// A folder with other files is not written into.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "README.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, "", "render", "notes", "--out", other, "-f", file); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("rendering into a folder of other files: %v", err)
	}
}

// TestRenderTouchesNothingOutsideTheFolder renders again over a folder
// whose render.json was changed by hand to name files outside it, and over
// a link out of it: render refuses, and the files outside are as they were.
func TestRenderTouchesNothingOutsideTheFolder(t *testing.T) {
	ecsSetup(t)
	file := besideChart(t, func(release string) string { return ecsNotesFile(release, "") })
	base := t.TempDir()
	dir := filepath.Join(base, "notes")
	outside := filepath.Join(base, "outside.txt")
	if err := os.WriteFile(outside, []byte("not the render's\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stillThere := func(what string) {
		t.Helper()
		if b, err := os.ReadFile(outside); err != nil || string(b) != "not the render's\n" {
			t.Errorf("%s: the file outside the folder is %q, %v", what, b, err)
		}
	}
	for _, key := range []string{"../outside.txt", outside, "terraform/../../outside.txt", "helm/../steps.yaml"} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		mustCLI(t, "render", "notes", "--out", dir, "-f", file)
		path := filepath.Join(dir, renderManifestFile)
		var m map[string]any
		if err := json.Unmarshal([]byte(readTree(t, dir)[renderManifestFile]), &m); err != nil {
			t.Fatal(err)
		}
		m["files"].(map[string]any)[key] = "0000"
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err = runCLI(t, "", "render", "notes", "--out", dir, "-f", file, "--overwrite")
		if err == nil || !strings.Contains(err.Error(), "changed by hand") || !strings.Contains(err.Error(), fmt.Sprintf("%q", key)) {
			t.Errorf("render.json naming %s: %v", key, err)
		}
		stillThere(key)
	}

	// A link inside the folder to a file outside it is not written through.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "render", "notes", "--out", dir, "-f", file)
	main := filepath.Join(dir, "terraform", "ecs", "main.tf")
	if err := os.Remove(main); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, main); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, "", "render", "notes", "--out", dir, "-f", file, "--overwrite"); err == nil {
		t.Error("render wrote through a link out of the folder")
	}
	stillThere("a link out of the folder")
}

func TestMergeEdit(t *testing.T) {
	lines := func(s ...string) []byte { return []byte(strings.Join(s, "\n") + "\n") }
	rendered := lines("a", "b", "c", "d", "e", "f", "g", "h", "i", "j")
	edited := lines("a", "b", "c", "d", "E", "f", "g", "h", "i", "j", "k")
	for _, c := range []struct {
		name      string
		now, want []byte
		refused   string
	}{
		{"the same file", rendered, edited, ""},
		{"lines added before", lines("0", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j"), lines("0", "a", "b", "c", "d", "E", "f", "g", "h", "i", "j", "k"), ""},
		{"a line far away changed", lines("A", "b", "c", "d", "e", "f", "g", "h", "i", "j"), lines("A", "b", "c", "d", "E", "f", "g", "h", "i", "j", "k"), ""},
		{"the edited line changed", lines("a", "b", "c", "d", "x", "f", "g", "h", "i", "j"), nil, "are different"},
		{"a line beside it changed", lines("a", "b", "c", "D", "e", "f", "g", "h", "i", "j"), nil, "are different"},
	} {
		got, err := mergeEdit(rendered, edited, c.now)
		switch {
		case c.refused != "" && (err == nil || !strings.Contains(err.Error(), c.refused)):
			t.Errorf("%s: %v, want a refusal with %q", c.name, err, c.refused)
		case c.refused == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.refused == "" && string(got) != string(c.want):
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, got, c.want)
		}
	}
	// A line added at the end is placed by the end of the file; an edit
	// in the middle by its lines alone, which may be there twice.
	twice := lines("a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j")
	if _, err := mergeEdit(rendered, lines("a", "b", "c", "d", "E", "f", "g", "h", "i", "j"), twice); err == nil || !strings.Contains(err.Error(), "more than one place") {
		t.Errorf("an edit whose lines are there twice: %v", err)
	}
}

// TestMergeEditsApart carries two edits far apart onto a file that
// changed between them.
func TestMergeEditsApart(t *testing.T) {
	var rendered, edited, now, want []string
	for i := range 20 {
		line := fmt.Sprintf("line %d\n", i)
		rendered, edited, now, want = append(rendered, line), append(edited, line), append(now, line), append(want, line)
		if i == 10 {
			now, want = append(now, "between\n"), append(want, "between\n")
		}
	}
	edited[2], want[2] = "edited 2\n", "edited 2\n"
	edited[18], want[19] = "edited 18\n", "edited 18\n"
	got, err := mergeEdit([]byte(strings.Join(rendered, "")), []byte(strings.Join(edited, "")), []byte(strings.Join(now, "")))
	if err != nil || string(got) != strings.Join(want, "") {
		t.Errorf("%v:\n%s\nwant:\n%s", err, got, strings.Join(want, ""))
	}
}

func TestRenderPathOfEachState(t *testing.T) {
	for key, want := range map[string]string{
		"stacks/notes/needs.tfstate":                "terraform/needs",
		ecs.BaseKey("notes"):                        "terraform/ecs-base",
		ecs.LoadBalancerKey("notes"):                "terraform/ecs-load-balancer",
		"stacks/notes/container-apps.tfstate":       "terraform/container-apps",
		"shared/container-apps-environment.tfstate": "terraform/shared/container-apps-environment",
	} {
		if got := renderPath(key); got != want {
			t.Errorf("%s: %s, want %s", key, got, want)
		}
	}
}

var _ = json.Marshal
