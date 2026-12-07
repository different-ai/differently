package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/updates"
	"github.com/different-ai/differently/internal/version"
)

// The updater in the cluster: with updates.auto on and runner cluster,
// apply installs beside the stack a CronJob that runs differently update
// --due in the window, with a role limited to the stack's namespace and a
// setup file holding that one stack.

// updaterImageRepo is the published image of the updater: the CLI, Helm and
// kubectl.
const updaterImageRepo = "ghcr.io/different-ai/differently-updater"

// Where the updater's pod finds its setup file and credentials.
const (
	updaterSetupDir       = "/etc/differently"
	updaterCredentialsDir = "/var/run/differently/credentials"
	// inClusterContext is the kubectl context the updater writes for its
	// own service account.
	inClusterContext = "in-cluster"
	// updaterSpecAnnotation holds the hash of what apply last installed.
	updaterSpecAnnotation = "differently.dev/updater-spec"
)

func updaterName(stack string) string { return stack + "-updater" }

func updaterClusterName(namespace, stack string) string {
	return "differently-updater-" + namespace + "-" + stack
}

// updaterChange is what apply does to a stack's updater.
type updaterChange struct {
	details []string
	apply   func(context.Context) error
}

// readStackUpdater compares the updater a stack's entry asks for with the
// one in its cluster. nil means nothing differs.
func readStackUpdater(ctx context.Context, m *manifest.Manifest, file string, w *stackWork) (*updaterChange, error) {
	entry := m.Stacks[w.name]
	ns := w.dep.Namespace
	there, err := readUpdaterSpec(ctx, w.kube, ns, w.name)
	if err != nil {
		return nil, err
	}
	u := entry.Updates
	if !u.InCluster() {
		if there == "" {
			return nil, nil
		}
		why := "updates.auto is off"
		if u != nil && u.Auto {
			why = "updates.runner is external"
		}
		return &updaterChange{
			details: []string{fmt.Sprintf("updater: removed from the cluster, because %s; its record %s is kept", why, updateStoreName(w.name))},
			apply:   func(ctx context.Context) error { return removeUpdater(ctx, w.kube, ns, w.name) },
		}, nil
	}
	if why := inClusterRefusal(w.dep); why != "" {
		return nil, fmt.Errorf("updates: the updater in the cluster cannot update this stack: %s. Set updates.runner: external, and run differently update --due on a machine that can reach it", why)
	}
	feed := u.Feed
	keys := u.Keys
	if w.desc != nil {
		if feed == "" {
			feed = w.desc.Update.Feed
		}
		if len(keys) == 0 {
			keys = w.desc.Update.Keys
		}
	}
	if feed == "" || len(keys) == 0 {
		return nil, fmt.Errorf("updates.auto: the chart %s publishes no signed update feed (update.feed and update.keys in its %s), and an update without a person needs one. Ask its author for one, or give updates.feed and updates.keys of a feed you trust", w.chartName, chart.DescriptionFile)
	}
	if (u.Cluster == nil || u.Cluster.Image == "") && os.Getenv("DIFFERENTLY_UPDATER_IMAGE") == "" && developmentBuild() {
		return nil, fmt.Errorf("updates.cluster.image: this CLI is a development build (%s), which has no published updater image; give an image built from build/updater.Dockerfile, or set DIFFERENTLY_UPDATER_IMAGE", version.Version)
	}
	image, imageNote, err := pinnedUpdaterImage(ctx, u)
	if err != nil {
		return nil, err
	}
	objects, secretData, err := updaterObjects(m, file, w, image)
	if err != nil {
		return nil, err
	}
	spec := specHash(objects)
	setAnnotation(objects[len(objects)-1], updaterSpecAnnotation, spec)
	haveSecret, err := readSecret(ctx, w.kube, ns, updaterName(w.name))
	if err != nil {
		return nil, err
	}
	credentialsChanged := !sameSecret(haveSecret, secretData)
	if there == spec && !credentialsChanged {
		return nil, nil
	}
	win, _ := updates.ParseWindow(u.Window)
	var details []string
	switch {
	case there == "":
		details = append(details, fmt.Sprintf("updater: a CronJob %s runs differently update in the window (%s) with the image %s, and a role that reaches only the namespace %s",
			updaterName(w.name), win, image, ns))
	case there != spec:
		details = append(details, fmt.Sprintf("updater: its settings changed (window %s, image %s); apply replaces them", win, image))
	}
	if imageNote != "" && there != spec {
		details = append(details, imageNote)
	}
	if credentialsChanged && there != "" {
		details = append(details, fmt.Sprintf("updater: the credentials its setup file references changed; apply writes the Secret %s", updaterName(w.name)))
	}
	secret := secretObject(ns, updaterName(w.name), w.name, secretData)
	return &updaterChange{details: details, apply: func(ctx context.Context) error {
		// The Secret reaches kubectl on its standard input, as every Secret
		// apply writes does.
		all := append([]map[string]any{secret}, objects...)
		return kubectlApply(ctx, "install the updater of "+w.name, w.kube, all...)
	}}, nil
}

