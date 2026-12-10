package needs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/store/lockfile"
)

// The tests run the engine against a fake `tofu`, `terraform` and `aws`: this
// test binary under those names, first on PATH. It answers from files in
// NEEDS_FAKE_DIR and writes every call to its `log`, so no test needs a
// cloud, a network or a real tool.

func TestMain(m *testing.M) {
	if dir := os.Getenv("NEEDS_FAKE_DIR"); dir != "" {
		switch name := filepath.Base(os.Args[0]); name {
		case "tofu", "terraform", "aws", "gcloud", "az":
			os.Exit(fakeTool(dir, name, os.Args[1:]))
		}
	}
	os.Exit(m.Run())
}

func fakeTool(dir, name string, args []string) int {
	read := func(file string) ([]byte, bool) {
		b, err := os.ReadFile(filepath.Join(dir, file))
		return b, err == nil
	}
	cwd, _ := os.Getwd()
	line := fmt.Sprintf("%s %s | dir=%s profile=%s automation=%s", name, strings.Join(args, " "), filepath.Base(cwd), os.Getenv("AWS_PROFILE"), os.Getenv("TF_IN_AUTOMATION"))
	if token := os.Getenv("GOOGLE_OAUTH_ACCESS_TOKEN"); token != "" {
		line += " google-token=" + token
	}
	line += "\n"
	f, _ := os.OpenFile(filepath.Join(dir, "log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	f.WriteString(line)
	f.Close()

	sub := ""
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			sub = a
			break
		}
	}
	if name == "aws" {
		sub = strings.Join(args[:2], "-") // s3api-head-bucket, rds-create-db-snapshot
	}
	if name == "gcloud" || name == "az" {
		sub = strings.Join(args[:3], "-") // storage-buckets-describe, keyvault-secret-show
	}
	if msg, ok := read("fail-" + sub); ok {
		os.Stderr.Write(msg)
		return 1
	}
	if name == "az" {
		switch sub {
		case "storage-blob-exists":
			b, _ := read("blob-exists")
			fmt.Println(string(b))
		case "storage-blob-download":
			b, _ := read("state.json")
			for i, a := range args {
				if a == "--file" {
					os.WriteFile(args[i+1], b, 0o600)
				}
			}
		case "keyvault-secret-show", "redisenterprise-database-list-keys":
			b, _ := read("secret")
			fmt.Println(string(b))
		case "storage-account-show":
			if _, ok := read("bucket"); !ok {
				fmt.Fprintln(os.Stderr, "(ResourceNotFound) The Resource 'Microsoft.Storage/storageAccounts/x' under resource group 'differently' was not found.")
				return 3
			}
		case "storage-account-create":
			os.WriteFile(filepath.Join(dir, "bucket"), nil, 0o644)
			fmt.Println("/subscriptions/s/resourceGroups/differently/providers/Microsoft.Storage/storageAccounts/x")
		case "ad-signed-in-user-show":
			fmt.Println("11111111-2222-3333-4444-555555555555")
		case "account-show---query":
			if b, ok := read("az-user"); ok {
				fmt.Print(string(b))
			} else {
				fmt.Println("user\nsam@example.com")
			}
		case "ad-sp-show":
			fmt.Println("99999999-8888-7777-6666-555555555555")
		}
		return 0
	}
	if name == "gcloud" {
		if sub == "auth-print-access-token---project" {
			if _, ok := read("gcloud-signed-out"); ok {
				fmt.Fprintln(os.Stderr, "ERROR: (gcloud.auth.print-access-token) You do not currently have an active account selected.")
				return 1
			}
			fmt.Println("ya29.fake-access-token")
			return 0
		}
		if strings.HasPrefix(sub, "storage-cat-") {
			b, _ := read("state.json")
			os.Stdout.Write(b)
			return 0
		}
		// out-storage-hmac-list: what `gcloud storage hmac list` prints.
		if b, ok := read("out-" + sub); ok {
			os.Stdout.Write(b)
			return 0
		}
		if sub == "secrets-versions-access" || strings.Contains(sub, "memorystore-instances") {
			b, _ := read("secret")
			fmt.Println(string(b))
		}
		return 0
	}
	if name == "aws" {
		switch sub {
		case "s3api-head-bucket":
			if _, ok := read("bucket"); !ok {
				fmt.Fprintln(os.Stderr, "An error occurred (404) when calling the HeadBucket operation: Not Found")
				return 254
			}
		case "secretsmanager-get-secret-value":
			b, _ := read("secret")
			fmt.Println(string(b))
		case "s3-cp":
			b, _ := read("state.json")
			os.Stdout.Write(b)
		case "s3api-create-bucket":
			os.WriteFile(filepath.Join(dir, "bucket"), nil, 0o644)
		case "iam-list-access-keys":
			b, _ := read("access-keys")
			os.Stdout.Write(b)
		case "iam-create-access-key":
			b, _ := read("new-access-key")
			os.Stdout.Write(b)
		}
		return 0
	}
	switch sub {
	case "version":
		version := "1.13.0"
		if b, ok := read("version-" + name); ok {
			version = strings.TrimSpace(string(b))
		}
		fmt.Printf(`{"terraform_version": %q}`, version)
	case "output":
		if b, ok := read("outputs.json"); ok {
			os.Stdout.Write(b)
		} else {
			fmt.Print("{}")
		}
	case "plan":
		plan, ok := read("plan-bytes")
		if !ok {
			plan = []byte("plan")
		}
		for _, a := range args {
			if strings.HasPrefix(a, "-out=") {
				if err := os.WriteFile(strings.TrimPrefix(a, "-out="), plan, 0o600); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
			}
		}
	case "show":
		b, _ := read("plan.json")
		os.Stdout.Write(b)
	case "apply":
		saved, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		os.WriteFile(filepath.Join(dir, "applied-plan"), saved, 0o600)
		if b, ok := read("outputs-after-apply.json"); ok {
			os.WriteFile(filepath.Join(dir, "outputs.json"), b, 0o644)
		}
	}
	return 0
}

// fake installs the fake tools and returns the folder they answer from.
func fake(t *testing.T, tools ...string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, dir := t.TempDir(), t.TempDir()
	for _, name := range tools {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	// Only the fakes: a real tool on this machine must not answer.
	t.Setenv("PATH", bin)
	t.Setenv("NEEDS_FAKE_DIR", dir)
	// Under -race every process sleeps a second at exit to flush reports,
	// and the fakes run hundreds of times.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return dir
}

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func calls(t *testing.T, dir string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, "log"))
	return string(b)
}

func request() Request {
	return Request{
		Installation: "acme",
		Stack:        "openwork",
		StackVersion: "1.4.0",
		Profile:      ProfileProduction,
		Target:       Target{Name: "prod", Cloud: "aws", Account: "123456789012", Location: "eu-west-1"},
		Network: Network{
			ID:                   "vpc-0abc",
			PrivateSubnets:       []string{"subnet-0aaa", "subnet-0bbb"},
			ClientSecurityGroups: []string{"sg-0cluster", "sg-0nodes"},
		},
		Needs: map[string]Need{"database": {Type: "mysql", Version: "8.4"}},
	}
}

func refusal(t *testing.T, err error, want string) *Refusal {
	t.Helper()
	var r *Refusal
	var locked *LockedError
	switch {
	case errors.As(err, &locked):
		r = &locked.Refusal
	case errors.As(err, &r):
	default:
		t.Fatalf("want a refusal containing %q, got %v", want, err)
	}
	if !strings.Contains(r.Error(), want) {
		t.Fatalf("refusal %q does not contain %q", r.Error(), want)
	}
	return r
}

func TestResolveProfiles(t *testing.T) {
	e := &Engine{}
	for profile, want := range map[string]string{
		ProfileSmall:      "Amazon RDS for MySQL 8.4, db.t4g.medium, 20 GiB, one zone, backups kept 7 days",
		ProfileProduction: "Amazon RDS for MySQL 8.4, db.m7g.large, 50 GiB, standby in a second zone, backups kept 14 days",
	} {
		req := request()
		req.Profile = profile
		res, err := e.Resolve(req)
		if err != nil {
			t.Fatal(err)
		}
		n := res.Needs[0]
		if n.Provider != ProviderManaged || n.Summary != want {
			t.Errorf("%s: %s %q, want managed %q", profile, n.Provider, n.Summary, want)
		}
		if n.Reason == "" || len(n.Fixed) == 0 || len(n.Overrides) != 6 || len(n.Irreversible) == 0 || len(n.Creates) == 0 {
			t.Errorf("%s: the need does not explain itself: %+v", profile, n)
		}
	}

	// Evaluation uses the one the chart bundles and has nothing to plan.
	req := request()
	req.Profile = ProfileEvaluation
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Needs[0].Provider != ProviderContainer || res.Managed() {
		t.Errorf("evaluation resolved to %+v", res.Needs[0])
	}
}

