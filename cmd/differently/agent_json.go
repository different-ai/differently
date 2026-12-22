package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// The -o json answers of the commands an agent drives, each its command's
// own fields with agentOutcome's beside them (agent_output.go). A field a
// command printed before keeps its name and its meaning.

// --- differently status ---

// statusAnswer is one stack's status with what an agent reads: status
// printed an array, so each element carries ok, reasons and next.
type statusAnswer struct {
	stackStatus
	OK      bool          `json:"ok"`
	Reasons []agentReason `json:"reasons"`
	Next    []string      `json:"next"`
}

// statusAnswers judges each stack as the exit status does: a stack is ok
// when it is healthy or has nothing deployed, and no DNS entry naming it
// differs.
func statusAnswers(out []stackStatus, files []string) []statusAnswer {
	answers := make([]statusAnswer, 0, len(out))
	for _, s := range out {
		a := statusAnswer{stackStatus: s, OK: s.State == "healthy" || s.State == "none", Reasons: []agentReason{}, Next: []string{}}
		with := func(args ...string) string { return commandLine(append(args, files...)...) }
		switch s.State {
		case "healthy":
		case "none":
			a.Reasons = append(a.Reasons, agentReason{Code: "none", Text: s.Text, Subject: s.Stack})
			a.Next = append(a.Next, with("diff", "--stack", s.Stack))
		case "not-healthy":
			a.Reasons = append(a.Reasons, agentReason{Code: "not-healthy", Text: s.Text, Subject: s.Stack})
			a.Next = append(a.Next, with("wait", "healthy", s.Stack))
		default:
			a.Reasons = append(a.Reasons, agentReason{Code: s.State, Text: s.Text, Subject: s.Stack})
		}
		for _, d := range s.DNS {
			switch d.State {
			case dnsDiffers:
				a.OK = false
				a.Reasons = append(a.Reasons, agentReason{Code: "dns-differs", Text: d.Text, Subject: d.Entry})
				a.Next = append(a.Next, with("cloud", "dns", "diff", d.Entry))
			case dnsWaiting, dnsUnknown:
				a.Reasons = append(a.Reasons, agentReason{Code: "dns-" + d.State, Text: d.Text, Subject: d.Entry})
			}
		}
		if s.Update != nil {
			a.Reasons = append(a.Reasons, agentReason{Code: "update-ready", Text: s.Update.words(), Subject: s.Stack})
			a.Next = append(a.Next, with("update", "--check", "--stack", s.Stack))
		}
		if s.UpdateProblem != "" {
			a.Reasons = append(a.Reasons, agentReason{Code: "update-feed-unread", Text: updateProblemWords(s.UpdateProblem), Subject: s.Stack})
		}
		// A newer version that waits for a person says why with the codes
		// update -o json gives, and next has the commands that take it.
		// It leaves ok alone: the version running is what status judges.
		for _, h := range s.Waiting {
			if s.DowntimeAccepted.coversHold(h) {
				a.Reasons = append(a.Reasons, agentReason{Code: "downtime-accepted", Text: s.DowntimeAccepted.words(), Subject: s.Stack})
				continue
			}
			a.Reasons = append(a.Reasons, agentReason{Code: holdCodes[h.Reason], Text: h.Why, Subject: s.Stack})
			for _, c := range []string{h.Command, h.InWindow} {
				if c != "" && !slices.Contains(a.Next, c) {
					a.Next = append(a.Next, c)
				}
			}
		}
		if s.UpdateRecordProblem != "" {
			a.Reasons = append(a.Reasons, agentReason{Code: "update-record-unread", Text: s.UpdateRecordProblem, Subject: s.Stack})
		}
		answers = append(answers, a)
	}
	return answers
}

// --- differently diff and apply ---

// planReasons are the items a plan cannot apply, and the changes that stop
// a stack for a while, which a person accepts.
func planReasons(items []planned) []agentReason {
	reasons := []agentReason{}
	for _, it := range items {
		id := it.Kind + "/" + it.Name
		switch {
		case it.Action == actBlocked:
			text := strings.Join(it.Details, "; ")
			if text == "" {
				text = "differs, and cannot be made to match through the API"
			}
			reasons = append(reasons, agentReason{Code: "blocked", Text: text, Subject: id})
		case len(it.Downtime) > 0:
			why := make([]string, len(it.Downtime))
			for i, d := range it.Downtime {
				why[i] = d.Why
			}
			reasons = append(reasons, agentReason{Code: "downtime", Text: "needs downtime, which a person accepts (at a terminal, or with --accept-downtime): " + strings.Join(why, "; "), Subject: id})
		}
	}
	return reasons
}

