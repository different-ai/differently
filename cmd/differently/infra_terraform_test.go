package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/tfrun"
)

// fakeTerraform stands in for tofu or terraform and for the cloud CLI calls
// that manage the state bucket. It reads the rendered main.tf the way the
// tool would, keeps one state per bucket and key, and on apply makes the
// cluster the files describe appear in the fake clouds.
type fakeTerraform struct {
	t      *testing.T
	clouds *fakeClouds
	// tools are the installed tools and their versions.
	tools   map[string]string
	buckets map[string]bool
	// states holds what each state's last apply created, by bucket/key, and
	// the tool that wrote it.
	states map[string]fakeState
	// planned is indexed by the token written into each saved plan.
	planned map[string]fakeState
	ran     []string
	// forbidden makes head-bucket answer 403; locked makes plan fail on the
	// state lock.
	forbidden, locked bool
	// applyFails makes the next apply of an emptied configuration fail
	// with this error output.
	applyFails string
	// outputs is JSON appended to an applied state's outputs, starting
	// with a comma.
	outputs string
	// strays are addresses an applied network-only state holds that no
	// rendered file declares: its plan removes them.
	strays []string
	// others are states in the bucket besides the cluster's, by
	// bucket/key: the resources each holds.
	others map[string][]string
	// recoveryPoints are the ARNs in each AWS Backup vault, by name.
	recoveryPoints map[string][]string
	// drift makes the file differ from a GKE state: the plan that turns
	// off deletion protection changes the node pool too. network is the
	// name of the GKE network's resource in the state, "network" when
	// empty.
	drift   bool
	network string
}

type fakeState struct {
	Tool, Name, Region, Account, Installation, Machine, Key string
	Nodes                                                   int
	Cloud                                                   string
	// Network is a target without a cluster: its network alone.
	Network bool
	// AppsSubnet says the files declare the subnet of Differently's own
	// Azure network that Container Apps uses.
	AppsSubnet bool
	// described is the cluster as gcloud describes it once applied.
	described map[string]any
	// Destroy is a plan made with -destroy; Empty is a configuration
	// that declares nothing (tfrun.EmptyMain).
	Destroy, Empty bool
	// Unprotected is a GKE cluster rendered with deletion_protection off.
	Unprotected bool
}

func newFakeTerraform(t *testing.T, clouds *fakeClouds) *fakeTerraform {
	t.Helper()
	f := &fakeTerraform{t: t, clouds: clouds, tools: map[string]string{"tofu": "1.13.11"}, buckets: map[string]bool{},
		states: map[string]fakeState{}, planned: map[string]fakeState{}, others: map[string][]string{}, recoveryPoints: map[string][]string{}}
	old := infraTerraformRunner
	t.Cleanup(func() { infraTerraformRunner = old })
	infraTerraformRunner = f
	t.Setenv("DIFFERENTLY_TERRAFORM", "")
	return f
}

func (f *fakeTerraform) LookPath(name string) (string, error) {
	if _, ok := f.tools[name]; ok {
		return "/tool/" + name, nil
	}
	return "", errors.New("not found")
}

var fakeHCL = map[string]*regexp.Regexp{
	"name":         regexp.MustCompile(`(?m)^  name = "([^"]+)"`),
	"region":       regexp.MustCompile(`(?m)^  region\s+= "([^"]+)"`),
	"account":      regexp.MustCompile(`allowed_account_ids = \["([^"]+)"\]`),
	"installation": regexp.MustCompile(`differently-installation = "([^"]+)"`),
	"machine":      regexp.MustCompile(`instance_types = \["([^"]+)"\]`),
	"min":          regexp.MustCompile(`min_size\s+= (\d+)`),
	"desired":      regexp.MustCompile(`desired_size\s+= (\d+)`),
	"max":          regexp.MustCompile(`max_size\s+= (\d+)`),
	"bucket":       regexp.MustCompile(`(?m)^bucket\s+= "([^"]+)"`),
	"key":          regexp.MustCompile(`(?m)^key\s+= "([^"]+)"`),
	"prefix":       regexp.MustCompile(`(?m)^prefix\s+= "([^"]+)"`),
	"project":      regexp.MustCompile(`(?m)^  project\s+= "([^"]+)"`),
	"subscription": regexp.MustCompile(`(?m)^  subscription_id = "([^"]+)"`),
	"storage":      regexp.MustCompile(`(?m)^storage_account_name\s+= "([^"]+)"`),
}

