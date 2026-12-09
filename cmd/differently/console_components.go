package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/manifest"
)

type componentEstimate struct {
	Currency string `json:"currency"`
	Monthly  string `json:"monthly"`
}

type deploymentComponent struct {
	Configuration string `json:"configuration,omitempty"`
	ClusterTarget string `json:"clusterTarget,omitempty"`
	Dependency    bool   `json:"dependency,omitempty"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	Target        string `json:"target,omitempty"`
	Context       string `json:"context,omitempty"`
	Release       string `json:"release,omitempty"`
	Namespace     string `json:"namespace,omitempty"`
	Source        string `json:"source,omitempty"`
	Workload      string `json:"workload,omitempty"`
	External      bool   `json:"external,omitempty"`
	// DNSEntry names the setup file's DNS entry this component is, whose
	// records /local/environment/dns-status reads.
	DNSEntry string             `json:"dnsEntry,omitempty"`
	Estimate *componentEstimate `json:"estimate,omitempty"`
}

func componentKey(fields ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(fields, "\x00"))))
}

func (v *environmentInventory) addInfrastructure(m *manifest.Manifest) {
	add := func(name, detail, target string) {
		v.Components = append(v.Components, deploymentComponent{ID: componentKey("infrastructure", name, detail, target), Name: name, Description: detail, Target: target})
	}
	infra, infraErr := infraFromManifest(m)
	for _, key := range manifest.Names(m.Targets) {
		t := m.Targets[key]
		target := key
		if t.Location != "" {
			target += " · " + t.Location
		}
		detail := map[string]string{"gcp": "Google Kubernetes Engine", "azure": "Azure Kubernetes Service", "aws": "Amazon EKS"}[t.Cloud]
		if detail == "" {
			detail = t.Cloud
		}
		configuration := ""
		if infraErr == nil {
			for _, targetConfig := range infra.Targets {
				if targetConfig.Name != key {
					continue
				}
				nodes := fmt.Sprintf("%d nodes", infra.Cluster.Nodes.Count)
				if infra.Cluster.Nodes.Count == 1 {
					nodes = "1 node"
				}
				if t.Cloud == "gcp" && !infraZone.MatchString(t.Location) {
					nodes += " per zone"
				}
				configuration = strings.Join([]string{infra.Cluster.Name, nodes, infra.machineType(targetConfig)}, " · ")
				break
			}
		}
		add("Kubernetes cluster", detail, target)
		cluster := &v.Components[len(v.Components)-1]
		cluster.ClusterTarget = key
		cluster.Configuration = configuration
		cluster.ID = componentKey(cluster.ID, t.Account, configuration)
		if m.Runtime != nil && m.Runtime.OpenSandbox {
			add("OpenSandbox", "Cluster runtime", target)
		}
		if m.Runtime != nil && m.Runtime.Ingress != nil {
			add("Ingress", "Cluster ingress controller", target)
		}
	}
	if m.Server != nil {
		add("Differently API", "Control plane", "")
		if m.Server.Store != nil {
			add("State store", m.Server.Store.Driver, "")
		}
		if m.Server.Storage != nil {
			for _, pool := range m.Server.Storage.Pools {
				add(pool.Name, "Object storage pool", pool.ComputeRegion)
			}
		}
	}
	for _, key := range manifest.Names(m.Pools) {
		pool := m.Pools[key]
		add(key, "Execution pool · "+pool.Adapter, pool.Region)
	}
	for _, key := range manifest.Names(m.DNS) {
		d := m.DNS[key]
		add(key, "DNS entry", "")
		entry := &v.Components[len(v.Components)-1]
		entry.DNSEntry = key
		entry.Description = "DNS entry · " + d.Provider + " zone " + d.Zone
		if d.Stack != "" {
			entry.Description += " · stack " + d.Stack
		}
	}
}

func (a *localConsole) environmentInventory() (environmentInventory, error) {
	v, err := a.readEnvironmentInventory()
	if err != nil {
		return v, err
	}
	// Prefer the installation receipt when a file describes the same release.
	seen := map[string]bool{}
	for _, r := range v.Releases {
		for _, part := range r.Components {
			name, detail, _ := strings.Cut(part, " · ")
			if part == "" {
				continue
			}
			key := componentKey("release", r.Context, r.Namespace, r.Name, part)
			if seen[key] {
				continue
			}
			seen[key] = true
			v.Components = append(v.Components, deploymentComponent{ID: key, Name: name, Description: detail, Target: r.Target, Context: r.Context, Namespace: r.Namespace, Release: r.Name, Source: r.Source, Workload: r.Workloads[part], Dependency: r.Dependencies[part], External: detail == "existing connection"})
		}
	}
	if v.File != "" {
		v.Scope = componentKey("file", v.File, v.Installation)
	} else if len(v.Releases) > 0 {
		r := v.Releases[0]
		v.Scope = componentKey("installation", r.Context, r.Namespace, r.Name)
	}
	for i := range v.Components {
		c := &v.Components[i]
		data, err := os.ReadFile(estimatePath(v.Scope, c.ID))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var estimate componentEstimate
		if err != nil || json.Unmarshal(data, &estimate) != nil || !monthlyAmount.MatchString(estimate.Monthly) || !estimateCurrency.MatchString(estimate.Currency) {
			v.EstimatesUnavailable = true
			continue
		}
		c.Estimate = &estimate
	}
	return v, nil
}

func estimatePath(scope, id string) string {
	return filepath.Join(differentlyHome(), "component-estimates", scope, id+".json")
}

var monthlyAmount = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})(\.[0-9]{1,2})?$`)
var estimateCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

