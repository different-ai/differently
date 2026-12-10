package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
)

// fakeCluster stands for kubectl and helm against one cluster. It keeps
// the Secrets and the release it is given, and every command it was run
// with, so a test can say what reached the cluster and what never did.
type fakeCluster struct {
	mu          sync.Mutex
	contexts    []string
	secrets     map[string]map[string]string // namespace/name → key → value
	notes       map[string]map[string]string // namespace/name → the Secret's annotations
	applied     []string                     // Kind namespace/name, in order
	release     map[string]any               // nil until helm installs
	releaseName string
	version     string
	description string // description of the last successful Helm revision
	upgrades    int
	restarts    int
	ran         []string // every command line, arguments only
	helmFail    string
	failed      string // the chart version of an update that failed, as Helm keeps it
	pending     bool   // Helm holds the release in pending-upgrade
	// private makes the chart registry want a sign-in; logins are the
	// passwords helm registry login was given.
	private bool
	logins  []string
	// nodePorts says the ingress controller listens on node ports.
	nodePorts bool
	// balancer is the address the ingress controller's load balancer
	// was given: an IP address, a host name, or "" for none yet; "none"
	// for no Service at all.
	balancer string
	// serviceRefused is the Kubernetes user the API server refuses the
	// ingress controller's Service to, "" when it reads it.
	serviceRefused string
	// ingressClasses are the IngressClasses the cluster has.
	ingressClasses []string
	// manifest is what helm get manifest prints.
	manifest string
	// servers points a kubectl context at a cluster other than its own.
	servers        map[string]string
	noStorageClass bool
	// cloud answers the cloud CLIs that toolRun is asked for; nil answers none.
	cloud func(command string) (string, error)
	// objects are the ConfigMaps and CronJobs applied, as JSON:
	// "Kind namespace/name" → the object.
	objects map[string]string
	// labels are the labels of every object applied and not deleted, by
	// "Kind namespace/name": what kubectl get --selector answers from.
	labels map[string]map[string]string
	// archives are the chart archives helm pull --destination writes, by
	// version; a version not here is the example chart packaged.
	archives map[string][]byte
	// notReady makes the release's workloads report no ready pod.
	notReady   bool
	rollbacks  int
	uninstalls int
	// previous is the version before the last upgrade, which a rollback
	// brings back.
	previous string
	// recordAtUpgrade is the stack's update record as the last helm
	// upgrade found it.
	recordAtUpgrade string
	// forbidden is the API server's refusal Helm prints for a read of the
	// release, "" when the context may read it.
	forbidden string
	// rendered is what helm template prints; "" makes it fail.
	rendered string
	// mayNot are the "verb resource" pairs kubectl auth can-i answers no.
	mayNot map[string]bool
	// namespaceRefused are the namespaces whose kubectl get namespace the
	// context is refused, with the API server's refusal.
	namespaceRefused map[string]string
	// namespaces are there before anything is applied; a Namespace
	// applied is there after.
	namespaces []string
	// rbac stands for a kubectl context whose role covers only the
	// stack's namespace: it refuses creating a Namespace, reading ingress
	// classes and storage classes, and granting roles, as the API
	// server's RBAC says so.
	rbac string
	// failKind makes a kubectl apply that writes an object of this kind
	// fail, as an admission webhook would, after any dry run passed.
	failKind string
	// rolledBack is the description of the revision a rollback went back
	// to, and attempted the version it rolled back from; "" before one.
	rolledBack, attempted string
}

// fakeSignedIn says a helm call reads a registry file that helm registry
// login wrote, not the empty one each pull gets.
func fakeSignedIn(args []string) bool {
	b, err := os.ReadFile(flag(args, "--registry-config"))
	return err == nil && strings.Contains(string(b), "signed-in")
}

func newFakeCluster(t *testing.T, contexts ...string) *fakeCluster {
	t.Helper()
	f := &fakeCluster{contexts: contexts, secrets: map[string]map[string]string{}, notes: map[string]map[string]string{}, ingressClasses: []string{"differently"}, balancer: "203.0.113.7",
		objects: map[string]string{}, labels: map[string]map[string]string{}, archives: map[string][]byte{},
		// The chart labels nothing the way a selector would hope for.
		manifest: "---\napiVersion: v1\nkind: Service\nmetadata:\n  name: notes\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: notes-web\n"}
	oldLook, oldRun, oldExec, oldProgress := toolLook, toolRun, runInstallCommand, stackProgress
	t.Cleanup(func() { toolLook, toolRun, runInstallCommand, stackProgress = oldLook, oldRun, oldExec, oldProgress })
	stackProgress = io.Discard
	toolLook = func(name string) (string, error) { return "/tool/" + name, nil }
	toolRun = func(_ context.Context, name string, args ...string) (string, error) { return f.read(name, args) }
	runInstallCommand = func(_ context.Context, input []byte, name string, args ...string) ([]byte, error) {
		err := f.change(input, name, args)
		// A command that printed why it failed, as kubectl does.
		var printed *fakeExitError
		if errors.As(err, &printed) {
			return []byte(printed.out), errors.New("exit status 1")
		}
		return nil, err
	}
	return f
}

// valueHosts is every host a release's values name, under a key host or
// hosts, as its Ingress would answer on them.
func valueHosts(values map[string]any) []string {
	seen := map[string]bool{}
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				walk(k, x)
			}
		case []any:
			for _, x := range v {
				walk(key, x)
			}
		case string:
			if key == "host" || key == "hosts" {
				seen[v] = true
			}
		}
	}
	walk("", values)
	return slices.Sorted(maps.Keys(seen))
}

// fakeExitError is a command that failed and printed out.
type fakeExitError struct{ out string }

func (e *fakeExitError) Error() string { return "exit status 1" }

