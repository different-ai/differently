package ecs

import (
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/openworktest"
	"github.com/different-ai/differently/internal/tfrun"
)

// TestOpenWorkEnterpriseChartTranslates renders the published OpenWork
// chart with the example's description and translates every render for
// ECS (internal/platform/openworktest says where the chart comes from and
// when the test is skipped).
//
// ECS runs every part. The runner's Deployment says strategy: Recreate and
// keeps its conversations on a volume: ECS keeps the ask, so the runner's
// service, and only it, stops its tasks before the new ones start (a
// minimum healthy percent of 0). `diff` reports every change to a stack
// with the runner as downtime for that (stack_downtime.go).
func TestOpenWorkEnterpriseChartTranslates(t *testing.T) {
	dir, version := openworktest.Dir(t)
	r := openworktest.Check(t, dir, nil)
	if fit := r.Fit(platform.ECS); !fit.Runs {
		t.Fatalf("openwork-ee %s cannot run on ECS:\n- %s", version, strings.Join(fit.Reasons, "\n- "))
	}
	withRunner := 0
	for _, label := range r.Renders {
		in := input(r.Portable[label])
		tr, err := Translate(in)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		certify(&in, tr)
		files, tr, err := Render(in)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if len(tr.Services) == 0 || len(files[tfrun.MainFile]) == 0 {
			t.Errorf("%s: no service translated", label)
		}
		var stopFirst []string
		for _, s := range tr.Services {
			if s.Recreate {
				stopFirst = append(stopFirst, s.Workload)
			}
		}
		main := strings.Join(strings.Fields(string(files[tfrun.MainFile])), " ")
		stops := strings.Count(main, "deployment_minimum_healthy_percent = 0 deployment_maximum_percent = 100")
		want := 0
		if openworktest.HasRunner(label) {
			want = 1
			withRunner++
			if len(stopFirst) != 1 || stopFirst[0] != "Deployment openwork-headless-runner" {
				t.Errorf("%s: the services that stop their tasks first are %v, want the runner's alone", label, stopFirst)
			}
		}
		if len(stopFirst) != want || stops != want {
			t.Errorf("%s: %d services stop their tasks first (%v), %d in the configuration, want %d", label, len(stopFirst), stopFirst, stops, want)
		}
		t.Logf("%s: %d service(s), %d schedule(s), migration %v, hosts %s", label, len(tr.Services), len(tr.Schedules), tr.Migration != nil, strings.Join(tr.Hosts, ", "))
	}
	if withRunner == 0 {
		t.Error("no render turned the runner part on")
	}
}
