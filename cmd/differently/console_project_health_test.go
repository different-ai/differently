package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A value that must never leave the cluster reading: every fixture pod
// carries it in its environment and its arguments.
const healthSecret = "s3cr3t-from-the-pod-spec"

// healthCluster is what the fake kubectl says about the plan's cluster. Each
// test changes one thing about a healthy cluster.
type healthCluster struct {
	t   *testing.T
	p   environmentPlan
	run map[string]string
	// pods by name, in the order they were added.
	names []string
	pods  map[string]map[string]any
	// use is `kubectl top pods --containers`: pod, then CPU and memory.
	use map[string][2]string
	// ready is the ready replicas of each workload.
	ready map[string]int
	// nodes and their use, by name.
	nodes   map[string]map[string]any
	nodeUse map[string][2]string
	// answers overrides a command's answer; "ERR:..." makes it fail.
	answers map[string]string
}

func newHealthCluster(t *testing.T, p environmentPlan, run map[string]string) *healthCluster {
	c := &healthCluster{t: t, p: p, run: run, pods: map[string]map[string]any{}, use: map[string][2]string{},
		ready: map[string]int{"openwork-ee-web": 2, "openwork-ee-api": 2, "openwork-database": 1, "openwork-cache": 1},
		nodes: map[string]map[string]any{}, nodeUse: map[string][2]string{}, answers: map[string]string{}}
	limits := map[string]any{"requests": map[string]string{"cpu": "250m", "memory": "256Mi"}, "limits": map[string]string{"cpu": "1", "memory": "512Mi"}}
	c.pod("openwork-ee-web-5b8d44-mm2xv", "ReplicaSet", "openwork-ee-web-5b8d44", "web", limits, "40m", "180Mi")
	c.pod("openwork-ee-web-5b8d44-q8rtz", "ReplicaSet", "openwork-ee-web-5b8d44", "web", limits, "35m", "175Mi")
	c.pod("openwork-ee-api-6c9f7d-x2kqp", "ReplicaSet", "openwork-ee-api-6c9f7d", "api", limits, "120m", "230Mi")
	c.pod("openwork-ee-api-6c9f7d-y3lrq", "ReplicaSet", "openwork-ee-api-6c9f7d", "api", limits, "110m", "220Mi")
	c.pod("openwork-database-0", "StatefulSet", "openwork-database", "mysql", map[string]any{"requests": map[string]string{"cpu": "500m", "memory": "1Gi"}, "limits": map[string]string{"memory": "2Gi"}}, "90m", "700Mi")
	// The cache sets neither a request nor a limit.
	c.pod("openwork-cache-7f5c9b-h4wzn", "ReplicaSet", "openwork-cache-7f5c9b", "redis", map[string]any{}, "8m", "24Mi")
	// Another application's pod in the same namespace is none of this plan's.
	c.pod("billing-7d9-abcde", "ReplicaSet", "billing-7d9", "billing", limits, "900m", "510Mi")
	for _, name := range []string{"gke-shop-pool-1", "gke-shop-pool-2"} {
		c.nodes[name] = map[string]any{"metadata": map[string]string{"name": name}, "status": map[string]any{
			"allocatable": map[string]string{"cpu": "3920m", "memory": "13Gi"},
			"conditions":  []map[string]string{{"type": "MemoryPressure", "status": "False"}, {"type": "DiskPressure", "status": "False"}, {"type": "Ready", "status": "True"}}}}
		c.nodeUse[name] = [2]string{"800m", "5Gi"}
	}
	return c
}

