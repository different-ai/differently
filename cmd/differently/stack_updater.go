package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/updates"
	"github.com/different-ai/differently/internal/version"
)

// The updater in the cluster: with updates.auto on and runner cluster,
// apply installs beside the stack a CronJob that runs differently update
// --due in the window, with a role limited to the stack's namespace and a
// setup file holding that one stack.

// updaterImageRepo is the published image of the updater: the CLI, Helm and
// kubectl.
const updaterImageRepo = "ghcr.io/different-ai/differently-updater"

// Where the updater's pod finds its setup file and credentials.
const (
	updaterSetupDir       = "/etc/differently"
	updaterCredentialsDir = "/var/run/differently/credentials"
	// inClusterContext is the kubectl context the updater writes for its
	// own service account.
	inClusterContext = "in-cluster"
	// updaterSpecAnnotation holds the hash of what apply last installed.
	updaterSpecAnnotation = "differently.dev/updater-spec"
	// updaterSetupAnnotation holds the digest of the setup file apply gave
	// the updater (updaterSetupDigest), which status and update compare
	// with the file to say when the updater's copy is older.
	updaterSetupAnnotation = "differently.dev/updater-setup"
	// updaterGrantsAnnotation holds the hash of the rights apply last gave
	// the updater: its Role, ClusterRole and their bindings.
	updaterGrantsAnnotation = "differently.dev/updater-grants"
)

func updaterName(stack string) string { return stack + "-updater" }

func updaterClusterName(namespace, stack string) string {
	return "differently-updater-" + namespace + "-" + stack
}

// updaterChange is what apply does to a stack's updater.
type updaterChange struct {
	details []string
	apply   func(context.Context) error
}

