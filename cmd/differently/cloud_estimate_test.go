package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/platform/containerapps"
	"github.com/different-ai/differently/internal/platform/ecs"
)

func TestCloudClusterEstimate(t *testing.T) {
	for _, tc := range []struct {
		cloud, location, size, machine, monthly string
		count                                   int
	}{
		{"aws", "us-east-1", "standard", "", "353.32", 2},
		{"azure", "eastus", "standard", "", "280.32", 2},
		{"gcp", "us-central1-a", "standard", "", "268.67", 2},
		{"gcp", "us-central1", "standard", "", "660.02", 2},
		{"aws", "eu-west-1", "large", "m6i.large", "143.08", 1},
		{"aws", "us-east-1", "small", "p5.48xlarge", "", 1},
	} {
		f := infraFile{Cluster: infraCluster{Nodes: infraNodes{Size: tc.size, Count: tc.count}}}
		got := f.clusterEstimate(infraTarget{Cloud: tc.cloud, Location: tc.location, MachineType: tc.machine})
		if tc.monthly == "" {
			if got != nil {
				t.Errorf("invented price for %s: %+v", tc.machine, got)
			}
			continue
		}
		if got == nil || got.Monthly != tc.monthly || got.Currency != "USD" || !strings.Contains(got.Basis, "730") {
			t.Errorf("%s %s: want %s, got %+v", tc.cloud, tc.location, tc.monthly, got)
		}
	}
}

// A target whose stacks all run on its cloud's container service gets no
// cluster from cloud apply, so the estimate prices no nodes: it prices what
// the target gets instead, by the console's own rates. On AWS that is the
// NAT gateway of the network apply creates, the Fargate tasks and the
// Application Load Balancer; on Google Cloud the Cloud Run services and
// the load balancer's forwarding rules; on Azure the container apps, with
// the environment's own ingress adding nothing. Nothing is read from a
// cloud.
func TestCloudEstimateTargetWithoutCluster(t *testing.T) {
	for _, tc := range []struct {
		cloud, fields, runsOn string
		sized                 bool
		monthly, headline     string
		parts                 []string
		leavesOut             string
	}{
		{"aws", `account: "123456789012", location: us-east-1`, "ecs", true, "85.32", "about USD 85.32/month",
			[]string{"network 32.85", "compute 36.04", "balancer 16.43"}, "CloudWatch Logs"},
		{"aws", `account: "123456789012", location: us-east-1`, "ecs", false, "49.28", "at least USD 49.28/month",
			[]string{"network 32.85", "compute -", "balancer 16.43"}, "CloudWatch Logs"},
		{"gcp", `account: acme-prod, location: us-central1`, "cloud-run", true, "68.18", "about USD 68.18/month",
			[]string{"compute 49.93", "balancer 18.25"}, "Cloud Logging"},
		{"azure", `account: 00000000-0000-0000-0000-000000000000, location: eastus, resourceGroup: acme`, "container-apps", true, "39.42", "about USD 39.42/month",
			[]string{"compute 39.42"}, "the Log Analytics workspace"},
		{"azure", `account: 00000000-0000-0000-0000-000000000000, location: eastus, resourceGroup: acme`, "container-apps", false, "", "not priced",
			[]string{"compute -"}, "the Log Analytics workspace"},
	} {
		name := tc.cloud
		if !tc.sized {
			name += " unsized"
		}
		t.Run(name, func(t *testing.T) {
			isolate(t)
			fakeTools(t, nil, nil)
			fakeServiceSizes(t, tc.sized)
			file := filepath.Join(t.TempDir(), "differently.yaml")
			setup := fmt.Sprintf(`version: 2
installation: acme
targets:
  prod: {cloud: %s, %s}
stacks:
  web:
    target: prod
    release: oci://ghcr.io/example/charts/web
    version: 1.0.0
    runsOn: %s
    inputs:
      address: web.example.com
`, tc.cloud, tc.fields, tc.runsOn)
			if err := os.WriteFile(file, []byte(setup), 0o600); err != nil {
				t.Fatal(err)
			}

			out, _, err := runCLI(t, "", "cloud", "estimate", "-f", file)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(out, "prod (") || !strings.Contains(strings.SplitN(out, "\n", 2)[0], tc.headline) {
				t.Errorf("headline: want %q in\n%s", tc.headline, out)
			}
			if !strings.Contains(out, "Gets no cluster: its stacks (web) run on ") || !strings.Contains(out, tc.leavesOut) {
				t.Errorf("the target is said to get no cluster, with what the estimate leaves out:\n%s", out)
			}
			for _, cluster := range []string{"Cluster:", "m6i", "e2-standard", "Standard_D", "EKS", "GKE", "AKS"} {
				if strings.Contains(out, cluster) {
					t.Errorf("a target with no cluster is priced as one (%s):\n%s", cluster, out)
				}
			}

			out, _, err = runCLI(t, "", "cloud", "estimate", "-f", file, "-o", "json")
			if err != nil {
				t.Fatal(err)
			}
			var rows []targetEstimate
			if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 {
				t.Fatalf("json: %v\n%s", err, out)
			}
			r := rows[0]
			if r.Cluster || r.Machine != "" || !strings.Contains(r.Why, "no rule needs a cluster") {
				t.Errorf("placement: %+v", r)
			}
			var parts []string
			for _, p := range r.Parts {
				price := "-"
				if p.Estimate != nil {
					price = p.Estimate.Monthly
				} else if p.Missing == "" {
					t.Errorf("part %s has neither a price nor a reason", p.Part)
				}
				parts = append(parts, p.Part+" "+price)
			}
			if !slices.Equal(parts, tc.parts) {
				t.Errorf("parts = %v, want %v", parts, tc.parts)
			}
			switch {
			case tc.monthly == "" && r.Estimate != nil:
				t.Errorf("nothing is priced, yet the total is %+v", r.Estimate)
			case tc.monthly != "" && (r.Estimate == nil || r.Estimate.Monthly != tc.monthly):
				t.Errorf("total = %+v, want %s", r.Estimate, tc.monthly)
			}
		})
	}
}

