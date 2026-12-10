package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/rights"
	"github.com/different-ai/differently/internal/version"
)

// A stack's managed needs: the database or cache the cloud's own service
// runs. internal/needs renders the Terraform for them and runs the
// installed tool; this file says what to ask it, shows its plan in
// `differently diff`, and turns what it created into the connection that
// `differently apply` writes into the stack's Secret.

// fetchCertificate reads a certificate authority bundle a cloud publishes,
// from a place internal/needs pins.
var fetchCertificate = needs.FetchPublished

// stackNeeds is one stack's managed needs and what the tool says about them.
type stackNeeds struct {
	engine *needs.Engine
	req    needs.Request
	res    needs.Resolution
	// words is the line `diff` shows for each managed need.
	words map[string]string
	// plan is the preview made for `diff`; apply plans again.
	plan needs.Plan
	// applied is the file that notes these needs exist once apply made them.
	applied string
	// keyUsers are the managed buckets' users, by need: the access key of
	// each is made at apply and kept in the stack's Secret (bucketKeys).
	keyUsers map[string]string
	// keysGone are the buckets whose key in the Secret the cloud no longer
	// has, found while reading for `diff`.
	keysGone []string
	// keysExtra are the buckets whose identity holds active keys besides
	// the one in the Secret, found while reading for `diff`, by roles.
	keysExtra [][]string
	// retire is, by identity, the key apply wrote into the Secret, whose
	// identity's other keys go once the services run with it (retireKeys).
	retire map[string]keptKey
	// gateways are the S3 gateways of the managed buckets on Azure that the
	// application reaches through one, by need, found by connections: the
	// platform runs each and gives the application its connection
	// (stack_gateway.go).
	gateways map[string]needs.Gateway
	// unfederated says why the application's service account does not take
	// the stack identity, "" when it does or there is none to take: a
	// cluster with the cloud's workload identity off.
	unfederated string
	// What the target's state said about its cluster, nil when it has none
	// or it was not made by differently cloud apply; and the target and
	// cluster as the file names them. The updater's identity is made from
	// them.
	clusterOut  *infraTargetOutputs
	target      infraTarget
	clusterName string
}

// managedNeeds are the needs the cloud's own service meets.
func managedNeeds(dep *chart.Deployment) []chart.NeedUse {
	var out []chart.NeedUse
	for _, n := range dep.Needs {
		if n.How == chart.Managed {
			out = append(out, n)
		}
	}
	return out
}

// overrides are the settings a stack gives a managed need, by the names the
// recipes use.
func overrides(s chart.StackNeed) map[string]any {
	out := map[string]any{}
	if s.Size != "" {
		out["size"] = s.Size
	}
	if s.StorageGiB != 0 {
		out["storageGiB"] = s.StorageGiB
	}
	if s.BackupDays != nil {
		out["backupDays"] = *s.BackupDays
	}
	if s.HighAvailability != nil {
		out["highAvailability"] = *s.HighAvailability
	}
	if s.DeletionProtection != nil {
		out["deletionProtection"] = *s.DeletionProtection
	}
	if s.MaintenanceWindow != "" {
		out["maintenanceWindow"] = s.MaintenanceWindow
	}
	return out
}

// needsTarget is a target as the needs engine reads it.
func needsTarget(t infraTarget) needs.Target {
	return needs.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location, CLIProfile: t.Profile, ResourceGroup: t.ResourceGroup, Tenant: t.Tenant}
}

