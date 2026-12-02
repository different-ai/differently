package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The example's rendered files are committed next to it in both formats, as
// a reference for readers and as this test's golden files. CI also runs tofu
// fmt and validate on the Terraform modules. Regenerate after a deliberate
// change with
//
//	DIFFERENTLY_UPDATE_GOLDEN=1 go test ./cmd/differently -run TestInfraRenderExample
const infraExampleFile = "../../examples/infrastructure/infrastructure.yaml"

func TestInfraRenderExampleMatchesTheCommittedFiles(t *testing.T) {
	f, err := readInfraFile(infraExampleFile)
	if err != nil {
		t.Fatal(err)
	}
	for format, want := range map[string][]string{
		infraFormatNative:    {"azure/azuredeploy.json", "gcp/main.tf"},
		infraFormatTerraform: {"azure/main.tf", "gcp/main.tf"},
	} {
		dir := "../../examples/infrastructure/infra"
		if format == infraFormatTerraform {
			dir += "-terraform"
		}
		files, notes, err := renderInfra(f, infraExampleFile, "", format)
		if err != nil || len(notes) != 0 {
			t.Fatal(err, notes)
		}
		if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
			if err := writeInfraRender(&bytes.Buffer{}, dir, files, ""); err != nil {
				t.Fatal(err)
			}
		}
		drift, err := infraRenderDrift(dir, files, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(drift) > 0 {
			t.Fatalf("%s: the committed example files are out of date (rerun with DIFFERENTLY_UPDATE_GOLDEN=1): %v", format, drift)
		}
		if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, want) {
			t.Fatalf("%s: one file per target: %v", format, got)
		}
	}
}

func TestInfraRenderIsDeterministic(t *testing.T) {
	path := writeInfra(t, twoClouds)
	var first map[string][]byte
	for range 5 {
		f, err := readInfraFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files, _, err := renderInfra(f, path, "", infraFormatNative)
		if err != nil {
			t.Fatal(err)
		}
		terraform, _, err := renderInfra(f, path, "", infraFormatTerraform)
		if err != nil {
			t.Fatal(err)
		}
		maps.Copy(files, map[string][]byte{"terraform/azure": terraform["azure/main.tf"]})
		if first == nil {
			first = files
			continue
		}
		if !maps.EqualFunc(first, files, bytes.Equal) {
			t.Fatal("the same file rendered different bytes")
		}
	}
}

var (
	renderedMachine = regexp.MustCompile(`(?m)^\s+(?:machine_type|vm_size)\s+= "([^"]+)"$`)
	renderedCount   = regexp.MustCompile(`(?m)^\s+node_count\s+= (\d+)$`)
	renderedLabel   = regexp.MustCompile(`(?m)^\s+(managed-by|differently-installation)\s+= "([^"]+)"$`)
	renderedName    = regexp.MustCompile(`(?m)^resource "(?:google_container_cluster|azurerm_kubernetes_cluster)" "cluster" \{\n  name\s+= "([^"]+)"$`)
	renderedGroup   = regexp.MustCompile(`(?m)^resource "azurerm_resource_group" "group" \{\n  name\s+= "([^"]+)"\n  location\s+= "([^"]+)"$`)
	renderedGKELoc  = regexp.MustCompile(`(?m)^resource "google_container_cluster" "cluster" \{\n  name\s+= "[^"]+"\n  location\s+= "([^"]+)"$`)
)

// renderedCluster reads back the cluster a module would create, in the shape
// gcloud and az describe it, so the test can put it in the fake clouds as if
// tofu apply had run.
func renderedCluster(t *testing.T, cloud, module string) (name, group string, cluster map[string]any) {
	t.Helper()
	if strings.HasPrefix(module, "{") {
		return renderedARMCluster(t, module)
	}
	labels := map[string]string{}
	for _, m := range renderedLabel.FindAllStringSubmatch(module, -1) {
		labels[m[1]] = m[2]
	}
	machine, count, n := renderedMachine.FindStringSubmatch(module), renderedCount.FindStringSubmatch(module), renderedName.FindStringSubmatch(module)
	if machine == nil || count == nil || n == nil || len(labels) != 2 {
		t.Fatalf("cannot read the cluster back from the module:\n%s", module)
	}
	nodes, _ := strconv.Atoi(count[1])
	if cloud == "azure" {
		g := renderedGroup.FindStringSubmatch(module)
		return n[1], g[1], map[string]any{"id": "/subscriptions/x/resourceGroups/" + g[1] + "/providers/Microsoft.ContainerService/managedClusters/" + n[1],
			"location": g[2], "provisioningState": "Succeeded", "fqdn": n[1] + ".aks.test", "tags": labels,
			"agentPoolProfiles": []any{map[string]any{"vmSize": machine[1], "count": nodes}}}
	}
	// The Google provider adds its own attribution label to what it creates.
	labels["goog-terraform-provisioned"] = "true"
	location := renderedGKELoc.FindStringSubmatch(module)[1]
	zones := []string{location}
	if !infraZone.MatchString(location) {
		zones = []string{location + "-a", location + "-b", location + "-c"}
	}
	return n[1], "", map[string]any{"status": "RUNNING", "location": location, "endpoint": n[1] + ".gke.test", "locations": zones,
		"currentNodeCount": nodes * len(zones), "resourceLabels": labels,
		"nodePools": []any{map[string]any{"config": map[string]any{"machineType": machine[1]}}}}
}

