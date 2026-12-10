package needs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/tfrun"
)

// The Terraform tool is a prerequisite, installed by the person like helm
// and the cloud CLIs. The engine uses whichever of tofu and terraform is
// installed, and never downloads or ships one.

// ToolInfo is the installed tool, for `differently doctor` and a plan's heading.
type ToolInfo struct {
	Name    string // tofu or terraform
	Product string // OpenTofu or Terraform
	Version string
	Path    string
}

func (t ToolInfo) String() string { return t.Product + " " + t.Version }

const installToolFix = "Install OpenTofu (https://opentofu.org/docs/intro/install/) or Terraform (https://developer.hashicorp.com/terraform/install), " + ToolFloor + " or later."

// CheckTool finds the installed tool and checks its version. prefer is
// "tofu", "terraform" or "" to take what is installed, tofu first.
func CheckTool(ctx context.Context, run Runner, prefer string) (ToolInfo, error) {
	if run == nil {
		run = execRunner{}
	}
	var candidates []string
	switch prefer {
	case "":
		candidates = []string{"tofu", "terraform"}
	case "tofu", "terraform":
		candidates = []string{prefer}
	default:
		return ToolInfo{}, refuse("Use tofu or terraform.", "%q is not a Terraform tool.", prefer)
	}
	for _, name := range candidates {
		path, err := run.LookPath(name)
		if err != nil {
			continue
		}
		stdout, stderr, err := run.Run(ctx, Command{Name: name, Args: []string{"version", "-json"}})
		if err != nil {
			return ToolInfo{}, fmt.Errorf("%s version: %s", name, lastLines(string(stderr), err))
		}
		var v struct {
			Version string `json:"terraform_version"`
		}
		if err := json.Unmarshal(stdout, &v); err != nil || v.Version == "" {
			return ToolInfo{}, fmt.Errorf("%s version -json did not say its version", name)
		}
		info := ToolInfo{Name: name, Product: map[string]string{"tofu": "OpenTofu", "terraform": "Terraform"}[name], Version: v.Version, Path: path}
		if versionLess(v.Version, ToolFloor) {
			return info, refuse("Upgrade it to "+ToolFloor+" or later.", "%s is installed, and stacks with a managed need want %s or later.", info, ToolFloor)
		}
		return info, nil
	}
	if prefer != "" {
		return ToolInfo{}, refuse(installToolFix, "`%s` is not installed.", prefer)
	}
	return ToolInfo{}, refuse(installToolFix, "Neither `tofu` nor `terraform` is installed, and a stack with a managed need wants one.")
}

// versionLess compares dotted versions by their first three numbers; a
// pre-release suffix is ignored.
func versionLess(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func versionParts(v string) [3]int {
	var out [3]int
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	for i, p := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(p)
	}
	return out
}

// Change actions, in the words `differently diff` uses.
const (
	ActionCreate  = "create"
	ActionChange  = "change"
	ActionReplace = "replace"
	ActionDestroy = "destroy"
)

// Change is one resource the plan would create, change, replace or destroy.
type Change struct {
	Role    string // the need it belongs to; "" for the stack's own
	Action  string
	Type    string // Terraform's resource type
	Name    string // the resource's own name where the plan knows it
	Address string
	// Primary marks the need itself (the database), not what surrounds it.
	Primary bool
	// Effect is what the change does to the running need. Set on a primary
	// resource that changes or is replaced.
	Effect Effect
	// Changed lists the attributes of a primary resource that differ.
	Changed []string
	// Removed marks a need's own resource whose need the request no longer
	// has as a managed one: it would be deleted because it left the file.
	Removed bool
	// FinalBackupDays is how long Cloud SQL keeps the backup it takes of
	// an instance this change deletes; 0 when it takes none.
	FinalBackupDays int
	// FinalSnapshot is the snapshot RDS takes of a database this change
	// deletes, and keeps until someone deletes it; "" when it takes none.
	FinalSnapshot string
	// What says what a resource is for, when its type and name do not: the
	// Workload Identity binding that lets a Kubernetes service account take
	// a Google service account.
	What string
}

// Plan is what applying would do.
type Plan struct {
	Tool    ToolInfo
	Dir     string
	Changes []Change
	// Irreversible is what cannot be undone, from the recipes of the needs
	// that change, plus a line for each database that would be replaced.
	Irreversible []string
	// NewStateBucket is the bucket that does not exist yet and an apply
	// creates first. A plan made without it is a preview against no state:
	// everything is a create, and it cannot be applied as it is.
	NewStateBucket string
	// Unchecked is set when the stack has no managed need and the engine
	// could not look for what an earlier apply may have left: why it could
	// not. Nothing is planned, and nothing is deleted.
	Unchecked string
	// Protected says, for each resource the plan would delete that its
	// cloud refuses to delete as it is now, why: read from the state, not
	// from the setup file, which may say otherwise until it is applied.
	Protected []string
	saved     []byte
}

