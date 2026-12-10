package cloudrun

import (
	"strings"
	"testing"
)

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
              image: ghcr.io/example/job:1.0.0
`
}

// A CronJob's schedule is read in its timeZone, and a suspended one keeps
// its scheduler job, paused.
func TestASchedulesTimeZoneAndSuspension(t *testing.T) {
	r := translate(t, cronJob("report", "  timeZone: Europe/Paris\n")+cronJob("paused", "  suspend: true\n"))
	main := string(r.Main)
	report, paused := block(main, `resource "google_cloud_scheduler_job" "app_report"`), block(main, `resource "google_cloud_scheduler_job" "app_paused"`)
	if !strings.Contains(report, `time_zone = "Europe/Paris"`) || strings.Contains(report, "paused") {
		t.Errorf("the schedule read in Europe/Paris:\n%s", report)
	}
	if !strings.Contains(paused, `time_zone = "Etc/UTC"`) || !strings.Contains(paused, "paused    = true") {
		t.Errorf("the suspended schedule, in UTC and paused:\n%s", paused)
	}
}

// Two containers that mount one emptyDir share one volume, wherever each
// lists it among its mounts, and two emptyDirs stay two.
func TestAnEmptyDirIsOneVolumeForThePod(t *testing.T) {
	sidecar := `          volumeMounts: [{name: cache, mountPath: /cache}, {name: work, mountPath: /work}]
        - name: helper
          image: ghcr.io/example/helper:1.0.0
          volumeMounts: [{name: work, mountPath: /shared}]
`
	r := translate(t, deployment("web", sidecar, "      volumes: [{name: work, emptyDir: {}}, {name: cache, emptyDir: {}}]\n"))
	main := string(r.Main)
	if n := strings.Count(main, "empty_dir {"); n != 2 {
		t.Errorf("%d emptyDir volumes, want the pod's two:\n%s", n, main)
	}
	if n := strings.Count(main, `name       = "scratch-work"`); n != 2 {
		t.Errorf("both containers must mount the volume scratch-work, %d do:\n%s", n, main)
	}
}

// An Exact path is that path alone; a Prefix also takes what is under it;
// a pathType each Ingress controller reads its own way is refused.
func TestAnExactPathIsNotAPrefix(t *testing.T) {
	paths := func(pathType string) string {
		return `---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: app}
spec:
  rules:
    - host: web.example.com
      http:
        paths:
          - {path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}
          - {path: /hook, pathType: ` + pathType + `, backend: {service: {name: api, port: {number: 80}}}}
          - {path: /files/, pathType: Prefix, backend: {service: {name: api, port: {number: 80}}}}
