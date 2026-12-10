package cloudrun

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
)

// fromYAML is the portable form of rendered manifests, without helm.
func fromYAML(t *testing.T, manifests string) *chart.Portable {
	t.Helper()
	p, err := chart.PortableOf([]byte(manifests), "default")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// deployment is a Deployment of one container on port 8080, with extra
// lines for its container and its pod.
func deployment(name, container, pod string) string {
	return `---
apiVersion: apps/v1
kind: Deployment
metadata: {name: ` + name + `}
spec:
  replicas: 1
  selector: {matchLabels: {app: ` + name + `}}
  template:
    metadata: {labels: {app: ` + name + `}}
    spec:
      containers:
        - name: app
          image: ghcr.io/example/` + name + `:1.0.0
          ports: [{containerPort: 8080}]
` + container + pod
}

func service(name string) string {
	return `---
apiVersion: v1
kind: Service
metadata: {name: ` + name + `}
spec:
  selector: {app: ` + name + `}
  ports: [{port: 80, targetPort: 8080}]
`
}

func ingress(name string, hosts ...string) string {
	out := `---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: ` + name + `}
spec:
  rules:
`
	for _, h := range hosts {
		host, svc, _ := strings.Cut(h, "=")
		path := "/"
		if s, p, ok := strings.Cut(svc, "/"); ok {
			svc, path = s, "/"+p
		}
		out += `    - host: "` + host + `"
      http:
        paths:
          - {path: ` + path + `, pathType: Prefix, backend: {service: {name: ` + svc + `, port: {number: 80}}}}
`
	}
	return out
}

func claim(name, mode, size string) string {
	return `---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: ` + name + `}
spec:
  accessModes: [` + mode + `]
  resources: {requests: {storage: ` + size + `}}
`
}

const mountData = `          volumeMounts: [{name: data, mountPath: /data}]
`

func podClaim(name string) string {
	return `      volumes: [{name: data, persistentVolumeClaim: {claimName: ` + name + `}}]
`
}

func translate(t *testing.T, manifests string) *Recipe {
	t.Helper()
	p := fromYAML(t, manifests)
	r, err := Translate(p, pinned(t, p, settings("app")))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func refused(t *testing.T, manifests string, want ...string) string {
	t.Helper()
	p := fromYAML(t, manifests)
	_, err := Translate(p, pinned(t, p, settings("app")))
	if err == nil {
		t.Fatal("translated, want a refusal")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the refusal does not say %q:\n%v", w, err)
		}
	}
	return err.Error()
}

func TestSizeRoundsUpToAPairCloudRunTakes(t *testing.T) {
	for _, c := range []struct {
		cpu, memory string
		cpus        int
		mib         int
	}{
		{"", "", 1, 512},
		{"100m", "64Mi", 1, 512},
		{"500m", "1Gi", 1, 1024},
		{"1", "4Gi", 1, 4096},
		{"1", "5Gi", 2, 5120},
		{"1500m", "", 2, 512},
		{"3", "1Gi", 4, 2048},
		{"4", "17Gi", 6, 17408},
		{"7", "1Gi", 8, 4096},
		{"8", "32Gi", 8, 32768},
		{"1", "1000M", 1, 954},
	} {
		cpus, mib, err := size(c.cpu, c.memory)
		if err != nil {
			t.Errorf("size(%q, %q): %v", c.cpu, c.memory, err)
			continue
		}
		if cpus != c.cpus || mib != c.mib {
			t.Errorf("size(%q, %q) = %d CPU, %d MiB; want %d, %d", c.cpu, c.memory, cpus, mib, c.cpus, c.mib)
		}
	}
	for _, c := range [][2]string{{"9", ""}, {"16", "8Gi"}, {"1", "33Gi"}, {"lots", ""}, {"", "huge"}} {
		if _, _, err := size(c[0], c[1]); err == nil {
			t.Errorf("size(%q, %q) fits, want a refusal", c[0], c[1])
		}
	}
}

func TestNamesStayWithinGoogleCloudsLimits(t *testing.T) {
	if got := cloudName("web", runNameLimit); got != "web" {
		t.Errorf("cloudName(web) = %s", got)
	}
	a, b := cloudName("Web_App", resourceNameLimit), cloudName("web-app", resourceNameLimit)
	if a == b {
		t.Errorf("Web_App and web-app share the name %s", a)
	}
	long := strings.Repeat("a", 80)
	if got := cloudName(long, runNameLimit); len(got) > runNameLimit || got == cloudName(long+"b", runNameLimit) {
		t.Errorf("two long names became %s", got)
	}
	if got := stackName("app", "app-web", runNameLimit); got != "app-web" {
		t.Errorf("stackName kept the release twice: %s", got)
	}
	if got := stackName("app", "web", runNameLimit); got != "app-web" {
		t.Errorf("stackName(app, web) = %s", got)
	}
	if got := SecretID("app", "db", "url"); got != "app-db-url" {
		t.Errorf("secretID = %s", got)
	}
	if a, b := SecretID("app", "db", "a.b"), SecretID("app", "db", "a_b"); a == b || !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(a) {
		t.Errorf("SecretID(a.b) = %s, SecretID(a_b) = %s", a, b)
	}
	if strings.HasPrefix(SecretID("app", "registry", "x"), RegistrySecret("app")+"-") && SecretID("app", "registry", "x") == RegistrySecret("app") {
		t.Error("a key's secret took the registry's ID")
	}
}

func TestSettingsAreChecked(t *testing.T) {
	s := settings("app")
	s.Zone = "europe-west1-b"
	s.Identity = "someone@example.com"
	s.Network = ""
	s.BackupDays = 120
	p := fromYAML(t, deployment("web", "", ""))
	_, err := Translate(p, pinned(t, p, s))
	if err == nil {
		t.Fatal("translated with settings Google Cloud does not take")
	}
	for _, want := range []string{"not in the region", "identity", "network", "backupDays is 120"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
}

// A claim one pod writes is a Filestore share of 1 TiB at the least, backed
// up daily; one several pods share is a Cloud Storage bucket; one too big
// for Filestore is refused.
func TestClaimsBecomeFilestoreOrABucket(t *testing.T) {
	r := translate(t, claim("files", "ReadWriteOnce", "5Gi")+deployment("worker", mountData, podClaim("files")))
	if len(r.Volumes) != 1 || r.Volumes[0].Storage != chart.CloudRunFilestore || r.Volumes[0].CapacityGiB != 1024 || r.Volumes[0].BackupDays != DefaultBackupDays {
		t.Fatalf("an RWO claim became %+v", r.Volumes)
	}
	main := string(r.Main)
	for _, want := range []string{
		`resource "google_filestore_instance"`, `tier     = "BASIC_HDD"`, `capacity_gb = 1024`,
		`resource "google_backup_dr_backup_vault" "files"`, `backup_retention_days = 7`, `recurrence_type = "DAILY"`,
		`resource "google_backup_dr_backup_plan_association"`, `nfs {`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("the recipe has no %s", want)
		}
	}
	if strings.Contains(main, "gcsfuse") || strings.Contains(main, "google_storage_bucket\"") {
		t.Error("an RWO claim is mounted from Cloud Storage")
	}

	big := translate(t, claim("files", "ReadWriteOnce", "2Ti")+deployment("worker", mountData, podClaim("files")))
	if big.Volumes[0].CapacityGiB != 2048 {
		t.Errorf("a 2Ti claim got %d GiB", big.Volumes[0].CapacityGiB)
	}

	s := settings("app")
	s.BackupDays = 0
	noneForm := fromYAML(t, claim("files", "ReadWriteOnce", "5Gi")+deployment("worker", mountData, podClaim("files")))
	none, err := Translate(noneForm, pinned(t, noneForm, s))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(none.Main), "google_backup_dr") {
		t.Error("backupDays 0 still backs the share up")
	}

	shared := strings.Replace(deployment("web", mountData, podClaim("files")), "replicas: 1", "replicas: 3", 1)
	r = translate(t, claim("files", "ReadWriteMany", "5Gi")+shared)
	if r.Volumes[0].Storage != chart.CloudRunBucket || !strings.Contains(string(r.Main), `resource "google_storage_bucket"`) {
		t.Errorf("an RWX claim three pods share became %+v", r.Volumes)
	}

	refused(t, claim("files", "ReadWriteOnce", "64Ti")+deployment("worker", mountData, podClaim("files")), "63.9 TiB")
	refused(t, claim("files", "ReadWriteOnce", "5Gi")+shared, "ReadWriteMany or used by one pod")
}

