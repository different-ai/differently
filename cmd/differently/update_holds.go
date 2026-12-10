package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/updates"
)

// A newer version an update does not take waits for a person for a reason
// they can act on. Every place that reports an update (differently update,
// --check, --due, the updater in the cluster, differently status, the
// local console) says the same hold: why, and the steps and the command
// that move the stack on, so nobody reads code to find them.

// The reasons a version waits for a person.
const (
	// holdSettings: its description changed the settings the stack's entry
	// gives, so the setup file must change first.
	holdSettings = "settings"
	// holdAsks: it asks for a need, a Secret key or a part the installed
	// version did not, which only a person decides.
	holdAsks = "asks"
	// holdDowntime: it stops the application for a while.
	holdDowntime = "downtime"
	// holdFailed: an earlier update to it failed.
	holdFailed = "held"
	// holdUpdater: the updater in the cluster cannot do this update.
	holdUpdater = "updater"
	// holdRecord: there is no record of what the installed version asks.
	holdRecord = "record"
	// holdRefused: the version cannot be installed, for a reason the
	// chart, its registry or the platform gives that is none of the above.
	holdRefused = "refused"
	// holdFeed: the signed feed was refused, so no version is known to be
	// its author's. The hold names no version.
	holdFeed = "feed"
)

// updateHold is a newer version an update did not take: why, and what a
// person does so it can be taken.
type updateHold struct {
	Version string `json:"version"`
	// Reason is settings, asks, downtime, held, updater, record, refused
	// or feed.
	Reason string `json:"reason"`
	// Why says why in a sentence or two.
	Why string `json:"why"`
	// Do are the steps that move the stack on, in order.
	Do []string `json:"do,omitempty"`
	// Command is the command that takes the version once the steps before
	// it are done; "" when no command of a person's takes it.
	Command string `json:"command,omitempty"`
	// InWindow is the command that leaves a version needing downtime to
	// the stack's updater, which then takes it inside its window.
	InWindow string `json:"inWindow,omitempty"`
	// Setup is how the stack's entry must change, for a version whose
	// description changed its settings; Edit is that change as lines of
	// the setup file.
	Setup *chart.SettingsChange `json:"setup,omitempty"`
	Edit  []string              `json:"edit,omitempty"`
	// Downtime is each reason the version stops the application, and
	// Digest the chart's sha256 in the signed feed: an acceptance is for
	// that chart and those reasons only.
	Downtime []downtimeReason `json:"downtime,omitempty"`
	Digest   string           `json:"digest,omitempty"`
	// Problems are the planner's own words, when they say more than the
	// change above.
	Problems []string `json:"problems,omitempty"`
}

// line is the hold on one line, for the record's notes and a log.
func (h updateHold) line() string {
	s := h.Why
	if h.listsProblems() && len(h.Problems) > 0 {
		s = strings.TrimSuffix(s, ":") + ": " + strings.Join(h.Problems, "; ")
	}
	if len(h.Do) > 0 {
		steps := make([]string, len(h.Do))
		for i, d := range h.Do {
			steps[i] = strings.TrimSuffix(d, ":")
		}
		s = strings.TrimSuffix(s, ".") + ". " + strings.Join(steps, "; ")
	}
	return s
}

// lines are the hold as differently update and differently status print
// it: the reason, diff's words for any downtime, then each step, numbered
// when there are several, with the setup file's change under the step
// that names it.
func (h updateHold) lines() []string {
	out := []string{h.Why}
	if h.listsProblems() {
		for _, p := range h.Problems {
			out = append(out, "  - "+p)
		}
	}
	for _, l := range downtimeLines(h.Downtime) {
		out = append(out, "  "+l)
	}
	for i, step := range h.Do {
		if len(h.Do) > 1 {
			step = fmt.Sprintf("%d. %s", i+1, step)
		}
		out = append(out, "  "+step)
		if i == 0 && h.Reason == holdSettings {
			for _, l := range h.Edit {
				out = append(out, "     "+l)
			}
		}
	}
	if !h.listsProblems() {
		for _, p := range h.Problems {
			out = append(out, "  also: "+p)
		}
	}
	return out
}

// listsProblems says whether the problems are the reason itself, listed
// under it, rather than more than the reason says.
func (h updateHold) listsProblems() bool { return h.Reason == holdRefused || h.Reason == holdFeed }

