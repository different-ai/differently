package ecs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/tfrun"
)

func needsHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
}

// rendered is a chart as the contract check renders it, release "check".
func rendered(t *testing.T, dir string) *chart.Portable {
	t.Helper()
	needsHelm(t)
	r, err := chart.Check(context.Background(), chart.Options{Dir: dir, Render: chart.Helm})
	if err != nil {
		t.Fatal(err)
	}
	label := r.Renders[0]
	for _, l := range r.Renders {
		if strings.Contains(l, " and parts ") {
			label = l
			break
		}
	}
	return r.Portable[label]
}

// secretsOf are the Secrets Differently writes for a chart: the ones it
// reads and does not render.
func secretsOf(p *chart.Portable) map[string][]string {
	out := map[string][]string{}
	for _, o := range p.Objects {
		if o.Role == chart.RoleSecret && o.Data != nil && o.Data.Given {
			out[o.Name] = o.Data.Keys
		}
	}
	return out
}

func input(p *chart.Portable) Input {
	in := Input{
		Installation: "acme", Target: Target{Name: "prod", Account: "123456789012", Region: "us-east-1"},
		Stack: "check", Version: "1.0.0", Portable: p,
		Network: Network{
			VPC:                "vpc-0a1b2c3d4e5f60718",
			PrivateSubnets:     []string{"subnet-0private0a", "subnet-0private0b"},
			PublicSubnets:      []string{"subnet-0public00a", "subnet-0public00b"},
			Zones:              map[string]string{"subnet-0private0a": "us-east-1a", "subnet-0private0b": "us-east-1b"},
			TasksSecurityGroup: "sg-0tasks000000001",
		},
		Existing:     Existing{Cluster: "acme-prod"},
		Secrets:      secretsOf(p),
		Certificates: map[string]string{},
	}
	return in
}

func certify(in *Input, t *Translation) {
	for i, h := range t.Hosts {
		in.Certificates[h] = "arn:aws:acm:us-east-1:123456789012:certificate/0000000" + string(rune('a'+i))
	}
}

// writeGolden compares a configuration with testdata/NAME, or writes it
// with DIFFERENTLY_UPDATE_GOLDEN=1. `make infra-validate` validates each
// directory with OpenTofu and Terraform.
func writeGolden(t *testing.T, name string, files map[string][]byte) {
	t.Helper()
	dir := filepath.Join("testdata", name)
	for _, file := range []string{tfrun.MainFile, tfrun.BackendFile} {
		path := filepath.Join(dir, file)
		if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, files[file], 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%v (DIFFERENTLY_UPDATE_GOLDEN=1 go test ./internal/platform/ecs writes it)", err)
		}
		if !bytes.Equal(files[file], want) {
			t.Errorf("%s differs; DIFFERENTLY_UPDATE_GOLDEN=1 go test ./internal/platform/ecs writes it again, then read the diff", path)
		}
	}
}

func render(t *testing.T, in Input) (string, *Translation) {
	t.Helper()
	tr, err := Translate(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Certificates) == 0 {
		certify(&in, tr)
	}
	files, tr, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(files[tfrun.MainFile]), tr
}

func TestGoldens(t *testing.T) {
	for _, c := range []struct {
		name, dir string
		change    func(*Input)
	}{
		{"platforms", "../../../test/stacks/platforms", func(in *Input) {
			in.TaskRole = "arn:aws:iam::123456789012:role/acme-prod-check-app"
			in.Network.ClientsSecurityGroup = "sg-0clients0000001"
		}},
		{"platforms-existing", "../../../test/stacks/platforms", func(in *Input) {
			in.Existing = Existing{Cluster: "openwork-prod",
				Listener:                   "arn:aws:elasticloadbalancing:us-east-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2",
				LoadBalancerSecurityGroups: []string{"sg-0webalb00000001"},
				PriorityFrom:               1000, PriorityTo: 1099, Taken: []int{1000, 1001, 1003}}
			in.Network.PublicSubnets = nil
		}},
		{"notes", "../../../examples/stacks/notes", func(in *Input) {
			in.Reversible = true
			fourteen := 14
			in.BackupDays = &fourteen
			in.Architecture = "ARM64"
		}},
		{"hello", "../../../test/stacks/hello", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := input(rendered(t, c.dir))
			if c.change != nil {
				c.change(&in)
			}
			tr, err := Translate(in)
			if err != nil {
				t.Fatal(err)
			}
			certify(&in, tr)
			files, _, err := Render(in)
			if err != nil {
				t.Fatal(err)
			}
			writeGolden(t, c.name, files)
			if c.name == "platforms-existing" {
				return
			}
			base, err := RenderBase(in, tr.Hosts)
			if err != nil {
				t.Fatal(err)
			}
			writeGolden(t, c.name+"-base", base)
			removed, err := RenderRemoved(in, Kept{Volume: tr.Volume != "", Registry: in.PullSecret != ""})
			if err != nil {
				t.Fatal(err)
			}
			writeGolden(t, c.name+"-removed", removed)
		})
	}
}

