package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/updates"
)

// Automatic updates (docs/stacks/updates.md): a stack's version may be a
// range, and its updater moves it to the newest version a signed feed and
// the range allow. What a stack has accepted from its feed is kept in the
// cluster, in the ConfigMap <stack>-updates, so the CLI on any machine and
// the updater in the cluster read the same record.

// stackKube is the kubectl context a stack deploys to, and the words diff
// uses for it.
func stackKube(ctx context.Context, m *manifest.Manifest, s chart.Stack) (kube, where string, err error) {
	where = "kubectl context " + s.Context
	kube = s.Context
	if kube == "" {
		f, err := infraFromManifest(m)
		if err != nil {
			return "", "", err
		}
		// Every target has a kubectl context of its own: the file refuses
		// two targets that name one cluster, and AWS and Azure contexts
		// carry the target's name. So the context says which cluster.
		for _, t := range f.Targets {
			if t.Name == s.Target {
				kube = f.infraContext(t)
				if t.Cloud == "gcp" {
					// kubectl and helm reach GKE through this plugin, and
					// fail without it in words that do not name it.
					if _, err := toolLook("gke-gcloud-auth-plugin"); err != nil {
						return "", "", errors.New("kubectl and helm reach a GKE cluster through gke-gcloud-auth-plugin, which is not installed: gcloud components install gke-gcloud-auth-plugin")
					}
				}
			}
		}
		where = fmt.Sprintf("target %s (kubectl context %s)", s.Target, kube)
	}
	contexts, err := toolRun(ctx, "kubectl", "config", "get-contexts", "-o", "name")
	if err != nil {
		return "", "", fmt.Errorf("kubectl could not list its contexts: %w", err)
	}
	if !slices.Contains(strings.Fields(contexts), kube) {
		if s.Context != "" {
			return "", "", fmt.Errorf("kubectl has no context %s", kube)
		}
		return "", "", fmt.Errorf("kubectl is not connected to the cluster of target %s (no context %s): differently cloud apply creates the cluster and connects kubectl", s.Target, kube)
	}
	return kube, where, nil
}

// stackNamespace is the namespace a stack runs in.
func stackNamespace(name string, s chart.Stack) string {
	if s.Namespace != "" {
		return s.Namespace
	}
	return name
}

// updateStore is what a stack has accepted from its feed, and what its
// updater did last. It is kept in the cluster as the ConfigMap
// <stack>-updates.
type updateStore struct {
	// Feed and Keys are the feed and the keys to trust, from the chart a
	// person last applied or the updater last installed after checking it.
	Feed string   `json:"feed,omitempty"`
	Keys []string `json:"keys,omitempty"`
	// Sequence is the newest feed accepted: an older one is refused.
	Sequence int64 `json:"sequence,omitempty"`
	// Held are versions an update failed on; they are not tried again.
	Held []string `json:"held,omitempty"`
	// Asks is what the installed version asks of the person installing:
	// a version that asks for more waits for a person.
	Asks []string `json:"asks,omitempty"`
	// Checked is when the updater last looked.
	Checked *time.Time `json:"checked,omitempty"`
	// Last is what the last update did.
	Last *updateResult `json:"last,omitempty"`
	// Next is the newest version the feed allowed at the last check, "" when
	// the stack was current.
	Next string `json:"next,omitempty"`
	// Notes are why newer versions were not taken at the last check, one
	// line each.
	Notes []string `json:"notes,omitempty"`
	// Waiting are the newer versions the last check left for a person:
	// why, and what to do (update_holds.go).
	Waiting []updateHold `json:"waiting,omitempty"`
	// DowntimeAccepted is downtime a person accepted for the updater to
	// take inside the window, nil when none is.
	DowntimeAccepted *downtimeAcceptance `json:"downtimeAccepted,omitempty"`
}

// updateResult is one update's outcome.
type updateResult struct {
	At     time.Time `json:"at"`
	From   string    `json:"from,omitempty"`
	To     string    `json:"to,omitempty"`
	Result string    `json:"result"` // updated, rolled-back, failed, held, applied
	Detail string    `json:"detail,omitempty"`
	By     string    `json:"by,omitempty"` // the updater in the cluster, an external runner, a person
}

// line is the result in words, for differently update --check.
func (r *updateResult) line() string {
	result := map[string]string{"rolled-back": "rolled back"}[r.Result]
	if result == "" {
		result = r.Result
	}
	s := fmt.Sprintf("last: %s → %s %s, %s", r.From, r.To, result, r.At.Format("2 Jan 2006 15:04 MST"))
	if r.From == "" {
		s = fmt.Sprintf("last: %s %s, %s", r.To, result, r.At.Format("2 Jan 2006 15:04 MST"))
	}
	if r.By != "" {
		s += ", by " + r.By
	}
	if r.Detail != "" {
		s += ": " + r.Detail
	}
	return s
}

