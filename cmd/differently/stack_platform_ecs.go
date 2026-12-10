package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/ecs"
	"github.com/different-ai/differently/internal/tfrun"
	"sigs.k8s.io/yaml"
)

// ecsPlatform runs a stack on Amazon ECS with AWS Fargate
// (docs/stacks/platforms.md). The Terraform comes from internal/platform/ecs
// and is applied with the installed OpenTofu or Terraform; the steps the
// rollout takes between two applies (the migration, the wait for the
// services) and the secret's values go through the AWS CLI.
//
// A stack has three configurations in the target's state bucket, beside
// its needs: its base (ecs-base.tfstate: the group its tasks carry, which
// the needs let in, and a certificate per host), applied before the needs;
// its load balancer (ecs-load-balancer.tfstate), made with no listener
// before apply waits for the certificates, so DNS can point at it with the
// validation records; and its services (ecs.tfstate), which hold the
// listeners. What was deployed is recorded beside them in ecs-release.json:
// the version, the values, and the task definition each service and
// schedule runs now and ran before.
type ecsPlatform struct{}

// ecsPlace is where a stack runs on ECS.
type ecsPlace struct {
	installation string
	target       infraTarget
	file         infraFile
	// cluster is the ECS cluster the services run in; own says it is the
	// target's, which apply makes when it is missing, rather than one the
	// target names.
	cluster string
	own     bool
	pieces  ecsPieces
}

// ecsPieces are what a target names of its own on AWS (targets.NAME.existing):
// an ECS cluster, and an Application Load Balancer's HTTPS listener with
// the rule priorities Differently may use on it. Differently adds to them
// and changes nothing of theirs.
type ecsPieces struct {
	Cluster, Listener string
	From, To          int
}

// ecsPiecesOf reads the target's existing pieces from its `existing`
// block, which the loader has checked: a listener always comes with its
// priorities.
func ecsPiecesOf(m *manifest.Manifest, target string) ecsPieces {
	e := m.Targets[target].Existing
	if e == nil {
		return ecsPieces{}
	}
	p := ecsPieces{Cluster: e.ECSCluster, Listener: e.Listener}
	p.From, p.To, _ = e.Priorities()
	return p
}

func (ecsPlatform) Name() platform.Name { return platform.ECS }

// Tools: the AWS CLI. OpenTofu or Terraform is checked by tfrun before
// every plan, as for the needs.
func (ecsPlatform) Tools() []string { return []string{"aws"} }

// Locate is the target's account, region and profile, and the ECS cluster.
// It reads nothing from the cloud: the network is read when the stack is
// planned.
func (ecsPlatform) Locate(ctx context.Context, m *manifest.Manifest, name string, s chart.Stack) (stackPlace, error) {
	if s.Target == "" {
		return stackPlace{}, fmt.Errorf("on Amazon ECS a stack runs in a target's AWS account; name a target")
	}
	f, err := infraFromManifest(m)
	if err != nil {
		return stackPlace{}, err
	}
	var t *infraTarget
	for i := range f.Targets {
		if f.Targets[i].Name == s.Target {
			t = &f.Targets[i]
		}
	}
	if t == nil {
		return stackPlace{}, fmt.Errorf("target %s is not one of the file's targets", s.Target)
	}
	if t.Cloud != "aws" {
		return stackPlace{}, fmt.Errorf("target %s is on %s, and Amazon ECS is on aws", t.Name, t.Cloud)
	}
	pieces := ecsPiecesOf(m, t.Name)
	pl := &ecsPlace{installation: m.Installation, target: *t, file: f, cluster: pieces.Cluster, pieces: pieces}
	if pl.cluster == "" {
		pl.cluster, pl.own = m.Installation+"-"+t.Name, true
	}
	return stackPlace{Platform: platform.ECS, Stack: name, Namespace: stackNamespace(name, s), Target: t.Name,
		Where: fmt.Sprintf("target %s (ECS cluster %s in %s)", t.Name, pl.cluster, t.Location), ECS: pl}, nil
}

// ecsRelease is the record of what is deployed, beside the stack's state.
// It holds no secret: values are the setup file's own, and the rest are
// names.
type ecsRelease struct {
	// Version is the chart version serving; Attempt the one the last apply
	// tried, which failed when Status is "failed".
	Version string `json:"version"`
	Attempt string `json:"attempt"`
	Status  string `json:"status"`
	Source  string `json:"source,omitempty"`
	// Values are the setup file's values the version was given, flattened.
	Values map[string]string `json:"values,omitempty"`
	// Serving is the task definition each service and schedule runs, by
	// key, and Previous what they ran before the last update, which was
	// chart version PreviousVersion.
	Serving         map[string]string `json:"serving,omitempty"`
	Previous        map[string]string `json:"previous,omitempty"`
	PreviousVersion string            `json:"previousVersion,omitempty"`
	// Services are the ECS services' names, by key.
	Services map[string]string `json:"services,omitempty"`
	// Config is the services' configuration as it was applied, which holds
	// no secret value (the tasks read those by ARN): a rollback applies it
	// again from any machine.
	Config string `json:"config,omitempty"`
	// BackupDays is how many days the volume's daily backups are kept as
	// applied, nil when the stack has no volume: the file's
	// storage.backupDays is no chart value, and diff compares it here.
	BackupDays *int   `json:"backupDays,omitempty"`
	At         string `json:"at"`
}

const ecsReleaseKey = "ecs-release.json"

// maxBackupDays is the longest storage.backupDays, the same on every
// container service.
const maxBackupDays = 90

func (pl *ecsPlace) config(stack, key, what string) tfrun.Config {
	t := pl.target
	return tfrun.Config{Installation: pl.installation,
		Target: tfrun.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location, CLIProfile: t.Profile},
		Key:    key, Dir: pl.dir(stack, filepath.Base(strings.TrimSuffix(key, ".tfstate"))), What: what + " of stack " + stack}
}

// dir is where a configuration is written and initialised on this machine:
// the same place each time, so the providers are downloaded once.
func (pl *ecsPlace) dir(stack, name string) string {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "differently", "ecs", pl.installation, pl.target.Name, stack, name)
}

func (pl *ecsPlace) bucket() string {
	return tfrun.StateBucket(pl.config("", "", ""))
}

func (pl *ecsPlace) aws(ctx context.Context, args ...string) (string, error) {
	return toolRun(ctx, "aws", awsArgs(pl.target, args...)...)
}

// release reads the record, nil when nothing of the stack is deployed.
func (pl *ecsPlace) release(ctx context.Context, stack string) (*ecsRelease, error) {
	out, err := pl.aws(ctx, "s3", "cp", "s3://"+pl.bucket()+"/stacks/"+stack+"/"+ecsReleaseKey, "-")
	if err != nil {
		text := strings.ToLower(err.Error())
		if strings.Contains(text, "404") || strings.Contains(text, "not found") || strings.Contains(text, "nosuchkey") || strings.Contains(text, "nosuchbucket") {
			return nil, nil
		}
		return nil, fmt.Errorf("could not read what was deployed of %s on ECS: %s", stack, infraAWSProblem(err))
	}
	var r ecsRelease
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("s3://%s/stacks/%s/%s is unreadable: %w", pl.bucket(), stack, ecsReleaseKey, err)
	}
	return &r, nil
}

func (pl *ecsPlace) record(ctx context.Context, stack string, r ecsRelease) error {
	r.At = time.Now().UTC().Format(time.RFC3339)
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "differently-ecs-release-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := pl.aws(ctx, "s3", "cp", f.Name(), "s3://"+pl.bucket()+"/stacks/"+stack+"/"+ecsReleaseKey, "--content-type", "application/json"); err != nil {
		return fmt.Errorf("could not record what was deployed of %s: %s", stack, infraAWSProblem(err))
	}
	return nil
}