// The OpenWork shape: two Ingresses, four hosts on one load balancer, a
// certificate each, and rules from the most specific path down.
func TestSeveralHostsOnOneLoadBalancer(t *testing.T) {
	in := input(rendered(t, "../../../test/stacks/platforms"))
	main, tr := render(t, in)
	want := []string{"api.check.example.com", "chat.check.example.com", "models.check.example.com", "web.check.example.com"}
	if strings.Join(tr.Hosts, " ") != strings.Join(want, " ") {
		t.Fatalf("hosts: %v, want %v", tr.Hosts, want)
	}
	if n := strings.Count(main, `resource "aws_lb" `); n != 1 {
		t.Errorf("%d load balancers, want one for every host", n)
	}
	// The first host's certificate is the listener's; the others are added.
	if n := strings.Count(main, `resource "aws_lb_listener_certificate"`); n != 3 {
		t.Errorf("%d listener certificates, want 3", n)
	}
	api := strings.Index(main, `values = ["/v1/stream", "/v1/stream/*"]`)
	whole := strings.Index(main, `resource "aws_lb_listener_rule" "api_check_example_com_"`)
	if api < 0 || whole < 0 || api > whole {
		t.Errorf("the api host's /v1/stream rule must come before its whole-host rule:\n%s", main)
	}
	base, err := RenderBase(in, tr.Hosts)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(base[tfrun.MainFile]), `resource "aws_acm_certificate"`); n != 4 {
		t.Errorf("%d certificates, want one per host", n)
	}
}

func TestAnExistingClusterAndListenerAreNeverChanged(t *testing.T) {
	in := input(rendered(t, "../../../test/stacks/platforms"))
	listener := "arn:aws:elasticloadbalancing:us-east-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2"
	in.Existing = Existing{Cluster: "openwork-prod", Listener: listener, LoadBalancerSecurityGroups: []string{"sg-0webalb00000001"},
		PriorityFrom: 1000, PriorityTo: 1099, Taken: []int{1000, 1001, 1003}}
	main, _ := render(t, in)
	for _, never := range []string{`resource "aws_ecs_cluster"`, `resource "aws_lb" `, `resource "aws_lb_listener" `, `resource "aws_security_group" "lb"`} {
		if strings.Contains(main, never) {
			t.Errorf("the configuration makes %s, and the target names its own", never)
		}
	}
	if !strings.Contains(main, `data "aws_ecs_cluster" "stacks"`) || !strings.Contains(main, `cluster_name = "openwork-prod"`) {
		t.Error("the services must run in the cluster the target names, read as data")
	}
	// Five rules: the lowest five free numbers in a row in 1000-1099.
	for _, p := range []string{"1004", "1005", "1006", "1007", "1008"} {
		if !strings.Contains(main, "priority     = "+p) {
			t.Errorf("no rule at priority %s:\n%s", p, main)
		}
	}
	for _, p := range []string{"1000", "1001", "1002", "1003"} {
		if strings.Contains(main, "priority     = "+p+"\n") {
			t.Errorf("a rule takes priority %s, which another rule holds or which leaves no run of five", p)
		}
	}
	if n := len(regexp.MustCompile(`listener_arn +=  *"`+regexp.QuoteMeta(listener)+`"`).FindAllString(main, -1)); n != 4+5 {
		t.Errorf("%d resources on the customer's listener, want 4 certificates and 5 rules", n)
	}
}

func TestPrioritiesRefuseAFullRange(t *testing.T) {
	in := input(rendered(t, "../../../test/stacks/platforms"))
	in.Existing = Existing{Cluster: "c", Listener: "arn:l", PriorityFrom: 10, PriorityTo: 15, Taken: []int{12}}
	_, err := Translate(in)
	var refusal *Refusal
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "priorities 10-15 have no 5 free in a row") {
		t.Fatalf("want a refusal naming the range, got %v", err)
	}
	in.Existing = Existing{Cluster: "c", Listener: "arn:l"}
	if _, err := Translate(in); err == nil || !strings.Contains(err.Error(), "no range of rule priorities") {
		t.Fatalf("a listener with no range must be refused, got %v", err)
	}
}

