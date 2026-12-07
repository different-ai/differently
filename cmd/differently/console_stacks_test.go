package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/store/lockfile"
)

const stackSetup = `version: 2
installation: acme

targets:
  aws-prod: {cloud: aws, account: "123456789012", location: us-east-1}

stacks:
  # Where the company works.
  openwork:
    release: oci://ghcr.io/different-ai/charts/openwork-ee
    version: 0.18.46
    target: aws-prod
    profile: production
    inputs:
      address: openwork.acme.com
      adminEmail: it@acme.com
    needs:
      database:
        backupDays: 30 # the auditors asked
    secrets:
      SMTP_PASS: secret:openwork-smtp-password
`

// stackConsole is a local console showing a setup file with the sample
// engine, which touches no cloud.
func stackConsole(t *testing.T, content string, engine consoleStackEngine) (*http.Client, string, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "differently.yaml")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	a, base := startLocalConsole(t, settings{})
	a.setupFile = file
	a.stacks.engine = engine
	return signedIn(t, a, base), base, file
}

func postStack(t *testing.T, c *http.Client, url string, v any, out any) (int, string) {
	t.Helper()
	b, _ := json.Marshal(v)
	code, text := body(t)(c.Post(url, "application/json", strings.NewReader(string(b))))
	if out != nil && code == 200 {
		// A fresh value each time: decoding into a used one keeps old fields.
		reflect.ValueOf(out).Elem().SetZero()
		if err := json.Unmarshal([]byte(text), out); err != nil {
			t.Fatalf("%s: %v\n%s", url, err, text)
		}
	}
	return code, text
}

func getStacks(t *testing.T, c *http.Client, base string) (consoleStacksState, string) {
	t.Helper()
	code, text := body(t)(c.Get(base + "/local/stacks"))
	var st consoleStacksState
	if err := json.Unmarshal([]byte(text), &st); code != 200 || err != nil {
		t.Fatalf("GET /local/stacks: status %d, %v\n%s", code, err, text)
	}
	return st, text
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type change = map[string]any

func setBody(st consoleStacksState, changes ...change) change {
	return change{"stack": st.Stacks[0].Name, "digest": st.Stacks[0].Digest, "changes": changes}
}

// The page is filled in from the setup file: target, profile, version, one
// line and a reason per need, and where each secret comes from. Each choice
// is one key written to the file, with its comments kept.
func TestStacksPageShowsTheFileAndWritesEachChoiceToIt(t *testing.T) {
	c, base, file := stackConsole(t, stackSetup, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	if len(st.Stacks) != 1 {
		t.Fatalf("stacks = %+v", st)
	}
	s := st.Stacks[0]
	if s.Name != "openwork" || s.Version != "0.18.46" || s.Profile != "production" || s.TargetDetail != "AWS 123456789012, us-east-1" {
		t.Errorf("stack = %+v", s)
	}
	db := s.Needs[0]
	if db.Role != "database" || !strings.Contains(db.Summary, "Amazon RDS for MySQL 8.4") || !strings.Contains(db.Summary, "backups kept 30 days") || db.Reason == "" {
		t.Errorf("database need = %+v", db)
	}
	var smtp consoleStackSecret
	for _, x := range s.Secrets {
		if x.Key == "SMTP_PASS" {
			smtp = x
		}
	}
	if smtp.From != "secret:openwork-smtp-password" || len(smtp.Services) == 0 {
		t.Errorf("SMTP_PASS = %+v", smtp)
	}

	// Adjust: a named override is written; the comment beside its neighbour stays.
	var out struct {
		Written string
		State   consoleStacksState
	}
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"needs", "database", "size"}, "value": "large"}), &out); code != 200 {
		t.Fatalf("set size: %d %s", code, text)
	}
	got := read(t, file)
	if out.Written != file || !strings.Contains(got, "size: large") || !strings.Contains(got, "# the auditors asked") || !strings.Contains(got, "# Where the company works.") {
		t.Errorf("after setting size:\n%s", got)
	}
	st = out.State
	// A value that is the profile's own is not written: the key goes.
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"needs", "database", "backupDays"}, "value": 14}), &out); code != 200 {
		t.Fatalf("set backupDays: %d %s", code, text)
	}
	if got := read(t, file); strings.Contains(got, "backupDays") {
		t.Errorf("the profile's own value was written:\n%s", got)
	}
	st = out.State

	// Out of range, an unknown override and an unknown key are refused.
	for _, bad := range []change{
		{"path": []string{"needs", "database", "backupDays"}, "value": 400},
		{"path": []string{"needs", "database", "publiclyAccessible"}, "value": true},
		{"path": []string{"values", "x"}, "value": "y"},
		{"path": []string{"profile"}, "value": "huge"},
		{"path": []string{"target"}, "value": "nowhere"},
	} {
		if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, bad), nil); code != 400 {
			t.Errorf("%v: status %d %s", bad, code, text)
		}
	}

	// Replace: one I already run takes a credential reference, never the value.
	before := read(t, file)
	const pasted = "mysql://root:hunter2@db.internal:3306/openwork"
	code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"needs", "database", "existing"}, "value": pasted}), nil)
	if code != 400 || strings.Contains(text, "hunter2") || !strings.Contains(text, "credential reference") || read(t, file) != before {
		t.Errorf("a pasted value: status %d %s", code, text)
	}
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"needs", "database", "existing"}, "value": "secret:openwork-database-url"}), &out); code != 200 {
		t.Fatalf("set existing: %d %s", code, text)
	}
	got = read(t, file)
	if !strings.Contains(got, "existing: secret:openwork-database-url") || strings.Contains(got, "size: large") {
		t.Errorf("after replacing the database:\n%s", got)
	}
	if n := out.State.Stacks[0].Needs[0]; n.Existing != "secret:openwork-database-url" || len(n.Overrides) != 0 {
		t.Errorf("replaced need = %+v", n)
	}

	// The page's copy is now old: its change is refused and nothing is written.
	before = read(t, file)
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"profile"}, "value": "small"}), nil); code != http.StatusConflict || read(t, file) != before {
		t.Errorf("a stale change: status %d %s", code, text)
	}
	// A form another site could post is refused, as is no session at all.
	if code, _ := body(t)(c.Post(base+"/local/stacks/set", "text/plain", strings.NewReader("{}"))); code != http.StatusUnsupportedMediaType {
		t.Errorf("a non-JSON body: status %d", code)
	}
	if code, _ := body(t)(http.Get(base + "/local/stacks")); code != http.StatusForbidden {
		t.Errorf("no session: status %d", code)
	}
}