// readStackUpdater compares the updater a stack's entry asks for with the
// one in its cluster. nil means nothing differs.
func readStackUpdater(ctx context.Context, m *manifest.Manifest, file string, w *stackWork) (*updaterChange, error) {
	entry := m.Stacks[w.name]
	ns := w.dep.Namespace
	there, haveGrants, err := readUpdaterSpec(ctx, w.kube, ns, w.name)
	if err != nil {
		return nil, err
	}
	u := entry.Updates
	if !u.InCluster() {
		why := "updates.auto is off"
		switch {
		case entry.CI != nil:
			why = fmt.Sprintf("the stack is deployed from GitHub Actions in %s (ci)", entry.CI.GitHub)
		case u != nil && u.Auto:
			why = "updates.runner is external"
		}
		change := &updaterChange{}
		var steps []func(context.Context) error
		if there != "" {
			change.details = append(change.details, fmt.Sprintf("updater: removed from the cluster, because %s; its record %s is kept", why, updateStoreName(w.name)))
			steps = append(steps, func(ctx context.Context) error { return removeUpdater(ctx, w.kube, ns, w.name) })
		}
		if w.needs != nil {
			// The identity an earlier apply gave the updater goes with it.
			ident, err := readUpdaterIdentity(ctx, w, false)
			if err != nil {
				return nil, err
			}
			if lines := ident.lines(); len(lines) > 0 {
				change.details = append(change.details, lines...)
				change.details = append(change.details, fmt.Sprintf("updater: its %s identity is removed, because %s", ident.product(), why))
				steps = append(steps, ident.apply)
			}
		}
		if len(steps) == 0 {
			return nil, nil
		}
		change.apply = func(ctx context.Context) error {
			for _, step := range steps {
				if err := step(ctx); err != nil {
					return err
				}
			}
			return nil
		}
		return change, nil
	}
	if why := inClusterRefusal(w); why != "" {
		return nil, inClusterError(why)
	}
	feed := u.Feed
	keys := u.Keys
	if w.desc != nil {
		if feed == "" {
			feed = w.desc.Update.Feed
		}
		if len(keys) == 0 {
			keys = w.desc.Update.Keys
		}
	}
	if feed == "" || len(keys) == 0 {
		return nil, fmt.Errorf("updates.auto: the chart %s publishes no signed update feed (update.feed and update.keys in its %s), and an update without a person needs one. Ask its author for one, or give updates.feed and updates.keys of a feed you trust", w.chartName, chart.DescriptionFile)
	}
	if (u.Cluster == nil || u.Cluster.Image == "") && os.Getenv("DIFFERENTLY_UPDATER_IMAGE") == "" && developmentBuild() {
		return nil, fmt.Errorf("updates.cluster.image: this CLI is a development build (%s), which has no published updater image; give an image built from build/updater.Dockerfile, or set DIFFERENTLY_UPDATER_IMAGE", version.Version)
	}
	// A stack with managed needs: its updater is given an identity on the
	// target's cloud, and what a person's apply made of the needs.
	var ident *updaterIdentity
	var cloud *updaterCloud
	if w.needs != nil {
		if ident, err = readUpdaterIdentity(ctx, w, true); err != nil {
			return nil, err
		}
		if cloud, err = ident.cloud(ctx); err != nil {
			return nil, err
		}
	}
	image, imageNote, err := pinnedUpdaterImage(ctx, u, cloud.name())
	if err != nil {
		return nil, err
	}
	setupDigest, err := updaterSetupDigest(m, file, w.name)
	if err != nil {
		return nil, err
	}
	build := func(cloud *updaterCloud) ([]map[string]any, map[string][]byte, string, error) {
		objects, secretData, err := updaterObjects(m, file, w, image, cloud)
		if err != nil {
			return nil, nil, "", err
		}
		setAnnotation(objects[len(objects)-1], updaterSetupAnnotation, setupDigest)
		spec := specHash(objects)
		setAnnotation(objects[len(objects)-1], updaterSpecAnnotation, spec)
		setAnnotation(objects[len(objects)-1], updaterGrantsAnnotation, specHash(updaterGrants(objects, true)))
		return objects, secretData, spec, nil
	}
	objects, secretData, spec, err := build(cloud)
	if err != nil {
		return nil, err
	}
	// The rights are given again only when they change: making a Role
	// over the whole namespace and a ClusterRole takes rights that a
	// person who may change only the namespace does not hold, and the
	// updater a cluster admin installed once must not stop that person's
	// next apply. diff asks the cluster first, so a refusal stops the
	// stack before anything is deployed. The hash on the CronJob says
	// what apply last gave; updaterGrantsChanged says what was changed or
	// removed in the cluster since. Either one gives the rights again. The
	// ServiceAccount is written at every apply anyway, so it is compared
	// on its own and gives nothing again.
	grants := specHash(updaterGrants(objects, true))
	hashChanged := haveGrants != grants
	var grantLines, accountLines []string
	var rebind []map[string]any
	if there != "" {
		if grantLines, rebind, err = updaterGrantsChanged(ctx, w.kube, updaterGrants(objects, true)); err != nil {
			return nil, err
		}
		if accountLines, _, err = updaterGrantsChanged(ctx, w.kube, updaterGrants(objects, false)); err != nil {
			return nil, err
		}
	}
	grantsChanged := hashChanged || len(grantLines) > 0
	if there == "" || grantsChanged {
		if why := updaterGrantsRefusal(ctx, w.kube, ns, updaterGrants(objects, true)); why != "" {
			return nil, fmt.Errorf("updater: the cluster refuses the rights it is given: %s. %s", why, updaterRightsAdvice(ns))
		}
	}
	haveSecret, err := readSecret(ctx, w.kube, ns, updaterName(w.name))
	if err != nil {
		return nil, err
	}
	credentialsChanged := !sameSecret(haveSecret, secretData)
	identityLines := ident.lines()
	if there == spec && !grantsChanged && !credentialsChanged && len(identityLines) == 0 && len(accountLines) == 0 {
		return nil, nil
	}
	win, _ := updates.ParseWindow(u.Window)
	var details []string
	switch {
	case there == "":
		details = append(details, fmt.Sprintf("updater: a CronJob %s runs differently update in the window (%s) with the image %s, and a role that reaches only the namespace %s",
			updaterName(w.name), win, image, ns))
	case there != spec:
		details = append(details, fmt.Sprintf("updater: its settings changed (window %s, image %s); apply replaces them", win, image))
	}
	if imageNote != "" && there != spec {
		details = append(details, imageNote)
	}
	switch {
	case there != "" && hashChanged && haveGrants == "":
		details = append(details, "updater: apply gives it its rights again (its Role, ClusterRole and their bindings): an earlier apply kept no record of them")
	case there != "" && hashChanged:
		details = append(details, "updater: the rights it is given changed; apply gives them again (its Role, ClusterRole and their bindings)")
	}
	details = append(details, accountLines...)
	details = append(details, grantLines...)
	if credentialsChanged && there != "" {
		details = append(details, fmt.Sprintf("updater: the credentials its setup file references changed; apply writes the Secret %s", updaterName(w.name)))
	}
	if len(identityLines) > 0 {
		details = append(details, ident.summary())
		details = append(details, identityLines...)
	}
	return &updaterChange{details: details, apply: func(ctx context.Context) error {
		if ident != nil {
			if err := ident.apply(ctx); err != nil {
				return err
			}
			// On Azure the identity's client ID exists only now.
			cloud, err := ident.cloud(ctx)
			if err != nil {
				return err
			}
			if objects, secretData, _, err = build(cloud); err != nil {
				return err
			}
		}
		// Kubernetes changes no binding's role in place: kubectl apply
		// refuses one whose roleRef differs, so it is deleted first and
		// made again with the rest.
		for _, o := range rebind {
			if err := deleteBinding(ctx, w.kube, o); err != nil {
				return err
			}
		}
		// The Secret reaches kubectl on its standard input, as every Secret
		// apply writes does.
		secret := secretObject(ns, updaterName(w.name), w.name, secretData)
		apply := objects
		if there != "" && !grantsChanged {
			apply = updaterGrants(objects, false)
		}
		all := append([]map[string]any{secret}, apply...)
		err := kubectlApply(ctx, "install the updater of "+w.name, w.kube, all...)
		if err != nil && rbacRefusal.MatchString(err.Error()) {
			return fmt.Errorf("%w. %s", err, updaterRightsAdvice(ns))
		}
		return err
	}}, nil
}

// updaterRightsAdvice is the way on when the cluster refuses the rights
// the updater is given. Granting a role needs every right it grants: a
// Role over all of the namespace, and a ClusterRole, which a person who
// may change only that namespace cannot make.
func updaterRightsAdvice(ns string) string {
	return fmt.Sprintf("The updater's ClusterRole and ClusterRoleBinding belong to no namespace, and its Role grants everything in %s, so only someone with those rights can create them: a cluster admin applies this stack once, or set updates.runner: external and run differently update --due on a schedule of yours", ns)
}

// updaterGrantKinds are the updater's objects that give it rights.
var updaterGrantKinds = []string{"Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding"}

