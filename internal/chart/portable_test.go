package chart

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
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
	for _, o := range p.Objects {
		if o.Kind == "Deployment" && strings.HasSuffix(o.Name, "-api") {
			if a := o.Workload.Autoscale; a == nil || *a != (PortableAutoscale{Target: "Deployment check-api", Min: 1, Max: 4, CPU: 70}) {
				t.Errorf("the API's autoscale: %+v", a)
			}
		}
	}
	count := map[string]int{}
	for _, o := range p.Objects {
		count[o.Kind+"/"+o.Role]++
	}
	for what, n := range map[string]int{
		"Deployment/" + RoleService: 4, "Service/" + RoleAddress: 4, "Ingress/" + RoleIngress: 2, "CronJob/" + RoleSchedule: 3,
		"Job/" + RoleMigration: 1, "ConfigMap/" + RoleConfig: 1, "Secret/" + RoleSecret: 1, "PersistentVolumeClaim/" + RoleVolume: 1,
		"HorizontalPodAutoscaler/" + RoleAutoscale: 1,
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

// A HorizontalPodAutoscaler of autoscaling/v1, v2 or v2beta1 lands on the
// Deployment it scales: its minimum, maximum and CPU target, with
// Kubernetes's defaults where the chart leaves them out.
func TestAnAutoscalerLandsOnItsDeployment(t *testing.T) {
	deployment := "kind: Deployment\napiVersion: apps/v1\nmetadata: {name: web}\nspec:\n  selector: {matchLabels: {app: w}}\n  template:\n    metadata: {labels: {app: w}}\n    spec:\n      containers: [{name: web, image: x:1.0, resources: {requests: {cpu: 250m}}}]\n---\n"
	for _, tc := range []struct {
		name, hpa string
		want      PortableAutoscale
		note      bool
	}{
		{"v2", "apiVersion: autoscaling/v2\nspec:\n  scaleTargetRef: {apiVersion: apps/v1, kind: Deployment, name: web}\n  minReplicas: 2\n  maxReplicas: 6\n  metrics: [{type: Resource, resource: {name: cpu, target: {type: Utilization, averageUtilization: 65}}}]\n",
			PortableAutoscale{Target: "Deployment web", Min: 2, Max: 6, CPU: 65}, false},
		{"v2 defaults", "apiVersion: autoscaling/v2\nspec: {scaleTargetRef: {kind: Deployment, name: web}, maxReplicas: 3}\n",
			PortableAutoscale{Target: "Deployment web", Min: 1, Max: 3, CPU: 80}, false},
		{"v1", "apiVersion: autoscaling/v1\nspec: {scaleTargetRef: {kind: Deployment, name: web}, minReplicas: 1, maxReplicas: 4, targetCPUUtilizationPercentage: 50}\n",
			PortableAutoscale{Target: "Deployment web", Min: 1, Max: 4, CPU: 50}, false},
		{"v2beta1", "apiVersion: autoscaling/v2beta1\nspec:\n  scaleTargetRef: {kind: Deployment, name: web}\n  maxReplicas: 5\n  metrics: [{type: Resource, resource: {name: cpu, targetAverageUtilization: 75}}]\n",
			PortableAutoscale{Target: "Deployment web", Min: 1, Max: 5, CPU: 75}, false},
		{"behavior", "apiVersion: autoscaling/v2\nspec:\n  scaleTargetRef: {kind: Deployment, name: web}\n  maxReplicas: 3\n  behavior: {scaleDown: {stabilizationWindowSeconds: 60}}\n",
			PortableAutoscale{Target: "Deployment web", Min: 1, Max: 3, CPU: 80}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := PortableOf([]byte(deployment+"kind: HorizontalPodAutoscaler\nmetadata: {name: web}\n"+tc.hpa), "check")
			if err != nil {
				t.Fatal(err)
			}
			var scaled, hpa *PortableObject
			for i := range p.Objects {
				switch p.Objects[i].Kind {
				case "Deployment":
					scaled = &p.Objects[i]
				case "HorizontalPodAutoscaler":
					hpa = &p.Objects[i]
				}
			}
			if scaled == nil || hpa == nil {
				t.Fatalf("objects: %+v", p.Objects)
			}
			if a := scaled.Workload.Autoscale; a == nil || *a != tc.want {
				t.Errorf("the Deployment's autoscale: %+v, want %+v", a, tc.want)
			}
			if hpa.Role != RoleAutoscale || hpa.Autoscale == nil || *hpa.Autoscale != tc.want {
				t.Errorf("the autoscaler: role %q, %+v", hpa.Role, hpa.Autoscale)
			}
			for _, n := range platform.All {
				f := p.Fit(n)
				if !f.Runs {
					t.Errorf("%s: %v", n, f.Reasons)
				}
				noted := strings.Contains(strings.Join(f.Notes, "\n"), "its behavior (how fast it scales up and down) is not carried over")
				if want := tc.note && n != platform.Cluster; noted != want {
					t.Errorf("%s: noted the behavior: %v, want %v (%v)", n, noted, want, f.Notes)
				}
			}
		})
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
		{"whole secret as files", "kind: Deployment\nmetadata: {name: f}\n" + pod("      volumes: [{name: v, secret: {secretName: keys}}]\n      containers:\n        - {name: x, image: x:1.0, volumeMounts: [{name: v, mountPath: /etc/keys}]}\n"), "container x mounts every key of Secret keys in /etc/keys", []platform.Name{platform.CloudRun}},
		{"load balancer", "kind: Service\nmetadata: {name: lb}\nspec: {type: LoadBalancer, ports: [{port: 80}]}\n", "a Service of type LoadBalancer", nil},
		{"post-install hook", "kind: Job\napiVersion: batch/v1\nmetadata: {name: p, annotations: {helm.sh/hook: post-install}}\n" + pod(container), "a Job run by the Helm hook post-install", nil},
		{"plain job", "kind: Job\napiVersion: batch/v1\nmetadata: {name: j}\n" + pod(container), "a Job that is not the migration hook", nil},
		{"autoscaler of nothing", "kind: HorizontalPodAutoscaler\napiVersion: autoscaling/v2\nmetadata: {name: a}\n", "names nothing to scale", nil},
		{"autoscaler of another chart", "kind: HorizontalPodAutoscaler\napiVersion: autoscaling/v2\nmetadata: {name: a}\nspec: {scaleTargetRef: {kind: Deployment, name: elsewhere}, maxReplicas: 3}\n", "scales Deployment elsewhere, which is not one of the chart's Deployments", nil},
		{"autoscaler on memory", "kind: Deployment\nmetadata: {name: m}\n" + pod(container) + "---\nkind: HorizontalPodAutoscaler\napiVersion: autoscaling/v2\nmetadata: {name: a}\nspec:\n  scaleTargetRef: {kind: Deployment, name: m}\n  maxReplicas: 3\n  metrics: [{type: Resource, resource: {name: memory, target: {type: Utilization, averageUtilization: 70}}}]\n", "scales on memory as Utilization, and a container service follows only the CPU", nil},
		{"autoscaler on a custom metric", "kind: Deployment\nmetadata: {name: m}\n" + pod(container) + "---\nkind: HorizontalPodAutoscaler\napiVersion: autoscaling/v2\nmetadata: {name: a}\nspec:\n  scaleTargetRef: {kind: Deployment, name: m}\n  maxReplicas: 3\n  metrics: [{type: Pods, pods: {metric: {name: queue}, target: {type: AverageValue, averageValue: 5}}}]\n", "scales on pods metric", nil},
		{"two autoscalers", "kind: Deployment\nmetadata: {name: m}\n" + pod(container) + "---\nkind: HorizontalPodAutoscaler\napiVersion: autoscaling/v1\nmetadata: {name: a}\nspec: {scaleTargetRef: {kind: Deployment, name: m}, maxReplicas: 3}\n---\nkind: HorizontalPodAutoscaler\napiVersion: autoscaling/v1\nmetadata: {name: b}\nspec: {scaleTargetRef: {kind: Deployment, name: m}, maxReplicas: 5}\n", "Deployment m is scaled by 2 HorizontalPodAutoscalers (a, b)", nil},
		{"autoscaled volume", "kind: PersistentVolumeClaim\nmetadata: {name: data}\nspec: {accessModes: [ReadWriteOnce]}\n---\nkind: Deployment\nmetadata: {name: one}\nspec:\n  selector: {matchLabels: {app: m}}\n  template:\n    metadata: {labels: {app: m}}\n    spec:\n      volumes: [{name: d, persistentVolumeClaim: {claimName: data}}]\n" + container + "---\nkind: HorizontalPodAutoscaler\napiVersion: autoscaling/v2\nmetadata: {name: a}\nspec: {scaleTargetRef: {kind: Deployment, name: one}, maxReplicas: 2}\n", "is ReadWriteOnce and used by Deployment one", nil},
		{"pod field", "kind: Deployment\nmetadata: {name: e}\n" + pod("      containers:\n        - name: x\n          image: x:1.0\n          env: [{name: POD_IP, valueFrom: {fieldRef: {fieldPath: status.podIP}}}]\n"), "takes POD_IP from the pod's own field status.podIP", nil},
		{"init container", "kind: Deployment\nmetadata: {name: i}\n" + pod("      initContainers: [{name: wait, image: x:1.0}]\n"+container), "has init containers (wait)", []platform.Name{platform.CloudRun}},
		{"two listeners", "kind: Deployment\nmetadata: {name: s}\n" + pod("      containers:\n        - {name: a, image: x:1.0, ports: [{containerPort: 80}]}\n        - {name: b, image: x:1.0, ports: [{containerPort: 81}]}\n"), "has 2 containers that listen (a, b)", []platform.Name{platform.CloudRun, platform.ContainerApps}},
		{"two ports", "kind: Service\nmetadata: {name: two}\nspec: {ports: [{port: 80}, {port: 9090}]}\n", "has 2 ports, and a Cloud Run service takes requests on one", []platform.Name{platform.CloudRun}},
		{"filestore too big", "kind: PersistentVolumeClaim\nmetadata: {name: data}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 64Ti}}}\n---\nkind: Deployment\nmetadata: {name: one}\n" + pod("      volumes: [{name: d, persistentVolumeClaim: {claimName: data}}]\n"+container), "a Filestore share, which holds at most 63.9 TiB", []platform.Name{platform.CloudRun}},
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

// A Secret mounted as files says which key lands at which path, so a
// platform without Kubernetes can put the file there: the certificate
// authority a need hands out is mounted this way.
func TestAMountedSecretSaysWhichFileIsWhere(t *testing.T) {
	p, err := PortableOf([]byte(`apiVersion: apps/v1
kind: Deployment
metadata: {name: app}
spec:
  selector: {matchLabels: {app: app}}
  template:
    metadata: {labels: {app: app}}
    spec:
      containers:
        - name: app
          image: example/app:1
          env: [{name: NODE_EXTRA_CA_CERTS, value: /etc/app/ca/ca-bundle.pem}]
          volumeMounts:
            - {name: ca, mountPath: /etc/app/ca, readOnly: true}
            - {name: all, mountPath: /etc/app/all}
            - {name: one, mountPath: /etc/app/root.pem, subPath: root.pem}
      volumes:
        - name: ca
          secret: {secretName: app, items: [{key: CA_CERTIFICATE, path: ca-bundle.pem}]}
        - name: all
          configMap: {name: app-config}
        - name: one
          configMap: {name: app-roots, items: [{key: ROOT, path: root.pem}]}
`), "app")
	if err != nil {
		t.Fatal(err)
	}
	var mounts []PortableMount
	for _, o := range p.Objects {
		if o.Workload != nil {
			mounts = o.Workload.Containers[0].Mounts
		}
	}
	want := []PortableMount{
		{Path: "/etc/app/ca", Volume: "ca", Source: "Secret app", Files: []PortableFile{{Key: "CA_CERTIFICATE", Path: "/etc/app/ca/ca-bundle.pem"}}},
		{Path: "/etc/app/all", Volume: "all", Source: "ConfigMap app-config"},
		{Path: "/etc/app/root.pem", Volume: "one", Source: "ConfigMap app-roots", SubPath: "root.pem", Files: []PortableFile{{Key: "ROOT", Path: "/etc/app/root.pem"}}},
	}
	if !reflect.DeepEqual(mounts, want) {
		t.Errorf("mounts\n%+v\nwant\n%+v", mounts, want)
	}
	// The key it mounts is one the chart reads from the Secret.
	for _, o := range p.Objects {
		if o.Kind == "Secret" && o.Name == "app" && (o.Data == nil || !reflect.DeepEqual(o.Data.Keys, []string{"CA_CERTIFICATE"})) {
			t.Errorf("Secret app reads keys %+v, want CA_CERTIFICATE", o.Data)
		}
	}
}

// Cloud Run mounts each key of a Secret on its own, in a directory that
// holds that file alone: the mounts it cannot place are refused there.
func TestCloudRunRefusesSecretFilesItCannotPlace(t *testing.T) {
	pod := func(extra string) string {
		return "spec:\n  replicas: 1\n  selector: {matchLabels: {app: x}}\n  template:\n    metadata: {labels: {app: x}}\n    spec:\n" + extra
	}
	for _, tc := range []struct{ name, manifest, says string }{
		{"every key of a secret", "kind: Deployment\nmetadata: {name: f}\n" + pod("      volumes: [{name: v, secret: {secretName: app}}]\n      containers:\n        - {name: x, image: x:1.0, volumeMounts: [{name: v, mountPath: /etc/app}]}\n"), "mounts every key of Secret app in /etc/app, and Cloud Run mounts each key on its own"},
		{"two keys in one directory", "kind: Deployment\nmetadata: {name: f}\n" + pod("      volumes: [{name: v, secret: {secretName: app, items: [{key: CA, path: ca.pem}, {key: KEY, path: key.pem}]}}]\n      containers:\n        - {name: x, image: x:1.0, volumeMounts: [{name: v, mountPath: /etc/app/tls}]}\n"), "puts key CA of Secret app and key KEY of Secret app in /etc/app/tls"},
		{"a secret in /proc", "kind: Deployment\nmetadata: {name: f}\n" + pod("      volumes: [{name: v, secret: {secretName: app, items: [{key: CA, path: ca.pem}]}}]\n      containers:\n        - {name: x, image: x:1.0, volumeMounts: [{name: v, mountPath: /proc/app}]}\n"), "Cloud Run mounts no secret in /proc/app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := PortableOf([]byte(tc.manifest), "check")
			if err != nil {
				t.Fatal(err)
			}
			if f := p.Fit(platform.CloudRun); f.Runs || !strings.Contains(strings.Join(f.Reasons, "\n"), tc.says) {
				t.Errorf("Cloud Run: runs %v, want refused saying %q; reasons: %v", f.Runs, tc.says, f.Reasons)
			}
		})
	}
}

// Cloud Run mounts a Secret's named key as a file in a directory of its
// own, and says that the image's own files there are hidden.
func TestCloudRunMountsANamedSecretKey(t *testing.T) {
	p, err := PortableOf([]byte(`kind: Deployment
apiVersion: apps/v1
metadata: {name: app}
spec:
  selector: {matchLabels: {app: app}}
  template:
    metadata: {labels: {app: app}}
    spec:
      containers:
        - name: app
          image: example/app:1
          volumeMounts: [{name: ca, mountPath: /etc/app/ca/ca-bundle.pem, subPath: ca-bundle.pem}]
      volumes:
        - name: ca
          secret: {secretName: app, items: [{key: CA_CERTIFICATE, path: ca-bundle.pem}]}
`), "app")
	if err != nil {
		t.Fatal(err)
	}
	f := p.Fit(platform.CloudRun)
	if !f.Runs {
		t.Fatalf("refused on Cloud Run: %v", f.Reasons)
	}
	if !slices.ContainsFunc(f.Notes, func(n string) bool {
		return strings.Contains(n, "key CA_CERTIFICATE of Secret app is the file /etc/app/ca/ca-bundle.pem; on Cloud Run /etc/app/ca holds that file alone")
	}) {
		t.Errorf("notes: %v", f.Notes)
	}
	// ECS writes the files itself; Container Apps mounts them from the vault.
	if !p.Fit(platform.ECS).Runs || !p.Fit(platform.ContainerApps).Runs {
		t.Errorf("ECS runs %v, Container Apps runs %v", p.Fit(platform.ECS).Runs, p.Fit(platform.ContainerApps).Runs)
	}
}

// Probes and ports are read field by field, for a platform to map: a named
// port resolved to its number, an exec probe's command, and Kubernetes's
// defaults for the timings the chart leaves out.
func TestProbesAreReadFieldByField(t *testing.T) {
	p, err := PortableOf([]byte(`kind: Deployment
apiVersion: apps/v1
metadata: {name: web}
spec:
  selector: {matchLabels: {app: w}}
  template:
    metadata: {labels: {app: w}}
    spec:
      containers:
        - name: web
          image: x:1.0
          ports: [{name: http, containerPort: 3000}, {containerPort: 9090}]
          readinessProbe: {httpGet: {path: /ready, port: http, scheme: HTTPS}, periodSeconds: 5}
          livenessProbe: {exec: {command: [/bin/check, --quick]}, failureThreshold: 6, timeoutSeconds: 2}
          startupProbe: {tcpSocket: {port: 9090}, initialDelaySeconds: 15}
`), "check")
	if err != nil {
		t.Fatal(err)
	}
	c := p.Objects[0].Workload.Containers[0]
	if len(c.NamedPorts) != 1 || c.NamedPorts["http"] != 3000 {
		t.Errorf("named ports: %v", c.NamedPorts)
	}
	want := []PortableProbe{
		{Kind: "readiness", How: "http", Path: "/ready", Scheme: "HTTPS", Port: 3000, PeriodSeconds: 5, TimeoutSeconds: 1, FailureThreshold: 3},
		{Kind: "liveness", How: "exec", Command: []string{"/bin/check", "--quick"}, PeriodSeconds: 10, TimeoutSeconds: 2, FailureThreshold: 6},
		{Kind: "startup", How: "tcp", Port: 9090, InitialDelaySeconds: 15, PeriodSeconds: 10, TimeoutSeconds: 1, FailureThreshold: 3},
	}
	got, _ := json.Marshal(c.Checks)
	wanted, _ := json.Marshal(want)
	if string(got) != string(wanted) {
		t.Errorf("checks:\n%s\nwant\n%s", got, wanted)
	}
}

// Gap 5: a claim one pod writes, whatever its access mode, is a Filestore
// share on Cloud Run and never a Cloud Storage bucket, which has no file
// locks. Only a ReadWriteMany claim several pods share is a bucket.
func TestCloudRunNeverPutsOnePodsClaimInABucket(t *testing.T) {
	deployment := func(name string, replicas int) string {
		return fmt.Sprintf("---\nkind: Deployment\nmetadata: {name: %s}\nspec:\n  replicas: %d\n  selector: {matchLabels: {app: %s}}\n  template:\n    metadata: {labels: {app: %s}}\n    spec:\n      volumes: [{name: d, persistentVolumeClaim: {claimName: data}}]\n      containers: [{name: x, image: x:1.0}]\n", name, replicas, name, name)
	}
	claim := func(mode string) string {
		return "---\nkind: PersistentVolumeClaim\nmetadata: {name: data}\nspec: {accessModes: [" + mode + "], resources: {requests: {storage: 5Gi}}}\n"
	}
	for _, tc := range []struct {
		name, manifest, storage string
	}{
		{"one pod, ReadWriteOnce", claim("ReadWriteOnce") + deployment("one", 1), CloudRunFilestore},
		{"one pod, ReadWriteOncePod", claim("ReadWriteOncePod") + deployment("one", 1), CloudRunFilestore},
		{"one pod, ReadWriteMany", claim("ReadWriteMany") + deployment("one", 1), CloudRunFilestore},
		{"three pods, ReadWriteMany", claim("ReadWriteMany") + deployment("many", 3), CloudRunBucket},
		{"two Deployments, ReadWriteMany", claim("ReadWriteMany") + deployment("a", 1) + deployment("b", 1), CloudRunBucket},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := PortableOf([]byte(tc.manifest), "check")
			if err != nil {
				t.Fatal(err)
			}
			var v *PortableVolume
			for _, o := range p.Objects {
				if o.Volume != nil {
					v = o.Volume
				}
			}
			if got := v.CloudRunStorage(); got != tc.storage {
				t.Errorf("Cloud Run storage %q, want %q", got, tc.storage)
			}
			f := p.Fit(platform.CloudRun)
			if !f.Runs {
				t.Fatalf("refused on Cloud Run: %v", f.Reasons)
			}
			notes := strings.Join(f.Notes, "\n")
			want := map[string]string{CloudRunFilestore: "a Filestore share over NFS, never a Cloud Storage bucket", CloudRunBucket: "a Cloud Storage bucket mounted with Cloud Storage FUSE, which has no file locks"}[tc.storage]
			if !strings.Contains(notes, want) {
				t.Errorf("the notes do not say %q:\n%s", want, notes)
			}
		})
	}
}

