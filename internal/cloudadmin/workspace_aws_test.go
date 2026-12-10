package cloudadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/config"
)

const awsRole = "arn:aws:iam::123456789012:role/differently-server"

// awsCloud is a fake aws CLI with one account, holding the state that the
// plan's actions change.
type awsCloud struct {
	t                                            *testing.T
	bucket, blocked, versioned, policy, assigned bool
	ownership, lock                              string
	commands                                     []string
}

func notFound(code string) error {
	return &exec.ExitError{Stderr: []byte("\nAn error occurred (" + code + ") when calling the operation: not found")}
}

func (c *awsCloud) run(_ context.Context, tool string, args ...string) (string, error) {
	if tool != "aws" {
		c.t.Fatalf("unexpected CLI %s", tool)
	}
	command := strings.Join(args, " ")
	c.commands = append(c.commands, command)
	if !strings.HasSuffix(command, "--output json --no-cli-pager") {
		c.t.Fatalf("command without JSON output: %q", command)
	}
	switch {
	case strings.HasPrefix(command, "sts get-caller-identity"):
		return `{"Account":"123456789012","Arn":"arn:aws:iam::123456789012:user/operator"}`, nil
	case strings.HasPrefix(command, "s3api list-buckets"):
		if c.bucket {
			return `["other-bucket","team-workspaces"]`, nil
		}
		return `["other-bucket"]`, nil
	case strings.HasPrefix(command, "s3api create-bucket"):
		for _, option := range []string{"--region eu-west-1", "LocationConstraint=eu-west-1", "--object-ownership BucketOwnerEnforced"} {
			if !strings.Contains(command, option) {
				c.t.Fatalf("bucket creation without %s: %q", option, command)
			}
		}
		c.bucket, c.ownership = true, "BucketOwnerEnforced"
	case strings.HasPrefix(command, "s3api put-public-access-block"):
		if !c.bucket || !strings.Contains(command, "BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true") {
			c.t.Fatalf("public access block %q", command)
		}
		c.blocked = true
	case strings.HasPrefix(command, "s3api put-bucket-versioning"):
		c.versioned = true
	case strings.HasPrefix(command, "s3api put-bucket-lifecycle-configuration"):
		var lifecycle map[string]any
		if err := json.Unmarshal([]byte(args[7]), &lifecycle); err != nil {
			c.t.Fatalf("lifecycle is not JSON: %v", err)
		}
	case strings.HasPrefix(command, "s3api put-bucket-tagging"):
		if !strings.Contains(command, `"Key":"managed-by","Value":"differently"`) {
			c.t.Fatal("bucket not tagged for inventory")
		}
	case strings.HasPrefix(command, "s3api get-bucket-location"):
		return `{"LocationConstraint":"eu-west-1"}`, nil
	case strings.HasPrefix(command, "s3api get-public-access-block"):
		if !c.blocked {
			return "", notFound("NoSuchPublicAccessBlockConfiguration")
		}
		return `{"PublicAccessBlockConfiguration":{"BlockPublicAcls":true,"IgnorePublicAcls":true,"BlockPublicPolicy":true,"RestrictPublicBuckets":true}}`, nil
	case strings.HasPrefix(command, "s3api get-bucket-ownership-controls"):
		return fmt.Sprintf(`{"OwnershipControls":{"Rules":[{"ObjectOwnership":%q}]}}`, c.ownership), nil
	case strings.HasPrefix(command, "s3api get-object-lock-configuration"):
		if c.lock == "" {
			return "", notFound("ObjectLockConfigurationNotFoundError")
		}
		return fmt.Sprintf(`{"ObjectLockConfiguration":{"ObjectLockEnabled":%q}}`, c.lock), nil
	case strings.HasPrefix(command, "s3api get-bucket-versioning"):
		if c.versioned {
			return `{"Status":"Enabled"}`, nil
		}
		return `{}`, nil
	case strings.HasPrefix(command, "s3api get-bucket-lifecycle-configuration"):
		return `{"Rules":[{"ID":"differently-recovery-window","NoncurrentVersionExpiration":{"NoncurrentDays":7}}]}`, nil
	case strings.HasPrefix(command, "s3api get-bucket-encryption"):
		return `{"ServerSideEncryptionConfiguration":{"Rules":[{"ApplyServerSideEncryptionByDefault":{"SSEAlgorithm":"AES256"}}]}}`, nil
	case strings.HasPrefix(command, "iam get-role-policy --role-name differently-server --policy-name differently-workspace-team-workspaces"):
		if !c.policy {
			return "", notFound("NoSuchEntity")
		}
		// IAM returns the document with its own key order.
		return `{"PolicyDocument":{"Statement":[{"Resource":"arn:aws:s3:::team-workspaces","Action":"s3:ListBucket","Effect":"Allow","Sid":"ListWorkspaceBucket"},
			{"Sid":"WorkspaceObjects","Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject"],"Resource":"arn:aws:s3:::team-workspaces/portable/*"}],"Version":"2012-10-17"}}`, nil
	case strings.HasPrefix(command, "iam put-role-policy"):
		var doc struct {
			Statement []struct{ Resource string }
		}
		if err := json.Unmarshal([]byte(args[7]), &doc); err != nil || len(doc.Statement) != 2 || doc.Statement[1].Resource != "arn:aws:s3:::team-workspaces/portable/*" {
			c.t.Fatalf("role policy %s", args[7])
		}
		c.policy = true
	case strings.HasPrefix(command, "eks list-pod-identity-associations --cluster-name sandbox --namespace differently --service-account differently --region us-east-2"):
		if c.assigned {
			return `{"associations":[{"associationId":"a-1"}]}`, nil
		}
		return `{"associations":[]}`, nil
	case strings.HasPrefix(command, "eks create-pod-identity-association"):
		if !strings.Contains(command, "--role-arn "+awsRole) {
			c.t.Fatal(command)
		}
		c.assigned = true
	default:
		c.t.Fatalf("unexpected aws command %q", command)
	}
	return "{}", nil
}