// updaterGrants are the updater's objects that give it rights (grants
// true), or all the others (grants false), in their order.
func updaterGrants(objects []map[string]any, grants bool) []map[string]any {
	var out []map[string]any
	for _, o := range objects {
		kind, _ := o["kind"].(string)
		if slices.Contains(updaterGrantKinds, kind) == grants {
			out = append(out, o)
		}
	}
	return out
}

// updaterGrantsRefusal asks the cluster whether the kubectl context may
// give the updater its rights, before anything is deployed: a server-side
// dry run of applying them, which the API server authorizes and checks for
// escalation as it would the real one, and writes nothing. In a namespace
// that is not there yet only the ClusterRole and its binding can be tried
// that way, and the Role is asked about with kubectl auth can-i. It is ""
// when the cluster allows it, or answers in a way that says nothing about
// rights: apply then finds out.
func updaterGrantsRefusal(ctx context.Context, kube, ns string, grants []map[string]any) string {
	try := grants
	exists, err := namespaceExists(ctx, kube, ns)
	if err == nil && !exists {
		try = nil
		for _, o := range grants {
			if md, _ := o["metadata"].(map[string]any); md["namespace"] == nil || md["namespace"] == "" {
				try = append(try, o)
			}
		}
		if why := roleRefusal(ctx, kube, ns); why != "" {
			return why
		}
	}
	if len(try) == 0 {
		return ""
	}
	b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": try})
	if err != nil {
		return ""
	}
	data, err := runInstallCommand(ctx, b, "kubectl", "--context", kube, "apply", "--dry-run=server", "-f", "-")
	if err == nil {
		return ""
	}
	return rbacRefusals(string(data))
}

// roleRefusal says whether the kubectl context may make the updater's
// Role in a namespace that is not there yet: create roles and role
// bindings, and grant everything in the namespace, by holding it or by
// the escalate verb. kubectl auth can-i answers no with exit status 1.
func roleRefusal(ctx context.Context, kube, ns string) string {
	can := func(verb, resource string) (yes, known bool) { return kubeCanI(ctx, kube, verb, resource, ns) }
	for _, r := range []string{"roles.rbac.authorization.k8s.io", "rolebindings.rbac.authorization.k8s.io"} {
		if yes, known := can("create", r); known && !yes {
			return fmt.Sprintf("kubectl context %s may not create %s in the namespace %s", kube, strings.Split(r, ".")[0], ns)
		}
	}
	holds, known := can("*", "*")
	escalates, known2 := can("escalate", "roles.rbac.authorization.k8s.io")
	if known && known2 && !holds && !escalates {
		return fmt.Sprintf("kubectl context %s does not hold every right in the namespace %s, which the updater's Role grants, and may not escalate roles there", kube, ns)
	}
	return ""
}

// deleteBinding deletes one of the updater's bindings, so that apply can
// make it again with another role.
func deleteBinding(ctx context.Context, kube string, o map[string]any) error {
	kind, _ := o["kind"].(string)
	md, _ := o["metadata"].(map[string]any)
	name, _ := md["name"].(string)
	args := []string{"--context", kube}
	if ns, _ := md["namespace"].(string); ns != "" {
		args = append(args, "--namespace", ns)
	}
	args = append(args, "delete", "--ignore-not-found", strings.ToLower(kind)+".rbac.authorization.k8s.io/"+name)
	_, err := installExec(ctx, "replace the updater's "+kind+" "+name, nil, "kubectl", args...)
	return err
}

// updaterGrantFields are the updater's objects that give it its rights,
// with the fields of each that must be as apply gives them. The CronJob's
// spec hash says what apply last wrote, not what was changed or deleted in
// the cluster since, and an updater without its rights fails only in its
// Job's log.
var updaterGrantFields = map[string][]string{
	"ServiceAccount":     nil,
	"Role":               {"rules"},
	"RoleBinding":        {"roleRef", "subjects"},
	"ClusterRole":        {"rules"},
	"ClusterRoleBinding": {"roleRef", "subjects"},
}

// updaterGrantsChanged says which of the updater's objects that give it
// its rights are missing from the cluster or differ from what apply gives,
// and which bindings point at another role: those apply deletes and makes
// again. One the kubectl context may not read, such as the ClusterRole for
// a person whose role covers only the namespace, is not compared.
func updaterGrantsChanged(ctx context.Context, kube string, objects []map[string]any) (lines []string, rebind []map[string]any, err error) {
	for _, o := range objects {
		kind, _ := o["kind"].(string)
		fields, ok := updaterGrantFields[kind]
		if !ok {
			continue
		}
		md, _ := o["metadata"].(map[string]any)
		name, _ := md["name"].(string)
		args := []string{"--context", kube}
		if ns, _ := md["namespace"].(string); ns != "" {
			args = append(args, "--namespace", ns)
		}
		args = append(args, "get", strings.ToLower(kind), name, "--ignore-not-found", "-o", "json")
		out, err := toolRun(ctx, "kubectl", args...)
		switch {
		case err != nil && strings.Contains(err.Error(), " is forbidden: "):
			continue
		case err != nil:
			return nil, nil, fmt.Errorf("kubectl could not read the updater's %s %s: %w", kind, name, err)
		case strings.TrimSpace(out) == "":
			lines = append(lines, fmt.Sprintf("updater: its %s %s is missing from the cluster; apply puts it back", kind, name))
			continue
		}
		var have map[string]any
		if err := json.Unmarshal([]byte(out), &have); err != nil {
			return nil, nil, fmt.Errorf("the updater's %s %s: %w", kind, name, err)
		}
		for _, f := range fields {
			if sameJSON(o[f], have[f]) {
				continue
			}
			if f == "roleRef" {
				lines = append(lines, fmt.Sprintf("updater: its %s %s was given another role in the cluster; apply deletes it and makes it again, since Kubernetes changes no binding's role in place", kind, name))
				rebind = append(rebind, o)
			} else {
				lines = append(lines, fmt.Sprintf("updater: the %s of its %s %s were changed in the cluster; apply puts back what it gives", f, kind, name))
			}
			break
		}
	}
	return lines, rebind, nil
}

