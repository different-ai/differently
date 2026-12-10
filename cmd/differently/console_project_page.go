package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
)

// The project page answers, for one project and one of its environments:
// what it is for, what deploying creates or reuses, whether it is running,
// what it costs, and what happened. An environment is a plan the console
// saved for the project. Every answer comes from the setup file, from a
// read-only look at the cluster, or from the record this file keeps beside
// the plan. What none of them can say is named, never guessed.

// pageCost is what one component adds to the monthly estimate.
type pageCost struct {
	Monthly  string `json:"monthly,omitempty"`
	Currency string `json:"currency,omitempty"`
	Quantity string `json:"quantity,omitempty"`
	Rate     string `json:"rate,omitempty"`
	Basis    string `json:"basis,omitempty"`
	// Included says why the component adds no charge of its own.
	Included string `json:"included,omitempty"`
	// Missing names the price that is not known.
	Missing string `json:"missing,omitempty"`
}

// pageState is an observed state in words, with the tone of its dot.
type pageState struct {
	Tone string `json:"tone"`
	Text string `json:"text"`
}

type planWorkload struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Ready   int    `json:"ready"`
	Desired int    `json:"desired"`
	// instance and app are the workload's standard labels.
	instance, app string
}

type pageComponent struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Group is apps, sandboxes, databases, caches or infrastructure.
	Group string `json:"group"`
	// Purpose is what the component does for this project.
	Purpose string `json:"purpose"`
	// Supply is create, shared or existing; SupplyText says it in words.
	Supply     string    `json:"supply"`
	SupplyText string    `json:"supplyText"`
	Where      string    `json:"where"`
	State      pageState `json:"state"`
	// Summary is how it is set up; Notes are shown on its card, Details
	// under How it is set up with the summary (planPart).
	Summary   string         `json:"summary"`
	Notes     []string       `json:"notes"`
	Details   []string       `json:"details"`
	Unknown   []string       `json:"unknown"`
	Cost      pageCost       `json:"cost"`
	Workloads []planWorkload `json:"workloads"`
}

// pageRevision is one revision of the release, as Helm records it, or on
// a container service the version its release record names.
type pageRevision struct {
	Revision    int       `json:"revision"`
	Version     string    `json:"version,omitempty"`
	Updated     time.Time `json:"updated,omitzero"`
	Status      string    `json:"status"`
	Chart       string    `json:"chart,omitempty"`
	AppVersion  string    `json:"appVersion,omitempty"`
	Description string    `json:"description,omitempty"`
	// update says the record names it an update of an earlier version.
	update bool
}

// lastObservation is the last look that got an answer.
type lastObservation struct {
	At         time.Time `json:"at"`
	Deployment string    `json:"deployment"`
	Ready      int       `json:"ready"`
	Desired    int       `json:"desired"`
	Revision   int       `json:"revision,omitempty"`
	Version    string    `json:"version,omitempty"`
}

type pageStatus struct {
	planObservation
	Headline pageState `json:"headline"`
	At       time.Time `json:"at"`
	// LastSeen is set when this look got no answer and an earlier one did.
	LastSeen *lastObservation `json:"lastSeen,omitempty"`
	Release  string           `json:"release"`
	// Latest is the newest revision; Running is the newest one Helm still
	// reports deployed, which stays the running release when a later one fails.
	Latest    *pageRevision  `json:"latest,omitempty"`
	Running   *pageRevision  `json:"running,omitempty"`
	Revisions []pageRevision `json:"revisions"`
	// runtime is installed or absent, when the plan puts a sandbox runtime
	// on the cluster and the cluster said which.
	runtime string
}

type costTotal struct {
	Monthly  string `json:"monthly"`
	Currency string `json:"currency"`
	// Missing names each component with no price: the total is a subtotal.
	Missing []string `json:"missing"`
}

type costRow struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Proposed pageCost  `json:"proposed"`
	Deployed *pageCost `json:"deployed,omitempty"`
	// Delta is the signed monthly difference, proposed minus deployed.
	Delta string `json:"delta,omitempty"`
	// Change says what changed in the plan for this component.
	Change string `json:"change,omitempty"`
}

type costAlternative struct {
	Cloud  string `json:"cloud"`
	Title  string `json:"title"`
	Region string `json:"region"`
	// RunsOn says what runs the plan on that cloud: a new cluster, or its
	// container service.
	RunsOn  string    `json:"runsOn"`
	Current bool      `json:"current,omitempty"`
	Total   costTotal `json:"total"`
	Rows    []costRow `json:"rows"`
}

type pageCosts struct {
	Proposed costTotal `json:"proposed"`
	// Deployed is the estimate of the plan as it was saved when the running
	// release was first seen deployed. Nil when nothing is running.
	Deployed     *costTotal        `json:"deployed,omitempty"`
	DeployedNote string            `json:"deployedNote"`
	Difference   string            `json:"difference,omitempty"`
	Rows         []costRow         `json:"rows"`
	Alternatives []costAlternative `json:"alternatives"`
	Note         string            `json:"note"`
}