func updateStoreName(stack string) string { return stack + "-updates" }

// readUpdateStore reads a stack's record, nil when it has none.
func readUpdateStore(ctx context.Context, kube, namespace, stack string) (*updateStore, error) {
	out, err := toolRun(ctx, "kubectl", "--context", kube, "--namespace", namespace, "get", "configmap", updateStoreName(stack), "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("kubectl could not read the ConfigMap %s: %w", updateStoreName(stack), err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &cm); err != nil {
		return nil, fmt.Errorf("the ConfigMap %s: %w", updateStoreName(stack), err)
	}
	st := &updateStore{}
	if raw := cm.Data["state.json"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), st); err != nil {
			return nil, fmt.Errorf("the ConfigMap %s holds a record that is not JSON: %w", updateStoreName(stack), err)
		}
	}
	return st, nil
}

func writeUpdateStore(ctx context.Context, kube, namespace, stack string, st *updateStore) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return kubectlApply(ctx, "record the update state of "+stack, kube, map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": updateStoreName(stack), "namespace": namespace, "labels": map[string]any{
			"app.kubernetes.io/managed-by": "differently", "differently.dev/stack": stack}},
		"data": map[string]any{"state.json": string(b)},
	})
}

// trustOf is the feed and the keys a stack trusts: the setup file's, or
// else the record's.
func trustOf(s chart.Stack, st *updateStore) (feed string, keys []ed25519.PublicKey, err error) {
	var raw []string
	if st != nil {
		feed, raw = st.Feed, st.Keys
	}
	if u := s.Updates; u != nil {
		if u.Feed != "" {
			feed = u.Feed
		}
		if len(u.Keys) > 0 {
			raw = u.Keys
		}
	}
	for _, k := range raw {
		pk, err := updates.ParseKey(k)
		if err != nil {
			return "", nil, err
		}
		keys = append(keys, pk)
	}
	return feed, keys, nil
}

// readFeed fetches and checks a stack's signed feed. It returns nil, nil
// when the stack trusts no feed.
func readFeed(ctx context.Context, s chart.Stack, st *updateStore) (*updates.Feed, error) {
	address, keys, err := trustOf(s, st)
	if err != nil {
		return nil, err
	}
	if address == "" || len(keys) == 0 {
		return nil, nil
	}
	env, err := feedFetch(ctx, address)
	if err != nil {
		return nil, err
	}
	var seq int64
	if st != nil {
		seq = st.Sequence
	}
	f, err := updates.Verify(env, updates.Trust{Keys: keys, Chart: s.Release, Sequence: seq, Now: timeNow()})
	if err != nil {
		return nil, fmt.Errorf("the update feed %s: %w", address, err)
	}
	return f, nil
}

var (
	feedFetch = func(ctx context.Context, address string) ([]byte, error) { return updates.Fetch(ctx, nil, address) }
	tagList   = func(ctx context.Context, ref, user, password string) ([]string, error) {
		return updates.ListTags(ctx, nil, ref, user, password)
	}
	timeNow = time.Now
)

// registryVersions lists a chart's versions from its registry's tags.
func registryVersions(ctx context.Context, s chart.Stack) ([]string, error) {
	var user, password string
	if s.Registry != nil {
		var err error
		if _, user, password, err = registrySignIn(s); err != nil {
			return nil, err
		}
	}
	tags, err := tagList(ctx, s.Release, user, password)
	if err != nil {
		return nil, fmt.Errorf("could not list the versions of %s: %w", s.Release, err)
	}
	return tags, nil
}

