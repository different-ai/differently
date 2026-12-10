package containerapps

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// go test ./internal/platform/containerapps -update writes the goldens
// again. `make infra-validate` checks them with OpenTofu or Terraform.
var update = flag.Bool("update", false, "write the goldens again")

// portableOf reads one of the chart package's portable-form goldens: each
// chart rendered by the real Helm, as the release and namespace "check".
func portableOf(t *testing.T, name string) *chart.Portable {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "chart", "testdata", "portable", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var p chart.Portable
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

// specOf is a stack on a made-up subscription, with the Secrets the chart
// reads given as Differently writes them.
func specOf(t *testing.T, name string) Spec {
	t.Helper()
	p := portableOf(t, name)
	s := Spec{
		Installation: "acme", Stack: "check",
		Target:      Target{Name: "prod", Subscription: "00000000-0000-0000-0000-000000000000", ResourceGroup: "acme-prod", Location: "westeurope"},
		Environment: Environment{Name: EnvironmentName("prod"), ResourceGroup: "acme-prod"},
		Identity: Identity{
			ID:          "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-prod/providers/Microsoft.ManagedIdentity/userAssignedIdentities/acme-prod-check-app",
			ClientID:    "11111111-1111-1111-1111-111111111111",
			PrincipalID: "22222222-2222-2222-2222-222222222222",
		},
		Portable: p,
	}
	for _, o := range p.Objects {
		switch {
		case o.Role == chart.RoleSecret && o.Data != nil:
			s.Secrets = append(s.Secrets, Secret{Name: o.Name, Keys: o.Data.Keys})
		case o.Role == chart.RolePullSecret:
			s.Registry = &Registry{Secret: o.Name, Server: "registry.example.com", Username: "deploy"}
		}
	}
	return s
}

func golden(t *testing.T, dir string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", dir, "main.tf")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (go test ./internal/platform/containerapps -update writes it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs; go test ./internal/platform/containerapps -update writes it again, then read the diff:\n%s", path, got)
	}
}

var spaces = regexp.MustCompile(`[ \t]+`)

// squash is a recipe with each run of spaces one space: what the checks
// below read, whatever the alignment.
func squash(b []byte) string { return spaces.ReplaceAllString(string(b), " ") }

