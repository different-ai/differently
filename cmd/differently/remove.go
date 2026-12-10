package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/platform/containerapps"
)

// differently remove STACK undoes what differently apply made for one
// stack, in one reviewed step, as cloud dns apply writes only what a
// printed review covers. Without --review it prints what it would delete,
// what data is lost and what it leaves, with a review value, and changes
// nothing. With the value it plans again, and runs only a plan whose
// review is the same:
//
//  1. a snapshot of each managed database whose cloud keeps one past
//     the database, and the changes that make it keep it (Cloud SQL's
//     backups kept once the instance is deleted, its final backup off);
//  2. the updater in the cluster, so it cannot deploy the stack again;
//  3. the deployment, by the platform's own Remove (stack_platform.go),
//     which keeps the volumes and logs;
//  4. the needs run as containers beside the stack;
//  5. the managed needs and the stack identity, by an OpenTofu plan that
//     destroys their state, shown resource by resource;
//  6. the stack's Secrets where the platform keeps them, once nothing
//     that their keys open is left;
//  7. the updater's identity.
//
// It never deletes a need the stack names with existing:, a volume, a
// log or a DNS record, and refuses while the cloud protects a need
// against deletion. The stack stays in the setup file: taking it out is
// the person's edit.

// removePlan is what remove deletes, keeps and refuses for one stack.
type removePlan struct {
	Stack    string `json:"stack"`
	Target   string `json:"target,omitempty"`
	Platform string `json:"platform"`
	Where    string `json:"where"`
	// Installed is the chart version running, "" when nothing of the
	// stack is deployed.
	Installed string `json:"installed,omitempty"`
	// Read is what was read to find what is left, before any chart: the
	// deployment, the namespace on a cluster, and the stack's needs and
	// updater identity states with how many resources each holds.
	Read []string `json:"read,omitempty"`
	// Snapshots are taken before anything is deleted, and kept.
	Snapshots []string `json:"snapshots,omitempty"`
	// Changes are made before anything is deleted, so that what is kept
	// outlives what is deleted: a cloud set to keep a database's backups.
	Changes []removeStep `json:"changes,omitempty"`
	// Deletes are the steps, in the order they run.
	Deletes []removeStep `json:"deletes"`
	// DataLost is what no snapshot keeps.
	DataLost []string `json:"dataLost,omitempty"`
	// Kept is what remove leaves, and how to delete it.
	Kept []string `json:"kept,omitempty"`
	// DNS says which records still point at the stack once it is gone.
	DNS []string `json:"dns,omitempty"`
	// Refused is why the stack cannot be removed now. Review is empty
	// then, and nothing runs.
	Refused []string `json:"refused,omitempty"`
	// Review approves exactly this plan: give it to --review.
	Review string `json:"review,omitempty"`
	// SetupFile is what to change in the setup file once the stack is removed.
	SetupFile string `json:"setupFile,omitempty"`

	w         *stackWork
	snapshots []string // the needs' roles to snapshot
	updater   bool     // the updater CronJob is in the cluster
	installed bool
	secrets   [][]string
	// containers delete the needs run as containers beside the stack.
	containers [][]string
	// changes are the commands of Changes. noFinalBackup turns off Cloud
	// SQL's final backup among them.
	changes       [][]string
	noFinalBackup bool
	needsPlan     needs.Plan
	identity      *updaterIdentity
}

// removeStep is one thing remove deletes: what it is, and the commands or
// the resources of the plan that delete it.
type removeStep struct {
	What      string     `json:"what"`
	Commands  [][]string `json:"commands,omitempty"`
	Resources []string   `json:"resources,omitempty"`
}

