package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/ecs"
)

// What a stack on ECS pays AWS by the hour, on demand in us-east-1, the
// reference region of every AWS estimate (cloud_estimate.go): AWS's pricing
// pages for Fargate (Linux/X86), Elastic Load Balancing and VPC, read on
// 2026-12-07.
const (
	fargateVCPUHour = .04048
	fargateGBHour   = .004445
	albHour         = .0225
	natHour         = .045
)

// fargateEstimate prices the stack's services as Fargate runs them: each
// service's task size, which ECS rounds up from the chart's resource
// requests, times its task count, for 730 hours. A service that scales is
// counted at its fewest tasks. Nil when there is nothing to price.
func fargateEstimate(t *ecs.Translation) *cloudEstimate {
	if t == nil {
		return nil
	}
	var vcpu, gb float64
	var tasks int
	var each []string
	scales := false
	for _, s := range t.Services {
		n := s.Desired
		if s.Scale != nil {
			n, scales = s.Scale.Min, true
		}
		if n <= 0 {
			continue
		}
		tasks += n
		vcpu += float64(n*s.Task.CPU) / 1024
		gb += float64(n*s.Task.Memory) / 1024
		each = append(each, fmt.Sprintf("%s %d × %s vCPU, %s GB", s.Key, n, vcpuWords(s.Task.CPU), amount(float64(s.Task.Memory)/1024)))
	}
	if tasks == 0 {
		return nil
	}
	counted := ""
	if scales {
		counted = " A service that scales is counted at its fewest tasks."
	}
	e := referenceEstimate(730*(vcpu*fargateVCPUHour+gb*fargateGBHour), fmt.Sprintf(
		"%s: %s vCPU and %s GB in all at USD %g/vCPU-hour and USD %g/GB-hour for 730 hours. Each task's size is the chart's resource requests, rounded up to a size Fargate runs.%s Uses us-east-1 reference rates (Dec 2026). The migration and scheduled tasks, ephemeral storage over 20 GB and CloudWatch Logs extra.",
		strings.Join(each, "; "), amount(vcpu), amount(gb), fargateVCPUHour, fargateGBHour, counted))
	e.Quantity = fmt.Sprintf("%s · %s vCPU, %s GB in all", plural(tasks, "task", "tasks"), amount(vcpu), amount(gb))
	e.Rate = fmt.Sprintf("USD %g/vCPU-hour + USD %g/GB-hour", fargateVCPUHour, fargateGBHour)
	return e
}

// balancerEstimate prices the Application Load Balancer a stack on ECS
// gets for its public address.
func balancerEstimate() *cloudEstimate {
	e := referenceEstimate(730*albHour, fmt.Sprintf("1 Application Load Balancer at USD %g/hour for 730 hours. Uses us-east-1 reference rates (Dec 2026). Its LCUs, which grow with traffic (USD 0.008/LCU-hour), and its public IPv4 addresses extra.", albHour))
	e.Quantity, e.Rate = "1 Application Load Balancer", fmt.Sprintf("USD %g/hour", albHour)
	return e
}

// natEstimate prices the NAT gateway of the network Differently creates
// for an AWS target without a cluster.
func natEstimate() *cloudEstimate {
	e := referenceEstimate(730*natHour, fmt.Sprintf("1 NAT gateway at USD %g/hour for 730 hours, shared by the target's stacks. Uses us-east-1 reference rates (Dec 2026). The data it processes (USD 0.045/GB) and its public IPv4 address extra.", natHour))
	e.Quantity, e.Rate = "1 NAT gateway", fmt.Sprintf("USD %g/hour", natHour)
	return e
}

// amount writes a number of vCPU or GB with at most two decimals.
func amount(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

// ecsTasksOf is ecsTasks; tests replace it.
var ecsTasksOf = (*localConsole).ecsTasks

// ecsTasks is what ECS would run for stack name of the setup file: the
// chart rendered with Helm for the stack's values, as diff renders it, and
// read by the ECS recipe. Nothing is asked of a cloud: the network and the
// cluster are stand-ins, which change no task's size. Nil when the chart
// cannot be read or rendered here (no helm, practice mode, a chart that
// does not fit ECS): the tasks are then named as unpriced, never guessed.
func (a *localConsole) ecsTasks(ctx context.Context, file string, m *manifest.Manifest, name string) *ecs.Translation {
	eng, ok := a.stackEngine().(*chartStackEngine)
	if !ok || practiceRun != nil {
		return nil
	}
	f, err := readConsoleStacks(file)
	if err != nil {
		return nil
	}
	var e *consoleStackEntry
	for i := range f.Stacks {
		if f.Stacks[i].Name == name && f.Stacks[i].Problem == "" {
			e = &f.Stacks[i]
		}
	}
	if e == nil {
		return nil
	}
	r := eng.read(ctx, f, *e)
	if r.desc == nil || r.report == nil || !r.report.Met {
		return nil
	}
	entry, err := json.Marshal(e.Stack)
	if err != nil {
		return nil
	}
	key := chartFingerprint(r.dir, r.report.Description) + "\n" + string(entry)
	eng.mu.Lock()
	t, ok := eng.tasks[key]
	eng.mu.Unlock()
	if ok {
		return t
	}
	w := &stackWork{name: name, stack: e.Stack, m: m, file: file, root: r.root, chartDir: r.dir, desc: r.desc,
		chartName: r.report.Chart, chartVersion: r.report.Version, report: r.report}
	w.dep = r.desc.Plan(name, e.Stack, platform.ECS)
	var problems []string
	if problems, w.files = stackProblems(w.dep, e.Stack, r.root); len(problems) > 0 {
		return nil
	}
	form, _, err := w.ecsRender(ctx, standInConnections(w.dep))
	if err != nil {
		return nil
	}
	target := m.Targets[e.Stack.Target]
	in := ecs.Input{Installation: m.Installation, Target: ecs.Target{Name: e.Stack.Target, Account: target.Account, Region: target.Location},
		Stack: name, Version: w.chartVersion, Portable: form, Secrets: map[string][]string{}, PullSecret: w.dep.PullSecret,
		Network: ecs.Network{VPC: "vpc-estimate", PrivateSubnets: []string{"subnet-estimate-a", "subnet-estimate-b"},
			PublicSubnets: []string{"subnet-estimate-c", "subnet-estimate-d"}},
		Existing: ecs.Existing{Cluster: "estimate"}}
	for _, s := range w.dep.AllSecrets() {
		for _, k := range s.Keys {
			in.Secrets[s.Name] = append(in.Secrets[s.Name], k.Key)
		}
	}
	t, err = ecs.Translate(in)
	if err != nil {
		return nil
	}
	eng.mu.Lock()
	if eng.tasks == nil {
		eng.tasks = map[string]*ecs.Translation{}
	}
	eng.tasks[key] = t
	eng.mu.Unlock()
	return t
}
