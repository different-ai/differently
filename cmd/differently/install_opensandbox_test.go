package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInstallOpenSandboxIsOfferedForAClusterWithoutIt(t *testing.T) {
	clusterFixture(t)
	azure := installCloudHost(t.Context(), "azure", installCloudSelection{Platform: "azure"})
	index := slices.IndexFunc(azure.Fixes, func(f installFix) bool { return f.ID == fixOpenSandbox })
	if index < 0 || azure.Fixes[index].Context != "private-aks" || azure.Fixes[index].Cluster != "private-aks" || azure.Fixes[index].Location != "eastus" {
		t.Fatalf("Install OpenSandbox not offered: %+v", azure.Fixes)
	}
	for _, command := range azure.Fixes[index].Commands {
		if line := strings.Join(command, " "); strings.Contains(line, "--context") && !strings.Contains(line, "private-aks") {
			t.Fatalf("review names another context: %s", line)
		}
	}
	gcp := installCloudHost(t.Context(), "gcp", installCloudSelection{Platform: "gcp", Account: "fixture-project", Identity: "operator@example.test"})
	if slices.ContainsFunc(gcp.Fixes, func(f installFix) bool { return f.ID == fixOpenSandbox }) {
		t.Fatal("offered OpenSandbox where it runs")
	}
	if _, _, err := resolveInstallFix(t.Context(), installFixRequest{Cloud: "azure", Account: "fixture-subscription", Fix: fixOpenSandbox, Cluster: "other", Location: "eastus"}); err == nil {
		t.Fatal("installed into a cluster discovery did not offer")
	}
	if _, _, err := resolveInstallFix(t.Context(), installFixRequest{Cloud: "azure", Account: "fixture-subscription", Fix: fixOpenSandbox, Cluster: "private-aks", Location: "eastus"}); err != nil {
		t.Fatal(err)
	}
	toolLook = func(name string) (string, error) {
		if name == "helm" {
			return "", os.ErrNotExist
		}
		return "/tool/" + name, nil
	}
	if host := installCloudHost(t.Context(), "azure", installCloudSelection{Platform: "azure"}); slices.ContainsFunc(host.Fixes, func(f installFix) bool { return f.ID == fixOpenSandbox }) {
		t.Fatal("offered OpenSandbox without Helm")
	}
}

func TestInstallOpenSandboxRunsTheChartsAndKeepsTheKeyOutOfArguments(t *testing.T) {
	old := runInstallCommand
	t.Cleanup(func() { runInstallCommand = old })
	for _, existing := range []bool{false, true} {
		var ran []string
		var stored string
		runInstallCommand = func(_ context.Context, input []byte, binary string, args ...string) ([]byte, error) {
			line := binary + " " + strings.Join(args, " ")
			ran = append(ran, line)
			if binary == "helm" {
				for i, arg := range args {
					if arg == "--values" {
						raw, err := os.ReadFile(args[i+1])
						if err != nil || !bytes.Contains(raw, []byte("docker.io/opensandbox/")) {
							t.Errorf("values file %s: %v", args[i+1], err)
						}
					}
				}
				if _, err := os.Stat(args[3]); err != nil {
					t.Errorf("chart %s not extracted", args[3])
				}
			}
			if strings.Contains(line, "get secret "+openSandboxKeySecret) && existing {
				return []byte("secret/" + openSandboxKeySecret), nil
			}
			if bytes.Contains(input, []byte(`"kind":"Secret"`)) {
				var secret struct{ Data map[string]string }
				_ = json.Unmarshal(input, &secret)
				raw, _ := base64.StdEncoding.DecodeString(secret.Data["api-key"])
				stored = string(raw)
			}
			return nil, nil
		}
		var progress []string
		if err := installOpenSandbox(t.Context(), "pilot-ctx", func(step string) { progress = append(progress, step) }); err != nil {
			t.Fatal(err)
		}
		want := []string{"kubectl --context pilot-ctx apply -f -", "helm upgrade --install base", "kubectl --context pilot-ctx -n opensandbox-system get secret opensandbox-api-key"}
		if !existing {
			want = append(want, "kubectl --context pilot-ctx -n opensandbox-system create -f -")
		}
		want = append(want, "helm upgrade --install opensandbox-controller", "helm upgrade --install opensandbox-server", "kubectl --context pilot-ctx -n opensandbox-system rollout status deployment/opensandbox-server")
		if len(ran) != len(want) {
			t.Fatalf("existing=%v ran %d commands:\n%s", existing, len(ran), strings.Join(ran, "\n"))
		}
		for i := range want {
			if !strings.HasPrefix(ran[i], want[i]) {
				t.Fatalf("existing=%v step %d: %s, want %s", existing, i, ran[i], want[i])
			}
		}
		if existing != (stored == "") || (!existing && len(stored) < 32) {
			t.Fatalf("existing=%v stored key %q", existing, stored)
		}
		for _, line := range ran {
			if stored != "" && strings.Contains(line, stored) {
				t.Fatal("the API key appeared in a command line")
			}
			if strings.Contains(line, "--kube-context") && !strings.Contains(line, "--kube-context pilot-ctx") {
				t.Fatalf("helm ran against another context: %s", line)
			}
		}
		if strings.Join(progress, "\n") == "" || (existing && !slices.Contains(progress, "Reusing the existing opensandbox-api-key Secret")) {
			t.Fatalf("progress: %v", progress)
		}
	}
}