func inClusterError(why string) error {
	return fmt.Errorf("updates: the updater in the cluster cannot update this stack: %s. Set updates.runner: external, and run differently update --due on a machine that can reach it", why)
}

// updaterIdentity is the identity on the target's cloud that apply gives
// the updater of a stack with managed needs, through the cloud's workload
// identity, and the plan for it. With no Updater in the request, the plan
// removes one an earlier apply made.
type updaterIdentity struct {
	n    *stackNeeds
	req  needs.Request
	plan needs.Plan
}

func readUpdaterIdentity(ctx context.Context, w *stackWork, want bool) (*updaterIdentity, error) {
	n := w.needs
	req := n.req
	if want {
		facts, why, err := workloadFacts(ctx, n, w.dep.Namespace, updaterName(w.name))
		if err != nil {
			return nil, err
		}
		if why != "" {
			return nil, inClusterError(why)
		}
		req.Updater = facts
	}
	plan, err := n.engine.PlanUpdater(ctx, req, needs.PlanOptions{})
	if err != nil {
		return nil, err
	}
	return &updaterIdentity{n: n, req: req, plan: plan}, nil
}

func (i *updaterIdentity) product() string { return needs.IdentityProduct(i.req.Target.Cloud) }

// lines are what diff shows of the identity's plan. One that could not
// look for an identity to remove (Plan.Unchecked) shows nothing, as the
// needs' own plan does: nothing is removed.
func (i *updaterIdentity) lines() []string {
	if i == nil {
		return nil
	}
	var lines []string
	for _, c := range i.plan.Changes {
		lines = append(lines, "updater: "+c.Text())
	}
	return lines
}

// summary says what the identity is for, above its plan's lines.
func (i *updaterIdentity) summary() string {
	return fmt.Sprintf("updater: its service account takes an identity on %s through %s, allowed only to read this stack's needs' state, snapshot their databases and read their passwords; it changes nothing they are",
		i.req.Target.Name, i.product())
}

// apply applies the identity's plan that was shown, and no other.
func (i *updaterIdentity) apply(ctx context.Context) error {
	shown := i.lines()
	if len(i.plan.Changes) == 0 {
		return nil
	}
	plan, err := i.n.engine.PlanUpdater(ctx, i.req, needs.PlanOptions{CreateState: true})
	if err != nil {
		return err
	}
	now := (&updaterIdentity{plan: plan}).lines()
	if !slices.Equal(shown, now) {
		return fmt.Errorf("the plan for the updater's identity changed since it was shown, so nothing was applied. It is now:\n%s\nRun differently diff again and apply what it shows", strings.Join(now, "\n"))
	}
	fmt.Fprintf(stackProgress, "Applying %d change(s) to the updater's identity on %s with %s\n", len(plan.Changes), i.req.Target.Name, plan.Tool.Product)
	if err := i.n.engine.ApplyUpdater(ctx, i.req, plan); err != nil {
		return err
	}
	i.plan = needs.Plan{}
	return nil
}

// updaterCloud is what the updater's objects carry for a stack with
// managed needs: the identity its service account takes and the needs a
// person's apply pinned.
type updaterCloud struct {
	cloud  string
	id     needs.Identity
	pinned []byte
}

func (c *updaterCloud) name() string {
	if c == nil {
		return ""
	}
	return c.cloud
}

func (i *updaterIdentity) cloud(ctx context.Context) (*updaterCloud, error) {
	id, err := i.n.engine.UpdaterIdentity(ctx, i.req)
	if err != nil {
		return nil, err
	}
	p, err := i.n.pin()
	if err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return &updaterCloud{cloud: i.req.Target.Cloud, id: id, pinned: append(b, '\n')}, nil
}

