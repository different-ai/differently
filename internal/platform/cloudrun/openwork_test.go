package cloudrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// openWorkChart is OpenWork's published chart. It is not copied here: the
// test pulls it when Helm can, and is skipped when it cannot.
const openWorkChart = "oci://ghcr.io/different-ai/charts/openwork-ee"

// TestOpenWorkPublishedChart renders OpenWork's published chart, at the
// version examples/stacks/openwork/differently.yaml deploys, with its
// description there, and translates every render for Cloud Run. With every
// part on, the application's Ingress (web, chat, API) and the model
// gateway's share one load balancer, one URL map and one certificate, and
// every host gets a DNS record. DIFFERENTLY_OPENWORK_VERSION picks another
// release; DIFFERENTLY_OPENWORK_CHART names a folder holding the chart's
// source instead, such as packaging/helm/openwork-ee in a checkout of
// OpenWork. The chart is private: the test runs where helm is signed in to
// ghcr.io (helm registry login ghcr.io) and is skipped elsewhere. Once it
// has the chart, a release that misses the contract or cannot run on Cloud
// Run fails it.
func TestOpenWorkPublishedChart(t *testing.T) {
	needsHelm(t)
	version := os.Getenv("DIFFERENTLY_OPENWORK_VERSION")
	if version == "" {
		setup, err := os.ReadFile("../../../examples/stacks/openwork/differently.yaml")
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`release: ` + regexp.QuoteMeta(openWorkChart) + `\s+version: (\S+)`).FindSubmatch(setup)
		if m == nil {
			t.Fatal("examples/stacks/openwork/differently.yaml names no openwork-ee version")
		}
		version = string(m[1])
	}
	dir := os.Getenv("DIFFERENTLY_OPENWORK_CHART")
	if dir != "" {
		version = dir
	} else {
		tmp := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "helm", "pull", openWorkChart, "--version", version, "--untar", "--destination", tmp).CombinedOutput()
		if err != nil {
			t.Skipf("helm cannot pull %s %s (it is private; helm registry login ghcr.io): %s", openWorkChart, version, firstLineOf(string(out)))
		}
		dir = filepath.Join(tmp, "openwork-ee")
	}
	r, err := chart.Check(context.Background(), chart.Options{
		Dir: dir, Description: "../../../examples/stacks/openwork/stack.yaml", Render: chart.Helm,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Met {
		t.Fatalf("openwork-ee %s does not meet the contract with examples/stacks/openwork/stack.yaml: %+v", version, r.Items)
	}
	if fit := r.Fit(platform.CloudRun); !fit.Runs {
		t.Fatalf("openwork-ee %s cannot run on Cloud Run:\n- %s", version, strings.Join(fit.Reasons, "\n- "))
	}
	label := r.Renders[0]
	for _, l := range r.Renders {
		p := r.Portable[l]
		if _, err := Translate(p, pinned(t, p, settings("openwork"))); err != nil {
			t.Errorf("%s: %v", l, err)
		}
		if strings.Contains(l, " and parts ") && strings.Contains(l, "gateway") {
			label = l
		}
	}
	p := r.Portable[label]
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

	res, err := Translate(p, pinned(t, p, settings("openwork")))
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if strings.Join(res.Hosts, " ") != strings.Join(hosts, " ") {
		t.Errorf("%s: the load balancer answers %v, the Ingresses name %v", label, res.Hosts, hosts)
	}
	main := string(res.Main)
	if strings.Count(main, `resource "google_compute_url_map" "lb"`) != 1 || strings.Count(main, `resource "google_compute_managed_ssl_certificate"`) != 1 {
		t.Errorf("%s: the %d Ingresses do not share one URL map and one certificate", label, ingresses)
	}
	if recs := res.Records("203.0.113.7"); len(recs) != len(hosts) {
		t.Errorf("%s: DNS records %v for hosts %v", label, recs, hosts)
	}
	t.Logf("%s: %d Ingresses, hosts %v, %d services", label, ingresses, hosts, len(res.Services))
}

func firstLineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
