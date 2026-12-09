package manifest

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const sample = `# The acme installation.
version: 2
installation: acme
templates:
  python:
    images: {opensandbox: registry.acme.dev/python:3.12, daytona: python-312}
pools:
  # The external overflow.
  daytona:
    trust: external
    adapter: daytona
    credentials: secret:daytona
  opensandbox:
    adapter: opensandbox
    trust: private
    config: {endpoint: http://opensandbox:8080}
    credentials: env:OPENSANDBOX_API_KEY
policy:
  external: overflow
server:
  publicURL: https://sandboxes.acme.dev
  store: {driver: postgres}
targets:
  gcp-prod: {cloud: gcp, account: acme-prod, location: us-central1}
stacks:
  notes:
    target: gcp-prod
    release: ./charts/notes
    profile: small
    inputs: {address: notes.acme.dev}
    needs:
      database: {existing: env:NOTES_DATABASE_URL}
    values: {ingress.className: nginx}
organizations:
  research:
    quota: {maxActiveSandboxes: 50}
    projects:
      notebooks: {quota: {maxActiveSandboxes: 10}}
classifications:
  internal: {description: May overflow., external: overflow}
profiles:
  small: {resources: {cpu: 1, memoryMiB: 1024, diskGiB: 5}}
`

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func load(t *testing.T, path string) *Manifest {
	t.Helper()
	m, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// same compares two models, ignoring where things were defined.
func same(t *testing.T, a, b *Manifest) {
	t.Helper()
	x, _ := Marshal(a)
	y, _ := Marshal(b)
	if string(x) != string(y) {
		t.Fatalf("models differ:\n%s\n---\n%s", x, y)
	}
	if d := Diff(a, b); len(d) != 0 {
		t.Fatalf("diff not empty: %v", d)
	}
}

func TestLoadSingleFile(t *testing.T) {
	dir := t.TempDir()
	m := load(t, write(t, dir, FileName, sample))
	if m.Installation != "acme" || m.Layout != "file" {
		t.Fatalf("got %+v", m)
	}
	p := m.Pools["daytona"]
	if p.Name != "daytona" || p.Credentials.Secret != "daytona" {
		t.Fatalf("pool: %+v", p)
	}
	if m.Organizations["research"].Projects["notebooks"].Name != "notebooks" {
		t.Fatal("project name not filled from the key")
	}
	if got := m.Sources["pool/daytona"].String(); got != filepath.Join(dir, FileName)+":9" {
		t.Fatalf("source %s", got)
	}
	if string(m.PoolKeys["daytona"]["credentials"]) != `{"secret":"daytona"}` {
		t.Fatalf("pool keys: %s", m.PoolKeys["daytona"]["credentials"])
	}
}

func TestSplitJoinLossless(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, FileName, sample)
	before := load(t, root)

	files, err := Split(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 9 {
		t.Fatalf("wrote %v", files)
	}
	for _, f := range []string{"pools/daytona.yaml", "policy.yaml", "organizations/research.yaml", "targets/gcp-prod.yaml", "stacks/notes.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "pools/daytona.yaml"))
	if !strings.Contains(string(b), "# The external overflow.") || !strings.Contains(string(b), "adapter: daytona\ntrust: external\n") {
		t.Fatalf("pool file lost its comment or order:\n%s", b)
	}
	split := load(t, dir)
	if split.Layout != "folder" {
		t.Fatal("layout")
	}
	same(t, before, split)
	if changed, err := Format(dir, true); err != nil || len(changed) != 0 {
		t.Fatalf("split output is not canonical: %v %v", changed, err)
	}

	if _, err := Join(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pools")); !os.IsNotExist(err) {
		t.Fatal("pools/ left behind")
	}
	joined := load(t, root)
	same(t, before, joined)
	b, _ = os.ReadFile(root)
	if !strings.Contains(string(b), "# The external overflow.") {
		t.Fatalf("join lost a comment:\n%s", b)
	}
	if changed, _ := Format(dir, true); len(changed) != 0 {
		t.Fatalf("join output is not canonical: %v", changed)
	}
}

func TestFormatIdempotent(t *testing.T) {
	dir := t.TempDir()
	root := write(t, dir, FileName, sample)
	changed, err := Format(dir, true)
	if err != nil || len(changed) != 1 {
		t.Fatalf("check: %v %v", changed, err)
	}
	if b, _ := os.ReadFile(root); string(b) != sample {
		t.Fatal("--check wrote")
	}
	if _, err := Format(dir, false); err != nil {
		t.Fatal(err)
	}
	once, _ := os.ReadFile(root)
	if changed, _ := Format(dir, false); len(changed) != 0 {
		t.Fatalf("second fmt changed %v", changed)
	}
	twice, _ := os.ReadFile(root)
	if string(once) != string(twice) {
		t.Fatal("not idempotent")
	}
	s := string(once)
	order := []string{"version:", "installation:", "server:", "classifications:", "profiles:", "targets:", "pools:", "policy:", "templates:", "organizations:", "stacks:"}
	last := -1
	for _, k := range order {
		i := strings.Index(s, "\n"+k)
		if k == "version:" {
			i = strings.Index(s, k)
		}
		if i <= last {
			t.Fatalf("%s out of order:\n%s", k, s)
		}
		last = i
	}
	if strings.Index(s, "  daytona:") > strings.Index(s, "  opensandbox:") || !strings.Contains(s, "# The acme installation.") {
		t.Fatalf("pools not sorted or comment lost:\n%s", s)
	}
}

func TestDuplicateDefinition(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, FileName, sample)
	write(t, dir, "pools/daytona.yaml", "adapter: daytona\n")
	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), "pool/daytona is defined twice") || !strings.Contains(err.Error(), FileName+":9") {
		t.Fatalf("got %v", err)
	}
	write(t, dir, "pools/daytona.yaml", "adapter: daytona\n")
	write(t, dir, "policy.yaml", "external: never\n")
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "defined twice") {
		t.Fatalf("policy twice: %v", err)
	}
}

