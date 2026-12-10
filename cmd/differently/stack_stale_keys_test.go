package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/tfrun"
)

// withKeys is a file of the example chart with more keys in its Secret: in
// the description, and in the list of keys the pods read.
func withKeys(name string, b []byte, keys map[string]string) []byte {
	names := slices.Sorted(maps.Keys(keys))
	switch filepath.ToSlash(name) {
	case "stack.yaml":
		var lines string
		for _, k := range names {
			lines += "    " + k + ": " + keys[k] + "\n"
		}
		return bytes.Replace(b, []byte("    DATABASE_URL: {need: database}\n"), []byte("    DATABASE_URL: {need: database}\n"+lines), 1)
	case "templates/_helpers.tpl":
		return bytes.Replace(b, []byte(`"ENCRYPTION_KEY" }}`), []byte(`"ENCRYPTION_KEY" "`+strings.Join(names, `" "`)+`" }}`), 1)
	}
	return b
}

// rewrite applies withKeys to the chart in dir, or puts back what it had.
func rewrite(t *testing.T, dir string, keys map[string]string, originals map[string][]byte) {
	t.Helper()
	for _, name := range []string{"stack.yaml", "templates/_helpers.tpl"} {
		path := filepath.Join(dir, name)
		if originals[name] == nil {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			originals[name] = b
		}
		b := originals[name]
		if keys != nil {
			b = withKeys(name, b, keys)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A key the chart no longer reads goes from the Secret once the new
// description runs, if Differently wrote it. A key it generated stays, and
// so does one someone else put there.
func TestAKeyTheChartNoLongerReadsLeavesTheSecret(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	dir := notesChart(t)
	originals := map[string][]byte{}
	rewrite(t, dir, map[string]string{"SITE_URL": "{address: web}", "OLD_TOKEN": "{generate: 32-bytes, rotate: restart}"}, originals)
	file := setup(t, stackFile(dir, evaluation))
	mustCLI(t, "apply", "-f", file)
	if got := f.notes["notes/notes"][writtenAnnotation]; got != "DATABASE_URL,SITE_URL" {
		t.Fatalf("the record of written keys is %q", got)
	}
	// A key put there by a person, which no record names.
	f.secrets["notes/notes"]["HAND_KEY"] = "by-hand"
	token := f.secrets["notes/notes"]["OLD_TOKEN"]

	// The next version of the chart reads neither SITE_URL nor OLD_TOKEN.
	rewrite(t, dir, nil, originals)
	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"secret keys: SITE_URL → (removed); the description no longer reads them, and they go once the new version runs without them",
		"secret keys: OLD_TOKEN kept; the description no longer reads them, and Differently never takes away a value it generated",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "HAND_KEY") {
		t.Errorf("diff names a key Differently did not write:\n%s", out)
	}

	// kubectl apply keeps its copy of the Secret, SITE_URL with it.
	if copied := f.notes["notes/notes"][lastAppliedAnnotation]; !strings.Contains(copied, `"SITE_URL"`) {
		t.Fatalf("the fake cluster keeps no copy of what kubectl applied: %q", copied)
	}
	var progress bytes.Buffer
	stackProgress = &progress
	ran := len(f.ran)
	mustCLI(t, "apply", "-f", file)
	secret := f.secrets["notes/notes"]
	if _, there := secret["SITE_URL"]; there {
		t.Error("SITE_URL is still in the Secret")
	}
	if copied := f.notes["notes/notes"][lastAppliedAnnotation]; strings.Contains(copied, "SITE_URL") {
		t.Error("SITE_URL is still readable in kubectl's copy of the Secret")
	}
	if secret["OLD_TOKEN"] != token || secret["HAND_KEY"] != "by-hand" || secret["DATABASE_URL"] == "" {
		t.Errorf("a key that is not stale was changed or taken away: %v", slices.Sorted(func(yield func(string) bool) {
			for k := range secret {
				if !yield(k) {
					return
				}
			}
		}))
	}
	if got := f.notes["notes/notes"][writtenAnnotation]; got != "DATABASE_URL" {
		t.Errorf("the record after the keys went: %q", got)
	}
	if got := f.notes["notes/notes"][madeAnnotation]; got != "ENCRYPTION_KEY,SESSION_SECRET" {
		t.Errorf("the generated record still names OLD_TOKEN: %q", got)
	}
	// The keys go after Helm, with their names only.
	upgrade, patch := -1, -1
	for i, command := range f.ran[ran:] {
		switch {
		case strings.HasPrefix(command, "helm upgrade"):
			upgrade = i
		case strings.Contains(command, " patch secret notes "):
			patch = i
			for _, value := range secret {
				if value != "" && strings.Contains(command, value) {
					t.Fatalf("a value reached the patch's command line")
				}
			}
		}
	}
	if patch < 0 || patch < upgrade {
		t.Errorf("the keys must go after helm upgrade (upgrade %d, patch %d): %v", upgrade, patch, f.ran[ran:])
	}
	for _, want := range []string{"Taking SITE_URL out of Secret notes", "Keeping OLD_TOKEN in Secret notes"} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("apply did not say %q:\n%s", want, progress.String())
		}
	}

	// Nothing is left to do, and OLD_TOKEN is not said again.
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after the keys went:\n%s", out)
	}
}