// Every Ingress host is one URL map of one load balancer, with one
// certificate for every host, and the records a person makes.
func TestIngressHostsShareOneLoadBalancer(t *testing.T) {
	r := translate(t, deployment("web", "", "")+service("web")+deployment("api", "", "")+service("api")+
		deployment("router", "", "")+service("router")+
		ingress("app", "web.example.com=web", "api.example.com=api", "chat.example.com=web")+
		ingress("gateway", "ai.example.com=router", "api.example.com=router/v1/ai"))
	want := []string{"ai.example.com", "api.example.com", "chat.example.com", "web.example.com"}
	if strings.Join(r.Hosts, " ") != strings.Join(want, " ") {
		t.Fatalf("hosts %v, want %v", r.Hosts, want)
	}
	main := string(r.Main)
	if strings.Count(main, `resource "google_compute_url_map" "lb"`) != 1 || strings.Count(main, `resource "google_compute_managed_ssl_certificate"`) != 1 {
		t.Error("the hosts do not share one URL map and one certificate")
	}
	if strings.Count(main, "host_rule {") != 4 || strings.Count(main, `resource "google_compute_region_network_endpoint_group"`) != 3 {
		t.Errorf("want a host rule per host and a serverless NEG per public service:\n%s", main)
	}
	if !strings.Contains(main, `paths   = ["/v1/ai", "/v1/ai/*"]`) {
		t.Error("the path rule of api.example.com/v1/ai is missing")
	}
	for _, svc := range r.Services {
		if !svc.Public {
			t.Errorf("%s is not public", svc.Name)
		}
	}
	if recs := r.Records("203.0.113.7"); len(recs) != 4 || recs[0] != "ai.example.com A 203.0.113.7" {
		t.Errorf("records %v", recs)
	}
	refused(t, deployment("web", "", "")+service("web")+ingress("app", "*.example.com=web"), "wildcard")
}