func (f *fakeCluster) read(name string, args []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	command := name + " " + strings.Join(args, " ")
	f.ran = append(f.ran, command)
	switch {
	case name == "kubectl" && strings.Contains(command, " get ") && strings.HasSuffix(command, " --ignore-not-found -o name") && strings.Contains(command, "/"):
		// Objects named as kind/name: those that exist, as -o name prints them.
		var out []string
		for _, a := range args {
			short, objectName, found := strings.Cut(a, "/")
			if !found {
				continue
			}
			for kind, printed := range fakeKubectlNames {
				if _, ok := f.labels[kind+" "+flag(args, "--namespace")+"/"+objectName]; ok && strings.ToLower(kind) == short {
					out = append(out, printed+"/"+objectName)
				}
			}
		}
		return strings.Join(out, "\n"), nil
	case command == "kubectl config get-contexts -o name":
		return strings.Join(f.contexts, "\n"), nil
	case strings.HasPrefix(command, "kubectl config view --context ") && strings.Contains(command, " --minify "):
		// Each context's server is <context>.cluster.test, unless servers
		// points it at another cluster.
		if server, ok := f.servers[args[3]]; ok {
			return "https://" + server, nil
		}
		return "https://" + args[3] + ".cluster.test", nil
	case name == "helm" && f.forbidden != "" && slices.Contains([]string{"list", "history", "get", "status"}, args[0]):
		return "", errors.New(f.forbidden)
	case name == "helm" && args[0] == "template" && f.rendered != "":
		return f.rendered, nil
	case name == "kubectl" && len(args) == 6 && args[2] == "auth" && args[3] == "can-i":
		if f.mayNot[args[4]+" "+args[5]] {
			// kubectl prints no and exits 1.
			return "", exec.Command("sh", "-c", "exit 1").Run()
		}
		return "yes", nil
	case name == "kubectl" && strings.Contains(command, " auth can-i "):
		// A context whose role covers only the namespace makes no roles;
		// kubectl answers no with exit status 1.
		if f.rbac != "" {
			return "", errors.New("exit status 1")
		}
		return "yes\n", nil
	case name == "helm" && args[0] == "list":
		if slices.Contains(args, "--all") {
			// Helm 4 dropped the flag; the states are named instead.
			return "", errors.New("Error: unknown flag: --all")
		}
		if f.release == nil && f.failed == "" {
			return "[]", nil
		}
		if f.pending {
			return fmt.Sprintf(`[{"name":"notes","chart":"notes-%s","status":"pending-upgrade"}]`, f.version), nil
		}
		if f.failed != "" {
			return fmt.Sprintf(`[{"name":"notes","chart":"notes-%s","status":"failed"}]`, f.failed), nil
		}
		return fmt.Sprintf(`[{"name":"notes","chart":"notes-%s","status":"deployed"}]`, f.version), nil
	case name == "helm" && args[0] == "history":
		// What Helm keeps after an update fails: the revision before it
		// stays deployed. A rollback makes a revision that names the one it
		// went back to, and --max 1 is the latest revision alone.
		var revisions []string
		deployed := 1
		if f.rolledBack != "" {
			revisions = append(revisions, fmt.Sprintf(`{"revision":1,"chart":"notes-%s","status":"superseded","description":%q}`, f.version, f.rolledBack),
				fmt.Sprintf(`{"revision":2,"chart":"notes-%s","status":"superseded","description":"Upgrade complete"}`, f.attempted))
			deployed = 3
		}
		if f.version != "" {
			revisions = append(revisions, fmt.Sprintf(`{"revision":%d,"chart":"notes-%s","status":"deployed","description":%q}`, deployed, f.version, f.description))
		}
		revisions = append(revisions, fmt.Sprintf(`{"revision":%d,"chart":"notes-%s","status":"failed"}`, deployed+1, f.failed))
		if flag(args, "--max") == "1" && f.failed == "" && f.version != "" {
			revisions = revisions[len(revisions)-2 : len(revisions)-1]
		}
		return "[" + strings.Join(revisions, ",") + "]", nil
	case name == "helm" && args[0] == "get" && args[1] == "manifest":
		return f.manifest, nil
	case name == "kubectl" && strings.Contains(command, " get ingressclass "):
		if f.rbac != "" {
			return "", fmt.Errorf(`Error from server (Forbidden): ingressclasses.networking.k8s.io %q is forbidden: User %q cannot get resource "ingressclasses" in API group "networking.k8s.io" at the cluster scope`, args[4], f.rbac)
		}
		if slices.Contains(f.ingressClasses, args[4]) {
			return "ingressclass.networking.k8s.io/" + args[4], nil
		}
		return "", nil
	case name == "kubectl" && strings.Contains(command, " get service traefik "):
		// readService asks for the type, the load balancer's addresses
		// and the node ports at once; ingressOnNodePorts for the type.
		full := strings.Contains(command, "loadBalancer.ingress")
		switch {
		case f.serviceRefused != "":
			return "", fmt.Errorf(`Error from server (Forbidden): services "traefik" is forbidden: User %q cannot get resource "services" in API group "" in the namespace "differently-ingress"`, f.serviceRefused)
		case f.nodePorts && full:
			return fmt.Sprintf("NodePort||%d|%d", clusterIngressHTTPPort, clusterIngressHTTPSPort), nil
		case f.nodePorts:
			return "NodePort", nil
		case f.balancer == "none":
			return "", nil
		case full:
			return "LoadBalancer|" + f.balancer + " ||", nil
		}
		return "LoadBalancer", nil
	case name == "kubectl" && strings.Contains(command, " get ingress "):
		if f.nodePorts {
			return "", errors.New("apply waited for an address a node-port cluster never gives")
		}
		// The release's Ingress answers on the hosts its values name.
		in := map[string]any{"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "203.0.113.7"}}}}}
		if f.release != nil {
			var rules []any
			for _, h := range valueHosts(f.release) {
				rules = append(rules, map[string]any{"host": h})
			}
			in["metadata"] = map[string]any{"name": f.releaseName, "annotations": map[string]any{"meta.helm.sh/release-name": f.releaseName}}
			in["spec"] = map[string]any{"rules": rules}
		}
		b, _ := json.Marshal(map[string]any{"items": []any{in}})
		return string(b), nil
	case name == "kubectl" && strings.Contains(command, " get storageclass "):
		if f.rbac != "" {
			return "", fmt.Errorf(`Error from server (Forbidden): storageclasses.storage.k8s.io is forbidden: User %q cannot list resource "storageclasses" in API group "storage.k8s.io" at the cluster scope`, f.rbac)
		}
		if f.noStorageClass {
			return `{"items":[{"metadata":{"name":"slow"}}]}`, nil
		}
		return `{"items":[{"metadata":{"name":"standard","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}]}`, nil
	case name == "helm" && args[0] == "get":
		b, _ := json.Marshal(f.release)
		return string(b), nil
	case name == "kubectl" && strings.Contains(command, " get secret "):
		s, ok := f.secrets[flag(args, "--namespace")+"/"+args[len(args)-4]]
		if !ok {
			return "", nil
		}
		data := map[string]string{}
		for k, v := range s {
			data[k] = base64.StdEncoding.EncodeToString([]byte(v))
		}
		b, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": f.notes[flag(args, "--namespace")+"/"+args[len(args)-4]]}, "data": data})
		return string(b), nil
	case name == "kubectl" && strings.Contains(command, " get configmap "):
		return f.objects["ConfigMap "+flag(args, "--namespace")+"/"+args[len(args)-4]], nil
	case name == "kubectl" && strings.Contains(command, " get serviceaccount "):
		return f.objects["ServiceAccount "+flag(args, "--namespace")+"/"+args[len(args)-4]], nil
	case name == "kubectl" && (strings.Contains(command, " get role ") || strings.Contains(command, " get rolebinding ") ||
		strings.Contains(command, " get clusterrole ") || strings.Contains(command, " get clusterrolebinding ")):
		kind := map[string]string{"role": "Role", "rolebinding": "RoleBinding", "clusterrole": "ClusterRole", "clusterrolebinding": "ClusterRoleBinding"}[args[len(args)-5]]
		return f.objects[kind+" "+flag(args, "--namespace")+"/"+args[len(args)-4]], nil
	case name == "kubectl" && strings.Contains(command, " get cronjob "):
		return f.objects["CronJob "+flag(args, "--namespace")+"/"+args[len(args)-4]], nil
	case name == "kubectl" && strings.Contains(command, " get "+gatewayKinds+" "):
		// The objects of those kinds that carry every label asked for, in
		// the order of the kinds, as -o name prints them.
		var out []string
		for _, kubectlKind := range strings.Split(gatewayKinds, ",") {
			kind := fakeKinds[kubectlKind]
			for _, key := range sortedKeysOf(f.labels) {
				id, found := strings.CutPrefix(key, kind+" "+flag(args, "--namespace")+"/")
				if !found {
					continue
				}
				matches := true
				for _, pair := range strings.Split(flag(args, "--selector"), ",") {
					k, v, _ := strings.Cut(pair, "=")
					matches = matches && f.labels[key][k] == v
				}
				if matches {
					out = append(out, fakeKubectlNames[kind]+"/"+id)
				}
			}
		}
		return strings.Join(out, "\n"), nil
	case name == "kubectl" && strings.Contains(command, " get namespace ") && strings.HasSuffix(command, " --ignore-not-found -o name"):
		ns := args[len(args)-4]
		if refusal, ok := f.namespaceRefused[ns]; ok {
			return "", errors.New(refusal)
		}
		if slices.Contains(f.namespaces, ns) || slices.Contains(f.applied, "Namespace /"+ns) {
			return "namespace/" + ns, nil
		}
		return "", nil
	case name == "kubectl" && strings.Contains(command, " get namespace "):
		return "6f1d0c1e-namespace-uid", nil
	case name == "kubectl" && strings.Contains(command, " get deployment/"):
		ready := 1
		if f.notReady {
			ready = 0
		}
		// The pod template follows the chart's version, as an image tag
		// does: an update to another version replaces the pods.
		return fmt.Sprintf(`{"kind":"Deployment","metadata":{"name":"notes-web"},"spec":{"replicas":1,"template":{"metadata":{"labels":{"version":%q}}}},"status":{"readyReplicas":%d}}`, f.version, ready), nil
	}
	// Nothing of the stack is on ECS: a first install on the cluster asks
	// every other built platform (installedElsewhere).
	if name == "aws" && strings.HasPrefix(command, "aws s3 cp s3://") && strings.Contains(command, "/"+ecsReleaseKey+" - ") {
		return "", errors.New("fatal error: An error occurred (404) when calling the HeadObject operation: Key does not exist")
	}
	if f.cloud != nil && (name == "aws" || name == "gcloud" || name == "az") {
		return f.cloud(command)
	}
	return "", fmt.Errorf("the fake cluster does not answer %q", command)
}

func (f *fakeCluster) change(input []byte, name string, args []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	command := name + " " + strings.Join(args, " ")
	f.ran = append(f.ran, command)
	switch {
	case name == "kubectl" && strings.Contains(command, " apply ") && strings.HasSuffix(command, " -f -"):
		var list struct {
			Items []struct {
				Kind     string `json:"kind"`
				Metadata struct {
					Name, Namespace string
					Annotations     map[string]string
					Labels          map[string]string
				} `json:"metadata"`
				Data       map[string]string `json:"data"`
				StringData map[string]string `json:"stringData"`
			} `json:"items"`
		}
		if err := json.Unmarshal(input, &list); err != nil {
			return err
		}
		var raw struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(input, &raw)
		if f.rbac != "" {
			var refused []string
			for _, it := range list.Items {
				switch it.Kind {
				case "Namespace":
					refused = append(refused, fmt.Sprintf(`Error from server (Forbidden): error when creating "STDIN": namespaces %q is forbidden: User %q (groups=["dfy:team" "system:authenticated"]) cannot create resource "namespaces" in API group "" at the cluster scope`, it.Metadata.Name, f.rbac))
				case "Role":
					refused = append(refused, fmt.Sprintf(`Error from server (Forbidden): error when creating "STDIN": roles.rbac.authorization.k8s.io %q is forbidden: user %q (groups=["dfy:team" "system:authenticated"]) is attempting to grant RBAC permissions not currently held:
{APIGroups:["*"], Resources:["*"], Verbs:["*"]}`, it.Metadata.Name, f.rbac))
				case "ClusterRole":
					refused = append(refused, fmt.Sprintf(`from server for: "STDIN": clusterroles.rbac.authorization.k8s.io %q is forbidden: User %q cannot get resource "clusterroles" in API group "rbac.authorization.k8s.io" at the cluster scope`, it.Metadata.Name, f.rbac))
				}
			}
			if len(refused) > 0 {
				return &fakeExitError{out: strings.Join(refused, "\n")}
			}
		}
		// As the API server does, refuse a binding whose role differs
		// from the one it has, before anything is written, in a dry run
		// too.
		for i, it := range list.Items {
			have, there := f.objects[it.Kind+" "+it.Metadata.Namespace+"/"+it.Metadata.Name]
			if !there || (it.Kind != "RoleBinding" && it.Kind != "ClusterRoleBinding") {
				continue
			}
			var was, now struct {
				RoleRef json.RawMessage `json:"roleRef"`
			}
			_ = json.Unmarshal([]byte(have), &was)
			_ = json.Unmarshal(raw.Items[i], &now)
			if !sameJSON(was.RoleRef, now.RoleRef) {
				return fmt.Errorf("The %s %q is invalid: roleRef: Invalid value: %s: cannot change roleRef", it.Kind, it.Metadata.Name, now.RoleRef)
			}
		}
		// A server-side dry run is authorized as the apply would be, and
		// writes nothing.
		if strings.Contains(command, " --dry-run=server ") {
			return nil
		}
		for _, it := range list.Items {
			if it.Kind == f.failKind {
				return &fakeExitError{out: fmt.Sprintf(`Error from server: error when creating "STDIN": admission webhook "policy.example.com" denied the request: %s %s is not allowed`, it.Kind, it.Metadata.Name)}
			}
		}
		for i, it := range list.Items {
			id := it.Metadata.Namespace + "/" + it.Metadata.Name
			f.applied = append(f.applied, it.Kind+" "+id)
			f.labels[it.Kind+" "+id] = it.Metadata.Labels
			if it.Kind == "StatefulSet" {
				// The claim of its one pod's disk.
				f.labels["PersistentVolumeClaim "+it.Metadata.Namespace+"/data-"+it.Metadata.Name+"-0"] = map[string]string{}
			}
			if slices.Contains([]string{"ConfigMap", "CronJob", "ServiceAccount", "Deployment", "Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding"}, it.Kind) {
				f.objects[it.Kind+" "+id] = string(raw.Items[i])
			}
			if it.Kind != "Secret" {
				continue
			}
			s := map[string]string{}
			for k, v := range it.Data {
				b, _ := base64.StdEncoding.DecodeString(v)
				s[k] = string(b)
			}
			for k, v := range it.StringData {
				s[k] = v
			}
			// As kubectl apply does: the whole object it was given, values
			// included, kept for the next apply to compare with.
			notes := map[string]string{lastAppliedAnnotation: string(raw.Items[i])}
			for k, v := range it.Metadata.Annotations {
				notes[k] = v
			}
			f.secrets[id], f.notes[id] = s, notes
		}
		return nil
	case name == "kubectl" && strings.Contains(command, " patch secret "):
		// A merge patch: a null takes a key or annotation away.
		id := flag(args, "--namespace") + "/" + args[slices.Index(args, "secret")+1]
		var patch struct {
			Metadata struct {
				Annotations map[string]*string `json:"annotations"`
			} `json:"metadata"`
			Data map[string]*string `json:"data"`
		}
		if err := json.Unmarshal([]byte(flag(args, "-p")), &patch); err != nil {
			return err
		}
		if f.secrets[id] == nil {
			return errors.New(`Error from server (NotFound): secrets "` + id + `" not found`)
		}
		for k, v := range patch.Data {
			if v == nil {
				delete(f.secrets[id], k)
				continue
			}
			b, _ := base64.StdEncoding.DecodeString(*v)
			f.secrets[id][k] = string(b)
		}
		if f.notes[id] == nil {
			f.notes[id] = map[string]string{}
		}
		for k, v := range patch.Metadata.Annotations {
			if v == nil {
				delete(f.notes[id], k)
				continue
			}
			f.notes[id][k] = *v
		}
		return nil
	case name == "kubectl" && strings.Contains(command, " rollout status "):
		return nil
	case name == "kubectl" && strings.Contains(command, " rollout restart "):
		f.restarts++
		return nil
	case name == "helm" && args[0] == "registry":
		// A private registry: the password comes on standard input.
		f.logins = append(f.logins, string(input))
		if string(input) == "wrong" {
			// What Helm 4 prints, with the password in place of the
			// registry's words, so a test sees it if it is ever printed.
			return errors.New(`Error: login attempt to "ghcr.io" failed: response status code 401: unauthorized: ` + string(input))
		}
		return os.WriteFile(flag(args, "--registry-config"), []byte(`{"auths":{"`+args[2]+`":{"auth":"signed-in"}}}`), 0o600)
	case name == "helm" && args[0] == "pull" && flag(args, "--destination") != "":
		if f.private && !fakeSignedIn(args) {
			return errors.New(`Error: failed to perform "FetchReference" on source: GET "https://ghcr.io/v2/acme/charts/notes/manifests/1.4.2": response status code 403: denied: denied`)
		}
		v := flag(args, "--version")
		archive := f.archives[v]
		if archive == nil {
			var err error
			if archive, err = packageChart("../../examples/stacks/notes", v); err != nil {
				return err
			}
		}
		return os.WriteFile(filepath.Join(flag(args, "--destination"), "notes-"+v+".tgz"), archive, 0o644)
	case name == "helm" && args[0] == "uninstall":
		f.release, f.version, f.uninstalls = nil, "", f.uninstalls+1
		return nil
	case name == "gcloud" && f.cloud != nil:
		_, err := f.cloud(command)
		return err
	case name == "helm" && args[0] == "rollback":
		f.rollbacks++
		f.rolledBack, f.attempted = f.description, f.version
		f.version, f.description = f.previous, "Rollback to 1"
		return nil
	case name == "kubectl" && strings.Contains(command, " delete ") && strings.Contains(args[len(args)-1], "/"):
		// Objects named as kind/name.
		namespace := flag(args, "--namespace")
		for _, a := range args {
			kubectlName, objectName, found := strings.Cut(a, "/")
			if !found {
				continue
			}
			for kind, n := range fakeKubectlNames {
				if n == kubectlName {
					key := kind + " " + namespace + "/" + objectName
					delete(f.objects, key)
					delete(f.labels, key)
					if kind == "Secret" {
						delete(f.secrets, namespace+"/"+objectName)
						delete(f.notes, namespace+"/"+objectName)
					}
				}
			}
		}
		return nil
	case name == "kubectl" && strings.Contains(command, " delete "):
		for k := range f.objects {
			if strings.HasSuffix(k, "/"+args[len(args)-2]) {
				delete(f.objects, k)
			}
		}
		return nil
	case name == "helm" && args[0] == "pull":
		if f.private && !fakeSignedIn(args) {
			return errors.New(`Error: failed to perform "FetchReference" on source: GET "https://ghcr.io/v2/acme/charts/notes/manifests/1.4.2": response status code 403: denied: denied`)
		}
		// The chart registry holds the example chart.
		return copyDir("../../examples/stacks/notes", filepath.Join(flag(args, "--untardir"), "notes"))
	case name == "helm" && args[0] == "upgrade":
		f.recordAtUpgrade = f.objects["ConfigMap notes/notes-updates"]
		values := map[string]any{}
		for i, a := range args {
			if a == "--values" {
				b, err := os.ReadFile(args[i+1])
				if err != nil {
					return err
				}
				var more map[string]any
				if err := yaml.Unmarshal(b, &more); err != nil {
					return err
				}
				mergeValues(values, more)
			}
		}
		var meta struct {
			Version string `json:"version"`
		}
		b, err := os.ReadFile(filepath.Join(args[3], "Chart.yaml"))
		if err != nil {
			return err
		}
		_ = yaml.Unmarshal(b, &meta)
		f.release, f.releaseName = values, args[2]
		if f.helmFail != "" {
			// Helm records the attempt and leaves the old pods alone.
			f.failed = meta.Version
			return errors.New(f.helmFail)
		}
		f.description = flag(args, "--description")
		f.previous = f.version
		f.version, f.failed = meta.Version, ""
		f.upgrades++
		return nil
	}
	return fmt.Errorf("the fake cluster does not do %q", command)
}

// fakeKinds are the kinds kubectl get is asked for, by the word it is
// asked with; fakeKubectlNames are how -o name prints each kind.
var (
	fakeKinds = map[string]string{"deployment": "Deployment", "service": "Service", "networkpolicy": "NetworkPolicy",
		"serviceaccount": "ServiceAccount", "secret": "Secret"}
	fakeKubectlNames = map[string]string{"Deployment": "deployment.apps", "Service": "service",
		"NetworkPolicy": "networkpolicy.networking.k8s.io", "ServiceAccount": "serviceaccount", "Secret": "secret",
		"StatefulSet": "statefulset.apps", "PersistentVolumeClaim": "persistentvolumeclaim",
		"RoleBinding": "rolebinding.rbac.authorization.k8s.io", "ClusterRoleBinding": "clusterrolebinding.rbac.authorization.k8s.io"}
)

func copyDir(from, to string) error {
	return filepath.Walk(from, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), b, 0o644)
	})
}