func translate(t *testing.T, s Spec) *Recipe {
	t.Helper()
	r, err := Translate(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func refused(t *testing.T, s Spec, want ...string) {
	t.Helper()
	_, err := Translate(s)
	if err == nil {
		t.Fatalf("translated, want a refusal with %q", want)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("refusal lacks %q:\n%v", w, err)
		}
	}
}

// The three charts the tests render, each as one golden: hello (no
// Ingress), notes (one host, a private registry) and the synthetic
// platforms chart (four services, three schedules, a volume, an
// autoscaler, four hosts: one bound, one waiting for its certificate, two
// waiting for their DNS records).
func TestGoldens(t *testing.T) {
	for _, name := range []string{"hello", "notes"} {
		t.Run(name, func(t *testing.T) {
			golden(t, name, translate(t, specOf(t, name)).Main)
		})
	}
	t.Run("platforms", func(t *testing.T) {
		s := specOf(t, "platforms")
		s.Hosts = []Host{{Name: "web.check.example.com", Ready: true, Bound: true}, {Name: "api.check.example.com", Ready: true}}
		golden(t, "platforms", translate(t, s).Main)
	})
	t.Run("secret-files", func(t *testing.T) {
		golden(t, "secret-files", translate(t, withSecretFiles(t)).Main)
	})
	t.Run("openwork-routes", func(t *testing.T) {
		s := withOpenWorkRoutes(t)
		s.Hosts = []Host{{Name: "api.check.example.com", Ready: true, Bound: true}, {Name: "models.check.example.com", Ready: true}}
		golden(t, "openwork-routes", translate(t, s).Main)
	})
	t.Run("environment", func(t *testing.T) {
		s := specOf(t, "hello")
		main, err := RenderEnvironment(EnvironmentSpec{Installation: "acme", Target: s.Target,
			Subnet: "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps"})
		if err != nil {
			t.Fatal(err)
		}
		golden(t, "environment", main)
	})
}

func TestPlatformsChart(t *testing.T) {
	s := specOf(t, "platforms")
	r := translate(t, s)
	main := squash(r.Main)
	apps := map[string]App{}
	for _, a := range r.Apps {
		apps[a.Name] = a
	}

	t.Run("apps are named after their Services", func(t *testing.T) {
		for _, name := range []string{"check-api", "check-router", "check-web", "check-worker"} {
			if _, ok := apps[name]; !ok {
				t.Errorf("no app %s: %+v", name, r.Apps)
			}
		}
		if !apps["check-web"].Public || !apps["check-api"].Public || !apps["check-router"].Public || apps["check-worker"].Public {
			t.Errorf("public apps: %+v", r.Apps)
		}
	})
	t.Run("the autoscaler is the app's scale and a CPU rule", func(t *testing.T) {
		if a := apps["check-api"]; a.MinReplicas != 1 || a.MaxReplicas != 4 {
			t.Errorf("check-api scales %d to %d", a.MinReplicas, a.MaxReplicas)
		}
		if !strings.Contains(main, `value = "70"`) || !strings.Contains(main, `type = "cpu"`) {
			t.Errorf("no CPU rule at 70%%:\n%s", main)
		}
	})
	t.Run("a long name is the short one and a public app on port 80 its container's port", func(t *testing.T) {
		// router's UPSTREAM is http://check-web.check: web is public, and
		// answers plain HTTP on 80 with a redirect, so the call goes to
		// web's container port 3000, which web exposes inside.
		if !strings.Contains(main, `value = "http://check-web:3000"`) {
			t.Errorf("UPSTREAM not rewritten:\n%s", main)
		}
		if strings.Contains(main, "check-web.check") || strings.Contains(main, ".svc") {
			t.Errorf("a long form is left:\n%s", main)
		}
	})
	t.Run("secrets are Key Vault references, never values", func(t *testing.T) {
		for _, want := range []string{
			`keyVaultUrl = join("", [azurerm_key_vault.stack.vault_uri, "secrets/` + SecretName("differently-check", "DATABASE_URL") + `"])`,
			`passwordSecretRef = "` + RegistrySecret + `"`,
			`role_definition_name = "Key Vault Secrets User"`,
		} {
			if !strings.Contains(main, want) {
				t.Errorf("lacks %s", want)
			}
		}
		names := map[string]bool{}
		for _, v := range r.VaultSecrets {
			names[v.Name] = true
		}
		if !names[RegistrySecret] || !names[SecretName("differently-check", "SESSION_SECRET")] {
			t.Errorf("vault secrets: %+v", r.VaultSecrets)
		}
	})
	t.Run("every app and job takes the stack identity", func(t *testing.T) {
		if n := strings.Count(main, `identity_ids = [local.identity_id]`); n != len(r.Apps)+len(r.Schedules)+1 {
			t.Errorf("%d identity blocks for %d apps, %d schedules and the migration", n, len(r.Apps), len(r.Schedules))
		}
		if !strings.Contains(main, `name = "AZURE_CLIENT_ID"`) {
			t.Errorf("no AZURE_CLIENT_ID:\n%s", main)
		}
	})
	t.Run("the volume is a file share backed up daily for 7 days", func(t *testing.T) {
		if v := r.Volume; v == nil || v.BackupDays != 7 || v.SizeGiB != 5 || v.AccessMode != "ReadWrite" {
			t.Errorf("volume: %+v", r.Volume)
		}
		if !strings.Contains(main, `resource "azurerm_backup_protected_file_share" "files"`) || !strings.Contains(main, "count = 7") {
			t.Errorf("no daily backup kept 7 days:\n%s", main)
		}
	})
	t.Run("jobs: the migration by hand, the CronJobs on their schedules", func(t *testing.T) {
		if r.Migration == nil || len(r.Schedules) != 3 {
			t.Fatalf("migration %+v, schedules %+v", r.Migration, r.Schedules)
		}
		if !strings.Contains(main, `triggerType = "Manual"`) || strings.Count(main, `triggerType = "Schedule"`) != 3 {
			t.Errorf("triggers:\n%s", main)
		}
	})
	t.Run("the rollout's first apply leaves the apps and schedules alone", func(t *testing.T) {
		for _, target := range r.ResourceTargets {
			if strings.HasPrefix(target, "azapi_resource.app_") || (strings.HasPrefix(target, "azapi_resource.job_") && target != r.Migration.Address) {
				t.Errorf("resource targets hold %s", target)
			}
		}
		if !strings.Contains(strings.Join(r.ResourceTargets, " "), r.Migration.Address) {
			t.Errorf("resource targets lack the migration: %v", r.ResourceTargets)
		}
	})
	t.Run("hosts wait for their DNS records", func(t *testing.T) {
		if strings.Contains(main, "customDomains") || strings.Contains(main, certificatesAPI) {
			t.Errorf("a host with no DNS records is added:\n%s", main)
		}
		// api.'s /v1/stream goes to the same Service as its /, so the host
		// is that one app's; chat. is web's second host, models. the router's.
		if len(r.Routes) != 4 || r.Routes[0].Host != "api.check.example.com" || r.Routes[0].App != "check-api" ||
			r.Routes[1].App != "check-web" || r.Routes[2].Host != "models.check.example.com" || r.Routes[2].App != "check-router" {
			t.Errorf("routes: %+v", r.Routes)
		}
	})
}

func TestHostsAreAddedThenBound(t *testing.T) {
	s := specOf(t, "platforms")
	s.Hosts = []Host{{Name: "web.check.example.com", Ready: true}}
	main := squash(translate(t, s).Main)
	if !strings.Contains(main, `bindingType = "Disabled"`) || !strings.Contains(main, `depends_on = [azapi_resource.app_check-web]`) {
		t.Errorf("a ready host is not added unbound before its certificate:\n%s", main)
	}
	s.Hosts[0].Bound = true
	main = squash(translate(t, s).Main)
	if !strings.Contains(main, `bindingType = "SniEnabled"`) {
		t.Errorf("a host with its certificate is not bound:\n%s", main)
	}
}

func TestHeldTrafficStaysOnTheServingRevision(t *testing.T) {
	s := specOf(t, "platforms")
	s.Hold = map[string]string{"check-web": "check-web--0000001"}
	main := squash(translate(t, s).Main)
	if !strings.Contains(main, `revisionName = "check-web--0000001"`) {
		t.Errorf("web's traffic is not held:\n%s", main)
	}
	if strings.Count(main, "latestRevision = true") != 3 {
		t.Errorf("the other public and internal apps should send traffic to their latest revision:\n%s", main)
	}
}

func TestTheCustomersEnvironmentIsOnlyRead(t *testing.T) {
	s := specOf(t, "platforms")
	s.Environment = Environment{Name: "corp-apps", ResourceGroup: "corp-shared", Existing: true}
	main := squash(translate(t, s).Main)
	if strings.Contains(main, `resource "azurerm_container_app_environment"`) || strings.Contains(main, "managedEnvironments@") {
		t.Errorf("the stack's recipe would make or change an environment:\n%s", main)
	}
	if !strings.Contains(main, `data "azurerm_container_app_environment" "stack"`) || !strings.Contains(main, `name = "corp-apps"`) {
		t.Errorf("the customer's environment is not read:\n%s", main)
	}
}

func TestBackupDays(t *testing.T) {
	s := specOf(t, "platforms")
	days := 30
	s.BackupDays = &days
	if r := translate(t, s); r.Volume.BackupDays != 30 || !strings.Contains(squash(r.Main), "count = 30") {
		t.Errorf("backupDays 30: %+v", r.Volume)
	}
	days = 0
	r := translate(t, s)
	if strings.Contains(squash(r.Main), "azurerm_recovery_services_vault") || len(r.Notes) == 0 || !strings.Contains(strings.Join(r.Notes, "\n"), "not backed up") {
		t.Errorf("backupDays 0 still backs up, or says nothing: %v", r.Notes)
	}
	days = 300
	refused(t, s, "backupDays is 300")
}

func TestRefusals(t *testing.T) {
	t.Run("an exec probe", func(t *testing.T) {
		s := specOf(t, "platforms")
		for i := range s.Portable.Objects {
			if o := &s.Portable.Objects[i]; o.Name == "check-api" && o.Workload != nil {
				o.Workload.Containers[0].Checks[0] = chart.PortableProbe{Kind: "readiness", How: "exec", Command: []string{"true"}}
			}
		}
		refused(t, s, "readiness probe is exec", "HTTP or TCP only")
	})
	t.Run("more than 4 vCPU", func(t *testing.T) {
		s := specOf(t, "platforms")
		for i := range s.Portable.Objects {
			if o := &s.Portable.Objects[i]; o.Name == "check-api" && o.Workload != nil {
				o.Workload.Containers[0].CPU = "6"
			}
		}
		refused(t, s, "asks for 6 vCPU", "at most 4 vCPU")
	})
	path := func(p, kind string) Spec {
		s := specOf(t, "platforms")
		for i := range s.Portable.Objects {
			if o := &s.Portable.Objects[i]; o.Role == chart.RoleIngress && o.Name == "check" {
				for j := range o.Route.Paths {
					if r := &o.Route.Paths[j]; r.Path == "/v1/stream" {
						r.Path, r.PathType = p, kind
					}
				}
			}
		}
		return s
	}
	t.Run("a path each controller reads its own way", func(t *testing.T) {
		refused(t, path("/api", "ImplementationSpecific"), "Ingress check routes api.check.example.com/api to Service check-api, and its pathType, ImplementationSpecific, is read by each Ingress controller its own way")
	})
	t.Run("a path that is a pattern", func(t *testing.T) {
		refused(t, path("/api/.*", "Prefix"), "its path is a pattern, which a container service does not match")
	})
	t.Run("one path to two Services", func(t *testing.T) {
		s := withOpenWorkRoutes(t)
		for i := range s.Portable.Objects {
			if o := &s.Portable.Objects[i]; o.Role == chart.RoleIngress && o.Name == "check-gateway" {
				o.Route.Paths[1].Path = "/"
			}
		}
		refused(t, s, "Ingresses check-app and check-gateway route api.check.example.com/ to Services check-api and check-gateway, and which one wins is left to each Ingress controller")
	})
	t.Run("a Secret Differently does not write", func(t *testing.T) {
		s := specOf(t, "platforms")
		s.Secrets = nil
		refused(t, s, "of Secret differently-check, which is not one Differently writes")
	})
	t.Run("a pull Secret with no sign-in", func(t *testing.T) {
		s := specOf(t, "platforms")
		s.Registry = nil
		refused(t, s, "registry.username and registry.password")
	})
	t.Run("nothing known of the identity", func(t *testing.T) {
		s := specOf(t, "platforms")
		s.Identity = Identity{}
		if _, err := Translate(s); err == nil || !strings.Contains(err.Error(), "identity") {
			t.Errorf("translated with no identity: %v", err)
		}
	})
}

// The S3 gateway Differently adds to an Azure stack's portable form (a
// Deployment and an internal Service) is one more app, reached by name
// inside the environment, taking the stack identity like the others.
func TestTheGatewayIsAnInternalApp(t *testing.T) {
	s := specOf(t, "hello")
	one := 1
	s.Portable.Objects = append(s.Portable.Objects,
		chart.PortableObject{Kind: "Deployment", Name: "check-s3", Role: chart.RoleService, On: runs(),
			Workload: &chart.PortableWorkload{Replicas: &one, Containers: []chart.PortableContainer{{
				Name: "gateway", Image: "versity/versitygw@sha256:" + strings.Repeat("a", 64), Ports: []int{7070}, CPU: "250m", Memory: "256Mi",
				Args: []string{"azure"}, Checks: []chart.PortableProbe{{Kind: "readiness", How: "tcp", Port: 7070, PeriodSeconds: 10, TimeoutSeconds: 1, FailureThreshold: 3}},
			}}}},
		chart.PortableObject{Kind: "Service", Name: "check-s3", Role: chart.RoleAddress, On: runs(),
			Address: &chart.PortableAddress{Type: "ClusterIP", Ports: []chart.PortablePort{{Port: 7070}}, Workloads: []string{"Deployment check-s3"}}},
	)
	r := translate(t, s)
	var gw *App
	for i := range r.Apps {
		if r.Apps[i].Name == "check-s3" {
			gw = &r.Apps[i]
		}
	}
	if gw == nil || gw.Public || !gw.Ingress {
		t.Fatalf("gateway app: %+v", gw)
	}
	main := squash(r.Main)
	for _, want := range []string{`resource "azapi_resource" "app_check-s3"`, `exposedPort = 7070`, `value = "11111111-1111-1111-1111-111111111111"`, "tcpSocket"} {
		if !strings.Contains(main, want) {
			t.Errorf("gateway lacks %s:\n%s", want, main)
		}
	}
}

// withSecretFiles is the hello chart with an app that reads keys of the
// stack's Secret as files: a folder of one file, as a need's certificate
// authority is mounted, and one file on its own (subPath).
func withSecretFiles(t *testing.T) Spec {
	s := specOf(t, "hello")
	one := 1
	s.Portable.Objects = append(s.Portable.Objects,
		chart.PortableObject{Kind: "Deployment", Name: "check-reader", Role: chart.RoleService, On: runs(),
			Workload: &chart.PortableWorkload{Replicas: &one, Containers: []chart.PortableContainer{{
				Name: "reader", Image: "example/reader@sha256:" + strings.Repeat("b", 64), CPU: "250m", Memory: "256Mi",
				Env: []chart.PortableEnv{{Name: "NODE_EXTRA_CA_CERTS", Value: "/etc/reader/ca/ca-bundle.pem"}},
				Mounts: []chart.PortableMount{
					{Path: "/etc/reader/ca", Volume: "ca", Source: "Secret differently-check", Files: []chart.PortableFile{{Key: "DATA_KEY", Path: "/etc/reader/ca/ca-bundle.pem"}}},
					{Path: "/etc/reader/app.key", Volume: "key", Source: "Secret differently-check", SubPath: "app.key", Files: []chart.PortableFile{{Key: "APP_SECRET", Path: "/etc/reader/app.key"}}},
				},
			}}}},
	)
	return s
}

// A Secret mounted as files is a Secret volume of Key Vault references,
// each file where the chart puts it; a Secret Differently does not write
// is refused.
func TestSecretFilesAreSecretVolumes(t *testing.T) {
	main := squash(translate(t, withSecretFiles(t)).Main)
	for _, want := range []string{
		`storageType = "Secret"`,
		"secretRef = \"" + SecretName("differently-check", "DATA_KEY") + "\"\n path = \"ca-bundle.pem\"",
		"mountPath = \"/etc/reader/ca\"",
		"secretRef = \"" + SecretName("differently-check", "APP_SECRET") + "\"\n path = \"app.key\"",
		"mountPath = \"/etc/reader/app.key\"\n subPath = \"app.key\"",
		"keyVaultUrl = join(\"\", [azurerm_key_vault.stack.vault_uri, \"secrets/" + SecretName("differently-check", "DATA_KEY") + "\"])",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("lacks %s:\n%s", want, main)
		}
	}

	s := withSecretFiles(t)
	w := s.Portable.Objects[len(s.Portable.Objects)-1].Workload
	w.Containers[0].Mounts = append(w.Containers[0].Mounts, chart.PortableMount{Path: "/etc/other", Source: "Secret someone-elses"})
	if _, err := Translate(s); err == nil || !strings.Contains(err.Error(), "mounts Secret someone-elses at /etc/other, which is not one Differently writes for the stack") {
		t.Errorf("a Secret Differently does not write: %v", err)
	}

	// A whole Secret is every key Differently writes, each a file named
	// after its key in the mount's folder.
	s = withSecretFiles(t)
	w = s.Portable.Objects[len(s.Portable.Objects)-1].Workload
	w.Containers[0].Mounts = []chart.PortableMount{{Path: "/etc/all", Source: "Secret differently-check"}}
	main = squash(translate(t, s).Main)
	for _, key := range []string{"APP_SECRET", "DATA_KEY"} {
		if want := "secretRef = \"" + SecretName("differently-check", key) + "\"\n path = \"" + key + "\""; !strings.Contains(main, want) {
			t.Errorf("whole Secret lacks %s:\n%s", want, main)
		}
	}
	if strings.Contains(main, "subPath") {
		t.Errorf("a whole Secret is a folder, not one file:\n%s", main)
	}

	for _, tc := range []struct {
		name  string
		mount chart.PortableMount
		says  string
	}{
		{"a key it does not write", chart.PortableMount{Path: "/etc/ca", Source: "Secret differently-check", Files: []chart.PortableFile{{Key: "NOT_WRITTEN", Path: "/etc/ca/x.pem"}}},
			"mounts key NOT_WRITTEN of Secret differently-check, which is not one Differently writes"},
		{"a file outside the folder", chart.PortableMount{Path: "/etc/ca", Source: "Secret differently-check", Files: []chart.PortableFile{{Key: "DATA_KEY", Path: "/etc/cabundle.pem"}}},
			"mounts key DATA_KEY of Secret differently-check at /etc/cabundle.pem, outside the mount's folder /etc/ca"},
		{"a file at the folder among others", chart.PortableMount{Path: "/etc/ca", Source: "Secret differently-check", Files: []chart.PortableFile{{Key: "DATA_KEY", Path: "/etc/ca"}, {Key: "APP_SECRET", Path: "/etc/ca/app.key"}}},
			"mounts key DATA_KEY of Secret differently-check at /etc/ca, outside the mount's folder /etc/ca"},
		{"one file that is no key's", chart.PortableMount{Path: "/etc/ca.pem", Source: "Secret differently-check", SubPath: "ca.pem"},
			"mounts ca.pem of Secret differently-check at /etc/ca.pem, and no key of it is a file of that name"},
	} {
		s := withSecretFiles(t)
		w := s.Portable.Objects[len(s.Portable.Objects)-1].Workload
		w.Containers[0].Mounts = []chart.PortableMount{tc.mount}
		if _, err := Translate(s); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// The same mounts as the portable form reads them from a chart's YAML, not
// written by hand: Container Apps takes its Files and SubPath for a key
// mounted into a folder by items and for one key mounted with subPath.
func TestSecretFilesFromRenderedYAML(t *testing.T) {
	p, err := chart.PortableOf([]byte(`apiVersion: apps/v1
kind: Deployment
metadata: {name: check-reader}
spec:
  selector: {matchLabels: {app: reader}}
  template:
    metadata: {labels: {app: reader}}
    spec:
      containers:
        - name: reader
          image: example/reader@sha256:`+strings.Repeat("b", 64)+`
          resources: {requests: {cpu: 250m, memory: 256Mi}}
          volumeMounts:
            - {name: ca, mountPath: /etc/reader/ca, readOnly: true}
            - {name: key, mountPath: /etc/reader/app.key, subPath: app.key}
      volumes:
        - name: ca
          secret: {secretName: differently-check, items: [{key: DATA_KEY, path: ca-bundle.pem}]}
        - name: key
          secret: {secretName: differently-check, items: [{key: APP_SECRET, path: app.key}]}
`), "check")
	if err != nil {
		t.Fatal(err)
	}
	s := specOf(t, "hello")
	for _, o := range p.Objects {
		if o.Kind == "Deployment" {
			if !o.On[platform.ContainerApps].Runs {
				t.Fatalf("the portable form keeps it off Container Apps: %+v", o.On[platform.ContainerApps])
			}
			s.Portable.Objects = append(s.Portable.Objects, o)
		}
	}
	main := squash(translate(t, s).Main)
	for _, want := range []string{
		"secretRef = \"" + SecretName("differently-check", "DATA_KEY") + "\"\n path = \"ca-bundle.pem\"",
		"mountPath = \"/etc/reader/ca\"",
		"secretRef = \"" + SecretName("differently-check", "APP_SECRET") + "\"\n path = \"app.key\"",
		"mountPath = \"/etc/reader/app.key\"\n subPath = \"app.key\"",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("lacks %s:\n%s", want, main)
		}
	}
}

// Each Key Vault reference names the version apply wrote, when it gives
// one, so a restarted or new revision reads that value and no older one.
func TestSecretVersionsPinTheReferences(t *testing.T) {
	s := specOf(t, "platforms")
	name := SecretName("differently-check", "DATABASE_URL")
	s.SecretVersions = map[string]string{name: "0123abcd"}
	main := squash(translate(t, s).Main)
	if !strings.Contains(main, `secrets/`+name+`/0123abcd"`) {
		t.Errorf("the reference is not pinned:\n%s", main)
	}
	if !strings.Contains(main, `secrets/`+SecretName("differently-check", "SESSION_SECRET")+`"`) {
		t.Errorf("a secret with no version given is pinned:\n%s", main)
	}
}

// A version is text a cloud tool answered. Whatever it holds stays inside
// one string literal: a quote does not end the string, and a template
// sequence is not read as an expression.
func TestAVersionCannotLeaveItsStringLiteral(t *testing.T) {
	s := specOf(t, "platforms")
	name := SecretName("differently-check", "DATABASE_URL")
	s.SecretVersions = map[string]string{name: `1", other = "${var.x}`}
	main := squash(translate(t, s).Main)
	want := `keyVaultUrl = join("", [azurerm_key_vault.stack.vault_uri, "secrets/` + name + `/1\", other = \"$${var.x}"])`
	if !strings.Contains(main, want) {
		i := strings.Index(main, "secrets/"+name)
		if i < 0 {
			t.Fatalf("no reference to %s:\n%s", name, main)
		}
		t.Errorf("the version left its string literal:\n got %s\nwant %s", main[max(0, i-70):min(len(main), i+120)], want)
	}
}

// withOpenWorkRoutes is the platforms chart with OpenWork's Ingresses: one
// for the application's hosts, the front end at web. and chat. and the API
// at api., and one for the model gateway, at models. and at the API host's
// /v1/ai.
func withOpenWorkRoutes(t *testing.T) Spec {
	t.Helper()
	s := specOf(t, "platforms")
	var objects []chart.PortableObject
	for _, o := range s.Portable.Objects {
		if o.Role == chart.RoleIngress {
			continue
		}
		objects = append(objects, o)
		if o.Name == "check-router" && (o.Role == chart.RoleService || o.Role == chart.RoleAddress) {
			// The gateway is another Deployment and its Service.
			var g chart.PortableObject
			b, err := json.Marshal(o)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &g); err != nil {
				t.Fatal(err)
			}
			g.Name = "check-gateway"
			if g.Address != nil {
				g.Address.Workloads = []string{"Deployment check-gateway"}
			}
			objects = append(objects, g)
		}
	}
	prefix := func(host, path, svc string) chart.PortablePath {
		return chart.PortablePath{Host: host + ".check.example.com", Path: path, PathType: "Prefix", Service: svc, Port: "http"}
	}
	on := map[platform.Name]chart.Fit{platform.ContainerApps: {Runs: true}}
	objects = append(objects,
		chart.PortableObject{Kind: "Ingress", Name: "check-app", Role: chart.RoleIngress, On: on, Route: &chart.PortableRoute{TLS: true, Paths: []chart.PortablePath{
			prefix("web", "/", "check-web"), prefix("chat", "/", "check-web"), prefix("api", "/", "check-api")}}},
		chart.PortableObject{Kind: "Ingress", Name: "check-gateway", Role: chart.RoleIngress, On: on, Route: &chart.PortableRoute{TLS: true, Paths: []chart.PortablePath{
			prefix("models", "/", "check-gateway"), prefix("api", "/v1/ai/", "check-gateway")}}},
	)
	s.Portable.Objects = objects
	return s
}

