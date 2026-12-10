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

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/updates"
)

// differently update moves stacks to the newest version their range and
// their signed feed allow (docs/stacks/updates.md). With --due it is the
// updater: what the CronJob in the cluster runs, and what an external
// runner runs on a schedule.

func updateCmd() *cobra.Command {
	var file, stack string
	var due, check, retry, inCluster, acceptDowntime, inWindow bool
	cmd := &cobra.Command{
		Use:   "update [STACK]",
		Short: "Move stacks to the newest version their range and signed feed allow",
		Long: `Moves each stack whose version is a range, such as ^1.4.0, to the newest
version the range allows. It takes the same steps as differently apply: the
database snapshot, the Secret, the migration hook and the rolling restart.
It then watches the application for updates.watch, 5m by default. If the
application does not stay ready and its chart says the migration can be
undone, update rolls it back.

The versions come from the chart's signed update feed when the stack trusts
one, and otherwise from the registry's tags. A new version may ask for
something the installed one did not: a need, an input or a Secret key you
supply. Run by a person, update takes such a version once the setup file
gives what it asks for. The updater leaves it for a person.

For each newer version it does not take, update says why and what to do:
the change to the setup file when the new version's description changed
its settings, the command that accepts its downtime, or the one that tries
a held version again. -o json gives the same as data, under "waiting".

With --due the command is the updater. It acts only on stacks with
updates.auto, only inside their window, and only from a signed feed. The
CronJob that differently apply installs in the cluster runs it. For a stack
with updates.runner: external, anything that runs commands on a schedule
can run it.

--check says what would be updated and what the last update did, and
changes nothing. --retry tries again a version an earlier update failed on.
Without --retry that version is held.

A version that needs downtime waits for a person. That is a migration the
chart says the old version cannot run on, or a rollout that cannot keep the
application serving. --due leaves such a version. A person accepts it at a
terminal or with --accept-downtime. With --accept-downtime --in-window the
person accepts it for the updater instead: nothing changes now, and the
updater takes that version, for those reasons only, inside the window.

` + docsBase + `stacks/updates/`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				if stack != "" && stack != args[0] {
					return fmt.Errorf("name one stack: %s or %s", args[0], stack)
				}
				stack = args[0]
			}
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
			if acceptDowntime && due {
				return errors.New("--accept-downtime is for a person: the updater never takes downtime on its own")
			}
			switch {
			case inWindow && !acceptDowntime:
				return errors.New("--in-window goes with --accept-downtime: it accepts a version's downtime for the updater to take inside the window")
			case inWindow && (check || retry):
				return errors.New("--in-window accepts downtime for the updater, which neither checks only nor retries a held version: leave out --check and --retry")
			}
			o := updateOptions{due: due, check: check, retry: retry, runner: runner, out: cmd.OutOrStdout(), json: flagOutput == "json",
				acceptDowntime: acceptDowntime, inWindow: inWindow, ask: func(q string) (bool, bool) { return askAtTerminal(cmd, q) }}
			if o.json {
				// A question would break the JSON: there is no terminal to ask at.
				o.ask = nil
			}
			srv := &stackServer{c: cli(), pools: map[string]string{}, templates: map[string]bool{}}
			return runUpdates(ctx(), d.manifest, file, stack, srv, o)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file (default: the installation's differently.yaml)")
	cmd.Flags().StringVar(&stack, "stack", "", "update only this stack (the same as naming it)")
	cmd.Flags().BoolVar(&due, "due", false, "act as the updater: only stacks with updates.auto, inside their window, from a signed feed")
	cmd.Flags().BoolVar(&check, "check", false, "say what would be updated, and change nothing")
	cmd.Flags().BoolVar(&retry, "retry", false, "try again a version an earlier update failed on")
	cmd.Flags().BoolVar(&acceptDowntime, "accept-downtime", false, "take a version that needs downtime without asking; without a terminal it is required (never with --due)")
	cmd.Flags().BoolVar(&inWindow, "in-window", false, "with --accept-downtime: change nothing now, and let the stack's updater take that version, for those reasons only, inside its window")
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
	// acceptDowntime takes a version that needs downtime; ask asks a
	// person at a terminal instead, and says asked false when there is
	// none. The updater (--due) takes neither.
	acceptDowntime bool
	ask            func(question string) (asked, yes bool)
	// inWindow records the downtime acceptance for the updater, and
	// changes nothing else.
	inWindow bool
	// json prints each stack's outcome as data.
	json bool
}

// updateOutcome is what update did, or would do, to one stack: what -o json
// prints, and the lines the text says.
type updateOutcome struct {
	Stack     string `json:"stack"`
	Installed string `json:"installed,omitempty"`
	// Result is updated, up-to-date, would-update, stays (newer versions
	// wait), accepted (downtime accepted for the updater), left (outside
	// the window, another runner's, or one version) or failed.
	Result string `json:"result"`
	// To is the version updated to, or that would be.
	To    string   `json:"to,omitempty"`
	Lines []string `json:"lines"`
	// Waiting are the newer versions not taken that a person can move on:
	// why, and what to do.
	Waiting []updateHold `json:"waiting,omitempty"`
	Error   string       `json:"error,omitempty"`
	// OK, Reasons and Next are what every command an agent reads gives:
	// whether nothing waits for a person, why not, and the commands that
	// move it on.
	OK      bool           `json:"ok"`
	Reasons []updateReason `json:"reasons"`
	Next    []string       `json:"next"`
}

// updateReason is one reason an outcome is not OK. Code is kebab-case
// and stays the same between releases.
type updateReason struct {
	Code    string `json:"code"`
	Text    string `json:"text"`
	Subject string `json:"subject"`
}

// holdCodes are the reasons' codes, by hold.
var holdCodes = map[string]string{
	holdSettings: "setup-file-change",
	holdAsks:     "asks-for-more",
	holdDowntime: "downtime-not-accepted",
	holdFailed:   "held-after-failure",
	holdUpdater:  "updater-cannot-update",
	holdRecord:   "no-update-record",
	holdRefused:  "version-refused",
	holdFeed:     "feed-refused",
}

// agentFields fills OK, Reasons and Next from the holds and the error.
func (o *updateOutcome) agentFields() {
	o.Reasons, o.Next = []updateReason{}, []string{}
	subject := "stack/" + o.Stack
	for _, h := range o.Waiting {
		o.Reasons = append(o.Reasons, updateReason{Code: holdCodes[h.Reason], Text: h.Why, Subject: subject})
		for _, c := range []string{h.Command, h.InWindow} {
			if c != "" && !slices.Contains(o.Next, c) {
				o.Next = append(o.Next, c)
			}
		}
	}
	if o.Error != "" && len(o.Waiting) == 0 {
		o.Reasons = append(o.Reasons, updateReason{Code: "update-failed", Text: o.Error, Subject: subject})
	}
	o.OK = o.Error == "" && len(o.Waiting) == 0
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
		if o.json {
			_, err := fmt.Fprintln(o.out, "[]")
			return err
		}
		what := "a version range"
		if o.due {
			what = "updates.auto"
		}
		fmt.Fprintf(o.out, "No stack in %s has %s.\n", file, what)
		return nil
	}
	var failed []string
	// notAppliedOnly stays true while every stack that failed only waits for a
	// person's yes: then the whole command exits 3, as apply does.
	notAppliedOnly := true
	var all []updateOutcome
	for _, name := range names {
		out, err := updateStack(ctx, m, file, name, srv, o)
		// A refusal from the cluster names who was refused and what gives
		// it: the in-cluster updater's own Role is put back by apply, and a
		// check, which only reads, never asks for the edit role.
		use := kubeUse{Namespace: stackNamespace(name, m.Stacks[name]), Writes: !o.check}
		if o.runner == chart.RunnerCluster {
			use.Updater = name
		}
		err = kubeAccess(ctx, err, use)
		out.Stack = name
		if out.Lines == nil {
			out.Lines = []string{}
		}
		if err != nil {
			out.Result, out.Error = "failed", err.Error()
			failed = append(failed, name)
			notAppliedOnly = notAppliedOnly && exitCodeOf(err) == exitNotApplied
		}
		out.agentFields()
		if o.json {
			all = append(all, out)
			continue
		}
		fmt.Fprintf(o.out, "stack/%s\n", name)
		for _, l := range out.Lines {
			fmt.Fprintf(o.out, "    %s\n", l)
		}
		var shown shownError
		if err != nil && !errors.As(err, &shown) {
			fmt.Fprintf(o.out, "    failed: %v\n", err)
		}
	}
	if o.json {
		enc := json.NewEncoder(o.out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(all); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		if o.check {
			return fmt.Errorf("the check of %s failed", strings.Join(failed, ", "))
		}
		err := fmt.Errorf("the update of %s failed", strings.Join(failed, ", "))
		if notAppliedOnly {
			return notApplied(err)
		}
		return err
	}
	return nil
}

// shownError is an error whose words the outcome's lines already say.
type shownError struct{ error }

func (e shownError) Unwrap() error { return e.error }

// candidate is one version an update may move to.
type candidate struct{ version, digest string }

// most versions are tried in one run, newest first, when the newer ones
// cannot be taken from the installed one.
const maxTried = 5

// updateStack updates one stack and says what it did, line by line, and
// each newer version it did not take with what a person does about it.
func updateStack(ctx context.Context, m *manifest.Manifest, file, name string, srv *stackServer, o updateOptions) (updateOutcome, error) {
	s := m.Stacks[name]
	out := updateOutcome{Result: "left"}
	if !chart.IsRange(s.Version) {
		out.Lines = []string{fmt.Sprintf("version %s is one version, so there is nothing to choose; write a range such as ^%s to update", s.Version, strings.TrimPrefix(s.Version, "v"))}
		return out, nil
	}
	r, err := chart.ParseRange(s.Version)
	if err != nil {
		return out, err
	}
	hw := holdWordsOf(name, s, timeNow())
	by := "a person, with differently update"
	if o.due {
		if s.Updates.RunnerOf() != o.runner {
			out.Lines = []string{fmt.Sprintf("left to the %s runner (updates.runner)", s.Updates.RunnerOf())}
			return out, nil
		}
		win, err := updates.ParseWindow(s.Updates.Window)
		if err != nil {
			return out, err
		}
		if open, _ := win.Open(timeNow()); !open {
			out.Lines = []string{fmt.Sprintf("outside its window (%s); it next opens at %s", win, win.Next(timeNow()).Format("Mon 2 Jan 15:04 MST"))}
			return out, nil
		}
		by = "the updater in the cluster"
		if o.runner == chart.RunnerExternal {
			by = "an external runner, with differently update --due"
		}
	}
	// The target's cloud sign-in, before the stack is looked for there.
	if err := stackSignIn(ctx, m, name); err != nil {
		return out, err
	}
	// --in-window accepts what the updater would take, so its rules apply:
	// what it leaves for a person cannot be accepted for it.
	unattended, rules := o.due, o.runner
	if o.inWindow {
		if s.Updates == nil || !s.Updates.Auto {
			return out, fmt.Errorf("stack %s has no updates.auto, so no updater would take it inside a window: %s takes it now", name, hw.command("--accept-downtime"))
		}
		unattended, rules = true, s.Updates.RunnerOf()
	}
	// The record of updates is kept where the stack runs: in its
	// namespace on a cluster, beside its state on a container service.
	p, at, err := locateStack(ctx, m, file, name)
	if err != nil {
		return out, err
	}
	rec, err := updateRecordAt(m, at)
	if err != nil {
		return out, err
	}
	rel, err := p.Installed(ctx, at, "")
	if err != nil {
		return out, err
	}
	if rel == nil || rel.version == "" {
		return out, errors.New("it is not installed: differently apply installs it, and updates follow")
	}
	if rel.status != "deployed" && rel.status != "failed" {
		says := "Helm says the release is"
		if p.Name() != platform.Cluster {
			says = "its record on " + p.Name().Title() + " says it is"
		}
		return out, fmt.Errorf("%s %s: another install or update has not finished", says, rel.status)
	}
	installed := rel.version
	out.Installed = installed
	st, err := rec.read(ctx)
	if err != nil {
		return out, err
	}
	if st == nil {
		st = &updateStore{}
	}
	now := timeNow().UTC()
	save := func() error {
		if o.check || o.inWindow {
			return nil
		}
		st.Checked = &now
		return rec.write(ctx, st)
	}

	feed, err := readFeed(ctx, s, st)
	if err != nil {
		// A refused feed says what to do; nothing in it is used.
		h := feedHold(s, err)
		out.Waiting, out.Lines = []updateHold{h}, h.lines()
		st.Notes, st.Waiting = []string{h.line()}, out.Waiting
		_ = save()
		return out, shownError{err}
	}
	// notes are one line each, as the record keeps them; shown is what the
	// text prints after the result, a hold with its steps.
	var lines, notes, shown []string
	note := func(n string) { notes, shown = append(notes, n), append(shown, n) }
	hold := func(h updateHold) {
		out.Waiting = append(out.Waiting, h)
		notes, shown = append(notes, h.line()), append(shown, h.lines()...)
	}
	keep := func() { st.Notes, st.Waiting = notes, out.Waiting }
	done := func(result string, more ...string) updateOutcome {
		out.Result = result
		out.Lines = append(append(lines, more...), shown...)
		return out
	}
	if o.check && st.Last != nil {
		lines = append(lines, st.Last.line())
	}
	// A person's run reads the file the updater's copy came from; the
	// updater reads only its copy.
	if !o.due {
		if older, err := updaterCopyOlder(ctx, m, file, name, at); err == nil && older {
			lines = append(lines, updaterCopyWords(name))
		}
	}
	outside := !r.Contains(installed)
	if outside {
		lines = append(lines, fmt.Sprintf("the installed %s is outside the range %s: an update takes only a newer version in the range", installed, r))
	}
	if next := r.Breaking(installed); o.check && next != "" {
		lines = append(lines, fmt.Sprintf("the range %s also takes %s and later, which npm's ^ counts as breaking: an update takes one when its chart's update.from allows it and it asks for nothing new. ^%s keeps to versions before %s", r, next, strings.TrimPrefix(installed, "v"), next))
	}
	var cands []candidate
	if feed == nil {
		if unattended {
			return out, errors.New("an update without a person needs a signed feed, and this stack trusts none: the installed chart names no update.feed, and the setup file gives no updates.feed and updates.keys")
		}
		tags, err := registryVersions(ctx, name, s)
		if err != nil {
			return out, err
		}
		for _, v := range r.Filter(tags) {
			if chart.VersionBefore(installed, v) {
				cands = append(cands, candidate{version: v})
			}
		}
		lines = append(lines, "versions from the registry's tags: the chart publishes no signed feed, so nothing proves who published them")
	} else {
		st.Sequence = feed.Sequence
		switch f := feed.Find(installed); {
		case f == nil:
			lines = append(lines, fmt.Sprintf("the installed %s is not in the signed feed (number %d): its author removed it or never listed it, so the feed no longer says anything of it", installed, feed.Sequence))
		case f.Yanked:
			lines = append(lines, fmt.Sprintf("the installed %s was yanked by its author", installed))
		}
		seed, err := rec.seed(ctx)
		if err != nil {
			return out, err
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
			Held: held, Seed: seed})
		for _, sk := range skipped {
			if sk.Reason == updates.SkipHeld {
				hold(failedHold(hw, sk.Version, st.Last))
				continue
			}
			note(sk.Text)
		}
		for _, t := range take {
			cands = append(cands, candidate{version: strings.TrimPrefix(t.Version, "v"), digest: t.Digest})
		}
	}
	if len(cands) == 0 {
		st.Next = ""
		keep()
		if err := save(); err != nil {
			return out, err
		}
		if outside {
			return done("left", fmt.Sprintf("%s stays: no newer version is in the range %s. Write a range that holds %s, such as ^%s, to keep updating it; differently diff says what the range deploys as written", installed, r, installed, strings.TrimPrefix(installed, "v"))), nil
		}
		return done("up-to-date", fmt.Sprintf("up to date: %s is the newest version it may take", installed)), nil
	}

	// The installed version's description, read once and only when a
	// newer one refuses the stack's entry: it says what that one dropped.
	var was *chart.Description
	wasRead := false
	for i, c := range cands {
		if i == maxTried {
			note(fmt.Sprintf("%d older versions were not tried in this run", len(cands)-maxTried))
			break
		}
		w, details, err := readStackAt(ctx, m, file, name, srv, &stackPin{version: c.version, digest: c.digest})
		var from errUpdateFrom
		var refused *errPlanProblems
		switch {
		case errors.As(err, &from):
			note(fmt.Sprintf("%s: takes updates from %s on, and %s is installed", c.version, from.oldest, installed))
			continue
		case errors.As(err, &refused):
			if !wasRead {
				was, wasRead = installedDescription(ctx, file, name, s, installed, feed), true
			}
			hold(settingsHold(hw, s, c.version, installed, was, refused))
			continue
		case err != nil:
			hold(refusedHold(hw, c.version, err))
			continue
		}
		// The chart is the one the feed's author signed: its sha256 was
		// compared before anything of it was read.
		signed := ""
		if c.digest != "" && feed != nil {
			signed = fmt.Sprintf("chart: %s %s is %s, the sha256 the signed feed (number %d) gives it", s.Release, c.version, c.digest, feed.Sequence)
		}
		if rules == chart.RunnerCluster {
			if why := inClusterRefusal(w); why != "" {
				hold(updaterHold(hw, c.version, why))
				continue
			}
		}
		asks := asksOf(w)
		switch extra := newAsks(st.Asks, asks); {
		case st.Asks == nil && unattended:
			hold(recordHold(c.version))
			st.Next = c.version
			keep()
			_ = save()
			return done("stays"), nil
		case len(extra) > 0 && st.Asks != nil && unattended:
			hold(asksHold(hw, s, c.version, extra))
			continue
		case len(extra) > 0 && st.Asks != nil:
			words := make([]string, len(extra))
			for i, a := range extra {
				words[i] = askWords(a)
			}
			lines = append(lines, fmt.Sprintf("%s asks for %s, which the installed version did not", c.version, strings.Join(words, "; ")))
		}
		out.To = c.version
		// Downtime is a person's to accept: such a version waits for one.
		if len(w.downtime) > 0 && !o.check {
			h := downtimeHold(hw, c, w.downtime)
			switch {
			case o.inWindow:
				if c.digest == "" {
					return done("left"), fmt.Errorf("%s comes from no signed feed, so there is no chart to hold an acceptance to: %s takes it now", c.version, h.Command)
				}
				reasons := make([]string, len(w.downtime))
				for i, r := range w.downtime {
					reasons[i] = r.Why
				}
				st.DowntimeAccepted = &downtimeAcceptance{Version: c.version, Digest: c.digest, Reasons: reasons, At: now,
					By: "a person, with differently update --accept-downtime --in-window"}
				if err := rec.write(ctx, st); err != nil {
					return done("left"), err
				}
				when := "in its next window"
				if hw.next != "" {
					when += ", " + hw.next
				}
				return done("accepted", fmt.Sprintf("accepted the downtime of %s (%s): nothing changed now, and the updater takes %s %s. A newer version, another chart or another reason waits for a person again", c.version, strings.Join(reasons, "; "), c.version, when)), nil
			case o.due && st.DowntimeAccepted.covers(c, w.downtime):
				by += ", taking the downtime a person accepted on " + st.DowntimeAccepted.At.Format("2 Jan 2006 15:04 MST")
			case o.due:
				// An acceptance of this version that no longer matches is
				// withdrawn, and the hold says what changed.
				if a := st.DowntimeAccepted; a != nil && a.Version == c.version {
					if why := a.changed(c, w.downtime); why != "" {
						h.Why += " " + why
					}
					st.DowntimeAccepted = nil
				}
				hold(h)
				continue
			case o.acceptDowntime:
			default:
				asked, yes := false, false
				if o.ask != nil {
					asked, yes = o.ask(fmt.Sprintf("%s needs downtime (%s). Update anyway? [y/N] ", c.version, downtimeWhy(w.downtime)))
				}
				if !asked {
					out.Waiting = append(out.Waiting, h)
					why := "there is no terminal to ask at"
					if o.json {
						why = "-o json does not ask"
					}
					return done("stays"), notApplied(fmt.Errorf("%s needs downtime (%s), and %s: nothing was changed. %s takes it", c.version, downtimeWhy(w.downtime), why, h.Command))
				}
				if !yes {
					return done("stays"), notApplied(errors.New("the downtime was not accepted: nothing was changed"))
				}
			}
		}
		if o.inWindow {
			return done("left", fmt.Sprintf("%s needs no downtime, so there is nothing to accept: the updater takes it inside its window", c.version)), nil
		}

		if o.check {
			lines = append(lines, fmt.Sprintf("would update %s → %s", installed, c.version))
			if signed != "" {
				lines = append(lines, "  "+signed)
			}
			for _, d := range details {
				lines = append(lines, "  "+d)
			}
			if w.taggedImages != "" && c.digest != "" {
				lines = append(lines, "  images: "+w.taggedImages+". The feed's signature fixes the chart, and the chart fixes these only by tag; each is resolved to a digest when the update is read, and checked again before it starts")
			}
			for _, l := range append(imageLines(w.imageList(), w.platform.Name()), downtimeLines(w.downtime)...) {
				lines = append(lines, "  "+l)
			}
			if len(w.downtime) > 0 {
				// The updater leaves it, and a person accepts it.
				hold(downtimeHold(hw, c, w.downtime))
			}
			return done("would-update"), nil
		}

		// The images must still be the ones read: a tag that moved stops
		// the update before anything changes, and holds nothing.
		if err := w.checkImages(ctx); err != nil {
			keep()
			_ = save()
			return done("stays"), fmt.Errorf("to %s: %w", c.version, err)
		}
		// An acceptance is for one try: whatever happens, the next
		// version that needs downtime waits for a person again. It is
		// written spent before anything starts, so a run that stops half
		// way (a pod evicted, a rollback) cannot take it a second time.
		if st.DowntimeAccepted != nil {
			st.DowntimeAccepted = nil
			if err := rec.write(ctx, st); err != nil {
				return done("stays"), fmt.Errorf("the update record could not be written before the update, so nothing was changed: %w", err)
			}
		}
		fmt.Fprintf(stackProgress, "Updating %s from %s to %s\n", name, installed, c.version)
		// A rollback runs the old version, which reads the keys the new
		// one no longer does: they go once the watch passes.
		w.holdStale = true
		if err := w.platform.Apply(ctx, w); err != nil {
			st.Held = appendNew(st.Held, c.version)
			st.Last = &updateResult{At: now, From: installed, To: c.version, Result: "failed", Detail: firstLine(err.Error()), By: by}
			keep()
			_ = save()
			return done("failed"), fmt.Errorf("to %s: %w. %s is held: it is not tried again, and a person decides", c.version, err, c.version)
		}
		watch := manifest.WatchOf(s.Updates)
		fmt.Fprintf(stackProgress, "Watching %s for %s\n", name, watch)
		if err := watchStack(ctx, p, at, watch); err != nil {
			st.Held = appendNew(st.Held, c.version)
			result := &updateResult{At: now, From: installed, To: c.version, By: by}
			var outcome error
			if reversible(w.desc) {
				fmt.Fprintf(stackProgress, "Rolling %s back to %s\n", name, installed)
				if rerr := p.Rollback(ctx, at); rerr != nil {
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
			st.Last = result
			keep()
			_ = save()
			return done("failed"), outcome
		}
		if err := w.removeStaleKeys(ctx); err != nil {
			notes = append(notes, err.Error())
		}
		// The version that is now installed was checked against the feed:
		// its keys are the ones trusted from here on.
		if w.desc != nil {
			st.Feed, st.Keys = w.desc.Update.Feed, w.desc.Update.Keys
		}
		st.Asks = asks
		st.Held = slices.DeleteFunc(st.Held, func(v string) bool { return v == c.version })
		st.Last = &updateResult{At: now, From: installed, To: c.version, Result: "updated", By: by}
		st.Next = ""
		keep()
		if err := save(); err != nil {
			return out, err
		}
		more := []string{fmt.Sprintf("updated %s → %s, and it stayed healthy for %s", installed, c.version, watch)}
		if signed != "" {
			more = append(more, "  "+signed)
		}
		return done("updated", more...), nil
	}
	out.To = ""
	// The newest version that waits is what the stack would move to once
	// a person acts.
	st.Next = ""
	if len(out.Waiting) > 0 {
		st.Next = out.Waiting[0].Version
	}
	keep()
	if err := save(); err != nil {
		return out, err
	}
	if o.inWindow {
		return done("left", fmt.Sprintf("nothing accepted: no newer version is one the updater may take now, so %s stays", installed)), nil
	}
	return done("stays", fmt.Sprintf("%s stays: no newer version can be taken now", installed)), nil
}

// downtimeWhy is the reasons for downtime, in diff's words, on one line.
func downtimeWhy(reasons []downtimeReason) string {
	why := make([]string, len(reasons))
	for i, r := range reasons {
		why[i] = r.Why
	}
	return strings.Join(why, "; ")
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
