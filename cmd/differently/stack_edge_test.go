package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const cfTestBase = "/client/v4/accounts/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/workers/"

type edgeAPIs struct {
	t                                     *testing.T
	worker                                string
	settings                              map[string]any
	module                                []byte
	enabled, failRoute, failBuild         bool
	uploads, routes, migrations, previews int
	revision, state                       string
	function                              []byte
}

func (f *edgeAPIs) RoundTrip(req *http.Request) (*http.Response, error) {
	f.t.Helper()
	rec := httptest.NewRecorder()
	switch req.URL.Host {
	case "api.cloudflare.com":
		if req.Header.Get("Authorization") != "Bearer cf-test-token" || !strings.HasPrefix(req.URL.Path, cfTestBase) {
			f.t.Fatalf("unscoped Cloudflare request %s", req.URL)
		}
		f.cloudflare(rec, req)
	case "api.vercel.com":
		if req.Header.Get("Authorization") != "Bearer vc-test-token" || req.URL.Query().Get("teamId") != "team_example" {
			f.t.Fatalf("unscoped Vercel request %s", req.URL)
		}
		f.vercel(rec, req)
	default:
		f.t.Fatalf("unexpected destination %s", req.URL)
	}
	return rec.Result(), nil
}

func (f *edgeAPIs) cloudflare(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": v}) }
	path := strings.TrimPrefix(r.URL.Path, cfTestBase)
	if path == "subdomain" && r.Method == "GET" {
		reply(map[string]string{"subdomain": "example"})
		return
	}
	parts := strings.SplitN(path, "/", 3)
	if len(parts) < 2 || parts[0] != "scripts" || !strings.HasPrefix(parts[1], "dly-visitor-visits-") {
		f.t.Fatalf("unexpected Worker path %q", path)
	}
	if f.worker != "" && f.worker != parts[1] {
		f.t.Fatal("the same need changed Worker identity")
	}
	f.worker = parts[1]
	var suffix string
	if len(parts) == 3 {
		suffix = parts[2]
	}
	switch r.Method + " " + suffix {
	case "GET settings":
		if f.settings == nil {
			w.WriteHeader(404)
			io.WriteString(w, `{"success":false,"errors":[{"code":10007}]}`)
			return
		}
		reply(f.settings)
	case "PUT ":
		if f.settings == nil && r.Header.Get("If-None-Match") != "*" {
			f.t.Fatal("unguarded Worker creation")
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			f.t.Fatal(err)
		}
		fields := r.MultipartForm.File
		if len(fields) != 2 || len(fields["metadata"]) != 1 || len(fields["worker.mjs"]) != 1 || fields["worker.mjs"][0].Header.Get("Content-Type") != "application/javascript+module" {
			f.t.Fatal("invalid module upload")
		}
		readPart := func(name string) []byte {
			file, err := fields[name][0].Open()
			if err != nil {
				f.t.Fatal(err)
			}
			defer file.Close()
			data, err := io.ReadAll(file)
			if err != nil {
				f.t.Fatal(err)
			}
			return data
		}
		f.module = readPart("worker.mjs")
		var meta map[string]any
		if err := json.Unmarshal(readPart("metadata"), &meta); err != nil {
			f.t.Fatal(err)
		}
		if meta["main_module"] != "worker.mjs" || meta["compatibility_date"] != "2025-04-01" {
			f.t.Fatal("invalid Worker metadata")
		}
		if m, ok := meta["migrations"].(map[string]any); ok {
			if fmt.Sprint(m["new_sqlite_classes"]) != "[Counter]" || m["new_tag"] == "" || len(m) != 2 {
				f.t.Fatal("unexpected DO migration")
			}
			f.migrations++
		}
		if fmt.Sprint(meta["bindings"]) != "[map[class_name:Counter name:COUNTERS type:durable_object_namespace]]" {
			f.t.Fatalf("wrong bindings: %v", meta["bindings"])
		}
		f.settings = meta
		f.uploads++
		reply(map[string]string{"id": f.worker})
	case "GET content/v2":
		form := multipart.NewWriter(w)
		w.Header().Set("Content-Type", form.FormDataContentType())
		p, _ := form.CreateFormFile("worker.mjs", "worker.mjs")
		p.Write(f.module)
		form.Close()
	case "GET subdomain":
		reply(map[string]bool{"enabled": f.enabled})
	case "POST subdomain":
		if f.failRoute {
			w.WriteHeader(503)
			io.WriteString(w, `{"success":false,"errors":[{"code":10000,"message":"cf-test-token"}]}`)
			return
		}
		var route struct{ Enabled bool }
		if err := json.NewDecoder(r.Body).Decode(&route); err != nil || !route.Enabled {
			f.t.Fatal("bad route")
		}
		f.enabled = true
		f.routes++
		reply(route)
	default:
		f.t.Fatalf("unexpected Cloudflare action %s %s", r.Method, path)
	}
}

