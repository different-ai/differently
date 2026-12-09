package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform/containerapps"
)

// Container Apps is priced as a range: the total counts each app's fewest
// replicas at the active rates for the whole month, and the basis says how
// low it goes if every replica sits idle. The free grant is named and its
// worth said, never subtracted. With nothing to price there is no estimate.
func TestContainerAppsEstimateIsARange(t *testing.T) {
	e := containerAppsEstimate([]containerapps.AppSize{
		{Workload: "Deployment web", MinReplicas: 2, MaxReplicas: 2, CPU: .5},
		{Workload: "Deployment api", MinReplicas: 1, MaxReplicas: 3, CPU: 1},
		{Workload: "Deployment idle", MinReplicas: 0, MaxReplicas: 1, CPU: 4},
	})
	if e == nil || e.Monthly != "157.68" || e.Quantity != "3 replicas · 2 vCPU, 4 GiB in all" || e.Rate != "USD 0.000024/vCPU-second + USD 0.000003/GiB-second" {
		t.Fatalf("estimate = %+v", e)
	}
	for _, want := range []string{"web 2 × 0.5 vCPU, 1 GiB; api 1 × 1 vCPU, 2 GiB", "at the active rates, USD 0.000024/vCPU-second and USD 0.000003/GiB-second",
		"billed USD 0.000003/vCPU-second instead, so this is as low as USD 47.30 if every replica sits idle", "counted at its fewest replicas",
		"180,000 vCPU-seconds, 360,000 GiB-seconds and 2 million requests a month per subscription", "is not subtracted. It is worth up to USD 5.40",
		"no private endpoint or planned maintenance", "eastus reference rates", "Requests past the free 2 million, at USD 0.40 a million, job executions and the Log Analytics workspace are extra"} {
		if !strings.Contains(e.Basis, want) {
			t.Errorf("basis lacks %q: %s", want, e.Basis)
		}
	}
	if containerAppsEstimate(nil) != nil || containerAppsEstimate([]containerapps.AppSize{{Workload: "Deployment idle", MaxReplicas: 1, CPU: 1}}) != nil {
		t.Error("nothing to price gives no estimate")
	}
}

// What Container Apps would run is the chart as the real Helm renders it
// for the stack's values: the production profile's two web replicas, each
// given its requests rounded up to a size Container Apps gives, kept until
// the chart or entry changes.
func TestContainerAppsSizesAreTheChartRenderedForTheStack(t *testing.T) {
	needHelm(t)
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	file := filepath.Join(t.TempDir(), "differently.yaml")
	content := "version: 2\ninstallation: acme\ntargets:\n  azure-prod: {cloud: azure, account: 00000000-0000-0000-0000-000000000000, location: eastus, resourceGroup: acme}\nstacks:\n  notes:\n    target: azure-prod\n    release: " +
		notesChart(t) + "\n    runsOn: container-apps\n    profile: production\n    inputs:\n      address: notes.example.test\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := startLocalConsole(t, settings{})
	sizes := a.containerAppsSizes(context.Background(), file, m, "notes")
	var web *containerapps.AppSize
	for i := range sizes {
		if sizes[i].Workload == "Deployment notes-web" {
			web = &sizes[i]
		}
	}
	if web == nil || web.MinReplicas != 2 || web.CPU <= 0 {
		t.Fatalf("apps = %+v", sizes)
	}
	if e := containerAppsEstimate(sizes); e == nil || !strings.Contains(e.Basis, "notes-web 2 × "+amount(web.CPU)+" vCPU") {
		t.Errorf("estimate = %+v", e)
	}
	again := a.containerAppsSizes(context.Background(), file, m, "notes")
	if len(again) == 0 || &again[0] != &sizes[0] {
		t.Error("the chart is rendered again although nothing changed")
	}
}

// fakeContainerAppsSizes makes the page see sizes as what the chart runs
// on Container Apps.
func fakeContainerAppsSizes(t *testing.T, sizes []containerapps.AppSize) {
	t.Helper()
	was := containerAppsSizesOf
	containerAppsSizesOf = func(*localConsole, context.Context, string, *manifest.Manifest, string) []containerapps.AppSize {
		return sizes
	}
	t.Cleanup(func() { containerAppsSizesOf = was })
}

// On Container Apps the page prices the apps once the chart is sized, and
// names what Azure bills by use: requests, job executions, the Log
// Analytics workspace and Key Vault. Until then the apps are named as
// unpriced.
func TestProjectPageOnContainerAppsPricesTheApps(t *testing.T) {
	a, _ := containerAppsPlanFixture(t, "")
	fakeTools(t, nil, nil)
	fakeContainerAppsSizes(t, nil)
	page := a.projectPage(context.Background(), "prj_one")
	if service := pageComponentByID(t, page, "service"); service.Cost.Missing != "what the apps use" {
		t.Errorf("apps the chart did not size stay unpriced: %+v", service.Cost)
	}

	fakeContainerAppsSizes(t, []containerapps.AppSize{{Workload: "Deployment openwork-server", MinReplicas: 1, MaxReplicas: 1, CPU: .5},
		{Workload: "Deployment openwork-web", MinReplicas: 1, MaxReplicas: 1, CPU: .25}})
	page = a.projectPage(context.Background(), "prj_one")
	service := pageComponentByID(t, page, "service")
	if service.Cost.Monthly != "59.13" || service.Cost.Missing != "" || service.Cost.Quantity != "2 replicas · 0.75 vCPU, 1.5 GiB in all" ||
		!strings.Contains(service.Cost.Basis, "as low as USD 17.74 if every replica sits idle") {
		t.Errorf("the apps are priced: %+v", service.Cost)
	}
	notesLeaveBillingToDetails(t, page)
	if !strings.Contains(page.Costs.Note, "On Azure Container Apps it leaves out requests, job executions, the Log Analytics workspace and Key Vault, which") {
		t.Errorf("note = %q", page.Costs.Note)
	}
	if service.Cost.Missing != "" || len(page.Costs.Proposed.Missing) != 0 {
		t.Errorf("costs = %+v", page.Costs.Proposed)
	}
	for _, alt := range page.Costs.Alternatives {
		if alt.Cloud == "azure" && (!alt.Current || len(alt.Total.Missing) != 0 || alt.RunsOn != "On Azure Container Apps") {
			t.Errorf("the comparison's Azure card = %+v", alt)
		}
	}
}

// The same plan on Azure, in an ECS plan's comparison, runs on Container
// Apps and is priced from the chart's Container Apps sizes.
func TestTheSamePlanOnAzurePricesContainerApps(t *testing.T) {
	a, p, _ := ecsPlanFixture(t, false)
	ecsOwnNetwork(t, p.File)
	fakeTools(t, nil, nil)
	fakeContainerAppsSizes(t, []containerapps.AppSize{{Workload: "Deployment openwork-server", MinReplicas: 1, MaxReplicas: 1, CPU: .5}})
	page := a.projectPage(context.Background(), "prj_one")
	for _, alt := range page.Costs.Alternatives {
		if alt.Cloud != "azure" {
			continue
		}
		for _, row := range alt.Rows {
			if row.ID == "service" && row.Proposed.Monthly == "39.42" && alt.RunsOn == "On Azure Container Apps" {
				return
			}
		}
		t.Errorf("Azure card = %+v", alt)
		return
	}
	t.Error("the comparison has no Azure card")
}