// resolveStackRange is the version a ranged stack deploys when a person
// applies: the installed one while it is in the range, so an unrelated
// change never brings a new version with it, or else the newest the range
// allows. The digest is the signed feed's for that version, "" when no
// feed is trusted.
func resolveStackRange(ctx context.Context, m *manifest.Manifest, name string, s chart.Stack, p stackPlatform, locate func() (stackPlace, error)) (version, digest, line string, err error) {
	r, err := chart.ParseRange(s.Version)
	if err != nil {
		return "", "", "", fmt.Errorf("version: %w", err)
	}
	at, err := locate()
	if err != nil {
		return "", "", "", err
	}
	installed := ""
	if rel, err := p.Installed(ctx, at, ""); err != nil {
		return "", "", "", err
	} else if rel != nil {
		installed = rel.version
	}
	rec, err := updateRecordAt(m, at)
	if err != nil {
		return "", "", "", err
	}
	st, err := rec.read(ctx)
	if err != nil {
		return "", "", "", err
	}
	feed, feedErr := readFeed(ctx, s, st)
	var available []string
	digests := map[string]string{}
	source := "the signed feed"
	switch {
	case feed != nil:
		available, digests = feedVersions(feed, s)
	case feedErr != nil && installed != "" && r.Contains(installed):
		// The feed could not be read; what is installed stays.
		return installed, "", fmt.Sprintf("version: %s is %s (installed); the update feed could not be read: %v", r, installed, feedErr), nil
	case feedErr != nil:
		return "", "", "", feedErr
	default:
		source = "the registry's tags"
		if available, err = registryVersions(ctx, s); err != nil {
			if installed != "" && r.Contains(installed) {
				return installed, "", fmt.Sprintf("version: %s is %s (installed); %v", r, installed, err), nil
			}
			return "", "", "", err
		}
	}
	newest := r.Newest(available)
	if installed != "" && r.Contains(installed) {
		v := strings.TrimPrefix(installed, "v")
		if newest != "" && chart.VersionBefore(v, newest) {
			line = fmt.Sprintf("version: %s is %s (installed); %s is the newest it allows, from %s: differently update takes it", r, v, newest, source)
			// A version an update failed on is not what update takes.
			if st != nil && slices.Contains(st.Held, newest) {
				held := setOf(st.Held)
				take := r.Newest(slices.DeleteFunc(slices.Clone(available), func(a string) bool { return held[a] }))
				line = fmt.Sprintf("version: %s is %s (installed); %s is the newest it allows, from %s, and it is held because an update to it failed: differently update --retry %s tries it again", r, v, newest, source, name)
				if take != "" && chart.VersionBefore(v, take) {
					line += fmt.Sprintf(", and differently update takes %s", take)
				}
			}
		}
		return v, digests[v], line, nil
	}
	if newest == "" {
		all := append([]string(nil), available...)
		chart.SortVersions(all)
		known := "none"
		if len(all) > 0 {
			known = "the newest is " + all[0]
		}
		return "", "", "", fmt.Errorf("version: no version of %s in %s is in the range %s (%s)", s.Release, source, r, known)
	}
	return newest, digests[newest], fmt.Sprintf("version: %s resolves to %s, the newest it allows, from %s", r, newest, source), nil
}

// feedVersions are the versions a signed feed offers a stack, on its
// channel and not yanked, and every version's chart digest.
func feedVersions(feed *updates.Feed, s chart.Stack) ([]string, map[string]string) {
	channel := ""
	if s.Updates != nil {
		channel = s.Updates.Channel
	}
	var available []string
	digests := map[string]string{}
	for _, rel := range feed.Releases {
		v := strings.TrimPrefix(rel.Version, "v")
		digests[v] = rel.Digest
		if c := rel.ChannelOf(); !rel.Yanked && (c == updates.Stable || c == channel) {
			available = append(available, v)
		}
	}
	return available, digests
}

// rangeForChoice is the version of a ranged stack whose chart the rules
// read before they say where it runs: the one installed on the target's
// container service while it is in the range, so a new or a broken release
// never moves a deployed stack, or else the newest the range allows. What
// is deployed is resolved again where the stack runs, and its chart checked
// against that platform.
func rangeForChoice(ctx context.Context, m *manifest.Manifest, name string, s chart.Stack) (version, digest string, err error) {
	service := platform.Service(manifest.PlatformStack(m, s).Cloud)
	if sp := stackPlatforms[service]; service != "" && sp != nil && platformBuilt(service) {
		locate := func() (stackPlace, error) { return sp.Locate(ctx, m, name, s) }
		version, digest, _, err = resolveStackRange(ctx, m, name, s, sp, locate)
		return version, digest, err
	}
	return newestInRange(ctx, s)
}

// newestInRange is the newest version a stack's range allows, before
// anything says where the stack runs: from the feed the setup file trusts,
// or else the registry's tags. The rules read its chart; the version
// deployed is resolved where the stack runs (resolveStackRange).
func newestInRange(ctx context.Context, s chart.Stack) (version, digest string, err error) {
	r, err := chart.ParseRange(s.Version)
	if err != nil {
		return "", "", fmt.Errorf("version: %w", err)
	}
	feed, err := readFeed(ctx, s, nil)
	if err != nil {
		return "", "", err
	}
	var available []string
	digests := map[string]string{}
	source := "the signed feed"
	if feed != nil {
		available, digests = feedVersions(feed, s)
	} else {
		source = "the registry's tags"
		if available, err = registryVersions(ctx, s); err != nil {
			return "", "", err
		}
	}
	newest := r.Newest(available)
	if newest == "" {
		return "", "", fmt.Errorf("version: no version of %s in %s is in the range %s", s.Release, source, r)
	}
	return newest, digests[newest], nil
}

