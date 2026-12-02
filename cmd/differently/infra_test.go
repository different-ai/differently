package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"sigs.k8s.io/yaml"
)

// fakeClouds is a small stateful stand-in for gcloud, az, kubectl and helm:
// apply's commands change it, so a second diff shows what apply left.
type fakeClouds struct {
	mu       sync.Mutex
	clusters map[string]map[string]any // key: cloud/account/name
	groups   map[string]bool           // key: subscription/group
	contexts map[string]string         // context -> server host
	runtimes map[string]bool           // context -> OpenSandbox installed
	ran      []string
	// readErr makes reads for an account fail with this text.
	readErr map[string]string
	// awsAccount is the account aws sts reports.
	awsAccount string
	stdin      map[string]string // command prefix -> what it read
}

func newFakeClouds(t *testing.T) *fakeClouds {
	t.Helper()
	f := &fakeClouds{clusters: map[string]map[string]any{}, groups: map[string]bool{}, contexts: map[string]string{},
		runtimes: map[string]bool{}, readErr: map[string]string{}, awsAccount: "123456789012", stdin: map[string]string{}}
	oldLook, oldRun, oldExec := toolLook, toolRun, runInstallCommand
	t.Cleanup(func() { toolLook, toolRun, runInstallCommand = oldLook, oldRun, oldExec })
	toolLook = func(name string) (string, error) { return "/tool/" + name, nil }
	toolRun = func(_ context.Context, name string, args ...string) (string, error) { return f.read(name, args) }
	runInstallCommand = func(_ context.Context, input []byte, name string, args ...string) ([]byte, error) {
		return nil, f.change(name, args, input)
	}
	return f
}

func flag(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
	}
	return ""
}

func (f *fakeClouds) read(name string, args []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	command := name + " " + strings.Join(args, " ")
	account := flag(args, "--project") + flag(args, "--subscription")
	if problem := f.readErr[account]; problem != "" && (strings.Contains(command, "clusters describe") || strings.Contains(command, "aks show")) {
		return "", errors.New(problem)
	}
	switch {
	case strings.HasPrefix(command, "aws sts get-caller-identity"):
		return `{"Account":"` + f.awsAccount + `","Arn":"arn:aws:iam::` + f.awsAccount + `:user/operator"}`, nil
	case strings.HasPrefix(command, "aws eks describe-cluster "):
		if c, ok := f.clusters["aws/"+flag(args, "--region")+"/"+flag(args, "--name")]; ok {
			raw, _ := json.Marshal(map[string]any{"cluster": c["cluster"]})
			return string(raw), nil
		}
		return "", errors.New("An error occurred (ResourceNotFoundException) when calling the DescribeCluster operation: No cluster found for name: differently.")
	case strings.HasPrefix(command, "aws eks list-nodegroups "):
		c := f.clusters["aws/"+flag(args, "--region")+"/"+flag(args, "--cluster-name")]
		raw, _ := json.Marshal(map[string]any{"nodegroups": []string{"differently"}})
		if c == nil {
			raw = []byte(`{"nodegroups":[]}`)
		}
		return string(raw), nil
	case strings.HasPrefix(command, "aws eks describe-nodegroup "):
		c := f.clusters["aws/"+flag(args, "--region")+"/"+flag(args, "--cluster-name")]
		raw, _ := json.Marshal(map[string]any{"nodegroup": c["nodegroup"]})
		return string(raw), nil
	case command == "gcloud config get-value account":
		return "operator@example.test\n", nil
	case strings.HasPrefix(command, "gcloud container clusters describe "):
		if c, ok := f.clusters["gcp/"+account+"/"+args[3]]; ok {
			raw, _ := json.Marshal(c)
			return string(raw), nil
		}
		return "", errors.New("ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: cluster")
	case strings.HasPrefix(command, "az aks show "):
		if c, ok := f.clusters["azure/"+account+"/"+flag(args, "--name")]; ok {
			raw, _ := json.Marshal(c)
			return string(raw), nil
		}
		return "", errors.New("(ResourceNotFound) The Resource 'Microsoft.ContainerService/managedClusters/x' was not found.")
	case strings.HasPrefix(command, "az group exists "):
		if f.groups[account+"/"+flag(args, "--name")] {
			return "true\n", nil
		}
		return "false\n", nil
	case command == "kubectl config get-contexts -o name":
		var names []string
		for c := range f.contexts {
			names = append(names, c)
		}
		return strings.Join(names, "\n"), nil
	case strings.HasPrefix(command, "kubectl config view --context "):
		return "https://" + f.contexts[args[3]], nil
	case strings.HasPrefix(command, "kubectl --context ") && strings.Contains(command, "get service opensandbox-server"):
		if f.runtimes[args[1]] {
			return "service/opensandbox-server", nil
		}
		return "", errors.New(`Error from server (NotFound): services "opensandbox-server" not found`)
	}
	return "", errors.New("unexpected read: " + command)
}