// A service no Ingress reaches takes internal requests only; one an Ingress
// reaches takes them from the load balancer only. Neither checks a token.
func TestIngressSettingFollowsTheIngresses(t *testing.T) {
	main := string(translate(t, deployment("web", "", "")+service("web")+deployment("router", "", "")+service("router")+ingress("app", "web.example.com=web")).Main)
	web := block(main, `resource "google_cloud_run_v2_service" "app_web"`)
	router := block(main, `resource "google_cloud_run_v2_service" "app_router"`)
	if !strings.Contains(web, `"INGRESS_TRAFFIC_INTERNAL_LOAD_BALANCER"`) || !strings.Contains(router, `"INGRESS_TRAFFIC_INTERNAL_ONLY"`) {
		t.Errorf("ingress settings:\n%s\n%s", web, router)
	}
	for _, b := range []string{web, router} {
		if !strings.Contains(b, "invoker_iam_disabled = true") || !strings.Contains(b, `egress = "ALL_TRAFFIC"`) {
			t.Errorf("a service checks tokens or leaves the network:\n%s", b)
		}
	}
}

// A value that names a Service is its Cloud Run service's address.
func TestValuesThatNameAServiceAreRewritten(t *testing.T) {
	main := string(translate(t, deployment("api", `          env: [{name: ROUTER, value: "http://router:80/v1"}]
`, "")+deployment("router", "", "")+service("router")).Main)
	if !strings.Contains(main, `"https://app-router-123456789012.us-central1.run.app/v1"`) {
		t.Errorf("the address was not rewritten:\n%s", block(main, `resource "google_cloud_run_v2_service" "app_api"`))
	}
}

// Kubernetes fills $(NAME) from the container's variables; Cloud Run does
// not, so a chart that relies on it is refused.
func TestVariableExpansionIsRefused(t *testing.T) {
	refused(t, deployment("api", `          env:
            - {name: HOST, value: db}
            - {name: URL, value: "mysql://$(HOST)/app"}
`, ""), "$(HOST)")
}

// Cloud Run sends plain HTTP to a container, so one that answers its
// probes over HTTPS is refused.
func TestHTTPSProbesAreRefused(t *testing.T) {
	refused(t, deployment("api", `          readinessProbe: {httpGet: {path: /, port: 8080, scheme: HTTPS}}
`, ""), "asks over HTTPS")
}