// desired reads the cluster a directory's main.tf describes, and where its
// state is ("" for a preview copy with a local backend).
func (f *fakeTerraform) desired(dir string) fakeState {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, tfrun.MainFile))
	if err != nil {
		f.t.Fatalf("the tool ran in a folder with no main.tf: %v", err)
	}
	get := func(key string, from []byte) string {
		m := fakeHCL[key].FindSubmatch(from)
		if m == nil {
			f.t.Fatalf("main.tf or backend.hcl has no %s:\n%s", key, from)
		}
		return string(m[1])
	}
	var s fakeState
	remote := `backend "s3" {}`
	if bytes.Contains(b, []byte("# Nothing is declared")) {
		backend, err := os.ReadFile(filepath.Join(dir, tfrun.BackendFile))
		if err != nil {
			f.t.Fatal(err)
		}
		if bytes.Contains(b, []byte(`provider "google"`)) {
			return fakeState{Cloud: "gcp", Empty: true, Key: get("bucket", backend) + "/" + get("prefix", backend)}
		}
		return fakeState{Cloud: "aws", Empty: true, Key: get("bucket", backend) + "/" + get("key", backend)}
	}
	if !bytes.Contains(b, []byte(`output "cluster"`)) {
		// A target without a cluster: its network alone.
		s.Network = true
		switch {
		case bytes.Contains(b, []byte(`provider "google"`)):
			s.Cloud, s.Account, remote = "gcp", get("project", b), `backend "gcs" {}`
		case bytes.Contains(b, []byte(`provider "azurerm"`)):
			s.Cloud, s.Account, remote = "azure", get("subscription", b), `backend "azurerm" {}`
		default:
			s.Cloud, s.Name, s.Region, s.Account, s.Installation = "aws", get("name", b), get("region", b), get("account", b), get("installation", b)
		}
		if bytes.Contains(b, []byte("aws_eks")) || bytes.Contains(b, []byte("google_container")) || bytes.Contains(b, []byte("azurerm_kubernetes")) {
			f.t.Fatalf("a target without a cluster renders one:\n%s", b)
		}
	} else if bytes.Contains(b, []byte(`provider "google"`)) {
		// The cluster is read back the way the render tests read it.
		name, _, cluster := renderedCluster(f.t, "gcp", string(b))
		pools := cluster["nodePools"].([]any)[0].(map[string]any)["config"].(map[string]any)
		s = fakeState{Cloud: "gcp", Name: name, Account: get("project", b), Region: cluster["location"].(string), Machine: pools["machineType"].(string),
			Nodes: cluster["currentNodeCount"].(int), described: cluster, Unprotected: regexp.MustCompile(`deletion_protection\s*=\s*false`).Match(b)}
		remote = `backend "gcs" {}`
	} else if bytes.Contains(b, []byte(`provider "azurerm"`)) {
		name, group, cluster := renderedCluster(f.t, "azure", string(b))
		pool := cluster["agentPoolProfiles"].([]any)[0].(map[string]any)
		s = fakeState{Cloud: "azure", Name: name, Account: get("subscription", b), Region: group, Machine: pool["vmSize"].(string), Nodes: pool["count"].(int), described: cluster}
		remote = `backend "azurerm" {}`
	} else {
		s = fakeState{Cloud: "aws", Name: get("name", b), Region: get("region", b), Account: get("account", b), Installation: get("installation", b), Machine: get("machine", b)}
		s.Nodes, _ = strconv.Atoi(get("min", b))
		if get("desired", b) != get("min", b) || get("max", b) != get("min", b) {
			f.t.Fatalf("a fixed node count:\n%s", b)
		}
	}
	s.AppsSubnet = bytes.Contains(b, []byte(`resource "azurerm_subnet" "container_apps"`))
	if bytes.Contains(b, []byte(remote)) {
		backend, err := os.ReadFile(filepath.Join(dir, tfrun.BackendFile))
		if err != nil {
			f.t.Fatal(err)
		}
		switch s.Cloud {
		case "gcp":
			s.Key = get("bucket", backend) + "/" + get("prefix", backend)
		case "azure":
			s.Key = get("storage", backend) + "/" + get("key", backend)
		default:
			s.Key = get("bucket", backend) + "/" + get("key", backend)
		}
	} else if !bytes.Contains(b, []byte(`backend "local" {}`)) {
		f.t.Fatalf("main.tf names no backend:\n%s", b)
	}
	return s
}

func (f *fakeTerraform) readPlan(path string) fakeState {
	f.t.Helper()
	data, err := os.ReadFile(path)
	state, ok := f.planned[string(data)]
	if err != nil || !ok {
		f.t.Fatalf("expected the saved Terraform plan at %q: %v", path, err)
	}
	return state
}

