package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
)

// The example's rendered files are committed next to it in both formats, as
// a reference for readers and as this test's golden files. CI also runs tofu
// fmt and validate on the Terraform modules. Regenerate after a deliberate
// change with
//
//	DIFFERENTLY_UPDATE_GOLDEN=1 go test ./cmd/differently -run TestInfraRenderExample
const infraExampleFile = "../../examples/infrastructure/differently.yaml"

func TestInfraRenderExampleMatchesTheCommittedFiles(t *testing.T) {
	f, source, err := loadInfra(infraExampleFile, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for format, want := range map[string][]string{
		infraFormatNative:    {"aws/cloudformation.json", "azure/azuredeploy.json", "gcp/main.tf"},
		infraFormatTerraform: {"azure/main.tf", "gcp/main.tf"},
	} {
		dir := "../../examples/infrastructure/infra"
		if format == infraFormatTerraform {
			dir += "-terraform"
		}
		files, notes, err := renderInfra(f, source, "", format)
		// AWS has no Terraform format yet: skipped with a note.
		if err != nil || len(notes) != map[string]int{infraFormatNative: 0, infraFormatTerraform: 1}[format] {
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

	// AWS renders a CloudFormation template; with --format terraform it has
	// no format yet, so it is skipped with a note, and refused when it is the
	// one target asked for.
	f.Targets = append(f.Targets, infraTarget{Name: "eks", Cloud: "aws", Account: "123456789012", Location: "us-east-1"})
	all, notes, err := renderInfra(f, "infrastructure.yaml", "", "")
	if err != nil || len(all) != 3 || len(notes) != 0 || all["eks/cloudformation.json"] == nil {
		t.Fatalf("an aws target: %v %v %v", slices.Collect(maps.Keys(all)), notes, err)
	}
	all, notes, err = renderInfra(f, "infrastructure.yaml", "", infraFormatTerraform)
	if err != nil || len(all) != 2 || len(notes) != 1 || !strings.Contains(notes[0], "eks") {
		t.Fatalf("an aws target in terraform: %v %v %v", slices.Collect(maps.Keys(all)), notes, err)
	}
	if _, _, err := renderInfra(f, "infrastructure.yaml", "eks", infraFormatTerraform); err == nil {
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

func TestInfraRenderDir(t *testing.T) {
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	a := filepath.Join(t.TempDir(), "Sandbox Demo!", "differently.yaml")
	b := filepath.Join(t.TempDir(), "Sandbox Demo!", "differently.yaml")
	dirA, err := infraRenderDir(a)
	if err != nil {
		t.Fatal(err)
	}
	cache, _ := manifest.CacheDir(a)
	legacy, _ := infraRenderDir(filepath.Join(filepath.Dir(a), "infrastructure.yaml"))
	dirB, _ := infraRenderDir(b)
	if dirA != filepath.Join(cache, "rendered") || legacy != dirA || dirB == dirA {
		t.Fatalf("one cache per project folder, the manifest's; two checkouts never share: %s %s %s", dirA, legacy, dirB)
	}
}

// v2Clouds is twoClouds in differently.yaml version 2.
const v2Clouds = `version: 2
installation: sandbox-eu
cluster:
  nodes: {size: standard, count: 2}
runtime: {opensandbox: true}
targets:
  gcp: {cloud: gcp, account: demo-project, location: us-central1-a}
  azure: {cloud: azure, account: demo-subscription, location: eastus}
`

func TestInfraFromDifferentlyYAMLVersion2(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "differently.yaml")
	if err := os.WriteFile(root, []byte(v2Clouds), 0o600); err != nil {
		t.Fatal(err)
	}
	var warn bytes.Buffer
	f, source, err := loadInfra(root, &warn)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	// The same clusters as the older file, targets sorted by name.
	if source != "differently.yaml" || warn.Len() != 0 || len(f.Targets) != 2 || f.Targets[0].Name != "azure" || f.Targets[1].Name != "gcp" ||
		f.Targets[0].ResourceGroup != legacy.Targets[1].ResourceGroup || f.Installation != legacy.Installation || f.Cluster != legacy.Cluster {
		t.Fatalf("version 2 reads as the older file does: %+v %q %q", f, source, warn.String())
	}
	single, _, err := renderInfra(f, source, "", infraFormatNative)
	if err != nil {
		t.Fatal(err)
	}

	// The folder layout renders the same bytes: headers name differently.yaml.
	split := t.TempDir()
	parts := map[string]string{
		"differently.yaml":   "version: 2\ninstallation: sandbox-eu\ncluster:\n  nodes: {size: standard, count: 2}\nruntime: {opensandbox: true}\n",
		"targets/gcp.yaml":   "{cloud: gcp, account: demo-project, location: us-central1-a}\n",
		"targets/azure.yaml": "{cloud: azure, account: demo-subscription, location: eastus}\n",
	}
	for name, body := range parts {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(split, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(split, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fs, sourceSplit, err := loadInfra(split, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	folder, _, _ := renderInfra(fs, sourceSplit, "", infraFormatNative)
	if !maps.EqualFunc(single, folder, bytes.Equal) {
		t.Fatal("one file and a folder render the same files")
	}

	// The older file still loads, with a note; an older setup file holds no clusters.
	warn.Reset()
	if _, source, err := loadInfra(writeInfra(t, twoClouds), &warn); err != nil || !strings.Contains(warn.String(), "differently config migrate") || filepath.Base(source) != "infrastructure.yaml" {
		t.Fatalf("infrastructure.yaml: %v %q", err, warn.String())
	}
	old := filepath.Join(t.TempDir(), "differently.yaml")
	if err := os.WriteFile(old, []byte("pools: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadInfra(old, io.Discard); err == nil || !strings.Contains(err.Error(), "is not version 2") {
		t.Fatalf("an older setup file: %v", err)
	}
	// Version 2 errors name the target by key.
	bad := strings.Replace(v2Clouds, "cloud: azure", "cloud: oracle", 1)
	if err := os.WriteFile(root, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadInfra(root, io.Discard); err == nil || !strings.Contains(err.Error(), "targets.azure") {
		t.Fatalf("an error names targets.<name>: %v", err)
	}
}

func TestInfraDefaultSource(t *testing.T) {
	t.Chdir(t.TempDir())
	if got := infraDefaultSource(); got != "differently.yaml" {
		t.Fatalf("with neither file: %s", got)
	}
	if err := os.WriteFile("infrastructure.yaml", []byte(twoClouds), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("differently.yaml", []byte("pools: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := infraDefaultSource(); got != "infrastructure.yaml" {
		t.Fatalf("an older setup file beside infrastructure.yaml: %s", got)
	}
	if err := os.WriteFile("differently.yaml", []byte(v2Clouds), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := infraDefaultSource(); got != "differently.yaml" {
		t.Fatalf("version 2 wins: %s", got)
	}
}

func TestInfraRenderWritesToTheProjectCacheByDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DIFFERENTLY_HOME", home)
	path := writeInfra(t, twoClouds)
	cmd := infraRenderCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"-f", path})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err, out.String())
	}
	cache, _ := infraRenderDir(path)
	if !strings.HasPrefix(cache, filepath.Join(home, "cache")+string(filepath.Separator)) {
		t.Fatalf("the cache is under DIFFERENTLY_HOME: %s", cache)
	}
	for _, rel := range []string{"gcp/main.tf", "azure/azuredeploy.json"} {
		b, err := os.ReadFile(filepath.Join(cache, rel))
		if err != nil || !infraGenerated(b) {
			t.Fatalf("%s in the cache: %v", rel, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(cache, "gcp", "main.tf")); !bytes.Contains(b, []byte("from infrastructure.yaml, target gcp")) {
		t.Fatal("the header names the source file")
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatal("render must write nothing next to the source file by default")
	}
	if !strings.Contains(out.String(), "az deployment sub create") || !strings.Contains(out.String(), "gcloud infra-manager deployments apply") {
		t.Fatalf("render prints each apply command:\n%s", out.String())
	}
	if strings.Contains(out.String(), "disposable") {
		t.Fatal("native files need no state warning")
	}
	out.Reset()
	cmd = infraRenderCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"-f", path, "--format", "terraform"})
	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), "render with --dir into your repository or add a backend") {
		t.Fatalf("Terraform modules in the cache come with a state warning: %v\n%s", err, out.String())
	}
}

const testServiceAccount = "deployer@demo-project.iam.gserviceaccount.com"

// nativeClouds makes the fake clouds deploy rendered files the way az and
// Infrastructure Manager would: the cluster the file describes appears.
func nativeClouds(t *testing.T, clouds *fakeClouds) *[]string {
	t.Helper()
	var native []string
	inner := runInstallCommand
	runInstallCommand = func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(command, "az deployment sub create "):
			native = append(native, command)
			b, err := os.ReadFile(flag(args, "--template-file"))
			if err != nil {
				return nil, err
			}
			cluster, group, c := renderedCluster(t, "azure", string(b))
			clouds.mu.Lock()
			clouds.groups[flag(args, "--subscription")+"/"+group] = true
			clouds.clusters["azure/"+flag(args, "--subscription")+"/"+cluster] = c
			clouds.mu.Unlock()
			return nil, nil
		case strings.HasPrefix(command, "aws cloudformation deploy "):
			native = append(native, command)
			b, err := os.ReadFile(flag(args, "--template-file"))
			if err != nil {
				return nil, err
			}
			region := flag(args, "--region")
			name, c := renderedCFNCluster(t, string(b), region, clouds.awsAccount)
			tags := map[string]string{}
			if i := slices.Index(args, "--tags"); i >= 0 {
				for _, pair := range args[i+1:] {
					if strings.HasPrefix(pair, "--") {
						break
					}
					k, v, _ := strings.Cut(pair, "=")
					tags[k] = v
				}
			}
			clouds.mu.Lock()
			clouds.clusters["aws/"+region+"/"+name] = c
			clouds.stacks[region+"/"+flag(args, "--stack-name")] = fakeStack{Status: "CREATE_COMPLETE", Tags: tags}
			clouds.mu.Unlock()
			return nil, nil
		case strings.HasPrefix(command, "gcloud services enable config.googleapis.com"):
			native = append(native, command)
			return nil, nil
		case strings.HasPrefix(command, "gcloud infra-manager deployments apply "):
			native = append(native, command)
			b, err := os.ReadFile(filepath.Join(flag(args, "--local-source"), infraRenderFile))
			if err != nil {
				return nil, err
			}
			project := strings.Split(args[3], "/")[1]
			cluster, _, c := renderedCluster(t, "gcp", string(b))
			clouds.mu.Lock()
			clouds.clusters["gcp/"+project+"/"+cluster] = c
			clouds.mu.Unlock()
			return nil, nil
		}
		return inner(ctx, stdin, name, args...)
	}
	return &native
}

func TestInfraApplyFilesDeploysTheRenderedFilesWithEachCloudsCLI(t *testing.T) {
	clouds := newFakeClouds(t)
	native := nativeClouds(t, clouds)
	dir := t.TempDir()
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	rendered, _, err := renderInfra(f, "infrastructure.yaml", "", infraFormatNative)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeInfraRender(&bytes.Buffer{}, dir, rendered, ""); err != nil {
		t.Fatal(err)
	}
	base, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	plan := planInfraFiles(t.Context(), f, base, dir, testServiceAccount)
	for _, target := range plan.Targets {
		if target.Problem != "" || len(target.Actions) != 1 || !strings.HasPrefix(target.Actions[0].Description, "Deploy ") {
			t.Fatalf("%s: %+v", target.Target, target)
		}
	}
	var progress []string
	if err := applyInfraFiles(t.Context(), f, plan, "", func(s string) { progress = append(progress, s) }); err != nil {
		t.Fatal(err, progress)
	}
	if len(*native) != 2 {
		t.Fatalf("one az deployment and one Infrastructure Manager apply: %v", *native)
	}
	for _, want := range []string{
		"az deployment sub create --subscription demo-subscription --location eastus --name sandbox-eu-azure --template-file " + filepath.Join(dir, "azure", infraARMFile),
		"gcloud infra-manager deployments apply projects/demo-project/locations/us-central1/deployments/sandbox-eu-gcp --service-account=projects/demo-project/serviceAccounts/" + testServiceAccount + " --local-source=" + filepath.Join(dir, "gcp"),
	} {
		if !slices.ContainsFunc(*native, func(c string) bool { return strings.HasPrefix(c, want) }) {
			t.Errorf("did not run %q: %v", want, *native)
		}
	}
	for _, command := range clouds.ran {
		if strings.Contains(command, "clusters create") || strings.Contains(command, "aks create") || strings.Contains(command, "group create") {
			t.Fatalf("apply must deploy the files, never run diff's create commands: %s", command)
		}
	}
	// What is left after the deploys is apply's finishing work, then nothing.
	if !slices.ContainsFunc(clouds.ran, func(c string) bool { return strings.HasPrefix(c, "az aks get-credentials") }) ||
		!slices.ContainsFunc(clouds.ran, func(c string) bool { return strings.HasPrefix(c, "helm upgrade --install opensandbox-server") }) {
		t.Fatalf("kubectl and OpenSandbox after the deploys: %v", clouds.ran)
	}
	after, err := planInfra(t.Context(), f, "")
	if err != nil || after.pending() {
		t.Fatalf("after apply a diff is empty: %+v %v", after, err)
	}
	// Applying again deploys nothing: the clusters match their files.
	if again := planInfraFiles(t.Context(), f, after, dir, testServiceAccount); again.pending() {
		t.Fatalf("a second apply has nothing to do: %+v", again)
	}
	// Drift is deployed again, so the file wins; a present cluster without
	// drift keeps only diff's additive steps and needs no service account.
	drifted := after
	drifted.Targets = slices.Clone(after.Targets)
	drifted.Targets[0].Drift = []string{"nodes: 3, file says 2"}
	drifted.Targets[1].Actions = []infraAction{{Description: "Install OpenSandbox"}}
	plan = planInfraFiles(t.Context(), f, drifted, dir, testServiceAccount)
	if !strings.HasPrefix(plan.Targets[0].Actions[0].Description, "Deploy ") || plan.Targets[1].Actions[0].Description != "Install OpenSandbox" {
		t.Fatalf("drift is deployed, the rest finished as diff planned: %+v", plan)
	}
	if plan := planInfraFiles(t.Context(), f, after, dir, ""); plan.pending() {
		t.Fatalf("matching clusters need no --service-account: %+v", plan)
	}
}

func TestInfraApplyFilesRefusals(t *testing.T) {
	clouds := newFakeClouds(t)
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	base, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	plan := planInfraFiles(t.Context(), f, base, t.TempDir(), "")
	if gcp := plan.Targets[0]; len(gcp.Actions) != 0 || !strings.Contains(gcp.Problem, "--service-account") {
		t.Fatalf("Infrastructure Manager needs a service account: %+v", gcp)
	}
	if plan := planInfraFiles(t.Context(), f, base, t.TempDir(), "--impersonate=x"); !strings.Contains(plan.Targets[0].Problem, "service account email") {
		t.Fatalf("a malformed service account is refused: %+v", plan.Targets[0])
	}

	// A shared resource group keeps its tags: the template is not deployed.
	clouds.groups["demo-subscription/differently"] = true
	clouds.groupTags = map[string]map[string]string{"demo-subscription/differently": {"team": "platform"}}
	base, _ = planInfra(t.Context(), f, "")
	plan = planInfraFiles(t.Context(), f, base, t.TempDir(), testServiceAccount)
	if azure := plan.Targets[1]; len(azure.Actions) != 0 || !strings.Contains(azure.Problem, "would replace its tags") {
		t.Fatalf("a group labelled for nobody: %+v", azure)
	}
	clouds.groupTags["demo-subscription/differently"]["differently-installation"] = "sandbox-eu"
	plan = planInfraFiles(t.Context(), f, base, t.TempDir(), testServiceAccount)
	if azure := plan.Targets[1]; len(azure.Actions) != 1 || azure.Problem != "" {
		t.Fatalf("a group labelled for this installation: %+v", azure)
	}

	// Another installation's cluster stays untouched.
	clouds.clusters["gcp/demo-project/differently"] = map[string]any{"status": "RUNNING", "location": "us-central1-a", "endpoint": "x.gke.test",
		"currentNodeCount": 2, "resourceLabels": map[string]string{"managed-by": "differently", "differently-installation": "someone-else"},
		"nodePools": []any{map[string]any{"config": map[string]any{"machineType": "e2-standard-4"}}}}
	base, _ = planInfra(t.Context(), f, "")
	plan = planInfraFiles(t.Context(), f, base, t.TempDir(), testServiceAccount)
	if gcp := plan.Targets[0]; len(gcp.Actions) != 0 || !strings.Contains(gcp.Problem, "belongs to installation someone-else") {
		t.Fatalf("another installation's cluster: %+v", gcp)
	}
}

func TestInfraApplyCommandPreviewsThenDeploys(t *testing.T) {
	clouds := newFakeClouds(t)
	native := nativeClouds(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	root := newRoot()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"cloud", "apply", "-f", writeInfra(t, twoClouds), "--service-account", testServiceAccount, "--yes"})
	if err := root.Execute(); err != nil {
		t.Fatal(err, out.String(), errOut.String())
	}
	if len(clouds.previews) != 2 || len(*native) != 3 {
		t.Fatalf("one preview and one deploy per target: %v %v", clouds.previews, *native)
	}
	if i, j := strings.Index(out.String(), "Preview of azure"), strings.Index(out.String(), "After apply:"); i < 0 || j < i {
		t.Fatalf("previews are shown before apply runs:\n%s", out.String())
	}
	// A second apply previews and deploys nothing.
	clouds.previews, *native = nil, nil
	root = newRoot()
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"cloud", "apply", "-f", writeInfra(t, twoClouds), "--yes"})
	if err := root.Execute(); err != nil || len(clouds.previews) != 0 || len(*native) != 0 {
		t.Fatalf("a second apply: %v %v %v", err, clouds.previews, *native)
	}
}

// renderedCFNCluster reads the EKS cluster and node group back from a
// CloudFormation template, as aws eks would describe them once deployed.
func renderedCFNCluster(t *testing.T, template, region, account string) (string, map[string]any) {
	t.Helper()
	var doc struct {
		Resources map[string]struct {
			Type       string
			DependsOn  []string
			Properties struct {
				Name          string
				Tags          json.RawMessage
				InstanceTypes []string
				ScalingConfig struct{ MinSize, DesiredSize, MaxSize int }
			}
		}
	}
	if err := json.Unmarshal([]byte(template), &doc); err != nil {
		t.Fatalf("not a CloudFormation template: %v\n%s", err, template)
	}
	cluster, group := doc.Resources["Cluster"], doc.Resources["NodeGroup"]
	if cluster.Type != "AWS::EKS::Cluster" || group.Type != "AWS::EKS::Nodegroup" || len(group.Properties.InstanceTypes) != 1 {
		t.Fatalf("the template must hold one EKS cluster and one node group:\n%s", template)
	}
	var list []struct{ Key, Value string }
	if err := json.Unmarshal(cluster.Properties.Tags, &list); err != nil {
		t.Fatalf("cluster tags: %v", err)
	}
	tags := map[string]string{}
	for _, tag := range list {
		tags[tag.Key] = tag.Value
	}
	name, scaling := cluster.Properties.Name, group.Properties.ScalingConfig
	if scaling.MinSize != scaling.DesiredSize || scaling.MaxSize != scaling.DesiredSize {
		t.Fatalf("a fixed node count: %+v", scaling)
	}
	return name, map[string]any{
		"cluster": map[string]any{"arn": "arn:aws:eks:" + region + ":" + account + ":cluster/" + name, "status": "ACTIVE",
			"endpoint": "https://" + name + ".eks.test", "tags": tags},
		"nodegroup": map[string]any{"instanceTypes": group.Properties.InstanceTypes, "scalingConfig": map[string]any{"desiredSize": scaling.DesiredSize}},
	}
}

// awsClouds is twoClouds with an AWS target.
const awsClouds = twoClouds + `  - name: aws
    cloud: aws
    account: "123456789012"
    location: us-east-1
`

func TestInfraAWSRenderedClusterMatchesWhatDiffExpects(t *testing.T) {
	for name, body := range map[string]string{
		"standard":              awsClouds,
		"large, own type, prof": strings.Replace(awsClouds, "size: standard, count: 2", "size: large, count: 3", 1) + "    machineType: m7i.4xlarge\n    profile: sandbox-admin\n",
	} {
		t.Run(name, func(t *testing.T) {
			clouds := newFakeClouds(t)
			f, err := readInfraFile(writeInfra(t, body))
			if err != nil {
				t.Fatal(err)
			}
			files, _, err := renderInfra(f, "infrastructure.yaml", "aws", infraFormatNative)
			if err != nil {
				t.Fatal(err)
			}
			cluster, c := renderedCFNCluster(t, string(files["aws/cloudformation.json"]), "us-east-1", clouds.awsAccount)
			clouds.clusters["aws/us-east-1/"+cluster] = c
			plan, err := planInfra(t.Context(), f, "aws")
			if err != nil {
				t.Fatal(err)
			}
			p := plan.Targets[0]
			if p.Status != "present" || len(p.Drift) != 0 || p.Problem != "" || len(p.Actions) != 2 || !strings.HasPrefix(p.Actions[0].Description, "Connect kubectl") ||
				!slices.Contains(p.Actions[0].Commands[0], "--alias") || p.Context != "differently-aws" {
				t.Fatalf("after deploying the template: %+v", p)
			}
			if f.Targets[2].Profile != "" && !slices.Contains(p.Actions[0].Commands[0], "--profile") {
				t.Fatalf("every aws command takes the profile: %v", p.Actions[0].Commands[0])
			}
		})
	}
}

func TestInfraAWSApplyPreviewsThenDeploysTheTemplate(t *testing.T) {
	clouds := newFakeClouds(t)
	native := nativeClouds(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, awsClouds)
	run := func(args ...string) (string, error) {
		root := newRoot()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"cloud", "apply", "-f", path, "--target", "aws"}, args...))
		err := root.Execute()
		return out.String(), err
	}
	// --add-only cannot create an EKS cluster.
	if out, err := run("--add-only"); err == nil || !strings.Contains(out, "created only from the rendered CloudFormation template") {
		t.Fatalf("--add-only on a missing EKS cluster: %v\n%s", err, out)
	}
	out, err := run()
	if err != nil || !strings.Contains(out, "Preview of aws, from a CloudFormation change set:\n  CREATE stack sandbox-eu-aws:\n  Add Cluster (AWS::EKS::Cluster)") ||
		!strings.Contains(out, "aws cloudformation deploy --template-file ") || len(clouds.ran) != 0 || len(*native) != 0 {
		t.Fatalf("apply without --yes: %v %v\n%s", err, clouds.ran, out)
	}
	if len(clouds.stacks) != 0 {
		t.Fatalf("a preview of a new stack leaves no stack behind: %v", clouds.stacks)
	}
	if out, err = run("--yes"); err != nil {
		t.Fatal(err, out)
	}
	deploy := "aws cloudformation deploy --template-file "
	if len(*native) != 1 || !strings.HasPrefix((*native)[0], deploy) ||
		!strings.Contains((*native)[0], "--stack-name sandbox-eu-aws --capabilities CAPABILITY_IAM --no-fail-on-empty-changeset --tags differently-installation=sandbox-eu managed-by=differently --region us-east-1") {
		t.Fatalf("one deploy of the template: %v", *native)
	}
	if clouds.contexts["differently-aws"] != "differently.eks.test" || !clouds.runtimes["differently-aws"] {
		t.Fatalf("kubectl connected as differently-aws and OpenSandbox installed: %v %v", clouds.contexts, clouds.runtimes)
	}
	// A second apply previews and deploys nothing.
	clouds.previews, *native = nil, nil
	if out, err = run("--yes"); err != nil || len(clouds.previews) != 0 || len(*native) != 0 {
		t.Fatalf("a second apply: %v %v %v\n%s", err, clouds.previews, *native, out)
	}
}

