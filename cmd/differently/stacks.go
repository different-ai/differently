package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
)

// A stack is an application deployed from its Helm chart onto a target's
// cluster (the setup file's `stacks`). differently diff compares each one
// with its cluster; differently apply writes its Secret and runs Helm.
//
// Helm runs the containers and the chart's migration hook. Differently
// adds what the chart cannot do alone: where each need's connection comes
// from, the generated secrets, and the order of the steps. Secret values
// reach kubectl on its standard input and are never in an argument, a
// file or a line of output.

var (
	// chartRender renders a chart for the contract check.
	chartRender chart.Renderer = chart.Helm
	// chartCheck checks a chart against the contract. Practice mode, which
	// runs no Helm, replaces it.
	chartCheck = chart.Check
	// stackProgress is where apply says what it is doing to a cluster.
	stackProgress io.Writer = os.Stderr
)

// stackWork is one stack, read and compared with its cluster.
type stackWork struct {
	name     string
	stack    chart.Stack
	dep      *chart.Deployment
	chartDir string
	// chartName is the chart's name in its Chart.yaml.
	chartName string
	// chartVersion is the version in the chart's own Chart.yaml.
	chartVersion string
	kube         string
	files        []string
	// installed is the chart version running now, "" when there is none.
	installed string
	// newSecrets are the parts' Secrets the installed release never read:
	// their keys are made, not lost.
	newSecrets    map[string]bool
	sourceChanged bool
	// needs is the stack's managed needs, nil when it has none.
	needs *stackNeeds
	// sandboxes is the stack's sandboxes needs, nil when it has none and
	// had none.
	sandboxes *stackSandboxes
	edges     map[string]stackEdge
	// desc is the chart's description.
	desc *chart.Description
	// digest is the sha256 the chart archive was checked against, from a
	// signed update feed; "" when none was.
	digest string
	// versionLine says how a version range was resolved, "" for an exact
	// version.
	versionLine string
	// taggedImages is the chart check's note on images fixed by tag only,
	// which a feed's signature does not cover; "" when all are by digest.
	taggedImages string
	// report is the chart's check against the contract, with where it can
	// run.
	report *chart.Report

	// platform is where the stack runs, chosen by choice's rule, and at is
	// where on it. kube is at.Kube, on a cluster.
	platform stackPlatform
	choice   platform.Choice
	at       stackPlace
	// m, file and root are the setup file the stack is in, and srv the
	// control plane, which only a sandboxes need asks.
	m    *manifest.Manifest
	file string
	root string
	srv  *stackServer
}

// stackPin deploys a stack at one version instead of the one its entry
// resolves to: the updater's choice, checked against the feed's digest.
type stackPin struct {
	version string
	digest  string
}

// errUpdateFrom is a version that does not take updates from the one
// installed.
type errUpdateFrom struct{ installed, oldest string }

func (e errUpdateFrom) Error() string {
	return fmt.Sprintf("version %s is installed and this chart takes updates from %s on: update to %s first", e.installed, e.oldest, e.oldest)
}

// planStacks compares every stack in the file with its cluster. A stack
// that cannot be deployed as written is blocked, with the reason, like any
// other item apply cannot make match.
//
// srv is the control plane, which is asked only for a stack that has a
// sandboxes need: a stack without one is planned and deployed with no
// server at all.
func planStacks(ctx context.Context, m *manifest.Manifest, file string, srv *stackServer) []planned {
	var items []planned
	for _, name := range manifest.Names(m.Stacks) {
		item := planned{Kind: "stack", Name: name}
		w, details, err := readStack(ctx, m, file, name, srv)
		if err == nil {
			item.RunsOn = &w.choice
			var egress *stackEgressChange
			egress, err = readStackEgress(ctx, w)
			if egress != nil {
				item.Details = append(item.Details, egress.details...)
				item.steps = append(item.steps, step{run: egress.apply})
			}
		}
		if err != nil {
			item.Action, item.Details = actBlocked, strings.Split(err.Error(), "\n")
			item.steps = nil
		} else {
			if details != nil {
				if w.versionLine != "" {
					item.Details = append(item.Details, w.versionLine)
				}
				item.Details = append(item.Details, details...)
				entry := m.Stacks[name]
				item.steps = append(item.steps, step{run: func(ctx context.Context) error {
					if err := w.platform.Apply(ctx, w); err != nil {
						return err
					}
					if wantsRecord(entry, w) && w.onCluster() {
						return recordApplied(ctx, w)
					}
					return nil
				}})
			}
			if details == nil && w.installed != "" && w.onCluster() {
				// Nothing to deploy, but the record of what the installed
				// version trusts and asks may be missing or out of date.
				record, rerr := readStackRecord(ctx, w, m.Stacks[name])
				if rerr != nil {
					item.Action, item.Details, item.steps = actBlocked, []string{rerr.Error()}, nil
					items = append(items, item)
					continue
				}
				if record != nil {
					item.Details = append(item.Details, record.details...)
					item.steps = append(item.steps, step{run: record.apply})
				}
			}
			// The record of updates and the updater are kept in the cluster.
			var updater *updaterChange
			var uerr error
			if w.onCluster() {
				updater, uerr = readStackUpdater(ctx, m, file, w)
			}
			if uerr != nil {
				item.Action, item.Details, item.steps = actBlocked, strings.Split(uerr.Error(), "\n"), nil
				items = append(items, item)
				continue
			}
			if updater != nil {
				item.Details = append(item.Details, updater.details...)
				item.steps = append(item.steps, step{run: updater.apply})
			}
			if len(item.steps) == 0 {
				continue
			}
			item.Action = actCreate
			if w.installed != "" {
				item.Action = actChange
			}
		}
		items = append(items, item)
	}
	return items
}

// readStack works out what deploying one stack takes and what differs from
// the cluster. It returns nil details when nothing does. An error is why
// the stack cannot be deployed; it may hold several lines.
func readStack(ctx context.Context, m *manifest.Manifest, file, name string, srv *stackServer) (*stackWork, []string, error) {
	return readStackAt(ctx, m, file, name, srv, nil)
}

// readStackAt is readStack at a pinned version, or at the version the
// entry resolves to when pin is nil.
func readStackAt(ctx context.Context, m *manifest.Manifest, file, name string, srv *stackServer, pin *stackPin) (*stackWork, []string, error) {
	if _, err := toolLook("helm"); err != nil {
		return nil, nil, fmt.Errorf("%s is not installed, and deploying a stack needs it", "helm")
	}
	// Where it runs (docs/stacks/platforms.md). The rules read a chart only
	// when the target's container service is built.
	choice := chooseStackPlatform(m, name, func(stack string) (*stackWork, error) {
		return readStackChart(ctx, m, file, stack, nil, nil, nil)
	})
	p, err := stackPlatformFor(choice)
	if err != nil {
		return nil, nil, err
	}
	for _, tool := range p.Tools() {
		if _, err := toolLook(tool); err != nil {
			return nil, nil, fmt.Errorf("%s is not installed, and deploying a stack needs it", tool)
		}
	}
	if why := onlyOnACluster(m.Stacks[name]); why != "" && p.Name() != platform.Cluster {
		return nil, nil, fmt.Errorf("the stack runs on %s (%s), and %s: on %s that is not built yet. %s says how each platform is being built",
			p.Name().Title(), choice.Why, why, p.Name().Title(), platform.Design)
	}
	var at *stackPlace
	locate := func() (stackPlace, error) {
		if at == nil {
			a, err := p.Locate(ctx, m, name, m.Stacks[name])
			if err != nil {
				return stackPlace{}, err
			}
			at = &a
		}
		return *at, nil
	}
	w, err := readStackChart(ctx, m, file, name, pin, p, locate)
	if err != nil {
		return nil, nil, err
	}
	w.platform, w.choice, w.srv = p, choice, srv
	if fit := w.report.Fit(p.Name()); p.Name() != platform.Cluster && !fit.Runs {
		lines := []string{fmt.Sprintf("the chart %s %s cannot run on %s (%s), so this stack cannot run there:", w.chartName, w.chartVersion, p.Name().Title(), choice.Why)}
		for _, why := range fit.Reasons {
			lines = append(lines, "- "+why)
		}
		return nil, nil, errors.New(strings.Join(lines, "\n"))
	}
	if w.at, err = locate(); err != nil {
		return nil, nil, err
	}
	w.kube = w.at.Kube
	details, err := p.Diff(ctx, w)
	if err != nil {
		return nil, nil, err
	}
	return w, details, nil
}

