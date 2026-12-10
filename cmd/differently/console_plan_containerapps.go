package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/containerapps"
)

// What a stack on Container Apps pays Azure, in eastus, the reference
// region of every Azure estimate (cloud_estimate.go): Azure's retail
// prices API for Azure Container Apps, Standard (the Consumption plan),
// read on 2026-12-08, and its pricing page for the free grant and when a
// replica is idle.
const (
	containerAppsActiveVCPUSecond = .000024
	containerAppsIdleVCPUSecond   = .000003
	// Memory costs the same active or idle.
	containerAppsGiBSecond = .000003
	// The free grant, a month, per subscription and shared by everything
	// in it.
	containerAppsFreeVCPUSeconds = 180000
	containerAppsFreeGiBSeconds  = 360000
	containerAppsRequestsMillion = .40
)

// containerAppsEstimate prices the stack's apps as Container Apps runs
// them: the fewest replicas each app keeps, times what one replica is
// given, for 730 hours at the active rates. A replica at its minimum that
// sits idle is billed less, so the basis says how low it goes: a range,
// with the total at its safe end. Nil when there is nothing to price.
func containerAppsEstimate(apps []containerapps.AppSize) *cloudEstimate {
	var vcpu, gib float64
	var replicas int
	var each []string
	scales := false
	for _, a := range apps {
		if a.MinReplicas <= 0 {
			continue
		}
		scales = scales || a.MaxReplicas > a.MinReplicas
		replicas += a.MinReplicas
		vcpu += float64(a.MinReplicas) * a.CPU
		gib += float64(a.MinReplicas) * a.MemoryGiB()
		each = append(each, fmt.Sprintf("%s %d × %s vCPU, %s GiB", strings.TrimPrefix(a.Workload, "Deployment "), a.MinReplicas, amount(a.CPU), amount(a.MemoryGiB())))
	}
	if replicas == 0 {
		return nil
	}
	counted := ""
	if scales {
		counted = " An app that scales is counted at its fewest replicas. Those it adds under load are billed at the active rates while they run."
	}
	seconds := 730.0 * 3600
	active := seconds * (vcpu*containerAppsActiveVCPUSecond + gib*containerAppsGiBSecond)
	idle := seconds * (vcpu*containerAppsIdleVCPUSecond + gib*containerAppsGiBSecond)
	free := containerAppsFreeVCPUSeconds*containerAppsActiveVCPUSecond + containerAppsFreeGiBSeconds*containerAppsGiBSecond
	e := referenceEstimate(active, fmt.Sprintf(
		"%s: %s vCPU and %s GiB in all at the active rates, USD %s/vCPU-second and USD %s/GiB-second, for 730 hours. A replica at its app's minimum that serves no request, uses under 0.01 vCPU and receives under 1,000 bytes a second is billed USD %s/vCPU-second instead, so this is as low as USD %.2f if every replica sits idle. Each replica's size is the chart's requests rounded up to a size Container Apps gives.%s The free grant, %s vCPU-seconds, %s GiB-seconds and 2 million requests a month per subscription and shared with everything in it, is not subtracted. It is worth up to USD %.2f. The environment adds no charge of its own, because it runs only the Consumption profile, with no private endpoint or planned maintenance. Uses eastus reference rates (Dec 2026). Requests past the free 2 million, at USD %.2f a million, job executions and the Log Analytics workspace are extra.",
		strings.Join(each, "; "), amount(vcpu), amount(gib), decimal(containerAppsActiveVCPUSecond), decimal(containerAppsGiBSecond), decimal(containerAppsIdleVCPUSecond), idle, counted,
		thousands(containerAppsFreeVCPUSeconds), thousands(containerAppsFreeGiBSeconds), free, containerAppsRequestsMillion))
	e.Quantity = fmt.Sprintf("%s · %s vCPU, %s GiB in all", plural(replicas, "replica", "replicas"), amount(vcpu), amount(gib))
	e.Rate = fmt.Sprintf("USD %s/vCPU-second + USD %s/GiB-second", decimal(containerAppsActiveVCPUSecond), decimal(containerAppsGiBSecond))
	return e
}

// containerAppsSizesOf is containerAppsSizes; tests replace it.
var containerAppsSizesOf = (*localConsole).containerAppsSizes

// containerAppsSizes is what Container Apps would run for stack name of
// the setup file (renderedForSizes). Nil when the chart cannot be read or
// rendered here, or does not fit Container Apps: the apps are then named
// as unpriced, never guessed.
func (a *localConsole) containerAppsSizes(ctx context.Context, file string, _ *manifest.Manifest, name string) []containerapps.AppSize {
	eng, key, render := a.renderedForSizes(ctx, file, name)
	if eng == nil {
		return nil
	}
	eng.mu.Lock()
	sizes, ok := eng.apps[key]
	eng.mu.Unlock()
	if ok {
		return sizes
	}
	form := render(platform.ContainerApps)
	if form == nil {
		return nil
	}
	sizes, err := containerapps.Sizes(form)
	if err != nil {
		return nil
	}
	eng.mu.Lock()
	if eng.apps == nil {
		eng.apps = map[string][]containerapps.AppSize{}
	}
	eng.apps[key] = sizes
	eng.mu.Unlock()
	return sizes
}