// On ECS a task that runs once reaches no Service by its name, so a
// migration that calls one is refused there. A helm test hook that calls one
// is not: only `helm test` runs it, on a cluster, and it is no rewrite.
func TestOnlyJobsThatRunOffAClusterMustReachAService(t *testing.T) {
	const app = `kind: Deployment
apiVersion: apps/v1
metadata: {name: api}
spec:
  selector: {matchLabels: {app: api}}
  template:
    metadata: {labels: {app: api}}
    spec:
      containers: [{name: api, image: x:1.0, ports: [{name: http, containerPort: 8080}]}]
---
kind: Service
apiVersion: v1
metadata: {name: api}
spec: {selector: {app: api}, ports: [{name: http, port: 8080}]}
`
	job := func(hook string) string {
		return `---
kind: Job
apiVersion: batch/v1
metadata: {name: probe, annotations: {helm.sh/hook: ` + hook + `}}
spec:
  template:
    spec:
      restartPolicy: Never
      containers: [{name: probe, image: x:1.0, env: [{name: API_URL, value: "http://api:8080"}]}]
`
	}
	p, err := PortableOf([]byte(app+job("test")), "check")
	if err != nil {
		t.Fatal(err)
	}
	if f := p.Fit(platform.ECS); !f.Runs {
		t.Errorf("a test hook keeps the chart off ECS: %v", f.Reasons)
	}
	if len(p.Rewrites) != 0 {
		t.Errorf("a test hook's value is rewritten: %+v", p.Rewrites)
	}
	p, err = PortableOf([]byte(app+job("pre-install,pre-upgrade")), "check")
	if err != nil {
		t.Fatal(err)
	}
	if f := p.Fit(platform.ECS); f.Runs || !strings.Contains(strings.Join(f.Reasons, "\n"), "Job probe, container probe, env API_URL") {
		t.Errorf("a migration that calls a Service by name runs on ECS: %v", f.Reasons)
	}
}

