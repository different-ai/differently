package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform/cloudrun"
)

// Cloud Run is priced from each service's fewest instances and what one
// instance is billed for, at the instance-based rates, for the whole month:
// Differently keeps each service's CPU allocated, so an idle instance costs
// what a busy one does. The free tier is named and its worth said, never
// subtracted. With nothing to price there is no estimate.
func TestCloudRunEstimateCountsEachServicesInstances(t *testing.T) {
	e := cloudRunEstimate([]cloudrun.Service{
		{Workload: "Deployment web", Min: 2, Max: 2, CPU: 1, MemoryMiB: 512},
		{Workload: "Deployment api", Min: 1, Max: 3, Autoscaled: true, CPU: 2, MemoryMiB: 2048},
		{Workload: "Deployment idle", Min: 0, Max: 1, Autoscaled: true, CPU: 8, MemoryMiB: 32768},
	})
	if e == nil || e.Monthly != "204.98" || e.Quantity != "3 instances · 4 vCPU, 3 GiB in all" || e.Rate != "USD 0.000018/vCPU-second + USD 0.000002/GiB-second" {
		t.Fatalf("estimate = %+v", e)
	}
	for _, want := range []string{"web 2 × 1 vCPU, 0.5 GiB; api 1 × 2 vCPU, 2 GiB", "at USD 0.000018/vCPU-second and USD 0.000002/GiB-second", "busy or idle", "counted at its fewest instances",
		"240,000 vCPU-seconds and 450,000 GiB-seconds a month per billing account", "is not subtracted. It is worth up to USD 5.22", "us-central1 reference rates", "Cloud Logging, are extra"} {
		if !strings.Contains(e.Basis, want) {
			t.Errorf("basis lacks %q: %s", want, e.Basis)
		}
	}
	if cloudRunEstimate(nil) != nil || cloudRunEstimate([]cloudrun.Service{{Workload: "Deployment idle", Max: 1}}) != nil {
		t.Error("nothing to price gives no estimate")
	}
	if b := cloudRunBalancerEstimate(); b.Monthly != "18.25" || b.Quantity != "2 forwarding rules" || !strings.Contains(b.Basis, "up to 5 forwarding rules") {
		t.Errorf("load balancer = %+v", b)
	}
}

// What Cloud Run would run is the chart as the real Helm renders it for the
// stack's values: the production profile's two web instances, each rounded
// up to the smallest size Cloud Run takes, kept until the chart or entry
// changes.
func TestCloudRunSizesAreTheChartRenderedForTheStack(t *testing.T) {
	needHelm(t)
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	file := filepath.Join(t.TempDir(), "differently.yaml")
	content := "version: 2\ninstallation: acme\ntargets:\n  gcp-prod: {cloud: gcp, account: acme-prod, location: us-central1}\nstacks:\n  notes:\n    target: gcp-prod\n    release: " +
		notesChart(t) + "\n    runsOn: cloud-run\n    profile: production\n    inputs:\n      address: notes.example.test\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := startLocalConsole(t, settings{})
	sizes := a.cloudRunSizes(context.Background(), file, m, "notes")
	var web *cloudrun.Service
	for i := range sizes {
		if sizes[i].Workload == "Deployment notes-web" {
			web = &sizes[i]
		}
	}
	if web == nil || web.Min != 2 || web.CPU != 1 || web.MemoryMiB != 512 {
		t.Fatalf("services = %+v", sizes)
	}
	if e := cloudRunEstimate(sizes); e == nil || !strings.Contains(e.Basis, "notes-web 2 × 1 vCPU, 0.5 GiB") {
		t.Errorf("estimate = %+v", e)
	}
	again := a.cloudRunSizes(context.Background(), file, m, "notes")
	if len(again) == 0 || &again[0] != &sizes[0] {
		t.Error("the chart is rendered again although nothing changed")
	}
}

// fakeCloudRunSizes makes the page see sizes as what the chart runs on
// Cloud Run.
func fakeCloudRunSizes(t *testing.T, sizes []cloudrun.Service) {
	t.Helper()
	was := cloudRunSizesOf
	cloudRunSizesOf = func(*localConsole, context.Context, string, *manifest.Manifest, string) []cloudrun.Service {
		return sizes
	}
	t.Cleanup(func() { cloudRunSizesOf = was })
}