func (c *healthCluster) pod(name, ownerKind, owner, container string, resources map[string]any, cpu, memory string) {
	c.names = append(c.names, name)
	c.pods[name] = map[string]any{
		"metadata": map[string]any{"name": name, "ownerReferences": []map[string]string{{"kind": ownerKind, "name": owner}}},
		"spec": map[string]any{"nodeName": "gke-shop-pool-1", "containers": []map[string]any{{
			"name": container, "image": "registry.example.test/private/" + container + ":" + healthSecret, "resources": resources,
			"args": []string{"--token=" + healthSecret},
			"env":  []map[string]string{{"name": "DATABASE_PASSWORD", "value": healthSecret}},
		}}},
		"status": map[string]any{"phase": "Running", "conditions": []map[string]string{{"type": "PodScheduled", "status": "True"}},
			"containerStatuses": []map[string]any{{"name": container, "restartCount": 0, "state": map[string]any{"running": map[string]string{}}}}},
	}
	c.use[name+" "+container] = [2]string{cpu, memory}
}

// stopped records a container's restarts and its last stop.
func (c *healthCluster) stopped(pod string, restarts int, reason string, ago time.Duration, waiting string) {
	status := c.pods[pod]["status"].(map[string]any)["containerStatuses"].([]map[string]any)[0]
	status["restartCount"] = restarts
	status["lastState"] = map[string]any{"terminated": map[string]any{"reason": reason, "exitCode": 137, "finishedAt": time.Now().Add(-ago).UTC().Format(time.RFC3339)}}
	if waiting != "" {
		status["state"] = map[string]any{"waiting": map[string]string{"reason": waiting, "message": "back-off restarting failed container " + healthSecret}}
	}
}

func (c *healthCluster) install() {
	c.t.Helper()
	workload := func(kind, name, app string, replicas int) string {
		data, _ := json.Marshal(map[string]any{"kind": kind, "metadata": map[string]any{"name": name, "labels": map[string]string{"app.kubernetes.io/instance": strings.TrimSuffix(strings.TrimSuffix(name, "-web"), "-api"), "app.kubernetes.io/name": app}},
			"spec": map[string]int{"replicas": replicas}, "status": map[string]int{"readyReplicas": c.ready[name]}})
		return string(data)
	}
	workloads := `{"items":[` + strings.Join([]string{workload("Deployment", "openwork-ee-web", "den-web", 2), workload("Deployment", "openwork-ee-api", "den-api", 2),
		workload("StatefulSet", "openwork-database", "mysql", 1), workload("Deployment", "openwork-cache", "redis", 1)}, ",") + `]}`
	var pods, nodes []any
	var podUse, nodeUse []string
	for _, name := range c.names {
		pods = append(pods, c.pods[name])
	}
	for key, u := range c.use {
		podUse = append(podUse, fmt.Sprintf("%s   %s   %s", strings.ReplaceAll(key, " ", "   "), u[0], u[1]))
	}
	for name, node := range c.nodes {
		nodes = append(nodes, node)
		if u, ok := c.nodeUse[name]; ok {
			nodeUse = append(nodeUse, fmt.Sprintf("%s   %s   20%%   %s   38%%", name, u[0], u[1]))
		}
	}
	podsJSON, _ := json.Marshal(map[string]any{"items": pods})
	nodesJSON, _ := json.Marshal(map[string]any{"items": nodes})
	kubectl := "kubectl --context " + c.p.Context + " "
	answers := map[string]string{
		c.run["contexts"]: c.p.Context, c.run["list"]: `[{"name":"openwork-ee","status":"deployed"}]`,
		c.run["release"]: workloads, c.run["services"]: workloads,
		kubectl + "-n " + c.p.Namespace + " get pods -o json":                   string(podsJSON),
		kubectl + "-n " + c.p.Namespace + " top pods --containers --no-headers": strings.Join(podUse, "\n") + "\n",
		kubectl + "get nodes -o json":                                           string(nodesJSON),
		kubectl + "top nodes --no-headers":                                      strings.Join(nodeUse, "\n") + "\n",
	}
	for key, answer := range c.answers {
		answers[kubectl+key] = answer
	}
	fakeTools(c.t, []string{"kubectl", "helm"}, answers)
}