// readNeeds resolves the stack's managed needs and asks the installed tool
// what applying them would change. It changes nothing: with no state bucket
// yet, the plan is a preview. on is the platform the stack runs on. A stack
// with no managed need returns nil, unless it runs on a container service:
// that platform attaches the stack identity to every task, service and job,
// so the identity is planned on its own, in the needs' state.
func readNeeds(ctx context.Context, m *manifest.Manifest, file, name, version string, dep *chart.Deployment, s chart.Stack, on platform.Name, form *chart.Portable) (*stackNeeds, error) {
	managed := managedNeeds(dep)
	attached := on != "" && on != platform.Cluster
	if len(managed) == 0 {
		// A managed need this machine created, which the file no longer
		// asks for: it is still running, and nothing here will delete it.
		if left := appliedNeeds(file, s.Target, name); left != "" {
			return nil, fmt.Errorf("the file no longer asks for the managed %s that differently apply created for this stack, and it is still running and billed. Differently never deletes a database. Put the need back; or delete it yourself and then remove %s; or remove that file alone to leave the database running", left, appliedNeedsFile(file, s.Target, name))
		}
		if !attached {
			return nil, nil
		}
	}
	if !attached && s.Target == "" && os.Getenv("DIFFERENTLY_UPDATER") == chart.RunnerCluster {
		return readPinnedNeeds(m, file, name, version, dep, managed)
	}
	if s.Target == "" {
		if attached {
			return nil, fmt.Errorf("%s runs a stack on a target's cloud, and this stack names no target", on.Title())
		}
		return nil, fmt.Errorf("needs.%s: a managed %s is created in a target's cloud account, and this stack names only a kubectl context. Name a target, or give existing: with a reference to one you run", managed[0].Name, managed[0].Type)
	}
	f, err := infraFromManifest(m)
	if err != nil {
		return nil, err
	}
	var target *infraTarget
	for i := range f.Targets {
		if f.Targets[i].Name == s.Target {
			target = &f.Targets[i]
		}
	}
	if target == nil {
		return nil, fmt.Errorf("target %s is not one of the file's targets", s.Target)
	}
	cache, err := manifest.CacheDir(file)
	if err != nil {
		return nil, err
	}
	n := &stackNeeds{
		engine: &needs.Engine{CacheDir: cache, Run: toolRunner, Tool: cliTerraformTool(), Progress: stackProgress, Edit: editsHook},
		req: needs.Request{
			Installation: m.Installation, Stack: name, StackVersion: version, Profile: dep.Profile,
			Target: needsTarget(*target),
			Needs:  map[string]needs.Need{},
			// A Container Apps runner's job holds the vaults' role by its
			// approval and may assign none.
			SecretsRoleHeld: stackApplierHoldsSecretsRole,
		},
		words:       map[string]string{},
		applied:     appliedNeedsFile(file, s.Target, name),
		target:      *target,
		clusterName: f.Cluster.Name,
	}
	if attached {
		n.req.Platform = on
	}
	addManaged(n, managed)
	// What each need comes to, before any tool or cloud is asked.
	if err := n.resolve(); err != nil {
		return nil, err
	}
	// The stack identity alone joins no network.
	if len(managed) > 0 {
		// A stack on the cluster has one by the rules; one on a container
		// service asks the cloud, as choosing the platform did (kept).
		has := true
		if attached {
			has, _ = targetHasCluster(ctx, m, target.Name)
		}
		network, out, err := targetNetwork(ctx, f, *target, file, has)
		if err != nil {
			return nil, err
		}
		n.req.Network = network
		if out != nil && out.HasCluster {
			n.clusterOut = out
		}
		if attached {
			// A container service has no nodes: its tasks carry the
			// security group the needs make for the stack (AWS).
			n.req.Network.ClientSecurityGroups = nil
		}
	}
	// On a cluster the application's service account takes the stack
	// identity; a container service attaches it instead. On Azure the S3
	// gateway of each managed bucket takes it, as its own service account
	// in the stack's namespace, and the application's service account only
	// when the chart speaks Azure Blob and every pod of it may take the
	// identity: then that bucket is the application's, with no gateway.
	if bucket := azureBucket(managed); !attached && target.Cloud == "azure" && bucket != "" {
		facts, why, err := workloadFacts(ctx, n, dep.Namespace, "")
		if err != nil {
			return nil, err
		}
		if why != "" {
			return nil, fmt.Errorf("needs.%s: a managed bucket on Azure is reached as the stack identity through Microsoft Entra Workload ID, by its S3 gateway or by the application, and %s", bucket, why)
		}
		n.req.Gateway = &needs.Workload{Namespace: dep.Namespace, Issuer: facts.Issuer}
		if speaksAzureBlob(managed) {
			if why := azurePodsWhy(form, dep.ServiceAccount); why != "" {
				n.unfederated = why
			} else {
				n.req.Application = &needs.Workload{Namespace: dep.Namespace, ServiceAccount: dep.ServiceAccount, Issuer: facts.Issuer}
			}
		}
		if !n.anyGateway() {
			n.req.Gateway = nil
		}
	} else if !attached && dep.ServiceAccount != "" && n.res.GrantsToStack(target.Cloud) {
		facts, why, err := workloadFacts(ctx, n, dep.Namespace, dep.ServiceAccount)
		if err != nil {
			return nil, err
		}
		n.req.Application, n.unfederated = facts, why
		if why != "" {
			n.req.Application = nil
		}
	}
	if n.plan, err = n.engine.Plan(ctx, n.req, needs.PlanOptions{}); err != nil {
		return nil, err
	}
	return n, nil
}

// stackIdentity is what the application's service account carries to take
// the stack identity its needs grant to; ok is false with none to take. On
// a container service it is the identity the platform attaches.
func (n *stackNeeds) stackIdentity() (needs.Identity, bool, error) {
	if n == nil {
		return needs.Identity{}, false, nil
	}
	return n.engine.StackIdentity(n.req)
}

// attachedIdentity is what a container service attaches to the stack's
// tasks, services and jobs, read from the needs' state once apply made it:
// the role's ARN, the service account's email, or the managed identity's
// resource ID, client ID and principal ID. None of it is a secret.
func (n *stackNeeds) attachedIdentity(ctx context.Context) (needs.AttachedIdentity, error) {
	if n == nil {
		return needs.AttachedIdentity{}, errors.New("the stack has no needs read, so no stack identity to attach")
	}
	return n.engine.AttachedIdentity(ctx, n.req)
}

