package chart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
)

// fakeChart stands for a Helm chart: render prints what its templates would
// for the values given. Each field is one way a chart falls short.
type fakeChart struct {
	keepsOwnSecret   bool   // renders its own Secret even when given a name
	ignoresName      bool   // reads its own Secret whatever name it is given
	plainDatabase    bool   // the migration takes DATABASE_URL as a value
	extraRef         bool   // reads a key the description does not list
	noHook           bool   // no Job before the upgrade
	hookSkipsSecret  bool   // the Job does not read the database from the Secret
	noProbe          bool   // the web container has no readiness probe
	image            string // the web image, when not the pinned default
	mysqlAlways      bool   // mysql.enabled is ignored: MySQL always runs
	switchDoesNot    bool   // mysql.enabled adds nothing
	ignoresPublicURL bool   // publicUrl is never used
	noProbeAtTwo     bool   // the probe is missing only with replicas: 2
	fails            string // the error helm gives
}

func lookup(m map[string]any, path string) any {
	var v any = m
	for _, p := range strings.Split(path, ".") {
		next, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = next[p]
	}
	return v
}

func (f fakeChart) render(_ context.Context, _ string, values map[string]any) ([]byte, error) {
	if f.fails != "" {
		return nil, errors.New(f.fails)
	}
	given, _ := lookup(values, "secret.existingSecret").(string)
	name := given
	if name == "" || f.ignoresName {
		name = "check-secret"
	}
	var out strings.Builder
	doc := func(format string, a ...any) { fmt.Fprintf(&out, "---\n"+format+"\n", a...) }

	if given == "" || f.keepsOwnSecret {
		doc("apiVersion: v1\nkind: Secret\nmetadata:\n  name: check-secret\nstringData:\n  DATABASE_URL: mysql://x\n  SESSION_SECRET: x")
	}
	ref := func(key string) string {
		return fmt.Sprintf("            - name: %s\n              valueFrom:\n                secretKeyRef:\n                  name: %s\n                  key: %s\n", key, name, key)
	}
	image := f.image
	if image == "" {
		image = "registry.example.com/notes@sha256:4f2a8c1d9e3b7a6055c0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2"
	}
	env := ref("DATABASE_URL") + ref("SESSION_SECRET")
	if f.extraRef {
		env += ref("LICENSE_KEY")
	}
	if url, _ := lookup(values, "publicUrl").(string); url != "" && !f.ignoresPublicURL {
		env += fmt.Sprintf("            - name: PUBLIC_URL\n              value: %q\n", url)
	}
	probe := "          readinessProbe:\n            httpGet: {path: /ready, port: 8080}\n"
	if f.noProbe || (f.noProbeAtTwo && fmt.Sprint(lookup(values, "replicas")) == "2") {
		probe = ""
	}
	doc("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: check-web\nspec:\n  template:\n    spec:\n      containers:\n        - name: web\n          image: %q\n          env:\n%s%s", image, env, probe)

	if !f.noHook {
		env := ref("DATABASE_URL")
		if f.plainDatabase {
			env = "            - name: DATABASE_URL\n              value: mysql://notes:notes@check-mysql/notes\n"
		}
		if f.hookSkipsSecret {
			env = "            - name: MODE\n              value: migrate\n"
		}
		doc("apiVersion: batch/v1\nkind: Job\nmetadata:\n  name: check-migrate\n  annotations:\n    helm.sh/hook: pre-install,pre-upgrade\nspec:\n  template:\n    spec:\n      containers:\n        - name: migrate\n          image: %q\n          env:\n%s", image, env)
	}
	on, _ := lookup(values, "mysql.enabled").(bool)
	if (on && !f.switchDoesNot) || f.mysqlAlways {
		doc("apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: check-mysql\nspec:\n  template:\n    spec:\n      containers:\n        - name: mysql\n          image: mysql:8.4\n          readinessProbe:\n            exec: {command: [mysqladmin, ping]}\n")
	}
	return []byte(out.String()), nil
}