// renderedARMCluster reads the cluster back from an ARM template.
func renderedARMCluster(t *testing.T, template string) (name, group string, cluster map[string]any) {
	t.Helper()
	type res struct {
		Type, Name, Location, ResourceGroup string
		Tags                                map[string]string
		Properties                          struct {
			AgentPoolProfiles []struct {
				VMSize string
				Count  int
			}
			Template struct{ Resources []json.RawMessage }
		}
	}
	var doc struct{ Resources []res }
	if err := json.Unmarshal([]byte(template), &doc); err != nil || len(doc.Resources) != 2 {
		t.Fatalf("not an ARM template with a group and a deployment: %v\n%s", err, template)
	}
	rg, deployment := doc.Resources[0], doc.Resources[1]
	var aks res
	if len(deployment.Properties.Template.Resources) != 1 || json.Unmarshal(deployment.Properties.Template.Resources[0], &aks) != nil ||
		aks.Type != "Microsoft.ContainerService/managedClusters" || deployment.ResourceGroup != rg.Name || len(aks.Properties.AgentPoolProfiles) != 1 {
		t.Fatalf("the deployment must hold one AKS cluster in the template's group:\n%s", template)
	}
	pool := aks.Properties.AgentPoolProfiles[0]
	return aks.Name, rg.Name, map[string]any{"id": "/subscriptions/x/resourceGroups/" + rg.Name + "/providers/Microsoft.ContainerService/managedClusters/" + aks.Name,
		"location": aks.Location, "provisioningState": "Succeeded", "fqdn": aks.Name + ".aks.test", "tags": aks.Tags,
		"agentPoolProfiles": []any{map[string]any{"vmSize": pool.VMSize, "count": pool.Count}}}
}

// After tofu apply, `differently cloud diff` must see the file's cluster: no
// drift and no label changes, only connecting kubectl and installing
// OpenSandbox left for `differently cloud apply`.
func TestInfraRenderedClustersMatchWhatDiffExpects(t *testing.T) {
	for name, body := range map[string]string{
		"zonal": twoClouds,
		"regional, large, own group and machine type": strings.NewReplacer(
			"size: standard, count: 2", "size: large, count: 3",
			"us-central1-a", "europe-west4",
			"location: eastus", "location: westeurope\n    resourceGroup: sandboxes.eu\n    machineType: Standard_D16s_v6",
		).Replace(twoClouds),
	} {
		for _, format := range []string{infraFormatNative, infraFormatTerraform} {
			t.Run(name+"/"+format, func(t *testing.T) {
				clouds := newFakeClouds(t)
				f, err := readInfraFile(writeInfra(t, body))
				if err != nil {
					t.Fatal(err)
				}
				files, _, err := renderInfra(f, "infrastructure.yaml", "", format)
				if err != nil {
					t.Fatal(err)
				}
				for _, target := range f.Targets {
					module := files[filepath.Join(target.Name, infraRenderFile)]
					if module == nil {
						module = files[filepath.Join(target.Name, infraARMFile)]
					}
					name, group, cluster := renderedCluster(t, target.Cloud, string(module))
					if name != f.Cluster.Name || (target.Cloud == "azure" && group != target.ResourceGroup) {
						t.Fatalf("%s: the module names %s/%s", target.Name, group, name)
					}
					clouds.clusters[target.Cloud+"/"+target.Account+"/"+name] = cluster
				}
				plan, err := planInfra(t.Context(), f, "")
				if err != nil {
					t.Fatal(err)
				}
				for _, target := range plan.Targets {
					var actions []string
					for _, a := range target.Actions {
						actions = append(actions, a.Description)
					}
					if target.Status != "present" || len(target.Drift) != 0 || target.Problem != "" || len(actions) != 2 ||
						!strings.HasPrefix(actions[0], "Connect kubectl") || target.Actions[1].OpenSandbox == "" {
						t.Fatalf("%s after tofu apply: status %s, drift %v, problem %q, actions %v", target.Target, target.Status, target.Drift, target.Problem, actions)
					}
				}
			})
		}
	}
}