func TestErrorsNameFileAndLine(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"unknown top":   {"version: 2\nbogus: 1\n", "differently.yaml:2: unknown key \"bogus\""},
		"unknown field": {"version: 2\npools:\n  a:\n    adapter: x\n    maxConcurency: 3\n", "differently.yaml:5: unknown field \"maxConcurency\""},
		"wrong type":    {"version: 2\npools:\n  a:\n    adapter: x\n    maxConcurrency: lots\n", "differently.yaml:5: maxConcurrency"},
		"list":          {"version: 2\npools:\n  - name: a\n", "differently.yaml:3: pools is a map keyed by name"},
		"name field":    {"version: 2\npools:\n  a: {name: a, adapter: x}\n", "name is the key"},
		"no version":    {"pools: {}\n", "set version: 2"},
		"bad cred":      {"version: 2\npools:\n  a: {adapter: x, credentials: hunter2}\n", "must be env:NAME"},
		"no adapter":    {"version: 2\npools:\n  a: {trust: private}\n", "pool/a: has no adapter"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, FileName, c.body)
			_, err := Load(dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	dir := t.TempDir()
	write(t, dir, FileName, "version: 2\n")
	write(t, dir, "pools/README.md", "x")
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "only <name>.yaml files") {
		t.Fatalf("stray file: %v", err)
	}
}

func TestDiffIsPerResource(t *testing.T) {
	dir := t.TempDir()
	a := load(t, write(t, dir, FileName, sample))
	b := load(t, write(t, t.TempDir(), FileName, strings.NewReplacer(
		"external: overflow\nserver", "external: never\nserver",
		"templates:\n  python:", "templates:\n  ruby:",
	).Replace(sample)+"  extra: {resources: {cpu: 2}}\n"))
	var got []string
	for _, c := range Diff(a, b) {
		got = append(got, c.String())
	}
	want := []string{"~ policy.external: overflow → never", "+ profile/extra", "+ template/ruby", "- template/python"}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			t.Errorf("missing %q in %q", w, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %q", got)
	}
}

func TestGenerate(t *testing.T) {
	m := load(t, write(t, t.TempDir(), FileName, sample))
	b, err := m.ServerConfigYAML()
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "daytona") || strings.Contains(s, "pools:") || !strings.Contains(s, "publicURL: https://sandboxes.acme.dev") {
		t.Fatalf("server config:\n%s", s)
	}
	h, err := m.HelmValues()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.SplitN(string(h), "\nconfig:", 2)[0], "# Generated") || strings.Contains(string(h), "listen: ':8080'") {
		t.Fatalf("helm values:\n%s", h)
	}
	e, err := m.Effective()
	if err != nil {
		t.Fatal(err)
	}
	if e.Server.Listen == "" || e.Cluster.Nodes.Count != 2 || e.Pools["daytona"].Adapter != "daytona" {
		t.Fatalf("effective: %+v", e.Server)
	}
	if !reflect.DeepEqual(m.Pools, e.Pools) {
		t.Fatal("effective changed pools")
	}
}