// pageEnvironment is where the project runs: one plan, one place.
type pageEnvironment struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Where    string `json:"where"`
	Provider string `json:"provider"`
	File     string `json:"file"`
	Next     string `json:"next"`
	Preset   string `json:"preset,omitempty"`
	// Line says where it runs in one line, and whether it is deployed there.
	Line string `json:"line,omitempty"`
	// Locked is true once anything exists there: moving it is a new project.
	Locked    bool   `json:"locked"`
	LockedWhy string `json:"lockedWhy,omitempty"`
	Cloud     string `json:"cloud,omitempty"`
	Account   string `json:"account,omitempty"`
	Location  string `json:"location,omitempty"`
	Cluster   string `json:"cluster,omitempty"`
	Context   string `json:"context,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}

type projectPage struct {
	Environment *pageEnvironment `json:"environment,omitempty"`
	// Others are plans saved for the project before a project had one
	// environment. The page does not read them.
	Others  []pageEnvironment `json:"others"`
	Pending *pagePending      `json:"pending,omitempty"`
	// Run is the latest apply of this environment's setup file from this
	// console, while it runs and after.
	Run *consoleStackRun `json:"run,omitempty"`
	// Summary says what the project is for, from the setup file.
	Summary string `json:"summary,omitempty"`
	// RunsOn is where the project's stack runs and why, in plain words.
	// Nil for a plan with no stack in its setup file.
	RunsOn     *pageRunsOn     `json:"runsOn,omitempty"`
	Components []pageComponent `json:"components"`
	Status     *pageStatus     `json:"status,omitempty"`
	Costs      *pageCosts      `json:"costs,omitempty"`
	Activity   []activityEvent `json:"activity"`
}

// --- What the plan deploys.

var supplyWords = map[string]string{
	"create":   "Creates it",
	"shared":   "Runs it on the cluster's nodes, which it shares",
	"existing": "Connects to one that already exists",
	"blocked":  "Cannot supply it where the stack runs",
}

func partPurpose(preset string, part planPart, on platform.Name) string {
	own := preset == "custom"
	switch {
	case part.ID == "app" && preset == practiceNotesPreset:
		return "The example's web app, which people open."
	case part.ID == "app":
		return "The web app people sign in to, and the API behind it."
	case part.ID == "service":
		return on.Title() + " runs the application's services, with no machines to look after."
	case part.ID == "compute" && on != "" && on != platform.Cluster:
		return "The machines the sandboxes run on."
	case part.ID == "compute":
		return "The machines everything in this plan runs on."
	case part.ID == "balancer", part.ID == "ingress":
		return "Puts the application on its public address and sends each request to the service it is for."
	case part.ID == "network":
		return "Gives the services private subnets, and a way out to the internet through its NAT gateway."
	case part.ID == "sandboxes":
		return "Runs the sandboxes this project starts for jobs."
	case part.Group == "caches" && own:
		return "A cache for your own application."
	case part.Group == "caches":
		return "The application's cache. It speeds requests up and holds nothing that cannot be rebuilt."
	case own:
		return "A database for your own application."
	case preset == practiceNotesPreset:
		return "Stores the notes people write."
	}
	return "Stores the application's data: accounts, workspaces and their history."
}

// planSummary says what the project is for, from the parts of its plan.
func planSummary(o *planOutline) string {
	if t, ok := sandboxTemplates[o.Template]; ok {
		return "This project runs " + t.Runs + ", as sandboxes on a cluster of its own."
	}
	var app, db, cache *planPart
	sandboxes := false
	for i := range o.Parts {
		part := &o.Parts[i]
		switch {
		case part.Off:
		case part.ID == "app":
			app = part
		case part.ID == "sandboxes":
			sandboxes = true
		case part.Group == "databases":
			db = part
		case part.Group == "caches":
			cache = part
		}
	}
	product := func(part *planPart) string {
		return strings.TrimSuffix(strings.TrimSuffix(part.Title, " database"), " cache")
	}
	words, known := planApps[o.Preset]
	if !known {
		words = planApps["openwork"]
	}
	var does []string
	if sandboxes && (app == nil || words.jobs) {
		does = append(does, "starts sandboxes for jobs")
	}
	if db != nil {
		does = append(does, "stores application data in "+product(db))
	}
	if cache != nil {
		does = append(does, "uses "+product(cache)+" as a cache")
	}
	join := func(items []string) string {
		if len(items) < 2 {
			return strings.Join(items, "")
		}
		return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
	}
	if app != nil {
		first := "This project runs " + words.purpose + "."
		if len(does) == 0 {
			return first
		}
		return first + " It " + join(does) + "."
	}
	var has []string
	if db != nil {
		has = append(has, "a "+db.Title)
	}
	if cache != nil {
		has = append(has, "a "+cache.Title)
	}
	if len(has) == 0 {
		return "This project's plan includes no services yet."
	}
	return "This project runs supporting services for your own application: " + join(has) + "."
}

// planNeeds are the needs the plan's stack asks for, by role, on the
// platform it runs on.
func planNeeds(file string, m *manifest.Manifest, on platform.Name) map[string]chart.NeedUse {
	out := map[string]chart.NeedUse{}
	name, s, ok := planStackIn(m)
	if !ok {
		return out
	}
	if d := planDescription(file, s); d != nil {
		for _, n := range d.Plan(name, s, on).Needs {
			out[n.Name] = n
		}
	}
	return out
}

func costOf(e *cloudEstimate) pageCost {
	return pageCost{Monthly: e.Monthly, Currency: e.Currency, Quantity: e.Quantity, Rate: e.Rate, Basis: e.Basis}
}

// partCost is what one part adds to the month on one cloud target, for a
// stack that runs on on. cloud is "" for a cluster the plan did not
// create. sizes is what the chart would run on each container service,
// nil where it is not known: a charge nothing prices is named as missing,
// never guessed.
func partCost(m *manifest.Manifest, p environmentPlan, part planPart, t infraTarget, infra infraFile, needsByRole map[string]chart.NeedUse, on platform.Name, sizes stackSizes) pageCost {
	service := on != "" && on != platform.Cluster
	switch {
	case part.ID == "service" && planFor(on).estimate(sizes) != nil:
		return costOf(planFor(on).estimate(sizes))
	case part.ID == "service":
		return pageCost{Missing: planFor(on).taskCost}
	case part.ID == "network":
		return costOf(natEstimate())
	case service && part.ID == "sandboxes":
		return pageCost{Included: "It adds no charge of its own. It runs on the sandbox cluster's nodes, counted once under Sandbox cluster."}
	case part.ID == "balancer" && part.Supply == "existing":
		return pageCost{Included: "It creates no load balancer. The rules go on yours, which you already pay for."}
	case part.ID == "balancer" && planFor(on).balancer != nil:
		return costOf(planFor(on).balancer())
	case part.ID == "ingress":
		return pageCost{Included: "It adds no charge of its own. The requests it serves are billed with the apps, under Compute."}
	case service && part.ID == "app":
		return pageCost{Included: "It adds no charge of its own. What its services use is counted under Compute."}
	case part.Supply == "blocked":
		return pageCost{Included: "It adds nothing, because apply refuses it where the stack runs, as asked."}
	case part.ID == "compute" && part.Supply == "create":
		if e := infra.clusterEstimate(t); e != nil {
			return costOf(e)
		}
		return pageCost{Missing: "the hourly rate of " + infra.machineType(t) + " nodes"}
	case part.ID == "compute":
		return pageCost{Included: "It adds nothing, because the cluster already exists and this plan creates no nodes."}
	case part.ID == "app" || part.ID == "sandboxes":
		return pageCost{Included: "It adds no charge of its own. It runs on the cluster's nodes, counted once under Compute."}
	case part.Supply == "existing":
		return pageCost{Included: "It adds nothing, because you already run it. Its bill is outside this plan."}
	case part.Supply == "shared" && part.Kind == "redis":
		return pageCost{Included: "It adds no charge of its own. It runs on the cluster's nodes, counted once under Compute."}
	case part.Supply == "shared":
		if e := databaseVolumeEstimate(t.Cloud); e != nil {
			return costOf(e)
		}
		return pageCost{Missing: "the price of a 10 GiB volume on this cluster's storage class"}
	}
	// A managed service.
	if name, s, ok := planStackIn(m); ok && t.Cloud != "" {
		n := needsByRole[part.ID]
		ask, set := s.Needs[part.ID]
		settings := &ask
		// Sizes chosen for one cloud do not name a class on another.
		if !set || m.Targets[s.Target].Cloud != t.Cloud {
			settings = nil
		}
		item, err := resolveManagedOn(m.Installation, name, s, needs.Target{Name: s.Target, Cloud: t.Cloud, Account: t.Account, Location: t.Location},
			chart.NeedUse{Name: part.ID, Type: n.Type, Version: n.Version}, settings)
		if err == nil {
			if e := managedServiceEstimate(t.Cloud, item); e != nil {
				return costOf(e)
			}
		}
	}
	return pageCost{Missing: "the rate of the managed " + strings.ToLower(part.Title) + " on " + cloudTitles[t.Cloud]}
}

// planTarget is the cloud target the plan creates its cluster on, when it
// creates one.
func planTarget(m *manifest.Manifest, p environmentPlan) (infraFile, infraTarget) {
	infra, err := infraFromManifest(m)
	if err != nil || p.Target == "" {
		return infra, infraTarget{}
	}
	for _, t := range infra.Targets {
		if t.Name == p.Target {
			return infra, t
		}
	}
	return infra, infraTarget{}
}

func total(rows []costRow, pick func(costRow) *pageCost) costTotal {
	out := costTotal{Currency: "USD", Missing: []string{}}
	sum := 0.0
	for _, r := range rows {
		c := pick(r)
		if c == nil {
			continue
		}
		if c.Missing != "" {
			out.Missing = append(out.Missing, r.Title)
			continue
		}
		v, _ := strconv.ParseFloat(c.Monthly, 64)
		sum += v
	}
	out.Monthly = fmt.Sprintf("%.2f", sum)
	return out
}

func signed(v float64) string {
	if v > -0.005 && v < 0.005 {
		return ""
	}
	if v > 0 {
		return fmt.Sprintf("+%.2f", v)
	}
	return fmt.Sprintf("−%.2f", -v)
}

// --- What the cluster says.

func planRelease(p environmentPlan) (release, stack string) {
	if p.stack != "" {
		return p.stack, p.stack
	}
	switch p.Preset {
	case "custom":
		return "environment-services", p.Namespace
	case "sandboxes":
		// A sandbox template deploys no application: there is no release.
		return "", ""
	case practiceNotesPreset:
		return practiceNotesPreset, practiceNotesPreset
	}
	// Stacks deploys a stack as a Helm release of the stack's own name.
	return "openwork", "openwork"
}

// planStackIn is the stack of a setup file the console planned from a
// template that deploys one: OpenWork's, or in a practice run the notes
// example's.
func planStackIn(m *manifest.Manifest) (name string, s chart.Stack, ok bool) {
	if s, ok := m.Stacks["openwork"]; ok {
		return "openwork", s, true
	}
	if s, ok := m.Stacks[practiceNotesPreset]; ok && practiceRun != nil {
		return practiceNotesPreset, s, true
	}
	return "", chart.Stack{}, false
}

// planWorkloads reads the replicas of the release's workloads and of the
// services Differently runs beside it. ok is false when none could be read.
func planWorkloads(ctx context.Context, p environmentPlan) (out []planWorkload, ok bool) {
	release, stack := planRelease(p)
	seen := map[string]bool{}
	for _, sel := range []string{"app.kubernetes.io/instance=" + release, "differently.dev/stack=" + stack} {
		data, err := toolRun(ctx, "kubectl", "--context", p.Context, "-n", p.Namespace, "get", "deployments,statefulsets", "-l", sel, "-o", "json")
		var list struct {
			Items []struct {
				Kind     string
				Metadata struct {
					Name   string
					Labels map[string]string
				}
				Spec   struct{ Replicas *int }
				Status struct{ ReadyReplicas int }
			}
		}
		if err != nil || json.Unmarshal([]byte(data), &list) != nil || list.Items == nil {
			continue
		}
		ok = true
		for _, item := range list.Items {
			if key := item.Kind + "/" + item.Metadata.Name; item.Spec.Replicas != nil && !seen[key] {
				seen[key] = true
				out = append(out, planWorkload{Kind: item.Kind, Name: item.Metadata.Name, Desired: *item.Spec.Replicas,
					Ready:    min(item.Status.ReadyReplicas, *item.Spec.Replicas),
					instance: item.Metadata.Labels["app.kubernetes.io/instance"], app: item.Metadata.Labels["app.kubernetes.io/name"]})
			}
		}
	}
	return out, ok
}

// workloadPart is the part of the plan a workload belongs to: a service
// Differently runs in the cluster, else the application.
func workloadPart(w planWorkload, parts []planPart, stack string) string {
	app := ""
	for _, part := range parts {
		if part.ID == "app" {
			app = "app"
		}
		// A service the plan no longer runs in the cluster may still be there.
		if part.Kind == "" {
			continue
		}
		own := stack + "-" + part.ID
		if w.instance == own || w.Name == own || w.app == part.Kind || w.Name == part.Kind || strings.HasSuffix(w.Name, "-"+part.Kind) {
			return part.ID
		}
	}
	return app
}

func helmHistory(ctx context.Context, p environmentPlan) []pageRevision {
	release, _ := planRelease(p)
	data, err := toolRun(ctx, "helm", "history", release, "--kube-context", p.Context, "--namespace", p.Namespace, "--max", "20", "-o", "json")
	var rows []struct {
		Revision    int    `json:"revision"`
		Updated     string `json:"updated"`
		Status      string `json:"status"`
		Chart       string `json:"chart"`
		AppVersion  string `json:"app_version"`
		Description string `json:"description"`
	}
	if err != nil || json.Unmarshal([]byte(data), &rows) != nil {
		return nil
	}
	out := make([]pageRevision, 0, len(rows))
	for _, r := range rows {
		at, _ := time.Parse(time.RFC3339Nano, r.Updated)
		out = append(out, pageRevision{Revision: r.Revision, Updated: at, Status: r.Status, Chart: r.Chart, AppVersion: r.AppVersion, Description: r.Description})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Revision > out[j].Revision })
	return out
}

const planObservedFile = ".differently-observed.json"

func readLastObservation(file string) *lastObservation {
	var last lastObservation
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), planObservedFile))
	if err != nil || json.Unmarshal(data, &last) != nil || last.At.IsZero() {
		return nil
	}
	return &last
}

func whyUnknown(p environmentPlan, o planObservation) string {
	where := "The cluster"
	if p.Cloud != "" {
		where = cloudTitles[p.Cloud]
	}
	switch {
	case o.Reason == "platform":
		return "Not read, because this stack runs on " + o.Platform + ", which this page does not read yet."
	case o.Reason == "no-tools" && o.Platform != "":
		return "Couldn't check, because " + containerReads[outlinePlatform(p)].toolTitle + " is needed on this machine to read " + o.Platform + "."
	case o.Reason == "no-tools":
		return "Couldn't check, because kubectl and helm are needed on this machine to read the cluster."
	case o.Reason == "no-context" && p.Cloud != "":
		return "Not deployed. This machine has no connection to the planned cluster yet."
	case o.Reason == "no-context":
		return "Couldn't check, because kubectl has no context named " + p.Context + " on this machine."
	case o.SignIn != "" && o.Platform != "":
		return "Couldn't check. Sign in to " + cloudTitles[o.SignIn] + " to read " + o.Platform + "."
	case o.SignIn != "":
		return "Couldn't check. Sign in to " + cloudTitles[o.SignIn] + " to read this cluster."
	}
	return "Couldn't check, because " + where + " did not answer."
}

func (a *localConsole) observeProjectPlan(ctx context.Context, p environmentPlan) (pageStatus, []planWorkload) {
	o, workloads := observePlanDetail(ctx, p)
	release, _ := planRelease(p)
	st := pageStatus{planObservation: o, At: time.Now().UTC(), Release: release, Revisions: []pageRevision{}}
	if o.Deployment == "unknown" {
		st.LastSeen = readLastObservation(p.File)
		tone := "warn"
		if o.Reason == "no-context" && p.Cloud != "" || o.Reason == "platform" {
			tone = "idle"
		}
		st.Headline = pageState{tone, whyUnknown(p, o)}
		return st, nil
	}
	switch {
	case o.read != nil:
		st.Revisions = []pageRevision{o.read.latest}
		st.Latest, st.Running = &st.Revisions[0], o.read.running
		if o.read.latest.Status == "deployed" {
			st.Running = st.Latest
		}
	case o.Deployment != "none":
		hctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if revisions := helmHistory(hctx, p); revisions != nil {
			st.Revisions = revisions
		}
	}
	if p.Outline != nil && slices.ContainsFunc(p.Outline.Parts, func(part planPart) bool { return part.ID == "sandboxes" && !part.Off }) {
		// The runtime answers by its Service. A cluster that says no such
		// Service has none; an error of another kind says nothing.
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, err := toolRun(rctx, "kubectl", "--context", p.Context, "-n", openSandboxSystem, "get", "service", "--ignore-not-found", "-o", "name")
		cancel()
		switch {
		case err != nil:
		case strings.Contains(out, "opensandbox-server"):
			st.runtime = "installed"
		default:
			st.runtime = "absent"
		}
	}
	if o.read == nil && len(st.Revisions) > 0 {
		st.Latest = &st.Revisions[0]
		for i := range st.Revisions {
			if st.Revisions[i].Status == "deployed" {
				st.Running = &st.Revisions[i]
				break
			}
		}
	}
	ready, _ := readyWords(o)
	switch {
	case p.Preset == "sandboxes" && st.runtime == "installed":
		st.Headline = pageState{"good", "The sandbox runtime is installed on the cluster. No sandbox runs there until it is connected to Differently as a pool."}
	case p.Preset == "sandboxes" && st.runtime == "absent":
		st.Headline = pageState{"idle", "The cluster is reachable. The sandbox runtime is not installed on it."}
	case p.Preset == "sandboxes":
		st.Headline = pageState{"warn", "The cluster is reachable, but the sandbox runtime could not be read."}
	case o.Deployment == "none":
		st.Headline = pageState{"idle", "Not deployed. Nothing from this plan is running."}
	case o.Deployment == "failed" && st.Running != nil && st.Latest != nil && st.Latest.Revision == 0 && st.Latest.Version == st.Running.Version:
		st.Headline = pageState{"bad", st.Latest.Description + " " + strings.ToUpper(ready[:1]) + ready[1:] + "."}
	case o.Deployment == "failed" && st.Running != nil && st.Latest != nil:
		st.Headline = pageState{"bad", fmt.Sprintf("Update failed at %s. %s is still the running release: %s.", releaseName(*st.Latest), releaseTitle(*st.Running), ready)}
	case o.Deployment == "failed" && o.read != nil:
		st.Headline = pageState{"bad", "Deployment failed: " + st.Latest.Description}
	case o.Deployment == "failed":
		st.Headline = pageState{"bad", "Deployment failed: Helm reports a failed release and no earlier one to fall back on."}
	default:
		st.Headline = runningHeadline(o, st.Running)
	}
	last := lastObservation{At: st.At, Deployment: o.Deployment, Ready: o.Ready, Desired: o.Desired}
	if st.Latest != nil {
		last.Revision, last.Version = st.Latest.Revision, st.Latest.Version
	}
	if data, err := json.Marshal(last); err == nil {
		_ = os.WriteFile(filepath.Join(filepath.Dir(p.File), planObservedFile), data, 0o600)
	}
	return st, workloads
}

// readyWords are the counts a headline gives, "2 of 2 replicas ready", and
// what it says could not be read when they could not be.
func readyWords(o planObservation) (ready, what string) {
	unit, what := "replicas ready", "its services' replicas"
	if o.Unit != "" {
		unit, what = o.Unit, "its services"
	}
	return fmt.Sprintf("%d of %d %s", o.Ready, o.Desired, unit), what
}

// runningHeadline is the headline of a release that is deployed or being
// deployed. running is the release that serves, when it is known.
func runningHeadline(o planObservation, running *pageRevision) pageState {
	ready, what := readyWords(o)
	switch {
	case o.Deployment == "in-progress":
		return pageState{"wait", "A deployment is in progress."}
	case !o.Workloads:
		return pageState{"warn", "Deployed, but " + what + " could not be read."}
	case o.Desired == 0:
		return pageState{"idle", "Deployed and scaled to zero."}
	case o.Ready == o.Desired && o.read != nil && running != nil:
		return pageState{"good", fmt.Sprintf("Running %s: %s.", releaseName(*running), ready)}
	case o.Ready == o.Desired:
		return pageState{"good", "Running: " + ready + "."}
	}
	return pageState{"warn", "Deployed, not fully running: " + ready + "."}
}

// partState is the observed state of one component.
func partState(p environmentPlan, part planPart, st pageStatus, own []planWorkload) pageState {
	o := st.planObservation
	notRead := pageState{"idle", "Not checked, because the cluster could not be read."}
	if outlinePlatform(p) != platform.Cluster {
		// On a container service only the application's services are
		// read. Nothing else there is shown as running or missing: the
		// status says what was read once, and a part says only what is true
		// of it alone.
		switch {
		case part.Supply == "existing" && part.Kind != "":
			return pageState{"idle", "Not observed, because it is outside this plan."}
		case part.Supply == "blocked":
			return pageState{"warn", "Cannot run where the stack runs, as asked"}
		case part.ID == "app" && o.Unit != "":
			return servicePartState(containerReads[outlinePlatform(p)], o, own)
		}
		return pageState{}
	}
	switch {
	case part.ID == "compute":
		switch {
		case o.Deployment != "unknown":
			return pageState{"good", "Cluster reachable from this machine"}
		case o.Reason == "no-context" && part.Supply == "create":
			return pageState{"idle", "Not created yet"}
		}
		return notRead
	case part.Supply == "existing":
		return pageState{"idle", "Not observed, because it is outside this plan."}
	case part.Supply == "create" && part.Kind != "" && len(own) > 0:
		return pageState{"warn", "The in-cluster one is still running. The managed service this plan asks for is not observed"}
	case part.Supply == "create" && part.Kind != "":
		return pageState{"idle", "Not observed, because this page reads the cluster, not the managed service."}
	case part.ID == "sandboxes":
		switch {
		case o.Deployment == "unknown" && o.Reason == "no-context":
			return pageState{"idle", "Not installed, because the cluster does not exist yet."}
		case o.Deployment == "unknown":
			return notRead
		case st.runtime == "installed":
			return pageState{"good", "Runtime installed on the cluster"}
		case st.runtime == "absent":
			return pageState{"idle", "Runtime not installed on the cluster"}
		}
		return pageState{"idle", "Runtime not read"}
	case o.Deployment == "unknown" && o.Reason == "no-context" && p.Cloud != "":
		return pageState{"idle", "Not deployed"}
	case o.Deployment == "unknown":
		return notRead
	case o.Deployment == "none":
		return pageState{"idle", "Not deployed"}
	case len(own) == 0 && !o.Workloads:
		return pageState{"warn", "Deployed, replicas not read"}
	case len(own) == 0:
		return pageState{"warn", "No workload found in the cluster"}
	}
	ready, desired := 0, 0
	for _, w := range own {
		ready, desired = ready+w.Ready, desired+w.Desired
	}
	text := fmt.Sprintf("%d of %d replicas ready", ready, desired)
	switch {
	case desired == 0:
		return pageState{"idle", "Scaled to zero"}
	case ready == desired:
		return pageState{"good", "Running · " + text}
	}
	return pageState{"warn", "Not ready · " + text}
}

// --- The record kept beside the plan.

const planActivityFile = ".differently-activity.jsonl"

type snapshotPart struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	State string   `json:"state"`
	Cost  pageCost `json:"cost"`
}

type activityChange struct {
	Title string `json:"title"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	// MonthlyFrom and MonthlyTo are the component's monthly estimates.
	MonthlyFrom string `json:"monthlyFrom,omitempty"`
	MonthlyTo   string `json:"monthlyTo,omitempty"`
	Delta       string `json:"delta,omitempty"`
}