// A Secret written before Differently kept the record has no keys it can
// tell as its own: nothing is taken away, the first apply says once which
// keys the description does not read and how to take them out, and from
// then on the record is kept.
func TestASecretFromBeforeTheRecordKeepsItsKeys(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), evaluation))
	mustCLI(t, "apply", "-f", file)
	// As an earlier release left it: no record of written keys, and a key
	// an earlier chart read.
	delete(f.notes["notes/notes"], writtenAnnotation)
	f.secrets["notes/notes"]["SMTP_HOST"] = "smtp.acme.com"

	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "SMTP_HOST") || strings.Contains(out, "stack/notes") {
		t.Errorf("diff counts a key it has no record of:\n%s", out)
	}
	// Something else changes, so apply writes the Secret.
	file = setup(t, stackFile(notesChart(t), "    profile: evaluation\n    inputs: {address: notes2.acme.com}\n"))
	var progress bytes.Buffer
	stackProgress = &progress
	mustCLI(t, "apply", "-f", file)
	if f.secrets["notes/notes"]["SMTP_HOST"] != "smtp.acme.com" {
		t.Error("a key with no record was taken away")
	}
	hint := `Secret notes holds SMTP_HOST, which the description does not read. They were there before Differently recorded the keys it writes, so it leaves them; if nothing else reads them, take them out with: kubectl --context lab --namespace notes patch secret notes --type merge -p '{"data":{"SMTP_HOST":null},"metadata":{"annotations":{"kubectl.kubernetes.io/last-applied-configuration":null}}}'`
	if !strings.Contains(progress.String(), hint) {
		t.Errorf("apply did not say how to take it out:\n%s", progress.String())
	}
	if got, recorded := f.notes["notes/notes"][writtenAnnotation]; !recorded || got != "DATABASE_URL" {
		t.Errorf("the record is %q (%v)", got, recorded)
	}
	progress.Reset()
	file = setup(t, stackFile(notesChart(t), "    profile: evaluation\n    inputs: {address: notes3.acme.com}\n"))
	mustCLI(t, "apply", "-f", file)
	if strings.Contains(progress.String(), "SMTP_HOST") {
		t.Errorf("the hint is said again:\n%s", progress.String())
	}
}