// stackChartVerified pulls one chart version and checks that its archive
// has the sha256 the signed feed gives, before anything reads it.
func stackChartVerified(ctx context.Context, file, name string, s chart.Stack, digest string) (string, error) {
	cache, err := manifest.CacheDir(file)
	if err != nil {
		return "", err
	}
	base := filepath.Join(cache, "charts", name)
	key := sha256.Sum256([]byte(s.Release + "\x00" + s.Version + "\x00" + digest))
	into := filepath.Join(base, fmt.Sprintf("verified-%x", key))
	if dir := pulledChart(into); dir != "" {
		return dir, nil
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(base, ".pull-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	archives := filepath.Join(staging, "archive")
	pull := []string{"pull", s.Release, "--version", s.Version, "--destination", archives}
	if s.Registry != nil {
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
			return "", fmt.Errorf("helm could not sign in to %s with registry.username and registry.password: check both, and that the password may read packages there", host)
		}
		pull = append(pull, "--registry-config", config)
	}
	if err := os.MkdirAll(archives, 0o755); err != nil {
		return "", err
	}
	fmt.Fprintf(stackProgress, "Pulling %s %s\n", s.Release, s.Version)
	if _, err := installExec(ctx, "pull the chart "+s.Release, nil, "helm", pull...); err != nil {
		return "", err
	}
	entries, _ := os.ReadDir(archives)
	if len(entries) != 1 {
		return "", fmt.Errorf("helm pulled %s %s and left %d files, not one chart archive", s.Release, s.Version, len(entries))
	}
	b, err := os.ReadFile(filepath.Join(archives, entries[0].Name()))
	if err != nil {
		return "", err
	}
	if got := updates.Digest(b); got != digest {
		return "", &errChartDigest{release: s.Release, version: s.Version, got: got, signed: digest}
	}
	tree := filepath.Join(staging, "chart")
	if err := untarChart(b, tree); err != nil {
		return "", fmt.Errorf("the chart %s %s: %w", s.Release, s.Version, err)
	}
	dir := pulledChart(tree)
	if dir == "" {
		return "", fmt.Errorf("the chart archive of %s %s holds no Chart.yaml", s.Release, s.Version)
	}
	if err := os.Rename(tree, into); err != nil {
		if winner := pulledChart(into); winner != "" {
			return winner, nil
		}
		return "", err
	}
	return filepath.Join(into, filepath.Base(dir)), nil
}

// untarChart unpacks a chart archive. It writes regular files and folders
// only, inside dir, and refuses an archive larger than Helm's own limit.
func untarChart(archive []byte, dir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("not a gzip archive: %w", err)
	}
	tr := tar.NewReader(gz)
	const limit = 100 << 20
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("not a tar archive: %w", err)
		}
		// A chart's files never need "..": refusing any name with it keeps
		// every file inside dir.
		if !filepath.IsLocal(h.Name) || strings.Contains(h.Name, "..") {
			return fmt.Errorf("the archive names a file outside itself: %s", h.Name)
		}
		target := filepath.Join(dir, filepath.Clean(h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > limit {
				return errors.New("the archive is larger than 100 MiB")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, io.LimitReader(tr, h.Size))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
	}
}

// asksOf is what a version asks of the person installing, as lines that
// can be compared: each need and how it is met, each Secret key they
// supply, each part. A newer version that asks for more is not taken by
// an updater: a person decides how to meet it.
func asksOf(w *stackWork) []string {
	var out []string
	for _, n := range w.dep.Needs {
		out = append(out, fmt.Sprintf("need %s: %s, %s", n.Name, n.Type, n.How))
	}
	for _, sec := range w.dep.AllSecrets() {
		for _, k := range sec.Keys {
			if k.From == chart.Supplied || k.From == chart.Empty {
				out = append(out, fmt.Sprintf("key %s of %s: %s", k.Key, sec.Name, k.From))
			}
		}
	}
	for _, p := range w.dep.Parts {
		out = append(out, "part "+p)
	}
	slices.Sort(out)
	return out
}