// activityEvent is one line of the timeline. Source says who reported it:
// the setup file on this machine, or Helm in the cluster.
type activityEvent struct {
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"` // plan, deployment or removal
	Source   string    `json:"source"`
	Title    string    `json:"title"`
	Detail   string    `json:"detail,omitempty"`
	Revision int       `json:"revision,omitempty"`
	// Version names a deployment on a container service, which numbers none.
	Version string           `json:"version,omitempty"`
	Outcome string           `json:"outcome,omitempty"` // deployed, failed or in-progress
	Changes []activityChange `json:"changes,omitempty"`
	// Parts is the plan as it stood: at a plan event, and when a deployment
	// was first seen.
	Parts []snapshotPart `json:"parts,omitempty"`
	// Settings are the setup file's settings when the event was recorded.
	Settings map[string]string `json:"settings,omitempty"`
}

func readActivity(file string) []activityEvent {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), planActivityFile))
	if err != nil {
		return nil
	}
	var out []activityEvent
	for _, line := range strings.Split(string(data), "\n") {
		var e activityEvent
		if strings.TrimSpace(line) != "" && json.Unmarshal([]byte(line), &e) == nil && !e.At.IsZero() {
			out = append(out, e)
		}
	}
	return out
}

func appendActivity(file string, events []activityEvent) {
	if len(events) == 0 {
		return
	}
	f, err := os.OpenFile(filepath.Join(filepath.Dir(file), planActivityFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	for _, e := range events {
		if line, err := json.Marshal(e); err == nil {
			_, _ = f.Write(append(line, '\n'))
		}
	}
}

// partOff says a part of a plan is one the plan leaves out.
func partOff(part snapshotPart) bool {
	return part.State == "Off" || part.State == "Not in this plan"
}

func planChanges(before, after []snapshotPart) []activityChange {
	var out []activityChange
	old := map[string]snapshotPart{}
	for _, part := range before {
		old[part.ID] = part
	}
	for _, part := range after {
		was, had := old[part.ID]
		delete(old, part.ID)
		if had && was.State == part.State && was.Cost.Monthly == part.Cost.Monthly {
			continue
		}
		// A part the plan never had and still leaves out changed nothing.
		if !had && partOff(part) {
			continue
		}
		c := activityChange{Title: part.Title, From: was.State, To: part.State, MonthlyFrom: was.Cost.Monthly, MonthlyTo: part.Cost.Monthly}
		if !had {
			c.From = "Not in the plan"
		}
		a, _ := strconv.ParseFloat(was.Cost.Monthly, 64)
		b, _ := strconv.ParseFloat(part.Cost.Monthly, 64)
		c.Delta = signed(b - a)
		out = append(out, c)
	}
	for _, part := range before {
		if was, gone := old[part.ID]; gone && !partOff(was) {
			a, _ := strconv.ParseFloat(was.Cost.Monthly, 64)
			out = append(out, activityChange{Title: was.Title, From: was.State, To: "Removed from the plan", MonthlyFrom: was.Cost.Monthly, Delta: signed(-a)})
		}
	}
	return out
}

func helmOutcome(status string) string {
	switch {
	case status == "deployed" || status == "superseded":
		return "deployed"
	case status == "failed":
		return "failed"
	case strings.HasPrefix(status, "pending"):
		return "in-progress"
	}
	return ""
}

// recordActivity adds what is new since the last look: a plan that differs
// from the one last recorded, revisions Helm has that the record does not,
// and a release that is gone. It returns the whole record, oldest first.
func (a *localConsole) recordActivity(p environmentPlan, parts []snapshotPart, settings map[string]string, st pageStatus) []activityEvent {
	a.activityMu.Lock()
	defer a.activityMu.Unlock()
	events := readActivity(p.File)
	var add []activityEvent
	now := time.Now().UTC()
	// Each event keeps the time its source gives it: the file's for a plan,
	// Helm's for a revision. The page puts them in that order.
	at := func(t time.Time) time.Time {
		if t.IsZero() || t.After(now) {
			return now
		}
		return t.UTC()
	}
	saved := now
	for _, name := range []string{manifest.FileName, "stack.yaml"} {
		if fi, err := os.Stat(filepath.Join(filepath.Dir(p.File), name)); err == nil && (saved.Equal(now) || fi.ModTime().After(saved)) {
			saved = fi.ModTime()
		}
	}
	// lastSeen is the newest deployment since the release was last removed.
	var lastPlan, lastDeployed, lastSeen *activityEvent
	deployments := map[string]bool{}
	released := false
	for i, e := range events {
		switch e.Kind {
		case "plan":
			lastPlan = &events[i]
		case "deployment":
			deployments[deploymentKey(e.Revision, e.Version, e.Outcome, e.At)] = true
			if e.Outcome == "deployed" {
				lastDeployed = &events[i]
			}
			released, lastSeen = true, &events[i]
		case "removal":
			released, lastSeen = false, nil
		}
	}
	where := ""
	if p.Outline != nil {
		where = p.Outline.Title + " · " + p.Outline.Where
	}
	switch {
	case lastPlan == nil:
		add = append(add, activityEvent{At: at(saved), Kind: "plan", Source: "Setup file", Title: "Plan saved", Detail: where, Parts: parts, Settings: settings})
	default:
		if changes := updateChanges(lastPlan, parts, settings); len(changes) > 0 {
			add = append(add, activityEvent{At: at(saved), Kind: "plan", Source: "Setup file", Title: "Plan changed", Changes: changes, Parts: parts, Settings: settings})
		}
	}
	source := "Helm"
	if cs, ok := containerReads[outlinePlatform(p)]; ok {
		source = cs.source
	}
	// Oldest first, so the record reads in the order things happened.
	for i := len(st.Revisions) - 1; i >= 0; i-- {
		r := st.Revisions[i]
		outcome := helmOutcome(r.Status)
		// A release record's time is apply's own, kept as written: it
		// tells apart two deployments of one version. A record with no
		// time is new when it differs from the last deployment seen, and
		// is dated when this machine first saw it.
		when := at(r.Updated)
		timeless := r.Revision == 0 && r.Updated.IsZero()
		if r.Revision == 0 && !timeless {
			when = r.Updated.UTC()
		}
		switch {
		case outcome == "":
			continue
		case timeless && lastSeen != nil && lastSeen.Version == r.Version && lastSeen.Outcome == outcome:
			continue
		case !timeless && deployments[deploymentKey(r.Revision, r.Version, outcome, when)]:
			continue
		}
		title := map[string]string{"deployed": "Deployed", "failed": "Deployment failed", "in-progress": "Deployment started"}[outcome]
		if r.Revision > 1 || r.update || r.Revision == 0 && released {
			title = map[string]string{"deployed": "Updated", "failed": "Update failed", "in-progress": "Update started"}[outcome]
		}
		// What this revision changed: the plan as first seen with it, against
		// the plan of the last revision that deployed.
		var changes []activityChange
		if lastDeployed != nil {
			changes = updateChanges(lastDeployed, parts, settings)
		}
		add = append(add, activityEvent{At: when, Kind: "deployment", Source: source, Title: title + " · " + releaseName(r),
			Detail: r.Description, Revision: r.Revision, Version: r.Version, Outcome: outcome, Changes: changes, Parts: parts, Settings: settings})
		if outcome == "deployed" {
			lastDeployed = &add[len(add)-1]
		}
		released, lastSeen = true, &add[len(add)-1]
	}
	switch {
	case !released || st.Deployment != "none":
	case source == "Helm":
		add = append(add, activityEvent{At: now, Kind: "removal", Source: source, Title: "Release removed",
			Detail: "Helm no longer lists the release " + st.Release + " in the namespace " + p.Namespace + "."})
	default:
		add = append(add, activityEvent{At: now, Kind: "removal", Source: source, Title: "Release removed",
			Detail: "Nothing of the stack is deployed on " + source + " any more."})
	}
	appendActivity(p.File, add)
	return append(events, add...)
}

// byTime puts the record in the order things happened.
func byTime(events []activityEvent) []activityEvent {
	out := slices.Clone(events)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// --- The page.

func (a *localConsole) projectPlans(ctx context.Context, project string) []savedPlan {
	var out []savedPlan
	for _, plan := range a.planList(ctx).Plans {
		if plan.Owned && plan.Project != nil && plan.Project.ProjectID == project {
			out = append(out, plan)
		}
	}
	return out
}

func (a *localConsole) projectPage(ctx context.Context, project string) projectPage {
	page := projectPage{Others: []pageEnvironment{}, Components: []pageComponent{}, Activity: []activityEvent{}}
	selected, others := a.projectEnvironment(ctx, project)
	for _, plan := range others {
		page.Others = append(page.Others, environmentOf(plan))
	}
	if selected == nil || selected.Outline == nil {
		return page
	}
	p := selected.environmentPlan
	m, err := manifest.Load(p.File)
	if err != nil {
		env := environmentOf(*selected)
		page.Environment = &env
		return page
	}
	_, stack := planRelease(p)
	page.RunsOn = runsOnFact(ctx, m, p.File, stack)
	// A list describes the plan from the file alone (filePlatform). Here
	// the rules have asked the cloud, so the plan is described, priced and
	// read where they put the stack.
	on := pagePlatform(page.RunsOn)
	if p.Outline.Platform != on {
		p.Outline = outlinePlan(p, m, on)
		selected.Outline = p.Outline
	}
	env := environmentOf(*selected)
	page.Environment = &env
	page.Summary = planSummary(p.Outline)
	// Kubernetes words (namespace, cluster) only when it runs on one.
	onCluster := page.RunsOn == nil || page.RunsOn.Kubernetes
	infra, target := planTarget(m, p)
	needsByRole := planNeeds(p.File, m, on)
	st, workloads := a.observeProjectPlan(ctx, p)
	byPart := map[string][]planWorkload{}
	for _, w := range workloads {
		if id := workloadPart(w, p.Outline.Parts, stack); id != "" {
			byPart[id] = append(byPart[id], w)
		}
	}
	// What a container service would run is read only when the plan, or
	// the same plan on that service's cloud, runs there: it renders the
	// chart.
	var sizes stackSizes
	runsOn := func(service platform.Name, cloud string) bool {
		return on == service || (target.Cloud != "" && alternativePlatform(on, cloud) == service)
	}
	if runsOn(platform.ECS, "aws") {
		sizes.ecs = ecsTasksOf(a, ctx, p.File, m, stack)
	}
	if runsOn(platform.CloudRun, "gcp") {
		sizes.run = cloudRunSizesOf(a, ctx, p.File, m, stack)
	}
	if runsOn(platform.ContainerApps, "azure") {
		sizes.apps = containerAppsSizesOf(a, ctx, p.File, m, stack)
	}
	var snapshot []snapshotPart
	var rows []costRow
	for _, part := range p.Outline.Parts {
		cost := pageCost{}
		if !part.Off {
			cost = partCost(m, p, part, target, infra, needsByRole, on, sizes)
		}
		snapshot = append(snapshot, snapshotPart{ID: part.ID, Title: part.Title, State: part.State, Cost: cost})
		if part.Off {
			continue
		}
		where := p.Outline.Where
		switch {
		case part.Supply == "existing" && part.Kind != "":
			where = "Outside this plan"
		case part.Supply == "create" && part.Kind != "":
			where += " · managed service"
		case part.ID != "compute" && part.ID != "sandboxes" && onCluster:
			where += " · namespace " + p.Namespace
		}
		own := byPart[part.ID]
		if own == nil {
			own = []planWorkload{}
		}
		c := pageComponent{ID: part.ID, Title: part.Title, Group: part.Group, Purpose: partPurpose(p.Preset, part, on),
			Supply: part.Supply, SupplyText: supplyWords[part.Supply], Where: where, State: partState(p, part, st, own),
			Summary: part.Summary, Notes: part.Notes, Details: part.Details, Unknown: part.Unknown, Cost: cost, Workloads: own}
		for _, list := range []*[]string{&c.Notes, &c.Details, &c.Unknown} {
			if *list == nil {
				*list = []string{}
			}
		}
		if part.Supply == "create" && part.Group == "databases" {
			c.Unknown = append(c.Unknown, "Whether backups are kept. Read the managed service's settings under Configuration.")
		}
		page.Components = append(page.Components, c)
		rows = append(rows, costRow{ID: part.ID, Title: part.Title, Proposed: cost})
	}
	settings := planSettings(m, p)
	events := a.recordActivity(p, snapshot, settings, st)
	page.Status = &st
	env.Locked, env.LockedWhy = environmentLocked(p, st, events)
	env.Line = environmentLine(env, p, st, onCluster)

	costs := pageCosts{Rows: rows, Alternatives: []costAlternative{},
		Note: "Estimates use public on-demand reference rates for one reference region per cloud, 730 hours a month. Discounts, tax, network traffic and usage-based charges are not included."}
	if on != platform.Cluster && target.Cloud != "" {
		costs.Note += " " + unpricedNote(on, target.Cloud, planFor(on).unpriced(planFor(on).estimate(sizes) != nil))
	}
	costs.Proposed = total(rows, func(r costRow) *pageCost { return &r.Proposed })
	costs.DeployedNote = "Nothing from this plan is deployed, so nothing is being billed for it yet."
	switch {
	case st.Reason == "platform":
		costs.DeployedNote = "This page does not read " + st.Platform + " yet, so what is deployed there is not known."
	case st.Deployment == "unknown" && st.Platform != "":
		costs.DeployedNote = st.Platform + " could not be read, so what is deployed is not known."
	case st.Deployment == "unknown" && !(st.Reason == "no-context" && p.Cloud != ""):
		costs.DeployedNote = "The cluster could not be read, so what is deployed is not known."
	}
	if st.Running != nil {
		costs.DeployedNote = releaseTitle(*st.Running) + " is running, but this machine has no record of the plan it was deployed from."
		for i := len(events) - 1; i >= 0; i-- {
			e := events[i]
			if e.Kind != "deployment" || e.Outcome != "deployed" || !sameRelease(e, *st.Running) {
				continue
			}
			was := map[string]snapshotPart{}
			for _, part := range e.Parts {
				was[part.ID] = part
			}
			for j := range costs.Rows {
				row := &costs.Rows[j]
				if old, ok := was[row.ID]; ok && !partOff(old) {
					cost := old.Cost
					row.Deployed = &cost
					a, _ := strconv.ParseFloat(old.Cost.Monthly, 64)
					b, _ := strconv.ParseFloat(row.Proposed.Monthly, 64)
					row.Delta = signed(b - a)
					for _, part := range p.Outline.Parts {
						if part.ID == row.ID && part.State != old.State {
							row.Change = "Was " + old.State + ", now " + part.State
						}
					}
				} else {
					b, _ := strconv.ParseFloat(row.Proposed.Monthly, 64)
					row.Delta, row.Change = signed(b), "Added to the plan"
				}
			}
			deployed := total(costs.Rows, func(r costRow) *pageCost { return r.Deployed })
			costs.Deployed = &deployed
			a, _ := strconv.ParseFloat(deployed.Monthly, 64)
			b, _ := strconv.ParseFloat(costs.Proposed.Monthly, 64)
			costs.Difference = signed(b - a)
			costs.DeployedNote = fmt.Sprintf("The plan as it was saved when %s was first seen deployed, on %s.", releaseName(*st.Running), e.At.Format("2 Jan 2006"))
			break
		}
	}
	if target.Cloud != "" {
		for _, cloud := range []string{"gcp", "azure", "aws"} {
			t := target
			if cloud != target.Cloud {
				t = infraTarget{Name: target.Name, Cloud: cloud, Account: target.Account, Location: referenceClusterRates[cloud].region}
			}
			// The same plan elsewhere runs where the rules would put it
			// there: that cloud's container service once it is built, a
			// cluster otherwise.
			altOn, outline, altNeeds := on, p.Outline, needsByRole
			if cloud != target.Cloud {
				altOn = alternativePlatform(on, cloud)
			}
			if altOn != on {
				outline, altNeeds = outlinePlan(p, m, altOn), planNeeds(p.File, m, altOn)
			}
			alt := costAlternative{Cloud: cloud, Title: cloudTitles[cloud], Region: t.Location, Current: cloud == target.Cloud, Rows: []costRow{},
				RunsOn: alternativeWords(altOn, cloud)}
			for _, part := range outline.Parts {
				if !part.Off {
					alt.Rows = append(alt.Rows, costRow{ID: part.ID, Title: part.Title, Proposed: partCost(m, p, part, t, infra, altNeeds, altOn, sizes)})
				}
			}
			alt.Total = total(alt.Rows, func(r costRow) *pageCost { return &r.Proposed })
			costs.Alternatives = append(costs.Alternatives, alt)
		}
	}
	page.Costs = &costs
	page.Pending = pendingChanges(st, events, snapshot, settings, costs.Difference)
	page.Run = a.stacks.runFor(env.File)

	// Newest first, and without the plan snapshots the record keeps.
	ordered := byTime(events)
	for i := len(ordered) - 1; i >= 0 && len(page.Activity) < 100; i-- {
		e := ordered[i]
		e.Parts = nil
		page.Activity = append(page.Activity, e)
	}
	return page
}

// --- Evidence: recent events and logs, read on request and never kept.

type evidenceLine struct {
	At     time.Time `json:"at,omitzero"`
	Source string    `json:"source"`
	Level  string    `json:"level,omitempty"` // Warning or Normal, for an event
	Text   string    `json:"text"`
}

type pageEvidence struct {
	Title string `json:"title"`
	// Helm is what Helm recorded for the revision asked about.
	Helm   *pageRevision  `json:"helm,omitempty"`
	Events []evidenceLine `json:"events"`
	Logs   []evidenceLine `json:"logs"`
	// Unavailable says why nothing could be read now.
	Unavailable string           `json:"unavailable,omitempty"`
	LastSeen    *lastObservation `json:"lastSeen,omitempty"`
	// EventsNote and LogsNote say why one of the two is empty.
	EventsNote string `json:"eventsNote,omitempty"`
	LogsNote   string `json:"logsNote,omitempty"`
}

var logStamp = regexp.MustCompile(`^(\d{4}-\d\d-\d\dT[0-9:.]+(?:Z|[+-]\d\d:\d\d)) (.*)$`)

func (a *localConsole) planEvidence(ctx context.Context, p environmentPlan, component string, revision int) pageEvidence {
	ev := pageEvidence{Events: []evidenceLine{}, Logs: []evidenceLine{}}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if cs, ok := containerReads[outlinePlatform(p)]; ok {
		// Its services log to the cloud's own logging, which keeps their
		// events too.
		ev.Unavailable = "Not read, because the logs of a stack on " + cs.source + " are in " + cs.monitoring + ", which this page does not read yet."
		return ev
	}
	st, workloads := a.observeProjectPlan(ctx, p)
	if st.Deployment == "unknown" {
		ev.Unavailable, ev.LastSeen = whyUnknown(p, st.planObservation), st.LastSeen
		return ev
	}
	_, stack := planRelease(p)
	parts := []planPart{}
	if p.Outline != nil {
		parts = p.Outline.Parts
	}
	var want []planWorkload
	if revision > 0 {
		ev.Title = fmt.Sprintf("Revision %d", revision)
		for i := range st.Revisions {
			if st.Revisions[i].Revision == revision {
				ev.Helm = &st.Revisions[i]
			}
		}
		// A failed revision points at the workloads that are not ready.
		for _, w := range workloads {
			if w.Ready < w.Desired {
				want = append(want, w)
			}
		}
		if len(want) == 0 {
			want = workloads
		}
	} else {
		for _, part := range parts {
			if part.ID == component {
				ev.Title = part.Title
			}
		}
		for _, w := range workloads {
			if workloadPart(w, parts, stack) == component {
				want = append(want, w)
			}
		}
	}
	if len(want) == 0 {
		ev.EventsNote = "No workload of this component was found in the namespace " + p.Namespace + ", so there are no events to show."
		ev.LogsNote = "No workload of this component is running, so there are no logs."
		return ev
	}
	data, err := toolRun(ctx, "kubectl", "--context", p.Context, "-n", p.Namespace, "get", "events", "-o", "json")
	var list struct {
		Items []struct {
			Type, Reason, Message string
			LastTimestamp         time.Time
			EventTime             time.Time
			InvolvedObject        struct{ Kind, Name string }
		}
	}
	if err != nil || json.Unmarshal([]byte(data), &list) != nil {
		ev.EventsNote = "Kubernetes events could not be read from the namespace " + p.Namespace + "."
	} else {
		for _, item := range list.Items {
			mine := false
			for _, w := range want {
				mine = mine || item.InvolvedObject.Name == w.Name || strings.HasPrefix(item.InvolvedObject.Name, w.Name+"-")
			}
			// A failed revision shows what went wrong, not every routine event.
			if !mine || revision > 0 && item.Type != "Warning" {
				continue
			}
			at := item.LastTimestamp
			if at.IsZero() {
				at = item.EventTime
			}
			ev.Events = append(ev.Events, evidenceLine{At: at, Level: item.Type, Text: item.Reason + ": " + item.Message,
				Source: "Kubernetes event · " + item.InvolvedObject.Kind + "/" + item.InvolvedObject.Name})
		}
		sort.SliceStable(ev.Events, func(i, j int) bool { return ev.Events[i].At.After(ev.Events[j].At) })
		if len(ev.Events) > 25 {
			ev.Events = ev.Events[:25]
		}
		if len(ev.Events) == 0 {
			ev.EventsNote = "Kubernetes holds no recent events for this. It keeps them for about an hour."
		}
	}
	for i, w := range want {
		if i == 2 {
			break
		}
		ref := strings.ToLower(w.Kind) + "/" + w.Name
		out, err := toolRun(ctx, "kubectl", "--context", p.Context, "-n", p.Namespace, "logs", ref, "--tail=30", "--timestamps", "--all-containers=true")
		if err != nil {
			ev.LogsNote = "Logs could not be read from " + ref + ": its pods may not have started a container yet."
			continue
		}
		for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			l := evidenceLine{Source: "Log · " + ref, Text: line}
			if match := logStamp.FindStringSubmatch(line); match != nil {
				l.At, _ = time.Parse(time.RFC3339Nano, match[1])
				l.Text = match[2]
			}
			ev.Logs = append(ev.Logs, l)
		}
	}
	if len(ev.Logs) == 0 && ev.LogsNote == "" {
		ev.LogsNote = "These workloads have written no log lines yet."
	}
	return ev
}

func (a *localConsole) projectPageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/projects/page", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		writeLocalJSON(w, a.projectPage(ctx, q.Get("project")))
	})
	// Only the project's own environment can be read: the file comes from
	// the server's own list.
	mux.HandleFunc("GET /local/projects/evidence", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		plan, _ := a.projectEnvironment(r.Context(), q.Get("project"))
		if plan == nil {
			refuseJSON(w, http.StatusNotFound, "this project has no environment saved on this machine. Refresh the project")
			return
		}
		revision, _ := strconv.Atoi(q.Get("revision"))
		writeLocalJSON(w, a.planEvidence(r.Context(), plan.environmentPlan, q.Get("component"), revision))
	})
	a.projectUpdateRoutes(mux)
}
