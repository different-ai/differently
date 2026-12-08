package needs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/buckets"
)

// Object storage on AWS: one Amazon S3 bucket and one IAM user that can
// reach that bucket and nothing else.
//
// Reviewed 2026-12-02 against the S3 user guide and hashicorp/aws 6.x. The
// resources are the provider's own: a bucket is six small resources, and a
// module would hide the ones that matter (public access, encryption, the
// policy).
//
// The user's access key is not a Terraform resource. `aws_iam_access_key`
// keeps the secret key in state, and so in every later plan file in the
// cache. The key is made by `aws iam create-access-key` when the stack is
// applied (Engine.NewAccessKey) and handed straight to the caller, who puts
// it in the stack's Kubernetes Secret: that is the only place it is kept.
//
// When the chart names a service account, the bucket is also granted to the
// stack identity (identity.go), an IAM role the application's pods take
// through EKS Pod Identity, so the application may use the AWS SDK's own
// credentials instead of the key.

const (
	s3BucketNameLimit = 63
	iamUserNameLimit  = 64
)

func init() {
	register(&recipe{
		need:        ObjectStorage,
		cloud:       "aws",
		grantsStack: true,
		// A bucket has no version; a description names none.
		versions: []string{""},
		product:  "Amazon S3",
		reason:   "S3 is the service the S3 protocol comes from: every application that speaks it works with it unchanged.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"backupDays": 0, "deletionProtection": false},
			ProfileSmall:      {"backupDays": buckets.DefaultRecoveryDays, "deletionProtection": true},
			ProfileProduction: {"backupDays": 30, "deletionProtection": true},
		},
		overrides: []Override{
			{Name: "backupDays", Kind: KindInteger, Min: 0, Max: 365, Help: "How many days an overwritten or deleted object can still be recovered (bucket versioning). 0 keeps no old versions.", Change: EffectOnline},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "Refuse to delete the bucket while it holds objects. Off, removing the stack deletes every object.", Change: EffectOnline},
		},
		fixed: []Fixed{
			{"Public access", "Blocked, all four settings; ACLs disabled.", "An application's files are reached with its key, never by address alone."},
			{"Encryption", "At rest with S3 managed keys (SSE-S3). Requests without TLS are refused by the bucket's policy.", "Both cost nothing and nothing is gained by leaving them off."},
			{"Access", "One IAM user whose only permission is this bucket: list it, and read, write and delete its objects. When the chart names a service account, the stack identity (an IAM role its pods take through EKS Pod Identity) has the same permission.", "A key that leaks reaches one bucket."},
			{"Access key", "Made when the stack is applied and kept in the stack's Kubernetes Secret only.", "Terraform would keep it in its state and in every plan file."},
			{"Uploads", "Unfinished multipart uploads are removed after 7 days.", "They are billed and never listed."},
		},
		primaryType: "aws_s3_bucket",
		effects:     map[string]Effect{"force_destroy": EffectOnline},
		irreversible: []string{
			"A bucket's name is taken worldwide and cannot be changed; a new name is a new, empty bucket.",
			"Removing the stack deletes the bucket and every object in it, once deletionProtection is off.",
		},
		summary: func(v values, _ string) string {
			parts := []string{"Amazon S3 bucket, private, encrypted"}
			if days := v.num("backupDays"); days > 0 {
				parts = append(parts, fmt.Sprintf("old versions kept %d days", days))
			} else {
				parts = append(parts, "no old versions")
			}
			return strings.Join(parts, ", ") + ", one access key for this bucket only"
		},
		// resolveNeed gives the bucket resources the name with the account in
		// it; the shared name alone could collide with another account's.
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "aws_s3_bucket", Name: name, Billed: true},
				{Type: "aws_s3_bucket_public_access_block", Name: name},
				{Type: "aws_s3_bucket_ownership_controls", Name: name},
				{Type: "aws_s3_bucket_server_side_encryption_configuration", Name: name},
				{Type: "aws_s3_bucket_lifecycle_configuration", Name: name},
				{Type: "aws_s3_bucket_policy", Name: name},
				{Type: "aws_iam_user", Name: name},
				{Type: "aws_iam_user_policy", Name: name},
			}
		},
		providers: map[string]providerPin{"aws": {"hashicorp/aws", awsProvider}},
		render:    renderObjectStorageAWS,
		updater:   bucketGrant,
		connection: func(out map[string]any) (Connection, error) {
			bucket, _ := out["bucket"].(string)
			region, _ := out["region"].(string)
			endpoint, _ := out["endpoint"].(string)
			user, _ := out["user"].(string)
			if bucket == "" || region == "" || endpoint == "" || user == "" {
				return Connection{}, fmt.Errorf("the bucket's name, region, endpoint or user is missing from the outputs")
			}
			return Connection{Bucket: bucket, Region: region, Endpoint: endpoint, AccessKeyUser: user}, nil
		},
		restore:    "With old versions kept, a deleted or overwritten object is recovered from its earlier version: `aws s3api list-object-versions --bucket NAME --prefix KEY`, then copy the version back or remove the delete marker.",
		protection: "S3, which refuses to delete a bucket that still holds objects",
	})
}