func TestTheCircuitBreakerRollsBackOnlyAReversibleMigration(t *testing.T) {
	p := rendered(t, "../../../examples/stacks/notes")
	for _, reversible := range []bool{false, true} {
		in := input(p)
		in.Reversible = reversible
		main, _ := render(t, in)
		want := "rollback = false"
		if reversible {
			want = "rollback = true"
		}
		if !strings.Contains(main, want) {
			t.Errorf("reversible %v: want %q in the circuit breaker", reversible, want)
		}
	}
}

func TestAutoscalingFromTheHPA(t *testing.T) {
	main, tr := render(t, input(rendered(t, "../../../test/stacks/platforms")))
	var api *Service
	for i := range tr.Services {
		if tr.Services[i].Name == "acme-prod-check-api" {
			api = &tr.Services[i]
		}
	}
	if api == nil || api.Scale == nil || api.Scale.Min != 1 || api.Scale.Max != 4 || api.Scale.CPU != 70 {
		t.Fatalf("the API's autoscaling: %+v", api)
	}
	for _, want := range []string{
		`resource "aws_appautoscaling_target" "check-api"`,
		"min_capacity       = 1",
		"max_capacity       = 4",
		`predefined_metric_type = "ECSServiceAverageCPUUtilization"`,
		"target_value       = 70",
		"ignore_changes = [desired_count]",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("want %q", want)
		}
	}
}

func TestTheVolumeIsEFSBackedUpDaily(t *testing.T) {
	in := input(rendered(t, "../../../test/stacks/platforms"))
	main, tr := render(t, in)
	if tr.Volume == "" {
		t.Fatal("the platforms chart has a claim")
	}
	for _, want := range []string{
		`resource "aws_efs_file_system" "data"`, "encrypted        = true",
		`"aws:SecureTransport"`, `transit_encryption = "ENABLED"`,
		`schedule          = "cron(0 5 ? * * *)"`, "delete_after = 7",
		`resource "aws_efs_mount_target" "data"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("want %q", want)
		}
	}
	thirty := 30
	in.BackupDays = &thirty
	main, _ = render(t, in)
	if !strings.Contains(main, "delete_after = 30") {
		t.Error("backupDays sets how long the daily backups are kept")
	}
	// 0 keeps none: no plan copies the volume, and the vault stays with
	// the copies already in it.
	none := 0
	in.BackupDays = &none
	main, _ = render(t, in)
	if strings.Contains(main, "aws_backup_plan") || strings.Contains(main, "aws_backup_selection") || !strings.Contains(main, `resource "aws_backup_vault" "data"`) {
		t.Errorf("backupDays 0 should keep the vault and back nothing up:\n%s", main)
	}
}

func TestSecretsAreReadFromOneSecretWithNoValue(t *testing.T) {
	main, _ := render(t, input(rendered(t, "../../../test/stacks/platforms")))
	if strings.Contains(main, "aws_secretsmanager_secret_version") {
		t.Error("the configuration must hold no secret value")
	}
	if !strings.Contains(main, `valueFrom = "${aws_secretsmanager_secret.stack.arn}:differently-check/SESSION_SECRET::"`) {
		t.Errorf("a key of the stack's Secret is read with valueFrom ARN:KEY:::\n%s", main)
	}
}

func TestMissingPiecesAreRefusedBeforeRendering(t *testing.T) {
	in := input(rendered(t, "../../../test/stacks/platforms"))
	in.Network.TasksSecurityGroup = ""
	_, _, err := Render(in)
	if err == nil || !strings.Contains(err.Error(), "security group is not made yet") || !strings.Contains(err.Error(), "has no issued certificate yet") {
		t.Fatalf("want refusals for the group and the certificates, got %v", err)
	}
	in = input(rendered(t, "../../../test/stacks/platforms"))
	in.Network.PublicSubnets = nil
	if _, err := Translate(in); err == nil || !strings.Contains(err.Error(), "no public subnets") {
		t.Fatalf("a load balancer of the stack's own needs public subnets, got %v", err)
	}
}

func TestRefusals(t *testing.T) {
	manifests := `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: one}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: two}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
---
apiVersion: v1
kind: Secret
metadata: {name: own}
stringData: {TOKEN: x}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: app}
spec:
  selector: {matchLabels: {app: app}}
  template:
    metadata: {labels: {app: app}}
    spec:
      containers:
        - name: app
          image: example.com/app:1
          env: [{name: TOKEN, valueFrom: {secretKeyRef: {name: own, key: TOKEN}}}]
          volumeMounts: [{name: one, mountPath: /one}, {name: two, mountPath: /two}]
      volumes: [{name: one, persistentVolumeClaim: {claimName: one}}, {name: two, persistentVolumeClaim: {claimName: two}}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: big}
