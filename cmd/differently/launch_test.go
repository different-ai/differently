package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

func TestLaunchReviewPinsPoolAndRequiresIngress(t *testing.T) {
	var seen api.CreateSandboxRequest
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/sandboxes/preview" {
			t.Errorf("unexpected mutation %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&seen); err != nil {
			t.Error(err)
			return
		}
		writeLocalJSON(w, api.SandboxPreview{Accepted: 1, StartNow: 1})
	}))
	defer s.Close()
	d := launchDraft{"pool": "azure-west", "project": "prj_trial", "template": "desktop", "ttl": "900", "service": "8080", "desktop": "websocket", "desktopPort": "6080", "desktopPath": "vnc/session"}
	got, err := reviewLaunch(t.Context(), client.New(s.URL, ""), d)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Placement.AllowedPools) != 1 || seen.Placement.AllowedPools[0] != d["pool"] || seen.TTLSeconds != 900 || len(seen.Capabilities) != 1 || seen.Capabilities[0] != "ports.expose" || len(got.Ports) != 2 {
		t.Fatalf("review %+v, request %+v", got, seen)
	}
}

func TestLaunchEndpointsKeepProviderRoute(t *testing.T) {
	endpoint := launchPort{Kind: "websocket", Port: 6080, Path: "vnc/session"}
	got, err := endpoint.address("https://gateway.test/signed%2Froute/6080?sig=xyz")
	if err != nil || got != "wss://gateway.test/signed%2Froute/6080/vnc/session?sig=xyz" {
		t.Fatalf("%q %v", got, err)
	}
	for _, p := range []string{"../other", "//other.test", "%2e%2e/else", "vnc?token=private"} {
		endpoint.Path = p
		if _, err := endpoint.address("https://gateway.test/base"); err == nil {
			t.Errorf("accepted path %q", p)
		}
	}
	endpoint.Path = ""
	for _, raw := range []string{"javascript:alert(1)", "https://user:pass@gateway.test/path", "//gateway.test/path"} {
		if _, err := endpoint.address(raw); err == nil {
			t.Errorf("accepted provider URL %q", raw)
		}
	}
}

func TestLaunchAgentPrompt(t *testing.T) {
	p := launchPrompt("https://user:secret@server.test/?token=private", "sbx_example", []launchPort{{Kind: "viewer", Port: 6080, Path: "private-session"}})
	for _, want := range []string{"sandbox get sbx_example", "sandbox exec sbx_example", "sandbox port sbx_example 6080"} {
		if !strings.Contains(p, want) {
			t.Errorf("missing %q in %q", want, p)
		}
	}
	if !strings.Contains(p, "https://server.test") || strings.Contains(p, "private-session") || strings.Contains(p, "token=") || strings.Contains(p, "secret@") {
		t.Fatal("desktop path in handoff")
	}
}

func TestLaunchCancellationAndCapabilityDiscovery(t *testing.T) {
	c := realServer(t)
	root := newRoot()
	var output strings.Builder
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetIn(strings.NewReader("\n\n\n\n900\nn\n"))
	root.SetArgs([]string{"sandbox", "launch"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"local · devhost", "does not advertise port ingress", "900 seconds", "Cancelled."} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("missing %q in %s", want, output.String())
		}
	}
	list, err := c.ListSandboxes(t.Context(), nil)
	if err != nil || len(list.Items) != 0 {
		t.Fatalf("cancelled launch created sandboxes: %v %v", list.Items, err)
	}
}

func TestLaunchOnlyExposesRunningSandboxAndKeepsPartialSuccess(t *testing.T) {
	seen := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sandboxes/sbx_existing/ports" || r.Method != "POST" {
			t.Errorf("unexpected recreation or other call %s %s", r.Method, r.URL.Path)
		}
		seen++
		var req api.PortURL
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Port == 6080 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			writeLocalJSON(w, api.ErrorEnvelope{Error: api.Errorf(api.CodeUnsupportedOperation, "desktop route unavailable")})
			return
		}
		writeLocalJSON(w, api.PortURL{Port: req.Port, URL: "https://example.test/access?sig=signed-secret"})
	}))
	defer s.Close()
	c := client.New(s.URL, "")
	ports := []launchPort{{Kind: "service", Port: 8080}, {Kind: "viewer", Port: 6080, Path: "viewer.html"}}
	sb := api.Sandbox{ID: "sbx_existing", Status: api.StatusQueued}
	result, err := connectLaunch(t.Context(), c, sb, ports)
	if err != nil || seen != 0 || len(result.Links) > 0 {
		t.Fatalf("exposed before running: %+v %v", result, err)
	}
	sb.Status = api.StatusRunning
	result, err = connectLaunch(t.Context(), c, sb, ports)
	if err != nil || seen != 2 || len(result.Links) != 2 || result.Links[0].URL == "" || result.Links[1].Error == "" || strings.Contains(result.Prompt, "signed-secret") {
		t.Fatalf("partial exposure: %+v %v", result, err)
	}
}