// updaterImage is the image the updater runs: the entry's, the
// environment's, or the published one at this CLI's version.
func updaterImage(u *chart.StackUpdates) string {
	if u != nil && u.Cluster != nil && u.Cluster.Image != "" {
		return u.Cluster.Image
	}
	if img := os.Getenv("DIFFERENTLY_UPDATER_IMAGE"); img != "" {
		return img
	}
	// Releases are tagged v0.1.0 and their images 0.1.0.
	return updaterImageRepo + ":" + strings.TrimPrefix(version.Version, "v")
}

// imageDigest asks an image's registry for the digest of its tag; tests
// replace it.
var imageDigest = func(ctx context.Context, image string) (string, error) {
	return updates.ImageDigest(ctx, nil, image)
}

// pinnedUpdaterImage is the image the CronJob runs, fixed by digest. The
// published image's tag is read from its registry at apply, so the pods
// run what apply saw, and a tag moved later shows in diff as a change. An
// image the entry names is used as written: the CLI may not reach a
// private mirror, so a tag there is pinned by whoever writes it, and the
// note says so.
func pinnedUpdaterImage(ctx context.Context, u *chart.StackUpdates) (image, note string, err error) {
	image = updaterImage(u)
	if strings.Contains(image, "@sha256:") {
		return image, "", nil
	}
	if (u != nil && u.Cluster != nil && u.Cluster.Image != "") || os.Getenv("DIFFERENTLY_UPDATER_IMAGE") != "" {
		return image, fmt.Sprintf("updater: the image %s is fixed by tag only, and a registry lets a tag be moved to other code; write it as repository@sha256:… to pin it", image), nil
	}
	d, err := imageDigest(ctx, image)
	if err != nil {
		return "", "", fmt.Errorf("updates: could not read the digest of the updater image %s, which pins what the CronJob runs: %v. Set updates.cluster.image to that image by digest (repository@sha256:…), or to a copy in a registry you run", image, err)
	}
	return image + "@" + d, "", nil
}

// developmentBuild says whether this CLI has no published updater image.
func developmentBuild() bool {
	return strings.Contains(version.Version, "dev")
}

func readUpdaterSpec(ctx context.Context, kube, namespace, stack string) (string, error) {
	out, err := toolRun(ctx, "kubectl", "--context", kube, "--namespace", namespace, "get", "cronjob", updaterName(stack), "--ignore-not-found", "-o", "json")
	if err != nil {
		return "", fmt.Errorf("kubectl could not read the CronJob %s: %w", updaterName(stack), err)
	}
	if strings.TrimSpace(out) == "" {
		return "", nil
	}
	var cj struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &cj); err != nil {
		return "", fmt.Errorf("the CronJob %s: %w", updaterName(stack), err)
	}
	spec := cj.Metadata.Annotations[updaterSpecAnnotation]
	if spec == "" {
		// A CronJob of that name that apply did not install: say so rather
		// than replace it.
		return "", fmt.Errorf("the namespace %s has a CronJob %s that differently apply did not install; rename it or remove it before turning on the updater", namespace, updaterName(stack))
	}
	return spec, nil
}

