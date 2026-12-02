package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
)

func writeIn(t *testing.T, dir, name, body string) string {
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

// The older setup file, migrated and split into a folder, applies to the
// same server state: after applying the old form, diff against the new one
// finds nothing, and the folder works with diff and apply directly.
func TestMigratedFolderAppliesLikeTheOldSetupFile(t *testing.T) {
	c := realServer(t)
	old := setup(t, firstSetup)
	mustCLI(t, "apply", "-f", old)

	dir := t.TempDir()
	out := mustCLI(t, "config", "migrate", "--setup", old, "--out", filepath.Join(dir, "differently.yaml"))
	if !strings.Contains(out, "version 2") {
		t.Fatalf("migrate: %s", out)
	}
	mustCLI(t, "config", "split", dir)
	if _, err := os.Stat(filepath.Join(dir, "pools", "vendor-b.yaml")); err != nil {
		t.Fatal(err)
	}
	if out := mustCLI(t, "diff", "-f", dir, "--exit-code"); !strings.Contains(out, "The server matches") {
		t.Fatalf("diff of the migrated folder:\n%s", out)
	}

	writeIn(t, dir, "pools/vendor-b.yaml", "adapter: fake\ntrust: external\nmaxConcurrency: 7\ncostModel: {currency: USD, sandboxHour: 0.05}\nbudget: {monthly: 100}\nattestations:\n  soc2-type2: {evidence: \"https://trust.example/soc2\"}\n")
	out = mustCLI(t, "diff", "-f", dir)
	if !strings.Contains(out, "~ pool/vendor-b.maxConcurrency: 5 → 7") {
		t.Fatalf("diff:\n%s", out)
	}
	mustCLI(t, "apply", "-f", dir)
	if p := pool(t, c, "vendor-b"); p.MaxConcurrency != 7 {
		t.Fatalf("vendor-b = %+v", p)
	}
}

func TestMigrateMergesEverySource(t *testing.T) {
	dir := t.TempDir()
	server := writeIn(t, dir, "server.yaml", `
listen: ":9090"
store: {driver: sqlite}
classifications:
  - {name: internal, external: overflow}
profiles:
  - {name: small, resources: {cpu: 1, memoryMiB: 512, diskGiB: 1}}
pools:
  - {name: local, adapter: devhost, trust: private}
templates:
  - {name: python, images: {local: python:3.12}}
policy: {external: never}
`)
	helm := writeIn(t, dir, "values.yaml", `
image: {tag: v1}
config:
  publicURL: https://sandboxes.acme.dev
  classifications:
    - {name: internal, external: overflow}
`)
	setupFile := writeIn(t, dir, "setup.yaml", `
pools:
  - {name: daytona, adapter: daytona, trust: external, credentials: {secret: daytona}}
organizations:
  - name: research
    projects: [{name: notebooks, quota: {maxActiveSandboxes: 3}}]
`)
	infra := writeIn(t, dir, "infrastructure.yaml", `
version: 1
installation: acme
targets:
  - {name: gcp-prod, cloud: gcp, account: acme-prod, location: us-central1}
`)
	out := filepath.Join(dir, "out", "differently.yaml")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "config", "migrate", "--server-config", server, "--setup", setupFile, "--infra", infra, "--out", out)
	m, err := manifest.Load(out)
	if err != nil {
		t.Fatal(err)
	}
	if m.Installation != "acme" || m.Server.Listen != ":9090" || m.Pools["local"].Adapter != "devhost" || m.Pools["daytona"].Credentials.Secret != "daytona" ||
		m.Templates["python"].Images["local"] != "python:3.12" || m.Policy.External != "never" || m.Targets["gcp-prod"].Cloud != "gcp" ||
		m.Organizations["research"].Projects["notebooks"].Quota.MaxActiveSandboxes != 3 || m.Classifications["internal"].External != "overflow" {
		t.Fatalf("migrated: %+v", m)
	}
	b, _ := os.ReadFile(out)
	if !strings.Contains(string(b), "credentials: secret:daytona") || strings.Contains(string(b), "- name:") {
		t.Fatalf("not in the version 2 shape:\n%s", b)
	}
	if out := mustCLI(t, "fmt", "--check", out); strings.TrimSpace(out) != "" {
		t.Fatalf("migrate output is not canonical: %s", out)
	}

	// The same classification in two sources is fine; a different one is not.
	mustCLI(t, "config", "migrate", "--server-config", server, "--helm-values", helm, "--out", "-")
	writeIn(t, dir, "values.yaml", "config:\n  classifications:\n    - {name: internal, external: never}\n")
	_, _, err = runCLI(t, "", "config", "migrate", "--server-config", server, "--helm-values", helm, "--out", "-")
	if err == nil || !strings.Contains(err.Error(), "classification/internal is defined differently") {
		t.Fatalf("conflict: %v", err)
	}
}

func TestConfigCommands(t *testing.T) {
	dir := t.TempDir()
	file := writeIn(t, dir, "differently.yaml", `version: 2
pools:
  b: {adapter: fake}
  a: {adapter: fake, trust: private}
server: {publicURL: https://x.example}
`)
	if _, _, err := runCLI(t, "", "fmt", "--check", file); err == nil {
		t.Fatal("fmt --check passed a file that is not canonical")
	}
	mustCLI(t, "fmt", file)
	mustCLI(t, "fmt", "--check", file)

	show := mustCLI(t, "config", "show", file)
	if !strings.Contains(show, "listen: :8080") && !strings.Contains(show, `listen: ":8080"`) {
		t.Fatalf("show lacks defaults:\n%s", show)
	}
	gen := mustCLI(t, "config", "generate", "server", "-f", file, "--out", "-")
	if strings.Contains(gen, "pools") || !strings.Contains(gen, "https://x.example") {
		t.Fatalf("generate server:\n%s", gen)
	}
	helm := mustCLI(t, "config", "generate", "helm", "-f", file, "--out", "-")
	if !strings.Contains(helm, "config:") || strings.Contains(helm, "listen") {
		t.Fatalf("generate helm:\n%s", helm)
	}

	other := writeIn(t, t.TempDir(), "differently.yaml", "version: 2\npools:\n  a: {adapter: fake, trust: external}\n  c: {adapter: fake}\n")
	diff := mustCLI(t, "config", "diff", file, other)
	for _, want := range []string{"- pool/b", "+ pool/c", "~ pool/a.trust: private → external", "- server"} {
		if !strings.Contains(diff, want) {
			t.Errorf("config diff lacks %q:\n%s", want, diff)
		}
	}
}

func TestInfraFromManifest(t *testing.T) {
	file := writeIn(t, t.TempDir(), "differently.yaml", "version: 2\ninstallation: acme\ntargets:\n  gcp-prod: {cloud: gcp, account: acme-prod, location: us-central1}\n")
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	f, err := infraFromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	if f.Installation != "acme" || len(f.Targets) != 1 || f.Targets[0].Name != "gcp-prod" || f.Cluster.Name != "differently" || f.Cluster.Nodes.Count != 2 {
		t.Fatalf("%+v", f)
	}
}