// An update keeps the keys the new version no longer reads until it stayed
// healthy: a rollback runs the old version, which reads them.
func TestAnUpdateTakesStaleKeysOutOnceItStayedHealthy(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	old, err := packageChart("../../examples/stacks/notes", "1.4.2", func(name string, b []byte) []byte {
		return withKeys(name, b, map[string]string{"SITE_URL": "{address: web}"})
	})
	if err != nil {
		t.Fatal(err)
	}
	p.release("1.4.2", old)
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      runner: external\n      watch: 1m\n")))
	mustCLI(t, "apply", "-f", file)
	if f.secrets["notes/notes"]["SITE_URL"] != "https://notes.acme.com" {
		t.Fatalf("the first version's key: %q", f.secrets["notes/notes"]["SITE_URL"])
	}
	next, err := packageChart("../../examples/stacks/notes", "1.5.0", func(name string, b []byte) []byte {
		if name == "stack.yaml" {
			return bytes.Replace(b, []byte("reversible: false"), []byte("reversible: true"), 1)
		}
		return b
	})
	if err != nil {
		t.Fatal(err)
	}
	p.release("1.5.0", next)

	// It does not stay healthy and is rolled back: 1.4.2 reads SITE_URL.
	f.notReady = true
	if out, _, err := runCLI(t, "", "update", "-f", file); err == nil || f.rollbacks != 1 {
		t.Fatalf("an unhealthy update is rolled back (%d):\n%s", f.rollbacks, out)
	}
	if f.secrets["notes/notes"]["SITE_URL"] == "" {
		t.Fatal("the rolled-back version lost a key it reads")
	}

	// Retried once fixed, it stays healthy, and then the key goes.
	f.notReady = false
	if out := mustCLI(t, "update", "-f", file, "--retry"); f.version != "1.5.0" {
		t.Fatalf("retry to %s:\n%s", f.version, out)
	}
	if _, there := f.secrets["notes/notes"]["SITE_URL"]; there {
		t.Error("SITE_URL is still in the Secret after a healthy update")
	}
	if copied := f.notes["notes/notes"][lastAppliedAnnotation]; strings.Contains(copied, "SITE_URL") {
		t.Error("SITE_URL is still readable in kubectl's copy of the Secret after the update")
	}
	if got := f.notes["notes/notes"][writtenAnnotation]; got != "DATABASE_URL" {
		t.Errorf("the record after the update: %q", got)
	}
}

// shellWords are the arguments a POSIX shell makes of command, with no
// command run: set -- puts them in "$@", and printf prints each.
func shellWords(t *testing.T, command string) []string {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", "set -- "+command+"\nprintf '%s\\000' \"$@\"").Output()
	if err != nil {
		t.Fatalf("sh could not read %q: %v", command, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// The command a hint gives stays the arguments it names, whatever a name
// holds: a quote cannot end the patch, nor a space split the context.
func TestTheHintsCommandsAreQuotedForTheShell(t *testing.T) {
	keys := []string{"it's", "SMTP_HOST"}
	w := &stackWork{name: "notes", kube: "lab one", dep: &chart.Deployment{Namespace: "notes"}, at: stackPlace{Platform: platform.Cluster}}
	hint := w.unreadHint("o'neil", keys)
	command, ok := strings.CutPrefix(hint, "take them out with: ")
	if !ok {
		t.Fatalf("the hint: %s", hint)
	}
	patch, err := removalPatch(keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"kubectl", "--context", "lab one", "--namespace", "notes", "patch", "secret", "o'neil", "--type", "merge", "-p", patch}
	if got := shellWords(t, command); !slices.Equal(got, want) {
		t.Errorf("the shell reads\n%q\nwant\n%q", got, want)
	}
	var sent struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(want[len(want)-1]), &sent); err != nil || len(sent.Data) != 2 {
		t.Errorf("the patch %s (%v)", want[len(want)-1], err)
	}

	w.at = stackPlace{Platform: platform.CloudRun, Cloud: &cloudPlace{Target: tfrun.Target{Name: "prod", Cloud: "gcp", Account: "acme prod"}}}
	hint = w.unreadHint("notes", keys)
	command, ok = strings.CutPrefix(hint, "take them out, every version for good, with: ")
	if !ok {
		t.Fatalf("the hint: %s", hint)
	}
	for i, one := range strings.Split(command, "; ") {
		want := []string{"gcloud", "secrets", "delete", cloudrun.SecretID("notes", "notes", keys[i]), "--project=acme prod"}
		if got := shellWords(t, one); !slices.Equal(got, want) {
			t.Errorf("the shell reads %q, want %q", got, want)
		}
	}
}