// PlanOptions say what a plan may do besides read.
type PlanOptions struct {
	// CreateState lets the plan create the target's state bucket when it is
	// missing. `differently diff` leaves it false and changes nothing;
	// `differently apply` sets it once the person has said yes.
	CreateState bool
	// NoLock plans without taking the state's lock (tfrun.PlanOptions).
	NoLock bool
	// Destroy plans deleting everything the state holds (the tool's
	// -destroy): differently remove. It never creates the state bucket;
	// with none, nothing was applied and the plan is empty.
	Destroy bool
}

// Empty reports whether applying would change nothing.
func (p Plan) Empty() bool { return len(p.Changes) == 0 }

// Plan renders the stack's managed needs and asks the installed tool what
// applying them would change. It changes nothing in the cloud, except that
// with CreateState it creates the target's state bucket when that is
// missing. Without CreateState a missing bucket is reported in
// NewStateBucket and the plan is a preview against no state.
//
// A stack with no managed need and no state returns an empty plan and needs
// no tool, unless it runs on a container service, whose stack identity is
// always planned. One whose needs left the file after an apply is planned
// from its state: the plan removes what is left, and says so.
func (e *Engine) Plan(ctx context.Context, req Request, opts PlanOptions) (Plan, error) {
	if e.InCluster {
		return Plan{}, refuse("", "The updater in the cluster plans nothing: an update whose needs would change waits for a person.")
	}
	res, err := e.Resolve(req)
	if err != nil {
		return Plan{}, err
	}
	if !planned(req, res) {
		// A stack whose managed needs all left the file may still have what
		// an earlier apply created. Only then is there anything to plan:
		// removing it, which the plan marks and the caller decides.
		left, err := e.stateExists(ctx, req)
		if err != nil {
			// Not knowing deletes nothing: say so and plan nothing.
			return Plan{Dir: e.dir(req), Unchecked: err.Error()}, nil
		}
		if !left {
			return Plan{Dir: e.dir(req)}, nil
		}
	}
	tool, err := CheckTool(ctx, e.runner(), e.Tool)
	if err != nil {
		return Plan{}, err
	}
	unlock, err := tfrun.LockDir(ctx, e.dir(req))
	if err != nil {
		return Plan{}, err
	}
	defer unlock()
	dir, files, err := e.render(req, res)
	if err != nil {
		return Plan{}, err
	}
	if err := e.edit(dir, stateKey(req), files); err != nil {
		return Plan{}, err
	}
	return e.planDir(ctx, req, tool, dir, opts, res)
}

// planDir plans the configuration written in dir against its state in the
// target's bucket, or against no state when the bucket is missing and opts
// does not let the plan create it.
func (e *Engine) planDir(ctx context.Context, req Request, tool ToolInfo, dir string, opts PlanOptions, res Resolution, extra ...string) (Plan, error) {
	noLock, err := tfrun.NoStateLock(ctx, opts.NoLock, opts.CreateState)
	if err != nil {
		return Plan{}, err
	}
	if opts.Destroy && opts.CreateState {
		return Plan{}, errors.New("a plan that destroys may not create the state bucket")
	}
	exists, err := e.stateBucketExists(ctx, req)
	if err != nil {
		return Plan{}, err
	}
	preview := ""
	switch {
	case !exists && opts.Destroy:
		// No bucket, so no state: nothing to destroy.
		return Plan{Tool: tool, Dir: dir}, nil
	case exists:
	case opts.CreateState:
		if err := e.createStateBucket(ctx, req); err != nil {
			return Plan{}, err
		}
	default:
		// Nothing may be created: plan against an empty local state, in a
		// copy of the files that is never applied.
		preview = StateBucket(req)
		if dir, err = previewDir(dir); err != nil {
			return Plan{}, err
		}
	}
	if err := e.init(ctx, req, tool, dir, preview != ""); err != nil {
		return Plan{}, err
	}
	if preview == "" {
		if err := e.checkStateTool(ctx, req, tool, dir); err != nil {
			return Plan{}, err
		}
	}
	planFile, cleanup, err := tfrun.TempPlanFile(nil)
	if err != nil {
		return Plan{}, err
	}
	defer cleanup()
	args := append(append([]string{"plan", "-input=false"}, tfrun.LockArgs(noLock)...), "-out="+planFile, "-var", "differently_tool="+tool.Name)
	args = append(args, extra...)
	if opts.Destroy {
		args = append(args, "-destroy")
	}
	_, stderr, err := e.tool(ctx, req, tool, dir, args...)
	if err != nil {
		return Plan{}, toolProblem(req, tool, dir, "plan", stderr, err)
	}
	stdout, stderr, err := e.run(ctx, req, tool, dir, []string{"show", "-json", planFile}, false)
	if err != nil {
		return Plan{}, toolProblem(req, tool, dir, "show", stderr, err)
	}
	plan, err := parsePlan(stdout, req, res)
	if err != nil {
		return Plan{}, err
	}
	plan.Tool, plan.Dir, plan.NewStateBucket = tool, dir, preview
	if preview == "" && !plan.Empty() {
		plan.saved, err = tfrun.ReadPlanFile(planFile)
		if err != nil {
			return Plan{}, err
		}
	}
	return plan, nil
}

