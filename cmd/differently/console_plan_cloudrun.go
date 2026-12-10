package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
)

// What a stack on Cloud Run pays Google Cloud, in us-central1, the
// reference region of every Google Cloud estimate (cloud_estimate.go):
// Google's pricing pages for Cloud Run (services with instance-based
// billing, Tier 1) and Cloud Load Balancing, read on 2026-12-07.
const (
	cloudRunVCPUSecond = .000018
	cloudRunGiBSecond  = .000002
	// The free tier of instance-based billing, a month, per billing
	// account and summed over its projects.
	cloudRunFreeVCPUSeconds = 240000
	cloudRunFreeGiBSeconds  = 450000
	// Up to five global forwarding rules of a project cost this together.
	forwardingRulesHour = .025
)

// cloudRunEstimate prices the stack's services as Cloud Run runs them.
// Differently deploys every service with its CPU always allocated
// (cpu_idle = false), so Cloud Run bills each instance for its whole life
// at one rate, busy or idle: the fewest instances a service keeps, times
// what one instance is billed for, for 730 hours. Nil when there is
// nothing to price.
func cloudRunEstimate(services []cloudrun.Service) *cloudEstimate {
	var vcpu, gib float64
	var instances int
	var each []string
	scales := false
	for _, s := range services {
		if s.Min <= 0 {
			continue
		}
		scales = scales || s.Autoscaled && s.Max > s.Min
		instances += s.Min
		vcpu += float64(s.Min * s.CPU)
		gib += float64(s.Min*s.MemoryMiB) / 1024
		each = append(each, fmt.Sprintf("%s %d × %d vCPU, %s GiB", strings.TrimPrefix(s.Workload, "Deployment "), s.Min, s.CPU, amount(float64(s.MemoryMiB)/1024)))
	}
	if instances == 0 {
		return nil
	}
	counted := ""
	if scales {
		counted = " A service that scales is counted at its fewest instances."
	}
	seconds := 730.0 * 3600
	free := cloudRunFreeVCPUSeconds*cloudRunVCPUSecond + cloudRunFreeGiBSeconds*cloudRunGiBSecond
	e := referenceEstimate(seconds*(vcpu*cloudRunVCPUSecond+gib*cloudRunGiBSecond), fmt.Sprintf(
		"%s: %s vCPU and %s GiB in all at USD %s/vCPU-second and USD %s/GiB-second for 730 hours. Differently keeps each service's CPU allocated between requests, so Cloud Run bills an instance for its whole life, busy or idle. Each instance's size is the chart's limits, or its requests, rounded up to a size Cloud Run takes.%s The free tier, %s vCPU-seconds and %s GiB-seconds a month per billing account and shared by its projects, is not subtracted. It is worth up to USD %.2f. Uses us-central1 reference rates (Dec 2026). The migration and scheduled jobs, and Cloud Logging, are extra.",
		strings.Join(each, "; "), amount(vcpu), amount(gib), decimal(cloudRunVCPUSecond), decimal(cloudRunGiBSecond), counted,
		thousands(cloudRunFreeVCPUSeconds), thousands(cloudRunFreeGiBSeconds), free))
	e.Quantity = fmt.Sprintf("%s · %s vCPU, %s GiB in all", plural(instances, "instance", "instances"), amount(vcpu), amount(gib))
	e.Rate = fmt.Sprintf("USD %s/vCPU-second + USD %s/GiB-second", decimal(cloudRunVCPUSecond), decimal(cloudRunGiBSecond))
	return e
}

