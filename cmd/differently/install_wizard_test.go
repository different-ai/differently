package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/different-ai/differently/pkg/api"
	"sigs.k8s.io/yaml"
)

func installFixture(t *testing.T) {
	t.Helper()
	oldLook, oldRun := toolLook, toolRun
	t.Cleanup(func() { toolLook, toolRun = oldLook, oldRun })
	toolLook = func(name string) (string, error) { return "/tool/" + name, nil }
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(command, "gcloud auth list"):
			return `[{"account":"operator@example.test","status":"ACTIVE"},{"account":"other@example.test"}]`, nil
		case command == "gcloud config get-value project":
			return "fixture-project\n", nil
		case strings.HasPrefix(command, "gcloud projects list --account=other@example.test"):
			return `[{"projectId":"other-project","name":"Other Project"}]`, nil
		case strings.HasPrefix(command, "gcloud projects list --account=operator@example.test"):
			return `[{"projectId":"fixture-project","name":"Fixture Project"}]`, nil
		case strings.HasPrefix(command, "gcloud container clusters list --project=other-project --account=other@example.test"):
			return `[{"name":"other-gke","location":"us-west1","status":"RUNNING","endpoint":"other-gke.example.test"}]`, nil
		case strings.HasPrefix(command, "gcloud container clusters list"):
			return `[{"name":"private-gke","location":"us-central1","status":"RUNNING","endpoint":"gke.example.test"}]`, nil
		case strings.HasPrefix(command, "az account list"):
			return `[{"id":"fixture-subscription","name":"Fixture Subscription","isDefault":true,"user":{"name":"azure@example.test"}},{"id":"other-subscription","name":"Other Subscription","user":{"name":"other-azure@example.test"}}]`, nil
		case strings.HasPrefix(command, "az aks list --subscription other-subscription"):
			return `[{"name":"other-aks","location":"westus","provisioningState":"Succeeded","fqdn":"other-aks.example.test"}]`, nil
		case strings.HasPrefix(command, "az aks list"):
			return `[{"name":"private-aks","location":"eastus","provisioningState":"Succeeded","fqdn":"aks.example.test"}]`, nil
		case command == "kubectl config get-contexts -o name":
			return "gke_fixture-project_us-central1_private-gke\nprivate-aks\ngke_other-project_us-west1_other-gke\nother-aks\n", nil
		case strings.Contains(command, "kubectl config view --context gke_other"):
			return "https://other-gke.example.test", nil
		case strings.Contains(command, "kubectl config view --context gke_"):
			return "https://gke.example.test", nil
		case strings.Contains(command, "kubectl config view --context other-aks"):
			return "https://other-aks.example.test", nil
		case strings.Contains(command, "kubectl config view --context private-aks"):
			return "https://aks.example.test", nil
		case command == "kubectl --context private-aks get nodes -o json":
			return `{"items":[{"status":{"allocatable":{"devices.kubevirt.io/kvm":"1"}}}]}`, nil
		case strings.Contains(command, "kubectl --context gke_") && strings.Contains(command, "get nodes"):
			return `{"items":[{"status":{"allocatable":{}}}]}`, nil

		default:
			return "", errors.New("unrecognized test command")
		}
	}
}

func wizardExample(cloud, execution string) installRequest {
	req := installRequest{Name: "pilot", Cloud: cloud, Execution: execution, SharedKernel: execution == "opensandbox"}
	switch cloud {
	case "gcp":
		req.Account, req.Context, req.Region = "fixture-project", "gke_fixture-project_us-central1_private-gke", "us-central1"
	case "azure":
		req.Account, req.Context, req.Region = "fixture-subscription", "private-aks", "eastus"
	}
	return req
}

func TestInstallCloudReadinessSeparatesSignInAndTarget(t *testing.T) {
	installFixture(t)
	for _, cloud := range []string{"azure", "gcp"} {
		if host := installCloudHost(t.Context(), cloud, installCloudSelection{}); !host.Installed || !host.SignedIn || !host.Ready || len(host.Targets) != 1 {
			t.Fatalf("ready %s: %+v", cloud, host)
		}
	}
	good := toolRun
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "az" && args[0] == "account" {
			return "", errors.New("signed out")
		}
		if name == "kubectl" && args[1] == "view" {
			return "https://unrelated.example.test", nil
		}
		return good(ctx, name, args...)
	}
	if host := installCloudHost(t.Context(), "azure", installCloudSelection{}); !host.Installed || host.SignedIn || host.Ready {
		t.Fatalf("signed-out Azure: %+v", host)
	}
	if host := installCloudHost(t.Context(), "gcp", installCloudSelection{}); !host.SignedIn || host.Ready {
		t.Fatalf("mismatched GCP context: %+v", host)
	}
	toolLook = func(name string) (string, error) { return "", errors.New("missing") }
	if host := installCloudHost(t.Context(), "gcp", installCloudSelection{}); host.Installed || host.Ready {
		t.Fatalf("missing gcloud: %+v", host)
	}
}

