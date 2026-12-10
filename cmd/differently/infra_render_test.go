package main

import (
	"bytes"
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
	"github.com/different-ai/differently/internal/platform"
)

// The example's rendered files are committed next to it, as
// a reference for readers and as this test's golden files. CI also runs tofu
// fmt and validate on the Terraform modules. Regenerate after a deliberate
// change with
//
//	DIFFERENTLY_UPDATE_GOLDEN=1 go test ./cmd/differently -run TestInfraRenderExample
const infraExampleFile = "../../examples/infrastructure/differently.yaml"

// infraNetworkExampleFile places the same clusters in existing networks; its
// rendered files are committed in existing-network/infra.
const infraNetworkExampleFile = "../../examples/infrastructure/existing-network/differently.yaml"

// infraClusterlessExampleFile has targets that need no cluster, as they
// render once every container service is built; its rendered files are
// committed in without-a-cluster/infra.
const infraClusterlessExampleFile = "../../examples/infrastructure/without-a-cluster/differently.yaml"

func TestInfraRenderExampleMatchesTheCommittedFiles(t *testing.T) {
	for file, dir := range map[string]string{
		infraExampleFile:            "../../examples/infrastructure/infra",
		infraNetworkExampleFile:     "../../examples/infrastructure/existing-network/infra",
		infraClusterlessExampleFile: "../../examples/infrastructure/without-a-cluster/infra",
	} {
		clusterless := file == infraClusterlessExampleFile
		if clusterless {
			for _, service := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
				withPlatform(t, newFakePlatform(service))
			}
		}
		f, source, err := loadInfra(file, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		f, placed, err := renderPlacement(t.Context(), f, "")
		if err != nil || len(placed) != map[bool]int{true: 3, false: 0}[clusterless] {
			t.Fatal(err, placed)
		}
		want := []string{"aws/backend.hcl", "aws/main.tf", "azure/backend.hcl", "azure/main.tf", "gcp/backend.hcl", "gcp/main.tf"}
		files, notes, err := renderInfra(f, source, "")
		if err != nil || len(notes) != 0 {
			t.Fatal(err, notes)
		}
		for name, b := range files {
			if strings.HasSuffix(name, infraRenderFile) && clusterless == strings.Contains(string(b), `output "cluster"`) {
				t.Errorf("%s of %s: a cluster where none is needed, or none where one is:\n%s", name, file, b)
			}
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
			t.Fatalf("the committed example files of %s are out of date (rerun with DIFFERENTLY_UPDATE_GOLDEN=1): %v", file, drift)
		}
		if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, want) {
			t.Fatalf("two files per target: %v", got)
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
		files, _, err := renderInfra(f, path, "")
		if err != nil {
			t.Fatal(err)
		}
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
	renderedGroup   = regexp.MustCompile(`(?m)^  group\s+= "([^"]+)"\n  location\s+= "([^"]+)"$`)
	renderedGKELoc  = regexp.MustCompile(`(?m)^resource "google_container_cluster" "cluster" \{\n  name\s+= "[^"]+"\n  location\s+= "([^"]+)"$`)
)

// renderedCluster reads back the cluster a module would create, in the shape
// gcloud and az describe it, so the test can put it in the fake clouds as if
// tofu apply had run.
func renderedCluster(t *testing.T, cloud, module string) (name, group string, cluster map[string]any) {
	t.Helper()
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
		t.Run(name, func(t *testing.T) {
			clouds := newFakeClouds(t)
			f, err := readInfraFile(writeInfra(t, body))
			if err != nil {
				t.Fatal(err)
			}
			files, _, err := renderInfra(f, "infrastructure.yaml", "")
			if err != nil {
				t.Fatal(err)
			}
			for _, target := range f.Targets {
				name, group, cluster := renderedCluster(t, target.Cloud, string(files[filepath.Join(target.Name, infraRenderFile)]))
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

func TestInfraRenderedModulesCarryTheFileShape(t *testing.T) {
	body := strings.NewReplacer("us-central1-a", "europe-west4", "count: 2", "count: 4").Replace(twoClouds) +
		"    machineType: Standard_D8as_v5\n    tenant: 11111111-2222-3333-4444-555555555555\n"
	f, err := readInfraFile(writeInfra(t, body))
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := renderInfra(f, "/some/dir/infrastructure.yaml", "")
	if err != nil {
		t.Fatal(err)
	}
	gke, aks := string(files["gcp/main.tf"]), string(files["azure/main.tf"])
	for _, want := range []string{
		"# Generated by `differently cloud render` from infrastructure.yaml, target gcp.",
		`project = "demo-project"`,
		`workload_pool = "demo-project.svc.id.goog"`,
		`datapath_provider = "ADVANCED_DATAPATH"`,
		`machine_type    = "e2-standard-4"`,
		"node_count = 4",
		`required_version = ">= 1.11.1"`, `backend "gcs" {}`, `billing_project       = "demo-project"`,
		`resource "google_compute_network" "network"`, `region                   = "europe-west4"`,
		`role    = "roles/container.defaultNodeServiceAccount"`, `service_account = google_service_account.nodes.email`,
		`remove_default_node_pool = true`, `output "network"`, `variable "differently_tool"`,
		"tofu init -backend-config=backend.hcl && tofu apply -var differently_tool=tofu",
		"each zone gets 4 nodes",
		`value       = "gcloud container clusters get-credentials differently --location=europe-west4 --project=demo-project --quiet"`,
	} {
		if !strings.Contains(gke, want) {
			t.Errorf("GKE module lacks %q:\n%s", want, gke)
		}
	}
	for _, want := range []string{
		`subscription_id = "demo-subscription"`, `tenant_id       = "11111111-2222-3333-4444-555555555555"`,
		`resource_provider_registrations = "none"`,
		`required_version = ">= 1.11.1"`, `backend "azurerm" {}`,
		`group    = "differently"`, `location = "eastus"`,
		`vm_size        = "Standard_D8as_v5"`,
		"node_count     = 4",
		`network_data_plane  = "cilium"`,
		`resource "azurerm_virtual_network" "network"`, `name                 = "private-endpoints"`,
		`type         = "UserAssigned"`, `role_definition_name = "Network Contributor"`,
		"oidc_issuer_enabled       = true", "workload_identity_enabled = true", `automatic_upgrade_channel = "stable"`,
		`output "network"`, "private_endpoint_subnet_id = azurerm_subnet.endpoints.id",
		`resource "azurerm_private_dns_zone" "mysql"`, `"privatelink.mysql.database.azure.com" = azurerm_private_dns_zone.mysql.id`,
		"private_dns_zone_id = azurerm_private_dns_zone.mysql.id",
		`resource "azurerm_private_dns_zone" "blob"`, `"privatelink.blob.core.windows.net"    = azurerm_private_dns_zone.blob.id`,
		"private_dns_zone_id = azurerm_private_dns_zone.blob.id", `variable "differently_tool"`,
		`--resource-group differently --name differently --subscription demo-subscription --only-show-errors --context differently-azure`,
	} {
		if !strings.Contains(aks, want) {
			t.Errorf("AKS configuration lacks %q:\n%s", want, aks)
		}
	}
	// The resource group holds the state and may be shared: the
	// configuration never owns it or its tags.
	if strings.Contains(aks, "azurerm_resource_group") {
		t.Error("the AKS configuration must not manage the resource group")
	}
	for _, want := range []string{`storage_account_name = "dfy`, `resource_group_name  = "differently"`, `key                  = "cluster/cluster.tfstate"`, "use_azuread_auth     = true",
		`tenant_id            = "11111111-2222-3333-4444-555555555555"`} {
		if !strings.Contains(string(files["azure/backend.hcl"]), want) {
			t.Errorf("the Azure backend lacks %q:\n%s", want, files["azure/backend.hcl"])
		}
	}
	if strings.Contains(gke, "--account=") {
		t.Error("the connect output must not name a gcloud account")
	}
	only, _, err := renderInfra(f, "infrastructure.yaml", "azure")
	if err != nil || len(only) != 2 || only["azure/main.tf"] == nil || only["azure/backend.hcl"] == nil {
		t.Fatalf("--target renders one target: %v %v", slices.Collect(maps.Keys(only)), err)
	}
	if _, _, err := renderInfra(f, "infrastructure.yaml", "nope"); err == nil {
		t.Fatal("an unknown --target must be refused")
	}
	f.Targets = append(f.Targets, infraTarget{Name: "eks", Cloud: "aws", Account: "123456789012", Location: "us-east-1"})
	all, notes, err := renderInfra(f, "infrastructure.yaml", "")
	if err != nil || len(all) != 6 || len(notes) != 0 || all["eks/main.tf"] == nil || all["eks/backend.hcl"] == nil || all["gcp/backend.hcl"] == nil {
		t.Fatalf("an aws target: %v %v %v", slices.Collect(maps.Keys(all)), notes, err)
	}
}

func TestInfraRenderCheckWriteAndStaleModules(t *testing.T) {
	dir := t.TempDir()
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := renderInfra(f, "infrastructure.yaml", "")
	if err != nil {
		t.Fatal(err)
	}
	if drift, _ := infraRenderDrift(dir, files, ""); len(drift) != 4 || !strings.Contains(drift[0], "not rendered yet") {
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
	if strings.Count(out.String(), "wrote") != 4 {
		t.Fatalf("first render: %s", out.String())
	}
	if drift, err := infraRenderDrift(dir, files, ""); err != nil || len(drift) != 0 {
		t.Fatalf("after render: %v %v", drift, err)
	}
	out.Reset()
	if err := writeInfraRender(&out, dir, files, ""); err != nil || strings.Count(out.String(), "unchanged") != 4 {
		t.Fatalf("a second render changes nothing: %s %v", out.String(), err)
	}

	// A hand edit, then a target removed from the file.
	gcp := filepath.Join(dir, "gcp", infraRenderFile)
	edited := bytes.Replace(files["gcp/main.tf"], []byte("node_count = 2"), []byte("node_count = 5"), 1)
	if err := os.WriteFile(gcp, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	azureOnly, _, err := renderInfra(f, "infrastructure.yaml", "azure")
	if err != nil {
		t.Fatal(err)
	}
	drift, err := infraRenderDrift(dir, azureOnly, "")
	if err != nil || len(drift) != 2 || !strings.Contains(drift[0], "gcp/main.tf: no longer rendered") || !strings.Contains(drift[1], "gcp/backend.hcl: no longer rendered") {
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

	// A main.tf render did not write is never overwritten.
	if err := os.WriteFile(gcp, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeInfraRender(&out, dir, files, ""); err == nil || !strings.Contains(err.Error(), "was not written by render") {
		t.Fatalf("overwrote a hand-written main.tf: %v", err)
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
		t.Fatalf("one cache per setup folder, the manifest's; two checkouts never share: %s %s %s", dirA, legacy, dirB)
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
	single, _, err := renderInfra(f, source, "")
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
	folder, _, _ := renderInfra(fs, sourceSplit, "")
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
	for _, rel := range []string{"gcp/main.tf", "azure/main.tf", "azure/backend.hcl"} {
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
	if strings.Count(out.String(), "init -backend-config=backend.hcl && tofu -chdir=") != 2 {
		t.Fatalf("render prints each apply command:\n%s", out.String())
	}
	cmd = infraRenderCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"-f", path, "--format", "terraform"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("there is one format now: --format is gone")
	}
}

func TestInfraApplyFilesDeploysTheRenderedFiles(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	dir := t.TempDir()
	opts := infraFilesOptions{Dir: dir, Source: "infrastructure.yaml", CreateState: true}
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	base, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	plan := planInfraFiles(t.Context(), f, base, opts)
	for _, target := range plan.Targets {
		if target.Problem != "" || !target.deploy || !strings.HasPrefix(target.Actions[len(target.Actions)-1].Description, "Apply ") {
			t.Fatalf("%s: %+v", target.Target, target)
		}
	}
	// What the clouds need first is done before the plan: the APIs on
	// Google Cloud, the resource providers on Azure.
	if len(clouds.ran) != 1+len(infraAKSProviders) || !strings.HasPrefix(clouds.ran[0], "gcloud services enable container.googleapis.com ") ||
		clouds.ran[1] != "az provider register --namespace Microsoft.ContainerService --subscription demo-subscription --wait --only-show-errors" {
		t.Fatalf("the APIs and providers first: %v", clouds.ran)
	}
	// The Azure state: the group, a storage account with no keys, the blob
	// role for the person, a container.
	state := strings.Join(tf.ran, "\n")
	for _, want := range []string{"az group create --name differently --location eastus --tags managed-by=differently differently-installation=sandbox-eu",
		"--allow-shared-key-access false", "az role assignment create --assignee-object-id user-object-id", "az storage container-rm create --storage-account"} {
		if !strings.Contains(state, want) {
			t.Fatalf("the Azure state lacks %q:\n%s", want, state)
		}
	}
	var progress []string
	if err := applyInfraFiles(t.Context(), f, plan, "", func(s string) { progress = append(progress, s) }); err != nil {
		t.Fatal(err, progress)
	}
	if tf.applied() != 2 {
		t.Fatalf("one apply of the tool's plan per target: %v", tf.ran)
	}
	for _, command := range clouds.ran {
		if strings.Contains(command, "clusters create") || strings.Contains(command, "aks create") || strings.Contains(command, "az deployment") {
			t.Fatalf("apply must deploy the files, never run diff's create commands: %s", command)
		}
	}
	// What is left after the deploys is apply's finishing work, then nothing.
	for _, prefix := range []string{"az aks get-credentials", "gcloud container clusters get-credentials", "helm upgrade --install opensandbox-server"} {
		if !slices.ContainsFunc(clouds.ran, func(c string) bool { return strings.HasPrefix(c, prefix) }) {
			t.Fatalf("kubectl and OpenSandbox after the deploys (%s): %v", prefix, clouds.ran)
		}
	}
	after, err := planInfra(t.Context(), f, "")
	if err != nil || after.pending() {
		t.Fatalf("after apply a diff is empty: %+v %v", after, err)
	}
	// Applying again deploys nothing and prepares nothing: the clusters
	// match their files.
	ran := len(clouds.ran)
	if again := planInfraFiles(t.Context(), f, after, opts); again.pending() || tf.applied() != 2 || len(clouds.ran) != ran {
		t.Fatalf("a second apply has nothing to do: %+v", again)
	}
	// Every target goes by the tool's plan, not diff's reading: an empty
	// plan keeps diff's additive steps and deploys nothing.
	drifted := after
	drifted.Targets = slices.Clone(after.Targets)
	drifted.Targets[1].Drift = []infraDrift{{What: "nodes: the file says 2, the cluster has 3", Apply: driftLeaves, kind: "nodes", addOnly: true}}
	drifted.Targets[0].Actions = []infraAction{{Description: "Install OpenSandbox"}}
	plan = planInfraFiles(t.Context(), f, drifted, opts)
	if plan.Targets[1].deploy || plan.Targets[0].Actions[0].Description != "Install OpenSandbox" || plan.Targets[0].deploy {
		t.Fatalf("an empty plan deploys nothing: %+v", plan)
	}
	// A new node count in the file is the tool's change to make.
	f.Cluster.Nodes.Count = 5
	plan = planInfraFiles(t.Context(), f, after, opts)
	for _, target := range plan.Targets {
		if !target.deploy || len(target.Changes) != 1 || !strings.HasPrefix(target.Changes[0], "change ") {
			t.Fatalf("%s: a new count is one change: %+v", target.Target, target)
		}
	}
	if !strings.Contains(plan.Targets[1].Changes[0], "change AKS cluster differently") {
		t.Fatalf("the AKS change in plain words: %v", plan.Targets[1].Changes)
	}
}

func TestInfraApplyFilesRefusals(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	files := func() infraPlan {
		t.Helper()
		base, err := planInfra(t.Context(), f, "")
		if err != nil {
			t.Fatal(err)
		}
		return planInfraFiles(t.Context(), f, base, infraFilesOptions{Dir: t.TempDir(), Source: "infrastructure.yaml"})
	}
	// A shared resource group is used as it is: the configuration does not
	// manage it, so its tags stay, and without --yes nothing is created.
	clouds.groups["demo-subscription/differently"] = true
	clouds.groupTags = map[string]map[string]string{"demo-subscription/differently": {"team": "platform"}}
	azure := files().Targets[1]
	if azure.Problem != "" || !azure.deploy || !slices.Contains(azure.Changes, "create AKS cluster differently") {
		t.Fatalf("a shared group: %+v", azure)
	}
	for _, command := range append(slices.Clone(tf.ran), clouds.ran...) {
		if strings.Contains(command, " create") || strings.Contains(command, "register") || strings.Contains(command, "group update") {
			t.Fatalf("a diff creates and registers nothing: %s", command)
		}
	}
	if d := azure.Actions[0].Description; !strings.HasPrefix(d, "Register the resource providers") || !strings.HasPrefix(azure.Actions[1].Description, "Create the state's storage account dfy") {
		t.Fatalf("the steps to come, in order: %+v", azure.Actions)
	}

	// A cluster made elsewhere is not in the state, and is left alone;
	// another installation's is never planned at all.
	cluster := map[string]any{"status": "RUNNING", "location": "us-central1-a", "endpoint": "x.gke.test",
		"currentNodeCount": 2, "resourceLabels": map[string]string{"managed-by": "differently", "differently-installation": "sandbox-eu"},
		"nodePools": []any{map[string]any{"config": map[string]any{"machineType": "e2-standard-4"}}}}
	clouds.clusters["gcp/demo-project/differently"] = cluster
	if gcp := files().Targets[0]; len(gcp.Actions) != 0 || !strings.Contains(gcp.Problem, "is not in this target's Terraform state (gs://differently-sandbox-eu-gcp-demo-project-state/") {
		t.Fatalf("a cluster made elsewhere: %+v", gcp)
	}
	aks := map[string]any{"id": "/subscriptions/x/resourceGroups/differently/providers/Microsoft.ContainerService/managedClusters/differently",
		"location": "eastus", "provisioningState": "Succeeded", "fqdn": "differently.aks.test",
		"tags":              map[string]string{"managed-by": "differently", "differently-installation": "sandbox-eu"},
		"agentPoolProfiles": []any{map[string]any{"vmSize": "Standard_D4s_v5", "count": 2}}}
	clouds.clusters["azure/demo-subscription/differently"] = aks
	if azure := files().Targets[1]; len(azure.Actions) != 0 || !strings.Contains(azure.Problem, "is not in this target's Terraform state (https://dfy") {
		t.Fatalf("an AKS cluster made elsewhere: %+v", azure)
	}
	tf.ran = nil
	cluster["resourceLabels"] = map[string]string{"managed-by": "differently", "differently-installation": "someone-else"}
	aks["tags"] = map[string]string{"managed-by": "differently", "differently-installation": "someone-else"}
	for _, target := range files().Targets {
		if len(target.Actions) != 0 || !strings.Contains(target.Problem, "belongs to installation someone-else") {
			t.Fatalf("another installation's cluster: %+v", target)
		}
	}
	if len(tf.ran) != 0 {
		t.Fatalf("the tool is not run for another installation's cluster: %v", tf.ran)
	}
}

func TestInfraApplyCommandPlansThenDeploys(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, twoClouds)
	root := newRoot()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"cloud", "apply", "-f", path, "--yes"})
	if err := root.Execute(); err != nil {
		t.Fatal(err, out.String(), errOut.String())
	}
	if tf.applied() != 2 {
		t.Fatalf("one plan and one apply per target: %v", tf.ran)
	}
	if i, j := strings.Index(out.String(), "create AKS cluster differently"), strings.Index(out.String(), "After apply:"); i < 0 || j < i {
		t.Fatalf("the plan is shown before apply runs:\n%s", out.String())
	}
	for _, context := range []string{"gke_demo-project_us-central1-a_differently", "differently-azure"} {
		if !clouds.runtimes[context] {
			t.Fatalf("OpenSandbox on the cluster the tool created (%s): %v", context, clouds.runtimes)
		}
	}
	// A second apply plans and deploys nothing.
	root = newRoot()
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"cloud", "apply", "-f", path, "--yes"})
	if err := root.Execute(); err != nil || tf.applied() != 2 {
		t.Fatalf("a second apply: %v %v", err, tf.ran)
	}
}

// awsClouds is twoClouds with an AWS target.
const awsClouds = twoClouds + `  - name: aws
    cloud: aws
    account: "123456789012"
    location: us-east-1
`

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