// holdWords is what the holds' commands need to know of the stack.
type holdWords struct {
	stack string
	// auto says the stack has updates.auto: an updater takes what a person
	// lets it; inCluster that the updater runs in the cluster, from the
	// copy of the setup file the last apply gave it.
	auto, inCluster bool
	// window is the stack's update window in words, which a hold kept in
	// the record can say days later; next is when it next opens, for what
	// is said now only.
	window, next string
}

func holdWordsOf(name string, s chart.Stack, now time.Time) holdWords {
	w := holdWords{stack: name}
	if s.Updates != nil && s.Updates.Auto {
		w.auto, w.inCluster = true, s.Updates.InCluster()
		if win, err := updates.ParseWindow(s.Updates.Window); err == nil {
			w.window, w.next = win.String(), win.Next(now).Format("Mon 2 Jan 15:04 MST")
		}
	}
	return w
}

// command is a differently update command for the stack.
func (w holdWords) command(flags ...string) string {
	return strings.Join(append(append([]string{"differently", "update"}, flags...), w.stack), " ")
}

// applyStep is the step that gives the updater in the cluster a changed
// setup file: it keeps the copy the last apply gave it.
func (w holdWords) applyStep() string {
	return "Then differently apply, so the updater in the cluster reads the changed setup file: it keeps the copy the last apply gave it, and would refuse the next version the same way"
}

// settingsHold is a version whose description changed the settings the
// stack's entry gives. from is the installed version's description, nil
// when it could not be read.
func settingsHold(w holdWords, s chart.Stack, version, installed string, from *chart.Description, refused *errPlanProblems) updateHold {
	c := chart.CompareSettings(from, refused.desc, installed, version, s)
	h := updateHold{Version: version, Reason: holdSettings, Setup: &c, Edit: c.Edit(w.stack), Command: w.command()}
	for _, p := range refused.problems {
		if !c.Explains(p) {
			h.Problems = append(h.Problems, p)
		}
	}
	h.Why = fmt.Sprintf("%s is ready, and its description changes the settings stack %s gives, so the setup file must change before it can be installed", version, w.stack)
	if sum := c.Summary(); sum != "" {
		h.Why += ": " + sum
	}
	h.Why += "."
	if ins := c.Instruction(w.stack); ins != "" {
		h.Do = append(h.Do, ins+":")
	} else {
		h.Do = append(h.Do, fmt.Sprintf("Change the setup file's entry for stack %s as the lines below say", w.stack))
	}
	h.Do = append(h.Do, "Read what the update does: "+w.command("--check"), "Take it: "+h.Command)
	if w.inCluster {
		h.Do = append(h.Do, w.applyStep())
	}
	return h
}

// downtimeHold is a version that stops the application, which a person
// accepts: now, or for the updater to take inside the window.
func downtimeHold(w holdWords, c candidate, reasons []downtimeReason) updateHold {
	var why []string
	for _, r := range reasons {
		why = appendNew(why, downtimeShort(r))
	}
	version := c.version
	h := updateHold{Version: version, Digest: c.digest, Reason: holdDowntime, Downtime: reasons, Command: w.command("--accept-downtime"),
		Why: fmt.Sprintf("%s is ready and needs your OK because %s.", version, strings.Join(why, ", and "))}
	h.Do = []string{"Take it now: " + h.Command}
	if w.auto {
		h.InWindow = w.command("--accept-downtime", "--in-window")
		when := "inside its window"
		if w.window != "" {
			when = "inside its window (" + w.window + ")"
		}
		h.Do = append(h.Do, fmt.Sprintf("Or let the updater take it %s: %s", when, h.InWindow))
	}
	return h
}

// downtimeShort is a reason for downtime in a few words.
func downtimeShort(r downtimeReason) string {
	switch r.Kind {
	case downtimeMigration:
		return "it stops the application for its migration (rolling: false)"
	case downtimeRollout:
		return "its rollout stops the application until the new version is ready"
	case downtimePlatform:
		return "it deploys the stack anew on another platform"
	case downtimeScaleToZero:
		return "a service starts scaling to zero"
	}
	return r.Why
}

