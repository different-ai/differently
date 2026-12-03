package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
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
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		_, text := body(t)(c.Get(base + "/local/stacks/run?stack=openwork"))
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

// A build that does not deploy stacks yet still shows the file and writes
// choices to it; review says so and what to do.
func TestStacksPageWithoutAnEngine(t *testing.T) {
	c, base, file := stackConsole(t, stackSetup, pendingStackEngine{})
	st, _ := getStacks(t, c, base)
	s := st.Stacks[0]
	if s.Note == "" || s.Sample || len(s.Needs) != 1 || s.Needs[0].Role != "database" {
		t.Fatalf("stack = %+v", s)
	}
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"profile"}, "value": "small"}), nil); code != 200 || !strings.Contains(read(t, file), "profile: small") {
		t.Errorf("set profile: %d %s", code, text)
	}
	var p consoleStackPlan
	if code, _ := postStack(t, c, base+"/local/stacks/plan", change{"stack": "openwork"}, &p); code != 200 || len(p.Refusals) != 1 || p.Refusals[0].Fix == "" {
		t.Errorf("plan = %d %+v", code, p)
	}

	// No installation open, and a stack in its own file of a setup folder.
	dir := t.TempDir()
	root := filepath.Join(dir, "differently.yaml")
	os.WriteFile(root, []byte("version: 2\ntargets:\n  t: {cloud: gcp, account: p, location: us-central1}\n"), 0o600)
	os.MkdirAll(filepath.Join(dir, "stacks"), 0o755)
	own := filepath.Join(dir, "stacks", "openwork.yaml")
	os.WriteFile(own, []byte("release: oci://example/chart\nversion: 1.0.0\ntarget: t\nprofile: small\n"), 0o600)
	f, err := readConsoleStacks(root)
	if err != nil || len(f.Stacks) != 1 || f.Stacks[0].File != own || f.Stacks[0].Target != "t" {
		t.Fatalf("setup folder = %+v, %v", f, err)
	}
	if _, err := editConsoleStack(root, "openwork", f.Stacks[0].Digest, func(n *yaml.Node) error { return yamlSet(n, []string{"profile"}, "production") }); err != nil || !strings.Contains(read(t, own), "profile: production") {
		t.Errorf("edit in a setup folder: %v\n%s", err, read(t, own))
	}
}

// The default engine names the real recipe behind each need, offline, and
// previews what it creates; nothing can be applied from the preview.
func TestStacksPageShowsTheRealRecipes(t *testing.T) {
	c, base, file := stackConsole(t, stackSetup, nil)
	st, _ := getStacks(t, c, base)
	s := st.Stacks[0]
	if len(s.Needs) != 2 || s.Sample || s.Note == "" {
		t.Fatalf("stack = %+v", s)
	}
	db, cache := s.Needs[0], s.Needs[1]
	if db.Problem != "" || !strings.Contains(db.Summary, "Amazon RDS for MySQL 8.4") || !strings.Contains(db.Summary, "30 days") || db.Reason == "" || len(db.Fixed) == 0 || db.ProviderDefault != "managed" {
		t.Errorf("database = %+v", db)
	}
	var days consoleStackOverride
	for _, o := range db.Overrides {
		if o.Name == "backupDays" {
			days = o
		}
	}
	if !days.Set || days.Type != "integer" || days.Max == 0 || fmt.Sprint(days.Value) != "30" || fmt.Sprint(days.Default) == "30" {
		t.Errorf("backupDays = %+v", days)
	}
	if cache.Problem != "" || cache.Summary == "" || len(cache.Overrides) == 0 {
		t.Errorf("cache = %+v", cache)
	}
	// An override goes through the recipe's own limits, and the profile's value is not written.
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"needs", "database", "backupDays"}, "value": 4000}), nil); code != 400 {
		t.Errorf("out of range: %d %s", code, text)
	}
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st, change{"path": []string{"needs", "database", "backupDays"}, "value": days.Default}), nil); code != 200 || strings.Contains(read(t, file), "backupDays") {
		t.Errorf("back to the profile's value: %d %s\n%s", code, text, read(t, file))
	}
	var p consoleStackPlan
	if code, text := postStack(t, c, base+"/local/stacks/plan", change{"stack": "openwork"}, &p); code != 200 || len(p.New) == 0 || len(p.Refusals) != 1 || !strings.Contains(p.Raw, "aws_db_instance") {
		t.Fatalf("preview: %d %s", code, text)
	}
	if code, _ := postStack(t, c, base+"/local/stacks/apply", change{"stack": "openwork", "plan": p.ID, "understood": true}, nil); code != http.StatusConflict {
		t.Errorf("applying a preview: status %d", code)
	}
}

// A stack's name is held to the rule apply holds it to: the page says what
// is wrong with another and writes nothing under it.
func TestStacksPageHoldsNamesToApplysRule(t *testing.T) {
	for _, name := range []string{"Open_Work", "open.work", "a", "x" + strings.Repeat("y", 40), "open-"} {
		c, base, file := stackConsole(t, strings.Replace(stackSetup, "  openwork:", "  "+name+":", 1), nil)
		st, _ := getStacks(t, c, base)
		if len(st.Stacks) != 1 || !strings.Contains(st.Stacks[0].Problem, "is not a stack's name") || !strings.Contains(st.Stacks[0].Problem, "lower-case") {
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
	if !stackName.MatchString("openwork-eu2") || !stackName.MatchString("x"+strings.Repeat("y", 39)) {
		t.Error("a valid name was refused")
	}
}