// onlyOnACluster is what a stack asks that only a cluster keeps in this
// build, "" when it asks none of it.
func onlyOnACluster(s chart.Stack) string {
	switch {
	case s.Egress != nil:
		return "its egress is kept by a NetworkPolicy, which only a cluster has"
	case chart.IsRange(s.Version) || s.Updates != nil:
		return "its updates keep their record and their runner in the cluster"
	}
	return ""
}

// onCluster says whether the stack runs on a Kubernetes cluster.
func (w *stackWork) onCluster() bool {
	return w.platform == nil || w.platform.Name() == platform.Cluster
}

// readStackChart reads a stack's chart: its version, its check against the
// contract, its description and the deployment it plans, which nothing
// about where the stack runs changes. p and locate resolve a version
// range against what is installed; without them a range is refused.
func readStackChart(ctx context.Context, m *manifest.Manifest, file, name string, pin *stackPin, p stackPlatform, locate func() (stackPlace, error)) (*stackWork, error) {
	s := m.Stacks[name]
	w := &stackWork{name: name, stack: s, m: m, file: file}
	root := filepath.Dir(manifest.RootFile(file))
	w.root = root
	var err error
	switch {
	case pin != nil:
		s.Version, w.digest = pin.version, pin.digest
	case chart.IsRange(s.Version) && p == nil:
		return nil, fmt.Errorf("version %s is a range, which is resolved against what is installed where the stack runs", s.Version)
	case chart.IsRange(s.Version):
		if s.Version, w.digest, w.versionLine, err = resolveStackRange(ctx, m, name, s, p, locate); err != nil {
			return nil, err
		}
	}
	w.stack = s
	if w.digest != "" {
		w.chartDir, err = stackChartVerified(ctx, file, name, s, w.digest)
	} else {
		w.chartDir, err = stackChart(ctx, file, root, name, s)
	}
	if err != nil {
		return nil, err
	}

	// The chart must meet the contract before anything is deployed from it.
	description := ""
	if s.Description != "" {
		description = beside(root, s.Description)
	}
	report, err := chartCheck(ctx, chart.Options{Dir: w.chartDir, Description: description, Render: chartRender})
	if err != nil {
		return nil, err
	}
	w.report = report
	w.chartName, w.chartVersion = report.Chart, report.Version
	for _, it := range report.Items {
		if it.Number == 5 && len(it.Notes) > 0 {
			w.taggedImages = it.Notes[0]
		}
	}
	if !report.Met {
		again := "differently chart check " + w.chartDir
		if description != "" {
			again += " --description " + description
		}
		lines := []string{fmt.Sprintf("the chart %s %s does not meet the chart contract (%s):", report.Chart, report.Version, again)}
		for _, it := range report.Items {
			for _, p := range it.Problems {
				lines = append(lines, fmt.Sprintf("%d. %s: %s", it.Number, it.Title, p))
			}
			if it.Status == chart.NotChecked {
				lines = append(lines, fmt.Sprintf("%d. %s: not checked, %s", it.Number, it.Title, it.Summary))
			}
		}
		return nil, errors.New(strings.Join(lines, "\n"))
	}
	b, err := os.ReadFile(report.Description)
	if err != nil {
		return nil, err
	}
	d, err := chart.Parse(b)
	if err != nil {
		return nil, err
	}
	w.desc = d
	if w.digest != "" && strings.TrimPrefix(w.chartVersion, "v") != strings.TrimPrefix(s.Version, "v") {
		return nil, fmt.Errorf("the chart signed as %s says it is version %s in its Chart.yaml, so it is not the release the feed describes", s.Version, w.chartVersion)
	}

	w.dep = d.Plan(name, s)
	var problems []string
	if problems, w.files = stackProblems(w.dep, s, root); len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "\n"))
	}
	return w, nil
}