func (f *fakeClouds) change(name string, args []string, input []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	command := name + " " + strings.Join(args, " ")
	f.ran = append(f.ran, command)
	switch {
	case strings.HasPrefix(command, "eksctl create cluster -f - "):
		f.stdin["eksctl create cluster"] = string(input)
		var cfg struct {
			Metadata struct {
				Name, Region string
				Tags         map[string]string
			}
			ManagedNodeGroups []struct {
				InstanceType    string `json:"instanceType"`
				DesiredCapacity int    `json:"desiredCapacity"`
			} `json:"managedNodeGroups"`
		}
		if err := yaml.Unmarshal(input, &cfg); err != nil || len(cfg.ManagedNodeGroups) != 1 {
			return errors.New("eksctl: unreadable ClusterConfig")
		}
		name := cfg.Metadata.Name
		f.clusters["aws/"+cfg.Metadata.Region+"/"+name] = map[string]any{
			"cluster": map[string]any{"arn": "arn:aws:eks:" + cfg.Metadata.Region + ":" + f.awsAccount + ":cluster/" + name, "status": "ACTIVE",
				"endpoint": "https://" + name + ".eks.test", "tags": cfg.Metadata.Tags},
			"nodegroup": map[string]any{"instanceTypes": []string{cfg.ManagedNodeGroups[0].InstanceType},
				"scalingConfig": map[string]any{"desiredSize": cfg.ManagedNodeGroups[0].DesiredCapacity}},
		}
	case strings.HasPrefix(command, "aws eks update-kubeconfig "):
		f.contexts[flag(args, "--alias")] = flag(args, "--name") + ".eks.test"
	case strings.HasPrefix(command, "aws eks tag-resource "):
		arn := flag(args, "--resource-arn")
		for key, c := range f.clusters {
			cluster, _ := c["cluster"].(map[string]any)
			if cluster == nil || cluster["arn"] != arn {
				continue
			}
			tags, _ := cluster["tags"].(map[string]string)
			if tags == nil {
				tags = map[string]string{}
			}
			for _, pair := range strings.Split(flag(args, "--tags"), ",") {
				k, v, _ := strings.Cut(pair, "=")
				tags[k] = v
			}
			cluster["tags"] = tags
			f.clusters[key] = c
		}
	case strings.HasPrefix(command, "gcloud container clusters create "):
		project, location := flag(args, "--project"), flag(args, "--location")
		labels := map[string]string{}
		for _, pair := range strings.Split(flag(args, "--labels"), ",") {
			if k, v, ok := strings.Cut(pair, "="); ok {
				labels[k] = v
			}
		}
		f.clusters["gcp/"+project+"/"+args[3]] = map[string]any{"status": "RUNNING", "location": location, "endpoint": args[3] + ".gke.test",
			"selfLink":         "https://container.googleapis.com/v1/projects/" + project + "/clusters/" + args[3],
			"currentNodeCount": 2, "resourceLabels": labels, "nodePools": []any{map[string]any{"config": map[string]any{"machineType": flag(args, "--machine-type")}}}}
	case strings.HasPrefix(command, "gcloud container clusters get-credentials "):
		f.contexts["gke_"+flag(args, "--project")+"_"+flag(args, "--location")+"_"+args[3]] = args[3] + ".gke.test"
	case strings.HasPrefix(command, "gcloud container clusters update "):
		c := f.clusters["gcp/"+flag(args, "--project")+"/"+args[3]]
		labels, _ := c["resourceLabels"].(map[string]string)
		if labels == nil {
			labels = map[string]string{}
		}
		for _, pair := range strings.Split(flag(args, "--update-labels"), ",") {
			k, v, _ := strings.Cut(pair, "=")
			labels[k] = v
		}
		c["resourceLabels"] = labels
	case strings.HasPrefix(command, "az group create "):
		f.groups[flag(args, "--subscription")+"/"+flag(args, "--name")] = true
	case strings.HasPrefix(command, "az aks create "):
		sub, group, cluster := flag(args, "--subscription"), flag(args, "--resource-group"), flag(args, "--name")
		if !f.groups[sub+"/"+group] {
			return errors.New("ResourceGroupNotFound")
		}
		tags := map[string]string{}
		if i := slices.Index(args, "--tags"); i >= 0 {
			for _, pair := range args[i+1:] {
				if strings.HasPrefix(pair, "-") {
					break
				}
				k, v, _ := strings.Cut(pair, "=")
				tags[k] = v
			}
		}
		f.clusters["azure/"+sub+"/"+cluster] = map[string]any{"id": "/subscriptions/" + sub + "/resourceGroups/" + group + "/providers/Microsoft.ContainerService/managedClusters/" + cluster,
			"location": flag(args, "--location"), "provisioningState": "Succeeded", "fqdn": cluster + ".aks.test", "tags": tags,
			"agentPoolProfiles": []any{map[string]any{"vmSize": flag(args, "--node-vm-size"), "count": 2}}}
	case strings.HasPrefix(command, "az aks get-credentials "):
		f.contexts[cmp.Or(flag(args, "--context"), flag(args, "--name"))] = flag(args, "--name") + ".aks.test"
	case strings.HasPrefix(command, "helm upgrade --install opensandbox-server "):
		f.runtimes[flag(args, "--kube-context")] = true
	}
	return nil
}