func TestAServiceMustListen(t *testing.T) {
	refused(t, strings.Replace(deployment("api", "", ""), "          ports: [{containerPort: 8080}]\n", "", 1), "listens on no port")
}

func TestOversizedContainersAreRefused(t *testing.T) {
	refused(t, deployment("api", `          resources: {limits: {cpu: "16", memory: 8Gi}}
`, ""), "Deployment api, container app asks for 16 CPU")
	refused(t, deployment("api", `          resources: {requests: {memory: 40Gi}}
`, ""), "at most 32 GiB")
}

// An instance gets the chart's limits, which are what its containers may
// use, and its requests when it gives none.
func TestLimitsSizeTheInstance(t *testing.T) {
	main := string(translate(t, deployment("api", `          resources: {requests: {cpu: 100m, memory: 128Mi}, limits: {cpu: "2", memory: 3Gi}}
`, "")).Main)
	if !strings.Contains(main, `"cpu"    = "2"`) || !strings.Contains(main, `"memory" = "3Gi"`) {
		t.Errorf("the instance is not the chart's limits:\n%s", block(main, "resources {"))
	}
}

// An instance is billed for its containers' sizes, summed, and Sizes reads
// the same numbers from the chart alone, without a project or an image
// digest.
func TestSizesAreWhatAnInstanceIsBilledFor(t *testing.T) {
	manifests := strings.Replace(deployment("api", `          resources: {requests: {cpu: 100m, memory: 128Mi}, limits: {cpu: "2", memory: 3Gi}}
        - name: proxy
          image: ghcr.io/example/proxy:1.0.0
          resources: {requests: {cpu: 250m, memory: 256Mi}}
`, ""), "replicas: 1", "replicas: 2", 1)
	r := translate(t, manifests)
	if s := r.Services[0]; s.CPU != 3 || s.MemoryMiB != 3584 || s.Min != 2 {
		t.Errorf("recipe service = %+v", s)
	}
	sizes, err := Sizes(fromYAML(t, manifests))
	if err != nil || len(sizes) != 1 || sizes[0].Workload != r.Services[0].Workload || sizes[0].CPU != 3 || sizes[0].MemoryMiB != 3584 || sizes[0].Min != 2 || sizes[0].Max != 2 {
		t.Errorf("sizes = %+v, %v", sizes, err)
	}
	if _, err := Sizes(fromYAML(t, deployment("big", `          resources: {requests: {cpu: "16"}}
`, ""))); err == nil || !strings.Contains(err.Error(), "at most 8") {
		t.Errorf("a size Cloud Run has not gives no estimate: %v", err)
	}
}

// Min and max instances are the replicas without an autoscaler.
func TestInstancesFollowReplicas(t *testing.T) {
	r := translate(t, strings.Replace(deployment("web", "", ""), "replicas: 1", "replicas: 3", 1))
	if r.Services[0].Min != 3 || r.Services[0].Max != 3 {
		t.Errorf("instances %d-%d", r.Services[0].Min, r.Services[0].Max)
	}
	main := string(r.Main)
	if !strings.Contains(main, "min_instance_count = 3") || !strings.Contains(main, "max_instance_count = 3") {
		t.Error("the recipe does not scale to the replicas")
	}
}

// Gap 2: an autoscaler's minimum and maximum are the instances', and its
// CPU target, which Cloud Run cannot change, is a note.
func TestAutoscalerSetsInstances(t *testing.T) {
	r := translate(t, deployment("web", `          resources: {requests: {cpu: 500m}}
`, "")+`---
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata: {name: web}
spec:
  scaleTargetRef: {apiVersion: apps/v1, kind: Deployment, name: web}
  minReplicas: 2
  maxReplicas: 10
  metrics: [{type: Resource, resource: {name: cpu, target: {type: Utilization, averageUtilization: 70}}}]
`)
	if s := r.Services[0]; s.Min != 2 || s.Max != 10 || !s.Autoscaled {
		t.Errorf("service %+v", s)
	}
	main := string(r.Main)
	if !strings.Contains(main, "min_instance_count = 2") || !strings.Contains(main, "max_instance_count = 10") {
		t.Error("the recipe does not scale between the autoscaler's minimum and maximum")
	}
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "keeps CPU near 70%") {
		t.Errorf("notes %v", r.Notes)
	}
}