func TestAStackNamesAChartAndOneOfTheTargets(t *testing.T) {
	for _, tc := range []struct{ name, from, to, says string }{
		{"an unknown target", "target: gcp-prod\n    release", "target: aws-prod\n    release", "stack/notes: target aws-prod is not one of the targets (gcp-prod)"},
		{"no chart", "    release: ./charts/notes\n", "", "stack/notes: needs release"},
		{"a name Kubernetes refuses", "\n  notes:\n", "\n  Notes_App:\n", "stack/Notes_App: is not a name Kubernetes takes"},
		{"a field it does not know", "    profile: small\n", "    profile: small\n    replicas: 3\n", `unknown field "replicas"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(sample, tc.from) {
				t.Fatalf("nothing to change: %q", tc.from)
			}
			dir := t.TempDir()
			write(t, dir, FileName, strings.Replace(sample, tc.from, tc.to, 1))
			_, err := Load(dir)
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("err = %v, want it to say %q", err, tc.says)
			}
		})
	}
	m := load(t, write(t, t.TempDir(), FileName, sample))
	s := m.Stacks["notes"]
	if s.Target != "gcp-prod" || s.Needs["database"].Existing != "env:NOTES_DATABASE_URL" || s.Values["ingress.className"] != "nginx" {
		t.Fatalf("stack = %+v", s)
	}
	if got := m.Resources()["stack/notes"]["needs.database.existing"]; got != "env:NOTES_DATABASE_URL" {
		t.Fatalf("resources: %q", got)
	}
}

func TestDNSOperatorExampleSurvivesSplitJoin(t *testing.T) {
	body, err := os.ReadFile("../../examples/network/differently.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root := write(t, dir, FileName, string(body))
	before := load(t, root)
	record := before.DNS["website"]
	if record.Host != "example.com" || record.Address != "192.0.2.10" {
		t.Fatal(record)
	}
	if _, err := Split(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "dns", "website.yaml")); err != nil {
		t.Fatal(err)
	}
	same(t, before, load(t, dir))
	if _, err := Join(dir); err != nil {
		t.Fatal(err)
	}
	same(t, before, load(t, root))
}

// runsOn names one of the four platforms, a container service of the
// target's own cloud, and never one for a stack on a kubectl context. Each
// error names the line of runsOn, in the root file and in a stack's own.
func TestRunsOnErrorsNameFileAndLine(t *testing.T) {
	head := "version: 2\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: us-east-1}\n  g: {cloud: gcp, account: acme, location: us-central1-a}\nstacks:\n"
	for name, c := range map[string]struct{ body, want string }{
		"unknown":       {"  app:\n    release: ./chart\n    target: prod\n    runsOn: lambda\n", "differently.yaml:9: stack/app: runsOn: \"lambda\" is not a platform: cluster, ecs, cloud-run, container-apps"},
		"another cloud": {"  app:\n    release: ./chart\n    target: prod\n    profile: small\n    runsOn: cloud-run\n", "differently.yaml:10: stack/app: runsOn: cloud-run is Google Cloud's container service and target prod is on AWS: cluster or ecs"},
		"a context":     {"  app:\n    release: ./chart\n    context: kind-lab\n    runsOn: ecs\n", "differently.yaml:9: stack/app: runsOn: ecs is AWS's container service, and the stack names no target"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, FileName, head+c.body)
			_, err := Load(dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	// The folder layout: the stack's own file and line.
	dir := t.TempDir()
	write(t, dir, FileName, head)
	write(t, dir, "stacks/app.yaml", "release: ./chart\ntarget: g\n\nrunsOn: container-apps\n")
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "stacks", "app.yaml")+":4: stack/app: runsOn: container-apps is Azure's container service") {
		t.Fatalf("folder layout: %v", err)
	}
	// Each platform of the target's cloud loads, and so does none.
	for _, ok := range []string{"runsOn: cluster\n", "runsOn: ecs\n", ""} {
		dir := t.TempDir()
		write(t, dir, FileName, head+"  app:\n    release: ./chart\n    target: prod\n    "+ok)
		if m, err := Load(dir); err != nil || string(m.Stacks["app"].RunsOn) != strings.TrimSpace(strings.TrimPrefix(ok, "runsOn: ")) {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

// A DNS entry may name a stack of the file, whose platform says its records.
func TestDNSEntryNamesAStack(t *testing.T) {
	dir := t.TempDir()
	stack := "stacks:\n  notes:\n    context: lab\n    release: oci://registry.example.com/charts/notes\n    version: 1.4.2\n    inputs: {address: notes.acme.com}\n"
	entry := "dns:\n  notes:\n    provider: route53\n    zoneId: Z1\n    zone: acme.com\n    stack: notes\n    replace: [192.0.2.1]\n"
	m := load(t, write(t, dir, FileName, "version: 2\n"+stack+entry))
	if d := m.DNS["notes"]; d.Stack != "notes" || len(d.Replace) != 1 {
		t.Fatalf("%+v", d)
	}
	_, err := Load(write(t, t.TempDir(), FileName, "version: 2\n"+strings.Replace(entry, "stack: notes", "stack: wiki", 1)))
	if err == nil || !strings.Contains(err.Error(), "stack wiki is not a stack of the setup file") {
		t.Fatalf("a stack the file does not have: %v", err)
	}
	// A stack taken out of the file leaves the records the entry wrote.
	if !strings.Contains(err.Error(), "still point at its old address") || !strings.Contains(err.Error(), "remove them with the provider's own tools") {
		t.Errorf("the refusal does not say what the entry left: %v", err)
	}
}
