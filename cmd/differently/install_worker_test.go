package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestInstallCloudflareWorkerWithEitherEnvironment(t *testing.T) {
	for _, cloud := range []string{"azure", "gcp"} {
		t.Run(cloud, func(t *testing.T) {
			req := wizardExample(cloud, "opensandbox")
			req.Router = "cloudflare"
			req.WorkerAccount = "0123456789abcdef0123456789abcdef"
			req.WorkerDomain = "api.example.test"
			req.WorkerOrigin = "https://origin.example.test"
			plan, err := makeInstallPlan(req)
			if err != nil {
				t.Fatal(err)
			}
			var config struct {
				Account string `json:"account_id"`
				Routes  []struct {
					Pattern string
					Custom  bool `json:"custom_domain"`
				}
				Vars map[string]string
			}
			err = json.Unmarshal(plan.WorkerConfig, &config)
			if err != nil || config.Account != req.WorkerAccount || len(config.Routes) != 1 ||
				!config.Routes[0].Custom || config.Routes[0].Pattern != req.WorkerDomain || config.Vars["API_ORIGIN"] != req.WorkerOrigin ||
				plan.APIURL != "https://"+req.WorkerDomain || len(plan.WorkerSHA256) != 64 || plan.Request.Cloud != cloud {
				t.Fatalf("wrong worker plan: %s %v", plan.WorkerConfig, err)
			}
			var bundle bytes.Buffer
			if err := writeInstallExport(&bundle, plan); err != nil {
				t.Fatal(err)
			}
			zipper, err := zip.NewReader(bytes.NewReader(bundle.Bytes()), int64(bundle.Len()))
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"values.yaml", "worker/wrangler.json", "worker/worker.mjs"} {
				file, err := zipper.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(file)
				file.Close()
				if err != nil || len(data) == 0 {
					t.Fatalf("empty or invalid %s", path)
				}
			}
			req.WorkerOrigin = plan.APIURL
			if _, err := makeInstallPlan(req); err == nil {
				t.Fatal("recursive origin was accepted")
			}
			req.WorkerOrigin = "https://origin.example.test"
			req.Execution, req.SharedKernel = "daytona", false
			if _, err := makeInstallPlan(req); err == nil || !strings.Contains(err.Error(), "private sandbox environment") {
				t.Fatalf("missing private environment: %v", err)
			}
		})
	}
}

func TestInstallWorkerPublicProbeRejectsPrivateDestinations(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "10.0.0.1", "100.64.0.1", "169.254.169.254", "::1", "::ffff:192.168.1.1", "fc00::1", "64:ff9b::7f00:1"} {
		if isPublicProbeAddress(netip.MustParseAddr(address)) {
			t.Errorf("allowed local or special address %s", address)
		}
	}
	for _, address := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		if !isPublicProbeAddress(netip.MustParseAddr(address)) {
			t.Errorf("refused public address %s", address)
		}
	}
	if _, err := publicInstallVersion(t.Context(), "https://127.0.0.1"); err == nil || !strings.Contains(err.Error(), "public Internet address") {
		t.Fatalf("loopback probe was not blocked: %v", err)
	}
}

func TestInstallWorkerChecksItsOwnAccountAndRejectsRedirectedOrigin(t *testing.T) {
	installFixture(t)
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "")
	original := toolRun
	const account = "0123456789abcdef0123456789abcdef"
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "wrangler" && strings.Join(args, " ") == "whoami --json" {
			return `{"loggedIn":true,"email":"worker@example.test","accounts":[{"id":"` + account + `","name":"Worker account"}]}`, nil
		}
		return original(ctx, name, args...)
	}
	if err := checkWorkerAccount(t.Context(), account); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", strings.Repeat("0", 32))
	if err := checkWorkerAccount(t.Context(), account); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("different environment account: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		default:
			t.Error("followed an origin redirect")
		}
	}))
	defer srv.Close()
	if _, err := loopbackInstallVersion(t.Context(), srv.URL); err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("origin redirect was not refused: %v", err)
	}
}
