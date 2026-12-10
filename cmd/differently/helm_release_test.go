package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
)

// What Helm 4 answered on kind after an update that was rolled back and a
// second that never became ready: the deployed revision is the rollback,
// which names the revision it went back to and records no source.
const historyAfterRollbacks = `[
{"revision":1,"status":"superseded","chart":"hello-1.0.0","description":"Differently chart source: oci://registry.localhost:5301/charts/hello"},
{"revision":2,"status":"superseded","chart":"hello-1.4.0","description":"Differently chart source: oci://registry.localhost:5301/charts/hello"},
{"revision":3,"status":"deployed","chart":"hello-1.0.0","description":"Rollback to 1"},
{"revision":4,"status":"failed","chart":"hello-1.4.1","description":"Upgrade \"fail\" failed: resource Deployment/fail/fail-web not ready. status: Failed, message: Progress deadline exceeded"}]`

func TestTheChartSourceOfARollback(t *testing.T) {
	oldRun := toolRun
	t.Cleanup(func() { toolRun = oldRun })
	for _, c := range []struct {
		name, status, latest string
	}{
		{"rolled back", "deployed", `[{"revision":3,"status":"deployed","chart":"hello-1.0.0","description":"Rollback to 1"}]`},
		{"rolled back, then failed", "failed", historyAfterRollbacks},
	} {
		t.Run(c.name, func(t *testing.T) {
			var maxes []string
			toolRun = func(_ context.Context, name string, args ...string) (string, error) {
				switch args[0] {
				case "list":
					chart := map[string]string{"deployed": "hello-1.0.0", "failed": "hello-1.4.1"}[c.status]
					return `[{"name":"fail","chart":"` + chart + `","status":"` + c.status + `"}]`, nil
				case "history":
					maxes = append(maxes, flag(args, "--max"))
					if flag(args, "--max") == "1" {
						return c.latest, nil
					}
					return historyAfterRollbacks, nil
				}
				t.Fatalf("%s %s", name, strings.Join(args, " "))
				return "", nil
			}
			r, err := helmRelease(context.Background(), "lab", "fail", "fail", "hello")
			if err != nil {
				t.Fatal(err)
			}
			if r.version != "1.0.0" || r.source != "oci://registry.localhost:5301/charts/hello" {
				t.Fatalf("version %q, source %q", r.version, r.source)
			}
			if c.status == "deployed" && !slices.Equal(maxes, []string{"1", "50"}) {
				t.Fatalf("history read with --max %v", maxes)
			}
		})
	}
}

func TestChartSourceStopsWhereTheHistoryDoes(t *testing.T) {
	history := []helmRevision{
		{Revision: 7, Description: "Rollback to 3"},
		{Revision: 8, Description: "Rollback to 7"},
		{Revision: 9, Description: "Rollback to 9"},
	}
	for _, h := range history {
		if s := chartSource(history, h); s != "" {
			t.Errorf("revision %d: %q, from a revision Helm no longer keeps", h.Revision, s)
		}
	}
	history[0].Description = "Rollback to 8"
	if s := chartSource(history, history[1]); s != "" {
		t.Errorf("a loop of rollbacks: %q", s)
	}
}

// diff names the newest version a range allows, but never as the one
// differently update takes when an update to it failed: that one is held
// until --retry, and update takes the newest that is not held.
func TestTheVersionLineLeavesHeldVersionsOut(t *testing.T) {
	r, err := chart.ParseRange("^1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	available := []string{"1.0.0", "1.1.0", "1.4.0", "1.4.1", "2.0.0"}
	for _, c := range []struct {
		held []string
		want string
	}{
		{nil, "version: ^1.0.0 is 1.0.0 (installed); 1.4.1 is the newest it allows, from the signed feed: differently update takes it"},
		{[]string{"1.4.1"}, "version: ^1.0.0 is 1.0.0 (installed); 1.4.1 is the newest it allows, from the signed feed, and is held because an update to it failed (differently update --retry tries it again); differently update takes 1.4.0"},
		{[]string{"1.1.0", "1.4.0", "1.4.1"}, "version: ^1.0.0 is 1.0.0 (installed); 1.4.1 is the newest it allows, from the signed feed, and is held because an update to it failed (differently update --retry tries it again)"},
	} {
		if got := newerVersionLine(r, "1.0.0", available, c.held, "the signed feed"); got != c.want {
			t.Errorf("held %v:\n got  %s\n want %s", c.held, got, c.want)
		}
	}
}