func healthComponentByID(t *testing.T, h projectHealth, id string) healthComponent {
	t.Helper()
	for _, c := range h.Components {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("the reading has no %s component: %+v", id, h.Components)
	return healthComponent{}
}

// readHealthOf reads the health of the fixture plan, and checks what every
// reading must hold: nothing from a pod's environment, arguments or image.
func readHealthOf(t *testing.T, a *localConsole, c *healthCluster) projectHealth {
	t.Helper()
	c.install()
	h := a.projectHealth(context.Background(), "shop", page2plan(t, a, "prj_one", "shop"))
	said, _ := json.Marshal(h)
	if strings.Contains(string(said), healthSecret) || strings.Contains(string(said), "DATABASE_PASSWORD") || strings.Contains(string(said), "registry.example.test") {
		t.Fatalf("the reading repeats a pod's environment, arguments or image:\n%s", said)
	}
	if len(h.Rules) == 0 || len(h.Commands) != 4 || h.At.IsZero() {
		t.Fatalf("every reading carries its rule, its commands and its time: %+v", h)
	}
	return h
}

func TestProjectHealthReadsWhatTheClusterReports(t *testing.T) {
	a, p, run := projectPageFixture(t, "container")
	cluster := func() *healthCluster { return newHealthCluster(t, p, run) }

	t.Run("healthy", func(t *testing.T) {
		h := readHealthOf(t, a, cluster())
		if h.Level != "healthy" || h.Verdict.Tone != "good" || !strings.HasPrefix(h.Verdict.Text, "Healthy:") || len(h.Findings) != 0 || len(h.Missing) != 0 || !h.Metrics.Available {
			t.Fatalf("a quiet cluster with every number read is healthy: %+v", h)
		}
		app := healthComponentByID(t, h, "app")
		if app.Level != "healthy" || app.Memory.Used != "805 MiB" || app.Memory.Limit != "2 GiB" || app.Memory.Request != "1 GiB" || *app.Memory.Percent != 39 ||
			app.CPU.Used != "0.305 cores" || app.CPU.Limit != "4 cores" || app.CPU.Request != "1 core" || len(app.Containers) != 4 || app.Restarts != 0 || app.Ready != 4 || app.Desired != 4 {
			t.Fatalf("the application is four containers, added up against what they asked for: %+v", app)
		}
		if *app.Memory.Peak != 45 || app.Memory.PeakAt != "container api in pod openwork-ee-api-6c9f7d-x2kqp" {
			t.Fatalf("the container nearest its limit is named: %+v", app.Memory)
		}
		// A missing limit or request is said, never turned into a percentage.
		db, cache := healthComponentByID(t, h, "database"), healthComponentByID(t, h, "cache")
		if db.CPU.Unset != "No CPU limit set" || db.CPU.Percent != nil || db.CPU.Request != "0.5 cores" || *db.Memory.Percent != 34 {
			t.Fatalf("a database with no CPU limit says so: %+v", db)
		}
		if cache.Level != "healthy" || cache.Memory.Unset != "No memory request or limit set" || cache.Memory.Percent != nil || cache.Memory.Used != "24 MiB" || cache.CPU.Unset != "No CPU request or limit set" {
			t.Fatalf("a cache with no request or limit says so: %+v", cache)
		}
		if len(h.Components) != 3 {
			t.Fatalf("another application's pod is none of this plan's components: %+v", h.Components)
		}
		if len(h.Nodes) != 2 || h.Nodes[0].Level != "healthy" || h.Nodes[0].Memory.Used != "5 GiB" || h.Nodes[0].Memory.Limit != "13 GiB" || *h.Nodes[0].Memory.Percent != 38 || *h.Nodes[0].CPU.Percent != 20 || len(h.Nodes[0].Conditions) != 0 {
			t.Fatalf("each node's use against what it can allocate: %+v", h.Nodes)
		}
		// What the view cannot tell is named, with where it lives today.
		gaps := map[string]string{}
		for _, g := range h.NotMeasured {
			gaps[g.Title] = g.Detail
		}
		if !strings.Contains(gaps["Request latency and errors"], "Cloud Monitoring") || gaps["Sandboxes"] == "" {
			t.Fatalf("latency is not measured, and Google Cloud's own monitoring is where it is: %+v", h.NotMeasured)
		}
	})

	t.Run("a component near its memory limit", func(t *testing.T) {
		c := cluster()
		c.use["openwork-ee-api-6c9f7d-x2kqp api"] = [2]string{"140m", "481Mi"}
		h := readHealthOf(t, a, c)
		want := "Under strain: OpenWork server is at 94% of its memory limit: container api in pod openwork-ee-api-6c9f7d-x2kqp uses 481 MiB of 512 MiB."
		if h.Level != "strain" || h.Verdict.Tone != "warn" || h.Verdict.Text != want || h.NextComponent != "app" || !strings.Contains(h.Next, "memory limit") {
			t.Fatalf("verdict %q, next %q (%s)", h.Verdict.Text, h.Next, h.Level)
		}
		app := healthComponentByID(t, h, "app")
		if app.Level != "strain" || *app.Memory.Peak != 94 || healthComponentByID(t, h, "database").Level != "healthy" {
			t.Fatalf("only the application is under strain: %+v", h.Components)
		}
		// Just under the threshold is not strain.
		c = cluster()
		c.use["openwork-ee-api-6c9f7d-x2kqp api"] = [2]string{"140m", "455Mi"}
		if h := readHealthOf(t, a, c); h.Level != "healthy" {
			t.Fatalf("89%% of a limit is under the %d%% threshold: %+v", healthRules.NearLimit, h.Verdict)
		}
	})

	t.Run("a component restarting after an out-of-memory kill", func(t *testing.T) {
		c := cluster()
		c.stopped("openwork-ee-api-6c9f7d-x2kqp", 5, "OOMKilled", 2*time.Minute, "CrashLoopBackOff")
		delete(c.use, "openwork-ee-api-6c9f7d-x2kqp api")
		c.ready["openwork-ee-api"] = 1
		h := readHealthOf(t, a, c)
		want := "Failing: OpenWork server keeps restarting: container api in pod openwork-ee-api-6c9f7d-x2kqp has restarted 5 times since its pod started, the last time 2 minutes ago: killed for running out of memory. 1 more finding is listed below."
		if h.Level != "failing" || h.Verdict.Tone != "bad" || h.Verdict.Text != want || h.NextComponent != "app" || !strings.Contains(h.Next, "memory limit") {
			t.Fatalf("verdict %q, next %q (%s)", h.Verdict.Text, h.Next, h.Level)
		}
		app := healthComponentByID(t, h, "app")
		if app.Level != "failing" || app.Restarts != 5 || app.OOMKills != 1 || app.LastRestart.IsZero() || app.Ready != 3 {
			t.Fatalf("the application counts its restarts and its out-of-memory kill: %+v", app)
		}
		if len(h.Findings) != 2 || h.Findings[1].Level != "strain" || h.Findings[1].Text != "has 3 of its 4 replicas ready" {
			t.Fatalf("the replicas that are not ready are a second finding: %+v", h.Findings)
		}
		// One restart yesterday is strain; one two days ago is in the past.
		c = cluster()
		c.stopped("openwork-database-0", 1, "Error", 20*time.Hour, "")
		if h := readHealthOf(t, a, c); h.Level != "strain" || !strings.Contains(h.Verdict.Text, "MySQL database had container mysql in pod openwork-database-0 restart 20 hours ago: it exited with an error") {
			t.Fatalf("a restart in the last day is strain: %+v", h.Verdict)
		}
		c = cluster()
		c.stopped("openwork-database-0", 9, "OOMKilled", 49*time.Hour, "")
		if h := readHealthOf(t, a, c); h.Level != "healthy" || healthComponentByID(t, h, "database").Restarts != 0 {
			t.Fatalf("restarts that ended before the last day do not count: %+v", h.Verdict)
		}
	})

	t.Run("a pod that cannot be scheduled", func(t *testing.T) {
		c := cluster()
		pod := c.pods["openwork-ee-api-6c9f7d-y3lrq"]
		pod["spec"].(map[string]any)["nodeName"] = ""
		pod["status"] = map[string]any{"phase": "Pending", "conditions": []map[string]string{{"type": "PodScheduled", "status": "False", "reason": "Unschedulable", "message": "0/2 nodes are available: 2 Insufficient memory."}}}
		delete(c.use, "openwork-ee-api-6c9f7d-y3lrq api")
		c.ready["openwork-ee-api"] = 1
		h := readHealthOf(t, a, c)
		if h.Level != "strain" || !strings.Contains(h.Verdict.Text, "OpenWork server has a pod waiting for a node: no node has room for openwork-ee-api-6c9f7d-y3lrq. The scheduler said: 0/2 nodes are available: 2 Insufficient memory.") {
			t.Fatalf("verdict %q (%s)", h.Verdict.Text, h.Level)
		}
		app := healthComponentByID(t, h, "app")
		if len(app.Pending) != 1 || app.Pending[0].Pod != "openwork-ee-api-6c9f7d-y3lrq" || !strings.Contains(app.Pending[0].Reason, "Insufficient memory") {
			t.Fatalf("the pod and the scheduler's reason: %+v", app.Pending)
		}
		// A pod that is not running has no reading, and that is not a gap.
		if len(h.Missing) != 0 || app.Memory.Used != "585 MiB" {
			t.Fatalf("a pending pod uses nothing: missing %v, memory %+v", h.Missing, app.Memory)
		}
	})

	t.Run("a node under memory pressure", func(t *testing.T) {
		c := cluster()
		c.nodes["gke-shop-pool-2"]["status"].(map[string]any)["conditions"] = []map[string]string{{"type": "MemoryPressure", "status": "True"}, {"type": "Ready", "status": "True"}}
		c.nodeUse["gke-shop-pool-2"] = [2]string{"900m", "12.4Gi"}
		h := readHealthOf(t, a, c)
		if h.Level != "strain" || h.Verdict.Text != "Under strain: Node gke-shop-pool-2 reports memory pressure: the node is short of memory. 1 more finding is listed below." || h.NextComponent != "" {
			t.Fatalf("verdict %q (%s)", h.Verdict.Text, h.Level)
		}
		if n := h.Nodes[0]; n.Name != "gke-shop-pool-2" || n.Level != "strain" || len(n.Conditions) != 1 || *n.Memory.Percent != 95 {
			t.Fatalf("the node under pressure is first, with its condition and use: %+v", h.Nodes)
		}
		if h.Findings[1].Text != "uses 95% of the memory it can allocate: 12.4 GiB of 13 GiB" || healthComponentByID(t, h, "app").Level != "healthy" {
			t.Fatalf("the node is the cause, not a component: %+v", h.Findings)
		}
	})

	t.Run("no metrics source", func(t *testing.T) {
		c := cluster()
		c.answers["-n "+p.Namespace+" top pods --containers --no-headers"] = "ERR:error: Metrics API not available"
		c.answers["top nodes --no-headers"] = "ERR:error: Metrics API not available"
		h := readHealthOf(t, a, c)
		if h.Level != "unmeasured" || h.Verdict.Tone == "good" || strings.Contains(h.Verdict.Text, "Healthy") || !strings.Contains(h.Verdict.Text, "CPU and memory in use") {
			t.Fatalf("missing numbers are never a healthy verdict: %+v", h.Verdict)
		}
		if h.Metrics.Available || !strings.Contains(strings.Join(h.Metrics.HowTo, " "), "metrics-server") || !strings.Contains(strings.Join(h.Metrics.HowTo, " "), "GKE installs it") || !strings.Contains(h.Next, "metrics source") {
			t.Fatalf("it says how to add a metrics source: %+v next %q", h.Metrics, h.Next)
		}
		app := healthComponentByID(t, h, "app")
		if app.Level != "unmeasured" || app.Memory.Used != "" || app.Memory.Percent != nil || app.Memory.Unmeasured == "" || app.Memory.Limit != "2 GiB" || app.Containers[0].CPU.Used != "" {
			t.Fatalf("no reading is no number, not zero: %+v", app)
		}
		if n := h.Nodes[0]; n.Memory.Used != "" || n.Memory.Percent != nil || n.Memory.Limit != "13 GiB" || n.Level != "unmeasured" {
			t.Fatalf("a node with no reading shows what it can allocate and no use: %+v", n)
		}
		// Restarts and node conditions need no metrics source.
		c.stopped("openwork-ee-api-6c9f7d-x2kqp", 4, "OOMKilled", 5*time.Minute, "")
		c.nodes["gke-shop-pool-1"]["status"].(map[string]any)["conditions"] = []map[string]string{{"type": "DiskPressure", "status": "True"}, {"type": "Ready", "status": "True"}}
		h = readHealthOf(t, a, c)
		if h.Level != "failing" || !strings.Contains(h.Verdict.Text, "keeps restarting") || len(h.Findings) != 2 || h.Findings[1].Text != "reports disk pressure: the node is short of disk space" {
			t.Fatalf("restarts and node pressure are still found: %+v", h.Findings)
		}
		// A metrics source that exists and does not answer says that instead.
		c = cluster()
		c.answers["-n "+p.Namespace+" top pods --containers --no-headers"] = "ERR:error: metrics not available yet"
		if h := readHealthOf(t, a, c); h.Level != "unmeasured" || len(h.Metrics.HowTo) != 0 || !strings.Contains(h.Metrics.Note, "did not answer") {
			t.Fatalf("a source that did not answer is not a missing one: %+v", h.Metrics)
		}
	})

	t.Run("nodes that cannot be listed", func(t *testing.T) {
		c := cluster()
		c.answers["get nodes -o json"] = "ERR:Error from server (Forbidden): nodes is forbidden"
		h := readHealthOf(t, a, c)
		if h.Level != "unmeasured" || len(h.Nodes) != 0 || h.NodesNote == "" || !strings.Contains(h.Verdict.Text, "the nodes") || healthComponentByID(t, h, "app").Level != "healthy" {
			t.Fatalf("components are read, the nodes are named as not read: %+v", h)
		}
	})

	t.Run("an unreachable cluster", func(t *testing.T) {
		fakeTools(t, []string{"kubectl", "helm"}, map[string]string{run["contexts"]: p.Context})
		h := a.projectHealth(context.Background(), "shop", page2plan(t, a, "prj_one", "shop"))
		if h.Level != "unknown" || h.Verdict.Tone != "warn" || !strings.HasPrefix(h.Verdict.Text, "Couldn’t check: ") || len(h.Components) != 0 || len(h.Nodes) != 0 || len(h.NotMeasured) == 0 {
			t.Fatalf("a cluster that does not answer says why, as the other tabs do: %+v", h)
		}
		// No connection to a planned cloud cluster: nothing is deployed.
		fakeTools(t, []string{"kubectl", "helm"}, map[string]string{run["contexts"]: "kind-other"})
		h = a.projectHealth(context.Background(), "shop", page2plan(t, a, "prj_one", "shop"))
		if h.Level != "unknown" || h.Verdict.Tone != "idle" || !strings.HasPrefix(h.Verdict.Text, "Not deployed") {
			t.Fatalf("a cluster that does not exist yet: %+v", h.Verdict)
		}
		// A reachable cluster with no release has nothing to measure.
		fakeTools(t, []string{"kubectl", "helm"}, map[string]string{run["contexts"]: p.Context, run["list"]: `[]`})
		h = a.projectHealth(context.Background(), "shop", page2plan(t, a, "prj_one", "shop"))
		if h.Level != "none" || !strings.HasPrefix(h.Verdict.Text, "Not deployed") {
			t.Fatalf("nothing deployed: %+v", h.Verdict)
		}
	})
}

// The route reads only an environment saved for the project it is asked
// about, and stores nothing beside the plan.
func TestProjectHealthRoute(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	server := fakeProjectServer(t, "inst_one", "prj_one")
	a, base := startLocalConsole(t, settings{URL: server.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)
	var p environmentPlan
	req := change{"name": "shop", "preset": "openwork", "destination": "gcp", "account": "demo-project", "location": "us-central1",
		"adminEmail": "owner@example.test", "database": "container", "cache": "container", "installation": "inst_one", "projectId": "prj_one"}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &p); code != 200 {
		t.Fatalf("save: %d %s", code, msg)
	}
	kubectl := "kubectl --context " + p.Context + " -n " + p.Namespace + " "
	newHealthCluster(t, p, map[string]string{
		"contexts": "kubectl config get-contexts -o name",
		"list":     "helm list --kube-context " + p.Context + " --namespace " + p.Namespace + " --filter ^openwork-ee$ --deployed --failed --pending --uninstalling -o json",
		"release":  kubectl + "get deployments,statefulsets -l app.kubernetes.io/instance=openwork-ee -o json",
		"services": kubectl + "get deployments,statefulsets -l differently.dev/stack=openwork -o json",
	}).install()
	get := func(query url.Values) (int, string) {
		t.Helper()
		return body(t)(c.Get(base + "/local/projects/health?" + query.Encode()))
	}
	code, text := get(url.Values{"project": {"prj_one"}, "environment": {"shop"}})
	var h projectHealth
	if code != http.StatusOK || json.Unmarshal([]byte(text), &h) != nil || h.Level != "healthy" || h.Environment != "shop" || h.Near.Limit != healthRules.NearLimit {
		t.Fatalf("GET health: %d %s", code, text)
	}
	if strings.Contains(text, healthSecret) {
		t.Fatalf("the answer repeats a value from a pod:\n%s", text)
	}
	for _, query := range []url.Values{{"project": {"prj_one"}, "environment": {"other"}}, {"project": {"prj_two"}, "environment": {"shop"}}, {}} {
		if code, text := get(query); code != http.StatusNotFound {
			t.Errorf("GET health %v: %d %s, want 404", query, code, text)
		}
	}
	// Nothing read here is stored: the other tabs' records are not written.
	for _, name := range []string{planObservedFile, planActivityFile} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(p.File), name)); err == nil {
			t.Errorf("reading health wrote %s beside the plan", name)
		}
	}
}

