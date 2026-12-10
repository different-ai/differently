package tfrun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The tests run real processes: a fake `tofu`, `terraform` and `aws` on PATH,
// so the engine's own runner, environment and arguments are what is tested.
// The fakes keep their state in $FAKE: a `bucket` file once the bucket
// exists, `outputs` and `plan.json` for what the tool prints, `locked` to
// fail on the state lock, and `log`, one line per run.
const fakeTool = `#!/bin/sh
name=$(basename "$0")
echo "$name $* [dir=$(basename "$PWD") auto=$TF_IN_AUTOMATION profile=$AWS_PROFILE token=${GOOGLE_OAUTH_ACCESS_TOKEN:+passed}${ARM_SUBSCRIPTION_ID:+ subscription=$ARM_SUBSCRIPTION_ID}${ARM_TENANT_ID:+ tenant=$ARM_TENANT_ID}]" >> "$FAKE/log"
case "$1" in
version) echo "{\"terraform_version\":\"$(cat "$FAKE/$name.version")\"}" ;;
init)
  case "$*" in
  *-backend-config=backend.hcl*)
    [ -f backend.hcl ] || { echo "no backend.hcl" >&2; exit 1; }
    [ -f "$FAKE/bucket" ] || { echo "Error: S3 bucket does not exist." >&2; exit 1; }
    if [ -f "$FAKE/role-pending" ]; then rm "$FAKE/role-pending"; echo "Error: Failed to get existing workspaces: AuthorizationPermissionMismatch" >&2; exit 1; fi ;;
  *) grep -q 'backend "local" {}' main.tf || { echo "init without a backend file needs the local backend" >&2; exit 1; } ;;
  esac ;;
output) if [ -f "$FAKE/outputs" ] && [ -f backend.hcl ]; then cat "$FAKE/outputs"; else echo "{}"; fi ;;
plan)
  if [ -f "$FAKE/locked" ]; then
    printf 'Error: Error acquiring the state lock\n\nLock Info:\n  ID:        6a1b-22\n  Who:       ci@runner\n  Created:   2026-12-02 10:00:00 UTC\n  Operation: OperationTypeApply\n' >&2
    exit 1
  fi
  if [ -f "$FAKE/wrong-account" ]; then echo "Error: AWS account ID not allowed: 999999999999" >&2; exit 1; fi
  for arg do case "$arg" in -out=*) cp "$FAKE/plan.json" "${arg#-out=}"; exit $? ;; esac; done
  echo "no plan output specified" >&2; exit 1 ;;
show) cat "$3" ;;
apply) for arg do saved="$arg"; done; cp "$saved" "$FAKE/applied" ;;
*) echo "unexpected $*" >&2; exit 2 ;;
esac
`

const fakeAWS = `#!/bin/sh
echo "aws $*" >> "$FAKE/log"
case "$2" in
head-bucket)
  if [ -f "$FAKE/forbidden" ]; then echo "An error occurred (403) when calling the HeadBucket operation: Forbidden" >&2; exit 254; fi
  if [ -f "$FAKE/expired" ]; then echo "An error occurred (ExpiredToken) when calling the HeadBucket operation" >&2; exit 254; fi
  [ -f "$FAKE/bucket" ] || { echo "An error occurred (404) when calling the HeadBucket operation: Not Found" >&2; exit 254; } ;;
create-bucket) touch "$FAKE/bucket" ;;
esac
`

const fakeGcloud = `#!/bin/sh
echo "gcloud $*" >> "$FAKE/log"
case "$1 $2 $3" in
"auth print-access-token"*)
  if [ -f "$FAKE/signed-out" ]; then echo "ERROR: (gcloud.auth.print-access-token) You do not currently have an active account selected." >&2; exit 1; fi
  echo "ya29.a-secret-token" ;;
"storage buckets describe")
  [ -f "$FAKE/bucket" ] || { echo "ERROR: (gcloud.storage.buckets.describe) gs://x not found: 404." >&2; exit 1; } ;;
"storage buckets create") touch "$FAKE/bucket" ;;
esac
`