// One day of backups is said as one day, on every cloud whose evaluation
// tier keeps one.
func TestOneDayOfBackupsIsOneDay(t *testing.T) {
	e := &Engine{}
	for _, cloud := range []string{"aws", "gcp", "azure"} {
		req := request()
		req.Profile = ProfileEvaluation
		req.Target.Cloud = cloud
		req.Needs = map[string]Need{"database": {Type: "mysql", Version: "8.4", Provider: ProviderManaged}}
		res, err := e.Resolve(req)
		if err != nil {
			t.Fatalf("%s: %v", cloud, err)
		}
		summary := res.Needs[0].Summary
		if !strings.HasSuffix(summary, "backups kept 1 day") || strings.Contains(summary, "1 days") {
			t.Errorf("%s: %q, want it to end with backups kept 1 day", cloud, summary)
		}
	}
	if days(1) != "1 day" || days(7) != "7 days" || days(0) != "0 days" {
		t.Errorf("days: %q, %q, %q", days(1), days(7), days(0))
	}
}

func TestResolveOverridesAndExisting(t *testing.T) {
	e := &Engine{}
	req := request()
	req.Needs["database"] = Need{Type: "mysql", Overrides: map[string]any{"size": "large", "storageGiB": float64(200), "highAvailability": false}}
	req.Needs["cache"] = Need{Type: "redis", Existing: "secret:redis-url"}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	cache, db := res.Needs[0], res.Needs[1]
	if cache.Provider != ProviderExisting || cache.Existing != "secret:redis-url" {
		t.Errorf("cache: %+v", cache)
	}
	if db.Summary != "Amazon RDS for MySQL 8.4, db.m7g.xlarge, 200 GiB, one zone, backups kept 14 days" {
		t.Errorf("summary %q", db.Summary)
	}
	if got := strings.Join(db.Overridden, ","); got != "highAvailability,size,storageGiB" {
		t.Errorf("overridden %q", got)
	}
}

func TestResolveRefuses(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Request)
		want   string
	}{
		{"no profile", func(r *Request) { r.Profile = "" }, "has no profile"},
		{"unknown profile", func(r *Request) { r.Profile = "huge" }, "is not a profile"},
		{"bad stack name", func(r *Request) { r.Stack = "Open Work" }, "lower-case"},
		{"double hyphen", func(r *Request) { r.Stack = "open--work" }, "single hyphens"},
		{"unknown override", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Overrides: map[string]any{"iops": 3000}}
		}, "not an override of mysql on aws"},
		{"size out of list", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Overrides: map[string]any{"size": "db.r7g.16xlarge"}}
		}, "Use one of: small, medium, large."},
		{"storage too small", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Overrides: map[string]any{"storageGiB": 5}}
		}, "from 20 to 1000"},
		{"window", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Overrides: map[string]any{"maintenanceWindow": "sunday 3am"}}
		}, "sun 03:00"},
		{"existing is a value", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Existing: "mysql://root:hunter2@db/openwork"}
		}, "never a value"},
		{"existing with overrides", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Existing: "env:DATABASE_URL", Overrides: map[string]any{"size": "small"}}
		}, "cannot be set with"},
		{"bundled database in production", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Provider: ProviderContainer}
		}, "has no backups"},
		{"version", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Version: "8.0"}
		}, "supplies 8.4, not 8.0"},
		{"no recipe", func(r *Request) {
			r.Needs["search"] = Need{Type: "opensearch"}
		}, "no recipe yet for opensearch on aws"},
		{"no cloud", func(r *Request) { r.Target.Cloud = "" }, "has no cloud"},
		{"database name", func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Database: "open work; drop"}
		}, "database"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := request()
			c.change(&req)
			_, err := (&Engine{}).Resolve(req)
			refusal(t, err, c.want)
		})
	}
	// A refused value never comes back in the message.
	req := request()
	req.Needs["database"] = Need{Type: "mysql", Existing: "mysql://root:hunter2@db/openwork"}
	if _, err := (&Engine{}).Resolve(req); strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the refusal repeats the value: %v", err)
	}
}