func removeUpdater(ctx context.Context, kube, namespace, stack string) error {
	name := updaterName(stack)
	if _, err := installExec(ctx, "remove the updater of "+stack, nil, "kubectl", "--context", kube, "--namespace", namespace,
		"delete", "cronjob,configmap,secret,rolebinding,role,serviceaccount", name, "--ignore-not-found"); err != nil {
		return err
	}
	_, err := installExec(ctx, "remove the updater's cluster role of "+stack, nil, "kubectl", "--context", kube,
		"delete", "clusterrolebinding,clusterrole", updaterClusterName(namespace, stack), "--ignore-not-found")
	return err
}

func specHash(objects []map[string]any) string {
	b, _ := json.Marshal(objects)
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum[:12])
}

func setAnnotation(object map[string]any, key, value string) {
	meta := object["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	if ann == nil {
		ann = map[string]any{}
	}
	ann[key] = value
	meta["annotations"] = ann
}

func sameSecret(have map[string][]byte, want map[string][]byte) bool {
	if len(have) != len(want) {
		return false
	}
	for k, v := range want {
		if !bytes.Equal(have[k], v) {
			return false
		}
	}
	return true
}

// updaterSetup is the setup file the updater reads in the cluster: this one
// stack, on the cluster it runs in, its credential references pointing at
// the updater's Secret, and the files it names beside it. It returns the
// ConfigMap's data and the Secret's.
func updaterSetup(m *manifest.Manifest, file, name string) (map[string]string, map[string][]byte, error) {
	entry := m.Stacks[name]
	root := filepath.Dir(manifest.RootFile(file))
	entry.Target, entry.Context = "", inClusterContext
	if entry.Updates != nil {
		u := *entry.Updates
		u.Cluster = nil
		entry.Updates = &u
	}
	// The entry is a copy, and its slices are not: they are the file's.
	entry.Files = append([]string(nil), entry.Files...)
	files := map[string]string{}
	secret := map[string][]byte{}
	n := 0
	credential := func(field, ref string) (string, error) {
		if ref == "" {
			return "", nil
		}
		if !chart.IsReference(ref) || strings.HasPrefix(ref, "secret:") {
			return "", fmt.Errorf("%s: the updater in the cluster is given credential references as env:NAME or file:/path", field)
		}
		v, err := readCredential(ref)
		if err != nil {
			return "", fmt.Errorf("%s: %w", field, err)
		}
		key := fmt.Sprintf("credential-%d", n)
		n++
		secret[key] = []byte(v)
		return "file:" + updaterCredentialsDir + "/" + key, nil
	}
	var err error
	if entry.Registry != nil {
		r := *entry.Registry
		if r.Username, err = credential("registry.username", r.Username); err != nil {
			return nil, nil, err
		}
		if r.Password, err = credential("registry.password", r.Password); err != nil {
			return nil, nil, err
		}
		entry.Registry = &r
	}
	if len(entry.Secrets) > 0 {
		out := map[string]string{}
		for _, k := range sortedKeysOf(entry.Secrets) {
			if out[k], err = credential("secrets."+k, entry.Secrets[k]); err != nil {
				return nil, nil, err
			}
		}
		entry.Secrets = out
	}
	if len(entry.Needs) > 0 {
		out := map[string]chart.StackNeed{}
		for _, k := range sortedKeysOf(entry.Needs) {
			need := entry.Needs[k]
			if need.Bucket != nil {
				return nil, nil, fmt.Errorf("needs.%s: the updater in the cluster cannot be given your own bucket yet", k)
			}
			if need.Existing, err = credential("needs."+k+".existing", need.Existing); err != nil {
				return nil, nil, err
			}
			out[k] = need
		}
		entry.Needs = out
	}
	for i, f := range entry.Files {
		b, err := os.ReadFile(beside(root, f))
		if err != nil {
			return nil, nil, fmt.Errorf("files: %w", err)
		}
		key := fmt.Sprintf("values-%d.yaml", i)
		files[key] = string(b)
		entry.Files[i] = key
	}
	if entry.Description != "" {
		b, err := os.ReadFile(beside(root, entry.Description))
		if err != nil {
			return nil, nil, fmt.Errorf("description: %w", err)
		}
		files["description.yaml"] = string(b)
		entry.Description = "description.yaml"
	}
	doc := map[string]any{"version": 2, "stacks": map[string]any{name: entry}}
	if m.Installation != "" {
		doc["installation"] = m.Installation
	}
	b, err := yaml.Marshal(doc)
	if err != nil {
		return nil, nil, err
	}
	files["differently.yaml"] = "# Written by differently apply for the updater of " + name + ". Edit the setup file it came from instead.\n" + string(b)
	return files, secret, nil
}