// OpenWork's shape: the hosts each app takes whole are its custom domains,
// and the API host, whose /v1/ai goes to the gateway, is a route
// configuration whose most specific rule comes first.
func TestHostPathsAreARouteConfiguration(t *testing.T) {
	r := translate(t, withOpenWorkRoutes(t))
	byHost := map[string]Route{}
	for _, route := range r.Routes {
		byHost[route.Host] = route
	}
	for host, app := range map[string]string{"web.check.example.com": "check-web", "chat.check.example.com": "check-web", "models.check.example.com": "check-gateway"} {
		if got := byHost[host]; got.App != app || got.Config != "" {
			t.Errorf("%s: %+v, want app %s", host, got, app)
		}
	}
	api := byHost["api.check.example.com"]
	want := []RoutePath{{Path: "/v1/ai", App: "check-gateway"}, {Path: "/", App: "check-api"}}
	if api.App != "" || api.Config != RouteConfigName("check", "api.check.example.com") || !slices.Equal(api.Paths, want) || !api.ARecord() {
		t.Errorf("api host: %+v, want paths %+v", api, want)
	}
	if got := r.RouteConfigs(); len(got) != 1 || got[0] != api.Config {
		t.Errorf("route configurations: %v", got)
	}
	for _, name := range []string{api.Config, RouteConfigName(strings.Repeat("long-stack-", 6), "a.very.long.host.name.example.com")} {
		if !routesRE.MatchString(name) {
			t.Errorf("route configuration name %q is not lower-case letters and digits, 3 to 63", name)
		}
	}
	main := squash(r.Main)
	for _, want := range []string{
		`type = "` + routesAPI + `"`,
		`name = "` + api.Config + `"`,
		`customDomains = []`,
		"match = {\n pathSeparatedPrefix = \"/v1/ai\"\n caseSensitive = true",
		"targets = [\n {\n containerApp = azapi_resource.app_check-gateway.name",
		"match = {\n prefix = \"/\"\n caseSensitive = true",
		"containerApp = azapi_resource.app_check-api.name",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("lacks %s:\n%s", want, main)
		}
	}
	if strings.Index(main, "/v1/ai") > strings.Index(main, `prefix = "/"`) {
		t.Errorf("the catch-all rule comes before /v1/ai:\n%s", main)
	}
	for _, a := range r.Apps {
		if (a.Name == "check-api" || a.Name == "check-gateway") && !a.Public {
			t.Errorf("app %s, which a route configuration sends to, is not public: %+v", a.Name, a)
		}
	}
}

