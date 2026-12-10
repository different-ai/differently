package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
)

// A chart version that stops reading a key leaves it in the stack's Secret
// unless something takes it away. Differently takes away only what it
// wrote: each Secret records, beside the keys it generated
// (madeAnnotation), the keys it wrote from the description
// (writtenAnnotation), on a cluster as the Secret's annotations and on a
// container service where that platform keeps the record of generated
// keys. A written key the description no longer reads is stale, and goes
// once the new version runs without it, each platform in its own way; a
// generated one is kept, since a later version may read it again; a key in
// neither record is someone else's and stays.

// lastAppliedAnnotation is where kubectl apply keeps the whole object it
// was last given, a Secret's values included, to compare the next one
// with.
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// keepsWritten says the platform keeps the record of written keys beside
// the stack's Secrets, and takes a stale key away. Every platform built
// does; one that does not takes no key away.
func (w *stackWork) keepsWritten() bool {
	switch w.at.Platform {
	case platform.Cluster, platform.ECS, platform.CloudRun, platform.ContainerApps:
		return true
	}
	return false
}

// keysWritten is one Secret's record of written keys as Apply leaves it,
// and the keys of it that are stale. data is the Secret as Apply writes it
// (chart.SecretData), have as it was, notes its records as they were. A
// stale key stays in the record until it is taken away. It says once
// which generated keys stay and, for a Secret from before the record,
// which keys the description does not read. changed says the record is
// not what notes hold.
func (w *stackWork) keysWritten(secret chart.SecretUse, data, have map[string][]byte, notes map[string]string, say func(string, ...any)) (written, stale []string, changed bool) {
	stale, kept := chart.Stale(secret.Keys, data, writtenKeys(notes), madeKeys(notes))
	written = slices.Compact(slices.Sorted(slices.Values(append(chart.Written(secret.Keys, data), stale...))))
	_, has := notes[writtenAnnotation]
	if !has && have != nil {
		w.sayUnread(secret, have, notes, say)
	}
	if len(kept) > 0 {
		say("Keeping %s in Secret %s: generated here, and Differently never takes away a generated value, though the description no longer reads it", strings.Join(kept, ", "), secret.Name)
	}
	return written, stale, !has || !slices.Equal(written, writtenKeys(notes))
}

// sayTaking says which keys of a Secret go, and, when there is one, what
// keeps or loses them.
func sayTaking(secret string, keys []string, after ...string) {
	line := fmt.Sprintf("Taking %s out of Secret %s: the description no longer reads them", strings.Join(keys, ", "), secret)
	if len(after) > 0 {
		line += ". " + after[0]
	}
	fmt.Fprintf(stackProgress, "  %s\n", line)
}

// sayChanged says why no stale key is taken away: the stack changed since
// the Apply that left them, by another apply or a rollback, whose version
// may read them again. The next apply decides.
func sayChanged(stale []stackSecret) {
	for _, s := range stale {
		fmt.Fprintf(stackProgress, "  Leaving %s in Secret %s: the stack changed since this version rolled out, and the next differently apply decides\n", strings.Join(s.stale, ", "), s.name)
	}
}

// stillWritten are the keys of stale that the record, as it is when they
// are taken away, says Differently wrote and did not generate: a record
// changed since Apply read it takes away no key it no longer names.
func stillWritten(stale []string, notes map[string]string) []string {
	written, made := writtenKeys(notes), madeKeys(notes)
	return slices.DeleteFunc(slices.Clone(stale), func(k string) bool { return !slices.Contains(written, k) || slices.Contains(made, k) })
}

// without is keys without those in gone.
func without(keys, gone []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return slices.Contains(gone, k) })
}

// annotate sets one annotation on an object made by secretObject.
func annotate(object map[string]any, key, value string) {
	meta := object["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	if annotations == nil {
		annotations = map[string]any{}
	}
	annotations[key] = value
	meta["annotations"] = annotations
}

// staleSecrets are the Secrets that hold stale keys.
func staleSecrets(secrets []stackSecret) []stackSecret {
	var stale []stackSecret
	for _, s := range secrets {
		if len(s.stale) > 0 {
			stale = append(stale, s)
		}
	}
	return stale
}

// removeStaleKeys takes the stale keys out of each Secret the last Apply
// left them in, each platform in its own way, and records the keys that
// are left. Apply runs it once the services run on the new version, and
// differently update once that version stayed healthy for its watch.
func (w *stackWork) removeStaleKeys(ctx context.Context) error {
	if len(w.stale) == 0 {
		return nil
	}
	var err error
	switch w.at.Platform {
	case platform.Cluster:
		err = w.removeStaleFromCluster(ctx)
	case platform.ECS:
		err = w.removeStaleFromECS(ctx)
	case platform.CloudRun:
		err = w.removeStaleFromCloudRun(ctx)
	case platform.ContainerApps:
		err = w.removeStaleFromContainerApps(ctx)
	default:
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w. The new version runs; the keys stay until differently apply takes them out", err)
	}
	w.stale = nil
	return nil
}

