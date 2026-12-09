package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform/healthjob"
)

// The Health tab of a project's page answers one question for one
// environment: is what runs in the cluster healthy, under strain or failing,
// and which component or node is the cause. It reads what the cluster itself
// reports through standard kubectl, the same on every cloud:
//
//	kubectl top pods --containers    CPU and memory in use, per container
//	kubectl top nodes                CPU and memory in use, per node
//	kubectl get pods -o json         requests, limits, restarts, last stop
//	kubectl get nodes -o json        what a node can allocate, its conditions
//
// Nothing read here is stored. Only names, numbers, reasons and times leave
// this file: a pod's environment, arguments and image are never decoded.
// What it cannot tell (request latency, a managed database or cache) is
// named in the answer, never guessed.

// healthRules are the thresholds of the verdict, in one place. The words the
// page shows for them are built from the same numbers (healthRuleWords).
var healthRules = struct {
	// NearLimit is the percent of a container's CPU or memory limit at
	// which it counts as under strain.
	NearLimit int
	// NodeFull is the percent of what a node can allocate.
	NodeFull int
	// RestartLoop is how many restarts, the last one within Recent, make a
	// container one that keeps restarting.
	RestartLoop int
	// Recent is how far back a restart or an out-of-memory kill counts.
	Recent time.Duration
}{NearLimit: 90, NodeFull: 90, RestartLoop: 3, Recent: 24 * time.Hour}

func healthRuleWords() []string {
	r := healthRules
	hours := int(r.Recent.Hours())
	return []string{
		fmt.Sprintf("Failing: a container is in a restart loop now (Kubernetes reports CrashLoopBackOff), or has restarted %d or more times with the last restart in the last %d hours; or a component has none of its replicas ready.", r.RestartLoop, hours),
		fmt.Sprintf("Under strain: a container uses %d%% or more of its memory limit or its CPU limit; a container restarted or was killed for running out of memory in the last %d hours; a pod is waiting for a node; a component has fewer replicas ready than it asks for; a node uses %d%% or more of the CPU or memory it can allocate, reports memory, disk or process pressure, or is not ready.", r.NearLimit, hours, r.NodeFull),
		"Healthy: none of the above, and every number could be read. When a number is missing the verdict says which one, and is never Healthy.",
		"Kubernetes keeps only the last stop of each container. Restarts are counted since the container's pod started and dated by the last one.",
		"A container with no limit has no percentage, because nothing caps it but the node it runs on.",
	}
}

// healthMeasure is CPU or memory in use against what was asked for. Each
// value is in words; a value that is not known is absent and named.
type healthMeasure struct {
	Used    string `json:"used,omitempty"`
	Request string `json:"request,omitempty"`
	// Limit is a container's limit, or what a node can allocate.
	Limit string `json:"limit,omitempty"`
	// Percent is use against Limit, when both are known.
	Percent *int `json:"percent,omitempty"`
	// Peak is the highest percent of any one container of a component,
	// with the container it was read from.
	Peak   *int   `json:"peak,omitempty"`
	PeakAt string `json:"peakAt,omitempty"`
	// Unmeasured says why use is not known. Unset says which of request
	// and limit is not set.
	Unmeasured string `json:"unmeasured,omitempty"`
	Unset      string `json:"unset,omitempty"`

	used, request, limit int64
	measured             bool
}

type healthContainer struct {
	Pod       string        `json:"pod"`
	Container string        `json:"container"`
	Node      string        `json:"node,omitempty"`
	State     pageState     `json:"state"`
	CPU       healthMeasure `json:"cpu"`
	Memory    healthMeasure `json:"memory"`
	// Restarts counts since the pod started; LastRestart and LastReason are
	// the container's last stop, as Kubernetes keeps it.
	Restarts    int       `json:"restarts"`
	LastRestart time.Time `json:"lastRestart,omitzero"`
	LastReason  string    `json:"lastReason,omitempty"`
}

// healthPending is a pod no node has room for, with what the scheduler said.
type healthPending struct {
	Pod    string `json:"pod"`
	Reason string `json:"reason"`
}

type healthComponent struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Level is healthy, strain, failing, unmeasured or idle.
	Level  string        `json:"level"`
	State  pageState     `json:"state"`
	CPU    healthMeasure `json:"cpu"`
	Memory healthMeasure `json:"memory"`
	// Restarts and OOMKills count containers' restarts and containers whose
	// last stop was an out-of-memory kill, both within the last day.
	Restarts    int               `json:"restarts"`
	OOMKills    int               `json:"oomKills"`
	LastRestart time.Time         `json:"lastRestart,omitzero"`
	Pending     []healthPending   `json:"pending"`
	Ready       int               `json:"ready"`
	Desired     int               `json:"desired"`
	Containers  []healthContainer `json:"containers"`
	// Services are a component's services on a container service, which
	// has no pods or containers to list.
	Services []healthService `json:"services"`
}

type healthNode struct {
	Name   string        `json:"name"`
	Level  string        `json:"level"`
	State  pageState     `json:"state"`
	CPU    healthMeasure `json:"cpu"`
	Memory healthMeasure `json:"memory"`
	// Conditions are the pressure conditions the node reports, in words.
	Conditions []string `json:"conditions"`
}