func waitRun(t *testing.T, c *http.Client, base string) consoleStackRun {
	t.Helper()
	return waitRunOf(t, c, base, "openwork")
}

func waitRunOf(t *testing.T, c *http.Client, base, stack string) consoleStackRun {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		_, text := body(t)(c.Get(base + "/local/stacks/run?stack=" + stack))
		var got struct{ Run *consoleStackRun }
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatal(err)
		}
		if got.Run != nil && got.Run.State != "running" {
			return *got.Run
		}
	}
	t.Fatal("the apply did not finish")
	return consoleStackRun{}
}

func states(r consoleStackRun) string {
	var out []string
	for _, s := range r.Steps {
		out = append(out, s.ID+"="+s.State)
	}
	return strings.Join(out, " ")
}

// Review says what will happen in plain words; Apply runs exactly that plan
// in the real order; an update leads to the same review, and a failure says
// where it stopped and what is still running.
func TestStackReviewApplyUpdateAndFailure(t *testing.T) {
	engine := &sampleStackEngine{}
	c, base, _ := stackConsole(t, stackSetup, engine)
	review := func() consoleStackPlan {
		var p consoleStackPlan
		if code, text := postStack(t, c, base+"/local/stacks/plan", change{"stack": "openwork"}, &p); code != 200 {
			t.Fatalf("plan: %d %s", code, text)
		}
		return p
	}
	apply := func(plan string, understood bool) (int, string) {
		return postStack(t, c, base+"/local/stacks/apply", change{"stack": "openwork", "plan": plan, "understood": understood}, nil)
	}
	p := review()
	if len(p.New) == 0 || len(p.Irreversible) == 0 || len(p.Refusals) != 0 || p.Raw == "" || p.ID == "" || !p.New[0].Billed {
		t.Fatalf("first plan = %+v", p)
	}
	if code, text := apply("not-the-plan", true); code != http.StatusConflict {
		t.Errorf("another plan: %d %s", code, text)
	}
	if code, text := apply(p.ID, false); code != http.StatusBadRequest || !strings.Contains(text, "cannot be undone") {
		t.Errorf("without confirming: %d %s", code, text)
	}
	if code, text := apply(p.ID, true); code != 200 {
		t.Fatalf("apply: %d %s", code, text)
	}
	run := waitRun(t, c, base)
	if got := states(run); run.State != "done" || got != "cloud=done secrets=done snapshot=skipped migration=skipped services=done health=done" {
		t.Fatalf("first apply: %s %s %+v", run.State, got, run.Stopped)
	}
	if p := review(); !p.empty() {
		t.Errorf("after applying, the plan still has work: %+v", p)
	} else if code, _ := apply(p.ID, true); code != http.StatusConflict {
		t.Errorf("applying nothing: status %d", code)
	}

	// An update is offered, and choosing it is a change to the file like any other.
	st, _ := getStacks(t, c, base)
	up := st.Stacks[0].Update
	if up == nil || up.Version != "0.18.47" || st.Stacks[0].Status != "Running 0.18.46" {
		t.Fatalf("update = %+v, status %q", up, st.Stacks[0].Status)
	}
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"version"}, "value": up.Version}), nil); code != 200 {
		t.Fatalf("set version: %d %s", code, text)
	}
	p = review()
	if len(p.Restarts) == 0 || len(p.Changes) == 0 || len(p.Irreversible) == 0 {
		t.Fatalf("update plan = %+v", p)
	}
	engine.FailAt = "migration"
	p = review()
	if code, text := apply(p.ID, true); code != 200 {
		t.Fatalf("apply the update: %d %s", code, text)
	}
	run = waitRun(t, c, base)
	if got := states(run); run.State != "failed" || got != "cloud=done secrets=done snapshot=done migration=failed services=pending health=pending" {
		t.Fatalf("failed apply: %s %s", run.State, got)
	}
	if run.Stopped == nil || run.Stopped.Step != "migration" || run.Stopped.Fix == "" || len(run.StillRunning) == 0 || !strings.Contains(run.StillRunning[0], "0.18.46") {
		t.Errorf("failure report = %+v, still running %v", run.Stopped, run.StillRunning)
	}
}

