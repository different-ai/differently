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
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/different-ai/differently/internal/tfrun"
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
	// current is the kubeconfig's current context; users are the user
	// entries of contexts whose user is not named as the context is.
	current  string
	users    map[string]string
	runtimes map[string]bool // context -> OpenSandbox installed
	// ingress is each context's ingress; values are the Traefik values
	// files helm was given, by context.
	ingress map[string]ingressState
	// releases are Helm releases by context/namespace/name: chart and status.
	releases map[string][2]string
	values   map[string]string
	ran      []string
	// readErr makes reads for an account fail with this text.
	readErr map[string]string
	// awsAccount is the account aws sts reports.
	awsAccount string
	// networks answers the reads of an existing network's checks
	// (infra_network_test.go); nil answers none.
	networks *fakeNetworks
	// more answers other reads, such as a target's existing pieces
	// (infra_clusterless_test.go); nil answers none.
	more func(command string, args []string) (string, error, bool)
	// services and volumes are each context's LoadBalancer Services and
	// PersistentVolumes, as cloud destroy reads and deletes them;
	// orphaned are what the cloud would keep of them once their cluster
	// is deleted: load balancers and disks.
	services map[string][]fakeService
	volumes  map[string][]fakeVolume
	orphaned []string
}

// fakeService is a LoadBalancer Service, with the load balancer the cloud
// made for it.
type fakeService struct{ Namespace, Name string }

// fakeVolume is a PersistentVolume with its claim and its disk.
type fakeVolume struct {
	Name, Policy, ClaimNamespace, Claim string
	// Released is set once its claim is gone while the policy kept it, or
	// while the cloud is slow to delete it (Stuck).
	Released, Stuck bool
}

// readKubernetes answers kubectl's reads of Services and volumes.
func (f *fakeClouds) readKubernetes(kube, what string) string {
	var items []map[string]any
	if what == "services" {
		for _, s := range f.services[kube] {
			items = append(items, map[string]any{"metadata": map[string]string{"name": s.Name, "namespace": s.Namespace}, "spec": map[string]string{"type": "LoadBalancer"}})
		}
		items = append(items, map[string]any{"metadata": map[string]string{"name": "kubernetes", "namespace": "default"}, "spec": map[string]string{"type": "ClusterIP"}})
	} else {
		for _, v := range f.volumes[kube] {
			spec := map[string]any{"persistentVolumeReclaimPolicy": v.Policy, "capacity": map[string]string{"storage": "10Gi"}}
			// A released volume keeps naming the claim it had.
			if v.Claim != "" {
				spec["claimRef"] = map[string]string{"name": v.Claim, "namespace": v.ClaimNamespace}
			}
			items = append(items, map[string]any{"metadata": map[string]string{"name": v.Name}, "spec": spec})
		}
	}
	raw, _ := json.Marshal(map[string]any{"items": items})
	return string(raw)
}