func removeCmd() *cobra.Command {
	var file, review string
	var noFinalBackup bool
	cmd := &cobra.Command{Use: "remove STACK", Short: "Delete a stack, its Secrets and the managed needs Differently created, after a snapshot, in one reviewed step",
		Long: `Undoes what differently apply made for one stack in the setup file.

Without --review it reads the stack where it runs and prints what would be
deleted, what data is lost, what is kept and which DNS records still point
at the stack, with a review value. It changes nothing.

With --review VALUE it reads everything again, and runs only a plan whose
review value is the same: it takes a snapshot of each managed database
whose cloud keeps one once the database is deleted (on Cloud SQL, after
setting the instance to keep its backups), removes the updater in the
cluster, takes the deployment away (helm uninstall on a cluster; the
services and jobs on a container service), deletes the needs it runs as
containers with their disks, destroys the managed needs and the stack
identity with OpenTofu or Terraform, exactly as shown, and then deletes
the stack's Secrets. Azure deletes a server's backups with the server, so
there the plan says that the data is lost and takes no snapshot.

Cloud SQL keeps the final backup it takes of an instance it deletes for as
long as the profile says (30 days for small and production), billed until
it expires; --no-final-backup turns it off first. RDS keeps the final
snapshot it takes until you delete it; the plan names it.

On a target's cluster, the kubectl context must point at the cluster the
cloud describes for that target: otherwise remove refuses, and
differently cloud connect connects it.

It never deletes a need the stack names with existing:, the volumes of the
release (set to Retain), a log or a DNS record. While the cloud protects a
need against deletion, it refuses and says how to lift the protection. The
stack stays in the setup file: take it out, or the next apply deploys it
again.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			file, err := setupFilePath(cmd, "file")
			if err != nil {
				return err
			}
			d, err := readApplyFile(file)
			if err != nil {
				return err
			}
			if d.manifest == nil {
				return fmt.Errorf("%s is not differently.yaml version %d, which holds stacks", file, manifest.Version)
			}
			name := args[0]
			if _, ok := d.manifest.Stacks[name]; !ok {
				return fmt.Errorf("%s has no stack %s (it has %s)", file, name, strings.Join(manifest.Names(d.manifest.Stacks), ", "))
			}
			ctx := cmd.Context()
			// A Kubernetes refusal is said with what lifts it, as diff and
			// apply say it: remove writes, so in the stack's namespace that
			// is the built-in edit role.
			use := kubeUse{Namespace: stackNamespace(name, d.manifest.Stacks[name]), Writes: true}
			p, err := planRemoval(ctx, d.manifest, file, name, noFinalBackup)
			if err != nil {
				return stepAccess(ctx, err, use)
			}
			out := cmd.OutOrStdout()
			if review == "" || len(p.Refused) > 0 || len(p.Deletes) == 0 {
				if flagOutput == "json" {
					if err := cloudJSON(out, p); err != nil {
						return err
					}
				} else {
					printRemovePlan(out, p)
				}
				switch {
				case len(p.Refused) > 0:
					return fmt.Errorf("stack %s cannot be removed yet, for the reasons above; nothing was changed", name)
				case flagOutput == "json":
				case len(p.Deletes) == 0:
					fmt.Fprintln(out, p.SetupFile)
				default:
					fmt.Fprintf(out, "Review what is deleted and lost above, then run differently remove %s --review %s with the same setup file.\n", name, p.Review)
				}
				return nil
			}
			if p.Review != review {
				return fmt.Errorf("the review of stack %s's removal differs or is out of date: what is there changed since it was printed. Run differently remove %s, review it again and use its value; nothing was changed", name, name)
			}
			taken, err := runRemoval(ctx, p, func(format string, a ...any) { fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", a...) })
			err = stepAccess(ctx, err, use)
			if flagOutput == "json" {
				done := struct {
					*removePlan
					Taken   []string `json:"taken,omitempty"`
					Removed bool     `json:"removed"`
					Error   string   `json:"error,omitempty"`
				}{removePlan: p, Taken: taken, Removed: err == nil}
				if err != nil {
					done.Error = err.Error()
				}
				if jsonErr := cloudJSON(out, done); jsonErr != nil {
					return jsonErr
				}
				return err
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Stack %s is removed.\n", name)
			for _, s := range taken {
				fmt.Fprintf(out, "  snapshot kept: %s\n", s)
			}
			for _, k := range p.Kept {
				fmt.Fprintf(out, "  kept: %s\n", k)
			}
			for _, line := range p.DNS {
				fmt.Fprintf(out, "  dns: %s\n", line)
			}
			fmt.Fprintln(out, p.SetupFile)
			return nil
		}}
	cmd.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file (default: the installation's differently.yaml)")
	cmd.Flags().StringVar(&review, "review", "", "review value printed by differently remove STACK")
	cmd.Flags().BoolVar(&noFinalBackup, "no-final-backup", false, "turn off the final backup Cloud SQL keeps of an instance it deletes, so none outlives the stack")
	return cmd
}

// planRemoval reads the stack where it runs and works out what removing
// it deletes. It changes nothing: every plan it makes is a preview, and
// it creates no state bucket.
func planRemoval(ctx context.Context, m *manifest.Manifest, file, name string, noFinalBackup bool) (*removePlan, error) {
	if _, err := toolLook("helm"); err != nil {
		return nil, errors.New("helm is not installed, and reading a stack's chart needs it")
	}
	choice := chooseStackPlatform(ctx, m, name, func(stack string) (*stackWork, error) {
		return readStackChart(ctx, m, file, stack, nil, nil, nil)
	})
	pl, err := stackPlatformFor(choice)
	if err != nil {
		return nil, err
	}
	for _, tool := range pl.Tools() {
		if _, err := toolLook(tool); err != nil {
			return nil, fmt.Errorf("%s is not installed, and removing a stack on %s needs it", tool, pl.Name().Title())
		}
	}
	var at *stackPlace
	locate := func() (stackPlace, error) {
		if at == nil {
			a, err := pl.Locate(ctx, m, name, m.Stacks[name])
			if err != nil {
				return stackPlace{}, err
			}
			at = &a
		}
		return *at, nil
	}
	place, err := locate()
	if err != nil {
		return nil, err
	}
	s := m.Stacks[name]
	onCluster := pl.Name() == platform.Cluster
	if onCluster && s.Context == "" {
		// The context's name says only the cluster and the target, which
		// another setup in another account can share.
		if err := checkTargetContext(ctx, m, s.Target, place.Kube); err != nil {
			return nil, err
		}
	}
	p := &removePlan{Stack: name, Target: s.Target, Platform: string(pl.Name()), Where: place.Where, Deletes: []removeStep{}, noFinalBackup: noFinalBackup}

	// What is left is read before the chart, which can need a registry's
	// sign-in: a stack with nothing left is not pulled at all.
	release, err := pl.Installed(ctx, place, "")
	if err != nil {
		return nil, err
	}
	if release != nil {
		p.installed, p.Installed = true, cmp.Or(release.version, release.attempt)
	}
	left, err := readWhatIsLeft(ctx, m, file, name, s, pl, place, p.Installed)
	if err != nil {
		return nil, err
	}
	p.Read = left.lines
	// On a cluster everything of the stack is in its namespace or in its
	// states. Off a cluster the platform keeps Secrets that only the chart
	// names, so the chart is read there, as it was to choose the platform.
	if onCluster && release == nil && !left.namespace && !left.held {
		finishRemovePlan(p, m, file, name)
		return p, nil
	}
	// The chart that is installed says what the stack made, whatever
	// version the file asks for now; the file's version, or the newest its
	// range allows, only when nothing is installed.
	var pin *stackPin
	if release != nil {
		pin = &stackPin{version: p.Installed}
	}
	w, err := readStackChart(ctx, m, file, name, pin, pl, locate)
	if err != nil {
		return nil, err
	}
	w.platform, w.choice, w.at, w.kube = pl, choice, place, place.Kube
	p.w = w
	if w.needs, err = readNeeds(ctx, m, file, name, w.chartVersion, w.dep, w.stack, w.at.Platform, nil); err != nil {
		return nil, fmt.Errorf("needs: %w", err)
	}

	// The updater in the cluster goes first: left behind, it would deploy
	// the stack again in its next window.
	if w.onCluster() {
		spec, _, err := readUpdaterSpec(ctx, w.kube, w.dep.Namespace, name)
		if err != nil {
			return nil, err
		}
		if spec != "" {
			p.updater = true
			p.Deletes = append(p.Deletes, removeStep{What: fmt.Sprintf("the updater: CronJob %s with its Role, RoleBinding and service account in namespace %s, and its ClusterRole and ClusterRoleBinding %s", updaterName(name), w.dep.Namespace, updaterClusterName(w.dep.Namespace, name))})
		}
	}

	if p.installed {
		p.Deletes = append(p.Deletes, removeStep{What: removeDeploymentWords(w, p.Installed)})
	}

	secrets, what, lost, kept, err := removeSecrets(ctx, w)
	if err != nil {
		return nil, err
	}
	p.secrets = secrets
	p.DataLost = append(p.DataLost, lost...)
	p.Kept = append(p.Kept, kept...)
	containers, lost, err := removeContainerNeeds(ctx, w)
	if err != nil {
		return nil, err
	}
	for _, step := range containers {
		p.containers = append(p.containers, step.Commands...)
	}
	p.Deletes = append(p.Deletes, containers...)
	p.DataLost = append(p.DataLost, lost...)
	if w.onCluster() {
		volumes, err := removeKeptVolumes(ctx, w, p.installed)
		if err != nil {
			return nil, err
		}
		p.Kept = append(p.Kept, volumes...)
		if left.namespace {
			p.Kept = append(p.Kept, fmt.Sprintf("namespace %s on %s, with anything else in it: kubectl --context %s delete namespace %s deletes it and everything it holds", w.dep.Namespace, w.at.Where, w.kube, w.dep.Namespace))
		}
	} else {
		p.Kept = append(p.Kept, fmt.Sprintf("what %s keeps of the stack's data: its volume and the volume's backups, and its logs. The next apply of the stack uses them again; delete them in the cloud's own console when they are no longer wanted", pl.Name().Title()))
	}

	if err := planRemovalNeeds(ctx, p); err != nil {
		return nil, err
	}
	// The Secrets go once the needs are destroyed: a database left by a
	// destroy that failed still has the keys it was written with.
	if len(secrets) > 0 {
		at := len(p.Deletes)
		if p.identity != nil {
			at-- // the updater's identity, last
		}
		p.Deletes = slices.Insert(p.Deletes, at, removeStep{What: what, Commands: secrets})
	}
	for _, n := range w.dep.Needs {
		if n.How == chart.Existing {
			p.Kept = append(p.Kept, fmt.Sprintf("needs.%s: the %s you run (existing:), which Differently did not create and never deletes", n.Name, n.Type))
		}
	}

	finishRemovePlan(p, m, file, name)
	if len(p.Refused) == 0 && len(p.Deletes) > 0 {
		p.Review = removeReview(p)
	}
	return p, nil
}

// finishRemovePlan adds what every plan says, whatever is left: the DNS
// entries that still point at the stack, and the setup file's edit.
func finishRemovePlan(p *removePlan, m *manifest.Manifest, file, name string) {
	// A DNS entry naming the stack keeps pointing at the address it had.
	for _, entry := range manifest.Names(m.DNS) {
		if s := m.DNS[entry]; s.Stack == name {
			p.DNS = append(p.DNS, danglingWords(entry, s)+" Then take the dns entry "+entry+" out of the setup file.")
		}
	}
	p.SetupFile = fmt.Sprintf("The stack is still in %s: take stacks.%s out, or the next differently apply deploys it again.", file, name)
}

// leftOfStack is what remove reads of a stack before its chart.
type leftOfStack struct {
	lines []string
	// namespace is whether the stack's namespace is on the cluster.
	namespace bool
	// held is whether one of the stack's states holds a resource.
	held bool
}

// readWhatIsLeft reads, without the chart, what is left of a stack: its
// deployment, on a cluster its namespace, and its needs and updater
// identity states in the target's bucket, by how many resources each
// holds. Each read is a line of the plan, so a person sees that the
// managed needs were checked as well as the cluster.
func readWhatIsLeft(ctx context.Context, m *manifest.Manifest, file, name string, s chart.Stack, pl stackPlatform, at stackPlace, installed string) (leftOfStack, error) {
	var left leftOfStack
	deployed := "none"
	if installed != "" {
		deployed = "version " + installed
	}
	if pl.Name() == platform.Cluster {
		left.lines = append(left.lines, fmt.Sprintf("Helm release %s in namespace %s on %s: %s", name, at.Namespace, at.Where, deployed))
		out, err := toolRun(ctx, "kubectl", "--context", at.Kube, "get", "namespace", at.Namespace, "--ignore-not-found", "-o", "name")
		if err != nil {
			return left, fmt.Errorf("kubectl could not read namespace %s: %w", at.Namespace, err)
		}
		left.namespace = strings.TrimSpace(out) != ""
		left.lines = append(left.lines, fmt.Sprintf("namespace %s: %s", at.Namespace, map[bool]string{true: "there", false: "not there"}[left.namespace]))
	} else {
		left.lines = append(left.lines, fmt.Sprintf("the deployment on %s (%s): %s", pl.Name().Title(), at.Where, deployed))
	}
	if s.Target == "" {
		// A stack on a kubectl context alone has no state in a bucket.
		return left, nil
	}
	f, err := infraFromManifest(m)
	if err != nil {
		return left, err
	}
	i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == s.Target })
	if i < 0 {
		return left, fmt.Errorf("target %s is not one of the file's targets", s.Target)
	}
	cache, err := manifest.CacheDir(file)
	if err != nil {
		return left, err
	}
	engine := &needs.Engine{CacheDir: cache, Run: toolRunner, Tool: cliTerraformTool(), Progress: stackProgress}
	req := needs.Request{Installation: m.Installation, Stack: name, Target: needsTarget(f.Targets[i])}
	for _, state := range []struct{ part, what string }{{"needs", "needs state"}, {"updater", "updater identity state"}} {
		exists, addresses, err := engine.StateResources(ctx, req, state.part)
		if err != nil {
			return left, fmt.Errorf("could not read the %s of stack %s: %w", state.what, name, err)
		}
		held := "not there"
		if exists {
			held = plural(len(addresses), "resource", "resources")
		}
		left.held = left.held || len(addresses) > 0
		left.lines = append(left.lines, fmt.Sprintf("%s %s: %s", state.what, needs.StateAddress(req, state.part), held))
	}
	return left, nil
}

// planRemovalNeeds plans destroying the stack's needs and the updater's
// identity, and decides what is snapshotted and what is lost.
func planRemovalNeeds(ctx context.Context, p *removePlan) error {
	n := p.w.needs
	if n == nil {
		return nil
	}
	plan, err := n.engine.Plan(ctx, n.req, needs.PlanOptions{Destroy: true})
	if err != nil {
		return fmt.Errorf("needs: %w", err)
	}
	if plan.Unchecked != "" {
		p.Refused = append(p.Refused, "needs: could not look for what an earlier apply made, so nothing can be said to be deleted: "+plan.Unchecked)
		return nil
	}
	p.needsPlan = plan
	for _, why := range plan.Protected {
		role := ""
		if rest, ok := strings.CutPrefix(why, "needs."); ok {
			role, _, _ = strings.Cut(rest, " ")
		}
		lift := "Lift it in the cloud's own console"
		if role != "" {
			lift = fmt.Sprintf("Set deletionProtection: false under stacks.%s.needs.%s, run differently apply, then differently remove %s again", p.Stack, role, p.Stack)
		}
		p.Refused = append(p.Refused, why+". "+lift+".")
	}
	// The cloud's own copy of what it deletes: RDS keeps the final
	// snapshot it takes until someone deletes it, and Cloud SQL the final
	// backup it takes for its days, unless the person says otherwise. Both
	// are billed, and said.
	for _, c := range plan.Changes {
		if c.FinalSnapshot != "" {
			p.Kept = append(p.Kept, fmt.Sprintf("needs.%s: the final snapshot %s RDS takes of database %s as it is deleted, kept and billed until you delete it: aws rds delete-db-snapshot --db-snapshot-identifier %s --region %s", c.Role, c.FinalSnapshot, c.Name, c.FinalSnapshot, n.req.Target.Location))
		}
		if c.FinalBackupDays == 0 {
			continue
		}
		if !p.noFinalBackup {
			p.Kept = append(p.Kept, fmt.Sprintf("needs.%s: the final backup Cloud SQL takes of instance %s as it is deleted, kept %d days and billed until it expires. differently remove %s --no-final-backup turns it off first", c.Role, c.Name, c.FinalBackupDays, p.Stack))
			continue
		}
		command := []string{"gcloud", "sql", "instances", "patch", c.Name, "--no-final-backup", "--project=" + n.req.Target.Account, "--quiet"}
		p.changes = append(p.changes, command)
		p.Changes = append(p.Changes, removeStep{What: fmt.Sprintf("needs.%s: the final backup Cloud SQL would keep %d days of instance %s, turned off", c.Role, c.FinalBackupDays, c.Name), Commands: [][]string{command}})
		p.DataLost = append(p.DataLost, fmt.Sprintf("needs.%s: no final backup of instance %s is kept (--no-final-backup)", c.Role, c.Name))
	}
	if len(plan.Changes) > 0 {
		step := removeStep{What: fmt.Sprintf("the managed needs and the stack identity: %d resources in the needs' state, destroyed with %s", len(plan.Changes), plan.Tool)}
		for _, c := range plan.Changes {
			step.Resources = append(step.Resources, c.Text())
		}
		p.Deletes = append(p.Deletes, step)
	}
	deleted := map[string]bool{}
	for _, c := range plan.Changes {
		if c.Primary && c.Role != "" {
			deleted[c.Role] = true
		}
	}
	for _, r := range n.res.Needs {
		if r.Provider != needs.ProviderManaged || !deleted[r.Role] {
			continue
		}
		if err := n.engine.CanSnapshot(n.req, r.Role); err != nil {
			p.DataLost = append(p.DataLost, fmt.Sprintf("needs.%s: everything in the %s (%s): no snapshot is taken of it", r.Role, r.Type, r.Product))
			continue
		}
		// A snapshot is taken only where it outlives the database: one the
		// cloud deletes with it would keep nothing.
		keep, restore, err := n.engine.KeepSnapshot(n.req, r.Role)
		if err != nil {
			p.DataLost = append(p.DataLost, fmt.Sprintf("needs.%s: everything in the %s (%s), which deletes a server's backups with it, so no snapshot would outlive it and none is taken: dump the data first if it is wanted", r.Role, r.Type, r.Product))
			continue
		}
		p.snapshots = append(p.snapshots, r.Role)
		p.Snapshots = append(p.Snapshots, fmt.Sprintf("needs.%s: %s, taken before anything is deleted, kept until you delete it and billed while kept. %s", r.Role, r.Product, restore))
		if len(keep) > 0 {
			p.changes = append(p.changes, keep...)
			p.Changes = append(p.Changes, removeStep{What: fmt.Sprintf("needs.%s: the %s set to keep its backups once it is deleted, so the snapshot outlives it; its automated backups are kept too, each until its own days end, billed while kept", r.Role, r.Product), Commands: keep})
		}
		p.DataLost = append(p.DataLost, fmt.Sprintf("needs.%s: what is written to it after the snapshot", r.Role))
	}
	for _, line := range plan.Irreversible {
		if !slices.Contains(p.DataLost, line) {
			p.DataLost = append(p.DataLost, line)
		}
	}
	if p.w.onCluster() {
		ident, err := readUpdaterIdentity(ctx, p.w, false)
		if err != nil {
			return err
		}
		if ident.plan.Unchecked != "" {
			p.Refused = append(p.Refused, "the updater's identity: could not look for one an earlier apply made: "+ident.plan.Unchecked)
		} else if len(ident.plan.Changes) > 0 {
			p.identity = ident
			step := removeStep{What: "the updater's " + ident.product() + " identity"}
			for _, c := range ident.plan.Changes {
				step.Resources = append(step.Resources, c.Text())
			}
			p.Deletes = append(p.Deletes, step)
		}
	}
	return nil
}

// checkTargetContext makes sure a kubectl context points at the cluster
// the cloud describes for the target, as cloud connect and the wizard
// check before they trust one. EKS and AKS contexts are named after the
// cluster and the target alone, so two setups in two accounts can share
// one: without the check, a removal planned for one would delete on the
// other.
func checkTargetContext(ctx context.Context, m *manifest.Manifest, target, kube string) error {
	f, err := infraFromManifest(m)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == target })
	if i < 0 {
		return fmt.Errorf("the setup file has no target %s to check kubectl context %s against", target, kube)
	}
	t := f.Targets[i]
	host, problem := infraTargetHost(ctx, t)
	if problem == "" {
		var observed infraObserved
		var missing bool
		observed, missing, problem = readInfraCluster(ctx, host, f.Cluster.Name, t)
		switch {
		case problem != "":
		case missing:
			return fmt.Errorf("target %s has no cluster %s in %s, so kubectl context %s points at another cluster: nothing on it is removed", target, f.Cluster.Name, t.Account, kube)
		case !infraContextMatches(ctx, kube, observed.Endpoints):
			return fmt.Errorf("kubectl context %s does not point at cluster %s of target %s in %s, as the cloud describes it: nothing on it is removed. differently cloud connect --target %s connects it; then run this again", kube, f.Cluster.Name, target, t.Account, target)
		default:
			return nil
		}
	}
	return fmt.Errorf("could not check that kubectl context %s points at cluster %s of target %s: %s", kube, f.Cluster.Name, target, problem)
}

// removeDeploymentWords say what the platform's Remove takes away.
func removeDeploymentWords(w *stackWork, version string) string {
	switch w.at.Platform {
	case platform.ECS:
		return fmt.Sprintf("the deployment of %s %s on ECS (%s): its services, schedules, load balancer and roles", w.chartName, version, w.at.Where)
	case platform.CloudRun:
		return fmt.Sprintf("the deployment of %s %s on Cloud Run (%s): its services, jobs and what gave them access", w.chartName, version, w.at.Where)
	case platform.ContainerApps:
		return fmt.Sprintf("the deployment of %s %s on Container Apps (%s): its apps, jobs, what gave them access and the share's mount", w.chartName, version, w.at.Where)
	}
	return fmt.Sprintf("Helm release %s (%s %s) in namespace %s on %s: helm uninstall, with each volume of its claims set to Retain first", w.name, w.chartName, version, w.dep.Namespace, w.at.Where)
}

// removeSecrets are the commands that delete the stack's Secrets where its
// platform keeps them, what they are, what their loss means and what is
// left. The values were never printed and are not now.
func removeSecrets(ctx context.Context, w *stackWork) (commands [][]string, what string, lost, kept []string, err error) {
	var names []string
	var generated []string
	for _, s := range w.dep.AllSecrets() {
		names = append(names, s.Name)
		for _, k := range s.Keys {
			if k.From == chart.Generated {
				generated = append(generated, s.Name+"/"+k.Key)
			}
		}
	}
	lose := func() {
		if len(generated) > 0 {
			lost = append(lost, fmt.Sprintf("the keys Differently generated for the stack (%s): data the application sealed with them cannot be read without them, even from a snapshot", strings.Join(generated, ", ")))
		}
	}
	switch w.at.Platform {
	case platform.ECS:
		pl := w.at.ECS
		secret := pl.secretName(w.name)
		commands = [][]string{append([]string{"aws"}, awsArgs(pl.target, "secretsmanager", "delete-secret", "--secret-id", secret, "--force-delete-without-recovery")...)}
		what = "the stack's Secrets: the Secrets Manager secret " + secret + ", with no recovery window, so the next apply can make it again"
		lose()
	case platform.CloudRun:
		c := w.at.Cloud
		var ids []string
		for _, s := range w.dep.AllSecrets() {
			for _, k := range s.Keys {
				ids = append(ids, cloudrun.SecretID(w.name, s.Name, k.Key))
			}
		}
		if w.stack.RegistryHost() != "" {
			ids = append(ids, cloudrun.RegistrySecret(w.name))
		}
		// Each key is its own secret, so a key an older chart had and the
		// current one does not is still there: the labels every secret of
		// the stack carries find it.
		out, err := toolRun(ctx, "gcloud", c.gcloud("secrets", "list",
			"--filter=labels."+cloudrun.InstallationLabel+"="+c.Installation+" AND labels."+cloudrun.StackLabel+"="+w.name, "--format=value(name)")...)
		if err != nil {
			return nil, "", nil, nil, fmt.Errorf("gcloud could not list the Secret Manager secrets of stack %s in project %s: %w", w.name, c.Target.Account, err)
		}
		for _, line := range strings.Fields(out) {
			// gcloud prints the full name, projects/P/secrets/ID.
			id := line[strings.LastIndex(line, "/")+1:]
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			commands = append(commands, append([]string{"gcloud"}, c.gcloud("secrets", "delete", id)...))
		}
		what = fmt.Sprintf("the stack's Secrets: %d Secret Manager secrets in project %s, with every version", len(ids), c.Target.Account)
		lose()
	case platform.ContainerApps:
		f := w.at.ContainerApps
		t := f.target
		vault := containerapps.VaultName(f.req.Installation, t.Name, t.Account, w.name)
		commands = [][]string{
			{"az", "keyvault", "delete", "--name", vault, "--resource-group", t.ResourceGroup, "--subscription", t.Account, "--only-show-errors"},
			{"az", "keyvault", "purge", "--name", vault, "--location", t.Location, "--subscription", t.Account, "--only-show-errors"},
		}
		what = "the stack's Secrets: the key vault " + vault + ", deleted and purged, so the next apply can make it again"
		lose()
	default:
		// Only what is there: a remove that runs again after a step failed
		// lists what is left.
		ns := w.dep.Namespace
		if w.dep.PullSecret != "" {
			names = append(names, w.dep.PullSecret)
		}
		var objects, found []string
		for _, n := range names {
			data, err := readSecret(ctx, w.kube, ns, n)
			if err != nil {
				return nil, "", nil, nil, err
			}
			if data != nil {
				objects, found = append(objects, "secret/"+n), append(found, n)
			}
		}
		what = fmt.Sprintf("the stack's Secrets in namespace %s (%s)", ns, strings.Join(found, ", "))
		if len(found) > 0 {
			lose()
		}
		record, err := readUpdateStore(ctx, w.kube, ns, w.name)
		if err != nil {
			return nil, "", nil, nil, err
		}
		if record != nil {
			objects = append(objects, "configmap/"+updateStoreName(w.name))
			what += ", and its update record " + updateStoreName(w.name)
			if len(found) == 0 {
				what = fmt.Sprintf("the stack's update record %s in namespace %s", updateStoreName(w.name), ns)
			}
		}
		if len(objects) > 0 {
			commands = [][]string{append([]string{"kubectl", "--context", w.kube, "--namespace", ns, "delete", "--ignore-not-found"}, objects...)}
		}
	}
	if !w.onCluster() {
		kept = append(kept, "the stack's update record beside its state in the target's state bucket, which differently cloud destroy deletes with the bucket")
	}
	return commands, what, lost, kept, nil
}

// removeContainerNeeds are the needs a cluster runs as containers beside
// the stack (MySQL, Redis or object storage for trying it out): each one's
// workload, Service, NetworkPolicy, password Secret and disk, those of them
// that exist. The disk goes with the Secret: a new password over the old
// data would lock the next apply out of its own database.
func removeContainerNeeds(ctx context.Context, w *stackWork) (steps []removeStep, lost []string, err error) {
	if !w.onCluster() {
		return nil, nil, nil
	}
	for _, n := range w.dep.Needs {
		if n.How != chart.Container {
			continue
		}
		// The password only fills the Secret, which is never applied here.
		c, err := chart.RunInCluster(w.name, n.Name, n.Type, w.dep.Namespace, "unused")
		if err != nil {
			return nil, nil, fmt.Errorf("needs.%s: %w", n.Name, err)
		}
		var names []string
		for _, o := range append(c.Objects, c.Secret) {
			meta, _ := o["metadata"].(map[string]any)
			names = append(names, strings.ToLower(fmt.Sprint(o["kind"]))+"/"+fmt.Sprint(meta["name"]))
		}
		if chart.ContainerHoldsData(n.Type) {
			// The claim its StatefulSet made for its one pod.
			names = append(names, "persistentvolumeclaim/data-"+c.Name+"-0")
		}
		out, err := toolRun(ctx, "kubectl", append(append([]string{"--context", w.kube, "--namespace", w.dep.Namespace, "get"}, names...), "--ignore-not-found", "-o", "name")...)
		if err != nil {
			return nil, nil, fmt.Errorf("needs.%s: kubectl could not read the container's objects: %w", n.Name, err)
		}
		found := strings.Fields(out)
		if len(found) == 0 {
			continue
		}
		what := fmt.Sprintf("needs.%s: the %s container Differently runs beside the stack (%s), with its password", n.Name, n.Type, c.Workload)
		if chart.ContainerHoldsData(n.Type) {
			what += " and its disk"
			lost = append(lost, fmt.Sprintf("needs.%s: everything in the %s container's disk: no snapshot is taken of it", n.Name, n.Type))
		}
		steps = append(steps, removeStep{What: what,
			Commands: [][]string{append([]string{"kubectl", "--context", w.kube, "--namespace", w.dep.Namespace, "delete", "--ignore-not-found"}, found...)}})
	}
	return steps, lost, nil
}

// removeKeptVolumes are the volumes the release's claims are bound to,
// which helm uninstall leaves (Retain): each is a disk billed until it is
// deleted.
func removeKeptVolumes(ctx context.Context, w *stackWork, installed bool) ([]string, error) {
	if !installed {
		return nil, nil
	}
	claims, err := releaseObjects(ctx, w.kube, w.dep.Namespace, w.name, "PersistentVolumeClaim")
	if err != nil {
		return nil, err
	}
	var kept []string
	for _, claim := range claims {
		kept = append(kept, fmt.Sprintf("the volume of %s, set to Retain: its disk is billed until you delete it (kubectl --context %s get persistentvolume names it)", claim, w.kube))
	}
	return kept, nil
}

// removeReview is the value that approves a plan: a hash of everything it
// says it does, so a review of another plan, or of this stack before
// something changed, approves nothing.
func removeReview(p *removePlan) string {
	shown := *p
	shown.Review, shown.SetupFile = "", ""
	// The resources the tool deletes, by address: the lines shown name
	// a resource by its type and name, which two can share.
	var identity string
	if p.identity != nil {
		identity = needsChangeList(p.identity.plan.Changes)
	}
	b, _ := json.Marshal(struct {
		Plan            removePlan
		Needs, Identity string
	}{shown, needsChangeList(p.needsPlan.Changes), identity})
	return fmt.Sprintf("%x", sha256.Sum256(b))[:16]
}

// runRemoval runs a reviewed plan in order and stops at the first step that
// fails, saying what was done. It returns the snapshots it took.
func runRemoval(ctx context.Context, p *removePlan, say func(string, ...any)) ([]string, error) {
	w := p.w
	var taken []string
	var done []string
	stop := func(err error) ([]string, error) {
		if len(done) == 0 {
			return taken, fmt.Errorf("%w; nothing was deleted", err)
		}
		return taken, fmt.Errorf("%w. Done before it: %s. Run differently remove %s again for what is left", err, strings.Join(done, "; "), p.Stack)
	}
	stamp := time.Now().UTC().Format("2006-01-02T15:04Z")
	for _, role := range p.snapshots {
		say("Taking a snapshot of needs.%s before anything is deleted", role)
		name, err := w.needs.engine.Snapshot(ctx, w.needs.req, role, "removed-"+stamp)
		if err != nil {
			return stop(fmt.Errorf("needs.%s: the snapshot failed, so nothing was removed: %w", role, err))
		}
		say("Snapshot %s is complete", name)
		taken = append(taken, fmt.Sprintf("needs.%s: %s", role, name))
	}
	if len(p.changes) > 0 {
		say("Setting what the cloud keeps of the databases before they are deleted")
		for _, command := range p.changes {
			if err := runRemoveCommand(ctx, command); err != nil {
				return stop(err)
			}
		}
	}
	if p.updater {
		say("Removing the updater of %s", p.Stack)
		if err := removeUpdater(ctx, w.kube, w.dep.Namespace, p.Stack); err != nil {
			// No role in a namespace lifts it: granting or taking away
			// rights takes holding them, as installing the updater did.
			if m := kubeForbidden.FindStringSubmatch(err.Error()); m != nil && m[4] == "rbac.authorization.k8s.io" {
				err = fmt.Errorf("%w. The updater's Role, RoleBinding, ClusterRole and ClusterRoleBinding give it rights, so only someone who holds those rights may delete them: a cluster admin runs differently remove %s once", err, p.Stack)
			}
			return stop(err)
		}
		done = append(done, "the updater")
	}
	if p.installed {
		say("Taking the deployment of %s away", p.Stack)
		if err := w.platform.Remove(ctx, w.at); err != nil {
			return stop(err)
		}
		done = append(done, "the deployment")
	}
	if len(p.containers) > 0 {
		say("Deleting the needs that run as containers beside %s", p.Stack)
		for _, command := range p.containers {
			if err := runRemoveCommand(ctx, command); err != nil {
				return stop(err)
			}
		}
		done = append(done, "the containers of its needs")
	}
	if len(p.needsPlan.Changes) > 0 {
		plan := p.needsPlan
		if len(p.changes) > 0 {
			// The state reads the instances again as the changes left
			// them, so the tool deletes them as they now are; what is
			// deleted must be what was reviewed.
			again, err := w.needs.engine.Plan(ctx, w.needs.req, needs.PlanOptions{Destroy: true})
			if err != nil {
				return stop(fmt.Errorf("needs: %w", err))
			}
			if needsChangeList(again.Changes) != needsChangeList(plan.Changes) {
				return stop(fmt.Errorf("needs: the destroy planned once the databases were set to keep their backups is not the one reviewed (%s, not %s)", needsChangeList(again.Changes), needsChangeList(plan.Changes)))
			}
			plan = again
		}
		say("Destroying the managed needs of %s", p.Stack)
		if err := w.needs.engine.Apply(ctx, w.needs.req, plan); err != nil {
			return stop(fmt.Errorf("needs: %w%s", err, alreadyGoneHint(err, plan)))
		}
		done = append(done, "the managed needs")
		if w.needs.applied != "" {
			if err := os.Remove(w.needs.applied); err != nil && !errors.Is(err, os.ErrNotExist) {
				return stop(err)
			}
		}
	}
	if len(p.secrets) > 0 {
		say("Deleting the stack's Secrets")
		for _, command := range p.secrets {
			if err := runRemoveCommand(ctx, command); err != nil {
				return stop(err)
			}
		}
		done = append(done, "the Secrets")
	}
	if p.identity != nil {
		say("Removing the updater's identity")
		if err := p.identity.apply(ctx); err != nil {
			return stop(err)
		}
	}
	return taken, nil
}

// needsChangeList is a needs plan's changes as one line, to compare two.
func needsChangeList(changes []needs.Change) string {
	var out []string
	for _, c := range changes {
		out = append(out, c.Action+" "+c.Address)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// tofuWithRE finds the resource one of a tool's errors is about, as it
// names it ("with google_sql_user.database,").
var tofuWithRE = regexp.MustCompile(`with ([A-Za-z0-9_.\[\]"-]+),`)

// goneRE is what a cloud says of a thing that is not there: an HTTP 404,
// or its own not-found code.
var goneRE = regexp.MustCompile(`\b404\b|\bnotFound\b|\bNOT_FOUND\b|\bResourceNotFound\b|\bDBInstanceNotFound(Fault)?\b|(?i:\bnot found\b)|does not exist`)

// alreadyGoneHint is how to go on when the cloud says something the state
// holds is gone, as a user and a database are once their instance was
// deleted by a run that stopped half way: forget them in the state. Each
// of the tool's errors is read on its own, so a resource that failed for
// another reason (a 403, a quota) is never one to forget: forgetting it
// would leave it running, and billed, with nothing that knows of it.
func alreadyGoneHint(err error, plan needs.Plan) string {
	var addresses []string
	for _, block := range strings.Split(err.Error(), "Error: ")[1:] {
		m := tofuWithRE.FindStringSubmatch(block)
		if m == nil || !goneRE.MatchString(block) {
			continue
		}
		if a := "'" + m[1] + "'"; !slices.Contains(addresses, a) {
			addresses = append(addresses, a)
		}
	}
	if len(addresses) == 0 {
		return ""
	}
	return fmt.Sprintf(". If what the cloud says is gone is gone, forget it in the state, then run differently remove again: `%s -chdir=%s state rm %s`", plan.Tool.Name, plan.Dir, strings.Join(addresses, " "))
}

// runRemoveCommand runs one command of the plan. The thing a command
// deletes being gone already is not an error, as its own tool says it:
// remove may run again after a step failed. Anything else not found, such
// as the resource group or the subscription, is.
func runRemoveCommand(ctx context.Context, command []string) error {
	_, err := installExec(ctx, strings.Join(command, " "), nil, command[0], command[1:]...)
	if err == nil {
		return nil
	}
	if gone := alreadyGoneRE(command); gone != nil && gone.MatchString(err.Error()) {
		return nil
	}
	return err
}

// alreadyGoneRE is what a command's tool says when the thing the command
// deletes or waits on is already gone; nil for a command whose every
// failure is one.
func alreadyGoneRE(command []string) *regexp.Regexp {
	is := func(words ...string) bool {
		return len(command) > len(words) && slices.Equal(command[1:1+len(words)], words)
	}
	switch {
	case command[0] == "kubectl" && is("config"):
		// The kubeconfig's entries: one already taken out is gone.
		return regexp.MustCompile(`cannot delete (context|cluster|user) \S+, not in `)
	case command[0] == "kubectl":
		// Deletes carry --ignore-not-found; a volume already deleted is
		// what a patch or a wait on it was for.
		return regexp.MustCompile(`Error from server \(NotFound\)|no matching resources found`)
	case command[0] == "aws" && is("secretsmanager", "delete-secret"):
		return regexp.MustCompile(`\(ResourceNotFoundException\)`)
	case command[0] == "gcloud" && is("secrets", "delete"):
		return regexp.MustCompile(`NOT_FOUND: Secret \[`)
	case command[0] == "az" && is("keyvault", "delete"):
		return regexp.MustCompile(`\((ResourceNotFound|VaultNotFound)\)`)
	case command[0] == "az" && is("keyvault", "purge"):
		return regexp.MustCompile(`\(DeletedVaultNotFound\)`)
	}
	return nil
}

// printRemovePlan prints a removal: where, what is snapshotted, deleted,
// lost and kept, the DNS records left, and why it is refused.
func printRemovePlan(w io.Writer, p *removePlan) {
	installed := "nothing deployed"
	if p.Installed != "" {
		installed = "version " + p.Installed + " deployed"
	}
	fmt.Fprintf(w, "remove stack/%s: %s on %s (%s)\n", p.Stack, installed, platform.Name(p.Platform).Title(), p.Where)
	for _, r := range p.Read {
		fmt.Fprintf(w, "  read: %s\n", r)
	}
	for _, s := range p.Snapshots {
		fmt.Fprintf(w, "  snapshot: %s\n", s)
	}
	for _, c := range p.Changes {
		fmt.Fprintf(w, "  ~ %s\n", c.What)
		for _, command := range c.Commands {
			fmt.Fprintf(w, "      %s\n", strings.Join(command, " "))
		}
	}
	for _, d := range p.Deletes {
		fmt.Fprintf(w, "  - %s\n", d.What)
		for _, c := range d.Commands {
			fmt.Fprintf(w, "      %s\n", strings.Join(c, " "))
		}
		for _, r := range d.Resources {
			fmt.Fprintf(w, "      %s\n", r)
		}
	}
	if len(p.Deletes) == 0 {
		fmt.Fprintln(w, "  Nothing of the stack is left to delete.")
	}
	for _, l := range p.DataLost {
		fmt.Fprintf(w, "  data lost: %s\n", l)
	}
	for _, k := range p.Kept {
		fmt.Fprintf(w, "  kept: %s\n", k)
	}
	for _, d := range p.DNS {
		fmt.Fprintf(w, "  dns: %s\n", d)
	}
	for _, r := range p.Refused {
		fmt.Fprintf(w, "  ! %s\n", r)
	}
}