func (f *fakeTerraform) Run(_ context.Context, c tfrun.Command) ([]byte, []byte, error) {
	command := c.Name + " " + strings.Join(c.Args, " ")
	fail := func(text string) ([]byte, []byte, error) { return nil, []byte(text), errors.New("exit status 1") }
	if c.Name == "gcloud" {
		switch {
		case strings.HasPrefix(command, "gcloud auth print-access-token"):
			return []byte("ya29.fake\n"), nil, nil
		case strings.HasPrefix(command, "gcloud storage buckets describe gs://"):
			if !f.buckets[strings.TrimPrefix(c.Args[3], "gs://")] {
				return fail("ERROR: (gcloud.storage.buckets.describe) " + c.Args[3] + " not found: 404.")
			}
			return nil, nil, nil
		case strings.HasPrefix(command, "gcloud storage buckets create gs://"):
			f.buckets[strings.TrimPrefix(c.Args[3], "gs://")] = true
		case strings.HasPrefix(command, "gcloud storage buckets update gs://"):
		case strings.HasPrefix(command, "gcloud storage ls --recursive gs://"):
			bucket := strings.TrimSuffix(strings.TrimPrefix(c.Args[3], "gs://"), "/**")
			var lines []string
			for _, key := range append(slices.Collect(maps.Keys(f.states)), slices.Collect(maps.Keys(f.others))...) {
				if prefix, ok := strings.CutPrefix(key, bucket+"/"); ok {
					lines = append(lines, "gs://"+bucket+"/"+prefix+"/default.tfstate")
				}
			}
			if len(lines) == 0 {
				return fail("ERROR: (gcloud.storage.ls) One or more URLs matched no objects.")
			}
			slices.Sort(lines)
			return []byte(strings.Join(lines, "\n") + "\n"), nil, nil
		case strings.HasPrefix(command, "gcloud storage cat gs://"):
			key := strings.TrimSuffix(strings.TrimPrefix(c.Args[2], "gs://"), "/default.tfstate")
			addresses, ok := f.others[key]
			if _, applied := f.states[key]; applied && !ok {
				addresses = []string{"google_container_cluster.cluster", "google_compute_network.network"}
			}
			var resources []map[string]any
			for _, a := range addresses {
				kind, name, _ := strings.Cut(a, ".")
				resources = append(resources, map[string]any{"mode": "managed", "type": kind, "name": name, "instances": []any{map[string]any{}}})
			}
			raw, _ := json.Marshal(map[string]any{"version": 4, "resources": resources})
			return raw, nil, nil
		case strings.HasPrefix(command, "gcloud storage rm --recursive --all-versions gs://"):
			delete(f.buckets, strings.TrimPrefix(c.Args[4], "gs://"))
		default:
			f.t.Fatalf("a gcloud command the state bucket does not need: %s", command)
		}
		f.ran = append(f.ran, command)
		return nil, nil, nil
	}
	if c.Name == "az" {
		// The state's storage account, in the target's resource group.
		group := flag(c.Args, "--subscription") + "/" + cmp.Or(flag(c.Args, "--resource-group"), flag(c.Args, "--name"))
		f.clouds.mu.Lock()
		defer f.clouds.mu.Unlock()
		switch {
		case strings.HasPrefix(command, "az storage account show "):
			if !f.buckets[flag(c.Args, "--name")] {
				return fail("ERROR: (ResourceNotFound) The Resource 'Microsoft.Storage/storageAccounts/" + flag(c.Args, "--name") + "' was not found.")
			}
			return nil, nil, nil
		case strings.HasPrefix(command, "az group show "):
			if !f.clouds.groups[group] {
				return fail("ERROR: (ResourceGroupNotFound) Resource group could not be found.")
			}
			return nil, nil, nil
		case strings.HasPrefix(command, "az group create "):
			f.clouds.groups[group] = true
		case strings.HasPrefix(command, "az storage account create "):
			f.ran = append(f.ran, command)
			return []byte("/subscriptions/x/storageAccounts/" + flag(c.Args, "--name") + "\n"), nil, nil
		case strings.HasPrefix(command, "az ad signed-in-user show "):
			return []byte("user-object-id\n"), nil, nil
		case strings.HasPrefix(command, "az storage container-rm create "):
			f.buckets[flag(c.Args, "--storage-account")] = true
		case strings.HasPrefix(command, "az storage account blob-service-properties update "), strings.HasPrefix(command, "az role assignment create "):
		default:
			f.t.Fatalf("an az command the state does not need: %s", command)
		}
		f.ran = append(f.ran, command)
		return nil, nil, nil
	}
	if c.Name == "aws" {
		bucket := flag(c.Args, "--bucket")
		switch {
		case strings.HasPrefix(command, "aws s3api head-bucket "):
			switch {
			case f.forbidden:
				return fail("An error occurred (403) when calling the HeadBucket operation: Forbidden")
			case !f.buckets[bucket]:
				return fail("An error occurred (404) when calling the HeadBucket operation: Not Found")
			}
			return nil, nil, nil
		case strings.HasPrefix(command, "aws s3api create-bucket "):
			f.buckets[bucket] = true
		case strings.HasPrefix(command, "aws s3api list-objects-v2 "):
			var keys []string
			for key := range f.states {
				if k, ok := strings.CutPrefix(key, bucket+"/"); ok {
					keys = append(keys, k)
				}
			}
			for key := range f.others {
				if k, ok := strings.CutPrefix(key, bucket+"/"); ok {
					keys = append(keys, k)
				}
			}
			slices.Sort(keys)
			raw, _ := json.Marshal(keys)
			return raw, nil, nil
		case strings.HasPrefix(command, "aws s3 cp s3://"):
			key := strings.TrimPrefix(c.Args[2], "s3://")
			var resources []map[string]any
			addresses, ok := f.others[key]
			if have, applied := f.states[key]; applied && !ok {
				addresses = []string{"aws_eks_cluster.this", "module.vpc.aws_vpc.this"}
				if have.Network {
					addresses = addresses[1:]
				}
			}
			for _, a := range addresses {
				module, rest, _ := strings.Cut(a, ".aws_")
				if !strings.Contains(a, ".aws_") || !strings.HasPrefix(a, "module.") {
					module, rest = "", strings.TrimPrefix(a, "aws_")
				}
				kind, name, _ := strings.Cut("aws_"+rest, ".")
				attributes := map[string]any{"password": "never-read"}
				if kind == "aws_backup_vault" {
					attributes["name"] = "acme-" + name
				}
				resources = append(resources, map[string]any{"module": module, "mode": "managed", "type": kind, "name": name,
					"instances": []any{map[string]any{"attributes": attributes}}})
			}
			raw, _ := json.Marshal(map[string]any{"version": 4, "resources": resources})
			return raw, nil, nil
		case strings.HasPrefix(command, "aws s3api list-object-versions "):
			return []byte(`{}`), nil, nil
		case strings.HasPrefix(command, "aws backup list-recovery-points-by-backup-vault "):
			raw, _ := json.Marshal(f.recoveryPoints[flag(c.Args, "--backup-vault-name")])
			return raw, nil, nil
		case strings.HasPrefix(command, "aws backup delete-recovery-point "):
			vault := flag(c.Args, "--backup-vault-name")
			f.recoveryPoints[vault] = slices.DeleteFunc(f.recoveryPoints[vault], func(arn string) bool { return arn == flag(c.Args, "--recovery-point-arn") })
		case strings.HasPrefix(command, "aws s3api delete-bucket "):
			delete(f.buckets, bucket)
		case strings.HasPrefix(command, "aws s3api put-"):
		default:
			f.t.Fatalf("an aws command the state bucket does not need: %s", command)
		}
		f.ran = append(f.ran, command)
		return nil, nil, nil
	}
	version, ok := f.tools[c.Name]
	if !ok {
		f.t.Fatalf("ran %s, which is not installed", c.Name)
	}
	if c.Args[0] == "version" {
		return []byte(`{"terraform_version":"` + version + `"}`), nil, nil
	}
	if !slices.Contains(c.Env, "TF_IN_AUTOMATION=1") {
		f.t.Fatalf("the tool runs without prompts: %v", c.Env)
	}
	if strings.Contains(command, "ya29") {
		f.t.Fatalf("the access token is never an argument: %s", command)
	}
	f.ran = append(f.ran, command)
	// What the tool prints as it works, which a reviewed destroy keeps
	// for a step that fails.
	if c.Progress != nil {
		fmt.Fprintf(c.Progress, "%s said: %s\n", c.Name, c.Args[0])
	}
	want := f.desired(c.Dir)
	have, applied := f.states[want.Key]
	switch c.Args[0] {
	case "init":
		if want.Key != "" && !f.buckets[strings.SplitN(want.Key, "/", 2)[0]] {
			return fail("Error: Failed to get existing workspaces: S3 bucket does not exist.")
		}
	case "output":
		if !applied {
			return []byte(`{}`), nil, nil
		}
		return []byte(`{"differently_tool":{"value":"` + have.Tool + `"}` + f.outputs + `}`), nil, nil
	case "plan":
		if f.locked {
			return fail("Error: Error acquiring the state lock\n\nLock Info:\n  ID:        6a1b\n  Who:       ci@runner\n  Created:   2026-12-02 10:00:00 UTC\n  Operation: OperationTypeApply\n")
		}
		want.Tool = flag(c.Args, "differently_tool")
		if want.Tool != c.Name {
			f.t.Fatalf("the plan records the tool that runs it: %s", command)
		}
		want.Destroy = slices.Contains(c.Args, "-destroy")
		path := flag(c.Args, "-out")
		f.planned[path] = want
		return nil, nil, os.WriteFile(path, []byte(path), 0o600)
	case "show":
		want = f.readPlan(c.Args[len(c.Args)-1])
		var changes []map[string]any
		change := func(kind, name string, actions []string, before, after map[string]any) {
			changes = append(changes, map[string]any{"address": "module.x." + kind + "." + name, "mode": "managed", "type": kind, "name": name,
				"change": map[string]any{"actions": actions, "before": before, "after": after}})
		}
		scaling := func(n, running int) map[string]any {
			return map[string]any{"node_group_name": "differently-2026", "instance_types": []any{want.Machine},
				"scaling_config": []any{map[string]any{"min_size": n, "max_size": n, "desired_size": running}}}
		}
		// A cluster's files over a network-only state add the cluster.
		if have.Network && !want.Network {
			applied = false
		}
		destroyed := []string{"delete"}
		switch {
		case want.Empty:
			for _, a := range f.others[want.Key] {
				kind, name, _ := strings.Cut(a, ".")
				change(kind, name, destroyed, map[string]any{"name": name}, nil)
			}
		case want.Destroy && !applied:
		case want.Destroy && want.Cloud == "gcp":
			change("google_container_cluster", "cluster", destroyed, map[string]any{"name": have.Name, "deletion_protection": !have.Unprotected}, nil)
			change("google_container_node_pool", "nodes", destroyed, map[string]any{"name": "differently"}, nil)
			change("google_compute_network", cmp.Or(f.network, "network"), destroyed, map[string]any{"name": have.Name}, nil)
		case want.Destroy && want.Network:
			change("aws_vpc", "this", destroyed, map[string]any{"cidr_block": "10.42.0.0/16"}, nil)
		case want.Destroy:
			change("aws_eks_cluster", "this", destroyed, map[string]any{"name": have.Name}, nil)
			change("aws_eks_node_group", "this", destroyed, map[string]any{"node_group_name": "differently-2026"}, nil)
			change("aws_vpc", "this", destroyed, map[string]any{"cidr_block": "10.42.0.0/16"}, nil)
		case want.Network && applied && !have.Network:
			// The state holds a cluster, which the network's files would remove.
			change(infraClusterTypes[want.Cloud], "cluster", []string{"delete"}, map[string]any{"name": have.Name}, nil)
		case want.Network && applied:
			for _, address := range f.strays {
				changes = append(changes, map[string]any{"address": address, "mode": "managed", "type": strings.SplitN(strings.TrimPrefix(address, "module.x."), ".", 2)[0],
					"change": map[string]any{"actions": []string{"delete"}, "before": map[string]any{}, "after": nil}})
			}
		case want.Network && want.Cloud == "gcp":
			create := []string{"create"}
			change("google_compute_network", "network", create, nil, map[string]any{"name": "differently"})
			change("google_compute_subnetwork", "nodes", create, nil, map[string]any{"name": "differently"})
		case want.Network && want.Cloud == "azure":
			create := []string{"create"}
			change("azurerm_virtual_network", "network", create, nil, map[string]any{"name": "differently"})
			change("azurerm_subnet", "endpoints", create, nil, map[string]any{"name": "private-endpoints"})
			change("azurerm_subnet", "container_apps", create, nil, map[string]any{"name": "container-apps"})
			change("azurerm_private_dns_zone", "mysql", create, nil, map[string]any{})
		case want.Network:
			create := []string{"create"}
			change("aws_vpc", "this", create, nil, map[string]any{"cidr_block": "10.42.0.0/16"})
			for i := range 4 {
				change("aws_subnet", fmt.Sprint("s", i), create, nil, map[string]any{})
			}
			change("aws_nat_gateway", "this", create, nil, map[string]any{})
		case want.Cloud == "gcp" && !applied:
			if !slices.Contains(c.Env, "GOOGLE_OAUTH_ACCESS_TOKEN=ya29.fake") {
				f.t.Fatalf("the tool gets gcloud's token: %v", c.Env)
			}
			create := []string{"create"}
			change("google_container_cluster", "cluster", create, nil, map[string]any{"name": want.Name})
			change("google_container_node_pool", "nodes", create, nil, map[string]any{"name": "differently"})
			change("google_compute_network", "network", create, nil, map[string]any{"name": want.Name})
			change("google_compute_subnetwork", "nodes", create, nil, map[string]any{"name": want.Name})
			change("google_service_account", "nodes", create, nil, map[string]any{})
			change("google_project_iam_member", "nodes", create, nil, map[string]any{})
		case want.Cloud == "gcp" && want.Unprotected != have.Unprotected:
			// Terraform's own field: a change to the state alone.
			change("google_container_cluster", "cluster", []string{"update"}, map[string]any{"name": want.Name, "deletion_protection": !have.Unprotected}, map[string]any{"name": want.Name, "deletion_protection": !want.Unprotected})
			if f.drift {
				change("google_container_node_pool", "nodes", []string{"update"}, map[string]any{"name": "differently", "node_count": have.Nodes}, map[string]any{"name": "differently", "node_count": have.Nodes + 1})
			}
		case want.Cloud == "gcp" && (have.Nodes != want.Nodes || have.Machine != want.Machine):
			change("google_container_node_pool", "nodes", []string{"update"}, map[string]any{"name": "differently", "node_count": have.Nodes}, map[string]any{"name": "differently", "node_count": want.Nodes})
		case want.Cloud == "gcp":
		case want.Cloud == "azure" && !applied:
			if !slices.Contains(c.Env, "ARM_SUBSCRIPTION_ID="+want.Account) {
				f.t.Fatalf("the tool is given the target's subscription: %v", c.Env)
			}
			create := []string{"create"}
			change("azurerm_kubernetes_cluster", "cluster", create, nil, map[string]any{"name": want.Name})
			change("azurerm_virtual_network", "network", create, nil, map[string]any{"name": want.Name})
			change("azurerm_subnet", "nodes", create, nil, map[string]any{"name": "nodes"})
			change("azurerm_subnet", "endpoints", create, nil, map[string]any{"name": "private-endpoints"})
			if want.AppsSubnet {
				change("azurerm_subnet", "container_apps", create, nil, map[string]any{"name": "container-apps", "address_prefixes": []any{"10.226.0.0/23"}})
			}
			change("azurerm_user_assigned_identity", "cluster", create, nil, map[string]any{})
			change("azurerm_role_assignment", "cluster_network", create, nil, map[string]any{})
		case want.Cloud == "azure" && (have.Nodes != want.Nodes || have.Machine != want.Machine):
			change("azurerm_kubernetes_cluster", "cluster", []string{"update"}, map[string]any{"name": want.Name, "node_count": have.Nodes}, map[string]any{"name": want.Name, "node_count": want.Nodes})
		case want.Cloud == "azure" && want.AppsSubnet && !have.AppsSubnet:
			// A state written before the network had the subnet.
			change("azurerm_subnet", "container_apps", []string{"create"}, nil, map[string]any{"name": "container-apps", "address_prefixes": []any{"10.226.0.0/23"}})
		case want.Cloud == "azure":
		case !applied:
			create := []string{"create"}
			change("aws_eks_cluster", "this", create, nil, map[string]any{"name": want.Name})
			change("aws_eks_node_group", "this", create, nil, scaling(want.Nodes, want.Nodes))
			change("aws_vpc", "this", create, nil, map[string]any{"cidr_block": "10.42.0.0/16"})
			for i := range 4 {
				change("aws_subnet", fmt.Sprint("s", i), create, nil, map[string]any{})
			}
			change("aws_iam_role", "cluster", create, nil, map[string]any{})
			change("aws_iam_role", "node", create, nil, map[string]any{})
			change("aws_route", "private", create, nil, map[string]any{})
		case have.Nodes != want.Nodes || have.Machine != want.Machine:
			before := scaling(have.Nodes, have.Nodes)
			before["instance_types"] = []any{have.Machine}
			// The module ignores the running size.
			change("aws_eks_node_group", "this", []string{"update"}, before, scaling(want.Nodes, have.Nodes))
		}
		// A data source read is never a change.
		changes = append(changes, map[string]any{"address": "data.aws_availability_zones.available", "mode": "data", "type": "aws_availability_zones",
			"change": map[string]any{"actions": []string{"read"}}})
		raw, _ := json.Marshal(map[string]any{"resource_changes": changes})
		return raw, nil, nil
	case "apply":
		want = f.readPlan(c.Args[len(c.Args)-1])
		if want.Key == "" {
			f.t.Fatal("a preview against no state must never be applied")
		}
		if want.Empty {
			if text := f.applyFails; text != "" {
				f.applyFails = ""
				return fail(text)
			}
			f.others[want.Key] = nil
			return nil, nil, nil
		}
		if want.Destroy {
			if have.Cloud == "gcp" && !have.Unprotected {
				return fail("Error: Cannot destroy cluster because deletion_protection is set to true. Set it to false to proceed with cluster deletion.")
			}
			delete(f.states, want.Key)
			f.clouds.mu.Lock()
			// What the cluster made on the cloud and still had outlives it.
			for kube, services := range f.clouds.services {
				for _, svc := range services {
					f.clouds.orphaned = append(f.clouds.orphaned, kube+": the load balancer of service "+svc.Namespace+"/"+svc.Name)
				}
			}
			for kube, volumes := range f.clouds.volumes {
				for _, v := range volumes {
					f.clouds.orphaned = append(f.clouds.orphaned, kube+": the disk of "+v.Name)
				}
			}
			delete(f.clouds.clusters, "gcp/"+have.Account+"/"+have.Name)
			for key, cluster := range f.clouds.clusters {
				if c, _ := cluster["cluster"].(map[string]any); c != nil && strings.Contains(fmt.Sprint(c["arn"]), ":"+have.Account+":cluster/"+have.Name) {
					delete(f.clouds.clusters, key)
				}
			}
			f.clouds.mu.Unlock()
			return nil, nil, nil
		}
		f.states[want.Key] = want
		if want.Network {
			return nil, nil, nil
		}
		f.clouds.mu.Lock()
		if want.Cloud == "gcp" || want.Cloud == "azure" {
			f.clouds.clusters[want.Cloud+"/"+want.Account+"/"+want.Name] = want.described
			f.clouds.mu.Unlock()
			return nil, nil, nil
		}
		f.clouds.clusters["aws/"+want.Region+"/"+want.Name] = map[string]any{
			"cluster": map[string]any{"arn": "arn:aws:eks:" + want.Region + ":" + want.Account + ":cluster/" + want.Name, "status": "ACTIVE",
				"endpoint": "https://" + want.Name + ".eks.test",
				"tags":     map[string]string{"managed-by": "differently", "differently-installation": want.Installation}},
			"nodegroup": map[string]any{"instanceTypes": []string{want.Machine}, "scalingConfig": map[string]any{"desiredSize": want.Nodes}},
		}
		f.clouds.mu.Unlock()
	default:
		f.t.Fatalf("a tool command Differently should not run: %s", command)
	}
	return nil, nil, nil
}