// What cannot be applied is refused before anything runs, and each refusal
// says what to do. A value pasted where a reference belongs is never shown.
func TestStackRefusalsStateTheFixAndNeverShowAValue(t *testing.T) {
	bad := strings.NewReplacer("target: aws-prod", "target: gone", "secret:openwork-smtp-password", "hunter2-the-password",
		"      address: openwork.acme.com\n", "").Replace(stackSetup)
	c, base, _ := stackConsole(t, bad, &sampleStackEngine{})
	_, text := getStacks(t, c, base)
	if strings.Contains(text, "hunter2") {
		t.Errorf("the page was sent a secret's value:\n%s", text)
	}
	var p consoleStackPlan
	code, text := postStack(t, c, base+"/local/stacks/plan", change{"stack": "openwork"}, &p)
	if code != 200 || strings.Contains(text, "hunter2") {
		t.Fatalf("plan: %d %s", code, text)
	}
	var all string
	for _, r := range p.Refusals {
		if r.Fix == "" {
			t.Errorf("a refusal with no fix: %+v", r)
		}
		all += r.Problem + " " + r.Fix + "\n"
	}
	for _, want := range []string{`target "gone"`, "aws-prod", "input address", "secret SMTP_PASS", "env:NAME"} {
		if !strings.Contains(all, want) {
			t.Errorf("refusals lack %q:\n%s", want, all)
		}
	}
	if code, text := postStack(t, c, base+"/local/stacks/apply", change{"stack": "openwork", "plan": p.ID, "understood": true}, nil); code != http.StatusConflict {
		t.Errorf("applying a refused plan: %d %s", code, text)
	}
}

// A stack in its own file of a setup folder is read and changed in place.
func TestAStackInASetupFolderIsChangedInItsOwnFile(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "differently.yaml")
	os.WriteFile(root, []byte("version: 2\ntargets:\n  t: {cloud: gcp, account: p, location: us-central1}\n"), 0o600)
	os.MkdirAll(filepath.Join(dir, "stacks"), 0o755)
	own := filepath.Join(dir, "stacks", "openwork.yaml")
	os.WriteFile(own, []byte("release: oci://example/chart\nversion: 1.0.0\ntarget: t\nprofile: small\n"), 0o600)
	f, err := readConsoleStacks(root)
	if err != nil || len(f.Stacks) != 1 || f.Stacks[0].File != own || f.Stacks[0].Target != "t" || f.Stacks[0].Stack.Profile != "small" {
		t.Fatalf("setup folder = %+v, %v", f, err)
	}
	if _, err := editConsoleStack(root, "openwork", f.Stacks[0].Digest, func(n *yaml.Node) error { return yamlSet(n, []string{"profile"}, "production") }); err != nil || !strings.Contains(read(t, own), "profile: production") {
		t.Errorf("edit in a setup folder: %v\n%s", err, read(t, own))
	}
}

const notesTargets = "version: 2\ninstallation: acme\ntargets:\n  aws-prod: {cloud: aws, account: \"123456789012\", location: us-east-1}\nstacks:\n  notes:\n    target: aws-prod\n    release: "

func setStack(t *testing.T, c *http.Client, base, stack string, st consoleStacksState, path []string, value any) (int, string, consoleStacksState) {
	t.Helper()
	var out struct {
		Written string
		State   consoleStacksState
	}
	digest := ""
	for _, s := range st.Stacks {
		if s.Name == stack {
			digest = s.Digest
		}
	}
	code, text := postStack(t, c, base+"/local/stacks/set", change{"stack": stack, "digest": digest, "changes": []change{{"path": path, "value": value}}}, &out)
	if code != 200 {
		return code, text, st
	}
	return code, text, out.State
}

func needOf(t *testing.T, s consoleStackView, role string) consoleStackNeedV {
	t.Helper()
	for _, n := range s.Needs {
		if n.Role == role {
			return n
		}
	}
	t.Fatalf("no need %s in %+v", role, s.Needs)
	return consoleStackNeedV{}
}

