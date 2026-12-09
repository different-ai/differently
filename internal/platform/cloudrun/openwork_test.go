package cloudrun

import (
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/openworktest"
)

// TestOpenWorkPublishedChart renders OpenWork's published chart, at the
// version examples/stacks/openwork/differently.yaml deploys, with its
// description there, and pins where Cloud Run stands with it
// (internal/platform/openworktest says where the chart comes from and when
// the test is skipped).
//
// The runner part cannot run on Cloud Run, and nothing else stops the
// chart: the runner's Deployment says strategy: Recreate and keeps its
// conversations on a volume, and Cloud Run starts a new revision beside
// the old one. So the chart as a whole is refused by that reason alone, a
// stack with the runner (or Workbot or its computers, which need it) is
// refused by it, and a stack with every other part runs and translates.
// The hosts its Ingresses name then share one load balancer, one URL map
// and one certificate, and every host gets a DNS record.
func TestOpenWorkPublishedChart(t *testing.T) {
	dir, version := openworktest.Dir(t)
	free, runner := openworktest.Parts(t)
	const startsBeside = "Cloud Run starts the new revision while the old one runs, and both would write the volume"

	// The chart, over every render.
	r := openworktest.Check(t, dir, nil)
	fit := r.Fit(platform.CloudRun)
	if fit.Runs || len(fit.Reasons) != 1 || !strings.HasPrefix(fit.Reasons[0], openworktest.RunnerKeepsADisk+startsBeside) {
		t.Fatalf("openwork-ee %s on Cloud Run: runs %v, want refused by the runner's disk alone:\n- %s", version, fit.Runs, strings.Join(fit.Reasons, "\n- "))
	}
	for _, l := range r.Renders {
		p := r.Portable[l]
		_, err := Translate(p, pinned(t, p, settings("openwork")))
		switch {
		case openworktest.HasRunner(l) && (err == nil || !strings.Contains(err.Error(), openworktest.RunnerKeepsADisk)):
			t.Errorf("%s: translated with the runner, or refused for another reason: %v", l, err)
		case !openworktest.HasRunner(l) && err != nil:
			t.Errorf("%s: %v", l, err)
		}
	}

	// A stack, by its own profile and parts.
	for _, profile := range []string{"evaluation", "small", "production"} {
		for _, part := range runner {
			r := openworktest.Check(t, dir, &chart.Selection{Profile: profile, Parts: []string{part}})
			fit := r.StackFit(platform.CloudRun)
			if fit.Runs || len(fit.Reasons) != 1 || fit.Reasons[0] != openworktest.RunnerKeepsADisk+startsBeside {
				t.Errorf("profile %s with part %s (%s): runs %v, want refused by the runner's disk alone: %v", profile, part, r.StackRender, fit.Runs, fit.Reasons)
			}
		}
		r := openworktest.Check(t, dir, &chart.Selection{Profile: profile, Parts: free})
		if fit := r.StackFit(platform.CloudRun); r.StackRender == "" || !fit.Runs {
			t.Fatalf("profile %s with every part but the runner's (%v): refused:\n- %s", profile, free, strings.Join(fit.Reasons, "\n- "))
		}
		p := r.Portable[r.StackRender]
		res, err := Translate(p, pinned(t, p, settings("openwork")))
		if err != nil {
			t.Fatalf("%s: %v", r.StackRender, err)
		}
		var hosts []string
		ingresses := 0
		for _, o := range p.Objects {
			if o.Route == nil {
				continue
			}
			ingresses++
			for _, path := range o.Route.Paths {
				if path.Host != "" && !slices.Contains(hosts, path.Host) {
					hosts = append(hosts, path.Host)
				}
			}
		}
		slices.Sort(hosts)
		if strings.Join(res.Hosts, " ") != strings.Join(hosts, " ") {
			t.Errorf("%s: the load balancer answers %v, the Ingresses name %v", r.StackRender, res.Hosts, hosts)
		}
		main := string(res.Main)
		if strings.Count(main, `resource "google_compute_url_map" "lb"`) != 1 || strings.Count(main, `resource "google_compute_managed_ssl_certificate"`) != 1 {
			t.Errorf("%s: the %d Ingresses do not share one URL map and one certificate", r.StackRender, ingresses)
		}
		if recs := res.Records("203.0.113.7"); len(recs) != len(hosts) {
			t.Errorf("%s: DNS records %v for hosts %v", r.StackRender, recs, hosts)
		}
		t.Logf("%s: %d Ingresses, hosts %v, %d services", r.StackRender, ingresses, hosts, len(res.Services))
	}
}