func writeInfra(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "infrastructure.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const twoClouds = `
version: 1
installation: sandbox-eu
cluster:
  nodes: {size: standard, count: 2}
runtime:
  opensandbox: true
targets:
  - name: gcp
    cloud: gcp
    account: demo-project
    location: us-central1-a
  - name: azure
    cloud: azure
    account: demo-subscription
    location: eastus
`

const threeClouds = twoClouds + `  - name: aws
    cloud: aws
    account: "123456789012"
    location: us-east-1
`

func TestInfraFileDefaultsAndRefusals(t *testing.T) {
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	if f.Cluster.Name != "differently" || f.Targets[1].ResourceGroup != "differently" ||
		f.machineType(f.Targets[0]) != "e2-standard-4" || f.machineType(f.Targets[1]) != "Standard_D4s_v5" {
		t.Fatalf("defaults: %+v", f)
	}
	for body, want := range map[string]string{
		"version: 2\ninstallation: x1\ntargets: []":                                                                                                               "version",
		"version: 1\ninstallation: Bad_Name\n":                                                                                                                    "installation",
		"version: 1\ninstallation: ok\nextra: true":                                                                                                               "unknown field",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: oracle, account: x, location: us-east-1}]":                                                     "gcp, azure or aws",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: aws, account: x, location: us-east-1}]":                                                        "12-digit",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: aws, account: \"123456789012\", location: eastus}]":                                            "AWS region",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: x, location: us-east1, profile: p}]":                                             "AWS targets",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: x, location: us-east1}, {name: b1, cloud: gcp, account: x, location: us-east1}]": "same cluster",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: x, location: --project=evil}]":                                                   "location",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: -x, location: us-east1}]":                                                        "account",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: x, location: us-east1, resourceGroup: g}]":                                       "Azure targets",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: azure, account: x, location: eastus, identity: me@x.test}]":                                    "Google Cloud",
		"version: 1\ninstallation: ok\ncluster: {nodes: {size: huge}}\ntargets: [{name: a1, cloud: gcp, account: x, location: us-east1}]":                         "size",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: x, location: us-east1}, {name: a1, cloud: gcp, account: y, location: us-east1}]": "twice",
	} {
		if _, err := readInfraFile(writeInfra(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want an error about %s", body, err, want)
		}
	}
}

func TestInfraCreatesTheSameShapeOnBothCloudsAndIsIdempotent(t *testing.T) {
	clouds := newFakeClouds(t)
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range plan.Targets {
		if target.Status != "missing" || len(target.Actions) != 2 || target.Actions[1].OpenSandbox != target.Context {
			t.Fatalf("missing cluster plan: %+v", target)
		}
	}
	gcpCreate := strings.Join(plan.Targets[0].Actions[0].Commands[1], " ")
	for _, want := range []string{"--num-nodes=2", "--machine-type=e2-standard-4", "--labels=differently-installation=sandbox-eu,managed-by=differently", "--location=us-central1-a"} {
		if !strings.Contains(gcpCreate, want) {
			t.Fatalf("GKE create lacks %s: %s", want, gcpCreate)
		}
	}
	azureCommands := plan.Targets[1].Actions[0].Commands
	if strings.Join(azureCommands[1][:3], " ") != "az group create" || !slices.Contains(azureCommands[1], "managed-by=differently") {
		t.Fatalf("a missing resource group is created with the ownership tags: %v", azureCommands)
	}
	if create := strings.Join(azureCommands[2], " "); !strings.Contains(create, "--node-vm-size Standard_D4s_v5") || !strings.Contains(create, "--node-count 2") ||
		!strings.Contains(create, "--tags differently-installation=sandbox-eu managed-by=differently") {
		t.Fatalf("AKS create: %s", create)
	}

	var progress []string
	if err := applyInfra(t.Context(), plan, func(s string) { progress = append(progress, s) }); err != nil {
		t.Fatal(err, progress)
	}
	again, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	if again.pending() {
		t.Fatalf("a second diff after apply should be empty: %+v", again)
	}
	for _, target := range again.Targets {
		if target.Status != "present" || len(target.Drift) != 0 {
			t.Fatalf("after apply: %+v", target)
		}
	}
	ran := len(clouds.ran)
	if err := applyInfra(t.Context(), again, func(string) {}); err != nil || len(clouds.ran) != ran {
		t.Fatalf("applying an empty plan ran %v (%v)", clouds.ran[ran:], err)
	}
}

func TestInfraAdoptsAnExistingClusterWithoutChangingItsShape(t *testing.T) {
	clouds := newFakeClouds(t)
	clouds.groups["demo-subscription/shared"] = true
	clouds.clusters["azure/demo-subscription/differently"] = map[string]any{
		"id":       "/subscriptions/demo-subscription/resourceGroups/shared/providers/Microsoft.ContainerService/managedClusters/differently",
		"location": "eastus", "provisioningState": "Succeeded", "fqdn": "differently.aks.test", "tags": map[string]string{"team": "platform"},
		"agentPoolProfiles": []any{map[string]any{"vmSize": "Standard_D8s_v5", "count": 3}}}
	clouds.clusters["gcp/demo-project/differently"] = map[string]any{"status": "RUNNING", "location": "us-central1", "endpoint": "differently.gke.test",
		"currentNodeCount": 6, "locations": []string{"us-central1-a", "us-central1-b", "us-central1-c"},
		"resourceLabels": map[string]string{"managed-by": "differently", "differently-installation": "sandbox-eu"},
		"nodePools":      []any{map[string]any{"config": map[string]any{"machineType": "e2-standard-4"}}}}
	clouds.contexts["gke_demo-project_us-central1_differently"] = "differently.gke.test"
	clouds.runtimes["gke_demo-project_us-central1_differently"] = true
	f, err := readInfraFile(writeInfra(t, strings.NewReplacer("us-central1-a", "us-central1", "location: eastus", "location: eastus\n    resourceGroup: shared").Replace(twoClouds)))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	gcp, azure := plan.Targets[0], plan.Targets[1]
	if gcp.Status != "present" || len(gcp.Actions) != 0 || len(gcp.Drift) != 0 {
		t.Fatalf("a regional GKE cluster with 2 nodes in each of 3 zones matches count 2: %+v", gcp)
	}
	if len(azure.Drift) != 2 || !strings.Contains(azure.Drift[0], "Standard_D4s_v5") || !strings.Contains(azure.Drift[1], "the cluster has 3") {
		t.Fatalf("drift: %+v", azure.Drift)
	}
	var descriptions []string
	for _, a := range azure.Actions {
		descriptions = append(descriptions, a.Description)
	}
	if len(azure.Actions) != 3 || !strings.HasPrefix(descriptions[0], "Add the ownership labels") || !strings.HasPrefix(descriptions[1], "Connect kubectl") ||
		azure.Actions[2].OpenSandbox != "differently-azure" {
		t.Fatalf("actions: %v", descriptions)
	}
	tag := strings.Join(azure.Actions[0].Commands[0], " ")
	if !strings.Contains(tag, "az tag update --resource-id /subscriptions/demo-subscription/") || !strings.Contains(tag, "--operation Merge") {
		t.Fatalf("labels must merge, never replace the cluster's tags: %s", tag)
	}
	if err := applyInfra(t.Context(), plan, func(string) {}); err != nil {
		t.Fatal(err)
	}
	for _, command := range clouds.ran {
		for _, refused := range []string{"az group create", "aks create", "aks scale", "aks update", "nodepool", "resize", "delete"} {
			if strings.Contains(command, refused) {
				t.Fatalf("apply changed an existing cluster's shape or group: %s", command)
			}
		}
	}
}

// The same shape on EKS: eksctl reads a ClusterConfig with the file's size,
// count and labels, and kubectl gets a context named for the target, so two
// targets never share one.
func TestInfraCreatesTheSameShapeOnEKS(t *testing.T) {
	clouds := newFakeClouds(t)
	f, err := readInfraFile(writeInfra(t, threeClouds))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	contexts := map[string]bool{}
	for _, target := range plan.Targets {
		contexts[target.Context] = true
	}
	if len(contexts) != 3 {
		t.Fatalf("each target gets its own kubectl context: %v", contexts)
	}
	aws := plan.Targets[2]
	if aws.Status != "missing" || aws.Context != "differently-aws" || len(aws.Actions) != 2 {
		t.Fatalf("EKS plan: %+v", aws)
	}
	create := aws.Actions[0]
	if got := strings.Join(create.Commands[0], " "); got != "eksctl create cluster -f - --region us-east-1" {
		t.Fatalf("eksctl command: %s", got)
	}
	config := create.Stdin[0]
	for _, want := range []string{"instanceType: m6i.xlarge", "desiredCapacity: 2", "enableNetworkPolicy", "differently-installation: sandbox-eu", "withOIDC: true", "region: us-east-1"} {
		if !strings.Contains(config, want) {
			t.Fatalf("ClusterConfig lacks %q:\n%s", want, config)
		}
	}
	var out bytes.Buffer
	writeInfraPlan(&out, plan)
	if !strings.Contains(out.String(), "        | ") || !strings.Contains(out.String(), "instanceType: m6i.xlarge") {
		t.Fatalf("the review shows what eksctl reads:\n%s", out.String())
	}
	if err := applyInfra(t.Context(), plan, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if clouds.stdin["eksctl create cluster"] != config {
		t.Fatal("eksctl did not read the reviewed ClusterConfig")
	}
	again, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	if again.pending() {
		t.Fatalf("a second diff after apply should be empty: %+v", again)
	}

	// An EKS cluster made elsewhere gets the missing tag added, never replaced.
	clouds.clusters["aws/us-east-1/differently"]["cluster"].(map[string]any)["tags"] = map[string]string{"team": "platform", "managed-by": "differently"}
	plan, err = planInfra(t.Context(), f, "aws")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Targets[0].Actions) == 0 {
		t.Fatalf("missing tag not planned: %+v", plan.Targets[0])
	}
	if tag := strings.Join(plan.Targets[0].Actions[0].Commands[0], " "); tag != "aws eks tag-resource --resource-arn arn:aws:eks:us-east-1:123456789012:cluster/differently --tags differently-installation=sandbox-eu --region us-east-1" {
		t.Fatalf("tag command: %s", tag)
	}
}

// A profile signed in to another account would create the cluster there.
func TestInfraRefusesTheWrongAWSAccount(t *testing.T) {
	clouds := newFakeClouds(t)
	clouds.awsAccount = "999999999999"
	f, err := readInfraFile(writeInfra(t, threeClouds))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planInfra(t.Context(), f, "aws")
	if err != nil {
		t.Fatal(err)
	}
	if aws := plan.Targets[0]; aws.Status != "unknown" || len(aws.Actions) != 0 || !strings.Contains(aws.Problem, "signed in to account 999999999999, not 123456789012") {
		t.Fatalf("wrong account: %+v", aws)
	}
	clouds.awsAccount = "123456789012"
	toolLook = func(name string) (string, error) {
		if name == "eksctl" {
			return "", errors.New("missing")
		}
		return "/tool/" + name, nil
	}
	if plan, _ := planInfra(t.Context(), f, "aws"); len(plan.Targets[0].Actions) != 0 || !strings.Contains(plan.Targets[0].Problem, "eksctl") {
		t.Fatalf("without eksctl: %+v", plan.Targets[0])
	}
}

func TestInfraNeverTakesOverAnotherInstallationsCluster(t *testing.T) {
	clouds := newFakeClouds(t)
	cluster := func(labels map[string]string) map[string]any {
		return map[string]any{"status": "RUNNING", "location": "us-central1-a", "endpoint": "differently.gke.test", "currentNodeCount": 2,
			"resourceLabels": labels, "nodePools": []any{map[string]any{"config": map[string]any{"machineType": "e2-standard-4"}}}}
	}
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	clouds.clusters["gcp/demo-project/differently"] = cluster(map[string]string{"differently-installation": "someone-else"})
	plan, err := planInfra(t.Context(), f, "gcp")
	if err != nil {
		t.Fatal(err)
	}
	if gcp := plan.Targets[0]; len(gcp.Actions) != 0 || !strings.Contains(gcp.Problem, "belongs to installation someone-else") {
		t.Fatalf("another installation's cluster: %+v", gcp)
	}
	clouds.clusters["gcp/demo-project/differently"] = cluster(map[string]string{"managed-by": "terraform"})
	plan, err = planInfra(t.Context(), f, "gcp")
	if err != nil {
		t.Fatal(err)
	}
	gcp := plan.Targets[0]
	if !slices.ContainsFunc(gcp.Drift, func(d string) bool { return strings.Contains(d, "the cluster has terraform") }) ||
		!strings.Contains(strings.Join(gcp.Actions[0].Commands[0], " "), "--update-labels=differently-installation=sandbox-eu --quiet") {
		t.Fatalf("a conflicting label is reported and kept; only the absent one is added: %+v", gcp)
	}
}

func TestInfraReportsWhatItCannotRead(t *testing.T) {
	clouds := newFakeClouds(t)
	clouds.readErr["demo-project"] = "ERROR: (gcloud.container.clusters.describe) ResponseError: code=403, message=Required \"container.clusters.get\" permission(s)"
	clouds.readErr["demo-subscription"] = "(MissingSubscriptionRegistration) The subscription is not registered to use namespace 'Microsoft.ContainerService'."
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	if gcp := plan.Targets[0]; gcp.Status != "unknown" || len(gcp.Actions) != 0 || !strings.Contains(gcp.Problem, "cannot list Kubernetes clusters") {
		t.Fatalf("a permission error is reported, not applied around: %+v", gcp)
	}
	if azure := plan.Targets[1]; azure.Status != "missing" || len(azure.Actions) != 2 ||
		strings.Join(azure.Actions[0].Commands[0][:3], " ") != "az provider register" {
		t.Fatalf("an unregistered subscription gets the create sequence, which registers AKS first: %+v", azure)
	}
	if _, err := planInfra(t.Context(), f, "nope"); err == nil {
		t.Fatal("an unknown target was accepted")
	}
}

func TestInfraApplyNeedsYes(t *testing.T) {
	clouds := newFakeClouds(t)
	path := writeInfra(t, twoClouds)
	root := newRoot()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"cloud", "apply", "-f", path, "--target", "gcp"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if len(clouds.ran) != 0 || !strings.Contains(errOut.String(), "--yes") || !strings.Contains(out.String(), "gcp (gcp demo-project): cluster differently missing") ||
		strings.Contains(out.String(), "azure (") {
		t.Fatalf("apply without --yes ran %v\n%s\n%s", clouds.ran, out.String(), errOut.String())
	}
}