// Installed is the version the record says is serving.
func (ecsPlatform) Installed(ctx context.Context, at stackPlace, chartName string) (*installedRelease, error) {
	r, err := at.ECS.release(ctx, at.Stack)
	if err != nil || r == nil {
		return nil, err
	}
	return r.installed(), nil
}

func (r *ecsRelease) installed() *installedRelease {
	return &installedRelease{version: r.Version, status: r.Status, attempt: r.Attempt, source: r.Source}
}

// ecsNetwork reads where the tasks run: the network the target names, or
// the one `differently cloud apply` made for it, with each private
// subnet's zone.
var ecsNetwork = func(ctx context.Context, pl *ecsPlace) (ecs.Network, error) {
	t := pl.target
	var n ecs.Network
	// The network `differently cloud apply` recorded for the target, which
	// the needs read too (targetNetwork), so the tasks and the stack's
	// databases are in one network. The file's own network stands in only
	// until cloud apply has recorded one.
	dir, err := os.MkdirTemp("", "differently-target-outputs-")
	if err != nil {
		return n, err
	}
	defer os.RemoveAll(dir)
	out, ok, err := readInfraTargetOutputs(ctx, pl.file, t, manifest.FileName, dir)
	if err != nil {
		return n, fmt.Errorf("target %s: could not read what differently cloud apply recorded about its network: %w", t.Name, err)
	}
	switch {
	case ok && out.AWS != nil && out.AWS.Network.VPCID != "":
		a := out.AWS.Network
		n = ecs.Network{VPC: a.VPCID, PrivateSubnets: slices.Clone(a.PrivateSubnets), PublicSubnets: slices.Clone(a.PublicSubnets)}
	case t.Network != nil && t.Network.VPC != "":
		n = ecs.Network{VPC: t.Network.VPC, PrivateSubnets: slices.Clone(t.Network.PrivateSubnets), PublicSubnets: slices.Clone(t.Network.PublicSubnets)}
	default:
		return n, fmt.Errorf("target %s has no network yet. Run differently cloud apply for it first: it creates the network the stack's tasks run in", t.Name)
	}
	sort.Strings(n.PrivateSubnets)
	sort.Strings(n.PublicSubnets)
	if len(n.PrivateSubnets) == 0 {
		return n, nil
	}
	raw, err := pl.aws(ctx, append(append([]string{"ec2", "describe-subnets", "--subnet-ids"}, n.PrivateSubnets...),
		"--query", "Subnets[].[SubnetId,AvailabilityZone]", "--output", "json")...)
	if err != nil {
		return n, errors.New(infraAWSProblem(err))
	}
	var pairs [][2]string
	if err := json.Unmarshal([]byte(raw), &pairs); err != nil {
		return n, fmt.Errorf("aws did not list the zones of the subnets %s", strings.Join(n.PrivateSubnets, ", "))
	}
	n.Zones = map[string]string{}
	for _, p := range pairs {
		n.Zones[p[0]] = p[1]
	}
	return n, nil
}

// ecsTerraform plans and applies one of a stack's configurations. Tests
// replace it.
var ecsTerraform ecsTerraformer = engineTerraform{}

type ecsTerraformer interface {
	// Plan writes files into cfg.Dir and asks what applying them changes.
	Plan(ctx context.Context, cfg tfrun.Config, files map[string][]byte, create bool) (tfrun.Plan, error)
	// Apply applies a plan Plan made.
	Apply(ctx context.Context, cfg tfrun.Config, plan tfrun.Plan) error
	// Outputs reads the configuration's outputs; nil with no state yet.
	Outputs(ctx context.Context, cfg tfrun.Config, files map[string][]byte) (map[string]json.RawMessage, error)
}

type engineTerraform struct{}

func writeConfig(dir string, files map[string][]byte) error {
	return writeConfigFiles(dir, files)
}

func (engineTerraform) Plan(ctx context.Context, cfg tfrun.Config, files map[string][]byte, create bool) (tfrun.Plan, error) {
	if err := writeConfig(cfg.Dir, files); err != nil {
		return tfrun.Plan{}, err
	}
	return infraTerraformEngine(stackProgress).Plan(ctx, cfg, tfrun.PlanOptions{CreateState: create})
}

func (engineTerraform) Apply(ctx context.Context, cfg tfrun.Config, plan tfrun.Plan) error {
	return infraTerraformEngine(stackProgress).Apply(ctx, cfg, plan)
}

func (engineTerraform) Outputs(ctx context.Context, cfg tfrun.Config, files map[string][]byte) (map[string]json.RawMessage, error) {
	if err := writeConfig(cfg.Dir, files); err != nil {
		return nil, err
	}
	out, err := infraTerraformEngine(nil).Outputs(ctx, cfg)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "no state") {
		return nil, nil
	}
	return out, err
}

// ecsServingFile gives the services configuration the task definition each
// service and schedule runs: the tool reads it by itself.
const ecsServingFile = "serving.auto.tfvars.json"

func servingFile(serving map[string]string) []byte {
	if serving == nil {
		serving = map[string]string{}
	}
	b, _ := json.MarshalIndent(map[string]any{"serving": serving}, "", "  ")
	return append(b, '\n')
}

// applyConfig plans a configuration and applies it when it changes
// anything.
func applyConfig(ctx context.Context, cfg tfrun.Config, files map[string][]byte, create bool, say func(string, ...any)) error {
	files, err := applyStackEdits(cfg.Key, files)
	if err != nil {
		return err
	}
	plan, err := ecsTerraform.Plan(ctx, cfg, files, create)
	if err != nil {
		return err
	}
	if plan.Empty() {
		return nil
	}
	say("Applying %d change(s) to %s with %s", len(plan.Changes), cfg.What, plan.Tool.Product)
	return ecsTerraform.Apply(ctx, cfg, plan)
}

// ecsBase is what the base configuration's outputs say.
type ecsBase struct {
	SecurityGroup string `json:"-"`
	Certificates  map[string]struct {
		ARN        string `json:"arn"`
		Validation []struct {
			Name, Type, Value string
		} `json:"validation"`
	} `json:"-"`
}

// readLoadBalancer reads the stack's own load balancer from its
// configuration's outputs: empty when it has none.
func readLoadBalancer(out map[string]json.RawMessage) (ecs.LoadBalancer, error) {
	var lb ecs.LoadBalancer
	if raw := out["load_balancer"]; raw != nil {
		if err := json.Unmarshal(raw, &lb); err != nil {
			return lb, fmt.Errorf("the load balancer configuration's load_balancer output is unreadable: %w", err)
		}
	}
	return lb, nil
}

func (pl *ecsPlace) loadBalancerConfig(stack string) tfrun.Config {
	return pl.config(stack, ecs.LoadBalancerKey(stack), "the load balancer")
}

// dropLoadBalancer takes away the stack's own load balancer once nothing
// is on it: the stack has no host any more, its rules moved to a listener
// the target names, or it is removed. It reads the configuration's state
// alone, and changes nothing for a stack that has no load balancer there.
func (pl *ecsPlace) dropLoadBalancer(ctx context.Context, in ecs.Input, say func(string, ...any)) error {
	cfg := pl.loadBalancerConfig(in.Stack)
	out, err := stateOutputs(ctx, cfg, ecsTerraform.Outputs)
	if err != nil {
		return err
	}
	if out["load_balancer"] == nil {
		return nil
	}
	files, err := ecs.RenderLoadBalancer(in, nil)
	if err != nil {
		return err
	}
	say("Removing the stack's load balancer: no listener of the stack is on it any more")
	return applyConfig(ctx, cfg, files, false, say)
}

func readBase(out map[string]json.RawMessage) (ecsBase, error) {
	var b ecsBase
	if out == nil {
		return b, nil
	}
	if raw := out["security_group"]; raw != nil {
		if err := json.Unmarshal(raw, &b.SecurityGroup); err != nil {
			return b, fmt.Errorf("the base configuration's security_group output is unreadable: %w", err)
		}
	}
	if raw := out["certificates"]; raw != nil {
		if err := json.Unmarshal(raw, &b.Certificates); err != nil {
			return b, fmt.Errorf("the base configuration's certificates output is unreadable: %w", err)
		}
	}
	return b, nil
}