// healthFinding is one thing that is wrong, with what to do about it.
type healthFinding struct {
	// Level is failing or strain.
	Level   string `json:"level"`
	Subject string `json:"subject"`
	// Component is the component's ID, for a link to its events and logs.
	Component string `json:"component,omitempty"`
	Node      string `json:"node,omitempty"`
	Text      string `json:"text"`
	Next      string `json:"next"`
}

// healthGap is something this view does not read, with where it lives.
type healthGap struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

type healthMetrics struct {
	Available bool `json:"available"`
	// Note says why use could not be read; HowTo is how to add a source.
	Note  string   `json:"note,omitempty"`
	HowTo []string `json:"howTo,omitempty"`
}

type projectHealth struct {
	Environment string    `json:"environment"`
	At          time.Time `json:"at"`
	// Platform is the container service it was read from, in words; unset
	// on a cluster. Tool is the CLI that read it, Unit what a component's
	// Ready and Desired count, and Count the heading of a service's own
	// count, unset when a service is only ready or not.
	Platform string `json:"platform,omitempty"`
	Tool     string `json:"tool,omitempty"`
	Unit     string `json:"unit,omitempty"`
	Count    string `json:"count,omitempty"`
	// Level is healthy, strain, failing, unmeasured (nothing wrong in what
	// could be read, and something could not be), none (nothing deployed)
	// or unknown (the cluster could not be read).
	Level   string    `json:"level"`
	Verdict pageState `json:"verdict"`
	// Next is the one thing to do now, when there is one.
	Next string `json:"next,omitempty"`
	// NextComponent is the component whose events and logs to open.
	NextComponent string `json:"nextComponent,omitempty"`
	// SignIn names the cloud to sign in to when that is why nothing was read.
	SignIn     string            `json:"signIn,omitempty"`
	Findings   []healthFinding   `json:"findings"`
	Missing    []string          `json:"missing"`
	Metrics    healthMetrics     `json:"metrics"`
	Components []healthComponent `json:"components"`
	Nodes      []healthNode      `json:"nodes"`
	// NodesNote says why the nodes are not listed, or that some are left out.
	NodesNote   string      `json:"nodesNote,omitempty"`
	NotMeasured []healthGap `json:"notMeasured"`
	// Job is what the target's health job last wrote of a stack on a
	// container service, beside its state; nil on a cluster.
	Job *pageState `json:"job,omitempty"`
	// Update is the update the health job found ready in the stack's
	// signed feed, which nothing takes on its own.
	Update   *pageState `json:"update,omitempty"`
	Rules    []string   `json:"rules"`
	Commands []string   `json:"commands"`
	// Near is the percent at which a container or a node counts as near
	// its bound, for the page's bars.
	Near struct {
		Limit int `json:"limit"`
		Node  int `json:"node"`
	} `json:"near"`
}

// --- Quantities, as Kubernetes writes them.

// quantity reads a Kubernetes quantity ("250m", "1.5", "512Mi", "2G") in
// base units: cores for CPU, bytes for memory.
func quantity(s string) (float64, bool) { return chart.Quantity(s) }

func milliCPU(s string) (int64, bool) {
	v, ok := quantity(s)
	return int64(math.Round(v * 1000)), ok
}

func memoryBytes(s string) (int64, bool) {
	v, ok := quantity(s)
	return int64(math.Round(v)), ok
}

func cpuWords(milli int64) string {
	if milli == 1000 {
		return "1 core"
	}
	return strconv.FormatFloat(float64(milli)/1000, 'f', -1, 64) + " cores"
}

func memoryWords(b int64) string {
	switch {
	case b >= 1<<30:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(b)/(1<<30)), ".0") + " GiB"
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MiB", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%.0f KiB", float64(b)/(1<<10))
}

func percentOf(used, of int64) *int {
	if of <= 0 {
		return nil
	}
	p := int(math.Round(float64(used) * 100 / float64(of)))
	return &p
}

// sinceWords says how long ago a time was, to the nearest sensible unit.
func sinceWords(now, at time.Time) string {
	d := now.Sub(at)
	switch {
	case d < 90*time.Second:
		return "a minute ago"
	case d < 90*time.Minute:
		return fmt.Sprintf("%d minutes ago", int(d.Round(time.Minute).Minutes()))
	case d < 36*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Round(time.Hour).Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Round(24*time.Hour).Hours()/24))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// measure puts one reading into words. kind is "CPU" or "memory".
func measure(kind string, used int64, measured bool, request, limit int64, words func(int64) string) healthMeasure {
	m := healthMeasure{used: used, request: request, limit: limit, measured: measured}
	if measured {
		m.Used = words(used)
	}
	if request > 0 {
		m.Request = words(request)
	}
	if limit > 0 {
		m.Limit = words(limit)
	}
	if measured {
		m.Percent = percentOf(used, limit)
	}
	switch {
	case request <= 0 && limit <= 0:
		m.Unset = "No " + kind + " request or limit set"
	case limit <= 0:
		m.Unset = "No " + kind + " limit set"
	case request <= 0:
		m.Unset = "No " + kind + " request set"
	}
	return m
}