// A container that gives limits and no requests asks for its limits, as
// Kubernetes takes them: a platform that sizes by the request must not
// give it its smallest size.
func TestLimitsAloneAreTheRequests(t *testing.T) {
	p, err := PortableOf([]byte(`kind: Deployment
apiVersion: apps/v1
metadata: {name: web}
spec:
  selector: {matchLabels: {app: w}}
  template:
    metadata: {labels: {app: w}}
    spec:
      containers:
        - {name: limits, image: "x:1.0", resources: {limits: {cpu: "1", memory: 2Gi}}}
        - {name: both, image: "x:1.0", resources: {requests: {cpu: 250m, memory: 256Mi}, limits: {cpu: "1", memory: 2Gi}}}
        - {name: memory, image: "x:1.0", resources: {requests: {cpu: 250m}, limits: {memory: 1Gi}}}
`), "check")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range p.Objects[0].Workload.Containers {
		got[c.Name] = c.CPU + " " + c.Memory
	}
	want := map[string]string{"limits": "1 2Gi", "both": "250m 256Mi", "memory": "250m 1Gi"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requests %v, want %v", got, want)
	}
}

// One reading of an Ingress path for every container service: Exact is
// the path whole, Prefix the path and what is under it, "/" every path,
// and what each Ingress controller reads its own way has none.
func TestAnIngressPathHasOneReading(t *testing.T) {
	for _, tc := range []struct {
		path, pathType string
		match          string
		exact          bool
		why            string
	}{
		{"/", "Prefix", "/", false, ""},
		{"", "ImplementationSpecific", "/", false, ""},
		{"/*", "ImplementationSpecific", "/", false, ""},
		{"/", "Exact", "/", true, ""},
		{"/hook", "Exact", "/hook", true, ""},
		{"/hook/", "Exact", "/hook/", true, ""},
		{"/files/", "Prefix", "/files", false, ""},
		{"/api", "ImplementationSpecific", "", false, "its pathType, ImplementationSpecific, is read by each Ingress controller its own way; say Prefix or Exact"},
		{"/api", "", "", false, "its pathType, not given, is read by each Ingress controller its own way; say Prefix or Exact"},
		{"/api/.*", "Prefix", "", false, "its path is a pattern, which a container service does not match: give the path as it is requested"},
	} {
		match, exact, why := PortablePath{Path: tc.path, PathType: tc.pathType}.Match()
		if match != tc.match || exact != tc.exact || why != tc.why {
			t.Errorf("%q %s: %q %v %q, want %q %v %q", tc.path, tc.pathType, match, exact, why, tc.match, tc.exact, tc.why)
		}
	}
}