// The form is the chart's own description, and every answer on it is the
// planner's: the needs the description declares, the contract's six items,
// the question it asks with its help, the Secret keys and where each comes
// from. A change the planner objects to is refused in the planner's words.
func TestStacksPageIsBuiltFromTheChartsDescription(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	c, base, file := stackConsole(t, notesTargets+notesChart(t)+"\n    profile: production\n", nil)
	st, text := getStacks(t, c, base)
	s := st.Stacks[0]
	if s.Chart == nil || !s.Chart.Met || s.Chart.Name != "notes" || s.Chart.Version != "1.4.2" || len(s.Chart.Items) != 6 || !strings.Contains(s.Chart.Check, "differently chart check ") {
		t.Fatalf("chart = %+v", s.Chart)
	}
	for _, it := range s.Chart.Items {
		if it.Status != chart.Met || it.Title == "" {
			t.Errorf("contract item %+v", it)
		}
	}
	if strings.Join(s.Profiles, " ") != "evaluation small production" {
		t.Errorf("profiles = %v", s.Profiles)
	}
	if len(s.Needs) != 1 {
		t.Fatalf("needs = %+v", s.Needs)
	}
	db := s.Needs[0]
	if db.Role != "database" || db.Type != "mysql" || db.Version != "8.4" || db.State != needProvided || db.How != chart.Managed || db.ProviderDefault != chart.Managed ||
		!strings.Contains(db.Summary, "Amazon RDS for MySQL 8.4") || len(db.Overrides) == 0 || strings.Join(db.Providers, " ") != "managed container" {
		t.Errorf("database = %+v", db)
	}
	if len(s.Inputs) != 1 || s.Inputs[0].Name != "address" || !s.Inputs[0].Required || s.Inputs[0].Value != "" || !strings.Contains(s.Inputs[0].Help, "address people will open") || s.Inputs[0].Example != "notes.acme.com" {
		t.Errorf("inputs = %+v", s.Inputs)
	}
	from := map[string]string{}
	for _, k := range s.Secrets {
		from[k.Key] = k.Source
	}
	if len(from) != 3 || from["DATABASE_URL"] != "need" || from["SESSION_SECRET"] != "generated" || from["ENCRYPTION_KEY"] != "generated" {
		t.Errorf("secret keys = %+v", s.Secrets)
	}
	// The container is Differently's own; the chart's bundled copy is off.
	if strings.Contains(text, "the chart bundles") {
		t.Errorf("the page calls the container the chart's:\n%s", text)
	}

	// What the planner objects to is refused in its words, and not written.
	before := read(t, file)
	for _, bad := range []struct {
		path  []string
		value any
		want  string
	}{
		{[]string{"inputs", "colour"}, "blue", "the chart asks for no such input"},
		{[]string{"needs", "database", "provider"}, "container", "evaluation profile only"},
		{[]string{"needs", "database", "existing"}, "secret:notes-db", "never read back"},
		{[]string{"needs", "database", "existing"}, "mysql://root:hunter2@db:3306/notes", "credential reference"},
		{[]string{"needs", "cache", "provider"}, "managed", "no need"},
		{[]string{"secrets", "SMTP_PASS"}, "env:SMTP_PASS", "the chart reads no such key"},
		{[]string{"profile"}, "huge", "profile is one of"},
		{[]string{"namespace"}, "other", "not a setting this page changes"},
	} {
		code, text, _ := setStack(t, c, base, "notes", st, bad.path, bad.value)
		if code != 400 || !strings.Contains(text, bad.want) || strings.Contains(text, "hunter2") || read(t, file) != before {
			t.Errorf("%v = %v: status %d %s", bad.path, bad.value, code, text)
		}
	}

	// The evaluation profile runs the database as Differently's container.
	code, text, st := setStack(t, c, base, "notes", st, []string{"profile"}, "evaluation")
	if code != 200 {
		t.Fatalf("set profile: %d %s", code, text)
	}
	db = needOf(t, st.Stacks[0], "database")
	if db.How != chart.Container || db.State != needProvided || db.ProviderDefault != chart.Container || !strings.Contains(db.Summary, "container Differently runs") || !strings.Contains(db.Reason, "bundled copy stays switched off") {
		t.Errorf("database on evaluation = %+v", db)
	}
	// One the person runs, by reference; the answer to the chart's question.
	if code, text, st = setStack(t, c, base, "notes", st, []string{"needs", "database", "existing"}, "env:NOTES_DATABASE_URL"); code != 200 {
		t.Fatalf("set existing: %d %s", code, text)
	}
	if db = needOf(t, st.Stacks[0], "database"); db.How != chart.Existing || db.State != needProvided || db.Existing != "env:NOTES_DATABASE_URL" {
		t.Errorf("an existing database = %+v", db)
	}
	if code, text, st = setStack(t, c, base, "notes", st, []string{"inputs", "address"}, "notes.acme.com"); code != 200 || st.Stacks[0].Inputs[0].Value != "notes.acme.com" {
		t.Fatalf("set address: %d %s", code, text)
	}
	// What was written is a file the loader takes.
	if _, err := manifest.Load(file); err != nil {
		t.Errorf("the file the page wrote does not load: %v\n%s", err, read(t, file))
	}
}

