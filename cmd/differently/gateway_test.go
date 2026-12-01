package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGatewayDeployPlan(t *testing.T) {
	const secret = "dedicated-test-secret-never-in-plan"
	t.Setenv("DIFFERENTLY_GATEWAY_CREDENTIAL", secret)
	t.Setenv("PATH", t.TempDir()) // Planning must work even without Wrangler.
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "0123456789abcdef0123456789abcdef")

	var output bytes.Buffer
	cmd := gatewayCmd()
	cmd.SetOut(&output)
	args := []string{
		"deploy", "--domain", "sandboxes.example.test", "--zone", "example.test",
		"--control-origin", "http://control.private:8080",
		"--control-service", "10000000-0000-4000-8000-000000000001",
		"--pool-service", "gcp=10000000-0000-4000-8000-000000000003",
		"--pool-service", "azure=10000000-0000-4000-8000-000000000002",
	}
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	plan, suffix, _ := strings.Cut(output.String(), "\nPlan only.")
	if suffix == "" || strings.Contains(output.String(), secret) {
		t.Fatal("expected a plan without the credential")
	}
	var config struct {
		Account string `json:"account_id"`
		Routes  []struct{ Pattern string }
		Vars    struct {
			Pools map[string]string `json:"POOL_BINDINGS"`
		}
		VPC []vpcService `json:"vpc_services"`
	}
	if err := json.Unmarshal([]byte(plan), &config); err != nil {
		t.Fatal(err)
	}
	if config.Account != "0123456789abcdef0123456789abcdef" || len(config.Routes) != 1 ||
		config.Routes[0].Pattern != "https://*.sandboxes.example.test/*" || len(config.VPC) != 3 ||
		config.Vars.Pools["azure"] != "RUNTIME_0" || config.Vars.Pools["gcp"] != "RUNTIME_1" {
		t.Fatalf("unexpected Worker plan: %s", plan)
	}

	dir := filepath.Join(t.TempDir(), "gateway")
	cmd = gatewayCmd()
	cmd.SetOut(&output)
	cmd.SetArgs(append(args, "--export-dir", dir))
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 || files[0].Name() != "worker.mjs" || files[1].Name() != "wrangler.json" {
		t.Fatalf("unexpected exported contents: %v, %v", files, err)
	}
	configBytes, err := os.ReadFile(filepath.Join(dir, "wrangler.json"))
	if err != nil || string(configBytes) != plan {
		t.Fatal("exported configuration differs from the reviewed plan")
	}
}