// stackClients is the security group a container service gives to every
// task of the stack, which its databases and caches let in alone, read
// from the needs' state once apply made it. ok is false when the needs
// make none: on a cluster, off AWS, or with no need that joins the network.
func (n *stackNeeds) stackClients(ctx context.Context) (group string, ok bool, err error) {
	if n == nil {
		return "", false, nil
	}
	return n.engine.StackClients(ctx, n.req)
}

// clientsLines are what diff says about the stack's own security group,
// when the plan makes it.
func (n *stackNeeds) clientsLines() []string {
	if n == nil {
		return nil
	}
	name := n.plan.MakesStackClients(n.req)
	if name == "" {
		return nil
	}
	return []string{fmt.Sprintf("security group %s: made for the stack; %s gives it to every task, and the stack's databases and caches let in this group alone", name, n.req.Platform.Title())}
}

// identityLines are what diff says about the stack identity a container
// service attaches, when the plan makes it: what it is, how the platform
// gives it to the tasks, and the right whoever deploys them needs on it.
func (n *stackNeeds) identityLines() []string {
	if n == nil || n.req.Platform == "" || n.req.Platform == platform.Cluster {
		return nil
	}
	id, ok, err := n.stackIdentity()
	if err != nil || !ok {
		return nil
	}
	if !n.plan.MakesStackIdentity(n.req) {
		return nil
	}
	return []string{
		fmt.Sprintf("stack identity %s: made for the stack; %s gives it to every task, service and job as %s, and the stack's needs are granted to it", id.Name, n.req.Platform.Title(), id.Product),
		fmt.Sprintf("before you apply: whoever deploys the stack needs %s", id.DeployerNeeds),
	}
}

// azureBucket is the first managed bucket among managed, "" for none: on
// Azure it is served through a gateway on a cluster.
func azureBucket(managed []chart.NeedUse) string {
	for _, n := range managed {
		if n.Type == chart.ObjectStorage {
			return n.Name
		}
	}
	return ""
}

// speaksAzureBlob reports whether a managed bucket's chart lists azure-blob.
func speaksAzureBlob(managed []chart.NeedUse) bool {
	for _, n := range managed {
		if n.Type == chart.ObjectStorage && slices.Contains(n.API, needs.APIAzureBlob) {
			return true
		}
	}
	return false
}

// anyGateway reports whether a managed bucket on Azure is served through
// an S3 gateway, which then takes the stack identity.
func (n *stackNeeds) anyGateway() bool {
	for role := range n.req.Needs {
		if path, ok := n.engine.BucketPath(n.req, role); ok && path.Gateway != nil {
			return true
		}
	}
	return false
}

// azurePodsWhy says why the chart's pods cannot take the stack identity
// through Microsoft Entra Workload ID on an AKS cluster, "" when every one
// of them can: each runs as account, the service account the identity is
// federated to and Differently annotates, and carries the label AKS's
// webhook reads. form is the chart rendered with the stack's values. Any
// doubt keeps a bucket behind its gateway, which always works.
func azurePodsWhy(form *chart.Portable, account string) string {
	if account == "" {
		return "its chart names no service account (serviceAccount in stack.yaml) for the stack identity to be federated to"
	}
	if form == nil {
		return "its chart's pods were not read"
	}
	pods := 0
	for _, o := range form.Objects {
		w := o.Workload
		if w == nil {
			continue
		}
		pods++
		if w.Identity != account {
			runs := "the namespace's default service account"
			if w.Identity != "" {
				runs = "service account " + w.Identity
			}
			return fmt.Sprintf("%s runs as %s, not %s, which takes the stack identity", o, runs, account)
		}
		if !w.AzureWorkloadIdentity {
			return fmt.Sprintf("%s does not carry the label %s: \"true\", so AKS gives it no token for the stack identity", o, chart.AzureWorkloadIdentityLabel)
		}
	}
	if pods == 0 {
		return "its chart runs no pod"
	}
	return ""
}

// applicationIdentity is what the application's service account carries
// to take the stack identity, with the client ID on Azure once an apply
// made the identity; ok is false with none to take.
func (n *stackNeeds) applicationIdentity(ctx context.Context) (needs.Identity, bool, error) {
	if n == nil {
		return needs.Identity{}, false, nil
	}
	return n.engine.ApplicationIdentity(ctx, n.req)
}

func addManaged(n *stackNeeds, managed []chart.NeedUse) {
	for _, need := range managed {
		n.req.Needs[need.Name] = needs.Need{Type: need.Type, Version: need.Version, Provider: needs.ProviderManaged, Overrides: overrides(need.Settings), APIs: need.API}
	}
}

func (n *stackNeeds) resolve() (err error) {
	if n.res, err = n.engine.Resolve(n.req); err != nil {
		return err
	}
	for _, r := range n.res.Needs {
		n.words[r.Role] = r.Summary
		if r.Protection != "" {
			n.words[r.Role] += "; " + r.Protection
		}
	}
	return nil
}