// cloudRunBalancerEstimate prices the external Application Load Balancer a
// stack on Cloud Run gets for its public address: its two forwarding
// rules, HTTPS and the HTTP one that redirects to it.
func cloudRunBalancerEstimate() *cloudEstimate {
	e := referenceEstimate(730*forwardingRulesHour, fmt.Sprintf("2 forwarding rules (HTTPS, and HTTP redirecting to it) at USD %g/hour for 730 hours. Google bills up to 5 forwarding rules in a project at that price together. Uses us-central1 reference rates (Dec 2026). The data it processes, USD 0.008/GiB in and out, is extra. Its IP address costs nothing while the rules use it.", forwardingRulesHour))
	e.Quantity, e.Rate = "2 forwarding rules", fmt.Sprintf("USD %g/hour for up to 5", forwardingRulesHour)
	return e
}

// decimal writes a rate in full: 0.000018, never 1.8e-05.
func decimal(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// thousands writes n with commas: 240,000.
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// cloudRunSizesOf is cloudRunSizes; tests replace it.
var cloudRunSizesOf = (*localConsole).cloudRunSizes

// cloudRunSizes is what Cloud Run would run for stack name of the setup
// file (renderedForSizes). Nil when the chart cannot be read or rendered
// here, or does not fit Cloud Run: the services are then named as
// unpriced, never guessed.
func (a *localConsole) cloudRunSizes(ctx context.Context, file string, _ *manifest.Manifest, name string) []cloudrun.Service {
	eng, key, render := a.renderedForSizes(ctx, file, name)
	if eng == nil {
		return nil
	}
	eng.mu.Lock()
	sizes, ok := eng.runs[key]
	eng.mu.Unlock()
	if ok {
		return sizes
	}
	form := render(platform.CloudRun)
	if form == nil {
		return nil
	}
	sizes, err := cloudrun.Sizes(form)
	if err != nil {
		return nil
	}
	eng.mu.Lock()
	if eng.runs == nil {
		eng.runs = map[string][]cloudrun.Service{}
	}
	eng.runs[key] = sizes
	eng.mu.Unlock()
	return sizes
}

// renderedForSizes finds stack name of the setup file for an estimate:
// the engine that keeps sizes, the key they are kept under (the chart's
// files and the stack's entry, so a change to either reads them again),
// and render, which renders the chart with Helm for the stack's values as
// diff renders it for platform on, with stand-ins for the needs'
// connections, which change no size. Nothing is asked of a cloud. eng is
// nil when the chart cannot be read here (no helm, practice mode, an entry
// with a problem); render returns nil when it cannot be rendered.
func (a *localConsole) renderedForSizes(ctx context.Context, file, name string) (eng *chartStackEngine, key string, render func(on platform.Name) *chart.Portable) {
	eng, ok := a.stackEngine().(*chartStackEngine)
	if !ok || practiceRun != nil {
		return nil, "", nil
	}
	f, err := readConsoleStacks(file)
	if err != nil {
		return nil, "", nil
	}
	var e *consoleStackEntry
	for i := range f.Stacks {
		if f.Stacks[i].Name == name && f.Stacks[i].Problem == "" {
			e = &f.Stacks[i]
		}
	}
	if e == nil {
		return nil, "", nil
	}
	r := eng.read(ctx, f, *e)
	if r.desc == nil || r.report == nil || !r.report.Met {
		return nil, "", nil
	}
	entry, err := json.Marshal(e.Stack)
	if err != nil {
		return nil, "", nil
	}
	render = func(on platform.Name) *chart.Portable {
		dep := r.desc.Plan(name, e.Stack, on)
		problems, files := stackProblems(dep, e.Stack, r.root)
		if len(problems) > 0 {
			return nil
		}
		values, err := dep.HelmValues(standInConnections(dep))
		if err != nil {
			return nil
		}
		if err := mergeValueFiles(values, files); err != nil {
			return nil
		}
		rendered, err := stackRender(name, dep.Namespace)(ctx, r.dir, values)
		if err != nil {
			return nil
		}
		form, err := chart.PortableOf(rendered, dep.Namespace)
		if err != nil {
			return nil
		}
		return form
	}
	return eng, chartFingerprint(r.dir, r.report.Description) + "\n" + string(entry), render
}