// notesChart copies the example chart so a test can change it.
func notesChart(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "notes")
	if err := copyDir("../../examples/stacks/notes", dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// newerNotes is the example chart at another version, taking updates from
// the version given when one is.
func newerNotes(t *testing.T, version, from string) string {
	t.Helper()
	dir := notesChart(t)
	edit := func(name, old, new string) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), old) {
			t.Fatalf("%s has no %q", name, old)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	edit("Chart.yaml", "version: 1.4.2", "version: "+version)
	if from != "" {
		edit("stack.yaml", `from: ">=1.0.0"`, `from: "`+from+`"`)
	}
	return dir
}

func stackFile(chartDir, rest string) string {
	return "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: " + chartDir + "\n" + rest
}

const evaluation = "    profile: evaluation\n    inputs: {address: notes.acme.com}\n"

func TestApplyDeploysAStackAndApplyingAgainChangesNothing(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), evaluation))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"+ stack/notes",
		"1.4.2 on kubectl context lab, namespace notes",
		"profile evaluation",
		"database: mysql 8.4 in a container in the cluster, for trying the application out: one pod, no backups",
		"Secret notes: 3 keys (2 generated once and kept, 1 from a need's connection)",
		"values.mysql.enabled = false",
		"values.publicUrl = https://notes.acme.com",
		"values.secret.existingSecret = notes",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if len(f.applied) != 0 || f.upgrades != 0 {
		t.Fatalf("diff changed the cluster: %v", f.applied)
	}

	mustCLI(t, "apply", "-f", file)
	want := []string{"Namespace /notes", "Secret notes/notes-database", "NetworkPolicy notes/notes-database", "Service notes/notes-database", "StatefulSet notes/notes-database", "Secret notes/notes"}
	if strings.Join(f.applied, "; ") != strings.Join(want, "; ") {
		t.Errorf("applied %v, want %v", f.applied, want)
	}
	secret := f.secrets["notes/notes"]
	password := f.secrets["notes/notes-database"]["password"]
	if password == "" || secret["DATABASE_URL"] != "mysql://notes:"+password+"@notes-database.notes.svc.cluster.local:3306/notes" {
		t.Errorf("DATABASE_URL does not point at the container")
	}
	if len(secret["SESSION_SECRET"]) < 40 || len(secret["ENCRYPTION_KEY"]) < 40 {
		t.Errorf("the generated keys are missing or short")
	}
	if f.upgrades != 1 || f.version != "1.4.2" {
		t.Fatalf("helm ran %d times, version %q", f.upgrades, f.version)
	}
	if got := f.release["publicUrl"]; got != "https://notes.acme.com" {
		t.Errorf("publicUrl = %v", got)
	}
	// No secret value is in a command line or in the values Helm was given.
	everything, _ := json.Marshal(f.release)
	for _, value := range []string{password, secret["SESSION_SECRET"], secret["ENCRYPTION_KEY"]} {
		if strings.Contains(strings.Join(f.ran, "\n"), value) || strings.Contains(string(everything), value) {
			t.Fatalf("a secret value reached a command line or Helm's values")
		}
	}

	// Again: nothing to do, and nothing done.
	out = mustCLI(t, "diff", "-f", file)
	if strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply still shows the stack:\n%s", out)
	}
	before := secret["ENCRYPTION_KEY"]
	mustCLI(t, "apply", "-f", file)
	if f.upgrades != 1 || f.secrets["notes/notes"]["ENCRYPTION_KEY"] != before {
		t.Errorf("applying again ran helm %d times or made the key again", f.upgrades)
	}
}

