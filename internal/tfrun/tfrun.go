// Package tfrun runs the OpenTofu or Terraform a person has installed on
// files Differently generated: it finds the tool, keeps each target's state
// in a private bucket, plans, and applies exactly the plan that was shown.
//
// The tool is a prerequisite, like helm and the cloud CLIs: tfrun uses
// whichever of tofu and terraform is installed and never downloads or ships
// one. One tool owns a state: the generated files record which wrote it, and
// the other is refused, because the two no longer share a state format.
//
// tfrun adds no credential of its own. The tool and the cloud CLI use the
// signed-in session (or, in a pipeline, the environment), and the generated
// provider block names the account, so a session for another account fails
// instead of creating anything there. On Google Cloud the tool cannot read
// the gcloud sign-in, so tfrun hands it a short-lived access token from
// gcloud, in the tool's environment only, unless the environment already
// carries Google credentials.
package tfrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// ToolFloor is the oldest OpenTofu or Terraform the generated files work
	// with: both lock an S3 state with use_lockfile from here on.
	ToolFloor = "1.11.1"
	// ToolVariable is the variable, and the output of the same name, in which
	// generated files record the tool that wrote the state.
	ToolVariable = "differently_tool"
	// BackendFile holds the state's location beside the generated files.
	BackendFile = "backend.hcl"
	// MainFile is the generated configuration.
	MainFile = "main.tf"
)

// Target is the cloud account and location a configuration is applied to: a
// `targets` entry of the setup file.
type Target struct {
	Name     string
	Cloud    string // aws, gcp or azure
	Account  string
	Location string
	// CLIProfile is the cloud CLI's profile on this machine (aws --profile).
	// It is never written into generated files.
	CLIProfile string
	// Identity is the gcloud account to act as; "" is the active one.
	Identity string
	// ResourceGroup is the Azure resource group that holds the target's
	// resources and its state.
	ResourceGroup string
	// Tenant is the Entra tenant of an Azure target; "" is the
	// subscription's own.
	Tenant string
}

// Config is one generated configuration and where its state lives.
type Config struct {
	Installation string
	Target       Target
	// Key is the state's object in the target's bucket, such as
	// cluster/cluster.tfstate.
	Key string
	// Dir holds main.tf and backend.hcl.
	Dir string
	// What names the configuration in messages: "the cluster of target aws".
	What string
}

// Engine runs the tool. The zero value uses the real programs.
type Engine struct {
	// Run executes the tool and the cloud CLI. Default: os/exec.
	Run Runner
	// Tool is "tofu" or "terraform" when the person chose one; "" takes
	// whichever is installed, tofu first.
	Tool string
	// Progress receives the tool's own output while it works.
	Progress io.Writer
	// Sleep waits between tries while a new role assignment applies.
	// Default: a timer that ends early with ctx.
	Sleep func(ctx context.Context, d time.Duration) error
}

// A new Azure role assignment takes up to a few minutes to apply. The first
// read of a state that was just created is tried again for this long.
const (
	roleWaitStep  = 20 * time.Second
	roleWaitTries = 12
)

func (e *Engine) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// roleNotApplied says the storage account refused a sign-in whose role may
// simply not have applied yet.
func roleNotApplied(stderr []byte) bool {
	return bytes.Contains(stderr, []byte("AuthorizationPermissionMismatch")) || bytes.Contains(stderr, []byte("AuthorizationFailure"))
}

// Runner runs a program.
type Runner interface {
	Run(ctx context.Context, cmd Command) (stdout, stderr []byte, err error)
	LookPath(name string) (string, error)
}

// Command is one program run. Env is added to the process environment.
type Command struct {
	Dir  string
	Env  []string
	Name string
	Args []string
	// Progress, when set, also receives the program's output as it is written.
	Progress io.Writer
}

// Refusal is an error a person can act on: what was refused and the one
// thing to do about it.
type Refusal struct {
	Message string
	Fix     string
}

func (r *Refusal) Error() string {
	if r.Fix == "" {
		return r.Message
	}
	return r.Message + " " + r.Fix
}