// asksHold is a version that asks for more than the installed one, left by
// the updater for a person.
func asksHold(w holdWords, s chart.Stack, version string, extra []string) updateHold {
	words := make([]string, len(extra))
	var missing, given []string
	for i, a := range extra {
		words[i] = askWords(a)
		if key := askedKey(a); key != "" {
			if s.Secrets[key] != "" {
				given = append(given, "secrets."+key)
			} else {
				missing = append(missing, "secrets."+key)
			}
		}
	}
	h := updateHold{Version: version, Reason: holdAsks, Command: w.command(),
		Why: fmt.Sprintf("%s is ready and asks for %s, which the installed version did not and only a person decides.", version, strings.Join(words, "; "))}
	switch {
	case len(missing) > 0:
		h.Do = []string{fmt.Sprintf("Give %s in the setup file's entry for stack %s when it needs a value, as a credential reference (secret:NAME, env:NAME or file:/path)", andList(missing), w.stack)}
	case len(given) > 0:
		h.Do = []string{fmt.Sprintf("The setup file gives %s already, which %s reads and the installed version does not: diff and apply refuse it until the update", andList(given), version)}
	default:
		h.Do = []string{fmt.Sprintf("Give it in the setup file's entry for stack %s when it needs a value", w.stack)}
	}
	h.Do = append(h.Do, "Read what the update does: "+w.command("--check"), "Take it: "+h.Command)
	if w.inCluster {
		h.Do = append(h.Do, w.applyStep())
	}
	return h
}

// askedKey is the Secret key one line of asksOf asks for, "" for a need.
func askedKey(a string) string {
	rest, ok := strings.CutPrefix(a, "key ")
	if !ok {
		return ""
	}
	key, _, _ := strings.Cut(rest, ": ")
	key, _, _ = strings.Cut(key, " of ")
	return key
}

// askWords is one line of asksOf in a person's words: "key SMTP_PASS of
// notes: supplied" is "Secret key SMTP_PASS (you supply it)".
func askWords(a string) string {
	if rest, ok := strings.CutPrefix(a, "key "); ok {
		key, from, _ := strings.Cut(rest, ": ")
		key, _, _ = strings.Cut(key, " of ")
		switch from {
		case chart.Supplied:
			return "Secret key " + key + " (you supply it)"
		case chart.Empty:
			return "Secret key " + key + " (optional, left empty until you give it)"
		}
		return "Secret key " + key
	}
	if rest, ok := strings.CutPrefix(a, "need "); ok {
		name, how, _ := strings.Cut(rest, ": ")
		return "need " + name + " (" + how + ")"
	}
	return a
}

// failedHold is a version an earlier update failed on.
func failedHold(w holdWords, version string, last *updateResult) updateHold {
	h := updateHold{Version: version, Reason: holdFailed, Command: w.command("--retry"),
		Why: fmt.Sprintf("%s is held: an earlier update to it failed, so it is not tried again until a person says so.", version)}
	if last != nil && last.To == version && last.Detail != "" {
		what := "failed"
		if last.Result == "rolled-back" {
			what = "did not stay healthy and was rolled back"
		}
		h.Why = fmt.Sprintf("%s is held: the update to it on %s %s (%s), so it is not tried again until a person says so.",
			version, last.At.Format("2 Jan 2006 15:04 MST"), what, strings.TrimSuffix(last.Detail, "."))
	}
	h.Do = []string{
		"Find out why: the updater's job log, and the application's logs",
		"When it is fixed, or its author says it is safe: " + h.Command,
		"Otherwise leave it: a newer version in the range is still tried",
	}
	return h
}

// updaterHold is a version the updater in the cluster cannot install.
func updaterHold(w holdWords, version, why string) updateHold {
	h := updateHold{Version: version, Reason: holdUpdater, Command: w.command(),
		Why: fmt.Sprintf("%s is ready, and the updater in the cluster cannot install it: %s.", version, strings.TrimSuffix(why, "."))}
	h.Do = []string{
		"Take it from a machine that can reach the cluster and the cloud: " + h.Command,
		"Or set updates.runner: external and run differently update --due on a schedule of yours",
	}
	return h
}

// recordHold is a version the updater leaves because nothing records what
// the installed version asks.
func recordHold(version string) updateHold {
	return updateHold{Version: version, Reason: holdRecord, Command: "differently apply",
		Why: fmt.Sprintf("%s is ready, and there is no record of what the installed version asks, so the updater cannot tell whether it asks for more.", version),
		Do:  []string{"Run differently apply once: it records what the installed version asks, and the updater takes later versions on its own"}}
}