func TestInfraRenderedModulesCarryTheFileShape(t *testing.T) {
	body := strings.NewReplacer("us-central1-a", "europe-west4", "count: 2", "count: 4").Replace(twoClouds) +
		"    machineType: Standard_D8as_v5\n"
	f, err := readInfraFile(writeInfra(t, body))
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := renderInfra(f, "/some/dir/infrastructure.yaml", "", infraFormatTerraform)
	if err != nil {
		t.Fatal(err)
	}
	gke, aks := string(files["gcp/main.tf"]), string(files["azure/main.tf"])
	native, _, err := renderInfra(f, "/some/dir/infrastructure.yaml", "", infraFormatNative)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(native["gcp/main.tf"], files["gcp/main.tf"]) {
		t.Error("the GKE module is the same in both formats")
	}
	arm := string(native["azure/azuredeploy.json"])
	for _, want := range []string{
		`"generator": "differently cloud render"`,
		`"apply": "az deployment sub create --subscription demo-subscription --location eastus --name sandbox-eu-azure --template-file azuredeploy.json"`,
		`"vmSize": "Standard_D8as_v5"`,
		`"count": 4`,
		`"networkDataplane": "cilium"`,
		`"nodeProvisioningProfile": {`,
		`"[subscriptionResourceId('Microsoft.Resources/resourceGroups', 'differently')]"`,
		`"value": "az aks get-credentials --resource-group differently --name differently --subscription demo-subscription --only-show-errors"`,
	} {
		if !strings.Contains(arm, want) {
			t.Errorf("ARM template lacks %q:\n%s", want, arm)
		}
	}
	if want := "gcloud infra-manager deployments apply projects/demo-project/locations/europe-west4/deployments/sandbox-eu-gcp " +
		"--service-account=projects/demo-project/serviceAccounts/SERVICE_ACCOUNT_EMAIL --local-source=."; !strings.Contains(gke, want) {
		t.Errorf("GKE module lacks the Infrastructure Manager command %q:\n%s", want, gke)
	}
	for _, want := range []string{
		"# Generated by `differently cloud render` from infrastructure.yaml, target gcp.",
		`project = "demo-project"`,
		`workload_pool = "demo-project.svc.id.goog"`,
		`datapath_provider = "ADVANCED_DATAPATH"`,
		`machine_type = "e2-standard-4"`,
		"node_count = 4",
		"each zone gets 4 nodes",
		`value       = "gcloud container clusters get-credentials differently --location=europe-west4 --project=demo-project --quiet"`,
	} {
		if !strings.Contains(gke, want) {
			t.Errorf("GKE module lacks %q:\n%s", want, gke)
		}
	}
	for _, want := range []string{
		`subscription_id = "demo-subscription"`,
		`vm_size    = "Standard_D8as_v5"`,
		"node_count = 4",
		`network_data_plane  = "cilium"`,
		`name     = "differently"`,
		`--resource-group differently --name differently --subscription demo-subscription`,
	} {
		if !strings.Contains(aks, want) {
			t.Errorf("AKS module lacks %q:\n%s", want, aks)
		}
	}
	if strings.Contains(gke, "--account=") {
		t.Error("the connect output must not name a gcloud account")
	}
	only, _, err := renderInfra(f, "infrastructure.yaml", "azure", "")
	if err != nil || len(only) != 1 || only["azure/azuredeploy.json"] == nil {
		t.Fatalf("--target renders one target, native by default: %v %v", slices.Collect(maps.Keys(only)), err)
	}
	if _, _, err := renderInfra(f, "infrastructure.yaml", "nope", ""); err == nil {
		t.Fatal("an unknown --target must be refused")
	}
	if _, _, err := renderInfra(f, "infrastructure.yaml", "", "pulumi"); err == nil {
		t.Fatal("an unknown --format must be refused")
	}

	// A cloud render has no format for yet is skipped with a note, and
	// refused when it is the one target asked for.
	f.Targets = append(f.Targets, infraTarget{Name: "eks", Cloud: "aws", Account: "123456789012", Location: "us-east-1"})
	all, notes, err := renderInfra(f, "infrastructure.yaml", "", "")
	if err != nil || len(all) != 2 || len(notes) != 1 || !strings.Contains(notes[0], "eks") {
		t.Fatalf("an aws target: %v %v %v", slices.Collect(maps.Keys(all)), notes, err)
	}
	if _, _, err := renderInfra(f, "infrastructure.yaml", "eks", ""); err == nil {
		t.Fatal("--target naming a cloud with no format must be refused")
	}
}