// input is the translation's input for a rendered chart.
func (w *stackWork) ecsInput(form *chart.Portable, n ecs.Network, base ecsBase, taken []int) ecs.Input {
	pl := w.at.ECS
	in := ecs.Input{Installation: pl.installation, Target: ecs.Target{Name: pl.target.Name, Account: pl.target.Account, Region: pl.target.Location},
		Stack: w.name, Version: w.chartVersion, Portable: form, Network: n, Secrets: map[string][]string{}, PullSecret: w.dep.PullSecret,
		Certificates: map[string]string{}, Existing: ecs.Existing{Cluster: pl.cluster, Listener: pl.pieces.Listener,
			PriorityFrom: pl.pieces.From, PriorityTo: pl.pieces.To, Taken: taken}}
	in.Network.TasksSecurityGroup = base.SecurityGroup
	for h, c := range base.Certificates {
		in.Certificates[h] = c.ARN
	}
	for _, s := range w.dep.AllSecrets() {
		for _, k := range s.Keys {
			in.Secrets[s.Name] = append(in.Secrets[s.Name], k.Key)
		}
	}
	in.Reversible = reversible(w.desc)
	if st := w.stack.Storage; st != nil {
		in.BackupDays = st.BackupDays
	}
	if w.stack.Registry != nil {
		in.RegistryHost = w.stack.RegistryHost()
	}
	return in
}

// Diff reads the needs (joining the target's network, letting the stack's
// group in), says what the platform would make, and compares the chart
// with what is deployed through the shared half.
func (ecsPlatform) Diff(ctx context.Context, w *stackWork) ([]string, error) {
	pl := w.at.ECS
	if st := w.stack.Storage; st != nil && st.BackupDays != nil && (*st.BackupDays < 0 || *st.BackupDays > maxBackupDays) {
		return nil, fmt.Errorf("storage.backupDays: %d; give 0 to keep no backups, or up to %d days", *st.BackupDays, maxBackupDays)
	}
	n, err := ecsNetwork(ctx, pl)
	if err != nil {
		return nil, err
	}
	baseCfg := pl.config(w.name, ecs.BaseKey(w.name), "the security group and certificates")
	baseFiles, err := ecs.RenderBase(w.ecsInput(nil, n, ecsBase{}, nil), w.dep.Hosts)
	if err != nil {
		return nil, err
	}
	out, err := ecsTerraform.Outputs(ctx, baseCfg, baseFiles)
	if err != nil {
		return nil, err
	}
	base, err := readBase(out)
	if err != nil {
		return nil, err
	}
	needLines, err := w.diffNeeds(ctx)
	if err != nil {
		return nil, err
	}
	var lines []string
	if pl.own {
		state, err := pl.clusterState(ctx)
		if err != nil {
			return nil, err
		}
		if state != "ACTIVE" {
			lines = append(lines, fmt.Sprintf("ECS cluster %s: (none) → created, for the target's stacks", pl.cluster))
		}
	} else if state, err := pl.clusterState(ctx); err != nil {
		return nil, err
	} else if state != "ACTIVE" {
		return nil, fmt.Errorf("the target names the ECS cluster %s, and it is %s in %s. Differently never creates or changes a cluster the target names", pl.cluster, strings.ToLower(orMissing(state)), pl.target.Location)
	}
	for _, h := range w.dep.Hosts {
		if c, ok := base.Certificates[h]; ok && c.ARN != "" {
			status, err := pl.certificateStatus(ctx, c.ARN)
			if err != nil {
				return nil, err
			}
			if status != "ISSUED" {
				lines = append(lines, fmt.Sprintf("host %s: its certificate is %s, waiting for its DNS record%s", h, strings.ToLower(status), validationWords(c.Validation)))
			}
		} else {
			lines = append(lines, fmt.Sprintf("host %s: a certificate is requested from ACM, issued once its DNS record is in place", h))
		}
	}
	// The chart as Helm renders it for the stack. A need not made yet has
	// no connection, and the shape does not depend on one: a stand-in
	// takes its place.
	form, _, err := w.ecsRender(ctx, standInConnections(w.dep))
	if err != nil {
		return nil, err
	}
	t, err := ecs.Translate(w.ecsInput(form, n, base, nil))
	if err != nil {
		return nil, err
	}
	r, rerr := pl.release(ctx, w.name)
	installed := rerr == nil && r != nil && r.Version != ""
	if rerr == nil && r == nil {
		lines = append(lines, translationWords(t, pl)...)
	} else if installed && t.Volume != "" {
		lines = append(lines, backupDaysLines(r.BackupDays, t.BackupDays)...)
	}
	if w.dep.PullSecret != "" {
		registry, err := w.registryLines(ctx, installed, pl.registryKept(w.name))
		if err != nil {
			return nil, err
		}
		lines = append(lines, registry...)
	}
	details, err := w.diffInstalled(ctx, ecsStack{pl: pl, stack: w.name}, append(needLines, lines...))
	if err != nil || len(details) == 0 {
		return details, err
	}
	// What only explains, said with a change and never alone: a stack
	// that nothing would change has no diff.
	for _, n := range t.Notes {
		details = append(details, "note: "+n)
	}
	return details, nil
}

func orMissing(s string) string {
	if s == "" {
		return "missing"
	}
	return s
}

func validationWords(records []struct{ Name, Type, Value string }) string {
	var out []string
	for _, r := range records {
		out = append(out, fmt.Sprintf("%s %s %s", r.Name, r.Type, r.Value))
	}
	if len(out) == 0 {
		return ""
	}
	return ": " + strings.Join(out, "; ")
}

// translationWords say what a first install makes.
func translationWords(t *ecs.Translation, pl *ecsPlace) []string {
	var lines []string
	for _, s := range t.Services {
		count := strconv.Itoa(s.Desired)
		if s.Scale != nil {
			count = fmt.Sprintf("%d–%d by CPU", s.Scale.Min, s.Scale.Max)
		}
		lines = append(lines, fmt.Sprintf("ECS service %s: %s vCPU, %d MiB, %s task(s)", s.Name, vcpuWords(s.Task.CPU), s.Task.Memory, count))
	}
	if t.Migration != nil {
		lines = append(lines, fmt.Sprintf("migration: a task of %s vCPU and %d MiB, run once before the services move", vcpuWords(t.Migration.CPU), t.Migration.Memory))
	}
	for _, s := range t.Schedules {
		line := fmt.Sprintf("schedule %s: %s %s", s.Name, s.Expression, s.TimeZone)
		if s.Suspended {
			line += ", suspended: it starts nothing"
		}
		lines = append(lines, line)
	}
	if len(t.Hosts) > 0 {
		where := "a load balancer of the stack's own"
		if pl.pieces.Listener != "" {
			where = "the listener " + pl.pieces.Listener
		}
		lines = append(lines, fmt.Sprintf("hosts %s: on %s", strings.Join(t.Hosts, ", "), where))
	}
	if t.Volume != "" {
		lines = append(lines, fmt.Sprintf("volume %s: EFS, backed up daily by AWS Backup", t.Volume))
	}
	return lines
}

func vcpuWords(units int) string {
	return strings.TrimSuffix(strings.TrimRight(strconv.FormatFloat(float64(units)/1024, 'f', 2, 64), "0"), ".")
}

func (pl *ecsPlace) clusterState(ctx context.Context) (string, error) {
	out, err := pl.aws(ctx, "ecs", "describe-clusters", "--clusters", pl.cluster, "--query", "clusters[0].status", "--output", "text")
	if err != nil {
		return "", errors.New(infraAWSProblem(err))
	}
	if s := strings.TrimSpace(out); s != "None" {
		return s, nil
	}
	return "", nil
}

