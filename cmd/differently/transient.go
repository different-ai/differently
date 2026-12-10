package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// A connection to a cluster's API server, or to the repository or registry
// a chart is pulled from, sometimes breaks on the way: a TLS record arrives
// corrupted, a handshake times out, the far end resets the connection.
// Nothing answered, and the same command a moment later usually works.
// kubectl and helm commands that only read, or that set the cluster to what
// they are given (kubectl apply), are run again a few times when one of
// these breaks them, and say so. Everything else runs once: a command that
// may have done part of its work before the connection broke is not safe to
// repeat.

// transientBreaks are the few failures that are a broken connection and
// not an answer, as Go's TLS and HTTP clients word them in kubectl's and
// helm's errors.
var transientBreaks = []string{
	"tls: bad record MAC",
	"TLS handshake timeout",
	"connection reset by peer",
	"http2: client connection lost",
}

// transientWaits are the pauses before each further attempt: three
// attempts in all, about seven seconds of waiting. Tests set them to zero.
var transientWaits = []time.Duration{2 * time.Second, 5 * time.Second}

// helmClockSkew is how far the cluster's clock may run behind this
// machine's for a revision Helm wrote before an attempt to still read as
// older than it.
const helmClockSkew = 2 * time.Minute

// transientBreak is the break a command's error names, "" for any other
// failure.
func transientBreak(text string) string {
	for _, b := range transientBreaks {
		if strings.Contains(text, b) {
			return b
		}
	}
	return ""
}

// repeatable reports whether a kubectl or helm command may run again after
// its connection broke: it only reads, or it is kubectl apply, which sets
// objects to what it is given, so a second run changes nothing the first
// did not. helm upgrade is safe only while Helm has written no revision
// (helmUntouched).
func repeatable(executable string, args []string) bool {
	verb, sub := commandVerb(args)
	switch executable {
	case "kubectl":
		switch verb {
		case "get", "describe", "logs", "explain", "version", "api-resources", "api-versions", "cluster-info", "config", "wait", "apply":
			return true
		case "auth":
			return sub == "can-i" || sub == "whoami"
		case "rollout":
			return sub == "status" || sub == "history"
		}
	case "helm":
		switch verb {
		case "get", "status", "list", "ls", "history", "show", "version", "pull":
			return true
		}
	}
	return false
}

// commandValueFlags are the kubectl and helm flags written before the
// command whose value is the next argument.
var commandValueFlags = map[string]bool{
	"--context": true, "--kube-context": true, "--namespace": true, "-n": true, "--kubeconfig": true,
	"--cluster": true, "--user": true, "--server": true, "-s": true, "--request-timeout": true, "--as": true, "--token": true,
}

// commandVerb is a kubectl or helm command's verb and the word after it:
// "get" and "secret", "rollout" and "restart".
func commandVerb(args []string) (verb, sub string) {
	var words []string
	for i := 0; i < len(args) && len(words) < 2; i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if commandValueFlags[a] {
				i++
			}
			continue
		}
		words = append(words, a)
	}
	switch len(words) {
	case 0:
		return "", ""
	case 1:
		return words[0], ""
	}
	return words[0], words[1]
}

// helmUntouched reports whether a helm upgrade that failed on a broken
// connection left the release as it found it, so that running it again is
// the same as running it once. It is when the release does not exist, or
// when its latest revision is settled and older than the attempt. Any
// other answer, or none, or a release name that is not certain
// (helmReleaseOf), means Helm may have started, and it is not run again.
func helmUntouched(ctx context.Context, args []string, started time.Time) bool {
	name, scope := helmReleaseOf(args)
	if name == "" {
		return false
	}
	out, err := toolRun(ctx, "helm", append([]string{"history", name, "--max", "1", "-o", "json"}, scope...)...)
	if err != nil {
		return strings.Contains(err.Error(), "release: not found")
	}
	var history []struct {
		Status  string `json:"status"`
		Updated string `json:"updated"`
	}
	if json.Unmarshal([]byte(out), &history) != nil || len(history) != 1 {
		return false
	}
	updated, err := time.Parse(time.RFC3339Nano, history[0].Updated)
	if err != nil || strings.HasPrefix(history[0].Status, "pending") {
		return false
	}
	return updated.Before(started.Add(-helmClockSkew))
}

// helmReleaseOf is the release a helm upgrade names, and the flags that
// say where it is. The name is read only where it is certain: straight
// after "upgrade", or after "upgrade --install". Anywhere later a flag's
// value could be taken for it (--version 1.2.3), and history would then
// answer for another release, so the name is "" and the upgrade is not
// run again.
func helmReleaseOf(args []string) (string, []string) {
	var name string
	var scope []string
	verb := -1
	for i := 0; i < len(args); i++ {
		a := args[i]
		if verb >= 0 && name == "" && i == verb+1 && (a == "--install" || a == "-i") {
			verb = i // the name may follow
			continue
		}
		if strings.HasPrefix(a, "-") {
			key, _, inline := strings.Cut(a, "=")
			if key == "--kube-context" || key == "--namespace" || key == "-n" || key == "--kubeconfig" {
				if inline {
					scope = append(scope, a)
				} else if i+1 < len(args) {
					scope = append(scope, a, args[i+1])
				}
			}
			if commandValueFlags[key] && !inline {
				i++
			}
			continue
		}
		switch {
		case verb < 0:
			if a != "upgrade" {
				return "", nil
			}
			verb = i
		case name == "" && i == verb+1:
			name = a
		}
	}
	if name == "" {
		return "", nil
	}
	return name, scope
}

// connectedTo is what a kubectl or helm command was talking to when its
// connection broke: helm pull and show fetch a chart from its repository
// or registry, and the rest talk to the cluster.
func connectedTo(executable, verb string) string {
	if executable == "helm" && (verb == "pull" || verb == "show") {
		return "the chart's repository or registry"
	}
	return "the cluster"
}

// tryAgain says whether a failed command should run again, after waiting,
// and says so: attempt is the one that failed, text its error and output.
// It never repeats a command that is not safe to repeat.
func tryAgain(ctx context.Context, attempt int, executable string, args []string, text string, started time.Time) bool {
	brk := transientBreak(text)
	if brk == "" || attempt > len(transientWaits) {
		return false
	}
	if verb, _ := commandVerb(args); executable == "helm" && verb == "upgrade" {
		if !helmUntouched(ctx, args, started) {
			return false
		}
	} else if !repeatable(executable, args) {
		return false
	}
	wait := transientWaits[attempt-1]
	verb, sub := commandVerb(args)
	fmt.Fprintf(stackProgress, "  %s %s: the connection to %s broke (%s); trying again in %s (attempt %d of %d)\n",
		executable, strings.TrimSpace(verb+" "+sub), connectedTo(executable, verb), brk, wait, attempt+1, len(transientWaits)+1)
	select {
	case <-ctx.Done():
		return false
	case <-time.After(wait):
		return true
	}
}