// Kubernetes takes the longest match, and an exact path before a prefix of
// its length; an Exact rule is matched whole.
func TestRouteRulesTakeTheMostSpecificFirst(t *testing.T) {
	s := withOpenWorkRoutes(t)
	for i := range s.Portable.Objects {
		if o := &s.Portable.Objects[i]; o.Name == "check-gateway" && o.Role == chart.RoleIngress {
			o.Route.Paths = append(o.Route.Paths,
				chart.PortablePath{Host: "api.check.example.com", Path: "/v1", PathType: "Prefix", Service: "check-router"},
				chart.PortablePath{Host: "api.check.example.com", Path: "/v1", PathType: "Exact", Service: "check-gateway"},
				chart.PortablePath{Host: "api.check.example.com", Path: "/v1/ai/", PathType: "Prefix", Service: "check-gateway"})
		}
	}
	r := translate(t, s)
	var api Route
	for _, route := range r.Routes {
		if route.Host == "api.check.example.com" {
			api = route
		}
	}
	want := []RoutePath{{Path: "/v1/ai", App: "check-gateway"}, {Path: "/v1", Exact: true, App: "check-gateway"}, {Path: "/v1", App: "check-router"}, {Path: "/", App: "check-api"}}
	if !slices.Equal(api.Paths, want) {
		t.Errorf("paths %+v, want %+v", api.Paths, want)
	}
	if main := squash(r.Main); !strings.Contains(main, "match = {\n path = \"/v1\"\n caseSensitive = true") {
		t.Errorf("an exact path is not matched whole:\n%s", main)
	}
}