func (a *localConsole) saveComponentEstimate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope     string `json:"scope"`
		Component string `json:"component"`
		componentEstimate
	}
	if !decodeLocalBody(w, r, &req) {
		return
	}
	v, err := a.environmentInventory()
	if err != nil || v.Scope == "" || v.Scope != req.Scope {
		refuseJSON(w, 409, "The deployment changed. Refresh the overview.")
		return
	}
	for _, c := range v.Components {
		if c.ID != req.Component {
			continue
		}
		path := estimatePath(v.Scope, c.ID)
		if req.Monthly == "" {
			err = os.Remove(path)
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		} else {
			if !monthlyAmount.MatchString(req.Monthly) || !estimateCurrency.MatchString(req.Currency) {
				refuseJSON(w, 400, "Enter a monthly amount with up to two decimals and a three-letter currency.")
				return
			}
			err = writeComponentEstimate(path, req.componentEstimate)
		}
		if err != nil {
			refuseJSON(w, 500, "Could not save the local estimate.")
			return
		}
		writeLocalJSON(w, map[string]bool{"saved": true})
		return
	}
	refuseJSON(w, 409, "This component changed. Refresh the overview.")
}

// Each component has its own file so edits to different rows cannot overwrite one another.
func writeComponentEstimate(path string, estimate componentEstimate) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".estimate-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(estimate); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// dnsStatus reads one DNS entry of the selected file as cloud dns diff
// does, with this machine's provider token or sign-in, and says whether its
// provider holds every record, with the commands that show and write them.
// It writes nothing: the browser only reads.
func (a *localConsole) dnsStatus(w http.ResponseWriter, r *http.Request) {
	file, err := a.currentSetupFile()
	if err != nil || file == "" || file != r.URL.Query().Get("file") {
		refuseJSON(w, 409, "The open deployment changed. Refresh the overview.")
		return
	}
	m, err := manifest.Load(file)
	if err != nil {
		refuseJSON(w, 409, "Could not read the current setup file.")
		return
	}
	name := r.URL.Query().Get("entry")
	if _, ok := m.DNS[name]; !ok {
		refuseJSON(w, 404, "The setup does not include this DNS entry.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	out := struct {
		dnsEntryState
		Commands []string `json:"commands"`
	}{}
	s, err := dnsEntry(m, name)
	if err != nil {
		out.dnsEntryState = dnsEntryState{Entry: name, State: dnsUnknown, Text: firstLine(err.Error())}
	} else {
		out.dnsEntryState = readDNSState(ctx, name, s, func(ctx context.Context) (stackRecords, error) {
			return dnsWants(ctx, m, file, s)
		})
	}
	out.Commands = dnsCommands(name, file, out.Review)
	writeLocalJSON(w, out)
}

// Read the Kubernetes API readiness for the target named in the selected file.
func (a *localConsole) clusterStatus(w http.ResponseWriter, r *http.Request) {
	file, err := a.currentSetupFile()
	if err != nil || file == "" || file != r.URL.Query().Get("file") {
		refuseJSON(w, 409, "The open deployment changed. Refresh the overview.")
		return
	}
	m, err := manifest.Load(file)
	if err != nil {
		refuseJSON(w, 409, "Could not read the current setup file.")
		return
	}
	infra, err := infraFromManifest(m)
	if err == nil {
		for _, target := range infra.Targets {
			if target.Name != r.URL.Query().Get("target") {
				continue
			}
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			out, err := toolRun(ctx, "kubectl", "--context", infra.infraContext(target), "get", "--raw=/readyz")
			writeLocalJSON(w, map[string]bool{"reachable": err == nil && strings.TrimSpace(out) == "ok"})
			return
		}
	}
	refuseJSON(w, 404, "The setup does not include this cluster target.")
}