// applied counts the tool's apply runs.
func (f *fakeTerraform) applied() int {
	n := 0
	for _, command := range f.ran {
		if strings.Contains(command, " apply ") {
			n++
		}
	}
	return n
}

func TestInfraAWSRenderedClusterMatchesWhatDiffExpects(t *testing.T) {
	for name, body := range map[string]string{
		"standard":              awsClouds,
		"large, own type, prof": strings.Replace(awsClouds, "size: standard, count: 2", "size: large, count: 3", 1) + "    machineType: m7i.4xlarge\n    profile: sandbox-admin\n",
	} {
		t.Run(name, func(t *testing.T) {
			clouds := newFakeClouds(t)
			tf := newFakeTerraform(t, clouds)
			f, err := readInfraFile(writeInfra(t, body))
			if err != nil {
				t.Fatal(err)
			}
			opts := infraFilesOptions{Dir: t.TempDir(), Source: "infrastructure.yaml", CreateState: true}
			base, err := planInfra(t.Context(), f, "aws")
			if err != nil {
				t.Fatal(err)
			}
			if err := applyInfra(t.Context(), planInfraFiles(t.Context(), f, base, opts), func(string) {}); err != nil || tf.applied() != 1 {
				t.Fatal(err, tf.ran)
			}
			plan, err := planInfra(t.Context(), f, "aws")
			if err != nil {
				t.Fatal(err)
			}
			p := plan.Targets[0]
			if p.Status != "present" || len(p.Drift) != 0 || p.Problem != "" || len(p.Actions) != 2 || !strings.HasPrefix(p.Actions[0].Description, "Connect kubectl") ||
				!slices.Contains(p.Actions[0].Commands[0], "--alias") || p.Context != "differently-aws" {
				t.Fatalf("after applying the files: %+v", p)
			}
			if f.Targets[2].Profile != "" && !slices.Contains(p.Actions[0].Commands[0], "--profile") {
				t.Fatalf("every aws command takes the profile: %v", p.Actions[0].Commands[0])
			}
			// The plan is empty now, so the files are not applied again and
			// diff's own steps are kept.
			again := planInfraFiles(t.Context(), f, plan, opts).Targets[0]
			if len(again.Changes) != 0 || again.deploy || len(again.Actions) != 2 || tf.applied() != 1 {
				t.Fatalf("a second plan: %+v", again)
			}
		})
	}
}

