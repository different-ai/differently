package containerapps

import (
	"fmt"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// specFor is specOf for manifests given in the test.
func specFor(t *testing.T, manifests string) Spec {
	t.Helper()
	p, err := chart.PortableOf([]byte(manifests), "check")
	if err != nil {
		t.Fatal(err)
	}
	s := specOf(t, "hello")
	s.Portable, s.Secrets, s.Registry = p, nil, nil
	return s
}

const image = "example/web@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// An init container prepares files for the main one in an emptyDir: both
// mount the pod's one volume, and another emptyDir stays another.
func TestAnEmptyDirIsOneVolumeForThePod(t *testing.T) {
	r := translate(t, specFor(t, `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      initContainers:
        - name: prepare
          image: `+image+`
          volumeMounts: [{name: work, mountPath: /prepared}]
      containers:
        - name: web
          image: `+image+`
          volumeMounts: [{name: cache, mountPath: /cache}, {name: work, mountPath: /work}]
      volumes: [{name: work, emptyDir: {}}, {name: cache, emptyDir: {}}]
`))
	main := squash(r.Main)
	if n := strings.Count(main, `volumeName = "scratch-work"`); n != 2 {
		t.Errorf("the init container and the main one must mount scratch-work, %d do:\n%s", n, r.Main)
	}
	if n := strings.Count(main, `storageType = "EmptyDir"`); n != 2 {
		t.Errorf("%d emptyDir volumes, want the pod's two:\n%s", n, r.Main)
	}
}

func cronJob(name, rest string) string {
	return `---
apiVersion: batch/v1
kind: CronJob
metadata: {name: ` + name + `}
spec:
  schedule: "0 9 * * *"
` + rest + `  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: job
              image: ` + image + `
`
}

// Container Apps reads a schedule in UTC and cannot pause one: a time
// zone is said in a note, and a suspended CronJob has no job.
func TestASchedulesTimeZoneAndSuspension(t *testing.T) {
	r := translate(t, specFor(t, cronJob("report", "  timeZone: Europe/Paris\n")+cronJob("paused", "  suspend: true\n")+cronJob("plain", "  timeZone: Etc/UTC\n")))
	want := `CronJob report: the chart reads its schedule "0 9 * * *" in Europe/Paris (timeZone), and Container Apps reads a job's schedule in UTC`
	notes := strings.Join(r.Notes, "\n")
	if !strings.Contains(notes, want) || strings.Contains(notes, "CronJob plain: the chart reads") {
		t.Errorf("notes %q, want the one of the job read in Europe/Paris: %q", r.Notes, want)
	}
	var names []string
	for _, j := range r.Schedules {
		names = append(names, j.Name)
	}
	if strings.Join(names, " ") != "plain report" {
		t.Errorf("scheduled jobs %v, want plain and report: a suspended CronJob has none", names)
	}
	if strings.Contains(string(r.Main), `"azapi_resource" "job_paused"`) || !strings.Contains(string(r.Main), "CronJob paused is suspended (suspend: true)") {
		t.Errorf("the suspended CronJob must have no job, and the recipe must say why:\n%s", r.Main)
	}
}

func webWithPorts(servicePorts, ingressPort string) string {
	return `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - name: web
          image: ` + image + `
          ports: [{name: metrics, containerPort: 9090}, {name: http, containerPort: 8080}]
---
apiVersion: v1
kind: Service
metadata: {name: web}
spec:
  selector: {app: web}
  ports: ` + servicePorts + `
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: web}
spec:
  rules:
    - host: web.example.com
      http:
        paths:
          - {path: /, pathType: Prefix, backend: {service: {name: web, port: {name: ` + ingressPort + `}}}}
`
}

// Requests from outside reach the port the Ingress routes to, not the
// Service's first: a metrics port listed first stays inside.
func TestTheIngressSaysWhichPortIsPublic(t *testing.T) {
	r := translate(t, specFor(t, webWithPorts("[{name: metrics, port: 9090, targetPort: metrics}, {name: http, port: 8080, targetPort: http}]", "http")))
	main := strings.Join(strings.Fields(string(r.Main)), " ")
	if !strings.Contains(main, "external = true targetPort = 8080") {
		t.Errorf("the public port must be the Ingress's, 8080:\n%s", r.Main)
	}
	if !strings.Contains(main, "external = false targetPort = 9090 exposedPort = 9090") {
		t.Errorf("the metrics port stays inside the environment:\n%s", r.Main)
	}
	refused(t, specFor(t, webWithPorts("[{name: metrics, port: 9090, targetPort: metrics}, {name: http, port: 80, targetPort: http}]", "metrics")),
		"Service web: an Ingress routes to its port 9090, and it also has port 80, the one a container app takes requests on; route the Ingress to port 80")
	refused(t, specFor(t, webWithPorts("[{name: http, port: 8080, targetPort: http}]", "admin")),
		"Ingress web routes to port admin of Service web, which it does not have")
}

const webDeployment = `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - name: web
          image: ` + image + `
`

// strategy: Recreate with no volume runs, and the note says what Container
// Apps does instead: the two revisions overlap. A rolling Deployment says
// nothing.
func TestRecreateWithoutAVolumeIsANote(t *testing.T) {
	recreate := strings.Replace(webDeployment, "spec:\n  selector:", "spec:\n  strategy: {type: Recreate}\n  selector:", 1)
	want := "Deployment web: it says strategy: Recreate, and on Container Apps the old and the new revision run together while an update moves the traffic"
	if notes := strings.Join(translate(t, specFor(t, recreate)).Notes, "\n"); !strings.Contains(notes, want) {
		t.Errorf("notes %q lack %q", notes, want)
	}
	if notes := strings.Join(translate(t, specFor(t, webDeployment)).Notes, "\n"); strings.Contains(notes, "Recreate") {
		t.Errorf("a rolling Deployment has a note about Recreate: %s", notes)
	}
}

// One folder of a volume at a path (subPath) is mounted as the chart says:
// the container sees that folder, not the volume's root.
func TestASubPathIsMounted(t *testing.T) {
	r := translate(t, specFor(t, webDeployment+`          volumeMounts:
            - {name: data, mountPath: /var/lib/app, subPath: app}
            - {name: work, mountPath: /work, subPath: run}
            - {name: work, mountPath: /whole}
      volumes: [{name: data, persistentVolumeClaim: {claimName: data}}, {name: work, emptyDir: {}}]
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 5Gi}}}
`))
	main := strings.Join(strings.Fields(string(r.Main)), " ")
	for _, want := range []string{
		`{ volumeName = "files" mountPath = "/var/lib/app" subPath = "app" }`,
		`{ volumeName = "scratch-work" mountPath = "/work" subPath = "run" }`,
		`{ volumeName = "scratch-work" mountPath = "/whole" }`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("want the mount %s in:\n%s", want, r.Main)
		}
	}
}

