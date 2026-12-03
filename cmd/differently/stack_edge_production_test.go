package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type productionAPI struct {
	t                        *testing.T
	name                     string
	linked, extraDomain      bool
	current, latest, serving string
	deployments              map[string]map[string]any
	writes                   int
}

const productionDomain = "visitor-example.vercel.app"

func (f *productionAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api.vercel.com" || r.URL.Query().Get("teamId") != "team_example" || r.Header.Get("Authorization") != "Bearer vc-test" {
		f.t.Fatalf("unscoped request %s", r.URL)
	}
	w := httptest.NewRecorder()
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	switch r.Method + " " + r.URL.Path {
	case "GET /v9/projects/prj_example":
		p := map[string]any{"id": "prj_example", "accountId": "team_example", "name": f.name}
		if f.linked {
			p["link"] = map[string]string{"type": "github"}
		}
		if f.current != "" {
			p["targets"] = map[string]any{"production": f.deployments[f.current]}
		}
		reply(p)
	case "GET /v9/projects/prj_example/domains":
		domains := []map[string]any{{"name": productionDomain, "verified": true, "projectId": "prj_example"}}
		if f.extraDomain {
			domains = append(domains, map[string]any{"name": "another.example.com", "verified": true, "projectId": "prj_example"})
		}
		reply(map[string]any{"domains": domains})
	case "GET /v4/aliases/" + productionDomain:
		if f.serving == "" {
			w.WriteHeader(404)
			break
		}
		reply(map[string]string{"alias": productionDomain, "projectId": "prj_example", "deploymentId": f.serving})
	case "GET /v7/deployments":
		if r.URL.Query().Get("target") != "production" || r.URL.Query().Get("projectId") != "prj_example" || r.URL.Query().Has("meta-differentlyRevision") {
			f.t.Fatal("production history must include other publishers")
		}
		list := []map[string]any{}
		if f.latest != "" {
			list = append(list, f.deployments[f.latest])
		}
		reply(map[string]any{"deployments": list})
	case "POST /v13/deployments":
		var p struct {
			Target, Name, Project string
			Meta                  map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			f.t.Fatal(err)
		}
		if p.Target != "production" || p.Name != f.name || p.Project != "prj_example" || p.Meta["differentlyOwner"] == "" || p.Meta["differentlyRevision"] == "" {
			f.t.Fatal("unowned production deployment")
		}
		f.writes++
		f.latest = fmt.Sprintf("dpl_%d", f.writes)
		d := map[string]any{"id": f.latest, "target": "production", "meta": p.Meta, "readyState": "BUILDING", "url": "individual-build.vercel.app"}
		f.deployments[f.latest] = d
		reply(d)
	default:
		id, ok := strings.CutPrefix(r.URL.Path, "/v13/deployments/")
		if !ok || r.Method != "GET" || f.deployments[id] == nil {
			f.t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		d := f.deployments[id]
		if d["readyState"] == "BUILDING" {
			d["readyState"] = "READY"
			f.current, f.serving = id, id
		}
		reply(d)
	}
	return w.Result(), nil
}

func TestEdgeDedicatedProductionDomain(t *testing.T) {
	needHelm(t)
	dir := t.TempDir()
	if err := copyDir("../../examples/stacks/edge", dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "differently.yaml")
	err := os.WriteFile(file, []byte(`version: 2
installation: visitor-demo
stacks:
  visitor:
    release: ./visitor
    context: lab
    needs:
      visits: {existing: "env:VISITS_URL"}
      greeting:
        vercel:
          teamId: team_example
          projectId: prj_example
          token: env:VERCEL_TOKEN
          source: greeting.mjs
          productionDomain: visitor-example.vercel.app
`), 0600)
	if err != nil {
		t.Fatal(err)
	}
	f := &productionAPI{t: t, name: "operator-app", deployments: map[string]map[string]any{}}
	old := edgeTransport
	edgeTransport = f
	t.Cleanup(func() { edgeTransport = old })
	cluster := newFakeCluster(t, "lab")
	t.Setenv("VISITS_URL", "https://visits.example.com/")
	t.Setenv("VERCEL_TOKEN", "vc-test")
	refused := func(reason string) string {
		t.Helper()
		before := f.writes
		out, _, err := runCLI(t, "", "apply", "-f", file)
		if err == nil || !strings.Contains(out, reason) || f.writes != before {
			t.Fatalf("expected %s before a write: %s, %v", reason, out, err)
		}
		return out
	}
	name := regexp.MustCompile(`dly-visitor-greeting-[a-f0-9]{16}`).FindString(refused("dedicated Vercel project named"))
	if name == "" {
		t.Fatal("missing dedicated project name")
	}
	f.name = name
	f.linked = true
	refused("linked Git repository")
	f.linked = false
	f.extraDomain = true
	refused("another.example.com")
	f.extraDomain = false
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "deploy production") || !strings.Contains(out, productionDomain) || f.writes != 0 {
		t.Fatal(out)
	}
	mustCLI(t, "apply", "-f", file)
	if f.writes != 1 || cluster.release["greetingUrl"] != "https://"+productionDomain+"/api/function" {
		t.Fatal("did not supply the stable URL")
	}
	// A newer revision changes what serves the same URL; no preview is promoted.
	if err := os.WriteFile(filepath.Join(dir, "greeting.mjs"), []byte("export default {fetch(){return new Response('new')}}"), 0600); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "apply", "-f", file)
	mustCLI(t, "diff", "--exit-code", "-f", file)
	mustCLI(t, "apply", "-f", file)
	if f.writes != 2 || f.serving != "dpl_2" || cluster.release["greetingUrl"] != "https://"+productionDomain+"/api/function" {
		t.Fatal("unstable production endpoint or duplicate publish")
	}
	// READY only describes the build. Diff should keep the old URL pending
	// until the alias actually routes to it.
	f.serving = ""
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "to serve dpl_2") || f.writes != 2 {
		t.Fatal(out)
	}
	f.serving = f.current
	f.deployments["dpl_foreign"] = map[string]any{"id": "dpl_foreign", "target": "production", "readyState": "READY", "meta": map[string]string{}}
	f.serving = "dpl_foreign"
	refused("alias currently serves another publisher")
	f.serving = f.current
	f.latest = "dpl_foreign"
	refused("latest production deployment belongs to another publisher")
	f.current = "dpl_foreign"
	refused("current production deployment belongs to another publisher")
}