// On Cloud Run the page prices the services and the load balancer, and
// leaves out only Cloud Logging, billed by use. Until the chart is sized,
// the services are named as unpriced.
func TestProjectPageOnCloudRunPricesTheServicesAndLoadBalancer(t *testing.T) {
	a := cloudRunPlanFixture(t)
	fakeTools(t, nil, nil)

	page := a.projectPage(context.Background(), "prj_one")
	service := pageComponentByID(t, page, "service")
	if service.Cost.Missing != "the Cloud Run services" {
		t.Errorf("services the chart did not size stay unpriced: %+v", service.Cost)
	}
	if !strings.Contains(page.Costs.Note, "On Google Cloud Run it leaves out the Cloud Run services and Cloud Logging, which Google Cloud bills by use.") {
		t.Errorf("note = %q", page.Costs.Note)
	}

	fakeCloudRunSizes(t, []cloudrun.Service{{Workload: "Deployment openwork-server", Min: 1, Max: 1, CPU: 1, MemoryMiB: 1024},
		{Workload: "Deployment openwork-web", Min: 1, Max: 1, CPU: 1, MemoryMiB: 512}})
	page = a.projectPage(context.Background(), "prj_one")
	service = pageComponentByID(t, page, "service")
	if service.Cost.Monthly != "102.49" || service.Cost.Missing != "" || service.Cost.Quantity != "2 instances · 2 vCPU, 1.5 GiB in all" {
		t.Errorf("the services are priced: %+v", service.Cost)
	}
	if !strings.Contains(strings.Join(service.Details, " "), "Cloud Run bills each instance") || strings.Contains(service.Summary+strings.Join(service.Details, " "), "namespace") {
		t.Errorf("compute = %q %q", service.Summary, service.Details)
	}
	notesLeaveBillingToDetails(t, page)
	balancer := pageComponentByID(t, page, "balancer")
	if balancer.Supply != "create" || balancer.Cost.Monthly != "18.25" || balancer.Cost.Rate != "USD 0.025/hour for up to 5" {
		t.Errorf("load balancer = %+v", balancer)
	}
	if len(page.Costs.Proposed.Missing) != 0 || !strings.Contains(page.Costs.Note, "On Google Cloud Run it leaves out Cloud Logging, which Google Cloud bills by use.") {
		t.Errorf("costs = %+v, note %q", page.Costs.Proposed, page.Costs.Note)
	}
	for _, alt := range page.Costs.Alternatives {
		if alt.Cloud == "gcp" && (!alt.Current || len(alt.Total.Missing) != 0 || alt.RunsOn != "On Google Cloud Run") {
			t.Errorf("the comparison's Google Cloud card = %+v", alt)
		}
	}
}

// The same plan on Google Cloud, in an ECS plan's comparison, runs on Cloud
// Run and is priced from the chart's Cloud Run sizes.
func TestTheSamePlanOnGoogleCloudPricesCloudRun(t *testing.T) {
	a, p, _ := ecsPlanFixture(t, false)
	ecsOwnNetwork(t, p.File)
	fakeTools(t, nil, nil)
	fakeCloudRunSizes(t, []cloudrun.Service{{Workload: "Deployment openwork-server", Min: 1, Max: 1, CPU: 1, MemoryMiB: 1024}})
	page := a.projectPage(context.Background(), "prj_one")
	for _, alt := range page.Costs.Alternatives {
		if alt.Cloud != "gcp" {
			continue
		}
		var compute, balancer *costRow
		for i := range alt.Rows {
			switch alt.Rows[i].ID {
			case "service":
				compute = &alt.Rows[i]
			case "balancer":
				balancer = &alt.Rows[i]
			}
		}
		if alt.RunsOn != "On Google Cloud Run" || compute == nil || compute.Proposed.Monthly != "52.56" || balancer == nil || balancer.Proposed.Monthly != "18.25" {
			t.Errorf("Google Cloud card = %+v", alt)
		}
		return
	}
	t.Error("the comparison has no Google Cloud card")
}
