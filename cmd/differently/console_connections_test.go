package main

import (
	"context"
	"errors"
	"testing"
)

func TestSummaryCLIConnections(t *testing.T) {
	look, run := toolLook, toolRun
	t.Cleanup(func() { toolLook, toolRun = look, run })
	toolLook = func(tool string) (string, error) {
		if tool == "kubectl" {
			return "", errors.New("missing")
		}
		return tool, nil
	}
	toolRun = func(_ context.Context, tool string, _ ...string) (string, error) {
		switch tool {
		case "az":
			return "2027-01-10", nil
		case "gcloud":
			return "", nil
		default:
			return "", errors.New("sensitive raw provider error")
		}
	}
	got := summaryCLIConnections(context.Background())
	for i, want := range []string{"verified", "no-account", "unknown", "missing"} {
		if got[i].State != want {
			t.Errorf("%s state = %s, want %s", got[i].Tool, got[i].State, want)
		}
	}
	toolRun = func(_ context.Context, tool string, _ ...string) (string, error) { return "selected", nil }
	toolLook = func(tool string) (string, error) { return tool, nil }
	got = summaryCLIConnections(context.Background())
	for i, want := range []string{"verified", "selected", "verified", "context"} {
		if got[i].State != want {
			t.Errorf("%s state = %s, want %s", got[i].Tool, got[i].State, want)
		}
	}
	toolRun = func(_ context.Context, _ string, _ ...string) (string, error) { return "", nil }
	if state := summaryCLIConnections(context.Background())[3].State; state != "no-context" {
		t.Fatalf("empty kubectl context reported as %q", state)
	}
}
