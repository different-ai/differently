package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"

	"regexp"
	"time"

	"github.com/different-ai/differently/internal/manifest"
)

// Configuration comes from the selected file. Release state and replica
// counts come from its cluster only when someone opens the service details.
type environmentRelease struct {
	Name       string   `json:"name"`
	Context    string   `json:"context"`
	Namespace  string   `json:"namespace"`
	Components []string `json:"components"`
	Stack      string   `json:"-"`
}
type environmentInventory struct {
	Installation string               `json:"installation,omitempty"`
	File         string               `json:"file,omitempty"`
	Releases     []environmentRelease `json:"releases"`
}

func (a *localConsole) environmentInventory() (environmentInventory, error) {
	v := environmentInventory{Releases: []environmentRelease{}}
	file, err := a.currentSetupFile()
	if err != nil || file == "" {
		return v, err
	}
	m, err := manifest.Load(file)
	if errors.Is(err, fs.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	v.File, v.Installation = file, m.Installation
	if p := readEnvironmentServices(file, m); p != nil {
		r := environmentRelease{Name: "environment-services", Namespace: p.Namespace, Context: p.Context, Stack: p.Namespace}
		if p.Database == "container" {
			r.Components = append(r.Components, "MySQL · in cluster")
		}
		if p.Cache == "container" {
			r.Components = append(r.Components, "Redis · in cluster")
		}
		v.Releases = append(v.Releases, r)
	}
	for _, name := range manifest.Names(m.Stacks) {
		s := m.Stacks[name]
		r := environmentRelease{Name: name, Context: s.Context, Namespace: s.Namespace, Stack: name}
		if r.Namespace == "" {
			r.Namespace = name
		}
		if s.Target != "" {
			if infra, err := infraFromManifest(m); err == nil {
				for _, t := range infra.Targets {
					if t.Name == s.Target {
						r.Context = infra.infraContext(t)
						break
					}
				}
			}
		}
		den := name == "openwork" && (s.Release == "oci://ghcr.io/different-ai/charts/openwork-ee" || isOpenWorkPlan(file))
		if den {
			r.Components = append(r.Components, "OpenWork Den web and API")
		} else {
			r.Components = append(r.Components, "Helm application · "+name)
		}
		for _, part := range s.Parts {
			r.Components = append(r.Components, part)
		}
		for _, key := range manifest.Names(s.Needs) {
			n := s.Needs[key]
			how := n.Provider
			if n.Existing != "" {
				how = "existing connection"
			}
			if how == "container" {
				how = "in cluster"
			}
			if how != "" {
				label := key
				if den && key == "database" {
					label = "MySQL"
				}
				if den && key == "cache" {
					label = "Redis"
				}
				r.Components = append(r.Components, label+" · "+how)
			}
		}
		v.Releases = append(v.Releases, r)
	}
	return v, nil
}

func isOpenWorkPlan(file string) bool {
	p := savedEnvironment(file)
	return p != nil && p.Preset == "openwork"
}

type observedWorkload struct {
	Name    string `json:"name"`
	Ready   int    `json:"ready"`
	Desired int    `json:"desired"`
}

func (a *localConsole) serviceStatus(w http.ResponseWriter, r *http.Request) {
	inventory, err := a.environmentInventory()
	if err != nil || inventory.File == "" || inventory.File != r.URL.Query().Get("file") {
		refuseJSON(w, 409, "The open environment changed. Refresh Summary.")
		return
	}
	for _, rel := range inventory.Releases {
		if rel.Name != r.URL.Query().Get("release") || rel.Namespace != r.URL.Query().Get("namespace") {
			continue
		}
		if rel.Context == "" {
			refuseJSON(w, 409, "This release has no configured cluster context.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		out := struct {
			State     string             `json:"state"`
			Workloads []observedWorkload `json:"workloads"`
			Partial   bool               `json:"partial,omitempty"`
		}{State: "Unknown"}
		data, err := toolRun(ctx, "helm", "list", "--kube-context", rel.Context, "--namespace", rel.Namespace, "--filter", "^"+regexp.QuoteMeta(rel.Name)+"$", "--deployed", "--failed", "--pending", "--uninstalling", "-o", "json")
		var releases []struct{ Name, Status string }
		if err == nil && json.Unmarshal([]byte(data), &releases) == nil && releases != nil {
			out.State = "No Helm release found"
			for _, helm := range releases {
				if helm.Name == rel.Name {
					out.State = helm.Status
					break
				}
			}
		}
		seen := map[string]bool{}
		for _, sel := range []string{"app.kubernetes.io/instance=" + rel.Name, "differently.dev/stack=" + rel.Stack} {
			data, err = toolRun(ctx, "kubectl", "--context", rel.Context, "-n", rel.Namespace, "get", "deployments,statefulsets", "-l", sel, "-o", "json")
			var list struct {
				Items []struct {
					Kind     string
					Metadata struct{ Name string }
					Spec     struct{ Replicas *int }
					Status   struct{ ReadyReplicas int }
				}
			}
			if err != nil || json.Unmarshal([]byte(data), &list) != nil || list.Items == nil {
				out.Partial = true
				continue
			}
			for _, item := range list.Items {
				key := item.Kind + "/" + item.Metadata.Name
				if item.Spec.Replicas != nil && !seen[key] {
					out.Workloads = append(out.Workloads, observedWorkload{key, item.Status.ReadyReplicas, *item.Spec.Replicas})
					seen[key] = true
				}
			}
		}
		writeLocalJSON(w, out)
		return
	}
	refuseJSON(w, 404, "This release is no longer in the open environment.")
}
