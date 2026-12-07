package chart

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
)

// go test ./internal/chart -run Portable -update writes the goldens again.
var update = flag.Bool("update", false, "write the portable form goldens again")

// golden compares a portable form with its file in testdata/portable.
func golden(t *testing.T, name string, p *Portable) {
	t.Helper()
	got, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", "portable", name+".json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (go test ./internal/chart -run Portable -update writes it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the portable form of %s differs from %s; go test ./internal/chart -run Portable -update writes it again, then read the diff:\n%s", name, path, got)
	}
}

func needsHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
}

// The goldens are each chart rendered by the real Helm the way the check
// renders it, with every part on: the first profile's widest render.
func TestPortableGoldens(t *testing.T) {
	needsHelm(t)
	for name, dir := range map[string]string{
		"hello":     "../../test/stacks/hello",
		"notes":     "../../examples/stacks/notes",
		"platforms": "../../test/stacks/platforms",
	} {
		t.Run(name, func(t *testing.T) {
			r, err := Check(context.Background(), Options{Dir: dir, Render: Helm})
			if err != nil {
				t.Fatal(err)
			}
			if !r.Met {
				t.Fatalf("%s does not meet the contract: %+v", dir, r.Items)
			}
			label := r.Renders[0]
			for _, l := range r.Renders {
				if strings.Contains(l, " and parts ") {
					label = l
					break
				}
			}
			golden(t, name, r.Portable[label])
			for _, f := range r.Platforms {
				if !f.Runs {
					t.Errorf("%s cannot run on %s: %v", dir, f.Platform, f.Reasons)
				}
			}
		})
	}
}

// The synthetic chart has the shape of a four-service application: every
// object the design's table lists, and services that call each other by
// each of the three address forms Cloud Run rewrites.
func TestTheSyntheticChartHasTheShapeItStandsFor(t *testing.T) {
	needsHelm(t)
	r, err := Check(context.Background(), Options{Dir: "../../test/stacks/platforms", Render: Helm})
	if err != nil {
		t.Fatal(err)
	}
	p := r.Portable[r.Renders[0]]
	count := map[string]int{}
	for _, o := range p.Objects {
		count[o.Kind+"/"+o.Role]++
	}
	for what, n := range map[string]int{
		"Deployment/" + RoleService: 4, "Service/" + RoleAddress: 4, "Ingress/" + RoleIngress: 2, "CronJob/" + RoleSchedule: 3,
		"Job/" + RoleMigration: 1, "ConfigMap/" + RoleConfig: 1, "Secret/" + RoleSecret: 1, "PersistentVolumeClaim/" + RoleVolume: 1,
	} {
		if count[what] != n {
			t.Errorf("%s: %d, want %d (all: %v)", what, count[what], n, count)
		}
	}
	want := map[string]string{
		"http://check-api:8080":                                  "https://{check-api}",
		"http://check-worker:9000":                               "https://{check-worker}",
		"http://check-api.check.svc.cluster.local:8080/internal": "https://{check-api}/internal",
		"http://check-web.check":                                 "https://{check-web}",
		"http://check-router.check:8000":                         "https://{check-router}",
	}
	seen := map[string]bool{}
	for _, rw := range p.Rewrites {
		if to, ok := want[rw.Value]; !ok || rw.To != to {
			t.Errorf("%s: %q → %q, want %q", rw.Where, rw.Value, rw.To, to)
		}
		seen[rw.Value] = true
	}
	for value := range want {
		if !seen[value] {
			t.Errorf("not rewritten: %s", value)
		}
	}
}