const fakeAz = `#!/bin/sh
echo "az $*" >> "$FAKE/log"
case "$1 $2 $3" in
"group show"*) [ -f "$FAKE/group" ] || { echo "ERROR: (ResourceGroupNotFound) Resource group 'apps' could not be found." >&2; exit 3; } ;;
"group create"*) touch "$FAKE/group" ;;
"storage account show")
  if [ -f "$FAKE/signed-out" ]; then echo "ERROR: Please run 'az login' to setup account." >&2; exit 1; fi
  [ -f "$FAKE/group" ] || { echo "ERROR: (ResourceGroupNotFound) Resource group 'apps' could not be found." >&2; exit 3; }
  [ -f "$FAKE/bucket" ] || { echo "ERROR: (ResourceNotFound) The Resource 'Microsoft.Storage/storageAccounts/x' was not found." >&2; exit 3; } ;;
"storage account create") echo "/subscriptions/s/resourceGroups/apps/providers/Microsoft.Storage/storageAccounts/x" ;;
"ad signed-in-user show")
  if [ -f "$FAKE/pipeline" ]; then echo "ERROR: /me request is only valid with delegated authentication flow." >&2; exit 1; fi
  echo "user-object-id" ;;
"account show"*) echo "app-id" ;;
"ad sp show")
  if [ -f "$FAKE/no-directory" ]; then echo "ERROR: Insufficient privileges to complete the operation." >&2; exit 1; fi
  echo "sp-object-id" ;;
"storage container-rm create") touch "$FAKE/bucket" ;;
esac
`

const planJSON = `{"resource_changes":[
 {"address":"module.eks.aws_eks_cluster.this[0]","mode":"managed","type":"aws_eks_cluster","name":"this","change":{"actions":["create"],"before":null,"after":{"name":"differently"}}},
 {"address":"aws_eks_node_group.a","mode":"managed","type":"aws_eks_node_group","name":"a","change":{"actions":["update"],"before":{"version":"1","x":1},"after":{"version":"2","x":1}}},
 {"address":"aws_vpc.b","mode":"managed","type":"aws_vpc","name":"b","change":{"actions":["delete","create"]}},
 {"address":"aws_vpc.c","mode":"managed","type":"aws_vpc","name":"c","change":{"actions":["no-op"]}},
 {"address":"data.aws_availability_zones.available","mode":"data","type":"aws_availability_zones","name":"available","change":{"actions":["read"]}}]}`

type fake struct {
	t   *testing.T
	dir string // $FAKE
	cfg Config
}

func newFake(t *testing.T, tools map[string]string) *fake {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake tools are shell scripts")
	}
	bin, state, work := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, version := range tools {
		write(filepath.Join(bin, name), fakeTool, 0o755)
		write(filepath.Join(state, name+".version"), version, 0o600)
	}
	write(filepath.Join(bin, "aws"), fakeAWS, 0o755)
	write(filepath.Join(bin, "gcloud"), fakeGcloud, 0o755)
	write(filepath.Join(bin, "az"), fakeAz, 0o755)
	for _, name := range googleCredentials {
		t.Setenv(name, "")
	}
	write(filepath.Join(state, "plan.json"), planJSON, 0o600)
	// Only the fakes and the shell's own tools are on PATH.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv("FAKE", state)
	f := &fake{t: t, dir: state, cfg: Config{Installation: "acme", Key: "cluster/cluster.tfstate", Dir: work, What: "the cluster of target prod",
		Target: Target{Name: "prod", Cloud: "aws", Account: "123456789012", Location: "eu-west-1", CLIProfile: "admin"}}}
	backend, err := Backend(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(work, BackendFile), string(backend), 0o644)
	write(filepath.Join(work, MainFile), "terraform {\n  backend \"s3\" {}\n}\n", 0o644)
	return f
}

func (f *fake) set(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) unset(name string) { _ = os.Remove(filepath.Join(f.dir, name)) }

// log returns the runs so far and forgets them.
func (f *fake) log() string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "log"))
	f.unset("log")
	return string(b)
}

