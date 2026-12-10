package needs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func postgres(req Request) Request {
	req.Needs = map[string]Need{"database": {Type: "postgres", Version: "17"}}
	return req
}

// golden compares rendered files with the committed example. Refresh it
// with DIFFERENTLY_UPDATE_GOLDEN=1.
func golden(t *testing.T, name string, files map[string][]byte) {
	t.Helper()
	for file, b := range files {
		path := filepath.Join("testdata", name, file)
		if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
			os.MkdirAll(filepath.Dir(path), 0o755)
			os.WriteFile(path, b, 0o644)
		}
		if want, _ := os.ReadFile(path); !bytes.Equal(b, want) {
			t.Errorf("%s differs from %s; refresh with DIFFERENTLY_UPDATE_GOLDEN=1", file, path)
		}
	}
}

// rendered resolves and renders a request, and returns the summary and
// main.tf without the alignment `tofu fmt` asks for.
func rendered(t *testing.T, req Request, name string) (summary, main string) {
	t.Helper()
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	_, again, _ := e.Render(req)
	if !bytes.Equal(files[mainFile], again[mainFile]) {
		t.Error("main.tf differs between two renders")
	}
	golden(t, name, files)
	for _, n := range res.Needs {
		if n.Reason == "" || len(n.Fixed) == 0 || len(n.Irreversible) == 0 || len(n.Creates) == 0 {
			t.Errorf("the %s does not explain itself: %+v", n.Role, n)
		}
	}
	return res.Needs[0].Summary, regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
}

func has(t *testing.T, main string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
}

// noSecret fails a file that sets a password in a way Terraform keeps.
func noSecret(t *testing.T, main string, never ...string) {
	t.Helper()
	for _, pattern := range never {
		if regexp.MustCompile(pattern).MatchString(main) {
			t.Errorf("main.tf puts a password in state: %s", pattern)
		}
	}
}

func TestPostgresVersionsAndProfiles(t *testing.T) {
	for _, base := range []Request{request(), gcpRequest(), azureRequest()} {
		cloud := base.Target.Cloud
		for _, version := range []string{"", "16", "17", "18"} {
			req := postgres(base)
			req.Needs["database"] = Need{Type: "postgres", Version: version}
			res, err := (&Engine{}).Resolve(req)
			if err != nil {
				t.Fatalf("%s %q: %v", cloud, version, err)
			}
			want := version
			if want == "" {
				want = "17"
			}
			if got := res.Needs[0]; got.Version != want || got.Provider != ProviderManaged || len(got.Overrides) != 6 {
				t.Errorf("%s %q: %+v", cloud, version, got)
			}
		}
		req := postgres(base)
		req.Needs["database"] = Need{Type: "postgres", Version: "14"}
		_, err := (&Engine{}).Resolve(req)
		refusal(t, err, "supplies 17 or 18 or 16, not 14")

		// Like MySQL: the bundled one has no backups, and a managed one always has.
		req = postgres(base)
		req.Needs["database"] = Need{Type: "postgres", Provider: ProviderContainer}
		_, err = (&Engine{}).Resolve(req)
		refusal(t, err, "has no backups")
		req = postgres(base)
		req.Profile = ProfileEvaluation
		res, err := (&Engine{}).Resolve(req)
		if err != nil || res.Needs[0].Provider != ProviderContainer {
			t.Errorf("%s evaluation: %+v, %v", cloud, res, err)
		}
	}
}