// recordApplied keeps what a person deployed in the stack's record: the
// feed and keys of the chart they chose, and what it asks.
func recordApplied(ctx context.Context, m *manifest.Manifest, w *stackWork) error {
	if w.desc == nil {
		return nil
	}
	rec, err := updateRecordAt(m, w.at)
	if err != nil {
		return err
	}
	st, err := rec.read(ctx)
	if err != nil {
		return err
	}
	if st == nil {
		st = &updateStore{}
	}
	st.Feed, st.Keys = w.desc.Update.Feed, w.desc.Update.Keys
	st.Asks = asksOf(w)
	st.Held = slices.DeleteFunc(st.Held, func(v string) bool { return v == w.chartVersion })
	st.Last = &updateResult{At: timeNow().UTC(), From: w.installed, To: w.chartVersion, Result: "applied", By: "a person, with differently apply"}
	// What the last check left for a person is about the version that ran
	// before: a version this one reaches or passes no longer waits.
	st.Next, st.Notes = "", nil
	st.Waiting = slices.DeleteFunc(st.Waiting, func(h updateHold) bool { return !chart.VersionBefore(w.chartVersion, h.Version) })
	// Downtime accepted for a version this one reaches or passes has
	// nothing left to take.
	if a := st.DowntimeAccepted; a != nil && !chart.VersionBefore(w.chartVersion, a.Version) {
		st.DowntimeAccepted = nil
	}
	return rec.write(ctx, st)
}

// readStackRecord compares an installed stack's record with what its
// installed version trusts and asks. nil means they match.
func readStackRecord(ctx context.Context, m *manifest.Manifest, w *stackWork, entry chart.Stack) (*updaterChange, error) {
	if !wantsRecord(entry, w) {
		return nil, nil
	}
	rec, err := updateRecordAt(m, w.at)
	if err != nil {
		return nil, err
	}
	st, err := rec.read(ctx)
	if err != nil {
		return nil, err
	}
	asks := asksOf(w)
	feed, keys := w.desc.Update.Feed, w.desc.Update.Keys
	if st != nil && st.Feed == feed && slices.Equal(st.Keys, keys) && slices.Equal(st.Asks, asks) {
		return nil, nil
	}
	trusts := "no update feed"
	if feed != "" {
		trusts = "the update feed " + feed
	}
	return &updaterChange{
		details: []string{fmt.Sprintf("update record: %s keeps that the installed %s trusts %s, and what it asks", rec.name(), w.chartVersion, trusts)},
		apply: func(ctx context.Context) error {
			st, err := rec.read(ctx)
			if err != nil {
				return err
			}
			if st == nil {
				st = &updateStore{}
			}
			st.Feed, st.Keys, st.Asks = feed, keys, asks
			return rec.write(ctx, st)
		},
	}, nil
}

// wantsRecord says whether apply keeps an update record for a stack: one
// with a range, an updates block, or a chart that publishes a feed.
func wantsRecord(entry chart.Stack, w *stackWork) bool {
	return chart.IsRange(entry.Version) || entry.Updates != nil || (w.desc != nil && w.desc.Update.Feed != "")
}

// inClusterRefusal is why the updater in the cluster cannot update a
// stack, "" when it can. Managed needs are given to it where the target's
// cloud has a workload identity for its pod and every need's recipe says
// what the updater may do with it.
func inClusterRefusal(w *stackWork) string {
	for _, n := range w.dep.Needs {
		switch {
		case n.How == chart.Provided:
			return fmt.Sprintf("needs.%s asks this installation for sandboxes, and the updater in the cluster holds no key to it", n.Name)
		case n.How == "cloudflare" || n.How == "vercel":
			return fmt.Sprintf("needs.%s is deployed to %s, and the updater in the cluster holds no token for it", n.Name, n.How)
		case n.How == chart.Existing && n.Bucket != nil:
			return fmt.Sprintf("needs.%s is your own bucket, which the updater in the cluster cannot be given yet", n.Name)
		case n.How == chart.Managed && w.needs == nil:
			return fmt.Sprintf("needs.%s is the cloud's own %s, and the updater in the cluster was given nothing about it", n.Name, n.Type)
		}
	}
	if w.needs != nil {
		return w.needs.engine.UpdaterRefusal(w.needs.req)
	}
	return ""
}

// errChartDigest is a chart the registry sent that is not the one the
// signed feed names for its version: nothing of it is deployed.
type errChartDigest struct{ release, version, got, signed string }

func (e *errChartDigest) Error() string {
	return fmt.Sprintf("the chart %s %s the registry sent is %s, and the signed feed says %s: it is not the chart its author signed, so it is not deployed", e.release, e.version, e.got, e.signed)
}