// workloadFacts are what an identity for a Kubernetes service account in
// the stack's cluster is made from, the updater's or the application's: the
// cluster's name on AWS, its workload identity pool on Google Cloud, its
// OIDC issuer on Azure. A cluster that differently cloud apply made has the
// cloud's workload identity on; another is asked of the cloud's CLI, and
// one that has it off gives why the service account cannot have one.
func workloadFacts(ctx context.Context, n *stackNeeds, namespace, serviceAccount string) (*needs.Workload, string, error) {
	u := &needs.Workload{Namespace: namespace, ServiceAccount: serviceAccount}
	t, out, cluster := n.target, n.clusterOut, n.clusterName
	switch t.Cloud {
	case "aws":
		u.Cluster = cluster
		if out != nil && out.AWS != nil {
			// differently cloud apply installs the Pod Identity agent.
			if out.AWS.Cluster.Name != "" {
				u.Cluster = out.AWS.Cluster.Name
			}
			return u, "", nil
		}
		raw, err := toolRun(ctx, "aws", awsArgs(t, "eks", "describe-addon", "--cluster-name", cluster, "--addon-name", "eks-pod-identity-agent", "--query", "addon.status", "--output", "text")...)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "resourcenotfoundexception") {
				return nil, fmt.Sprintf("the EKS cluster %s has no eks-pod-identity-agent add-on, which EKS Pod Identity needs; add it with aws eks create-addon --cluster-name %s --addon-name eks-pod-identity-agent", cluster, cluster), nil
			}
			return nil, "", errors.New(infraAWSProblem(err))
		}
		if status := strings.TrimSpace(raw); status != "ACTIVE" {
			return nil, fmt.Sprintf("the eks-pod-identity-agent add-on of the EKS cluster %s is %s, not ACTIVE", cluster, status), nil
		}
	case "gcp":
		if out != nil && out.GCP != nil && out.GCP.Cluster.WorkloadPool != "" {
			u.Pool = out.GCP.Cluster.WorkloadPool
			return u, "", nil
		}
		raw, err := toolRun(ctx, "gcloud", "container", "clusters", "describe", cluster, "--location="+t.Location, "--project="+t.Account, "--format=value(workloadIdentityConfig.workloadPool)")
		if err != nil {
			return nil, "", fmt.Errorf("gcloud could not read the cluster %s: %s", cluster, toolProblem(err))
		}
		if u.Pool = strings.TrimSpace(raw); u.Pool == "" {
			return nil, fmt.Sprintf("the GKE cluster %s has Workload Identity Federation for GKE off; turn it on with gcloud container clusters update %s --location=%s --workload-pool=%s.svc.id.goog, and its node pools' GKE metadata server with --workload-metadata=GKE_METADATA", cluster, cluster, t.Location, t.Account), nil
		}
	case "azure":
		if out != nil && out.Azure != nil && out.Azure.Cluster.OIDCIssuerURL != "" {
			u.Issuer = out.Azure.Cluster.OIDCIssuerURL
			return u, "", nil
		}
		raw, err := toolRun(ctx, "az", "aks", "show", "--name", cluster, "--resource-group", t.ResourceGroup, "--subscription", t.Account,
			"--query", "{issuer: oidcIssuerProfile.issuerUrl, workloadIdentity: securityProfile.workloadIdentity.enabled}", "--output", "json")
		if err != nil {
			return nil, "", fmt.Errorf("az could not read the cluster %s: %s", cluster, toolProblem(err))
		}
		var shown struct {
			Issuer           string `json:"issuer"`
			WorkloadIdentity bool   `json:"workloadIdentity"`
		}
		if json.Unmarshal([]byte(raw), &shown) != nil || shown.Issuer == "" || !shown.WorkloadIdentity {
			return nil, fmt.Sprintf("the AKS cluster %s has its OIDC issuer or Microsoft Entra Workload ID off; turn them on with az aks update --name %s --resource-group %s --enable-oidc-issuer --enable-workload-identity", cluster, cluster, t.ResourceGroup), nil
		}
		u.Issuer = shown.Issuer
	}
	return u, "", nil
}

// updaterImage is the image the updater runs: the entry's, the
// environment's, or the published one at this CLI's version. A stack with
// managed needs on a cloud gets the published image that also holds that
// cloud's CLI, tagged with the cloud: 0.1.0-aws, 0.1.0-gcp, 0.1.0-azure.
func updaterImage(u *chart.StackUpdates, cloud string) string {
	if u != nil && u.Cluster != nil && u.Cluster.Image != "" {
		return u.Cluster.Image
	}
	if img := os.Getenv("DIFFERENTLY_UPDATER_IMAGE"); img != "" {
		return img
	}
	// Releases are tagged v0.1.0 and their images 0.1.0.
	tag := strings.TrimPrefix(version.Version, "v")
	if cloud != "" {
		tag += "-" + cloud
	}
	return updaterImageRepo + ":" + tag
}

// imageDigest asks an image's registry for the digest of its tag; tests
// replace it.
var imageDigest = func(ctx context.Context, image string) (string, error) {
	return updates.ImageDigest(ctx, nil, image)
}

// pinnedUpdaterImage is the image the CronJob runs, fixed by digest. The
// published image's tag is read from its registry at apply, so the pods
// run what apply saw, and a tag moved later shows in diff as a change. An
// image the entry names is used as written: the CLI may not reach a
// private mirror, so a tag there is pinned by whoever writes it, and the
// note says so.
func pinnedUpdaterImage(ctx context.Context, u *chart.StackUpdates, cloud string) (image, note string, err error) {
	image = updaterImage(u, cloud)
	if strings.Contains(image, "@sha256:") {
		return image, "", nil
	}
	if (u != nil && u.Cluster != nil && u.Cluster.Image != "") || os.Getenv("DIFFERENTLY_UPDATER_IMAGE") != "" {
		return image, fmt.Sprintf("updater: the image %s is fixed by tag only, and a registry lets a tag be moved to other code; write it as repository@sha256:… to pin it", image), nil
	}
	d, err := imageDigest(ctx, image)
	if err != nil {
		return "", "", fmt.Errorf("updates: could not read the digest of the updater image %s, which pins what the CronJob runs: %v. Set updates.cluster.image to that image by digest (repository@sha256:…), or to a copy in a registry you run", image, err)
	}
	return image + "@" + d, "", nil
}

// developmentBuild says whether this CLI has no published updater image.
func developmentBuild() bool {
	return strings.Contains(version.Version, "dev")
}