// A readiness probe is the startup probe when the chart gives none, with
// four minutes to pass; exec and TCP liveness probes become notes.
func TestProbes(t *testing.T) {
	r := translate(t, deployment("web", `          readinessProbe: {httpGet: {path: /ready, port: 8080}, periodSeconds: 5}
          livenessProbe: {exec: {command: [true]}}
`, ""))
	main := string(r.Main)
	startup := block(main, "startup_probe {")
	if !strings.Contains(startup, `path = "/ready"`) || !strings.Contains(startup, "failure_threshold = 48") {
		t.Errorf("startup probe:\n%s", startup)
	}
	if strings.Contains(main, "liveness_probe") {
		t.Error("an exec liveness probe became a Cloud Run probe")
	}
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "runs a command") {
		t.Errorf("notes %v", r.Notes)
	}
}

// Secret values never reach the recipe: each key is a secret with no
// version, and services read the version the platform wrote.
func TestSecretValuesNeverReachTheRecipe(t *testing.T) {
	p := fromYAML(t, `---
apiVersion: v1
kind: Secret
metadata: {name: db}
stringData: {url: "mysql://root:hunter2-do-not-leak@db/app"}
`+deployment("api", `          envFrom: [{secretRef: {name: db}}]
`, ""))
	s := settings("app")
	s.SecretVersions = map[string]string{"app-db-url": "4"}
	r, err := Translate(p, pinned(t, p, s))
	if err != nil {
		t.Fatal(err)
	}
	main := string(r.Main)
	if strings.Contains(main, "hunter2") {
		t.Fatal("a secret's value is in the recipe")
	}
	if strings.Contains(main, "google_secret_manager_secret_version") {
		t.Error("the recipe makes a secret version, which would keep the value in the state")
	}
	if !strings.Contains(main, `version = "4"`) || len(r.Secrets) != 1 || r.Secrets[0].ID != "app-db-url" {
		t.Errorf("secrets %+v", r.Secrets)
	}
	if len(r.SecretTargets) == 0 || r.ResourceTargets[0] != r.SecretTargets[0] {
		t.Errorf("the secrets are not applied first: %v", r.ResourceTargets)
	}
	for _, target := range r.ResourceTargets {
		if strings.HasPrefix(target, serviceType+".") {
			t.Errorf("the first apply changes the service %s", target)
		}
	}
}

// A key no container reads any more keeps its secret while Keep names it,
// and no container is given it.
func TestAKeptKeyKeepsItsSecret(t *testing.T) {
	p := fromYAML(t, deployment("api", `          env: [{name: DB, valueFrom: {secretKeyRef: {name: db, key: url}}}]
`, ""))
	s := settings("app")
	s.Keep = map[string][]string{"db": {"old_token"}}
	r, err := Translate(p, pinned(t, p, s))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, sec := range r.Secrets {
		ids = append(ids, sec.ID)
		// Only the key no container reads is kept, and nothing writes it.
		if sec.Kept != (sec.Key == "old_token") {
			t.Errorf("%s kept: %v", sec.ID, sec.Kept)
		}
	}
	if !slices.Equal(ids, []string{"app-db-url", "app-db-old_token"}) {
		t.Errorf("secrets %v", ids)
	}
	main := string(r.Main)
	if !strings.Contains(main, `toset(["app-db-old_token", "app-db-url"])`) {
		t.Errorf("the configuration does not keep the secret:\n%s", main)
	}
	if strings.Contains(main, `google_secret_manager_secret.key["app-db-old_token"].secret_id`) {
		t.Error("a container is given a key it does not read")
	}
	s.Keep = nil
	if r, err = Translate(p, pinned(t, p, s)); err != nil || strings.Contains(string(r.Main), "old_token") {
		t.Errorf("without Keep the secret stays (%v)", err)
	}
}