func TestConcurrentClusterCommandsLeaveTheReviewedInputsAlone(t *testing.T) {
	clouds := newFakeClouds(t)
	newFakeTerraform(t, clouds)
	file := writeInfra(t, awsClouds)
	dir := t.TempDir()
	release, err := tfrun.LockDir(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, command := range []string{"render", "diff", "apply"} {
		_, _, err := runCLI(t, "", "cloud", command, "-f", file, "--dir", dir, "--target", "aws")
		if err == nil || !strings.Contains(err.Error(), "another operation") {
			t.Errorf("cloud %s with busy inputs: %v", command, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "aws", tfrun.MainFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("busy render directory was modified: %v", err)
	}
}

func TestInfraAWSApplyShowsThePlanThenAppliesIt(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, awsClouds)
	run := func(args ...string) (string, error) {
		root := newRoot()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"cloud"}, append(args, "-f", path, "--target", "aws")...))
		err := root.Execute()
		return out.String(), err
	}
	// --add-only cannot create an EKS cluster.
	if out, err := run("apply", "--add-only"); err == nil || !strings.Contains(out, "created only from the rendered Terraform files") {
		t.Fatalf("--add-only on a missing EKS cluster: %v\n%s", err, out)
	}
	// diff and apply without --yes show the plan and create nothing, not
	// even the state bucket.
	for _, command := range []string{"diff", "apply"} {
		out, err := run(command)
		for _, want := range []string{
			"aws (aws 123456789012): cluster differently missing",
			"  > create EKS cluster differently\n  > create node group differently-2026\n  > create network (VPC) 10.42.0.0/16\n  > create 4 subnets\n  > create 3 supporting resources (2 iam role, 1 route)\n",
			"  + Create the state bucket differently-sandbox-eu-aws-123456789012-state (private, versioned, encrypted)",
			"aws s3api create-bucket --bucket differently-sandbox-eu-aws-123456789012-state --region us-east-1",
			"with OpenTofu 1.13.11 (state: s3://differently-sandbox-eu-aws-123456789012-state/cluster/cluster.tfstate)",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s: missing %q:\n%s", command, want, out)
			}
		}
		// apply without --yes exits 3, having changed nothing.
		if command == "diff" && err != nil || command == "apply" && exitCodeOf(err) != exitNotApplied || len(clouds.ran) != 0 || len(tf.buckets) != 0 || tf.applied() != 0 {
			t.Fatalf("%s changes nothing: %v %v %v\n%s", command, err, clouds.ran, tf.ran, out)
		}
	}
	out, err := run("apply", "--yes")
	if err != nil {
		t.Fatal(err, out)
	}
	if !tf.buckets["differently-sandbox-eu-aws-123456789012-state"] || tf.applied() != 1 || !strings.Contains(out, "> create EKS cluster differently") {
		t.Fatalf("the bucket, then one apply of the plan shown: %v\n%s", tf.ran, out)
	}
	if clouds.contexts["differently-aws"] != "differently.eks.test" || !clouds.runtimes["differently-aws"] {
		t.Fatalf("kubectl connected as differently-aws and OpenSandbox installed: %v %v", clouds.contexts, clouds.runtimes)
	}
	// A second apply plans, finds nothing and applies nothing.
	if out, err = run("apply", "--yes"); err != nil || tf.applied() != 1 || !strings.Contains(out, "Nothing to do.") {
		t.Fatalf("a second apply: %v %v\n%s", err, tf.ran, out)
	}
	// A new count: the node group is resized with the aws CLI first, because
	// the module leaves the running size alone, then the plan is applied.
	if err := os.WriteFile(path, []byte(strings.Replace(awsClouds, "count: 2", "count: 4", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	clouds.ran = nil
	out, err = run("apply", "--yes")
	resize := "aws eks update-nodegroup-config --cluster-name differently --nodegroup-name differently-2026 --scaling-config minSize=4,maxSize=4,desiredSize=4 --region us-east-1"
	if err != nil || tf.applied() != 2 || !strings.Contains(out, "> change node group differently-2026 (scaling_config)") ||
		len(clouds.ran) < 2 || clouds.ran[0] != resize || !strings.HasPrefix(clouds.ran[1], "aws eks wait nodegroup-active ") {
		t.Fatalf("a resize, then the apply: %v %v\n%s", err, clouds.ran, out)
	}
	if out, err = run("diff"); err != nil || !strings.Contains(out, "Nothing to do.") {
		t.Fatalf("diff after the resize: %v\n%s", err, out)
	}
}

func TestInfraAWSRefusals(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	f, err := readInfraFile(writeInfra(t, awsClouds))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := func(create bool) infraTargetPlan {
		t.Helper()
		base, err := planInfra(t.Context(), f, "aws")
		if err != nil {
			t.Fatal(err)
		}
		return planInfraFiles(t.Context(), f, base, infraFilesOptions{Dir: dir, Source: "infrastructure.yaml", CreateState: create}).Targets[0]
	}
	refused := func(what string, p infraTargetPlan, want string) {
		t.Helper()
		if !strings.Contains(p.Problem, want) || len(p.Actions) != 0 || tf.applied() != 0 {
			t.Fatalf("%s: %+v", what, p)
		}
	}
	// The aws CLI signed in to another account reads nothing, and the tool
	// is never run.
	clouds.awsAccount = "999999999999"
	refused("another account", files(true), "signed in to account 999999999999, not 123456789012")
	if len(tf.ran) != 0 {
		t.Fatalf("nothing runs against another account: %v", tf.ran)
	}
	clouds.awsAccount = "123456789012"

	// No tool, an old tool, and a tool that is not one.
	tf.tools = map[string]string{}
	refused("no tool", files(false), "Neither `tofu` nor `terraform` is installed")
	tf.tools = map[string]string{"terraform": "1.9.8"}
	refused("an old tool", files(false), "Differently needs 1.11.1 or later")
	t.Setenv("DIFFERENTLY_TERRAFORM", "pulumi")
	refused("another tool", files(false), "is not a Terraform tool")
	// Both installed: tofu unless the person chose terraform.
	tf.tools = map[string]string{"tofu": "1.13.11", "terraform": "1.17.3"}
	t.Setenv("DIFFERENTLY_TERRAFORM", "terraform")
	if p := files(false); p.Problem != "" || !strings.Contains(p.Actions[len(p.Actions)-1].Description, "with Terraform 1.17.3") {
		t.Fatalf("the chosen tool: %+v", p)
	}
	t.Setenv("DIFFERENTLY_TERRAFORM", "")

	// A bucket of that name this sign-in may not use, and a locked state.
	tf.forbidden = true
	refused("a bucket of someone else", files(true), "exists and this sign-in may not use it")
	tf.forbidden, tf.locked = false, true
	refused("a locked state", files(true), "is locked by ci@runner since 2026-12-02 10:00:00 UTC")
	if p := files(true); !strings.Contains(p.Problem, "force-unlock 6a1b") {
		t.Fatalf("how to release the lock: %s", p.Problem)
	}
	tf.locked = false

	// A state the other tool wrote is refused: one tool per state.
	key := "differently-sandbox-eu-aws-123456789012-state/cluster/cluster.tfstate"
	tf.states[key] = fakeState{Tool: "terraform", Name: "differently", Nodes: 2, Machine: "m6i.xlarge"}
	refused("the other tool's state", files(true), "was written by `terraform`, and this would run `tofu`")
	delete(tf.states, key)

	// A cluster made elsewhere is not in this state: the plan would create
	// it, so it is left alone.
	clouds.clusters["aws/us-east-1/differently"] = map[string]any{
		"cluster": map[string]any{"arn": "arn:aws:eks:us-east-1:123456789012:cluster/differently", "status": "ACTIVE", "endpoint": "https://differently.eks.test",
			"tags": map[string]string{"managed-by": "differently", "differently-installation": "sandbox-eu"}},
		"nodegroup": map[string]any{"instanceTypes": []string{"m6i.xlarge"}, "scalingConfig": map[string]any{"desiredSize": 5}},
	}
	if p := files(true); len(p.Drift) == 0 {
		t.Fatalf("its drift is still reported: %+v", p)
	}
	refused("a cluster made elsewhere", files(true), "is not in this target's Terraform state")
	// A cluster that is not running, and another installation's, are never planned.
	cluster := clouds.clusters["aws/us-east-1/differently"]["cluster"].(map[string]any)
	tf.ran = nil
	cluster["status"] = "CREATING"
	refused("a busy cluster", files(true), "is creating")
	cluster["status"] = "FAILED"
	refused("a failed cluster", files(true), "is failed")
	cluster["status"], cluster["tags"] = "ACTIVE", map[string]string{"differently-installation": "someone-else"}
	refused("another installation's cluster", files(true), "belongs to installation someone-else")
	if len(tf.ran) != 0 {
		t.Fatalf("the tool is never run for a cluster that is left alone: %v", tf.ran)
	}
	// Its missing ownership tags are added with tag-resource, which keeps the others.
	cluster["tags"] = map[string]string{"team": "platform"}
	base, _ := planInfra(t.Context(), f, "aws")
	if a := base.Targets[0].Actions; len(a) == 0 || !strings.HasPrefix(strings.Join(a[0].Commands[0], " "), "aws eks tag-resource --resource-arn arn:aws:eks:us-east-1:123456789012:cluster/differently --tags ") {
		t.Fatalf("tags are merged on a present cluster: %+v", base.Targets[0])
	}
}

func TestInfraPlanWords(t *testing.T) {
	change := func(kind, action string, before, after map[string]any) tfrun.ResourceChange {
		return tfrun.ResourceChange{Type: kind, Action: action, Before: before, After: after}
	}
	got := infraPlanWords([]tfrun.ResourceChange{
		change("aws_eks_addon", tfrun.ActionCreate, nil, map[string]any{"addon_name": "coredns"}),
		change("aws_iam_role", tfrun.ActionChange, map[string]any{}, map[string]any{}),
		change("aws_eks_node_group", tfrun.ActionReplace, map[string]any{"node_group_name": "differently-1"}, map[string]any{}),
		change("aws_eks_cluster", tfrun.ActionReplace, map[string]any{"name": "differently"}, map[string]any{"name": "differently"}),
		change("aws_nat_gateway", tfrun.ActionDestroy, map[string]any{}, nil),
	})
	want := []string{
		"delete NAT gateway",
		"replace EKS cluster differently: the cluster and everything on it is deleted",
		"replace node group differently-1: deleted, then created again",
		"change 1 supporting resources (1 iam role)",
		"create cluster add-on coredns",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the plan in plain words:\n%s", strings.Join(got, "\n"))
	}
}

// The rendered files name the account and the tool, keep no credential, and
// put the state where the needs of a stack will find the cluster's outputs.
func TestInfraAWSRenderedFiles(t *testing.T) {
	f, err := readInfraFile(writeInfra(t, awsClouds+"    profile: sandbox-admin\n"))
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := renderInfra(f, "infrastructure.yaml", "aws")
	if err != nil {
		t.Fatal(err)
	}
	main, backend := string(files["aws/main.tf"]), string(files["aws/backend.hcl"])
	for _, want := range []string{
		`required_version = ">= 1.11.1"`, `backend "s3" {}`, `allowed_account_ids = ["123456789012"]`, `region              = "us-east-1"`,
		`differently-installation = "sandbox-eu"`, `variable "differently_tool"`, `output "differently_tool"`,
		`instance_types = ["m6i.xlarge"]`, `enableNetworkPolicy = "true"`, `eks-pod-identity-agent`, `aws-ebs-csi-driver`, `defaultStorageClass = { enabled = true }`,
		`output "network"`, `private_subnets      = module.vpc.private_subnets`, `output "cluster"`, `oidc_provider_arn = module.eks.oidc_provider_arn`,
		`aws eks update-kubeconfig --name differently --alias differently-aws --region us-east-1 --profile sandbox-admin`,
	} {
		if !strings.Contains(main, want) {
			t.Fatalf("main.tf lacks %q:\n%s", want, main)
		}
	}
	if !strings.Contains(backend, `bucket       = "differently-sandbox-eu-aws-123456789012-state"`) || !strings.Contains(backend, `key          = "cluster/cluster.tfstate"`) ||
		!strings.Contains(backend, "use_lockfile = true") || !strings.Contains(backend, "encrypt      = true") {
		t.Fatalf("backend.hcl:\n%s", backend)
	}
	// The CLI profile belongs to this machine: it is in the connect command a
	// person runs, and never in the provider or the backend.
	if strings.Contains(backend, "sandbox-admin") || strings.Contains(main, "profile =") {
		t.Fatal("the CLI profile must not be written into the provider or the backend")
	}
	if !infraGenerated(files["aws/main.tf"]) || !infraGenerated(files["aws/backend.hcl"]) {
		t.Fatal("both files are marked as generated")
	}
}

// Each cloud's outputs are read into that cloud's own struct, and a target
// that has not been applied has none.
func TestInfraClusterOutputsPerCloud(t *testing.T) {
	for cloud, c := range map[string]struct {
		body, outputs string
		check         func(infraTargetOutputs) bool
	}{
		"aws": {awsClouds, `"cluster":{"value":{"name":"differently","oidc_provider_arn":"arn:oidc"}},"network":{"value":{"vpc_id":"vpc-1","private_subnets":["subnet-a","subnet-b"],"node_security_groups":["sg-1"]}}`,
			func(o infraTargetOutputs) bool {
				return o.GCP == nil && o.Azure == nil && o.AWS != nil && o.AWS.Cluster.OIDCProviderARN == "arn:oidc" && o.AWS.Network.VPCID == "vpc-1" &&
					len(o.AWS.Network.PrivateSubnets) == 2 && o.AWS.Network.NodeSecurityGroups[0] == "sg-1"
			}},
		"gcp": {twoClouds, `"cluster":{"value":{"name":"differently","workload_pool":"demo-project.svc.id.goog"}},"network":{"value":{"network":"net-id","subnetwork":"subnet-id","region":"us-central1"}}`,
			func(o infraTargetOutputs) bool {
				return o.AWS == nil && o.Azure == nil && o.GCP != nil && o.GCP.Cluster.WorkloadPool == "demo-project.svc.id.goog" &&
					o.GCP.Network.Network == "net-id" && o.GCP.Network.Subnetwork == "subnet-id" && o.GCP.Network.Region == "us-central1"
			}},
		"azure": {twoClouds, `"cluster":{"value":{"name":"differently","oidc_issuer_url":"https://issuer"}},"network":{"value":{"network_id":"vnet","nodes_subnet_id":"nodes","private_endpoint_subnet_id":"endpoints","private_dns_zones":{"privatelink.mysql.database.azure.com":"zone-id"}}}`,
			func(o infraTargetOutputs) bool {
				return o.AWS == nil && o.GCP == nil && o.Azure != nil && o.Azure.Cluster.OIDCIssuerURL == "https://issuer" && o.Azure.Network.NetworkID == "vnet" &&
					o.Azure.Network.NodesSubnetID == "nodes" && o.Azure.Network.PrivateEndpointSubnetID == "endpoints" &&
					o.Azure.Network.PrivateDNSZones[infraAKSMySQLZone] == "zone-id"
			}},
	} {
		t.Run(cloud, func(t *testing.T) {
			tf := newFakeTerraform(t, newFakeClouds(t))
			tf.outputs = "," + c.outputs
			source := writeInfra(t, c.body)
			f, err := readInfraFile(source)
			if err != nil {
				t.Fatal(err)
			}
			var target infraTarget
			for _, candidate := range f.Targets {
				if candidate.Cloud == cloud {
					target = candidate
				}
			}
			dir := t.TempDir()
			if _, ok, err := readInfraTargetOutputs(t.Context(), f, target, source, dir); err != nil || ok {
				t.Fatalf("a target that was never applied has no outputs: %v %v", ok, err)
			}
			base, err := planInfra(t.Context(), f, target.Name)
			if err != nil {
				t.Fatal(err)
			}
			opts := infraFilesOptions{Dir: dir, Source: source, CreateState: true}
			if err := applyInfra(t.Context(), planInfraFiles(t.Context(), f, base, opts), func(string) {}); err != nil {
				t.Fatal(err)
			}
			out, ok, err := readInfraTargetOutputs(t.Context(), f, target, source, dir)
			if err != nil || !ok || !c.check(out) {
				t.Fatalf("outputs: %+v %v %v", out, ok, err)
			}
		})
	}
}
