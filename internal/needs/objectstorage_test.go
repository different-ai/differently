package needs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func bucketRequest() Request {
	req := request()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage, Access: AccessKeys}}
	return req
}

func TestRenderObjectStorageOnAWS(t *testing.T) {
	req := bucketRequest()
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	n := res.Needs[0]
	if n.Summary != "Amazon S3 bucket, private, encrypted, old versions kept 30 days, one access key for this bucket only" {
		t.Errorf("summary %q", n.Summary)
	}
	// The names carry the target, and the bucket's the account: the same
	// stack on a second target, or in a second account, is another bucket.
	if n.Creates[0].Name != "acme-prod-openwork-files-123456789012" || n.Creates[len(n.Creates)-1].Name != "acme-prod-openwork-files" {
		t.Errorf("creates %+v", n.Creates)
	}
	other := bucketRequest()
	other.Target.Name = "staging"
	if awsBucketName(other, "files") == awsBucketName(req, "files") || awsBucketUser(other, "files") == awsBucketUser(req, "files") {
		t.Error("two targets share a bucket or a user")
	}
	long := bucketRequest()
	long.Stack = "a" + strings.Repeat("b", 38)
	if got := awsBucketName(long, "files"); len(got) > 63 {
		t.Errorf("bucket name %q is %d characters", got, len(got))
	}

	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "objectstorage-aws-production", mainFile)
	if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
		os.MkdirAll(filepath.Dir(golden), 0o755)
		os.WriteFile(golden, files[mainFile], 0o644)
	}
	if want, _ := os.ReadFile(golden); !bytes.Equal(files[mainFile], want) {
		t.Errorf("main.tf differs from %s; refresh with DIFFERENTLY_UPDATE_GOLDEN=1", golden)
	}
	main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	for _, want := range []string{
		`bucket = "acme-prod-openwork-files-123456789012"`,
		`force_destroy = false`,
		`block_public_acls = true`, `block_public_policy = true`, `ignore_public_acls = true`, `restrict_public_buckets = true`,
		`object_ownership = "BucketOwnerEnforced"`,
		`sse_algorithm = "AES256"`,
		`"aws:SecureTransport" = "false"`,
		`noncurrent_days = 30`,
		`name = "acme-prod-openwork-files"`,
		`Resource = aws_s3_bucket.files.arn`,
		`Resource = "${aws_s3_bucket.files.arn}/*"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	// The user reaches this bucket and nothing else, and its key is not
	// Terraform's to keep.
	for _, never := range []string{`aws_iam_access_key`, `Resource = "\*"`, `"s3:\*"\]`, `AmazonS3FullAccess`} {
		if regexp.MustCompile(never).MatchString(main) {
			t.Errorf("main.tf has %s", never)
		}
	}

	// A trial keeps no old versions and may be deleted with what it holds.
	req.Profile = ProfileEvaluation
	req.Needs["files"] = Need{Type: ObjectStorage, Access: AccessKeys, Provider: ProviderManaged}
	_, files, err = e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	main = regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	if strings.Contains(main, "aws_s3_bucket_versioning") || !strings.Contains(main, "force_destroy = true") {
		t.Errorf("the evaluation bucket:\n%s", main)
	}

	c, err := findRecipe(ObjectStorage, "aws").connection(map[string]any{"bucket": "b", "region": "eu-west-1", "endpoint": "https://s3.eu-west-1.amazonaws.com", "user": "u"})
	if err != nil || c.Bucket != "b" || c.AccessKeyUser != "u" || c.Password != "" {
		t.Errorf("connection %+v, %v", c, err)
	}
	if _, err := findRecipe(ObjectStorage, "aws").connection(map[string]any{"bucket": "b"}); err == nil {
		t.Error("outputs without a user should be refused")
	}
}

func TestObjectStorageOverridesAndOtherClouds(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	req := bucketRequest()
	req.Needs["files"] = Need{Type: ObjectStorage, Access: AccessKeys, Overrides: map[string]any{"backupDays": 0, "deletionProtection": false}}
	res, err := e.Resolve(req)
	if err != nil || !strings.Contains(res.Needs[0].Summary, "no old versions") {
		t.Fatalf("resolve: %v %+v", err, res)
	}
	req.Needs["files"] = Need{Type: ObjectStorage, Access: AccessKeys, Overrides: map[string]any{"size": "small"}}
	if _, err := e.Resolve(req); err == nil || !strings.Contains(err.Error(), "not an override of objectStorage on aws (overrides: backupDays, deletionProtection)") {
		t.Errorf("an override a bucket has not: %v", err)
	}
	req.Needs["files"] = Need{Type: ObjectStorage, Access: "hmac"}
	if _, err := e.Resolve(req); err == nil || !strings.Contains(err.Error(), `a bucket is reached with identity or keys, not "hmac"`) {
		t.Errorf("an access that is not one: %v", err)
	}
	req.Needs["database"] = Need{Type: "mysql", Version: "8.4", Access: AccessKeys}
	if _, err := e.Resolve(req); err == nil || !strings.Contains(err.Error(), "only a bucket is reached with identity or keys") {
		t.Errorf("access on a database: %v", err)
	}
}

// On AWS Differently does not yet grant a bucket to the application's
// identity: the default is refused, with what the chart can say instead.
func TestObjectStorageOnAWSWithIdentityIsNotBuiltYet(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	req := request()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage}}
	_, err := e.Resolve(req)
	r := refusal(t, err, "does not yet grant an Amazon S3 bucket to the application's identity on AWS (EKS Pod Identity)")
	if !strings.Contains(r.Fix, "`access: keys`") {
		t.Errorf("fix %q", r.Fix)
	}
	// A bucket reached with identity is the cloud's in every profile: the
	// one in the cluster has no identity to grant.
	req.Profile = ProfileEvaluation
	if _, err := e.Resolve(req); err == nil || !strings.Contains(err.Error(), "EKS Pod Identity") {
		t.Errorf("evaluation: %v", err)
	}
	req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderContainer}
	refusal(t, func() error { _, err := e.Resolve(req); return err }(), "the bucket in the cluster is reached with a key over S3")
}

// Azure documents no S3 endpoint for Blob Storage: a bucket reached with a
// key is refused, not "not yet", and the refusal says what to use instead.
// The evaluation profile's container and a bucket you have are unaffected.
// One reached with identity is not built yet, which says so.
func TestObjectStorageOnAzureIsRefusedWithWhatToDo(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	req := azureRequest()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage}}
	r := refusal(t, func() error { _, err := e.Resolve(req); return err }(), "does not yet grant a Blob Storage container to the application's identity on Azure (Microsoft Entra Workload ID)")
	if !strings.Contains(r.Fix, "Google Cloud") || !strings.Contains(r.Fix, "`access: keys`") {
		t.Errorf("identity fix %q", r.Fix)
	}

	req.Needs = map[string]Need{"files": {Type: ObjectStorage, Access: AccessKeys}}
	_, err := e.Resolve(req)
	r = refusal(t, err, "does not speak the S3 protocol")
	if !strings.HasPrefix(r.Message, "stacks.openwork.needs.files: Azure Blob Storage does not speak the S3 protocol") ||
		strings.Contains(r.Message, "no recipe yet") || !strings.Contains(r.Fix, "Use `existing:` with an S3-compatible service") {
		t.Errorf("refusal %q, fix %q", r.Message, r.Fix)
	}
	req.Needs["files"] = Need{Type: ObjectStorage, Access: AccessKeys, Provider: ProviderManaged, Overrides: map[string]any{"backupDays": 7}}
	if _, err := e.Resolve(req); err == nil || !strings.Contains(err.Error(), "does not speak the S3 protocol") {
		t.Errorf("with overrides: %v", err)
	}
	req.Profile = ProfileEvaluation
	req.Needs["files"] = Need{Type: ObjectStorage, Access: AccessKeys}
	if res, err := e.Resolve(req); err != nil || res.Needs[0].Provider != ProviderContainer {
		t.Errorf("evaluation on Azure: %v %+v", err, res)
	}
	req.Profile = ProfileProduction
	req.Needs["files"] = Need{Type: ObjectStorage, Access: AccessKeys, Existing: "env:FILES"}
	if _, err := e.Resolve(req); err != nil {
		t.Errorf("existing on Azure: %v", err)
	}
}

// gcsBucketRequest is a bucket the application reaches with identity, the
// default, as the Kubernetes service account openwork/openwork.
func gcsBucketRequest() Request {
	req := gcpRequest()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage}}
	req.Application = &Workload{Namespace: "openwork", ServiceAccount: "openwork", Pool: "acme-prod-1234.svc.id.goog"}
	return req
}

// gcsKeysRequest is a bucket the application reaches with an HMAC key.
func gcsKeysRequest() Request {
	req := gcpRequest()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage, Access: AccessKeys}}
	return req
}

func checkNeedsGolden(t *testing.T, example string, files map[string][]byte) {
	t.Helper()
	golden := filepath.Join("testdata", example, mainFile)
	if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
		os.MkdirAll(filepath.Dir(golden), 0o755)
		os.WriteFile(golden, files[mainFile], 0o644)
		os.WriteFile(filepath.Join(filepath.Dir(golden), backendFile), files[backendFile], 0o644)
	}
	if want, _ := os.ReadFile(golden); !bytes.Equal(files[mainFile], want) {
		t.Errorf("main.tf differs from %s; refresh with DIFFERENTLY_UPDATE_GOLDEN=1", golden)
	}
}

// By default the bucket is granted to the stack's one Google service
// account, which only the application's Kubernetes service account may act
// as: no key, no HMAC, and the application is told the API to use.
func TestRenderObjectStorageOnGoogleCloud(t *testing.T) {
	req := gcsBucketRequest()
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	n := res.Needs[0]
	if n.Product != "Cloud Storage" || n.Access != AccessIdentity || n.Summary != "Cloud Storage bucket, private, encrypted, deleted objects kept 30 days, reached as the stack's service account with no key" {
		t.Errorf("product %q, access %q, summary %q", n.Product, n.Access, n.Summary)
	}
	if len(n.Creates) != 3 || n.Creates[0].Name != "acme-gcp-prod-openwork-files-acme-prod-1234" || n.Creates[2].Type != "google_service_account" || n.Creates[2].Name != gcpApplicationAccount(req) {
		t.Errorf("creates %+v", n.Creates)
	}
	if id := gcpApplicationAccount(req); len(id) < 6 || len(id) > 30 || !regexp.MustCompile(`^[a-z][-a-z0-9]{4,28}[a-z0-9]$`).MatchString(id) {
		t.Errorf("the service account ID %q is not one", id)
	}
	other := gcsBucketRequest()
	other.Target.Name = "staging"
	if gcpApplicationAccount(other) == gcpApplicationAccount(req) {
		t.Error("two targets share the application's service account")
	}

	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	checkNeedsGolden(t, "objectstorage-gcp-production", files)
	main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	for _, want := range []string{
		`name = "acme-gcp-prod-openwork-files-acme-prod-1234"`,
		`uniform_bucket_level_access = true`,
		`public_access_prevention = "enforced"`,
		`retention_duration_seconds = 2592000`,
		`for_each = toset(["roles/storage.legacyBucketReader", "roles/storage.objectUser"])`,
		`member = google_service_account.differently_application.member`,
		`account_id = "` + gcpApplicationAccount(req) + `"`,
		`role = "roles/iam.workloadIdentityUser"`,
		`member = "serviceAccount:acme-prod-1234.svc.id.goog[openwork/openwork]"`,
		`endpoint = "https://storage.googleapis.com"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	// No key of any kind, and nothing beyond this bucket.
	for _, never := range []string{`google_storage_hmac_key`, `google_service_account_key`, `user =`, `google_project_iam`, `roles/storage.admin`, `allUsers`, `allAuthenticatedUsers`, `google_org_policy`} {
		if strings.Contains(main, never) {
			t.Errorf("main.tf has %s", never)
		}
	}
	// Two buckets share the one account.
	two := gcsBucketRequest()
	two.Needs["media"] = Need{Type: ObjectStorage}
	_, files, err = e.Render(two)
	if err != nil {
		t.Fatal(err)
	}
	if main := string(files[mainFile]); strings.Count(main, `resource "google_service_account"`) != 1 || strings.Count(main, `resource "google_storage_bucket_iam_member"`) != 2 || strings.Count(main, "= google_service_account.differently_application.member") != 3 {
		t.Errorf("two buckets:\n%s", main)
	}

	// The application's Kubernetes service account carries the annotation
	// that lets it act as the account; with no bucket by identity, nothing.
	id, ok, err := e.ApplicationIdentity(req)
	if err != nil || !ok || id.Annotations["iam.gke.io/gcp-service-account"] != gcpApplicationEmail(req) || id.Product != "Workload Identity Federation for GKE" {
		t.Errorf("identity %+v, %v, %v", id, ok, err)
	}
	if _, ok, err := e.ApplicationIdentity(gcsKeysRequest()); ok || err != nil {
		t.Errorf("a bucket reached with keys gave an identity: %v", err)
	}
	// The service account must be named exactly before anything is rendered.
	for name, a := range map[string]*Workload{
		"none":       nil,
		"no pool":    {Namespace: "openwork", ServiceAccount: "openwork"},
		"a bad name": {Namespace: "openwork", ServiceAccount: "Open Work", Pool: "acme-prod-1234.svc.id.goog"},
		"a bad pool": {Namespace: "openwork", ServiceAccount: "openwork", Pool: "acme-prod-1234.example.com"},
	} {
		bad := gcsBucketRequest()
		bad.Application = a
		if _, _, err := e.Render(bad); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}

	c, err := findRecipeFor(ObjectStorage, "gcp", AccessIdentity).connection(map[string]any{"bucket": "b", "region": "europe-west1", "endpoint": "https://storage.googleapis.com"})
	if err != nil || c.API != APIGCS || c.Bucket != "b" || c.AccessKeyUser != "" {
		t.Errorf("connection %+v, %v", c, err)
	}
}