// pinnedNeeds is what a person's apply leaves the updater in the cluster
// about the stack's managed needs, beside its setup file: where they are, and
// the fingerprint of the files that were applied. The updater renders the
// needs again from it and changes nothing in the cloud: different files
// wait for a person.
type pinnedNeeds struct {
	Target  needs.Target  `json:"target"`
	Network needs.Network `json:"network"`
	// Application is the application's service account, which the needs'
	// files federate the stack identity to.
	Application *needs.Workload `json:"application,omitempty"`
	// Gateway is where the S3 gateways of managed buckets on Azure run,
	// which the needs' files federate the stack identity to too.
	Gateway     *needs.Workload `json:"gateway,omitempty"`
	Fingerprint string          `json:"fingerprint"`
	// Needs are what each need came to, as diff says it.
	Needs map[string]string `json:"needs"`
	// Approved are the rights the person's apply gave the updater's
	// identity, as this release declared them. The pod acts only within
	// them (checkUpdaterRights).
	Approved rights.Set `json:"approved"`
}

// updaterNeedsFile is the pinned needs' file beside the updater's setup file.
const updaterNeedsFile = "needs.json"

// pin is what the updater in the cluster is given about these needs.
func (n *stackNeeds) pin() (pinnedNeeds, error) {
	fp, err := n.engine.Fingerprint(n.req)
	if err != nil {
		return pinnedNeeds{}, err
	}
	scope, err := n.engine.UpdaterScope(n.req)
	if err != nil {
		return pinnedNeeds{}, err
	}
	approved := scope.Rights()
	approved.Release = version.Version
	t := n.req.Target
	t.CLIProfile = "" // this machine's, never the cluster's
	return pinnedNeeds{Target: t, Network: n.req.Network, Application: n.req.Application, Gateway: n.req.Gateway, Fingerprint: fp, Needs: n.words, Approved: approved}, nil
}

// readPinnedNeeds is readNeeds in the updater's pod: the target and network
// a person's apply pinned, an engine that plans nothing, and a refusal when
// the needs would come to other files than were applied.
func readPinnedNeeds(m *manifest.Manifest, file, name, version string, dep *chart.Deployment, managed []chart.NeedUse) (*stackNeeds, error) {
	path := filepath.Join(filepath.Dir(manifest.RootFile(file)), updaterNeedsFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("needs.%s: the updater was given nothing about the stack's managed needs (%s); differently apply gives it", managed[0].Name, updaterNeedsFile)
	}
	var p pinnedNeeds
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cache, err := manifest.CacheDir(file)
	if err != nil {
		return nil, err
	}
	n := &stackNeeds{
		engine: &needs.Engine{CacheDir: cache, Run: toolRunner, Progress: stackProgress, InCluster: true},
		req: needs.Request{
			Installation: m.Installation, Stack: name, StackVersion: version, Profile: dep.Profile,
			Target: p.Target, Network: p.Network, Application: p.Application, Gateway: p.Gateway, Needs: map[string]needs.Need{},
		},
		words: map[string]string{},
	}
	addManaged(n, managed)
	if err := n.resolve(); err != nil {
		return nil, err
	}
	fp, err := n.engine.Fingerprint(n.req)
	if err != nil {
		return nil, err
	}
	if fp != p.Fingerprint {
		var changed []string
		for _, role := range sortedKeysOf(n.words) {
			if was := p.Needs[role]; was != n.words[role] {
				if was == "" {
					was = "nothing"
				}
				changed = append(changed, fmt.Sprintf("needs.%s would be %s, and is %s", role, n.words[role], was))
			}
		}
		if len(changed) == 0 {
			changed = []string{"the files Differently writes for its needs differ from the ones a person applied"}
		}
		return nil, fmt.Errorf("this version changes what the cloud runs for the stack (%s), which the updater in the cluster never does: a person runs differently update", strings.Join(changed, "; "))
	}
	if err := checkUpdaterRights(n, p.Approved); err != nil {
		return nil, err
	}
	return n, nil
}

// checkUpdaterRights stops the updater in the cluster before it changes
// anything when this release needs rights the person's apply did not give
// its identity: an updater image of a newer release than the CLI that
// applied, say, whose recipes snapshot a database with one more call. The
// updater never widens its own identity (it runs no Terraform); a person's
// differently apply shows the new grants on updater: lines and gives them.
func checkUpdaterRights(n *stackNeeds, approved rights.Set) error {
	scope, err := n.engine.UpdaterScope(n.req)
	if err != nil {
		return err
	}
	needed := scope.Rights()
	needed.Release = version.Version
	d := rights.Compare(needed, approved)
	if !d.Widens() {
		return nil
	}
	was := "no rights recorded"
	if approved.Holder != "" {
		was = "the rights differently apply " + orUnknown(approved.Release) + " gave it"
	}
	return fmt.Errorf("this release (%s) needs rights the updater's identity on %s was not given (%s): %s. Nothing was changed. The updater never widens its own rights: a person approves them by running differently apply, which shows them on updater: lines",
		version.Version, n.req.Target.Name, was, strings.Join(d.Lines(), "; "))
}

func orUnknown(s string) string {
	if s == "" {
		return "of an unknown release"
	}
	return s
}