func TestInstallSelectsAndRevalidatesTheReviewedCloudDestination(t *testing.T) {
	installFixture(t)
	for _, spec := range []struct{ cloud, account, identity, kubeContext, region string }{
		{"azure", "other-subscription", "other-azure@example.test", "other-aks", "westus"},
		{"gcp", "other-project", "other@example.test", "gke_other-project_us-west1_other-gke", "us-west1"},
	} {
		t.Run(spec.cloud, func(t *testing.T) {
			host := installCloudHost(t.Context(), spec.cloud, installCloudSelection{Account: spec.account, Identity: spec.identity})
			if !host.Ready || host.Account != spec.account || host.Identity != spec.identity || len(host.Targets) != 1 || host.Targets[0].Context != spec.kubeContext {
				t.Fatalf("selected destination: %+v", host)
			}
			req := wizardExample(spec.cloud, "opensandbox")
			req.Account, req.Context, req.Region = spec.account, spec.kubeContext, spec.region
			req.CloudIdentity = "unexpected@example.test"
			plan, err := makeInstallPlan(req)
			if err != nil {
				t.Fatal(err)
			}
			err = deployInstall(t.Context(), plan, "", settings{}, func(step string) {
				t.Errorf("began deployment with a changed CLI identity: %s", step)
			})
			if err == nil || !strings.Contains(err.Error(), "reviewed CLI identity") {
				t.Fatalf("changed identity: %v", err)
			}
		})
	}
}

func TestInstallRenderBothCloudsAndHostedModes(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is needed to render the bundled chart")
	}
	for _, spec := range []struct{ cloud, provider, overflow, policy string }{
		{"azure", "opensandbox", "", "never"},
		{"gcp", "opensandbox", "", "never"},
		{"azure", "daytona", "", "allowed"},
		{"gcp", "freestyle", "", "allowed"},
		{"azure", "opensandbox", "daytona", "overflow"},
		{"gcp", "opensandbox", "freestyle", "overflow"},
	} {
		t.Run(spec.cloud+"-"+spec.provider+"-"+spec.overflow, func(t *testing.T) {
			req := wizardExample(spec.cloud, spec.provider)
			req.Overflow = spec.overflow
			plan, err := makeInstallPlan(req)
			if err != nil {
				t.Fatal(err)
			}
			again, err := makeInstallPlan(plan.Request)
			if err != nil || plan.ID != again.ID {
				t.Fatal("reviewed plan is not deterministic")
			}
			var v struct {
				Config struct{ Policy struct{ External string } }
			}
			if err := yaml.Unmarshal([]byte(plan.Values), &v); err != nil || v.Config.Policy.External != spec.policy {
				t.Fatalf("expected %s placement, values were %s", spec.policy, plan.Values)
			}
			var archive bytes.Buffer
			if err := writeInstallExport(&archive, plan); err != nil {
				t.Fatal(err)
			}
			zipped, err := zip.NewReader(bytes.NewReader(archive.Bytes()), int64(archive.Len()))
			if err != nil || len(zipped.File) != 5 {
				t.Fatalf("incorrect plan export: %v", err)
			}
			dir := t.TempDir()
			chart, version, _, err := embeddedInstallChart()
			if err != nil {
				t.Fatal(err)
			}
			chartPath, values := filepath.Join(dir, "differently-"+version+".tgz"), filepath.Join(dir, "values.yaml")
			if err := os.WriteFile(chartPath, chart, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(values, []byte(plan.Values), 0600); err != nil {
				t.Fatal(err)
			}
			result, err := exec.Command(helm, "template", req.Name, chartPath, "--namespace", req.Name, "--values", values).CombinedOutput()
			if err != nil {
				t.Fatalf("render failed: %v\n%s", err, result)
			}
			render := bytes.ReplaceAll(result, []byte(`"`), nil)
			if !bytes.Contains(render, []byte("name: pilot-server")) ||
				!bytes.Contains(render, []byte("claimName: pilot-data")) ||
				!bytes.Contains(render, []byte("name: pilot-operator")) {
				t.Fatalf("render missing control deployment, volume or Secret reference")
			}
			// The private pool reads execd release-1.2.0's output as it is.
			if private := spec.provider == "opensandbox"; private != bytes.Contains(render, []byte("lineEndings: kept")) {
				t.Fatalf("lineEndings: kept in the rendered pool is %v, want %v", !private, private)
			}
		})
	}
	bad := wizardExample("gcp", "opensandbox")
	bad.SharedKernel = false
	if _, err := makeInstallPlan(bad); err == nil {
		t.Fatal("unconfirmed shared kernel was accepted")
	}
	if _, err := makeInstallPlan(wizardExample("aws", "daytona")); err == nil {
		t.Fatal("unsupported platform was accepted")
	}
}

