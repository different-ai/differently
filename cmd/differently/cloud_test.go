package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestLocalCloudRoutesWithoutProject(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	a, base := startLocalAdmin(t, settings{})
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