func TestRenderPostgresOnAWS(t *testing.T) {
	summary, main := rendered(t, postgres(request()), "postgres-aws-production")
	if summary != "Amazon RDS for PostgreSQL 17, db.m7g.large, 50 GiB, standby in a second zone, backups kept 14 days" {
		t.Errorf("summary %q", summary)
	}
	has(t, main,
		`source = "terraform-aws-modules/rds/aws"`,
		`identifier = "acme-prod-openwork-database"`,
		`engine = "postgres"`,
		`engine_version = "17"`,
		`family = "postgres17"`,
		`instance_class = "db.m7g.large"`,
		`port = 5432`,
		`from_port = 5432`,
		`multi_az = true`,
		`manage_master_user_password = true`,
		`master_user_password_rotation_automatically_after_days = 365`,
		`publicly_accessible = false`,
		`storage_encrypted = true`,
		`deletion_protection = true`,
		`skip_final_snapshot = false`,
		`backup_retention_period = 14`,
		`{ name = "rds.force_ssl", value = "1" }`,
		`for_each = toset(["sg-0cluster", "sg-0nodes"])`,
		`description = "PostgreSQL for openwork, from the cluster nodes only"`,
	)
	noSecret(t, main, `(?m)^\s*(master_)?password\s*=`, "password_wo", "random_password", "secret_string")

	c, err := findRecipe("postgres", "aws").connection(map[string]any{
		"host": "db.abc.eu-west-1.rds.amazonaws.com", "database": "openwork", "username": "differently",
		"password_secret_arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1", "region": "eu-west-1"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 5432 || c.TLS != "verify-full" || len(c.CACertificateURLs) != 1 || c.CACertificateURLs[0] != "https://truststore.pki.rds.amazonaws.com/eu-west-1/eu-west-1-bundle.pem" || c.Password != "aws-secretsmanager:arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1#password" {
		t.Errorf("connection %+v", c)
	}
	if got := c.URL("p@ss"); got != "postgres://differently:p%40ss@db.abc.eu-west-1.rds.amazonaws.com:5432/openwork" {
		t.Errorf("url %q", got)
	}
	if _, err := findRecipe("postgres", "aws").connection(map[string]any{"host": "db"}); err == nil {
		t.Error("a connection without its secret was accepted")
	}
}

const postgresPlanCreate = `{"resource_changes": [
 {"address": "module.database.module.db_instance.aws_db_instance.this[0]", "mode": "managed", "type": "aws_db_instance", "name": "this",
  "change": {"actions": ["create"], "before": null, "after": {"identifier": "acme-prod-openwork-database"}}},
 {"address": "aws_security_group.database", "mode": "managed", "type": "aws_security_group", "name": "database",
  "change": {"actions": ["create"], "before": null, "after": {"name": "acme-prod-openwork-database"}}}
]}`

func TestPostgresPlanApplyOutputsOnAWS(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	put(t, dir, "plan.json", postgresPlanCreate)
	put(t, dir, "outputs-after-apply.json", `{
 "differently_tool": {"value": "tofu"},
 "database": {"value": {"host": "acme-prod-openwork-database.abc.eu-west-1.rds.amazonaws.com", "database": "openwork", "username": "differently",
   "password_secret_arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1234", "region": "eu-west-1"}}
}`)
	var progress bytes.Buffer
	e := &Engine{CacheDir: t.TempDir(), Progress: &progress}
	req := postgres(request())
	ctx := context.Background()
	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	first := plan.Changes[0]
	if !first.Primary || first.Role != "database" || first.Action != ActionCreate || first.Text() != "+ aws_db_instance acme-prod-openwork-database" {
		t.Errorf("first change %+v %q", first, first.Text())
	}
	if !strings.Contains(strings.Join(plan.Irreversible, " "), "never lowered") {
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
	if c.Port != 5432 || c.Scheme != "postgres" || c.Database != "openwork" || !strings.HasPrefix(c.Password, "aws-secretsmanager:") {
		t.Errorf("connection %+v", c)
	}
	put(t, dir, "secret", `{"username":"differently","password":"p@ss/w:rd"}`)
	password, err := e.Secret(ctx, req, c.Password)
	if err != nil || password != "p@ss/w:rd" {
		t.Fatalf("secret %q, %v", password, err)
	}
	// The password is in no rendered file, nowhere in the cache and not in the tool's output.
	noSecretInCache(t, e.CacheDir, "p@ss")
	if strings.Contains(progress.String(), "p@ss") {
		t.Error("the password reached Progress")
	}

	name, err := e.Snapshot(ctx, req, "database", "2026-12-02")
	if err != nil || !strings.Contains(calls(t, dir), "aws rds create-db-snapshot --db-instance-identifier acme-prod-openwork-database --db-snapshot-identifier "+name) {
		t.Errorf("snapshot %q, %v\n%s", name, err, calls(t, dir))
	}

	// A larger size restarts the server, and a replacement is said to be one.
	res, _ := e.Resolve(req)
	changed, err := parsePlan([]byte(`{"resource_changes": [
 {"address": "module.database.module.db_instance.aws_db_instance.this[0]", "mode": "managed", "type": "aws_db_instance", "name": "this",
  "change": {"actions": ["update"], "before": {"identifier": "acme-prod-openwork-database", "instance_class": "db.t4g.medium"},
             "after": {"identifier": "acme-prod-openwork-database", "instance_class": "db.m7g.large"}}}
]}`), req, res)
	if err != nil || len(changed.Changes) != 1 || changed.Changes[0].Effect != EffectRestart {
		t.Fatalf("%+v, %v", changed.Changes, err)
	}
}

func TestRenderPostgresOnGoogleCloud(t *testing.T) {
	summary, main := rendered(t, postgres(gcpRequest()), "postgres-gcp-production")
	if summary != "Cloud SQL for PostgreSQL 17, db-custom-2-7680, 50 GiB, standby in a second zone, backups kept 14 days" {
		t.Errorf("summary %q", summary)
	}
	has(t, main,
		`backend "gcs" {}`,
		`source = "terraform-google-modules/sql-db/google//modules/postgresql"`,
		`name = "acme-gcp-prod-openwork-database"`,
		`database_version = "POSTGRES_17"`,
		`edition = "ENTERPRISE"`,
		`availability_type = "REGIONAL"`,
		`ipv4_enabled = false`,
		`psc_enabled = true`,
		`ssl_mode = "ENCRYPTED_ONLY"`,
		`point_in_time_recovery_enabled = true`,
		`transaction_log_retention_days = "7"`,
		`retained_backups = 15`,
		`enable_default_user = false`,
		`password_wo = ephemeral.random_password.database.result`,
		`secret_data_wo = ephemeral.random_password.database.result`,
		`secret_id = "acme-gcp-prod-openwork-database-password"`,
		`deletion_protection_enabled = true`,
		`target = module.database.instance_psc_attachment`,
	)
	noSecret(t, main, `(?m)^\s*(root_|user_)?password\s*=`, `(?m)^\s*secret_data\s*=`, `binary_log_enabled`, `(?m)^\s*host\s*=\s*"%"`)

	// A zonal cluster's location is a zone; Cloud SQL takes the region.
	zonal := postgres(gcpRequest())
	zonal.Target.Location = "us-central1-a"
	_, files, err := (&Engine{CacheDir: t.TempDir()}).Render(zonal)
	if err != nil {
		t.Fatal(err)
	}
	module := string(files[mainFile])
	module = module[strings.Index(module, `module "database"`):]
	if strings.Contains(module, "us-central1-a") || !strings.Contains(module, `"us-central1"`) {
		t.Errorf("the recipe passes a zone as the region:\n%s", module)
	}
	for in, want := range map[string]string{"us-central1-a": "us-central1", "europe-west1": "europe-west1", "northamerica-northeast2-b": "northamerica-northeast2"} {
		if got := gcpRegion(in); got != want {
			t.Errorf("gcpRegion(%q) = %q, want %q", in, got, want)
		}
	}

	c, err := findRecipe("postgres", "gcp").connection(map[string]any{"host": "a1b2c3d4e5f6.abcdef123456.us-central1.sql.goog", "database": "openwork", "username": "differently",
		"password_secret": "projects/acme-prod-1234/secrets/acme-gcp-prod-openwork-database-password", "region": "us-central1"})
	if err != nil || c.Port != 5432 || c.TLS != "verify-full" || !slices.Equal(c.CACertificateURLs, []string{"https://storage.googleapis.com/cloudsql-ca-bundles/us-central1.pem"}) || c.Password != "gcp-secretmanager:projects/acme-prod-1234/secrets/acme-gcp-prod-openwork-database-password" {
		t.Errorf("connection %+v, %v", c, err)
	}
	if got := c.URL("s3cret"); got != "postgres://differently:s3cret@a1b2c3d4e5f6.abcdef123456.us-central1.sql.goog:5432/openwork" {
		t.Errorf("url %q", got)
	}
}

func TestPostgresPlanAndSnapshotOnGoogleCloud(t *testing.T) {
	dir := fake(t, "tofu", "gcloud")
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "module.database.google_sql_database_instance.default", "mode": "managed", "type": "google_sql_database_instance", "name": "default",
  "change": {"actions": ["create"], "before": null, "after": {"name": "acme-gcp-prod-openwork-database"}}}
]}`)
	req := postgres(gcpRequest())
	e := &Engine{CacheDir: t.TempDir()}
	plan, err := e.Plan(context.Background(), req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || !plan.Changes[0].Primary || plan.Changes[0].Text() != "+ google_sql_database_instance acme-gcp-prod-openwork-database" {
		t.Fatalf("plan %+v", plan.Changes)
	}
	name, err := e.Snapshot(context.Background(), req, "database", "2026-12-02")
	if err != nil || !strings.Contains(calls(t, dir), "gcloud sql backups create --instance acme-gcp-prod-openwork-database --description "+name) {
		t.Errorf("snapshot %q, %v", name, err)
	}
}

func TestRenderPostgresOnAzure(t *testing.T) {
	req := postgres(azureRequest())
	summary, main := rendered(t, req, "postgres-azure-production")
	if summary != "Azure Database for PostgreSQL 17, GP_Standard_D2ds_v5, 64 GiB, standby in a second zone, backups kept 14 days" {
		t.Errorf("summary %q", summary)
	}
	server := azureServerName(req, "acme-azure-prod-openwork-database")
	has(t, main,
		`backend "azurerm" {}`,
		`source = "Azure/avm-res-dbforpostgresql-flexibleserver/azurerm"`,
		`version = "0.3.0"`,
		`name = "`+server+`"`,
		`server_version = "17"`,
		`sku_name = "GP_Standard_D2ds_v5"`,
		`storage_mb = 65536`,
		`auto_grow_enabled = false`,
		`public_network_access_enabled = false`,
		`administrator_password_wo = ephemeral.random_password.database.result`,
		`value_wo = ephemeral.random_password.database.result`,
		`high_availability = { mode = "ZoneRedundant" }`,
		`maintenance_window = { day_of_week = "0", start_hour = 3, start_minute = 0 }`,
		`lock = { kind = "CanNotDelete" }`,
		`privatelink.postgres.database.azure.com`,
		`name = "`+azureVaultName(req, "acme-azure-prod-openwork-database")+`"`,
	)
	noSecret(t, main, `(?m)^\s*administrator_password\s*=`, `(?m)^\s*value\s*=\s*ephemeral`)
	if len(server) > 63 {
		t.Errorf("server name %q", server)
	}

	// Two targets in one subscription and resource group do not share a vault or a server.
	other := postgres(azureRequest())
	other.Target.Name = "azure-staging"
	a, _ := (&Engine{}).Resolve(req)
	b, _ := (&Engine{}).Resolve(other)
	if a.Needs[0].Creates[0].Name == b.Needs[0].Creates[0].Name ||
		azureVaultName(req, a.Needs[0].Creates[0].Name) == azureVaultName(other, b.Needs[0].Creates[0].Name) {
		t.Error("two targets share a name")
	}
	// Nor do two subscriptions with the same names: a vault's name is global.
	elsewhere := postgres(azureRequest())
	elsewhere.Target.Account = "11111111-1111-1111-1111-111111111111"
	if azureVaultName(req, "x") == azureVaultName(elsewhere, "x") || len(azureVaultName(req, "x")) != 24 {
		t.Error("the vault's name does not carry the subscription")
	}

	// The target's own zone is used when it is given, and none is created.
	withZone := postgres(azureRequest())
	withZone.Network.PrivateDNSZones = map[string]string{azurePostgresZone: "/subscriptions/s/resourceGroups/differently/providers/Microsoft.Network/privateDnsZones/" + azurePostgresZone}
	_, zoned, err := (&Engine{CacheDir: t.TempDir()}).Render(withZone)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zoned[mainFile]), `resource "azurerm_private_dns_zone"`) || !strings.Contains(string(zoned[mainFile]), "privateDnsZones/"+azurePostgresZone) {
		t.Error("the target's zone was not used")
	}

	// What Azure does not offer is refused before any tool runs.
	for want, overrides := range map[string]map[string]any{
		"no standby":      {"size": "small", "highAvailability": true},
		"fixed sizes":     {"storageGiB": 50},
		"from 7 to 35":    {"backupDays": 1},
		"from 32 to 1024": {"storageGiB": 20},
	} {
		bad := postgres(azureRequest())
		bad.Needs["database"] = Need{Type: "postgres", Overrides: overrides}
		_, err := (&Engine{}).Resolve(bad)
		refusal(t, err, want)
	}

	c, err := findRecipe("postgres", "azure").connection(map[string]any{"host": server + ".postgres.database.azure.com", "database": "openwork",
		"username": "differently", "vault": "dfy-abc", "secret": "password"})
	if err != nil || c.Port != 5432 || c.TLS != "verify-full" || c.Password != "azure-keyvault:dfy-abc/password" {
		t.Errorf("connection %+v, %v", c, err)
	}
}

func TestPostgresSnapshotOnAzure(t *testing.T) {
	dir := fake(t, "az")
	e := &Engine{}
	req := postgres(azureRequest())
	name, err := e.Snapshot(context.Background(), req, "database", "2026-12-02")
	want := "az postgres flexible-server backup create --resource-group differently --server-name " + azureServerName(req, "acme-azure-prod-openwork-database") + " --name " + name
	if err != nil || !strings.Contains(calls(t, dir), want) {
		t.Errorf("snapshot %q, %v\n%s", name, err, calls(t, dir))
	}
	// A burstable server takes no on-demand backup, and nothing pretends it did.
	req.Profile = ProfileSmall
	_, err = e.Snapshot(context.Background(), req, "database", "2026-12-02")
	refusal(t, err, "no snapshot at this size")
}

// Names carry the target and fit each cloud's limit.
func TestPostgresNames(t *testing.T) {
	long := request()
	long.Installation, long.Stack = strings.Repeat("a", 40), strings.Repeat("b", 40)
	other := long
	other.Target.Name = "staging"
	for cloud, limit := range map[string]int{"aws": 63, "gcp": 60, "azure": 56} {
		r := findRecipe("postgres", cloud)
		if got := r.nameOf(request(), "database"); got != "acme-prod-openwork-database" {
			t.Errorf("%s: %q", cloud, got)
		}
		got := r.nameOf(long, "database")
		if len(got) > limit || strings.HasSuffix(got, "-") || got == r.nameOf(other, "database") {
			t.Errorf("%s: %q", cloud, got)
		}
	}
	// A doubled hyphen, which RDS refuses, never reaches a recipe.
	awkward := postgres(request())
	awkward.Stack = "open--work"
	_, err := (&Engine{}).Resolve(awkward)
	refusal(t, err, "open--work")
}

// noSecretInCache fails when a secret's value is in any file of the cache.
func noSecretInCache(t *testing.T, dir, secret string) {
	t.Helper()
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if b, _ := os.ReadFile(path); bytes.Contains(b, []byte(secret)) {
				t.Errorf("the secret is in %s", path)
			}
		}
		return nil
	})
}

// moreValidateCases are the requests TestRenderedFilesValidate also runs
// the installed tools on.
func moreValidateCases() map[string]Request {
	cases := map[string]Request{}
	for name, base := range map[string]Request{"aws": request(), "gcp": gcpRequest(), "azure": azureRequest()} {
		for _, profile := range []string{ProfileSmall, ProfileProduction} {
			req := postgres(base)
			req.Profile = profile
			cases["postgres "+name+" "+profile] = req
			if name != "aws" {
				// The database and the cache of one stack share a configuration.
				both := postgres(base)
				both.Profile = profile
				both.Needs["cache"] = Need{Type: "redis"}
				cases["postgres and redis "+name+" "+profile] = both
			}
		}
	}
	cases["mysql azure in a delegated subnet"] = azureDelegated()
	cases["mysql and redis on ecs"] = onECS()
	return cases
}
