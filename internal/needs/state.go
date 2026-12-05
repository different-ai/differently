package needs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/different-ai/differently/internal/tfrun"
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
	if req.Target.Cloud == "azure" {
		// A storage account: global, 24 lower-case letters and digits.
		sum := sha256.Sum256([]byte(req.Installation + "/" + req.Target.Name + "/" + req.Target.Account))
		return "dfy" + hex.EncodeToString(sum[:])[:21]
	}
	// The bucket is the target's, shared with its cluster: one definition.
	return tfrun.StateBucket(tfrun.Config{Installation: req.Installation, Target: tfrun.Target{Name: req.Target.Name, Cloud: req.Target.Cloud, Account: req.Target.Account}})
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
	case "azure":
		w := &hcl{}
		w.raw(generatedHeader)
		// Only what both tools accept: an argument one of them does not
		// know is an error at init.
		w.attr("storage_account_name", StateBucket(req))
		w.attr("container_name", azureStateContainer)
		w.attr("key", stateKey(req))
		// Signed in through Entra, never with the account's key.
		w.attr("use_azuread_auth", true)
		if req.Target.Tenant != "" {
			w.attr("tenant_id", req.Target.Tenant)
		}
		return []byte(w.String()), nil
	case "gcp":
		w := &hcl{}
		w.raw(generatedHeader)
		w.attr("bucket", StateBucket(req))
		// The object is <prefix>/default.tfstate; the backend locks by itself.
		w.attr("prefix", "stacks/"+req.Stack+"/needs")
		return []byte(w.String()), nil
	}
	return nil, refuse("", "There is no state backend yet for cloud %q.", req.Target.Cloud)
}

var gcpZoneRE = regexp.MustCompile(`^([a-z]+-[a-z]+[0-9]+)-[a-z]$`)

// gcpRegion is the region of a target's location, which may be a zone
// ("us-central1-a") when the cluster is zonal.
func gcpRegion(location string) string {
	if m := gcpZoneRE.FindStringSubmatch(location); m != nil {
		return m[1]
	}
	return location
}

// stateExists reports whether the stack's needs have a state object in the
// target's bucket: something was applied once, whatever the request says now.
func (e *Engine) stateExists(ctx context.Context, req Request) (bool, error) {
	if req.Target.Cloud == "" || req.Target.Account == "" {
		return false, nil
	}
	if exists, err := e.stateBucketExists(ctx, req); err != nil || !exists {
		return false, err
	}
	bucket := StateBucket(req)
	missing := func(text string) bool {
		return strings.Contains(text, "404") || strings.Contains(text, "Not Found") || strings.Contains(text, "not found") || strings.Contains(text, "No URLs matched")
	}
	switch req.Target.Cloud {
	case "aws":
		_, stderr, err := e.cli(ctx, req, "aws", "s3api", "head-object", "--bucket", bucket, "--key", stateKey(req))
		if err != nil && !missing(string(stderr)) {
			return false, awsProblem(req, string(stderr), err)
		}
		return err == nil, nil
	case "gcp":
		_, stderr, err := e.cli(ctx, req, "gcloud", "storage", "objects", "describe", "gs://"+bucket+"/stacks/"+req.Stack+"/needs/default.tfstate", "--format=value(name)")
		if err != nil && !missing(string(stderr)) {
			return false, gcpProblem(req, string(stderr), err)
		}
		return err == nil, nil
	case "azure":
		stdout, stderr, err := e.cli(ctx, req, "az", "storage", "blob", "exists", "--account-name", bucket, "--container-name", azureStateContainer, "--name", stateKey(req), "--auth-mode", "login", "--query", "exists", "--output", "tsv")
		if err != nil {
			return false, azureProblem(req, string(stderr), err)
		}
		return strings.TrimSpace(string(stdout)) == "true", nil
	}
	return false, nil
}