func TestInfraRenderCheckWriteAndStaleModules(t *testing.T) {
	dir := t.TempDir()
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := renderInfra(f, "infrastructure.yaml", "", infraFormatTerraform)
	if err != nil {
		t.Fatal(err)
	}
	if drift, _ := infraRenderDrift(dir, files, ""); len(drift) != 2 || !strings.Contains(drift[0], "not rendered yet") {
		t.Fatalf("an empty directory: %v", drift)
	}

	// The operator's own files beside a module are never touched.
	backend := filepath.Join(dir, "gcp", "backend.tf")
	if err := os.MkdirAll(filepath.Dir(backend), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backend, []byte("terraform {\n  backend \"gcs\" {}\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeInfraRender(&out, dir, files, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "wrote") != 2 {
		t.Fatalf("first render: %s", out.String())
	}
	if drift, err := infraRenderDrift(dir, files, ""); err != nil || len(drift) != 0 {
		t.Fatalf("after render: %v %v", drift, err)
	}
	out.Reset()
	if err := writeInfraRender(&out, dir, files, ""); err != nil || strings.Count(out.String(), "unchanged") != 2 {
		t.Fatalf("a second render changes nothing: %s %v", out.String(), err)
	}

	// A hand edit, then a target removed from the file.
	gcp := filepath.Join(dir, "gcp", infraRenderFile)
	edited := bytes.Replace(files["gcp/main.tf"], []byte("node_count = 2"), []byte("node_count = 5"), 1)
	if err := os.WriteFile(gcp, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	azureOnly, _, err := renderInfra(f, "infrastructure.yaml", "azure", infraFormatTerraform)
	if err != nil {
		t.Fatal(err)
	}
	drift, err := infraRenderDrift(dir, azureOnly, "")
	if err != nil || len(drift) != 1 || !strings.Contains(drift[0], "gcp/main.tf: no longer rendered") {
		t.Fatalf("a module whose target left the file: %v %v", drift, err)
	}
	if drift, _ := infraRenderDrift(dir, files, ""); len(drift) != 1 || !strings.Contains(drift[0], "differs") {
		t.Fatalf("a hand-edited module: %v", drift)
	}
	out.Reset()
	if err := writeInfraRender(&out, dir, azureOnly, ""); err != nil || !strings.Contains(out.String(), "stale") {
		t.Fatalf("render reports a stale module: %s %v", out.String(), err)
	}
	if _, err := os.Stat(gcp); err != nil {
		t.Fatal("render must never delete a stale module: the directory may hold state")
	}
	if b, _ := os.ReadFile(backend); !bytes.Contains(b, []byte("backend")) {
		t.Fatal("render must never touch the operator's files")
	}

	// Switching to the native format leaves the Terraform module for Azure
	// as a stale file next to the new ARM template, never deleted.
	native, _, err := renderInfra(f, "infrastructure.yaml", "", infraFormatNative)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := writeInfraRender(&out, dir, native, ""); err != nil || !strings.Contains(out.String(), "azure/main.tf: no longer rendered") {
		t.Fatalf("a format switch: %s %v", out.String(), err)
	}
	if drift, _ := infraRenderDrift(dir, native, ""); len(drift) != 1 || !strings.Contains(drift[0], "azure/main.tf") {
		t.Fatalf("after a format switch, check reports the old Azure module: %v", drift)
	}
	if _, err := os.Stat(filepath.Join(dir, "azure", infraRenderFile)); err != nil {
		t.Fatal("a format switch must not delete the old file")
	}
	// An ARM template render did not write is never overwritten either.
	mine := filepath.Join(dir, "azure", infraARMFile)
	if err := os.WriteFile(mine, []byte(`{"metadata": {"generator": "someone else"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeInfraRender(&out, dir, native, ""); err == nil || !strings.Contains(err.Error(), "was not written by render") {
		t.Fatalf("overwrote a hand-written ARM template: %v", err)
	}

	// A main.tf render did not write is never overwritten.
	if err := os.WriteFile(gcp, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeInfraRender(&out, dir, files, ""); err == nil || !strings.Contains(err.Error(), "was not written by render") {
		t.Fatalf("overwrote a hand-written main.tf: %v", err)
	}
}

func TestARMLiteralNeverEvaluates(t *testing.T) {
	if armLiteral("[concat('a')]") != "[[concat('a')]" || armLiteral("eastus") != "eastus" || armQuote("it's") != "'it''s'" {
		t.Fatal("ARM values must stay literals")
	}
}

func TestHCLStringNeverInterpolates(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:       `"plain"`,
		`a"b\c`:       `"a\"b\\c"`,
		"${var.x}":    `"$${var.x}"`,
		"%{ if x }":   `"%%{ if x }"`,
		"line\nbreak": `"line\nbreak"`,
	} {
		if got := hclString(in); got != want {
			t.Errorf("hclString(%q) = %s, want %s", in, got, want)
		}
	}
}