// A StatefulSet, a CustomResourceDefinition and its resource, a headless
// Service, and values that name a Service in forms Cloud Run cannot
// rewrite: each named, on the platforms it keeps the chart off.
func TestPortableNegativeCases(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "portable", "negative.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := PortableOf(b, "check")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "negative", p)
	if f := p.Fit(platform.Cluster); !f.Runs {
		t.Errorf("a cluster runs everything Helm renders: %v", f.Reasons)
	}
	for _, n := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
		f := p.Fit(n)
		text := strings.Join(f.Reasons, "\n")
		for _, says := range []string{
			"StatefulSet check-db: a StatefulSet gives each pod a name and a disk of its own",
			"CustomResourceDefinition widgets.example.com: a CustomResourceDefinition adds a kind to the Kubernetes API",
			"Widget check-widget: a custom resource (example.com/v1)",
			"Service check-db: a headless Service",
		} {
			if f.Runs || !strings.Contains(text, says) {
				t.Errorf("%s: want a reason saying %q, got:\n%s", n, says, text)
			}
		}
		rewrite := `Deployment check-app, container app, env DATABASE_HOST: "check-db:5432" names Service check-db in a form Cloud Run cannot rewrite`
		if got := strings.Contains(text, rewrite); got != (n == platform.CloudRun) {
			t.Errorf("%s: names the value Cloud Run cannot rewrite: %v, want %v", n, got, n == platform.CloudRun)
		}
	}
	rewrites := map[string]string{}
	for _, rw := range p.Rewrites {
		rewrites[rw.Where+" "+rw.Service] = rw.To
	}
	for where, to := range map[string]string{
		"Deployment check-app, container app, env SELF_URL check-app":     "https://{check-app}/",
		"Deployment check-app, container app, env APP_HOST check-app":     "{check-app}",
		"Deployment check-app, container app, env DATABASE_HOST check-db": "",
		"Deployment check-app, container app, env PEERS check-app":        "",
		"Deployment check-app, container app, env PEERS check-db":         "",
	} {
		if got, ok := rewrites[where]; !ok || got != to {
			t.Errorf("%s: %q (found %v), want %q", where, got, ok, to)
		}
	}
}

// What counts as naming a Service, and what Cloud Run makes of it.
func TestCloudRunRewritesOnlyAddresses(t *testing.T) {
	b := &builder{namespace: "shop"}
	services := map[string]bool{"api": true, "web": true}
	for _, tc := range []struct{ value, service, to string }{
		{"http://api:8080", "api", "https://{api}"},
		{"https://api:8443/v1/", "api", "https://{api}/v1/"},
		{"ws://api:8080/socket", "api", "wss://{api}/socket"},
		{"http://api", "api", "https://{api}"},
		{"api.shop", "api", "{api}"},
		{"api.shop:8080", "api", "{api}"},
		{"api.shop.svc", "api", "{api}"},
		{"http://api.shop.svc.cluster.local:8080/x", "api", "https://{api}/x"},
		{"api:8080", "api", ""},
		{"api", "api", ""},
		{"grpc://api:9000", "api", ""},
		{"postgres://user@api:5432/db", "api", ""},
		{"--upstream=http://api:8080", "api", ""},
	} {
		got := b.mentions(tc.value, services)
		if len(got) != 1 || got[0] != tc.service {
			t.Errorf("%q names %v, want %s", tc.value, got, tc.service)
			continue
		}
		if to := b.rewrite(tc.value, tc.service, services); to != tc.to {
			t.Errorf("%q → %q, want %q", tc.value, to, tc.to)
		}
	}
	// Words that only look like a Service are not one.
	for _, value := range []string{"https://web.shop.example.com", "web-assets", "the api is down", "apis:80", "api.other"} {
		if got := b.mentions(value, services); len(got) != 0 {
			t.Errorf("%q names %v, want none", value, got)
		}
	}
}

