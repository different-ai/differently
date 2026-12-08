package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/chart"
)

// The half of a platform's Diff that does not depend on where the stack
// runs. Every platform's Diff calls diffNeeds for the cloud's side, adds
// what only it has (on a cluster the IngressClass and the image pull
// Secret), and ends with diffInstalled, which compares the chart with what
// the platform has of the stack through a stackReader.

// stackReader is what a platform has of one stack.
type stackReader interface {
	// release is the stack's installed release, nil when nothing of it is
	// installed.
	release(ctx context.Context) (*installedRelease, error)
	// values are the chart values the installed release was last given,
	// flattened.
	values(ctx context.Context) (map[string]string, error)
	// secret is one of the stack's Secrets as the platform keeps it: nil
	// data when it is not there. notes are what the platform keeps beside
	// the values: the record of the keys generated in it (madeAnnotation)
	// and, on the main Secret, the sandboxes needs' key IDs. Values stay in
	// memory: they are compared, and only key names are printed.
	secret(ctx context.Context, name string) (data map[string][]byte, notes map[string]string, err error)
	// unfinished is why a release whose latest install or update has not
	// finished cannot be changed, with how to see and end it.
	unfinished(r *installedRelease) error
	// restore says how to put back a key of a Secret that is lost, or start
	// again: the end of the rotate: never refusal.
	restore(secret string) string
}

// diffNeeds reads what the cloud's own services would have to create or
// change for the stack, and its Cloudflare and Vercel functions. On a
// container service that includes the stack identity the platform
// attaches (readNeeds). A need this build refuses is the error.
func (w *stackWork) diffNeeds(ctx context.Context) ([]string, error) {
	var err error
	if w.needs, err = readNeeds(ctx, w.m, w.file, w.name, w.chartVersion, w.dep, w.stack, w.at.Platform, w.form); err != nil {
		return nil, fmt.Errorf("needs: %w", err)
	}
	lines, refused := w.needs.details()
	if refused != nil {
		return nil, refused
	}
	edgeLines, err := w.readEdges(ctx, w.m.Installation, w.root)
	if err != nil {
		return nil, err
	}
	return append(lines, edgeLines...), nil
}

// diffInstalled compares the stack with what its platform has, read
// through r: the release, its values and the stack's Secrets. needLines
// are the cloud's side and the platform's own, said after the stack's.
// It sets w.installed, w.sourceChanged, w.newSecrets and w.sandboxes, and
// refuses what must not be deployed: a release still being changed, a
// lost key the chart says must never be replaced, an update from a
// version the chart does not take updates from, and going back over a
// migration that cannot be undone.
func (w *stackWork) diffInstalled(ctx context.Context, r stackReader, needLines []string) ([]string, error) {
	s, d, where := w.stack, w.desc, w.at.Where
	release, err := r.release(ctx)
	if err != nil {
		return nil, err
	}
	// Every Secret the chart reads, as the platform has it, with the record
	// of the keys generated in it. The main one also records which key
	// each sandboxes need was given.
	have := map[string]map[string][]byte{}
	made := map[string][]string{}
	var annotations map[string]string
	for i, secret := range w.dep.AllSecrets() {
		data, notes, err := r.secret(ctx, secret.Name)
		if err != nil {
			return nil, err
		}
		have[secret.Name] = data
		made[secret.Name] = madeKeys(notes)
		if i == 0 {
			annotations = notes
		}
	}
	if w.sandboxes, err = readSandboxes(ctx, w.srv, w, have, annotations); err != nil {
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
		return nil, r.unfinished(release)
	}
	w.installed = release.version
	if w.installed == "" {
		// The first install failed: nothing of the application runs.
		return append(append(append(w.describe(where, want, pending), needLines...), w.sandboxes.changes(false)...), fmt.Sprintf("the last install, of %s, failed: applying tries again", release.attempt)), nil
	}
	now, err := r.values(ctx)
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
		return nil, fmt.Errorf("%s is installed and %s. The chart says a new value loses what the old one protects (rotate: never), so differently apply does not make another. %s",
			w.installed, what, r.restore(secret.Name))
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
		// Going back: the platform would run the older chart on a schema
		// the newer one migrated. Only a chart that says its migration can
		// be undone may do that.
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
	known, err := w.knownConnections(ctx, r, have)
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

// knownConnections are the connections that can be read without changing
// anything: a need the person runs, a container that already has its
// password, and what the cloud runs once nothing of it is left to create.
// have is the stack's Secrets as r read them.
func (w *stackWork) knownConnections(ctx context.Context, r stackReader, have map[string]map[string][]byte) (map[string]chart.Connection, error) {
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
		// A bucket on Azure served through a gateway: known once the
		// gateway's key is made.
		if err := w.knownGateways(ctx, r, known); err != nil {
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
			have, _, err := r.secret(ctx, w.name+"-"+n.Name)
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

// clusterStack is a stack's Helm release and Secrets in its namespace.
type clusterStack struct{ kube, namespace, name, chartName string }

func (w *stackWork) clusterStack() clusterStack {
	return clusterStack{kube: w.kube, namespace: w.dep.Namespace, name: w.name, chartName: w.chartName}
}

func (c clusterStack) release(ctx context.Context) (*installedRelease, error) {
	return helmRelease(ctx, c.kube, c.namespace, c.name, c.chartName)
}

func (c clusterStack) values(ctx context.Context) (map[string]string, error) {
	return releaseValues(ctx, c.kube, c.namespace, c.name)
}

func (c clusterStack) secret(ctx context.Context, name string) (map[string][]byte, map[string]string, error) {
	return readSecretObject(ctx, c.kube, c.namespace, name)
}

func (c clusterStack) unfinished(r *installedRelease) error {
	return fmt.Errorf("Helm says the release is %s: another install or update of it has not finished. helm status %s --kube-context %s -n %s shows it; if nothing is running, helm rollback %s --kube-context %s -n %s ends it",
		r.status, c.name, c.kube, c.namespace, c.name, c.kube, c.namespace)
}

func (c clusterStack) restore(secret string) string {
	return fmt.Sprintf("Put the old value back from a backup of the Secret (kubectl --context %s -n %s get secret %s shows what is there). If that data is gone for good, set a value of your own for the key, or helm uninstall the release and apply for a new installation",
		c.kube, c.namespace, secret)
}