// Images on registries Cloud Run cannot pull from come through a remote
// repository; the registry's password is a secret the repository reads.
func TestImagesComeThroughARemoteRepository(t *testing.T) {
	p := fromYAML(t, deployment("api", "", ""))
	s := settings("app")
	s.Registry = &Registry{Host: "ghcr.io", Username: "deploy"}
	s.SecretVersions = map[string]string{RegistrySecret("app"): "1"}
	r, err := Translate(p, pinned(t, p, s))
	if err != nil {
		t.Fatal(err)
	}
	main := string(r.Main)
	if r.Repositories["ghcr.io"] == "" || !strings.Contains(main, `image = "us-central1-docker.pkg.dev/differently-example/`+r.Repositories["ghcr.io"]+`/example/api@sha256:`) {
		t.Errorf("repositories %v:\n%s", r.Repositories, main)
	}
	if !strings.Contains(main, `uri = "https://ghcr.io"`) || !strings.Contains(main, `username                = "deploy"`) || !strings.Contains(main, `/versions/1"`) {
		t.Error("the remote repository does not sign in with the stack's registry secret")
	}
}

// Cloud Run runs an image by its digest: one the registry did not resolve
// is refused, never deployed by its tag.
func TestAnImageWithoutADigestIsRefused(t *testing.T) {
	p := fromYAML(t, deployment("api", "", ""))
	if _, err := Translate(p, settings("app")); err == nil || !strings.Contains(err.Error(), "image ghcr.io/example/api:1.0.0 has no digest") {
		t.Fatalf("translated an image by its tag: %v", err)
	}
}

// A need's certificate authority, mounted from the stack's Secret as a
// file, is a secret volume on Cloud Run: the key's secret at the version
// written, in the file's directory.
func TestSecretFilesAreSecretVolumes(t *testing.T) {
	ca := deployment("api", `          volumeMounts: [{name: ca, mountPath: /etc/app/ca}]
`, `      volumes: [{name: ca, secret: {secretName: app, items: [{key: CA_CERTIFICATE, path: ca-bundle.pem}]}}]
`)
	p := fromYAML(t, ca)
	s := settings("app")
	id := SecretID("app", "app", "CA_CERTIFICATE")
	s.SecretVersions = map[string]string{id: "3"}
	r, err := Translate(p, pinned(t, p, s))
	if err != nil {
		t.Fatal(err)
	}
	api := block(string(r.Main), `resource "google_cloud_run_v2_service" "app_api"`)
	vol := secretVolume(id)
	for _, want := range []string{
		`secret = google_secret_manager_secret.key["` + id + `"].secret_id`,
		`path    = "ca-bundle.pem"`, `version = "3"`,
		`name       = "` + vol + `"`, `mount_path = "/etc/app/ca"`,
	} {
		if !strings.Contains(api, want) {
			t.Errorf("the service lacks %s:\n%s", want, api)
		}
	}
	if !slices.ContainsFunc(r.Secrets, func(sec Secret) bool { return sec.ID == id && sec.Secret == "app" && sec.Key == "CA_CERTIFICATE" }) {
		t.Errorf("the key's secret is not made: %+v", r.Secrets)
	}
	refused(t, deployment("api", `          volumeMounts: [{name: ca, mountPath: /etc/app}]
`, `      volumes: [{name: ca, secret: {secretName: app}}]
`), "mounts every key of Secret app")
}

// block is the HCL block that starts with header, to its closing brace.
func block(main, header string) string {
	i := strings.Index(main, header)
	if i < 0 {
		return ""
	}
	depth := 0
	for j := i; j < len(main); j++ {
		switch main[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return main[i : j+1]
			}
		}
	}
	return main[i:]
}

// A helm test hook is never deployed: only `helm test` runs it, on a
// cluster. It becomes no Cloud Run service or job, its image is not
// fetched, and the Service it calls needs no address for it.
func TestATestHookIsNeverDeployed(t *testing.T) {
	r := translate(t, deployment("api", "", "")+service("api")+`---
apiVersion: batch/v1
kind: Job
metadata: {name: probe, annotations: {helm.sh/hook: test}}
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: probe
          image: ghcr.io/example/probe:1.0.0
          env: [{name: API_URL, value: "http://api"}]
`)
	if len(r.Services) != 1 || r.Services[0].Workload != "Deployment api" {
		t.Errorf("services: %+v", r.Services)
	}
	if len(r.Jobs) != 0 {
		t.Errorf("a test hook became a job: %+v", r.Jobs)
	}
	if main := string(r.Main); strings.Contains(main, "probe") {
		t.Errorf("the recipe names the test hook:\n%s", main)
	}
}