// Diff is what readStack does on a cluster once it has the chart: the way
// in, the needs, the pull Secret, the release and the Secrets as the
// cluster has them, and every difference from what applying would give.
func (clusterPlatform) Diff(ctx context.Context, w *stackWork) ([]string, error) {
	m, file, name, s, root, srv, d, where := w.m, w.file, w.name, w.stack, w.root, w.srv, w.desc, w.at.Where
	var err error

	// The way in: the application's Ingress names an IngressClass, and a
	// cluster without it would leave the application installed and
	// unreachable.
	if class := w.dep.IngressClass; class != "" {
		out, err := toolRun(ctx, "kubectl", "--context", w.kube, "get", "ingressclass", class, "--ignore-not-found", "-o", "name")
		if err != nil {
			return nil, fmt.Errorf("kubectl could not read the cluster's ingress classes: %w", err)
		}
		if strings.TrimSpace(out) == "" {
			return nil, fmt.Errorf("the cluster has no IngressClass %s, so nothing would route %s to the application. differently cloud apply installs the ingress controller and the certificate issuer on a target's cluster; for a cluster with its own, name them in the stack: ingress: {class: NAME, issuer: NAME}",
				class, strings.Join(w.dep.Hosts, ", "))
		}
	}

	// What the cloud's own services would have to create or change.
	if w.needs, err = readNeeds(ctx, m, file, name, w.chartVersion, w.dep, s); err != nil {
		return nil, fmt.Errorf("needs: %w", err)
	}
	needLines, refused := w.needs.details()
	if refused != nil {
		return nil, refused
	}

	edgeLines, err := w.readEdges(ctx, m.Installation, root)
	if err != nil {
		return nil, err
	}
	needLines = append(needLines, edgeLines...)

	// The image pull Secret: shown as made or changed, never its content.
	if name := w.dep.PullSecret; name != "" {
		_, config, err := pullSecret(w.dep.Namespace, w.name, s)
		if err != nil {
			return nil, err
		}
		there, err := readSecret(ctx, w.kube, w.dep.Namespace, name)
		if err != nil {
			return nil, err
		}
		switch {
		case there == nil:
			needLines = append([]string{fmt.Sprintf("image pull Secret %s: made for %s from registry.username and registry.password", name, s.RegistryHost())}, needLines...)
		case !bytes.Equal(there[".dockerconfigjson"], config):
			needLines = append([]string{fmt.Sprintf("image pull Secret %s: the sign-in to %s changed", name, s.RegistryHost())}, needLines...)
		}
	}

	// The application's service account, and the stack identity it takes:
	// shown when it is made or comes to take it.
	if sa := w.dep.ServiceAccount; sa != "" {
		_, id, err := w.serviceAccount()
		if err != nil {
			return nil, err
		}
		there, found, err := readServiceAccount(ctx, w.kube, w.dep.Namespace, sa)
		if err != nil {
			return nil, err
		}
		takes := ""
		switch {
		case id != nil:
			takes = fmt.Sprintf(", taking the stack identity %s through %s, which its needs are granted to", id.Name, id.Product)
		case w.needs != nil && w.needs.unfederated != "":
			takes = ", not taking the stack identity: " + w.needs.unfederated
		}
		switch {
		case !found:
			needLines = append(needLines, "service account "+sa+": made for the application"+takes)
		case id != nil && !holds(there, id.Annotations):
			needLines = append(needLines, "service account "+sa+": comes to take the stack identity"+takes)
		}
	}

	// What is there now.
	release, err := helmRelease(ctx, w.kube, w.dep.Namespace, name, w.chartName)
	if err != nil {
		return nil, err
	}
	// Every Secret the chart reads, as the cluster has it, with the record
	// of the keys generated in it. The main one also records which key
	// each sandboxes need was given.
	have := map[string]map[string][]byte{}
	made := map[string][]string{}
	var annotations map[string]string
	for i, secret := range w.dep.AllSecrets() {
		data, notes, err := readSecretObject(ctx, w.kube, w.dep.Namespace, secret.Name)
		if err != nil {
			return nil, err
		}
		have[secret.Name] = data
		made[secret.Name] = madeKeys(notes)
		if i == 0 {
			annotations = notes
		}
	}
	if w.sandboxes, err = readSandboxes(ctx, srv, w, have, annotations); err != nil {
		return nil, err
	}
	want, pending, err := w.staticValues()
	if err != nil {
		return nil, err
	}

	if release == nil {
		return append(append(w.describe(where, want, pending), needLines...), w.sandboxes.changes(false)...), nil
	}
	if release.status != "deployed" && release.status != "failed" {
		return nil, fmt.Errorf("Helm says the release is %s: another install or update of it has not finished. helm status %s --kube-context %s -n %s shows it; if nothing is running, helm rollback %s --kube-context %s -n %s ends it",
			release.status, name, w.kube, w.dep.Namespace, name, w.kube, w.dep.Namespace)
	}
	w.installed = release.version
	if w.installed == "" {
		// The first install failed: nothing of the application runs.
		return append(append(append(w.describe(where, want, pending), needLines...), w.sandboxes.changes(false)...), fmt.Sprintf("the last install, of %s, failed: applying tries again", release.attempt)), nil
	}
	now, err := releaseValues(ctx, w.kube, w.dep.Namespace, name)
	if err != nil {
		return nil, err
	}
	// A key the chart says must never be replaced, and that is gone: a new
	// value would start the services on data they can no longer read.
	for i, secret := range w.dep.AllSecrets() {
		if i > 0 && have[secret.Name] == nil && !namedBy(now, w.dep, secret.Name) {
			// A part's Secret the installed release never read, because the
			// part is new: its keys are made, not lost.
			if w.newSecrets == nil {
				w.newSecrets = map[string]bool{}
			}
			w.newSecrets[secret.Name] = true
			continue
		}
		lost := chart.Lost(secret.Keys, have[secret.Name], made[secret.Name])
		if len(lost) == 0 {
			continue
		}
		what := fmt.Sprintf("the Secret %s no longer holds %s", secret.Name, strings.Join(lost, ", "))
		if have[secret.Name] == nil {
			what = fmt.Sprintf("the Secret %s is gone, and with it %s", secret.Name, strings.Join(lost, ", "))
		}
		return nil, fmt.Errorf("%s is installed and %s. The chart says a new value loses what the old one protects (rotate: never), so differently apply does not make another. Put the old value back from a backup of the Secret (kubectl --context %s -n %s get secret %s shows what is there). If that data is gone for good, set a value of your own for the key, or helm uninstall the release and apply for a new installation",
			w.installed, what, w.kube, w.dep.Namespace, secret.Name)
	}
	var details []string
	// A vendor or repository can change without changing the chart's name or
	// version. Use the source of the deployed revision, even after a failed update.
	source := ""
	if strings.HasPrefix(s.Release, "oci://") {
		source = s.Release
	}
	w.sourceChanged = source != release.source
	if w.sourceChanged {
		old := release.source
		if old == "" {
			old = "(previous source unrecorded)"
		}
		details = append(details, fmt.Sprintf("chart source: %s → %s", old, s.Release))
	}
	if release.status == "failed" {
		details = append(details, fmt.Sprintf("last update: to %s, failed; %s is still running", release.attempt, w.installed))
	}
	if w.installed != w.chartVersion {
		if oldest := strings.TrimSpace(strings.TrimPrefix(d.Update.From, ">=")); chart.VersionBefore(w.installed, oldest) {
			return nil, errUpdateFrom{w.installed, oldest}
		}
		// Going back: Helm would run the older chart on a schema the newer
		// one migrated. Only a chart that says its migration can be undone
		// may do that.
		if m := d.Update.Migration; chart.VersionBefore(w.chartVersion, w.installed) && m != nil && (m.Reversible == nil || !*m.Reversible) {
			return nil, fmt.Errorf("version %s is installed and the file asks for the older %s. The chart says its migration cannot be undone, so the older version would run on a database the newer one changed. Going back means restoring a backup taken before the update, which a person decides; differently apply does not do it", w.installed, w.chartVersion)
		}
		details = append(details, fmt.Sprintf("version: %s → %s", w.installed, w.chartVersion))
	}
	for _, path := range sortedUnion(want, now) {
		a, inNow := now[path]
		b, inWant := want[path]
		switch {
		case pending[path]:
			// Known only once the need's connection is read, at apply.
		case inNow && !inWant:
			details = append(details, fmt.Sprintf("values.%s: %s → (unset)", path, a))
		case !inNow:
			details = append(details, fmt.Sprintf("values.%s: (unset) → %s", path, b))
		case a != b:
			details = append(details, fmt.Sprintf("values.%s: %s → %s", path, a, b))
		}
	}
	// A value that changed where it comes from: a password the cloud
	// rotated, or the variable behind a supplied key. Names only.
	known, err := w.knownConnections(ctx, have)
	if err != nil {
		return nil, err
	}
	// A container the entry asks for now and that is not running: its
	// password does not exist yet, so its keys cannot be compared.
	for _, n := range w.dep.Needs {
		if _, running := known[n.Name]; n.How == chart.Container && !running {
			details = append(details, fmt.Sprintf("%s: %s in a container in the cluster, not started yet; apply starts it, writes its connection and restarts the services",
				n.Name, strings.TrimSpace(n.Type+" "+n.Version)))
		}
	}
	for i, secret := range w.dep.AllSecrets() {
		// The main Secret is "secret keys", as before; another is named.
		label := "secret keys"
		if i > 0 {
			label = "secret " + secret.Name
		}
		if have[secret.Name] == nil && i > 0 {
			details = append(details, fmt.Sprintf("%s: (missing) → %d keys", label, len(secret.Keys)))
			continue
		}
		var missing []string
		for _, k := range secret.Keys {
			if _, ok := have[secret.Name][k.Key]; !ok {
				missing = append(missing, k.Key)
			}
		}
		if len(missing) > 0 {
			details = append(details, fmt.Sprintf("%s: (missing) → %s; the services restart to read them", label, strings.Join(missing, ", ")))
		}
		replaced, err := chart.SecretChanges(secret.Keys, have[secret.Name], known, readCredential)
		if err != nil {
			return nil, err
		}
		if len(replaced) > 0 {
			details = append(details, fmt.Sprintf("%s: %s changed where they come from; the services restart to read them", label, strings.Join(replaced, ", ")))
		}
	}
	details = append(details, w.needs.keyLines()...)
	details = append(details, needLines...)
	details = append(details, w.sandboxes.changes(true)...)
	if w.sourceChanged || w.installed != w.chartVersion {
		details = append(details, "migration: "+migrationWords(d))
	}
	return details, nil
}

