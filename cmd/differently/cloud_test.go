package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestLocalCloudRoutesWithoutProject(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	a, base := startLocalConsole(t, settings{})
	c := signedIn(t, a, base)
	if code, _ := body(t)(http.Get(base + "/local/cloud/inventory")); code != 403 {
		t.Fatal(code)
	}
	if code, s := body(t)(c.Get(base + "/local/cloud/inventory")); code != 200 || !strings.Contains(s, "Could not list subscriptions") {
		t.Fatal(code, s)
	}
	if code, s := body(t)(c.Post(base+"/local/cloud/compare", "application/json", strings.NewReader(`{"version":1,"resources":[{"provider":"GCP","scope":"test-project","id":"vm"}]}`))); code != 200 || !strings.Contains(s, "Not verified") {
		t.Fatal(code, s)
	}
	step := `{"cloud":"gcp","account":"test-project","fix":"enable-api"}`
	if code, _ := body(t)(http.Post(base+"/local/cloud/fix", "application/json", strings.NewReader(step))); code != 403 {
		t.Fatal(code)
	}
	if code, s := body(t)(c.Post(base+"/local/cloud/fix", "application/json", strings.NewReader(step))); code != 409 || !strings.Contains(s, "latest scan did not find") {
		t.Fatal(code, s)
	}
	if code, _ := body(t)(c.Post(base+"/local/cloud/secrets", "text/plain", strings.NewReader("{}"))); code != 415 {
		t.Fatal(code)
	}
	if code, s := body(t)(c.Post(base+"/local/cloud/secrets", "application/json", strings.NewReader(`{"name":"test","value":"private-test-only","project":"test-project"}`))); code != 200 || !strings.Contains(s, "Failed") || strings.Contains(s, "private-test-only") {
		t.Fatal(code)
	}
	req, _ := http.NewRequest("POST", base+"/local/cloud/secrets", strings.NewReader("{}"))
	req.Header.Set("Origin", "https://other.example")
	req.Header.Set("Content-Type", "application/json")
	if code, _ := body(t)(c.Do(req)); code != 403 {
		t.Fatal(code)
	}
}

func TestPlacementExportRoundTripsAgainstServer(t *testing.T) {
	c := realServer(t)
	f := setup(t, "pools:\n  - name: extra\n    adapter: fake\n    region: eastus\n    maxConcurrency: 3\npolicy:\n  allowedPools: [extra]\ntemplates:\n  - name: standard\n    pools: [extra]\n")
	mustCLI(t, "apply", "-f", f)
	output := mustCLI(t, "setup", "export")
	if strings.Contains(output, "credentials:") || strings.Contains(output, "updatedAt:") {
		t.Fatal("unexpected fields in exported placement")
	}
	if !strings.Contains(output, "extra") {
		t.Fatal("missing pool")
	}
	diff, err := loadPlan(t.Context(), c, setup(t, output), false)
	if err != nil || len(diff) != 0 {
		t.Fatalf("round trip: %v, %v", diff, err)
	}
}

func TestCloudCLIWithoutCachedData(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	output := mustCLI(t, "cloud", "inventory", "-o", "json")
	if !strings.Contains(output, "Could not list subscriptions") || !strings.Contains(output, "Could not list projects") {
		t.Fatal(output)
	}
	out, _, err := runCLI(t, "fixture-value", "cloud", "secrets", "publish", "my-key", "--gcp-project", "test-project", "-o", "json")
	if err == nil || !strings.Contains(out, "Failed") || strings.Contains(out, "fixture-value") {
		t.Fatalf("redacted failure %v %q", err, out)
	}
}