var backendRE = regexp.MustCompile(`backend "[a-z0-9]+" \{\}`)

// previewDir copies the rendered files beside themselves with a local
// backend in place of the bucket, so a first plan needs no bucket.
func previewDir(dir string) (string, error) {
	preview := filepath.Join(dir, ".preview")
	if err := os.RemoveAll(preview); err != nil {
		return "", err
	}
	if err := os.MkdirAll(preview, 0o755); err != nil {
		return "", err
	}
	main, err := os.ReadFile(filepath.Join(dir, mainFile))
	if err != nil {
		return "", err
	}
	main = backendRE.ReplaceAll(main, []byte(`backend "local" {}`))
	return preview, os.WriteFile(filepath.Join(preview, mainFile), main, 0o644)
}

// Apply applies exactly the plan that was shown: the saved plan file, which
// the tool refuses if the state changed since.
func (e *Engine) Apply(ctx context.Context, req Request, plan Plan) error {
	if e.InCluster {
		return refuse("", "The updater in the cluster applies nothing.")
	}
	if plan.Empty() {
		return nil
	}
	if plan.saved == nil {
		return refuse("Plan again with CreateState, then apply that plan.", "This plan is a preview made before the state bucket %s existed, and cannot be applied.", plan.NewStateBucket)
	}
	unlock, err := tfrun.LockDir(ctx, plan.Dir)
	if err != nil {
		return err
	}
	defer unlock()
	switch req.Target.Cloud {
	case "azure":
		if err := e.registerAzureProviders(ctx, req); err != nil {
			return err
		}
	case "gcp":
		if err := e.enableGoogleServices(ctx, req); err != nil {
			return err
		}
	}
	planFile, cleanup, err := tfrun.TempPlanFile(plan.saved)
	if err != nil {
		return err
	}
	defer cleanup()
	_, stderr, err := e.tool(ctx, req, plan.Tool, plan.Dir, "apply", "-input=false", "-lock-timeout=20s", planFile)
	if err != nil {
		problem := toolProblem(req, plan.Tool, plan.Dir, "apply", stderr, err)
		if hint := tfrun.RecoveryHint(plan.Tool.Name, plan.Dir, stderr); hint != "" {
			return fmt.Errorf("%w. %s", problem, hint)
		}
		return problem
	}
	return nil
}

func (e *Engine) init(ctx context.Context, req Request, tool ToolInfo, dir string, local bool) error {
	args := []string{"init", "-input=false", "-reconfigure"}
	if !local {
		args = append(args, "-backend-config="+backendFile)
	}
	_, stderr, err := e.tool(ctx, req, tool, dir, args...)
	if err != nil {
		return toolProblem(req, tool, dir, "init", stderr, err)
	}
	return nil
}

// checkStateTool refuses a state the other tool wrote. OpenTofu and
// Terraform no longer share a state format, and switching in place can lose
// what one of them does not understand.
func (e *Engine) checkStateTool(ctx context.Context, req Request, tool ToolInfo, dir string) error {
	wrote, err := e.stateTool(ctx, req, tool, dir)
	if err != nil {
		return err
	}
	if wrote != "" && wrote != tool.Name {
		return refuse(fmt.Sprintf("Install `%s`, or choose it if both are installed (DIFFERENTLY_TERRAFORM=%s).", wrote, wrote),
			"The state of stack %s on %s was written by `%s`, and this would run `%s`. The two do not share a state format.", req.Stack, req.Target.Name, wrote, tool.Name)
	}
	return nil
}