// The rendered files are deterministic, hold no secret and match the
// committed example. Refresh it with DIFFERENTLY_UPDATE_GOLDEN=1.
func TestRenderMySQLOnAWS(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	dir, files, err := e.Render(request())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(e.CacheDir, "rendered", "prod", "stacks", "openwork"); dir != want {
		t.Errorf("dir %s, want %s", dir, want)
	}
	_, again, _ := e.Render(request())
	for name, b := range files {
		if !bytes.Equal(b, again[name]) {
			t.Errorf("%s differs between two renders", name)
		}
		golden := filepath.Join("testdata", "mysql-aws-production", name)
		if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
			os.MkdirAll(filepath.Dir(golden), 0o755)
			os.WriteFile(golden, b, 0o644)
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, want) {
			t.Errorf("%s differs from %s; refresh with DIFFERENTLY_UPDATE_GOLDEN=1\n%s", name, golden, b)
		}
		onDisk, _ := os.ReadFile(filepath.Join(dir, name))
		if !bytes.Equal(onDisk, b) {
			t.Errorf("%s in the cache differs from what Render returned", name)
		}
	}
	// Compare without the alignment `tofu fmt` asks for.
	main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	for _, want := range []string{
		`required_version = ">= 1.11.1"`,
		`backend "s3" {}`,
		`allowed_account_ids = ["123456789012"]`,
		`source = "terraform-aws-modules/rds/aws"`,
		`version = "7.2.2"`,
		`instance_class = "db.m7g.large"`,
		`multi_az = true`,
		`manage_master_user_password = true`,
		`publicly_accessible = false`,
		`storage_encrypted = true`,
		`deletion_protection = true`,
		`skip_final_snapshot = false`,
		`maintenance_window = "sun:03:00-sun:04:00"`,
		`backup_window = "02:00-03:00"`,
		`apply_immediately = true`,
		`master_user_password_rotation_automatically_after_days = 365`,
		`for_each = toset(["sg-0cluster", "sg-0nodes"])`,
		`description = "MySQL for openwork, from the cluster nodes only"`,
		`require_secure_transport`,
		`"differently-stack"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	for _, never := range []string{`(?m)^\s*(master_)?password\s*=`, "password_wo", "random_password", "secret_string"} {
		if regexp.MustCompile(never).MatchString(main) {
			t.Errorf("main.tf sets a password itself: %s", never)
		}
	}
	backend := regexp.MustCompile(` +=`).ReplaceAllString(string(files[backendFile]), " =")
	for _, want := range []string{`bucket = "differently-acme-prod-123456789012-state"`, `key = "stacks/openwork/needs.tfstate"`, `encrypt = true`, `use_lockfile = true`} {
		if !strings.Contains(backend, want) {
			t.Errorf("backend.hcl lacks %s", want)
		}
	}
}

func TestRenderRedisOnAWS(t *testing.T) {
	req := request()
	req.Needs["cache"] = Need{Type: "redis", Version: "7"}
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Needs[0].Summary; got != "Amazon ElastiCache for Valkey 8.2, cache.m7g.large, replica in a second zone, snapshots kept 7 days" {
		t.Errorf("summary %q", got)
	}
	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "mysql-redis-aws-production", mainFile)
	if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
		os.MkdirAll(filepath.Dir(golden), 0o755)
		os.WriteFile(golden, files[mainFile], 0o644)
	}
	if want, _ := os.ReadFile(golden); !bytes.Equal(files[mainFile], want) {
		t.Errorf("main.tf differs from %s; refresh with DIFFERENTLY_UPDATE_GOLDEN=1", golden)
	}
	main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	for _, want := range []string{
		`random = { source = "hashicorp/random", version = "~> 3.7" }`,
		`ephemeral "random_password" "cache"`,
		`passwords_wo = ephemeral.random_password.cache.result`,
		`secret_string_wo = ephemeral.random_password.cache.result`,
		`engine = "valkey"`,
		`transit_encryption_enabled = true`,
		`at_rest_encryption_enabled = true`,
		`num_cache_clusters = 2`,
		`module "database"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	for _, never := range []string{`(?m)^\s*passwords\s*=`, `(?m)^\s*secret_string\s*=`, `(?m)^\s*auth_token\s*=`} {
		if regexp.MustCompile(never).MatchString(main) {
			t.Errorf("main.tf puts a password in state: %s", never)
		}
	}
	c, err := findRecipe("redis", "aws").connection(map[string]any{"host": "master.acme.cache.amazonaws.com", "username": "app", "password_secret_arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:acme-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.URL("s3cret"); got != "rediss://app:s3cret@master.acme.cache.amazonaws.com:6379" {
		t.Errorf("url %q", got)
	}
	if got := awsCacheName("acme--openwork-" + strings.Repeat("x", 40)); len(got) > 40 || strings.Contains(got, "--") {
		t.Errorf("cache name %q", got)
	}
}

func gcpRequest() Request {
	req := request()
	req.Target = Target{Name: "gcp-prod", Cloud: "gcp", Account: "acme-prod-1234", Location: "europe-west1"}
	req.Network = Network{ID: "projects/acme-prod-1234/global/networks/differently", PrivateSubnets: []string{"projects/acme-prod-1234/regions/europe-west1/subnetworks/nodes"}}
	return req
}

func TestRenderMySQLOnGoogleCloud(t *testing.T) {
	req := gcpRequest()
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Needs[0].Summary; got != "Cloud SQL for MySQL 8.4, db-custom-2-7680, 50 GiB, standby in a second zone, backups kept 14 days" {
		t.Errorf("summary %q", got)
	}
	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range files {
		golden := filepath.Join("testdata", "mysql-gcp-production", name)
		if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
			os.MkdirAll(filepath.Dir(golden), 0o755)
			os.WriteFile(golden, b, 0o644)
		}
		if want, _ := os.ReadFile(golden); !bytes.Equal(b, want) {
			t.Errorf("%s differs from %s; refresh with DIFFERENTLY_UPDATE_GOLDEN=1", name, golden)
		}
	}
	main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	for _, want := range []string{
		`backend "gcs" {}`,
		`database_version = "MYSQL_8_4"`,
		`edition = "ENTERPRISE"`,
		`availability_type = "REGIONAL"`,
		`ipv4_enabled = false`,
		`psc_enabled = true`,
		`ssl_mode = "ENCRYPTED_ONLY"`,
		`enable_default_user = false`,
		`password_wo = ephemeral.random_password.database.result`,
		`secret_data_wo = ephemeral.random_password.database.result`,
		`deletion_protection_enabled = true`,
		`retained_backups = 15`,
		`maintenance_window_day = 7`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	for _, never := range []string{`(?m)^\s*(root_|user_)?password\s*=`, `(?m)^\s*secret_data\s*=`} {
		if regexp.MustCompile(never).MatchString(main) {
			t.Errorf("main.tf puts a password in state: %s", never)
		}
	}
	// A data source named by the instance is read during the first plan,
	// before the instance exists, and the plan fails with "not found" (seen
	// on Google Cloud, 2026-12-10); with depends_on it is read late on every
	// change to the instance, which replaces the zone. The name comes from
	// the module's instance instead.
	if strings.Contains(main, `data "google_sql_database_instance"`) {
		t.Error("main.tf reads the instance through a data source")
	}
	if !regexp.MustCompile(`dns_name\s+=\s+nonsensitive\(module\.database\.primary\.dns_name\)`).MatchString(main) {
		t.Error("the private zone does not take the instance's DNS name from the module")
	}
	backend := regexp.MustCompile(` +=`).ReplaceAllString(string(files[backendFile]), " =")
	if !strings.Contains(backend, `bucket = "differently-acme-gcp-prod-acme-prod-1234-state"`) || !strings.Contains(backend, `prefix = "stacks/openwork/needs"`) {
		t.Errorf("backend.hcl:\n%s", backend)
	}
}

// A zonal cluster's location is a zone; the database and its endpoint are regional.
func TestGoogleCloudZonalTarget(t *testing.T) {
	req := gcpRequest()
	req.Target.Location = "us-central1-a"
	_, files, err := (&Engine{CacheDir: t.TempDir()}).Render(req)
	if err != nil {
		t.Fatal(err)
	}
	if main := string(files[mainFile]); strings.Contains(main, `"us-central1-a"`) || !strings.Contains(main, `"us-central1"`) {
		t.Error("a zone was rendered as a region")
	}
	if gcpRegion("europe-west1") != "europe-west1" {
		t.Error("a region changed")
	}
	// Two targets in one project do not share names.
	other := gcpRequest()
	other.Target.Name = "gcp-staging"
	if resourceName(req, "database") == resourceName(other, "database") {
		t.Error("two targets share a resource name")
	}
}

func TestGoogleCloudStateAndSecret(t *testing.T) {
	dir := fake(t, "tofu", "gcloud")
	put(t, dir, "plan.json", `{"resource_changes": []}`)
	put(t, dir, "fail-storage-buckets-describe", "ERROR: (gcloud.storage.buckets.describe) gs://x not found: 404.")
	req := gcpRequest()
	e := &Engine{CacheDir: t.TempDir()}
	plan, err := e.Plan(context.Background(), req, PlanOptions{})
	if err != nil || plan.NewStateBucket == "" {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	if strings.Contains(calls(t, dir), "buckets create") {
		t.Error("a preview created the bucket")
	}
	// The preview must not reach for the real bucket.
	if b, _ := os.ReadFile(filepath.Join(plan.Dir, mainFile)); !strings.Contains(string(b), `backend "local" {}`) {
		t.Errorf("the preview kept the real backend in %s", plan.Dir)
	}
	put(t, dir, "secret", "s3cret")
	got, err := e.Secret(context.Background(), req, "gcp-secretmanager:projects/acme-prod-1234/secrets/acme-gcp-prod-openwork-database-password")
	if err != nil || got != "s3cret" {
		t.Fatalf("secret %q, %v", got, err)
	}
	if !strings.Contains(calls(t, dir), "gcloud secrets versions access latest --secret acme-gcp-prod-openwork-database-password --project acme-prod-1234") {
		t.Errorf("calls:\n%s", calls(t, dir))
	}
	name, err := e.Snapshot(context.Background(), req, "database", "2026-12-02")
	if err != nil || !strings.Contains(calls(t, dir), "gcloud sql backups create --instance acme-gcp-prod-openwork-database --description "+name) {
		t.Errorf("snapshot %q, %v", name, err)
	}
}

// Terraform cannot read the gcloud sign-in: it gets an access token from
// it, as cluster creation does, so a managed need asks for no second
// sign-in (gcloud auth application-default login).
func TestGoogleCloudToolGetsTheGcloudSignIn(t *testing.T) {
	for _, name := range googleCredentials {
		t.Setenv(name, "")
	}
	dir := fake(t, "tofu", "gcloud")
	put(t, dir, "plan.json", `{"resource_changes": []}`)
	req := gcpRequest()
	e := &Engine{CacheDir: t.TempDir()}
	if _, err := e.Plan(context.Background(), req, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	log := calls(t, dir)
	if !strings.Contains(log, "gcloud auth print-access-token --project acme-prod-1234") {
		t.Errorf("no access token was asked for:\n%s", log)
	}
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if strings.HasPrefix(line, "tofu ") && !strings.HasPrefix(line, "tofu version") && !strings.Contains(line, "google-token=ya29.fake-access-token") {
			t.Errorf("the tool ran without the token: %s", line)
		}
	}

	// Signed out: the refusal says to sign in, and the tool does not run.
	os.Remove(filepath.Join(dir, "log"))
	put(t, dir, "gcloud-signed-out", "")
	_, err := e.Plan(context.Background(), req, PlanOptions{})
	var refusal *Refusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Fix, "gcloud auth login") {
		t.Fatalf("signed out: %v", err)
	}
	if strings.Contains(calls(t, dir), "tofu init") || strings.Contains(calls(t, dir), "tofu plan") {
		t.Errorf("the tool ran signed out:\n%s", calls(t, dir))
	}

	// A pipeline's own credentials are kept, and gcloud is not asked.
	os.Remove(filepath.Join(dir, "log"))
	os.Remove(filepath.Join(dir, "gcloud-signed-out"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/run/secrets/google.json")
	if _, err := e.Plan(context.Background(), req, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(calls(t, dir), "print-access-token") {
		t.Errorf("a pipeline's credentials were replaced:\n%s", calls(t, dir))
	}
}

func azureRequest() Request {
	req := request()
	req.Target = Target{Name: "azure-prod", Cloud: "azure", Account: "00000000-0000-0000-0000-000000000000", Location: "westeurope", ResourceGroup: "differently"}
	vnet := "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/differently/providers/Microsoft.Network/virtualNetworks/differently"
	req.Network = Network{ID: vnet, PrivateSubnets: []string{vnet + "/subnets/endpoints"}}
	return req
}

func TestRenderMySQLOnAzure(t *testing.T) {
	req := azureRequest()
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Needs[0].Summary; got != "Azure Database for MySQL 8.4, GP_Standard_D2ads_v5, 50 GiB, standby in a second zone, backups kept 14 days" {
		t.Errorf("summary %q", got)
	}
	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range files {
		golden := filepath.Join("testdata", "mysql-azure-production", name)
		if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
			os.MkdirAll(filepath.Dir(golden), 0o755)
			os.WriteFile(golden, b, 0o644)
		}
		if want, _ := os.ReadFile(golden); !bytes.Equal(b, want) {
			t.Errorf("%s differs from %s; refresh with DIFFERENTLY_UPDATE_GOLDEN=1", name, golden)
		}
	}
	main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	for _, want := range []string{
		`backend "azurerm" {}`,
		`azurerm = { source = "hashicorp/azurerm", version = "~> 4.55" }`,
		`mysql_version = "8.4"`,
		`public_network_access = "Disabled"`,
		`administrator_password_wo = ephemeral.random_password.database.result`,
		`value_wo = ephemeral.random_password.database.result`,
		`high_availability = { mode = "ZoneRedundant" }`,
		`lock = { kind = "CanNotDelete" }`,
		`privatelink.mysql.database.azure.com`,
		`depends_on = [azurerm_key_vault_secret.database]`,
		`depends_on = [time_sleep.database]`,
		`create_duration = "120s"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	for _, never := range []string{`(?m)^\s*administrator_password\s*=`, `(?m)^\s*value\s*=\s*ephemeral`} {
		if regexp.MustCompile(never).MatchString(main) {
			t.Errorf("main.tf puts a password in state: %s", never)
		}
	}
	backend := regexp.MustCompile(` +=`).ReplaceAllString(string(files[backendFile]), " =")
	for _, want := range []string{`use_azuread_auth = true`, `container_name = "tfstate"`, `key = "stacks/openwork/needs.tfstate"`} {
		if !strings.Contains(backend, want) {
			t.Errorf("backend.hcl lacks %s", want)
		}
	}
	if name := StateBucket(req); len(name) != 24 || name != strings.ToLower(name) {
		t.Errorf("storage account name %q", name)
	}

	if strings.Contains(main, "tenant_id =") && strings.Contains(backend, "tenant_id") {
		t.Error("a tenant nobody gave")
	}
	// The target's own zone is used when it is given, and none is created.
	withZone := azureRequest()
	withZone.Target.Tenant = "11111111-1111-1111-1111-111111111111"
	withZone.Network.PrivateDNSZones = map[string]string{azureMySQLZone: "/subscriptions/s/resourceGroups/differently/providers/Microsoft.Network/privateDnsZones/" + azureMySQLZone}
	_, zoned, err := e.Render(withZone)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zoned[mainFile]), `resource "azurerm_private_dns_zone"`) || !strings.Contains(string(zoned[mainFile]), "privateDnsZones/"+azureMySQLZone) {
		t.Error("the target's zone was not used")
	}
	if !strings.Contains(string(zoned[backendFile]), `"11111111-1111-1111-1111-111111111111"`) {
		t.Error("backend.hcl lacks the tenant")
	}
	if a, b := azureServerName(req, "acme-azure-prod-openwork-database"), azureServerName(withZone, "acme-azure-prod-openwork-database"); a != b || len(a) > 63 || !strings.HasPrefix(a, "acme-azure-prod-openwork-database-") {
		t.Errorf("server name %q %q", a, b)
	}

	// A burstable server has no standby.
	req.Profile = ProfileSmall
	req.Needs["database"] = Need{Type: "mysql", Overrides: map[string]any{"highAvailability": true}}
	_, err = e.Resolve(req)
	refusal(t, err, "no standby")
}

func TestAzureStateAndSecret(t *testing.T) {
	dir := fake(t, "tofu", "az")
	put(t, dir, "plan.json", `{"resource_changes": []}`)
	req := azureRequest()
	e := &Engine{CacheDir: t.TempDir()}
	ctx := context.Background()
	plan, err := e.Plan(ctx, req, PlanOptions{})
	if err != nil || plan.NewStateBucket == "" || strings.Contains(calls(t, dir), "account create") {
		t.Fatalf("preview %+v, %v\n%s", plan, err, calls(t, dir))
	}
	if _, err := e.Plan(ctx, req, PlanOptions{CreateState: true}); err != nil {
		t.Fatal(err)
	}
	log := calls(t, dir)
	for _, want := range []string{
		"az storage account create --name " + StateBucket(req) + " --resource-group differently --location westeurope",
		"--allow-blob-public-access false --allow-shared-key-access false",
		"az storage account blob-service-properties update",
		"az role assignment create --assignee-object-id 11111111-2222-3333-4444-555555555555 --assignee-principal-type User --role Storage Blob Data Contributor --scope /subscriptions/s/",
		"az storage container-rm create --storage-account " + StateBucket(req) + " --resource-group differently --name tfstate",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("no call %q in:\n%s", want, log)
		}
	}
	put(t, dir, "secret", "s3cret")
	got, err := e.Secret(ctx, req, "azure-keyvault:dfy-abc/password")
	if err != nil || got != "s3cret" {
		t.Fatalf("secret %q, %v", got, err)
	}
	name, err := e.Snapshot(ctx, req, "database", "2026-12-02")
	if err != nil || !strings.Contains(calls(t, dir), "az mysql flexible-server backup create --resource-group differently --name "+azureServerName(req, "acme-azure-prod-openwork-database")+" --backup-name "+name) {
		t.Errorf("snapshot %q, %v", name, err)
	}
}

// A pipeline signs in as a service principal, and an apply registers the
// resource providers the recipes use before anything is created.
func TestAzureServicePrincipalAndRegistration(t *testing.T) {
	dir := fake(t, "tofu", "az")
	put(t, dir, "az-user", "servicePrincipal\n00000000-aaaa-bbbb-cccc-000000000000\n")
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "module.database.azurerm_mysql_flexible_server.this", "mode": "managed", "type": "azurerm_mysql_flexible_server", "name": "this",
  "change": {"actions": ["create"], "before": null, "after": {"name": "x"}}}
]}`)
	req := azureRequest()
	e := &Engine{CacheDir: t.TempDir()}
	ctx := context.Background()
	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(calls(t, dir), "provider register") {
		t.Error("a plan registered a provider")
	}
	if err := e.Apply(ctx, req, plan); err != nil {
		t.Fatal(err)
	}
	log := calls(t, dir)
	for _, want := range []string{
		"az ad sp show --id 00000000-aaaa-bbbb-cccc-000000000000",
		"--assignee-object-id 99999999-8888-7777-6666-555555555555 --assignee-principal-type ServicePrincipal",
		"az provider register --namespace Microsoft.DBforMySQL --wait",
		"az provider register --namespace Microsoft.KeyVault --wait",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("no call %q in:\n%s", want, log)
		}
	}
	if strings.Index(log, "provider register") > strings.Index(log, "tofu apply") {
		t.Error("providers were registered after the apply")
	}
}

func TestRenderNeedsTheNetwork(t *testing.T) {
	req := request()
	req.Network = Network{}
	_, _, err := (&Engine{CacheDir: t.TempDir()}).Render(req)
	refusal(t, err, "differently cloud apply")
}

func TestRenderNothingWithoutAManagedNeed(t *testing.T) {
	req := request()
	req.Profile = ProfileEvaluation
	e := &Engine{CacheDir: t.TempDir()}
	_, files, err := e.Render(req)
	if err != nil || files != nil {
		t.Fatalf("files %v, err %v", files, err)
	}
	// And planning it needs no tool at all.
	fake(t)
	plan, err := e.Plan(context.Background(), req, PlanOptions{})
	if err != nil || !plan.Empty() || !strings.Contains(plan.Unchecked, "`aws` CLI is not installed") {
		t.Fatalf("plan %+v, err %v", plan, err)
	}
	// On a target with no cloud there is nothing to look for.
	req.Target = Target{Name: "laptop"}
	plan, err = e.Plan(context.Background(), req, PlanOptions{})
	if err != nil || !plan.Empty() || plan.Unchecked != "" {
		t.Fatalf("plan %+v, err %v", plan, err)
	}
}

// A stack whose managed needs all left the file still has its database in
// the state. The plan is made from that state and says what it would delete.
func TestPlanFindsWhatANeedLeftBehind(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	req := request()
	req.Needs["database"] = Need{Type: "mysql", Existing: "env:DATABASE_URL"}
	e := &Engine{CacheDir: t.TempDir()}
	ctx := context.Background()

	// No bucket, or a bucket with no state for this stack: nothing to plan, no tool run.
	plan, err := e.Plan(ctx, req, PlanOptions{})
	if err != nil || !plan.Empty() || strings.Contains(calls(t, dir), "tofu") {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	put(t, dir, "bucket", "")
	put(t, dir, "fail-s3api-head-object", "An error occurred (404) when calling the HeadObject operation: Not Found")
	plan, err = e.Plan(ctx, req, PlanOptions{})
	if err != nil || !plan.Empty() || strings.Contains(calls(t, dir), "tofu") {
		t.Fatalf("plan %+v, %v", plan, err)
	}

	// A state is there: the empty configuration is planned against it.
	os.Remove(filepath.Join(dir, "fail-s3api-head-object"))
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "module.database.module.db_instance.aws_db_instance.this[0]", "mode": "managed", "type": "aws_db_instance", "name": "this",
  "change": {"actions": ["delete"], "before": {"identifier": "acme-prod-openwork-database"}, "after": null}}
]}`)
	plan, err = e.Plan(ctx, req, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Action != ActionDestroy || plan.Changes[0].Type != "aws_db_instance" {
		t.Fatalf("changes %+v", plan.Changes)
	}
	main, _ := os.ReadFile(filepath.Join(plan.Dir, mainFile))
	if !strings.Contains(string(main), `provider "aws"`) || strings.Contains(string(main), "module ") {
		t.Errorf("the configuration for a stack with no managed need:\n%s", main)
	}
	if !strings.Contains(calls(t, dir), "aws s3api head-object --bucket differently-acme-prod-123456789012-state --key stacks/openwork/needs.tfstate") {
		t.Errorf("calls:\n%s", calls(t, dir))
	}
}

// The real tool accepts what is rendered. It downloads the module and the
// provider, so it runs only when asked: DIFFERENTLY_VALIDATE_NEEDS=1.
func TestRenderedFilesValidate(t *testing.T) {
	if os.Getenv("DIFFERENTLY_VALIDATE_NEEDS") == "" {
		t.Skip("set DIFFERENTLY_VALIDATE_NEEDS=1 to run the installed tool on the rendered files")
	}
	ran := 0
	for _, name := range []string{"tofu", "terraform"} {
		tool, err := CheckTool(context.Background(), nil, name)
		if err != nil {
			t.Logf("skipping %s: %v", name, err)
			continue
		}
		ran++
		t.Logf("validating with %s", tool)
		validateWith(t, tool)
	}
	if ran == 0 {
		t.Fatal("neither tofu nor terraform is installed")
	}
}

func validateWith(t *testing.T, tool ToolInfo) {
	// A stack whose managed needs left the file: an empty configuration.
	left := request()
	left.Needs["database"] = Need{Type: "mysql", Existing: "env:DATABASE_URL"}
	cases := map[string]Request{"gcp": gcpRequest(), "azure": azureRequest(), "aws nothing managed": left}
	for name, add := range moreValidateCases() {
		cases[name] = add
	}
	for _, profile := range []string{ProfileSmall, ProfileProduction} {
		req := request()
		req.Profile = profile
		req.Needs["cache"] = Need{Type: "redis"}
		req.Needs["files"] = Need{Type: ObjectStorage}
		cases["aws "+profile] = req
	}
	// On a cluster, the bucket is granted to the stack identity too, which
	// the application's service account takes.
	awsApp := request()
	awsApp.Needs["files"] = Need{Type: ObjectStorage}
	awsApp.Application = &Workload{Namespace: "openwork", ServiceAccount: "openwork", Cluster: "differently"}
	cases["aws objectstorage application"] = awsApp
	app := &Workload{Namespace: "openwork", ServiceAccount: "openwork", Pool: "acme-prod-1234.svc.id.goog"}
	for _, profile := range []string{ProfileEvaluation, ProfileSmall, ProfileProduction} {
		req := gcpRequest()
		req.Profile = profile
		req.Needs = map[string]Need{"files": {Type: ObjectStorage, Provider: ProviderManaged}}
		req.Application = app
		cases["gcp objectstorage "+profile] = req
	}
	// Without a cluster the stack identity is federated to nothing.
	alone := gcpRequest()
	alone.Needs = map[string]Need{"files": {Type: ObjectStorage}}
	cases["gcp objectstorage without a service account"] = alone
	// Buckets beside a database: one configuration, both providers, two
	// buckets granted to the one stack identity.
	both := gcpRequest()
	both.Needs["files"] = Need{Type: ObjectStorage}
	both.Needs["exports"] = Need{Type: ObjectStorage}
	both.Application = app
	cases["gcp mysql and objectstorage"] = both
	// On a container service the stack identity is made alone, with the
	// platform's trust and no federation, and a bucket grants to it.
	for name, base := range map[string]Request{"ecs": request(), "cloud-run": gcpRequest(), "container-apps": azureRequest()} {
		p := platform.Name(name)
		req := base
		req.Platform, req.Needs = p, map[string]Need{}
		cases[name+" identity alone"] = req
		bucket := base
		bucket.Platform, bucket.Needs = p, map[string]Need{"files": {Type: ObjectStorage}}
		cases[name+" objectstorage"] = bucket
	}
	// On an Azure cluster the S3 gateway takes the stack identity: one
	// bucket in each profile, two beside a database sharing the zone they
	// make, and one in the zone the target made.
	for _, profile := range []string{ProfileEvaluation, ProfileSmall, ProfileProduction} {
		req := azureBucketRequest()
		req.Profile = profile
		req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged}
		cases["azure objectstorage "+profile] = req
	}
	azureBoth := azureBucketRequest()
	azureBoth.Needs["exports"] = Need{Type: ObjectStorage}
	azureBoth.Needs["database"] = Need{Type: "mysql"}
	cases["azure mysql and objectstorage"] = azureBoth
	zoned := azureBucketRequest()
	zoned.Network.PrivateDNSZones = map[string]string{azureBlobZone: "/subscriptions/3f2a/resourceGroups/acme-prod/providers/Microsoft.Network/privateDnsZones/" + azureBlobZone}
	cases["azure objectstorage in the target's zone"] = zoned
	// DIFFERENTLY_VALIDATE_ONLY=redis runs the cases whose name contains it.
	only := os.Getenv("DIFFERENTLY_VALIDATE_ONLY")
	for profile, req := range cases {
		if !strings.Contains(profile, only) {
			continue
		}
		e := &Engine{CacheDir: t.TempDir()}
		res, err := e.Resolve(req)
		if err != nil {
			t.Fatal(err)
		}
		dir, _, err := e.render(req, res)
		if err != nil {
			t.Fatal(err)
		}
		validateDir(t, tool, profile, dir)
	}
	// The updater's identity on each cloud, with every need that has a
	// grant, and the configuration that removes it.
	aws := withUpdater(request())
	aws.Needs["cache"] = Need{Type: "redis"}
	aws.Needs["files"] = Need{Type: ObjectStorage}
	gcp := withUpdater(gcpRequest())
	gcp.Needs["files"] = Need{Type: ObjectStorage}
	gcp.Application = app
	azure := withUpdater(azureRequest())
	azure.Needs["cache"] = Need{Type: "redis"}
	removed := request()
	for name, req := range map[string]Request{"aws updater": aws, "gcp updater": gcp, "azure updater": azure, "aws updater removed": removed} {
		if !strings.Contains(name, only) {
			continue
		}
		dir, _, err := (&Engine{CacheDir: t.TempDir()}).RenderUpdater(req)
		if err != nil {
			t.Fatal(err)
		}
		validateDir(t, tool, name, dir)
	}
}

func validateDir(t *testing.T, tool ToolInfo, name, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"fmt", "-check", "-diff"},
		{"init", "-backend=false", "-input=false", "-no-color"},
		{"validate", "-no-color"},
	} {
		cmd := exec.Command(tool.Name, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %s %s: %v\n%s", name, tool.Name, strings.Join(args, " "), err, out)
		}
	}
}

const planCreate = `{"resource_changes": [
 {"address": "module.database.module.db_instance.aws_db_instance.this[0]", "mode": "managed", "type": "aws_db_instance", "name": "this",
  "change": {"actions": ["create"], "before": null, "after": {"identifier": "acme-prod-openwork-database"}}},
 {"address": "aws_security_group.database", "mode": "managed", "type": "aws_security_group", "name": "database",
  "change": {"actions": ["create"], "before": null, "after": {"name": "acme-prod-openwork-database"}}},
 {"address": "data.aws_partition.current", "mode": "data", "type": "aws_partition", "name": "current",
  "change": {"actions": ["read"], "before": null, "after": {}}}
]}`

const outputsAfterApply = `{
 "differently_tool": {"value": "tofu"},
 "database": {"value": {"host": "acme-prod-openwork-database.abc.eu-west-1.rds.amazonaws.com", "database": "openwork", "username": "differently",
   "password_secret_arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1234", "region": "eu-west-1"}}
}`

// A diff changes nothing: with no state bucket it previews against no state,
// and that preview cannot be applied.
func TestPlanPreviewsWithoutCreatingTheBucket(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	put(t, dir, "plan.json", planCreate)
	e := &Engine{CacheDir: t.TempDir()}
	plan, err := e.Plan(context.Background(), request(), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.NewStateBucket != "differently-acme-prod-123456789012-state" || len(plan.Changes) != 2 {
		t.Fatalf("plan %+v", plan)
	}
	log := calls(t, dir)
	if strings.Contains(log, "create-bucket") || strings.Contains(log, "backend-config") {
		t.Errorf("a preview touched the bucket:\n%s", log)
	}
	refusal(t, e.Apply(context.Background(), request(), plan), "cannot be applied")
}

func TestPlanApplyOutputs(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	put(t, dir, "plan.json", planCreate)
	put(t, dir, "outputs-after-apply.json", outputsAfterApply)
	var progress bytes.Buffer
	e := &Engine{CacheDir: t.TempDir(), Progress: &progress}
	req := request()
	req.Target.CLIProfile = "acme-prod"
	ctx := context.Background()

	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Tool.String() != "OpenTofu 1.13.0" || plan.NewStateBucket != "" {
		t.Errorf("plan %+v", plan)
	}
	first := plan.Changes[0]
	if !first.Primary || first.Role != "database" || first.Action != ActionCreate || first.Text() != "+ aws_db_instance acme-prod-openwork-database" {
		t.Errorf("first change %+v %q", first, first.Text())
	}
	if len(plan.Irreversible) == 0 || !strings.Contains(strings.Join(plan.Irreversible, " "), "never lowered") {
		t.Errorf("irreversible %q", plan.Irreversible)
	}
	if err := e.Apply(ctx, req, plan); err != nil {
		t.Fatal(err)
	}
	out, err := e.Outputs(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	c := out["database"]
	if c.Host != "acme-prod-openwork-database.abc.eu-west-1.rds.amazonaws.com" || c.Port != 3306 || c.Username != "differently" || c.Database != "openwork" || c.TLS != "verify-full" {
		t.Errorf("connection %+v", c)
	}
	if c.Password != "aws-secretsmanager:arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1234#password" {
		t.Errorf("the password must be a reference, got %q", c.Password)
	}

	// The password is read through the reference and goes nowhere else.
	put(t, dir, "secret", `{"username":"differently","password":"p@ss/w:rd"}`)
	password, err := e.Secret(ctx, req, c.Password)
	if err != nil || password != "p@ss/w:rd" {
		t.Fatalf("secret %q, %v", password, err)
	}
	if got := c.URL(password); got != "mysql://differently:p%40ss%2Fw%3Ard@acme-prod-openwork-database.abc.eu-west-1.rds.amazonaws.com:3306/openwork" {
		t.Errorf("url %q", got)
	}
	if strings.Contains(progress.String(), "p@ss") {
		t.Error("the password reached Progress")
	}

	log := calls(t, dir)
	tempPlans := regexp.MustCompile(regexp.QuoteMeta(filepath.Join(os.TempDir(), "differently-plan-")) + `[0-9]+` + regexp.QuoteMeta(string(filepath.Separator)+"reviewed.tfplan"))
	log = tempPlans.ReplaceAllString(log, "reviewed.tfplan")
	for _, want := range []string{
		"aws secretsmanager get-secret-value --secret-id arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1234 --query SecretString --output text --region eu-west-1 --profile acme-prod",
		"aws s3api head-bucket --bucket differently-acme-prod-123456789012-state --expected-bucket-owner 123456789012 --region eu-west-1 --profile acme-prod",
		"aws s3api create-bucket --bucket differently-acme-prod-123456789012-state --create-bucket-configuration LocationConstraint=eu-west-1",
		"aws s3api put-public-access-block",
		"aws s3api put-bucket-versioning",
		"tofu init -no-color -input=false -reconfigure -backend-config=backend.hcl | dir=openwork profile=acme-prod automation=1",
		"tofu plan -no-color -input=false -lock-timeout=20s -out=reviewed.tfplan -var differently_tool=tofu",
		"tofu show -json reviewed.tfplan",
		"tofu apply -no-color -input=false -lock-timeout=20s reviewed.tfplan",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("no call %q in:\n%s", want, log)
		}
	}
	if strings.Contains(log, "-auto-approve") {
		t.Error("apply must run the saved plan, never -auto-approve")
	}
}

func TestApplyKeepsItsSavedPlanWhenAnotherDiffRuns(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	put(t, dir, "bucket", "")
	put(t, dir, "plan.json", planCreate)
	e := Engine{CacheDir: t.TempDir()}
	req := request()
	req.Profile = ProfileSmall
	put(t, dir, "plan-bytes", "small")
	shown, err := e.Plan(t.Context(), req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	other := req
	other.Profile = ProfileProduction
	put(t, dir, "plan-bytes", "production")
	if _, err := e.Plan(t.Context(), other, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(t.Context(), req, shown); err != nil {
		t.Fatal(err)
	}
	applied, err := os.ReadFile(filepath.Join(dir, "applied-plan"))
	if err != nil || string(applied) != "small" {
		t.Fatalf("first apply ran plan %q, want small: %v", applied, err)
	}
}

type runnerWithPlanHook struct {
	execRunner
	beforePlan func(Command)
}

func (r runnerWithPlanHook) Run(ctx context.Context, c Command) ([]byte, []byte, error) {
	if len(c.Args) > 0 && c.Args[0] == "plan" {
		r.beforePlan(c)
	}
	return r.execRunner.Run(ctx, c)
}

func TestRenderCannotChangeTheConfigurationBeingPlanned(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	put(t, dir, "bucket", "")
	put(t, dir, "plan.json", planCreate)
	e := Engine{CacheDir: t.TempDir()}
	req := request()
	req.Profile = ProfileSmall
	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	other := req
	other.Profile = ProfileProduction
	checked := false
	e.Run = runnerWithPlanHook{beforePlan: func(cmd Command) {
		checked = true
		if _, _, err := e.Render(other); !errors.Is(err, lockfile.ErrLocked) {
			t.Errorf("concurrent production render: %v", err)
		}
		input, err := os.ReadFile(filepath.Join(cmd.Dir, mainFile))
		if err != nil || !bytes.Equal(input, files[mainFile]) {
			t.Errorf("small configuration changed before the tool read it: %v", err)
		}
	}}
	if _, err := e.Plan(t.Context(), req, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if !checked {
		t.Fatal("the planning tool did not run")
	}
	if _, _, err := e.Render(other); err != nil {
		t.Fatalf("render after the plan finished: %v", err)
	}
}

func TestRefusesTheOtherTool(t *testing.T) {
	dir := fake(t, "terraform", "aws")
	// No bucket, no state, and nothing is created to find out.
	wrote, err := (&Engine{CacheDir: t.TempDir()}).StateTool(context.Background(), request())
	if err != nil || wrote != "" || strings.Contains(calls(t, dir), "create-bucket") {
		t.Fatalf("state tool %q, %v", wrote, err)
	}
	put(t, dir, "bucket", "")
	put(t, dir, "outputs.json", outputsAfterApply) // written by tofu
	wrote, err = (&Engine{CacheDir: t.TempDir()}).StateTool(context.Background(), request())
	if err != nil || wrote != "tofu" {
		t.Fatalf("state tool %q, %v", wrote, err)
	}
	_, err = (&Engine{CacheDir: t.TempDir()}).Plan(context.Background(), request(), PlanOptions{})
	r := refusal(t, err, "was written by `tofu`")
	if !strings.Contains(r.Fix, "DIFFERENTLY_TERRAFORM=tofu") {
		t.Errorf("fix %q", r.Fix)
	}
	if strings.Contains(calls(t, dir), "terraform plan") {
		t.Error("it planned anyway")
	}
}

func TestToolFloorAndChoice(t *testing.T) {
	ctx := context.Background()
	t.Run("none installed", func(t *testing.T) {
		fake(t, "aws")
		_, err := CheckTool(ctx, nil, "")
		refusal(t, err, "Neither `tofu` nor `terraform` is installed")
	})
	t.Run("too old", func(t *testing.T) {
		dir := fake(t, "terraform")
		put(t, dir, "version-terraform", "1.9.8")
		_, err := CheckTool(ctx, nil, "")
		refusal(t, err, "Terraform 1.9.8 is installed")
	})
	t.Run("tofu first, terraform when chosen", func(t *testing.T) {
		dir := fake(t, "tofu", "terraform")
		put(t, dir, "version-terraform", "1.14.2")
		got, err := CheckTool(ctx, nil, "")
		if err != nil || got.Name != "tofu" {
			t.Fatalf("%+v %v", got, err)
		}
		got, err = CheckTool(ctx, nil, "terraform")
		if err != nil || got.String() != "Terraform 1.14.2" {
			t.Fatalf("%+v %v", got, err)
		}
		_, err = CheckTool(ctx, nil, "pulumi")
		refusal(t, err, "not a Terraform tool")
	})
	for a, b := range map[string]string{"1.11.0": "1.11.1", "1.9.8": "1.11.1", "1.11.1-rc1": "1.12.0"} {
		if !versionLess(a, b) || versionLess(b, a) {
			t.Errorf("versionLess(%s, %s)", a, b)
		}
	}
}

func TestLockedStateIsExplained(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	put(t, dir, "bucket", "")
	put(t, dir, "fail-plan", `Error: Error acquiring the state lock

Error message: operation error S3: PutObject, StatusCode: 412
Lock Info:
  ID:        3f1c2b7e-9a41-4f0e-b1a3-2d5c6e7f8a90
  Path:      differently-acme-prod-123456789012-state/stacks/openwork/needs.tfstate
  Operation: OperationTypeApply
  Who:       sam@laptop
  Version:   1.13.0
  Created:   2026-12-02 09:14:03.512 +0000 UTC
`)
	_, err := (&Engine{CacheDir: t.TempDir()}).Plan(context.Background(), request(), PlanOptions{})
	var locked *LockedError
	if !errors.As(err, &locked) {
		t.Fatalf("want a locked state, got %v", err)
	}
	if locked.Who != "sam@laptop" || locked.ID != "3f1c2b7e-9a41-4f0e-b1a3-2d5c6e7f8a90" || locked.Operation != "OperationTypeApply" {
		t.Errorf("%+v", locked)
	}
	if !strings.Contains(locked.Error(), "locked by sam@laptop") || !strings.Contains(locked.Fix, "force-unlock 3f1c2b7e") {
		t.Errorf("%s", locked.Error())
	}
}

func TestSignInProblems(t *testing.T) {
	t.Run("expired", func(t *testing.T) {
		dir := fake(t, "tofu", "aws")
		put(t, dir, "fail-s3api-head-bucket", "An error occurred (ExpiredToken) when calling the HeadBucket operation: The provided token has expired.")
		req := request()
		req.Target.CLIProfile = "acme-prod"
		_, err := (&Engine{CacheDir: t.TempDir()}).Plan(context.Background(), req, PlanOptions{})
		refusal(t, err, "aws sso login --profile acme-prod")
	})
	t.Run("another account's bucket", func(t *testing.T) {
		dir := fake(t, "tofu", "aws")
		put(t, dir, "fail-s3api-head-bucket", "An error occurred (403) when calling the HeadBucket operation: Forbidden")
		_, err := (&Engine{CacheDir: t.TempDir()}).Plan(context.Background(), request(), PlanOptions{CreateState: true})
		refusal(t, err, "may not use it")
		if strings.Contains(calls(t, dir), "create-bucket") {
			t.Error("it tried to create a bucket that exists")
		}
	})
	t.Run("wrong account", func(t *testing.T) {
		dir := fake(t, "tofu", "aws")
		put(t, dir, "bucket", "")
		put(t, dir, "fail-plan", "Error: AWS account ID not allowed: 999999999999")
		_, err := (&Engine{CacheDir: t.TempDir()}).Plan(context.Background(), request(), PlanOptions{})
		refusal(t, err, "another account")
	})
}

func TestPlanReadsReplaceAndRestart(t *testing.T) {
	res, err := (&Engine{}).Resolve(request())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := parsePlan([]byte(`{"resource_changes": [
 {"address": "module.database.module.db_instance.aws_db_instance.this[0]", "mode": "managed", "type": "aws_db_instance", "name": "this",
  "change": {"actions": ["update"], "before": {"identifier": "acme-prod-openwork-database", "instance_class": "db.t4g.medium", "allocated_storage": 20},
             "after": {"identifier": "acme-prod-openwork-database", "instance_class": "db.m7g.large", "allocated_storage": 50}}},
 {"address": "aws_security_group.database", "mode": "managed", "type": "aws_security_group", "name": "database",
  "change": {"actions": ["no-op"], "before": {}, "after": {}}}
]}`), request(), res)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Effect != EffectRestart {
		t.Fatalf("%+v", plan.Changes)
	}
	if got := plan.Changes[0].Text(); got != "~ aws_db_instance acme-prod-openwork-database   restarts (allocated_storage, instance_class)" {
		t.Errorf("%q", got)
	}

	plan, err = parsePlan([]byte(`{"resource_changes": [
 {"address": "module.database.module.db_instance.aws_db_instance.this[0]", "mode": "managed", "type": "aws_db_instance", "name": "this",
  "change": {"actions": ["delete", "create"], "before": {"identifier": "acme-prod-openwork-database"}, "after": {"identifier": "acme-prod-openwork-database"}}}
]}`), request(), res)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Changes[0].Action != ActionReplace || len(plan.Irreversible) != 1 || !strings.Contains(plan.Irreversible[0], "new, empty one") {
		t.Fatalf("%+v %q", plan.Changes, plan.Irreversible)
	}
}

func TestSnapshot(t *testing.T) {
	dir := fake(t, "aws")
	e := &Engine{}
	name, err := e.Snapshot(context.Background(), request(), "database", "2026-12-02T09:14Z")
	if err != nil {
		t.Fatal(err)
	}
	if name != "acme-prod-openwork-database-1-4-0-2026-12-02t09-14z" {
		t.Errorf("name %q", name)
	}
	log := calls(t, dir)
	if !strings.Contains(log, "aws rds wait db-instance-available --db-instance-identifier acme-prod-openwork-database") {
		t.Errorf("no wait before the snapshot:\n%s", log)
	}
	if !strings.Contains(log, "aws rds create-db-snapshot --db-instance-identifier acme-prod-openwork-database --db-snapshot-identifier "+name) ||
		!strings.Contains(log, "aws rds wait db-snapshot-available --db-snapshot-identifier "+name) {
		t.Errorf("calls:\n%s", log)
	}
	req := request()
	req.Needs["database"] = Need{Type: "mysql", Existing: "env:DATABASE_URL"}
	_, err = e.Snapshot(context.Background(), req, "database", "now")
	refusal(t, err, "one you run")
	if !strings.Contains(RestoreHelp("mysql", "aws"), "restore-db-instance-from-db-snapshot") {
		t.Error("no restore procedure")
	}
}

func TestAWSWindow(t *testing.T) {
	for in, want := range map[string]string{"sun 03:00": "02:00-03:00", "mon 00:00": "23:00-00:00"} {
		if got := awsBackupWindow(in); got != want {
			t.Errorf("awsBackupWindow(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"sun 03:00": "sun:03:00-sun:04:00", "sun 23:00": "sun:23:00-mon:00:00", "wed 09:00": "wed:09:00-wed:10:00"} {
		if got := awsWindow(in); got != want {
			t.Errorf("awsWindow(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShorten(t *testing.T) {
	long := strings.Repeat("a", 80)
	if got := shorten(long, 63); len(got) != 63 || got == shorten(long+"b", 63) {
		t.Errorf("shorten: %q", got)
	}
	if shorten("short", 63) != "short" {
		t.Error("a short name changed")
	}
}

// A need that left the request (removed, renamed, or now one the person
// runs) still has its database in the state, and the plan deletes it. The
// plan marks it as the need itself, so a caller that never deletes a
// database refuses this one too.
func TestPlanMarksTheDatabaseOfANeedThatLeftTheFile(t *testing.T) {
	res, err := (&Engine{}).Resolve(request())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := parsePlan([]byte(`{"resource_changes": [
 {"address": "module.olddb.module.db_instance.aws_db_instance.this[0]", "mode": "managed", "type": "aws_db_instance", "name": "this",
  "change": {"actions": ["delete"], "before": {"identifier": "acme-openwork-olddb"}, "after": null}},
 {"address": "aws_security_group.olddb", "mode": "managed", "type": "aws_security_group", "name": "olddb",
  "change": {"actions": ["delete"], "before": {"name": "acme-openwork-olddb"}, "after": null}}
]}`), request(), res)
	if err != nil {
		t.Fatal(err)
	}
	var database, group Change
	for _, c := range plan.Changes {
		if c.Type == "aws_db_instance" {
			database = c
		} else {
			group = c
		}
	}
	if !database.Primary || !database.Removed || database.Role != "olddb" || database.Action != ActionDestroy {
		t.Errorf("the database of the need that left: %+v", database)
	}
	if got := database.Text(); got != "- aws_db_instance acme-openwork-olddb   no longer a need in the file" {
		t.Errorf("the line of the database that left: %q", got)
	}
	if group.Primary || group.Removed {
		t.Errorf("what surrounded it is marked as the database: %+v", group)
	}
	if len(plan.Irreversible) != 1 || !strings.Contains(plan.Irreversible[0], "no longer a managed need in the file") {
		t.Errorf("irreversible: %q", plan.Irreversible)
	}
}

// A Cloud SQL instance keeps most of what it is in one settings block, so a
// change is read setting by setting: lifting the protection against
// deletion restarts nothing, a new tier restarts the instance, and a setting
// no recipe names counts as a restart.
func TestPlanReadsCloudSQLSettingBySetting(t *testing.T) {
	instance := func(tier string, protect bool, extra string) string {
		return fmt.Sprintf(`{"name": "acme-gcp-prod-openwork-database", "database_version": "POSTGRES_17", "deletion_protection": %t,
 "settings": [{"tier": %q, "deletion_protection_enabled": %t, "disk_size": 50, "version": 4%s,
  "backup_configuration": [{"enabled": true, "point_in_time_recovery_enabled": true, "start_time": "02:00"}]}]}`, protect, tier, protect, extra)
	}
	for _, tc := range []struct {
		name, before, after, want string
		lifts                     bool
	}{
		{"protection lifted", instance("db-custom-2-7680", true, ""), instance("db-custom-2-7680", false, ""),
			"online (deletion_protection, settings.deletion_protection_enabled)", true},
		{"a new tier", instance("db-custom-2-7680", true, ""), instance("db-custom-4-15360", true, ""),
			"restarts (settings.tier)", false},
		{"both", instance("db-custom-2-7680", true, ""), instance("db-custom-4-15360", false, ""),
			"restarts (deletion_protection, settings.deletion_protection_enabled, settings.tier)", true},
		{"a setting no recipe names", instance("db-custom-2-7680", true, ""), instance("db-custom-2-7680", true, `, "insights_config": [{"query_insights_enabled": true}]`),
			"restarts (settings)", false},
		{"backups moved an hour", instance("db-custom-2-7680", true, ""), strings.Replace(instance("db-custom-2-7680", true, ""), "02:00", "03:00", 1),
			"online (settings.backup_configuration.start_time)", false},
		{"point-in-time recovery off", instance("db-custom-2-7680", true, ""), strings.Replace(instance("db-custom-2-7680", true, ""), `"point_in_time_recovery_enabled": true`, `"point_in_time_recovery_enabled": false`, 1),
			"restarts (settings.backup_configuration.point_in_time_recovery_enabled)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := postgres(gcpRequest())
			res, err := (&Engine{}).Resolve(req)
			if err != nil {
				t.Fatal(err)
			}
			for i := range res.Needs {
				res.Needs[i].Values["deletionProtection"] = !tc.lifts
			}
			plan, err := parsePlan([]byte(`{"resource_changes": [
 {"address": "module.database.google_sql_database_instance.default", "mode": "managed", "type": "google_sql_database_instance", "name": "default",
  "change": {"actions": ["update"], "before": `+tc.before+`, "after": `+tc.after+`}}]}`), req, res)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Changes) != 1 {
				t.Fatalf("%+v", plan.Changes)
			}
			if got := plan.Changes[0].Text(); got != "~ google_sql_database_instance acme-gcp-prod-openwork-database   "+tc.want {
				t.Errorf("%q", got)
			}
			if lifted := len(plan.Irreversible) == 1 && strings.Contains(plan.Irreversible[0], "lifts the protection"); lifted != tc.lifts {
				t.Errorf("lifted protection %v, want %v: %q", lifted, tc.lifts, plan.Irreversible)
			}
		})
	}
}

// What the providers' pages say about high availability: PostgreSQL on Azure
// turns it on or off online, MySQL on Azure cannot turn it on after the
// server is made.
func TestPlanReadsHighAvailabilityOnAzure(t *testing.T) {
	for _, tc := range []struct {
		need, resource, want string
	}{
		{"postgres", "azurerm_postgresql_flexible_server", "online (high_availability)"},
		{"mysql", "azurerm_mysql_flexible_server", "restarts (high_availability)"},
	} {
		req := azureRequest()
		req.Needs = map[string]Need{"database": {Type: tc.need, Version: map[string]string{"postgres": "17", "mysql": "8.4"}[tc.need]}}
		res, err := (&Engine{}).Resolve(req)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := parsePlan([]byte(fmt.Sprintf(`{"resource_changes": [
 {"address": "module.database.%[1]s.this", "mode": "managed", "type": %[1]q, "name": "this",
  "change": {"actions": ["update"], "before": {"name": "db", "high_availability": []}, "after": {"name": "db", "high_availability": [{"mode": "SameZone"}]}}}]}`, tc.resource)), req, res)
		if err != nil || len(plan.Changes) != 1 {
			t.Fatalf("%s: %+v, %v", tc.need, plan.Changes, err)
		}
		if got := plan.Changes[0].Text(); got != "~ "+tc.resource+" db   "+tc.want {
			t.Errorf("%s: %q", tc.need, got)
		}
	}
}

func TestPlanProtectsDataWhenAManagedRoleChangesType(t *testing.T) {
	for _, tc := range []struct {
		name, address, resource, label string
		req                            Request
	}{
		{"AWS database", "module.database.module.db_instance.aws_db_instance.this[0]", "aws_db_instance", "this", request()},
		{"Google Cloud SQL", "module.database.google_sql_database_instance.default", "google_sql_database_instance", "default", gcpRequest()},
		{"Azure PostgreSQL", "module.database.azurerm_postgresql_flexible_server.this", "azurerm_postgresql_flexible_server", "this", azureRequest()},
		{"S3 bucket", "aws_s3_bucket.database", "aws_s3_bucket", "database", request()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.Needs = map[string]Need{"database": {Type: "redis", Provider: ProviderManaged}}
			res, err := (&Engine{}).Resolve(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			for _, actions := range []string{`["delete"]`, `["create","delete"]`, `["delete","create"]`} {
				raw := fmt.Sprintf(`{"resource_changes":[{"address":%q,"mode":"managed","type":%q,"name":%q,"change":{"actions":%s,"before":{"name":"old-storage"}}}]}`, tc.address, tc.resource, tc.label, actions)
				plan, err := parsePlan([]byte(raw), tc.req, res)
				if err != nil {
					t.Fatal(err)
				}
				if len(plan.Changes) != 1 {
					t.Fatalf("%s: changes %+v", actions, plan.Changes)
				}
				c := plan.Changes[0]
				if !c.Primary || !c.Removed || c.Role != "database" || len(plan.Irreversible) != 1 {
					t.Errorf("%s: displaced storage must be protected: %+v, warnings %v", actions, c, plan.Irreversible)
				}
			}
		})
	}
}

// A resource belongs to the need whose module holds it. Modules call their
// resources "this" and "default", and a need may carry those names too.
func TestAResourceBelongsToTheNeedOfItsModule(t *testing.T) {
	managed := map[string]ResolvedNeed{"database": {}, "this": {}, "default": {}}
	for i := 0; i < 50; i++ { // the map is walked in no fixed order
		for _, c := range []struct{ address, name, want string }{
			{"module.database.module.db_instance.aws_db_instance.this[0]", "this", "database"},
			{"module.this.aws_elasticache_replication_group.default", "default", "this"},
			{"module.olddb.aws_db_instance.this[0]", "this", ""},
			{"aws_security_group.database", "database", "database"},
			{"aws_security_group.other", "other", ""},
		} {
			if got := roleOf(c.address, c.name, managed); got != c.want {
				t.Fatalf("%s: role %q, want %q", c.address, got, c.want)
			}
		}
	}
}

// A bootstrap's runner holds Key Vault Secrets Officer by its approval and
// may assign no role: the Azure recipes it applies give it none, and wait
// for none.
func TestTheRunnerGetsNoRoleFromTheAzureRecipes(t *testing.T) {
	for name, req := range map[string]Request{"mysql": azureRequest(), "postgres": postgres(azureRequest()), "redis": cache(azureRequest())} {
		e := &Engine{CacheDir: t.TempDir()}
		_, files, err := e.Render(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if name != "redis" && !strings.Contains(string(files[mainFile]), `resource "azurerm_role_assignment"`) {
			t.Fatalf("%s: a person who applies is given the vault's role:\n%s", name, files[mainFile])
		}
		req.SecretsRoleHeld = true
		_, files, err = e.Render(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for file, b := range files {
			for _, refused := range []string{"azurerm_role_assignment", "azurerm_role_definition", "azurerm_user_assigned_identity", "time_sleep"} {
				if strings.Contains(string(b), refused) {
					t.Errorf("%s: %s renders %s for a runner that may assign no role:\n%s", name, file, refused, b)
				}
			}
		}
		if name != "redis" && !strings.Contains(string(files[mainFile]), `resource "azurerm_key_vault_secret"`) {
			t.Errorf("%s: the password is still written:\n%s", name, files[mainFile])
		}
	}
	if got := AzureRegistrations(); !slices.Equal(got, []string{"Microsoft.Cache", "Microsoft.DBforMySQL", "Microsoft.DBforPostgreSQL", "Microsoft.KeyVault", "Microsoft.Network", "Microsoft.Storage"}) {
		t.Errorf("registrations: %v", got)
	}
}

// The updater's Workload Identity binding is named in diff by its role and
// member, and said for what it is.
func TestAWorkloadIdentityBindingIsNamedByItsMember(t *testing.T) {
	plan, err := parsePlan([]byte(`{"resource_changes": [
 {"address": "google_service_account_iam_member.differently_updater", "mode": "managed", "type": "google_service_account_iam_member", "name": "differently_updater",
  "change": {"actions": ["create"], "before": null,
             "after": {"role": "roles/iam.workloadIdentityUser", "member": "serviceAccount:acme-prod-1234.svc.id.goog[notes/notes-updater]"}}}
]}`), gcpRequest(), Resolution{})
	if err != nil {
		t.Fatal(err)
	}
	want := "+ google_service_account_iam_member roles/iam.workloadIdentityUser for serviceAccount:acme-prod-1234.svc.id.goog[notes/notes-updater]   the Workload Identity binding: Kubernetes service account notes/notes-updater takes this Google service account through it"
	if len(plan.Changes) != 1 || plan.Changes[0].Text() != want {
		t.Errorf("got %+v\nwant %q", plan.Changes, want)
	}
}

// A token the GKE metadata server refuses, in the cluster, is said as the
// updater failing to take its Google service account, with the binding
// that is most often missing and the commands that put it back.
func TestARefusedMetadataTokenNamesTheWorkloadIdentityBinding(t *testing.T) {
	stderr := "ERROR: gcloud crashed (MetadataServerException): The request is rejected. Please check if the metadata server is concealed."
	req := gcpRequest()
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	got := gcpProblem(req, stderr, errors.New("exit status 1")).Error()
	for _, want := range []string{"The updater could not take its Google service account " + gcpAccountEmail(req) + " through Workload Identity", "roles/iam.workloadIdentityUser to the updater's Kubernetes service account", "differently diff", "differently apply, which puts it back"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q: %s", want, got)
		}
	}
	req.Updater = &Workload{Namespace: "notes", ServiceAccount: "notes-updater", Pool: "acme-prod-1234.svc.id.goog"}
	if got := gcpProblem(req, stderr, errors.New("exit status 1")).Error(); !strings.Contains(got, "to serviceAccount:acme-prod-1234.svc.id.goog[notes/notes-updater].") {
		t.Errorf("with the workload known: %s", got)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if got := gcpProblem(req, stderr, errors.New("exit status 1")).Error(); !strings.Contains(got, "gcloud auth login") || strings.Contains(got, "updater") {
		t.Errorf("outside a cluster: %s", got)
	}
}
