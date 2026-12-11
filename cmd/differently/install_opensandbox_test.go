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
		if err := installOpenSandbox(t.Context(), "pilot-ctx", nil, func(step string) { progress = append(progress, step) }); err != nil {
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
	dir, err := extractOpenSandboxCharts(nil)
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
	if err := installOpenSandbox(t.Context(), kubeContext, nil, func(step string) { t.Log(step) }); err != nil {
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

func TestCloudOpenSandboxInstallsOnAContextAndCopiesTheKey(t *testing.T) {
	clouds := newFakeClouds(t)
	change := runInstallCommand
	var key string
	copied := map[string]string{}
	var lines []string
	runInstallCommand = func(ctx context.Context, input []byte, name string, args ...string) ([]byte, error) {
		line := name + " " + strings.Join(args, " ")
		lines = append(lines, line)
		var secret struct {
			Kind     string
			Metadata struct{ Namespace string }
			Data     map[string]string
		}
		if json.Unmarshal(input, &secret) == nil && secret.Kind == "Secret" {
			raw, _ := base64.StdEncoding.DecodeString(secret.Data["api-key"])
			if secret.Metadata.Namespace == openSandboxSystem {
				key = string(raw)
			} else {
				copied[secret.Metadata.Namespace] = string(raw)
			}
			return nil, nil
		}
		if strings.Contains(line, "get secret "+openSandboxKeySecret) {
			namespace := flag(args, "-n")
			switch {
			case strings.Contains(line, "jsonpath") && key != "":
				return []byte(base64.StdEncoding.EncodeToString([]byte(key))), nil
			case !strings.Contains(line, "jsonpath") && copied[namespace] != "":
				return []byte("secret/" + openSandboxKeySecret), nil
			}
			return nil, nil
		}
		return change(ctx, input, name, args...)
	}

	// A review installs nothing and exits 3.
	out, _, err := runCLI(t, "", "cloud", "opensandbox", "--context", "kind-dev", "--key-namespace", "differently")
	if exitCodeOf(err) != exitNotApplied || !strings.Contains(out, "+ Install OpenSandbox") || !strings.Contains(out, "+ Copy its API key") || clouds.runtimes["kind-dev"] {
		t.Fatalf("review: %v\n%s", err, out)
	}
	out, _, err = runCLI(t, "", "cloud", "opensandbox", "--context", "kind-dev", "--key-namespace", "differently", "--yes")
	if err != nil || !clouds.runtimes["kind-dev"] || len(key) < 32 || copied["differently"] != key {
		t.Fatalf("install: %v, installed=%v, copied=%v\n%s", err, clouds.runtimes["kind-dev"], copied["differently"] == key, out)
	}
	if !strings.Contains(out, "opensandbox.existingSecret="+openSandboxKeySecret) || !strings.Contains(out, "lineEndings=kept") {
		t.Fatalf("what comes next: %s", out)
	}
	for _, line := range append(lines, out) {
		if strings.Contains(line, key) {
			t.Fatalf("the API key appeared in a command line or the output: %s", line)
		}
	}

	// Again: the runtime is there, and the namespace's Secret is left alone.
	lines = nil
	_, errOut, err := runCLI(t, "", "cloud", "opensandbox", "--context", "kind-dev", "--key-namespace", "differently", "--yes")
	if err != nil || !strings.Contains(errOut, "left as it is") {
		t.Fatalf("second run: %v\n%s", err, errOut)
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "helm ") || strings.Contains(line, " create ") {
			t.Fatalf("a second run changed something: %s", line)
		}
	}

	// A runtime someone else installed has no Secret to copy from.
	clouds.runtimes["theirs"] = true
	key = ""
	if _, _, err = runCLI(t, "", "cloud", "opensandbox", "--context", "theirs", "--key-namespace", "differently", "--yes"); err == nil || !strings.Contains(err.Error(), "was not installed by Differently") {
		t.Fatalf("a foreign runtime: %v", err)
	}
	for args, want := range map[string]string{
		"": "--context",
		"--context c --key-namespace opensandbox-system": "--key-namespace",
		"--context c --key-namespace Bad_Name":           "--key-namespace",
	} {
		if _, _, err := runCLI(t, "", append([]string{"cloud", "opensandbox"}, strings.Fields(args)...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// A registry for snapshots adds the job that keeps the push sign-in fresh,
// before the controller that is told about the registry, and puts no
// credential in a command line or in what a person reviews.
func TestOpenSandboxStepsWithASnapshotRegistry(t *testing.T) {
	s := &openSandboxSnapshots{Host: "us-central1-docker.pkg.dev", Registry: "us-central1-docker.pkg.dev/p1/differently-snapshots", Account: "differently-snapshots@p1.iam.gserviceaccount.com"}
	steps := openSandboxSteps("ctx", "/charts", "key", s)
	var order []string
	for _, step := range steps {
		order = append(order, strings.Join(step.Args, " "))
	}
	all := strings.Join(order, "\n")
	job := strings.Index(all, "create job "+openSandboxSnapshotJob+"-first --from=cronjob/"+openSandboxSnapshotJob)
	wait := strings.Index(all, "wait --for=condition=complete job/"+openSandboxSnapshotJob+"-first")
	controller := strings.Index(all, "helm upgrade --install opensandbox-controller")
	base := strings.Index(all, "helm upgrade --install base")
	if base < 0 || job < base || wait < job || controller < wait {
		t.Fatalf("order of steps:\n%s", all)
	}
	if got := len(openSandboxSteps("ctx", "/charts", "key", nil)); len(steps) != got+3 {
		t.Fatalf("%d steps with a registry, %d without", len(steps), got)
	}

	var list struct {
		Items []struct {
			Kind     string
			Metadata struct {
				Name, Namespace string
				Annotations     map[string]string
			}
			Rules []struct {
				Verbs, ResourceNames []string
			}
		}
	}
	raw := openSandboxSnapshotObjects(*s)
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, item := range list.Items {
		kinds[item.Kind] = true
		switch item.Kind {
		case "ServiceAccount":
			if item.Metadata.Namespace != openSandboxSystem || item.Metadata.Annotations["iam.gke.io/gcp-service-account"] != s.Account {
				t.Fatalf("service account: %+v", item.Metadata)
			}
		case "Role":
			if item.Metadata.Namespace != openSandboxSandboxes {
				t.Fatalf("the role is in %s", item.Metadata.Namespace)
			}
			for _, rule := range item.Rules {
				for _, verb := range rule.Verbs {
					if verb != "create" && (verb != "update" || !slices.Equal(rule.ResourceNames, []string{openSandboxPushSecret})) {
						t.Fatalf("the job may %s %v", verb, rule.ResourceNames)
					}
				}
			}
		}
	}
	for _, kind := range []string{"ServiceAccount", "Role", "RoleBinding", "CronJob"} {
		if !kinds[kind] {
			t.Fatalf("no %s among the objects", kind)
		}
	}
	if !bytes.Contains(raw, []byte(s.Host)) || !bytes.Contains(raw, []byte(openSandboxPushSecret)) {
		t.Fatal("the job is not told the registry or the Secret")
	}

	values, _ := json.Marshal(openSandboxControllerValues(s))
	for _, want := range []string{`"registry":"` + s.Registry + `"`, `"snapshotPushSecret":"` + openSandboxPushSecret + `"`} {
		if !bytes.Contains(values, []byte(want)) {
			t.Fatalf("controller values lack %s: %s", want, values)
		}
	}
	if plain, _ := json.Marshal(openSandboxControllerValues(nil)); bytes.Contains(plain, []byte("registry")) {
		t.Fatalf("a registry with none asked for: %s", plain)
	}
	var lines []string
	for _, c := range openSandboxReview("ctx", s) {
		lines = append(lines, strings.Join(c, " "))
	}
	review := strings.Join(lines, "\n")
	if !strings.Contains(review, s.Registry) && !strings.Contains(review, s.Host) {
		t.Fatalf("the review does not name the registry: %s", review)
	}
	if strings.Contains(review, "generateAccessToken") {
		t.Fatal("the review prints the job's script")
	}
}

// Only a Google Cloud target that runs OpenSandbox from the rendered files
// gets a snapshot registry.
func TestSnapshotRegistryOnlyWhereItIsRendered(t *testing.T) {
	f := infraFile{Cluster: infraCluster{Name: "differently"}, Runtime: infraRuntime{OpenSandbox: true}}
	gcp := infraTarget{Cloud: "gcp", Account: "p1", Location: "us-central1-a"}
	s := infraGKESnapshots(f, gcp)
	if s == nil || s.Registry != "us-central1-docker.pkg.dev/p1/differently-snapshots" || s.Account != "differently-snapshots@p1.iam.gserviceaccount.com" {
		t.Fatalf("snapshots: %+v", s)
	}
	rendered := renderGKE(f, gcp)
	for _, want := range []string{`resource "google_artifact_registry_repository" "snapshots"`, `"roles/artifactregistry.reader"`, `"roles/artifactregistry.writer"`,
		`"serviceAccount:p1.svc.id.goog[opensandbox-system/opensandbox-snapshot-token]"`, `"roles/iam.serviceAccountTokenCreator"`} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("the rendered target lacks %s", want)
		}
	}
	addOnly := f
	addOnly.addOnly = true
	plain := f
	plain.Runtime.OpenSandbox = false
	for name, got := range map[string]*openSandboxSnapshots{
		"aws": infraGKESnapshots(f, infraTarget{Cloud: "aws"}), "add-only": infraGKESnapshots(addOnly, gcp), "no runtime": infraGKESnapshots(plain, gcp)} {
		if got != nil {
			t.Fatalf("%s got a registry: %+v", name, got)
		}
	}
	if strings.Contains(renderGKE(plain, gcp), "artifact_registry") {
		t.Fatal("a target with no runtime renders a registry")
	}
	if len(infraGKESnapshotAccount(strings.Repeat("a", 40))) > 30 {
		t.Fatal("the account ID is longer than 30 characters")
	}
}

// The job's script, run with a curl that answers like the metadata server,
// the IAM Credentials API and the Kubernetes API: it writes a sign-in for
// the registry's host into the Secret and prints no token.
func TestOpenSandboxTokenScriptWritesTheSecret(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	fake := `#!/bin/sh
case "$*" in
*computeMetadata*) printf '{"access_token":"meta-token-1","expires_in":3599,"token_type":"Bearer"}' ;;
*generateAccessToken*) printf '{\n  "accessToken": "fresh-token-2",\n  "expireTime": "2026-12-11T00:00:00Z"\n}\n' ;;
*"-X PUT"*) cat > /dev/null; printf 404 ;;
*"-X POST"*) cat > "` + dir + `/body"; printf 201 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", openSandboxTokenScript)
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "ACCOUNT=snap@p1.iam.gserviceaccount.com", "HOST=us-central1-docker.pkg.dev", "SECRET=" + openSandboxPushSecret, "NAMESPACE=" + openSandboxSandboxes}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if strings.Contains(string(out), "token-") {
		t.Fatalf("the script printed a token: %s", out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "body"))
	if err != nil {
		t.Fatal(err)
	}
	var secret struct {
		Type     string
		Metadata struct{ Name, Namespace string }
		Data     map[string]string
	}
	if err := json.Unmarshal(raw, &secret); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	config, _ := base64.StdEncoding.DecodeString(secret.Data[".dockerconfigjson"])
	var docker struct {
		Auths map[string]struct{ Auth string }
	}
	if err := json.Unmarshal(config, &docker); err != nil {
		t.Fatalf("%v: %s", err, config)
	}
	auth, _ := base64.StdEncoding.DecodeString(docker.Auths["us-central1-docker.pkg.dev"].Auth)
	if secret.Type != "kubernetes.io/dockerconfigjson" || secret.Metadata.Name != openSandboxPushSecret || secret.Metadata.Namespace != openSandboxSandboxes || string(auth) != "oauth2accesstoken:fresh-token-2" {
		t.Fatalf("secret %+v with sign-in %q", secret.Metadata, auth)
	}
}