// stackArgs are the --stack flags a command was given, for the next one.
func stackArgs(stacks []string) []string {
	var out []string
	for _, s := range stacks {
		out = append(out, "--stack", s)
	}
	return out
}

// diffOutcome is what diff adds to its answer: next is apply when there is
// something to apply and nothing blocks it.
func diffOutcome(items []planned, stacks, files []string, exitCode bool) agentOutcome {
	todo, blocked, _ := pending(items)
	var next []string
	switch {
	case blocked == 0 && todo > 0:
		next = append(next, commandLine(append(append([]string{"apply"}, stackArgs(stacks)...), files...)...))
	case blocked == 0:
		next = append(next, commandLine(append([]string{"status"}, files...)...))
	}
	return outcome(exitCode && todo+blocked > 0, planReasons(items), next)
}

// applyAnswer is what apply says with -o json: the plan as diff gives it,
// how many changes were made, and what to run next.
type applyAnswer struct {
	agentOutcome
	Changes []planned `json:"changes"`
	// Applied is how many changes were made; left out with --from, which
	// applies one rendered stack and says what it did in words.
	Applied *int `json:"applied,omitempty"`
	// Open is, by stack, where to open each stack apply deployed and its
	// first-run steps: the "Next for stack" lines, as status -o json gives
	// them in open.
	Open map[string]*stackNext `json:"open,omitempty"`
}

// applyOutcome is apply's answer once it has stopped: failed with code when
// err is not nil, else done with next steps that wait for each stack it
// changed. done is below 0 when apply does not count its changes.
func applyOutcome(items []planned, done int, code string, err error, files []string) applyAnswer {
	if items == nil {
		items = []planned{}
	}
	reasons := planReasons(items)
	var next []string
	if exitCodeOf(err) == exitNotApplied {
		// Only downtime stops apply to ask, on every path (--from too).
		code = "downtime-not-accepted"
	}
	if err != nil {
		reasons = append(reasons, agentReason{Code: code, Text: firstLine(err.Error())})
	} else {
		for _, it := range items {
			if it.Kind == "stack" && it.Action != actExtra && it.Action != actBlocked && len(it.steps) > 0 {
				next = append(next, commandLine(append([]string{"wait", "healthy", it.Name}, files...)...))
			}
		}
		next = append(next, commandLine(append([]string{"status"}, files...)...))
	}
	a := applyAnswer{agentOutcome: outcomeOf(err, reasons, next), Changes: items}
	if done >= 0 {
		a.Applied = &done
	}
	return a
}

// --- differently chart check ---

// chartAnswer is the chart contract's report with what an agent reads.
type chartAnswer struct {
	*chart.Report
	agentOutcome
}

func chartCheckAnswer(r *chart.Report, dir string) chartAnswer {
	var reasons []agentReason
	for _, it := range r.Items {
		if it.Status == chart.Met {
			continue
		}
		text := it.Title
		switch {
		case len(it.Problems) > 0:
			text += ": " + strings.Join(it.Problems, "; ")
		case it.Summary != "":
			text += ": " + it.Summary
		}
		reasons = append(reasons, agentReason{Code: strings.ReplaceAll(it.Status, " ", "-"), Text: text, Subject: fmt.Sprintf("item %d", it.Number)})
	}
	var next []string
	if r.Met {
		next = []string{commandLine("diff")}
	} else {
		next = []string{commandLine("chart", "check", dir)}
	}
	return chartAnswer{Report: r, agentOutcome: outcome(!r.Met, reasons, next)}
}

// --- differently cloud diff, apply and estimate ---

// cloudPlanAnswer is cloud diff's and cloud apply's plan with what an agent
// reads. Applied says cloud apply ran its steps.
type cloudPlanAnswer struct {
	infraPlan
	Applied *bool `json:"applied,omitempty"`
	agentOutcome
}