func TestOpenSandboxChartsRenderWithTheWizardValues(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed")
	}
	dir, err := extractOpenSandboxCharts()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	render := func(chart, namespace string, values ...string) string {
		args := []string{"template", chart, filepath.Join(dir, chart), "--namespace", namespace}
		for _, file := range values {
			args = append(args, "--values", filepath.Join(dir, file))
		}
		out, err := exec.Command("helm", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("helm template %s: %v\n%s", chart, err, out)
		}
		return string(out)
	}
	base := render("base", "default")
	if !strings.Contains(base, "name: opensandbox-system") || !strings.Contains(base, "kind: CustomResourceDefinition") {
		t.Fatal("base chart did not render the namespace and CRDs")
	}
	controller := render("controller", openSandboxSystem, "controller-values.yaml")
	if !strings.Contains(controller, "docker.io/opensandbox/controller:"+openSandboxRelease.Controller) {
		t.Fatal("controller does not use the pinned Docker Hub image")
	}
	server := render("server", openSandboxSystem, "server-values.yaml")
	for _, want := range []string{"docker.io/opensandbox/server:" + openSandboxRelease.Server, "name: opensandbox-server", "OPENSANDBOX_SERVER_API_KEY",
		"name: " + openSandboxKeySecret, `namespace = "opensandbox"`, openSandboxRelease.Execd} {
		if !strings.Contains(server, want) {
			t.Fatalf("server render lacks %q", want)
		}
	}
	if strings.Contains(controller+server, "aliyuncs.com") {
		t.Fatal("a rendered image still points at the default mainland China registry")
	}
}

func TestInstallDeployStoresTheInstalledRuntimeKey(t *testing.T) {
	installFixture(t)
	old := runInstallCommand
	t.Cleanup(func() { runInstallCommand = old })
	stored := map[string]string{}
	runInstallCommand = func(_ context.Context, input []byte, binary string, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		switch {
		case strings.Contains(line, "get service opensandbox-server"):
			return []byte("service/opensandbox-server"), nil
		case strings.Contains(line, "get secret "+openSandboxKeySecret) && strings.Contains(line, "jsonpath"):
			return []byte(base64.StdEncoding.EncodeToString([]byte("installed-runtime-key"))), nil
		case strings.Contains(line, "get secret"):
			return nil, nil
		}
		if bytes.Contains(input, []byte(`"kind":"Secret"`)) {
			var secret struct {
				Metadata map[string]string
				Data     map[string]string
			}
			_ = json.Unmarshal(input, &secret)
			for _, value := range secret.Data {
				raw, _ := base64.StdEncoding.DecodeString(value)
				stored[secret.Metadata["name"]] = string(raw)
			}
		}
		return nil, nil
	}
	plan, err := makeInstallPlan(wizardExample("azure", "opensandbox"))
	if err != nil {
		t.Fatal(err)
	}
	if err := deployInstall(t.Context(), plan, "", settings{}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if stored["pilot-runtime"] != "installed-runtime-key" {
		t.Fatalf("runtime Secret: %v", stored)
	}
}

// TestLiveInstallOpenSandbox installs OpenSandbox into a real cluster:
//
//	DIFFERENTLY_LIVE_OPENSANDBOX_CONTEXT=my-context go test ./cmd/differently -run TestLiveInstallOpenSandbox -v
//
// It changes that cluster (namespaces opensandbox and opensandbox-system,
// cluster-wide CRDs) and leaves OpenSandbox installed. Run it twice to check
// that a second run reuses the stored key.
func TestLiveInstallOpenSandbox(t *testing.T) {
	kubeContext := os.Getenv("DIFFERENTLY_LIVE_OPENSANDBOX_CONTEXT")
	if kubeContext == "" {
		t.Skip("set DIFFERENTLY_LIVE_OPENSANDBOX_CONTEXT to install OpenSandbox into that cluster")
	}
	if err := installOpenSandbox(t.Context(), kubeContext, func(step string) { t.Log(step) }); err != nil {
		t.Fatal(err)
	}
	key, err := openSandboxKey(t.Context(), kubeContext)
	if err != nil || key == "" {
		t.Fatalf("stored key: %v", err)
	}
	out, err := exec.Command("kubectl", "--context", kubeContext, "-n", openSandboxSystem, "get", "service", "opensandbox-server", "-o", "name").CombinedOutput()
	if err != nil {
		t.Fatalf("service: %v %s", err, out)
	}
}