func TestHealthQuantities(t *testing.T) {
	for in, want := range map[string]int64{"250m": 250, "1": 1000, "0.5": 500, "1500m": 1500, "2500000n": 3, "100u": 0} {
		if got, ok := milliCPU(in); !ok || got != want {
			t.Errorf("CPU %q = %d %v, want %d", in, got, ok, want)
		}
	}
	for in, want := range map[string]int64{"512Mi": 512 << 20, "1Gi": 1 << 30, "128974848": 128974848, "129M": 129e6, "1.5Gi": 3 << 29, "64Ki": 64 << 10} {
		if got, ok := memoryBytes(in); !ok || got != want {
			t.Errorf("memory %q = %d %v, want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "<unknown>", "abc", "-1"} {
		if _, ok := quantity(in); ok {
			t.Errorf("%q is not a quantity", in)
		}
	}
	for b, want := range map[int64]string{512 << 20: "512 MiB", 3 << 29: "1.5 GiB", 2 << 30: "2 GiB", 64 << 10: "64 KiB"} {
		if got := memoryWords(b); got != want {
			t.Errorf("memory %d reads %q, want %q", b, got, want)
		}
	}
	for m, want := range map[int64]string{250: "0.25 cores", 1000: "1 core", 3: "0.003 cores", 2000: "2 cores"} {
		if got := cpuWords(m); got != want {
			t.Errorf("CPU %d reads %q, want %q", m, got, want)
		}
	}
	// The words of the rule carry the thresholds the verdict uses.
	rules := strings.Join(healthRuleWords(), " ")
	for _, want := range []string{fmt.Sprintf("%d%% or more of its memory limit", healthRules.NearLimit), fmt.Sprintf("restarted %d or more times", healthRules.RestartLoop), fmt.Sprintf("last %d hours", int(healthRules.Recent.Hours()))} {
		if !strings.Contains(rules, want) {
			t.Errorf("the rule does not say %q:\n%s", want, rules)
		}
	}
}
