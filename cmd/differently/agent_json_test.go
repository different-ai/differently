package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/version"
)

// jsonNames are the names a type's JSON object can hold, with the fields
// of embedded structs among them, each as often as a field claims it.
func jsonNames(t reflect.Type, into map[string]int) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			jsonNames(ft, into)
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		into[name]++
	}
}

// An agent's fields sit beside a command's own: a name in both would hide
// one of them from JSON without a word, so none may be in both.
func TestNoAgentFieldHidesACommandsOwnField(t *testing.T) {
	for _, v := range []any{statusAnswer{}, estimateAnswer{}, chartAnswer{}, cloudPlanAnswer{}, waitAnswer{}, applyAnswer{}, doctorAnswer{}} {
		names := map[string]int{}
		jsonNames(reflect.TypeOf(v), names)
		for name, n := range names {
			if n > 1 {
				t.Errorf("%T has %d fields named %q in JSON", v, n, name)
			}
		}
		for _, want := range []string{"ok", "reasons", "next"} {
			if names[want] != 1 {
				t.Errorf("%T has no %q", v, want)
			}
		}
	}
	// What chart check printed before is all still there.
	names := map[string]int{}
	jsonNames(reflect.TypeOf(chartAnswer{}), names)
	for _, want := range []string{"chart", "version", "items", "met", "platforms", "renders", "exit"} {
		if names[want] != 1 {
			t.Errorf("chart check's answer lost %q", want)
		}
	}
}

// statusElements reads status -o json as data.
func statusElements(t *testing.T, out string) []map[string]any {
	t.Helper()
	var els []map[string]any
	if err := json.Unmarshal([]byte(out), &els); err != nil {
		t.Fatalf("status -o json is not an array: %v\n%s", err, out)
	}
	return els
}

func strs(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestStatusJSONSaysOKReasonsAndNextForEachStack(t *testing.T) {
	f := newFakeCluster(t, "lab")
	f.release, f.version = map[string]any{}, "1.4.2"
	file := setup(t, stackFile(notesChart(t), evaluation))

	els := statusElements(t, mustCLI(t, "status", "-f", file, "-o", "json"))
	if len(els) != 1 || els[0]["ok"] != true || els[0]["state"] != "healthy" || len(els[0]["reasons"].([]any)) != 0 || len(els[0]["next"].([]any)) != 0 {
		t.Errorf("a healthy stack: %v", els)
	}

	f.notReady = true
	out, _, err := runCLI(t, "", "status", "-f", file, "-o", "json")
	if err == nil {
		t.Fatal("status of a stack that is not healthy must exit 1")
	}
	els = statusElements(t, out)
	reasons := els[0]["reasons"].([]any)
	next := strs(els[0]["next"])
	if els[0]["ok"] != false || len(reasons) != 1 || reasons[0].(map[string]any)["code"] != "not-healthy" || reasons[0].(map[string]any)["subject"] != "notes" {
		t.Errorf("a stack that is not healthy: %v", els[0])
	}
	if len(next) != 1 || next[0] != "differently wait healthy notes -f "+file {
		t.Errorf("next = %v", next)
	}
	checkNextCommands(t, next)
}

func TestDiffAndApplyJSONSayWhatToRunNext(t *testing.T) {
	realServer(t)
	file := setup(t, firstSetup)

	var diff map[string]any
	if err := json.Unmarshal([]byte(mustCLI(t, "diff", "-f", file, "-o", "json")), &diff); err != nil {
		t.Fatal(err)
	}
	if diff["ok"] != true || diff["exit"] != float64(0) || diff["toApply"] != float64(4) {
		t.Errorf("diff -o json = %v", diff)
	}
	if next := strs(diff["next"]); len(next) != 1 || next[0] != "differently apply -f "+file {
		t.Errorf("diff's next = %v", next)
	} else {
		checkNextCommands(t, next)
	}
	out, _, err := runCLI(t, "", "diff", "-f", file, "--exit-code", "-o", "json")
	if err == nil {
		t.Fatal("diff --exit-code must fail while there is something to apply")
	}
	if err := json.Unmarshal([]byte(out), &diff); err != nil || diff["ok"] != false || diff["exit"] != float64(1) {
		t.Errorf("diff --exit-code -o json = %v (%v)", diff, err)
	}

	// apply prints its words on standard error and one answer on standard
	// output.
	out, errOut, err := runCLI(t, "", "apply", "-f", file, "-o", "json")
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, errOut)
	}
	var a applyAnswer
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		t.Fatalf("apply -o json printed more than one JSON object: %v\n%s", err, out)
	}
	if !a.OK || a.Applied == nil || *a.Applied != 4 || len(a.Changes) != 4 || len(a.Next) != 1 || a.Next[0] != "differently status -f "+file {
		t.Errorf("apply -o json = %+v", a)
	}
	if !strings.Contains(errOut, "Applied 4 change(s)") {
		t.Errorf("apply's words are not on standard error:\n%s", errOut)
	}
	checkNextCommands(t, a.Next)

	out, _, err = runCLI(t, "", "apply", "-f", file, "-o", "json")
	a = applyAnswer{}
	if err := json.Unmarshal([]byte(out), &a); err != nil || !a.OK || a.Applied == nil || *a.Applied != 0 {
		t.Errorf("a second apply -o json = %+v (%v)", a, err)
	}
}