`
	}
	chart := deployment("web", "", "") + service("web") + deployment("api", "", "") + service("api")
	main := string(translate(t, chart+paths("Exact")).Main)
	for _, want := range []string{`paths   = ["/hook"]`, `paths   = ["/files", "/files/*"]`} {
		if !strings.Contains(main, want) {
			t.Errorf("want %q in:\n%s", want, main)
		}
	}
	if strings.Contains(main, `"/hook/*"`) {
		t.Errorf("an Exact /hook must not serve what is under it:\n%s", main)
	}
	refused(t, chart+paths("ImplementationSpecific"),
		"Ingress app routes web.example.com/hook to Service api, and its pathType, ImplementationSpecific, is read by each Ingress controller its own way; say Prefix or Exact")
}

// strategy: Recreate with no volume runs, and the note says what Cloud Run
// does instead: the two revisions overlap. A rolling Deployment says nothing.
func TestRecreateWithoutAVolumeIsANote(t *testing.T) {
	recreate := strings.Replace(deployment("web", "", ""), "  replicas: 1\n", "  replicas: 1\n  strategy: {type: Recreate}\n", 1)
	want := "Deployment web: it says strategy: Recreate, and on Cloud Run the old and the new revision run together while an update moves the traffic"
	if notes := strings.Join(translate(t, recreate).Notes, "\n"); !strings.Contains(notes, want) {
		t.Errorf("notes %q lack %q", notes, want)
	}
	if notes := strings.Join(translate(t, deployment("web", "", "")).Notes, "\n"); strings.Contains(notes, "Recreate") {
		t.Errorf("a rolling Deployment has a note about Recreate: %s", notes)
	}
}

// What the chart's check notes for Cloud Run is in the recipe's notes, so
// diff says it: before, only someone who ran chart check learned what a
// volume becomes and costs, or that a schedule may run twice at once.
func TestTheChartsNotesReachTheRecipe(t *testing.T) {
	r := translate(t, claim("files", "ReadWriteOnce", "5Gi")+deployment("worker", mountData, podClaim("files"))+
		cronJob("alone", "  concurrencyPolicy: Forbid\n")+cronJob("plain", ""))
	notes := strings.Join(r.Notes, "\n")
	for _, want := range []string{
		"PersistentVolumeClaim files: ReadWriteOnce, used by one pod, so on Cloud Run it is a Filestore share over NFS, never a Cloud Storage bucket; Filestore's smallest instance holds 1 TiB",
		"CronJob alone: it says concurrencyPolicy: Forbid, and a container service starts a scheduled run whether or not the last one ended",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes lack %q:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "CronJob plain") {
		t.Errorf("a CronJob with no policy is noted:\n%s", notes)
	}
}

// A URL map sends what it does not name to a service, where a cluster's
// ingress answers 404. A host whose chart routes no path / is noted with
// the service its other paths reach; a host that routes / is not. A request
// for any other name reaches the first host's service, which the recipe
// names for the first diff to say.
func TestAHostWithoutARootPathIsNoted(t *testing.T) {
	chart := deployment("web", "", "") + service("web") + deployment("api", "", "") + service("api")
	r := translate(t, chart+ingress("app", "web.example.com=web", "hooks.example.com=api/hook"))
	notes := strings.Join(r.Notes, "\n")
	names := map[string]string{}
	for _, svc := range r.Services {
		names[svc.Workload] = svc.Name
	}
	want := "host hooks.example.com: the chart routes no path / for it, and a Cloud Run load balancer sends the paths it does not name to a service, where a cluster answers 404: they reach " + names["Deployment api"]
	if !strings.Contains(notes, want) {
		t.Errorf("the notes lack %q:\n%s", want, notes)
	}
	if strings.Contains(notes, "host web.example.com") {
		t.Errorf("a host that routes / is noted:\n%s", notes)
	}
	// The first host by name is hooks.example.com.
	if r.OtherHosts != names["Deployment api"] || !strings.Contains(string(r.Main), "default_service = google_compute_backend_service."+tfName(r.OtherHosts)+".id") {
		t.Errorf("the service any other name reaches: %q", r.OtherHosts)
	}
	if none := translate(t, chart); none.OtherHosts != "" {
		t.Errorf("a chart with no Ingress has a default service: %q", none.OtherHosts)
	}
}

// workingDir is the container's working_dir, and an envFrom prefix goes
// before each name, as Kubernetes puts it.
func TestTheWorkingDirectoryAndAPrefixAreCarried(t *testing.T) {
	p := fromYAML(t, deployment("app", `          workingDir: /srv/app
          envFrom:
            - {prefix: APP_, secretRef: {name: keys}}
            - {prefix: CFG_, configMapRef: {name: settings}}
`, "")+`---
kind: ConfigMap
apiVersion: v1
metadata: {name: settings}
data: {MODE: fast}
`)
	s := pinned(t, p, settings("app"))
	s.SecretKeys = map[string][]string{"keys": {"TOKEN"}}
	r, err := Translate(p, s)
	if err != nil {
		t.Fatal(err)
	}
	main := string(r.Main)
	for _, want := range []string{`working_dir = "/srv/app"`, `name = "APP_TOKEN"`, `google_secret_manager_secret.key["app-keys-TOKEN"].secret_id`, `name  = "CFG_MODE"`} {
		if !strings.Contains(main, want) {
			t.Errorf("the service lacks %q:\n%s", want, main)
		}
	}
	for _, not := range []string{`name = "TOKEN"`, `name  = "MODE"`} {
		if strings.Contains(main, not) {
			t.Errorf("the name without its prefix, %q, is set too:\n%s", not, main)
		}
	}
}