// A stack is named by the setup file's own rule, and added by its chart's
// address; a credential is a reference or it is refused, unseen.
func TestAStackIsNamedAndAddedByTheLoadersRules(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	dir := notesChart(t)
	c, base, file := stackConsole(t, strings.Replace(notesTargets, "  notes:", "  Open.Work:", 1)+dir+"\n", nil)
	st, _ := getStacks(t, c, base)
	_, loadErr := manifest.Load(file)
	const rule = "lower-case letters, digits and hyphens, starting with a letter and ending with a letter or digit, 2 to 40 characters"
	if loadErr == nil || !strings.Contains(loadErr.Error(), rule) || !strings.Contains(st.Stacks[0].Problem, rule) {
		t.Fatalf("the page says %q, the loader %v", st.Stacks[0].Problem, loadErr)
	}

	add := func(v change) (int, string) {
		v["digest"] = st.Digest
		var out struct{ State consoleStacksState }
		code, text := postStack(t, c, base+"/local/stacks/add", v, &out)
		if code == 200 {
			st = out.State
		}
		return code, text
	}
	before := read(t, file)
	for _, bad := range []struct {
		v    change
		want string
	}{
		{change{"name": "Notes_2", "release": dir, "target": "aws-prod"}, rule},
		{change{"name": strings.Repeat("n", 41), "release": dir, "target": "aws-prod"}, rule},
		{change{"name": "notes", "release": "oci://registry.example.com/charts/notes", "target": "aws-prod"}, "which chart version"},
		{change{"name": "notes", "release": dir, "target": "nowhere"}, "aws-prod"},
		{change{"name": "notes", "release": dir, "target": "aws-prod", "registry": change{"username": "me", "password": "hunter2"}}, "credential reference"},
	} {
		code, text := add(bad.v)
		if code != 400 || !strings.Contains(text, bad.want) || strings.Contains(text, "hunter2") || read(t, file) != before {
			t.Errorf("add %v: status %d %s", bad.v, code, text)
		}
	}
	if code, text := add(change{"name": "notes", "release": dir, "target": "aws-prod"}); code != 200 {
		t.Fatalf("add: %d %s", code, text)
	}
	var notes consoleStackView
	for _, s := range st.Stacks {
		if s.Name == "notes" {
			notes = s
		}
	}
	// The new entry is read through its chart at once: the profile is the
	// one thing the planner still asks for beside the address.
	if notes.Chart == nil || !notes.Chart.Met || len(notes.Needs) != 1 || len(notes.Problems) != 1 || !strings.Contains(notes.Problems[0], "profile: choose one of evaluation, production, small") {
		t.Errorf("the added stack = %+v", notes)
	}
	if got := read(t, file); !strings.Contains(got, "  notes:\n    release: "+dir+"\n    target: aws-prod\n") {
		t.Errorf("after adding:\n%s", got)
	}
	if code, text := add(change{"name": "notes", "release": dir, "target": "aws-prod"}); code != 400 || !strings.Contains(text, "already has a stack") {
		t.Errorf("adding it twice: %d %s", code, text)
	}
	st.Digest = "stale"
	if code, _ := add(change{"name": "more", "release": dir, "target": "aws-prod"}); code != http.StatusConflict {
		t.Errorf("a stale add: status %d", code)
	}
}

// consoleReview is the page's review of one stack.
func consoleReview(t *testing.T, c *http.Client, base, stack string) consoleStackPlan {
	t.Helper()
	var p consoleStackPlan
	if code, text := postStack(t, c, base+"/local/stacks/plan", change{"stack": stack}, &p); code != 200 {
		t.Fatalf("plan: %d %s", code, text)
	}
	return p
}