// readUpdaterSpec is what the updater's CronJob says apply last
// installed: the hash of all its objects, and of the rights it was given.
func readUpdaterSpec(ctx context.Context, kube, namespace, stack string) (spec, grants string, err error) {
	out, err := toolRun(ctx, "kubectl", "--context", kube, "--namespace", namespace, "get", "cronjob", updaterName(stack), "--ignore-not-found", "-o", "json")
	if err != nil {
		return "", "", fmt.Errorf("kubectl could not read the CronJob %s: %w", updaterName(stack), err)
	}
	if strings.TrimSpace(out) == "" {
		return "", "", nil
	}
	var cj struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &cj); err != nil {
		return "", "", fmt.Errorf("the CronJob %s: %w", updaterName(stack), err)
	}
	spec = cj.Metadata.Annotations[updaterSpecAnnotation]
	if spec == "" {
		// A CronJob of that name that apply did not install: say so rather
		// than replace it.
		return "", "", fmt.Errorf("the namespace %s has a CronJob %s that differently apply did not install; rename it or remove it before turning on the updater", namespace, updaterName(stack))
	}
	return spec, cj.Metadata.Annotations[updaterGrantsAnnotation], nil
}

func removeUpdater(ctx context.Context, kube, namespace, stack string) error {
	name := updaterName(stack)
	if _, err := installExec(ctx, "remove the updater of "+stack, nil, "kubectl", "--context", kube, "--namespace", namespace,
		"delete", "cronjob,configmap,secret,rolebinding,role,serviceaccount", name, "--ignore-not-found"); err != nil {
		return err
	}
	_, err := installExec(ctx, "remove the updater's cluster role of "+stack, nil, "kubectl", "--context", kube,
		"delete", "clusterrolebinding,clusterrole", updaterClusterName(namespace, stack), "--ignore-not-found")
	return err
}

func specHash(objects []map[string]any) string {
	b, _ := json.Marshal(objects)
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum[:12])
}

func setAnnotation(object map[string]any, key, value string) {
	meta := object["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	if ann == nil {
		ann = map[string]any{}
	}
	ann[key] = value
	meta["annotations"] = ann
}

func sameSecret(have map[string][]byte, want map[string][]byte) bool {
	if len(have) != len(want) {
		return false
	}
	for k, v := range want {
		if !bytes.Equal(have[k], v) {
			return false
		}
	}
	return true
}

// updaterSetup is the setup file the updater reads in the cluster: this one
// stack, on the cluster it runs in, its credential references pointing at
// the updater's Secret, and the files it names beside it. It returns the
// ConfigMap's data and the Secret's.
func updaterSetup(m *manifest.Manifest, file, name string) (map[string]string, map[string][]byte, error) {
	return updaterSetupWith(m, file, name, readCredential)
}

// updaterSetupDigest is a digest of the setup file the updater of a stack
// is given from this file: the entry and the files it names, never a
// credential's value, which is read from where it is referenced.
func updaterSetupDigest(m *manifest.Manifest, file, name string) (string, error) {
	files, _, err := updaterSetupWith(m, file, name, func(string) (string, error) { return "", nil })
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(files)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum[:12]), nil
}

// updaterCopyOlder says whether the updater of a stack in its cluster was
// given a setup file older than this one: apply recorded the digest of
// the copy, and a later change to the entry, or to a file it names, is
// not in the cluster until the next apply. False when there is no updater
// or it records no digest.
func updaterCopyOlder(ctx context.Context, m *manifest.Manifest, file, name string, at stackPlace) (bool, error) {
	if !m.Stacks[name].Updates.InCluster() || at.Kube == "" {
		return false, nil
	}
	out, err := toolRun(ctx, "kubectl", "--context", at.Kube, "--namespace", at.Namespace, "get", "cronjob", updaterName(name), "--ignore-not-found", "-o", "json")
	if err != nil || strings.TrimSpace(out) == "" {
		return false, err
	}
	var cj struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &cj); err != nil {
		return false, fmt.Errorf("the CronJob %s: %w", updaterName(name), err)
	}
	have := cj.Metadata.Annotations[updaterSetupAnnotation]
	if have == "" {
		return false, nil
	}
	want, err := updaterSetupDigest(m, file, name)
	if err != nil {
		return false, err
	}
	return have != want, nil
}

// updaterCopyWords says the updater's copy is older, and what refreshes it.
func updaterCopyWords(name string) string {
	return fmt.Sprintf("the updater's copy of the setup file is older than the file: it keeps the copy the last differently apply gave it, and reads none of the changes since. differently apply --stack %s refreshes it", name)
}

