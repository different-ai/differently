package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// Some changes stop a stack serving for a while (docs/stacks/deploy.md,
// "Downtime"). diff says so, with each reason; apply takes such a change
// only when a person accepts it, at a terminal or with --accept-downtime;
// and the updater never takes one on its own: that version waits for a
// person.

// The kinds of downtime.
const (
	// downtimeMigration is a migration the chart says the old version's
	// code cannot run on (update.migration.rolling: false).
	downtimeMigration = "migration"
	// downtimePlatform is a stack moving between platforms: a new
	// deployment, not an update in place.
	downtimePlatform = "platform"
	// downtimeScaleToZero is a service that starts scaling to zero, which
	// a platform reports from its Diff.
	downtimeScaleToZero = "scale-to-zero"
	// downtimeRollout is a platform's rollout that cannot keep the old
	// version serving until the new one is ready, which the platform
	// reports from its Diff.
	downtimeRollout = "rollout"
)

// downtimeReason is one reason applying a stack stops it serving.
type downtimeReason struct {
	Kind string `json:"kind"`
	Why  string `json:"why"`
}

// addDowntime records a reason. A platform's Diff calls it for what only
// the platform knows: a rollout that cannot keep the old version serving
// (downtimeRollout), or a service that starts scaling to zero
// (downtimeScaleToZero).
func (w *stackWork) addDowntime(kind, why string) {
	for _, r := range w.downtime {
		if r.Kind == kind && r.Why == why {
			return
		}
	}
	w.downtime = append(w.downtime, downtimeReason{Kind: kind, Why: why})
}

// downtimeLines are the reasons as diff prints them.
func downtimeLines(reasons []downtimeReason) []string {
	lines := make([]string, len(reasons))
	for i, r := range reasons {
		lines[i] = "downtime: " + r.Why
	}
	return lines
}

// neutralDowntime adds the reasons that do not depend on the platform,
// once the platform's Diff has said what is installed: diffInstalled sets
// w.installed and w.sourceChanged, and readStackAt calls this right after
// every platform's Diff, so a platform that compares in its own way is
// held to the same reasons.
func (w *stackWork) neutralDowntime(ctx context.Context) error {
	if w.installed != "" {
		if m := w.desc.Update.Migration; m != nil && m.Rolling != nil && !*m.Rolling && (w.installed != w.chartVersion || w.sourceChanged) {
			w.addDowntime(downtimeMigration, fmt.Sprintf("the chart says its migration is not rolling (update.migration.rolling: false): %s's code does not work on the schema %s migrates to, so the application is down from the migration until %s is ready", w.installed, w.chartVersion, w.chartVersion))
		}
		w.recreateDowntime()
		return nil
	}
	// Nothing recorded as installed: make sure, so that a platform whose
	// Diff forgot to say what runs cannot skip the migration's downtime.
	here, err := w.platform.Installed(ctx, w.at, w.chartName)
	if err != nil {
		return fmt.Errorf("could not read which version of the stack runs on %s, which decides whether the update needs downtime: %w", w.platform.Name().Title(), err)
	}
	if here != nil && here.version != "" {
		return fmt.Errorf("version %s of the stack runs on %s, and the platform's diff did not record it, so whether the update needs downtime is unknown: nothing is planned for it. The fault is in how Differently reads %s, not in the stack", here.version, w.platform.Name().Title(), w.platform.Name().Title())
	}
	from, version, err := w.installedElsewhere(ctx)
	if err != nil {
		return err
	}
	if from != "" {
		w.movedDNS = movedDNSLines(w.m, w.name, from)
		w.addDowntime(downtimePlatform, fmt.Sprintf("version %s runs on %s and this deploys the stack anew on %s: moving between platforms is a new deployment, not an update in place, and the application's address reaches the new one only once its DNS points there. The one on %s keeps running, and is billed, until you take it down there: Differently has no command that removes a stack yet", version, from.Title(), w.platform.Name().Title(), from.Title()))
	}
	return nil
}