func (pl *ecsPlace) certificateStatus(ctx context.Context, arn string) (string, error) {
	out, err := pl.aws(ctx, "acm", "describe-certificate", "--certificate-arn", arn, "--query", "Certificate.Status", "--output", "text")
	if err != nil {
		return "", errors.New(infraAWSProblem(err))
	}
	return strings.TrimSpace(out), nil
}

// ecsStack is what ECS has of a stack, for the shared half of Diff.
type ecsStack struct {
	pl    *ecsPlace
	stack string
	// read caches the stack's secret, read once.
	read map[string]string
}

func (e ecsStack) release(ctx context.Context) (*installedRelease, error) {
	r, err := e.pl.release(ctx, e.stack)
	if err != nil || r == nil {
		return nil, err
	}
	return r.installed(), nil
}

func (e ecsStack) values(ctx context.Context) (map[string]string, error) {
	r, err := e.pl.release(ctx, e.stack)
	if err != nil || r == nil {
		return nil, err
	}
	return r.Values, nil
}

func (e ecsStack) secret(ctx context.Context, name string) (map[string][]byte, map[string]string, error) {
	all, err := e.pl.readSecret(ctx, e.stack)
	if err != nil || all == nil {
		return nil, nil, err
	}
	return splitSecret(all, name)
}

func (e ecsStack) unfinished(r *installedRelease) error {
	return fmt.Errorf("the record of %s on ECS says %s, which apply never leaves; s3://%s/stacks/%s/%s holds it. Apply again to finish", e.stack, r.status, e.pl.bucket(), e.stack, ecsReleaseKey)
}

func (e ecsStack) restore(secret string) string {
	return fmt.Sprintf("Put the old value back in the Secrets Manager secret %s, key %s/KEY: aws secretsmanager list-secret-version-ids --secret-id %s --include-deprecated lists its earlier versions. If that data is gone for good, set a value of your own for the key there: apply keeps a value it finds",
		e.pl.secretName(e.stack), secret, e.pl.secretName(e.stack))
}

func (pl *ecsPlace) secretName(stack string) string {
	return "differently/" + pl.installation + "/" + pl.target.Name + "/" + stack
}

// ecsNotes is the key of the stack's secret that holds what the platform
// keeps beside each Secret's values (a Kubernetes Secret's annotations).
const ecsNotes = ecs.NotesKey

// readSecret reads the stack's secret: nil when it holds no value yet. The
// values stay in memory.
func (pl *ecsPlace) readSecret(ctx context.Context, stack string) (map[string]string, error) {
	return pl.readSecretNamed(ctx, stack, pl.secretName(stack))
}

// readSecretNamed reads one of the stack's secrets in Secrets Manager, a
// JSON object of strings: nil when it is not there.
func (pl *ecsPlace) readSecretNamed(ctx context.Context, stack, id string) (map[string]string, error) {
	out, err := pl.aws(ctx, "secretsmanager", "get-secret-value", "--secret-id", id, "--query", "SecretString", "--output", "text")
	if err != nil {
		text := strings.ToLower(err.Error())
		if strings.Contains(text, "resourcenotfoundexception") {
			return nil, nil
		}
		if needs.AccessDenied("aws", err.Error()) {
			return nil, fmt.Errorf("%w: aws secretsmanager get-secret-value on %s was refused: %s", errSecretsDenied, id, toolProblem(err))
		}
		return nil, fmt.Errorf("could not read the secret of %s: %s", stack, infraAWSProblem(err))
	}
	all := map[string]string{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &all); err != nil {
		return nil, fmt.Errorf("the secret %s is not a JSON object of strings", id)
	}
	return all, nil
}

// registryKept is the registry sign-in the last apply wrote for ECS to
// pull the stack's images with.
func (pl *ecsPlace) registryKept(stack string) func(context.Context) (string, string, bool, error) {
	return func(ctx context.Context) (string, string, bool, error) {
		kept, err := pl.readSecretNamed(ctx, stack, pl.registrySecret(stack))
		if err != nil || kept == nil {
			return "", "", false, err
		}
		return kept["username"], kept["password"], true, nil
	}
}

// registrySecret is the name of the secret that holds the registry
// sign-in.
func (pl *ecsPlace) registrySecret(stack string) string { return pl.secretName(stack) + "/registry" }

// splitSecret is one Secret's keys of the stack's secret, and its notes.
func splitSecret(all map[string]string, name string) (map[string][]byte, map[string]string, error) {
	var data map[string][]byte
	for k, v := range all {
		if key, ok := strings.CutPrefix(k, name+"/"); ok {
			if data == nil {
				data = map[string][]byte{}
			}
			data[key] = []byte(v)
		}
	}
	notes := map[string]map[string]string{}
	if raw := all[ecsNotes]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &notes); err != nil {
			return nil, nil, fmt.Errorf("the secret's %s key is unreadable: %w", ecsNotes, err)
		}
	}
	return data, notes[name], nil
}

// writeSecret writes the stack's secret, every value at once, from a file
// only this user can read: the values are never in an argument, a log or
// the Terraform state.
func (pl *ecsPlace) writeSecret(ctx context.Context, name string, all map[string]string) error {
	b, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return putSecretFile(ctx, pl, name, b)
}