// The page's review is what differently diff prints for the stack, made by
// the same functions; Apply runs that plan, and afterwards both say there
// is nothing to do. A stack diff blocks is blocked on the page for the same
// reasons.
func TestTheConsoleReviewIsWhatDiffPrints(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	c, base, file := stackConsole(t, stackFile(notesChart(t), "    profile: evaluation\n"), nil)

	// Blocked: the chart's question has no answer.
	diff := mustCLI(t, "diff", "-f", file)
	p := consoleReview(t, c, base, "notes")
	if p.Raw == "" || !strings.Contains(diff, p.Raw) || !strings.Contains(p.Raw, "! stack/notes") || len(p.Refusals) == 0 || !strings.Contains(p.Refusals[0].Fix, "inputs.address") {
		t.Fatalf("a blocked stack: the page says\n%s\n%+v\nand diff\n%s", p.Raw, p.Refusals, diff)
	}
	if code, _ := postStack(t, c, base+"/local/stacks/apply", change{"stack": "notes", "plan": p.ID}, nil); code != http.StatusConflict {
		t.Errorf("applying a blocked stack: status %d", code)
	}

	st, _ := getStacks(t, c, base)
	if code, text, _ := setStack(t, c, base, "notes", st, []string{"inputs", "address"}, "notes.acme.com"); code != 200 {
		t.Fatalf("set address: %d %s", code, text)
	}
	diff = mustCLI(t, "diff", "-f", file)
	p = consoleReview(t, c, base, "notes")
	if !strings.Contains(diff, p.Raw) || !strings.HasPrefix(p.Raw, "+ stack/notes\n") || len(p.Refusals) != 0 || len(p.New) == 0 {
		t.Fatalf("a first install: the page says\n%s\nand diff\n%s", p.Raw, diff)
	}
	// Each line of the review is a line diff printed.
	for _, it := range p.New {
		if !strings.Contains(diff, "    "+it.What+"\n") {
			t.Errorf("the review has %q, which diff did not print", it.What)
		}
	}
	if len(f.applied) != 0 {
		t.Fatalf("a review changed the cluster: %v", f.applied)
	}

	// Apply runs the reviewed plan: the steps differently apply runs.
	if code, text := postStack(t, c, base+"/local/stacks/apply", change{"stack": "notes", "plan": "another"}, nil); code != http.StatusConflict {
		t.Errorf("another plan: %d %s", code, text)
	}
	if code, text := postStack(t, c, base+"/local/stacks/apply", change{"stack": "notes", "plan": p.ID}, nil); code != 200 {
		t.Fatalf("apply: %d %s", code, text)
	}
	run := waitRunOf(t, c, base, "notes")
	if run.State != "done" || states(run) != "deploy=done" || f.upgrades != 1 || f.version != "1.4.2" {
		t.Fatalf("apply: %s %s %+v, helm ran %d times", run.State, states(run), run.Stopped, f.upgrades)
	}
	if f.secrets["notes/notes"]["DATABASE_URL"] == "" {
		t.Errorf("the Secret was not written")
	}
	// No secret value reached the page.
	_, text := getStacks(t, c, base)
	for _, v := range f.secrets["notes/notes"] {
		if strings.Contains(text, v) {
			t.Fatalf("a secret value reached the page")
		}
	}
	if p = consoleReview(t, c, base, "notes"); !p.empty() || p.Raw != "" || strings.Contains(mustCLI(t, "diff", "-f", file), "stack/notes") {
		t.Errorf("after applying, there is still work: %+v", p)
	}

	// A failed apply says what Helm said and where it stopped.
	st, _ = getStacks(t, c, base)
	if code, text, _ := setStack(t, c, base, "notes", st, []string{"inputs", "address"}, "notes.example.com"); code != 200 {
		t.Fatalf("set address: %d %s", code, text)
	}
	f.helmFail = "Error: UPGRADE FAILED: timed out"
	p = consoleReview(t, c, base, "notes")
	if len(p.Changes) == 0 || !strings.Contains(mustCLI(t, "diff", "-f", file), p.Raw) {
		t.Fatalf("a change: %+v", p)
	}
	if code, text := postStack(t, c, base+"/local/stacks/apply", change{"stack": "notes", "plan": p.ID}, nil); code != 200 {
		t.Fatalf("apply the change: %d %s", code, text)
	}
	if run = waitRunOf(t, c, base, "notes"); run.State != "failed" || run.Stopped == nil || !strings.Contains(run.Stopped.Problem, "timed out") || run.Stopped.Fix == "" {
		t.Errorf("a failed apply = %+v", run)
	}
}