// movedDNSLines say, for each DNS entry naming the stack, that its records
// point at the deployment on from until they are repointed, and how: the
// address a released deployment leaves behind can be given to someone
// else, and Differently never deletes a record.
func movedDNSLines(m *manifest.Manifest, stack string, from platform.Name) []string {
	if m == nil {
		return nil
	}
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(m.DNS)) {
		if m.DNS[name].Stack != stack {
			continue
		}
		lines = append(lines, fmt.Sprintf("dns: DNS entry %s names this stack, so the records cloud dns apply wrote for it point at the deployment on %s. After this apply, differently cloud dns diff %s names each one to repoint, with its current value for the entry's replace list; a record of another type is removed with the provider's own tools first, since Differently never deletes one. Left pointing at the old deployment once it is taken down, they lead to an address its platform may give to someone else", name, from.Title(), name))
	}
	return lines
}

// recreateDowntime adds a reason for each Deployment whose strategy is
// Recreate on ECS, where the translation keeps it: the service's tasks
// stop before the new ones start (a minimum healthy percent of 0), so the
// old and the new never run together and the Deployment does not answer
// in between. Which change rolls a service is the platform's to say, so
// every change to an installed stack carries the reason.
//
// Cloud Run and Container Apps start the new revision first: there the
// chart is refused when the Deployment mounts the volume, and the overlap
// is a note of the translation otherwise. On a cluster Kubernetes stops
// the pods itself, as the chart asks, and diff does not report it: it
// would leave every update of a chart that says Recreate for a person.
func (w *stackWork) recreateDowntime() {
	if w.form == nil || w.platform == nil || w.platform.Name() != platform.ECS {
		return
	}
	for _, o := range w.form.Objects {
		if o.Workload == nil || !o.Workload.Recreate {
			continue
		}
		// The form is rendered as the release "check": say the name the
		// stack's own release gives the Deployment.
		name := o.Name
		if rest, ok := strings.CutPrefix(name, "check-"); ok {
			name = w.name + "-" + rest
		} else if name == "check" {
			name = w.name
		}
		w.addDowntime(downtimeRollout, fmt.Sprintf("%s %s says strategy: Recreate: when this change rolls it, its tasks stop before the new ones start, so it does not answer in between", o.Kind, name))
	}
}

// installedElsewhere is the other platform the stack is installed on, and
// its version: "" when none. A platform that has no place for the stack
// on its target (Locate fails: a target without a cluster, say) cannot
// hold it.
func (w *stackWork) installedElsewhere(ctx context.Context) (platform.Name, string, error) {
	for _, n := range platform.All {
		q, ok := stackPlatforms[n]
		if !ok || n == w.platform.Name() {
			continue
		}
		at, err := q.Locate(ctx, w.m, w.name, w.stack)
		if err != nil {
			continue
		}
		rel, err := q.Installed(ctx, at, w.chartName)
		if err != nil {
			return "", "", fmt.Errorf("could not read whether the stack runs on %s, which a move from it would make a new deployment: %w", n.Title(), err)
		}
		if rel != nil && rel.version != "" {
			return n, rel.version, nil
		}
	}
	return "", "", nil
}

// withDowntime names the planned items that need downtime: "stack/a".
func withDowntime(items []planned) []string {
	var out []string
	for _, it := range items {
		if len(it.Downtime) > 0 && it.Action != actBlocked {
			out = append(out, it.Kind+"/"+it.Name)
		}
	}
	return out
}

// readyToRun is what every apply checks before it changes anything: no
// item needs downtime a person has not accepted, and every check an item
// carries (each stack's images, resolved again) passes.
func readyToRun(ctx context.Context, items []planned) error {
	var refused []string
	for _, it := range items {
		if len(it.Downtime) > 0 && !it.downtimeAccepted && len(it.steps) > 0 {
			why := make([]string, len(it.Downtime))
			for i, r := range it.Downtime {
				why[i] = r.Why
			}
			refused = append(refused, fmt.Sprintf("%s/%s needs downtime (%s)", it.Kind, it.Name, strings.Join(why, "; ")))
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("%s, and nobody has accepted it, so nothing was changed. At a terminal differently apply asks. Elsewhere, such as in CI, give it --accept-downtime", strings.Join(refused, "; "))
	}
	for _, it := range items {
		for _, check := range it.checks {
			if err := check(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}
