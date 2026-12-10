package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// A chart version that stops reading a key leaves it in the stack's Secret
// unless something takes it away. Differently takes away only what it
// wrote: each Secret on a cluster records, beside the keys it generated
// (madeAnnotation), the keys it wrote from the description
// (writtenAnnotation). A written key the description no longer reads is
// stale, and goes once the new version runs without it; a generated one is
// kept, since a later version may read it again; a key in neither record
// is someone else's and stays.

// lastAppliedAnnotation is where kubectl apply keeps the whole object it
// was last given, a Secret's values included, to compare the next one
// with.
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// keepsWritten says the platform keeps the record of written keys beside
// the stack's Secrets. Only the cluster does so far: on a container
// service no key is taken away.
func (w *stackWork) keepsWritten() bool {
	return w.at.Platform == platform.Cluster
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
// left them in, and records the keys that are left. A merge patch names
// the keys only: no value is sent, and a key that is already gone is not an
// error. The same patch takes away kubectl apply's copy of the last object
// it wrote (lastAppliedAnnotation), which still holds the removed values;
// the next write puts a copy back without them.
func (w *stackWork) removeStaleKeys(ctx context.Context) error {
	for _, s := range w.stale {
		left := slices.DeleteFunc(slices.Clone(s.written), func(k string) bool { return slices.Contains(s.stale, k) })
		patch, err := removalPatch(s.stale, map[string]any{writtenAnnotation: strings.Join(left, ",")})
		if err != nil {
			return err
		}
		fmt.Fprintf(stackProgress, "  Taking %s out of Secret %s: the description no longer reads them\n", strings.Join(s.stale, ", "), s.name)
		if _, err := installExec(ctx, "take the keys the description no longer reads out of the Secret "+s.name, nil,
			"kubectl", "--context", w.kube, "--namespace", w.dep.Namespace, "patch", "secret", s.name, "--type", "merge", "-p", patch); err != nil {
			return fmt.Errorf("%w. The new version runs; the keys stay in the Secret until differently apply takes them out", err)
		}
	}
	w.stale = nil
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
// stay, and the line says how to take them out.
func (w *stackWork) sayUnread(secret chart.SecretUse, have map[string][]byte, notes map[string]string, say func(string, ...any)) {
	unread := chart.Unread(secret.Keys, have, madeKeys(notes))
	if len(unread) == 0 {
		return
	}
	patch, err := removalPatch(unread, nil)
	if err != nil {
		return
	}
	say("Secret %s holds %s, which the description does not read. They were there before Differently recorded the keys it writes, so it leaves them; if nothing else reads them, take them out with: kubectl --context %s --namespace %s patch secret %s --type merge -p '%s'",
		secret.Name, strings.Join(unread, ", "), w.kube, w.dep.Namespace, secret.Name, patch)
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