// refusedHold is a version that cannot be installed, for a reason the
// chart, its registry or the platform gives.
func refusedHold(w holdWords, version string, err error) updateHold {
	h := updateHold{Version: version, Reason: holdRefused}
	var contract *errChartContract
	var digest *errChartDigest
	switch {
	case errors.As(err, &contract):
		h.Why = fmt.Sprintf("%s cannot be installed: the chart %s %s does not meet the chart contract, so no setup file can deploy it:", version, contract.chart, contract.version)
		h.Problems = contract.items
		h.Do = []string{
			"Tell the chart's author: only a new version of the chart fixes it",
			"See every item of the check: " + contract.check,
			"Nothing else is needed: a newer version in the range is still tried",
		}
	case errors.As(err, &digest):
		h.Why = fmt.Sprintf("%s cannot be installed: the chart the registry sent is %s, and the signed feed says %s, so it is not the chart its author signed and nothing of it is deployed.", version, digest.got, digest.signed)
		h.Do = []string{
			fmt.Sprintf("Tell the chart's author, and check that release (%s) names their registry: the chart under %s was changed after it was signed, or the registry serves another", digest.release, version),
			"Nothing else is needed: another signed version in the range is still taken",
		}
	default:
		lines := strings.Split(err.Error(), "\n")
		if len(lines) > 1 {
			h.Why = fmt.Sprintf("%s cannot be installed: %s:", version, strings.TrimSuffix(strings.TrimSuffix(lines[0], ":"), "."))
			h.Problems = lines[1:]
		} else {
			h.Why = fmt.Sprintf("%s cannot be installed: %s.", version, strings.TrimSuffix(lines[0], "."))
		}
		h.Do = []string{"Read what the update would do: " + w.command("--check")}
		var refusal *needs.Refusal
		if w.inCluster && strings.HasPrefix(err.Error(), "needs") && !errors.As(err, &refusal) {
			// The updater reads the needs with its own identity on the
			// cloud, which a person's run from their machine does not use.
			// A refusal the needs explain (a Workload Identity binding
			// that is gone, say) already says what puts it back.
			h.Do = append(h.Do, fmt.Sprintf("If that reads it from your machine, the updater's identity on the cloud lacks a right it was given, or its binding was removed: differently apply --stack %s gives it again", w.stack))
		}
	}
	return h
}

// feedHold is a signed feed an update refused: nothing it lists is
// installed, and what to do depends on why.
func feedHold(s chart.Stack, err error) updateHold {
	h := updateHold{Reason: holdFeed, Why: "No version is taken: " + strings.TrimSuffix(err.Error(), ".") + "."}
	where := "updates.feed in the setup file, or update.feed in the installed chart's " + chart.DescriptionFile
	keys := "updates.keys in the setup file, or update.keys in the installed chart's " + chart.DescriptionFile
	switch {
	case errors.Is(err, updates.ErrUntrustedKey):
		h.Do = []string{
			"Ask the chart's author, through a channel you already trust, whether they sign with a new key",
			"If they do, add its public key to " + keys + "; the old key may stay until every installation has the new one",
		}
	case errors.Is(err, updates.ErrBadSignature):
		h.Do = []string{
			"Tell the chart's author: the feed at " + strings.TrimSpace(feedAddressOf(err)) + " no longer matches its signature",
			"Nothing is installed from it until it does; check " + where + " names the author's feed",
		}
	case errors.Is(err, updates.ErrExpired):
		h.Do = []string{"Tell the chart's author: they sign the feed again to keep it current, and nothing is updated until they do"}
	case errors.Is(err, updates.ErrOlder):
		h.Do = []string{
			"Something served an older copy of the feed (a mirror or a cache), or the author's numbering went back: tell the chart's author",
			"Check " + where + " names the author's own feed",
		}
	case errors.Is(err, updates.ErrOtherChart):
		h.Do = []string{"Check " + where + ": it must be the feed of " + s.Release}
	default:
		h.Do = []string{"Check that " + where + " can be reached from where the update runs, and tell the chart's author if it can"}
	}
	return h
}