// A route configuration's rule sends to the revision serving while a new
// one starts, as the app's own traffic does, and its host is added, then
// bound, as an app's is: an A record and a certificate Azure checks over
// HTTP.
func TestRouteConfigurationsHoldTrafficAndBindHosts(t *testing.T) {
	s := withOpenWorkRoutes(t)
	s.Hold = map[string]string{"check-api": "check-api--0000001"}
	s.Hosts = []Host{{Name: "api.check.example.com", Ready: true}}
	main := squash(translate(t, s).Main)
	for _, want := range []string{
		"containerApp = azapi_resource.app_check-api.name\n revision = \"check-api--0000001\"",
		"customDomains = [\n {\n name = \"api.check.example.com\"\n bindingType = \"Disabled\"",
		`domainControlValidation = "HTTP"`,
		`depends_on = [azapi_resource.routes_api_check_example_com]`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("lacks %s:\n%s", want, main)
		}
	}
	if strings.Contains(main, "containerApp = azapi_resource.app_check-gateway.name\n revision") {
		t.Errorf("an app that is not held is pinned:\n%s", main)
	}
	s.Hold, s.Hosts[0].Bound = nil, true
	main = squash(translate(t, s).Main)
	if !strings.Contains(main, "bindingType = \"SniEnabled\"\n certificateId = azapi_resource.certificate_api_check_example_com.id") || strings.Contains(main, "revision = ") {
		t.Errorf("the host is not bound, or a rule is still pinned:\n%s", main)
	}
}

