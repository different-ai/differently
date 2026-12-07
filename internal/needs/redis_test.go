package needs

import (
	"context"
	"strings"
	"testing"
)

func cache(req Request) Request {
	req.Needs = map[string]Need{"cache": {Type: "redis", Version: "7"}}
	return req
}

func TestRenderRedisOnGoogleCloud(t *testing.T) {
	req := cache(gcpRequest())
	summary, main := rendered(t, req, "redis-gcp-production")
	if summary != "Memorystore for Valkey 8.0, STANDARD_SMALL, replica in a second zone, backups kept 7 days" {
		t.Errorf("summary %q", summary)
	}
	has(t, main,
		`google-beta = { source = "hashicorp/google-beta", version = "~> 7.46" }`,
		`resource "google_network_connectivity_service_connection_policy" "cache"`,
		`service_class = "gcp-memorystore"`,
		`subnetworks = ["projects/acme-prod-1234/regions/europe-west1/subnetworks/nodes"]`,
		`provider = google-beta`,
		`instance_id = "acme-gcp-prod-openwork-cache"`,
		`engine_version = "VALKEY_8_0"`,
		`node_type = "STANDARD_SMALL"`,
		`mode = "CLUSTER_DISABLED"`,
		`shard_count = 1`,
		`replica_count = 1`,
		`authorization_mode = "TOKEN_AUTH"`,
		`transit_encryption_mode = "SERVER_AUTHENTICATION"`,
		`retention = "604800s"`,
		`day = "SUNDAY"`,
		`depends_on = [google_network_connectivity_service_connection_policy.cache]`,
		`CONNECTION_TYPE_PRIMARY`,
	)
	// The token is Google's, and nothing in the files reads it.
	noSecret(t, main, `google_memorystore_auth_token`, `random_password`, `(?m)^\s*(auth_string|token|password)\s*=`, `google_redis_instance`)

	// A target that has the network's policy keeps it; the recipe makes none.
	with := cache(gcpRequest())
	with.Network.ServiceConnectionPolicies = []string{"gcp-memorystore"}
	_, files, err := (&Engine{CacheDir: t.TempDir()}).Render(with)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(files[mainFile]), "service_connection_policy") {
		t.Error("a second policy for the network")
	}

	// One zone and no backups in the small shapes; the zone of a zonal cluster is not a region.
	small := cache(gcpRequest())
	small.Profile = ProfileSmall
	small.Target.Location = "us-central1-a"
	small.Needs["cache"] = Need{Type: "redis", Overrides: map[string]any{"backupDays": 0}}
	_, files, err = (&Engine{CacheDir: t.TempDir()}).Render(small)
	if err != nil {
		t.Fatal(err)
	}
	resource := string(files[mainFile])
	resource = resource[strings.Index(resource, "resource \"google_network"):]
	if strings.Contains(resource, "us-central1-a") || strings.Contains(resource, "automated_backup_config") || strings.Contains(resource, "MULTI_ZONE") || !strings.Contains(resource, "CUSTOM_PICO") {
		t.Errorf("the small cache:\n%s", resource)
	}

	c, err := findRecipe("redis", "gcp").connection(map[string]any{"host": "10.0.0.7",
		"instance": "projects/acme-prod-1234/locations/europe-west1/instances/acme-gcp-prod-openwork-cache"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Password != "gcp-memorystore-token:projects/acme-prod-1234/locations/europe-west1/instances/acme-gcp-prod-openwork-cache" || c.TLS != "verify-full" {
		t.Errorf("connection %+v", c)
	}
	if got := c.URL("t0ken"); got != "rediss://default:t0ken@10.0.0.7:6379" {
		t.Errorf("url %q", got)
	}
	if _, err := findRecipe("redis", "gcp").connection(map[string]any{"host": "10.0.0.7"}); err == nil {
		t.Error("a connection without its instance was accepted")
	}
}

func TestRedisPlanOutputsAndTokenOnGoogleCloud(t *testing.T) {
	dir := fake(t, "tofu", "gcloud")
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "google_memorystore_instance.cache", "mode": "managed", "type": "google_memorystore_instance", "name": "cache",
  "change": {"actions": ["create"], "before": null, "after": {"instance_id": "acme-gcp-prod-openwork-cache"}}},
 {"address": "google_network_connectivity_service_connection_policy.cache", "mode": "managed", "type": "google_network_connectivity_service_connection_policy", "name": "cache",
  "change": {"actions": ["create"], "before": null, "after": {"name": "acme-gcp-prod-openwork-cache"}}}
]}`)
	put(t, dir, "outputs-after-apply.json", `{"differently_tool": {"value": "tofu"},
 "cache": {"value": {"host": "10.0.0.7", "instance": "projects/acme-prod-1234/locations/europe-west1/instances/acme-gcp-prod-openwork-cache"}}}`)
	req := cache(gcpRequest())
	e := &Engine{CacheDir: t.TempDir()}
	ctx := context.Background()
	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 2 || !plan.Changes[0].Primary || plan.Changes[0].Role != "cache" || plan.Changes[1].Role != "cache" {
		t.Fatalf("plan %+v", plan.Changes)
	}
	if strings.Contains(calls(t, dir), "services enable") {
		t.Error("a plan turned on an API")
	}
	if err := e.Apply(ctx, req, plan); err != nil {
		t.Fatal(err)
	}
	// The APIs are turned on before anything is created: a project where
	// one is off refuses the first create.
	log := calls(t, dir)
	enable := "gcloud services enable memorystore.googleapis.com networkconnectivity.googleapis.com serviceconsumermanagement.googleapis.com compute.googleapis.com --quiet --project acme-prod-1234"
	if !strings.Contains(log, enable) || strings.Index(log, enable) > strings.Index(log, "tofu apply") {
		t.Errorf("no %q before the apply in:\n%s", enable, log)
	}
	out, err := e.Outputs(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	c := out["cache"]
	put(t, dir, "secret", "t0ken")
	token, err := e.Secret(ctx, req, c.Password)
	if err != nil || token != "t0ken" {
		t.Fatalf("token %q, %v", token, err)
	}
	want := "gcloud memorystore instances token-auth-users auth-tokens describe version-1 --instance acme-gcp-prod-openwork-cache --location europe-west1 --token-auth-user default --format value(token) --project acme-prod-1234"
	if !strings.Contains(calls(t, dir), want) {
		t.Errorf("no call %q in:\n%s", want, calls(t, dir))
	}
	noSecretInCache(t, e.CacheDir, "t0ken")

	// A gcloud that has the command in its alpha track only is asked there.
	put(t, dir, "fail-memorystore-instances-token-auth-users", "ERROR: (gcloud.memorystore.instances) Invalid choice: 'token-auth-users'.")
	if token, err := e.Secret(ctx, req, c.Password); err != nil || token != "t0ken" {
		t.Fatalf("token through alpha %q, %v", token, err)
	}
	if !strings.Contains(calls(t, dir), "gcloud alpha memorystore instances token-auth-users") {
		t.Error("the alpha track was not tried")
	}
	// An empty answer is not a password.
	put(t, dir, "secret", "")
	if _, err := e.Secret(ctx, req, c.Password); err == nil {
		t.Error("an empty token was accepted")
	}
	if _, err := e.Secret(ctx, req, "gcp-memorystore-token:not-an-instance"); err == nil {
		t.Error("a malformed reference was accepted")
	}
	// Its certificate authority, which no trust store holds, is read from
	// the instance.
	if c.CACertificateRef != "gcp-memorystore-ca:projects/acme-prod-1234/locations/europe-west1/instances/acme-gcp-prod-openwork-cache" {
		t.Errorf("certificate authority %q", c.CACertificateRef)
	}
	put(t, dir, "secret", `{"managedServerCa": {"caCerts": [{"certificates": ["-----BEGIN CERTIFICATE-----\nA\n-----END CERTIFICATE-----\n", "-----BEGIN CERTIFICATE-----\nB\n-----END CERTIFICATE-----"]}]}}`)
	ca, err := e.CACertificate(ctx, req, c.CACertificateRef)
	if err != nil || ca != "-----BEGIN CERTIFICATE-----\nA\n-----END CERTIFICATE-----\n-----BEGIN CERTIFICATE-----\nB\n-----END CERTIFICATE-----\n" {
		t.Errorf("certificate authority %q, %v", ca, err)
	}
	if !strings.Contains(calls(t, dir), "gcloud memorystore instances get-certificate-authority acme-gcp-prod-openwork-cache --location europe-west1 --format json --project acme-prod-1234") {
		t.Errorf("calls:\n%s", calls(t, dir))
	}
	put(t, dir, "secret", `{"managedServerCa": {}}`)
	if _, err := e.CACertificate(ctx, req, c.CACertificateRef); err == nil {
		t.Error("no certificate authority was accepted")
	}
	// A cache has no snapshot before an update.
	_, err = e.Snapshot(ctx, req, "cache", "2026-12-02")
	refusal(t, err, "no snapshot")
}

func TestRenderRedisOnAzure(t *testing.T) {
	req := cache(azureRequest())
	summary, main := rendered(t, req, "redis-azure-production")
	if summary != "Azure Managed Redis, Balanced_B5, two nodes, no backups" {
		t.Errorf("summary %q", summary)
	}
	name := findRecipe("redis", "azure").name(req, "cache")
	if len(name) > 44 || !strings.HasPrefix(name, "acme-azure-prod-openwork-cache-") {
		t.Errorf("name %q", name)
	}
	has(t, main,
		`azapi = { source = "Azure/azapi", version = "~> 2.12" }`,
		`provider "azapi"`,
		`type = "Microsoft.Cache/redisEnterprise@2025-07-01"`,
		`name = "`+name+`"`,
		`parent_id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/differently"`,
		`sku = { name = "Balanced_B5" }`,
		`highAvailability = "Enabled"`,
		`publicNetworkAccess = "Disabled"`,
		`minimumTlsVersion = "1.2"`,
		`accessKeysAuthentication = "Enabled"`,
		`clientProtocol = "Encrypted"`,
		`clusteringPolicy = "NoCluster"`,
		`response_export_values = ["properties.hostName"]`,
		`response_export_values = []`,
		`subresource_names = ["redisEnterprise"]`,
		`privatelink.redis.azure.net`,
	)
	// The keys are Azure's, and nothing in the files reads them.
	noSecret(t, main, `azurerm_managed_redis`, `listKeys`, `(?i)primary_?(access_)?key`, `random_password`)

	// Overrides Azure has no setting for are refused, not ignored.
	bad := cache(azureRequest())
	bad.Needs["cache"] = Need{Type: "redis", Overrides: map[string]any{"backupDays": 7}}
	_, err := (&Engine{}).Resolve(bad)
	refusal(t, err, "not an override of redis on azure")

	withZone := cache(azureRequest())
	withZone.Network.PrivateDNSZones = map[string]string{azureRedisZone: "/subscriptions/s/resourceGroups/differently/providers/Microsoft.Network/privateDnsZones/" + azureRedisZone}
	_, zoned, err := (&Engine{CacheDir: t.TempDir()}).Render(withZone)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zoned[mainFile]), `resource "azurerm_private_dns_zone"`) || !strings.Contains(string(zoned[mainFile]), "privateDnsZones/"+azureRedisZone) {
		t.Error("the target's zone was not used")
	}

	c, err := findRecipe("redis", "azure").connection(map[string]any{"host": name + ".westeurope.redis.azure.net", "resource_group": "differently", "name": name})
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 10000 || c.TLS != "verify-full" || c.Password != "azure-managed-redis:differently/"+name {
		t.Errorf("connection %+v", c)
	}
	if got := c.URL("k3y="); got != "rediss://:k3y=@"+name+".westeurope.redis.azure.net:10000" {
		t.Errorf("url %q", got)
	}
}

