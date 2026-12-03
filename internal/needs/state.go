package needs

import (
	"context"
	"fmt"
	"strings"
)

// State lives in one private bucket per target, one object per stack. The
// bucket is created on the first apply with the cloud's own CLI, labelled
// like everything else, and never by Terraform itself: a configuration
// cannot create the bucket its own state is in.

func backendType(cloud string) string {
	switch cloud {
	case "gcp":
		return "gcs"
	case "azure":
		return "azurerm"
	}
	return "s3"
}

// StateBucket is the name of the target's state bucket. Bucket names are
// global on AWS, so the account is part of it.
func StateBucket(req Request) string {
	return shorten("differently-"+req.Installation+"-"+req.Target.Name+"-"+req.Target.Account+"-state", 63)
}

func stateKey(req Request) string { return "stacks/" + req.Stack + "/needs.tfstate" }

func renderBackend(req Request) ([]byte, error) {
	switch req.Target.Cloud {
	case "aws":
		w := &hcl{}
		w.raw(generatedHeader)
		w.attr("bucket", StateBucket(req))
		w.attr("key", stateKey(req))
		w.attr("region", req.Target.Location)
		w.attr("encrypt", true)
		// A lock object beside the state: the one locking setting both
		// OpenTofu (1.10) and Terraform (1.11) support, with no DynamoDB table.
		w.attr("use_lockfile", true)
		return []byte(w.String()), nil
	}
	return nil, refuse("", "There is no state backend yet for cloud %q.", req.Target.Cloud)
}

// stateBucketExists reports whether the target's bucket is there and this
// sign-in may use it.
func (e *Engine) stateBucketExists(ctx context.Context, req Request) (bool, error) {
	if req.Target.Cloud != "aws" {
		return false, refuse("", "There is no state backend yet for cloud %q.", req.Target.Cloud)
	}
	bucket := StateBucket(req)
	_, stderr, err := e.cli(ctx, req, "aws", "s3api", "head-bucket", "--bucket", bucket, "--expected-bucket-owner", req.Target.Account)
	if err == nil {
		return true, nil
	}
	text := string(stderr)
	switch {
	case strings.Contains(text, "404") || strings.Contains(text, "Not Found") || strings.Contains(text, "NoSuchBucket"):
		return false, nil
	case strings.Contains(text, "403") || strings.Contains(text, "Forbidden"):
		return false, refuse("Sign in to the account that owns it, or remove it if it is not yours to keep.",
			"The state bucket %s exists and this sign-in may not use it, or it belongs to another account.", bucket)
	}
	return false, awsProblem(req, text, err)
}

// createStateBucket creates the target's bucket: versioned, with public
// access blocked, and labelled. S3 encrypts new buckets by default.
func (e *Engine) createStateBucket(ctx context.Context, req Request) error {
	bucket := StateBucket(req)
	create := []string{"aws", "s3api", "create-bucket", "--bucket", bucket}
	if req.Target.Location != "us-east-1" {
		create = append(create, "--create-bucket-configuration", "LocationConstraint="+req.Target.Location)
	}
	steps := [][]string{
		create,
		{"aws", "s3api", "put-public-access-block", "--bucket", bucket, "--public-access-block-configuration",
			"BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true"},
		{"aws", "s3api", "put-bucket-versioning", "--bucket", bucket, "--versioning-configuration", "Status=Enabled"},
		{"aws", "s3api", "put-bucket-tagging", "--bucket", bucket, "--tagging",
			fmt.Sprintf("TagSet=[{Key=managed-by,Value=differently},{Key=differently-installation,Value=%s}]", req.Installation)},
	}
	for _, step := range steps {
		if _, stderr, err := e.cli(ctx, req, step[0], step[1:]...); err != nil {
			return awsProblem(req, string(stderr), err)
		}
	}
	return nil
}

// StateBucketCommands are the commands ensureStateBucket would run for a
// missing bucket, for a plan to show before anything is created.
func StateBucketCommands(req Request) []string {
	bucket := StateBucket(req)
	create := "aws s3api create-bucket --bucket " + bucket
	if req.Target.Location != "us-east-1" {
		create += " --create-bucket-configuration LocationConstraint=" + req.Target.Location
	}
	return []string{
		create,
		"aws s3api put-public-access-block --bucket " + bucket + " (all four blocks on)",
		"aws s3api put-bucket-versioning --bucket " + bucket + " --versioning-configuration Status=Enabled",
	}
}

// cli runs a cloud CLI as the target: its region and, when set, its profile.
func (e *Engine) cli(ctx context.Context, req Request, name string, args ...string) ([]byte, []byte, error) {
	if name == "aws" {
		args = append(args, "--region", req.Target.Location)
		if req.Target.CLIProfile != "" {
			args = append(args, "--profile", req.Target.CLIProfile)
		}
	}
	return e.runner().Run(ctx, Command{Name: name, Args: args})
}

func awsProblem(req Request, stderr string, err error) error {
	switch {
	case strings.Contains(stderr, "ExpiredToken") || strings.Contains(stderr, "Token has expired") || strings.Contains(stderr, "Unable to locate credentials") || strings.Contains(stderr, "SSO session"):
		fix := "Run `aws sso login`, then try again."
		if req.Target.CLIProfile != "" {
			fix = "Run `aws sso login --profile " + req.Target.CLIProfile + "`, then try again."
		}
		return refuse(fix, "Not signed in to AWS account %s.", req.Target.Account)
	case strings.Contains(stderr, "executable file not found") || strings.Contains(err.Error(), "executable file not found"):
		return refuse("Install it: https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html", "The `aws` CLI is not installed.")
	}
	return fmt.Errorf("aws: %s", lastLines(stderr, err))
}

// lastLines keeps the end of a tool's error output, where the cause is.
func lastLines(stderr string, err error) string {
	text := strings.TrimSpace(stderr)
	if text == "" {
		return err.Error()
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 12 {
		lines = lines[len(lines)-12:]
	}
	return strings.Join(lines, "\n")
}