// --- What the cluster says.

// healthPod is what this view reads of a pod. A pod's environment, command
// and image have no field here, so they cannot be decoded or sent on.
type healthPod struct {
	Metadata struct {
		Name            string
		OwnerReferences []struct{ Kind, Name string }
	}
	Spec struct {
		NodeName   string
		Containers []struct {
			Name      string
			Resources struct{ Requests, Limits map[string]string }
		}
	}
	Status struct {
		Phase             string
		Conditions        []struct{ Type, Status, Reason, Message string }
		ContainerStatuses []struct {
			Name         string
			RestartCount int
			State        struct{ Waiting *struct{ Reason string } }
			LastState    struct {
				Terminated *struct {
					Reason     string
					FinishedAt time.Time
				}
			}
		}
	}
}

type healthNodeItem struct {
	Metadata struct{ Name string }
	Status   struct {
		Allocatable map[string]string
		Conditions  []struct{ Type, Status string }
	}
}

type healthUse struct{ cpu, memory int64 }

// healthReadings is what the four commands answered. An error is kept beside
// each, because one can fail while the others answer.
type healthReadings struct {
	pods, podUse, nodes, nodeUse             string
	podsErr, podUseErr, nodesErr, nodeUseErr error
}

func readHealth(ctx context.Context, p environmentPlan) healthReadings {
	var r healthReadings
	var wg sync.WaitGroup
	run := func(out *string, err *error, args ...string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			*out, *err = toolRun(cctx, "kubectl", append([]string{"--context", p.Context}, args...)...)
		}()
	}
	run(&r.pods, &r.podsErr, "-n", p.Namespace, "get", "pods", "-o", "json")
	run(&r.podUse, &r.podUseErr, "-n", p.Namespace, "top", "pods", "--containers", "--no-headers")
	run(&r.nodes, &r.nodesErr, "get", "nodes", "-o", "json")
	run(&r.nodeUse, &r.nodeUseErr, "top", "nodes", "--no-headers")
	wg.Wait()
	return r
}

// healthCommands are the commands above as someone would type them.
func healthCommands(p environmentPlan) []string {
	pre := "kubectl --context " + p.Context
	return []string{
		pre + " -n " + p.Namespace + " top pods --containers",
		pre + " top nodes",
		pre + " -n " + p.Namespace + " get pods -o json",
		pre + " get nodes -o json",
	}
}

// podUse reads `kubectl top pods --containers --no-headers`: pod, container,
// CPU and memory on each line.
func podUse(out string) map[string]healthUse {
	use := map[string]healthUse{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 4 {
			continue
		}
		cpu, okCPU := milliCPU(f[2])
		mem, okMem := memoryBytes(f[3])
		if okCPU && okMem {
			use[f[0]+"/"+f[1]] = healthUse{cpu, mem}
		}
	}
	return use
}

// nodeUse reads `kubectl top nodes --no-headers`: name, CPU, CPU percent,
// memory and memory percent. A node with no reading prints <unknown>.
func nodeUse(out string) map[string]healthUse {
	use := map[string]healthUse{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		cpu, okCPU := milliCPU(f[1])
		mem, okMem := memoryBytes(f[3])
		if okCPU && okMem {
			use[f[0]] = healthUse{cpu, mem}
		}
	}
	return use
}

// podOwner is the workload a pod belongs to: the one its owner names, else
// the longest workload name its own name starts with.
func podOwner(pod healthPod, workloads []planWorkload) *planWorkload {
	for _, owner := range pod.Metadata.OwnerReferences {
		kind, name := owner.Kind, owner.Name
		if kind == "ReplicaSet" {
			// A Deployment's ReplicaSet is its name and a hash.
			if at := strings.LastIndex(name, "-"); at > 0 {
				kind, name = "Deployment", name[:at]
			}
		}
		for i, w := range workloads {
			if w.Kind == kind && w.Name == name {
				return &workloads[i]
			}
		}
	}
	var best *planWorkload
	for i, w := range workloads {
		if strings.HasPrefix(pod.Metadata.Name, w.Name+"-") && (best == nil || len(w.Name) > len(best.Name)) {
			best = &workloads[i]
		}
	}
	return best
}

var healthLevels = map[string]pageState{
	"healthy":    {"good", "Healthy"},
	"strain":     {"warn", "Under strain"},
	"failing":    {"bad", "Failing"},
	"unmeasured": {"idle", "Not fully measured"},
	"idle":       {"idle", "Nothing running"},
}

var healthRank = map[string]int{"failing": 2, "strain": 1}

// stopWords says why a container last stopped, in words.
func stopWords(reason string) string {
	switch reason {
	case "OOMKilled":
		return "killed for running out of memory"
	case "Error":
		return "it exited with an error"
	case "Completed":
		return "it exited"
	case "":
		return "no reason given"
	}
	return "reason " + reason
}

// cloudMonitoring is where each cloud keeps what this view does not read.
var cloudMonitoring = map[string]string{
	"gcp":   "Cloud Monitoring in the Google Cloud console",
	"azure": "Azure Monitor in the Azure portal",
	"aws":   "Amazon CloudWatch in the AWS console",
}