spec:
  selector: {matchLabels: {app: big}}
  template:
    metadata: {labels: {app: big}}
    spec:
      containers:
        - name: big
          image: example.com/big:1
          resources: {requests: {cpu: "20", memory: 1Gi}}
`
	p, err := chart.PortableOf([]byte(manifests), "ns")
	if err != nil {
		t.Fatal(err)
	}
	in := input(p)
	in.Existing.Cluster = ""
	in.Network = Network{}
	_, err = Translate(in)
	if err == nil {
		t.Fatal("want a refusal")
	}
	for _, says := range []string{
		"the target names no ECS cluster",
		"no VPC with private subnets in two zones",
		"the chart has a second claim",
		"Secret own: the chart renders it itself",
		"more than Fargate's largest task",
	} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("want a reason saying %q, got:\n%v", says, err)
		}
	}
}

func TestScheduleExpressions(t *testing.T) {
	for in, want := range map[string]string{
		"*/15 * * * *":   "cron(*/15 * * * ? *)",
		"30 4 * * 0":     "cron(30 4 ? * SUN *)",
		"0 9 * * 1-5":    "cron(0 9 ? * MON-FRI *)",
		"0 9 * * 5-7":    "cron(0 9 ? * FRI-SAT,SUN *)",
		"0 9 * * 0-7":    "cron(0 9 ? * SUN-SAT *)",
		"0 9 * * 6,7":    "cron(0 9 ? * SAT,SUN *)",
		"0 9 * * mon":    "cron(0 9 ? * MON *)",
		"0 0 1 */2 *":    "cron(0 0 1 */2 ? *)",
		"0 */2 1-15 * *": "cron(0 */2 1-15 * ? *)",
		"@daily":         "cron(0 0 * * ? *)",
		"@weekly":        "cron(0 0 ? * SUN *)",
	} {
		got, err := scheduleExpression(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for in, says := range map[string]string{
		"0 9 1 * 1":                 "both a day of the month and a day of the week",
		"0 9 * * */2":               "has a step",
		"TZ=UTC 0 9 * * *":          "timeZone",
		"0 9 * *":                   "not five cron fields",
		"0 9 * * 8":                 "not a day of the week",
		"CRON_TZ=Asia/Tokyo @daily": "timeZone",
	} {
		if _, err := scheduleExpression(in); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%q: want an error saying %q, got %v", in, says, err)
		}
	}
}

func TestSchedulesKeepTheirTimeZone(t *testing.T) {
	_, tr := render(t, input(rendered(t, "../../../test/stacks/platforms")))
	zones := map[string]string{}
	for _, s := range tr.Schedules {
		zones[s.Workload] = s.TimeZone
	}
	if zones["CronJob check-prune"] != "Europe/Paris" || zones["CronJob check-audit"] != "UTC" {
		t.Errorf("time zones: %v", zones)
	}
}

func TestFargateSizes(t *testing.T) {
	for _, c := range []struct {
		cpu, mem       int
		wantCPU, wantM int
	}{
		{1, 1, 256, 512},
		{250, 512, 256, 512},
		{300, 512, 512, 1024},
		{256, 3000, 512, 3072},
		{1000, 512, 1024, 2048},
		{2000, 9000, 2048, 9216},
		{4000, 30000, 4096, 30720},
		{4000, 31000, 8192, 32768},
		{9000, 1024, 16384, 32768},
	} {
		s, err := fargateSize(c.cpu, c.mem)
		if err != nil || s.CPU != c.wantCPU || s.Memory != c.wantM {
			t.Errorf("%dm, %dMi: got %+v, %v; want %d/%d", c.cpu, c.mem, s, err, c.wantCPU, c.wantM)
		}
	}
	if _, err := fargateSize(17000, 1024); err == nil {
		t.Error("more than 16 vCPU must be refused")
	}
	if _, err := fargateSize(1000, 130000); err == nil {
		t.Error("more than 120 GiB must be refused")
	}
}

func TestLongerServiceNamesBecomeTheirServiceConnectName(t *testing.T) {
	r := &renderer{in: Input{Portable: &chart.Portable{Namespace: "check"}}, addresses: map[string]chart.PortableObject{"check-api": {}, "check-router": {}}}
	for in, want := range map[string]string{
		"http://check-router.check:8000":                            "http://check-router:8000",
		"http://check-api.check.svc.cluster.local:8080/x":           "http://check-api:8080/x",
		"check-api.check.svc":                                       "check-api",
		"http://check-api:8080":                                     "http://check-api:8080",
		"http://other.check:80":                                     "http://other.check:80",
		"http://xcheck-api.check:80":                                "http://xcheck-api.check:80",
		"a=check-api.check,b=check-router.check.svc.cluster.local.": "a=check-api,b=check-router",
	} {
		if got := r.shortNames(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
