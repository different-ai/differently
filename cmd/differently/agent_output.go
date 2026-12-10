package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// What a command an agent or a script drives says with -o json, beside its
// own fields (docs/guides/agents.md, "Read JSON, not words"). The fields
// are the same on every such command, so a script reads them one way:
//
//	ok       true exactly when exit is 0
//	exit     the status the command exits with: 0, 1, 2 for a wait that
//	         timed out, or 3 for an apply that changed nothing because it
//	         needs a person's yes
//	reasons  why it is not ok, or what is worth knowing: a code that stays
//	         the same between releases, the words a person reads, and what
//	         it is about
//	next     the commands to run next, ready to run
//
// A command whose answer was a JSON array before carries the same fields on
// each element instead, so that no script that reads the array breaks.

// agentOutcome is the part of a JSON answer that is the same everywhere.
type agentOutcome struct {
	OK      bool          `json:"ok"`
	Exit    int           `json:"exit"`
	Reasons []agentReason `json:"reasons"`
	Next    []string      `json:"next"`
}

// agentReason is one reason, as a code and as words.
type agentReason struct {
	// Code is kebab-case and stays the same between releases.
	Code string `json:"code"`
	Text string `json:"text"`
	// Subject is what the reason is about: a stack, a target, a tool, a
	// DNS entry. Empty when it is about the whole command.
	Subject string `json:"subject,omitempty"`
}

// Exit statuses. A wait that timed out exits 2, so a script can wait again.
// An apply that stopped before changing anything, because what it would
// change needs a person's yes (--yes, --accept-downtime), exits 3, so a
// script never takes a plan for a change. Anything else that fails exits 1.
const (
	exitOK         = 0
	exitFailed     = 1
	exitTimeout    = 2
	exitNotApplied = 3
)

// outcome is an agentOutcome with exit worked out from the reasons that
// fail: failing is true when the command fails.
func outcome(failing bool, reasons []agentReason, next []string) agentOutcome {
	o := agentOutcome{OK: !failing, Reasons: reasons, Next: next}
	if failing {
		o.Exit = exitFailed
	}
	return o.normal()
}

// outcomeOf is an agentOutcome that exits as err does: 0 when it is nil.
func outcomeOf(err error, reasons []agentReason, next []string) agentOutcome {
	o := agentOutcome{Reasons: reasons, Next: next}
	if err != nil {
		o.Exit = exitCodeOf(err)
	}
	return o.normal()
}

// notApplied is the error of an apply that changed nothing because a
// person has not said yes: it exits 3.
func notApplied(err error) error {
	return &exitError{code: exitNotApplied, err: err}
}

// normal is o with empty lists rather than null, so a script can always
// iterate them.
func (o agentOutcome) normal() agentOutcome {
	if o.Reasons == nil {
		o.Reasons = []agentReason{}
	}
	if o.Next == nil {
		o.Next = []string{}
	}
	o.OK = o.Exit == exitOK
	return o
}

// exitError makes the CLI exit with a status other than 1.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// exitCodeOf is the status a failed command exits with.
func exitCodeOf(err error) int {
	var e *exitError
	if errors.As(err, &e) && e.code != exitOK {
		return e.code
	}
	return exitFailed
}

// failWith is the error a command returns after its answer said why: the
// reasons' words joined, exiting with o's status.
func failWith(o agentOutcome) error {
	if o.OK {
		return nil
	}
	var words []string
	for _, r := range o.Reasons {
		if r.Subject != "" {
			words = append(words, r.Subject+": "+r.Text)
		} else {
			words = append(words, r.Text)
		}
	}
	if len(words) == 0 {
		words = []string{fmt.Sprintf("exit %d", o.Exit)}
	}
	return &exitError{code: o.Exit, err: errors.New(strings.Join(words, "; "))}
}

// commandLine is a differently command a person or an agent can paste: the
// arguments quoted only where a shell needs it.
func commandLine(args ...string) string {
	out := []string{"differently"}
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\n'\"$`\\|&;<>()*?[]#~!{}") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// fileArgs are the -f arguments that name the setup file a command read,
// so a next step reads the same one: none when the command found the file
// itself, as the next one will.
func fileArgs(cmd *cobra.Command, file string) []string {
	f := cmd.Flags().Lookup("file")
	if f == nil || !f.Changed {
		return nil
	}
	if file == "" {
		file = f.Value.String()
	}
	return []string{"-f", file}
}