// kubectlVerb is the verb of a kubectl command that names its context:
// the first word after the context and namespace flags.
func kubectlVerb(args []string) string {
	if len(args) < 3 || args[0] != "--context" {
		return ""
	}
	for i := 2; i < len(args); i++ {
		if args[i] == "--namespace" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

// changeKubernetes does what kubectl's patch, delete and wait do to the
// Services and volumes, and the cloud with their load balancers and disks.
func (f *fakeClouds) changeKubernetes(kube string, args []string) error {
	namespace := flag(args, "--namespace")
	verb := ""
	var rest []string
	for i := 2; i < len(args); i++ {
		if args[i] == "--namespace" {
			i++
			continue
		}
		if verb == "" {
			verb = args[i]
			continue
		}
		if !strings.HasPrefix(args[i], "-") {
			rest = append(rest, args[i])
		}
	}
	releaseClaims := func(gone func(v fakeVolume) bool) {
		var kept []fakeVolume
		for _, v := range f.volumes[kube] {
			switch {
			case !gone(v):
				kept = append(kept, v)
			case v.Policy == "Delete" && !v.Stuck:
				// The cloud deletes the disk with the volume.
			default:
				v.Released = true
				kept = append(kept, v)
			}
		}
		f.volumes[kube] = kept
	}
	switch {
	case verb == "patch" && rest[0] == "persistentvolume":
		for i, v := range f.volumes[kube] {
			if v.Name == rest[1] {
				f.volumes[kube][i].Policy = "Delete"
			}
		}
		// A released volume set to Delete goes, with its disk.
		f.volumes[kube] = slices.DeleteFunc(f.volumes[kube], func(v fakeVolume) bool { return v.Released && v.Policy == "Delete" })
	case verb == "delete" && rest[0] == "namespace":
		names := rest[1:]
		f.services[kube] = slices.DeleteFunc(f.services[kube], func(s fakeService) bool { return slices.Contains(names, s.Namespace) })
		releaseClaims(func(v fakeVolume) bool { return !v.Released && slices.Contains(names, v.ClaimNamespace) })
	case verb == "delete" && rest[0] == "service":
		f.services[kube] = slices.DeleteFunc(f.services[kube], func(s fakeService) bool { return s.Namespace == namespace && s.Name == rest[1] })
	case verb == "delete" && rest[0] == "persistentvolumeclaim":
		releaseClaims(func(v fakeVolume) bool { return !v.Released && v.ClaimNamespace == namespace && v.Claim == rest[1] })
	case verb == "wait":
		name := strings.TrimPrefix(rest[0], "persistentvolume/")
		// A released volume set to Delete goes once the cloud gets to it.
		f.volumes[kube] = slices.DeleteFunc(f.volumes[kube], func(v fakeVolume) bool { return v.Released && v.Policy == "Delete" && !v.Stuck })
		if slices.ContainsFunc(f.volumes[kube], func(v fakeVolume) bool { return v.Name == name }) {
			return errors.New("error: timed out waiting for the condition on persistentvolumes/" + name)
		}
	default:
		return errors.New("the fake cluster does not do kubectl " + strings.Join(args, " "))
	}
	return nil
}

func newFakeClouds(t *testing.T) *fakeClouds {
	t.Helper()
	f := &fakeClouds{clusters: map[string]map[string]any{}, groups: map[string]bool{}, contexts: map[string]string{},
		runtimes: map[string]bool{}, ingress: map[string]ingressState{}, releases: map[string][2]string{}, values: map[string]string{}, readErr: map[string]string{}, awsAccount: "123456789012",
		services: map[string][]fakeService{}, volumes: map[string][]fakeVolume{}}
	oldLook, oldRun, oldExec := toolLook, toolRun, runInstallCommand
	t.Cleanup(func() { toolLook, toolRun, runInstallCommand = oldLook, oldRun, oldExec })
	toolLook = func(name string) (string, error) { return "/tool/" + name, nil }
	toolRun = func(_ context.Context, name string, args ...string) (string, error) { return f.read(name, args) }
	runInstallCommand = func(_ context.Context, input []byte, name string, args ...string) ([]byte, error) {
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
	case command == "kubectl config view -o json":
		// Each context's cluster entry is named as it is; its user entry
		// too, unless users names another.
		type entry struct {
			Name    string            `json:"name"`
			Context map[string]string `json:"context"`
		}
		var contexts []entry
		for _, c := range slices.Sorted(maps.Keys(f.contexts)) {
			contexts = append(contexts, entry{c, map[string]string{"cluster": c, "user": cmp.Or(f.users[c], c)}})
		}
		raw, _ := json.Marshal(map[string]any{"current-context": f.current, "contexts": contexts})
		return string(raw), nil
	case strings.HasPrefix(command, "kubectl --context ") && strings.Contains(command, "get service opensandbox-server"):
		if f.runtimes[args[1]] {
			return "service/opensandbox-server", nil
		}
		return "", errors.New(`Error from server (NotFound): services "opensandbox-server" not found`)
	case strings.HasPrefix(command, "helm list "):
		prefix, list := flag(args, "--kube-context")+"/"+flag(args, "--namespace")+"/", []map[string]string{}
		for key, r := range f.releases {
			if name, ok := strings.CutPrefix(key, prefix); ok {
				list = append(list, map[string]string{"name": name, "chart": r[0], "status": r[1]})
			}
		}
		raw, _ := json.Marshal(list)
		return string(raw), nil
	case strings.Contains(command, "get --raw /apis/networking.k8s.io/v1/ingressclasses/"+clusterIngressClass):
		if f.ingress[args[1]].Class != "" {
			return `{"metadata":{"name":"differently"}}`, nil
		}
		return "", errors.New("Error from server (NotFound): ingressclass")
	case strings.Contains(command, "get --raw /apis/cert-manager.io/v1/clusterissuers/"+clusterIssuer):
		state := f.ingress[args[1]]
		if state.Issuer == "" {
			return "", errors.New("Error from server (NotFound): the server could not find the requested resource")
		}
		if state.Certificates == certificatesLetsEncrypt {
			return fmt.Sprintf(`{"metadata":{"name":"differently"},"spec":{"acme":{"server":%q,"email":%q}}}`, letsEncryptDirectory, state.Email), nil
		}
		return `{"metadata":{"name":"differently"},"spec":{"selfSigned":{}}}`, nil
	case strings.HasPrefix(command, "kubectl --context ") && strings.Contains(command, "get service "+clusterIngressService):
		return "LoadBalancer|" + f.ingress[args[1]].Address, nil
	case strings.HasPrefix(command, "kubectl --context ") && strings.HasSuffix(command, " get services --all-namespaces -o json"):
		return f.readKubernetes(args[1], "services"), nil
	case strings.HasPrefix(command, "kubectl --context ") && strings.HasSuffix(command, " get persistentvolumes -o json"):
		return f.readKubernetes(args[1], "volumes"), nil
	}
	if f.networks != nil {
		if out, err, ok := f.networks.read(command, args); ok {
			return out, err
		}
	}
	if f.more != nil {
		if out, err, ok := f.more(command, args); ok {
			return out, err
		}
	}
	return "", errors.New("unexpected read: " + command)
}

func (f *fakeClouds) change(name string, args []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	command := name + " " + strings.Join(args, " ")
	f.ran = append(f.ran, command)
	if verb := kubectlVerb(args); name == "kubectl" && slices.Contains([]string{"patch", "delete", "wait"}, verb) {
		return f.changeKubernetes(args[1], args)
	}
	switch {
	case strings.HasPrefix(command, "kubectl config delete-context "):
		if _, ok := f.contexts[args[2]]; !ok {
			return errors.New("error: cannot delete context " + args[2] + ", not in /home/operator/.kube/config")
		}
		delete(f.contexts, args[2])
	case strings.HasPrefix(command, "kubectl config delete-cluster "), strings.HasPrefix(command, "kubectl config delete-user "):
	case command == "kubectl config unset current-context":
		f.current = ""
	case strings.HasPrefix(command, "aws eks update-kubeconfig "):
		f.contexts[flag(args, "--alias")] = flag(args, "--name") + ".eks.test"
	case strings.HasPrefix(command, "aws eks update-nodegroup-config "):
		c := f.clusters["aws/"+flag(args, "--region")+"/"+flag(args, "--cluster-name")]
		var n int
		fmt.Sscanf(flag(args, "--scaling-config"), "minSize=%d", &n)
		c["nodegroup"].(map[string]any)["scalingConfig"] = map[string]any{"desiredSize": n}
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
			"currentNodeCount": 2, "resourceLabels": labels, "nodePools": []any{map[string]any{"config": map[string]any{"machineType": flag(args, "--machine-type")}}},
			"networkConfig":      map[string]any{"network": flag(args, "--network"), "subnetwork": flag(args, "--subnetwork")},
			"ipAllocationPolicy": map[string]any{"clusterSecondaryRangeName": flag(args, "--cluster-secondary-range-name"), "servicesSecondaryRangeName": flag(args, "--services-secondary-range-name")}}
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
			"agentPoolProfiles": []any{map[string]any{"vmSize": flag(args, "--node-vm-size"), "count": 2, "vnetSubnetId": flag(args, "--vnet-subnet-id")}},
			"networkProfile":    map[string]any{"podCidr": flag(args, "--pod-cidr"), "serviceCidr": flag(args, "--service-cidr")}}
	case strings.HasPrefix(command, "az aks get-credentials "):
		// az names the context after the cluster unless --context says otherwise.
		name := flag(args, "--name")
		kubeContext := flag(args, "--context")
		if kubeContext == "" {
			kubeContext = name
		}
		f.contexts[kubeContext] = name + ".aks.test"
	case strings.HasPrefix(command, "helm upgrade --install opensandbox-server "):
		f.runtimes[flag(args, "--kube-context")] = true
	case strings.HasPrefix(command, "helm upgrade --install cert-manager "):
		f.releases[flag(args, "--kube-context")+"/"+flag(args, "--namespace")+"/cert-manager"] = [2]string{"cert-manager-" + flag(args, "--version"), "deployed"}
	case strings.HasPrefix(command, "helm upgrade --install traefik "):
		kubeContext := flag(args, "--kube-context")
		f.releases[kubeContext+"/"+flag(args, "--namespace")+"/traefik"] = [2]string{"traefik-" + flag(args, "--version"), "deployed"}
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
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: gcp, account: p, location: us-east1, tenant: 11111111-2222-3333-4444-555555555555}]":           "tenant is for Azure",
		"version: 1\ninstallation: ok\ntargets: [{name: a1, cloud: azure, account: s, location: eastus, tenant: contoso.onmicrosoft.com}]":                        "tenant must be an Entra tenant ID",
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
	if len(azure.Drift) != 2 || !strings.Contains(azure.Drift[0].What, "Standard_D4s_v5") || !strings.Contains(azure.Drift[1].What, "the cluster has 3") {
		t.Fatalf("drift: %+v", azure.Drift)
	}
	var descriptions []string
	for _, a := range azure.Actions {
		descriptions = append(descriptions, a.Description)
	}
	if len(azure.Actions) != 3 || !strings.HasPrefix(descriptions[0], "Add the ownership labels") || !strings.HasPrefix(descriptions[1], "Connect kubectl") ||
		azure.Actions[2].OpenSandbox != "differently-azure" || !strings.HasSuffix(strings.Join(azure.Actions[1].Commands[0], " "), "--context differently-azure") {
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
	if !slices.ContainsFunc(gcp.Drift, func(d infraDrift) bool { return strings.Contains(d.What, "the cluster has terraform") }) ||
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
	tf := newFakeTerraform(t, clouds)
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
		{"--target", "gcp"},               // the default: apply the rendered files
		{"--target", "gcp", "--add-only"}, // create with the cloud CLIs directly
	} {
		// Exit 3: nothing was applied, which a script must not take for
		// a change.
		out, errOut, err := apply(args...)
		if exitCodeOf(err) != exitNotApplied {
			t.Fatalf("apply %v without --yes: %v, want exit %d", args, err, exitNotApplied)
		}
		if len(clouds.ran) != 0 || tf.applied() != 0 || len(tf.buckets) != 0 || !strings.Contains(err.Error(), "--yes") ||
			!strings.Contains(out, "gcp (gcp demo-project): cluster differently missing") || strings.Contains(out, "azure (") {
			t.Fatalf("apply %v without --yes ran %v %v\n%s\n%s", args, clouds.ran, tf.ran, out, errOut)
		}
		deploys := len(args) == 2
		// The tool's plan is shown in plain words, with what apply does first.
		planned := strings.Contains(out, "  > create GKE cluster differently\n  > create node pool differently\n  > create network differently\n  > create subnet differently\n  > create 2 supporting resources (1 project iam member, 1 service account)\n") &&
			strings.Contains(out, "+ Create the state bucket differently-sandbox-eu-gcp-demo-project-state") &&
			strings.Contains(out, "gcloud services enable container.googleapis.com compute.googleapis.com iam.googleapis.com cloudresourcemanager.googleapis.com artifactregistry.googleapis.com iamcredentials.googleapis.com --project=demo-project --quiet") &&
			strings.Contains(out, "with OpenTofu 1.13.11 (state: gs://differently-sandbox-eu-gcp-demo-project-state/cluster/cluster/default.tfstate)")
		if deploys != planned || deploys == strings.Contains(out, "gcloud container clusters create") {
			t.Fatalf("apply %v planned the wrong steps:\n%s", args, out)
		}
	}

	// Azure is planned the same way, and the plan says what comes first.
	out, _, err := apply("--target", "azure")
	if exitCodeOf(err) != exitNotApplied || len(clouds.ran) != 0 || tf.applied() != 0 || len(tf.buckets) != 0 ||
		!strings.Contains(out, "  > create AKS cluster differently\n  > create network differently\n") ||
		!strings.Contains(out, "+ Register the resource providers the cluster needs") ||
		!strings.Contains(out, "+ Create the state's storage account dfy") || !strings.Contains(out, "in resource group differently") ||
		!strings.Contains(out, "az group create --name differently --location eastus") ||
		!strings.Contains(out, ".blob.core.windows.net/tfstate/cluster/cluster.tfstate)") {
		t.Fatalf("Azure without --yes: %v %v\n%s", err, clouds.ran, out)
	}
}