func refuse(fix, format string, args ...any) *Refusal {
	return &Refusal{Message: fmt.Sprintf(format, args...), Fix: fix}
}

// ToolInfo is the installed tool.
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
		run = ExecRunner{}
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
			return info, refuse("Upgrade it to "+ToolFloor+" or later.", "%s is installed, and Differently needs %s or later.", info, ToolFloor)
		}
		return info, nil
	}
	if prefer != "" {
		return ToolInfo{}, refuse(installToolFix, "`%s` is not installed.", prefer)
	}
	return ToolInfo{}, refuse(installToolFix, "Neither `tofu` nor `terraform` is installed.")
}

// versionLess compares dotted versions by their first three numbers; a
// pre-release suffix is ignored.
func versionLess(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	for i := range 3 {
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

// Change actions, in the words `differently cloud diff` uses.
const (
	ActionCreate  = "create"
	ActionChange  = "change"
	ActionReplace = "replace"
	ActionDestroy = "destroy"
)

// ResourceChange is one resource a plan would create, change, replace or
// destroy, as the tool's JSON plan describes it.
type ResourceChange struct {
	Address string
	Type    string
	Name    string
	Action  string
	Before  map[string]any
	After   map[string]any
}

// Changed lists the top-level attributes whose values differ.
func (c ResourceChange) Changed() []string {
	var out []string
	for key, a := range c.After {
		if b, ok := c.Before[key]; ok && !reflect.DeepEqual(a, b) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// Plan is what applying would do.
type Plan struct {
	Tool    ToolInfo
	Dir     string
	Changes []ResourceChange
	// NewStateBucket is the bucket that does not exist yet and an apply
	// creates first. A plan made without it is a preview against no state:
	// everything is a create, and it cannot be applied as it is.
	NewStateBucket string
	saved          []byte
}

// Empty reports whether applying would change nothing.
func (p Plan) Empty() bool { return len(p.Changes) == 0 }

// PlanOptions say what a plan may do besides read.
type PlanOptions struct {
	// CreateState lets the plan create the target's state bucket when it is
	// missing. A diff leaves it false and changes nothing in the cloud; an
	// apply sets it once the person has said yes.
	CreateState bool
	// Targets limits the plan to these resource addresses and what they
	// depend on (the tool's -target), for a rollout that applies in steps.
	// Empty plans everything.
	Targets []string
	// NoLock plans without taking the state's lock: OpenTofu's -lock=false.
	// A plan writes no state, so it needs only to read the state bucket; a
	// plan made while an apply writes the state can be stale. It is for
	// differently diff alone, which creates nothing, and is refused with
	// CreateState.
	NoLock bool
	// Destroy plans deleting everything the state holds: the tool's
	// -destroy, for differently cloud destroy. It never creates the state
	// bucket: with none, nothing was ever applied and the plan is empty.
	Destroy bool
}

type noStateLockKey struct{}

// WithoutStateLock marks ctx as differently diff's with --no-state-lock:
// every plan made under it, by this package and by internal/needs, takes
// no state lock. Only diff sets it; apply and update have no such flag.
func WithoutStateLock(ctx context.Context) context.Context {
	return context.WithValue(ctx, noStateLockKey{}, true)
}

// NoStateLock is whether a plan under ctx, with opts, takes no state lock.
// A plan that may create the state bucket is an apply's, and always locks.
func NoStateLock(ctx context.Context, noLock, createState bool) (bool, error) {
	no := noLock || ctx.Value(noStateLockKey{}) != nil
	if no && createState {
		return false, errors.New("a plan without the state lock is a diff's, and may not create the state bucket")
	}
	return no, nil
}

// LockArgs are the plan's arguments for the state lock.
func LockArgs(noLock bool) []string {
	if noLock {
		return []string{"-lock=false"}
	}
	return []string{"-lock-timeout=20s"}
}

// Plan asks the installed tool what applying the files in cfg.Dir would
// change. It changes nothing in the cloud, except that with CreateState it
// creates the target's state bucket when that is missing. Without
// CreateState a missing bucket is reported in NewStateBucket and the plan is
// a preview against no state.
func (e *Engine) Plan(ctx context.Context, cfg Config, opts PlanOptions) (Plan, error) {
	if err := cfg.validate(); err != nil {
		return Plan{}, err
	}
	noLock, err := NoStateLock(ctx, opts.NoLock, opts.CreateState)
	if err != nil {
		return Plan{}, err
	}
	if opts.Destroy && opts.CreateState {
		return Plan{}, errors.New("a plan that destroys may not create the state bucket")
	}
	tool, err := CheckTool(ctx, e.runner(), e.Tool)
	if err != nil {
		return Plan{}, err
	}
	exists, err := e.stateBucketExists(ctx, cfg)
	if err != nil {
		return Plan{}, err
	}
	dir, preview := cfg.Dir, ""
	created := false
	switch {
	case !exists && opts.Destroy:
		// No bucket, so no state: nothing was applied, and nothing is
		// left to destroy.
		return Plan{Tool: tool, Dir: dir}, nil
	case exists:
	case opts.CreateState:
		if err := e.createStateBucket(ctx, cfg); err != nil {
			return Plan{}, err
		}
		created = true
	default:
		// Nothing may be created: plan against an empty local state, in a
		// copy of the files that is never applied.
		preview = StateBucket(cfg)
		if dir, err = previewDir(cfg.Dir); err != nil {
			return Plan{}, err
		}
	}
	if err := e.init(ctx, cfg, tool, dir, preview != "", created && cfg.Target.Cloud == "azure"); err != nil {
		return Plan{}, err
	}
	if preview == "" {
		if err := e.checkStateTool(ctx, cfg, tool, dir); err != nil {
			return Plan{}, err
		}
	}
	planFile, cleanup, err := TempPlanFile(nil)
	if err != nil {
		return Plan{}, err
	}
	defer cleanup()
	args := append(append([]string{"plan", "-input=false"}, LockArgs(noLock)...), "-out="+planFile, "-var", ToolVariable+"="+tool.Name)
	for _, target := range opts.Targets {
		args = append(args, "-target="+target)
	}
	if opts.Destroy {
		args = append(args, "-destroy")
	}
	_, stderr, err := e.tool(ctx, cfg, tool, dir, args...)
	if err != nil {
		return Plan{}, toolProblem(cfg, tool, dir, "plan", stderr, err)
	}
	stdout, stderr, err := e.quiet(ctx, cfg, tool, dir, "show", "-json", planFile)
	if err != nil {
		return Plan{}, toolProblem(cfg, tool, dir, "show", stderr, err)
	}
	changes, err := parseChanges(stdout)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{Tool: tool, Dir: dir, Changes: changes, NewStateBucket: preview}
	if preview == "" && !plan.Empty() {
		plan.saved, err = ReadPlanFile(planFile)
		if err != nil {
			return Plan{}, err
		}
	}
	return plan, nil
}

// Apply applies exactly the plan that was shown: the saved plan file, which
// the tool refuses if the state changed since.
func (e *Engine) Apply(ctx context.Context, cfg Config, plan Plan) error {
	if plan.Empty() {
		return nil
	}
	if len(plan.saved) == 0 {
		return refuse("Plan again with the state bucket created, then apply that plan.", "This plan is a preview made before the state bucket %s existed, and cannot be applied.", plan.NewStateBucket)
	}
	planFile, cleanup, err := TempPlanFile(plan.saved)
	if err != nil {
		return err
	}
	defer cleanup()
	_, stderr, err := e.tool(ctx, cfg, plan.Tool, plan.Dir, "apply", "-input=false", "-lock-timeout=20s", planFile)
	if err != nil {
		problem := toolProblem(cfg, plan.Tool, plan.Dir, "apply", stderr, err)
		if hint := RecoveryHint(plan.Tool.Name, plan.Dir, stderr); hint != "" {
			return fmt.Errorf("%w. %s", problem, hint)
		}
		return problem
	}
	return nil
}

// ErroredState is the file the tool writes the state to when it cannot
// write it to the backend.
const ErroredState = "errored.tfstate"

var lockIDRE = regexp.MustCompile(`(?m)^[\s│]*ID:\s+(\S+)`)

// RecoveryHint is what to run after an apply that could not save its
// state, as when a sign-in expires half way: the tool kept the state in
// errored.tfstate beside the configuration, and may have left the state
// locked. It is "" when the apply saved its state.
func RecoveryHint(tool, dir string, stderr []byte) string {
	if _, err := os.Stat(filepath.Join(dir, ErroredState)); err != nil {
		return ""
	}
	push := fmt.Sprintf("`%s -chdir=%s state push %s`", tool, dir, ErroredState)
	if m := lockIDRE.FindSubmatch(stderr); m != nil && strings.Contains(string(stderr), "releasing the state lock") {
		return fmt.Sprintf("The tool could not save the state, kept it in %s and left the state locked. Sign in again, release the lock with `%s -chdir=%s force-unlock %s`, then push the state back with %s, before anything else runs: until then what this apply changed is not in the state",
			filepath.Join(dir, ErroredState), tool, dir, m[1], push)
	}
	return fmt.Sprintf("The tool could not save the state and kept it in %s. Sign in again and push it back with %s before anything else runs (if a plan then says the state is locked, release that lock first): until then what this apply changed is not in the state",
		filepath.Join(dir, ErroredState), push)
}

// Outputs reads the configuration's outputs from its state. It needs the
// tool and a state that an apply has written; a state with no outputs yet
// returns an empty map.
func (e *Engine) Outputs(ctx context.Context, cfg Config) (map[string]json.RawMessage, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	tool, err := CheckTool(ctx, e.runner(), e.Tool)
	if err != nil {
		return nil, err
	}
	exists, err := e.stateBucketExists(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if !exists {
		return map[string]json.RawMessage{}, nil
	}
	if err := e.init(ctx, cfg, tool, cfg.Dir, false, false); err != nil {
		return nil, err
	}
	return e.outputs(ctx, cfg, tool, cfg.Dir)
}

// StateTool is the tool that wrote the configuration's state, "tofu" or
// "terraform", and "" when there is no state yet. It reads the state with
// whichever tool is installed, which either can do for an output.
func (e *Engine) StateTool(ctx context.Context, cfg Config) (string, error) {
	outputs, err := e.Outputs(ctx, cfg)
	if err != nil {
		return "", err
	}
	var wrote string
	if o, ok := outputs[ToolVariable]; ok {
		_ = json.Unmarshal(o, &wrote)
	}
	return wrote, nil
}

func (e *Engine) outputs(ctx context.Context, cfg Config, tool ToolInfo, dir string) (map[string]json.RawMessage, error) {
	stdout, stderr, err := e.quiet(ctx, cfg, tool, dir, "output", "-json")
	if err != nil {
		return nil, toolProblem(cfg, tool, dir, "output", stderr, err)
	}
	var raw map[string]struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(stdout, &raw); err != nil {
		return nil, fmt.Errorf("%s output -json: %w", tool.Name, err)
	}
	out := map[string]json.RawMessage{}
	for name, o := range raw {
		out[name] = o.Value
	}
	return out, nil
}

var backendBlock = regexp.MustCompile(`backend "[a-z0-9]+" \{\}`)

// previewDir copies the generated configuration beside itself with a local
// backend in place of the bucket, so a first plan needs no bucket.
func previewDir(dir string) (string, error) {
	preview := filepath.Join(dir, ".preview")
	if err := os.RemoveAll(preview); err != nil {
		return "", err
	}
	if err := os.MkdirAll(preview, 0o755); err != nil {
		return "", err
	}
	main, err := os.ReadFile(filepath.Join(dir, MainFile))
	if err != nil {
		return "", err
	}
	if !backendBlock.Match(main) {
		return "", fmt.Errorf("%s names no backend", filepath.Join(dir, MainFile))
	}
	main = backendBlock.ReplaceAll(main, []byte(`backend "local" {}`))
	return preview, os.WriteFile(filepath.Join(preview, MainFile), main, 0o644)
}

// init prepares dir. With newRole, the state was created a moment ago with a
// role assignment that may not have applied: a refusal is tried again for a
// few minutes before it is reported.
func (e *Engine) init(ctx context.Context, cfg Config, tool ToolInfo, dir string, local, newRole bool) error {
	args := []string{"init", "-input=false", "-reconfigure"}
	if !local {
		args = append(args, "-backend-config="+BackendFile)
	}
	_, stderr, err := e.tool(ctx, cfg, tool, dir, args...)
	for try := 0; err != nil && newRole && roleNotApplied(stderr) && try < roleWaitTries; try++ {
		if e.Progress != nil {
			fmt.Fprintf(e.Progress, "Waiting for the new role on the state's storage account to apply (%d of %d)\n", try+1, roleWaitTries)
		}
		if waitErr := e.sleep(ctx, roleWaitStep); waitErr != nil {
			return waitErr
		}
		_, stderr, err = e.tool(ctx, cfg, tool, dir, args...)
	}
	if err != nil {
		return toolProblem(cfg, tool, dir, "init", stderr, err)
	}
	return nil
}

// checkStateTool refuses a state the other tool wrote. OpenTofu and
// Terraform no longer share a state format, and switching in place can lose
// what one of them does not understand.
func (e *Engine) checkStateTool(ctx context.Context, cfg Config, tool ToolInfo, dir string) error {
	outputs, err := e.outputs(ctx, cfg, tool, dir)
	if err != nil {
		return err
	}
	var wrote string
	if o, ok := outputs[ToolVariable]; ok {
		_ = json.Unmarshal(o, &wrote)
	}
	if wrote != "" && wrote != tool.Name {
		return refuse(fmt.Sprintf("Install `%s`, or choose it if both are installed (DIFFERENTLY_TERRAFORM=%s).", wrote, wrote),
			"The state of %s was written by `%s`, and this would run `%s`. The two do not share a state format.", cfg.What, wrote, tool.Name)
	}
	return nil
}

func parseChanges(raw []byte) ([]ResourceChange, error) {
	var p struct {
		ResourceChanges []struct {
			Address string `json:"address"`
			Mode    string `json:"mode"`
			Type    string `json:"type"`
			Name    string `json:"name"`
			Change  struct {
				Actions []string       `json:"actions"`
				Before  map[string]any `json:"before"`
				After   map[string]any `json:"after"`
			} `json:"change"`
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("the plan is not JSON: %w", err)
	}
	var out []ResourceChange
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" {
			continue
		}
		action := planAction(rc.Change.Actions)
		if action == "" {
			continue
		}
		out = append(out, ResourceChange{Address: rc.Address, Type: rc.Type, Name: rc.Name, Action: action, Before: rc.Change.Before, After: rc.Change.After})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out, nil
}

func planAction(actions []string) string {
	switch strings.Join(actions, ",") {
	case "create":
		return ActionCreate
	case "update":
		return ActionChange
	case "delete,create", "create,delete":
		return ActionReplace
	case "delete":
		return ActionDestroy
	}
	return "" // no-op, read
}

func (e *Engine) runner() Runner {
	if e.Run != nil {
		return e.Run
	}
	return ExecRunner{}
}

// googleCredentials are the variables that already give the tool Google
// credentials, as a pipeline sets them.
var googleCredentials = []string{"GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS"}

// env is what the tool runs with: no prompts, no colour, and the target's
// sign-in. On AWS that is the CLI profile; on Azure the az session, which
// the provider reads itself. On Google Cloud the provider and
// the state backend cannot read the gcloud sign-in, so they get an access
// token from it, which lasts an hour and is never written or printed; a
// pipeline that set Google credentials in the environment keeps them.
func (e *Engine) env(ctx context.Context, cfg Config) ([]string, error) {
	env := []string{"TF_IN_AUTOMATION=1", "TF_INPUT=0", "NO_COLOR=1", "CHECKPOINT_DISABLE=1"}
	switch cfg.Target.Cloud {
	case "aws":
		if cfg.Target.CLIProfile != "" {
			env = append(env, "AWS_PROFILE="+cfg.Target.CLIProfile)
		}
	case "gcp":
		for _, name := range googleCredentials {
			if os.Getenv(name) != "" {
				return env, nil
			}
		}
		stdout, stderr, err := e.cli(ctx, cfg, "gcloud", "auth", "print-access-token")
		token := strings.TrimSpace(string(stdout))
		if err != nil || token == "" {
			return nil, cliProblem(cfg, string(stderr), errors.Join(err, errors.New("gcloud printed no access token")))
		}
		env = append(env, "GOOGLE_OAUTH_ACCESS_TOKEN="+token)
	case "azure":
		// The provider and the backend read the az sign-in themselves; a
		// pipeline's ARM_* credentials are used as they are. The subscription
		// is the target's, whatever az's default is.
		env = append(env, "ARM_SUBSCRIPTION_ID="+cfg.Target.Account)
		if cfg.Target.Tenant != "" {
			env = append(env, "ARM_TENANT_ID="+cfg.Target.Tenant)
		}
	}
	return env, nil
}

func (e *Engine) tool(ctx context.Context, cfg Config, tool ToolInfo, dir string, args ...string) ([]byte, []byte, error) {
	env, err := e.env(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	args = append([]string{args[0], "-no-color"}, args[1:]...)
	return e.runner().Run(ctx, Command{Dir: dir, Env: env, Name: tool.Name, Args: args, Progress: e.Progress})
}

// quiet runs the tool for its output alone, which is not sent to Progress.
func (e *Engine) quiet(ctx context.Context, cfg Config, tool ToolInfo, dir string, args ...string) ([]byte, []byte, error) {
	env, err := e.env(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	return e.runner().Run(ctx, Command{Dir: dir, Env: env, Name: tool.Name, Args: args})
}

// LockedError is a state another run holds, or one an interrupted run left.
type LockedError struct {
	Refusal
	ID, Who, Created, Operation string
}

var lockFieldRE = regexp.MustCompile(`(?m)^\s*(ID|Who|Created|Operation):\s*(.+?)\s*$`)

// toolProblem turns the tool's error output into something a person can act
// on. What it does not recognise is passed on, cut to its last lines.
func toolProblem(cfg Config, tool ToolInfo, dir, step string, stderr []byte, err error) error {
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return err // the sign-in failed before the tool ran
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
		locked.Message = fmt.Sprintf("The state of %s is locked%s%s.", cfg.What, by, since)
		locked.Fix = fmt.Sprintf("If that run is still going, wait for it. If it was interrupted, release the lock: `%s -chdir=%s force-unlock %s`.", tool.Name, dir, locked.ID)
		return locked
	case strings.Contains(text, "No valid credential sources found") || strings.Contains(text, "ExpiredToken") || strings.Contains(text, "failed to refresh cached credentials") || strings.Contains(text, "SSO session"):
		return cliProblem(cfg, "ExpiredToken", err)
	case strings.Contains(text, "could not find default credentials") || strings.Contains(text, "invalid_grant") || strings.Contains(text, "oauth2: token expired"):
		return cliProblem(cfg, "Reauthentication required", err)
	case cfg.Target.Cloud == "azure" && (strings.Contains(text, "az login") || strings.Contains(text, "AADSTS") || strings.Contains(text, "unable to build authorizer")):
		return cliProblem(cfg, "az login", err)
	case strings.Contains(text, "AuthorizationPermissionMismatch") || strings.Contains(text, "AuthorizationFailure"):
		return refuse("Wait a few minutes and run it again. If it persists, the sign-in needs the role Storage Blob Data Contributor on the state's storage account.",
			"This sign-in may not read the state of %s yet: a new role assignment can take several minutes to apply.", cfg.What)
	case strings.Contains(text, "AWS account ID not allowed"):
		return refuse("Sign in to that account, or set the target's `profile`.", "The AWS sign-in is for another account than target %s names (%s).", cfg.Target.Name, cfg.Target.Account)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) || text != "" {
		return fmt.Errorf("%s %s failed:\n%s", tool.Name, step, lastLines(text, err))
	}
	return fmt.Errorf("%s %s: %w", tool.Name, step, err)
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

// ExecRunner runs real programs.
type ExecRunner struct{}

func (ExecRunner) LookPath(name string) (string, error) { return exec.LookPath(name) }

func (ExecRunner) Run(ctx context.Context, c Command) ([]byte, []byte, error) {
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