func (f *edgeAPIs) vercel(w http.ResponseWriter, r *http.Request) {
	id := fmt.Sprintf("dpl_%d", f.previews)
	dep := func() map[string]any {
		return map[string]any{"id": id, "url": fmt.Sprintf("example-%d.vercel.app", f.previews), "readyState": f.state, "meta": map[string]string{"differentlyRevision": f.revision}}
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v9/projects/prj_example":
		io.WriteString(w, `{"id":"prj_example","name":"example","accountId":"team_example","framework":null}`)
	case "GET /v7/deployments":
		q := r.URL.Query()
		rev := q.Get("meta-differentlyRevision")
		if q.Get("projectId") != "prj_example" || rev == "" {
			f.t.Fatalf("unscoped deployment listing %s", r.URL)
		}
		var list []map[string]any
		if rev == f.revision {
			d := dep()
			d["uid"] = id
			delete(d, "id")
			list = append(list, d)
		}
		json.NewEncoder(w).Encode(map[string]any{"deployments": list})
	case "POST /v13/deployments":
		var payload struct {
			Project, Name, Target string
			Meta                  map[string]string
			Files                 []struct{ File, Data, Encoding string }
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			f.t.Fatal(err)
		}
		if payload.Project != "prj_example" || payload.Name != "example" || payload.Target != "" || len(payload.Files) != 2 {
			f.t.Fatal("unexpected deployment target or files")
		}
		if f.state == "ERROR" && r.URL.Query().Get("forceNew") != "1" {
			f.t.Fatal("failed preview retry was not requested")
		}
		f.revision = payload.Meta["differentlyRevision"]
		if f.revision == "" || payload.Files[0].File != "api/function.js" || payload.Files[0].Encoding != "base64" || payload.Files[1].File != "package.json" {
			f.t.Fatal("invalid function upload")
		}
		var err error
		if f.function, err = base64.StdEncoding.DecodeString(payload.Files[0].Data); err != nil {
			f.t.Fatal(err)
		}
		f.previews++
		id = fmt.Sprintf("dpl_%d", f.previews)
		f.state = "QUEUED"
		json.NewEncoder(w).Encode(dep())
	case "GET /v13/deployments/" + id:
		f.state = "READY"
		if f.failBuild {
			f.state = "ERROR"
		}
		json.NewEncoder(w).Encode(dep())
	default:
		f.t.Fatalf("unexpected Vercel action %s %s", r.Method, r.URL.Path)
	}
}

func TestEdgeApplicationDiffAndApply(t *testing.T) {
	needHelm(t)
	dir := t.TempDir()
	if err := copyDir("../../examples/stacks/edge", dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "differently.yaml")
	api := &edgeAPIs{t: t}
	old := edgeTransport
	edgeTransport = api
	t.Cleanup(func() { edgeTransport = old })
	t.Setenv("CLOUDFLARE_API_TOKEN", "cf-test-token")
	t.Setenv("VERCEL_TOKEN", "vc-test-token")
	cluster := newFakeCluster(t, "lab")
	diff := func() string { return mustCLI(t, "diff", "-f", file) }
	apply := func() { mustCLI(t, "apply", "-f", file) }
	if out := diff(); !strings.Contains(out, "create SQLite class Counter") || !strings.Contains(out, "Vercel preview function") || api.previews+api.uploads+cluster.upgrades != 0 {
		t.Fatalf("first diff: %s", out)
	}

	// The deployment failed after the upload. Only the route remains on retry.
	api.failRoute = true
	out, stderr, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(err.Error(), "503") || strings.Contains(out+stderr+err.Error(), "cf-test-token") || cluster.upgrades != 0 {
		t.Fatalf("route failure: %v, %s", err, out)
	}
	api.failRoute = false
	if s := diff(); !strings.Contains(s, "enable https://") || strings.Contains(s, "create SQLite class") {
		t.Fatalf("lost partial progress: %s", s)
	}
	apply()
	endpoint := "https://" + api.worker + ".example.workers.dev"
	if api.uploads != 1 || api.routes != 1 || api.migrations != 1 || api.previews != 1 || cluster.upgrades != 1 || cluster.release["greetingUrl"] != "https://example-1.vercel.app/api/function" || cluster.secrets["visitor/visitor"]["VISITS_URL"] != endpoint {
		t.Fatalf("bad installed connections: %v, %v", cluster.release, cluster.secrets)
	}
	for file, uploaded := range map[string][]byte{"counter.mjs": api.module, "greeting.mjs": api.function} {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || !bytes.Equal(b, uploaded) {
			t.Fatalf("uploaded different source for %s", file)
		}
	}
	if s := diff(); strings.Contains(s, "stack/visitor") {
		t.Fatal(s)
	}
	apply()
	if api.uploads != 1 || api.previews != 1 || cluster.upgrades != 1 {
		t.Fatal("repeat apply wrote resources")
	}

	cluster.release["greetingUrl"] = "https://wrong.example/"
	if s := diff(); !strings.Contains(s, "values.greetingUrl") {
		t.Fatal(s)
	}
	apply()
	api.module = []byte("// externally edited owned Worker")
	if s := diff(); !strings.Contains(s, "update Worker") {
		t.Fatal(s)
	}
	apply()
	if api.uploads != 2 || api.migrations != 1 {
		t.Fatal("source drift repair replaced the Durable Object")
	}

	// A changed Function that fails its build never replaces the live URL.
	if err := os.WriteFile(filepath.Join(dir, "greeting.mjs"), []byte("export default {fetch() {return new Response('new')}}"), 0600); err != nil {
		t.Fatal(err)
	}
	api.failBuild = true
	_, _, err = runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(err.Error(), "dpl_2 is error") || cluster.release["greetingUrl"] != "https://example-1.vercel.app/api/function" {
		t.Fatalf("build failure: %v", err)
	}
	api.failBuild = false
	if s := diff(); !strings.Contains(s, "retry ERROR preview dpl_2") {
		t.Fatal(s)
	}
	apply()
	if api.previews != 3 || cluster.release["greetingUrl"] != "https://example-3.vercel.app/api/function" {
		t.Fatal("failed preview did not recover")
	}

	api.settings["tags"] = []string{"operator"}
	out, _, err = runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "ownership tag") || api.uploads != 2 {
		t.Fatal("adopted an operator's Worker")
	}
}
