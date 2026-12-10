package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The opt-in kind run exercises the managed provider path with real Helm,
// Secrets and rollouts. Only provider HTTP is intercepted. The caller's
// cluster must already have the example's node:22.15.0-alpine image.
func TestEdgeManagedNeedsOnKind(t *testing.T) {
	kube := os.Getenv("DIFFERENTLY_EDGE_KIND_CONTEXT")
	if kube == "" {
		t.Skip("set DIFFERENTLY_EDGE_KIND_CONTEXT to a local kind cluster")
	}
	if !strings.HasPrefix(kube, "kind-") {
		t.Fatal("expected a kind context")
	}
	ns := "edge-test-" + strings.ToLower(rand.Text()[:12])
	kubectl := func(args ...string) []byte {
		t.Helper()
		args = append([]string{"--context", kube}, args...)
		out, err := exec.Command("kubectl", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("kubectl: %v: %s", err, out)
		}
		return out
	}
	kubectl("create", "namespace", ns)
	t.Cleanup(func() { kubectl("delete", "namespace", ns, "--wait=false") })
	dir := t.TempDir()
	if err := copyDir("../../examples/stacks/edge", dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "differently.yaml")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(b), "context: lab", "context: "+kube+"\n    namespace: "+ns, 1)
	if err := os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	api := &edgeAPIs{t: t}
	old := edgeTransport
	edgeTransport = api
	t.Cleanup(func() { edgeTransport = old })
	t.Setenv("CLOUDFLARE_API_TOKEN", "cf-test-token")
	t.Setenv("VERCEL_TOKEN", "vc-test-token")

	mustCLI(t, "diff", "-f", file)
	mustCLI(t, "apply", "-f", file)
	mustCLI(t, "diff", "--exit-code", "-f", file)
	mustCLI(t, "apply", "-f", file)
	if api.uploads != 1 || api.previews != 1 || api.migrations != 1 || api.routes != 1 {
		t.Fatal("unexpected provider writes on repeat apply")
	}
	var secret struct{ Data map[string]string }
	if err := json.Unmarshal(kubectl("-n", ns, "get", "secret", "visitor", "-o", "json"), &secret); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(secret.Data["VISITS_URL"])
	if err != nil || string(raw) != "https://"+api.worker+".example.workers.dev" {
		t.Fatal("missing Worker connection")
	}
	out, err := exec.Command("helm", "get", "values", "visitor", "--kube-context", kube, "-n", ns, "-o", "json").Output()
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := json.Unmarshal(out, &values); err != nil || values["greetingUrl"] != "https://example-1.vercel.app/api/function" {
		t.Fatal("missing Function connection")
	}
	kubectl("-n", ns, "rollout", "status", "deployment/visitor", "--timeout=60s")
}