// feedAddressOf is the address readFeed put before a feed's refusal.
func feedAddressOf(err error) string {
	rest, ok := strings.CutPrefix(err.Error(), "the update feed ")
	if !ok {
		return "its address"
	}
	address, _, _ := strings.Cut(rest, ": ")
	return address
}

// installedDescription is the description of the version installed, read
// to say how a newer version changes the settings: words only, nothing is
// deployed from it. nil when it cannot be read.
func installedDescription(ctx context.Context, file, name string, s chart.Stack, installed string, feed *updates.Feed) *chart.Description {
	root := filepath.Dir(manifest.RootFile(file))
	path := ""
	if s.Description != "" {
		path = beside(root, s.Description)
	} else {
		s.Version = strings.TrimPrefix(installed, "v")
		digest := ""
		if feed != nil {
			if r := feed.Find(installed); r != nil {
				digest = r.Digest
			}
		}
		var dir string
		var err error
		if digest != "" {
			dir, err = stackChartVerified(ctx, file, name, s, digest)
		} else {
			dir, err = stackChart(ctx, file, root, name, s)
		}
		if err != nil {
			return nil
		}
		path = filepath.Join(dir, chart.DescriptionFile)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	d, err := chart.Parse(b)
	if err != nil {
		return nil
	}
	return d
}

// downtimeAcceptance is downtime a person accepted ahead of time, for the
// updater to take inside the stack's window: one version, one chart, and
// exactly these reasons. Anything else waits for a person again.
type downtimeAcceptance struct {
	Version string `json:"version"`
	// Digest is the chart's sha256 in the signed feed.
	Digest string `json:"digest"`
	// Reasons are the reasons accepted, in diff's words.
	Reasons []string  `json:"reasons"`
	At      time.Time `json:"at"`
	By      string    `json:"by"`
}

// covers says whether the acceptance is for this version, this chart and
// every one of these reasons.
func (a *downtimeAcceptance) covers(c candidate, reasons []downtimeReason) bool {
	if a == nil || a.Version != c.version || a.Digest == "" || a.Digest != c.digest {
		return false
	}
	for _, r := range reasons {
		if !slices.Contains(a.Reasons, r.Why) {
			return false
		}
	}
	return true
}

// coversHold says whether the acceptance is for the version, the chart and
// every reason of a downtime hold, as covers does for a candidate.
func (a *downtimeAcceptance) coversHold(h updateHold) bool {
	return h.Reason == holdDowntime && len(h.Downtime) > 0 && a.covers(candidate{version: h.Version, digest: h.Digest}, h.Downtime)
}

// stands says whether the acceptance is still what the updater would act
// on, given what the record says waits: it covers the version's downtime
// hold, or there is no hold of that version yet (just after --in-window).
// An acceptance a hold of its version contradicts is never said as taken.
func (a *downtimeAcceptance) stands(waiting []updateHold) bool {
	if a == nil {
		return false
	}
	for _, h := range waiting {
		if h.Version == a.Version && !a.coversHold(h) {
			return false
		}
	}
	return true
}

// changed says how a candidate differs from what was accepted of its
// version: another chart, or a reason nobody accepted.
func (a *downtimeAcceptance) changed(c candidate, reasons []downtimeReason) string {
	var what []string
	if a.Digest == "" || a.Digest != c.digest {
		what = append(what, fmt.Sprintf("its chart is now %s, and the acceptance was for %s", shaOrNone(c.digest), shaOrNone(a.Digest)))
	}
	for _, r := range reasons {
		if !slices.Contains(a.Reasons, r.Why) {
			what = append(what, "it now also needs downtime because "+downtimeShort(r)+", which was not accepted")
		}
	}
	if len(what) == 0 {
		return ""
	}
	return fmt.Sprintf("A person accepted the downtime of %s on %s, but %s: that acceptance was withdrawn, and it waits for a person again.", a.Version, a.At.Format("2 Jan 2006 15:04 MST"), strings.Join(what, ", and "))
}

func shaOrNone(s string) string {
	if s == "" {
		return "no chart sha256"
	}
	return s
}

// words says what was accepted, for status and the console.
func (a *downtimeAcceptance) words() string {
	return fmt.Sprintf("The downtime of %s was accepted on %s by %s: the updater takes %s inside its window, and only that version, for those reasons.", a.Version, a.At.Format("2 Jan 2006 15:04 MST"), a.By, a.Version)
}