// updaterObjects are the updater's objects, the CronJob last, and the
// Secret's data apart, which is never part of the hash.
func updaterObjects(m *manifest.Manifest, file string, w *stackWork, image string) ([]map[string]any, map[string][]byte, error) {
	entry := m.Stacks[w.name]
	u := entry.Updates
	setup, secretData, err := updaterSetup(m, file, w.name)
	if err != nil {
		return nil, nil, err
	}
	win, err := updates.ParseWindow(u.Window)
	if err != nil {
		return nil, nil, err
	}
	ns, name := w.dep.Namespace, updaterName(w.name)
	clusterName := updaterClusterName(ns, w.name)
	labels := map[string]any{"app.kubernetes.io/managed-by": "differently", "app.kubernetes.io/component": "updater", "differently.dev/stack": w.name}
	meta := func(n string, namespaced bool) map[string]any {
		md := map[string]any{"name": n, "labels": labels}
		if namespaced {
			md["namespace"] = ns
		}
		return md
	}
	sa := map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": meta(name, true)}
	if u.Cluster != nil && u.Cluster.ServiceAccount != nil && len(u.Cluster.ServiceAccount.Annotations) > 0 {
		ann := map[string]any{}
		for k, v := range u.Cluster.ServiceAccount.Annotations {
			ann[k] = v
		}
		sa["metadata"].(map[string]any)["annotations"] = ann
	}
	subject := []any{map[string]any{"kind": "ServiceAccount", "name": name, "namespace": ns}}
	role := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": meta(name, true),
		// Helm upgrades whatever the chart holds in the namespace.
		"rules": []any{map[string]any{"apiGroups": []any{"*"}, "resources": []any{"*"}, "verbs": []any{"*"}}}}
	binding := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": meta(name, true),
		"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name}, "subjects": subject}
	clusterRole := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": meta(clusterName, false),
		"rules": []any{
			map[string]any{"apiGroups": []any{""}, "resources": []any{"namespaces"}, "resourceNames": []any{ns}, "verbs": []any{"get", "patch"}},
			map[string]any{"apiGroups": []any{"networking.k8s.io"}, "resources": []any{"ingressclasses"}, "verbs": []any{"get", "list"}},
			map[string]any{"apiGroups": []any{"storage.k8s.io"}, "resources": []any{"storageclasses"}, "verbs": []any{"get", "list"}},
		}}
	clusterBinding := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": meta(clusterName, false),
		"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": clusterName}, "subjects": subject}
	data := map[string]any{}
	keys := make([]string, 0, len(setup))
	for k := range setup {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		data[k] = setup[k]
	}
	cm := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(name, true), "data": data}

	schedule, tz := win.Cron()
	windowSeconds := win.Hours * 3600
	resources := map[string]any{"requests": map[string]any{"cpu": "50m", "memory": "128Mi"}, "limits": map[string]any{"memory": "512Mi"}}
	pod := map[string]any{
		"serviceAccountName": name,
		"restartPolicy":      "Never",
		"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
			"seccompProfile": map[string]any{"type": "RuntimeDefault"}},
		"volumes": []any{
			map[string]any{"name": "setup", "configMap": map[string]any{"name": name}},
			map[string]any{"name": "credentials", "secret": map[string]any{"secretName": name, "defaultMode": 0o440}},
			map[string]any{"name": "tmp", "emptyDir": map[string]any{}},
		},
	}
	if u.Cluster != nil {
		if len(u.Cluster.Resources) > 0 {
			resources = u.Cluster.Resources
		}
		if len(u.Cluster.NodeSelector) > 0 {
			sel := map[string]any{}
			for k, v := range u.Cluster.NodeSelector {
				sel[k] = v
			}
			pod["nodeSelector"] = sel
		}
		if len(u.Cluster.Tolerations) > 0 {
			var tol []any
			for _, t := range u.Cluster.Tolerations {
				tol = append(tol, t)
			}
			pod["tolerations"] = tol
		}
	}
	pod["containers"] = []any{map[string]any{
		"name":  "updater",
		"image": image,
		"args":  []any{"update", "--due", "--in-cluster", "-f", updaterSetupDir + "/differently.yaml"},
		"env": []any{
			map[string]any{"name": "HOME", "value": "/tmp/home"},
			map[string]any{"name": "DIFFERENTLY_HOME", "value": "/tmp/differently"},
			map[string]any{"name": "KUBECONFIG", "value": "/tmp/home/.kube/config"},
			map[string]any{"name": "DIFFERENTLY_UPDATER", "value": chart.RunnerCluster},
		},
		"resources": resources,
		"securityContext": map[string]any{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
			"capabilities": map[string]any{"drop": []any{"ALL"}}},
		"volumeMounts": []any{
			map[string]any{"name": "setup", "mountPath": updaterSetupDir, "readOnly": true},
			map[string]any{"name": "credentials", "mountPath": updaterCredentialsDir, "readOnly": true},
			map[string]any{"name": "tmp", "mountPath": "/tmp"},
		},
	}}
	cron := map[string]any{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": meta(name, true), "spec": map[string]any{
		"schedule":                   schedule,
		"timeZone":                   tz,
		"concurrencyPolicy":          "Forbid",
		"startingDeadlineSeconds":    max(300, windowSeconds/2),
		"successfulJobsHistoryLimit": 3,
		"failedJobsHistoryLimit":     3,
		"jobTemplate": map[string]any{"spec": map[string]any{
			"backoffLimit": 0,
			// An update that starts at the end of the window may finish
			// after it.
			"activeDeadlineSeconds":   windowSeconds + 3600,
			"ttlSecondsAfterFinished": 7 * 24 * 3600,
			"template":                map[string]any{"metadata": map[string]any{"labels": labels}, "spec": pod},
		}},
	}}
	return []map[string]any{sa, role, binding, clusterRole, clusterBinding, cm, cron}, secretData, nil
}

// writeInClusterKubeconfig gives kubectl and Helm a context for the pod's
// own service account, so the updater runs the same steps as the CLI.
func writeInClusterKubeconfig() error {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return errors.New("--in-cluster: KUBERNETES_SERVICE_HOST is not set, so this is not a pod in a cluster")
	}
	path := os.Getenv("KUBECONFIG")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, ".kube", "config")
	}
	const sa = "/var/run/secrets/kubernetes.io/serviceaccount"
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	config := map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": inClusterContext,
		"clusters": []any{map[string]any{"name": inClusterContext, "cluster": map[string]any{
			"server": "https://" + host + ":" + port, "certificate-authority": sa + "/ca.crt"}}},
		"users": []any{map[string]any{"name": "updater", "user": map[string]any{"tokenFile": sa + "/token"}}},
		"contexts": []any{map[string]any{"name": inClusterContext, "context": map[string]any{
			"cluster": inClusterContext, "user": "updater"}}},
	}
	b, err := yaml.Marshal(config)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}