// OpenWork's example: the form comes from the description beside the setup
// file even while the private chart cannot be pulled, each need is as the
// planner has it, and the review says what differently diff says.
func TestTheOpenWorkExampleReadsTheSameOnThePageAndInDiff(t *testing.T) {
	realServer(t)
	newFakeCluster(t, "lab")
	// No Helm on this machine: nothing can be pulled or rendered.
	toolLook = func(name string) (string, error) {
		if name == "helm" {
			return "", errors.New("not found")
		}
		return "/tool/" + name, nil
	}
	runInstallCommand = func(context.Context, []byte, string, ...string) ([]byte, error) {
		return nil, errors.New("helm: executable file not found")
	}
	t.Setenv("OPENWORK_REGISTRY_USERNAME", "octocat")
	t.Setenv("OPENWORK_REGISTRY_TOKEN", "a-token-for-the-test")
	dir := t.TempDir()
	for _, name := range []string{"differently.yaml", "stack.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, name), mustRead(t, filepath.Join("../../examples/stacks/openwork", name)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "differently.yaml")
	a, base := startLocalConsole(t, settings{})
	a.setupFile = file
	c := signedIn(t, a, base)

	st, text := getStacks(t, c, base)
	if len(st.Stacks) != 1 || st.Stacks[0].Problem != "" {
		t.Fatalf("stacks = %+v", st)
	}
	s := st.Stacks[0]
	if strings.Contains(text, "a-token-for-the-test") {
		t.Fatalf("a credential reached the page")
	}
	if s.Chart == nil || s.Chart.Problem == "" || s.Chart.Met {
		t.Errorf("the chart cannot be pulled here, and the page says %+v", s.Chart)
	}

	// The same description, planned the way diff plans it.
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	d, err := chart.Parse(mustRead(t, filepath.Join(dir, "stack.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	dep := d.Plan("openwork", m.Stacks["openwork"])
	if len(s.Needs) != len(dep.Needs) || len(s.Needs) != 3 {
		t.Fatalf("the page has %d needs, the planner %d", len(s.Needs), len(dep.Needs))
	}
	for _, n := range dep.Needs {
		if got := needOf(t, s, n.Name); got.How != n.How || got.Type != n.Type {
			t.Errorf("need %s: the page says %s %s, the planner %s %s", n.Name, got.Type, got.How, n.Type, n.How)
		}
	}
	if db := needOf(t, s, "database"); db.State != needProvided || !strings.Contains(db.Summary, "Cloud SQL for MySQL 8.4") {
		t.Errorf("database = %+v", db)
	}
	if cache := needOf(t, s, "cache"); cache.State != needUnused || !cache.Optional {
		t.Errorf("cache = %+v", cache)
	}
	if sb := needOf(t, s, "sandboxes"); sb.How != chart.Provided || sb.Summary == "" {
		t.Errorf("sandboxes = %+v", sb)
	}
	eff := d.With(dep.Parts)
	if len(s.Inputs) != len(eff.Inputs) || len(s.Parts) != 5 {
		t.Fatalf("inputs %v, parts %v", s.Inputs, s.Parts)
	}
	for _, part := range s.Parts {
		if !part.On || part.Description == "" {
			t.Errorf("part = %+v", part)
		}
	}
	var keys int
	for _, secret := range dep.AllSecrets() {
		keys += len(secret.Keys)
	}
	if len(s.Secrets) != keys || len(s.Problems) != len(dep.Problems) {
		t.Errorf("keys %d and %d, problems %v and %v", len(s.Secrets), keys, s.Problems, dep.Problems)
	}

	// The runner connection is editable even while registry access is missing.
	if code, msg, updated := setStack(t, c, base, "openwork", st, []string{"needs", "sandboxes", "template"}, "team-computers"); code != 200 || needOf(t, updated.Stacks[0], "sandboxes").Sandbox["template"] != "team-computers" {
		t.Fatalf("editing runner template: %d %s", code, msg)
	}
	// Start from the small install to check the gateway can also be enabled
	// from the page and adds exactly its two keys to the main Secret.
	small := mustRead(t, "../../examples/stacks/openwork/install/accept/differently.yaml")
	smallWithDescription := strings.Replace(string(small), "    release:", "    description: ./stack.yaml\n    release:", 1)
	if err := os.WriteFile(file, []byte(smallWithDescription), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ = getStacks(t, c, base)
	initialKeys := len(st.Stacks[0].Secrets)
	if len(st.Stacks[0].Inputs) != 2 || st.Stacks[0].Inputs[0].Name != "address" || st.Stacks[0].Inputs[1].Name != "adminEmail" || st.Stacks[0].Inputs[1].Help == "" {
		t.Errorf("inputs = %+v", st.Stacks[0].Inputs)
	}
	code, text, st := setStack(t, c, base, "openwork", st, []string{"parts"}, []string{"gateway"})
	if code != 200 || len(st.Stacks[0].Secrets) != initialKeys+2 {
		t.Fatalf("turning the gateway on: %d %s", code, text)
	}
	if code, text, st = setStack(t, c, base, "openwork", st, []string{"needs", "cache", "existing"}, "env:OPENWORK_REDIS_URL"); code != 200 {
		t.Fatalf("an existing cache: %d %s", code, text)
	}
	if cache := needOf(t, st.Stacks[0], "cache"); cache.State != needProvided || cache.How != chart.Existing {
		t.Errorf("cache = %+v", cache)
	}

	// The review is diff's own answer, here that Helm is missing.
	diff := mustCLI(t, "diff", "-f", file)
	p := consoleReview(t, c, base, "openwork")
	if p.Raw == "" || !strings.Contains(diff, p.Raw) || len(p.Refusals) == 0 || !strings.Contains(p.Raw, "helm is not installed") {
		t.Errorf("the page says\n%s\nand diff\n%s", p.Raw, diff)
	}
}

// A stack's name is held to the rule apply holds it to: the page says what
// is wrong with another and writes nothing under it.
func TestStacksPageHoldsNamesToApplysRule(t *testing.T) {
	for _, name := range []string{"Open_Work", "open.work", "a", "x" + strings.Repeat("y", 40), "open-"} {
		c, base, file := stackConsole(t, strings.Replace(stackSetup, "  openwork:", "  "+name+":", 1), nil)
		st, _ := getStacks(t, c, base)
		if len(st.Stacks) != 1 || !strings.Contains(st.Stacks[0].Problem, "is not a name Kubernetes takes") || !strings.Contains(st.Stacks[0].Problem, "lower-case") {
			t.Errorf("%s: stack = %+v", name, st.Stacks)
			continue
		}
		before := read(t, file)
		if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"profile"}, "value": "small"}), nil); code == 200 || read(t, file) != before {
			t.Errorf("%s: a change was written: %d %s", name, code, text)
		}
		var p consoleStackPlan
		if code, _ := postStack(t, c, base+"/local/stacks/plan", change{"stack": name}, &p); code != 200 || len(p.Refusals) == 0 || !strings.Contains(p.Refusals[0].Fix, "lower-case") {
			t.Errorf("%s: plan = %d %+v", name, code, p.Refusals)
		}
	}
	if manifest.StackNameProblem("openwork-eu2") != "" || manifest.StackNameProblem("x"+strings.Repeat("y", 39)) != "" {
		t.Error("a valid name was refused")
	}
}

func TestConsoleReviewsSandboxNeedAgainstItsConnection(t *testing.T) {
	needHelm(t)
	server := realServer(t)
	newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), withRunner))
	a, base := startLocalConsole(t, settings{URL: server.BaseURL, APIKey: server.APIKey})
	a.setupFile = file
	c := signedIn(t, a, base)
	p := consoleReview(t, c, base, "notes")
	if !strings.Contains(p.Raw, "this installation has no template python") {
		t.Fatalf("review before the template exists: %s", p.Raw)
	}
	// The stack page deploys one application. Creating a template is a
	// separate installation change, even when the same file declares it.
	mustCLI(t, "apply", "-f", setup(t, "version: 2\ninstallation: acme\n"+pythonTemplate))
	p = consoleReview(t, c, base, "notes")
	if len(p.Refusals) != 0 || !strings.Contains(p.Raw, "stack-notes-sandboxes") {
		t.Fatalf("review with the template: %s", p.Raw)
	}
}