// A target that gets a cluster is priced for its nodes, as before, and
// says which rule gives it one.
func TestCloudEstimateTargetWithCluster(t *testing.T) {
	isolate(t)
	fakeTools(t, nil, nil)
	file := filepath.Join(t.TempDir(), "differently.yaml")
	if err := os.WriteFile(file, []byte(`version: 2
installation: acme
targets:
  prod: {cloud: aws, account: "123456789012", location: us-east-1}
stacks:
  web:
    target: prod
    release: oci://ghcr.io/example/charts/web
    version: 1.0.0
    runsOn: cluster
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLI(t, "", "cloud", "estimate", "-f", file)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"prod (us-east-1): about USD 353.32/month", "Gets a cluster: stack web runs on the cluster (runsOn).", "Cluster: USD 353.32/month. 2 × m6i.xlarge"} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "NAT gateway") || strings.Contains(out, "Fargate") {
		t.Errorf("a stack on the cluster adds nothing of its own:\n%s", out)
	}
}

// fakeServiceSizes makes the estimate see what the chart runs on each
// container service, or, unsized, a chart that could not be rendered.
func fakeServiceSizes(t *testing.T, sized bool) {
	t.Helper()
	tr := &ecs.Translation{Services: []ecs.Service{{Key: "web", Desired: 2, Task: ecs.Task{CPU: 512, Memory: 1024}}}}
	run := []cloudrun.Service{{Workload: "Deployment web", Min: 1, Max: 1, CPU: 1, MemoryMiB: 512}}
	apps := []containerapps.AppSize{{Workload: "Deployment web", MinReplicas: 1, MaxReplicas: 1, CPU: .5}}
	if !sized {
		tr, run, apps = nil, nil, nil
	}
	ecsWas, runWas, appsWas := ecsTasksOf, cloudRunSizesOf, containerAppsSizesOf
	t.Cleanup(func() { ecsTasksOf, cloudRunSizesOf, containerAppsSizesOf = ecsWas, runWas, appsWas })
	ecsTasksOf = func(*localConsole, context.Context, string, *manifest.Manifest, string) *ecs.Translation { return tr }
	cloudRunSizesOf = func(*localConsole, context.Context, string, *manifest.Manifest, string) []cloudrun.Service {
		return run
	}
	containerAppsSizesOf = func(*localConsole, context.Context, string, *manifest.Manifest, string) []containerapps.AppSize {
		return apps
	}
}
