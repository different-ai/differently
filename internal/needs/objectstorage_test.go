package needs

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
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
	for _, r := range []Request{gcpRequest(), azureRequest()} {
		r.Needs = map[string]Need{"files": {Type: ObjectStorage}}
		_, err := e.Resolve(r)
		if err == nil || !strings.Contains(err.Error(), "there is no recipe yet for objectStorage on "+r.Target.Cloud) || !strings.Contains(err.Error(), "use `existing:`") {
			t.Errorf("%s: %v", r.Target.Cloud, err)
		}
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
