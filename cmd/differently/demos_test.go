package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

const demoFixtureImage = "fixture.example/gallery-web@sha256:fixture"

func fixtureGallery() api.DemoCatalog {
	return api.DemoCatalog{BrowserGateway: true, DemoConfig: api.DemoConfig{
		Version: 1,
		Demos: []api.Demo{
			{ID: "sample-web", Title: "Open a sample web app", Kind: "sandbox", Enabled: true, Recommended: true,
				Template: "gallery-web", Profile: "small", TTLSeconds: 300, Port: &api.DemoPort{Number: 8080, Path: "/viewer.html"},
				Requirements: []string{"protected-http"}, Command: []string{"/opt/gallery/start", "{pool}", "{region}", "{sandboxId}"}},
			{ID: "android", Title: "Launch Android", Kind: "sandbox", Enabled: true, Template: "gallery-android", Profile: "small",
				TTLSeconds: 300, Port: &api.DemoPort{Number: 6080}, Requirements: []string{"linux-amd64-kvm"}},
			{ID: "openwork", Title: "Connect to OpenWork", Kind: "integration", Enabled: true,
				Handoff: &api.DemoHandoff{URL: "https://studio.example.test", Required: []string{"apiURL", "credentialRef"}}},
			{ID: "doom", Title: "Play DOOM", Kind: "sandbox", Hidden: true, Template: "gallery-doom",
				Profile: "small", TTLSeconds: 300, Port: &api.DemoPort{Number: 6080}},
		},
		Verification: map[string]map[string]api.DemoVerification{
			"sample-web": {
				"azure": {Image: demoFixtureImage, Requirements: []string{"protected-http"}},
				"gcp":   {Image: demoFixtureImage, Requirements: []string{"protected-http"}},
			},
		},
	}}
}