// stateBucketExists reports whether the target's bucket is there and this
// sign-in may use it.
func (e *Engine) stateBucketExists(ctx context.Context, req Request) (bool, error) {
	bucket := StateBucket(req)
	switch req.Target.Cloud {
	case "azure":
		_, stderr, err := e.cli(ctx, req, "az", "storage", "account", "show", "--name", bucket, "--resource-group", req.Target.ResourceGroup, "--query", "id", "--output", "tsv")
		text := string(stderr)
		switch {
		case err == nil:
			return true, nil
		case strings.Contains(text, "ResourceNotFound") || strings.Contains(text, "was not found"):
			return false, nil
		}
		return false, azureProblem(req, text, err)
	case "aws":
	case "gcp":
		_, stderr, err := e.cli(ctx, req, "gcloud", "storage", "buckets", "describe", "gs://"+bucket, "--format=value(name)")
		text := string(stderr)
		switch {
		case err == nil:
			return true, nil
		case strings.Contains(text, "not found") || strings.Contains(text, "404"):
			return false, nil
		case strings.Contains(text, "403") || strings.Contains(text, "does not have"):
			return false, refuse("Sign in as someone who may use it, or remove it if it is not yours to keep.",
				"The state bucket %s exists and this sign-in may not use it, or it belongs to another project.", bucket)
		}
		return false, gcpProblem(req, text, err)
	default:
		return false, refuse("", "There is no state backend yet for cloud %q.", req.Target.Cloud)
	}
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
	if req.Target.Cloud == "azure" {
		return e.createAzureState(ctx, req)
	}
	if req.Target.Cloud == "gcp" {
		// Private, versioned and labelled. Cloud Storage encrypts everything.
		steps := [][]string{
			{"storage", "buckets", "create", "gs://" + bucket, "--location", gcpRegion(req.Target.Location), "--uniform-bucket-level-access", "--public-access-prevention"},
			{"storage", "buckets", "update", "gs://" + bucket, "--versioning", "--update-labels", "managed-by=differently,differently-installation=" + req.Installation},
		}
		for _, step := range steps {
			if _, stderr, err := e.cli(ctx, req, "gcloud", step...); err != nil {
				return gcpProblem(req, string(stderr), err)
			}
		}
		return nil
	}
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
	if name == "gcloud" {
		args = append(args, "--project", req.Target.Account)
	}
	if name == "az" {
		args = append(args, "--subscription", req.Target.Account)
	}
	return e.runner().Run(ctx, Command{Name: name, Args: args})
}

func gcpProblem(req Request, stderr string, err error) error {
	switch {
	case strings.Contains(stderr, "gcloud auth login") || strings.Contains(stderr, "Reauthentication") || strings.Contains(stderr, "do not currently have an active account"):
		return refuse("Run `gcloud auth login` and `gcloud auth application-default login`, then try again.", "Not signed in to Google Cloud project %s.", req.Target.Account)
	case strings.Contains(stderr, "could not find default credentials") || strings.Contains(stderr, "application-default login"):
		return refuse("Run `gcloud auth application-default login`, then try again.", "Terraform has no Google Cloud sign-in for project %s.", req.Target.Account)
	case strings.Contains(stderr, "executable file not found") || strings.Contains(err.Error(), "executable file not found"):
		return refuse("Install it: https://cloud.google.com/sdk/docs/install", "The `gcloud` CLI is not installed.")
	}
	return fmt.Errorf("gcloud: %s", lastLines(stderr, err))
}

const azureStateContainer = "tfstate"

// registerAzureProviders registers the resource providers the stack's
// recipes use, and waits. It is what `differently cloud apply` does for the
// cluster's; registering one that is registered changes nothing.
func (e *Engine) registerAzureProviders(ctx context.Context, req Request) error {
	res, err := e.Resolve(req)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, n := range res.Needs {
		if n.Provider != ProviderManaged {
			continue
		}
		for _, namespace := range findRecipe(n.Type, req.Target.Cloud).registrations {
			if seen[namespace] {
				continue
			}
			seen[namespace] = true
			if _, stderr, err := e.cli(ctx, req, "az", "provider", "register", "--namespace", namespace, "--wait"); err != nil {
				return azureProblem(req, string(stderr), err)
			}
		}
	}
	return nil
}

