package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
)

func TestEnvironmentPreviewAndSaveUseTheSameInstallation(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	req := change{"name": "team-demo", "destination": "context", "context": "kind-team", "adminEmail": "owner@example.test", "database": "container", "cache": "container"}
	var preview struct{ File, YAML, Context string }
	if code, msg := postStack(t, c, base+"/local/environment/preview", req, &preview); code != 200 {
		t.Fatalf("preview %d: %s", code, msg)
	}
	if _, err := os.Stat(filepath.Dir(preview.File)); !os.IsNotExist(err) {
		t.Fatal("preview created an installation")
	}
	if preview.Context != "kind-team" {
		t.Fatal(preview)
	}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, nil); code != 200 {
		t.Fatalf("save %d: %s", code, msg)
	}
	if got := read(t, preview.File); got != preview.YAML {
		t.Fatal("saved a different plan")
	}
	m, err := manifest.Load(preview.File)
	if err != nil {
		t.Fatal(err)
	}
	s := m.Stacks["openwork"]
	d := descriptionAlone(filepath.Join(filepath.Dir(preview.File), s.Description), s.Version)
	if d == nil {
		t.Fatal("saved description cannot be read")
	}
	p := d.Plan("openwork", s)
	if len(p.Problems) != 0 || len(p.Needs) != 2 || s.Context != preview.Context || s.Values["redis.allowInsecureInternal"] != true {
		t.Fatalf("invalid deployment: %+v", p)
	}
	for _, n := range p.Needs {
		if n.How != chart.Container {
			t.Fatal(n)
		}
	}
	if a.currentInstallation().File != preview.File {
		t.Fatal("stacks would open another installation")
	}
	if code, message := postStack(t, c, base+"/local/environment/save", req, nil); code != 409 || !strings.Contains(message, `"field":"name"`) {
		t.Fatal("a collision should return to the environment name", code, message)
	}
}

func TestEnvironmentCloudPlanAndInvalidChoices(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	req := change{"name": "team-demo", "destination": "gcp", "account": "demo-project", "location": "us-central1", "adminEmail": "owner@example.test", "database": "managed", "cache": "existing"}
	var out struct{ File, Context string }
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &out); code != 200 {
		t.Fatalf("save %d: %s", code, msg)
	}
	m, err := manifest.Load(out.File)
	if err != nil {
		t.Fatal(err)
	}
	f, err := infraFromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	s := m.Stacks["openwork"]
	if !f.Runtime.OpenSandbox || out.Context != f.infraContext(f.Targets[0]) || s.Needs["cache"].Existing != "env:OPENWORK_REDIS_URL" || s.Needs["database"].Provider != chart.Managed || s.Values["redis.allowInsecureInternal"] != nil || s.Target != "gcp" {
		t.Fatal(f, s, out)
	}
	req["destination"] = "context"
	req["context"] = "kind-test"
	if code, msg := postStack(t, c, base+"/local/environment/preview", req, nil); code != 400 || !strings.Contains(msg, "managed") {
		t.Fatal(code, msg)
	}
	req["name"] = "../escape"
	if code, _ := postStack(t, c, base+"/local/environment/save", req, nil); code != 400 {
		t.Fatal(code)
	}
	a.setupFile = out.File
	req["name"] = "another-demo"
	req["database"] = "existing"
	if code, _ := postStack(t, c, base+"/local/environment/save", req, nil); code != 409 {
		t.Fatal("changed pinned installation", code)
	}
}

func TestEnvironmentPlansComputersOnlyWithACompatibleChart(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("name: openwork-ee\nversion: 0.2.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	req := change{"name": "team-bots", "destination": "context", "context": "kind-demo", "adminEmail": "owner@example.test", "database": "container", "cache": "container", "chartDir": dir, "address": "team.example.test", "computers": true, "model": "gwm_01j0000000000000000000000a_01j0000000000000000000000b_01j0000000000000000000000c", "protocol": "anthropic", "organization": "org_demo", "sandboxURL": "https://sandbox.example.test", "template": "workbot-computer"}
	if code, msg := postStack(t, c, base+"/local/environment/preview", req, nil); code != 400 || !strings.Contains(msg, "stack.yaml") {
		t.Fatal(code, msg)
	}
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), mustRead(t, "../../examples/stacks/openwork/stack.yaml"), 0600); err != nil {
		t.Fatal(err)
	}
	var plan struct {
		File, Address string
		Computers     bool
	}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &plan); code != 200 {
		t.Fatal(code, msg)
	}
	m, err := manifest.Load(plan.File)
	if err != nil {
		t.Fatal(err)
	}
	s := m.Stacks["openwork"]
	d := descriptionAlone(filepath.Join(dir, "stack.yaml"), s.Version)
	dep := d.Plan("openwork", s)
	if len(dep.Problems) > 0 || strings.Join(dep.Parts, ",") != "gateway,runner,workbot,computers" || s.Needs["sandboxes"].URL != "https://sandbox.example.test" || s.Registry.Host != "ghcr.io" || !plan.Computers || plan.Address != "team.example.test" {
		t.Fatal(dep.Problems, dep.Parts, s, plan)
	}
	current := savedEnvironment(plan.File)
	if current == nil || current.Address != plan.Address || !current.Computers {
		t.Fatal(current)
	}
	req["chartDir"] = ""
	if code, _ := postStack(t, c, base+"/local/environment/preview", req, nil); code != 400 {
		t.Fatal("accepted Workbot on pinned Den chart", code)
	}
}

func TestEnvironmentReviewKeepsCloudIdentityAndTarget(t *testing.T) {
	isolate(t)
	clusterFixture(t)
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	code, msg := body(t)(c.Get(base + "/local/environment/access?cloud=gcp&account=off-project"))
	if code != 200 || !strings.Contains(msg, "Turn on Kubernetes Engine API") || !strings.Contains(msg, "--project=off-project") {
		t.Fatal(code, msg)
	}
	for _, tc := range []struct{ cloud, account, region string }{{"azure", "fixture-subscription", "eastus"}, {"aws", "123456789012", "us-east-1"}} {
		req := change{"name": "team-" + tc.cloud, "destination": tc.cloud, "account": tc.account, "location": tc.region, "adminEmail": "owner@example.test", "database": "managed", "cache": "managed"}
		var plan environmentPlan
		if code, msg := postStack(t, c, base+"/local/environment/save", req, &plan); code != 200 {
			t.Fatal(code, msg)
		}
		if saved := savedEnvironment(plan.File); saved == nil || saved.Context != plan.Context || saved.Target != tc.cloud || saved.Account != tc.account {
			t.Fatal(saved)
		}
		if code, _ := postStack(t, c, base+"/local/environment/cloud-review", change{"file": "other", "target": tc.cloud}, nil); code != 409 {
			t.Fatal("reviewed a different file", code)
		}
	}
	fakeTools(t, nil, nil)
	file, _ := a.currentSetupFile()
	if code, msg := postStack(t, c, base+"/local/environment/cloud-review", change{"file": file, "target": "aws"}, nil); code != 200 || !strings.Contains(msg, "Install aws and sign in") {
		t.Fatal(code, msg)
	}
}