// StateTool says which tool wrote the state of the stack's needs on the
// target: "tofu", "terraform", or "" when there is no state yet. It reads
// the state and changes nothing.
func (e *Engine) StateTool(ctx context.Context, req Request) (string, error) {
	res, err := e.Resolve(req)
	if err != nil || !planned(req, res) {
		return "", err
	}
	tool, err := CheckTool(ctx, e.runner(), e.Tool)
	if err != nil {
		return "", err
	}
	if exists, err := e.stateBucketExists(ctx, req); err != nil || !exists {
		return "", err
	}
	unlock, err := tfrun.LockDir(ctx, e.dir(req))
	if err != nil {
		return "", err
	}
	defer unlock()
	dir, _, err := e.render(req, res)
	if err != nil {
		return "", err
	}
	if err := e.init(ctx, req, tool, dir, false); err != nil {
		return "", err
	}
	return e.stateTool(ctx, req, tool, dir)
}

// stateTool reads the tool recorded in the state the folder is set up for.
func (e *Engine) stateTool(ctx context.Context, req Request, tool ToolInfo, dir string) (string, error) {
	stdout, stderr, err := e.run(ctx, req, tool, dir, []string{"output", "-json"}, false)
	if err != nil {
		return "", toolProblem(req, tool, dir, "output", stderr, err)
	}
	var outputs map[string]struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(stdout, &outputs); err != nil {
		return "", nil // no state yet
	}
	var wrote string
	if o, ok := outputs["differently_tool"]; ok {
		_ = json.Unmarshal(o.Value, &wrote)
	}
	return wrote, nil
}

// Connection is how an application reaches a need. No field holds a secret:
// Password is a reference the caller resolves when it writes the Secret.
type Connection struct {
	Host     string
	Port     int
	Database string
	Username string
	// Password says where the password is, never what it is:
	// "aws-secretsmanager:ARN#password" is the `password` key of the JSON
	// secret with that ARN.
	Password string
	// Scheme is the URL scheme the application's driver expects: mysql, rediss.
	Scheme string
	// TLS is verify-full for every database and cache: the application
	// checks the server's certificate and its name (CheckVerified).
	TLS string
	// CACertificateURLs are where the authorities that sign the server's
	// certificate are published, each on a host FetchPublished allows.
	CACertificateURLs []string
	// CACertificateRef names a certificate authority the cloud keeps for
	// this one instance, read with CACertificate. It is not a secret.
	CACertificateRef string

	// What an objectStorage need has instead: the bucket, where its S3 API
	// answers, and the identity whose access key is the credential (an IAM
	// user, or the stack identity's service account on Google Cloud). The
	// key is not here: NewAccessKey makes it.
	Bucket, Region, Endpoint string
	AccessKeyUser            string
	// On Azure: the storage account and its address, whose container is
	// Bucket. It is reached as the stack identity, with no key, either by
	// the application itself or through the S3 gateway; Path says which.
	Account, AccountURL string
	Path                *BucketPath
}

// URL is the connection URL with the password filled in. The result is a
// secret: write it into the Secret and nowhere else.
func (c Connection) URL(password string) string {
	u := url.URL{Scheme: c.Scheme, Host: net.JoinHostPort(c.Host, strconv.Itoa(c.Port))}
	if c.Database != "" {
		u.Path = "/" + c.Database
	}
	if c.Username != "" || password != "" {
		u.User = url.UserPassword(c.Username, password)
	}
	return u.String()
}

const awsSecretPrefix = "aws-secretsmanager:"

// ErrSecretDenied is in the error Secret gives when the cloud refuses the
// signed-in identity a secret's value and nothing else is wrong. A pull
// request's identity is given the right to read everything of a stack but
// its secrets, so a diff run as one says the secrets were not compared
// where another failure stops it.
var ErrSecretDenied = errors.New("this identity may not read the secret")

// AccessDenied reports whether what a cloud's CLI printed says the
// identity is signed in and not allowed, and only that: not signed in, not
// found and a service that is turned off are other answers.
func AccessDenied(cloud, output string) bool {
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(output, w) {
				return true
			}
		}
		return false
	}
	switch cloud {
	case "aws":
		return has("AccessDenied", "is not authorized to perform")
	case "gcp":
		// A service that is off answers PERMISSION_DENIED too.
		return has("PERMISSION_DENIED", "does not have permission", "IAM_PERMISSION_DENIED") && !has("SERVICE_DISABLED", "has not been used in project", "it is disabled")
	case "azure":
		// Not every Forbidden: a key vault's firewall answers it too, and
		// that is the network's refusal, not the identity's.
		return has("Caller is not authorized to perform action on resource", "ForbiddenByRbac", "AuthorizationFailed", "does not have authorization to perform action",
			"does not have secrets get permission", "does not have secrets list permission")
	}
	return false
}

