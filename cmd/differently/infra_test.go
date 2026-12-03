package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeClouds is a small stateful stand-in for gcloud, az, kubectl and helm:
// apply's commands change it, so a second diff shows what apply left.
type fakeClouds struct {
	mu       sync.Mutex
	clusters map[string]map[string]any // key: cloud/account/name
	groups   map[string]bool           // key: subscription/group
	// groupTags are an existing group's tags, for az group show.
	groupTags map[string]map[string]string
	contexts  map[string]string // context -> server host
	runtimes  map[string]bool   // context -> OpenSandbox installed
	// ingress is each context's ingress; values are the Traefik values
	// files helm was given, by context.
	ingress map[string]ingressState
	values  map[string]string
	ran     []string
	// readErr makes reads for an account fail with this text.
	readErr map[string]string
	// previews are the what-if and Infrastructure Manager preview commands
	// run, which change nothing; previewErr makes them fail with this text.
	previews   []string
	previewErr string
	// awsAccount is the account aws sts reports; stacks are CloudFormation
	// stacks by region/name.
	awsAccount string
	stacks     map[string]fakeStack
}

type fakeStack struct {
	Status string
	Tags   map[string]string
}

// preview answers the commands that show a deploy without making it, and
// reports whether command was one.
func (f *fakeClouds) preview(name string, args []string) ([]byte, bool, error) {
	command := name + " " + strings.Join(args, " ")
	switch {
	case strings.HasPrefix(command, "aws cloudformation delete-change-set "), strings.HasPrefix(command, "aws cloudformation wait change-set-create-complete "):
		return nil, true, nil
	case strings.HasPrefix(command, "aws cloudformation delete-stack "):
		f.mu.Lock()
		defer f.mu.Unlock()
		if s, ok := f.stacks[flag(args, "--region")+"/"+flag(args, "--stack-name")]; ok && s.Status != "REVIEW_IN_PROGRESS" {
			return nil, true, errors.New("preview must never delete a real stack")
		}
		delete(f.stacks, flag(args, "--region")+"/"+flag(args, "--stack-name"))
		return nil, true, nil
	case strings.HasPrefix(command, "aws cloudformation describe-change-set "):
		return []byte(`{"Status":"CREATE_COMPLETE","Changes":[{"ResourceChange":{"Action":"Add","LogicalResourceId":"Cluster","ResourceType":"AWS::EKS::Cluster"}},` +
			`{"ResourceChange":{"Action":"Add","LogicalResourceId":"NodeGroup","ResourceType":"AWS::EKS::Nodegroup"}}]}`), true, nil
	case strings.HasPrefix(command, "aws cloudformation create-change-set "):
		if flag(args, "--change-set-type") == "CREATE" {
			f.mu.Lock()
			key := flag(args, "--region") + "/" + flag(args, "--stack-name")
			if _, ok := f.stacks[key]; !ok {
				f.stacks[key] = fakeStack{Status: "REVIEW_IN_PROGRESS"}
			}
			f.mu.Unlock()
		}
	case strings.HasPrefix(command, "az deployment sub what-if "), strings.HasPrefix(command, "gcloud infra-manager previews create "):
	case strings.HasPrefix(command, "gcloud infra-manager previews delete "):
		return nil, true, nil
	case strings.HasPrefix(command, "gcloud infra-manager deployments describe "):
		return []byte("ERROR: (gcloud.infra-manager.deployments.describe) NOT_FOUND"), true, errors.New("exit status 1")
	case strings.HasPrefix(command, "gcloud infra-manager previews export "):
		plan := `{"resource_changes":[{"address":"google_container_cluster.cluster","change":{"actions":["create"]}},` +
			`{"address":"google_project_service.container","change":{"actions":["no-op"]}}]}`
		return nil, true, os.WriteFile(flag(args, "--file")+".json", []byte(plan), 0o600)
	default:
		return nil, false, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.previews = append(f.previews, command)
	if f.previewErr != "" {
		return []byte(f.previewErr), true, errors.New("exit status 1")
	}
	if name == "az" {
		return []byte("Resource changes: 2 to create.\n"), true, nil
	}
	if name == "aws" {
		return []byte(`{"Id":"arn:aws:cloudformation:changeSet/differently-preview"}`), true, nil
	}
	return nil, true, nil
}

func newFakeClouds(t *testing.T) *fakeClouds {
	t.Helper()
	f := &fakeClouds{clusters: map[string]map[string]any{}, groups: map[string]bool{}, contexts: map[string]string{},
		runtimes: map[string]bool{}, ingress: map[string]ingressState{}, values: map[string]string{}, readErr: map[string]string{}, awsAccount: "123456789012", stacks: map[string]fakeStack{}}
	oldLook, oldRun, oldExec := toolLook, toolRun, runInstallCommand
	t.Cleanup(func() { toolLook, toolRun, runInstallCommand = oldLook, oldRun, oldExec })
	toolLook = func(name string) (string, error) { return "/tool/" + name, nil }
	toolRun = func(_ context.Context, name string, args ...string) (string, error) { return f.read(name, args) }
	runInstallCommand = func(_ context.Context, input []byte, name string, args ...string) ([]byte, error) {
		if out, ok, err := f.preview(name, args); ok {
			return out, err
		}
		if bytes.Contains(input, []byte(`"kind":"ClusterIssuer"`)) {
			f.issue(args[1], input)
		}
		return nil, f.change(name, args)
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
	case strings.HasPrefix(command, "aws cloudformation describe-stacks "):
		s, ok := f.stacks[flag(args, "--region")+"/"+flag(args, "--stack-name")]
		if !ok {
			return "", errors.New("An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id " + flag(args, "--stack-name") + " does not exist")
		}
		var tags []map[string]string
		for k, v := range s.Tags {
			tags = append(tags, map[string]string{"Key": k, "Value": v})
		}
		raw, _ := json.Marshal(map[string]any{"Stacks": []any{map[string]any{"StackStatus": s.Status, "Tags": tags}}})
		return string(raw), nil
	case strings.HasPrefix(command, "aws eks describe-cluster "):
		if c, ok := f.clusters["aws/"+flag(args, "--region")+"/"+flag(args, "--name")]; ok {
			raw, _ := json.Marshal(map[string]any{"cluster": c["cluster"]})
			return string(raw), nil
		}
		return "", errors.New("An error occurred (ResourceNotFoundException) when calling the DescribeCluster operation: No cluster found for name: differently.")
	case strings.HasPrefix(command, "aws eks list-nodegroups "):
		if f.clusters["aws/"+flag(args, "--region")+"/"+flag(args, "--cluster-name")] == nil {
			return `{"nodegroups":[]}`, nil
		}
		return `{"nodegroups":["differently"]}`, nil
	case strings.HasPrefix(command, "aws eks describe-nodegroup "):
		raw, _ := json.Marshal(map[string]any{"nodegroup": f.clusters["aws/"+flag(args, "--region")+"/"+flag(args, "--cluster-name")]["nodegroup"]})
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
	case strings.HasPrefix(command, "az group show "):
		key := account + "/" + flag(args, "--name")
		if !f.groups[key] {
			return "", errors.New("(ResourceGroupNotFound) Resource group '" + flag(args, "--name") + "' could not be found.")
		}
		raw, _ := json.Marshal(map[string]any{"tags": f.groupTags[key]})
		return string(raw), nil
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
	case strings.HasPrefix(command, "kubectl --context ") && strings.Contains(command, "get ingressclass "+clusterIngressClass):
		if f.ingress[args[1]].Class != "" {
			return "ingressclass.networking.k8s.io/" + clusterIngressClass, nil
		}
		return "", nil
	case strings.HasPrefix(command, "kubectl --context ") && strings.Contains(command, "get clusterissuers.cert-manager.io"):
		state := f.ingress[args[1]]
		if state.Issuer == "" {
			return "", errors.New(`error: the server doesn't have a resource type "clusterissuers"`)
		}
		server := ""
		if state.Certificates == certificatesLetsEncrypt {
			server = letsEncryptDirectory
		}
		return state.Issuer + "|" + server + "|" + state.Email, nil
	case strings.HasPrefix(command, "kubectl --context ") && strings.Contains(command, "get service "+clusterIngressService):
		return "LoadBalancer|" + f.ingress[args[1]].Address, nil
	}
	return "", errors.New("unexpected read: " + command)
}

func (f *fakeClouds) change(name string, args []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	command := name + " " + strings.Join(args, " ")
	f.ran = append(f.ran, command)
	switch {
	case strings.HasPrefix(command, "aws eks update-kubeconfig "):
		f.contexts[flag(args, "--alias")] = flag(args, "--name") + ".eks.test"
	case strings.HasPrefix(command, "aws eks tag-resource "):
		for key, c := range f.clusters {
			cluster, _ := c["cluster"].(map[string]any)
			if cluster == nil || cluster["arn"] != flag(args, "--resource-arn") {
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
		f.contexts[flag(args, "--name")] = flag(args, "--name") + ".aks.test"
	case strings.HasPrefix(command, "helm upgrade --install opensandbox-server "):
		f.runtimes[flag(args, "--kube-context")] = true
	case strings.HasPrefix(command, "helm upgrade --install traefik "):
		kubeContext := flag(args, "--kube-context")
		raw, err := os.ReadFile(flag(args, "--values"))
		if err != nil {
			return err
		}
		state := f.ingress[kubeContext]
		state.Class, state.Address = clusterIngressClass, "203.0.113.7"
		if strings.Contains(string(raw), "aws-load-balancer-type") {
			state.Address = "k8s-traefik-0123.elb.us-east-1.amazonaws.com"
		}
		f.ingress[kubeContext], f.values[kubeContext] = state, string(raw)
	}
	return nil
}

// issue records the ClusterIssuer kubectl apply was given.
func (f *fakeClouds) issue(kubeContext string, manifest []byte) {
	var issuer struct {
		Metadata struct{ Name string }
		Spec     struct{ Acme *struct{ Email string } }
	}
	if json.Unmarshal(manifest, &issuer) != nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.ingress[kubeContext]
	state.Issuer, state.Certificates, state.Email = issuer.Metadata.Name, certificatesSelfSigned, ""
	if issuer.Spec.Acme != nil {
		state.Certificates, state.Email = certificatesLetsEncrypt, issuer.Spec.Acme.Email
	}
	f.ingress[kubeContext] = state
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
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: aws, account: x, location: us-east-1}]":                                                        "12-digit AWS account",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: aws, account: \"123456789012\", location: us-east1}]":                                          "AWS region",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: aws, account: \"123456789012\", location: us-east-1, profile: \"--x\"}]":                       "profile must be",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: aws, account: \"123456789012\", location: us-east-1, resourceGroup: g}]":                       "AWS uses profile",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: p, location: us-east1, profile: dev}]":                                           "profile is for AWS",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: p, location: us-east1}, {name: a2, cloud: gcp, account: p, location: us-east1}]": "name the same cluster",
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
		azure.Actions[2].OpenSandbox != "differently" {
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
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, twoClouds)
	apply := func(args ...string) (string, string, error) {
		root := newRoot()
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)
		root.SetArgs(append([]string{"cloud", "apply", "-f", path}, args...))
		err := root.Execute()
		return out.String(), errOut.String(), err
	}
	for _, args := range [][]string{
		{"--target", "gcp", "--service-account", testServiceAccount}, // the default: deploy the rendered file
		{"--target", "gcp", "--add-only"},                            // create with the cloud CLIs directly
	} {
		clouds.previews = nil
		out, errOut, err := apply(args...)
		if err != nil {
			t.Fatal(err)
		}
		if len(clouds.ran) != 0 || !strings.Contains(errOut, "--yes") || !strings.Contains(out, "gcp (gcp demo-project): cluster differently missing") ||
			strings.Contains(out, "azure (") {
			t.Fatalf("apply %v without --yes ran %v\n%s\n%s", args, clouds.ran, out, errOut)
		}
		deploys := args[2] != "--add-only"
		if deploys != strings.Contains(out, "gcloud infra-manager deployments apply") || deploys == strings.Contains(out, "gcloud container clusters create") {
			t.Fatalf("apply %v planned the wrong steps:\n%s", args, out)
		}
		// Every deploy is previewed first, and the plan's changes shown.
		previewed := strings.Contains(out, "Preview of gcp, from an Infrastructure Manager preview:\n  create google_container_cluster.cluster\n")
		if deploys != previewed || deploys != (len(clouds.previews) == 1) || strings.Contains(out, "no-op") {
			t.Fatalf("apply %v previews %v:\n%s", args, clouds.previews, out)
		}
		if deploys && strings.Contains(clouds.previews[0], "--deployment=") {
			t.Fatalf("a new deployment is previewed without --deployment: %s", clouds.previews[0])
		}
	}

	// Azure's preview is az deployment sub what-if, printed as az prints it.
	out, _, err := apply("--target", "azure")
	if err != nil || !strings.Contains(out, "Preview of azure, from az deployment sub what-if:\n  Resource changes: 2 to create.") {
		t.Fatalf("Azure what-if: %v\n%s", err, out)
	}

	// A preview that fails: a note without --yes, and no deploy with it.
	clouds.previewErr = "ERROR: Infrastructure Manager API has not been used in project demo-project"
	out, _, err = apply("--target", "gcp", "--service-account", testServiceAccount)
	if err != nil || !strings.Contains(out, "The preview failed") || !strings.Contains(out, "previews again and deploys only if that preview succeeds") ||
		!strings.Contains(out, "gcloud infra-manager deployments apply") {
		t.Fatalf("a failed preview without --yes keeps the plan: %v\n%s", err, out)
	}
	out, _, err = apply("--target", "gcp", "--service-account", testServiceAccount, "--yes")
	if err == nil || !strings.Contains(out, "The preview failed, so the file was not deployed") ||
		slices.ContainsFunc(clouds.ran, func(c string) bool { return strings.Contains(c, "deployments apply") }) {
		t.Fatalf("a failed preview with --yes deploys nothing: %v %v\n%s", err, clouds.ran, out)
	}
	if !slices.ContainsFunc(clouds.ran, func(c string) bool { return strings.HasPrefix(c, "gcloud services enable config.googleapis.com") }) {
		t.Fatalf("with --yes the API is turned on before the preview: %v", clouds.ran)
	}
}

func TestInfraDiffListsWhatApplyWouldDo(t *testing.T) {
	clouds := newFakeClouds(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, twoClouds)
	for args, want := range map[string]string{
		"--service-account=" + testServiceAccount: "gcloud infra-manager deployments apply",
		"--add-only": "gcloud container clusters create",
	} {
		root := newRoot()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs([]string{"cloud", "diff", "-f", path, "--target", "gcp", args})
		if err := root.Execute(); err != nil || !strings.Contains(out.String(), want) {
			t.Fatalf("diff %s: %v\n%s", args, err, out.String())
		}
	}
	if len(clouds.ran) != 0 || len(clouds.previews) != 0 {
		t.Fatalf("diff changes and previews nothing: %v %v", clouds.ran, clouds.previews)
	}
	if entries, _ := os.ReadDir(os.Getenv("DIFFERENTLY_HOME")); len(entries) != 0 {
		t.Fatal("diff writes no files")
	}
}
