package needs

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/buckets"
	"github.com/different-ai/differently/internal/platform"
)

func bucketRequest() Request {
	req := request()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage}}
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

	// With no service account to take it, there is no stack identity.
	if strings.Contains(main, "aws_iam_role") {
		t.Errorf("a stack identity was made with nothing to take it:\n%s", main)
	}

	// A trial keeps no old versions and may be deleted with what it holds.
	req.Profile = ProfileEvaluation
	req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged}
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
	req.Needs["files"] = Need{Type: ObjectStorage, Overrides: map[string]any{"backupDays": 0, "deletionProtection": false}}
	res, err := e.Resolve(req)
	if err != nil || !strings.Contains(res.Needs[0].Summary, "no old versions") {
		t.Fatalf("resolve: %v %+v", err, res)
	}
	req.Needs["files"] = Need{Type: ObjectStorage, Overrides: map[string]any{"size": "small"}}
	if _, err := e.Resolve(req); err == nil || !strings.Contains(err.Error(), "not an override of objectStorage on aws (overrides: backupDays, deletionProtection)") {
		t.Errorf("an override a bucket has not: %v", err)
	}
}

// When the chart names a service account, the bucket on AWS is also granted
// to the stack identity: an IAM role only that service account in that
// cluster takes, through EKS Pod Identity, with the same policy as the
// user. The user and its key are made all the same: the application is
// handed S3 credentials on every cloud.
func TestObjectStorageOnAWSGrantsTheStackIdentity(t *testing.T) {
	req := bucketRequest()
	req.Application = &Workload{Namespace: "openwork", ServiceAccount: "openwork", Cluster: "differently"}
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	if c := res.Needs[0].Creates; c[len(c)-1].Type != "aws_iam_role" || c[len(c)-1].Name != "acme-prod-openwork-app" {
		t.Errorf("creates %+v", c)
	}
	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	checkNeedsGolden(t, "objectstorage-aws-application", files)
	main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	for _, want := range []string{
		`resource "aws_iam_user" "files"`,
		`resource "aws_iam_role" "differently_application"`,
		`name = "acme-prod-openwork-app"`,
		`"Service": "pods.eks.amazonaws.com"`,
		`"aws:SourceArn": "arn:aws:eks:eu-west-1:123456789012:cluster/differently"`,
		`"aws:RequestTag/kubernetes-namespace": "openwork"`,
		`"aws:RequestTag/kubernetes-service-account": "openwork"`,
		`resource "aws_eks_pod_identity_association" "differently_application"`,
		`resource "aws_iam_role_policy" "files"`,
		`role = aws_iam_role.differently_application.id`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	if strings.Count(main, `Resource = "${aws_s3_bucket.files.arn}/*"`) != 2 {
		t.Errorf("the user and the role do not have the same policy:\n%s", main)
	}
	id, ok, err := e.StackIdentity(req)
	if err != nil || !ok || id.Name != "arn:aws:iam::123456789012:role/acme-prod-openwork-app" || len(id.Annotations) != 0 || id.Product != "EKS Pod Identity" {
		t.Errorf("identity %+v, %v, %v", id, ok, err)
	}
	// A cluster the files could not name exactly is refused.
	req.Application = &Workload{Namespace: "openwork", ServiceAccount: "openwork"}
	if _, _, err := e.Render(req); err == nil {
		t.Error("rendered a stack identity with no cluster")
	}
}

// azureBucketRequest is a managed bucket on an Azure cluster whose OIDC
// issuer is known, so its S3 gateway can take the stack identity.
func azureBucketRequest() Request {
	req := azureRequest()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage}}
	req.Gateway = &Workload{Namespace: "openwork", Issuer: "https://westeurope.oic.prod-aks.azure.com/11111111-2222-3333-4444-555555555555/66666666-7777-8888-9999-000000000000/"}
	return req
}