// secretProblem is why a secret's value could not be read: problem, marked
// ErrSecretDenied when the cloud refused the identity.
func secretProblem(req Request, stderr []byte, problem error) error {
	if AccessDenied(req.Target.Cloud, string(stderr)) {
		return fmt.Errorf("%w: %v", ErrSecretDenied, problem)
	}
	return problem
}

// Secret reads the value a Connection's Password refers to, with the cloud's
// CLI as the target. The value is returned and nothing else: it is not
// written to the cache, to Progress or into an error. A read the cloud
// refuses this identity is ErrSecretDenied.
func (e *Engine) Secret(ctx context.Context, req Request, ref string) (string, error) {
	if name, ok := strings.CutPrefix(ref, gcpSecretPrefix); ok {
		// projects/P/secrets/NAME
		stdout, stderr, err := e.cli(ctx, req, "gcloud", "secrets", "versions", "access", "latest", "--secret", name[strings.LastIndex(name, "/")+1:])
		if err != nil {
			return "", secretProblem(req, stderr, gcpProblem(req, string(stderr), err))
		}
		return strings.TrimRight(string(stdout), "\r\n"), nil
	}
	if name, ok := strings.CutPrefix(ref, azureSecretPrefix); ok {
		vault, secret, _ := strings.Cut(name, "/")
		stdout, stderr, err := e.cli(ctx, req, "az", "keyvault", "secret", "show", "--vault-name", vault, "--name", secret, "--query", "value", "--output", "tsv")
		if err != nil {
			return "", secretProblem(req, stderr, azureProblem(req, string(stderr), err))
		}
		return strings.TrimRight(string(stdout), "\r\n"), nil
	}
	if name, ok := strings.CutPrefix(ref, gcpTokenPrefix); ok {
		return e.memorystoreToken(ctx, req, name)
	}
	if name, ok := strings.CutPrefix(ref, azureRedisKeyPrefix); ok {
		group, cache, _ := strings.Cut(name, "/")
		stdout, stderr, err := e.cli(ctx, req, "az", "redisenterprise", "database", "list-keys", "--cluster-name", cache, "--resource-group", group, "--query", "primaryKey", "--output", "tsv")
		if err != nil {
			return "", secretProblem(req, stderr, azureProblem(req, string(stderr), err))
		}
		return nonEmptySecret(stdout, "Azure returned no access key for the cache "+cache)
	}
	if !strings.HasPrefix(ref, awsSecretPrefix) {
		return "", refuse("", "This is not a reference the needs engine can read.")
	}
	arn, key, _ := strings.Cut(strings.TrimPrefix(ref, awsSecretPrefix), "#")
	stdout, stderr, err := e.cli(ctx, req, "aws", "secretsmanager", "get-secret-value", "--secret-id", arn, "--query", "SecretString", "--output", "text")
	if err != nil {
		return "", secretProblem(req, stderr, awsProblem(req, string(stderr), err))
	}
	value := strings.TrimRight(string(stdout), "\r\n")
	if key == "" {
		return value, nil
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(value), &fields); err != nil {
		return "", fmt.Errorf("the secret %s is not JSON", arn)
	}
	s, ok := fields[key].(string)
	if !ok || s == "" {
		return "", fmt.Errorf("the secret %s has no %s", arn, key)
	}
	return s, nil
}

const gcpCAPrefix = "gcp-memorystore-ca:"

// CACertificate reads the certificate authority a Connection's
// CACertificateRef names: on Google Cloud, the one that signs a Memorystore
// instance's server certificate, which no default trust store holds.
func (e *Engine) CACertificate(ctx context.Context, req Request, ref string) (string, error) {
	name, ok := strings.CutPrefix(ref, gcpCAPrefix)
	parts := strings.Split(name, "/")
	if !ok || len(parts) != 6 || parts[2] != "locations" || parts[4] != "instances" {
		return "", refuse("", "This is not a certificate authority the needs engine can read.")
	}
	stdout, stderr, err := e.cli(ctx, req, "gcloud", "memorystore", "instances", "get-certificate-authority", parts[5], "--location", parts[3], "--format", "json")
	if err != nil {
		return "", gcpProblem(req, string(stderr), err)
	}
	var out struct {
		ManagedServerCA struct {
			CACerts []struct {
				Certificates []string `json:"certificates"`
			} `json:"caCerts"`
		} `json:"managedServerCa"`
	}
	if err := json.Unmarshal(stdout, &out); err != nil {
		return "", fmt.Errorf("gcloud gave no certificate authority for the cache %s: %w", parts[5], err)
	}
	var pems []string
	for _, ca := range out.ManagedServerCA.CACerts {
		for _, c := range ca.Certificates {
			pems = append(pems, strings.TrimSpace(c))
		}
	}
	if len(pems) == 0 {
		return "", fmt.Errorf("gcloud gave no certificate authority for the cache %s", parts[5])
	}
	return strings.Join(pems, "\n") + "\n", nil
}

