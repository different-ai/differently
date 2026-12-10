package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/tfrun"
)

// differently cloud destroy TARGET undoes what differently cloud apply
// made for one target, in the same reviewed step as differently remove:
// without --review it prints what it would destroy with a review value
// and changes nothing; with the value it plans again and runs only the
// same plan. In order:
//
//  1. Terraform's deletion protection on a GKE cluster, turned off in the
//     state alone, first: a plan of it that would change anything else is
//     refused when the plan is printed, before anything is destroyed;
//  2. what differently remove kept of a stack, and what the target's
//     stacks shared once none is left (the health job, the Container Apps
//     environment), from their states;
//  3. on the cluster, the load balancers of its Services and the disks of
//     its volumes, which no state holds, once the kubectl context is
//     checked to point at the cluster the cloud describes;
//  4. the cluster, the network and everything else in the target's own
//     state, through internal/tfrun;
//  5. the state bucket, with every version of every state.
//
// It refuses while a stack is deployed on the target: a stack of the
// setup file whose platform has it, or any state in the bucket of a
// stack's that still holds resources. differently remove takes those
// away first.

// destroyPlan is what cloud destroy deletes and keeps for one target.
type destroyPlan struct {
	Target  string `json:"target"`
	Cloud   string `json:"cloud"`
	Account string `json:"account"`
	// Bucket is the target's state bucket.
	Bucket  string       `json:"bucket"`
	Deletes []removeStep `json:"deletes"`
	// DataLost is what holds data among what is destroyed.
	DataLost []string `json:"dataLost,omitempty"`
	Kept     []string `json:"kept,omitempty"`
	// Refused is why the target cannot be destroyed now. Review is empty
	// then, and nothing runs.
	Refused []string `json:"refused,omitempty"`
	// Notes are what the tools said while the plan was read, such as why
	// a cluster could not be: they change from one run to the next, so
	// the review does not cover them.
	Notes  []string `json:"notes,omitempty"`
	Review string   `json:"review,omitempty"`

	engine *tfrun.Engine
	cfg    tfrun.Config
	plan   tfrun.Plan
	shared []sharedDestroy
	// cleanup are the kubectl commands that take away, before the
	// cluster, what on it makes things on the cloud that no state holds.
	cleanup []cleanupCommand
	// forget are the kubectl config commands that take the target's
	// context, its cluster and its user out of the kubeconfig, once the
	// cluster they point at is destroyed.
	forget        [][]string
	forgetContext string
	bucket        bool
	// unprotect is the target's main.tf, rendered, when its GKE cluster's
	// deletion protection must be turned off in the state first, and
	// unprotectPlan the plan of that, as reviewed.
	unprotect     []byte
	unprotectPlan tfrun.Plan
}

// protectionRE finds the cluster's deletion protection in a rendered main.tf.
var protectionRE = regexp.MustCompile(`(?m)^(\s*deletion_protection\s*=\s*)true$`)

// planUnprotect plans the target's configuration with the GKE cluster's
// deletion protection off, a change to the state alone, and leaves main.tf
// so: the caller writes the rendered one back, or applies the plan.
func planUnprotect(ctx context.Context, p *destroyPlan) (tfrun.Plan, error) {
	main := protectionRE.ReplaceAll(p.unprotect, []byte("${1}false"))
	if bytes.Equal(main, p.unprotect) {
		return tfrun.Plan{}, errors.New("the rendered configuration has no deletion_protection = true to turn off")
	}
	if err := os.WriteFile(filepath.Join(p.cfg.Dir, tfrun.MainFile), main, 0o644); err != nil {
		return tfrun.Plan{}, err
	}
	return p.engine.Plan(ctx, p.cfg, tfrun.PlanOptions{})
}

// unprotectChangesMore says what else a plan that turns off the
// cluster's deletion protection would change: the file and the state
// differ, and applying it would change the cluster or its network before
// they are destroyed.
func unprotectChangesMore(off tfrun.Plan) []string {
	var more []string
	for _, c := range off.Changes {
		if c.Action != tfrun.ActionChange || c.Type != "google_container_cluster" {
			more = append(more, strings.ToLower(c.Action)+" "+c.Address)
		}
	}
	return more
}

// turnOffProtection applies the target's configuration with the GKE
// cluster's deletion protection off, as reviewed, and plans the destroy
// again. It refuses a plan that is not the one reviewed, or a destroy that
// is not. It runs before anything is destroyed.
func turnOffProtection(ctx context.Context, p *destroyPlan) (tfrun.Plan, error) {
	off, err := planUnprotect(ctx, p)
	if err != nil {
		return tfrun.Plan{}, err
	}
	if changeList(off.Changes) != changeList(p.unprotectPlan.Changes) {
		return tfrun.Plan{}, fmt.Errorf("turning off deletion protection would %s, not %s as reviewed", orNothing(changeList(off.Changes)), orNothing(changeList(p.unprotectPlan.Changes)))
	}
	if !off.Empty() {
		if err := p.engine.Apply(ctx, p.cfg, off); err != nil {
			return tfrun.Plan{}, err
		}
	}
	again, err := p.engine.Plan(ctx, p.cfg, tfrun.PlanOptions{Destroy: true})
	if err != nil {
		return tfrun.Plan{}, err
	}
	if changeList(again.Changes) != changeList(p.plan.Changes) {
		return tfrun.Plan{}, fmt.Errorf("the destroy planned once deletion protection was off is not the one reviewed (%s, not %s); deletion protection is off in the state", changeList(again.Changes), changeList(p.plan.Changes))
	}
	return again, nil
}