func TestInstallPartialRetryPreservesSecretsAndUsesReviewedChart(t *testing.T) {
	installFixture(t)
	saved := runInstallCommand
	t.Cleanup(func() { runInstallCommand = saved })
	secrets := map[string]string{}
	var attempts, rendered, violations int
	runInstallCommand = func(_ context.Context, input []byte, name string, args ...string) ([]byte, error) {
		if name == "helm" {
			attempts++
			for i, arg := range args {
				if arg == "--values" {
					content, err := os.ReadFile(args[i+1])
					if err != nil || !bytes.Contains(content, []byte("ttlSeconds: 900")) {
						violations++
					}
				}
			}
			if attempts == 1 {
				return []byte("simulated interrupted rollout"), errors.New("failed")
			}
			rendered++
			return nil, nil
		}
		command := strings.Join(args, " ")
		if strings.Contains(command, "get service opensandbox-server") {
			return []byte("service/opensandbox-server"), nil
		}
		if i := strings.Index(command, "get secret "); i >= 0 {
			name := strings.Fields(command[i+len("get secret "):])[0]
			if secrets[name] != "" {
				return []byte("secret/" + name), nil
			}
			return nil, nil
		}
		if len(input) > 0 {
			var obj struct {
				Kind     string
				Metadata map[string]string
				Data     map[string]string
			}
			if json.Unmarshal(input, &obj) != nil {
				violations++
			}
			if obj.Kind == "Secret" {
				key := obj.Metadata["name"]
				if secrets[key] != "" {
					violations++
				}
				for _, value := range obj.Data {
					secrets[key] = value
				}
			}
		}
		return nil, nil
	}
	plan, err := makeInstallPlan(wizardExample("azure", "freestyle"))
	if err != nil {
		t.Fatal(err)
	}
	if err := deployInstall(t.Context(), plan, "test-key", settings{}, func(string) {}); err == nil || !strings.Contains(err.Error(), "interrupted rollout") {
		t.Fatalf("wrong deployment error: %v", err)
	}
	first := secrets["pilot-operator"]
	if err := deployInstall(t.Context(), plan, "", settings{}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if first == "" || secrets["pilot-operator"] != first || len(secrets) != 3 || attempts != 2 || rendered != 1 || violations != 0 {
		t.Fatalf("retry did not preserve prerequisites or apply the same plan")
	}
}

func TestInstallRejectsMissingPrivateRuntimeBeforeApplyingResources(t *testing.T) {
	installFixture(t)
	old := runInstallCommand
	t.Cleanup(func() { runInstallCommand = old })
	runInstallCommand = func(_ context.Context, input []byte, tool string, args ...string) ([]byte, error) {
		if tool != "kubectl" || len(input) != 0 || !strings.Contains(strings.Join(args, " "), "get service opensandbox-server") {
			t.Fatal("the installer modified the cluster without a runtime")
		}
		return []byte("service was not found"), errors.New("missing")
	}
	plan, err := makeInstallPlan(wizardExample("gcp", "opensandbox"))
	if err != nil {
		t.Fatal(err)
	}
	if err := deployInstall(t.Context(), plan, "", settings{}, func(string) {}); err == nil || !strings.Contains(err.Error(), "OpenSandbox runtime service is required") {
		t.Fatalf("missing runtime did not produce an actionable error: %v", err)
	}
}

func TestInstallExistingProviderOnlyRoutesWithExplicitOptIn(t *testing.T) {
	for _, provider := range []string{"daytona", "freestyle"} {
		t.Run(provider, func(t *testing.T) {
			credential := onboardingSecretName(provider, provider)
			var update api.PlacementPolicy
			var enabled bool
			var mu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				send := func(value any) { _ = json.NewEncoder(w).Encode(value) }
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/admin/pools/" + provider:
					send(api.Pool{Name: provider, Adapter: provider, Trust: api.TrustExternal, Enabled: enabled,
						CredentialRef: "secret:" + credential, Capabilities: []string{"exec"}, Health: &api.PoolHealth{Status: "healthy"}})
				case "GET /v1/admin/secrets":
					send(api.List[api.Secret]{Items: []api.Secret{{Name: credential}}})
				case "GET /v1/policies":
					send(api.List[api.PlacementPolicy]{Items: []api.PlacementPolicy{{Scope: "global",
						External: api.ExternalNever, DeniedPools: []string{"restricted"}}}})
				case "PATCH /v1/admin/pools/" + provider:
					var body struct {
						Enabled        bool
						MaxConcurrency int
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.Enabled || body.MaxConcurrency != 3 {
						t.Errorf("bad provider enable or limits: %+v, %v", body, err)
					}
					enabled = body.Enabled
					send(api.Pool{})
				case "PUT /v1/policies/global":
					if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
						t.Error(err)
					}
					send(update)
				default:
					t.Errorf("unexpected operation %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			connection := settings{URL: server.URL, APIKey: "local-fixture"}
			for _, mode := range []string{"connect", "overflow", "only"} {
				req := wizardExample("existing", provider)
				req.ExistingMode = mode
				plan, err := makeInstallPlan(req)
				if err != nil {
					t.Fatal(err)
				}
				if err := deployInstall(t.Context(), plan, "", connection, func(string) {}); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				checkedEnabled, checkedPolicy := enabled, update
				mu.Unlock()
				switch mode {
				case "connect":
					if checkedEnabled || checkedPolicy.Scope != "" {
						t.Fatal("connection enabled placement")
					}
				case "overflow":
					if !checkedEnabled || checkedPolicy.External != api.ExternalOverflow || len(checkedPolicy.ExternalPools) != 1 {
						t.Fatalf("overflow not explicitly selected: %+v", checkedPolicy)
					}
				case "only":
					if checkedPolicy.External != api.ExternalAllowed || len(checkedPolicy.AllowedPools) != 1 || checkedPolicy.AllowedPools[0] != provider ||
						len(checkedPolicy.DeniedPools) != 1 {
						t.Fatalf("external-only routing lost existing policy or selected wrong pool: %+v", checkedPolicy)
					}
				}
			}
		})
	}
}

func TestInstallDefaultsToSelectedCloudAndSupportsPreparedVMs(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is needed to check rendered deployment")
	}
	installFixture(t)
	for _, cloud := range []string{"azure", "gcp"} {
		t.Run(cloud, func(t *testing.T) {
			ordinary, err := makeInstallPlan(wizardExample(cloud, "opensandbox"))
			if err != nil || ordinary.Request.PrivateRuntime != "kubernetes" ||
				!strings.Contains(ordinary.ExecutionLocation, ordinary.Request.Region) {
				t.Fatalf("execution did not default to the selected cloud: %+v, %v", ordinary, err)
			}
			req := ordinary.Request
			req.PrivateRuntime, req.FastSandboxTemplate = "fastsandbox", "prepared-workstation"
			req.SharedKernel = false
			vm, err := makeInstallPlan(req)
			if err != nil || vm.Isolation != "MicroVM" || vm.ExecutionLocation != ordinary.ExecutionLocation {
				t.Fatalf("prepared VM did not stay in selected cloud: %+v, %v", vm, err)
			}
			dir := t.TempDir()
			chart, version, _, err := embeddedInstallChart()
			if err != nil {
				t.Fatal(err)
			}
			chartPath, values := filepath.Join(dir, "differently-"+version+".tgz"), filepath.Join(dir, "values.yaml")
			if err := os.WriteFile(chartPath, chart, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(values, []byte(vm.Values), 0600); err != nil {
				t.Fatal(err)
			}
			rendered, err := exec.Command(helm, "template", "pilot", chartPath, "--namespace", "pilot", "-f", values).CombinedOutput()
			if err != nil || !bytes.Contains(rendered, []byte("runtime: fastsandbox")) ||
				!bytes.Contains(rendered, []byte("templateId: prepared-workstation")) {
				t.Fatalf("VM override did not render: %v\n%s", err, rendered)
			}
			if cloud == "gcp" {
				err := deployInstall(t.Context(), vm, "", settings{}, func(string) {})
				if err == nil || !strings.Contains(err.Error(), "does not advertise KVM") {
					t.Fatalf("GCP fixture without KVM was not blocked: %v", err)
				}
			}
		})
	}
	blocked := wizardExample("cloudflare", "opensandbox")
	if _, err := makeInstallPlan(blocked); err == nil || !strings.Contains(err.Error(), "choose Azure or Google Cloud") {
		t.Fatalf("Cloudflare VM request was not explained: %v", err)
	}
}
