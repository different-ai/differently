package main

import (
	"net"
	"strings"
	"testing"
)

var netDNSError = net.DNSError{Err: "no such host", Name: "notes.acme.com", IsNotFound: true}

// commandWords splits a command line as a shell would split what
// commandLine writes: words between spaces, and single-quoted words.
func commandWords(line string) []string {
	var words []string
	var word strings.Builder
	quoted, in := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\'':
			quoted, in = !quoted, true
		case c == ' ' && !quoted:
			if in {
				words = append(words, word.String())
				word.Reset()
				in = false
			}
		default:
			word.WriteByte(c)
			in = true
		}
	}
	if in {
		words = append(words, word.String())
	}
	return words
}

// checkNextCommands fails the test when a next step is not a command the
// CLI has, with flags it takes and as many arguments as it takes.
func checkNextCommands(t *testing.T, lines []string) {
	t.Helper()
	for _, line := range lines {
		// The one step that is the server's command, not the CLI's.
		if line == localServerCommand {
			continue
		}
		words := commandWords(line)
		if len(words) < 2 || words[0] != "differently" {
			t.Errorf("next step %q is not a differently command", line)
			continue
		}
		saved := flagOutput
		root := newRoot()
		flagOutput = saved
		c, rest, err := root.Find(words[1:])
		if err != nil || c == root {
			t.Errorf("next step %q names no command: %v", line, err)
			continue
		}
		if err := c.ParseFlags(rest); err != nil {
			t.Errorf("next step %q: %v", line, err)
			continue
		}
		if err := c.ValidateArgs(c.Flags().Args()); err != nil {
			t.Errorf("next step %q: %v", line, err)
		}
	}
}

func TestCommandLineQuotesOnlyWhatAShellNeeds(t *testing.T) {
	got := commandLine("status", "notes", "-f", "/tmp/my setup/differently.yaml", "--since", "it's")
	want := `differently status notes -f '/tmp/my setup/differently.yaml' --since 'it'\''s'`
	if got != want {
		t.Errorf("commandLine = %s, want %s", got, want)
	}
	if w := commandWords("differently status notes -f '/tmp/my setup/differently.yaml'"); len(w) != 5 || w[4] != "/tmp/my setup/differently.yaml" {
		t.Errorf("shellWords = %q", w)
	}
}

func TestEmptyListsAreArraysAndOKFollowsExit(t *testing.T) {
	o := agentOutcome{Exit: exitTimeout}.normal()
	if o.OK || o.Reasons == nil || o.Next == nil {
		t.Errorf("normal() = %+v", o)
	}
	if o := outcome(false, nil, nil); !o.OK || o.Exit != 0 {
		t.Errorf("outcome(false) = %+v", o)
	}
	err := failWith(outcome(true, []agentReason{{Code: "not-healthy", Text: "not healthy", Subject: "notes"}}, nil))
	if err == nil || err.Error() != "notes: not healthy" || exitCodeOf(err) != exitFailed {
		t.Errorf("failWith = %v", err)
	}
}