func TestInfraAWSRefusals(t *testing.T) {
	clouds := newFakeClouds(t)
	f, err := readInfraFile(writeInfra(t, awsClouds))
	if err != nil {
		t.Fatal(err)
	}
	files := func() infraTargetPlan {
		t.Helper()
		base, err := planInfra(t.Context(), f, "aws")
		if err != nil {
			t.Fatal(err)
		}
		return planInfraFiles(t.Context(), f, base, t.TempDir(), "").Targets[0]
	}
	// The aws CLI signed in to another account reads nothing.
	clouds.awsAccount = "999999999999"
	if p := files(); p.Status != "unknown" || !strings.Contains(p.Problem, "signed in to account 999999999999, not 123456789012") || len(p.Actions) != 0 {
		t.Fatalf("another account: %+v", p)
	}
	clouds.awsAccount = "123456789012"
	for status, want := range map[string]string{"ROLLBACK_COMPLETE": "delete or fix it", "UPDATE_IN_PROGRESS": "Wait for it"} {
		clouds.stacks["us-east-1/sandbox-eu-aws"] = fakeStack{Status: status, Tags: map[string]string{"differently-installation": "sandbox-eu"}}
		if p := files(); !strings.Contains(p.Problem, want) || len(p.Actions) != 0 {
			t.Fatalf("a %s stack: %+v", status, p)
		}
	}
	clouds.stacks["us-east-1/sandbox-eu-aws"] = fakeStack{Status: "CREATE_COMPLETE", Tags: map[string]string{"team": "platform"}}
	if p := files(); !strings.Contains(p.Problem, "not labelled for installation sandbox-eu") || len(p.Actions) != 0 {
		t.Fatalf("a stack of someone else: %+v", p)
	}
	delete(clouds.stacks, "us-east-1/sandbox-eu-aws")
	// A cluster made elsewhere, with drift, cannot be taken over by a new stack.
	_, c := renderedCFNCluster(t, string(renderCFN("x", f, f.Targets[2])), "us-east-1", clouds.awsAccount)
	c["nodegroup"].(map[string]any)["scalingConfig"] = map[string]any{"desiredSize": 5}
	clouds.clusters["aws/us-east-1/differently"] = c
	if p := files(); len(p.Drift) == 0 || !strings.Contains(p.Problem, "was not created by stack sandbox-eu-aws") || len(p.Actions) != 0 {
		t.Fatalf("a cluster made elsewhere: %+v", p)
	}
	// Its missing ownership tags are added with tag-resource, which keeps the others.
	c["cluster"].(map[string]any)["tags"] = map[string]string{"team": "platform"}
	base, _ := planInfra(t.Context(), f, "aws")
	if a := base.Targets[0].Actions; len(a) == 0 || !strings.HasPrefix(strings.Join(a[0].Commands[0], " "), "aws eks tag-resource --resource-arn arn:aws:eks:us-east-1:123456789012:cluster/differently --tags ") {
		t.Fatalf("tags are merged on a present cluster: %+v", base.Targets[0])
	}
}

// An AWS profile survives migration into differently.yaml and back.
func TestInfraAWSProfileMigrates(t *testing.T) {
	path := writeInfra(t, `version: 1
installation: sandbox-eu
targets:
  - {name: aws, cloud: aws, account: "123456789012", location: us-east-1, profile: sandbox-admin}
`)
	m, err := fromInfraFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := infraFromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Targets) != 1 || f.Targets[0].Profile != "sandbox-admin" {
		t.Fatalf("profile lost in migration: %+v", f.Targets)
	}
}