func orNothing(s string) string {
	if s == "" {
		return "change nothing"
	}
	return s
}

// changeList is a plan's changes as one line, to compare two plans.
func changeList(changes []tfrun.ResourceChange) string {
	var out []string
	for _, c := range changes {
		out = append(out, c.Action+" "+c.Address)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// systemNamespaces are the cluster's own namespaces, never deleted whole.
var systemNamespaces = []string{"default", "kube-system", "kube-public", "kube-node-lease"}

// stepLog keeps what OpenTofu or Terraform says during one step of a
// reviewed destroy. The plan was reviewed, so the tool's plans, inits and
// warnings are shown only for the step that fails.
type stepLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *stepLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(b)
}

// reset starts a step. A nil log keeps nothing.
func (l *stepLog) reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Reset()
}

// dump writes what the tool said in the step that failed.
func (l *stepLog) dump(w io.Writer) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buf.Len() == 0 {
		return
	}
	fmt.Fprintln(w, "What the tool said in the step that failed:")
	_, _ = w.Write(l.buf.Bytes())
}

// cleanupCommand is one command of the cluster's cleanup, and what is gone
// once it succeeds: said as it runs, so the person sees each load balancer
// and disk go.
type cleanupCommand struct {
	args []string
	done []string
}

// planClusterCleanup plans taking away, before the cluster, what on it
// makes things on the cloud that no state holds and that a cluster
// deleted under them leaves behind, still billed: the load balancers of its
// LoadBalancer Services (the ingress controller's among them) and the
// disks of its volumes. Each volume is set to reclaim policy Delete, the
// namespaces that hold their claims or those Services are deleted, and
// the volumes are waited for, so the cloud deletes the disks and load
// balancers itself. A cluster it cannot read is refused, and so is a
// context that points at another cluster than the target's: EKS and AKS
// contexts carry only the cluster's and the target's names, which two
// setups in two accounts can share.
func planClusterCleanup(ctx context.Context, p *destroyPlan, tp infraTargetPlan, skip bool) {
	target, kube := tp.Target, tp.Context
	refuse := func(why string, err error) {
		if err != nil {
			// Deleting what the whole cluster made is a cluster admin's step:
			// a refusal says so, on one line of the plan.
			err = errors.New(strings.ReplaceAll(kubeAccess(ctx, err, kubeUse{Writes: true}).Error(), "\n", " "))
		}
		if skip {
			// What the tool said changes from run to run: it is a note,
			// which the review does not cover.
			if err != nil {
				p.Notes = append(p.Notes, fmt.Sprintf("%s: %v", why, err))
			}
			p.Kept = append(p.Kept, fmt.Sprintf("whatever the cluster made on the cloud that no state holds, as --skip-cluster-cleanup asks: %s, so the load balancers of its Services and the disks of its volumes, if it has any, outlive it and are billed until deleted in the cloud's console", why))
			return
		}
		if err != nil {
			why += " (" + err.Error() + ")"
		}
		p.Refused = append(p.Refused, fmt.Sprintf("%s: its load balancers and the disks of its volumes are in no state, and would outlive it. Connect kubectl with differently cloud connect --target %s, then run this again; if the cluster cannot be reached at all, --skip-cluster-cleanup destroys it without them", why, target))
	}
	switch {
	case kube == "":
		refuse("the target has no kubectl context", nil)
		return
	case !tp.connected && tp.Problem != "":
		// A problem found once the context was checked (OpenSandbox, the
		// ingress) does not stop the cleanup; one before it does.
		refuse(fmt.Sprintf("could not read cluster %s of the target, to check that kubectl context %q points at it", tp.Cluster, kube), errors.New(tp.Problem))
		return
	case !tp.connected:
		// Nothing on another cluster is deleted, whatever its context's name.
		refuse(fmt.Sprintf("kubectl context %q does not point at cluster %s of the target in %s, as the cloud describes it, or kubectl does not have it", kube, tp.Cluster, tp.Account), nil)
		return
	}
	k := func(args ...string) []string { return append([]string{"kubectl", "--context", kube}, args...) }
	var services, volumes struct {
		Items []struct {
			Metadata struct{ Name, Namespace string } `json:"metadata"`
			Spec     struct {
				Type     string                            `json:"type"`
				Policy   string                            `json:"persistentVolumeReclaimPolicy"`
				Capacity map[string]string                 `json:"capacity"`
				ClaimRef *struct{ Name, Namespace string } `json:"claimRef"`
			} `json:"spec"`
		} `json:"items"`
	}
	for _, read := range []struct {
		args []string
		into any
	}{{[]string{"get", "services", "--all-namespaces", "-o", "json"}, &services}, {[]string{"get", "persistentvolumes", "-o", "json"}, &volumes}} {
		out, err := toolRun(ctx, "kubectl", k(read.args...)[1:]...)
		if err == nil {
			err = json.Unmarshal([]byte(out), read.into)
		}
		if err != nil {
			refuse(fmt.Sprintf("could not read the cluster through kubectl context %q", kube), err)
			return
		}
	}
	var namespaces []string
	hold := func(ns string, direct []string) []string {
		if slices.Contains(systemNamespaces, ns) {
			return direct
		}
		if !slices.Contains(namespaces, ns) {
			namespaces = append(namespaces, ns)
		}
		return nil
	}
	var balancers, disks, patches, direct, waits [][]string
	var balancerNames, diskNames []string
	// done is what is gone once each command succeeds, by the command;
	// inNamespace what each namespace deleted takes with it.
	done := map[string][]string{}
	inNamespace := map[string]struct{ balancers, claims []string }{}
	for _, s := range services.Items {
		if s.Spec.Type != "LoadBalancer" {
			continue
		}
		id := s.Metadata.Namespace + "/" + s.Metadata.Name
		balancerNames = append(balancerNames, "service "+id)
		if d := hold(s.Metadata.Namespace, k("--namespace", s.Metadata.Namespace, "delete", "service", s.Metadata.Name, "--ignore-not-found", "--wait", "--timeout", "10m")); d != nil {
			balancers = append(balancers, d)
			done[strings.Join(d, " ")] = []string{"service " + id + " deleted; its load balancer went with it"}
		} else {
			n := inNamespace[s.Metadata.Namespace]
			n.balancers = append(n.balancers, id)
			inNamespace[s.Metadata.Namespace] = n
		}
	}
	for _, v := range volumes.Items {
		line := "persistentvolume " + v.Metadata.Name
		if size := v.Spec.Capacity["storage"]; size != "" {
			line += " (" + size
			if v.Spec.ClaimRef != nil {
				line += ", claim " + v.Spec.ClaimRef.Namespace + "/" + v.Spec.ClaimRef.Name
			}
			line += ")"
		}
		if v.Spec.ClaimRef == nil {
			// Bound to no claim, it is never released, so the cloud would
			// not delete its disk: nothing here can make it.
			p.Kept = append(p.Kept, line+": bound to no claim, so its disk outlives the cluster; delete it in the cloud's console")
			continue
		}
		diskNames = append(diskNames, line)
		if v.Spec.Policy != "Delete" {
			patch := k("patch", "persistentvolume", v.Metadata.Name, "--type", "merge", "-p", `{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}`)
			patches = append(patches, patch)
			done[strings.Join(patch, " ")] = []string{"persistentvolume " + v.Metadata.Name + " set to reclaim policy Delete"}
		}
		c := v.Spec.ClaimRef
		if d := hold(c.Namespace, k("--namespace", c.Namespace, "delete", "persistentvolumeclaim", c.Name, "--ignore-not-found", "--wait", "--timeout", "10m")); d != nil {
			disks = append(disks, d)
			done[strings.Join(d, " ")] = []string{"claim " + c.Namespace + "/" + c.Name + " deleted, which releases its volume"}
		} else {
			n := inNamespace[c.Namespace]
			n.claims = append(n.claims, c.Namespace+"/"+c.Name)
			inNamespace[c.Namespace] = n
		}
		wait := k("wait", "--for=delete", "persistentvolume/"+v.Metadata.Name, "--timeout", "10m")
		waits = append(waits, wait)
		done[strings.Join(wait, " ")] = []string{"persistentvolume " + v.Metadata.Name + " is gone, and the cloud deleted its disk"}
	}
	if len(diskNames) > 0 {
		p.Deletes = append(p.Deletes, removeStep{What: fmt.Sprintf("the disks of the cluster's %d volumes, which a cluster deleted under them leaves behind: each set to reclaim policy Delete, so the cloud deletes its disk once it is released", len(diskNames)),
			Commands: patches, Resources: diskNames})
		p.DataLost = append(p.DataLost, "everything on the cluster's volumes ("+briefList(diskNames, 4)+")")
	}
	if len(namespaces) > 0 {
		sort.Strings(namespaces)
		command := k(append(append([]string{"delete", "namespace"}, namespaces...), "--ignore-not-found", "--wait", "--timeout", "15m")...)
		direct = append(direct, command)
		// A namespace is gone once everything in it is: a Service's
		// finalizer holds it until the cloud has deleted its load balancer.
		for _, ns := range namespaces {
			line := "namespace " + ns + " deleted"
			n := inNamespace[ns]
			if len(n.claims) > 0 {
				line += ", with its claims (" + strings.Join(n.claims, ", ") + ")"
			}
			switch len(n.balancers) {
			case 0:
			case 1:
				line += "; its load balancer is gone (service " + n.balancers[0] + ")"
			default:
				line += "; its load balancers are gone (services " + strings.Join(n.balancers, ", ") + ")"
			}
			done[strings.Join(command, " ")] = append(done[strings.Join(command, " ")], line)
		}
	}
	direct = append(append(direct, balancers...), disks...)
	if len(direct) > 0 || len(waits) > 0 {
		var parts []string
		if len(balancerNames) > 0 {
			parts = append(parts, fmt.Sprintf("the load balancers the cloud made for the cluster's %d LoadBalancer Services, which no state holds", len(balancerNames)))
		}
		if len(diskNames) > 0 {
			parts = append(parts, "the claims that hold the volumes")
		}
		what := strings.Join(parts, ", and ")
		if len(namespaces) > 0 {
			what += ", by deleting namespaces " + strings.Join(namespaces, ", ") + " with everything in them"
		}
		if len(waits) > 0 {
			what += ", then a wait until each volume and its disk is gone"
		}
		p.Deletes = append(p.Deletes, removeStep{What: what, Commands: append(slices.Clone(direct), waits...), Resources: balancerNames})
	}
	for _, command := range slices.Concat(patches, direct, waits) {
		p.cleanup = append(p.cleanup, cleanupCommand{args: command, done: done[strings.Join(command, " ")]})
	}
}

