package ecs

import (
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
)

// asks is a chart that asks what every container service must answer the
// same way: a size given as limits alone, an autoscaler that allows no
// replica, an Exact path beside a Prefix, and a suspended CronJob.
const asks = `
kind: Deployment
apiVersion: apps/v1
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - name: web
          image: example.com/web:1
          ports: [{name: http, containerPort: 8080}]
          resources: {limits: {cpu: "1", memory: 2Gi}}
---
kind: Service
apiVersion: v1
metadata: {name: web}
spec:
  selector: {app: web}
  ports: [{name: http, port: 80, targetPort: http}]
---
kind: Ingress
apiVersion: networking.k8s.io/v1
metadata: {name: web}
spec:
  tls: [{hosts: [web.example.com]}]
  rules:
    - host: web.example.com
      http:
        paths:
          - {path: /, pathType: Prefix, backend: {service: {name: web, port: {name: http}}}}
          - {path: /hook, pathType: Exact, backend: {service: {name: web, port: {name: http}}}}
          - {path: /files/, pathType: Prefix, backend: {service: {name: web, port: {name: http}}}}
---
kind: HorizontalPodAutoscaler
apiVersion: autoscaling/v2
metadata: {name: web}
spec: {scaleTargetRef: {kind: Deployment, name: web}, minReplicas: 0, maxReplicas: 3}
---
kind: CronJob
apiVersion: batch/v1
metadata: {name: report}
spec:
  schedule: "0 9 * * *"
  jobTemplate: {spec: {template: {spec: {restartPolicy: Never, containers: [{name: job, image: example.com/web:1}]}}}}
---
kind: CronJob
apiVersion: batch/v1
metadata: {name: paused}
spec:
  schedule: "0 9 * * *"
  suspend: true
  jobTemplate: {spec: {template: {spec: {restartPolicy: Never, containers: [{name: job, image: example.com/web:1}]}}}}
`

func asksInput(t *testing.T, manifests string) Input {
	t.Helper()
	p, err := chart.PortableOf([]byte(manifests), "ns")
	if err != nil {
		t.Fatal(err)
	}
	return input(p)
}

// A container that gives limits and no requests is sized by its limits,
// as Kubernetes takes them, not as the smallest task.
func TestLimitsAloneSizeTheTask(t *testing.T) {
	_, tr := render(t, asksInput(t, asks))
	if len(tr.Services) != 1 || tr.Services[0].Task.CPU != 1024 || tr.Services[0].Task.Memory != 2048 {
		t.Fatalf("the task of a container with limits of 1 CPU and 2Gi: %+v", tr.Services)
	}
}

// CPU tracking reads nothing from a service with no task, so nothing
// would start one again: an autoscaler that allows 0 keeps 1, and says so.
func TestAnAutoscalerKeepsAtLeastOneTask(t *testing.T) {
	main, tr := render(t, asksInput(t, asks))
	if !strings.Contains(main, "min_capacity       = 1") || strings.Contains(main, "min_capacity       = 0") {
		t.Errorf("the autoscaling target must keep one task:\n%s", main)
	}
	want := "Deployment web: its HorizontalPodAutoscaler allows 0 replicas, and on ECS a CPU target keeps at least 1"
	if !strings.Contains(strings.Join(tr.Notes, "\n"), want) {
		t.Errorf("notes %q lack %q", tr.Notes, want)
	}
}

// An Exact path is that path alone and wins over a prefix; a Prefix is
// the path and what is under it, whatever its trailing slash.
func TestAnExactPathIsNotAPrefix(t *testing.T) {
	main, _ := render(t, asksInput(t, asks))
	for _, want := range []string{`values = ["/hook"]`, `values = ["/files", "/files/*"]`} {
		if !strings.Contains(main, want) {
			t.Errorf("want %q in:\n%s", want, main)
		}
	}
	if strings.Contains(main, `"/hook/*"`) {
		t.Errorf("an Exact /hook must not serve what is under it:\n%s", main)
	}

	// What each Ingress controller reads its own way has no one meaning
	// here: refused, in the words every container service uses.
	_, err := Translate(asksInput(t, strings.Replace(asks, "{path: /hook, pathType: Exact,", "{path: /hook, pathType: ImplementationSpecific,", 1)))
	want := "Ingress web routes web.example.com/hook to Service web, and its pathType, ImplementationSpecific, is read by each Ingress controller its own way; say Prefix or Exact"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("want a refusal saying %q, got %v", want, err)
	}
}

// A suspended CronJob keeps its schedule, which starts nothing.
func TestASuspendedCronJobIsDisabled(t *testing.T) {
	main, tr := render(t, asksInput(t, asks))
	suspended := map[string]bool{}
	for _, s := range tr.Schedules {
		suspended[s.Workload] = s.Suspended
	}
	if !suspended["CronJob paused"] || suspended["CronJob report"] {
		t.Fatalf("suspended: %v", suspended)
	}
	if n := strings.Count(main, `= "DISABLED"`); n != 1 {
		t.Errorf("%d disabled schedules, want the suspended one alone:\n%s", n, main)
	}
}
