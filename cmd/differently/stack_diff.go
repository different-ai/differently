package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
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

// errSecretsDenied is in the error a container service's reader gives when
// the cloud refuses the signed-in identity the values of the stack's
// secrets and nothing else is wrong. The identity a pull request can take
// reads everything of a stack but its secrets, so `differently diff` does
// not fail on it: it compares the rest and names the stack after its list
// of changes (secretsReport). Everything else that reads a stack needs the
// secrets, and refuses.
var errSecretsDenied = errors.New("this identity may not read the stack's secrets")

// secretsReport collects, while one diff reads the stacks, those whose
// secrets the cloud refused this identity. A stack whose secrets alone
// differ is not in the list of changes, so diff names these after the
// list: a reader must be able to tell a diff that found nothing from one
// that could not look.
type secretsReport struct {
	mu     sync.Mutex
	stacks []string
}

type secretsReportKey struct{}

// withSecretsReport is ctx for a diff that goes on without the secrets it
// is refused, and the report it fills. Only `differently diff` reads
// stacks with it: with any other context a refused secret is an error.
func withSecretsReport(ctx context.Context) (context.Context, *secretsReport) {
	r := &secretsReport{}
	return context.WithValue(ctx, secretsReportKey{}, r), r
}

// notCompared are the stacks whose secrets were not compared, by name.
func (r *secretsReport) notCompared() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := slices.Clone(r.stacks)
	sort.Strings(out)
	return out
}

// line is what diff prints after its list of changes, "" when every
// stack's secrets were compared.
func (r *secretsReport) line() string {
	stacks := r.notCompared()
	if len(stacks) == 0 {
		return ""
	}
	return fmt.Sprintf("secrets of %s were not compared: this identity may not read them; apply compares them", strings.Join(stacks, ", "))
}

// withoutSecrets says whether the stack is read without its secrets after
// the cloud refused them with err: it is, and the stack is noted, when ctx
// is a diff's (withSecretsReport). Otherwise the refusal is the error.
func (w *stackWork) withoutSecrets(ctx context.Context, err error) error {
	r, ok := ctx.Value(secretsReportKey{}).(*secretsReport)
	if !ok {
		return fmt.Errorf("the identity signed in may not read the secrets of stack %s on %s, and only differently diff goes on without them: sign in as one that may. %s",
			w.name, w.at.Platform.Title(), strings.TrimPrefix(err.Error(), errSecretsDenied.Error()+": "))
	}
	w.secretsDenied = true
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.stacks, w.name) {
		r.stacks = append(r.stacks, w.name)
	}
	return nil
}

// secretsRead refuses to deploy a stack that was read without its secrets
// (withoutSecrets), before anything changes: a deployment compares and
// writes them, and nothing is deployed with a connection that lacks its
// password. Every container service's Apply starts with it.
func (w *stackWork) secretsRead() error {
	if w.secretsDenied {
		return fmt.Errorf("stack %s was read without its secrets, which the identity signed in for %s may not read: nothing was changed. Apply as an identity that may read them", w.name, w.platform.Name().Title())
	}
	return nil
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
	made, written := map[string][]string{}, map[string][]string{}
	var annotations map[string]string
	for i, secret := range w.dep.AllSecrets() {
		data, notes, err := r.secret(ctx, secret.Name)
		if errors.Is(err, errSecretsDenied) {
			if err := w.withoutSecrets(ctx, err); err != nil {
				return nil, err
			}
			break
		}
		if err != nil {
			return nil, err
		}
		have[secret.Name] = data
		made[secret.Name], written[secret.Name] = madeKeys(notes), writtenKeys(notes)
		if i == 0 {
			annotations = notes
		}
	}
	// Nothing below reads have, made or a sandboxes key when the secrets
	// could not be read: what they hold is not known, so nothing is said
	// to be missing, lost or changed.
	denied := w.secretsDenied
	if !denied {
		if w.sandboxes, err = readSandboxes(ctx, w.srv, w, have, annotations); err != nil {
			return nil, err
		}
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
		if denied {
			break
		}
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
	if !denied {
		secretLines, err := w.diffSecrets(ctx, r, have)
		switch {
		case (errors.Is(err, needs.ErrSecretDenied) || errors.Is(err, errSecretsDenied)) && w.at.Platform != platform.Cluster:
			// A need's password the cloud refuses this identity: what the
			// Secrets should hold is not known either. On a cluster the
			// release itself is a Secret, and nothing is read without it.
			if err := w.withoutSecrets(ctx, err); err != nil {
				return nil, err
			}
		case err != nil:
			return nil, err
		default:
			details = append(details, secretLines...)
			details = append(details, w.staleLines(have, written, made)...)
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

// diffSecrets compares the stack's Secrets, as r read them into have, with
// what they should hold now: a container need not started, a key that is
// missing, and a value that changed where it comes from (a password the
// cloud rotated, or the variable behind a supplied key). Names only.
func (w *stackWork) diffSecrets(ctx context.Context, r stackReader, have map[string]map[string][]byte) ([]string, error) {
	var details []string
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

// backupDaysLines say that the days the volume's daily backups are kept
// change. No chart value holds them, so the values' comparison cannot see
// it: each container service records the days it applied. kept is nil when
// the last apply recorded none (the stack had no volume), and then there is
// nothing to compare with.
func backupDaysLines(kept *int, want int) []string {
	if kept == nil || *kept == want {
		return nil
	}
	return []string{fmt.Sprintf("storage.backupDays: %s → %s", backupDaysWords(*kept), backupDaysWords(want))}
}

func backupDaysWords(days int) string {
	if days == 0 {
		return "0 (no backups)"
	}
	return strconv.Itoa(days)
}

// registryLines say that the registry sign-in a container service keeps
// is not the one the file gives now. A cluster keeps it in an image pull
// Secret and compares that; a container service keeps it in the cloud's
// secret store, where kept reads it: found is false when it is not there,
// and user "" where the platform keeps the name elsewhere. Without this a
// rotated token changed nothing in diff, no apply wrote it, and the next
// pull failed.
//
// installed says the stack is deployed. Before that nothing is compared
// and no reference is read, as for a need's connection or a key the person
// supplies: the line says the sign-in is written. Once installed a
// reference that cannot be read is the stack's problem, in the words a
// need's has. The comparison is in memory, a line names the registry
// alone, and a secret the cloud refuses this identity is one more that
// was not compared.
func (w *stackWork) registryLines(ctx context.Context, installed bool, kept func(context.Context) (user, password string, found bool, err error)) ([]string, error) {
	if w.stack.Registry == nil {
		return nil, nil
	}
	written := []string{fmt.Sprintf("registry sign-in: written for %s from registry.username and registry.password", w.stack.RegistryHost())}
	if line := ghcrOAuthToken(w.name, w.stack, "the stack's registry secret"); line != "" {
		written = append(written, line)
	}
	if !installed {
		return written, nil
	}
	host, user, password, err := registrySignIn(w.stack)
	if err != nil {
		return nil, err
	}
	hadUser, hadPassword, found, err := kept(ctx)
	switch {
	case errors.Is(err, errSecretsDenied):
		return nil, w.withoutSecrets(ctx, err)
	case err != nil:
		return nil, err
	case !found:
		return written, nil
	case hadPassword != password || (hadUser != "" && hadUser != user):
		changed := []string{fmt.Sprintf("registry sign-in: the sign-in to %s changed", host)}
		if line := ghcrOAuthToken(w.name, w.stack, "the stack's registry secret"); line != "" {
			changed = append(changed, line)
		}
		return changed, nil
	}
	return nil, nil
}