// cloudPlanReasons are each target's problem, and the steps left.
func cloudPlanReasons(plan infraPlan) []agentReason {
	reasons := []agentReason{}
	for _, t := range plan.Targets {
		if t.Problem != "" {
			reasons = append(reasons, agentReason{Code: "target-problem", Text: t.Problem, Subject: t.Target})
		}
		if t.OffCluster != "" {
			reasons = append(reasons, agentReason{Code: "cluster-not-asked-for", Text: t.OffCluster, Subject: t.Target})
		}
	}
	return reasons
}

// cloudTargetArgs are the --target and -f flags a cloud command was given.
func cloudTargetArgs(target string, files []string) []string {
	var out []string
	if target != "" {
		out = append(out, "--target", target)
	}
	return append(out, files...)
}

// cloudDiffAnswer: next is cloud apply --yes when a target has steps, which
// creates what the cloud bills: a person agrees first.
func cloudDiffAnswer(plan infraPlan, target string, files []string) cloudPlanAnswer {
	var next []string
	if planHasSteps(plan) {
		next = append(next, commandLine(append([]string{"cloud", "apply", "--yes"}, cloudTargetArgs(target, files)...)...))
	} else if !plan.pending() {
		next = append(next, cloudClusterWaits(plan, files)...)
	}
	return cloudPlanAnswer{infraPlan: plan, agentOutcome: outcome(false, cloudPlanReasons(plan), next)}
}

// cloudApplyAnswer is cloud apply's answer: applied says whether it ran the
// steps, err why it failed.
func cloudApplyAnswer(plan infraPlan, applied bool, err error, target string, files []string) cloudPlanAnswer {
	reasons := cloudPlanReasons(plan)
	var next []string
	switch {
	case exitCodeOf(err) == exitNotApplied:
		reasons = append(reasons, agentReason{Code: "needs-yes", Text: firstLine(err.Error())})
		next = append(next, commandLine(append([]string{"cloud", "apply", "--yes"}, cloudTargetArgs(target, files)...)...))
	case err != nil:
		reasons = append(reasons, agentReason{Code: "apply-failed", Text: firstLine(err.Error())})
		next = append(next, commandLine(append([]string{"cloud", "diff"}, cloudTargetArgs(target, files)...)...))
	default:
		next = append(next, cloudClusterWaits(plan, files)...)
		next = append(next, commandLine(append([]string{"diff"}, files...)...))
	}
	return cloudPlanAnswer{infraPlan: plan, Applied: &applied, agentOutcome: outcomeOf(err, reasons, next)}
}

func planHasSteps(plan infraPlan) bool {
	for _, t := range plan.Targets {
		if len(t.Actions) > 0 {
			return true
		}
	}
	return false
}

// cloudClusterWaits wait for each target's cluster, for the targets that
// get one.
func cloudClusterWaits(plan infraPlan, files []string) []string {
	var out []string
	for _, t := range plan.Targets {
		if t.Gets == "cluster" || (t.Gets == "" && t.Status == "present") {
			out = append(out, commandLine(append([]string{"wait", "cluster", t.Target}, files...)...))
		}
	}
	return out
}

// estimateAnswer is one target's estimate with what an agent reads: cloud
// estimate printed an array, so each element carries ok, reasons and next.
// It is ok when every part has a price.
type estimateAnswer struct {
	targetEstimate
	OK      bool          `json:"ok"`
	Reasons []agentReason `json:"reasons"`
	Next    []string      `json:"next"`
}

func estimateAnswers(rows []targetEstimate, files []string) []estimateAnswer {
	out := make([]estimateAnswer, 0, len(rows))
	for _, r := range rows {
		a := estimateAnswer{targetEstimate: r, OK: true, Reasons: []agentReason{}, Next: []string{commandLine(append([]string{"cloud", "diff", "--target", r.Target}, files...)...)}}
		for _, p := range r.Parts {
			if p.Estimate == nil {
				a.OK = false
				a.Reasons = append(a.Reasons, agentReason{Code: "not-priced", Text: p.Missing, Subject: p.Title})
			}
		}
		out = append(out, a)
	}
	return out
}

// --- differently doctor ---

// doctorAnswer is what doctor checked: the tools on this machine, the
// sign-ins the setup file's stacks deploy with, the server, the key and
// the pools.
type doctorAnswer struct {
	agentOutcome
	Tools toolReport `json:"tools"`
	// SignIns is empty when there is no setup file or it has no stacks.
	SignIns []signInCheck `json:"signIns"`
	Server  doctorServer  `json:"server"`
	Key     *doctorKey    `json:"key,omitempty"`
	Pools   []doctorPool  `json:"pools"`
	// serverErr and keyErr are the errors themselves, so that the CLI's
	// hints (startHint) still read them.
	serverErr, keyErr error
}

