package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/different-ai/differently/examples/stacks/openwork/install/local"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
)

// The outline is what a plan includes, said in plain words before anything is
// saved or deployed. It is worked out from the generated setup file and the
// chart's description, the same data apply reads, so the page cannot describe
// a plan the file does not hold. It names where each credential comes from
// and never a value.

// planPart is one thing the plan includes or leaves out.
type planPart struct {
	// ID is app, database, cache, compute or sandboxes.
	ID    string `json:"id"`
	Title string `json:"title"`
	// State is the few words beside the title: In the cluster, Off, New cluster.
	State   string `json:"state"`
	Summary string `json:"summary"`
	// Billable says the cloud charges for this once it exists.
	Billable bool `json:"billable,omitempty"`
	// Off says the plan does without it.
	Off bool `json:"off,omitempty"`
}

// planConnection says one service uses another.
type planConnection struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Summary string `json:"summary"`
}

type planOutline struct {
	Preset string `json:"preset"`
	// Title names what the plan runs: Self-hosted OpenWork, Custom environment.
	Title string `json:"title"`
	// Provider is gcp, azure, aws or context.
	Provider string `json:"provider"`
	// Where is the provider and location in words.
	Where       string           `json:"where"`
	Parts       []planPart       `json:"parts"`
	Connections []planConnection `json:"connections"`
	// Details say which workload receives which credential reference.
	Details []string `json:"connectionDetails"`
	// Next is the one action that follows saving: infrastructure for a
	// cluster that does not exist yet, services for one that does.
	Next string `json:"next"`
}

var (
	cloudTitles  = map[string]string{"gcp": "Google Cloud", "azure": "Microsoft Azure", "aws": "AWS"}
	clusterKinds = map[string]string{"gcp": "Google Kubernetes Engine", "azure": "Azure Kubernetes Service", "aws": "Amazon EKS"}
	needTitles   = map[string]string{"mysql": "MySQL database", "postgres": "PostgreSQL database", "redis": "Redis cache"}
)

func needTitle(n chart.NeedUse) string {
	if t := needTitles[n.Type]; t != "" {
		return t
	}
	return strings.ToUpper(n.Name[:1]) + n.Name[1:]
}

func needProduct(n chart.NeedUse) string {
	product := strings.TrimSuffix(strings.TrimSuffix(needTitle(n), " database"), " cache")
	if n.Version != "" {
		product += " " + n.Version
	}
	return product
}

// planDescription is the chart description a plan's OpenWork stack deploys
// with: the pinned one the planner writes beside the setup file, the one in
// the operator's own chart folder, or the one a published release carries
// once diff or apply has pulled it.
func planDescription(file string, s chart.Stack) *chart.Description {
	if s.Description == "./stack.yaml" {
		return validDescription(starter.Description, s.Version)
	}
	if publishedOpenWorkChart(s) {
		return pulledOpenWorkDescription(file, s)
	}
	if filepath.IsAbs(s.Release) {
		if _, d, err := readOpenWorkChart(s.Release); err == nil {
			return d
		}
	}
	return nil
}