// A managed bucket on Azure is a storage account and a container that take
// no key and have no public address, reached through a private endpoint as
// the stack identity, which has Storage Blob Data Contributor on that
// container only. On a cluster the stack identity is federated to the S3
// gateway's service account, one credential at a time; the application's
// service account is not, as the command line names none for a chart that
// speaks S3 only. The evaluation profile's container and a bucket you have
// are unaffected.
func TestObjectStorageOnAzureIsAStorageAccountReachedAsTheStackIdentity(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	req := azureBucketRequest()
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	n := res.Needs[0]
	if n.Product != "Azure Blob Storage" || n.Summary != "Azure Blob Storage container, private, encrypted, deleted and old versions kept 30 days, zone-redundant, reached as the stack identity" {
		t.Errorf("product %q, summary %q", n.Product, n.Summary)
	}
	account := azureStorageAccountName(req, "files")
	if !regexp.MustCompile(`^[a-z0-9]{24}$`).MatchString(account) || !strings.HasPrefix(account, "openworkfile") {
		t.Errorf("storage account name %q", account)
	}
	other := azureBucketRequest()
	other.Target.Name = "staging"
	if azureStorageAccountName(other, "files") == account {
		t.Error("two targets share a storage account")
	}
	for role, want := range map[string]string{"files": "files", "f": "f-files", "Media_Files": "media-files", "a--b": "a-b"} {
		if got := azureContainerName(role); got != want {
			t.Errorf("container of %q = %q, want %q", role, got, want)
		}
	}
	if !res.GrantsToStack("azure") || !res.StackIdentityOnCluster("azure", false) {
		t.Error("an Azure bucket does not grant to the stack identity")
	}
	if _, ok, err := e.StackIdentity(req); ok || err != nil {
		t.Errorf("the application's service account takes the stack identity on Azure: %v", err)
	}

	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	checkNeedsGolden(t, "objectstorage-azure-production", files)
	main := strings.Join(strings.Fields(string(files[mainFile])), " ")
	for _, want := range []string{
		"shared_access_key_enabled = false",
		"public_network_access_enabled = false",
		"default_to_oauth_authentication = true",
		"data_plane_available = false",
		`account_replication_type = "ZRS"`,
		`storage_account_id = azurerm_storage_account.files.id`,
		`scope = azurerm_storage_container.files.id role_definition_name = "Storage Blob Data Contributor" principal_id = azurerm_user_assigned_identity.differently_application.principal_id`,
		`subresource_names = ["blob"]`,
		`name = "privatelink.blob.core.windows.net"`,
		`resource "azurerm_federated_identity_credential" "gateway_files" { name = "gateway-files"`,
		`subject = "system:serviceaccount:openwork:openwork-files"`,
		`lock_level = "CanNotDelete"`,
		`output "stack_identity"`,
		`account_url = azurerm_storage_account.files.primary_blob_endpoint`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("the files lack %s:\n%s", want, files[mainFile])
		}
	}
	for _, refused := range []string{"system:serviceaccount:openwork:openwork\"", "primary_access_key", "connection_string", "sas", "azurerm_storage_account_network_rules"} {
		if strings.Contains(main, refused) {
			t.Errorf("the files hold %s:\n%s", refused, files[mainFile])
		}
	}

	// Two buckets: Azure writes one credential of an identity at a time.
	two := azureBucketRequest()
	two.Needs["media"] = Need{Type: ObjectStorage}
	_, files, err = e.Render(two)
	if err != nil {
		t.Fatal(err)
	}
	if main := strings.Join(strings.Fields(string(files[mainFile])), " "); !strings.Contains(main, `subject = "system:serviceaccount:openwork:openwork-media" depends_on = [azurerm_federated_identity_credential.gateway_files]`) {
		t.Errorf("the second credential does not wait for the first:\n%s", files[mainFile])
	}
	// They share one private DNS zone, the target's when it has one.
	if main := string(files[mainFile]); strings.Count(main, `resource "azurerm_private_dns_zone" `) != 1 || !strings.Contains(main, "private_dns_zone_ids = [azurerm_private_dns_zone.files.id]") || strings.Contains(main, "azurerm_private_dns_zone.media") {
		t.Errorf("two buckets do not share one zone:\n%s", main)
	}
	zone := "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/differently/providers/Microsoft.Network/privateDnsZones/privatelink.blob.core.windows.net"
	two.Network.PrivateDNSZones = map[string]string{"privatelink.blob.core.windows.net": zone}
	_, files, err = e.Render(two)
	if main := string(files[mainFile]); err != nil || strings.Contains(main, `resource "azurerm_private_dns_zone"`) || strings.Count(main, `private_dns_zone_ids = ["`+zone+`"]`) != 2 {
		t.Errorf("the target's zone is not used: %v\n%s", err, main)
	}

	// A cluster whose issuer is not known cannot run the gateway.
	none := azureBucketRequest()
	none.Gateway = nil
	if _, _, err := e.Render(none); !strings.Contains(refusalFix(err), "--enable-oidc-issuer --enable-workload-identity") {
		t.Errorf("no issuer: %v", err)
	}
	// Whoever may assign no role cannot give the stack identity its role.
	runner := azureBucketRequest()
	runner.SecretsRoleHeld = true
	refusal(t, func() error { _, _, err := e.Render(runner); return err }(), "may assign no role")

	// On Container Apps the identity is attached: no credential, and the
	// role and the outputs are the same.
	attached := azureBucketRequest()
	attached.Gateway = nil
	attached.Platform = platform.ContainerApps
	_, files, err = e.Render(attached)
	if err != nil {
		t.Fatal(err)
	}
	if main := string(files[mainFile]); strings.Contains(main, "azurerm_federated_identity_credential") || !strings.Contains(main, `role_definition_name = "Storage Blob Data Contributor"`) || !strings.Contains(main, `output "stack_identity"`) {
		t.Errorf("a bucket on Container Apps:\n%s", main)
	}
	attached.Gateway = &Workload{Namespace: "openwork", Issuer: req.Gateway.Issuer}
	if _, _, err := e.Render(attached); err == nil {
		t.Error("a gateway on a cluster was federated for a stack on Container Apps")
	}

	// The outputs give the account and its container, and no key.
	c, err := findRecipe(ObjectStorage, "azure").connection(map[string]any{"account": account, "container": "files", "account_url": "https://" + account + ".blob.core.windows.net/"})
	if err != nil || c.Bucket != "files" || c.Account != account || c.AccountURL != "https://"+account+".blob.core.windows.net/" || c.AccessKeyUser != "" {
		t.Errorf("connection %+v, %v", c, err)
	}

	// backupDays is soft delete: 0 to 365.
	req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged, Overrides: map[string]any{"backupDays": 400}}
	if _, err := e.Resolve(req); err == nil {
		t.Error("400 days of soft delete were taken")
	}
	req.Profile = ProfileEvaluation
	req.Needs["files"] = Need{Type: ObjectStorage}
	if res, err := e.Resolve(req); err != nil || res.Needs[0].Provider != ProviderContainer {
		t.Errorf("evaluation on Azure: %v %+v", err, res)
	}
	req.Profile = ProfileProduction
	req.Needs["files"] = Need{Type: ObjectStorage, Existing: "env:FILES"}
	if _, err := e.Resolve(req); err != nil {
		t.Errorf("existing on Azure: %v", err)
	}
}