// memorystoreToken reads the first token of a Memorystore instance's default
// user. name is projects/P/locations/L/instances/I. Older gcloud releases
// have the command in the alpha track only, so that form is tried second.
func (e *Engine) memorystoreToken(ctx context.Context, req Request, name string) (string, error) {
	parts := strings.Split(name, "/")
	if len(parts) != 6 || parts[2] != "locations" || parts[4] != "instances" {
		return "", refuse("", "This is not a reference the needs engine can read.")
	}
	args := []string{"memorystore", "instances", "token-auth-users", "auth-tokens", "describe", gcpFirstToken,
		"--instance", parts[5], "--location", parts[3], "--token-auth-user", gcpCacheUser, "--format", "value(token)"}
	stdout, stderr, err := e.cli(ctx, req, "gcloud", args...)
	if err != nil && strings.Contains(string(stderr), "Invalid choice") {
		stdout, stderr, err = e.cli(ctx, req, "gcloud", append([]string{"alpha"}, args...)...)
	}
	if err != nil {
		if strings.Contains(string(stderr), "Invalid choice") {
			return "", refuse("Update it with `gcloud components update`, then try again.", "This `gcloud` cannot read a Memorystore token.")
		}
		return "", secretProblem(req, stderr, gcpProblem(req, string(stderr), err))
	}
	return nonEmptySecret(stdout, "Google Cloud returned no token for the cache "+parts[5])
}

// nonEmptySecret is a CLI's answer as a secret, refused when it is empty: an
// empty password in a Secret would look like success.
func nonEmptySecret(stdout []byte, problem string) (string, error) {
	value := strings.TrimRight(string(stdout), "\r\n")
	if value == "" {
		return "", fmt.Errorf("%s", problem)
	}
	return value, nil
}

// Outputs reads the connection of each managed need from the state. It needs
// the tool and a state that an apply has written.
func (e *Engine) Outputs(ctx context.Context, req Request) (map[string]Connection, error) {
	res, err := e.Resolve(req)
	if err != nil {
		return nil, err
	}
	out := map[string]Connection{}
	if !res.Managed() {
		return out, nil
	}
	var outputs map[string]json.RawMessage
	if e.InCluster {
		// The updater reads the state object; it runs no tool.
		outputs, err = e.readStateOutputs(ctx, req)
	} else {
		outputs, err = e.outputsOf(ctx, req, e.dir(req), func() (map[string][]byte, error) {
			_, files, err := e.render(req, res)
			return files, err
		})
	}
	if err != nil {
		return nil, err
	}
	for _, n := range res.Needs {
		if n.Provider != ProviderManaged {
			continue
		}
		o, ok := outputs[n.Role]
		if !ok {
			return nil, refuse("Run `differently apply` first.", "The %s of stack %s has not been created on %s yet.", n.Role, req.Stack, req.Target.Name)
		}
		var value map[string]any
		if err := json.Unmarshal(o, &value); err != nil {
			return nil, fmt.Errorf("the %s output is not an object", n.Role)
		}
		c, err := findRecipe(n.Type, req.Target.Cloud).connection(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n.Role, err)
		}
		if c.AccountURL != "" {
			path := bucketPath(req, n.Role, req.Needs[n.Role], c.Account, c.AccountURL)
			c.Path = &path
		}
		out[n.Role] = c
	}
	return out, nil
}

// Snapshot takes a snapshot of a managed need before a migration and returns
// its name once it is complete. Restoring is never automatic: RestoreHelp
// says how.
func (e *Engine) Snapshot(ctx context.Context, req Request, role, stamp string) (string, error) {
	name, commands, err := e.snapshotCommands(req, role, stamp)
	if err != nil {
		return "", err
	}
	for _, cmd := range commands {
		args := cmd[1:]
		if req.Target.CLIProfile != "" && cmd[0] == "aws" {
			args = append(append([]string{}, args...), "--profile", req.Target.CLIProfile)
		}
		if _, stderr, err := e.runner().Run(ctx, Command{Name: cmd[0], Args: args, Progress: e.Progress}); err != nil {
			return "", cliProblem(req, string(stderr), err)
		}
	}
	return name, nil
}