// stackProblems is every reason a planned stack cannot be deployed as
// written, known without asking a cluster or a cloud: the planner's own,
// then what this build cannot do yet for a need or a key. It also returns
// the stack's values files as paths. diff, apply and the local console's
// Stacks page all read a stack's problems here.
func stackProblems(dep *chart.Deployment, s chart.Stack, root string) (problems, files []string) {
	problems = append([]string{}, dep.Problems...)
	for _, n := range dep.Needs {
		switch {
		case n.How == chart.Container && !chart.CanRunInCluster(n.Type):
			problems = append(problems, fmt.Sprintf("needs.%s: Differently has no container for %s; give existing:", n.Name, n.Type))
		case n.How == chart.Existing && strings.HasPrefix(n.Existing, "secret:"):
			problems = append(problems, fmt.Sprintf("needs.%s.existing: a stored secret can be written to the server and never read back, so apply cannot copy it into the cluster. Use env:NAME or file:/path", n.Name))
		case n.How == chart.Existing && n.Bucket != nil:
			refs := n.Bucket.References()
			for _, field := range sortedKeysOf(refs) {
				if strings.HasPrefix(refs[field], "secret:") {
					problems = append(problems, fmt.Sprintf("needs.%s.existing.%s: a stored secret can be written to the server and never read back, so apply cannot copy it into the cluster. Use env:NAME or file:/path", n.Name, field))
				}
			}
		}
	}
	problems = append(problems, bucketProblems(dep)...)
	for _, secret := range dep.AllSecrets() {
		for _, k := range secret.Keys {
			if k.From == chart.Supplied && strings.HasPrefix(k.Ref, "secret:") {
				problems = append(problems, fmt.Sprintf("secrets.%s: a stored secret can be written to the server and never read back, so apply cannot copy it into the cluster. Use env:NAME or file:/path", k.Key))
			}
		}
	}
	for _, f := range s.Files {
		path := beside(root, f)
		if _, err := os.Stat(path); err != nil {
			problems = append(problems, fmt.Sprintf("files: %s is not there", f))
		}
		files = append(files, path)
	}
	return problems, files
}

// describe says what a first install does, a line for each thing a person
// would want to check before agreeing to it.
func (w *stackWork) describe(where string, values map[string]string, pending map[string]bool) []string {
	p := w.dep
	version := w.chartVersion
	lines := []string{fmt.Sprintf("chart %s %s on %s, namespace %s", w.stack.Release, version, where, p.Namespace)}
	size := "profile " + p.Profile
	if p.Profile == "" {
		size = "the chart's default size"
	}
	if len(p.Parts) > 0 {
		size += ", with " + strings.Join(p.Parts, ", ")
	}
	lines = append(lines, size)
	for _, n := range p.Needs {
		what := strings.TrimSpace(n.Type + " " + n.Version)
		switch n.How {
		case chart.Existing:
			if b := n.Bucket; b != nil {
				lines = append(lines, fmt.Sprintf("%s: your own bucket %s at %s, its keys read from %s and %s; nothing is created", n.Name, b.Bucket, b.Endpoint, b.AccessKey, b.SecretKey))
				continue
			}
			lines = append(lines, fmt.Sprintf("%s: your own %s, its connection read from %s; nothing is created", n.Name, what, n.Existing))
		case chart.Container:
			lines = append(lines, fmt.Sprintf("%s: %s in a container in the cluster, for trying the application out: one pod, no backups", n.Name, what))
		case chart.Managed:
			lines = append(lines, fmt.Sprintf("%s: %s", n.Name, w.needs.words[n.Name]))
		case "cloudflare", "vercel":
			if st := w.edges[n.Name].status; st.Change == "" {
				lines = append(lines, fmt.Sprintf("%s: %s ready at %s", n.Name, st.Target, st.URL))
			}
		case chart.Provided:
			lines = append(lines, fmt.Sprintf("%s: %s", n.Name, w.sandboxes.words(n.Name)))
		case chart.Unused:
			lines = append(lines, fmt.Sprintf("%s: not used", n.Name))
		}
	}
	for _, secret := range p.AllSecrets() {
		count := map[string]int{}
		for _, k := range secret.Keys {
			count[k.From]++
		}
		var kinds []string
		for _, kv := range []struct{ from, words string }{
			{chart.Generated, "generated once and kept"}, {chart.FromNeed, "from a need's connection"}, {chart.Supplied, "from your references"},
			{chart.FromInput, "from the inputs"}, {chart.Empty, "left empty"},
		} {
			if n := count[kv.from]; n > 0 {
				kinds = append(kinds, fmt.Sprintf("%d %s", n, kv.words))
			}
		}
		lines = append(lines, fmt.Sprintf("Secret %s: %d keys (%s)", secret.Name, len(secret.Keys), strings.Join(kinds, ", ")))
	}
	for _, path := range sortedKeysOf(values) {
		lines = append(lines, fmt.Sprintf("values.%s = %s", path, values[path]))
	}
	for _, path := range sortedKeysOf(pending) {
		lines = append(lines, fmt.Sprintf("values.%s = (from the need, read at apply)", path))
	}
	if len(w.files) > 0 {
		lines = append(lines, "then your values files: "+strings.Join(w.stack.Files, ", "))
	}
	return lines
}

func migrationWords(d *chart.Description) string {
	m := d.Update.Migration
	if m == nil {
		return "none: the application has no database"
	}
	words := "runs to completion before the new version starts"
	if m.Rolling != nil && !*m.Rolling {
		words += "; the old version's code does not work on the new schema"
	}
	if m.Reversible != nil && !*m.Reversible {
		words += "; it cannot be undone, so going back means restoring a backup"
	}
	return words
}

// staticValues is the chart values Helm will be given, flattened to
// path → text, with the customer's files merged last as Helm merges them.
// pending names the paths whose value comes from a need's connection.
func (w *stackWork) staticValues() (map[string]string, map[string]bool, error) {
	nested := map[string]any{}
	pending := map[string]bool{}
	for _, v := range w.dep.Values {
		if v.Need != "" {
			if e, ok := w.edges[v.Need]; ok && e.status.URL != "" {
				setValue(nested, v.Path, e.status.URL)
				continue
			}
			pending[v.Path] = true
			continue
		}
		setValue(nested, v.Path, v.Value)
	}
	for _, f := range w.files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, err
		}
		var more map[string]any
		if err := yaml.Unmarshal(b, &more); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f, err)
		}
		mergeValues(nested, more)
	}
	flat := map[string]string{}
	flattenValues("", nested, flat)
	for path := range pending {
		delete(flat, path)
	}
	return flat, pending, nil
}

func setValue(m map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[parts[len(parts)-1]] = v
}

