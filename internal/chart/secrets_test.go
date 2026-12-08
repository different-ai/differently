package chart

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
)

// A description with a part that keeps a Secret of its own and has a
// sandboxes need, as the notes example's runner does.
const withWorker = `
release: notes
secret:
  value: secret.existingSecret
  keys:
    SESSION_SECRET: {generate: 32-bytes, rotate: restart}
needs:
  sandboxes: {type: sandboxes, optional: true}
values:
  worker.differently.url: {need: sandboxes, field: url}
  worker.differently.project: {need: sandboxes, field: project}
secrets:
  worker:
    value: worker.existingSecret
    also: [worker.keySecret]
    keys:
      DIFFERENTLY_API_KEY: {need: sandboxes, field: key}
      WORKER_TOKEN: {generate: 32-bytes, rotate: restart}
      LICENSE: {description: The worker's licence.}
update:
  from: ">=1.0.0"
`

func TestNamedSecretsAndSandboxesFieldsAreValidated(t *testing.T) {
	d, err := Parse([]byte(withWorker))
	if err != nil {
		t.Fatal(err)
	}
	if bad := d.Validate("1.4.2"); len(bad) != 0 {
		t.Fatalf("a good description has problems: %v", bad)
	}
	for _, tc := range []struct{ name, from, to, says string }{
		{"a key in a chart value", "worker.differently.project: {need: sandboxes, field: project}", "worker.key: {need: sandboxes, field: key}", "a sandboxes need's key is a secret"},
		{"no field", "{need: sandboxes, field: key}", "{need: sandboxes}", "say which part of the sandboxes need it takes"},
		{"a database's field", "field: project}", "field: host}", "a sandboxes need gives url, key, organization, project or template, not host"},
		{"a Secret with no chart value", "    value: worker.existingSecret\n", "", "secrets.worker.value: name the chart value"},
		{"a Secret with no keys", "    keys:\n      DIFFERENTLY_API_KEY: {need: sandboxes, field: key}\n      WORKER_TOKEN: {generate: 32-bytes, rotate: restart}\n      LICENSE: {description: The worker's licence.}\n", "", "secrets.worker.keys: list the keys"},
		{"a name Differently uses", "  worker:\n", "  pull:\n", "secrets.pull: Differently writes a Secret of its own under that name"},
		{"a name Kubernetes would not take", "  worker:\n", "  Worker_1:\n", "secrets.Worker_1: name it in lower-case letters"},
		{"a key in two Secrets", "WORKER_TOKEN:", "SESSION_SECRET:", "secrets.worker.keys.SESSION_SECRET: secret lists the same key; a key belongs to one Secret"},
		{"an unused sandboxes need", "      DIFFERENTLY_API_KEY: {need: sandboxes, field: key}\n", "", "needs.sandboxes: no Secret key takes its key"},
		{"a bad path", "[worker.keySecret]", `["worker key"]`, `secrets.worker: "worker key" is not a chart value path`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(withWorker, tc.from) {
				t.Fatalf("the description has no %q to change", tc.from)
			}
			d, err := Parse([]byte(strings.Replace(withWorker, tc.from, tc.to, 1)))
			if err != nil {
				t.Fatal(err)
			}
			if bad := strings.Join(d.Validate("1.4.2"), "\n"); !strings.Contains(bad, tc.says) {
				t.Errorf("want a problem saying %q, got:\n%s", tc.says, bad)
			}
		})
	}
	// Only a sandboxes need gives a key.
	d, _ = Parse([]byte(strings.Replace(withWorker, "{type: sandboxes, optional: true}", "{type: redis, optional: true}", 1)))
	if bad := strings.Join(d.Validate("1.4.2"), "\n"); !strings.Contains(bad, "only a sandboxes need gives key; sandboxes is redis") {
		t.Errorf("a redis need gave a key:\n%s", bad)
	}
}

