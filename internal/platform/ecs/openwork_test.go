package ecs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/tfrun"
)

// The example setup file names the chart version OpenWork deploys.
const openworkExample = "../../../examples/stacks/openwork"

// TestOpenWorkEnterpriseChartTranslates renders the published OpenWork
// chart with the example's description and translates it for ECS. The
// chart is private: the test runs where helm is signed in to ghcr.io
// (helm registry login ghcr.io) and is skipped elsewhere. Nothing of the
// chart is kept in the repository.
func TestOpenWorkEnterpriseChartTranslates(t *testing.T) {
	needsHelm(t)
	setup, err := os.ReadFile(filepath.Join(openworkExample, "differently.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`release: (oci://\S+/openwork-ee)\s+version: (\S+)`).FindSubmatch(setup)
	if m == nil {
		t.Fatal("examples/stacks/openwork/differently.yaml names no openwork-ee release and version")
	}
	ref, version := string(m[1]), string(m[2])

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "helm", "pull", ref, "--version", version, "--untar", "--untardir", dir).CombinedOutput(); err != nil {
		t.Skipf("helm could not fetch %s %s (it is private; helm registry login ghcr.io): %s", ref, version, strings.TrimSpace(string(out)))
	}

	r, err := chart.Check(context.Background(), chart.Options{Dir: filepath.Join(dir, "openwork-ee"), Description: filepath.Join(openworkExample, "stack.yaml"), Render: chart.Helm})
	if err != nil {
		t.Fatal(err)
	}
	if fit := r.Fit(platform.ECS); !fit.Runs {
		t.Fatalf("openwork-ee %s cannot run on ECS:\n- %s", version, strings.Join(fit.Reasons, "\n- "))
	}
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
		t.Logf("%s: %d service(s), %d schedule(s), migration %v, hosts %s", label, len(tr.Services), len(tr.Schedules), tr.Migration != nil, strings.Join(tr.Hosts, ", "))
	}
}