func updaterSetupWith(m *manifest.Manifest, file, name string, readCredential func(string) (string, error)) (map[string]string, map[string][]byte, error) {
	entry := m.Stacks[name]
	root := filepath.Dir(manifest.RootFile(file))
	entry.Target, entry.Context = "", inClusterContext
	if entry.Updates != nil {
		u := *entry.Updates
		u.Cluster = nil
		entry.Updates = &u
	}
	// The entry is a copy, and its slices are not: they are the file's.
	entry.Files = append([]string(nil), entry.Files...)
	files := map[string]string{}
	secret := map[string][]byte{}
	n := 0
	credential := func(field, ref string) (string, error) {
		if ref == "" {
			return "", nil
		}
		if !chart.IsReference(ref) || strings.HasPrefix(ref, "secret:") {
			return "", fmt.Errorf("%s: the updater in the cluster is given credential references as env:NAME or file:/path", field)
		}
		v, err := readCredential(ref)
		if err != nil {
			return "", fmt.Errorf("%s: %w", field, err)
		}
		key := fmt.Sprintf("credential-%d", n)
		n++
		secret[key] = []byte(v)
		return "file:" + updaterCredentialsDir + "/" + key, nil
	}
	var err error
	if entry.Registry != nil {
		r := *entry.Registry
		if r.Username, err = credential("registry.username", r.Username); err != nil {
			return nil, nil, err
		}
		if r.Password, err = credential("registry.password", r.Password); err != nil {
			return nil, nil, err
		}
		entry.Registry = &r
	}
	if len(entry.Secrets) > 0 {
		out := map[string]string{}
		for _, k := range sortedKeysOf(entry.Secrets) {
			if out[k], err = credential("secrets."+k, entry.Secrets[k]); err != nil {
				return nil, nil, err
			}
		}
		entry.Secrets = out
	}
	if len(entry.Needs) > 0 {
		out := map[string]chart.StackNeed{}
		for _, k := range sortedKeysOf(entry.Needs) {
			need := entry.Needs[k]
			if need.Bucket != nil {
				return nil, nil, fmt.Errorf("needs.%s: the updater in the cluster cannot be given your own bucket yet", k)
			}
			if need.Existing, err = credential("needs."+k+".existing", need.Existing); err != nil {
				return nil, nil, err
			}
			out[k] = need
		}
		entry.Needs = out
	}
	for i, f := range entry.Files {
		b, err := os.ReadFile(beside(root, f))
		if err != nil {
			return nil, nil, fmt.Errorf("files: %w", err)
		}
		key := fmt.Sprintf("values-%d.yaml", i)
		files[key] = string(b)
		entry.Files[i] = key
	}
	if entry.Description != "" {
		b, err := os.ReadFile(beside(root, entry.Description))
		if err != nil {
			return nil, nil, fmt.Errorf("description: %w", err)
		}
		files["description.yaml"] = string(b)
		entry.Description = "description.yaml"
	}
	doc := map[string]any{"version": 2, "stacks": map[string]any{name: entry}}
	if m.Installation != "" {
		doc["installation"] = m.Installation
	}
	b, err := yaml.Marshal(doc)
	if err != nil {
		return nil, nil, err
	}
	files["differently.yaml"] = "# Written by differently apply for the updater of " + name + ". Edit the setup file it came from instead.\n" + string(b)
	return files, secret, nil
}

// updaterObjects are the updater's objects, the CronJob last, and the
// Secret's data apart, which is never part of the hash.
//
// A stack with managed needs has cloud set: its service account takes the
// identity on the target's cloud, and its setup file has the needs a
// person's apply pinned beside it.
func updaterObjects(m *manifest.Manifest, file string, w *stackWork, image string, cloud *updaterCloud) ([]map[string]any, map[string][]byte, error) {
	entry := m.Stacks[w.name]
	u := entry.Updates
	setup, secretData, err := updaterSetup(m, file, w.name)
	if err != nil {
		return nil, nil, err
	}
	win, err := updates.ParseWindow(u.Window)
	if err != nil {
		return nil, nil, err
	}
	ns, name := w.dep.Namespace, updaterName(w.name)
	clusterName := updaterClusterName(ns, w.name)
	labels := map[string]any{"app.kubernetes.io/managed-by": "differently", "app.kubernetes.io/component": "updater", "differently.dev/stack": w.name}
	meta := func(n string, namespaced bool) map[string]any {
		md := map[string]any{"name": n, "labels": labels}
		if namespaced {
			md["namespace"] = ns
		}
		return md
	}
	sa := map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": meta(name, true)}
	ann := map[string]any{}
	if u.Cluster != nil && u.Cluster.ServiceAccount != nil {
		for k, v := range u.Cluster.ServiceAccount.Annotations {
			ann[k] = v
		}
	}
	podLabels := map[string]any{}
	for k, v := range labels {
		podLabels[k] = v
	}
	if cloud != nil {
		// The identity apply made wins over an annotation the entry gives.
		for k, v := range cloud.id.Annotations {
			ann[k] = v
		}
		for k, v := range cloud.id.PodLabels {
			podLabels[k] = v
		}
		setup[updaterNeedsFile] = string(cloud.pinned)
	}
	if len(ann) > 0 {
		sa["metadata"].(map[string]any)["annotations"] = ann
	}
	subject := []any{map[string]any{"kind": "ServiceAccount", "name": name, "namespace": ns}}
	role := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": meta(name, true),
		// Helm upgrades whatever the chart holds in the namespace.
		"rules": []any{map[string]any{"apiGroups": []any{"*"}, "resources": []any{"*"}, "verbs": []any{"*"}}}}
	binding := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": meta(name, true),
		"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name}, "subjects": subject}
	clusterRole := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": meta(clusterName, false),
		"rules": []any{
			// Read only: apply leaves a namespace that is there as it is.
			map[string]any{"apiGroups": []any{""}, "resources": []any{"namespaces"}, "resourceNames": []any{ns}, "verbs": []any{"get"}},
			map[string]any{"apiGroups": []any{"networking.k8s.io"}, "resources": []any{"ingressclasses"}, "verbs": []any{"get", "list"}},
			map[string]any{"apiGroups": []any{"storage.k8s.io"}, "resources": []any{"storageclasses"}, "verbs": []any{"get", "list"}},
		}}
	clusterBinding := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": meta(clusterName, false),
		"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": clusterName}, "subjects": subject}
	data := map[string]any{}
	keys := make([]string, 0, len(setup))
	for k := range setup {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		data[k] = setup[k]
	}
	cm := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(name, true), "data": data}

	schedule, tz := win.Cron()
	windowSeconds := win.Hours * 3600
	resources := map[string]any{"requests": map[string]any{"cpu": "50m", "memory": "128Mi"}, "limits": map[string]any{"memory": "512Mi"}}
	pod := map[string]any{
		"serviceAccountName": name,
		"restartPolicy":      "Never",
		"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
			"seccompProfile": map[string]any{"type": "RuntimeDefault"}},
		"volumes": []any{
			map[string]any{"name": "setup", "configMap": map[string]any{"name": name}},
			map[string]any{"name": "credentials", "secret": map[string]any{"secretName": name, "defaultMode": 0o440}},
			map[string]any{"name": "tmp", "emptyDir": map[string]any{}},
		},
	}
	if u.Cluster != nil {
		if len(u.Cluster.Resources) > 0 {
			resources = u.Cluster.Resources
		}
		if len(u.Cluster.NodeSelector) > 0 {
			sel := map[string]any{}
			for k, v := range u.Cluster.NodeSelector {
				sel[k] = v
			}
			pod["nodeSelector"] = sel
		}
		if len(u.Cluster.Tolerations) > 0 {
			var tol []any
			for _, t := range u.Cluster.Tolerations {
				tol = append(tol, t)
			}
			pod["tolerations"] = tol
		}
	}
	pod["containers"] = []any{map[string]any{
		"name":  "updater",
		"image": image,
		"args":  []any{"update", "--due", "--in-cluster", "-f", updaterSetupDir + "/differently.yaml"},
		"env": []any{
			map[string]any{"name": "HOME", "value": "/tmp/home"},
			map[string]any{"name": "DIFFERENTLY_HOME", "value": "/tmp/differently"},
			map[string]any{"name": "KUBECONFIG", "value": "/tmp/home/.kube/config"},
			map[string]any{"name": "DIFFERENTLY_UPDATER", "value": chart.RunnerCluster},
		},
		"resources": resources,
		"securityContext": map[string]any{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
			"capabilities": map[string]any{"drop": []any{"ALL"}}},
		"volumeMounts": []any{
			map[string]any{"name": "setup", "mountPath": updaterSetupDir, "readOnly": true},
			map[string]any{"name": "credentials", "mountPath": updaterCredentialsDir, "readOnly": true},
			map[string]any{"name": "tmp", "mountPath": "/tmp"},
		},
	}}
	cron := map[string]any{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": meta(name, true), "spec": map[string]any{
		"schedule":                   schedule,
		"timeZone":                   tz,
		"concurrencyPolicy":          "Forbid",
		"startingDeadlineSeconds":    max(300, windowSeconds/2),
		"successfulJobsHistoryLimit": 3,
		"failedJobsHistoryLimit":     3,
		"jobTemplate": map[string]any{"spec": map[string]any{
			"backoffLimit": 0,
			// An update that starts at the end of the window may finish
			// after it.
			"activeDeadlineSeconds":   windowSeconds + 3600,
			"ttlSecondsAfterFinished": 7 * 24 * 3600,
			"template":                map[string]any{"metadata": map[string]any{"labels": podLabels}, "spec": pod},
		}},
	}}
	return []map[string]any{sa, role, binding, clusterRole, clusterBinding, cm, cron}, secretData, nil
}

