package cloudadmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"regexp"
	"strings"

	"github.com/different-ai/differently/internal/buckets"
)

var (
	awsRoleARN    = regexp.MustCompile(`^arn:(aws[a-z-]*):iam::([0-9]{12}):role/(?:[A-Za-z0-9+=,.@_-]+/)*([A-Za-z0-9+=,.@_-]{1,64})$`)
	awsBucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	eksCluster    = regexp.MustCompile(`^[0-9A-Za-z][A-Za-z0-9_-]{0,99}$`)
)

// awsLifecycle keeps replaced and deleted objects for seven days, the
// counterpart of the soft delete a new GCS bucket gets, and removes
// unfinished uploads as a stack's bucket does.
var awsLifecycle = fmt.Sprintf(`{"Rules":[{"ID":"differently-recovery-window","Status":"Enabled","Filter":{},`+
	`"NoncurrentVersionExpiration":{"NoncurrentDays":%d},"Expiration":{"ExpiredObjectDeleteMarker":true},`+
	`"AbortIncompleteMultipartUpload":{"DaysAfterInitiation":%d}}]}`, buckets.DefaultRecoveryDays, buckets.UnfinishedUploadDays)

// awsCode reports whether a failed aws command named one of the error codes.
func awsCode(err error, codes ...string) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	for _, code := range codes {
		if strings.Contains(string(exit.Stderr), "("+code+")") {
			return true
		}
	}
	return false
}

