package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/different-ai/differently/examples/stacks"
	"github.com/different-ai/differently/examples/stacks/openwork/install/local"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// The outline is what a plan includes, said in plain words before anything is
// saved or deployed. It is worked out from the generated setup file and the
// chart's description, the same data apply reads, so the page cannot describe
// a plan the file does not hold. It names where each credential comes from
// and never a value.

// planPart is one thing the plan includes or leaves out.
type planPart struct {
	// ID is app, database, cache, compute (a cluster's nodes), service (a
	// container service that runs the application), balancer, ingress or
	// sandboxes.
	ID    string `json:"id"`
	Title string `json:"title"`
	// State is the few words beside the title: In the cluster, Off, New cluster.
	State   string `json:"state"`
	Summary string `json:"summary"`
	// Billable says the cloud charges for this once it exists.
	Billable bool `json:"billable,omitempty"`
	// Off says the plan does without it.
	Off bool `json:"off,omitempty"`
	// Group is what the part is for: apps, sandboxes, databases, caches or
	// infrastructure.
	Group string `json:"group,omitempty"`
	// Supply is what deploying does about it: create (this plan makes it),
	// shared (it runs on compute the plan already has), existing (the plan
	// connects to something that is already there) or blocked (it cannot
	// be supplied as asked where the stack runs).
	Supply string `json:"supply,omitempty"`
	// Kind is the service a need asks for: mysql, redis.
	Kind string `json:"kind,omitempty"`
	// Notes are the consequences of how the part is supplied that someone
	// deciding should see: how it is reached, what happens to its data.
	// Details are the rest, such as how it is billed and where its logs
	// go; the project page keeps them under How it is set up. Unknown names
	// each thing neither the plan nor the cluster can say.
	Notes   []string `json:"notes,omitempty"`
	Details []string `json:"details,omitempty"`
	Unknown []string `json:"unknown,omitempty"`
}

// needGroup is the group a need's service belongs to.
func needGroup(kind string) string {
	if kind == "redis" {
		return "caches"
	}
	return "databases"
}

// needNotes are the consequences of supplying a database or cache one way,
// for a stack that runs on on. What its card already says (that it is
// managed, that it adds no charge, that it is yours) is not said again.
func needNotes(part *planPart, how, cloud string, on platform.Name) {
	apart, outside := " runs it and bills it separately from the cluster.", "Its data persists in the managed service, outside the cluster."
	if on != platform.Cluster {
		apart, outside = " runs it and bills it separately.", "Its data persists in the managed service."
	}
	switch how {
	case chart.Container:
		part.Supply = "shared"
		if part.Kind == "redis" {
			part.Notes = []string{"It is kept in memory, so a restart empties it."}
			return
		}
		part.Notes = []string{"No backups are configured. Losing the volume loses the data."}
		part.Details = []string{"Its data persists on a 10 GiB volume from the cluster's default storage class."}
	case chart.Managed:
		part.Supply = "create"
		part.Details = []string{cloudTitles[cloud] + apart}
		if part.Kind != "redis" {
			part.Details = append(part.Details, outside)
		}
	case chart.Existing:
		part.Supply = "existing"
		part.Unknown = []string{"Where it runs and how it is backed up are not known here. It is yours, outside this plan."}
	}
}

// planConnection says one service uses another.
type planConnection struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Summary string `json:"summary"`
}

