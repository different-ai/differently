package cloudrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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

// TestOpenWorkPublishedChart renders OpenWork's published chart with its
// description in examples/stacks/openwork, every part on, and translates it:
// the application's Ingress (web, chat, API) and the model gateway's share
// one load balancer, one URL map and one certificate, and every host gets a
// DNS record. DIFFERENTLY_OPENWORK_VERSION picks the release (0.18.75 by
// default); DIFFERENTLY_OPENWORK_CHART names a folder holding the chart's
// source instead, such as packaging/helm/openwork-ee in a checkout of
// OpenWork. It is skipped when Helm cannot pull the chart, when that release
// does not meet the contract with this description, or when its chart cannot
// run on Cloud Run, each with the reason.
func TestOpenWorkPublishedChart(t *testing.T) {
	needsHelm(t)
	version := os.Getenv("DIFFERENTLY_OPENWORK_VERSION")
	if version == "" {
		version = "0.18.75"
	}
	dir := os.Getenv("DIFFERENTLY_OPENWORK_CHART")
	if dir != "" {
		version = dir
	} else {
		tmp := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "helm", "pull", openWorkChart, "--version", version, "--untar", "--destination", tmp).CombinedOutput()
		if err != nil {
			t.Skipf("helm cannot pull %s %s: %s", openWorkChart, version, firstLineOf(string(out)))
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
		t.Skipf("openwork-ee %s does not meet the contract with examples/stacks/openwork/stack.yaml: %+v", version, r.Items)
	}
	label := r.Renders[0]
	for _, l := range r.Renders {
		if strings.Contains(l, " and parts ") && strings.Contains(l, "gateway") {
			label = l
			break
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
	if fit := r.Fit(platform.CloudRun); !fit.Runs {
		t.Skipf("openwork-ee %s, whose Ingresses name %v, cannot run on Cloud Run: %s", version, hosts, strings.Join(fit.Reasons, "; "))
	}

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