func TestInfraDiffListsWhatApplyWouldDo(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, twoClouds)
	diff := func(want string, args ...string) {
		t.Helper()
		root := newRoot()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"cloud", "diff", "-f", path}, args...))
		if err := root.Execute(); err != nil || !strings.Contains(out.String(), want) {
			t.Fatalf("diff %s: %v\n%s", args, err, out.String())
		}
	}
	diff("gcloud container clusters create", "--target", "gcp", "--add-only")
	if entries, _ := os.ReadDir(os.Getenv("DIFFERENTLY_HOME")); len(entries) != 0 {
		t.Fatal("diff with --add-only writes no files")
	}
	// A diff is the tool's plan, made from generated files in the cache;
	// nothing in the cloud changes, the state bucket included.
	diff("> create GKE cluster differently", "--target", "gcp")
	diff("> create AKS cluster differently", "--target", "azure")
	if len(clouds.ran) != 0 || tf.applied() != 0 || len(tf.buckets) != 0 || len(clouds.groups) != 0 {
		t.Fatalf("diff changes nothing: %v %v", clouds.ran, tf.ran)
	}
}

// driftWhats are the drift lines' words, without what apply does.
func driftWhats(drift []infraDrift) []string {
	out := make([]string, len(drift))
	for i, d := range drift {
		out[i] = d.What
	}
	return out
}