// details are the lines `diff` shows for what the tool would change, and
// whether apply may go ahead. A plan that would delete a database, or put a
// new, empty one in its place, is never applied from here.
func (n *stackNeeds) details() (lines []string, refused error) {
	if n == nil || n.plan.Empty() {
		return nil, nil
	}
	var lost []string
	for _, c := range n.plan.Changes {
		role := c.Role
		if role == "" {
			role = "shared"
		}
		lines = append(lines, fmt.Sprintf("needs.%s: %s", role, c.Text()))
		if c.Removed {
			lost = append(lost, fmt.Sprintf("needs.%s: the file no longer asks for it as a managed need, and applying would delete %s %s and its data. differently apply does not do that: put the need back, or delete it yourself once its data is somewhere else%s",
				role, c.Type, c.Name, liftFirst))
			continue
		}
		if c.Primary && (c.Action == needs.ActionReplace || c.Action == needs.ActionDestroy) {
			lost = append(lost, fmt.Sprintf("needs.%s: this would delete %s %s and its data (%s). differently apply does not do that: change the setting back, or move the data and remove the old one yourself%s",
				role, c.Type, c.Name, strings.Join(c.Changed, ", "), n.protectedNote(role)))
		}
	}
	lines = append(lines, n.identityLines()...)
	lines = append(lines, n.clientsLines()...)
	for _, line := range n.plan.Irreversible {
		lines = append(lines, "before you apply: "+line)
	}
	if n.plan.NewStateBucket != "" {
		lines = append(lines, fmt.Sprintf("state: apply first creates the bucket %s, where %s keeps what it created; this plan is a preview until then", n.plan.NewStateBucket, n.plan.Tool.Product))
	}
	if len(lost) > 0 {
		return lines, errors.New(strings.Join(append(lost, lines...), "\n"))
	}
	return lines, nil
}

// liftFirst says how to delete a need the cloud protects: a person turns the
// protection off, applies, and deletes it with the cloud's own tools.
const liftFirst = ". While its deletion protection is on, the cloud refuses to delete it too: set deletionProtection: false in the need's settings and apply first"

// protectedNote is liftFirst for a need that is protected, and nothing for
// one that is not.
func (n *stackNeeds) protectedNote(role string) string {
	for _, r := range n.res.Needs {
		if r.Role == role && strings.HasPrefix(r.Protection, "protected") {
			return liftFirst
		}
	}
	return ""
}

// apply creates or changes what the needs ask for, and returns each need's
// connection with its password read from where the cloud keeps it.
// wantsCertificate says which needs' certificate bundle the chart asks for.
func (n *stackNeeds) apply(ctx context.Context, say func(string, ...any), wantsCertificate map[string]bool) (map[string]chart.Connection, error) {
	if n.engine.InCluster {
		// The needs are as a person applied them (readPinnedNeeds): only
		// their connections are read.
		return n.connections(ctx, wantsCertificate)
	}
	shown := changeLines(n.plan)
	plan, err := n.engine.Plan(ctx, n.req, needs.PlanOptions{CreateState: true})
	if err != nil {
		return nil, err
	}
	n.plan = plan
	if _, refused := n.details(); refused != nil {
		return nil, refused
	}
	// Only the plan that was shown is applied. The cloud may have changed
	// since: then the new plan is shown, and nothing is applied from it.
	if now := changeLines(plan); !slices.Equal(shown, now) {
		return nil, fmt.Errorf("the plan changed since it was shown, so nothing was applied. It is now:\n%s\nRun differently diff again and apply what it shows", strings.Join(now, "\n"))
	}
	if !plan.Empty() {
		say("Applying %d change(s) on %s with %s; a new database takes several minutes", len(plan.Changes), n.req.Target.Name, plan.Tool.Product)
		if err := n.engine.Apply(ctx, n.req, plan); err != nil {
			return nil, err
		}
	}
	n.noteApplied()
	return n.connections(ctx, wantsCertificate)
}

// changeLines are a plan's changes as `diff` shows them.
func changeLines(plan needs.Plan) []string {
	lines := []string{}
	for _, c := range plan.Changes {
		role := c.Role
		if role == "" {
			role = "shared"
		}
		lines = append(lines, fmt.Sprintf("needs.%s: %s", role, c.Text()))
	}
	return lines
}

// appliedNeedsFile is where apply notes that it created managed needs for
// a stack from this machine. The tool's state says so too, but reading it
// takes the needs to ask about, and a stack that dropped them has none.
func appliedNeedsFile(file, target, stack string) string {
	cache, err := manifest.CacheDir(file)
	if err != nil || target == "" {
		return ""
	}
	return filepath.Join(cache, "needs-applied", target, stack)
}