func TestBackendAndBucketName(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11"})
	b, _ := Backend(f.cfg)
	for _, want := range []string{`bucket       = "differently-acme-prod-123456789012-state"`, `key          = "cluster/cluster.tfstate"`, `region       = "eu-west-1"`,
		"encrypt      = true", "use_lockfile = true"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("backend.hcl lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "admin") {
		t.Fatal("the CLI profile is never written into a generated file")
	}
	if StateAddress(f.cfg) != "s3://differently-acme-prod-123456789012-state/cluster/cluster.tfstate" {
		t.Fatal(StateAddress(f.cfg))
	}
	long := f.cfg
	long.Installation = strings.Repeat("a", 40)
	if name := StateBucket(long); len(name) > 63 || strings.HasSuffix(name, "-") {
		t.Fatalf("a bucket name within S3's limit: %q", name)
	}
	// Nothing free-form reaches a command line or a file.
	for name, change := range map[string]func(*Config){
		"installation": func(c *Config) { c.Installation = "Acme; rm" },
		"account":      func(c *Config) { c.Target.Account = "--profile=x" },
		"location":     func(c *Config) { c.Target.Location = "eu west" },
		"profile":      func(c *Config) { c.Target.CLIProfile = "-x" },
		"key":          func(c *Config) { c.Key = "../other.tfstate" },
		"cloud":        func(c *Config) { c.Target.Cloud = "azure" },
		"identity":     func(c *Config) { c.Target.Identity = "--impersonate" },
	} {
		bad := f.cfg
		change(&bad)
		if _, err := Backend(bad); err == nil {
			t.Fatalf("%s must be refused", name)
		}
		if _, err := (&Engine{}).Plan(t.Context(), bad, PlanOptions{}); err == nil {
			t.Fatalf("%s must be refused before anything runs", name)
		}
	}
	if f.log() != "" {
		t.Fatal("a refused configuration runs nothing")
	}
}

func TestCheckToolFloorAndChoice(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11", "terraform": "1.17.3"})
	for prefer, want := range map[string]string{"": "OpenTofu 1.13.11", "tofu": "OpenTofu 1.13.11", "terraform": "Terraform 1.17.3"} {
		info, err := CheckTool(t.Context(), nil, prefer)
		if err != nil || info.String() != want {
			t.Fatalf("prefer %q: %v %v", prefer, info, err)
		}
	}
	if _, err := CheckTool(t.Context(), nil, "pulumi"); err == nil {
		t.Fatal("only tofu and terraform")
	}
	f.set("tofu.version", "1.11.0")
	var refusal *Refusal
	if _, err := CheckTool(t.Context(), nil, ""); !errors.As(err, &refusal) || !strings.Contains(refusal.Fix, "Upgrade it to 1.11.1") {
		t.Fatalf("below the floor: %v", err)
	}
	f.set("tofu.version", "1.11.1-rc1")
	if _, err := CheckTool(t.Context(), nil, ""); err != nil {
		t.Fatalf("the floor itself: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := CheckTool(t.Context(), nil, ""); err == nil || !strings.Contains(err.Error(), "Neither `tofu` nor `terraform` is installed") {
		t.Fatalf("no tool: %v", err)
	}
}

func TestPlanPreviewsWithoutABucketAndAppliesTheSavedPlan(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11"})
	e := &Engine{}
	// A diff: the bucket is missing and nothing may be created, so the plan
	// is made against no state in a copy of the files.
	plan, err := e.Plan(t.Context(), f.cfg, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	log := f.log()
	if plan.NewStateBucket != "differently-acme-prod-123456789012-state" || strings.Contains(log, "create-bucket") || !strings.Contains(log, "[dir=.preview ") ||
		strings.Contains(log, "-backend-config") {
		t.Fatalf("a preview against no state: %+v\n%s", plan, log)
	}
	if !strings.Contains(log, "aws s3api head-bucket --bucket differently-acme-prod-123456789012-state --expected-bucket-owner 123456789012 --region eu-west-1 --profile admin") ||
		!strings.Contains(log, "tofu plan -no-color -input=false -lock-timeout=20s -out=") || !strings.Contains(log, "reviewed.tfplan -var differently_tool=tofu [dir=.preview auto=1 profile=admin token=]") {
		t.Fatalf("the commands of a preview:\n%s", log)
	}
	// Changes: no-ops and data reads are left out; actions are in plain words.
	var got []string
	for _, c := range plan.Changes {
		got = append(got, c.Action+" "+c.Address+" "+strings.Join(c.Changed(), ","))
	}
	if strings.Join(got, "\n") != "change aws_eks_node_group.a version\nreplace aws_vpc.b \ncreate module.eks.aws_eks_cluster.this[0] " {
		t.Fatalf("changes:\n%s", strings.Join(got, "\n"))
	}
	// A preview is never applied.
	if err := e.Apply(t.Context(), f.cfg, plan); err == nil || !strings.Contains(err.Error(), "cannot be applied") || strings.Contains(f.log(), "apply") {
		t.Fatalf("applying a preview: %v", err)
	}

	// An apply: the bucket is created first (private, versioned, labelled),
	// then the plan is saved and exactly that plan applied.
	plan, err = e.Plan(t.Context(), f.cfg, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	log = f.log()
	for _, want := range []string{
		"aws s3api create-bucket --bucket differently-acme-prod-123456789012-state --create-bucket-configuration LocationConstraint=eu-west-1 --region eu-west-1 --profile admin",
		"put-public-access-block", "BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true",
		"put-bucket-versioning", "Status=Enabled", "{Key=differently-installation,Value=acme}",
		"tofu init -no-color -input=false -reconfigure -backend-config=backend.hcl [dir=" + filepath.Base(f.cfg.Dir),
		"tofu output -json",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("an apply's plan lacks %q:\n%s", want, log)
		}
	}
	if plan.NewStateBucket != "" || plan.Dir != f.cfg.Dir {
		t.Fatalf("a plan against the real state: %+v", plan)
	}
	if err := e.Apply(t.Context(), f.cfg, plan); err != nil {
		t.Fatal(err)
	}
	log = f.log()
	_, applyArgs, found := strings.Cut(log, "tofu apply -no-color -input=false -lock-timeout=20s ")
	appliedPath, _, _ := strings.Cut(applyArgs, " [dir=")
	if !found || !filepath.IsAbs(appliedPath) {
		t.Fatalf("the saved plan is applied:\n%s", log)
	}
	if _, err := os.Stat(appliedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the saved plan is removed once applied")
	}
	// us-east-1 takes no location constraint.
	east := f.cfg
	east.Target.Location = "us-east-1"
	if c := strings.Join(StateBucketCommands(east)[0], " "); strings.Contains(c, "LocationConstraint") || !strings.HasSuffix(c, "--region us-east-1 --profile admin") {
		t.Fatal(c)
	}
	// An empty plan applies nothing.
	if err := e.Apply(t.Context(), f.cfg, Plan{}); err != nil || f.log() != "" {
		t.Fatal("an empty plan runs nothing")
	}
}

func TestApplyUsesTheReviewedClusterPlanAfterAnotherReview(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11"})
	f.set("bucket", "")
	e := &Engine{}
	first, err := e.Plan(t.Context(), f.cfg, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.set("plan.json", strings.ReplaceAll(planJSON, "aws_vpc.b", "aws_vpc.other"))
	if _, err := e.Plan(t.Context(), f.cfg, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(t.Context(), f.cfg, first); err != nil {
		t.Fatal(err)
	}
	applied, err := os.ReadFile(filepath.Join(f.dir, "applied"))
	if err != nil || string(applied) != planJSON {
		t.Fatalf("first review applied different cluster plan: %s (%v)", applied, err)
	}
}

func TestOneToolPerStateAndOutputs(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11", "terraform": "1.17.3"})
	// No bucket: no outputs, and nothing is initialised.
	out, err := (&Engine{}).Outputs(t.Context(), f.cfg)
	if err != nil || len(out) != 0 || strings.Contains(f.log(), "init") {
		t.Fatalf("outputs before any apply: %v %v", out, err)
	}
	if wrote, err := (&Engine{}).StateTool(t.Context(), f.cfg); err != nil || wrote != "" {
		t.Fatalf("no state has no tool: %q %v", wrote, err)
	}
	f.set("bucket", "")
	f.set("outputs", `{"differently_tool":{"value":"terraform"},"network":{"value":{"vpc_id":"vpc-1"}}}`)
	_, err = (&Engine{}).Plan(t.Context(), f.cfg, PlanOptions{})
	var refusal *Refusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "was written by `terraform`, and this would run `tofu`") || !strings.Contains(refusal.Fix, "DIFFERENTLY_TERRAFORM=terraform") {
		t.Fatalf("the other tool's state: %v", err)
	}
	if strings.Contains(f.log(), "tofu plan") {
		t.Fatal("the other tool's state is never planned against")
	}
	// The tool that wrote it may go on, and reads the outputs.
	e := &Engine{Tool: "terraform"}
	if _, err := e.Plan(t.Context(), f.cfg, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	out, err = e.Outputs(t.Context(), f.cfg)
	if err != nil || string(out["network"]) != `{"vpc_id":"vpc-1"}` {
		t.Fatalf("outputs: %s %v", out["network"], err)
	}
	// Either tool can say which one wrote the state.
	if wrote, err := (&Engine{}).StateTool(t.Context(), f.cfg); err != nil || wrote != "terraform" {
		t.Fatalf("the state's tool: %q %v", wrote, err)
	}
}

func TestProblemsAPersonCanActOn(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11"})
	e := &Engine{}
	plan := func() error {
		_, err := e.Plan(t.Context(), f.cfg, PlanOptions{CreateState: true})
		return err
	}
	f.set("forbidden", "")
	if err := plan(); err == nil || !strings.Contains(err.Error(), "exists and this sign-in may not use it") || strings.Contains(f.log(), "tofu init") {
		t.Fatalf("a bucket of someone else: %v", err)
	}
	f.unset("forbidden")
	f.set("expired", "")
	if err := plan(); err == nil || !strings.Contains(err.Error(), "Not signed in to AWS account 123456789012. Run `aws sso login --profile admin`") {
		t.Fatalf("an expired sign-in: %v", err)
	}
	f.unset("expired")
	f.set("locked", "")
	var locked *LockedError
	if err := plan(); !errors.As(err, &locked) || locked.ID != "6a1b-22" || locked.Who != "ci@runner" ||
		!strings.Contains(locked.Error(), "The state of the cluster of target prod is locked by ci@runner since 2026-12-02 10:00:00 UTC.") ||
		!strings.Contains(locked.Fix, "tofu -chdir="+f.cfg.Dir+" force-unlock 6a1b-22") {
		t.Fatalf("a locked state: %v", err)
	}
	f.unset("locked")
	f.set("wrong-account", "")
	if err := plan(); err == nil || !strings.Contains(err.Error(), "another account than target prod names (123456789012)") {
		t.Fatalf("a sign-in for another account: %v", err)
	}
}

// On Google Cloud the tool cannot read the gcloud sign-in: it gets a
// short-lived token from gcloud in its environment, the state is in a Cloud
// Storage bucket, and a pipeline's own credentials are left alone.
func TestGoogleCloudStateAndSignIn(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11"})
	f.cfg.Target = Target{Name: "prod", Cloud: "gcp", Account: "demo-project", Location: "us-central1-a", Identity: "ops@example.test"}
	backend, err := Backend(f.cfg)
	if err != nil || !strings.Contains(string(backend), `bucket = "differently-acme-prod-demo-project-state"`) || !strings.Contains(string(backend), `prefix = "cluster/cluster"`) ||
		strings.Contains(string(backend), "key") || strings.Contains(string(backend), "use_lockfile") {
		t.Fatalf("a Cloud Storage backend takes a bucket and a prefix: %v\n%s", err, backend)
	}
	if err := os.WriteFile(filepath.Join(f.cfg.Dir, BackendFile), backend, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.cfg.Dir, MainFile), []byte("terraform {\n  backend \"gcs\" {}\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if StateAddress(f.cfg) != "gs://differently-acme-prod-demo-project-state/cluster/cluster/default.tfstate" {
		t.Fatal(StateAddress(f.cfg))
	}
	var progress strings.Builder
	e := &Engine{Progress: &progress}
	plan, err := e.Plan(t.Context(), f.cfg, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	log := f.log()
	for _, want := range []string{
		"gcloud storage buckets describe gs://differently-acme-prod-demo-project-state --format=value(name) --project=demo-project --account=ops@example.test --quiet",
		"gcloud storage buckets create gs://differently-acme-prod-demo-project-state --location=us-central1 --uniform-bucket-level-access --public-access-prevention --project=demo-project",
		"gcloud storage buckets update gs://differently-acme-prod-demo-project-state --versioning --update-labels=managed-by=differently,differently-installation=acme",
		"gcloud auth print-access-token --account=ops@example.test --quiet",
		"tofu plan -no-color -input=false -lock-timeout=20s -out=",
		"reviewed.tfplan -var differently_tool=tofu [dir=" + filepath.Base(f.cfg.Dir) + " auto=1 profile= token=passed]",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("missing %q:\n%s", want, log)
		}
	}
	if strings.Contains(log+progress.String(), "ya29") {
		t.Fatal("the access token is never an argument or printed")
	}
	if err := e.Apply(t.Context(), f.cfg, plan); err != nil || !strings.Contains(f.log(), "token=passed") {
		t.Fatalf("apply runs with the token too: %v", err)
	}
	// A pipeline's credentials are used as they are.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/run/secrets/key.json")
	if _, err := e.Plan(t.Context(), f.cfg, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if log = f.log(); strings.Contains(log, "print-access-token") || strings.Contains(log, "token=passed") {
		t.Fatalf("credentials from the environment are left alone:\n%s", log)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	// Signed out: the refusal names the command, and the tool does not run.
	f.set("signed-out", "")
	_, err = e.Plan(t.Context(), f.cfg, PlanOptions{})
	var refusal *Refusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "Not signed in to Google Cloud for project demo-project. Run `gcloud auth login ops@example.test`") ||
		strings.Contains(f.log(), "tofu init") {
		t.Fatalf("signed out: %v", err)
	}
}

// On Azure the state is a blob in a storage account in the target's resource
// group, read through the az sign-in. The group is created only when it is
// missing, and nothing is created without CreateState.
func TestAzureStateAndSignIn(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11"})
	f.cfg.Target = Target{Name: "prod", Cloud: "azure", Account: "00000000-0000-0000-0000-000000000001", Location: "eastus", ResourceGroup: "apps"}
	account := StateBucket(f.cfg)
	if len(account) != 24 || !strings.HasPrefix(account, "dfy") || account != strings.ToLower(account) {
		t.Fatalf("a storage account name is 24 lower-case letters and digits: %q", account)
	}
	backend, err := Backend(f.cfg)
	for _, want := range []string{`storage_account_name = "` + account + `"`, `resource_group_name  = "apps"`, `container_name       = "tfstate"`,
		`key                  = "cluster/cluster.tfstate"`, "use_azuread_auth     = true", `subscription_id      = "00000000-0000-0000-0000-000000000001"`} {
		if err != nil || !strings.Contains(string(backend), want) {
			t.Fatalf("the backend has no %s: %v\n%s", want, err, backend)
		}
	}
	if strings.Contains(string(backend), "access_key") || strings.Contains(string(backend), "sas_token") {
		t.Fatal("the backend holds no credential")
	}
	if StateAddress(f.cfg) != "https://"+account+".blob.core.windows.net/tfstate/cluster/cluster.tfstate" {
		t.Fatal(StateAddress(f.cfg))
	}
	if strings.Contains(string(backend), "tenant_id") {
		t.Fatal("a target with no tenant leaves the tenant to the sign-in")
	}
	other := f.cfg
	other.Target.Tenant = "11111111-2222-3333-4444-555555555555"
	if b, err := Backend(other); err != nil || !strings.Contains(string(b), `tenant_id            = "11111111-2222-3333-4444-555555555555"`) {
		t.Fatalf("a target's tenant reaches the backend: %v\n%s", err, b)
	}
	if StateBucket(other) != account {
		t.Fatal("a tenant does not rename the state's storage account")
	}
	other.Target.Tenant = "contoso; rm"
	if _, err := Backend(other); err == nil {
		t.Fatal("a tenant is checked before it reaches a file")
	}
	bad := f.cfg
	bad.Target.ResourceGroup = "apps; rm"
	if _, err := Backend(bad); err == nil {
		t.Fatal("a resource group is checked before it reaches a file or a command")
	}
	if err := os.WriteFile(filepath.Join(f.cfg.Dir, BackendFile), backend, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.cfg.Dir, MainFile), []byte("terraform {\n  backend \"azurerm\" {}\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &Engine{}
	// A diff creates nothing, not even the resource group.
	plan, err := e.Plan(t.Context(), f.cfg, PlanOptions{})
	log := f.log()
	if err != nil || plan.NewStateBucket != account || strings.Contains(log, " create") ||
		!strings.Contains(log, "az storage account show --name "+account+" --resource-group apps --query id --output tsv --subscription 00000000-0000-0000-0000-000000000001 --only-show-errors") ||
		!strings.Contains(log, "[dir=.preview auto=1 profile= token= subscription=00000000-0000-0000-0000-000000000001]") {
		t.Fatalf("a preview: %v\n%s", err, log)
	}
	// A target's tenant reaches the tool's environment.
	inTenant := f.cfg
	inTenant.Target.Tenant = "11111111-2222-3333-4444-555555555555"
	if _, err := e.Plan(t.Context(), inTenant, PlanOptions{}); err != nil || !strings.Contains(f.log(), " tenant=11111111-2222-3333-4444-555555555555]") {
		t.Fatalf("a preview in a named tenant: %v\n%s", err, f.log())
	}
	// An apply creates the group, the account and its container, and gives
	// the person the blob role.
	plan, err = e.Plan(t.Context(), f.cfg, PlanOptions{CreateState: true})
	log = f.log()
	for _, want := range []string{
		"az group create --name apps --location eastus --tags managed-by=differently differently-installation=acme",
		"az storage account create --name " + account + " --resource-group apps --location eastus --sku Standard_LRS --kind StorageV2 --min-tls-version TLS1_2 --allow-blob-public-access false --allow-shared-key-access false",
		"az storage account blob-service-properties update --account-name " + account + " --resource-group apps --enable-versioning true",
		"az role assignment create --assignee-object-id user-object-id --assignee-principal-type User --role Storage Blob Data Contributor --scope /subscriptions/s/resourceGroups/apps/providers/Microsoft.Storage/storageAccounts/x",
		"az storage container-rm create --storage-account " + account + " --resource-group apps --name tfstate",
		"tofu init -no-color -input=false -reconfigure -backend-config=backend.hcl",
	} {
		if err != nil || !strings.Contains(log, want) {
			t.Fatalf("creating the state: %v\nno %s in\n%s", err, want, log)
		}
	}
	if plan.NewStateBucket != "" {
		t.Fatal("the plan is against the real state")
	}
	if strings.Contains(log, "--auth-mode login") {
		t.Fatalf("creating the state needs no data role, which may not have applied yet:\n%s", log)
	}
	// An existing group is never created again or retagged, and a pipeline's
	// service principal gets the role as a service principal.
	f.unset("bucket")
	f.set("pipeline", "")
	if _, err := e.Plan(t.Context(), f.cfg, PlanOptions{CreateState: true}); err != nil {
		t.Fatal(err)
	}
	if log = f.log(); strings.Contains(log, "az group create") || !strings.Contains(log, "az storage container-rm create") ||
		!strings.Contains(log, "az role assignment create --assignee-object-id sp-object-id --assignee-principal-type ServicePrincipal --role Storage Blob Data Contributor") {
		t.Fatalf("an existing group, a pipeline:\n%s", log)
	}
	// The role may not have applied when the state is first read: that read
	// is tried again, and only right after the state was created.
	f.unset("bucket")
	f.set("role-pending", "")
	waits := 0
	waiting := &Engine{Sleep: func(context.Context, time.Duration) error { waits++; return nil }}
	if _, err := waiting.Plan(t.Context(), f.cfg, PlanOptions{CreateState: true}); err != nil || waits != 1 {
		t.Fatalf("a role that applies a moment later: %d waits, %v", waits, err)
	}
	f.set("role-pending", "")
	if _, err := waiting.Plan(t.Context(), f.cfg, PlanOptions{CreateState: true}); !errors.As(err, new(*Refusal)) || waits != 1 || !strings.Contains(err.Error(), "may not read the state") {
		t.Fatalf("an existing state this sign-in may not read is refused at once: %d waits, %v", waits, err)
	}
	f.log()
	// One that may not read its own directory entry gets no role assignment.
	f.unset("bucket")
	f.set("no-directory", "")
	if _, err := e.Plan(t.Context(), f.cfg, PlanOptions{CreateState: true}); err != nil {
		t.Fatal(err)
	}
	if log = f.log(); strings.Contains(log, "role assignment") || !strings.Contains(log, "az storage container-rm create") {
		t.Fatalf("a pipeline that cannot read the directory:\n%s", log)
	}
	f.set("signed-out", "")
	_, err = e.Plan(t.Context(), f.cfg, PlanOptions{})
	var refusal *Refusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "Not signed in to Azure subscription 00000000-0000-0000-0000-000000000001. Run `az login`") {
		t.Fatalf("signed out: %v", err)
	}
	for _, c := range StateBucketCommands(f.cfg) {
		if c[0] != "az" || !slices.Contains(c, "--subscription") {
			t.Fatalf("a command a plan shows: %v", c)
		}
	}
}

// A plan limited to some resources asks the tool for those and what they
// depend on, and is applied as any plan is.
func TestPlanWithTargets(t *testing.T) {
	f := newFake(t, map[string]string{"tofu": "1.13.11"})
	f.set("bucket", "")
	e := &Engine{}
	plan, err := e.Plan(t.Context(), f.cfg, PlanOptions{Targets: []string{`google_secret_manager_secret.key`, `google_cloud_run_v2_job.app_migrate`}})
	if err != nil {
		t.Fatal(err)
	}
	if log := f.log(); !strings.Contains(log, "-var differently_tool=tofu -target=google_secret_manager_secret.key -target=google_cloud_run_v2_job.app_migrate [") {
		t.Fatalf("the plan names no targets:\n%s", log)
	}
	if err := e.Apply(t.Context(), f.cfg, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Plan(t.Context(), f.cfg, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if log := f.log(); strings.Contains(log, "-target") {
		t.Fatalf("a plan of everything names a target:\n%s", log)
	}
}

// A refused state bucket names the account and the permission the CLI
// quoted, and the roles on that bucket an owner gives; it never says to
// remove the bucket, which holds the target's state.
func TestARefusedStateBucketNamesTheAccountAndItsRoles(t *testing.T) {
	gcs := "ERROR: (gcloud.storage.buckets.describe) HTTPError 403: dev-runner@acme-prod.iam.gserviceaccount.com does not have storage.buckets.get access to the Google Cloud Storage bucket. Permission 'storage.buckets.get' denied on resource (or it may not exist)."
	message, fix := StateBucketRefusal("gcp", "differently-acme-prod-state", "acme-prod", gcs)
	for _, want := range []string{"dev-runner@acme-prod.iam.gserviceaccount.com may not use it (it lacks storage.buckets.get)", "so it stays"} {
		if !strings.Contains(message, want) {
			t.Errorf("gcp message lacks %q: %s", want, message)
		}
	}
	for _, want := range []string{"Ask an owner of project acme-prod", "gcloud storage buckets add-iam-policy-binding gs://differently-acme-prod-state --member=serviceAccount:dev-runner@acme-prod.iam.gserviceaccount.com --role=roles/storage.objectUser", "roles/storage.legacyBucketReader"} {
		if !strings.Contains(fix, want) {
			t.Errorf("gcp fix lacks %q: %s", want, fix)
		}
	}
	message, fix = StateBucketRefusal("aws", "differently-acme-state", "123456789012", "An error occurred (403) when calling the HeadBucket operation: Forbidden")
	if !strings.Contains(message, "exists and this sign-in may not use it, or it belongs to an account other than 123456789012") || !strings.Contains(fix, "s3:GetObject, s3:PutObject and s3:DeleteObject on arn:aws:s3:::differently-acme-state/*") {
		t.Errorf("aws: %s / %s", message, fix)
	}
	for _, said := range []string{message, fix} {
		if strings.Contains(strings.ToLower(said), "remove") {
			t.Errorf("advises removing the state bucket: %s", said)
		}
	}
}