// awsBucketName is the bucket of a role: the name every recipe gives a
// role's resources (installation, target, stack, role), and the account,
// because bucket names are global.
func awsBucketName(req Request, role string) string {
	return shorten(resourceName(req, role)+"-"+req.Target.Account, s3BucketNameLimit)
}

// awsBucketUser is the IAM user of a role. IAM names are per account, and the
// shared name already carries the target.
func awsBucketUser(req Request, role string) string {
	return shorten(resourceName(req, role), iamUserNameLimit)
}

func renderObjectStorageAWS(w *hcl, c renderContext) {
	v := values(c.need.Values)
	bucket, user := awsBucketName(c.req, c.role), awsBucketUser(c.req, c.role)
	ref := func(resource string) expr { return expr(resource + "." + c.role + ".id") }
	days := v.num("backupDays")

	w.open(fmt.Sprintf("data \"aws_partition\" %q", c.role))
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_s3_bucket\" %q", c.role))
	w.attr("bucket", bucket)
	w.comment("Off, Terraform refuses to delete a bucket that holds objects.")
	w.attr("force_destroy", !v.on("deletionProtection"))
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_s3_bucket_public_access_block\" %q", c.role))
	w.attr("bucket", ref("aws_s3_bucket"))
	w.blank()
	w.attr("block_public_acls", true)
	w.attr("block_public_policy", true)
	w.attr("ignore_public_acls", true)
	w.attr("restrict_public_buckets", true)
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_s3_bucket_ownership_controls\" %q", c.role))
	w.attr("bucket", ref("aws_s3_bucket"))
	w.blank()
	w.open("rule")
	w.attr("object_ownership", "BucketOwnerEnforced")
	w.close()
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_s3_bucket_server_side_encryption_configuration\" %q", c.role))
	w.attr("bucket", ref("aws_s3_bucket"))
	w.blank()
	w.open("rule")
	w.open("apply_server_side_encryption_by_default")
	w.attr("sse_algorithm", "AES256")
	w.close()
	w.close()
	w.close()
	w.blank()
	if days > 0 {
		w.open(fmt.Sprintf("resource \"aws_s3_bucket_versioning\" %q", c.role))
		w.attr("bucket", ref("aws_s3_bucket"))
		w.blank()
		w.open("versioning_configuration")
		w.attr("status", "Enabled")
		w.close()
		w.close()
		w.blank()
	}
	w.open(fmt.Sprintf("resource \"aws_s3_bucket_lifecycle_configuration\" %q", c.role))
	w.attr("bucket", ref("aws_s3_bucket"))
	w.blank()
	w.open("rule")
	w.attr("id", "unfinished-uploads")
	w.attr("status", "Enabled")
	w.blank()
	w.raw(w.indent() + "filter {}\n")
	w.blank()
	w.open("abort_incomplete_multipart_upload")
	w.attr("days_after_initiation", buckets.UnfinishedUploadDays)
	w.close()
	w.close()
	if days > 0 {
		w.blank()
		w.open("rule")
		w.attr("id", "old-versions")
		w.attr("status", "Enabled")
		w.blank()
		w.raw(w.indent() + "filter {}\n")
		w.blank()
		w.open("noncurrent_version_expiration")
		w.attr("noncurrent_days", days)
		w.close()
		w.close()
		w.blank()
		w.attr("depends_on", []expr{expr("aws_s3_bucket_versioning." + c.role)})
	}
	w.close()
	w.blank()

	arn := "aws_s3_bucket." + c.role + ".arn"
	objects := `"${` + arn + `}/*"`
	w.comment("A request that is not over TLS is refused, whoever signs it.")
	w.open(fmt.Sprintf("resource \"aws_s3_bucket_policy\" %q", c.role))
	w.attr("bucket", ref("aws_s3_bucket"))
	w.raw(w.indent() + "policy = jsonencode({\n")
	w.raw(w.indent() + "  Version = \"2012-10-17\"\n")
	w.raw(w.indent() + "  Statement = [{\n")
	w.raw(w.indent() + "    Sid       = \"DenyWithoutTLS\"\n")
	w.raw(w.indent() + "    Effect    = \"Deny\"\n")
	w.raw(w.indent() + "    Principal = \"*\"\n")
	w.raw(w.indent() + "    Action    = \"s3:*\"\n")
	w.raw(w.indent() + "    Resource  = [" + arn + ", " + objects + "]\n")
	w.raw(w.indent() + "    Condition = { Bool = { \"aws:SecureTransport\" = \"false\" } }\n")
	w.raw(w.indent() + "  }]\n")
	w.raw(w.indent() + "})\n")
	w.blank()
	w.attr("depends_on", []expr{expr("aws_s3_bucket_public_access_block." + c.role)})
	w.close()
	w.blank()

	w.comment("The user the S3 access key belongs to. Its key is made at apply and is not in this file or in state.")
	w.open(fmt.Sprintf("resource \"aws_iam_user\" %q", c.role))
	w.attr("name", user)
	w.comment("Removing the user removes its access key, which Terraform did not make.")
	w.attr("force_destroy", true)
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_iam_user_policy\" %q", c.role))
	w.attr("name", "bucket")
	w.attr("user", expr("aws_iam_user."+c.role+".name"))
	s3BucketPolicy(w, arn, objects)
	w.close()
	w.blank()
	if id, ok := stackIdentity(c.req); ok {
		w.comment("The same, to the stack identity.")
		w.open(fmt.Sprintf("resource \"aws_iam_role_policy\" %q", c.role))
		w.attr("name", shorten("bucket-"+c.role, 128))
		w.attr("role", expr(id.principal()))
		s3BucketPolicy(w, arn, objects)
		w.close()
		w.blank()
	}

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  bucket   = aws_s3_bucket." + c.role + ".bucket\n")
	w.raw(w.indent() + "  region   = aws_s3_bucket." + c.role + ".region\n")
	w.raw(w.indent() + "  endpoint = \"https://s3.${aws_s3_bucket." + c.role + ".region}.${data.aws_partition." + c.role + ".dns_suffix}\"\n")
	w.raw(w.indent() + "  user     = aws_iam_user." + c.role + ".name\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// s3BucketPolicy writes a policy that reaches one bucket: list it, and
// read, write and delete its objects and multipart uploads.
func s3BucketPolicy(w *hcl, arn, objects string) {
	w.raw(w.indent() + "policy = jsonencode({\n")
	w.raw(w.indent() + "  Version = \"2012-10-17\"\n")
	w.raw(w.indent() + "  Statement = [\n")
	w.raw(w.indent() + "    {\n")
	w.raw(w.indent() + "      Effect   = \"Allow\"\n")
	w.raw(w.indent() + "      Action   = [\"s3:ListBucket\", \"s3:GetBucketLocation\", \"s3:ListBucketMultipartUploads\"]\n")
	w.raw(w.indent() + "      Resource = " + arn + "\n")
	w.raw(w.indent() + "    },\n")
	w.raw(w.indent() + "    {\n")
	w.raw(w.indent() + "      Effect   = \"Allow\"\n")
	w.raw(w.indent() + "      Action   = [\"s3:GetObject\", \"s3:PutObject\", \"s3:DeleteObject\", \"s3:AbortMultipartUpload\", \"s3:ListMultipartUploadParts\"]\n")
	w.raw(w.indent() + "      Resource = " + objects + "\n")
	w.raw(w.indent() + "    },\n")
	w.raw(w.indent() + "  ]\n")
	w.raw(w.indent() + "})\n")
}

// awsAccessKeys lists the active access keys of a managed bucket's user, by
// ID. It changes nothing.
func (e *Engine) awsAccessKeys(ctx context.Context, req Request, user string) ([]string, error) {
	keys, err := e.awsListedKeys(ctx, req, user)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, k := range keys {
		if k.active {
			ids = append(ids, k.id)
		}
	}
	return ids, nil
}

// awsAccessKeyLimit is how many access keys an IAM user holds at most.
const awsAccessKeyLimit = 2

// awsListedKeys lists every access key of a managed bucket's user, active
// or not. An ID is checked before it may become an argument.
func (e *Engine) awsListedKeys(ctx context.Context, req Request, user string) ([]listedKey, error) {
	stdout, stderr, err := e.cli(ctx, req, "aws", "iam", "list-access-keys", "--user-name", user, "--output", "json")
	if err != nil {
		return nil, awsProblem(req, string(stderr), err)
	}
	var listed struct {
		AccessKeyMetadata []struct{ AccessKeyId, Status, CreateDate string }
	}
	if err := json.Unmarshal(stdout, &listed); err != nil {
		return nil, fmt.Errorf("aws iam list-access-keys: %w", err)
	}
	var keys []listedKey
	for _, k := range listed.AccessKeyMetadata {
		if !idRE.MatchString(k.AccessKeyId) {
			return nil, fmt.Errorf("aws iam list-access-keys returned an access key ID that is not one")
		}
		keys = append(keys, listedKey{id: k.AccessKeyId, active: k.Status == "Active", created: k.CreateDate})
	}
	return keys, nil
}

// newAWSAccessKey makes an access key of a managed bucket's user and
// returns it, leaving the keys the user had (RetireAccessKeys deletes them
// once the new one is in use). A user holds two keys at most: at the limit
// one is deleted first, an inactive one or else the oldest, as the caller
// holds neither when it asks for a new key. AWS shows a secret key once, so
// the caller must keep it. The secret key is returned and nothing else: it
// is in no argument, and not written to the cache, to Progress or into an
// error.
func (e *Engine) newAWSAccessKey(ctx context.Context, req Request, user string) (id, secret string, err error) {
	keys, err := e.awsListedKeys(ctx, req, user)
	if err != nil {
		return "", "", err
	}
	if len(keys) >= awsAccessKeyLimit {
		if _, stderr, err := e.cli(ctx, req, "aws", "iam", "delete-access-key", "--user-name", user, "--access-key-id", roomFor(keys).id); err != nil {
			return "", "", awsProblem(req, string(stderr), err)
		}
	}
	stdout, stderr, err := e.cli(ctx, req, "aws", "iam", "create-access-key", "--user-name", user, "--output", "json")
	if err != nil {
		return "", "", awsProblem(req, string(stderr), err)
	}
	var made struct {
		AccessKey struct{ AccessKeyId, SecretAccessKey string }
	}
	// The output holds the secret key: an error must not repeat it.
	if json.Unmarshal(stdout, &made) != nil || made.AccessKey.AccessKeyId == "" || made.AccessKey.SecretAccessKey == "" {
		return "", "", fmt.Errorf("aws iam create-access-key did not return a key for user %s", user)
	}
	return made.AccessKey.AccessKeyId, made.AccessKey.SecretAccessKey, nil
}

// retireAWSAccessKeys deletes every access key of a managed bucket's user
// but keep, and returns their IDs.
func (e *Engine) retireAWSAccessKeys(ctx context.Context, req Request, user, keep string) ([]string, error) {
	keys, err := e.awsListedKeys(ctx, req, user)
	if err != nil {
		return nil, err
	}
	if err := keepsOne(keys, keep, user); err != nil {
		return nil, err
	}
	var gone []string
	for _, k := range keys {
		if k.id == keep {
			continue
		}
		if _, stderr, err := e.cli(ctx, req, "aws", "iam", "delete-access-key", "--user-name", user, "--access-key-id", k.id); err != nil {
			return gone, awsProblem(req, string(stderr), err)
		}
		gone = append(gone, k.id)
	}
	return gone, nil
}

// bucketGrant is the bucket's: see whether the access key in the stack's
// Secret is still the user's. Making a new one is left to a person's apply.
func bucketGrant(c renderContext) *grant {
	user := awsBucketUser(c.req, c.role)
	return &grant{
		does: "list its user's access keys",
		aws: []AWSStatement{allow(sid(c.role, "AccessKeys"), []string{"iam:ListAccessKeys"},
			fmt.Sprintf("arn:%s:iam::%s:user/%s", awsPartition(c.req.Target.Location), c.req.Target.Account, user))},
	}
}