// A suspended CronJob says so in the portable form, for every platform to
// keep it from starting.
func TestASuspendedCronJobSaysSo(t *testing.T) {
	p, err := PortableOf([]byte(`kind: CronJob
apiVersion: batch/v1
metadata: {name: paused}
spec:
  schedule: "0 9 * * *"
  suspend: true
  jobTemplate: {spec: {template: {spec: {restartPolicy: Never, containers: [{name: job, image: "x:1.0"}]}}}}
`), "check")
	if err != nil {
		t.Fatal(err)
	}
	if w := p.Objects[0].Workload; w == nil || !w.Suspended {
		t.Errorf("the suspended CronJob: %+v", p.Objects[0].Workload)
	}
}

func reasonsOn(p *Portable, n platform.Name) string { return strings.Join(p.Fit(n).Reasons, "\n") }

// strategy: Recreate says the old pods stop before the new ones start. ECS
// keeps that as a setting. Cloud Run and Container Apps start the new
// revision while the old one runs, so a Recreate Deployment that mounts a
// claim is refused there, and one without a claim is a note of theirs.
func TestRecreateIsKeptOrRefused(t *testing.T) {
	deployment := func(strategy string, claim bool) string {
		volumes := ""
		if claim {
			volumes = "      volumes: [{name: d, persistentVolumeClaim: {claimName: data}}]\n"
		}
		return "---\nkind: PersistentVolumeClaim\nmetadata: {name: data}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 5Gi}}}\n" +
			"---\nkind: Deployment\nmetadata: {name: web}\nspec:\n  strategy: {type: " + strategy + "}\n  selector: {matchLabels: {app: w}}\n  template:\n    metadata: {labels: {app: w}}\n    spec:\n" +
			volumes + "      containers: [{name: x, image: \"x:1.0\"}]\n"
	}
	of := func(manifest string) (*Portable, *PortableWorkload) {
		p, err := PortableOf([]byte(manifest), "check")
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range p.Objects {
			if o.Workload != nil {
				return p, o.Workload
			}
		}
		t.Fatal("no workload")
		return nil, nil
	}
	p, w := of(deployment("Recreate", true))
	if !w.Recreate {
		t.Error("strategy: Recreate is not read")
	}
	if !p.Fit(platform.ECS).Runs {
		t.Errorf("ECS refuses it: %s", reasonsOn(p, platform.ECS))
	}
	for n, title := range map[platform.Name]string{platform.CloudRun: "Cloud Run", platform.ContainerApps: "Container Apps"} {
		want := "Deployment web: says strategy: Recreate and mounts PersistentVolumeClaim data, so its pods must stop before the new ones start; " + title + " starts the new revision while the old one runs, and both would write the volume"
		if got := reasonsOn(p, n); got != want {
			t.Errorf("%s:\n got %s\nwant %s", n, got, want)
		}
	}
	p, w = of(deployment("Recreate", false))
	if !w.Recreate {
		t.Error("strategy: Recreate is not read without a claim")
	}
	for _, n := range containerPlatforms() {
		if !p.Fit(n).Runs {
			t.Errorf("%s refuses a Recreate Deployment with no claim: %s", n, reasonsOn(p, n))
		}
	}
	if p, w = of(deployment("RollingUpdate", true)); w.Recreate || !p.Fit(platform.CloudRun).Runs || !p.Fit(platform.ContainerApps).Runs {
		t.Errorf("a rolling update with a claim: recreate %v, %s %s", w.Recreate, reasonsOn(p, platform.CloudRun), reasonsOn(p, platform.ContainerApps))
	}
}