func TestRedisPlanOutputsAndKeyOnAzure(t *testing.T) {
	dir := fake(t, "tofu", "az")
	req := cache(azureRequest())
	name := findRecipe("redis", "azure").name(req, "cache")
	put(t, dir, "bucket", "")
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "azapi_resource.cache", "mode": "managed", "type": "azapi_resource", "name": "cache",
  "change": {"actions": ["create"], "before": null, "after": {"name": "`+name+`"}}},
 {"address": "azapi_resource.cache_database", "mode": "managed", "type": "azapi_resource", "name": "cache_database",
  "change": {"actions": ["create"], "before": null, "after": {"name": "default"}}},
 {"address": "azurerm_private_endpoint.cache", "mode": "managed", "type": "azurerm_private_endpoint", "name": "cache",
  "change": {"actions": ["create"], "before": null, "after": {"name": "`+name+`"}}}
]}`)
	put(t, dir, "outputs-after-apply.json", `{"differently_tool": {"value": "tofu"},
 "cache": {"value": {"host": "`+name+`.westeurope.redis.azure.net", "resource_group": "differently", "name": "`+name+`"}}}`)
	e := &Engine{CacheDir: t.TempDir()}
	ctx := context.Background()
	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	primaries := 0
	for _, c := range plan.Changes {
		if c.Primary {
			primaries++
			if c.Text() != "+ azapi_resource "+name {
				t.Errorf("primary %q", c.Text())
			}
		}
	}
	if primaries != 1 || len(plan.Changes) != 3 {
		t.Fatalf("plan %+v", plan.Changes)
	}
	if err := e.Apply(ctx, req, plan); err != nil {
		t.Fatal(err)
	}
	out, err := e.Outputs(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "secret", "k3y=")
	key, err := e.Secret(ctx, req, out["cache"].Password)
	if err != nil || key != "k3y=" {
		t.Fatalf("key %q, %v", key, err)
	}
	want := "az redisenterprise database list-keys --cluster-name " + name + " --resource-group differently --query primaryKey --output tsv --subscription 00000000-0000-0000-0000-000000000000"
	if !strings.Contains(calls(t, dir), want) {
		t.Errorf("no call %q in:\n%s", want, calls(t, dir))
	}
	noSecretInCache(t, e.CacheDir, "k3y=")
}

func TestRedisNamesCarryTheTarget(t *testing.T) {
	for _, r := range recipes {
		if r.need == "redis" && r.cloud != "aws" && r.name == nil {
			t.Errorf("redis on %s does not carry the target in its names", r.cloud)
		}
	}
	a, b := cache(azureRequest()), cache(azureRequest())
	b.Target.Account = "11111111-1111-1111-1111-111111111111"
	name := findRecipe("redis", "azure").name
	if name(a, "cache") == name(b, "cache") {
		t.Error("two subscriptions share a cache name, which is part of its address")
	}
	a.Installation, a.Stack = strings.Repeat("a", 40), strings.Repeat("b", 40)
	if got := name(a, "cache"); len(got) > 44 {
		t.Errorf("name %q", got)
	}
}