func TestPlanGivesEachSecretItsNameAndAnOptionalSandboxesNeedIsLeftOut(t *testing.T) {
	d, err := Parse([]byte(withWorker))
	if err != nil {
		t.Fatal(err)
	}
	// Not asked for: the need is unused, and nothing is refused.
	p := d.Plan("notes", stackFrom(t, "release: ./notes\ncontext: lab\nsecrets: {LICENSE: \"env:LICENSE\"}\n"), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	if len(p.Needs) != 1 || p.Needs[0].How != Unused {
		t.Fatalf("needs = %+v, want the optional sandboxes need unused", p.Needs)
	}
	if value(p, "worker.existingSecret") != "notes-worker" || value(p, "worker.keySecret") != "notes-worker" || value(p, "secret.existingSecret") != "notes" {
		t.Errorf("the chart is not given each Secret's name: %+v", p.Values)
	}
	if value(p, "worker.differently.url") != nil {
		t.Errorf("an unused need set a chart value")
	}
	if len(p.Secrets) != 1 || p.Secrets[0].Name != "notes-worker" || len(p.Secrets[0].Keys) != 3 {
		t.Fatalf("secrets = %+v", p.Secrets)
	}
	from := map[string]string{}
	for _, k := range p.Secrets[0].Keys {
		from[k.Key] = k.From
	}
	if from["DIFFERENTLY_API_KEY"] != Empty || from["WORKER_TOKEN"] != Generated || from["LICENSE"] != Supplied {
		t.Errorf("keys come from %v", from)
	}

	// Asked for: this installation provides it, and the stack may say where.
	p = d.Plan("notes", stackFrom(t, "release: ./notes\ncontext: lab\nsecrets: {LICENSE: \"env:LICENSE\"}\nneeds:\n  sandboxes: {organization: acme, project: notes-prod, template: python, url: \"https://differently.acme.com\"}\n"), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	if p.Needs[0].How != Provided || p.Needs[0].Settings.Project != "notes-prod" {
		t.Errorf("needs = %+v", p.Needs)
	}
	if value(p, "worker.differently.project") != "need:sandboxes.project" {
		t.Errorf("worker.differently.project = %v", value(p, "worker.differently.project"))
	}
	// The key is a Secret key and never a chart value.
	connections := map[string]Connection{"sandboxes": {URL: "https://differently.acme.com", Key: "dk_the-key", Organization: "org_1", Project: "prj_1", Template: "python"}}
	values, err := p.HelmValues(connections)
	if err != nil {
		t.Fatal(err)
	}
	if got := values["worker"].(map[string]any)["differently"].(map[string]any)["project"]; got != "prj_1" {
		t.Errorf("worker.differently.project = %v", got)
	}
	data, changed, err := SecretData(p.Secrets[0].Keys, nil, connections, func(string) (string, error) { return "licence", nil })
	if err != nil {
		t.Fatal(err)
	}
	if string(data["DIFFERENTLY_API_KEY"]) != "dk_the-key" || len(changed) != 3 {
		t.Errorf("the worker's Secret = %d keys, changed %v", len(data), changed)
	}

	for _, tc := range []struct{ stack, says string }{
		{"needs:\n  sandboxes: {provider: managed}\n", "sandboxes come from this installation"},
		{"needs:\n  sandboxes: {existing: \"env:KEY\"}\n", "sandboxes come from this installation"},
		{"needs:\n  sandboxes: {url: differently.acme.com}\n", "needs.sandboxes.url: give the address the application's pods reach"},
		{"needs:\n  sandboxes: {project: \"a b\"}\n", `needs.sandboxes.project: "a b" is not a name`},
		{"values: {worker.existingSecret: mine}\n", "values.worker.existingSecret: Differently sets this (the name of the Secret notes-worker)"},
	} {
		p := d.Plan("notes", stackFrom(t, "release: ./notes\ncontext: lab\nsecrets: {LICENSE: \"env:LICENSE\"}\n"+tc.stack), platform.Cluster)
		if got := strings.Join(p.Problems, "\n"); !strings.Contains(got, tc.says) {
			t.Errorf("%q: want a problem saying %q, got:\n%s", tc.stack, tc.says, got)
		}
	}
}

// The check reads each described Secret the way it reads the main one, on
// the example chart with the real Helm.
func TestTheCheckVerifiesEverySecret(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
	for _, tc := range []struct{ name, file, from, to, says string }{
		{"a listed key no pod reads", "stack.yaml", "RUNNER_TOKEN: {generate: 32-bytes, rotate: restart}", "RUNNER_TOKEN: {generate: 32-bytes, rotate: restart}\n          RUNNER_SPARE: {generate: 32-bytes, rotate: restart}",
			"no pod reads RUNNER_SPARE from the Secret named in runner.existingSecret"},
		{"a key the description does not list", "stack.yaml", "          RUNNER_TOKEN: {generate: 32-bytes, rotate: restart}\n", "",
			"Deployment check-runner reads RUNNER_TOKEN from the Secret named in runner.existingSecret and secrets.runner.keys does not list it"},
		{"a Secret nobody describes", "templates/runner.yaml", `name: {{ required "runner.existingSecret is required" $.Values.runner.existingSecret | quote }}`, `name: runner-own`,
			"Deployment check-runner must read Secret runner-own, which the chart does not create and the description does not describe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "notes")
			if err := os.CopyFS(dir, os.DirFS("../../examples/stacks/notes")); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, tc.file)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), tc.from) {
				t.Fatalf("%s has no %q to change", tc.file, tc.from)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(b), tc.from, tc.to, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			r, err := Check(context.Background(), Options{Dir: dir, Render: Helm})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(r.Items[0].Problems, "\n"); r.Items[0].Status != NotMet || !strings.Contains(got, tc.says) {
				t.Errorf("item 1 is %s; want a problem saying %q, got:\n%s", r.Items[0].Status, tc.says, got)
			}
		})
	}
}