// CanSnapshot says whether Snapshot can take a snapshot of a need: nil
// when it can, else why not. It runs nothing.
func (e *Engine) CanSnapshot(req Request, role string) error {
	_, _, err := e.snapshotCommands(req, role, "check")
	return err
}

// snapshotCommands are the commands that take a snapshot of a need, and
// the snapshot's name.
func (e *Engine) snapshotCommands(req Request, role, stamp string) (string, [][]string, error) {
	res, err := e.Resolve(req)
	if err != nil {
		return "", nil, err
	}
	for _, n := range res.Needs {
		if n.Role != role {
			continue
		}
		switch n.Provider {
		case ProviderExisting:
			return "", nil, refuse("Confirm that a backup exists before updating.", "Differently cannot snapshot the %s of stack %s: it is one you run (`existing:`).", role, req.Stack)
		case ProviderContainer:
			return "", nil, refuse("", "The bundled %s of stack %s has no snapshot yet.", role, req.Stack)
		}
		r := findRecipe(n.Type, req.Target.Cloud)
		if r.snapshot == nil {
			return "", nil, refuse("", "The %s recipe on %s has no snapshot.", n.Type, req.Target.Cloud)
		}
		c := renderContext{req: req, role: role, need: n, name: r.nameOf(req, role), recipe: r, version: n.Version}
		name := shorten(c.name+"-"+snapshotPart(req.StackVersion)+"-"+snapshotPart(stamp), 63)
		commands := r.snapshot(c, name)
		if len(commands) == 0 {
			return "", nil, refuse("", "The %s of stack %s has no snapshot at this size on %s.", role, req.Stack, req.Target.Cloud)
		}
		return name, commands, nil
	}
	return "", nil, refuse("", "Stack %s has no need named %s.", req.Stack, role)
}

// KeepSnapshot says how a snapshot Snapshot takes of a need outlives the
// need's deletion: the commands that make the cloud keep it, to run before
// the need is deleted (none when the cloud keeps it anyway), and how to
// restore it once the need is gone. An error says why none can: the cloud
// deletes the need's backups with it. It runs nothing.
func (e *Engine) KeepSnapshot(req Request, role string) (keep [][]string, restore string, err error) {
	res, err := e.Resolve(req)
	if err != nil {
		return nil, "", err
	}
	for _, n := range res.Needs {
		if n.Role != role || n.Provider != ProviderManaged {
			continue
		}
		r := findRecipe(n.Type, req.Target.Cloud)
		c := renderContext{req: req, role: role, need: n, name: r.nameOf(req, role), recipe: r, version: n.Version}
		switch {
		case r.snapshotOutlives && r.restoreRemoved != nil:
			return nil, r.restoreRemoved(c), nil
		case r.keepSnapshots != nil && r.restoreRemoved != nil:
			return r.keepSnapshots(c), r.restoreRemoved(c), nil
		}
		return nil, "", refuse("", "The %s of stack %s keeps no snapshot once it is deleted: %s deletes its backups with it.", role, req.Stack, r.product)
	}
	return nil, "", refuse("", "Stack %s has no managed need named %s.", req.Stack, role)
}

// RestoreHelp is what a person is told when data must go back: the recipe's
// procedure. Differently runs none of it.
func RestoreHelp(needType, cloud string) string {
	if r := findRecipe(needType, cloud); r != nil {
		return r.restore
	}
	return ""
}

var notNameRE = regexp.MustCompile(`[^a-z0-9]+`)