// How the application reaches a managed bucket on Azure: through the S3
// gateway on a cluster, whatever the chart speaks, with the reason diff
// shows; natively where the platform attaches the stack identity and the
// chart speaks Azure Blob Storage. The gateway's spec is what both a
// cluster and a container service run, and its key is the platform's.
func TestABucketOnAzureIsReachedNativelyOrThroughTheGateway(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	req := azureBucketRequest()
	req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged}
	account := azureStorageAccountName(req, "files")

	path, ok := e.BucketPath(req, "files")
	if !ok || path.API != APIS3 || path.Why != "gateway: the chart speaks S3 only" || path.Gateway == nil {
		t.Fatalf("an S3 chart on a cluster: %+v %v", path, ok)
	}
	g := *path.Gateway
	env := map[string]string{}
	for _, v := range g.Env {
		env[v.Name] = v.Value
	}
	if g.Name != "openwork-files" || g.Image != buckets.GatewayImage || strings.Join(g.Args, " ") != "--health /health azure" || g.Port != 7070 || g.HealthPath != "/health" ||
		g.Bucket != "files" || g.Region != "us-east-1" || !g.PathStyle || g.SecretKeyEnv != "ROOT_SECRET_KEY" ||
		env["ROOT_ACCESS_KEY"] != "openwork-files" || env["AZ_ACCOUNT_NAME"] != account || env["AZ_ENDPOINT"] != "https://"+account+".blob.core.windows.net/" || len(env) != 3 {
		t.Errorf("the gateway: %+v", g)
	}
	if g.Name != GatewayAccount(req.Stack, "files") {
		t.Errorf("the gateway is %s and its federated service account %s", g.Name, GatewayAccount(req.Stack, "files"))
	}

	req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged, APIs: []string{APIS3, APIAzureBlob}}
	if path, _ := e.BucketPath(req, "files"); path.Gateway == nil || path.API != APIS3 || path.Why != "gateway: the chart's pods don't take the identity" {
		t.Errorf("an Azure Blob chart on a cluster: %+v", path)
	}
	// The command line names the application's service account only when
	// every pod of the chart runs as it with Entra Workload ID's label.
	req.Application = &Workload{Namespace: "openwork", ServiceAccount: "openwork", Issuer: req.Gateway.Issuer}
	if path, _ := e.BucketPath(req, "files"); path.Gateway != nil || path.API != APIAzureBlob || path.Why != "native Azure Blob" {
		t.Errorf("an Azure Blob chart whose pods take the identity on a cluster: %+v", path)
	}
	req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged}
	if path, _ := e.BucketPath(req, "files"); path.Gateway == nil || path.Why != "gateway: the chart speaks S3 only" {
		t.Errorf("an S3 chart whose pods take the identity on a cluster: %+v", path)
	}
	req.Application = nil

	apps := azureRequest()
	apps.Platform = platform.ContainerApps
	apps.Needs = map[string]Need{"files": {Type: ObjectStorage, Provider: ProviderManaged, APIs: []string{APIS3, APIAzureBlob}}}
	if path, _ := e.BucketPath(apps, "files"); path.Gateway != nil || path.API != APIAzureBlob || path.Why != "native Azure Blob" {
		t.Errorf("an Azure Blob chart on Container Apps: %+v", path)
	}
	apps.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged}
	if path, _ := e.BucketPath(apps, "files"); path.Gateway == nil || path.API != APIS3 {
		t.Errorf("an S3 chart on Container Apps: %+v", path)
	}

	// Anything else is not a bucket on Azure.
	for name, other := range map[string]Request{"aws": request(), "gcp": gcsBucketRequest()} {
		other.Needs = map[string]Need{"files": {Type: ObjectStorage, Provider: ProviderManaged}}
		if _, ok := e.BucketPath(other, "files"); ok {
			t.Errorf("%s has a bucket path", name)
		}
	}
	if _, ok := e.BucketPath(req, "database"); ok {
		t.Error("a need the stack does not have has a bucket path")
	}
}