func TestAChangedValueAndANewVersionShowInDiff(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	dir := notesChart(t)
	file := setup(t, stackFile(dir, evaluation))
	mustCLI(t, "apply", "-f", file)

	// One chart value, by path.
	if err := os.WriteFile(file, []byte(stackFile(dir, evaluation+"    values: {replicas: 3}\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ stack/notes.values.replicas: (unset) → 3") {
		t.Errorf("diff:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if f.upgrades != 2 || fmt.Sprint(f.release["replicas"]) != "3" || f.restarts != 0 {
		t.Errorf("upgrades %d, replicas %v, restarts %d", f.upgrades, f.release["replicas"], f.restarts)
	}

	// A new chart version: the diff says what the migration means.
	chartYAML := filepath.Join(dir, "Chart.yaml")
	b, _ := os.ReadFile(chartYAML)
	if err := os.WriteFile(chartYAML, []byte(strings.Replace(string(b), "version: 1.4.2", "version: 1.5.0", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	out = mustCLI(t, "diff", "-f", file)
	for _, want := range []string{"version: 1.4.2 → 1.5.0", "migration: runs to completion before the new version starts; it cannot be undone, so going back means restoring a backup"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	mustCLI(t, "apply", "-f", file)
	if f.version != "1.5.0" {
		t.Errorf("version = %s", f.version)
	}

	// Going back: the chart says its migration cannot be undone, so the
	// older version is refused by diff and by apply, and Helm is not run.
	if err := os.WriteFile(chartYAML, b, 0o644); err != nil {
		t.Fatal(err)
	}
	upgrades := f.upgrades
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "version 1.5.0 is installed and the file asks for the older 1.4.2") {
		t.Errorf("diff:\n%s", out)
	}
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil || f.upgrades != upgrades || f.version != "1.5.0" {
		t.Errorf("apply went back: err %v, upgrades %d → %d, version %s", err, upgrades, f.upgrades, f.version)
	}

	// A chart whose migration can be undone may go back.
	stackYAML := filepath.Join(dir, "stack.yaml")
	d, _ := os.ReadFile(stackYAML)
	if !strings.Contains(string(d), "reversible: false") {
		t.Fatal("the test chart no longer says reversible: false")
	}
	if err := os.WriteFile(stackYAML, []byte(strings.Replace(string(d), "reversible: false", "reversible: true", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "apply", "-f", file)
	if f.version != "1.4.2" {
		t.Errorf("version = %s, want the older one back", f.version)
	}
}

// An existing database is given by reference: its connection reaches the
// Secret and nothing else, and nothing is created for it.
func TestAnExistingDatabaseIsReadFromItsReference(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, stackFile(notesChart(t), "    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"))

	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "database: your own mysql 8.4, its connection read from env:NOTES_DATABASE_URL; nothing is created") {
		t.Errorf("diff:\n%s", out)
	}
	applied := mustCLI(t, "apply", "-f", file)
	if got := f.secrets["notes/notes"]["DATABASE_URL"]; got != "mysql://notes:hunter2@db.acme.internal:3306/notes" {
		t.Errorf("DATABASE_URL = %q", got)
	}
	if strings.Join(f.applied, "; ") != "Namespace /notes; Secret notes/notes" {
		t.Errorf("applied %v", f.applied)
	}
	if fmt.Sprint(f.release["replicas"]) != "2" {
		t.Errorf("the production profile's replicas = %v", f.release["replicas"])
	}
	if strings.Contains(out+applied+strings.Join(f.ran, "\n"), "hunter2") {
		t.Error("the password is in the output or a command line")
	}

	// The database moved, and nothing in the file changed: diff names the
	// key, never the value, and apply restarts what the release runs.
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter3@db2.acme.internal:3306/notes")
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "secret keys: DATABASE_URL changed where they come from") || strings.Contains(out, "hunter3") {
		t.Errorf("diff after the database moved:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if f.restarts != 1 || !strings.Contains(f.secrets["notes/notes"]["DATABASE_URL"], "db2.acme.internal") {
		t.Errorf("restarts %d", f.restarts)
	}
	// The chart's pods carry no label of the release: the restart names
	// the workloads Helm lists.
	restart := ""
	for _, line := range f.ran {
		if strings.Contains(line, " rollout restart ") {
			restart = line
		}
	}
	if !strings.HasSuffix(restart, " rollout restart deployment/notes-web") {
		t.Errorf("restarted with %q", restart)
	}
	commands := strings.Join(f.ran, "\n")
	restarted := strings.Index(commands, restart)
	waited := strings.LastIndex(commands, " rollout status deployment/notes-web")
	if restarted < 0 || waited <= restarted {
		t.Error("apply returned before checking the restarted application's rollout")
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after the restart:\n%s", out)
	}
}

// A cluster with no default StorageClass never creates the database's
// disk; apply says so before it starts anything.
// A private registry: Helm signs in for the pull with a registry file of
// its own, the cluster gets an image pull Secret, and the chart is told
// its name. The password is in the Secret and nowhere else.
func TestAPrivateRegistryGetsASignInAndAPullSecret(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.private = true
	t.Setenv("REGISTRY_USER", "acme-bot")
	t.Setenv("REGISTRY_TOKEN", "ghp_notARealToken")
	body := "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: oci://ghcr.io/acme/charts/notes\n    version: 1.4.2\n" + evaluation +
		"    registry: {username: env:REGISTRY_USER, password: env:REGISTRY_TOKEN}\n"
	file := setup(t, body)

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{"image pull Secret notes-pull: made for ghcr.io from registry.username and registry.password", `values.imagePullSecrets = [{"name":"notes-pull"}]`} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if len(f.logins) != 1 || f.logins[0] != "ghp_notARealToken" {
		t.Fatalf("helm registry login was given %d passwords", len(f.logins))
	}
	applied, errOut, err := runCLI(t, "", "apply", "-f", file)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, errOut)
	}
	var config struct {
		Auths map[string]struct{ Username, Password, Auth string }
	}
	if err := json.Unmarshal([]byte(f.secrets["notes/notes-pull"][".dockerconfigjson"]), &config); err != nil {
		t.Fatal(err)
	}
	if got := config.Auths["ghcr.io"]; got.Username != "acme-bot" || got.Password != "ghp_notARealToken" || got.Auth != base64.StdEncoding.EncodeToString([]byte("acme-bot:ghp_notARealToken")) {
		t.Errorf("the pull Secret does not hold the sign-in for ghcr.io")
	}
	if got, _ := json.Marshal(f.release["imagePullSecrets"]); string(got) != `[{"name":"notes-pull"}]` {
		t.Errorf("imagePullSecrets = %s", got)
	}
	everything, _ := json.Marshal(f.release)
	for _, text := range append([]string{out, applied, errOut, string(everything)}, f.ran...) {
		if strings.Contains(text, "ghp_notARealToken") {
			t.Fatalf("the registry password leaked: %s", text)
		}
	}
	for _, line := range f.ran {
		if strings.HasPrefix(line, "helm registry login") && (!strings.Contains(line, "--password-stdin") || !strings.Contains(line, "--registry-config")) {
			t.Errorf("signed in with %q", line)
		}
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply:\n%s", out)
	}

	// A new token: the Secret is written again and diff says only that.
	t.Setenv("REGISTRY_TOKEN", "ghp_theNextToken")
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "image pull Secret notes-pull: the sign-in to ghcr.io changed") || strings.Contains(out, "ghp_") {
		t.Errorf("diff after a new token:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if !strings.Contains(f.secrets["notes/notes-pull"][".dockerconfigjson"], "ghp_theNextToken") {
		t.Error("the new token did not reach the pull Secret")
	}

	// A sign-in the registry refuses: Helm's own words, which may repeat
	// what it was given, are not shown. What is is which sign-in, and the
	// commands that give a token that may read the chart.
	t.Setenv("REGISTRY_TOKEN", "wrong")
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, body))
	for _, want := range []string{
		"ghcr.io did not accept the sign-in in registry.username (env:REGISTRY_USER) and registry.password (env:REGISTRY_TOKEN) (401) for the chart oci://ghcr.io/acme/charts/notes 1.4.2",
		"gh auth refresh -h github.com -s read:packages",
		`export REGISTRY_TOKEN="$(gh auth token)"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff with a refused sign-in lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "unauthorized: wrong") {
		t.Errorf("diff with a refused sign-in repeats what helm was given:\n%s", out)
	}
}

// The application is reached the same way on every cluster: the cluster's
// ingress class, a certificate from its issuer. A cluster without the
// class is refused before anything is installed, and a stack on a cluster
// with its own names them.
func TestTheIngressIsTheClustersOwn(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	chartDir := notesChart(t)
	file := setup(t, stackFile(chartDir, evaluation))
	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"values.ingress.className = differently",
		"values.ingress.annotations.cert-manager.io/cluster-issuer = differently",
		`values.ingress.tls = [{"hosts":["notes.acme.com"],"secretName":"notes-tls"}]`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	var said strings.Builder
	stackProgress = &said
	mustCLI(t, "apply", "-f", file)
	if !strings.Contains(said.String(), "Reached at 203.0.113.7: point the DNS of notes.acme.com there") {
		t.Errorf("apply does not say where DNS points:\n%s", said.String())
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply:\n%s", out)
	}

	// A local cluster, whose controller listens on node ports: there is no
	// address to wait for, and apply does not wait.
	f.nodePorts = true
	said.Reset()
	if err := os.WriteFile(file, append(mustRead(t, file), []byte("    values: {replicas: 2}\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "apply", "-f", file)
	if !strings.Contains(said.String(), "listens on its nodes' ports 30080 and 30443") || strings.Contains(said.String(), "Reached at") {
		t.Errorf("apply on a node-port cluster:\n%s", said.String())
	}
	f.nodePorts = false

	// A cluster with its own controller and no cert-manager.
	f.ingressClasses = []string{"nginx"}
	out, _, _ = runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "the cluster has no IngressClass differently") || !strings.Contains(out, "ingress: {class: NAME, issuer: NAME}") {
		t.Errorf("diff on a cluster without the class:\n%s", out)
	}
	own := setup(t, stackFile(chartDir, evaluation+"    ingress: {class: nginx, issuer: \"\"}\n"))
	out = mustCLI(t, "diff", "-f", own)
	if !strings.Contains(out, "values.ingress.className: differently → nginx") || !strings.Contains(out, "values.ingress.tls: ") || !strings.Contains(out, "→ (unset)") {
		t.Errorf("diff with the cluster's own class and no issuer:\n%s", out)
	}
	if strings.Contains(out, "(unset) → ") {
		t.Errorf("no issuer still sets an annotation or tls:\n%s", out)
	}
	// The chart's own ingress values are Differently's to set.
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, stackFile(chartDir, evaluation+"    values: {ingress.className: traefik}\n")))
	if !strings.Contains(out, "values.ingress.className: Differently sets this (the cluster's ingress class; change ingress.class in the stack instead)") {
		t.Errorf("diff with the class as a chart value:\n%s", out)
	}
}

func TestAContainerDatabaseWantsADefaultStorageClass(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.noStorageClass = true
	_, _, err := runCLI(t, "", "apply", "-f", setup(t, stackFile(notesChart(t), evaluation)))
	if err == nil || !strings.Contains(err.Error(), "the cluster has no default StorageClass") {
		t.Fatalf("apply: %v", err)
	}
	if slices.Contains(f.applied, "StatefulSet notes/notes-database") || f.upgrades != 0 {
		t.Errorf("the database or the chart was started anyway: %v", f.applied)
	}
}

func TestVersionsAreReadFromHelmsNames(t *testing.T) {
	for _, c := range []struct{ field, chart, want string }{
		{"notes-1.4.2", "notes", "1.4.2"},
		{"openwork-ee-0.18.46", "openwork-ee", "0.18.46"},
		{"k8s-2048-1.0.0", "k8s-2048", "1.0.0"},
		{"other-2.0.0-rc1", "notes", "2.0.0-rc1"},
	} {
		if got := chartVersionOf(c.field, c.chart); got != c.want {
			t.Errorf("chartVersionOf(%q, %q) = %q, want %q", c.field, c.chart, got, c.want)
		}
	}
	for _, c := range []struct {
		version, than string
		older         bool
	}{
		{"1.4.2", "1.5.0", true}, {"1.5.0", "1.5.0", false}, {"1.5.0-rc1", "1.5.0", true}, {"1.5.0", "1.5.0-rc1", false}, {"v2.0.0", "1.9.9", false},
		{"1.5.0-rc.2", "1.5.0-rc.10", true}, {"1.5.0-rc.10", "1.5.0-rc.2", false},
		{"1.5.0-alpha", "1.5.0-beta", true}, {"1.5.0+first", "1.5.0+second", false},
	} {
		if got := chart.VersionBefore(c.version, c.than); got != c.older {
			t.Errorf("VersionBefore(%q, %q) = %v", c.version, c.than, got)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAStackThatCannotBeDeployedBlocksApply(t *testing.T) {
	needHelm(t)
	realServer(t)
	for _, tc := range []struct {
		name, rest string
		contexts   []string
		spoil      func(dir string)
		says       []string
	}{
		{"a managed database on a bare context", "    profile: small\n    inputs: {address: notes.acme.com}\n", []string{"lab"}, nil,
			[]string{"! stack/notes", "needs.database: a managed mysql is created in a target's cloud account, and this stack names only a kubectl context"}},
		{"an input left out", "    profile: evaluation\n", []string{"lab"}, nil,
			[]string{"inputs.address: not given, and the chart needs it: The address people will open the notes at"}},
		{"a registry sign-in written out", evaluation + "    registry: {host: ghcr.io, username: acme-bot, password: env:TOKEN}\n", []string{"lab"}, nil,
			[]string{"registry.username: give a credential reference (env:NAME or file:/path), never the value"}},
		{"a registry with no host", evaluation + "    registry: {username: env:HOME, password: env:HOME}\n", []string{"lab"}, nil,
			[]string{"registry.host: name the registry, such as ghcr.io"}},
		{"a stored secret", "    profile: small\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: secret:notes-db}\n", []string{"lab"}, nil,
			[]string{"needs.database.existing: a stored secret can be written to the server and never read back"}},
		{"no cluster", evaluation, []string{"elsewhere"}, nil,
			[]string{"kubectl has no context lab"}},
		{"a chart with no description", evaluation, []string{"lab"}, func(dir string) { os.Remove(filepath.Join(dir, "stack.yaml")) },
			[]string{"does not meet the chart contract", "6. The description file says the rest: there is no stack.yaml beside Chart.yaml"}},
		{"a chart with no readiness probe", evaluation, []string{"lab"}, func(dir string) {
			path := filepath.Join(dir, "templates", "web.yaml")
			b, _ := os.ReadFile(path)
			i, j := strings.Index(string(b), "          readinessProbe:"), strings.Index(string(b), "          livenessProbe:")
			_ = os.WriteFile(path, []byte(string(b)[:i]+string(b)[j:]), 0o644)
		}, []string{"4. Every service has a health check: Deployment check-web, container web, has no readinessProbe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCluster(t, tc.contexts...)
			dir := notesChart(t)
			if tc.spoil != nil {
				tc.spoil(dir)
			}
			file := setup(t, stackFile(dir, tc.rest))
			out := mustCLI(t, "diff", "-f", file)
			for _, want := range tc.says {
				if !strings.Contains(out, want) {
					t.Errorf("diff lacks %q:\n%s", want, out)
				}
			}
			_, _, err := runCLI(t, "", "apply", "-f", file)
			if err == nil || !strings.Contains(err.Error(), "cannot be applied; nothing was changed") {
				t.Errorf("apply: %v", err)
			}
			if len(f.applied) != 0 || f.upgrades != 0 {
				t.Errorf("apply changed the cluster: %v", f.applied)
			}
		})
	}
}

func TestAnOCIChartIsPulledIntoTheCache(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	first := "oci://registry.example.com/team-a/notes"
	second := "oci://registry.example.com/team-b/notes"
	manifest := "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: " + first + "\n    version: 1.4.2\n" + evaluation
	file := setup(t, manifest)
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatal(out)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(manifest, first, second, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, first+" → "+second) {
		t.Fatal(out)
	}
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatal(out)
	}
	var pulls []string
	for _, command := range f.ran {
		if fields := strings.Fields(command); len(fields) > 2 && fields[0] == "helm" && fields[1] == "pull" {
			pulls = append(pulls, fields[2])
		}
	}
	if !slices.Equal(pulls, []string{first, second}) || f.upgrades != 2 {
		t.Fatalf("pulls %v, upgrades %d", pulls, f.upgrades)
	}
}

func TestChartCachePublishesOnlyCompletedPulls(t *testing.T) {
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	newFakeCluster(t, "lab")
	file := setup(t, "")
	stack := chart.Stack{Release: "oci://registry.example.com/team/notes", Version: "1.4.2"}
	pull := func() (string, error) {
		return stackChart(t.Context(), file, filepath.Dir(file), "notes", stack)
	}

	// Helm writes Chart.yaml before a failed pull is interrupted.
	runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		dir := filepath.Join(flag(args, "--untardir"), "notes")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("partial"), 0o600); err != nil {
			return nil, err
		}
		return nil, errors.New("pull interrupted")
	}
	if _, err := pull(); err == nil {
		t.Fatal("incomplete pull succeeded")
	}

	// Both callers start before either publishes its complete extraction.
	started, finish := make(chan struct{}, 2), make(chan struct{})
	runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		started <- struct{}{}
		<-finish
		return nil, copyDir("../../examples/stacks/notes", filepath.Join(flag(args, "--untardir"), "notes"))
	}
	type result struct {
		dir string
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			dir, err := pull()
			results <- result{dir, err}
		}()
	}
	for range 2 {
		select {
		case <-started:
		case r := <-results:
			close(finish)
			<-results
			t.Fatalf("pull returned before it fetched the chart: %+v", r)
		}
	}
	close(finish)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.dir != b.dir {
		t.Fatalf("parallel pulls: %+v, %+v", a, b)
	}
	if _, err := os.Stat(filepath.Join(a.dir, "templates", "web.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestApplyRefusesAnIrreversiblePrereleaseDowngrade(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	later := setup(t, stackFile(newerNotes(t, "1.5.0-rc.2", ""), evaluation))
	mustCLI(t, "apply", "-f", later)
	earlier := setup(t, stackFile(newerNotes(t, "1.5.0-rc.1", ""), evaluation))
	if diff := mustCLI(t, "diff", "-f", earlier); !strings.Contains(diff, "its migration cannot be undone") {
		t.Fatal(diff)
	}
	if _, _, err := runCLI(t, "", "apply", "-f", earlier); err == nil || f.upgrades != 1 || f.version != "1.5.0-rc.2" {
		t.Fatalf("downgrade returned %v, upgrades %d, installed version %s", err, f.upgrades, f.version)
	}
}

func TestAFailedUpgradeSaysWhereToLook(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.helmFail = "exit status 1"
	file := setup(t, stackFile(notesChart(t), evaluation))
	_, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(err.Error(), "Nothing is rolled back: helm status notes --kube-context lab -n notes") {
		t.Fatalf("err = %v", err)
	}

	// Helm now lists the attempt. Nothing runs, and applying tries again.
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "+ stack/notes") || !strings.Contains(out, "the last install, of 1.4.2, failed: applying tries again") {
		t.Errorf("diff after a failed install:\n%s", out)
	}
	f.helmFail = ""
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after the second try:\n%s", out)
	}
}

// After an update fails in its migration, Helm lists the new version as the
// release although the old one still runs. The file is not matched, the
// version to compare is the one running, and applying tries again.
func TestAFailedUpdateIsNotTakenForTheNewVersion(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), evaluation))
	mustCLI(t, "apply", "-f", file)

	newer := newerNotes(t, "1.5.0", "")
	file = setup(t, stackFile(newer, evaluation))
	f.helmFail = "pre-upgrade hooks failed"
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil {
		t.Fatal("the update did not fail")
	}
	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{"~ stack/notes", "last update: to 1.5.0, failed; 1.4.2 is still running", "version: 1.4.2 → 1.5.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}

	// A chart that takes updates from 1.5.0 on is still refused: 1.4.2 runs.
	later := newerNotes(t, "2.0.0", ">=1.5.0")
	out = mustCLI(t, "diff", "-f", setup(t, stackFile(later, evaluation)))
	if !strings.Contains(out, "version 1.4.2 is installed and this chart takes updates from 1.5.0 on") {
		t.Errorf("the failed version counted as installed:\n%s", out)
	}

	f.helmFail = ""
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after the second try:\n%s", out)
	}
}

// A release Helm holds in a pending state is left alone.
func TestAReleaseStillBeingChangedBlocks(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), evaluation))
	mustCLI(t, "apply", "-f", file)
	f.pending = true
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "Helm says the release is pending-upgrade") {
		t.Errorf("diff:\n%s", out)
	}
}

// The OpenWork example is one whole setup file. It must read, and its stack
// must ask only for what apply can do today.
func TestTheOpenWorkSetupFileAsksOnlyForWhatIsBuilt(t *testing.T) {
	m, err := manifest.Load("../../examples/stacks/openwork/differently.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Pools) != 3 || len(m.Templates) != 1 || len(m.Organizations) != 1 {
		t.Errorf("pools, templates, organizations = %d, %d, %d", len(m.Pools), len(m.Templates), len(m.Organizations))
	}
	s, ok := m.Stacks["openwork"]
	if !ok {
		t.Fatal("no stacks.openwork")
	}
	b, err := os.ReadFile(filepath.Join("../../examples/stacks/openwork", s.Description))
	if err != nil {
		t.Fatal(err)
	}
	d, err := chart.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	dep := d.Plan("openwork", s, platform.Cluster)
	if len(dep.Problems) != 0 {
		t.Fatalf("problems: %v", dep.Problems)
	}
	request := needs.Request{Installation: m.Installation, Stack: "openwork", StackVersion: s.Version, Profile: dep.Profile,
		Target: needs.Target{Name: s.Target, Cloud: m.Targets[s.Target].Cloud, Account: m.Targets[s.Target].Account, Location: m.Targets[s.Target].Location},
		Needs:  map[string]needs.Need{}}
	for _, n := range dep.Needs {
		switch {
		case n.Type == "sandboxes":
			// The runner's project is one the same file governs.
			if _, ok := m.Organizations[n.Settings.Organization].Projects[n.Settings.Project]; !ok || n.How != chart.Provided {
				t.Errorf("need %s = %+v, want the project the file's organizations name", n.Name, n)
			}
			if _, ok := m.Templates[n.Settings.Template]; !ok {
				t.Errorf("need %s names template %q, which the file does not have", n.Name, n.Settings.Template)
			}
		case n.How == chart.Existing && !strings.HasPrefix(n.Existing, "env:") && !strings.HasPrefix(n.Existing, "file:"):
			t.Errorf("need %s names %s, which apply cannot read", n.Name, n.Existing)
		case n.How == chart.Managed:
			request.Needs[n.Name] = needs.Need{Type: n.Type, Version: n.Version, Provider: needs.ProviderManaged, Overrides: overrides(n.Settings)}
		}
	}
	// The database is the cloud's own, and there is a recipe for it there.
	res, err := (&needs.Engine{}).Resolve(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Needs) != 1 || !strings.Contains(res.Needs[0].Summary, "Cloud SQL for MySQL 8.4") {
		t.Errorf("needs resolve to %+v", res.Needs)
	}
}

// A chart that carries no description is deployed with one the setup file
// names, wherever that file is; a name that leads nowhere is said.
func TestADescriptionBesideTheSetupFileStandsInForTheCharts(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "lab")
	bare := notesChart(t)
	b, err := os.ReadFile(filepath.Join(bare, "stack.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(bare, "stack.yaml")); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "notes.stack.yaml")
	if err := os.WriteFile(elsewhere, b, 0o644); err != nil {
		t.Fatal(err)
	}

	out := mustCLI(t, "diff", "-f", setup(t, stackFile(bare, evaluation)))
	if !strings.Contains(out, "there is no stack.yaml beside Chart.yaml") {
		t.Errorf("a chart with no description:\n%s", out)
	}
	out = mustCLI(t, "diff", "-f", setup(t, stackFile(bare, evaluation+"    description: "+elsewhere+"\n")))
	if !strings.Contains(out, "+ stack/notes") {
		t.Errorf("with a description named by its full path:\n%s", out)
	}
	file := setup(t, stackFile(bare, evaluation+"    description: notes.stack.yaml\n"))
	if err := os.WriteFile(filepath.Join(filepath.Dir(file), "notes.stack.yaml"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "+ stack/notes") {
		t.Errorf("with a description beside the setup file:\n%s", out)
	}
	out = mustCLI(t, "diff", "-f", setup(t, stackFile(bare, evaluation+"    description: missing.yaml\n")))
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "missing.yaml is not there") {
		t.Errorf("a description that is not there:\n%s", out)
	}
}

// A container the entry asks for after the stack is installed: diff says it
// is not running yet, and apply starts it with a password of its own,
// writes its connection and restarts the services.
func TestAContainerAskedForLaterIsStarted(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	dir := notesChart(t)
	edit := func(name, old, new string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !strings.Contains(string(b), old) {
			t.Fatalf("%s has no %q (%v)", name, old, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The chart can use a cache and runs without one.
	edit("stack.yaml", "    DATABASE_URL: {need: database}\n", "    DATABASE_URL: {need: database}\n    CACHE_URL: {need: cache}\n")
	edit("stack.yaml", "    bundled: {value: mysql.enabled}\n", "    bundled: {value: mysql.enabled}\n  cache: {type: redis, optional: true}\n")
	edit("templates/_helpers.tpl", `"SESSION_SECRET" "ENCRYPTION_KEY"`, `"SESSION_SECRET" "ENCRYPTION_KEY" "CACHE_URL"`)
	file := setup(t, stackFile(dir, evaluation))
	mustCLI(t, "apply", "-f", file)
	if got, ok := f.secrets["notes/notes"]["CACHE_URL"]; !ok || got != "" {
		t.Fatalf("CACHE_URL = %q, want it there and empty", got)
	}

	if err := os.WriteFile(file, []byte(stackFile(dir, evaluation+"    needs: {cache: {provider: container}}\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, "cache: redis in a container in the cluster, not started yet") {
		t.Errorf("diff:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	password := f.secrets["notes/notes-cache"]["password"]
	if password == "" || f.secrets["notes/notes"]["CACHE_URL"] != "redis://:"+password+"@notes-cache.notes.svc.cluster.local:6379" || f.restarts != 1 {
		t.Errorf("the cache's connection was not written, or the services not restarted (restarts %d)", f.restarts)
	}
	if strings.Contains(strings.Join(f.ran, "\n"), password) {
		t.Error("the cache's password reached a command line")
	}
	if out = mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply:\n%s", out)
	}
}

// What a description says about replacing a generated key is acted on. A
// key that is safe to replace is made again when it is taken out of the
// Secret, and the services restart. A key that must never be replaced is
// not made a second time: the stack is refused until someone puts it back.
// A key a new chart version adds is made, never-replace or not.
func TestAGeneratedKeyIsReplacedOnlyWhenTheChartSaysItMayBe(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	dir := notesChart(t)
	file := setup(t, stackFile(dir, evaluation))
	mustCLI(t, "apply", "-f", file)
	if got := f.notes["notes/notes"]["differently.dev/generated-keys"]; got != "ENCRYPTION_KEY,SESSION_SECRET" {
		t.Fatalf("the record of generated keys = %q", got)
	}
	session, encryption := f.secrets["notes/notes"]["SESSION_SECRET"], f.secrets["notes/notes"]["ENCRYPTION_KEY"]

	// rotate: restart. Taken out by hand, it is made again.
	delete(f.secrets["notes/notes"], "SESSION_SECRET")
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "secret keys: (missing) → SESSION_SECRET; the services restart to read them") {
		t.Errorf("diff:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if got := f.secrets["notes/notes"]["SESSION_SECRET"]; got == "" || got == session || f.restarts != 1 {
		t.Errorf("the session key was not replaced (restarts %d)", f.restarts)
	}
	if f.secrets["notes/notes"]["ENCRYPTION_KEY"] != encryption {
		t.Error("the encryption key changed with it")
	}

	// rotate: never. Gone, it is not made again, by diff or by apply.
	delete(f.secrets["notes/notes"], "ENCRYPTION_KEY")
	upgrades := f.upgrades
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "the Secret notes no longer holds ENCRYPTION_KEY") || !strings.Contains(out, "rotate: never") {
		t.Errorf("diff:\n%s", out)
	}
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil {
		t.Error("apply went ahead")
	}
	if _, made := f.secrets["notes/notes"]["ENCRYPTION_KEY"]; made || f.upgrades != upgrades {
		t.Error("a second encryption key was made, or Helm ran")
	}

	// The whole Secret gone is the same loss.
	kept := f.secrets["notes/notes"]
	delete(f.secrets, "notes/notes")
	if out = mustCLI(t, "diff", "-f", file); !strings.Contains(out, "the Secret notes is gone, and with it ENCRYPTION_KEY") {
		t.Errorf("diff:\n%s", out)
	}

	// Put back by a person, the stack applies again.
	kept["ENCRYPTION_KEY"] = encryption
	f.secrets["notes/notes"] = kept
	if out = mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff with the key back:\n%s", out)
	}

	// A chart version that adds a key that must never be replaced: it was
	// never made here, so it is made now.
	stackYAML := filepath.Join(dir, "stack.yaml")
	b, _ := os.ReadFile(stackYAML)
	const line = "    ENCRYPTION_KEY: {generate: 32-bytes, rotate: never}\n"
	if !strings.Contains(string(b), line) {
		t.Fatal("the test chart's description changed")
	}
	if err := os.WriteFile(stackYAML, []byte(strings.Replace(string(b), line, line+"    SEARCH_KEY: {generate: 32-bytes, rotate: never}\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	// The chart's pods read the new key, as the contract asks.
	helpers := filepath.Join(dir, "templates", "_helpers.tpl")
	h, _ := os.ReadFile(helpers)
	if !strings.Contains(string(h), `"SESSION_SECRET" "ENCRYPTION_KEY"`) {
		t.Fatal("the test chart's helpers changed")
	}
	if err := os.WriteFile(helpers, []byte(strings.Replace(string(h), `"SESSION_SECRET" "ENCRYPTION_KEY"`, `"SESSION_SECRET" "ENCRYPTION_KEY" "SEARCH_KEY"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "apply", "-f", file)
	if f.secrets["notes/notes"]["SEARCH_KEY"] == "" || f.secrets["notes/notes"]["ENCRYPTION_KEY"] != encryption {
		t.Error("the key the new version adds was not made, or the old one changed")
	}
	if got := f.notes["notes/notes"]["differently.dev/generated-keys"]; got != "ENCRYPTION_KEY,SEARCH_KEY,SESSION_SECRET" {
		t.Errorf("the record of generated keys = %q", got)
	}
}

// The names `differently cloud ingress` gives a cluster are the names a
// stack's Ingress asks for. The chart package cannot import this one, so
// its defaults are a copy; this is what keeps the copy equal.
func TestAStackAsksForTheNamesTheClusterWasGiven(t *testing.T) {
	if chart.DefaultIngressClass != clusterIngressClass {
		t.Errorf("a stack's Ingress names class %q and the cluster is given %q", chart.DefaultIngressClass, clusterIngressClass)
	}
	if chart.DefaultIssuer != clusterIssuer {
		t.Errorf("a stack's Ingress asks issuer %q and the cluster is given %q", chart.DefaultIssuer, clusterIssuer)
	}
}