// err is what doctor fails with, as it always has.
func (a doctorAnswer) err() error {
	switch {
	case a.serverErr != nil:
		return fmt.Errorf("cannot reach %s: %w", a.Server.URL, a.serverErr)
	case a.keyErr != nil:
		return a.keyErr
	}
	return nil
}

type doctorServer struct {
	URL          string `json:"url"`
	Reachable    bool   `json:"reachable"`
	Version      string `json:"version,omitempty"`
	Installation string `json:"installation,omitempty"`
	Problem      string `json:"problem,omitempty"`
}

type doctorKey struct {
	ID       string `json:"id,omitempty"`
	Scopes   any    `json:"scopes,omitempty"`
	Accepted bool   `json:"accepted"`
	Problem  string `json:"problem,omitempty"`
}

type doctorPool struct {
	Pool   string `json:"pool"`
	Trust  string `json:"trust"`
	Health string `json:"health"`
}

// runDoctor checks what doctor checks, in its order, and stops where a
// check fails that the next ones need.
func runDoctor(c context.Context, s settings, tools toolReport, signIns []signInCheck) doctorAnswer {
	a := doctorAnswer{Tools: tools, SignIns: append([]signInCheck{}, signIns...), Server: doctorServer{URL: s.URL}, Pools: []doctorPool{}}
	var reasons []agentReason
	var next []string
	for _, t := range tools.Tools {
		if t.Found && !t.OK {
			reasons = append(reasons, agentReason{Code: "tool-too-old", Text: t.Problem, Subject: t.Program})
			next = append(next, commandLine("tools", "install", t.Program))
		}
	}
	// A failed sign-in fails no check after it, as in the text: the reason
	// says which, and next has its commands when the caller runs them
	// itself (not a cluster admin).
	for _, si := range signIns {
		if si.Status != "failed" {
			continue
		}
		subject := si.Stack
		if subject == "" {
			subject = si.Target
		}
		reasons = append(reasons, agentReason{Code: "sign-in-failed", Text: si.Check + ": " + si.Problem, Subject: subject})
		if si.SignIn != nil && si.SignIn.Who == "" {
			next = append(next, si.SignIn.Commands...)
		}
	}
	cl := client.New(s.URL, s.APIKey)
	var v api.VersionInfo
	if err := cl.Do(c, "GET", "/version", nil, &v); err != nil {
		a.Server.Problem, a.serverErr = err.Error(), err
		reasons = append(reasons, agentReason{Code: "server-unreachable", Text: fmt.Sprintf("cannot reach %s: %v", s.URL, err)})
		if isLoopbackURL(s.URL) {
			// The server's own command, which stays running: it opens no
			// window, as the console would.
			next = append(next, startCommandFor(s.URL))
		}
		a.agentOutcome = outcome(true, reasons, next)
		return a
	}
	a.Server.Reachable, a.Server.Version, a.Server.Installation = true, v.Version, v.Installation
	var me map[string]any
	if err := cl.Do(c, "GET", "/v1/me", nil, &me); err != nil {
		a.Key, a.keyErr = &doctorKey{Problem: err.Error()}, err
		reasons = append(reasons, agentReason{Code: "key-rejected", Text: "API key rejected: " + err.Error()})
		next = append(next, commandLine("login"))
		a.agentOutcome = outcome(true, reasons, next)
		return a
	}
	id, _ := me["keyId"].(string)
	a.Key = &doctorKey{ID: id, Scopes: me["scopes"], Accepted: true}
	var caps struct {
		Items []doctorPool `json:"items"`
	}
	if err := cl.Do(c, "GET", "/v1/capabilities", nil, &caps); err == nil {
		for _, p := range caps.Items {
			a.Pools = append(a.Pools, p)
			if p.Health != "healthy" {
				reasons = append(reasons, agentReason{Code: "pool-" + p.Health, Text: fmt.Sprintf("pool %s (%s) is %s", p.Pool, p.Trust, p.Health), Subject: p.Pool})
			}
		}
	}
	a.agentOutcome = outcome(false, reasons, next)
	return a
}