func outlinePlan(p environmentPlan, m *manifest.Manifest) *planOutline {
	o := &planOutline{Preset: p.Preset, Title: "Custom environment", Provider: "context", Next: "services",
		Parts: []planPart{}, Connections: []planConnection{}, Details: []string{}}
	compute := planPart{ID: "compute", Title: "Compute"}
	cloud := ""
	if p.Target != "" {
		if infra, err := infraFromManifest(m); err == nil {
			for _, t := range infra.Targets {
				if t.Name != p.Target {
					continue
				}
				cloud = t.Cloud
				nodes := fmt.Sprintf("%d nodes", infra.Cluster.Nodes.Count)
				if infra.Cluster.Nodes.Count == 1 {
					nodes = "1 node"
				}
				if t.Cloud == "gcp" && !infraZone.MatchString(t.Location) {
					nodes += " per zone"
				}
				o.Provider, o.Next = t.Cloud, "infrastructure"
				o.Where = cloudTitles[t.Cloud] + " · " + t.Location
				compute.State, compute.Billable = "New cluster · "+nodes, true
				compute.Summary = fmt.Sprintf("Creates the %s cluster %s in %s with %s of type %s. Your cloud bills for the nodes once they exist.",
					clusterKinds[t.Cloud], infra.Cluster.Name, t.Location, nodes, infra.machineType(t))
			}
		}
	}
	if cloud == "" {
		o.Where = "Existing cluster · " + p.Context
		compute.State = "Existing cluster"
		compute.Summary = "Uses the cluster behind the kubectl context " + p.Context + ". This plan creates no nodes."
	}
	sandboxes := planPart{ID: "sandboxes", Title: "Sandboxes", State: "Not in this plan", Off: true,
		Summary: "Adds no sandbox capacity. Sandboxes in this project keep using the pools it can already reach."}
	if m.Runtime != nil && m.Runtime.OpenSandbox {
		sandboxes.State, sandboxes.Off = "Planned capacity", false
		sandboxes.Summary = "Installs the OpenSandbox runtime on the new cluster. That is planned capacity, not running sandboxes: nothing is placed there until the runtime is connected to Differently as a pool."
	}

	if p.Preset == "custom" {
		var secrets []string
		for _, svc := range []struct{ id, kind, how, summary string }{
			{"database", "mysql", p.Database, "One MySQL 8.4 pod with a 10 GiB volume, private to the namespace " + p.Namespace + ". Sized for evaluation: no backups."},
			{"cache", "redis", p.Cache, "One password-protected Redis kept in memory, private to the namespace " + p.Namespace + "."},
		} {
			part := planPart{ID: svc.id, Title: needTitles[svc.kind], State: "Off", Off: true, Summary: "Not part of this plan."}
			if svc.how == chart.Container {
				part.State, part.Off, part.Summary = "In the cluster", false, svc.summary
				secrets = append(secrets, p.Namespace+"-"+svc.id)
			}
			o.Parts = append(o.Parts, part)
		}
		o.Parts = append(o.Parts, compute, sandboxes)
		o.Details = append(o.Details,
			"Helm generates a password for each service at install time and keeps it in that service's own Kubernetes Secret: "+strings.Join(secrets, " and ")+". The services do not share a credential.",
			"Nothing in this plan reads those Secrets. Point your application at the one it uses.")
		return o
	}

	o.Title = "Self-hosted OpenWork"
	s := m.Stacks["openwork"]
	app := planPart{ID: "app", Title: "OpenWork server", State: "Release " + s.Version}
	d := planDescription(p.File, s)
	if d == nil {
		app.Summary = "Deploys the OpenWork chart into the namespace " + s.Namespace + "."
		o.Parts = append(o.Parts, app, compute, sandboxes)
		return o
	}
	dep := d.Plan("openwork", s)
	runs := "the Den web app and API"
	if slices.Contains(dep.Parts, "gateway") {
		runs = "the Den web app, the API and the model gateway"
	}
	if slices.Contains(dep.Parts, "computers") {
		runs += ", with the runner that starts Workbot computers"
	}
	reach := "It gets no public address: first sign-in goes through a private port forward from this machine."
	if host := s.Inputs[chart.AddressInput]; host != "" {
		reach = "It answers at https://" + host + " once DNS and TLS are in place."
	}
	app.Summary = fmt.Sprintf("Runs %s from chart release %s in the namespace %s. %s", runs, s.Version, dep.Namespace, reach)
	o.Parts = append(o.Parts, app)

	sources := map[string]string{} // need name → where its connection comes from
	titles := map[string]string{}
	// The database first: it is the one OpenWork cannot run without.
	needs := slices.Clone(dep.Needs)
	slices.SortStableFunc(needs, func(a, b chart.NeedUse) int {
		rank := func(n chart.NeedUse) int {
			if n.Type == "redis" {
				return 1
			}
			return 0
		}
		return rank(a) - rank(b)
	})
	for _, n := range needs {
		if n.How == chart.Provided {
			sandboxes.Summary += fmt.Sprintf(" OpenWork’s runner is given the project %s in the organization %s, with a key of its own, at %s. Apply creates the project and the key.",
				n.Settings.Project, n.Settings.Organization, n.Settings.URL)
			continue
		}
		part := planPart{ID: n.Name, Title: needTitle(n)}
		titles[n.Name] = part.Title
		product := needProduct(n)
		switch n.How {
		case chart.Container:
			part.State = "In the cluster"
			part.Summary = "One password-protected " + product + " deployed by Differently in the namespace " + dep.Namespace + ", kept in memory."
			if n.Type != "redis" {
				part.Summary = "One " + product + " pod with a 10 GiB volume, deployed by Differently in the namespace " + dep.Namespace + ". Sized for evaluation: no backups."
			}
			sources[n.Name] = "the password Differently generates for the in-cluster service, kept in that service’s own Secret, openwork-" + n.Name
		case chart.Managed:
			part.State, part.Billable = "Managed service", true
			part.Summary = "Creates a managed " + product + " service on " + cloudTitles[cloud] + ", on the cluster’s network. Your cloud bills for it once it exists."
			sources[n.Name] = "the managed service’s connection, read once the service exists"
		case chart.Existing:
			part.State = "Your own"
			part.Summary = "Connects to a " + product + " you already run. Nothing is created."
			sources[n.Name] = "your reference " + n.Existing
		default:
			part.State, part.Off = "Off", true
			part.Summary = "OpenWork runs without it. It is optional: turn it on under Configuration."
		}
		o.Parts = append(o.Parts, part)
	}
	o.Parts = append(o.Parts, compute, sandboxes)

	var generated []string
	for _, secret := range dep.AllSecrets() {
		for _, k := range secret.Keys {
			switch {
			case k.From == chart.FromNeed && sources[k.Need] != "":
				use := "keeps its data there"
				if strings.HasSuffix(titles[k.Need], "cache") {
					use = "uses it as its cache"
				}
				o.Connections = append(o.Connections, planConnection{From: app.Title, To: titles[k.Need], Summary: use})
				o.Details = append(o.Details, fmt.Sprintf("%s reads %s from the Kubernetes Secret %s. Differently writes that key from %s. No other workload receives it.",
					app.Title, k.Key, secret.Name, sources[k.Need]))
			case k.From == chart.FromNeed || k.From == chart.Empty:
				if t := titles[k.Need]; t != "" {
					o.Details = append(o.Details, fmt.Sprintf("%s is written empty in the Secret %s because the %s is off.", k.Key, secret.Name, t))
				}
			case k.From == chart.Generated && secret.Name == dep.Secret:
				generated = append(generated, k.Key)
			case k.From == chart.Supplied:
				o.Details = append(o.Details, fmt.Sprintf("%s in the Secret %s comes from your reference %s.", k.Key, secret.Name, k.Ref))
			}
		}
	}
	// The database first, as in the parts above.
	slices.SortStableFunc(o.Connections, func(a, b planConnection) int {
		rank := func(c planConnection) int {
			if strings.HasSuffix(c.To, "cache") {
				return 1
			}
			return 0
		}
		return rank(a) - rank(b)
	})
	if len(generated) > 0 {
		o.Details = append(o.Details, fmt.Sprintf("Differently generates %s once and keeps them in the Secret %s. Only the OpenWork release reads that Secret.",
			strings.Join(generated, ", "), dep.Secret))
	}
	if s.Values["redis.allowInsecureInternal"] == true {
		o.Details = append(o.Details, "Because Redis runs inside the cluster, the plan lets OpenWork connect to it without TLS on the cluster’s private network.")
	}
	if dep.PullSecret != "" && s.Registry != nil {
		o.Details = append(o.Details, fmt.Sprintf("The chart and its images are pulled with the registry sign-in from %s and %s, written as the image pull Secret %s.",
			s.Registry.Username, s.Registry.Password, dep.PullSecret))
	}
	return o
}