// mergeValues merges src over dst the way Helm merges values files: maps
// key by key, anything else replaced.
func mergeValues(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				mergeValues(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

func flattenValues(prefix string, v any, out map[string]string) {
	if m, ok := v.(map[string]any); ok && len(m) > 0 {
		for k, x := range m {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flattenValues(key, x, out)
		}
		return
	}
	if prefix == "" {
		return
	}
	switch x := v.(type) {
	case string:
		out[prefix] = x
	case nil:
		out[prefix] = "null"
	default:
		b, _ := json.Marshal(x)
		out[prefix] = string(b)
	}
}

func sortedKeysOf[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedUnion(a, b map[string]string) []string {
	seen := map[string]bool{}
	for k := range a {
		seen[k] = true
	}
	for k := range b {
		seen[k] = true
	}
	return sortedKeysOf(seen)
}

// stackChart returns the folder of the stack's chart: a folder beside the
// setup file, or an oci:// chart pulled into the cache.
//
// beside is a path the setup file names: as written when it is absolute,
// else from the setup file's folder.
func beside(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func stackChart(ctx context.Context, file, root, name string, s chart.Stack) (string, error) {
	if !strings.HasPrefix(s.Release, "oci://") {
		dir := beside(root, s.Release)
		if _, err := os.Stat(filepath.Join(dir, "Chart.yaml")); err != nil {
			return "", fmt.Errorf("release: %s holds no Chart.yaml; give a chart's folder, or an oci:// address with a version", s.Release)
		}
		return dir, nil
	}
	if s.Version == "" {
		return "", errors.New("version: say which chart version to deploy")
	}
	base, into, err := stackChartCache(file, name, s)
	if err != nil {
		return "", err
	}
	if dir := pulledChart(into); dir != "" {
		return dir, nil
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", err
	}
	// A failed or concurrent pull must never expose a half-extracted chart.
	staging, err := os.MkdirTemp(base, ".pull-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	pull := []string{"pull", s.Release, "--version", s.Version, "--untar", "--untardir", staging}
	if s.Registry != nil {
		// Helm signs in with a registry file of its own for this one pull:
		// the person's own Helm sign-ins are neither read nor changed, and
		// the password reaches Helm on its standard input.
		host, user, password, err := registrySignIn(s)
		if err != nil {
			return "", err
		}
		dir, err := os.MkdirTemp("", "differently-registry-*")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(dir)
		config := filepath.Join(dir, "config.json")
		if _, err := runInstallCommand(ctx, []byte(password), "helm", "registry", "login", host, "--username", user, "--password-stdin", "--registry-config", config); err != nil {
			// Helm's own words are left out: they are about a credential.
			return "", fmt.Errorf("helm could not sign in to %s with registry.username and registry.password: check both, and that the password may read packages there", host)
		}
		pull = append(pull, "--registry-config", config)
	}
	fmt.Fprintf(stackProgress, "Pulling %s %s\n", s.Release, s.Version)
	if _, err := installExec(ctx, "pull the chart "+s.Release, nil, "helm", pull...); err != nil {
		return "", err
	}
	dir := pulledChart(staging)
	if dir == "" {
		return "", fmt.Errorf("helm pulled %s %s and left no chart", s.Release, s.Version)
	}
	if err := os.Rename(staging, into); err != nil {
		if winner := pulledChart(into); winner != "" {
			return winner, nil
		}
		return "", err
	}
	return filepath.Join(into, filepath.Base(dir)), nil
}

// registrySignIn reads a stack's registry sign-in from its references.
func registrySignIn(s chart.Stack) (host, user, password string, err error) {
	r := s.Registry
	if host = s.RegistryHost(); host == "" {
		return "", "", "", errors.New("registry.host: name the registry, such as ghcr.io; only an oci:// release says it by itself")
	}
	for _, f := range []struct {
		field, ref string
		into       *string
	}{{"username", r.Username, &user}, {"password", r.Password, &password}} {
		if !chart.IsReference(f.ref) || strings.HasPrefix(f.ref, "secret:") {
			return "", "", "", fmt.Errorf("registry.%s: give a credential reference (env:NAME or file:/path), never the value", f.field)
		}
		v, err := readCredential(f.ref)
		if err != nil {
			return "", "", "", fmt.Errorf("registry.%s: %w", f.field, err)
		}
		if *f.into = strings.TrimSpace(v); *f.into == "" {
			return "", "", "", fmt.Errorf("registry.%s: %s is empty", f.field, f.ref)
		}
	}
	return host, user, password, nil
}

// pullSecret is the image pull Secret of a stack with a registry sign-in:
// what the cluster's nodes present to the registry.
func pullSecret(namespace, name string, s chart.Stack) (map[string]any, []byte, error) {
	host, user, password, err := registrySignIn(s)
	if err != nil {
		return nil, nil, err
	}
	config, err := json.Marshal(map[string]any{"auths": map[string]any{host: map[string]any{
		"username": user, "password": password,
		"auth": base64.StdEncoding.EncodeToString([]byte(user + ":" + password)),
	}}})
	if err != nil {
		return nil, nil, err
	}
	object := secretObject(namespace, name+"-pull", name, map[string][]byte{".dockerconfigjson": config})
	object["type"] = "kubernetes.io/dockerconfigjson"
	return object, config, nil
}

// stackChartCache is where an oci:// chart is pulled for a stack: base holds
// every pull of the stack's charts, into this release and version's.
func stackChartCache(file, name string, s chart.Stack) (base, into string, err error) {
	cache, err := manifest.CacheDir(file)
	if err != nil {
		return "", "", err
	}
	// The chart version alone cannot distinguish two registries or vendors.
	base = filepath.Join(cache, "charts", name)
	key := sha256.Sum256([]byte(s.Release + "\x00" + s.Version))
	return base, filepath.Join(base, fmt.Sprintf("%x", key)), nil
}

// pulledChart finds the chart helm untarred into dir: one folder, named
// for the chart.
func pulledChart(dir string) string {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(dir, e.Name(), "Chart.yaml")); err == nil {
				return filepath.Join(dir, e.Name())
			}
		}
	}
	return ""
}

// Helm records the description with the revision. A failed pull or upgrade
// cannot replace the source recorded for a successful revision.
const chartSourceDescription = "Differently chart source: "

// installedRelease is a release as Helm has it.
type installedRelease struct {
	// version is the chart version of the last revision that deployed, ""
	// when none did. After a failed update it is the version still running.
	version string
	// status is the latest revision's: deployed, failed, pending-upgrade...
	status string
	// attempt is the chart version of the latest revision.
	attempt string
	source  string
}

// chartVersionOf takes Helm's "openwork-ee-0.18.46" apart. With the chart's
// name known, the version is what follows it. For a release of some other
// chart it is what follows the first hyphen that a digit comes after.
func chartVersionOf(nameAndVersion, chartName string) string {
	if v, ok := strings.CutPrefix(nameAndVersion, chartName+"-"); ok && chartName != "" {
		return v
	}
	for i := 1; i < len(nameAndVersion); i++ {
		if nameAndVersion[i-1] == '-' && nameAndVersion[i] >= '0' && nameAndVersion[i] <= '9' {
			return nameAndVersion[i:]
		}
	}
	return nameAndVersion
}

// helmRelease is the release as Helm has it, nil when there is none.
func helmRelease(ctx context.Context, kube, namespace, name, chartName string) (*installedRelease, error) {
	// Helm 3 hides some states without --all and Helm 4 has no --all, so
	// the states are named.
	out, err := toolRun(ctx, "helm", "list", "--kube-context", kube, "--namespace", namespace, "--filter", "^"+name+"$", "--deployed", "--failed", "--pending", "--uninstalling", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("helm could not read the cluster: %w", err)
	}
	var list []struct {
		Name   string `json:"name"`
		Chart  string `json:"chart"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("helm list answered something that is not a list of releases: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	r := &installedRelease{status: list[0].Status, attempt: chartVersionOf(list[0].Chart, chartName)}
	historyLimit := "50"
	if r.status == "deployed" {
		r.version = r.attempt
		historyLimit = "1"
	}
	// The list shows the latest revision. After an update that failed, the
	// one before it is still what runs.
	out, err = toolRun(ctx, "helm", "history", name, "--kube-context", kube, "--namespace", namespace, "--max", historyLimit, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("helm could not read the history of %s: %w", name, err)
	}
	var history []struct {
		Description string `json:"description"`
		Chart       string `json:"chart"`
		Status      string `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &history); err != nil {
		return nil, fmt.Errorf("helm history answered something that is not a list of revisions: %w", err)
	}
	for _, h := range history {
		if h.Status == "deployed" {
			r.version = chartVersionOf(h.Chart, chartName)
			if source, ok := strings.CutPrefix(h.Description, chartSourceDescription); ok {
				r.source = source
			}
		}
	}
	return r, nil
}

// namedBy reports whether the installed release's values give a Secret's
// name to one of the chart values that take it.
func namedBy(installed map[string]string, dep *chart.Deployment, secret string) bool {
	for _, v := range dep.Values {
		if v.Need == "" && fmt.Sprint(v.Value) == secret && installed[v.Path] == secret {
			return true
		}
	}
	return false
}

// releaseValues is the values the release was last given, flattened.
func releaseValues(ctx context.Context, kube, namespace, name string) (map[string]string, error) {
	out, err := toolRun(ctx, "helm", "get", "values", name, "--kube-context", kube, "--namespace", namespace, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("helm could not read the release's values: %w", err)
	}
	var nested map[string]any
	if err := json.Unmarshal([]byte(out), &nested); err != nil {
		return nil, fmt.Errorf("helm get values answered something that is not the release's values: %w", err)
	}
	flat := map[string]string{}
	flattenValues("", nested, flat)
	return flat, nil
}

// readSecret returns a Secret's data, nil when it does not exist. The
// values stay in memory: the caller compares and re-writes them, and
// prints only key names.
func readSecret(ctx context.Context, kube, namespace, name string) (map[string][]byte, error) {
	data, _, err := readSecretObject(ctx, kube, namespace, name)
	return data, err
}

// madeAnnotation is the record, on each of a stack's Secrets, of the keys
// Differently generated there. It tells a key that was lost from one a new
// chart version adds.
const madeAnnotation = "differently.dev/generated-keys"

// madeKeys reads that record from a Secret's annotations.
func madeKeys(notes map[string]string) []string {
	var made []string
	for _, k := range strings.Split(notes[madeAnnotation], ",") {
		if k = strings.TrimSpace(k); k != "" {
			made = append(made, k)
		}
	}
	return made
}

// readSecretObject is readSecret with the Secret's annotations.
func readSecretObject(ctx context.Context, kube, namespace, name string) (map[string][]byte, map[string]string, error) {
	out, err := toolRun(ctx, "kubectl", "--context", kube, "--namespace", namespace, "get", "secret", name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, nil, fmt.Errorf("kubectl could not read the cluster: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil, nil
	}
	var secret struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &secret); err != nil {
		return nil, nil, fmt.Errorf("kubectl's answer for Secret %s does not read", name)
	}
	data := map[string][]byte{}
	for k, v := range secret.Data {
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, nil, fmt.Errorf("Secret %s, key %s: not base64", name, k)
		}
		data[k] = b
	}
	return data, secret.Metadata.Annotations, nil
}

// kubectlApply applies objects given on standard input, so a Secret's
// values are never in an argument.
func kubectlApply(ctx context.Context, step, kube string, objects ...map[string]any) error {
	list := map[string]any{"apiVersion": "v1", "kind": "List", "items": objects}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = installExec(ctx, step, b, "kubectl", "--context", kube, "apply", "-f", "-")
	return err
}

func secretObject(namespace, name, stack string, data map[string][]byte, made ...string) map[string]any {
	encoded := map[string]any{}
	for k, v := range data {
		encoded[k] = base64.StdEncoding.EncodeToString(v)
	}
	meta := map[string]any{"name": name, "namespace": namespace, "labels": map[string]any{
		"app.kubernetes.io/managed-by": "differently", "differently.dev/stack": stack}}
	if len(made) > 0 {
		// Names only: which keys were generated here.
		meta["annotations"] = map[string]any{madeAnnotation: strings.Join(made, ",")}
	}
	return map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "metadata": meta, "data": encoded}
}