// writeInClusterKubeconfig gives kubectl and Helm a context for the pod's
// own service account, so the updater runs the same steps as the CLI.
func writeInClusterKubeconfig() error {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return errors.New("--in-cluster: KUBERNETES_SERVICE_HOST is not set, so this is not a pod in a cluster")
	}
	path := os.Getenv("KUBECONFIG")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, ".kube", "config")
	}
	const sa = "/var/run/secrets/kubernetes.io/serviceaccount"
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	config := map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": inClusterContext,
		"clusters": []any{map[string]any{"name": inClusterContext, "cluster": map[string]any{
			"server": "https://" + host + ":" + port, "certificate-authority": sa + "/ca.crt"}}},
		"users": []any{map[string]any{"name": "updater", "user": map[string]any{"tokenFile": sa + "/token"}}},
		"contexts": []any{map[string]any{"name": inClusterContext, "context": map[string]any{
			"cluster": inClusterContext, "user": "updater"}}},
	}
	b, err := yaml.Marshal(config)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// signInWithWorkloadIdentity signs the Azure CLI in with the token
// Microsoft Entra Workload ID projects into the updater's pod. The AWS CLI
// finds EKS Pod Identity's credentials, and gcloud the GKE metadata server,
// without one. The token is passed to az alone and never shown.
func signInWithWorkloadIdentity(ctx context.Context) error {
	file := os.Getenv("AZURE_FEDERATED_TOKEN_FILE")
	if file == "" {
		return nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("Microsoft Entra Workload ID gave the pod no token it can read: %w", err)
	}
	token := strings.TrimSpace(string(b))
	client, tenant := os.Getenv("AZURE_CLIENT_ID"), os.Getenv("AZURE_TENANT_ID")
	if token == "" || client == "" || tenant == "" {
		return errors.New("Microsoft Entra Workload ID gave the pod a token without AZURE_CLIENT_ID and AZURE_TENANT_ID")
	}
	if _, err := toolRun(ctx, "az", "login", "--service-principal", "--username", client, "--tenant", tenant,
		"--federated-token", token, "--allow-no-subscriptions", "--output", "none"); err != nil {
		return fmt.Errorf("az could not sign in with the pod's Microsoft Entra Workload ID: %s", toolProblem(errors.New(strings.ReplaceAll(err.Error(), token, "…"))))
	}
	return nil
}