// Each drift line says, by itself and truthfully, whether apply changes it,
// and a node pool that is gone is said so, never as an empty machine type.
func TestInfraDriftSaysWhatApplyDoes(t *testing.T) {
	f, err := readInfraFile(writeInfra(t, twoClouds))
	if err != nil {
		t.Fatal(err)
	}
	gcp := f.Targets[0]
	// The node pool was deleted by hand: GKE reports no pool and no node.
	gone := clusterDrift(f, gcp, infraObserved{State: "RUNNING", Location: gcp.Location, Zones: 1})
	if len(gone) != 1 || gone[0].What != "the node pool differently is missing" || !gone[0].missing {
		t.Fatalf("a missing pool is one line: %+v", gone)
	}
	if got := gone[0].line(); got != "the node pool differently is missing; apply --add-only does not create it" {
		t.Fatalf("--add-only never creates it: %q", got)
	}
	poolCreate := tfrun.ResourceChange{Type: "google_container_node_pool", Action: tfrun.ActionCreate}
	p := infraTargetPlan{Cloud: "gcp", Drift: slices.Clone(gone)}
	driftOutcome(&p, []tfrun.ResourceChange{poolCreate})
	if got := p.Drift[0].line(); got != "the node pool differently is missing; apply creates it" || p.Drift[0].Apply != driftCreates {
		t.Fatalf("the files create the pool again: %q", got)
	}

	// Another machine type and count, and a label someone changed.
	drift := clusterDrift(f, gcp, infraObserved{Machines: []string{"", "e2-medium"}, Nodes: 3, Zones: 1})
	drift = append(drift, infraDrift{What: "label managed-by: the file says differently, the cluster has terraform", Apply: driftLeaves, kind: "label", addOnly: true})
	if got := strings.Join(driftWhats(drift), "\n"); got != "machine type: the file says e2-standard-4, the node pools use e2-medium\nnodes: the file says 2, the cluster has 3\nlabel managed-by: the file says differently, the cluster has terraform" {
		t.Fatalf("no empty value, one line each:\n%s", got)
	}
	for _, d := range drift {
		if !strings.HasSuffix(d.line(), " (apply --add-only leaves this as it is)") {
			t.Fatalf("--add-only changes no cluster: %q", d.line())
		}
	}
	for _, c := range []struct {
		name    string
		changes []tfrun.ResourceChange
		want    []string
	}{
		{"an empty plan", nil, []string{driftLeaves, driftLeaves, driftLeaves}},
		{"a new count", []tfrun.ResourceChange{{Type: "google_container_node_pool", Action: tfrun.ActionChange,
			Before: map[string]any{"node_count": 3.0, "name": "differently"}, After: map[string]any{"node_count": 2.0, "name": "differently"}}},
			[]string{driftLeaves, driftChanges, driftLeaves}},
		{"a pool replaced for its machines, and the labels put back", []tfrun.ResourceChange{
			{Type: "google_container_node_pool", Action: tfrun.ActionReplace, After: map[string]any{"name": "differently"}},
			{Type: "google_container_cluster", Action: tfrun.ActionChange,
				Before: map[string]any{"resource_labels": map[string]any{"managed-by": "terraform"}}, After: map[string]any{"resource_labels": map[string]any{"managed-by": "differently"}}}},
			[]string{driftReplaces, driftReplaces, driftChanges}},
		{"the cluster changed elsewhere", []tfrun.ResourceChange{{Type: "google_container_cluster", Action: tfrun.ActionChange,
			Before: map[string]any{"release_channel": "STABLE"}, After: map[string]any{"release_channel": "REGULAR"}}},
			[]string{driftLeaves, driftLeaves, driftLeaves}},
	} {
		p := infraTargetPlan{Cloud: "gcp", Drift: slices.Clone(drift)}
		for i := range p.Drift {
			p.Drift[i].addOnly = false
		}
		driftOutcome(&p, c.changes)
		for i, d := range p.Drift {
			want := map[string]string{driftLeaves: " (apply leaves this as it is)", driftChanges: " (apply changes this to match the file)",
				driftReplaces: " (apply replaces the node pool differently)"}[c.want[i]]
			if d.Apply != c.want[i] || !strings.HasSuffix(d.line(), want) {
				t.Errorf("%s: %q", c.name, d.line())
			}
		}
	}

	// Read again after apply, a line says only what the cloud still
	// reports: no plan is asked then.
	read := infraPlan{Targets: []infraTargetPlan{{Cloud: "gcp", Drift: drift}}}.readAfterApply()
	if got := read.Targets[0].Drift[1].line(); got != "nodes: the file says 2, the cluster has 3 (the cloud still reports this after apply)" || drift[1].after {
		t.Fatalf("after apply: %q", got)
	}

	// The plan as diff prints it: no line says both, and nothing after
	// the list contradicts it.
	var out strings.Builder
	p = infraTargetPlan{Target: "gcp", Cloud: "gcp", Account: "demo-project", Cluster: "differently", Status: "present", Drift: gone,
		Actions: []infraAction{{Description: "Apply the files"}}}
	driftOutcome(&p, []tfrun.ResourceChange{poolCreate})
	writeInfraPlan(&out, infraPlan{Targets: []infraTargetPlan{p}})
	if got := out.String(); !strings.Contains(got, "  ~ the node pool differently is missing; apply creates it\n") || strings.Contains(got, "  (") || strings.Contains(got, "leaves") {
		t.Fatalf("the plan:\n%s", got)
	}
}