// readServiceAccount is the annotations of a service account in the
// cluster, and whether it is there.
func readServiceAccount(ctx context.Context, kube, namespace, name string) (map[string]string, bool, error) {
	out, err := toolRun(ctx, "kubectl", "--context", kube, "--namespace", namespace, "get", "serviceaccount", name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, false, fmt.Errorf("kubectl could not read the cluster: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, false, nil
	}
	var sa struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &sa); err != nil {
		return nil, false, fmt.Errorf("kubectl gave the service account %s as something other than JSON: %w", name, err)
	}
	return sa.Metadata.Annotations, true, nil
}

// holds says whether every one of want is in have, with the same value.
func holds(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

// serviceAccount is the application's Kubernetes service account, with the
// annotation that lets it take the stack identity, and that identity; nil
// when there is none to take.
func (w *stackWork) serviceAccount() (map[string]any, *needs.Identity, error) {
	meta := map[string]any{"name": w.dep.ServiceAccount, "namespace": w.dep.Namespace, "labels": map[string]any{
		"app.kubernetes.io/managed-by": "differently", "differently.dev/stack": w.name}}
	object := map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": meta}
	id, ok, err := w.needs.stackIdentity()
	if err != nil || !ok {
		return object, nil, err
	}
	if len(id.Annotations) > 0 {
		ann := map[string]any{}
		for k, v := range id.Annotations {
			ann[k] = v
		}
		meta["annotations"] = ann
	}
	return object, &id, nil
}

// Apply makes the cluster match one stack: the namespace, the needs that
// run as containers, the Secret, then Helm.
func (clusterPlatform) Apply(ctx context.Context, w *stackWork) error {
	p := w.dep
	say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }

	if err := kubectlApply(ctx, "create the namespace "+p.Namespace, w.kube,
		map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": p.Namespace}}); err != nil {
		return err
	}

	if p.PullSecret != "" {
		object, config, err := pullSecret(p.Namespace, w.name, w.stack)
		if err != nil {
			return err
		}
		there, err := readSecret(ctx, w.kube, p.Namespace, p.PullSecret)
		if err != nil {
			return err
		}
		if !bytes.Equal(there[".dockerconfigjson"], config) {
			say("Writing image pull Secret %s", p.PullSecret)
			if err := kubectlApply(ctx, "write the image pull Secret "+p.PullSecret, w.kube, object); err != nil {
				return err
			}
		}
	}

	// The application's service account, which the chart's pods run as and
	// the stack identity is federated to.
	if p.ServiceAccount != "" {
		object, id, err := w.serviceAccount()
		if err != nil {
			return err
		}
		if id != nil {
			say("Service account %s takes the stack identity %s through %s", p.ServiceAccount, id.Name, id.Product)
		}
		if err := kubectlApply(ctx, "write the service account "+p.ServiceAccount, w.kube, object); err != nil {
			return err
		}
	}

	// A snapshot of each managed database, before anything of this update
	// touches it: the cloud's changes below, then the migration. A trial
	// has no data worth one.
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

	read := readCredential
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
	for _, n := range p.Needs {
		switch n.How {
		case "cloudflare", "vercel":
			c, err := w.applyEdge(ctx, n, say)
			if err != nil {
				return err
			}
			connections[n.Name] = c
		case chart.Existing:
			c, err := existingConnection(n)
			if err != nil {
				return err
			}
			connections[n.Name] = c
		case chart.Container:
			c, err := runContainerNeed(ctx, w, n, say)
			if err != nil {
				return err
			}
			connections[n.Name] = c
		}
	}

	// Every Secret as it is now, with the record of what was generated in
	// it. Asked again here: a Secret may have changed since the plan.
	type current struct {
		data  map[string][]byte
		notes map[string]string
	}
	now := map[string]current{}
	for _, secret := range p.AllSecrets() {
		data, notes, err := readSecretObject(ctx, w.kube, p.Namespace, secret.Name)
		if err != nil {
			return err
		}
		if lost := chart.Lost(secret.Keys, data, madeKeys(notes)); w.installed != "" && len(lost) > 0 && !(data == nil && w.newSecrets[secret.Name]) {
			return fmt.Errorf("the Secret %s no longer holds %s, which the chart says must never be replaced (rotate: never). Nothing was changed", secret.Name, strings.Join(lost, ", "))
		}
		now[secret.Name] = current{data, notes}
	}
	readKey := func(slot bucketKeySlot) []byte { return now[slot.secret].data[slot.key] }
	if err := w.needs.bucketKeys(ctx, p, readKey, connections, true, say); err != nil {
		return err
	}

	// The application's own project and key on this installation.
	provided, keyIDs, err := w.sandboxes.apply(ctx, say)
	if err != nil {
		return err
	}
	for need, c := range provided {
		connections[need] = c
	}

	var changed []string
	for i, secret := range p.AllSecrets() {
		have, notes := now[secret.Name].data, now[secret.Name].notes
		if w.sandboxes != nil {
			// A key that was revoked is not left in the Secret.
			for _, k := range secret.Keys {
				if _, gone := w.sandboxes.revoke[k.Need]; gone && k.From == chart.Empty && k.Field == "key" {
					delete(have, k.Key)
				}
			}
		}
		data, differs, err := chart.SecretData(secret.Keys, have, connections, read)
		if err != nil {
			return err
		}
		// Each Secret records the keys generated in it, by name. The main
		// one also records which key each sandboxes need was given: the
		// key's ID, which is not a secret.
		record := chart.Made(secret.Keys, data)
		object := secretObject(p.Namespace, secret.Name, w.name, data, record...)
		recorded := !slices.Equal(record, madeKeys(notes))
		if i == 0 && w.sandboxes != nil {
			note := ""
			if len(keyIDs) > 0 {
				b, err := json.Marshal(keyIDs)
				if err != nil {
					return err
				}
				note = string(b)
				meta := object["metadata"].(map[string]any)
				annotations, _ := meta["annotations"].(map[string]any)
				if annotations == nil {
					annotations = map[string]any{}
				}
				annotations[sandboxKeysAnnotation] = note
				meta["annotations"] = annotations
			}
			recorded = recorded || note != notes[sandboxKeysAnnotation]
		}
		changed = append(changed, differs...)
		if len(differs) > 0 || have == nil || recorded {
			if len(differs) > 0 || have == nil {
				say("Writing Secret %s (%s)", secret.Name, strings.Join(differs, ", "))
			}
			if err := kubectlApply(ctx, "write the Secret "+secret.Name, w.kube, object); err != nil {
				return err
			}
		}
	}

	// The rollout. Helm keeps its three steps in one helm upgrade: it applies
	// the chart, runs the migration hook and waits for it before the
	// Deployments change, then waits for them.
	return stackRollout{Services: func(ctx context.Context) error {
		return w.helmUpgrade(ctx, connections, changed, snapshots, say)
	}}.run(ctx)
}