// One folder of a volume at a path (subPath) is something Container Apps
// mounts. ECS and Cloud Run mount a volume whole, which would put the
// container at another place in the volume, so they refuse.
func TestASubPathOfAVolumeIsKeptOrRefused(t *testing.T) {
	p, err := PortableOf([]byte(`kind: PersistentVolumeClaim
metadata: {name: data}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 5Gi}}}
---
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: w}}
  template:
    metadata: {labels: {app: w}}
    spec:
      volumes:
        - {name: d, persistentVolumeClaim: {claimName: data}}
        - {name: tmp, emptyDir: {}}
      containers:
        - name: x
          image: "x:1.0"
          volumeMounts:
            - {name: d, mountPath: /var/lib/app, subPath: app}
            - {name: tmp, mountPath: /tmp}
`), "check")
	if err != nil {
		t.Fatal(err)
	}
	for n, title := range map[platform.Name]string{platform.ECS: "ECS", platform.CloudRun: "Cloud Run"} {
		want := "Deployment web: container x mounts app of volume d alone at /var/lib/app (subPath), and " + title + " mounts a volume whole: mount the volume, and read app in it"
		if got := reasonsOn(p, n); got != want {
			t.Errorf("%s:\n got %s\nwant %s", n, got, want)
		}
	}
	if !p.Fit(platform.ContainerApps).Runs {
		t.Errorf("Container Apps refuses a subPath: %s", reasonsOn(p, platform.ContainerApps))
	}
	var sub string
	for _, o := range p.Objects {
		if o.Workload != nil {
			sub = o.Workload.Containers[0].Mounts[0].SubPath
		}
	}
	if sub != "app" {
		t.Errorf("the mount's subPath is %q in the portable form, want app", sub)
	}
}

