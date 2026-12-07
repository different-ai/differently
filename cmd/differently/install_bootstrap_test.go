package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/version"
)

// bootstrapFixture is installFixture with a setup file holding an Azure and
// a Google Cloud target, this CLI as a release, and a fake checksums.txt.
func bootstrapFixture(t *testing.T, cluster string) (file string, checksums *int) {
	t.Helper()
	installFixture(t)
	oldVersion, oldSum := version.Version, bootstrapChecksum
	t.Cleanup(func() {
		version.Version, bootstrapChecksum = oldVersion, oldSum
		bootstrapSumsMu.Lock()
		bootstrapSums = map[string]string{}
		bootstrapSumsMu.Unlock()
	})
	version.Version = "v0.1.0-rc.7"
	calls := 0
	bootstrapChecksum = func(_ context.Context, release string) (string, error) {
		calls++
		if release != "v0.1.0-rc.7" {
			return "", errors.New("unexpected release " + release)
		}
		return exampleSum, nil
	}
	file = filepath.Join(t.TempDir(), "differently.yaml")
	body := "version: 2\ninstallation: pilot\ncluster:\n  name: " + cluster + "\nruntime: {opensandbox: true}\ntargets:\n" +
		"  azure:\n    cloud: azure\n    account: fixture-subscription\n    location: eastus\n    resourceGroup: pilot\n" +
		"  gcp:\n    cloud: gcp\n    account: fixture-project\n    location: us-central1-a\n"
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return file, &calls
}

func bootstrapFixes(host installHost) []installFix {
	var out []installFix
	for _, fix := range host.Fixes {
		if fix.ID == fixBootstrap {
			out = append(out, fix)
		}
	}
	return out
}

func discoveryHost(d installDiscovery, cloud string) installHost {
	for _, host := range d.Hosts {
		if host.Platform == cloud {
			return host
		}
	}
	return installHost{}
}

func TestInstallOffersThePortalApprovalWithoutAzureCLI(t *testing.T) {
	file, calls := bootstrapFixture(t, "differently")
	good := toolLook
	toolLook = func(name string) (string, error) {
		if name == "az" {
			return "", errors.New("missing")
		}
		return good(name)
	}
	d := installCloudDiscovery(t.Context(), settings{URL: "http://127.0.0.1:1"}, installCloudSelection{})
	installBootstrapFixes(t.Context(), &d, file)
	azure := discoveryHost(d, "azure")
	if azure.Installed {
		t.Fatalf("az is missing: %+v", azure)
	}
	fixes := bootstrapFixes(azure)
	if len(fixes) != 1 {
		t.Fatalf("approval steps: %+v", azure.Fixes)
	}
	fix := fixes[0]
	if fix.Label != "Create differently from the Azure portal" || len(fix.Commands) != 0 ||
		!strings.HasPrefix(fix.Link, "https://portal.azure.com/#create/Microsoft.Template/uri/https%3A%2F%2Fraw.githubusercontent.com%2Fdifferent-ai%2Fdifferently%2Fv0.1.0-rc.7%2Fdeploy%2Fbootstrap%2Fazure.json") {
		t.Fatalf("step: %+v", fix)
	}
	if len(fix.Steps) != 3 || !strings.Contains(fix.Steps[0], "fixture-subscription") || !strings.Contains(fix.Detail, "resource group pilot") {
		t.Fatalf("sign in to the named subscription, review, approve: %+v", fix)
	}
	var setup bootstrapSetup
	if err := json.Unmarshal([]byte(fix.Setup), &setup); err != nil || setup.Release != "v0.1.0-rc.7" || setup.SHA256 != exampleSum ||
		len(setup.File.Targets) != 1 || setup.File.Targets[0].Account != "fixture-subscription" {
		t.Fatalf("setup: %v %+v", err, setup)
	}
	// Google Cloud has no bootstrap yet, so its target gets no approval step.
	if gcp := discoveryHost(d, "gcp"); len(bootstrapFixes(gcp)) != 0 {
		t.Fatalf("gcp: %+v", gcp.Fixes)
	}
	// A refresh does not read the release's checksums again.
	installBootstrapFixes(t.Context(), &d, file)
	if *calls != 1 {
		t.Fatalf("checksums read %d times", *calls)
	}
}

