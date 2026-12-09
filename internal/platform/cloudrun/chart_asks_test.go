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
