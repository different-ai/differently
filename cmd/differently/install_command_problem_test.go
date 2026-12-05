package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A failed Helm install says why, not what it was doing: Helm prints
// "Installing it now." first and its error last.
func TestAFailedCommandSaysWhy(t *testing.T) {
	helm := "Release \"openwork\" does not exist. Installing it now.\n" +
		"Error: failed pre-install: resource Job/openwork-rehearsal/openwork-migrate not ready. status: Failed, message: Job Failed. failed: 3/1\n"
	for _, tc := range []struct{ out, want string }{
		{helm, "Error: failed pre-install: resource Job/openwork-rehearsal/openwork-migrate not ready. status: Failed, message: Job Failed. failed: 3/1"},
		{"error: the server doesn't have a resource type \"x\"\n", "error: the server doesn't have a resource type \"x\""},
		{"one\nthe last line says it\n\n", "the last line says it"},
	} {
		if got := commandProblem(tc.out); got != tc.want {
			t.Errorf("commandProblem(%q) = %q, want %q", tc.out, got, tc.want)
		}
	}

	run := runInstallCommand
	t.Cleanup(func() { runInstallCommand = run })
	runInstallCommand = func(context.Context, []byte, string, ...string) ([]byte, error) {
		return []byte(helm), errors.New("exit status 1")
	}
	_, err := installExec(context.Background(), "helm upgrade --install openwork", nil, "helm", "upgrade")
	if err == nil || strings.Contains(err.Error(), "Installing it now") || !strings.Contains(err.Error(), "Job Failed") {
		t.Errorf("err = %v", err)
	}
}