func putSecretFile(ctx context.Context, pl *ecsPlace, name string, b []byte) error {
	dir, err := os.MkdirTemp("", "differently-secret-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "value.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	if _, err := pl.aws(ctx, "secretsmanager", "put-secret-value", "--secret-id", name, "--secret-string", "file://"+path, "--query", "VersionId", "--output", "text"); err != nil {
		return fmt.Errorf("could not write the secret %s: %s", name, infraAWSProblem(err))
	}
	return nil
}

// Apply deploys the stack, in the design's order: the cluster when it is
// the target's, the base (the group and the certificates), the stack's own
// load balancer with no listener, the wait for the certificates, a
// snapshot before an update, the needs, the secret, then the rollout.
func (ecsPlatform) Apply(ctx context.Context, w *stackWork) error {
	if err := w.secretsRead(); err != nil {
		return err
	}
	p, pl := w.dep, w.at.ECS
	say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }
	n, err := ecsNetwork(ctx, pl)
	if err != nil {
		return err
	}

	if pl.own {
		state, err := pl.clusterState(ctx)
		if err != nil {
			return err
		}
		if state != "ACTIVE" {
			say("Creating the ECS cluster %s for the target's stacks", pl.cluster)
			if _, err := pl.aws(ctx, "ecs", "create-cluster", "--cluster-name", pl.cluster,
				"--settings", "name=containerInsights,value=enabled",
				"--tags", "key=managed-by,value=differently", "key=differently-installation,value="+pl.installation,
				"--query", "cluster.status", "--output", "text"); err != nil {
				return fmt.Errorf("could not create the ECS cluster %s: %s", pl.cluster, infraAWSProblem(err))
			}
		}
	}

	// The base: the stack's group, which the needs let in, and the hosts'
	// certificates, which the load balancer takes once they are issued.
	baseCfg := pl.config(w.name, ecs.BaseKey(w.name), "the security group and certificates")
	baseFiles, err := ecs.RenderBase(w.ecsInput(nil, n, ecsBase{}, nil), p.Hosts)
	if err != nil {
		return err
	}
	if err := applyConfig(ctx, baseCfg, baseFiles, true, say); err != nil {
		return err
	}
	out, err := ecsTerraform.Outputs(ctx, baseCfg, baseFiles)
	if err != nil {
		return err
	}
	base, err := readBase(out)
	if err != nil {
		return err
	}
	if base.SecurityGroup == "" {
		return fmt.Errorf("the base configuration of %s gave no security group", w.name)
	}
	// The stack's own load balancer, before the wait: it has no listener,
	// so it answers nothing until the certificates are issued, and its
	// address is known now, so one DNS review writes it with the
	// validation records. On a listener the target names there is none.
	lbIn := w.ecsInput(nil, n, base, nil)
	ownBalancer := ecs.HasLoadBalancer(lbIn, p.Hosts)
	var lb ecs.LoadBalancer
	if ownBalancer {
		lbCfg := pl.loadBalancerConfig(w.name)
		lbFiles, err := ecs.RenderLoadBalancer(lbIn, p.Hosts)
		if err != nil {
			return err
		}
		if err := applyConfig(ctx, lbCfg, lbFiles, false, say); err != nil {
			return err
		}
		out, err := ecsTerraform.Outputs(ctx, lbCfg, lbFiles)
		if err != nil {
			return err
		}
		if lb, err = readLoadBalancer(out); err != nil {
			return err
		}
		if lb.ARN == "" || lb.SecurityGroup == "" || lb.DNSName == "" {
			return fmt.Errorf("the load balancer configuration of %s gave no load balancer", w.name)
		}
	}
	if err := pl.waitForCertificates(ctx, p.Hosts, base, lb, say); err != nil {
		return err
	}

	snapshots := ""
	if w.needs != nil && w.installed != "" && p.Profile != "evaluation" && (w.sourceChanged || w.installed != w.chartVersion || w.needs.changesDatabase()) {
		taken, err := w.needs.snapshot(ctx, say)
		if err != nil {
			return err
		}
		for _, role := range sortedKeysOf(taken) {
			snapshots += fmt.Sprintf(". The %s as it was before this update is in the snapshot %s", role, taken[role])
		}
	}

	connections := map[string]chart.Connection{}
	if w.needs != nil {
		managed, err := w.needs.apply(ctx, say, wantsCertificate(p))
		if err != nil {
			return fmt.Errorf("needs: %w%s", err, snapshots)
		}
		for role, c := range managed {
			connections[role] = c
		}
	}
	for _, need := range p.Needs {
		switch need.How {
		case "cloudflare", "vercel":
			c, err := w.applyEdge(ctx, need, say)
			if err != nil {
				return err
			}
			connections[need.Name] = c
		case chart.Existing:
			c, err := existingConnection(need)
			if err != nil {
				return err
			}
			connections[need.Name] = c
		case chart.Container:
			return containerNeedOffACluster(need.Name, need.Type, platform.ECS)
		}
	}

	// The secret: every Secret's keys in one Secrets Manager secret.
	all, err := pl.readSecret(ctx, w.name)
	if err != nil {
		return err
	}
	if all == nil {
		all = map[string]string{}
	}
	notes := map[string]map[string]string{}
	if raw := all[ecsNotes]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &notes); err != nil {
			return fmt.Errorf("the secret's %s key is unreadable: %w", ecsNotes, err)
		}
	}
	now := map[string]map[string][]byte{}
	for _, secret := range p.AllSecrets() {
		data, _, err := splitSecret(all, secret.Name)
		if err != nil {
			return err
		}
		if lost := chart.Lost(secret.Keys, data, madeKeys(notes[secret.Name])); w.installed != "" && len(lost) > 0 && !(data == nil && w.newSecrets[secret.Name]) {
			return fmt.Errorf("the secret %s no longer holds %s of %s, which the chart says must never be replaced (rotate: never). Nothing was changed", pl.secretName(w.name), strings.Join(lost, ", "), secret.Name)
		}
		now[secret.Name] = data
	}
	readKey := func(slot bucketKeySlot) []byte { return now[slot.secret][slot.key] }
	if err := w.needs.bucketKeys(ctx, p, readKey, connections, true, say); err != nil {
		return err
	}
	provided, keyIDs, err := w.sandboxes.apply(ctx, say)
	if err != nil {
		return err
	}
	for need, c := range provided {
		connections[need] = c
	}
	// A key of a Secret the description no longer has stays: nothing
	// says the services that run once this apply is done do not read it,
	// and the secret's keys are not taken away as a side effect.
	next := map[string]string{}
	described := map[string]bool{}
	for _, secret := range p.AllSecrets() {
		described[secret.Name] = true
	}
	for k, v := range all {
		if name, _, _ := strings.Cut(k, "/"); k != ecsNotes && !described[name] {
			next[k] = v
		}
	}
	var changed []string
	// stale are the Secrets whose keys the description no longer reads:
	// they go once the services run without them.
	var stale []stackSecret
	for i, secret := range p.AllSecrets() {
		have := now[secret.Name]
		if w.sandboxes != nil {
			for _, k := range secret.Keys {
				if _, gone := w.sandboxes.revoke[k.Need]; gone && k.From == chart.Empty && k.Field == "key" {
					delete(have, k.Key)
				}
			}
		}
		data, differs, err := chart.SecretData(secret.Keys, have, connections, readCredential)
		if err != nil {
			return err
		}
		changed = append(changed, differs...)
		for k, v := range data {
			next[secret.Name+"/"+k] = string(v)
		}
		// Always, even empty: the record being there says it is kept, so
		// a key it does not name is not one Differently wrote.
		written, keys, _ := w.keysWritten(secret, data, have, notes[secret.Name], say)
		if len(keys) > 0 {
			stale = append(stale, stackSecret{name: secret.Name, written: written, stale: keys})
		}
		note := map[string]string{writtenAnnotation: strings.Join(written, ",")}
		if made := chart.Made(secret.Keys, data); len(made) > 0 {
			note[madeAnnotation] = strings.Join(made, ",")
		}
		if i == 0 && len(keyIDs) > 0 {
			b, err := json.Marshal(keyIDs)
			if err != nil {
				return err
			}
			note[sandboxKeysAnnotation] = string(b)
		}
		notes[secret.Name] = note
	}
	if len(notes) > 0 {
		b, err := json.Marshal(notes)
		if err != nil {
			return err
		}
		next[ecsNotes] = string(b)
	}

	// The chart as Helm renders it for the stack, with the needs' values.
	form, values, err := w.ecsRender(ctx, connections)
	if err != nil {
		return err
	}
	taken, err := pl.takenPriorities(ctx, w.name)
	if err != nil {
		return err
	}
	in := w.ecsInput(form, n, base, taken)
	in.LoadBalancer = lb
	if in.Images, err = w.ecsImages(form); err != nil {
		return err
	}
	// Every task also carries the security group the needs made for the
	// stack, the one its databases and caches let in; none when no need
	// joins the network.
	if group, ok, err := w.needs.stackClients(ctx); err != nil {
		return fmt.Errorf("needs: %w", err)
	} else if ok {
		in.Network.ClientsSecurityGroup = group
	}
	// Every task runs as the stack identity: its role ARN, which the needs
	// make for a stack on a container service.
	if id, ok, err := w.needs.stackIdentity(); err != nil {
		return err
	} else if ok {
		in.TaskRole = id.Name
	}
	files, t, err := ecs.Render(in)
	if err != nil {
		return err
	}
	last, err := pl.release(ctx, w.name)
	if err != nil {
		return err
	}
	current := map[string]string{}
	if last != nil {
		current = last.Serving
	}
	cfg := pl.config(w.name, ecs.StateKey(w.name), "the services")
	var defs map[string]string

	// A task reads the secret's values when it starts, so a service whose
	// task definition stays the same is restarted when they change: not
	// when only the records beside them do.
	secretChanged := !equalSecret(all, next) || len(changed) > 0
	valuesChanged := !equalSecret(withoutNotes(all), withoutNotes(next)) || len(changed) > 0

	// The configuration that writes the secret's container and registry
	// sign-in first: the secret's values go in only once it exists.
	err = stackRollout{
		Resources: func(ctx context.Context) error {
			// Every service and schedule stays on what it runs now; the new
			// task definitions are registered beside them.
			files[ecsServingFile] = servingFile(keep(current, t))
			if err := applyConfig(ctx, cfg, files, false, say); err != nil {
				return fmt.Errorf("%w%s", err, snapshots)
			}
			if secretChanged {
				say("Writing the secret %s (%s)", pl.secretName(w.name), strings.Join(orAll(changed), ", "))
				if err := pl.writeSecret(ctx, pl.secretName(w.name), next); err != nil {
					return err
				}
			}
			if p.PullSecret != "" {
				if err := w.writeRegistry(ctx, pl); err != nil {
					return err
				}
			}
			out, err := ecsTerraform.Outputs(ctx, cfg, files)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(out["task_definitions"], &defs); err != nil {
				return fmt.Errorf("the services configuration's task_definitions output is unreadable: %w", err)
			}
			return nil
		},
		Migrate: func(ctx context.Context) error {
			if t.Migration == nil {
				return nil
			}
			if err := pl.migrate(ctx, w.name, defs[t.Migration.Key], t.Migration.Container, in.Network, say); err != nil {
				w.ecsFailed(ctx, last, values)
				return fmt.Errorf("%w. The version before keeps serving%s", err, snapshots)
			}
			return nil
		},
		Services: func(ctx context.Context) error {
			serving := map[string]string{}
			names := map[string]string{}
			for _, s := range t.Services {
				serving[s.Key] = defs[s.Task.Key]
				names[s.Key] = s.Name
			}
			for _, s := range t.Schedules {
				serving[s.Key] = defs[s.Task.Key]
			}
			files[ecsServingFile] = servingFile(serving)
			say("Moving %s to %s", w.name, w.chartVersion)
			if err := applyConfig(ctx, cfg, files, false, say); err != nil {
				w.ecsFailed(ctx, last, values)
				return fmt.Errorf("%w%s", err, snapshots)
			}
			if valuesChanged {
				for _, s := range t.Services {
					if current[s.Key] == "" || current[s.Key] != serving[s.Key] {
						continue // its new tasks read the new values
					}
					say("Restarting %s: the secret it reads changed", s.Name)
					if _, err := pl.aws(ctx, "ecs", "update-service", "--cluster", pl.cluster, "--service", s.Name, "--force-new-deployment", "--query", "service.serviceName", "--output", "text"); err != nil {
						w.ecsFailed(ctx, last, values)
						return fmt.Errorf("could not restart %s on the new values of the secret: %s%s", s.Name, infraAWSProblem(err), snapshots)
					}
				}
			}
			if err := pl.waitForServices(ctx, t.Services, serving); err != nil {
				w.ecsFailed(ctx, last, values)
				return fmt.Errorf("%w%s", err, snapshots)
			}
			source := ""
			if strings.HasPrefix(w.stack.Release, "oci://") {
				source = w.stack.Release
			}
			r := ecsRelease{Version: w.chartVersion, Attempt: w.chartVersion, Status: "deployed", Source: source, Values: values,
				Serving: serving, Services: names, Previous: current, Config: string(files[tfrun.MainFile])}
			if t.Volume != "" {
				r.BackupDays = &t.BackupDays
			}
			if last != nil {
				r.PreviousVersion = last.Version
			}
			if last != nil && last.Version == w.chartVersion && last.Previous != nil {
				// A change at the same version keeps the version before it.
				r.Previous, r.PreviousVersion = last.Previous, last.PreviousVersion
			}
			if err := pl.record(ctx, w.name, r); err != nil {
				return err
			}
			w.staleAt = ecsRolledOut(&r)
			if len(t.Hosts) > 0 && lb.DNSName != "" {
				say("Reached at %s: point the DNS of %s there (a CNAME, or an alias record; a dns entry that names the stack makes them)", lb.DNSName, strings.Join(t.Hosts, ", "))
			}
			return nil
		},
	}.run(ctx)
	if err != nil {
		return err
	}
	// The keys the description no longer reads go once the services run
	// without them, or, in an update, once they stayed healthy.
	w.stale = stale
	if !w.holdStale {
		if err := w.removeStaleKeys(ctx); err != nil {
			return err
		}
	}
	// A load balancer of the stack's own that no listener of it is on any
	// more goes once the services' configuration took the listeners off.
	if !ownBalancer {
		if err := pl.dropLoadBalancer(ctx, lbIn, say); err != nil {
			return fmt.Errorf("%s is deployed, and its load balancer, which nothing is on any more, could not be removed: %w", w.name, err)
		}
	}
	// A bucket's old access keys go once every service runs with the new
	// one. Its error says so.
	return w.needs.retireKeys(ctx, say)
}

