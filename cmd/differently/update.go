package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/updates"
)

// differently update moves stacks to the newest version their range and
// their signed feed allow (docs/stacks/updates.md). With --due it is the
// updater: what the CronJob in the cluster runs, and what an external
// runner runs on a schedule.

func updateCmd() *cobra.Command {
	var file, stack string
	var due, check, retry, inCluster bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Move stacks to the newest version their range and signed feed allow",
		Long: `Move each stack whose version is a range, such as ^1.4.0, to the newest version
it allows, through the same steps as differently apply: the database snapshot,
the Secret, the migration hook and the rolling restart. The application is then
watched (updates.watch, 5m by default), and rolled back if it does not stay
ready and its chart says the migration can be undone.

The versions come from the chart's signed update feed when the stack trusts one,
and else from the registry's tags. Run by a person, it takes a version that asks
for something the installed one did not (a need, an input, a Secret key you
supply), once the setup file gives it; the updater leaves such a version for a
person.

--due makes it the updater: it acts only on stacks with updates.auto, only inside
their window, and only from a signed feed. The CronJob that differently apply
installs in the cluster runs it; anything that runs commands on a schedule can
run it for stacks with updates.runner: external.

--check says what would be updated, and what the last update did, and changes
nothing. --retry tries again a version an earlier update failed on, which is
otherwise held.

` + docsBase + `stacks/updates/`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if inCluster {
				if err := writeInClusterKubeconfig(); err != nil {
					return err
				}
				if err := signInWithWorkloadIdentity(cmd.Context()); err != nil {
					return err
				}
			}
			file, err := setupFilePath(cmd, "file")
			if err != nil {
				return err
			}
			d, err := readApplyFile(file)
			if err != nil {
				return err
			}
			if d.manifest == nil || len(d.manifest.Stacks) == 0 {
				return fmt.Errorf("%s has no stacks", file)
			}
			runner := chart.RunnerExternal
			if os.Getenv("DIFFERENTLY_UPDATER") == chart.RunnerCluster {
				runner = chart.RunnerCluster
			}
			if retry && due {
				return errors.New("--retry is for a person: the updater never tries a held version again")
			}
			o := updateOptions{due: due, check: check, retry: retry, runner: runner, out: cmd.OutOrStdout()}
			srv := &stackServer{c: cli(), pools: map[string]bool{}, templates: map[string]bool{}}
			return runUpdates(ctx(), d.manifest, file, stack, srv, o)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file (default: the installation's differently.yaml)")
	cmd.Flags().StringVar(&stack, "stack", "", "update only this stack")
	cmd.Flags().BoolVar(&due, "due", false, "act as the updater: only stacks with updates.auto, inside their window, from a signed feed")
	cmd.Flags().BoolVar(&check, "check", false, "say what would be updated, and change nothing")
	cmd.Flags().BoolVar(&retry, "retry", false, "try again a version an earlier update failed on")
	cmd.Flags().BoolVar(&inCluster, "in-cluster", false, "reach the cluster with the pod's own service account (the updater's CronJob passes it)")
	_ = cmd.Flags().MarkHidden("in-cluster")
	return cmd
}

type updateOptions struct {
	due, check bool
	// retry takes held versions as candidates again.
	retry bool
	// runner is who runs this command: cluster in the updater's pod,
	// external anywhere else.
	runner string
	out    io.Writer
}

// runUpdates updates every stack it is asked to, and fails when one failed.
func runUpdates(ctx context.Context, m *manifest.Manifest, file, only string, srv *stackServer, o updateOptions) error {
	var names []string
	for _, name := range manifest.Names(m.Stacks) {
		s := m.Stacks[name]
		switch {
		case only != "" && name != only:
		case o.due && (s.Updates == nil || !s.Updates.Auto):
		case !o.due && only == "" && !chart.IsRange(s.Version):
		default:
			names = append(names, name)
		}
	}
	if only != "" && len(names) == 0 {
		if _, ok := m.Stacks[only]; !ok {
			return fmt.Errorf("%s has no stack %q", file, only)
		}
		return fmt.Errorf("stack %s has no updates.auto, so --due leaves it alone", only)
	}
	if len(names) == 0 {
		what := "a version range"
		if o.due {
			what = "updates.auto"
		}
		fmt.Fprintf(o.out, "No stack in %s has %s.\n", file, what)
		return nil
	}
	var failed []string
	for _, name := range names {
		lines, err := updateStack(ctx, m, file, name, srv, o)
		fmt.Fprintf(o.out, "stack/%s\n", name)
		for _, l := range lines {
			fmt.Fprintf(o.out, "    %s\n", l)
		}
		if err != nil {
			fmt.Fprintf(o.out, "    failed: %v\n", err)
			failed = append(failed, name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the update of %s failed", strings.Join(failed, ", "))
	}
	return nil
}

// candidate is one version an update may move to.
type candidate struct{ version, digest string }

// most versions are tried in one run, newest first, when the newer ones
// cannot be taken from the installed one.
const maxTried = 5

// updateStack updates one stack and says what it did, line by line.
func updateStack(ctx context.Context, m *manifest.Manifest, file, name string, srv *stackServer, o updateOptions) ([]string, error) {
	s := m.Stacks[name]
	if !chart.IsRange(s.Version) {
		return []string{fmt.Sprintf("version %s is one version, so there is nothing to choose; write a range such as ^%s to update", s.Version, strings.TrimPrefix(s.Version, "v"))}, nil
	}
	r, err := chart.ParseRange(s.Version)
	if err != nil {
		return nil, err
	}
	by := "a person, with differently update"
	if o.due {
		if s.Updates.RunnerOf() != o.runner {
			return []string{fmt.Sprintf("left to the %s runner (updates.runner)", s.Updates.RunnerOf())}, nil
		}
		win, err := updates.ParseWindow(s.Updates.Window)
		if err != nil {
			return nil, err
		}
		if open, _ := win.Open(timeNow()); !open {
			return []string{fmt.Sprintf("outside its window (%s); it next opens at %s", win, win.Next(timeNow()).Format("Mon 2 Jan 15:04 MST"))}, nil
		}
		by = "the updater in the cluster"
		if o.runner == chart.RunnerExternal {
			by = "an external runner, with differently update --due"
		}
	}
	kube, _, err := stackKube(ctx, m, s)
	if err != nil {
		return nil, err
	}
	ns := stackNamespace(name, s)
	rel, err := helmRelease(ctx, kube, ns, name, "")
	if err != nil {
		return nil, err
	}
	if rel == nil || rel.version == "" {
		return nil, errors.New("it is not installed: differently apply installs it, and updates follow")
	}
	if rel.status != "deployed" && rel.status != "failed" {
		return nil, fmt.Errorf("Helm says the release is %s: another install or update has not finished", rel.status)
	}
	installed := rel.version
	st, err := readUpdateStore(ctx, kube, ns, name)
	if err != nil {
		return nil, err
	}
	if st == nil {
		st = &updateStore{}
	}
	now := timeNow().UTC()
	save := func() error {
		if o.check {
			return nil
		}
		st.Checked = &now
		return writeUpdateStore(ctx, kube, ns, name, st)
	}

	feed, err := readFeed(ctx, s, st)
	if err != nil {
		st.Notes = []string{err.Error()}
		_ = save()
		return nil, err
	}
	var lines, notes []string
	if o.check && st.Last != nil {
		lines = append(lines, st.Last.line())
	}
	if next := r.Breaking(installed); o.check && next != "" {
		lines = append(lines, fmt.Sprintf("the range %s also takes %s and later, which npm's ^ counts as breaking: an update takes one when its chart's update.from allows it and it asks for nothing new. ^%s keeps to versions before %s", r, next, strings.TrimPrefix(installed, "v"), next))
	}
	var cands []candidate
	if feed == nil {
		if o.due {
			return nil, errors.New("an update without a person needs a signed feed, and this stack trusts none: the installed chart names no update.feed, and the setup file gives no updates.feed and updates.keys")
		}
		tags, err := registryVersions(ctx, s)
		if err != nil {
			return nil, err
		}
		for _, v := range r.Filter(tags) {
			if chart.VersionBefore(installed, v) {
				cands = append(cands, candidate{version: v})
			}
		}
		lines = append(lines, "versions from the registry's tags: the chart publishes no signed feed, so nothing proves who published them")
	} else {
		st.Sequence = feed.Sequence
		if f := feed.Find(installed); f != nil && f.Yanked {
			lines = append(lines, fmt.Sprintf("the installed %s was yanked by its author", installed))
		}
		uid, err := toolRun(ctx, "kubectl", "--context", kube, "get", "namespace", ns, "-o", "jsonpath={.metadata.uid}")
		if err != nil {
			return nil, fmt.Errorf("kubectl could not read the namespace %s: %w", ns, err)
		}
		channel := ""
		if s.Updates != nil {
			channel = s.Updates.Channel
		}
		held := setOf(st.Held)
		if o.retry {
			held = nil
		}
		take, skipped := feed.Candidates(updates.Want{Range: r, Channel: channel, Installed: installed,
			Held: held, Seed: strings.TrimSpace(uid) + "/" + name})
		if !o.due && !o.retry {
			for i, s := range skipped {
				if strings.HasSuffix(s, ": held, an earlier update to it failed") {
					skipped[i] = s + ": differently update --retry tries it again"
				}
			}
		}
		notes = append(notes, skipped...)
		for _, t := range take {
			cands = append(cands, candidate{version: strings.TrimPrefix(t.Version, "v"), digest: t.Digest})
		}
	}
	if len(cands) == 0 {
		st.Next, st.Notes = "", notes
		if err := save(); err != nil {
			return nil, err
		}
		return append(append(lines, fmt.Sprintf("up to date: %s is the newest version it may take", installed)), notes...), nil
	}

	for i, c := range cands {
		if i == maxTried {
			notes = append(notes, fmt.Sprintf("%d older versions were not tried in this run", len(cands)-maxTried))
			break
		}
		w, details, err := readStackAt(ctx, m, file, name, srv, &stackPin{version: c.version, digest: c.digest})
		var from errUpdateFrom
		switch {
		case errors.As(err, &from):
			notes = append(notes, fmt.Sprintf("%s: takes updates from %s on, and %s is installed", c.version, from.oldest, installed))
			continue
		case err != nil:
			notes = append(notes, fmt.Sprintf("%s: %s", c.version, firstLine(err.Error())))
			continue
		}
		if o.runner == chart.RunnerCluster {
			if why := inClusterRefusal(w); why != "" {
				notes = append(notes, fmt.Sprintf("%s: %s", c.version, why))
				continue
			}
		}
		asks := asksOf(w)
		switch extra := newAsks(st.Asks, asks); {
		case st.Asks == nil && o.due:
			notes = append(notes, fmt.Sprintf("%s: there is no record of what the installed version asks; differently apply records it, and updates follow", c.version))
			st.Next, st.Notes = c.version, notes
			_ = save()
			return append(lines, notes...), nil
		case len(extra) > 0 && st.Asks != nil && o.due:
			notes = append(notes, fmt.Sprintf("%s asks for %s, which a person decides: give it in the setup file if it needs a value, then run differently update --check and differently update", c.version, strings.Join(extra, "; ")))
			continue
		case len(extra) > 0 && st.Asks != nil:
			lines = append(lines, fmt.Sprintf("%s asks for %s, which the installed version did not", c.version, strings.Join(extra, "; ")))
		}

		if o.check {
			lines = append(lines, fmt.Sprintf("would update %s → %s", installed, c.version))
			for _, d := range details {
				lines = append(lines, "  "+d)
			}
			if w.taggedImages != "" && c.digest != "" {
				lines = append(lines, "  images: "+w.taggedImages+". The feed's signature fixes the chart, and the chart fixes these only by tag")
			}
			return append(lines, notes...), nil
		}

		fmt.Fprintf(stackProgress, "Updating %s from %s to %s\n", name, installed, c.version)
		if err := deployStack(ctx, w); err != nil {
			st.Held = appendNew(st.Held, c.version)
			st.Last = &updateResult{At: now, From: installed, To: c.version, Result: "failed", Detail: firstLine(err.Error()), By: by}
			st.Notes = notes
			_ = save()
			return lines, fmt.Errorf("to %s: %w. %s is held: it is not tried again, and a person decides", c.version, err, c.version)
		}
		watch := manifest.WatchOf(s.Updates)
		fmt.Fprintf(stackProgress, "Watching %s for %s\n", name, watch)
		if err := watchRelease(ctx, kube, ns, name, watch); err != nil {
			st.Held = appendNew(st.Held, c.version)
			result := &updateResult{At: now, From: installed, To: c.version, By: by}
			var outcome error
			if reversible(w.desc) {
				fmt.Fprintf(stackProgress, "Rolling %s back to %s\n", name, installed)
				if _, rerr := installExec(ctx, "helm rollback "+name, nil, "helm", "rollback", name, "--kube-context", kube, "--namespace", ns, "--wait", "--timeout", "10m"); rerr != nil {
					result.Result, result.Detail = "failed", fmt.Sprintf("%v; the rollback failed too: %v", err, rerr)
					outcome = fmt.Errorf("%s did not stay healthy (%v), and rolling back failed: %w", c.version, err, rerr)
				} else {
					result.Result, result.Detail = "rolled-back", err.Error()
					outcome = fmt.Errorf("%s did not stay healthy (%v), so it was rolled back to %s and is held", c.version, err, installed)
				}
			} else {
				result.Result, result.Detail = "failed", err.Error()+"; its migration cannot be undone, so it was not rolled back"
				outcome = fmt.Errorf("%s did not stay healthy (%v). Its migration cannot be undone, so it was left in place and is held: a person decides", c.version, err)
			}
			st.Last, st.Notes = result, notes
			_ = save()
			return lines, outcome
		}
		// The version that is now installed was checked against the feed:
		// its keys are the ones trusted from here on.
		if w.desc != nil {
			st.Feed, st.Keys = w.desc.Update.Feed, w.desc.Update.Keys
		}
		st.Asks = asks
		st.Held = slices.DeleteFunc(st.Held, func(v string) bool { return v == c.version })
		st.Last = &updateResult{At: now, From: installed, To: c.version, Result: "updated", By: by}
		st.Next, st.Notes = "", notes
		if err := save(); err != nil {
			return nil, err
		}
		return append(append(lines, fmt.Sprintf("updated %s → %s, and it stayed healthy for %s", installed, c.version, watch)), notes...), nil
	}
	st.Next, st.Notes = "", notes
	if err := save(); err != nil {
		return nil, err
	}
	return append(append(lines, fmt.Sprintf("%s stays: no newer version can be taken now", installed)), notes...), nil
}

// reversible says whether rolling a chart back is safe: its migration can
// be undone, or it has none.
func reversible(d *chart.Description) bool {
	if d == nil {
		return false
	}
	m := d.Update.Migration
	return m == nil || (m.Reversible != nil && *m.Reversible)
}

// newAsks is what want asks that have did not.
func newAsks(have, want []string) []string {
	var out []string
	for _, a := range want {
		if !slices.Contains(have, a) {
			out = append(out, a)
		}
	}
	return out
}

func setOf(s []string) map[string]bool {
	out := map[string]bool{}
	for _, v := range s {
		out[v] = true
	}
	return out
}

func appendNew(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

var (
	// watchEvery is how often a watched release is read.
	watchEvery = 10 * time.Second
	watchSleep = func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}
)

// watchRelease reads a release's workloads until d has passed, and fails
// when one stops being ready for three readings in a row.
func watchRelease(ctx context.Context, kube, namespace, name string, d time.Duration) error {
	services, err := releaseServices(ctx, kube, namespace, name)
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return nil
	}
	deadline := timeNow().Add(d)
	bad := 0
	for {
		down, err := notReady(ctx, kube, namespace, services)
		if err != nil {
			return err
		}
		if len(down) > 0 {
			bad++
			if bad >= 3 {
				return fmt.Errorf("%s stopped being ready", strings.Join(down, ", "))
			}
		} else {
			bad = 0
		}
		if !timeNow().Before(deadline) && bad == 0 {
			return nil
		}
		if err := watchSleep(ctx, watchEvery); err != nil {
			return err
		}
	}
}

// notReady names the workloads that have fewer ready pods than they ask
// for.
func notReady(ctx context.Context, kube, namespace string, services []string) ([]string, error) {
	args := append([]string{"--context", kube, "--namespace", namespace, "get"}, services...)
	out, err := toolRun(ctx, "kubectl", append(args, "-o", "json")...)
	if err != nil {
		return nil, fmt.Errorf("kubectl could not read the services: %w", err)
	}
	var list struct {
		Kind  string            `json:"kind"`
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("kubectl get: %w", err)
	}
	items := list.Items
	if list.Kind != "List" {
		items = []json.RawMessage{json.RawMessage(out)}
	}
	var down []string
	for _, raw := range items {
		var o struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Replicas *int `json:"replicas"`
			} `json:"spec"`
			Status struct {
				ReadyReplicas          int `json:"readyReplicas"`
				DesiredNumberScheduled int `json:"desiredNumberScheduled"`
				NumberReady            int `json:"numberReady"`
			} `json:"status"`
		}
		if err := json.Unmarshal(raw, &o); err != nil {
			return nil, err
		}
		want, ready := 1, o.Status.ReadyReplicas
		switch o.Kind {
		case "DaemonSet":
			want, ready = o.Status.DesiredNumberScheduled, o.Status.NumberReady
		default:
			if o.Spec.Replicas != nil {
				want = *o.Spec.Replicas
			}
		}
		if ready < want {
			down = append(down, fmt.Sprintf("%s/%s (%d of %d ready)", strings.ToLower(o.Kind), o.Metadata.Name, ready, want))
		}
	}
	return down, nil
}
