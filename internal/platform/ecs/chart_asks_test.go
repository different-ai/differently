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

// strategy: Recreate is a setting on ECS: no task of the old deployment
// stays while the new ones start. Every other service rolls as before.
func TestRecreateStopsTheOldTasksFirst(t *testing.T) {
	main, tr := render(t, asksInput(t, strings.Replace(asks, "spec:\n  selector: {matchLabels: {app: web}}", "spec:\n  strategy: {type: Recreate}\n  selector: {matchLabels: {app: web}}", 1)))
	if len(tr.Services) != 1 || !tr.Services[0].Recreate {
		t.Fatalf("the service of a Recreate Deployment: %+v", tr.Services)
	}
	flat := strings.Join(strings.Fields(main), " ")
	if !strings.Contains(flat, "deployment_minimum_healthy_percent = 0 deployment_maximum_percent = 100") {
		t.Errorf("a Recreate Deployment must stop its tasks first:\n%s", main)
	}
	main, tr = render(t, asksInput(t, asks))
	flat = strings.Join(strings.Fields(main), " ")
	if tr.Services[0].Recreate || !strings.Contains(flat, "deployment_minimum_healthy_percent = 100 deployment_maximum_percent = 200") {
		t.Errorf("a rolling Deployment must keep its tasks while the new ones start:\n%s", main)
	}
}

const migrationJob = `---
kind: Job
apiVersion: batch/v1
metadata:
  name: NAME
  annotations: {helm.sh/hook: "pre-install,pre-upgrade"}
spec: {template: {spec: {restartPolicy: Never, containers: [{name: job, image: example.com/web:1}]}}}
`

// What Terraform would refuse after the needs and the secrets were
// written is refused by the translation, before anything changes.
func TestWhatTerraformWouldRefuseIsRefusedFirst(t *testing.T) {
	two := asks + strings.Replace(migrationJob, "NAME", "migrate", 1) + strings.Replace(migrationJob, "NAME", "seed", 1)
	_, err := Translate(asksInput(t, two))
	want := "Job seed: the chart has another migration, Job migrate, and Differently runs one before an update"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("two migrations: want %q, got %v", want, err)
	}

	claim := strings.Replace(asks, "      containers:\n        - name: web\n          image: example.com/web:1\n",
		"      volumes: [{name: d, persistentVolumeClaim: {claimName: elsewhere}}]\n      containers:\n        - name: web\n          image: example.com/web:1\n          volumeMounts: [{name: d, mountPath: /data}]\n", 1)
	_, err = Translate(asksInput(t, claim))
	want = "container web mounts PersistentVolumeClaim elsewhere at /data, which the chart does not render"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a claim the chart does not render: want %q, got %v", want, err)
	}
}

// starts is a pod whose container starts in a directory of its own and
// reads a Secret's and a ConfigMap's keys under a prefix, beside a helper
// whose image is on another registry. The Secret is the stack's.
const starts = `
kind: Deployment
apiVersion: apps/v1
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      imagePullSecrets: [{name: pull}]
      containers:
        - name: web
          image: registry.example.com/acme/web:1
          workingDir: /srv/app
          envFrom:
            - {prefix: APP_, secretRef: {name: keys}}
            - {prefix: CFG_, configMapRef: {name: settings}}
        - name: proxy
          image: envoyproxy/envoy:v1.31
---
kind: ConfigMap
apiVersion: v1
metadata: {name: settings}
data: {MODE: fast}
`

func startsInput(t *testing.T) Input {
	t.Helper()
	in := asksInput(t, starts)
	in.PullSecret, in.RegistryHost = "pull", "registry.example.com"
	in.Secrets = map[string][]string{"keys": {"TOKEN"}}
	return in
}

// workingDir is the task definition's workingDirectory, and an envFrom
// prefix goes before each name, as Kubernetes puts it: without either the
// container started in the image's directory and read TOKEN where the
// chart reads APP_TOKEN.
func TestTheWorkingDirectoryAndAPrefixAreCarried(t *testing.T) {
	main, _ := render(t, startsInput(t))
	for _, want := range []string{`workingDirectory = "/srv/app"`, `name      = "APP_TOKEN"`, `:keys/TOKEN::"`, `name  = "CFG_MODE"`} {
		if !strings.Contains(main, want) {
			t.Errorf("the task definition lacks %q:\n%s", want, main)
		}
	}
	for _, not := range []string{`name      = "TOKEN"`, `name  = "MODE"`} {
		if strings.Contains(main, not) {
			t.Errorf("the name without its prefix, %q, is set too:\n%s", not, main)
		}
	}
}

// ECS presents a container's repositoryCredentials to whatever registry
// its image names, so only a container whose image is on the registry the
// stack signs in to is given them: the helper from Docker Hub is not sent
// another registry's password, and pulls as anyone does.
func TestRegistryCredentialsGoOnlyToTheRegistrysImages(t *testing.T) {
	main, _ := render(t, startsInput(t))
	if n := strings.Count(main, "credentialsParameter = aws_secretsmanager_secret.registry.arn"); n != 1 {
		t.Fatalf("%d containers are given the registry's credentials, want the one whose image is on it:\n%s", n, main)
	}
	web, proxy := strings.Index(main, `image     = "registry.example.com/acme/web:1"`), strings.Index(main, `image     = "envoyproxy/envoy:v1.31"`)
	credentials := strings.Index(main, "credentialsParameter")
	if web < 0 || proxy < 0 || !(web < credentials && credentials < proxy) {
		t.Errorf("the credentials are not on container web:\n%s", main)
	}

	// Without the registry's host, every container of a pod that names the
	// pull Secret has them, as before.
	in := startsInput(t)
	in.RegistryHost = ""
	if main, _ := render(t, in); strings.Count(main, "credentialsParameter") != 2 {
		t.Errorf("with no host to compare, both containers take the credentials:\n%s", main)
	}
	for ref, want := range map[string]string{
		"registry.example.com/acme/web:1":           "registry.example.com",
		"localhost:5000/web":                        "localhost:5000",
		"localhost/web":                             "localhost",
		"envoyproxy/envoy:v1.31":                    "docker.io",
		"busybox":                                   "docker.io",
		"busybox:1.37":                              "docker.io",
		"public.ecr.aws/docker/library/x@sha256:00": "public.ecr.aws",
	} {
		if got := imageHost(ref); got != want {
			t.Errorf("imageHost(%q) = %q, want %q", ref, got, want)
		}
	}
}