func orAll(changed []string) []string {
	if len(changed) == 0 {
		return []string{"its record"}
	}
	return changed
}

func equalSecret(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// withoutNotes is the stack's secret without the records kept beside the
// values (ecsNotes).
func withoutNotes(all map[string]string) map[string]string {
	out := maps.Clone(all)
	delete(out, ecsNotes)
	return out
}

// removeStaleFromECS takes the stale keys out of the stack's secret: a new
// version of it without them, read again first, so a value written since
// Apply is kept, and a key its record no longer names as written is not
// taken. Secrets Manager keeps the version before as AWSPREVIOUS, as it
// does for any value replaced, until the next write moves that on. A task
// reads only the keys its definition names, so none restarts.
func (w *stackWork) removeStaleFromECS(ctx context.Context) error {
	pl := w.at.ECS
	if r, err := pl.release(ctx, w.name); err != nil {
		return err
	} else if ecsRolledOut(r) != w.staleAt {
		sayChanged(w.stale)
		return nil
	}
	all, err := pl.readSecret(ctx, w.name)
	if err != nil || all == nil {
		return err
	}
	notes := map[string]map[string]string{}
	if raw := all[ecsNotes]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &notes); err != nil {
			return fmt.Errorf("the secret's %s key is unreadable: %w", ecsNotes, err)
		}
	}
	removed := false
	for _, s := range w.stale {
		note := notes[s.name]
		gone := stillWritten(s.stale, note)
		if len(gone) == 0 {
			continue
		}
		sayTaking(s.name, gone)
		for _, k := range gone {
			delete(all, s.name+"/"+k)
		}
		note[writtenAnnotation] = strings.Join(without(writtenKeys(note), gone), ",")
		removed = true
	}
	if !removed {
		return nil
	}
	b, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	all[ecsNotes] = string(b)
	return pl.writeSecret(ctx, pl.secretName(w.name), all)
}

// ecsRolledOut is what the record says runs: the version, and each
// service's and schedule's task definition, which another apply or a
// rollback changes.
func ecsRolledOut(r *ecsRelease) string {
	if r == nil {
		return ""
	}
	out := r.Status + " " + r.Version
	for _, k := range sortedKeysOf(r.Serving) {
		out += " " + k + "=" + r.Serving[k]
	}
	return out
}

// keep is what each service and schedule runs now, for those the new
// version still has: one it no longer has goes.
func keep(current map[string]string, t *ecs.Translation) map[string]string {
	still := map[string]bool{}
	for _, s := range t.Services {
		still[s.Key] = true
	}
	for _, s := range t.Schedules {
		still[s.Key] = true
	}
	out := map[string]string{}
	for k, v := range current {
		if still[k] {
			out[k] = v
		}
	}
	return out
}

// ecsFailed records that the version tried did not take over: the one
// before keeps serving.
func (w *stackWork) ecsFailed(ctx context.Context, last *ecsRelease, values map[string]string) {
	r := ecsRelease{Attempt: w.chartVersion, Status: "failed", Values: values}
	if last != nil {
		r.Version, r.Source, r.Values, r.Serving, r.Previous, r.PreviousVersion, r.Services, r.Config, r.BackupDays = last.Version, last.Source, last.Values, last.Serving, last.Previous, last.PreviousVersion, last.Services, last.Config, last.BackupDays
	}
	if err := w.at.ECS.record(ctx, w.name, r); err != nil {
		fmt.Fprintf(stackProgress, "  %v\n", err)
	}
}