func TestDemoLaunchSharesPolicyPlacementStartupAndCleanup(t *testing.T) {
	catalog := fixtureGallery()
	var creates, stops, prepared, publishes, revokes atomic.Int32
	sandbox := api.Sandbox{
		ID: "sbx-fixture", Pool: "azure", Region: "eastus", Status: api.StatusRunning,
		Labels: map[string]string{demoLabel: "sample-web"},
		Decision: &api.PlacementDecision{Selected: &api.RuntimeSelection{RuntimeClass: "kubernetes",
			EffectiveCapabilities: []string{"isolation.container", "ports.local", "ports.expose"}}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/admin/demos", func(w http.ResponseWriter, _ *http.Request) { writeLocalJSON(w, catalog) })
	mux.HandleFunc("GET /v1/templates", func(w http.ResponseWriter, _ *http.Request) {
		writeLocalJSON(w, api.List[api.Template]{Items: []api.Template{
			{Name: "gallery-web", Images: map[string]string{"azure": demoFixtureImage, "gcp": "new-unverified-image"}},
			{Name: "gallery-android", Images: map[string]string{"azure": "not-verified"}},
		}})
	})
	mux.HandleFunc("POST /v1/sandboxes/preview", func(w http.ResponseWriter, r *http.Request) {
		var req api.CreateSandboxRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Placement == nil ||
			!slices.Equal(req.Placement.AllowedPools, []string{"azure"}) || req.ProjectID != "project-demo" ||
			!slices.Contains(req.PreferredCapabilities, "ports.local") || !slices.Contains(req.Capabilities, "exec") {
			t.Errorf("preview did not use verified placement and hard requirements: %+v %v", req, err)
		}
		writeLocalJSON(w, api.SandboxPreview{Accepted: 1, StartNow: 1, Decision: &api.PlacementDecision{
			Candidates: []api.CandidateEvaluation{{Pool: "azure", Rank: 1, Eligible: true, HasCapacity: true}},
		}})
	})
	mux.HandleFunc("POST /v1/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		var req api.CreateSandboxRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Labels[demoLabel] != "sample-web" ||
			req.TTLSeconds != 300 || r.Header.Get("Idempotency-Key") != "local-demo-key" {
			t.Errorf("wrong launch: %+v %v", req, err)
		}
		creates.Add(1)
		writeLocalJSON(w, sandbox)
	})
	mux.HandleFunc("GET /v1/sandboxes/sbx-fixture", func(w http.ResponseWriter, _ *http.Request) { writeLocalJSON(w, sandbox) })
	mux.HandleFunc("POST /v1/sandboxes/sbx-fixture/exec", func(w http.ResponseWriter, r *http.Request) {
		var req api.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Args) != 9 ||
			!slices.Equal(req.Args[5:], []string{"/opt/gallery/start", "azure", "eastus", "sbx-fixture"}) {
			t.Errorf("wrong startup arguments: %+v %v", req, err)
		}
		prepared.Add(1)
		writeLocalJSON(w, api.ExecResult{})
	})
	mux.HandleFunc("POST /v1/sandboxes/sbx-fixture/ports", func(w http.ResponseWriter, r *http.Request) {
		var req api.PortRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Mode != "gateway" || req.Port != 8080 || req.TTLSeconds != 300 {
			t.Errorf("protected route required: %+v %v", req, err)
		}
		publishes.Add(1)
		expires := time.Now().Add(300 * time.Second)
		writeLocalJSON(w, api.PortURL{URL: "https://run.example.test/?__dly_access=fixture", Mode: "gateway", ExpiresAt: &expires})
	})
	mux.HandleFunc("DELETE /v1/sandboxes/sbx-fixture/ports/8080", func(w http.ResponseWriter, _ *http.Request) {
		revokes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /v1/sandboxes/sbx-fixture", func(w http.ResponseWriter, _ *http.Request) {
		stops.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/sandboxes/sbx-fixture/wait", func(w http.ResponseWriter, _ *http.Request) {
		final := sandbox
		final.Status = api.StatusTerminated
		writeLocalJSON(w, final)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := client.New(server.URL, "operator-fixture")
	ctx := t.Context()
	entries, err := listDemos(ctx, c, "project-demo")
	if err != nil ||
		!slices.ContainsFunc(entries, func(e demoStatus) bool {
			return e.Demo.ID == "sample-web" && e.State == "ready" && slices.Equal(e.Pools, []string{"azure"})
		}) ||
		!slices.ContainsFunc(entries, func(e demoStatus) bool { return e.Demo.ID == "android" && e.State == "unavailable" }) ||
		!slices.ContainsFunc(entries, func(e demoStatus) bool { return e.Demo.ID == "blender" && e.State == "coming-soon" }) ||
		slices.ContainsFunc(entries, func(e demoStatus) bool { return e.Demo.ID == "doom" }) {
		t.Fatalf("invalid catalog: %+v %v", entries, err)
	}
	handoff, err := startDemo(ctx, c, "project-demo", "openwork", "", "")
	if err != nil || handoff.Sandbox != nil || handoff.Action.URL == "" || creates.Load() != 0 {
		t.Fatalf("the handoff launched a sandbox: %+v %v", handoff, err)
	}
	if _, err := startDemo(ctx, c, "project-demo", "sample-web", "gcp", ""); err == nil || creates.Load() != 0 {
		t.Fatalf("the stale verified image allowed launch: %v", err)
	}
	start, err := startDemo(ctx, c, "project-demo", "sample-web", "azure", "local-demo-key")
	if err != nil || start.Sandbox == nil || start.Sandbox.ID != sandbox.ID {
		t.Fatalf("start result: %+v %v", start, err)
	}
	result, err := demoOutput(ctx, c, sandbox.ID)
	if err != nil || result.Isolation != "container" || result.Runtime != "kubernetes" || !result.Local || !result.Publish ||
		publishes.Load() != 0 || prepared.Load() != 1 {
		t.Fatalf("result: %+v %v", result, err)
	}
	link, err := publishDemo(ctx, c, sandbox.ID)
	if err != nil || link.URL != "https://run.example.test/viewer.html?__dly_access=fixture" || publishes.Load() != 1 {
		t.Fatalf("explicit publish: %+v %v", link, err)
	}
	if err := revokeDemo(ctx, c, sandbox.ID); err != nil || revokes.Load() != 1 {
		t.Fatalf("explicit revoke: %v", err)
	}
	if err := stopDemo(ctx, c, sandbox.ID); err != nil || stops.Load() != 1 {
		t.Fatalf("cleanup: %v", err)
	}
}

func TestDemoConfigRefusesUnsafeActionsAndUnboundedRuns(t *testing.T) {
	if err := config.ValidateDemos(fixtureGallery().DemoConfig); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []struct {
		change func(*api.DemoConfig)
		part   string
	}{
		{func(g *api.DemoConfig) { g.Demos[0].TTLSeconds = 86400 }, "TTL"},
		{func(g *api.DemoConfig) { g.Demos[0].Port.Path = "//outside.example" }, "viewer path"},
		{func(g *api.DemoConfig) { g.Demos[2].Handoff.URL = "https://openwork.example/token?key=secret" }, "credential-free"},
		{func(g *api.DemoConfig) { g.Demos[2].Template = "unexpected" }, "without sandbox settings"},
	} {
		g := fixtureGallery().DemoConfig
		mutation.change(&g)
		if err := config.ValidateDemos(g); err == nil || !strings.Contains(err.Error(), mutation.part) {
			t.Fatalf("expected %s validation, got %v", mutation.part, err)
		}
	}
}

func TestDemoArtifactReadsTheConfiguredGuestFile(t *testing.T) {
	catalog := fixtureGallery()
	catalog.Demos = append(catalog.Demos, api.Demo{
		ID: "blender", Title: "Render in Blender", Kind: "sandbox", Enabled: true,
		Template: "gallery-blender", Profile: "small", TTLSeconds: 300,
		Output: &api.DemoOutput{Path: "/tmp/gallery-render.png", MediaType: "image/png"},
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/admin/demos", func(w http.ResponseWriter, _ *http.Request) { writeLocalJSON(w, catalog) })
	mux.HandleFunc("GET /v1/sandboxes/sbx-blender", func(w http.ResponseWriter, _ *http.Request) {
		writeLocalJSON(w, api.Sandbox{ID: "sbx-blender", Status: api.StatusRunning, Labels: map[string]string{demoLabel: "blender"}})
	})
	mux.HandleFunc("GET /v1/sandboxes/sbx-blender/files/content", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") != "/tmp/gallery-render.png" {
			t.Errorf("wrong artifact path: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte("fixture png"))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := client.New(server.URL, "operator-fixture")
	body, path, err := demoArtifact(t.Context(), c, "sbx-blender")
	if err != nil || path != "/tmp/gallery-render.png" || string(body) != "fixture png" {
		t.Fatalf("artifact: %q %q %v", string(body), path, err)
	}
}