func TestChartCheckJSONKeepsTheReportAndSaysWhatNext(t *testing.T) {
	needHelm(t)
	dir := notesChart(t)
	var a map[string]any
	if err := json.Unmarshal([]byte(mustCLI(t, "chart", "check", dir, "-o", "json")), &a); err != nil {
		t.Fatal(err)
	}
	if a["ok"] != true || a["met"] != true || a["chart"] != "notes" || len(a["items"].([]any)) != 6 {
		t.Errorf("chart check -o json = %v", a)
	}
	next := strs(a["next"])
	if len(next) != 1 || next[0] != "differently diff" {
		t.Errorf("next = %v", next)
	}
	checkNextCommands(t, next)

	// A chart that misses an item says which, as a code.
	if err := os.Remove(filepath.Join(dir, chart.DescriptionFile)); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLI(t, "", "chart", "check", dir, "-o", "json")
	if err == nil {
		t.Fatal("a chart that misses an item must exit 1")
	}
	var b chartAnswer
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatal(err)
	}
	codes := map[string]string{}
	for _, r := range b.Reasons {
		codes[r.Subject] = r.Code
	}
	if b.OK || b.Exit != 1 || codes["item 6"] != "not-met" || codes["item 1"] != "not-checked" {
		t.Errorf("an unmet chart: %+v", b.agentOutcome)
	}
}

func TestCloudEstimateJSONKeepsTheArray(t *testing.T) {
	// Nothing is read from a cloud or a registry.
	isolate(t)
	fakeTools(t, nil, nil)
	fakeServiceSizes(t, true)
	file := filepath.Join(t.TempDir(), "differently.yaml")
	if err := os.WriteFile(file, []byte("version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: eu-west-1}\n"+
		"stacks:\n  web:\n    target: prod\n    release: oci://ghcr.io/example/charts/web\n    version: 1.0.0\n    runsOn: ecs\n    inputs:\n      address: web.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustCLI(t, "cloud", "estimate", "-f", file, "-o", "json")
	var rows []estimateAnswer
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("cloud estimate -o json: %v\n%s", err, out)
	}
	r := rows[0]
	if r.Target != "prod" || r.Estimate == nil || len(r.Next) != 1 || r.Next[0] != "differently cloud diff --target prod -f "+file {
		t.Errorf("cloud estimate -o json = %+v", r)
	}
	checkNextCommands(t, r.Next)
}

func TestCloudDiffAndApplyJSON(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, twoClouds)
	run := func(args ...string) (string, string, error) {
		root := newRoot()
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)
		root.SetArgs(append(args, "-f", path, "-o", "json"))
		err := root.Execute()
		flagOutput = ""
		return out.String(), errOut.String(), err
	}
	out, _, err := run("cloud", "diff", "--target", "gcp", "--add-only")
	if err != nil {
		t.Fatal(err)
	}
	var d cloudPlanAnswer
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("cloud diff -o json: %v\n%s", err, out)
	}
	if !d.OK || len(d.Targets) != 1 || d.Applied != nil || len(d.Next) != 1 || d.Next[0] != "differently cloud apply --yes --target gcp -f "+path {
		t.Errorf("cloud diff -o json = %+v", d)
	}
	checkNextCommands(t, d.Next)

	// Without --yes, apply applies nothing, prints its plan on standard
	// error, says why on standard output, and exits 3.
	out, errOut, err := run("cloud", "apply", "--target", "gcp", "--add-only")
	if exitCodeOf(err) != exitNotApplied {
		t.Fatalf("cloud apply without --yes: %v, want exit %d", err, exitNotApplied)
	}
	var a cloudPlanAnswer
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		t.Fatalf("cloud apply -o json printed more than one JSON object: %v\n%s", err, out)
	}
	if a.OK || a.Exit != exitNotApplied || a.Applied == nil || *a.Applied || len(a.Reasons) != 1 || a.Reasons[0].Code != "needs-yes" {
		t.Errorf("cloud apply -o json without --yes = %+v", a)
	}
	if !strings.Contains(errOut, "gcp (gcp demo-project): cluster differently missing") || len(clouds.ran) != 0 || tf.applied() != 0 {
		t.Errorf("cloud apply without --yes:\n%s\nran %v", errOut, clouds.ran)
	}
}

func TestDoctorJSON(t *testing.T) {
	realServer(t)
	out := mustCLI(t, "doctor", "-o", "json")
	var a doctorAnswer
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		t.Fatalf("doctor -o json: %v\n%s", err, out)
	}
	if !a.OK || !a.Server.Reachable || a.Key == nil || !a.Key.Accepted || len(a.Tools.Tools) == 0 {
		t.Errorf("doctor -o json = %+v", a)
	}

	t.Setenv("DIFFERENTLY_URL", "http://127.0.0.1:1")
	out, _, err := runCLI(t, "", "doctor", "-o", "json")
	if err == nil {
		t.Fatal("doctor must fail when the server cannot be reached")
	}
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		t.Fatal(err)
	}
	if a.OK || a.Exit != 1 || a.Server.Reachable || len(a.Reasons) == 0 || a.Reasons[len(a.Reasons)-1].Code != "server-unreachable" {
		t.Errorf("doctor -o json without a server = %+v", a)
	}
	// The step that gets a server opens no window.
	if len(a.Next) == 0 || a.Next[len(a.Next)-1] != "differently-server --dev" {
		t.Errorf("next = %v", a.Next)
	}
	checkNextCommands(t, a.Next)
}

func TestVersionCommand(t *testing.T) {
	if out := mustCLI(t, "version"); !strings.HasPrefix(out, "differently version "+version.Version+" (commit ") {
		t.Errorf("version = %q", out)
	}
	var a versionAnswer
	if err := json.Unmarshal([]byte(mustCLI(t, "version", "-o", "json")), &a); err != nil || a.Version != version.Version || a.Commit == "" || a.Go == "" || a.OS == "" || a.Arch == "" {
		t.Errorf("version -o json = %+v, %v", a, err)
	}
}