func (m *WorkspaceStorage) awsWorkspace(ctx context.Context, r WorkspaceStorageRequest, p *WorkspaceStoragePlan) error {
	bucket, region := p.Storage.Bucket, p.Storage.Region
	if !awsBucketName.MatchString(bucket) {
		return errors.New("enter an S3 bucket name of 3 to 63 lowercase letters, digits and hyphens")
	}
	if region != "" && !awsRegion.MatchString(region) {
		return errors.New("enter an AWS region such as us-east-1")
	}
	if r.Scope != "" && !awsAccount.MatchString(r.Scope) {
		return errors.New("enter a 12-digit AWS account ID")
	}
	switch r.Identity {
	case "pod-identity", "irsa", "default":
	default:
		return errors.New("AWS identity must be pod-identity, irsa or default")
	}
	role := awsRoleARN.FindStringSubmatch(r.RoleARN)
	if r.RoleARN != "" && role == nil {
		return errors.New("enter the runtime IAM role ARN, such as arn:aws:iam::123456789012:role/differently-server")
	}
	if role == nil && (r.Identity != "default" || r.GrantRuntimeAccess) {
		return errors.New("AWS pod-identity, irsa and --grant-runtime-access need --role-arn")
	}
	if r.Cluster != "" && (!eksCluster.MatchString(r.Cluster) || r.Identity != "pod-identity") {
		return errors.New("--cluster names the EKS cluster for a pod-identity association")
	}
	if r.ClusterRegion != "" && !awsRegion.MatchString(r.ClusterRegion) {
		return errors.New("enter the EKS cluster's AWS region")
	}

	var caller struct{ Account, Arn string }
	if err := m.read(ctx, &caller, "aws", "sts", "get-caller-identity"); err != nil {
		return fmt.Errorf("sign in with aws configure or aws sso login: %w", err)
	}
	if !awsAccount.MatchString(caller.Account) {
		return errors.New("AWS CLI did not return the account ID")
	}
	if r.Scope != "" && r.Scope != caller.Account {
		return fmt.Errorf("the AWS CLI is signed in to account %s, expected %s", caller.Account, r.Scope)
	}
	if role != nil && role[2] != caller.Account {
		return errors.New("the runtime role belongs to another AWS account; run the plan with that account's credentials")
	}
	partition := "aws"
	if parts := strings.SplitN(caller.Arn, ":", 3); len(parts) == 3 && strings.HasPrefix(parts[1], "aws") {
		partition = parts[1]
	}
	p.Scope = fmt.Sprintf("account %s, signed in as %s", caller.Account, caller.Arn)
	p.Target = "s3://" + bucket
	p.Storage.Endpoint, p.Storage.CredentialRef, p.Storage.AWSIdentity = "", "", "default"

	var names []string
	if err := m.read(ctx, &names, "aws", "s3api", "list-buckets", "--query", "Buckets[].Name"); err != nil {
		return fmt.Errorf("list S3 buckets in the account: %w", err)
	}
	exists := false
	for _, name := range names {
		exists = exists || name == bucket
	}
	var kmsKey string
	if exists {
		var location struct{ LocationConstraint *string }
		if err := m.read(ctx, &location, "aws", "s3api", "get-bucket-location", "--bucket", bucket); err != nil {
			return fmt.Errorf("read the bucket's region: %w", err)
		}
		found := "us-east-1"
		if location.LocationConstraint != nil && *location.LocationConstraint != "" {
			found = *location.LocationConstraint
		}
		if found == "EU" {
			found = "eu-west-1"
		}
		if region != "" && region != found {
			return fmt.Errorf("S3 bucket is in %s, expected %s", found, region)
		}
		p.Location = found
		at := []string{"--bucket", bucket, "--region", found}
		var block struct {
			PublicAccessBlockConfiguration struct{ BlockPublicAcls, IgnorePublicAcls, BlockPublicPolicy, RestrictPublicBuckets bool }
		}
		err := m.read(ctx, &block, "aws", append([]string{"s3api", "get-public-access-block"}, at...)...)
		c := block.PublicAccessBlockConfiguration
		if awsCode(err, "NoSuchPublicAccessBlockConfiguration") || (err == nil && !(c.BlockPublicAcls && c.IgnorePublicAcls && c.BlockPublicPolicy && c.RestrictPublicBuckets)) {
			return errors.New("the existing bucket needs all four Block Public Access settings turned on")
		} else if err != nil {
			return fmt.Errorf("read the bucket's public access block: %w", err)
		}
		var ownership struct {
			OwnershipControls struct {
				Rules []struct{ ObjectOwnership string }
			}
		}
		err = m.read(ctx, &ownership, "aws", append([]string{"s3api", "get-bucket-ownership-controls"}, at...)...)
		rules := ownership.OwnershipControls.Rules
		if awsCode(err, "OwnershipControlsNotFoundError") || (err == nil && (len(rules) != 1 || rules[0].ObjectOwnership != "BucketOwnerEnforced")) {
			return errors.New("the existing bucket needs Object Ownership set to bucket owner enforced, which disables ACLs")
		} else if err != nil {
			return fmt.Errorf("read the bucket's object ownership: %w", err)
		}
		var lock struct {
			ObjectLockConfiguration struct{ ObjectLockEnabled string }
		}
		err = m.read(ctx, &lock, "aws", append([]string{"s3api", "get-object-lock-configuration"}, at...)...)
		if err == nil && lock.ObjectLockConfiguration.ObjectLockEnabled == "Enabled" {
			return errors.New("use a bucket without S3 Object Lock so workspace state can be replaced and staging cleaned")
		} else if err != nil && !awsCode(err, "ObjectLockConfigurationNotFoundError") {
			return fmt.Errorf("read the bucket's object lock: %w", err)
		}
		var versioning struct{ Status string }
		if err := m.read(ctx, &versioning, "aws", append([]string{"s3api", "get-bucket-versioning"}, at...)...); err != nil {
			return fmt.Errorf("read the bucket's versioning: %w", err)
		}
		var lifecycle struct{ Rules json.RawMessage }
		if err := m.read(ctx, &lifecycle, "aws", append([]string{"s3api", "get-bucket-lifecycle-configuration"}, at...)...); err != nil && !awsCode(err, "NoSuchLifecycleConfiguration") {
			return fmt.Errorf("read the bucket's lifecycle rules: %w", err)
		}
		status := versioning.Status
		if status == "" {
			status = "never enabled"
		}
		p.Retention = append(p.Retention, "S3 versioning "+status+"; lifecycle rules "+jsonSetting(lifecycle.Rules)+".")
		var encryption struct {
			ServerSideEncryptionConfiguration struct {
				Rules []struct {
					ApplyServerSideEncryptionByDefault struct{ SSEAlgorithm, KMSMasterKeyID string }
				}
			}
		}
		if err := m.read(ctx, &encryption, "aws", append([]string{"s3api", "get-bucket-encryption"}, at...)...); err != nil && !awsCode(err, "ServerSideEncryptionConfigurationNotFoundError") {
			return fmt.Errorf("read the bucket's default encryption: %w", err)
		}
		for _, rule := range encryption.ServerSideEncryptionConfiguration.Rules {
			if d := rule.ApplyServerSideEncryptionByDefault; strings.HasPrefix(d.SSEAlgorithm, "aws:kms") && d.KMSMasterKeyID != "" {
				kmsKey = d.KMSMasterKeyID
			}
		}
	} else {
		if !r.Create || region == "" {
			return errors.New("S3 bucket was not found in the account; creation needs --create and --region")
		}
		p.Location = region
		at := []string{"--bucket", bucket, "--region", region}
		create := append([]string{"s3api", "create-bucket"}, at...)
		if region != "us-east-1" {
			create = append(create, "--create-bucket-configuration", "LocationConstraint="+region)
		}
		p.action("Create private S3 bucket with ACLs disabled", "aws", append(create, "--object-ownership", "BucketOwnerEnforced")...)
		p.action("Block all public access to the bucket", "aws", append([]string{"s3api", "put-public-access-block"}, append(at,
			"--public-access-block-configuration", "BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true")...)...)
		p.action("Turn on versioning for a recovery window", "aws", append([]string{"s3api", "put-bucket-versioning"}, append(at,
			"--versioning-configuration", "Status=Enabled")...)...)
		p.action("Expire replaced and deleted versions after seven days", "aws", append([]string{"s3api", "put-bucket-lifecycle-configuration"}, append(at,
			"--lifecycle-configuration", awsLifecycle)...)...)
		p.action("Tag the bucket as managed by Differently", "aws", append([]string{"s3api", "put-bucket-tagging"}, append(at,
			"--tagging", `{"TagSet":[{"Key":"managed-by","Value":"differently"}]}`)...)...)
		p.Retention = append(p.Retention, "New bucket keeps replaced and deleted objects as noncurrent versions for seven days, with no minimum retention or current-version expiry. Encryption is S3's default (SSE-S3).")
	}
	p.Storage.Region = p.Location

	bucketARN := "arn:" + partition + ":s3:::" + bucket
	objects := bucketARN + "/" + p.Storage.Prefix + "/*"
	who := "the server's AWS credentials"
	if role != nil {
		who = "Role " + r.RoleARN
	}
	p.Identity = []string{
		who + " needs s3:ListBucket on " + bucketARN + " and s3:GetObject, s3:PutObject and s3:DeleteObject on " + objects + ".",
	}
	if kmsKey != "" {
		p.Identity = append(p.Identity, "The bucket encrypts with KMS key "+kmsKey+": also grant kms:Decrypt and kms:GenerateDataKey on it.")
	}
	namespace, name := r.workloadSubject()
	switch r.Identity {
	case "irsa":
		p.KubernetesIdentity = map[string]string{"eks.amazonaws.com/role-arn": r.RoleARN}
		p.Identity = append(p.Identity, fmt.Sprintf("The role's trust policy must allow sts:AssumeRoleWithWebIdentity from the cluster's OIDC provider for system:serviceaccount:%s:%s.", namespace, name))
	case "pod-identity":
		p.Identity = append(p.Identity,
			"The role's trust policy must allow pods.eks.amazonaws.com to call sts:AssumeRole and sts:TagSession, and the cluster needs the EKS Pod Identity Agent add-on.",
			fmt.Sprintf("Associate the role with service account %s/%s through EKS Pod Identity.", namespace, name))
	default:
		p.Identity = append(p.Identity, "The server uses the AWS SDK default credential chain: an EC2 instance role (require IMDSv2), environment variables or a shared profile.")
	}
	if !r.GrantRuntimeAccess {
		return nil
	}

	policyName := "differently-workspace-" + bucket
	policy, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []map[string]any{
		{"Sid": "ListWorkspaceBucket", "Effect": "Allow", "Action": "s3:ListBucket", "Resource": bucketARN},
		{"Sid": "WorkspaceObjects", "Effect": "Allow", "Action": []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"}, "Resource": objects},
	}})
	if err != nil {
		return err
	}
	var current struct{ PolicyDocument json.RawMessage }
	err = m.read(ctx, &current, "aws", "iam", "get-role-policy", "--role-name", role[3], "--policy-name", policyName)
	if err != nil && !awsCode(err, "NoSuchEntity") {
		return fmt.Errorf("read the runtime role's workspace policy: %w", err)
	}
	if err != nil || !sameJSON(current.PolicyDocument, policy) {
		p.action("Grant the runtime role access to the workspace prefix", "aws", "iam", "put-role-policy",
			"--role-name", role[3], "--policy-name", policyName, "--policy-document", string(policy))
	}
	if r.Identity != "pod-identity" || r.Cluster == "" {
		return nil
	}
	if r.Namespace == "" || r.ServiceAccount == "" {
		return errors.New("a pod-identity association needs --namespace and --service-account")
	}
	clusterRegion := r.ClusterRegion
	if clusterRegion == "" {
		clusterRegion = p.Location
	}
	var associations struct {
		Associations []struct{ AssociationID string }
	}
	if err := m.read(ctx, &associations, "aws", "eks", "list-pod-identity-associations", "--cluster-name", r.Cluster,
		"--namespace", r.Namespace, "--service-account", r.ServiceAccount, "--region", clusterRegion); err != nil {
		return fmt.Errorf("list EKS Pod Identity associations: %w", err)
	}
	if len(associations.Associations) == 0 {
		p.action("Associate the runtime role with the server's service account", "aws", "eks", "create-pod-identity-association",
			"--cluster-name", r.Cluster, "--namespace", r.Namespace, "--service-account", r.ServiceAccount,
			"--role-arn", r.RoleARN, "--region", clusterRegion)
	} else {
		p.Identity = append(p.Identity, "Service account "+r.Namespace+"/"+r.ServiceAccount+" already has a Pod Identity association on "+r.Cluster+"; check that it names "+r.RoleARN+".")
	}
	return nil
}

func sameJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}