func monitoringOf(cloud string) string {
	if name, ok := cloudMonitoring[cloud]; ok {
		return name
	}
	return "the monitoring your cluster already has, if any"
}

// healthGaps names what this view does not read for a plan.
func healthGaps(p environmentPlan, parts []planPart, inCluster map[string]bool) []healthGap {
	where := monitoringOf(p.Cloud)
	gaps := []healthGap{{
		Title:  "Request latency and errors",
		Detail: "This view reads CPU, memory, restarts and scheduling. It does not time requests or count failed ones, so a slow page with idle containers does not show here. Today that is read in " + where + ".",
	}}
	for _, part := range parts {
		switch {
		case part.Off:
		case part.Kind != "" && part.Supply == "create":
			detail := "A managed service outside the cluster. Its CPU, memory, connections and slow queries are not read here. Read them in " + where + "."
			if inCluster[part.ID] {
				detail = "The plan asks for a managed service outside the cluster, which is not read here. Its load is in " + where + ". The in-cluster one that is still running is measured above."
			}
			gaps = append(gaps, healthGap{Title: part.Title, Detail: detail})
		case part.Kind != "" && part.Supply == "existing":
			gaps = append(gaps, healthGap{Title: part.Title, Detail: "One you already run, outside this plan. Its load is not read here. Read it in the monitoring of wherever it runs."})
		case part.ID == "sandboxes":
			gaps = append(gaps, healthGap{Title: part.Title, Detail: "The sandbox runtime and the sandboxes it starts run in namespaces of their own, so their pods are not listed here. The nodes they run on are."})
		}
	}
	return gaps
}

// metricsProblem says why `kubectl top` gave no numbers.
func metricsProblem(p environmentPlan, err error) healthMetrics {
	if !strings.Contains(strings.ToLower(err.Error()), "metrics api not available") {
		return healthMetrics{Note: "The cluster's metrics source did not answer, so CPU and memory in use are not known. It needs a minute after it starts, so check again shortly."}
	}
	m := healthMetrics{
		Note: "This cluster has no metrics source, so CPU and memory in use are not known. Restarts, out-of-memory kills, pods waiting for a node and node conditions are still read.",
		HowTo: []string{
			"Install the Kubernetes Metrics Server, the standard source for kubectl top:",
			"kubectl --context " + p.Context + " apply -f https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml",
		},
	}
	switch p.Cloud {
	case "gcp":
		m.HowTo = append(m.HowTo, "GKE installs it with the cluster. If it is missing here, check that the system pods in the kube-system namespace are running before installing another.")
	case "azure":
		m.HowTo = append(m.HowTo, "AKS installs it with the cluster. If it is missing here, check that the system pods in the kube-system namespace are running before installing another.")
	case "aws":
		m.HowTo = append(m.HowTo, "EKS does not install it with the cluster. Add the metrics-server add-on to the cluster, or apply the manifest above.")
	default:
		m.HowTo = append(m.HowTo, "On a local cluster such as kind, the Metrics Server also needs the --kubelet-insecure-tls argument.")
	}
	return m
}