const fakeDescription = `
release: notes
secret:
  value: secret.existingSecret
  keys:
    DATABASE_URL: {need: database}
    SESSION_SECRET: {generate: 32-bytes, rotate: restart}
needs:
  database: {type: mysql, version: "8.4", bundled: {value: mysql.enabled}}
inputs:
  address: {description: Where people open it.}
addresses:
  web: {}
values:
  publicUrl: {address: web}
profiles:
  evaluation: {}
  production: {values: {replicas: 2}}
update:
  from: ">=1.0.0"
  migration: {rolling: true, reversible: false}
`

// chartDir writes the two files the check reads itself.
func chartDir(t *testing.T, description string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Chart.yaml", "apiVersion: v2\nname: notes\nversion: 1.4.2\nappVersion: \"1.4.2\"\n")
	write("values.yaml", "replicas: 1\npublicUrl: \"\"\nsecret: {existingSecret: \"\"}\nmysql: {enabled: true}\n")
	if description != "" {
		write(DescriptionFile, description)
	}
	return dir
}

func check(t *testing.T, f fakeChart, description string) *Report {
	t.Helper()
	r, err := Check(context.Background(), Options{Dir: chartDir(t, description), Render: f.render})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAConformingChartMeetsEveryItem(t *testing.T) {
	r := check(t, fakeChart{}, fakeDescription)
	if !r.Met {
		t.Fatalf("not met: %+v", r.Items)
	}
	if got := strings.Join(r.Renders, "; "); got != "profile evaluation; profile production" {
		t.Errorf("renders = %q", got)
	}
	for _, it := range r.Items {
		if it.Status != Met || len(it.Problems) != 0 {
			t.Errorf("item %d: %s %v", it.Number, it.Status, it.Problems)
		}
	}
	if s := r.Items[1].Summary; s != "1 bundled need switched off" {
		t.Errorf("item 2 summary = %q", s)
	}
	if n := strings.Join(r.Items[1].Notes, " "); !strings.Contains(n, "StatefulSet check-mysql") {
		t.Errorf("item 2 should name the bundled workload, got %q", n)
	}
}

// Each way of falling short fails its own item and no other, and says what
// to look at.
func TestEachGapFailsItsItem(t *testing.T) {
	for _, tc := range []struct {
		name  string
		chart fakeChart
		item  int
		says  string
	}{
		{"keeps its own Secret", fakeChart{keepsOwnSecret: true}, 1, "still renders its own Secret check-secret holding DATABASE_URL, SESSION_SECRET"},
		{"ignores the name", fakeChart{ignoresName: true}, 1, "no pod reads the Secret named in secret.existingSecret"},
		{"database as a plain value", fakeChart{plainDatabase: true}, 1, "Job check-migrate sets DATABASE_URL as a plain value"},
		{"reads an unlisted key", fakeChart{extraRef: true}, 1, "reads LICENSE_KEY from the Secret named in secret.existingSecret and secret.keys does not list it"},
		{"MySQL cannot be switched off", fakeChart{mysqlAlways: true}, 2, "StatefulSet check-mysql runs MySQL (image mysql:8.4)"},
		{"the switch is not the switch", fakeChart{switchDoesNot: true}, 2, "turning mysql.enabled on adds no Deployment or StatefulSet"},
		{"no migration hook", fakeChart{noHook: true}, 3, "no Job carries the annotation helm.sh/hook: pre-upgrade"},
		{"hook cannot reach the database", fakeChart{hookSkipsSecret: true}, 3, "does not read DATABASE_URL from the Secret"},
		{"no readiness probe", fakeChart{noProbe: true}, 4, "Deployment check-web, container web, has no readinessProbe"},
		{"image on latest", fakeChart{image: "registry.example.com/notes:latest"}, 5, "uses the tag latest, which moves"},
		{"image with no tag", fakeChart{image: "registry.example.com:5000/notes"}, 5, "has no tag, which means latest"},
		{"a value the chart never reads", fakeChart{ignoresPublicURL: true}, 6, "values.publicUrl: setting the chart value publicUrl changes nothing"},
		{"helm fails", fakeChart{fails: "Error: values don't meet the specifications of the schema"}, 6, "helm could not render the chart with profile evaluation: Error: values don't meet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := check(t, tc.chart, fakeDescription)
			if r.Met {
				t.Fatal("the chart was reported as meeting the contract")
			}
			for _, it := range r.Items {
				text := strings.Join(it.Problems, "\n")
				switch {
				case it.Number == tc.item:
					if it.Status != NotMet || !strings.Contains(text, tc.says) {
						t.Errorf("item %d: status %s, want a problem saying %q, got:\n%s", it.Number, it.Status, tc.says, text)
					}
				case it.Status == NotMet && !(tc.chart.plainDatabase && it.Number == 3) && tc.chart.fails == "":
					t.Errorf("item %d also failed: %s", it.Number, text)
				}
			}
		})
	}
}