// On an AKS cluster whose chart speaks Azure Blob and whose pods all take
// Entra Workload ID, the stack identity is federated to the application's
// service account, the identity's client ID comes back as an output for
// that account to name, and no gateway is federated for that bucket. A
// second bucket the chart reads over S3 keeps its gateway, whose credential
// waits for the application's: Azure writes one credential of an identity
// at a time.
func TestABucketOnAKSIsNativeWhenThePodsTakeTheIdentity(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	req := azureBucketRequest()
	req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged, APIs: []string{APIS3, APIAzureBlob}}
	req.Application = &Workload{Namespace: "openwork", ServiceAccount: "openwork", Issuer: req.Gateway.Issuer}

	id, ok, err := e.StackIdentity(req)
	if err != nil || !ok || id.Made || id.Product != "Microsoft Entra Workload ID" || id.PodLabels["azure.workload.identity/use"] != "true" || len(id.Annotations) != 0 {
		t.Fatalf("the application's identity: %+v %v %v", id, ok, err)
	}
	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	main := strings.Join(strings.Fields(string(files[mainFile])), " ")
	for _, want := range []string{
		`resource "azurerm_federated_identity_credential" "differently_application" { name = "kubernetes"`,
		`subject = "system:serviceaccount:openwork:openwork"`,
		`role_definition_name = "Storage Blob Data Contributor" principal_id = azurerm_user_assigned_identity.differently_application.principal_id`,
		`output "stack_identity"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("the files lack %s:\n%s", want, files[mainFile])
		}
	}
	if strings.Contains(main, "gateway_files") || strings.Contains(main, "openwork-files") {
		t.Errorf("a native bucket's gateway is federated:\n%s", files[mainFile])
	}

	req.Needs["media"] = Need{Type: ObjectStorage}
	_, files, err = e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	main = strings.Join(strings.Fields(string(files[mainFile])), " ")
	if !strings.Contains(main, `resource "azurerm_federated_identity_credential" "gateway_media" { name = "gateway-media"`) ||
		!strings.Contains(main, `subject = "system:serviceaccount:openwork:openwork-media" depends_on = [azurerm_federated_identity_credential.differently_application]`) ||
		strings.Contains(main, "gateway_files") {
		t.Errorf("the S3 bucket's gateway is not federated after the application:\n%s", files[mainFile])
	}

	// Without the application named, every bucket keeps its gateway.
	req.Application = nil
	if _, ok, _ := e.StackIdentity(req); ok {
		t.Error("the application takes the identity with no service account named")
	}
	if path, _ := e.BucketPath(req, "files"); path.Gateway == nil {
		t.Errorf("an Azure Blob chart is native with no service account named: %+v", path)
	}
}

// gcsBucketRequest is a bucket on Google Cloud for an application that runs
// as the Kubernetes service account openwork/openwork.
func gcsBucketRequest() Request {
	req := gcpRequest()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage}}
	req.Application = &Workload{Namespace: "openwork", ServiceAccount: "openwork", Pool: "acme-prod-1234.svc.id.goog"}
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

// The bucket is granted to the stack identity, the stack's one Google
// service account, which holds the HMAC key apply makes and which only the
// application's Kubernetes service account may act as.
func TestRenderObjectStorageOnGoogleCloud(t *testing.T) {
	req := gcsBucketRequest()
	e := &Engine{CacheDir: t.TempDir()}
	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	n := res.Needs[0]
	if n.Product != "Cloud Storage" || n.Summary != "Cloud Storage bucket, private, encrypted, deleted objects kept 30 days, reached over S3 with the stack identity's HMAC key" {
		t.Errorf("product %q, summary %q", n.Product, n.Summary)
	}
	// The bucket carries the project, because bucket names are global.
	if len(n.Creates) != 3 || n.Creates[0].Name != "acme-gcp-prod-openwork-files-acme-prod-1234" || n.Creates[1].Name != n.Creates[0].Name ||
		n.Creates[2].Type != "google_service_account" || n.Creates[2].Name != stackAccount(req) {
		t.Errorf("creates %+v", n.Creates)
	}
	if id := stackAccount(req); !regexp.MustCompile(`^[a-z][-a-z0-9]{4,28}[a-z0-9]$`).MatchString(id) {
		t.Errorf("the service account ID %q is not one", id)
	}
	other := gcsBucketRequest()
	other.Target.Name = "staging"
	if stackAccount(other) == stackAccount(req) || gcsBucketName(other, "files") == gcsBucketName(req, "files") {
		t.Error("two targets share a bucket or the stack identity")
	}
	long := gcsBucketRequest()
	long.Stack = "a" + strings.Repeat("b", 38)
	if got := gcsBucketName(long, "files"); len(got) > 63 {
		t.Errorf("bucket name %q is %d characters", got, len(got))
	}

	_, files, err := e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	checkNeedsGolden(t, "objectstorage-gcp-production", files)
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
		`for_each = toset(["roles/storage.legacyBucketReader", "roles/storage.objectUser"])`,
		`bucket = google_storage_bucket.files.name`,
		`member = google_service_account.differently_application.member`,
		`account_id = "` + stackAccount(req) + `"`,
		`role = "roles/iam.workloadIdentityUser"`,
		`member = "serviceAccount:acme-prod-1234.svc.id.goog[openwork/openwork]"`,
		`endpoint = "https://storage.googleapis.com"`,
		`region = lower(google_storage_bucket.files.location)`,
		`user = google_service_account.differently_application.email`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	// The key is not Terraform's to keep, and nothing reaches beyond the
	// bucket.
	for _, never := range []string{`google_storage_hmac_key`, `google_service_account_key`, `google_project_iam`, `roles/storage.admin`, `allUsers`, `allAuthenticatedUsers`, `google_org_policy`, `serviceAccountTokenCreator`} {
		if strings.Contains(main, never) {
			t.Errorf("main.tf has %s", never)
		}
	}
	// Two buckets share the one account and its one key.
	two := gcsBucketRequest()
	two.Needs["media"] = Need{Type: ObjectStorage}
	_, files, err = e.Render(two)
	if err != nil {
		t.Fatal(err)
	}
	if main := regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " ="); strings.Count(main, `resource "google_service_account"`) != 1 ||
		strings.Count(main, `resource "google_storage_bucket_iam_member"`) != 2 ||
		strings.Count(main, "member = google_service_account.differently_application.member") != 2 ||
		strings.Count(main, "user = google_service_account.differently_application.email") != 2 {
		t.Errorf("two buckets:\n%s", main)
	}

	// The application's Kubernetes service account carries the annotation
	// that lets it act as the account.
	id, ok, err := e.StackIdentity(req)
	if err != nil || !ok || id.Annotations["iam.gke.io/gcp-service-account"] != stackAccountEmail(req) || id.Product != "Workload Identity Federation for GKE" {
		t.Errorf("identity %+v, %v, %v", id, ok, err)
	}
	// With no service account named, the stack identity still holds the
	// key, and is federated to nothing.
	alone := gcsBucketRequest()
	alone.Application = nil
	if _, ok, err := e.StackIdentity(alone); ok || err != nil {
		t.Errorf("a stack identity to take with no service account: %v", err)
	}
	_, files, err = e.Render(alone)
	if err != nil {
		t.Fatal(err)
	}
	if main := string(files[mainFile]); !strings.Contains(main, `resource "google_service_account" "differently_application"`) || strings.Contains(main, "workloadIdentityUser") {
		t.Errorf("without a service account:\n%s", main)
	}
	// The service account must be named exactly before anything is rendered.
	for name, a := range map[string]*Workload{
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

	// A trial keeps nothing it deletes and may be deleted with what it holds.
	req.Profile = ProfileEvaluation
	req.Needs["files"] = Need{Type: ObjectStorage, Provider: ProviderManaged}
	_, files, err = e.Render(req)
	if err != nil {
		t.Fatal(err)
	}
	main = regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
	if !strings.Contains(main, "retention_duration_seconds = 0") || !strings.Contains(main, "force_destroy = true") {
		t.Errorf("the evaluation bucket:\n%s", main)
	}

	c, err := findRecipe(ObjectStorage, "gcp").connection(map[string]any{"bucket": "b", "region": "europe-west1", "endpoint": "https://storage.googleapis.com", "user": "u@p.iam.gserviceaccount.com"})
	if err != nil || c.Bucket != "b" || c.Region != "europe-west1" || c.AccessKeyUser != "u@p.iam.gserviceaccount.com" || c.Password != "" {
		t.Errorf("connection %+v, %v", c, err)
	}
	if _, err := findRecipe(ObjectStorage, "gcp").connection(map[string]any{"bucket": "b", "region": "europe-west1"}); err == nil {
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
// before the tool creates anything, and the outputs name the stack
// identity, whose key apply then makes. The stack identity is no one
// need's: it is shown apart from the bucket.
func TestObjectStoragePlanApplyAndOutputsOnGoogleCloud(t *testing.T) {
	dir := fake(t, "tofu", "gcloud")
	req := gcsBucketRequest()
	email := stackAccountEmail(req)
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "google_storage_bucket.files", "mode": "managed", "type": "google_storage_bucket", "name": "files",
  "change": {"actions": ["create"], "before": null, "after": {"name": "acme-gcp-prod-openwork-files-acme-prod-1234"}}},
 {"address": "google_storage_bucket_iam_member.files[\"roles/storage.objectUser\"]", "mode": "managed", "type": "google_storage_bucket_iam_member", "name": "files",
  "change": {"actions": ["create"], "before": null, "after": {"bucket": "acme-gcp-prod-openwork-files-acme-prod-1234"}}},
 {"address": "google_service_account.differently_application", "mode": "managed", "type": "google_service_account", "name": "differently_application",
  "change": {"actions": ["create"], "before": null, "after": {"account_id": "`+stackAccount(req)+`"}}}
]}`)
	put(t, dir, "outputs-after-apply.json", `{"differently_tool": {"value": "tofu"},
 "files": {"value": {"bucket": "acme-gcp-prod-openwork-files-acme-prod-1234", "region": "europe-west1", "endpoint": "https://storage.googleapis.com", "user": "`+email+`"}}}`)
	e := &Engine{CacheDir: t.TempDir()}
	ctx := t.Context()

	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 3 {
		t.Fatalf("plan %+v", plan.Changes)
	}
	roles := map[string]string{}
	for _, c := range plan.Changes {
		roles[c.Address] = c.Role
		if c.Primary != (c.Type == "google_storage_bucket") || c.Primary && c.Name != "acme-gcp-prod-openwork-files-acme-prod-1234" {
			t.Errorf("change %+v", c)
		}
	}
	if roles["google_storage_bucket.files"] != "files" || roles["google_service_account.differently_application"] != "" {
		t.Errorf("roles %v", roles)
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
	if c := out["files"]; c.Endpoint != "https://storage.googleapis.com" || c.Region != "europe-west1" || c.Bucket != "acme-gcp-prod-openwork-files-acme-prod-1234" || c.AccessKeyUser != email {
		t.Errorf("connection %+v", c)
	}
}

// The HMAC key is made by gcloud and returned, never written, and the keys
// the service account had stay: RetireAccessKeys, which apply calls once the
// services run with the new key, deactivates and deletes them, never the one
// kept. Only at the limit of ten keys is one deleted first, an inactive one
// or else the oldest. The secret is in no command line, no error and no file
// of the cache.
func TestNewAccessKeyOnGoogleCloudIsMadeBeforeTheOnesBeforeGo(t *testing.T) {
	dir := fake(t, "gcloud")
	req := gcsBucketRequest()
	account := stackAccountEmail(req)
	before := `
 {"accessId": "GOOG1EOLDACTIVE0000000000", "state": "ACTIVE", "serviceAccountEmail": "` + account + `"},
 {"accessId": "GOOG1EOLDINACTIVE00000000", "state": "INACTIVE", "serviceAccountEmail": "` + account + `"},
 {"accessId": "GOOG1EOLDDELETED000000000", "state": "DELETED", "serviceAccountEmail": "` + account + `"}`
	put(t, dir, "out-storage-hmac-list", "["+before+"]")
	put(t, dir, "out-storage-hmac-create", `{"kind": "storage#hmacKey", "metadata": {"accessId": "GOOG1ENEWKEY0000000000000", "state": "ACTIVE", "serviceAccountEmail": "`+account+`"}, "secret": "bGoa+NewSecret"}`)
	e := &Engine{CacheDir: t.TempDir()}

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
		"gcloud storage hmac create " + account + " --format json --project acme-prod-1234",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the calls lack %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "hmac update") || strings.Contains(log, "hmac delete") {
		t.Errorf("a key was deleted before the new one was in use:\n%s", log)
	}
	if strings.Contains(log, "bGoa+NewSecret") {
		t.Error("the secret is in a command line")
	}
	noSecretInCache(t, e.CacheDir, "bGoa+NewSecret")

	// The new key is in use: the others go, an active one deactivated
	// first, and the deleted one and the kept one are not touched.
	put(t, dir, "out-storage-hmac-list", "["+before+`,
 {"accessId": "GOOG1ENEWKEY0000000000000", "state": "ACTIVE", "serviceAccountEmail": "`+account+`"}]`)
	put(t, dir, "log", "")
	gone, err := e.RetireAccessKeys(t.Context(), req, account, "GOOG1ENEWKEY0000000000000")
	if err != nil || strings.Join(gone, ",") != "GOOG1EOLDACTIVE0000000000,GOOG1EOLDINACTIVE00000000" {
		t.Fatalf("retired %v, %v", gone, err)
	}
	log = calls(t, dir)
	for _, want := range []string{
		"gcloud storage hmac update GOOG1EOLDACTIVE0000000000 --deactivate --project acme-prod-1234",
		"gcloud storage hmac delete GOOG1EOLDACTIVE0000000000 --project acme-prod-1234",
		"gcloud storage hmac delete GOOG1EOLDINACTIVE00000000 --project acme-prod-1234",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the calls lack %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "update GOOG1EOLDINACTIVE") || strings.Contains(log, "GOOG1EOLDDELETED") || strings.Contains(log, "GOOG1ENEWKEY") {
		t.Errorf("an inactive key was deactivated, or the deleted or the kept one touched:\n%s", log)
	}
	if strings.Index(log, "hmac update GOOG1EOLDACTIVE") > strings.Index(log, "hmac delete GOOG1EOLDACTIVE") {
		t.Error("a key was deleted before it was deactivated")
	}

	// A key to keep that is not an active one of the account's deletes
	// nothing: the stack would be left with none.
	for _, keep := range []string{"GOOG1EELSEWHERE0000000000", "GOOG1EOLDINACTIVE00000000"} {
		put(t, dir, "log", "")
		if _, err := e.RetireAccessKeys(t.Context(), req, account, keep); err == nil || strings.Contains(calls(t, dir), "hmac delete") {
			t.Errorf("keeping %s: %v\n%s", keep, err, calls(t, dir))
		}
	}

	// At the limit of ten keys, one is deleted before the new one is made:
	// an inactive one, or else the oldest.
	full := func(inactive int) string {
		var keys []string
		for i := range 10 {
			state, day := "ACTIVE", 20-i
			if i == inactive {
				state = "INACTIVE"
			}
			keys = append(keys, fmt.Sprintf(`{"accessId": "GOOG1EFULL%015d", "state": %q, "timeCreated": "2026-11-%02dT10:00:00.000Z"}`, i, state, day))
		}
		return "[" + strings.Join(keys, ",") + "]"
	}
	for _, c := range []struct {
		inactive int
		deleted  string
		update   bool
	}{{inactive: 3, deleted: "GOOG1EFULL000000000000003"}, {inactive: -1, deleted: "GOOG1EFULL000000000000009", update: true}} {
		put(t, dir, "out-storage-hmac-list", full(c.inactive))
		put(t, dir, "log", "")
		if _, _, err := e.NewAccessKey(t.Context(), req, account); err != nil {
			t.Fatal(err)
		}
		log := calls(t, dir)
		if strings.Count(log, "hmac delete") != 1 || !strings.Contains(log, "hmac delete "+c.deleted) || strings.Contains(log, "hmac update") != c.update {
			t.Errorf("at the limit, with key %d inactive:\n%s", c.inactive, log)
		}
		if strings.Index(log, "hmac delete") > strings.Index(log, "hmac create") {
			t.Errorf("the room was made after the key:\n%s", log)
		}
	}
	put(t, dir, "out-storage-hmac-list", "["+before+"]")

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
// On Google Cloud it lists none either, and its identity is given no
// storage.hmacKeys permission, which no condition narrows to one service
// account: it uses the key in the Secret.
func TestTheUpdaterInTheClusterMakesNoBucketKey(t *testing.T) {
	for user, req := range map[string]Request{
		"acme-prod-openwork-files":      request(),
		stackAccountEmail(gcpRequest()): gcsBucketRequest(),
	} {
		dir := fake(t, "aws", "gcloud")
		e := &Engine{CacheDir: t.TempDir(), InCluster: true}
		r := refusal(t, func() error { _, _, err := e.NewAccessKey(t.Context(), req, user); return err }(), "the updater in the cluster makes none")
		if !strings.Contains(r.Fix, "differently apply") {
			t.Errorf("%s: fix %q", req.Target.Cloud, r.Fix)
		}
		r = refusal(t, func() error { _, err := e.RetireAccessKeys(t.Context(), req, user, "AKIAKEPT"); return err }(), "deletes no access key")
		if !strings.Contains(r.Fix, "differently apply") {
			t.Errorf("%s: fix %q", req.Target.Cloud, r.Fix)
		}
		if req.Target.Cloud == "gcp" {
			r := refusal(t, func() error { _, err := e.AccessKeys(t.Context(), req, user); return err }(), "lists no HMAC keys")
			if !strings.Contains(r.Fix, "differently apply") {
				t.Errorf("fix %q", r.Fix)
			}
		}
		if log := calls(t, dir); log != "" {
			t.Errorf("%s: the updater ran\n%s", req.Target.Cloud, log)
		}
	}

	req := withUpdater(gcsBucketRequest())
	e := &Engine{CacheDir: t.TempDir()}
	if why := e.UpdaterRefusal(req); why != "" {
		t.Errorf("a Cloud Storage bucket refused the updater: %q", why)
	}
	scope, err := e.UpdaterScope(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range scope.GCPPermissions {
		if strings.HasPrefix(p, "storage.hmacKeys.") || strings.HasPrefix(p, "iam.") {
			t.Errorf("the updater may %s", p)
		}
	}
	if !strings.Contains(scope.Does, "files: nothing in IAM") || !strings.Contains(scope.Does, "differently apply") {
		t.Errorf("does: %q", scope.Does)
	}
	_, files, err := e.RenderUpdater(req)
	if err != nil {
		t.Fatal(err)
	}
	main := string(files[mainFile])
	for _, never := range []string{"storage.hmacKeys", "google_project_iam_custom_role", "roles/storage.hmacKeyAdmin", "roles/storage.admin", stackAccount(req)} {
		if strings.Contains(main, never) {
			t.Errorf("the updater's identity has %s:\n%s", never, main)
		}
	}
}

// CheckAccessKey signs a HEAD on the bucket with the key, as S3 clients do,
// and tells a key the endpoint refuses from an endpoint it cannot reach.
// The secret signs and is sent nowhere.
func TestCheckAccessKeyAsksTheBucket(t *testing.T) {
	var got *http.Request
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		w.WriteHeader(status)
	}))
	defer srv.Close()
	c := Connection{Bucket: "acme-gcp-prod-openwork-files-acme-prod-1234", Region: "europe-west1", Endpoint: srv.URL}
	e := &Engine{HTTP: srv.Client()}
	const id, secret = "GOOG1EKEY0000000000000000", "bGoa+CheckSecret"

	if err := e.CheckAccessKey(t.Context(), c, id, secret); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodHead || got.URL.Path != "/acme-gcp-prod-openwork-files-acme-prod-1234" {
		t.Errorf("asked %s %s", got.Method, got.URL.Path)
	}
	auth := got.Header.Get("Authorization")
	if !regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=GOOG1EKEY0000000000000000/\d{8}/europe-west1/s3/aws4_request, SignedHeaders=[a-z0-9;-]*host[a-z0-9;-]*, Signature=[0-9a-f]{64}$`).MatchString(auth) {
		t.Errorf("authorization %q", auth)
	}
	if got.Header.Get("X-Amz-Content-Sha256") != "UNSIGNED-PAYLOAD" || got.Header.Get("X-Amz-Date") == "" {
		t.Errorf("headers %v", got.Header)
	}
	for k, v := range got.Header {
		if strings.Contains(strings.Join(v, " "), secret) {
			t.Errorf("the secret is in header %s", k)
		}
	}

	for code, rejected := range map[int]bool{http.StatusForbidden: true, http.StatusUnauthorized: true, http.StatusNotFound: false, http.StatusServiceUnavailable: false} {
		status = code
		err := e.CheckAccessKey(t.Context(), c, id, secret)
		if err == nil || errors.Is(err, ErrKeyRejected) != rejected || strings.Contains(err.Error(), secret) {
			t.Errorf("%d: %v", code, err)
		}
	}
	srv.Close()
	if err := e.CheckAccessKey(t.Context(), c, id, secret); err == nil || errors.Is(err, ErrKeyRejected) {
		t.Errorf("an endpoint that is gone: %v", err)
	}
	if err := e.CheckAccessKey(t.Context(), Connection{Bucket: "b", Endpoint: "storage.googleapis.com"}, id, secret); err == nil {
		t.Error("an endpoint that is not an address was asked")
	}
}

// The access key is made by the AWS CLI and returned, never written, and
// the key the user had stays until RetireAccessKeys deletes it, once the
// services run with the new one. A user holds two keys at most: at the
// limit one is deleted first, an inactive one or else the oldest.
func TestNewAccessKeyIsMadeBeforeTheOnesBeforeGo(t *testing.T) {
	dir := fake(t, "aws")
	put(t, dir, "access-keys", `{"AccessKeyMetadata":[{"AccessKeyId":"AKIAOLD1","Status":"Active"}]}`)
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
	if !strings.Contains(log, "aws iam create-access-key --user-name acme-prod-openwork-files --output json --region eu-west-1 --profile acme") || strings.Contains(log, "delete-access-key") {
		t.Errorf("the calls:\n%s", log)
	}
	if strings.Contains(log, "wJalrNewSecret") {
		t.Error("the secret key is in a command line")
	}

	// The new key is in use: the old one goes, the new one stays.
	put(t, dir, "access-keys", `{"AccessKeyMetadata":[{"AccessKeyId":"AKIAOLD1","Status":"Active"},{"AccessKeyId":"AKIANEW","Status":"Active"}]}`)
	put(t, dir, "log", "")
	gone, err := e.RetireAccessKeys(t.Context(), req, "acme-prod-openwork-files", "AKIANEW")
	if err != nil || strings.Join(gone, ",") != "AKIAOLD1" {
		t.Fatalf("retired %v, %v", gone, err)
	}
	if log := calls(t, dir); !strings.Contains(log, "aws iam delete-access-key --user-name acme-prod-openwork-files --access-key-id AKIAOLD1 --region eu-west-1 --profile acme") || strings.Contains(log, "AKIANEW") {
		t.Errorf("the calls:\n%s", log)
	}
	// A key to keep that is not the user's deletes nothing.
	put(t, dir, "log", "")
	if _, err := e.RetireAccessKeys(t.Context(), req, "acme-prod-openwork-files", "AKIAELSEWHERE"); err == nil || strings.Contains(calls(t, dir), "delete-access-key") {
		t.Errorf("keeping a key the user lacks: %v", err)
	}

	// At the limit, one key goes before the new one is made: an inactive
	// one, or else the oldest.
	for listed, deleted := range map[string]string{
		`{"AccessKeyId":"AKIAOLD1","Status":"Active","CreateDate":"2026-11-02T10:00:00+00:00"},{"AccessKeyId":"AKIAOLD2","Status":"Inactive","CreateDate":"2026-11-03T10:00:00+00:00"}`: "AKIAOLD2",
		`{"AccessKeyId":"AKIAOLD1","Status":"Active","CreateDate":"2026-11-02T10:00:00+00:00"},{"AccessKeyId":"AKIAOLD2","Status":"Active","CreateDate":"2026-11-01T10:00:00+00:00"}`:   "AKIAOLD2",
		`{"AccessKeyId":"AKIAOLD1","Status":"Active","CreateDate":"2026-11-01T10:00:00+00:00"},{"AccessKeyId":"AKIAOLD2","Status":"Active","CreateDate":"2026-11-02T10:00:00+00:00"}`:   "AKIAOLD1",
	} {
		put(t, dir, "access-keys", `{"AccessKeyMetadata":[`+listed+`]}`)
		put(t, dir, "log", "")
		if _, _, err := e.NewAccessKey(t.Context(), req, "acme-prod-openwork-files"); err != nil {
			t.Fatal(err)
		}
		log := calls(t, dir)
		if strings.Count(log, "delete-access-key") != 1 || !strings.Contains(log, "--access-key-id "+deleted+" ") || strings.Index(log, "delete-access-key") > strings.Index(log, "create-access-key") {
			t.Errorf("at the limit, %s should go first:\n%s", deleted, log)
		}
	}
	put(t, dir, "access-keys", `{"AccessKeyMetadata":[]}`)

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

// What the local console says before any cluster is read: a stack gets its
// identity when a bucket grants to it; on AWS only when the chart names a
// service account to take it, on Google Cloud either way, because the
// identity holds the bucket's key.
func TestStackIdentityOnClusterFromWhatTheStackUses(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	aws, err := e.Resolve(bucketRequest())
	if err != nil {
		t.Fatal(err)
	}
	gcp, err := e.Resolve(gcsBucketRequest())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		res            Resolution
		cloud          string
		serviceAccount bool
		want           bool
	}{
		{aws, "aws", true, true},
		{aws, "aws", false, false},
		{gcp, "gcp", true, true},
		{gcp, "gcp", false, true},
		{Resolution{}, "gcp", true, false},
		{Resolution{}, "aws", true, false},
	} {
		if got := c.res.StackIdentityOnCluster(c.cloud, c.serviceAccount); got != c.want {
			t.Errorf("%s with a service account %v: %v, want %v", c.cloud, c.serviceAccount, got, c.want)
		}
	}
}