// appliedNeeds names the managed needs apply created for a stack from this
// machine, "" when it created none.
func appliedNeeds(file, target, stack string) string {
	path := appliedNeedsFile(file, target, stack)
	if path == "" {
		return ""
	}
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

// noteApplied records the managed needs that now exist. A failure to
// write it loses a warning, not data, so it is not an error.
func (n *stackNeeds) noteApplied() {
	if n.applied == "" || n.engine.InCluster {
		return
	}
	var roles []string
	for _, r := range n.res.Needs {
		if r.Provider == needs.ProviderManaged {
			roles = append(roles, r.Type+" ("+r.Role+")")
		}
	}
	if os.MkdirAll(filepath.Dir(n.applied), 0o755) == nil {
		_ = os.WriteFile(n.applied, []byte(strings.Join(roles, ", ")+"\n"), 0o644)
	}
}

// connections reads each need's connection from what the tool created, and
// its password from where the cloud keeps it. It changes nothing, and it
// reads the password again each time: the cloud may have rotated it.
func (n *stackNeeds) connections(ctx context.Context, wantsCertificate map[string]bool) (map[string]chart.Connection, error) {
	connections, unread, err := n.connectionsForDiff(ctx, wantsCertificate)
	if err == nil && unread != nil {
		return nil, unread
	}
	return connections, err
}

// connectionsForDiff is connections for a caller that can go on without a
// password the cloud refuses this identity (a pull request's): such a need
// keeps the rest of its connection with no password, and unread is the
// refusal, nil when every password was read. Nothing is ever deployed with
// what it returns when unread is set (secretsRead).
func (n *stackNeeds) connectionsForDiff(ctx context.Context, wantsCertificate map[string]bool) (connections map[string]chart.Connection, unread, err error) {
	outputs, err := n.engine.Outputs(ctx, n.req)
	if err != nil {
		return nil, nil, err
	}
	connections = map[string]chart.Connection{}
	for role, c := range outputs {
		if c.Path != nil {
			if conn, ok := n.bucketPath(role, c); ok {
				connections[role] = conn
			}
			continue
		}
		if c.AccessKeyUser != "" {
			connections[role] = n.bucket(role, c)
			continue
		}
		// Fail closed: a database or cache whose connection would not check
		// the server's certificate is not handed to the application.
		if err := c.CheckVerified(); err != nil {
			return nil, nil, fmt.Errorf("needs.%s: %w, so the stack is not deployed with it", role, err)
		}
		password := ""
		if c.Password != "" {
			password, err = n.engine.Secret(ctx, n.req, c.Password)
			switch {
			case errors.Is(err, needs.ErrSecretDenied):
				unread, password = fmt.Errorf("needs.%s: reading its password: %w", role, err), ""
			case err != nil:
				return nil, nil, fmt.Errorf("needs.%s: reading its password: %w", role, err)
			}
		}
		conn := chart.Connection{URL: c.URL(password), Host: c.Host, Port: c.Port, Database: c.Database, Username: c.Username, Password: password, TLS: true,
			TLSQuery: chart.VerifiedTLSQuery(n.typeOf(role))}
		if wantsCertificate[role] {
			if conn.CACertificate, err = n.certificateAuthorities(ctx, c); err != nil {
				return nil, nil, fmt.Errorf("needs.%s: reading its certificate authorities: %w", role, err)
			}
		}
		connections[role] = conn
	}
	return connections, unread, nil
}

// typeOf is a managed need's type: mysql, postgres, redis.
func (n *stackNeeds) typeOf(role string) string {
	for _, r := range n.res.Needs {
		if r.Role == role {
			return r.Type
		}
	}
	return ""
}

// certificateAuthorities reads the authorities that sign a need's server
// certificate, from where its recipe says they are, as one PEM bundle.
func (n *stackNeeds) certificateAuthorities(ctx context.Context, c needs.Connection) (string, error) {
	var pems []string
	for _, u := range c.CACertificateURLs {
		pem, err := fetchCertificate(ctx, u)
		if err != nil {
			return "", err
		}
		pems = append(pems, strings.TrimSpace(pem))
	}
	if c.CACertificateRef != "" {
		pem, err := n.engine.CACertificate(ctx, n.req, c.CACertificateRef)
		if err != nil {
			return "", err
		}
		pems = append(pems, strings.TrimSpace(pem))
	}
	return strings.Join(pems, "\n") + "\n", nil
}

// exists reports whether the managed needs are created and as the file
// asks: nothing left for the tool to change.
func (n *stackNeeds) exists() bool { return n != nil && n.plan.Empty() }

// changesDatabase reports whether the plan changes a database that already
// exists: its size, its storage, its settings. A snapshot comes first.
func (n *stackNeeds) changesDatabase() bool {
	for _, c := range n.plan.Changes {
		if c.Primary && c.Action == needs.ActionChange {
			return true
		}
	}
	return false
}

// creates reports whether the plan creates the need's own resource: the
// database is not there yet.
func (n *stackNeeds) creates(role string) bool {
	for _, c := range n.plan.Changes {
		if c.Role == role && c.Primary && c.Action == needs.ActionCreate {
			return true
		}
	}
	return false
}

// snapshot takes a snapshot of each managed database before a migration and
// returns their names by need.
func (n *stackNeeds) snapshot(ctx context.Context, say func(string, ...any)) (map[string]string, error) {
	taken := map[string]string{}
	stamp := time.Now().UTC().Format("20060102-150405")
	for _, r := range n.res.Needs {
		if r.Provider != needs.ProviderManaged || (r.Type != "mysql" && r.Type != "postgres") {
			continue
		}
		if n.creates(r.Role) {
			continue // not there yet: nothing to keep
		}
		say("Taking a snapshot of the %s before anything changes", r.Role)
		name, err := n.engine.Snapshot(ctx, n.req, r.Role, stamp)
		if err != nil {
			return taken, fmt.Errorf("needs.%s: the snapshot before the update failed, so the update did not start: %w", r.Role, err)
		}
		say("Snapshot %s is complete", name)
		taken[r.Role] = name
	}
	return taken, nil
}

// targetNetwork is the network of a stack's target, for a managed need to
// join. `differently cloud apply` records it in the target's state, with or
// without a cluster, with what a need must share with the other stacks on
// it: on Azure the private DNS zones the target linked, and the subnet it
// delegates to MySQL. A cluster made some other way is asked of the cloud's
// CLI. A target without a cluster that cloud apply has not applied has no
// network yet, and the needs refuse, saying to run it: nothing here guesses
// one from the file.
//
// The target's outputs are returned too, nil when its state holds none.
func targetNetwork(ctx context.Context, f infraFile, t infraTarget, file string, hasCluster bool) (needs.Network, *infraTargetOutputs, error) {
	t.clusterless = !hasCluster
	dir, err := os.MkdirTemp("", "differently-target-outputs-")
	if err != nil {
		return needs.Network{}, nil, err
	}
	defer os.RemoveAll(dir)
	out, ok, err := readInfraTargetOutputs(ctx, f, t, file, dir)
	if err != nil {
		return needs.Network{}, nil, fmt.Errorf("target %s: could not read what differently cloud apply recorded about its network: %w", t.Name, err)
	}
	if ok {
		if n, ok := networkFromOutputs(out); ok {
			return n, &out, nil
		}
	}
	if !hasCluster {
		return needs.Network{}, nil, nil
	}
	n, err := stackNetwork(ctx, f.Cluster.Name, t)
	return n, nil, err
}

// networkFromOutputs is the network as the cluster's outputs give it, and
// false when they leave out what a need joins.
func networkFromOutputs(out infraTargetOutputs) (needs.Network, bool) {
	switch {
	case out.AWS != nil:
		n := out.AWS.Network
		groups := slices.Clone(n.NodeSecurityGroups)
		slices.Sort(groups)
		subnets := slices.Clone(n.PrivateSubnets)
		slices.Sort(subnets)
		return needs.Network{ID: n.VPCID, PrivateSubnets: subnets, ClientSecurityGroups: slices.Compact(groups)}, n.VPCID != "" && len(subnets) > 0
	case out.GCP != nil:
		n := out.GCP.Network
		return needs.Network{ID: n.Network, PrivateSubnets: []string{n.Subnetwork}}, n.Network != "" && n.Subnetwork != ""
	case out.Azure != nil:
		// A private endpoint goes in the subnet the target keeps for them,
		// and its DNS record in the zone the target already linked; a MySQL
		// server in the subnet delegated to it, when there is one.
		n := out.Azure.Network
		network := needs.Network{ID: n.NetworkID, PrivateSubnets: []string{n.PrivateEndpointSubnetID}, PrivateDNSZones: n.PrivateDNSZones}
		if n.MySQLSubnetID != "" {
			network.DelegatedSubnets = map[string]string{mysqlDelegation: n.MySQLSubnetID}
		}
		return network, n.NetworkID != "" && n.PrivateEndpointSubnetID != ""
	}
	return needs.Network{}, false
}

// stackNetwork asks the cloud's CLI for the network of a cluster
// Differently did not create.
func stackNetwork(ctx context.Context, cluster string, t infraTarget) (needs.Network, error) {
	first := fmt.Sprintf("Run differently cloud apply for target %s first: it creates the cluster and its network.", t.Name)
	switch t.Cloud {
	case "aws":
		raw, err := toolRun(ctx, "aws", awsArgs(t, "eks", "describe-cluster", "--name", cluster, "--query", "cluster.resourcesVpcConfig", "--output", "json")...)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "resourcenotfoundexception") {
				return needs.Network{}, fmt.Errorf("there is no EKS cluster %s in %s. %s", cluster, t.Location, first)
			}
			return needs.Network{}, errors.New(infraAWSProblem(err))
		}
		var vpc struct {
			VpcID                  string `json:"vpcId"`
			ClusterSecurityGroupID string `json:"clusterSecurityGroupId"`
		}
		if json.Unmarshal([]byte(raw), &vpc) != nil || vpc.VpcID == "" || vpc.ClusterSecurityGroupID == "" {
			return needs.Network{}, fmt.Errorf("aws did not say which network the cluster %s is in", cluster)
		}
		var subnets []string
		if n := t.Network; n != nil && n.VPC == vpc.VpcID {
			// The private subnets the file names, in the existing VPC.
			subnets = slices.Clone(n.PrivateSubnets)
		} else {
			// The private subnets are the ones tagged for internal load
			// balancers: a database there has no route to the internet.
			raw, err = toolRun(ctx, "aws", awsArgs(t, "ec2", "describe-subnets",
				"--filters", "Name=vpc-id,Values="+vpc.VpcID, "Name=tag:kubernetes.io/role/internal-elb,Values=1",
				"--query", "Subnets[].SubnetId", "--output", "json")...)
			if err != nil {
				return needs.Network{}, errors.New(infraAWSProblem(err))
			}
			if json.Unmarshal([]byte(raw), &subnets) != nil {
				return needs.Network{}, fmt.Errorf("aws did not list the subnets of %s", vpc.VpcID)
			}
		}
		slices.Sort(subnets)
		if len(subnets) < 2 {
			return needs.Network{}, fmt.Errorf("the cluster's network %s has %d private subnets (tagged kubernetes.io/role/internal-elb=1) and a managed database needs two, in two zones", vpc.VpcID, len(subnets))
		}
		// Every group a node carries is let in: the cluster's own, and the
		// ones a node group with its own launch template has instead.
		raw, err = toolRun(ctx, "aws", awsArgs(t, "ec2", "describe-instances",
			"--filters", "Name=vpc-id,Values="+vpc.VpcID, "Name=tag:kubernetes.io/cluster/"+cluster+",Values=owned,shared", "Name=instance-state-name,Values=pending,running",
			"--query", "Reservations[].Instances[].SecurityGroups[].GroupId", "--output", "json")...)
		if err != nil {
			return needs.Network{}, errors.New(infraAWSProblem(err))
		}
		var onNodes []string
		if json.Unmarshal([]byte(raw), &onNodes) != nil {
			return needs.Network{}, fmt.Errorf("aws did not list the security groups of the nodes of %s", cluster)
		}
		groups := append([]string{vpc.ClusterSecurityGroupID}, onNodes...)
		slices.Sort(groups)
		return needs.Network{ID: vpc.VpcID, PrivateSubnets: subnets, ClientSecurityGroups: slices.Compact(groups)}, nil
	case "gcp":
		raw, err := toolRun(ctx, "gcloud", "container", "clusters", "describe", cluster, "--location="+t.Location, "--project="+t.Account,
			"--format=json(networkConfig.network,networkConfig.subnetwork)")
		if err != nil {
			if infraNotFound(err) {
				return needs.Network{}, fmt.Errorf("there is no GKE cluster %s in %s. %s", cluster, t.Location, first)
			}
			return needs.Network{}, fmt.Errorf("gcloud could not read the cluster %s: %s", cluster, toolProblem(err))
		}
		var described struct {
			NetworkConfig struct{ Network, Subnetwork string }
		}
		if json.Unmarshal([]byte(raw), &described) != nil || described.NetworkConfig.Network == "" || described.NetworkConfig.Subnetwork == "" {
			return needs.Network{}, fmt.Errorf("gcloud did not say which network the cluster %s is in", cluster)
		}
		return needs.Network{ID: described.NetworkConfig.Network, PrivateSubnets: []string{described.NetworkConfig.Subnetwork}}, nil
	case "azure":
		if t.ResourceGroup == "" {
			return needs.Network{}, fmt.Errorf("target %s names no resourceGroup, and a managed need on Azure is created in one", t.Name)
		}
		raw, err := toolRun(ctx, "az", "aks", "show", "--name", cluster, "--resource-group", t.ResourceGroup, "--subscription", t.Account,
			"--query", "agentPoolProfiles[0].vnetSubnetId", "--output", "tsv")
		if err != nil {
			if infraNotFound(err) {
				return needs.Network{}, fmt.Errorf("there is no AKS cluster %s in resource group %s. %s", cluster, t.ResourceGroup, first)
			}
			return needs.Network{}, fmt.Errorf("az could not read the cluster %s: %s", cluster, toolProblem(err))
		}
		// The private endpoint takes an address in the nodes' subnet, in the
		// virtual network that subnet belongs to; in an existing network,
		// in the subnet the file keeps for endpoints.
		subnet := strings.TrimSpace(raw)
		if n := t.Network; n != nil {
			if network, nodes, endpoints := aksNetworkIDs(t.Account, t.ResourceGroup, n); strings.EqualFold(subnet, nodes) {
				found := needs.Network{ID: network, PrivateSubnets: []string{endpoints}}
				if mysql := mysqlSubnetID(t.Account, t.ResourceGroup, n); mysql != "" {
					found.DelegatedSubnets = map[string]string{mysqlDelegation: mysql}
				}
				return found, nil
			}
		}
		network, _, found := strings.Cut(subnet, "/subnets/")
		if !found {
			return needs.Network{}, fmt.Errorf("the cluster %s runs in a network AKS manages, and a managed need joins a virtual network of your own: create the cluster with its own subnet", cluster)
		}
		return needs.Network{ID: network, PrivateSubnets: []string{subnet}}, nil
	}
	// No recipe exists for other clouds; the engine says so.
	return needs.Network{}, nil
}