func TestATagIsAcceptedAndNoted(t *testing.T) {
	r := check(t, fakeChart{image: "registry.example.com/notes:1.4.2"}, fakeDescription)
	if !r.Met {
		t.Fatalf("a version tag should meet item 5: %+v", r.Items[4])
	}
	if notes := strings.Join(r.Items[4].Notes, " "); !strings.Contains(notes, "fixed by tag only") {
		t.Errorf("item 5 notes = %q", notes)
	}
}

// A finding that only some renders show names them.
func TestAFindingNamesTheRendersItCameFrom(t *testing.T) {
	r := check(t, fakeChart{noProbeAtTwo: true}, fakeDescription)
	got := strings.Join(r.Items[3].Problems, "\n")
	if !strings.HasSuffix(got, "(with profile production)") {
		t.Errorf("item 4 = %q, want it to name the production profile", got)
	}
}

// A later layer that sets a path plainly replaces the earlier one's
// made-up value, so the chart is not blamed for ignoring it.
func TestAProfileMayReplaceAValue(t *testing.T) {
	description := strings.Replace(fakeDescription, "production: {values: {replicas: 2}}", "production: {values: {replicas: 2, publicUrl: \"https://fixed.example.com\"}}", 1)
	if r := check(t, fakeChart{}, description); !r.Met {
		t.Fatalf("not met: %+v", r.Items)
	}
}

func TestWithoutADescriptionTheChartAloneIsChecked(t *testing.T) {
	r := check(t, fakeChart{noProbe: true}, "")
	if r.Met || r.Description != "" {
		t.Fatalf("met=%v description=%q", r.Met, r.Description)
	}
	want := map[int]string{1: NotChecked, 2: NotChecked, 3: Met, 4: NotMet, 5: Met, 6: NotMet}
	for _, it := range r.Items {
		if it.Status != want[it.Number] {
			t.Errorf("item %d: %s, want %s", it.Number, it.Status, want[it.Number])
		}
	}
	if p := strings.Join(r.Items[5].Problems, " "); !strings.Contains(p, "there is no stack.yaml beside Chart.yaml") {
		t.Errorf("item 6 = %q", p)
	}
	if n := strings.Join(r.Items[0].Notes, " "); !strings.Contains(n, "renders Secret check-secret with 2 keys") {
		t.Errorf("item 1 notes = %q", n)
	}
}

func TestADescriptionThatDoesNotReadIsItemSix(t *testing.T) {
	r := check(t, fakeChart{}, "release: notes\nsecretz: {}\n")
	if p := strings.Join(r.Items[5].Problems, " "); !strings.Contains(p, `unknown field "secretz"`) {
		t.Errorf("item 6 = %q", p)
	}
}