// A CronJob's concurrencyPolicy is noted when it says Forbid or Replace,
// in the words every container service uses, and a CronJob that allows two
// runs at once gets no note: before, Container Apps alone said it, and for
// every CronJob.
func TestAConcurrencyPolicyIsNotedOnlyWhenItForbids(t *testing.T) {
	r := translate(t, specFor(t, cronJob("alone", "  concurrencyPolicy: Forbid\n")+cronJob("plain", "")))
	notes := strings.Join(r.Notes, "\n")
	if want := "CronJob alone: it says concurrencyPolicy: Forbid, and a container service starts a scheduled run whether or not the last one ended; only a cluster keeps the policy"; !strings.Contains(notes, want) {
		t.Errorf("the notes lack %q:\n%s", want, notes)
	}
	if strings.Contains(notes, "CronJob plain") || strings.Contains(notes, "concurrencyPolicy is not kept") {
		t.Errorf("a CronJob with no policy is noted:\n%s", notes)
	}
	if plain := translate(t, specFor(t, cronJob("plain", ""))); len(plain.Notes) != 0 {
		t.Errorf("a plain CronJob has notes: %v", plain.Notes)
	}
}

// starts is a pod whose container reads a Secret's and a ConfigMap's keys
// under a prefix; the %s takes its other lines.
const starts = `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - name: web
          image: ` + image + `
%s          envFrom:
            - {prefix: APP_, secretRef: {name: keys}}
            - {prefix: CFG_, configMapRef: {name: settings}}
---
kind: ConfigMap
apiVersion: v1
metadata: {name: settings}
data: {MODE: fast}
`

func startsSpec(t *testing.T, lines string) Spec {
	t.Helper()
	s := specFor(t, fmt.Sprintf(starts, lines))
	s.Secrets = []Secret{{Name: "keys", Keys: []string{"TOKEN"}}}
	return s
}

// An envFrom prefix goes before each name, as Kubernetes puts it.
func TestAnEnvFromPrefixIsCarried(t *testing.T) {
	main := squash(translate(t, startsSpec(t, "")).Main)
	for _, want := range []string{`name = "APP_TOKEN"`, `name = "CFG_MODE"`} {
		if !strings.Contains(main, want) {
			t.Errorf("the app lacks %q:\n%s", want, main)
		}
	}
	for _, not := range []string{`name = "TOKEN"`, `name = "MODE"`} {
		if strings.Contains(main, not) {
			t.Errorf("the name without its prefix, %q, is set too:\n%s", not, main)
		}
	}
}

// Container Apps has no setting for the directory a container starts in,
// so a workingDir is refused, in the check (where rule 3 reads it, and
// sends the stack to a cluster) and in the translation: dropped silently,
// the container would start in the image's directory.
func TestAWorkingDirectoryIsRefused(t *testing.T) {
	s := startsSpec(t, "          workingDir: /srv/app\n")
	const why = "container web sets workingDir /srv/app, and Container Apps has no setting for the directory a container starts in: set WORKDIR in the image"
	fit := s.Portable.Fit(platform.ContainerApps)
	if fit.Runs || !strings.Contains(strings.Join(fit.Reasons, "\n"), why) {
		t.Errorf("the check lets it through: %+v", fit)
	}
	for _, n := range []platform.Name{platform.ECS, platform.CloudRun} {
		if fit := s.Portable.Fit(n); !fit.Runs {
			t.Errorf("%s carries a workingDir: %v", n, fit.Reasons)
		}
	}
	refused(t, s, why)
}