// enableGoogleServices turns on the APIs the stack's recipes use, in one
// call that returns once they are on. It is what `differently cloud apply`
// does for the cluster's; turning on one that is on changes nothing.
func (e *Engine) enableGoogleServices(ctx context.Context, req Request) error {
	res, err := e.Resolve(req)
	if err != nil {
		return err
	}
	var services []string
	seen := map[string]bool{}
	for _, n := range res.Needs {
		if n.Provider != ProviderManaged {
			continue
		}
		for _, s := range findRecipe(n.Type, req.Target.Cloud).services {
			if !seen[s] {
				seen[s] = true
				services = append(services, s)
			}
		}
	}
	if len(services) == 0 {
		return nil
	}
	args := append(append([]string{"services", "enable"}, services...), "--quiet")
	if _, stderr, err := e.cli(ctx, req, "gcloud", args...); err != nil {
		return gcpProblem(req, string(stderr), err)
	}
	return nil
}

// createAzureState creates the target's storage account: no public access,
// no account keys, versioned, labelled, with a container for the state. The
// person who creates it is given the role that reads and writes its blobs,
// because the backend signs in through Entra.
func (e *Engine) createAzureState(ctx context.Context, req Request) error {
	account, group := StateBucket(req), req.Target.ResourceGroup
	run := func(args ...string) (string, error) {
		stdout, stderr, err := e.cli(ctx, req, "az", args...)
		if err != nil {
			return "", azureProblem(req, string(stderr), err)
		}
		return strings.TrimSpace(string(stdout)), nil
	}
	id, err := run("storage", "account", "create", "--name", account, "--resource-group", group, "--location", req.Target.Location,
		"--sku", "Standard_LRS", "--kind", "StorageV2", "--min-tls-version", "TLS1_2",
		"--allow-blob-public-access", "false", "--allow-shared-key-access", "false",
		"--tags", "managed-by=differently", "differently-installation="+req.Installation,
		"--query", "id", "--output", "tsv")
	if err != nil {
		return err
	}
	if _, err := run("storage", "account", "blob-service-properties", "update", "--account-name", account, "--resource-group", group, "--enable-versioning", "true"); err != nil {
		return err
	}
	// A person or, in a pipeline, a service principal.
	signedIn, err := run("account", "show", "--query", "[user.type, user.name]", "--output", "tsv")
	if err != nil {
		return err
	}
	kind, name, _ := strings.Cut(strings.ReplaceAll(signedIn, "\r", ""), "\n")
	var who, principal string
	if strings.EqualFold(strings.TrimSpace(kind), "servicePrincipal") {
		principal = "ServicePrincipal"
		who, err = run("ad", "sp", "show", "--id", strings.TrimSpace(name), "--query", "id", "--output", "tsv")
	} else {
		principal = "User"
		who, err = run("ad", "signed-in-user", "show", "--query", "id", "--output", "tsv")
	}
	if err != nil {
		return err
	}
	if _, err := run("role", "assignment", "create", "--assignee-object-id", who, "--assignee-principal-type", principal, "--role", "Storage Blob Data Contributor", "--scope", id); err != nil {
		return err
	}
	// Through the management plane, which needs no data role yet.
	_, err = run("storage", "container-rm", "create", "--storage-account", account, "--resource-group", group, "--name", azureStateContainer)
	return err
}

func azureProblem(req Request, stderr string, err error) error {
	switch {
	case strings.Contains(stderr, "az login") || strings.Contains(stderr, "AADSTS"):
		return refuse("Run `az login`, then try again.", "Not signed in to Azure subscription %s.", req.Target.Account)
	case strings.Contains(stderr, "executable file not found") || strings.Contains(err.Error(), "executable file not found"):
		return refuse("Install it: https://learn.microsoft.com/cli/azure/install-azure-cli", "The `az` CLI is not installed.")
	}
	return fmt.Errorf("az: %s", lastLines(stderr, err))
}

// cliProblem explains a failed cloud CLI call in the target's own terms.
func cliProblem(req Request, stderr string, err error) error {
	switch req.Target.Cloud {
	case "gcp":
		return gcpProblem(req, stderr, err)
	case "azure":
		return azureProblem(req, stderr, err)
	}
	return awsProblem(req, stderr, err)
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