// With keys, the bucket has a service account of its own, whose HMAC key
// apply makes.
func TestRenderObjectStorageOnGoogleCloudWithKeys(t *testing.T) {
	req := gcsKeysRequest()
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	n := res.Needs[0]
	if n.Product != "Cloud Storage" || n.Summary != "Cloud Storage bucket, private, encrypted, deleted objects kept 30 days, one HMAC key for this bucket only" {
		t.Errorf("product %q, summary %q", n.Product, n.Summary)
	}
	// The bucket carries the project, because bucket names are global; the
	// service account carries the target, because its ID is per project.
	if len(n.Creates) != 3 || n.Creates[0].Name != "acme-gcp-prod-openwork-files-acme-prod-1234" || n.Creates[1].Name != n.Creates[0].Name || n.Creates[2].Name != "acme-gcp-prod-openwork-files" {
		t.Errorf("creates %+v", n.Creates)
	}
	other := gcsKeysRequest()
	other.Target.Name = "staging"
	if gcsBucketName(other, "files") == gcsBucketName(req, "files") || gcpServiceAccountID(other, "files") == gcpServiceAccountID(req, "files") {
		t.Error("two targets share a bucket or a service account")
	}
	long := gcsKeysRequest()
	long.Stack = "a" + strings.Repeat("b", 38)
	saID := regexp.MustCompile(`^[a-z]([-a-z0-9]{4,28})[a-z0-9]$`)
	if got := gcsBucketName(long, "files"); len(got) > 63 {
		t.Errorf("bucket name %q is %d characters", got, len(got))
	}
	for _, r := range []Request{req, long} {
		if got := gcpServiceAccountID(r, "files"); !saID.MatchString(got) {
			t.Errorf("service account ID %q is not one", got)
		}
	}

	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	checkNeedsGolden(t, "objectstorage-gcp-keys", files)
	main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	for _, want := range []string{
		`name = "acme-gcp-prod-openwork-files-acme-prod-1234"`,
		`location = "EUROPE-WEST1"`,
		`force_destroy = false`,
		`uniform_bucket_level_access = true`,
		`public_access_prevention = "enforced"`,
		`retention_duration_seconds = 2592000`,
		`enabled = false`,
		`type = "AbortIncompleteMultipartUpload"`,
		`account_id = "acme-gcp-prod-openwork-files"`,
		`for_each = toset(["roles/storage.legacyBucketReader", "roles/storage.objectUser"])`,
		`bucket = google_storage_bucket.files.name`,
		`member = google_service_account.files.member`,
		`endpoint = "https://storage.googleapis.com"`,
		`region = lower(google_storage_bucket.files.location)`,
		`user = google_service_account.files.email`,
		`"differently-stack" = "openwork"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	// The account reaches this bucket and nothing else, and its key is not
	// Terraform's to keep.
	for _, never := range []string{`google_storage_hmac_key`, `google_project_iam`, `roles/storage.admin`, `allUsers`, `allAuthenticatedUsers`, `google_org_policy`} {
		if strings.Contains(main, never) {
			t.Errorf("main.tf has %s", never)
		}
	}

	// A trial keeps nothing it deletes and may be deleted with what it holds.
	req.Profile = ProfileEvaluation
	req.Needs["files"] = Need{Type: ObjectStorage, Access: AccessKeys, Provider: ProviderManaged}
	_, files, err = e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	main = regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	if !strings.Contains(main, "retention_duration_seconds = 0") || !strings.Contains(main, "force_destroy = true") {
		t.Errorf("the evaluation bucket:\n%s", main)
	}

	c, err := findRecipeFor(ObjectStorage, "gcp", AccessKeys).connection(map[string]any{"bucket": "b", "region": "europe-west1", "endpoint": "https://storage.googleapis.com", "user": "u@p.iam.gserviceaccount.com"})
	if err != nil || c.API != APIS3 || c.Bucket != "b" || c.Region != "europe-west1" || c.AccessKeyUser != "u@p.iam.gserviceaccount.com" || c.Password != "" {
		t.Errorf("connection %+v, %v", c, err)
	}
	if _, err := findRecipeFor(ObjectStorage, "gcp", AccessKeys).connection(map[string]any{"bucket": "b", "region": "europe-west1"}); err == nil {
		t.Error("outputs without a service account should be refused")
	}
}

// backupDays is Cloud Storage's soft delete, which takes 0 or 7 to 90 days:
// a value S3 would take and Cloud Storage would not is refused at resolve,
// with the reason, before anything is planned.
func TestObjectStorageOnGoogleCloudTakesTheSoftDeleteCloudStorageHas(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	req := gcsBucketRequest()
	for days, want := range map[int]string{
		3:   "Cloud Storage keeps deleted objects for 7 to 90 days, or not at all",
		91:  "Use a whole number from 0 to 90",
		365: "Use a whole number from 0 to 90",
	} {
		req.Needs["files"] = Need{Type: ObjectStorage, Overrides: map[string]any{"backupDays": days}}
		if _, err := e.Resolve(req); err == nil || !strings.Contains(err.Error()+refusalFix(err), want) {
			t.Errorf("backupDays %d: %v", days, err)
		}
	}
	for _, days := range []int{0, 7, 90} {
		req.Needs["files"] = Need{Type: ObjectStorage, Overrides: map[string]any{"backupDays": days, "deletionProtection": false}}
		res, err := e.Resolve(req)
		if err != nil {
			t.Errorf("backupDays %d: %v", days, err)
			continue
		}
		if days == 0 && !strings.Contains(res.Needs[0].Summary, "no soft delete") {
			t.Errorf("summary %q", res.Needs[0].Summary)
		}
	}
	req.Needs["files"] = Need{Type: ObjectStorage, Overrides: map[string]any{"size": "small"}}
	if _, err := e.Resolve(req); err == nil || !strings.Contains(err.Error(), "not an override of objectStorage on gcp (overrides: backupDays, deletionProtection)") {
		t.Errorf("an override a bucket has not: %v", err)
	}
}

func refusalFix(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Fix
	}
	return ""
}

// diff plans the bucket and changes nothing; apply turns on the two APIs
// before the tool creates anything, and the outputs name the service
// account whose key apply then makes.
func TestObjectStoragePlanApplyAndOutputsOnGoogleCloud(t *testing.T) {
	dir := fake(t, "tofu", "gcloud")
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "google_storage_bucket.files", "mode": "managed", "type": "google_storage_bucket", "name": "files",
  "change": {"actions": ["create"], "before": null, "after": {"name": "acme-gcp-prod-openwork-files-acme-prod-1234"}}},
 {"address": "google_service_account.files", "mode": "managed", "type": "google_service_account", "name": "files",
  "change": {"actions": ["create"], "before": null, "after": {"account_id": "acme-gcp-prod-openwork-files"}}},
 {"address": "google_storage_bucket_iam_member.files[\"roles/storage.objectUser\"]", "mode": "managed", "type": "google_storage_bucket_iam_member", "name": "files",
  "change": {"actions": ["create"], "before": null, "after": {"bucket": "acme-gcp-prod-openwork-files-acme-prod-1234"}}}
]}`)
	put(t, dir, "outputs-after-apply.json", `{"differently_tool": {"value": "tofu"},
 "files": {"value": {"bucket": "acme-gcp-prod-openwork-files-acme-prod-1234", "region": "europe-west1", "endpoint": "https://storage.googleapis.com",
  "user": "acme-gcp-prod-openwork-files@acme-prod-1234.iam.gserviceaccount.com"}}}`)
	req := gcsKeysRequest()
	e := &Engine{CacheDir: t.TempDir()}
	ctx := t.Context()

	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 3 || !plan.Changes[0].Primary || plan.Changes[0].Type != "google_storage_bucket" || plan.Changes[0].Name != "acme-gcp-prod-openwork-files-acme-prod-1234" {
		t.Fatalf("plan %+v", plan.Changes)
	}
	for _, c := range plan.Changes {
		if c.Role != "files" {
			t.Errorf("%s is not the bucket's", c.Address)
		}
	}
	if !strings.Contains(strings.Join(plan.Irreversible, " "), "A bucket's name is taken worldwide") {
		t.Errorf("irreversible %q", plan.Irreversible)
	}
	if strings.Contains(calls(t, dir), "services enable") || strings.Contains(calls(t, dir), "hmac") {
		t.Error("a plan turned on an API or touched a key")
	}
	if err := e.Apply(ctx, req, plan); err != nil {
		t.Fatal(err)
	}
	log := calls(t, dir)
	enable := "gcloud services enable storage.googleapis.com iam.googleapis.com --quiet --project acme-prod-1234"
	if !strings.Contains(log, enable) || strings.Index(log, enable) > strings.Index(log, "tofu apply") {
		t.Errorf("no %q before the apply in:\n%s", enable, log)
	}
	out, err := e.Outputs(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if c := out["files"]; c.API != APIS3 || c.Endpoint != "https://storage.googleapis.com" || c.Region != "europe-west1" || c.AccessKeyUser != "acme-gcp-prod-openwork-files@acme-prod-1234.iam.gserviceaccount.com" {
		t.Errorf("connection %+v", c)
	}
}

// With identity, the stack's service account is no one need's: it is shown
// apart from the bucket, and the outputs name no user and no key.
func TestObjectStoragePlanAndOutputsOnGoogleCloudWithIdentity(t *testing.T) {
	dir := fake(t, "tofu", "gcloud")
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "google_storage_bucket.files", "mode": "managed", "type": "google_storage_bucket", "name": "files",
  "change": {"actions": ["create"], "before": null, "after": {"name": "acme-gcp-prod-openwork-files-acme-prod-1234"}}},
 {"address": "google_storage_bucket_iam_member.files[\"roles/storage.objectUser\"]", "mode": "managed", "type": "google_storage_bucket_iam_member", "name": "files",
  "change": {"actions": ["create"], "before": null, "after": {"bucket": "acme-gcp-prod-openwork-files-acme-prod-1234"}}},
 {"address": "google_service_account.differently_application", "mode": "managed", "type": "google_service_account", "name": "differently_application",
  "change": {"actions": ["create"], "before": null, "after": {"account_id": "dfy-app-3ab268b2e4a7"}}}
]}`)
	put(t, dir, "outputs-after-apply.json", `{"differently_tool": {"value": "tofu"},
 "files": {"value": {"bucket": "acme-gcp-prod-openwork-files-acme-prod-1234", "region": "europe-west1", "endpoint": "https://storage.googleapis.com"}}}`)
	req := gcsBucketRequest()
	e := &Engine{CacheDir: t.TempDir()}
	plan, err := e.Plan(t.Context(), req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for _, c := range plan.Changes {
		roles[c.Address] = c.Role
	}
	if roles["google_storage_bucket.files"] != "files" || roles["google_service_account.differently_application"] != "" {
		t.Errorf("roles %v", roles)
	}
	if err := e.Apply(t.Context(), req, plan); err != nil {
		t.Fatal(err)
	}
	out, err := e.Outputs(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if c := out["files"]; c.API != APIGCS || c.Bucket != "acme-gcp-prod-openwork-files-acme-prod-1234" || c.AccessKeyUser != "" {
		t.Errorf("connection %+v", c)
	}
}

// The HMAC key is made by gcloud and returned, never written: the keys the
// service account had are deactivated and deleted first, and the secret is
// in no command line, no error and no file of the cache.
func TestNewAccessKeyOnGoogleCloudReplacesTheOnesBefore(t *testing.T) {
	dir := fake(t, "gcloud")
	account := "acme-gcp-prod-openwork-files@acme-prod-1234.iam.gserviceaccount.com"
	put(t, dir, "out-storage-hmac-list", `[
 {"accessId": "GOOG1EOLDACTIVE0000000000", "state": "ACTIVE", "serviceAccountEmail": "`+account+`"},
 {"accessId": "GOOG1EOLDINACTIVE00000000", "state": "INACTIVE", "serviceAccountEmail": "`+account+`"},
 {"accessId": "GOOG1EOLDDELETED000000000", "state": "DELETED", "serviceAccountEmail": "`+account+`"}]`)
	put(t, dir, "out-storage-hmac-create", `{"kind": "storage#hmacKey", "metadata": {"accessId": "GOOG1ENEWKEY0000000000000", "state": "ACTIVE", "serviceAccountEmail": "`+account+`"}, "secret": "bGoa+NewSecret"}`)
	e := &Engine{CacheDir: t.TempDir()}
	req := gcsBucketRequest()

	ids, err := e.AccessKeys(t.Context(), req, account)
	if err != nil || strings.Join(ids, ",") != "GOOG1EOLDACTIVE0000000000" {
		t.Fatalf("active keys %v, %v", ids, err)
	}
	id, secret, err := e.NewAccessKey(t.Context(), req, account)
	if err != nil || id != "GOOG1ENEWKEY0000000000000" || secret != "bGoa+NewSecret" {
		t.Fatalf("new key %q, %v", id, err)
	}
	log := calls(t, dir)
	for _, want := range []string{
		"gcloud storage hmac list --service-account " + account + " --format json --project acme-prod-1234",
		"gcloud storage hmac update GOOG1EOLDACTIVE0000000000 --deactivate --project acme-prod-1234",
		"gcloud storage hmac delete GOOG1EOLDACTIVE0000000000 --project acme-prod-1234",
		"gcloud storage hmac delete GOOG1EOLDINACTIVE00000000 --project acme-prod-1234",
		"gcloud storage hmac create " + account + " --format json --project acme-prod-1234",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the calls lack %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "update GOOG1EOLDINACTIVE") || strings.Contains(log, "GOOG1EOLDDELETED") {
		t.Errorf("an inactive key was deactivated or a deleted one touched:\n%s", log)
	}
	if strings.Index(log, "hmac update GOOG1EOLDACTIVE") > strings.Index(log, "hmac delete GOOG1EOLDACTIVE") {
		t.Error("a key was deleted before it was deactivated")
	}
	if strings.Contains(log, "bGoa+NewSecret") {
		t.Error("the secret is in a command line")
	}
	noSecretInCache(t, e.CacheDir, "bGoa+NewSecret")

	// The form the API documents at the top level is read too.
	put(t, dir, "out-storage-hmac-create", `{"accessId": "GOOG1ETOPLEVEL00000000000", "secret": "bGoa+TopSecret"}`)
	if id, secret, err := e.NewAccessKey(t.Context(), req, account); err != nil || id != "GOOG1ETOPLEVEL00000000000" || secret != "bGoa+TopSecret" {
		t.Errorf("top-level key %q, %v", id, err)
	}

	// An answer that is not a key never repeats what it held.
	put(t, dir, "out-storage-hmac-create", `{"secret": "bGoa+HalfSecret"}`)
	if _, _, err := e.NewAccessKey(t.Context(), req, account); err == nil || strings.Contains(err.Error(), "bGoa+HalfSecret") {
		t.Errorf("err = %v", err)
	}
	// An access ID that is not one never becomes an argument.
	put(t, dir, "out-storage-hmac-list", `[{"accessId": "--impersonate-service-account=x", "state": "ACTIVE"}]`)
	if _, _, err := e.NewAccessKey(t.Context(), req, account); err == nil || strings.Contains(calls(t, dir), "--impersonate") {
		t.Errorf("a bad access ID: %v", err)
	}
	if _, err := e.AccessKeys(t.Context(), req, "--format=x"); err == nil {
		t.Error("a user that is not a service account was passed to gcloud")
	}
	put(t, dir, "out-storage-hmac-list", `[]`)
	put(t, dir, "fail-storage-hmac-create", "ERROR: (gcloud.storage.hmac.create) HTTPError 412: Request violates constraint 'constraints/storage.restrictAuthTypes'")
	if _, _, err := e.NewAccessKey(t.Context(), req, account); err == nil || !strings.Contains(refusalFix(err), "SERVICE_ACCOUNT_HMAC_SIGNED_REQUESTS") {
		t.Errorf("an organization that forbids HMAC keys: %v", err)
	}
	put(t, dir, "fail-storage-hmac-list", "ERROR: (gcloud.storage.hmac.list) You do not currently have an active account selected.")
	if _, err := e.AccessKeys(t.Context(), req, account); err == nil || !strings.Contains(refusalFix(err), "gcloud auth login") {
		t.Errorf("signed out: %v", err)
	}
}

// Azure has no managed bucket to make a key for.
func TestNewAccessKeyOnAzureIsRefused(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	if _, _, err := e.NewAccessKey(t.Context(), azureRequest(), "u"); err == nil {
		t.Error("a key was made on Azure")
	}
}

// The updater in the cluster makes no bucket key on any cloud: the new
// secret would have nowhere to go but the Secret a person's apply writes.
// On Google Cloud it is given no role for the bucket at all, because listing
// a service account's HMAC keys is a permission on the whole project.
func TestTheUpdaterInTheClusterMakesNoBucketKey(t *testing.T) {
	for user, req := range map[string]Request{
		"acme-prod-openwork-files": request(),
		"acme-gcp-prod-openwork-files@acme-prod-1234.iam.gserviceaccount.com": gcsBucketRequest(),
	} {
		dir := fake(t, "aws", "gcloud")
		e := &Engine{CacheDir: t.TempDir(), InCluster: true}
		r := refusal(t, func() error { _, _, err := e.NewAccessKey(t.Context(), req, user); return err }(), "the updater in the cluster makes none")
		if !strings.Contains(r.Fix, "differently apply") {
			t.Errorf("%s: fix %q", req.Target.Cloud, r.Fix)
		}
		if log := calls(t, dir); log != "" {
			t.Errorf("%s: the updater ran\n%s", req.Target.Cloud, log)
		}
	}

	req := withUpdater(gcsKeysRequest())
	e := &Engine{CacheDir: t.TempDir()}
	if why := e.UpdaterRefusal(req); !strings.Contains(why, "needs.files is Cloud Storage") || !strings.Contains(why, "storage.hmacKeys.list on the whole project") {
		t.Errorf("a Cloud Storage bucket reached with keys: %q", why)
	}
	if _, _, err := e.RenderUpdater(req); err == nil {
		t.Error("an updater identity was rendered for a Cloud Storage bucket reached with keys")
	}

	// With identity there is no key to check, and the updater is given
	// nothing for the bucket beyond reading the needs' state.
	req = withUpdater(gcsBucketRequest())
	if why := e.UpdaterRefusal(req); why != "" {
		t.Errorf("a Cloud Storage bucket reached with identity: %q", why)
	}
	_, files, err := e.RenderUpdater(req)
	if err != nil {
		t.Fatal(err)
	}
	main := string(files[mainFile])
	if strings.Contains(main, "google_project_iam_custom_role") || strings.Contains(main, "storage.hmacKeys") || !strings.Contains(main, "files: nothing, the application reaches it as its own service account") {
		t.Errorf("the updater's identity for a bucket reached with identity:\n%s", main)
	}
}

// The access key is made by the AWS CLI and returned, never written.
func TestNewAccessKeyReplacesTheOnesBefore(t *testing.T) {
	dir := fake(t, "aws")
	put(t, dir, "access-keys", `{"AccessKeyMetadata":[{"AccessKeyId":"AKIAOLD1","Status":"Active"},{"AccessKeyId":"AKIAOLD2","Status":"Inactive"}]}`)
	put(t, dir, "new-access-key", `{"AccessKey":{"UserName":"u","AccessKeyId":"AKIANEW","SecretAccessKey":"wJalrNewSecret","Status":"Active"}}`)
	e := &Engine{CacheDir: t.TempDir()}
	req := bucketRequest()
	req.Target.CLIProfile = "acme"

	ids, err := e.AccessKeys(t.Context(), req, "acme-prod-openwork-files")
	if err != nil || strings.Join(ids, ",") != "AKIAOLD1" {
		t.Fatalf("active keys %v, %v", ids, err)
	}
	id, secret, err := e.NewAccessKey(t.Context(), req, "acme-prod-openwork-files")
	if err != nil || id != "AKIANEW" || secret != "wJalrNewSecret" {
		t.Fatalf("new key %q, %v", id, err)
	}
	log := calls(t, dir)
	for _, want := range []string{
		"aws iam delete-access-key --user-name acme-prod-openwork-files --access-key-id AKIAOLD1 --region eu-west-1 --profile acme",
		"aws iam delete-access-key --user-name acme-prod-openwork-files --access-key-id AKIAOLD2",
		"aws iam create-access-key --user-name acme-prod-openwork-files --output json",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the calls lack %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "wJalrNewSecret") {
		t.Error("the secret key is in a command line")
	}

	// An answer that is not a key never repeats what it held.
	put(t, dir, "new-access-key", `{"AccessKey":{"SecretAccessKey":"wJalrHalf"}}`)
	if _, _, err := e.NewAccessKey(t.Context(), req, "acme-prod-openwork-files"); err == nil || strings.Contains(err.Error(), "wJalrHalf") {
		t.Errorf("err = %v", err)
	}
	put(t, dir, "fail-iam-create-access-key", "An error occurred (ExpiredToken) when calling the CreateAccessKey operation")
	if _, _, err := e.NewAccessKey(t.Context(), req, "acme-prod-openwork-files"); err == nil || !strings.Contains(err.Error(), "aws sso login --profile acme") {
		t.Errorf("signed out: %v", err)
	}
}