// writeRegistry writes the registry sign-in ECS pulls the images with.
func (w *stackWork) writeRegistry(ctx context.Context, pl *ecsPlace) error {
	_, user, password, err := registrySignIn(w.stack)
	if err != nil {
		return err
	}
	b, err := json.Marshal(map[string]string{"username": user, "password": password})
	if err != nil {
		return err
	}
	return putSecretFile(ctx, pl, pl.registrySecret(w.name), b)
}

// ecsRender renders the chart as Helm would install it for the stack: its
// name, namespace and values, the needs' included.
func (w *stackWork) ecsRender(ctx context.Context, connections map[string]chart.Connection) (*chart.Portable, map[string]string, error) {
	values, err := w.dep.HelmValues(connections)
	if err != nil {
		return nil, nil, err
	}
	b, err := yaml.Marshal(values)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.CreateTemp("", "differently-stack-values-*.yaml")
	if err != nil {
		return nil, nil, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return nil, nil, err
	}
	if err := f.Close(); err != nil {
		return nil, nil, err
	}
	args := []string{"template", w.name, w.chartDir, "--namespace", w.dep.Namespace, "--values", f.Name()}
	for _, file := range w.files {
		args = append(args, "--values", file)
	}
	manifests, err := ecsHelmTemplate(ctx, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("helm template %s: %w", w.name, err)
	}
	form, err := chart.PortableOf(manifests, w.dep.Namespace)
	if err != nil {
		return nil, nil, err
	}
	want, _, err := w.staticValues()
	if err != nil {
		return nil, nil, err
	}
	return form, want, nil
}

// ecsImages are the references each image of the form is deployed as:
// name@sha256:…, resolved when the stack was read. An image that was not
// is refused, so no task definition names a tag.
func (w *stackWork) ecsImages(form *chart.Portable) (map[string]string, error) {
	out := map[string]string{}
	for _, o := range form.Objects {
		if o.Workload == nil {
			continue
		}
		for _, c := range append(append([]chart.PortableContainer{}, o.Workload.Containers...), o.Workload.Init...) {
			if _, ok := out[c.Image]; ok {
				continue
			}
			ref, err := w.pinnedImage(c.Image)
			if err != nil {
				return nil, err
			}
			out[c.Image] = ref
		}
	}
	return out, nil
}

// ecsHelmTemplate runs helm template: the manifests on its output, its
// warnings apart. Tests replace it.
var ecsHelmTemplate = func(ctx context.Context, args ...string) ([]byte, error) {
	if practiceRun != nil {
		return nil, errPracticeOnly
	}
	var out, problem bytes.Buffer
	cmd := exec.CommandContext(ctx, "helm", args...)
	cmd.Stdout, cmd.Stderr = &out, &problem
	if err := cmd.Run(); err != nil {
		if text := strings.TrimSpace(problem.String()); text != "" {
			return nil, errors.New(text)
		}
		return nil, err
	}
	return out.Bytes(), nil
}

// takenPriorities are the listener's rule priorities in the target's range
// that rules other than this stack's hold.
func (pl *ecsPlace) takenPriorities(ctx context.Context, stack string) ([]int, error) {
	if pl.pieces.Listener == "" {
		return nil, nil
	}
	raw, err := pl.aws(ctx, "elbv2", "describe-rules", "--listener-arn", pl.pieces.Listener, "--query", "Rules[?Priority!='default'].[RuleArn,Priority]", "--output", "json")
	if err != nil {
		return nil, errors.New(infraAWSProblem(err))
	}
	var rules [][2]string
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return nil, fmt.Errorf("aws did not list the rules of %s", pl.pieces.Listener)
	}
	var arns []string
	priority := map[string]int{}
	for _, r := range rules {
		p, err := strconv.Atoi(r[1])
		if err != nil || p < pl.pieces.From || p > pl.pieces.To {
			continue
		}
		arns = append(arns, r[0])
		priority[r[0]] = p
	}
	ours := map[string]bool{}
	for len(arns) > 0 {
		// describe-tags takes 20 resources at a time.
		chunk := arns[:min(20, len(arns))]
		arns = arns[len(chunk):]
		raw, err := pl.aws(ctx, append(append([]string{"elbv2", "describe-tags", "--resource-arns"}, chunk...), "--output", "json")...)
		if err != nil {
			return nil, errors.New(infraAWSProblem(err))
		}
		var tags struct {
			TagDescriptions []struct {
				ResourceArn string
				Tags        []struct{ Key, Value string }
			}
		}
		if err := json.Unmarshal([]byte(raw), &tags); err != nil {
			return nil, fmt.Errorf("aws did not list the tags of the listener's rules")
		}
		for _, d := range tags.TagDescriptions {
			inst, st := "", ""
			for _, t := range d.Tags {
				switch t.Key {
				case "differently-installation":
					inst = t.Value
				case "differently-stack":
					st = t.Value
				}
			}
			ours[d.ResourceArn] = inst == pl.installation && st == stack
		}
	}
	var taken []int
	for arn, p := range priority {
		if !ours[arn] {
			taken = append(taken, p)
		}
	}
	sort.Ints(taken)
	return taken, nil
}

// waitForCertificates prints each host's validation record, and the
// stack's own load balancer when it has one, and waits until ACM has
// issued its certificate.
func (pl *ecsPlace) waitForCertificates(ctx context.Context, hosts []string, base ecsBase, lb ecs.LoadBalancer, say func(string, ...any)) error {
	for _, h := range hosts {
		c := base.Certificates[h]
		status, err := pl.certificateStatus(ctx, c.ARN)
		if err != nil {
			return err
		}
		if status == "ISSUED" {
			continue
		}
		say("The certificate for %s waits for this DNS record%s", h, validationWords(c.Validation))
		if lb.DNSName != "" {
			say("Point %s at the load balancer %s too (a CNAME, or an alias record): it answers there once the certificate is issued", h, lb.DNSName)
		}
		say("Waiting for ACM to issue it (up to 40 minutes). A dns entry that names the stack makes this record and the one to the load balancer in one review: differently cloud dns diff, then apply, in another terminal")
		if _, err := pl.aws(ctx, "acm", "wait", "certificate-validated", "--certificate-arn", c.ARN); err != nil {
			return fmt.Errorf("the certificate for %s is not issued yet: make the DNS record%s, then apply again. Nothing of the services was changed", h, validationWords(c.Validation))
		}
	}
	return nil
}

// migrate runs the migration's task once and waits for it to stop: it
// succeeded only when its container exited 0.
func (pl *ecsPlace) migrate(ctx context.Context, stack, definition, container string, n ecs.Network, say func(string, ...any)) error {
	if definition == "" {
		return fmt.Errorf("the migration's task definition was not registered")
	}
	say("Running the migration")
	network := fmt.Sprintf("awsvpcConfiguration={subnets=[%s],securityGroups=[%s],assignPublicIp=DISABLED}", strings.Join(n.PrivateSubnets, ","), strings.Join(n.TaskGroups(), ","))
	arn, err := pl.aws(ctx, "ecs", "run-task", "--cluster", pl.cluster, "--task-definition", definition, "--launch-type", "FARGATE",
		"--network-configuration", network, "--started-by", "differently-migration", "--query", "tasks[0].taskArn", "--output", "text")
	if err != nil {
		return fmt.Errorf("the migration did not start: %s", infraAWSProblem(err))
	}
	arn = strings.TrimSpace(arn)
	if arn == "" || arn == "None" {
		return fmt.Errorf("the migration did not start: ECS gave no task")
	}
	// The CLI's waiter gives up after ten minutes; a migration may take
	// longer, so it is asked again, for an hour in all.
	for try := 0; ; try++ {
		_, err := pl.aws(ctx, "ecs", "wait", "tasks-stopped", "--cluster", pl.cluster, "--tasks", arn)
		if err == nil {
			break
		}
		if try == 5 || !strings.Contains(strings.ToLower(err.Error()), "max attempts") {
			return fmt.Errorf("the migration %s did not stop: %s", arn, infraAWSProblem(err))
		}
	}
	code, err := pl.aws(ctx, "ecs", "describe-tasks", "--cluster", pl.cluster, "--tasks", arn,
		"--query", fmt.Sprintf("tasks[0].containers[?name=='%s'].exitCode | [0]", container), "--output", "text")
	if err != nil {
		return errors.New(infraAWSProblem(err))
	}
	switch c := strings.TrimSpace(code); c {
	case "0":
		return nil
	case "", "None":
		// It never ran: a container it waits for, such as the one that puts
		// a mounted Secret's files in place, did not end well.
		return fmt.Errorf("the migration's container %s never started: a container before it in the task did not end well; their logs are in /differently/%s/%s/%s", container, pl.installation, pl.target.Name, stack)
	default:
		return fmt.Errorf("the migration exited %s; its log is in /differently/%s/%s/%s, stream %s", c, pl.installation, pl.target.Name, stack, container)
	}
}