// Every chart object the design keeps on a cluster is refused on each
// container service with the object named; what the table lists runs.
func TestWhatStaysOnACluster(t *testing.T) {
	pod := func(extra string) string {
		return "spec:\n  replicas: 1\n  selector: {matchLabels: {app: x}}\n  template:\n    metadata: {labels: {app: x}}\n    spec:\n" + extra
	}
	container := "      containers:\n        - name: x\n          image: x:1.0\n"
	for _, tc := range []struct {
		name, manifest, says string
		on                   []platform.Name // where it is refused; all three when empty
	}{
		{"daemonset", "kind: DaemonSet\nmetadata: {name: d}\n" + pod(container), "a DaemonSet runs a pod on every node", nil},
		{"network policy", "kind: NetworkPolicy\napiVersion: networking.k8s.io/v1\nmetadata: {name: n}\n", "a NetworkPolicy the chart ships itself", nil},
		{"role", "kind: Role\napiVersion: rbac.authorization.k8s.io/v1\nmetadata: {name: r}\n", "a Role lets the application call the Kubernetes API", nil},
		{"role binding", "kind: ClusterRoleBinding\napiVersion: rbac.authorization.k8s.io/v1\nmetadata: {name: r}\n", "a ClusterRoleBinding lets the application call", nil},
		{"host path", "kind: Deployment\nmetadata: {name: h}\n" + pod("      volumes: [{name: v, hostPath: {path: /var/run}}]\n"+container), "mounts the node's path /var/run", nil},
		{"block volume", "kind: PersistentVolumeClaim\nmetadata: {name: b}\nspec: {volumeMode: Block, accessModes: [ReadWriteOnce]}\n", "a block device", nil},
		{"config as files", "kind: Deployment\nmetadata: {name: f}\n" + pod("      volumes: [{name: v, configMap: {name: settings}}]\n"+container), "mounts ConfigMap settings as files", nil},
		{"load balancer", "kind: Service\nmetadata: {name: lb}\nspec: {type: LoadBalancer, ports: [{port: 80}]}\n", "a Service of type LoadBalancer", nil},
		{"post-install hook", "kind: Job\napiVersion: batch/v1\nmetadata: {name: p, annotations: {helm.sh/hook: post-install}}\n" + pod(container), "a Job run by the Helm hook post-install", nil},
		{"plain job", "kind: Job\napiVersion: batch/v1\nmetadata: {name: j}\n" + pod(container), "a Job that is not the migration hook", nil},
		{"autoscaler", "kind: HorizontalPodAutoscaler\napiVersion: autoscaling/v2\nmetadata: {name: a}\n", "Differently has no translation of HorizontalPodAutoscaler", nil},
		{"pod field", "kind: Deployment\nmetadata: {name: e}\n" + pod("      containers:\n        - name: x\n          image: x:1.0\n          env: [{name: POD_IP, valueFrom: {fieldRef: {fieldPath: status.podIP}}}]\n"), "takes POD_IP from the pod's own field status.podIP", nil},
		{"init container", "kind: Deployment\nmetadata: {name: i}\n" + pod("      initContainers: [{name: wait, image: x:1.0}]\n"+container), "has init containers (wait)", []platform.Name{platform.CloudRun}},
		{"two listeners", "kind: Deployment\nmetadata: {name: s}\n" + pod("      containers:\n        - {name: a, image: x:1.0, ports: [{containerPort: 80}]}\n        - {name: b, image: x:1.0, ports: [{containerPort: 81}]}\n"), "has 2 containers that listen (a, b)", []platform.Name{platform.CloudRun, platform.ContainerApps}},
		{"two ports", "kind: Service\nmetadata: {name: two}\nspec: {ports: [{port: 80}, {port: 9090}]}\n", "has 2 ports, and a Cloud Run service takes requests on one", []platform.Name{platform.CloudRun}},
		{"shared volume", "kind: PersistentVolumeClaim\nmetadata: {name: data}\nspec: {accessModes: [ReadWriteOnce]}\n---\nkind: Deployment\nmetadata: {name: many}\nspec:\n  replicas: 3\n  selector: {matchLabels: {app: m}}\n  template:\n    metadata: {labels: {app: m}}\n    spec:\n      volumes: [{name: d, persistentVolumeClaim: {claimName: data}}]\n" + container, "is ReadWriteOnce and used by Deployment many", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := PortableOf([]byte(tc.manifest), "check")
			if err != nil {
				t.Fatal(err)
			}
			refused := tc.on
			if refused == nil {
				refused = containerPlatforms()
			}
			if f := p.Fit(platform.Cluster); !f.Runs {
				t.Errorf("cluster: %v", f.Reasons)
			}
			for _, n := range containerPlatforms() {
				f := p.Fit(n)
				want := false
				for _, r := range refused {
					want = want || r == n
				}
				if text := strings.Join(f.Reasons, "\n"); f.Runs == want || (want && !strings.Contains(text, tc.says)) {
					t.Errorf("%s: runs %v, want refused %v saying %q; reasons:\n%s", n, f.Runs, want, tc.says, text)
				}
			}
		})
	}
}