// sharedDestroy is the plan of one state no stack renders any more: what
// the stacks shared, or what differently remove kept of one (stack).
type sharedDestroy struct {
	cfg   tfrun.Config
	plan  tfrun.Plan
	stack string
	// vaults are the state's AWS Backup vaults, emptied of their recovery
	// points first: AWS refuses to delete a vault that keeps one.
	vaults []string
}

// runningTypes are the resources of a stack that serve: a state holding
// one is a stack still deployed, which differently remove takes away.
var runningTypes = []string{
	"aws_ecs_service", "aws_lb", "aws_lb_listener", "aws_scheduler_schedule",
	"google_cloud_run_v2_service", "google_cloud_run_v2_job", "google_cloud_run_service",
	"azurerm_container_app", "azurerm_container_app_job",
}

// runningResources are the addresses of those among a state's resources.
func runningResources(addresses []string) []string {
	var running []string
	for _, a := range addresses {
		parts := strings.Split(a, ".")
		for _, part := range parts {
			if slices.Contains(runningTypes, part) {
				running = append(running, a)
				break
			}
		}
	}
	return running
}

func cloudDestroyCmd() *cobra.Command {
	var file, dir, review string
	var verbose bool
	var opts destroyOptions
	cmd := &cobra.Command{Use: "destroy TARGET", Short: "Destroy the cluster, network and state differently cloud apply made for a target, in one reviewed step",
		Long: `Undoes what differently cloud apply made for one target of the setup file.

Without --review it reads the target's state and prints everything it
would destroy, with a review value. It changes nothing.

With --review VALUE it reads everything again, and runs only a plan whose
review value is the same. In order, it turns off Terraform's deletion
protection on a GKE cluster in the state (a plan of that which would
change anything else is refused when the plan is printed), then destroys
what differently remove kept of a stack on ECS (its volume, logs,
security group and certificates, and its backup vault after its recovery
points) and what the target's stacks shared (the health job, the
Container Apps environment). On the cluster it deletes the load balancers
of its Services (the ingress controller's among them) and the disks of
its volumes, which no state holds and which a cluster deleted under them
leaves behind. It destroys the cluster, the network and everything else
in the target's state with OpenTofu or Terraform, exactly as shown, and
deletes the state bucket with every version of every state, unless
--keep-state-bucket keeps it.

The kubectl context must point at the cluster the cloud describes for the
target: otherwise nothing on the cluster is deleted and the destroy is
refused, and differently cloud connect connects it.

It refuses only while something of a stack is deployed on the target: a
stack of the setup file whose Helm release or container service
deployment is there, a stack's needs or updater identity state that still
holds resources, or a stack's state that still runs a service, a job, an
app or a load balancer. A stack that is in the setup file with nothing of
it deployed does not stop it. differently remove STACK takes each away
first. A cluster or network the target's state does not hold, such as an
existing network the target joins, is left as it is.

Once the cluster is destroyed, the target's kubectl context points at
nothing: it is taken out of the kubeconfig, with its cluster and user
entries when no other context uses them.

A reviewed run prints its steps and what each took away. What OpenTofu
or Terraform says is shown for a step that fails, or as it runs with
--verbose.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				file = infraDefaultSource()
			}
			f, source, err := loadInfra(file, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			var m *manifest.Manifest
			if manifest.IsManifest(file) {
				if m, err = manifest.Load(file); err != nil {
					return err
				}
			}
			if err := infraRequireTerraform(cmd, f, args[0]); err != nil {
				return err
			}
			if dir == "" {
				if dir, err = infraRenderDir(file); err != nil {
					return err
				}
			}
			ctx := cmd.Context()
			unlock, err := tfrun.LockDir(ctx, dir)
			if err != nil {
				return err
			}
			defer unlock()
			// The plan was reviewed: a reviewed run keeps what the tool says
			// for the step that fails, unless --verbose shows it all.
			progress, log := cmd.ErrOrStderr(), (*stepLog)(nil)
			if review != "" && !verbose {
				log = &stepLog{}
				progress = log
			}
			p, err := planDestroy(ctx, f, m, file, source, dir, args[0], opts, progress)
			if err != nil {
				log.dump(cmd.ErrOrStderr())
				return err
			}
			out := cmd.OutOrStdout()
			if review == "" || len(p.Refused) > 0 {
				if flagOutput == "json" {
					if err := cloudJSON(out, p); err != nil {
						return err
					}
				} else {
					printDestroyPlan(out, p)
				}
				switch {
				case len(p.Refused) > 0:
					return fmt.Errorf("target %s cannot be destroyed yet, for the reasons above; nothing was changed", p.Target)
				case len(p.Deletes) > 0 && flagOutput != "json":
					fmt.Fprintf(out, "Review what is destroyed above, then run differently cloud destroy %s --review %s with the same setup file. What is destroyed stops being billed, and cannot be brought back.\n", p.Target, p.Review)
				}
				return nil
			}
			if p.Review != review {
				return fmt.Errorf("the review of target %s's destroy differs or is out of date: what is there changed since it was printed. Run differently cloud destroy %s, review it again and use its value; nothing was changed", p.Target, p.Target)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "%s: the plan is the one reviewed (%s)\n", p.Target, review)
			run, cancel := context.WithTimeout(ctx, 90*time.Minute)
			defer cancel()
			err = runDestroy(run, p, func(format string, a ...any) {
				log.reset()
				fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", a...)
			})
			if err != nil {
				log.dump(cmd.ErrOrStderr())
			}
			if flagOutput == "json" {
				done := struct {
					*destroyPlan
					Destroyed bool   `json:"destroyed"`
					Error     string `json:"error,omitempty"`
				}{destroyPlan: p, Destroyed: err == nil}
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
			fmt.Fprintf(out, "Target %s is destroyed.\n", p.Target)
			for _, k := range p.Kept {
				fmt.Fprintf(out, "  kept: %s\n", k)
			}
			return nil
		}}
	cmd.Flags().StringVarP(&file, "file", "f", "", "differently.yaml version 2 (a file or a setup folder), or an older infrastructure.yaml (default: whichever is here)")
	cmd.Flags().StringVar(&dir, "dir", "", "render into this directory (default: ~/.differently/cache/<folder>/rendered)")
	cmd.Flags().StringVar(&review, "review", "", "review value printed by differently cloud destroy TARGET")
	cmd.Flags().BoolVar(&opts.keepBucket, "keep-state-bucket", false, "keep the state bucket, with its emptied states, instead of deleting it")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "show what OpenTofu or Terraform says as a reviewed destroy runs, not only for a step that fails")
	cmd.Flags().BoolVar(&opts.skipCleanup, "skip-cluster-cleanup", false, "destroy a cluster that cannot be reached without first deleting its load balancers and the disks of its volumes, which then outlive it")
	return cmd
}

// planDestroy reads the target, its stacks and its state bucket and works
// out what destroying it deletes. It changes nothing in the cloud.
// destroyOptions are what the person chose to keep or skip.
type destroyOptions struct {
	keepBucket, skipCleanup bool
}

func planDestroy(ctx context.Context, f infraFile, m *manifest.Manifest, file, source, dir, name string, opts destroyOptions, progress io.Writer) (*destroyPlan, error) {
	i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == name })
	if i < 0 {
		var names []string
		for _, t := range f.Targets {
			names = append(names, t.Name)
		}
		return nil, fmt.Errorf("no target named %s in %s (it has %s)", name, file, strings.Join(names, ", "))
	}
	t := f.Targets[i]
	engine := infraTerraformEngine(progress)
	cfg := infraTerraformConfig(f, t, dir)
	p := &destroyPlan{Target: t.Name, Cloud: t.Cloud, Account: t.Account, Bucket: tfrun.StateBucket(cfg), Deletes: []removeStep{}, engine: engine, cfg: cfg}

	// Stacks first: nothing is destroyed under a stack that still runs.
	if m != nil {
		for _, s := range manifest.Names(m.Stacks) {
			if m.Stacks[s].Target != t.Name {
				continue
			}
			// Reading a stack's release is a read in its namespace.
			unread := func(err error) string {
				err = kubeAccess(ctx, err, kubeUse{Namespace: stackNamespace(s, m.Stacks[s])})
				return fmt.Sprintf("stack %s: could not check whether it is deployed on the target: %s", s, strings.ReplaceAll(err.Error(), "\n", " "))
			}
			pl, at, err := locateStack(ctx, m, file, s)
			if err != nil {
				p.Refused = append(p.Refused, unread(err))
				continue
			}
			release, err := pl.Installed(ctx, at, "")
			switch {
			case err != nil:
				p.Refused = append(p.Refused, unread(err))
			case release != nil:
				p.Refused = append(p.Refused, fmt.Sprintf("stack %s is deployed on the target (%s, %s): differently remove %s takes it away first", s, release.version, at.Where, s))
			}
		}
	}
	states, err := engine.States(ctx, cfg)
	if err != nil {
		return nil, err
	}
	for _, s := range states {
		if s.Key == infraClusterStateKey || len(s.Resources) == 0 {
			continue
		}
		held := fmt.Sprintf("%s holds %d resources (%s)", tfrun.StateAddress(withKey(cfg, s.Key)), len(s.Resources), briefList(s.Resources, 4))
		switch {
		case strings.HasPrefix(s.Key, "stacks/"):
			stack, part, _ := strings.Cut(strings.TrimPrefix(s.Key, "stacks/"), "/")
			running := runningResources(s.Resources)
			if part != "needs.tfstate" && part != "updater.tfstate" && len(running) == 0 {
				// What differently remove keeps of a stack on a container
				// service: its volume or share and their backups, its
				// logs, its secret store and its security group.
				p.shared = append(p.shared, sharedDestroy{cfg: withKey(cfg, s.Key), stack: stack, vaults: s.Vaults})
				p.DataLost = append(p.DataLost, fmt.Sprintf("stack %s: what differently remove kept of it in %s (%s), its volumes, shares and logs among them, with no snapshot", stack, s.Key, briefList(s.Resources, 4)))
				for _, v := range s.Vaults {
					p.DataLost = append(p.DataLost, fmt.Sprintf("stack %s: every recovery point in AWS Backup vault %s, the backups of its volume", stack, v))
				}
				continue
			}
			if len(running) > 0 {
				held = fmt.Sprintf("%s still runs %s", tfrun.StateAddress(withKey(cfg, s.Key)), briefList(running, 4))
			}
			fix := "differently remove " + stack + " takes them away first"
			if m == nil || m.Stacks[stack].Target != t.Name {
				fix = "stack " + stack + " is not on this target in " + file + ": run differently remove " + stack + " -f with the setup file it is in"
			}
			p.Refused = append(p.Refused, "stack "+stack+": "+held+"; "+fix)
		case strings.HasPrefix(s.Key, "shared/"):
			p.shared = append(p.shared, sharedDestroy{cfg: withKey(cfg, s.Key)})
		default:
			p.Refused = append(p.Refused, held+", and Differently does not know what made it: destroy it with the tool that wrote it, or delete the object, then run this again")
		}
	}
	if len(p.Refused) > 0 {
		return p, nil
	}

	// What the stacks shared, from a configuration with the providers
	// alone: no stack is left to render its own.
	// What the stacks left go first: a security group or a share's mount
	// holds what they shared and the network.
	slices.SortStableFunc(p.shared, func(a, b sharedDestroy) int {
		return strings.Compare(fmt.Sprint(a.stack == ""), fmt.Sprint(b.stack == ""))
	})
	for i, sh := range p.shared {
		sh.cfg.Dir = filepath.Join(dir, ".destroy", t.Name, strings.TrimSuffix(sh.cfg.Key, ".tfstate"))
		sh.cfg.What = "what the stacks of target " + t.Name + " shared (" + sh.cfg.Key + ")"
		if sh.stack != "" {
			sh.cfg.What = "what differently remove kept of stack " + sh.stack + " (" + sh.cfg.Key + ")"
		}
		if err := writeEmptyConfig(sh.cfg); err != nil {
			return nil, err
		}
		plan, err := engine.Plan(ctx, sh.cfg, tfrun.PlanOptions{Destroy: true})
		if err != nil {
			return nil, err
		}
		p.shared[i] = sharedDestroy{cfg: sh.cfg, plan: plan, stack: sh.stack, vaults: sh.vaults}
		if len(plan.Changes) > 0 {
			step := removeStep{What: sh.cfg.What + ", destroyed with " + plan.Tool.String(), Resources: tfChangeLines(plan.Changes)}
			for _, v := range sh.vaults {
				step.What += "; first every recovery point in backup vault " + v
				step.Commands = append(step.Commands, tfrun.BackupVaultEmptyCommands(sh.cfg, v)...)
			}
			p.Deletes = append(p.Deletes, step)
		}
	}

	// The target's own configuration, as cloud apply renders it.
	plan, err := planInfra(ctx, f, t.Name)
	if err != nil {
		return nil, err
	}
	tp := plan.Targets[0]
	rendered, notes, err := renderInfra(f.withPlan(plan), source, t.Name)
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		fmt.Fprintln(progress, n)
	}
	if err := writeInfraRender(io.Discard, dir, rendered, t.Name); err != nil {
		return nil, err
	}
	if p.plan, err = engine.Plan(ctx, cfg, tfrun.PlanOptions{Destroy: true}); err != nil {
		return nil, err
	}
	clusterGoes := slices.ContainsFunc(p.plan.Changes, func(c tfrun.ResourceChange) bool { return c.Type == infraClusterTypes[t.Cloud] })
	// GKE clusters are rendered with Terraform's own deletion protection,
	// which the provider reads from the state before it deletes: it is
	// turned off there first, before anything is destroyed. Google Cloud
	// itself is not changed. The plan of it is made and checked now, so a
	// file that differs from the state is refused before anything runs.
	var unprotect []removeStep
	for _, c := range p.plan.Changes {
		if c.Type != "google_container_cluster" || c.Before["deletion_protection"] != true {
			continue
		}
		p.unprotect = rendered[filepath.Join(t.Name, tfrun.MainFile)]
		off, err := planUnprotect(ctx, p)
		// The rendered file goes back: the destroy is planned from it.
		if werr := os.WriteFile(filepath.Join(p.cfg.Dir, tfrun.MainFile), p.unprotect, 0o644); err == nil {
			err = werr
		}
		if err != nil {
			return nil, err
		}
		if more := unprotectChangesMore(off); len(more) > 0 {
			p.Refused = append(p.Refused, fmt.Sprintf("turning off Terraform's deletion protection on GKE cluster %s applies the target's configuration, which would also %s before anything is destroyed: %s and the state differ. Put the target back in %s as it was applied, or run differently cloud apply, then run this again", infraPlanName(c), briefList(more, 4), file, file))
			return p, nil
		}
		p.unprotectPlan = off
		unprotect = append(unprotect, removeStep{What: fmt.Sprintf("Terraform's deletion protection on GKE cluster %s, which Differently renders on: turned off in the state first, before anything is destroyed (deletion_protection = false), which changes nothing in Google Cloud", infraPlanName(c)), Resources: tfChangeLines(off.Changes)})
	}
	p.Deletes = append(unprotect, p.Deletes...)
	if clusterGoes {
		planClusterCleanup(ctx, p, tp, opts.skipCleanup)
		if len(p.Refused) > 0 {
			return p, nil
		}
	}
	if len(p.plan.Changes) > 0 {
		what := "the cluster, the network and everything else in the state of target " + t.Name
		if !clusterGoes {
			what = "the network and everything else in the state of target " + t.Name
		}
		p.Deletes = append(p.Deletes, removeStep{What: what + " (" + tfrun.StateAddress(cfg) + "), destroyed with " + p.plan.Tool.String(), Resources: infraPlanWords(p.plan.Changes)})
	}
	if tp.Status == "present" && !clusterGoes {
		p.Kept = append(p.Kept, fmt.Sprintf("cluster %s, which the target's state does not hold (it was made some other way, or with --add-only): delete it with the cloud's own tools", tp.Cluster))
	}
	if t.Network != nil {
		p.Kept = append(p.Kept, "the existing network the target joins ("+infraNetworkWords(t)+"), which Differently did not create")
	}
	// The context points at nothing once its cluster is gone. Only one
	// checked to point at the target's cluster is taken out.
	if tp.Context != "" && clusterGoes {
		step, err := planForgetContext(ctx, tp)
		switch {
		case err != nil:
			// What kubectl said is a note, outside the review.
			p.Notes = append(p.Notes, err.Error())
			p.Kept = append(p.Kept, "the kubectl context "+tp.Context+" on this machine, which kubectl could not read: kubectl config delete-context "+tp.Context+" forgets it")
		case step != nil:
			p.forget, p.forgetContext = step.Commands, tp.Context
			p.Deletes = append(p.Deletes, *step)
		}
	}
	switch {
	case len(states) > 0 && opts.keepBucket:
		p.Kept = append(p.Kept, fmt.Sprintf("the state bucket %s with its %d states, emptied of what they held, as --keep-state-bucket asks; it is billed for what it stores until deleted", p.Bucket, len(states)))
	case len(states) > 0:
		p.bucket = true
		p.Deletes = append(p.Deletes, removeStep{What: fmt.Sprintf("the state bucket %s, with every version of the %d states in it, once everything above is destroyed (--keep-state-bucket keeps it)", p.Bucket, len(states)),
			Commands: tfrun.StateBucketDeleteCommands(cfg)})
	}
	if t.Cloud == "azure" {
		p.Kept = append(p.Kept, "resource group "+t.ResourceGroup+", which may hold more than this target: az group delete --name "+t.ResourceGroup+" deletes it once it is empty")
	}
	if len(p.Deletes) > 0 {
		p.Review = destroyReview(p)
	}
	return p, nil
}

// planForgetContext plans taking the target's kubectl context out of the
// kubeconfig once its cluster is destroyed: the context, and its cluster
// and user entries when no other context uses them. A context that was
// not checked to point at the target's cluster is not this target's, and
// is left; so is one kubectl does not have. kubectl config view prints no
// credential without --raw, and only names are read.
func planForgetContext(ctx context.Context, tp infraTargetPlan) (*removeStep, error) {
	if !tp.connected {
		return nil, nil
	}
	out, err := toolRun(ctx, "kubectl", "config", "view", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("kubectl could not read the kubeconfig, so kubectl context %s is kept: %v", tp.Context, err)
	}
	var kubeconfig struct {
		Current  string              `json:"current-context"`
		Contexts []kubeconfigContext `json:"contexts"`
	}
	if err := json.Unmarshal([]byte(out), &kubeconfig); err != nil {
		return nil, fmt.Errorf("kubectl config view answered something that is not a kubeconfig, so kubectl context %s is kept: %v", tp.Context, err)
	}
	i := slices.IndexFunc(kubeconfig.Contexts, func(c kubeconfigContext) bool { return c.Name == tp.Context })
	if i < 0 {
		return nil, nil
	}
	mine := kubeconfig.Contexts[i].Context
	used := func(entry func(cluster, user string) string, name string) int {
		n := 0
		for _, c := range kubeconfig.Contexts {
			if entry(c.Context.Cluster, c.Context.User) == name {
				n++
			}
		}
		return n
	}
	step := removeStep{What: "kubectl context " + tp.Context + " on this machine", Commands: [][]string{{"kubectl", "config", "delete-context", tp.Context}}}
	var with []string
	if mine.Cluster != "" && used(func(c, _ string) string { return c }, mine.Cluster) == 1 {
		with = append(with, "its cluster entry "+mine.Cluster)
		step.Commands = append(step.Commands, []string{"kubectl", "config", "delete-cluster", mine.Cluster})
	}
	if mine.User != "" && used(func(_, u string) string { return u }, mine.User) == 1 {
		with = append(with, "its user entry "+mine.User)
		step.Commands = append(step.Commands, []string{"kubectl", "config", "delete-user", mine.User})
	}
	if len(with) > 0 {
		step.What += ", with " + strings.Join(with, " and ")
	}
	step.What += ": taken out of the kubeconfig once the cluster is destroyed, since it points at nothing then"
	if kubeconfig.Current == tp.Context {
		step.What += "; it is the current context, which is unset"
		step.Commands = append(step.Commands, []string{"kubectl", "config", "unset", "current-context"})
	}
	step.What += ". No other context is changed"
	return &step, nil
}

// kubeconfigContext is a context as kubectl config view prints it: its
// name and the names of its cluster and user entries.
type kubeconfigContext struct {
	Name    string `json:"name"`
	Context struct {
		Cluster string `json:"cluster"`
		User    string `json:"user"`
	} `json:"context"`
}

func withKey(c tfrun.Config, key string) tfrun.Config {
	c.Key = key
	return c
}

// writeEmptyConfig writes a configuration that declares nothing, beside the
// backend of cfg's state.
func writeEmptyConfig(cfg tfrun.Config) error {
	main, err := tfrun.EmptyMain(cfg)
	if err != nil {
		return err
	}
	backend, err := tfrun.Backend(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cfg.Dir, tfrun.MainFile), main, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(cfg.Dir, tfrun.BackendFile), backend, 0o644)
}

// tfChangeLines are a plan's changes as remove and destroy list them.
func tfChangeLines(changes []tfrun.ResourceChange) []string {
	var out []string
	for _, c := range changes {
		symbol := map[string]string{tfrun.ActionCreate: "+", tfrun.ActionChange: "~", tfrun.ActionReplace: "-/+", tfrun.ActionDestroy: "-"}[c.Action]
		line := symbol + " " + c.Address
		if name := infraPlanName(c); name != "" && !strings.Contains(c.Address, name) {
			line += " (" + name + ")"
		}
		out = append(out, line)
	}
	return out
}

// briefList is the first few items, and how many more there are.
func briefList(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:n], ", ") + fmt.Sprintf(" and %d more", len(items)-n)
}

// destroyReview is the value that approves a plan: a hash of everything it
// says it does and of every resource each state's plan changes, by
// address, as the lines shown count some of them.
func destroyReview(p *destroyPlan) string {
	shown := *p
	shown.Review, shown.Notes = "", nil
	type state struct{ Key, Changes string }
	var states []state
	for _, sh := range p.shared {
		states = append(states, state{sh.cfg.Key, changeList(sh.plan.Changes)})
	}
	states = append(states, state{p.cfg.Key, changeList(p.plan.Changes)}, state{p.cfg.Key + " unprotected", changeList(p.unprotectPlan.Changes)})
	b, _ := json.Marshal(struct {
		Plan   destroyPlan
		States []state
	}{shown, states})
	return fmt.Sprintf("%x", sha256.Sum256(b))[:16]
}

// runDestroy runs a reviewed plan in order, and stops at the first step
// that fails.
func runDestroy(ctx context.Context, p *destroyPlan, say func(string, ...any)) error {
	target := p.plan
	if p.unprotect != nil {
		// First: it can still be refused, and nothing is destroyed yet.
		say("%s: turning off Terraform's deletion protection on the cluster", p.Target)
		again, err := turnOffProtection(ctx, p)
		if err != nil {
			return fmt.Errorf("%w; nothing was destroyed. Run differently cloud destroy %s again", err, p.Target)
		}
		target = again
	}
	for _, c := range append(slices.Clone(p.shared), sharedDestroy{cfg: p.cfg, plan: target}) {
		if c.plan.Empty() {
			continue
		}
		if c.cfg.Key == infraClusterStateKey && len(p.cleanup) > 0 {
			say("%s: deleting the cluster's load balancers and the disks of its volumes", p.Target)
			for _, command := range p.cleanup {
				if err := runRemoveCommand(ctx, command.args); err != nil {
					return stepAccess(ctx, fmt.Errorf("%w; the cluster was not destroyed. Run differently cloud destroy %s again", err, p.Target), kubeUse{Writes: true})
				}
				for _, d := range command.done {
					say("%s: %s", p.Target, d)
				}
			}
		}
		for _, v := range c.vaults {
			say("%s: deleting the recovery points in backup vault %s", p.Target, v)
			if err := p.engine.EmptyBackupVault(ctx, c.cfg, v); err != nil {
				return fmt.Errorf("%w. What is left is in the state: run differently cloud destroy %s again", err, p.Target)
			}
		}
		say("%s: destroying %s", p.Target, c.cfg.What)
		if err := p.engine.Apply(ctx, c.cfg, c.plan); err != nil {
			return fmt.Errorf("%w. What is left is in the state: run differently cloud destroy %s again", err, p.Target)
		}
	}
	if len(p.forget) > 0 {
		for _, command := range p.forget {
			if err := runRemoveCommand(ctx, command); err != nil {
				return fmt.Errorf("everything in the target's state is destroyed, and %s failed: %w. Run differently cloud destroy %s again", strings.Join(command, " "), err, p.Target)
			}
		}
		say("%s: kubectl context %s taken out of the kubeconfig", p.Target, p.forgetContext)
	}
	if p.bucket {
		say("%s: deleting the state bucket %s", p.Target, p.Bucket)
		if err := p.engine.DeleteStateBucket(ctx, p.cfg); err != nil {
			return fmt.Errorf("everything in the state is destroyed, and the state bucket %s could not be deleted: %w", p.Bucket, err)
		}
	}
	return nil
}

func printDestroyPlan(w io.Writer, p *destroyPlan) {
	fmt.Fprintf(w, "destroy target/%s: %s %s, state in %s\n", p.Target, p.Cloud, p.Account, p.Bucket)
	for _, d := range p.Deletes {
		fmt.Fprintf(w, "  - %s\n", d.What)
		for _, c := range d.Commands {
			fmt.Fprintf(w, "      %s\n", strings.Join(c, " "))
		}
		for _, r := range d.Resources {
			fmt.Fprintf(w, "      %s\n", r)
		}
	}
	for _, l := range p.DataLost {
		fmt.Fprintf(w, "  data lost: %s\n", l)
	}
	for _, k := range p.Kept {
		fmt.Fprintf(w, "  kept: %s\n", k)
	}
	for _, n := range p.Notes {
		fmt.Fprintf(w, "  note: %s\n", n)
	}
	for _, r := range p.Refused {
		fmt.Fprintf(w, "  ! %s\n", r)
	}
	if len(p.Refused) == 0 && len(p.Deletes) == 0 {
		fmt.Fprintln(w, "  Nothing to destroy: the target's state holds nothing.")
	}
}