func TestConsoleSavesAnExistingBucketByReference(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	c, base, file := stackConsole(t, stackFile(notesWithFiles(t), evaluation), nil)
	state, _ := getStacks(t, c, base)
	bucket := change{"endpoint": "https://s3.example.test", "bucket": "notes-files", "region": "us-east-1",
		"pathStyle": true, "accessKey": "env:FILES_ID", "secretKey": "file:/run/secrets/files"}
	path := []string{"needs", "files", "existing"}
	code, text, state := setStack(t, c, base, "notes", state, path, bucket)
	if code != 200 {
		t.Fatalf("set existing bucket: %d %s", code, text)
	}
	files := needOf(t, state.Stacks[0], "files")
	if files.How != chart.Existing || files.Bucket == nil || !files.Bucket.PathStyle || files.Bucket.SecretKey != bucket["secretKey"] {
		t.Fatalf("bucket on the page: %+v", files)
	}
	before := read(t, file)
	bucket["secretKey"] = "inline-secret-for-test"
	code, text, _ = setStack(t, c, base, "notes", state, path, bucket)
	if code != 400 || strings.Contains(text, "inline-secret-for-test") || read(t, file) != before {
		t.Fatalf("invalid credential was saved or echoed: %d", code)
	}
}

// A bucket the application reaches with the cloud's identity is one
// Differently creates: the page offers neither a container nor one already
// run, even in the evaluation profile, and refuses an existing one.
func TestConsoleOffersOnlyTheCloudsBucketForIdentity(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	c, base, file := stackConsole(t, stackFile(notesWithIdentityBucket(t), evaluation), nil)
	state, _ := getStacks(t, c, base)
	files := needOf(t, state.Stacks[0], "files")
	if files.Access != chart.AccessIdentity || strings.Join(files.Providers, " ") != chart.Managed || files.ProviderDefault != chart.Managed || files.How != chart.Managed {
		t.Fatalf("an identity bucket on the page: %+v", files)
	}
	before := read(t, file)
	bucket := change{"endpoint": "https://s3.example.test", "bucket": "notes-files", "accessKey": "env:FILES_ID", "secretKey": "env:FILES_SECRET"}
	code, text, state := setStack(t, c, base, "notes", state, []string{"needs", "files", "existing"}, bucket)
	if code != 400 || !strings.Contains(text, "cloud's identity") || read(t, file) != before {
		t.Fatalf("an existing bucket for identity: %d %s", code, text)
	}
	if code, text, _ = setStack(t, c, base, "notes", state, []string{"needs", "files", "provider"}, chart.Container); code != 400 || read(t, file) != before {
		t.Fatalf("a container for identity: %d %s", code, text)
	}
}

func TestConsoleConcurrentEditsCannotOverwriteAnAcceptedChange(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "differently.yaml")
	base := "version: 2\ninstallation: team\n# " + strings.Repeat("notes ", 32768) + "\nstacks: {web: {release: ./app}}\n"
	if err := os.WriteFile(file, []byte(base), 0600); err != nil {
		t.Fatal(err)
	}
	digest := fileDigest([]byte(base))
	const writers = 12
	start := make(chan struct{})
	result := make(chan error, writers)
	for i := range writers {
		doc, err := readStackDoc(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := yamlSet(doc.top(), []string{"stacks", "web", "profile"}, fmt.Sprintf("edited-%d", i)); err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			_, err := writeStackDoc(doc, digest)
			result <- err
		}()
	}
	close(start)
	winners := 0
	for range writers {
		err := <-result
		if err == nil {
			winners++
			continue
		}
		if !errors.Is(err, errStackFileChanged) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d edits accepted against one file version, want one", winners)
	}
}

func TestStackEditConflictsWhileAnotherConsoleHoldsTheDirectory(t *testing.T) {
	dir := t.TempDir()
	lock, err := lockfile.AcquireDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	probe, err := lockfile.AcquireDir(dir)
	if err == nil {
		probe.Close()
		t.Skip("directory locks are unavailable on this platform")
	}
	if !errors.Is(err, lockfile.ErrLocked) {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "differently.yaml")
	raw := []byte("version: 2\ninstallation: team\nstacks: {}\n")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = addConsoleStack(file, "web", fileDigest(raw), map[string]any{"release": "./app"})
	if !errors.Is(err, errStackFileChanged) {
		t.Fatalf("adding a stack while its setup directory is locked: %v", err)
	}
	after, err := os.ReadFile(file)
	if err != nil || string(after) != string(raw) {
		t.Fatal("a refused edit changed the setup file")
	}
}