// A native sidecar is an init container that keeps running (restartPolicy:
// Always). A container service runs an init container to its end before it
// starts the others, so the pod would never start: refused on all three.
func TestANativeSidecarIsRefused(t *testing.T) {
	p, err := PortableOf([]byte(`kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: w}}
  template:
    metadata: {labels: {app: w}}
    spec:
      initContainers:
        - {name: proxy, image: "p:1.0", restartPolicy: Always}
      containers:
        - {name: x, image: "x:1.0"}
`), "check")
	if err != nil {
		t.Fatal(err)
	}
	want := "Deployment web: init container proxy keeps running beside the others (restartPolicy: Always), and a container service runs an init container to its end before it starts them: make it one of the pod's containers"
	for _, n := range containerPlatforms() {
		if got := reasonsOn(p, n); got != want {
			t.Errorf("%s:\n got %s\nwant %s", n, got, want)
		}
	}
}

// A CronJob's concurrencyPolicy is kept by a cluster alone: every container
// service starts a scheduled run whether or not the last one ended. Each is
// told so, for the CronJobs that say Forbid or Replace and no other: Allow
// is what they do anyway.
func TestAConcurrencyPolicyIsNotedOnEveryContainerService(t *testing.T) {
	cronJob := func(name, policy string) string {
		return "---\napiVersion: batch/v1\nkind: CronJob\nmetadata: {name: " + name + "}\nspec:\n  schedule: \"0 9 * * *\"\n" + policy +
			"  jobTemplate:\n    spec:\n      template:\n        spec:\n          restartPolicy: Never\n          containers:\n            - {name: job, image: \"ghcr.io/example/job:1.0.0\"}\n"
	}
	p, err := PortableOf([]byte(cronJob("alone", "  concurrencyPolicy: Forbid\n")+cronJob("latest", "  concurrencyPolicy: Replace\n")+
		cronJob("plain", "  concurrencyPolicy: Allow\n")+cronJob("silent", "")), "default")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
		notes := strings.Join(p.Fit(n).Notes, "\n")
		for _, want := range []string{
			"CronJob alone: it says concurrencyPolicy: Forbid, and a container service starts a scheduled run whether or not the last one ended; only a cluster keeps the policy",
			"CronJob latest: it says concurrencyPolicy: Replace, and a container service starts a scheduled run",
		} {
			if !strings.Contains(notes, want) {
				t.Errorf("%s: the notes lack %q:\n%s", n, want, notes)
			}
		}
		if strings.Contains(notes, "CronJob plain") || strings.Contains(notes, "CronJob silent") {
			t.Errorf("%s: a CronJob that allows two runs is noted:\n%s", n, notes)
		}
	}
	if notes := p.Fit(platform.Cluster).Notes; len(notes) != 0 {
		t.Errorf("a cluster keeps the policy and is told: %v", notes)
	}
}