func runs() map[platform.Name]chart.Fit {
	return map[platform.Name]chart.Fit{platform.ContainerApps: {Runs: true}}
}

func TestSizes(t *testing.T) {
	for _, c := range []struct {
		cpu, memory string
		want        float64
	}{
		{"", "", 0.25}, {"100m", "128Mi", 0.25}, {"500m", "512Mi", 0.5}, {"250m", "1Gi", 0.5}, {"1", "3Gi", 1.5}, {"2", "1Gi", 2},
	} {
		got, err := sizeOf(c.cpu, c.memory)
		if err != nil || got != c.want {
			t.Errorf("sizeOf(%q, %q) = %v, %v; want %v", c.cpu, c.memory, got, err, c.want)
		}
	}
	if _, err := sizeOf("lots", ""); err == nil {
		t.Error("a CPU that is no quantity is taken")
	}
}

func TestEnvironmentID(t *testing.T) {
	sub, group, name, err := ParseEnvironmentID("/subscriptions/s1/resourceGroups/rg1/providers/Microsoft.App/managedEnvironments/env1")
	if err != nil || sub != "s1" || group != "rg1" || name != "env1" {
		t.Errorf("%s %s %s %v", sub, group, name, err)
	}
	if _, _, _, err := ParseEnvironmentID("/subscriptions/s1/resourceGroups/rg1/providers/Microsoft.Web/sites/x"); err == nil {
		t.Error("a site is taken for an environment")
	}
}