func TestNoChartIsAnError(t *testing.T) {
	_, err := Check(context.Background(), Options{Dir: t.TempDir(), Render: fakeChart{}.render})
	if err == nil || !strings.Contains(err.Error(), "holds no Chart.yaml") {
		t.Fatalf("err = %v", err)
	}
}

// The example chart is the contract's worked example: it must keep meeting
// it, rendered by the real Helm. A missing helm skips the test unless
// DIFFERENTLY_TEST_HELM_REQUIRED is set, as it is in CI.
func TestTheExampleChartMeetsTheContract(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
	r, err := Check(context.Background(), Options{Dir: "../../examples/stacks/notes", Render: Helm})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range r.Items {
		if it.Status != Met {
			t.Errorf("item %d %s: %s %v", it.Number, it.Title, it.Status, it.Problems)
		}
	}
	if got := strings.Join(r.Renders, "; "); got != "profile evaluation; profile evaluation and parts runner; profile production; profile production and parts runner; profile small; profile small and parts runner" {
		t.Errorf("renders = %q", got)
	}
	if s := r.Items[4].Summary; s != "1 image, all by digest" {
		t.Errorf("item 5 summary = %q", s)
	}
	// The runner's own Secret is checked like the main one.
	if s := r.Items[0].Summary; s != "5 keys read from 2 Secrets, each named in a chart value" {
		t.Errorf("item 1 summary = %q", s)
	}
}

// A chart that names a value for image pull Secrets must give them to
// every pod. The migration Job is the one a chart forgets, and the one an
// install from a private registry stops at.
func TestEveryPodCarriesThePullSecrets(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
	dir := filepath.Join(t.TempDir(), "notes")
	if err := os.CopyFS(dir, os.DirFS("../../examples/stacks/notes")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "templates", "migrate.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	without := strings.Replace(string(b), "      {{- with .Values.imagePullSecrets }}\n      imagePullSecrets:\n        {{- toYaml . | nindent 8 }}\n      {{- end }}\n", "", 1)
	if without == string(b) {
		t.Fatal("the example's migration has no imagePullSecrets to take out")
	}
	if err := os.WriteFile(path, []byte(without), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Check(context.Background(), Options{Dir: dir, Render: Helm})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Items[5].Problems, "\n"); r.Met || !strings.Contains(got, "pullSecrets.value: Job check-migrate does not take its image pull Secrets from the chart value imagePullSecrets") {
		t.Errorf("met %v, item 6: %s", r.Met, got)
	}
}

// A chart that names a value for the application's service account must
// run some pod as it: the stack identity is federated to that account
// alone.
func TestSomePodRunsAsTheServiceAccount(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
	dir := filepath.Join(t.TempDir(), "notes")
	if err := os.CopyFS(dir, os.DirFS("../../examples/stacks/notes")); err != nil {
		t.Fatal(err)
	}
	description := filepath.Join(dir, DescriptionFile)
	b, err := os.ReadFile(description)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(description, append(b, "serviceAccount:\n  value: serviceAccount.name\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Check(context.Background(), Options{Dir: dir, Render: Helm})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Items[5].Problems, "\n"); r.Met || !strings.Contains(got, "serviceAccount: no pod runs as the service account the chart value serviceAccount.name names") {
		t.Errorf("met %v, item 6: %s", r.Met, got)
	}

	web := filepath.Join(dir, "templates", "web.yaml")
	b, err = os.ReadFile(web)
	if err != nil {
		t.Fatal(err)
	}
	with := strings.Replace(string(b), "    spec:\n      {{- with .Values.imagePullSecrets }}", "    spec:\n      serviceAccountName: {{ .Values.serviceAccount.name | default \"default\" }}\n      {{- with .Values.imagePullSecrets }}", 1)
	if with == string(b) {
		t.Fatal("the example's web pod has no spec to add a service account to")
	}
	if err := os.WriteFile(web, []byte(with), 0o644); err != nil {
		t.Fatal(err)
	}
	if r, err = Check(context.Background(), Options{Dir: dir, Render: Helm}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Items[5].Problems, "\n"); strings.Contains(got, "serviceAccount") {
		t.Errorf("the web pod runs as it: %s", got)
	}
}

// A chart that names its Ingress's values must use them, and must not open
// a second way in with a load balancer of its own.
func TestTheIngressTakesTheClustersClassAndCertificate(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
	for _, tc := range []struct{ name, file, old, new, says string }{
		{"the class is fixed in the template", "templates/ingress.yaml", "  ingressClassName: {{ . }}", "  ingressClassName: nginx",
			"ingress.class: Ingress check does not take its class from the chart value ingress.className"},
		{"the tls is ignored", "templates/ingress.yaml", "  {{- with .Values.ingress.tls }}\n  tls:\n    {{- toYaml . | nindent 4 }}\n  {{- end }}\n", "",
			"ingress.tls: Ingress check does not take its tls from the chart value ingress.tls"},
		{"a load balancer of its own", "templates/web.yaml", "kind: Service\n", "kind: Service\n# its own way in\n",
			""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "notes")
			if err := os.CopyFS(dir, os.DirFS("../../examples/stacks/notes")); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, tc.file)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			changed := strings.Replace(string(b), tc.old, tc.new, 1)
			if tc.says == "" {
				// Make the web Service ask the cloud for a load balancer.
				changed = strings.Replace(string(b), "spec:\n  selector:", "spec:\n  type: LoadBalancer\n  selector:", 1)
				tc.says = "is of type LoadBalancer, a way in beside the cluster's ingress controller"
			}
			if changed == string(b) {
				t.Fatalf("%s has nothing to change", tc.file)
			}
			if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			r, err := Check(context.Background(), Options{Dir: dir, Render: Helm})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(r.Items[5].Problems, "\n"); r.Met || !strings.Contains(got, tc.says) {
				t.Errorf("met %v, item 6: %s", r.Met, got)
			}
		})
	}
}