func (a *localConsole) projectHealth(ctx context.Context, name string, p environmentPlan) projectHealth {
	now := time.Now().UTC()
	h := projectHealth{Environment: name, At: now, Findings: []healthFinding{}, Missing: []string{}, Components: []healthComponent{},
		Nodes: []healthNode{}, NotMeasured: []healthGap{}, Rules: healthRuleWords(), Commands: healthCommands(p)}
	h.Near.Limit, h.Near.Node = healthRules.NearLimit, healthRules.NodeFull
	parts := []planPart{}
	if p.Outline != nil {
		parts = p.Outline.Parts
	}
	o, workloads := observePlanDetail(ctx, p)
	cs, onService := containerReads[outlinePlatform(p)]
	gaps := func(inCluster map[string]bool) []healthGap {
		if onService {
			return containerHealthGaps(cs, o.Platform, parts)
		}
		return healthGaps(p, parts, inCluster)
	}
	if onService {
		_, stack := planRelease(p)
		var names []string
		for _, w := range workloads {
			names = append(names, w.Name)
		}
		h.Platform, h.Tool, h.Unit, h.Count, h.Rules, h.Commands = o.Platform, cs.toolTitle, cs.unit, cs.count, cs.rules, cs.commands(o.at, stack, names)
	}
	switch o.Deployment {
	case "unknown":
		h.Level, h.SignIn = "unknown", o.SignIn
		tone := "warn"
		if o.Reason == "no-context" && p.Cloud != "" || o.Reason == "platform" {
			tone = "idle"
		}
		h.Verdict = pageState{tone, whyUnknown(p, o)}
		h.NotMeasured = gaps(nil)
		return h
	case "none":
		h.Level = "none"
		h.Verdict = pageState{"idle", "Not deployed. Nothing from this plan is running, so there is nothing to measure."}
		h.Next = "Deploy the plan first. Health is read from what runs in the cluster."
		if onService {
			h.Next = "Deploy the plan first. Health is read from its services on " + o.Platform + "."
		}
		h.NotMeasured = gaps(nil)
		return h
	}
	if onService {
		h.NotMeasured = gaps(nil)
		h = containerHealth(cs, h, parts, o, workloads)
		h.Job, h.Update = healthJobLines(ctx, p.File, o.at, now)
		if practiceRun != nil {
			// Practice makes no health job, so nothing writes a reading.
			h.Job, h.Update = &pageState{"idle", fmt.Sprintf("Practice mode makes no health job, so there is no reading of its own. On a real target the health job writes one every %d minutes.", healthjob.EveryMinutes)}, nil
		}
		return h
	}
	r := readHealth(ctx, p)
	h.Metrics.Available = r.podUseErr == nil
	if r.podUseErr != nil {
		h.Metrics = metricsProblem(p, r.podUseErr)
		h.Missing = append(h.Missing, "CPU and memory in use, because the cluster has no metrics source that answered")
	}
	use := podUse(r.podUse)

	var pods struct{ Items []healthPod }
	podsRead := r.podsErr == nil && json.Unmarshal([]byte(r.pods), &pods) == nil
	if !podsRead {
		h.Missing = append(h.Missing, "restarts, limits and scheduling, because the pods of the namespace "+p.Namespace+" could not be read")
	}
	if !o.Workloads {
		h.Missing = append(h.Missing, "which workloads belong to this plan, because its Deployments and StatefulSets could not be read")
	}

	// Each pod goes to the component its workload belongs to.
	_, stack := planRelease(p)
	type group struct {
		ready, desired int
		pods           []healthPod
		seen           bool
	}
	groups := map[string]*group{}
	at := func(id string) *group {
		if groups[id] == nil {
			groups[id] = &group{}
		}
		return groups[id]
	}
	for _, w := range workloads {
		if id := workloadPart(w, parts, stack); id != "" {
			g := at(id)
			g.seen, g.ready, g.desired = true, g.ready+w.Ready, g.desired+w.Desired
		}
	}
	for _, pod := range pods.Items {
		// A pod that ran to its end holds nothing now.
		if pod.Status.Phase == "Succeeded" || pod.Status.Phase == "Failed" {
			continue
		}
		if w := podOwner(pod, workloads); w != nil {
			if id := workloadPart(*w, parts, stack); id != "" {
				at(id).pods = append(at(id).pods, pod)
			}
		}
	}

	inCluster := map[string]bool{}
	for _, part := range parts {
		g := groups[part.ID]
		expected := !part.Off && (part.ID == "app" || part.Kind != "" && part.Supply == "shared")
		if g == nil && !expected {
			continue
		}
		c := healthComponent{ID: part.ID, Title: part.Title, Pending: []healthPending{}, Containers: []healthContainer{}}
		if g == nil || !g.seen {
			c.Level = "unmeasured"
			c.State = pageState{"idle", "No workload found in the cluster, so there is nothing to measure"}
			if o.Workloads {
				h.Missing = append(h.Missing, part.Title+": no workload of it was found in the namespace "+p.Namespace)
			}
			h.Components = append(h.Components, c)
			continue
		}
		inCluster[part.ID] = true
		c.Ready, c.Desired = g.ready, g.desired
		findings := componentHealth(now, &c, g.pods, use, h.Metrics.Available)
		switch {
		case g.desired > 0 && g.ready == 0:
			findings = append(findings, healthFinding{Level: "failing", Text: fmt.Sprintf("has none of its %s ready", plural(g.desired, "replica", "replicas")),
				Next: "Open its events and logs to see why its pods do not become ready."})
		case g.ready < g.desired:
			findings = append(findings, healthFinding{Level: "strain", Text: fmt.Sprintf("has %d of its %d replicas ready", g.ready, g.desired),
				Next: "Open its events and logs to see why a pod is not ready."})
		}
		c.Level = "healthy"
		for i := range findings {
			findings[i].Subject, findings[i].Component = part.Title, part.ID
			if healthRank[findings[i].Level] > healthRank[c.Level] {
				c.Level = findings[i].Level
			}
		}
		unread := !podsRead || !h.Metrics.Available || c.CPU.Unmeasured != "" || c.Memory.Unmeasured != ""
		switch {
		case c.Level != "healthy":
		case g.desired == 0:
			c.Level = "idle"
		case unread:
			c.Level = "unmeasured"
		}
		c.State = healthLevels[c.Level]
		if c.Level == "idle" {
			c.State.Text = "Scaled to zero, so there is nothing to measure."
		}
		if c.Level == "unmeasured" && h.Metrics.Available && podsRead {
			h.Missing = append(h.Missing, part.Title+": a container has no reading yet")
		}
		h.Findings = append(h.Findings, findings...)
		h.Components = append(h.Components, c)
	}

	nodeFindings, nodesMissing := nodesHealth(p, r, &h)
	h.Findings = append(h.Findings, nodeFindings...)
	h.Missing = append(h.Missing, nodesMissing...)
	h.NotMeasured = healthGaps(p, parts, inCluster)

	sort.SliceStable(h.Findings, func(i, j int) bool { return healthRank[h.Findings[i].Level] > healthRank[h.Findings[j].Level] })
	running := slices.ContainsFunc(h.Components, func(c healthComponent) bool { return c.Desired > 0 })
	switch {
	case len(h.Findings) > 0:
		f := h.Findings[0]
		h.Level = f.Level
		h.Verdict = pageState{healthLevels[f.Level].Tone, healthLevels[f.Level].Text + ": " + f.Subject + " " + f.Text + "."}
		if more := len(h.Findings) - 1; more > 0 {
			h.Verdict.Text += " " + plural(more, "more finding is", "more findings are") + " listed below."
		}
		h.Next, h.NextComponent = f.Next, f.Component
	case len(h.Missing) > 0:
		h.Level = "unmeasured"
		h.Verdict = pageState{"idle", "Not fully measured. Nothing is wrong in what could be read, but this is not known: " + strings.Join(h.Missing, "; ") + "."}
		switch {
		case len(h.Metrics.HowTo) > 0:
			h.Next = "Add a metrics source to the cluster, then check again."
		default:
			h.Next = "Check again in a minute."
		}
	case !running:
		h.Level = "none"
		h.Verdict = pageState{"idle", "Nothing from this plan is running in the cluster right now, so there is nothing to measure."}
	default:
		h.Level = "healthy"
		h.Verdict = pageState{"good", fmt.Sprintf("Healthy: no component is near a limit, nothing restarted in the last %d hours, no pod is waiting for a node and no node reports pressure.", int(healthRules.Recent.Hours()))}
	}
	return h
}