func TestInstallOffersThePortalApprovalUntilTheClusterIsThere(t *testing.T) {
	// Signed in, and the subscription has private-aks but not the setup
	// file's cluster: the approval is offered beside the create step.
	file, _ := bootstrapFixture(t, "differently")
	d := installCloudDiscovery(t.Context(), settings{URL: "http://127.0.0.1:1"}, installCloudSelection{})
	installBootstrapFixes(t.Context(), &d, file)
	if fixes := bootstrapFixes(discoveryHost(d, "azure")); len(fixes) != 1 || fixes[0].Link == "" {
		t.Fatalf("signed in, cluster missing: %+v", fixes)
	}
	// Once discovery lists the cluster, the step is gone.
	file, _ = bootstrapFixture(t, "private-aks")
	d = installCloudDiscovery(t.Context(), settings{URL: "http://127.0.0.1:1"}, installCloudSelection{})
	installBootstrapFixes(t.Context(), &d, file)
	if fixes := bootstrapFixes(discoveryHost(d, "azure")); len(fixes) != 0 {
		t.Fatalf("cluster present: %+v", fixes)
	}
	// No setup file, no step.
	d = installCloudDiscovery(t.Context(), settings{URL: "http://127.0.0.1:1"}, installCloudSelection{})
	installBootstrapFixes(t.Context(), &d, "")
	if fixes := bootstrapFixes(discoveryHost(d, "azure")); len(fixes) != 0 {
		t.Fatalf("no setup file: %+v", fixes)
	}
}

func TestInstallPortalApprovalSaysWhyWithoutARelease(t *testing.T) {
	file, _ := bootstrapFixture(t, "differently")
	version.Version = "0.1.0-dev"
	d := installCloudDiscovery(t.Context(), settings{URL: "http://127.0.0.1:1"}, installCloudSelection{})
	installBootstrapFixes(t.Context(), &d, file)
	fixes := bootstrapFixes(discoveryHost(d, "azure"))
	if len(fixes) != 1 || fixes[0].Link != "" || fixes[0].Setup != "" || !strings.Contains(fixes[0].Detail, "development build") {
		t.Fatalf("dev build: %+v", fixes)
	}
	version.Version = "v0.1.0-rc.7"
	bootstrapChecksum = func(context.Context, string) (string, error) {
		return "", errors.New("could not read checksums.txt: offline")
	}
	d = installCloudDiscovery(t.Context(), settings{URL: "http://127.0.0.1:1"}, installCloudSelection{})
	installBootstrapFixes(t.Context(), &d, file)
	if fixes = bootstrapFixes(discoveryHost(d, "azure")); len(fixes) != 1 || fixes[0].Link != "" || !strings.Contains(fixes[0].Detail, "offline") {
		t.Fatalf("offline: %+v", fixes)
	}
}

func TestInstallNeverRunsThePortalApproval(t *testing.T) {
	bootstrapFixture(t, "differently")
	_, commands, err := resolveInstallFix(t.Context(), installFixRequest{Cloud: "azure", Account: "fixture-subscription", Fix: fixBootstrap})
	if err == nil || commands != nil || !strings.Contains(err.Error(), "cloud's console") {
		t.Fatalf("ran an approval step: %v %v", commands, err)
	}
}

func TestInstallStatusRouteCarriesThePortalApproval(t *testing.T) {
	file, _ := bootstrapFixture(t, "differently")
	good := toolLook
	toolLook = func(name string) (string, error) {
		if name == "az" {
			return "", errors.New("missing")
		}
		return good(name)
	}
	a := &localConsole{setupFile: file, upstream: settings{URL: "http://127.0.0.1:1"}}
	mux := http.NewServeMux()
	a.installRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/local/install/status", nil))
	var d installDiscovery
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body)
	}
	fixes := bootstrapFixes(discoveryHost(d, "azure"))
	if len(fixes) != 1 || fixes[0].Link == "" || fixes[0].Setup == "" || len(fixes[0].Steps) != 3 {
		t.Fatalf("route: %+v", discoveryHost(d, "azure"))
	}
}