// Apply says it installs OpenSandbox only when the file asks for it.
func TestInfraApplySaysOnlyWhatItDoesAfterADeploy(t *testing.T) {
	for _, c := range []struct {
		file string
		want string
	}{
		{twoClouds, "After each deploy, apply connects kubectl and installs OpenSandbox."},
		{strings.Replace(twoClouds, "  opensandbox: true\n", "  ingress: {email: ops@example.com}\n", 1), "After each deploy, apply connects kubectl and installs the ingress controller and certificate issuer."},
		{strings.Replace(twoClouds, "runtime:\n  opensandbox: true\n", "", 1), "After each deploy, apply connects kubectl."},
	} {
		clouds := newFakeClouds(t)
		newFakeTerraform(t, clouds)
		t.Setenv("DIFFERENTLY_HOME", t.TempDir())
		root := newRoot()
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)
		root.SetArgs([]string{"cloud", "apply", "-f", writeInfra(t, c.file)})
		// Without --yes it only plans, and exits 3.
		if err := root.Execute(); exitCodeOf(err) != exitNotApplied {
			t.Fatal(err, out.String(), errOut.String())
		}
		if !strings.Contains(out.String(), "\n"+c.want+"\n") || strings.Contains(out.String(), "Drift listed above") {
			t.Errorf("want %q in:\n%s", c.want, out.String())
		}
	}
}