// componentHealth fills a component from its pods and returns what is wrong
// with it. Subject and Component are set by the caller.
func componentHealth(now time.Time, c *healthComponent, pods []healthPod, use map[string]healthUse, metrics bool) []healthFinding {
	var findings []healthFinding
	type sum struct {
		used, request, limit int64
		measured, total      int
		noRequest, noLimit   int
		peak                 *int
		peakAt               string
		kind                 string
		words                func(int64) string
	}
	cpu, mem := sum{kind: "CPU", words: cpuWords}, sum{kind: "memory", words: memoryWords}
	add := func(s *sum, m healthMeasure, where string) {
		s.total++
		s.request, s.limit = s.request+m.request, s.limit+m.limit
		if m.request <= 0 {
			s.noRequest++
		}
		if m.limit <= 0 {
			s.noLimit++
		}
		if m.measured {
			s.measured++
			s.used += m.used
			if m.Percent != nil && (s.peak == nil || *m.Percent > *s.peak) {
				s.peak, s.peakAt = m.Percent, where
			}
		}
	}
	for _, pod := range pods {
		scheduled := true
		for _, cond := range pod.Status.Conditions {
			if cond.Type == "PodScheduled" && cond.Status == "False" {
				scheduled = false
				reason := strings.TrimSpace(cond.Message)
				if r := []rune(reason); len(r) > 240 {
					reason = string(r[:240]) + "…"
				}
				if reason == "" {
					reason = "the scheduler gave no reason"
				}
				c.Pending = append(c.Pending, healthPending{Pod: pod.Metadata.Name, Reason: reason})
				findings = append(findings, healthFinding{Level: "strain", Text: "has a pod waiting for a node. No node has room for " + pod.Metadata.Name + ". The scheduler said: " + strings.TrimSuffix(reason, "."),
					Next: "Add a node to the cluster, or lower what this pod requests so it fits on one."})
			}
		}
		for _, spec := range pod.Spec.Containers {
			where := "container " + spec.Name + " in pod " + pod.Metadata.Name
			row := healthContainer{Pod: pod.Metadata.Name, Container: spec.Name, Node: pod.Spec.NodeName, State: pageState{"good", "Running"}}
			reqCPU, _ := milliCPU(spec.Resources.Requests["cpu"])
			limCPU, _ := milliCPU(spec.Resources.Limits["cpu"])
			reqMem, _ := memoryBytes(spec.Resources.Requests["memory"])
			limMem, _ := memoryBytes(spec.Resources.Limits["memory"])
			u, measured := use[pod.Metadata.Name+"/"+spec.Name]
			row.CPU = measure("CPU", u.cpu, measured, reqCPU, limCPU, cpuWords)
			row.Memory = measure("memory", u.memory, measured, reqMem, limMem, memoryWords)
			if !measured {
				why := "Not measured, because the cluster has no metrics source that answered."
				switch {
				case !scheduled:
					why = "Not running, because the pod is waiting for a node."
				case metrics:
					why = "No reading yet. The container is not running, or started in the last minute."
				}
				row.CPU.Unmeasured, row.Memory.Unmeasured = why, why
			}
			if !scheduled {
				row.State = pageState{"warn", "Waiting for a node"}
			}
			for _, st := range pod.Status.ContainerStatuses {
				if st.Name != spec.Name {
					continue
				}
				row.Restarts = st.RestartCount
				waiting := ""
				if st.State.Waiting != nil {
					waiting = st.State.Waiting.Reason
				}
				recent, oom := false, false
				if t := st.LastState.Terminated; t != nil {
					row.LastRestart, row.LastReason = t.FinishedAt, t.Reason
					recent = !t.FinishedAt.IsZero() && now.Sub(t.FinishedAt) <= healthRules.Recent
					oom = recent && t.Reason == "OOMKilled"
				}
				if recent {
					c.Restarts += st.RestartCount
					if row.LastRestart.After(c.LastRestart) {
						c.LastRestart = row.LastRestart
					}
				}
				if oom {
					c.OOMKills++
				}
				last := ""
				if recent {
					last = fmt.Sprintf(", the last time %s: %s", sinceWords(now, row.LastRestart), stopWords(row.LastReason))
				}
				next := "Open its events and logs to see why it stops."
				if oom {
					next = "Raise this container's memory limit, or read its logs for what was holding memory when it was killed."
				}
				switch {
				case waiting == "CrashLoopBackOff" || recent && st.RestartCount >= healthRules.RestartLoop:
					row.State = pageState{"bad", "Keeps restarting"}
					findings = append(findings, healthFinding{Level: "failing", Text: fmt.Sprintf("keeps restarting: %s has restarted %s since its pod started%s", where, plural(st.RestartCount, "time", "times"), last), Next: next})
				case oom:
					row.State = pageState{"warn", "Killed for running out of memory " + sinceWords(now, row.LastRestart)}
					findings = append(findings, healthFinding{Level: "strain", Text: fmt.Sprintf("had %s killed for running out of memory %s", where, sinceWords(now, row.LastRestart)), Next: next})
				case recent:
					row.State = pageState{"warn", "Restarted " + sinceWords(now, row.LastRestart)}
					findings = append(findings, healthFinding{Level: "strain", Text: fmt.Sprintf("had %s restart %s: %s", where, sinceWords(now, row.LastRestart), stopWords(row.LastReason)), Next: next})
				case waiting != "":
					// Readiness says how much this matters: see the caller.
					row.State = pageState{"warn", "Not started: Kubernetes reports " + waiting}
				}
			}
			for _, m := range []struct {
				kind string
				of   healthMeasure
				next string
			}{
				{"memory", row.Memory, "Raise this container's memory limit before Kubernetes kills it, or read its logs for what is holding memory."},
				{"CPU", row.CPU, "Raise this container's CPU limit or add a replica. At its CPU limit a container is slowed down, not stopped."},
			} {
				if m.of.Percent != nil && *m.of.Percent >= healthRules.NearLimit {
					findings = append(findings, healthFinding{Level: "strain", Next: m.next,
						Text: fmt.Sprintf("is at %d%% of its %s limit: %s uses %s of %s", *m.of.Percent, m.kind, where, m.of.Used, m.of.Limit)})
					if row.State.Tone == "good" {
						row.State = pageState{"warn", fmt.Sprintf("Near its %s limit", m.kind)}
					}
				}
			}
			add(&cpu, row.CPU, where)
			add(&mem, row.Memory, where)
			c.Containers = append(c.Containers, row)
		}
	}
	total := func(s sum) healthMeasure {
		m := healthMeasure{Peak: s.peak, PeakAt: s.peakAt}
		if s.total == 0 {
			m.Unmeasured = "No pod of this component is running"
			return m
		}
		switch {
		case s.measured == s.total:
			m.Used = s.words(s.used)
		case !metrics:
			m.Unmeasured = "Not measured, because the cluster has no metrics source that answered."
		case s.measured == 0:
			m.Unmeasured = "No reading yet. Its containers are not running, or started in the last minute."
		default:
			m.Used = s.words(s.used)
			m.Unmeasured = fmt.Sprintf("%d of %s has no reading yet", s.total-s.measured, plural(s.total, "container", "containers"))
			if s.total-s.measured > 1 {
				m.Unmeasured = fmt.Sprintf("%d of %d containers have no reading yet", s.total-s.measured, s.total)
			}
		}
		part := func(missing int, what string) string {
			switch {
			case missing == 0:
				return ""
			case missing == s.total:
				return "No " + s.kind + " " + what + " set"
			}
			return fmt.Sprintf("No %s %s on %d of %d containers", s.kind, what, missing, s.total)
		}
		if s.noRequest == 0 {
			m.Request = s.words(s.request)
		}
		if s.noLimit == 0 {
			m.Limit = s.words(s.limit)
			if s.measured == s.total {
				m.Percent = percentOf(s.used, s.limit)
			}
		}
		switch req, lim := part(s.noRequest, "request"), part(s.noLimit, "limit"); {
		case s.noRequest == s.total && s.noLimit == s.total:
			m.Unset = "No " + s.kind + " request or limit set"
		case req != "" && lim != "":
			m.Unset = req + ". " + lim
		default:
			m.Unset = req + lim
		}
		return m
	}
	c.CPU, c.Memory = total(cpu), total(mem)
	return findings
}