// waitForServices waits until every service runs its new task definition
// and is stable. The circuit breaker stops a deployment that does not
// become healthy, and rolls it back only when the migration can be undone;
// either way the service is not on the new version, which this says.
func (pl *ecsPlace) waitForServices(ctx context.Context, services []ecs.Service, serving map[string]string) error {
	var names []string
	for _, s := range services {
		names = append(names, s.Name)
	}
	for len(names) > 0 {
		chunk := names[:min(10, len(names))]
		names = names[len(chunk):]
		if _, err := pl.aws(ctx, append([]string{"ecs", "wait", "services-stable", "--cluster", pl.cluster, "--services"}, chunk...)...); err != nil {
			return fmt.Errorf("the services did not become stable: %s", infraAWSProblem(err))
		}
		raw, err := pl.aws(ctx, append(append([]string{"ecs", "describe-services", "--cluster", pl.cluster, "--services"}, chunk...),
			"--query", "services[].{name:serviceName,deployments:deployments[?status=='PRIMARY'].{definition:taskDefinition,state:rolloutState}}", "--output", "json")...)
		if err != nil {
			return errors.New(infraAWSProblem(err))
		}
		var described []struct {
			Name        string
			Deployments []struct{ Definition, State string }
		}
		if err := json.Unmarshal([]byte(raw), &described); err != nil {
			return fmt.Errorf("aws did not describe the services")
		}
		want := map[string]string{}
		for _, s := range services {
			want[s.Name] = serving[s.Key]
		}
		for _, d := range described {
			if len(d.Deployments) == 0 || d.Deployments[0].Definition != want[d.Name] || d.Deployments[0].State != "COMPLETED" {
				return fmt.Errorf("the service %s did not become healthy on its new version: its deployment stopped (aws ecs describe-services --cluster %s --services %s says why)", d.Name, pl.cluster, d.Name)
			}
		}
	}
	return nil
}

// Health reads each service's running and desired tasks.
func (ecsPlatform) Health(ctx context.Context, at stackPlace) (stackHealth, error) {
	pl := at.ECS
	r, err := pl.release(ctx, at.Stack)
	if err != nil || r == nil || len(r.Services) == 0 {
		return stackHealth{}, err
	}
	var names []string
	for _, k := range sortedKeysOf(r.Services) {
		names = append(names, r.Services[k])
	}
	var h stackHealth
	for len(names) > 0 {
		chunk := names[:min(10, len(names))]
		names = names[len(chunk):]
		raw, err := pl.aws(ctx, append(append([]string{"ecs", "describe-services", "--cluster", pl.cluster, "--services"}, chunk...),
			"--query", "services[].[serviceName,runningCount,desiredCount]", "--output", "json")...)
		if err != nil {
			return stackHealth{}, errors.New(infraAWSProblem(err))
		}
		var rows [][]any
		if err := json.Unmarshal([]byte(raw), &rows); err != nil {
			return stackHealth{}, fmt.Errorf("aws did not describe the services of %s", at.Stack)
		}
		for _, row := range rows {
			if len(row) != 3 {
				continue
			}
			name, _ := row[0].(string)
			running, _ := row[1].(float64)
			desired, _ := row[2].(float64)
			h.Services = append(h.Services, serviceHealth{Name: "service/" + name, Ready: int(running), Desired: int(desired)})
		}
	}
	return h, nil
}

// Rollback puts each service and schedule back on the task definition it
// ran before the last update, with the configuration this machine applied.
func (ecsPlatform) Rollback(ctx context.Context, at stackPlace) error {
	pl := at.ECS
	r, err := pl.release(ctx, at.Stack)
	if err != nil {
		return err
	}
	if r == nil || len(r.Previous) == 0 {
		return fmt.Errorf("%s has no version before this one on ECS to go back to", at.Stack)
	}
	if r.Config == "" {
		return fmt.Errorf("the record of %s holds no configuration to apply again: roll back by applying the version before", at.Stack)
	}
	cfg := pl.config(at.Stack, ecs.StateKey(at.Stack), "the services")
	backend, err := tfrun.Backend(cfg)
	if err != nil {
		return err
	}
	say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }
	files := map[string][]byte{tfrun.MainFile: []byte(r.Config), tfrun.BackendFile: backend, ecsServingFile: servingFile(r.Previous)}
	say("Putting %s back on the task definitions it ran before", at.Stack)
	if err := applyConfig(ctx, cfg, files, false, say); err != nil {
		return err
	}
	var services []ecs.Service
	for k, name := range r.Services {
		services = append(services, ecs.Service{Key: k, Name: name})
	}
	if err := pl.waitForServices(ctx, services, r.Previous); err != nil {
		return err
	}
	// The chart version that ran those task definitions is installed again.
	r.Serving, r.Previous = r.Previous, nil
	if r.PreviousVersion != "" {
		r.Version = r.PreviousVersion
	}
	r.Attempt, r.PreviousVersion, r.Status = r.Version, "", "deployed"
	return pl.record(ctx, at.Stack, *r)
}

// Remove takes away the stack's services, schedules, load balancer and
// roles. Its data stays: the secret, the volume with its backups, and the
// logs. So do its base (the group the needs let in, and the certificates)
// and its needs, which follow their own rules.
func (ecsPlatform) Remove(ctx context.Context, at stackPlace) error {
	pl := at.ECS
	cfg := pl.config(at.Stack, ecs.StateKey(at.Stack), "the services")
	in := ecs.Input{Installation: pl.installation, Target: ecs.Target{Name: pl.target.Name, Account: pl.target.Account, Region: pl.target.Location}, Stack: at.Stack}
	probe, err := ecs.RenderRemoved(in, ecs.Kept{})
	if err != nil {
		return err
	}
	o, err := ecsTerraform.Outputs(ctx, cfg, probe)
	if err != nil {
		return err
	}
	var kept ecs.Kept
	if raw := o["kept"]; raw != nil {
		if err := json.Unmarshal(raw, &kept); err != nil {
			return fmt.Errorf("the services configuration's kept output is unreadable: %w", err)
		}
	}
	files, err := ecs.RenderRemoved(in, kept)
	if err != nil {
		return err
	}
	say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }
	if err := applyConfig(ctx, cfg, files, false, say); err != nil {
		return err
	}
	// The listeners went with the services' configuration; the load
	// balancer they were on is a configuration of its own.
	if err := pl.dropLoadBalancer(ctx, in, say); err != nil {
		return fmt.Errorf("the services are gone, and the stack's load balancer could not be removed: %w", err)
	}
	if _, err := pl.aws(ctx, "s3", "rm", "s3://"+pl.bucket()+"/stacks/"+at.Stack+"/"+ecsReleaseKey); err != nil {
		return fmt.Errorf("the services are gone, and the record of %s could not be removed: %s", at.Stack, infraAWSProblem(err))
	}
	return nil
}
