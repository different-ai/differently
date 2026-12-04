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
	if code, _ := postStack(t, c, base+"/local/environment/save", req, nil); code != 409 {
		t.Fatal("overwrote an existing plan", code)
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