// helmUpgrade installs or updates the release with Helm, then restarts the
// services that read a Secret that changed under them.
func (w *stackWork) helmUpgrade(ctx context.Context, connections map[string]chart.Connection, changed []string, snapshots string, say func(string, ...any)) error {
	p := w.dep
	values, err := p.HelmValues(connections)
	if err != nil {
		return err
	}
	b, err := yaml.Marshal(values)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "differently-stack-values-*.yaml")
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
	args := []string{"upgrade", "--install", w.name, w.chartDir, "--kube-context", w.kube, "--namespace", p.Namespace, "--values", f.Name()}
	for _, file := range w.files {
		args = append(args, "--values", file)
	}
	if strings.HasPrefix(w.stack.Release, "oci://") {
		args = append(args, "--description", chartSourceDescription+w.stack.Release)
	}
	args = append(args, "--wait", "--timeout", "15m")
	switch w.installed {
	case "":
		say("Installing %s %s with Helm; the migration runs first", w.name, w.chartVersion)
	case w.chartVersion:
		say("Changing %s %s with Helm", w.name, w.chartVersion)
	default:
		say("Updating %s from %s to %s with Helm; the migration runs first", w.name, w.installed, w.chartVersion)
	}
	if _, err := installExec(ctx, "helm upgrade --install "+w.name, nil, "helm", args...); err != nil {
		return fmt.Errorf("%w. Nothing is rolled back: helm status %s --kube-context %s -n %s says where it stopped, and a failed migration Job keeps its log%s", err, w.name, w.kube, p.Namespace, snapshots)
	}

	switch {
	case p.IngressClass == "":
	case p.IngressClass == chart.DefaultIngressClass && ingressOnNodePorts(ctx, w.kube):
		// A local cluster: the controller listens on the nodes' ports and
		// gives no Ingress an address, so there is none to wait for.
		say("The cluster's ingress controller listens on its nodes' ports %d and %d: %s is reached there, with no address of its own", clusterIngressHTTPPort, clusterIngressHTTPSPort, strings.Join(p.Hosts, ", "))
	default:
		if address := ingressAddress(ctx, w.kube, p.Namespace); address != "" {
			say("Reached at %s: point the DNS of %s there", address, strings.Join(p.Hosts, ", "))
		} else {
			say("The ingress controller has given %s no address yet: kubectl --context %s -n %s get ingress shows it once it has", strings.Join(p.Hosts, ", "), w.kube, p.Namespace)
		}
	}

	// A Secret that changed under a running release restarts nothing by
	// itself, and the pods read it only when they start.
	if w.installed != "" && len(changed) > 0 {
		services, err := releaseServices(ctx, w.kube, p.Namespace, w.name)
		if err != nil {
			return err
		}
		if len(services) == 0 {
			say("The Secret changed and the release has no Deployment, StatefulSet or DaemonSet to restart")
			return nil
		}
		say("Restarting %s so they read the new Secret", strings.Join(services, ", "))
		args := append([]string{"--context", w.kube, "--namespace", p.Namespace, "rollout", "restart"}, services...)
		if _, err := installExec(ctx, "restart the services of "+w.name, nil, "kubectl", args...); err != nil {
			return err
		}
		for _, service := range services {
			say("Waiting for %s to finish restarting", service)
			if _, err := installExec(ctx, "wait for "+service, nil, "kubectl", "--context", w.kube, "--namespace", p.Namespace,
				"rollout", "status", service, "--timeout", "5m"); err != nil {
				return err
			}
		}
	}
	return nil
}

// ingressOnNodePorts reports whether Differently's ingress controller
// listens on node ports: a local cluster (kind, minikube), where an
// Ingress never gets an address.
func ingressOnNodePorts(ctx context.Context, kube string) bool {
	out, err := toolRun(ctx, "kubectl", "--context", kube, "--namespace", clusterIngressNamespace, "get", "service", clusterIngressService, "--ignore-not-found", "-o", "jsonpath={.spec.type}")
	return err == nil && strings.TrimSpace(out) == "NodePort"
}

// How long apply waits for the ingress controller to give the
// application's Ingress an address, and how often it looks.
var ingressWait, ingressPoll = 2 * time.Minute, 5 * time.Second

// ingressAddress waits for the address the namespace's Ingresses are
// reached at: where the application's DNS names must point. It returns ""
// when none appears in time; the application is installed all the same.
func ingressAddress(ctx context.Context, kube, namespace string) string {
	deadline := time.Now().Add(ingressWait)
	for {
		out, err := toolRun(ctx, "kubectl", "--context", kube, "--namespace", namespace, "get", "ingress", "-o", "json")
		var list struct {
			Items []struct {
				Status struct {
					LoadBalancer struct {
						Ingress []struct{ IP, Hostname string }
					}
				}
			}
		}
		if err == nil && json.Unmarshal([]byte(out), &list) == nil {
			for _, it := range list.Items {
				for _, in := range it.Status.LoadBalancer.Ingress {
					if in.IP != "" {
						return in.IP
					}
					if in.Hostname != "" {
						return in.Hostname
					}
				}
			}
		}
		if !time.Now().Before(deadline) {
			return ""
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(ingressPoll):
		}
	}
}