// A part that a platform cannot run keeps from it the stacks that turn the
// part on, and no other: a check made for a stack also renders the chart
// with that stack's profile and parts, and StackFit answers for that
// render alone. The chart's own fit, over every render, still names it.
func TestAStackIsJudgedByItsOwnProfileAndParts(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/stacks/notes")); err != nil {
		t.Fatal(err)
	}
	// A second part, "disk": a Deployment that must stop before its next
	// version starts and keeps its files on a volume, which Cloud Run and
	// Container Apps refuse and ECS keeps.
	add := func(name, text string) {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	add("values.yaml", "\ndisk:\n  enabled: false\n")
	description, err := os.ReadFile(filepath.Join(dir, "stack.yaml"))
	if err != nil || !strings.Contains(string(description), "\nparts:\n") {
		t.Fatalf("the example's description has no parts: %v", err)
	}
	withDisk := strings.Replace(string(description), "\nparts:\n", "\nparts:\n  disk:\n    description: Keeps files on a disk.\n    values:\n      disk.enabled: true\n", 1)
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), []byte(withDisk), 0o644); err != nil {
		t.Fatal(err)
	}
	add("templates/disk.yaml", `{{- if .Values.disk.enabled }}
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: {{ include "notes.name" . }}-disk
spec:
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "notes.name" . }}-disk
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector:
    matchLabels: {app.kubernetes.io/component: disk}
  template:
    metadata:
      labels: {app.kubernetes.io/component: disk}
    spec:
      {{- with .Values.imagePullSecrets }}
      imagePullSecrets:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      containers:
        - name: disk
          image: {{ include "notes.image" . | quote }}
          args: [disk]
          readinessProbe:
            httpGet: {path: /ready, port: 8082}
          volumeMounts:
            - {name: files, mountPath: /files}
      volumes:
        - name: files
          persistentVolumeClaim: {claimName: {{ include "notes.name" . }}-disk}
{{- end }}
`)
	check := func(on *Selection) *Report {
		t.Helper()
		r, err := Check(context.Background(), Options{Dir: dir, Render: Helm, Stack: on})
		if err != nil {
			t.Fatal(err)
		}
		if !r.Met {
			t.Fatalf("the chart does not meet the contract: %+v", r.Items)
		}
		return r
	}
	const why = "Deployment check-disk: says strategy: Recreate and mounts PersistentVolumeClaim check-disk"

	// The chart, checked for no stack: refused where the part is, by name.
	r := check(nil)
	if len(r.Renders) != 6 || r.StackRender != "" {
		t.Fatalf("renders %v, the stack's %q", r.Renders, r.StackRender)
	}
	for _, n := range []platform.Name{platform.CloudRun, platform.ContainerApps} {
		fit := r.StackFit(n)
		if fit.Runs || len(fit.Reasons) != 1 || !strings.HasPrefix(fit.Reasons[0], why) || !strings.Contains(fit.Reasons[0], "and parts disk, runner") {
			t.Errorf("%s, for the chart: %+v", n, fit)
		}
	}
	if fit := r.Fit(platform.ECS); !fit.Runs {
		t.Errorf("ECS refuses the chart: %v", fit.Reasons)
	}

	for _, c := range []struct {
		on     Selection
		render string
		// renders is how many times the chart is rendered: one more when
		// the stack's parts are neither none nor all.
		renders int
		refused bool
	}{
		{Selection{Profile: "small"}, "profile small", 6, false},
		{Selection{Profile: "small", Parts: []string{"runner"}}, "profile small and parts runner", 7, false},
		{Selection{Profile: "small", Parts: []string{"disk"}}, "profile small and parts disk", 7, true},
		{Selection{Profile: "production", Parts: []string{"runner", "disk"}}, "profile production and parts disk, runner", 6, true},
	} {
		r := check(&c.on)
		if r.StackRender != c.render || len(r.Renders) != c.renders {
			t.Errorf("%+v: the stack's render is %q among %d, want %q among %d", c.on, r.StackRender, len(r.Renders), c.render, c.renders)
			continue
		}
		for _, n := range []platform.Name{platform.CloudRun, platform.ContainerApps} {
			fit := r.StackFit(n)
			if fit.Runs == c.refused || (c.refused && (len(fit.Reasons) != 1 || !strings.HasPrefix(fit.Reasons[0], why))) {
				t.Errorf("%+v on %s: %+v", c.on, n, fit)
			}
			// The chart as a whole is still refused there.
			if r.Fit(n).Runs {
				t.Errorf("%+v: the chart's own fit on %s lost the part's refusal", c.on, n)
			}
		}
		if fit := r.StackFit(platform.ECS); !fit.Runs {
			t.Errorf("%+v on ECS: %v", c.on, fit.Reasons)
		}
	}

	// A profile or a part the description does not have: Plan refuses the
	// stack; until then it is judged as the chart is.
	for _, on := range []Selection{{Profile: "huge"}, {Profile: "small", Parts: []string{"nope"}}} {
		if r := check(&on); r.StackRender != "" || r.StackFit(platform.CloudRun).Runs {
			t.Errorf("%+v: judged by %q", on, r.StackRender)
		}
	}
}

// A platform the chart was not checked for is named as a person knows it,
// not by the word the file takes.
func TestAPlatformNotCheckedIsNamedByItsTitle(t *testing.T) {
	for n, want := range map[platform.Name]string{
		platform.CloudRun:      "the chart was not checked for Google Cloud Run",
		platform.ECS:           "the chart was not checked for Amazon ECS on AWS Fargate",
		platform.ContainerApps: "the chart was not checked for Azure Container Apps",
	} {
		if fit := (&Report{}).Fit(n); fit.Runs || len(fit.Reasons) != 1 || fit.Reasons[0] != want {
			t.Errorf("%s: %+v, want %q", n, fit, want)
		}
	}
}