type planOutline struct {
	Preset string `json:"preset"`
	// Platform is where the plan's stack runs (runsOn's words): cluster,
	// or a container service, where it has no cluster and no nodes.
	Platform platform.Name `json:"platform"`
	// Title names what the plan runs: Self-hosted OpenWork, Custom environment.
	Title string `json:"title"`
	// Template is the sandbox template the plan was started from, when it was.
	Template string `json:"template,omitempty"`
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
	// Secret is where the application's keys are kept on a container
	// service, in its words: "" on a cluster, where it is the chart's own
	// Kubernetes Secret.
	Secret string `json:"secret,omitempty"`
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
	// The notes example of a practice run: the description this build
	// carries, which the folder beside a saved plan holds a copy of.
	if s.Release == "./"+practiceNotesDir && practiceRun != nil {
		b, err := stacks.Notes.ReadFile(practiceNotesDir + "/" + chart.DescriptionFile)
		if err != nil {
			return nil
		}
		return validDescription(b, practiceNotesVersion())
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

// planApp is how a plan names the application its template deploys.
type planApp struct {
	// name is the application; title the plan's; app its part's; runs
	// what the part runs; purpose what a project that runs it is for.
	name, title, app, runs, purpose string
	// jobs says the application starts sandboxes for its own jobs.
	jobs bool
}

// planApps are the templates that deploy a stack, by the stack's name.
var planApps = map[string]planApp{
	"openwork": {"OpenWork", "Self-hosted OpenWork", "OpenWork server", "the Den web app and API", "the OpenWork web app and API", true},
	// Only a practice run plans it (practice_notes.go), without the part
	// that starts sandboxes.
	practiceNotesPreset: {"Notes", "Notes example", "Notes web app", "the notes web app", "the notes example, a small web app", false},
}

// outlinePlan says what the plan includes when its stack runs on on: a
// cluster, or a container service (servicePlans), where there is no
// cluster, no node and nothing Kubernetes to name. Only a plan with a
// stack (planApps) can: the others run on a cluster.
func outlinePlan(p environmentPlan, m *manifest.Manifest, on platform.Name) *planOutline {
	if on == "" || p.Preset == "custom" || p.Preset == "sandboxes" {
		on = platform.Cluster
	}
	o := &planOutline{Preset: p.Preset, Platform: on, Title: "Custom environment", Provider: "context", Next: "services",
		Parts: []planPart{}, Connections: []planConnection{}, Details: []string{}}
	compute := planPart{ID: "compute", Title: "Compute", Group: "infrastructure", Supply: "existing"}
	service := planFor(on)
	// hosting is what runs the application on a container service: there
	// the cluster is in the plan only for the sandboxes, when it runs them.
	var hosting, network *planPart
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
				compute.State, compute.Billable, compute.Supply = "New cluster · "+nodes, true, "create"
				compute.Details = []string{"The application, the in-cluster services and the sandbox runtime share these nodes.",
					"The nodes are billed for every hour they exist, busy or idle."}
				compute.Summary = fmt.Sprintf("Creates the %s cluster %s in %s with %s of type %s. Your cloud bills for the nodes once they exist.",
					clusterKinds[t.Cloud], infra.Cluster.Name, t.Location, nodes, infra.machineType(t))
				if on != platform.Cluster {
					part := service.compute(m.Installation, t.Name, m.Targets[t.Name])
					hosting = &part
					if service.network != nil {
						network = service.network(m.Targets[t.Name])
					}
					compute.Title = "Sandbox cluster"
					compute.Details[0] = "Only the sandbox runtime runs on these nodes. The application runs on " + on.Title() + "."
				}
			}
		}
	}
	if cloud == "" {
		o.Where = "Existing cluster · " + p.Context
		compute.State = "Existing cluster"
		compute.Summary = "Uses the cluster behind the kubectl context " + p.Context + ". This plan creates no nodes."
		compute.Unknown = []string{"The cluster's own cost is not known. This plan did not create it, so its size and price are not in the setup file."}
	}
	infraParts := []planPart{compute}
	if hosting != nil {
		infraParts = []planPart{*hosting}
		if network != nil {
			infraParts = append(infraParts, *network)
		}
		if m.Runtime != nil && m.Runtime.OpenSandbox {
			infraParts = append(infraParts, compute)
		}
	}
	sandboxes := planPart{ID: "sandboxes", Title: "Sandboxes", Group: "sandboxes", State: "Not in this plan", Off: true,
		Summary: "Adds no sandbox capacity. Sandboxes in this project keep using the pools it can already reach."}
	if m.Runtime != nil && m.Runtime.OpenSandbox {
		sandboxes.State, sandboxes.Off, sandboxes.Supply = "Planned capacity", false, "shared"
		beside := "They run on the new cluster's nodes, beside the application."
		if hosting != nil {
			beside = "They run on the new cluster's nodes. The application runs on " + on.Title() + ", apart from them."
		}
		sandboxes.Details = []string{"A sandbox starts when the application, or anything with this project's key, asks Differently for one.",
			beside, "Idle capacity still costs money, because the nodes are billed whether or not a sandbox is running. The runtime adds no charge of its own."}
		sandboxes.Summary = "Installs the OpenSandbox runtime on the new cluster. That is planned capacity, not running sandboxes. Nothing is placed there until the runtime is connected to Differently as a pool."
	}

	if t, ok := sandboxTemplates[p.Template]; ok && p.Preset == "sandboxes" {
		o.Title, o.Template = t.Title, p.Template
		sandboxes.Summary = fmt.Sprintf("Installs the OpenSandbox runtime on the new cluster and records the template %s, %s. That is planned capacity, not running sandboxes. Nothing is placed there until the runtime is connected to Differently as a pool and the template has an image.",
			p.Template, t.Runs)
		sandboxes.Notes = []string{"Each sandbox asks for " + t.size() + "."}
		sandboxes.Details = []string{"A sandbox starts when something with this project's key asks Differently for the template " + p.Template + ".",
			"Idle capacity still costs money, because the nodes are billed whether or not a sandbox is running. The runtime adds no charge of its own."}
		sandboxes.Unknown = t.Missing
		o.Parts = append(o.Parts, sandboxes, compute)
		o.Details = append(o.Details, "The setup file records the template by name and what it is for. It maps no image, so nothing can start from it until you add one.")
		return o
	}
	if p.Preset == "custom" {
		var secrets []string
		for _, svc := range []struct{ id, kind, how, summary string }{
			{"database", "mysql", p.Database, "One MySQL 8.4 pod with a 10 GiB volume, private to the namespace " + p.Namespace + ". It is sized for evaluation and has no backups."},
			{"cache", "redis", p.Cache, "One password-protected Redis kept in memory, private to the namespace " + p.Namespace + "."},
		} {
			part := planPart{ID: svc.id, Title: needTitles[svc.kind], State: "Off", Off: true, Summary: "Not part of this plan.", Kind: svc.kind, Group: needGroup(svc.kind)}
			if svc.how == chart.Container {
				part.State, part.Off, part.Summary = "In the cluster", false, svc.summary
				needNotes(&part, svc.how, cloud, on)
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

	_, stack := planRelease(p)
	words := planApps[stack]
	o.Title = words.title
	s := m.Stacks[stack]
	version := s.Version
	if version == "" {
		// A chart in a folder names its version in its own Chart.yaml.
		version = p.Version
	}
	app := planPart{ID: "app", Title: words.app, State: "Release " + version, Group: "apps", Supply: "create"}
	d := planDescription(p.File, s)
	if d == nil {
		app.Summary = "Deploys the " + words.name + " chart into the namespace " + s.Namespace + "."
		o.Parts = append(append(append(o.Parts, app), infraParts...), sandboxes)
		return o
	}
	dep := d.Plan(stack, s, on)
	runs := words.runs
	if slices.Contains(dep.Parts, "gateway") {
		runs = "the Den web app, the API and the model gateway"
	}
	if slices.Contains(dep.Parts, "computers") {
		runs += ", with the runner that starts Workbot computers"
	}
	host := s.Inputs[chart.AddressInput]
	reach := "It gets no public address. The first sign-in goes through a private port forward from this machine."
	app.Notes = []string{"No public endpoint. It is reached through a private port forward from a machine that can reach the cluster."}
	if on != platform.Cluster {
		reach = "It gets no public address, and it is reachable only inside the target's network."
		app.Notes = []string{"No public endpoint. It is reachable only inside the target's network."}
	}
	switch {
	case s.AsksTrial():
		reach = "It answers at a trial address under " + chart.TrialDomain + ", made from the address of the cluster's ingress controller, with no DNS of your own: for a trial only."
		app.Notes = []string{"Its public address is a trial address, " + stack + ".ADDRESS." + chart.TrialDomain + ", where ADDRESS is the ingress controller's; differently diff shows it."}
	case host != "":
		reach = "It answers at https://" + host + " once DNS and TLS are in place."
		app.Notes = []string{"Its public address is https://" + host + ", once DNS and TLS are in place."}
	}
	if on == platform.Cluster {
		app.Summary = fmt.Sprintf("Runs %s from chart release %s in the namespace %s. %s", runs, version, dep.Namespace, reach)
	} else {
		app.Summary = fmt.Sprintf("Runs %s from chart release %s %s. %s", runs, version, service.runs, reach)
	}
	o.Parts = append(o.Parts, app)
	if on != platform.Cluster && service.public != nil {
		o.Parts = append(o.Parts, service.public(m.Targets[s.Target], host))
	}

	sources := map[string]string{} // need name → where its connection comes from
	titles := map[string]string{}
	// The database first: it is the one the application cannot run without.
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
			sandboxes.Summary += fmt.Sprintf(" "+words.name+"'s runner is given the project %s in the organization %s, with a key of its own, at %s. Apply creates the project and the key.",
				n.Settings.Project, n.Settings.Organization, n.Settings.URL)
			continue
		}
		part := planPart{ID: n.Name, Title: needTitle(n), Kind: n.Type, Group: needGroup(n.Type)}
		needNotes(&part, n.How, cloud, on)
		if on != platform.Cluster && service.needDetails != nil {
			part.Details = append(part.Details, service.needDetails(n)...)
		}
		titles[n.Name] = part.Title
		product := needProduct(n)
		switch {
		case n.How == chart.Container && on != platform.Cluster:
			blockedNeed(&part, on)
		case n.How == chart.Container:
			part.State = "In the cluster"
			part.Summary = "One password-protected " + product + " deployed by Differently in the namespace " + dep.Namespace + ", kept in memory."
			if n.Type != "redis" {
				part.Summary = "One " + product + " pod with a 10 GiB volume, deployed by Differently in the namespace " + dep.Namespace + ". It is sized for evaluation and has no backups."
			}
			sources[n.Name] = "the password Differently generates for the in-cluster service, kept in that service's own Secret, " + stack + "-" + n.Name
		case n.How == chart.Managed:
			part.State, part.Billable = "Managed service", true
			part.Summary = "Creates a managed " + product + " service on " + cloudTitles[cloud] + ", " + managedOn(on) + ". Your cloud bills for it once it exists."
			sources[n.Name] = "the managed service's connection, read once the service exists"
		case n.How == chart.Existing:
			part.State = "Your own"
			part.Summary = "Connects to a " + product + " you already run. Nothing is created."
			sources[n.Name] = "your reference " + n.Existing
		default:
			part.State, part.Off = "Off", true
			part.Summary = words.name + " runs without it. To add it, turn it on under Configuration."
		}
		o.Parts = append(o.Parts, part)
	}
	o.Parts = append(append(o.Parts, infraParts...), sandboxes)

	// store is where a chart Secret's keys are kept: the Secret itself on a
	// cluster, the stack's own secret on a container service.
	store := func(name string) string { return "the Kubernetes Secret " + name }
	alone := " No other workload receives it."
	if on != platform.Cluster {
		kept := service.secret(m.Installation, s.Target, m.Targets[s.Target], stack)
		store = func(string) string { return kept }
		alone = ""
		o.Secret = kept
	}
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
				o.Details = append(o.Details, fmt.Sprintf("%s reads %s from %s. Differently writes that key from %s.%s",
					app.Title, k.Key, store(secret.Name), sources[k.Need], alone))
			case k.From == chart.FromNeed || k.From == chart.Empty:
				if t := titles[k.Need]; t != "" {
					o.Details = append(o.Details, fmt.Sprintf("%s is written empty in %s because the %s is off.", k.Key, store(secret.Name), t))
				}
			case k.From == chart.Generated && secret.Name == dep.Secret:
				generated = append(generated, k.Key)
			case k.From == chart.Supplied:
				o.Details = append(o.Details, fmt.Sprintf("%s in %s comes from your reference %s.", k.Key, store(secret.Name), k.Ref))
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
	switch {
	case len(generated) > 0 && on == platform.Cluster:
		o.Details = append(o.Details, fmt.Sprintf("Differently generates %s once and keeps them in the Secret %s. Only the %s release reads that Secret.",
			strings.Join(generated, ", "), dep.Secret, words.name))
	case len(generated) > 0:
		o.Details = append(o.Details, fmt.Sprintf("Differently generates %s once and keeps them in %s.", strings.Join(generated, ", "), store(dep.Secret)))
	}
	if s.Values["redis.allowInsecureInternal"] == true && on == platform.Cluster {
		o.Details = append(o.Details, "Because Redis runs inside the cluster, the plan lets "+words.name+" connect to it without TLS on the cluster's private network.")
	}
	switch {
	case dep.PullSecret != "" && s.Registry != nil && on == platform.Cluster:
		o.Details = append(o.Details, fmt.Sprintf("The chart and its images are pulled with the registry sign-in from %s and %s, written as the image pull Secret %s.",
			s.Registry.Username, s.Registry.Password, dep.PullSecret))
	case dep.PullSecret != "" && s.Registry != nil:
		o.Details = append(o.Details, fmt.Sprintf("The chart and its images are pulled with the registry sign-in from %s and %s, kept in %s.",
			s.Registry.Username, s.Registry.Password, service.registry(m.Installation, s.Target, m.Targets[s.Target], stack)))
	}
	return o
}