// A replica is given its containers' shares, summed, and Sizes reads the
// same scale and size from the chart alone that Translate writes.
func TestSizesAreWhatAReplicaIsGiven(t *testing.T) {
	s := specOf(t, "notes")
	var web *chart.PortableObject
	for i := range s.Portable.Objects {
		if o := &s.Portable.Objects[i]; o.Name == "check-web" && o.Role == chart.RoleService {
			web = o
		}
	}
	three := 3
	web.Workload.Replicas = &three
	web.Workload.Containers[0].CPU, web.Workload.Containers[0].Memory = "300m", "1Gi"
	side := web.Workload.Containers[0]
	side.Name, side.CPU, side.Memory = "proxy", "", "500Mi"
	web.Workload.Containers = append(web.Workload.Containers, side)
	r, err := Translate(s)
	if err != nil {
		t.Fatal(err)
	}
	sizes, err := Sizes(s.Portable)
	if err != nil || len(sizes) != len(r.Apps) {
		t.Fatalf("sizes = %+v, %v; apps %+v", sizes, err, r.Apps)
	}
	for _, a := range r.Apps {
		i := slices.IndexFunc(sizes, func(z AppSize) bool { return z.Workload == "Deployment "+a.Deployment })
		if i < 0 || sizes[i].MinReplicas != a.MinReplicas || sizes[i].MaxReplicas != a.MaxReplicas {
			t.Errorf("app %+v, sizes %+v", a, sizes)
		}
	}
	// 300m and 1Gi round up to 0.5 vCPU; 500Mi fits 0.25 vCPU and 0.5 GiB.
	i := slices.IndexFunc(sizes, func(z AppSize) bool { return z.Workload == "Deployment check-web" })
	if z := sizes[i]; z.MinReplicas != 3 || z.CPU != 0.75 || z.MemoryGiB() != 1.5 {
		t.Errorf("web = %+v", z)
	}
	if main := string(r.Main); !strings.Contains(main, "cpu    = 0.5\n") || !strings.Contains(main, "memory = \"1Gi\"") || !strings.Contains(main, "minReplicas = 3") {
		t.Error("the recipe does not give web the sizes Sizes priced")
	}
	web.Workload.Containers[0].CPU = "4"
	if _, err := Sizes(s.Portable); err == nil || !strings.Contains(err.Error(), "at most 4 vCPU") {
		t.Errorf("a replica larger than a container app gives no estimate: %v", err)
	}
}