// nodeConditionWords are the conditions a node reports when it is short of
// something, in words.
var nodeConditionWords = map[string]string{
	"MemoryPressure":     "Memory pressure: the node is short of memory",
	"DiskPressure":       "Disk pressure: the node is short of disk space",
	"PIDPressure":        "Process pressure: the node is short of process IDs",
	"NetworkUnavailable": "Network unavailable: the node's network is not set up",
}

// nodesHealth fills the nodes of the answer and returns what is wrong with
// them and what could not be read.
func nodesHealth(p environmentPlan, r healthReadings, h *projectHealth) (findings []healthFinding, missing []string) {
	var list struct{ Items []healthNodeItem }
	if r.nodesErr != nil || json.Unmarshal([]byte(r.nodes), &list) != nil {
		h.NodesNote = "The cluster's nodes could not be read. Your kubectl access may not include listing nodes."
		return nil, []string{"the nodes, because they could not be listed with this kubectl access"}
	}
	use := nodeUse(r.nodeUse)
	measured := r.nodeUseErr == nil
	unread := 0
	where := "the cluster"
	if p.Cloud != "" {
		where = cloudTitles[p.Cloud]
	}
	for _, item := range list.Items {
		n := healthNode{Name: item.Metadata.Name, Level: "healthy", Conditions: []string{}}
		allocCPU, _ := milliCPU(item.Status.Allocatable["cpu"])
		allocMem, _ := memoryBytes(item.Status.Allocatable["memory"])
		u, ok := use[n.Name]
		n.CPU = measure("CPU", u.cpu, ok, 0, allocCPU, cpuWords)
		n.Memory = measure("memory", u.memory, ok, 0, allocMem, memoryWords)
		// A node has no request or limit: what it can allocate is its bound.
		n.CPU.Unset, n.Memory.Unset = "", ""
		if !ok {
			why := "Not measured, because the cluster has no metrics source that answered."
			if measured {
				why = "No reading yet for this node"
				unread++
			}
			n.CPU.Unmeasured, n.Memory.Unmeasured = why, why
			n.Level = "unmeasured"
		}
		add := func(level, text, next string) {
			if healthRank[level] > healthRank[n.Level] {
				n.Level = level
			}
			findings = append(findings, healthFinding{Level: level, Subject: "Node " + n.Name, Node: n.Name, Text: text, Next: next})
		}
		// A node that reports no Ready condition says nothing about it.
		ready := true
		for _, cond := range item.Status.Conditions {
			switch words, pressure := nodeConditionWords[cond.Type]; {
			case cond.Type == "Ready":
				ready = cond.Status == "True"
			case pressure && cond.Status == "True":
				n.Conditions = append(n.Conditions, words)
				add("strain", "reports "+strings.ToLower(words[:1])+words[1:],
					"Add a node or move work off this one. Kubernetes may evict pods from a node under pressure.")
			}
		}
		if !ready {
			n.Conditions = append(n.Conditions, "Not ready: Kubernetes is not scheduling pods on it")
			add("strain", "is not ready, so Kubernetes is not scheduling pods on it", "Look at this node in "+where+": it may be starting, draining or broken.")
		}
		for _, m := range []struct {
			kind string
			of   healthMeasure
		}{{"memory", n.Memory}, {"CPU", n.CPU}} {
			if m.of.Percent != nil && *m.of.Percent >= healthRules.NodeFull {
				add("strain", fmt.Sprintf("uses %d%% of the %s it can allocate: %s of %s", *m.of.Percent, m.kind, m.of.Used, m.of.Limit),
					"Add a node, or lower what runs on this one. A full node slows every pod on it.")
			}
		}
		n.State = healthLevels[n.Level]
		if n.Level == "healthy" {
			n.State.Text = "Ready, no pressure"
		}
		h.Nodes = append(h.Nodes, n)
	}
	if !measured {
		// One line for all nodes: the pods' reading already said why.
		if r.podUseErr == nil {
			missing = append(missing, "CPU and memory in use on the nodes, because the metrics source did not answer for them")
		}
	} else if unread > 0 {
		missing = append(missing, plural(unread, "node has", "nodes have")+" no CPU and memory reading yet")
	}
	// The nodes that need attention first, then the fullest.
	percent := func(n healthNode) int {
		if n.Memory.Percent == nil {
			return -1
		}
		return *n.Memory.Percent
	}
	sort.SliceStable(h.Nodes, func(i, j int) bool {
		a, b := h.Nodes[i], h.Nodes[j]
		if healthRank[a.Level] != healthRank[b.Level] {
			return healthRank[a.Level] > healthRank[b.Level]
		}
		return percent(a) > percent(b)
	})
	if most := 50; len(h.Nodes) > most {
		h.NodesNote = fmt.Sprintf("The cluster has %d nodes. The %d that need attention first or use the most memory are listed.", len(h.Nodes), most)
		h.Nodes = h.Nodes[:most]
	}
	return findings, missing
}

func (a *localConsole) projectHealthRoutes(mux *http.ServeMux) {
	// Only an environment the project owns can be read: the page names it,
	// and the file comes from the server's own list.
	mux.HandleFunc("GET /local/projects/health", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		plans := a.projectPlans(r.Context(), q.Get("project"))
		at := slices.IndexFunc(plans, func(p savedPlan) bool { return p.Name == q.Get("environment") })
		if at < 0 {
			refuseJSON(w, http.StatusNotFound, "this environment is no longer saved for the project. Refresh the project")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		writeLocalJSON(w, a.projectHealth(ctx, plans[at].Name, plans[at].environmentPlan))
	})
}