func awsRequest() WorkspaceStorageRequest {
	return WorkspaceStorageRequest{
		Storage:  config.WorkspaceConfig{Driver: "s3", AWSIdentity: "default", Bucket: "team-workspaces", Prefix: "portable", Region: "eu-west-1"},
		Identity: "pod-identity", RoleARN: awsRole, Cluster: "sandbox", ClusterRegion: "us-east-2",
		Namespace: "differently", ServiceAccount: "differently", Create: true, GrantRuntimeAccess: true,
	}
}

func TestAWSWorkspacePlanAndRepeat(t *testing.T) {
	cloud := &awsCloud{t: t}
	m := &WorkspaceStorage{run: cloud.run}
	req := awsRequest()
	plan, err := m.Plan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if cloud.bucket || cloud.policy || cloud.assigned {
		t.Fatal("building an AWS plan changed resources")
	}
	if len(plan.Actions) != 7 || plan.Target != "s3://team-workspaces" || plan.Location != "eu-west-1" || !strings.Contains(plan.Scope, "123456789012") ||
		plan.Storage.AWSIdentity != "default" || plan.Storage.Endpoint != "" || plan.Storage.CredentialRef != "" || plan.Storage.Region != "eu-west-1" {
		t.Fatalf("unexpected AWS plan: %+v", plan)
	}
	if err := plan.Storage.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	repeat, err := m.Plan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(repeat.Actions) != 0 || !strings.Contains(strings.Join(repeat.Retention, " "), "versioning Enabled") {
		t.Fatalf("unexpected AWS repeat plan: %+v", repeat)
	}

	cloud.lock = "Enabled"
	if _, err := m.Plan(t.Context(), req); err == nil || !strings.Contains(err.Error(), "Object Lock") {
		t.Fatal("bucket with Object Lock was accepted", err)
	}
	cloud.lock, cloud.ownership = "", "ObjectWriter"
	if _, err := m.Plan(t.Context(), req); err == nil || !strings.Contains(err.Error(), "Object Ownership") {
		t.Fatal("bucket with ACLs was accepted", err)
	}
	cloud.ownership, cloud.blocked = "BucketOwnerEnforced", false
	if _, err := m.Plan(t.Context(), req); err == nil || !strings.Contains(err.Error(), "Block Public Access") {
		t.Fatal("bucket without a public access block was accepted", err)
	}
}

func TestAWSWorkspaceIdentityChoices(t *testing.T) {
	cloud := &awsCloud{t: t, bucket: true, blocked: true, ownership: "BucketOwnerEnforced"}
	m := &WorkspaceStorage{run: cloud.run}

	req := awsRequest()
	req.Identity, req.Cluster, req.ClusterRegion, req.GrantRuntimeAccess = "irsa", "", "", false
	plan, err := m.Plan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.KubernetesIdentity["eks.amazonaws.com/role-arn"] != awsRole || len(plan.Actions) != 0 {
		t.Fatalf("unexpected IRSA plan: %+v", plan)
	}

	for name, change := range map[string]func(*WorkspaceStorageRequest){
		"irsa without a role":       func(r *WorkspaceStorageRequest) { r.Identity, r.RoleARN = "irsa", "" },
		"grant without a role":      func(r *WorkspaceStorageRequest) { r.Identity, r.RoleARN = "default", "" },
		"role in another account":   func(r *WorkspaceStorageRequest) { r.RoleARN = "arn:aws:iam::999999999999:role/x" },
		"another signed-in account": func(r *WorkspaceStorageRequest) { r.Scope = "999999999999" },
		"unknown identity":          func(r *WorkspaceStorageRequest) { r.Identity = "workload" },
		"bucket with dots":          func(r *WorkspaceStorageRequest) { r.Storage.Bucket = "team.workspaces" },
		"cluster without pod identity": func(r *WorkspaceStorageRequest) {
			r.Identity = "irsa"
		},
		"association without a service account": func(r *WorkspaceStorageRequest) { r.ServiceAccount = "" },
	} {
		req := awsRequest()
		change(&req)
		if _, err := m.Plan(t.Context(), req); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