// snapshotPart makes a version or a time fit a snapshot's name.
func snapshotPart(s string) string {
	return strings.Trim(notNameRE.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func (e *Engine) runner() Runner {
	if e.Run != nil {
		return e.Run
	}
	return execRunner{}
}

// googleCredentials are the variables that already give the tool Google
// credentials, as a pipeline sets them.
var googleCredentials = []string{"GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS"}

// env is what the tool runs with: no prompts, no colour, and the target's
// sign-in. On AWS that is the CLI profile; Azure's provider reads the az
// session itself. On Google Cloud the provider and the state backend cannot
// read the gcloud sign-in, so they get an access token from it, which lasts
// an hour and is never written or printed, as clusters get theirs
// (internal/tfrun). A pipeline that set Google credentials keeps them.
func (e *Engine) env(ctx context.Context, req Request) ([]string, error) {
	env := []string{"TF_IN_AUTOMATION=1", "TF_INPUT=0", "NO_COLOR=1", "CHECKPOINT_DISABLE=1"}
	switch req.Target.Cloud {
	case "aws":
		if req.Target.CLIProfile != "" {
			env = append(env, "AWS_PROFILE="+req.Target.CLIProfile)
		}
	case "gcp":
		for _, name := range googleCredentials {
			if os.Getenv(name) != "" {
				return env, nil
			}
		}
		stdout, stderr, err := e.cli(ctx, req, "gcloud", "auth", "print-access-token")
		if err != nil {
			return nil, gcpProblem(req, string(stderr), err)
		}
		token := strings.TrimSpace(string(stdout))
		if token == "" {
			return nil, refuse("Run `gcloud auth login`, then try again.", "gcloud gave no access token for Google Cloud project %s.", req.Target.Account)
		}
		env = append(env, "GOOGLE_OAUTH_ACCESS_TOKEN="+token)
	}
	return env, nil
}

// run runs the tool in dir with the target's sign-in.
func (e *Engine) run(ctx context.Context, req Request, tool ToolInfo, dir string, args []string, progress bool) ([]byte, []byte, error) {
	env, err := e.env(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	cmd := Command{Dir: dir, Env: env, Name: tool.Name, Args: args}
	if progress {
		cmd.Progress = e.Progress
	}
	return e.runner().Run(ctx, cmd)
}

func (e *Engine) tool(ctx context.Context, req Request, tool ToolInfo, dir string, args ...string) ([]byte, []byte, error) {
	args = append([]string{args[0], "-no-color"}, args[1:]...)
	return e.run(ctx, req, tool, dir, args, true)
}

// LockedError is a state another run holds, or one an interrupted run left.
type LockedError struct {
	Refusal
	ID, Who, Created, Operation string
}

var lockFieldRE = regexp.MustCompile(`(?m)^\s*(ID|Who|Created|Operation):\s*(.+?)\s*$`)

// toolProblem turns the tool's error output into something a person can act
// on. What it does not recognise is passed on, cut to its last lines.
func toolProblem(req Request, tool ToolInfo, dir, step string, stderr []byte, err error) error {
	// The sign-in failed before the tool ran: that is the problem to say.
	if refusal := (*Refusal)(nil); errors.As(err, &refusal) && len(stderr) == 0 {
		return err
	}
	text := string(stderr)
	switch {
	case strings.Contains(text, "Error acquiring the state lock"):
		locked := &LockedError{}
		for _, m := range lockFieldRE.FindAllStringSubmatch(text, -1) {
			switch m[1] {
			case "ID":
				locked.ID = m[2]
			case "Who":
				locked.Who = m[2]
			case "Created":
				locked.Created = m[2]
			case "Operation":
				locked.Operation = m[2]
			}
		}
		by := ""
		if locked.Who != "" {
			by = " by " + locked.Who
		}
		since := ""
		if locked.Created != "" {
			since = " since " + locked.Created
		}
		locked.Message = fmt.Sprintf("The state of stack %s on %s is locked%s%s.", req.Stack, req.Target.Name, by, since)
		locked.Fix = fmt.Sprintf("If that run is still going, wait for it. If it was interrupted, release the lock: `%s -chdir=%s force-unlock %s`.", tool.Name, dir, locked.ID)
		return locked
	case strings.Contains(text, "No valid credential sources found") || strings.Contains(text, "ExpiredToken") || strings.Contains(text, "failed to refresh cached credentials") || strings.Contains(text, "SSO session"):
		return awsProblem(req, "ExpiredToken", err)
	case strings.Contains(text, "could not find default credentials") || strings.Contains(text, "application-default login"):
		return gcpProblem(req, text, err)
	case strings.Contains(text, "AWS account ID not allowed"):
		return refuse("Sign in to that account, or set the target's `profile`.", "The AWS sign-in is for another account than target %s names (%s).", req.Target.Name, req.Target.Account)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) || text != "" {
		return fmt.Errorf("%s %s failed:\n%s", tool.Name, step, lastLines(text, err))
	}
	return fmt.Errorf("%s %s: %w", tool.Name, step, err)
}

// execRunner runs real programs.
type execRunner struct{}

func (execRunner) LookPath(name string) (string, error) { return exec.LookPath(name) }

func (execRunner) Run(ctx context.Context, c Command) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), c.Env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if c.Progress != nil {
		cmd.Stdout = io.MultiWriter(&stdout, c.Progress)
		cmd.Stderr = io.MultiWriter(&stderr, c.Progress)
	}
	// An interrupt lets the tool finish and write its state; it is never
	// killed outright, which could leave the state locked or behind.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}
