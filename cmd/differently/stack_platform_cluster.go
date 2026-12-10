package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// clusterPlatform runs a stack on a Kubernetes cluster with Helm: the
// target's cluster, or the kubectl context the stack names. Its Diff and
// Apply are in stacks.go, beside the rest of what a stack on a cluster
// takes.
type clusterPlatform struct{}

func (clusterPlatform) Name() platform.Name { return platform.Cluster }

func (clusterPlatform) Tools() []string { return []string{"kubectl"} }

// Locate is the kubectl context and namespace the stack deploys to, after
// checking kubectl has the context.
func (clusterPlatform) Locate(ctx context.Context, m *manifest.Manifest, name string, s chart.Stack) (stackPlace, error) {
	kube, where, err := stackKube(ctx, m, s)
	if err != nil {
		return stackPlace{}, err
	}
	return stackPlace{Platform: platform.Cluster, Stack: name, Namespace: stackNamespace(name, s),
		Kube: kube, Target: s.Target, Where: where}, nil
}

// Installed is the stack's Helm release.
func (clusterPlatform) Installed(ctx context.Context, at stackPlace, chartName string) (*installedRelease, error) {
	return helmRelease(ctx, at.Kube, at.Namespace, at.Stack, chartName)
}

// Health reads the release's Deployments, StatefulSets and DaemonSets, as
// the manifest Helm keeps names them.
func (clusterPlatform) Health(ctx context.Context, at stackPlace) (stackHealth, error) {
	services, err := releaseServices(ctx, at.Kube, at.Namespace, at.Stack)
	if err != nil || len(services) == 0 {
		return stackHealth{}, err
	}
	return workloadHealth(ctx, at.Kube, at.Namespace, services)
}

// Rollback is helm rollback to the revision before the last.
func (clusterPlatform) Rollback(ctx context.Context, at stackPlace) error {
	_, err := installExec(ctx, "helm rollback "+at.Stack, nil, "helm", "rollback", at.Stack, "--kube-context", at.Kube, "--namespace", at.Namespace, "--wait", "--timeout", "10m")
	return err
}

// Remove is helm uninstall. What holds the stack's data stays, as on every
// platform: the namespace, the Secrets Differently wrote and the update
// record, which a new installation of the stack needs to read the same
// data, and the volumes. helm uninstall deletes the chart's
// PersistentVolumeClaims, and a claim's volume goes with it unless the
// volume says to stay, so each volume a claim of the release is bound to
// is first set to persistentVolumeReclaimPolicy Retain, Kubernetes' own
// way to keep a volume's data. A StatefulSet's claims are not the
// release's, and helm leaves them.
func (clusterPlatform) Remove(ctx context.Context, at stackPlace) error {
	claims, err := releaseObjects(ctx, at.Kube, at.Namespace, at.Stack, "PersistentVolumeClaim")
	if err != nil {
		return err
	}
	for _, claim := range claims {
		volume, err := toolRun(ctx, "kubectl", "--context", at.Kube, "--namespace", at.Namespace, "get", claim, "--ignore-not-found", "-o", "jsonpath={.spec.volumeName}")
		if err != nil {
			return fmt.Errorf("kubectl could not read the volume of %s, so nothing was removed: %w", claim, err)
		}
		if volume = strings.TrimSpace(volume); volume == "" {
			continue // never bound: it holds nothing
		}
		if _, err := installExec(ctx, "keep volume "+volume+" of "+claim, nil, "kubectl", "--context", at.Kube, "patch", "persistentvolume", volume,
			"--type", "merge", "--patch", `{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}`); err != nil {
			return fmt.Errorf("%w; nothing was removed", err)
		}
	}
	_, err = installExec(ctx, "helm uninstall "+at.Stack, nil, "helm", "uninstall", at.Stack, "--kube-context", at.Kube, "--namespace", at.Namespace, "--wait", "--timeout", "10m")
	return err
}

// releaseObjects are the objects of these kinds in the release, as the
// manifest Helm keeps names them: "kind/name", sorted.
func releaseObjects(ctx context.Context, kube, namespace, name string, kinds ...string) ([]string, error) {
	out, err := toolRun(ctx, "helm", "get", "manifest", name, "--kube-context", kube, "--namespace", namespace)
	if err != nil {
		return nil, kubeAt(kube, fmt.Errorf("helm could not read what %s runs: %w", name, err))
	}
	var objects []string
	for _, part := range strings.Split("\n"+out, "\n---") {
		var doc struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(part), &doc); err != nil {
			return nil, fmt.Errorf("helm get manifest %s: %w", name, err)
		}
		if slices.Contains(kinds, doc.Kind) {
			objects = append(objects, strings.ToLower(doc.Kind)+"/"+doc.Metadata.Name)
		}
	}
	sort.Strings(objects)
	return objects, nil
}

// workloadHealth reads how many pods each workload has ready and asks for.
func workloadHealth(ctx context.Context, kube, namespace string, services []string) (stackHealth, error) {
	args := append([]string{"--context", kube, "--namespace", namespace, "get"}, services...)
	out, err := toolRun(ctx, "kubectl", append(args, "-o", "json")...)
	if err != nil {
		return stackHealth{}, fmt.Errorf("kubectl could not read the services: %w", err)
	}
	var list struct {
		Kind  string            `json:"kind"`
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return stackHealth{}, fmt.Errorf("kubectl get: %w", err)
	}
	items := list.Items
	if list.Kind != "List" {
		items = []json.RawMessage{json.RawMessage(out)}
	}
	var h stackHealth
	for _, raw := range items {
		var o struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Replicas *int `json:"replicas"`
			} `json:"spec"`
			Status struct {
				ReadyReplicas          int `json:"readyReplicas"`
				DesiredNumberScheduled int `json:"desiredNumberScheduled"`
				NumberReady            int `json:"numberReady"`
			} `json:"status"`
		}
		if err := json.Unmarshal(raw, &o); err != nil {
			return stackHealth{}, err
		}
		want, ready := 1, o.Status.ReadyReplicas
		switch o.Kind {
		case "DaemonSet":
			want, ready = o.Status.DesiredNumberScheduled, o.Status.NumberReady
		default:
			if o.Spec.Replicas != nil {
				want = *o.Spec.Replicas
			}
		}
		h.Services = append(h.Services, serviceHealth{Name: strings.ToLower(o.Kind) + "/" + o.Metadata.Name, Ready: ready, Desired: want})
	}
	return h, nil
}