// removeStaleFromCluster takes the keys out with a merge patch that names
// them only: no value is sent, and a key that is already gone is not an
// error. The same patch takes away kubectl apply's copy of the last object
// it wrote (lastAppliedAnnotation), which still holds the removed values;
// the next write puts a copy back without them.
func (w *stackWork) removeStaleFromCluster(ctx context.Context) error {
	for _, s := range w.stale {
		left := without(s.written, s.stale)
		patch, err := removalPatch(s.stale, map[string]any{writtenAnnotation: strings.Join(left, ",")})
		if err != nil {
			return err
		}
		sayTaking(s.name, s.stale)
		if _, err := installExec(ctx, "take the keys the description no longer reads out of the Secret "+s.name, nil,
			"kubectl", "--context", w.kube, "--namespace", w.dep.Namespace, "patch", "secret", s.name, "--type", "merge", "-p", patch); err != nil {
			return err
		}
	}
	return nil
}

// removalPatch is the merge patch that takes keys out of a Secret, with
// the annotations to set beside it. It also takes away
// lastAppliedAnnotation: kubectl apply copies every value it writes there,
// so a key taken out of the data alone would stay readable in it.
func removalPatch(keys []string, annotations map[string]any) (string, error) {
	gone := map[string]any{}
	for _, k := range keys {
		gone[k] = nil
	}
	notes := map[string]any{lastAppliedAnnotation: nil}
	for k, v := range annotations {
		notes[k] = v
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": notes}, "data": gone})
	return string(patch), err
}

// sayUnread names, once, the keys of a Secret written before Differently
// kept the record of what it wrote, that the description does not read:
// Differently cannot tell them from keys someone else put there, so they
// stay, and the line says how to take them out where it can.
func (w *stackWork) sayUnread(secret chart.SecretUse, have map[string][]byte, notes map[string]string, say func(string, ...any)) {
	unread := chart.Unread(secret.Keys, have, madeKeys(notes))
	if len(unread) == 0 {
		return
	}
	line := fmt.Sprintf("Secret %s holds %s, which the description does not read. They were there before Differently recorded the keys it writes, so it leaves them",
		secret.Name, strings.Join(unread, ", "))
	if how := w.unreadHint(secret.Name, unread); how != "" {
		line += "; if nothing else reads them, " + how
	}
	say("%s", line)
}

// unreadHint says how to take keys out of a Secret by hand on the stack's
// platform, "" where there is nothing short to say. Every argument of a
// command it gives is quoted for a POSIX shell.
func (w *stackWork) unreadHint(secret string, keys []string) string {
	switch w.at.Platform {
	case platform.Cluster:
		patch, err := removalPatch(keys, nil)
		if err != nil {
			return ""
		}
		return fmt.Sprintf("take them out with: kubectl --context %s --namespace %s patch secret %s --type merge -p %s",
			shellQuote(w.kube), shellQuote(w.dep.Namespace), shellQuote(secret), shellQuote(patch))
	case platform.ECS:
		named := make([]string, len(keys))
		for i, k := range keys {
			named[i] = secret + "/" + k
		}
		return fmt.Sprintf("take %s out of the JSON of Secrets Manager secret %s with a new version of it", strings.Join(named, ", "), w.at.ECS.secretName(w.name))
	case platform.CloudRun:
		commands := make([]string, len(keys))
		for i, k := range keys {
			commands[i] = fmt.Sprintf("gcloud secrets delete %s --project=%s", shellQuote(cloudrun.SecretID(w.name, secret, k)), shellQuote(w.at.Cloud.Target.Account))
		}
		return "take them out, every version for good, with: " + strings.Join(commands, "; ")
	}
	return ""
}

// staleLines are diff's lines for the keys the description no longer
// reads, from each Secret's records. have and records are the Secrets as
// diff read them.
func (w *stackWork) staleLines(have map[string]map[string][]byte, written, made map[string][]string) []string {
	if !w.keepsWritten() {
		return nil
	}
	var lines []string
	for i, secret := range w.dep.AllSecrets() {
		label := "secret keys"
		if i > 0 {
			label = "secret " + secret.Name
		}
		stale, kept := chart.Stale(secret.Keys, have[secret.Name], written[secret.Name], made[secret.Name])
		if len(stale) > 0 {
			lines = append(lines, fmt.Sprintf("%s: %s → (removed); the description no longer reads them, and they go once the new version runs without them", label, strings.Join(stale, ", ")))
		}
		if len(kept) > 0 {
			lines = append(lines, fmt.Sprintf("%s: %s kept; the description no longer reads them, and Differently never takes away a value it generated", label, strings.Join(kept, ", ")))
		}
	}
	return lines
}