// readCredential reads the value behind an env: or file: reference.
func readCredential(ref string) (string, error) { return config.ParseCredentialRef(ref).Resolve() }

// wantsCertificate says which needs the chart asks a certificate authority
// bundle of: it names the field in a Secret key.
func wantsCertificate(p *chart.Deployment) map[string]bool {
	wants := map[string]bool{}
	for _, secret := range p.AllSecrets() {
		for _, k := range secret.Keys {
			if k.From == chart.FromNeed && k.Field == "caCertificate" {
				wants[k.Need] = true
			}
		}
	}
	return wants
}

// existingConnection reads the connection of a need the person runs.
func existingConnection(n chart.NeedUse) (chart.Connection, error) {
	if n.Bucket != nil {
		c, err := n.Bucket.Connection(readCredential)
		if err != nil {
			return chart.Connection{}, fmt.Errorf("needs.%s.%w", n.Name, err)
		}
		return c, nil
	}
	raw, err := readCredential(n.Existing)
	if err != nil {
		return chart.Connection{}, fmt.Errorf("needs.%s.existing: %w", n.Name, err)
	}
	if chart.IsEdgeNeed(n.Type) {
		c, err := edgeEndpoint(raw)
		if err != nil {
			return chart.Connection{}, fmt.Errorf("needs.%s.existing: %w", n.Name, err)
		}
		return c, nil
	}
	c, err := chart.ParseConnection(raw)
	if err != nil {
		return chart.Connection{}, fmt.Errorf("needs.%s.existing (%s): %w", n.Name, n.Existing, err)
	}
	return c, nil
}

// knownConnections are the connections that can be read without changing
// anything: a need the person runs, a container that already has its
// password, and what the cloud runs once nothing of it is left to create.
func (w *stackWork) knownConnections(ctx context.Context, have map[string]map[string][]byte) (map[string]chart.Connection, error) {
	known := w.sandboxes.connections()
	for name, e := range w.edges {
		if e.status.URL != "" {
			known[name] = chart.Connection{URL: e.status.URL}
		}
	}
	if w.needs.exists() {
		managed, err := w.needs.connections(ctx, wantsCertificate(w.dep))
		if err != nil {
			return nil, fmt.Errorf("needs: %w", err)
		}
		for role, c := range managed {
			known[role] = c
		}
		// A managed bucket's key is read from the stack's Secret, where
		// apply keeps it; until apply has made it, the bucket is not known.
		readKey := func(slot bucketKeySlot) []byte { return have[slot.secret][slot.key] }
		if err := w.needs.bucketKeys(ctx, w.dep, readKey, known, false, nil); err != nil {
			return nil, err
		}
	}
	for _, n := range w.dep.Needs {
		switch n.How {
		case chart.Existing:
			c, err := existingConnection(n)
			if err != nil {
				return nil, err
			}
			known[n.Name] = c
		case chart.Container:
			have, err := readSecret(ctx, w.kube, w.dep.Namespace, w.name+"-"+n.Name)
			if err != nil {
				return nil, err
			}
			password := string(have["password"])
			if password == "" {
				continue
			}
			c, err := chart.RunInCluster(w.name, n.Name, n.Type, w.dep.Namespace, password)
			if err != nil {
				continue
			}
			known[n.Name] = c.Connection
		}
	}
	return known, nil
}

// releaseServices names the workloads of a release, as kubectl takes them
// (deployment/web), from the manifest Helm keeps. A chart need not label
// its pods in any one way, so a label is not what finds them.
func releaseServices(ctx context.Context, kube, namespace, name string) ([]string, error) {
	out, err := toolRun(ctx, "helm", "get", "manifest", name, "--kube-context", kube, "--namespace", namespace)
	if err != nil {
		return nil, fmt.Errorf("helm could not read what %s runs: %w", name, err)
	}
	var services []string
	for _, part := range strings.Split("\n"+out, "\n---") {
		var doc struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(part), &doc); err != nil {
			return nil, fmt.Errorf("helm get manifest %s: %w", name, err)
		}
		switch doc.Kind {
		case "Deployment", "StatefulSet", "DaemonSet":
			services = append(services, strings.ToLower(doc.Kind)+"/"+doc.Metadata.Name)
		}
	}
	sort.Strings(services)
	return services, nil
}

// defaultStorageClass reports whether the cluster has a StorageClass that
// a volume claim naming none gets.
func defaultStorageClass(ctx context.Context, kube string) (bool, error) {
	out, err := toolRun(ctx, "kubectl", "--context", kube, "get", "storageclass", "-o", "json")
	if err != nil {
		return false, fmt.Errorf("kubectl could not list the cluster's storage classes: %w", err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return false, fmt.Errorf("kubectl get storageclass: %w", err)
	}
	for _, it := range list.Items {
		a := it.Metadata.Annotations
		if a["storageclass.kubernetes.io/is-default-class"] == "true" || a["storageclass.beta.kubernetes.io/is-default-class"] == "true" {
			return true, nil
		}
	}
	return false, nil
}

// runContainerNeed runs a need as a container in the stack's namespace
// and waits for it. The password is made once and kept in the container's
// own Secret.
func runContainerNeed(ctx context.Context, w *stackWork, n chart.NeedUse, say func(string, ...any)) (chart.Connection, error) {
	p := w.dep
	name := w.name + "-" + n.Name
	have, err := readSecret(ctx, w.kube, p.Namespace, name)
	if err != nil {
		return chart.Connection{}, err
	}
	password, made := string(have["password"]), false
	if password == "" {
		if password, err = chart.NewPassword(); err != nil {
			return chart.Connection{}, err
		}
		made = true
	}
	c, err := chart.RunInCluster(w.name, n.Name, n.Type, p.Namespace, password)
	if err != nil {
		return chart.Connection{}, fmt.Errorf("needs.%s: %w", n.Name, err)
	}
	say("Running %s as a container (%s)", n.Name, c.Workload)
	if chart.ContainerHoldsData(n.Type) && have == nil {
		// Its disk is a volume claim that names no class.
		ok, err := defaultStorageClass(ctx, w.kube)
		if err != nil {
			return chart.Connection{}, err
		}
		if !ok {
			return chart.Connection{}, fmt.Errorf("needs.%s: the cluster has no default StorageClass, so its disk would never be created. kubectl --context %s get storageclass lists them; mark one default (kubectl patch storageclass NAME -p '{\"metadata\":{\"annotations\":{\"storageclass.kubernetes.io/is-default-class\":\"true\"}}}'), or give existing: with one you run", n.Name, w.kube)
		}
	}
	// Written whenever the password was made in this run, so the one in
	// the application's Secret is always the one the database has.
	if made {
		if err := kubectlApply(ctx, "write the Secret "+name, w.kube, c.Secret); err != nil {
			return chart.Connection{}, err
		}
	}
	if err := kubectlApply(ctx, "run "+c.Workload, w.kube, c.Objects...); err != nil {
		return chart.Connection{}, err
	}
	if _, err := installExec(ctx, "wait for "+c.Workload, nil, "kubectl", "--context", w.kube, "--namespace", p.Namespace,
		"rollout", "status", c.Workload, "--timeout", "5m"); err != nil {
		return chart.Connection{}, err
	}
	return c.Connection, nil
}
