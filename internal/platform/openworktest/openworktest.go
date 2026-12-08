// Package openworktest gives the platforms' tests OpenWork's published
// chart, checked with the description examples/stacks/openwork deploys it
// with. Nothing of the chart is kept in the repository: it is private, so
// a test that uses it runs where Helm is signed in to its registry (helm
// registry login ghcr.io), as in CI, or where DIFFERENTLY_OPENWORK_CHART
// names a folder with the chart, and is skipped elsewhere.
package openworktest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
)

// Published is where OpenWork publishes the chart.
const Published = "oci://ghcr.io/different-ai/charts/openwork-ee"

// RunnerKeepsADisk is how the chart's runner part reads to a platform: its
// Deployment says strategy: Recreate and keeps the runner's conversations
// on a volume. ECS keeps the ask; a platform that starts a new revision
// beside the old one refuses it, with these words first.
const RunnerKeepsADisk = "Deployment openwork-headless-runner: says strategy: Recreate and mounts PersistentVolumeClaim openwork-headless-runner, so its pods must stop before the new ones start; "

// Example is the folder of the example that deploys the chart.
func Example() string {
	_, here, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(here), "..", "..", "..", "examples", "stacks", "openwork")
}

// Dir is the chart's folder and the version in it: the version the
// example's differently.yaml deploys, or DIFFERENTLY_OPENWORK_VERSION's,
// pulled with Helm; or the folder DIFFERENTLY_OPENWORK_CHART names, such
// as packaging/helm/openwork-ee in a checkout of OpenWork. The test is
// skipped when Helm is not installed or cannot pull the chart.
func Dir(t *testing.T) (dir, version string) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
	if dir := os.Getenv("DIFFERENTLY_OPENWORK_CHART"); dir != "" {
		return dir, dir
	}
	version = os.Getenv("DIFFERENTLY_OPENWORK_VERSION")
	if version == "" {
		setup, err := os.ReadFile(filepath.Join(Example(), "differently.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`release: ` + regexp.QuoteMeta(Published) + `\s+version: (\S+)`).FindSubmatch(setup)
		if m == nil {
			t.Fatal("examples/stacks/openwork/differently.yaml names no openwork-ee version")
		}
		version = string(m[1])
	}
	tmp := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "helm", "pull", Published, "--version", version, "--untar", "--destination", tmp).CombinedOutput()
	if err != nil {
		t.Skipf("helm cannot pull %s %s (it is private; helm registry login ghcr.io): %s", Published, version, firstLine(string(out)))
	}
	return filepath.Join(tmp, "openwork-ee"), version
}

// Check checks the chart in dir with the example's description: for the
// chart when on is nil, and for a stack with on's profile and parts
// otherwise. A chart that misses the contract fails the test.
func Check(t *testing.T, dir string, on *chart.Selection) *chart.Report {
	t.Helper()
	r, err := chart.Check(context.Background(), chart.Options{Dir: dir, Description: filepath.Join(Example(), "stack.yaml"), Render: chart.Helm, Stack: on})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Met {
		t.Fatalf("openwork-ee does not meet the contract with examples/stacks/openwork/stack.yaml: %+v", r.Items)
	}
	return r
}

// Parts are the description's parts, by name: those a stack can turn on
// without the runner, and those that are the runner or need it.
func Parts(t *testing.T) (free, runner []string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(Example(), "stack.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := chart.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	var needs func(part string, seen map[string]bool) bool
	needs = func(part string, seen map[string]bool) bool {
		if part == "runner" {
			return true
		}
		if seen[part] {
			return false
		}
		seen[part] = true
		return slices.ContainsFunc(d.Parts[part].Requires, func(r string) bool { return needs(r, seen) })
	}
	for name := range d.Parts {
		if needs(name, map[string]bool{}) {
			runner = append(runner, name)
		} else {
			free = append(free, name)
		}
	}
	sort.Strings(free)
	sort.Strings(runner)
	if len(free) == 0 || !slices.Contains(runner, "runner") {
		t.Fatalf("examples/stacks/openwork/stack.yaml: parts without the runner %v, with it %v", free, runner)
	}
	return free, runner
}

// HasRunner reports whether a render's label says the runner part is on.
func HasRunner(label string) bool {
	_, parts, ok := strings.Cut(label, " and parts ")
	return ok && slices.Contains(strings.Split(parts, ", "), "runner")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
