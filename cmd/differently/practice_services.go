package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// A container service in practice mode. Practice starts no real tool, and
// the real ECS, Cloud Run and Container Apps platforms need Helm, a
// registry and a cloud. So in a practice run of the local console, and only
// there, a stack that runs on a container service is deployed to the
// in-memory platform (stack_platform_fake.go), as the tests deploy to it.
//
// Nothing outside this process can turn it on: practiceRun is set by
// enablePractice alone, which `differently console --practice` alone
// calls. No environment variable, flag or setup file reaches it, so diff,
// apply, update and status always get this build's real platforms
// (TestOnlyAPracticeRunGetsTheInMemoryPlatform).

// practicePlatformFor is the platform a practice run holds under that
// name: nil outside practice, and for a cluster, which practice simulates
// through its own kubectl and helm.
func practicePlatformFor(n platform.Name) stackPlatform {
	p := practiceRun
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.platforms[n]; ok {
		return s
	}
	return nil
}

// practiceDeployed is what practice keeps of a stack on a container
// service, so a project still reads as deployed when the console starts
// again.
type practiceDeployed struct {
	// Version is the version serving, "" when none ever took over.
	Version  string `json:"version,omitempty"`
	Previous string `json:"previous,omitempty"`
	// Services are its long-running services, by the name the chart
	// gives each under the stack's.
	Services []string `json:"services,omitempty"`
	// Down are the services with no replica ready.
	Down []string `json:"down,omitempty"`
	// Attempt is the version the last apply tried, when it did not take
	// over.
	Attempt string `json:"attempt,omitempty"`
}

// practiceService is the in-memory platform with what practice adds: the
// practice options fail a deployment or keep its services from becoming
// ready, as they do on the simulated cluster, and what is deployed is
// kept in the practice state.
type practiceService struct {
	*fakePlatform
	p *practice
}

// newServices are the practice run's container services, holding what the
// practice state says is deployed. The caller holds p.mu, or is the only
// one with p.
func (p *practice) newServices() map[platform.Name]stackPlatform {
	out := map[platform.Name]stackPlatform{}
	for n, f := range practicePlatforms() {
		s := &practiceService{fakePlatform: f.(*fakePlatform), p: p}
		for key, d := range p.st.Services {
			if stack, ok := strings.CutPrefix(key, string(n)+"/"); ok && d.Version != "" {
				s.stacks[stack] = &fakeStack{version: d.Version, previous: d.Previous, services: slices.Clone(d.Services), down: map[string]bool{}}
			}
		}
		out[n] = s
	}
	return out
}

func (s *practiceService) key(stack string) string { return string(s.name) + "/" + stack }

// practiceStackServices are the long-running services of the stack's own
// render: its profile with the parts it turns on, as the chart's check
// read them (Report.StackRender), each named under the stack instead of
// the release the check renders as. A chart with no such render on record
// has none to name.
func practiceStackServices(w *stackWork) []string {
	if w.report == nil {
		return nil
	}
	form := w.report.Portable[w.report.StackRender]
	if form == nil {
		return nil
	}
	var out []string
	for _, o := range form.Objects {
		if o.Role == chart.RoleService {
			out = append(out, w.name+strings.TrimPrefix(o.Name, form.Namespace))
		}
	}
	slices.Sort(out)
	return out
}

// Installed is what practice recorded: the version serving, and the one
// the last apply tried when it failed.
func (s *practiceService) Installed(_ context.Context, at stackPlace, _ string) (*installedRelease, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	d := s.p.st.Services[s.key(at.Stack)]
	switch {
	case d == nil:
		return nil, nil
	case d.Attempt != "":
		return &installedRelease{version: d.Version, status: "failed", attempt: d.Attempt}, nil
	}
	return &installedRelease{version: d.Version, status: "deployed", attempt: d.Version}, nil
}

// infrastructure refuses a stack whose target has no network yet, as the
// real platform does and in its words: it is the platform's own read of
// what `differently cloud apply` recorded for the target, answered here by
// the simulated cloud.
func (s *practiceService) infrastructure(ctx context.Context, w *stackWork) error {
	switch s.name {
	case platform.ECS:
		at, err := ecsPlatform{}.Locate(ctx, w.m, w.name, w.stack)
		if err != nil {
			return err
		}
		_, err = ecsNetwork(ctx, at.ECS)
		return err
	case platform.CloudRun:
		_, _, err := cloudRunNetwork(ctx, w)
		return err
	case platform.ContainerApps:
		f, err := infraFromManifest(w.m)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == w.at.Target })
		if i < 0 {
			return errors.New("target " + w.at.Target + " is not one of the file's targets")
		}
		if caExistingEnvironment(w.m, w.at.Target) != "" {
			return nil
		}
		_, err = caSubnetOf(ctx, f.Targets[i], w.file)
		return err
	}
	return nil
}

// Diff is the in-memory platform's, after the stack's needs as every
// platform plans them, with a first install's services those of the
// stack's own render.
func (s *practiceService) Diff(ctx context.Context, w *stackWork) ([]string, error) {
	if err := s.infrastructure(ctx, w); err != nil {
		return nil, err
	}
	needLines, err := w.diffNeeds(ctx)
	if err != nil {
		return nil, err
	}
	lines, err := s.fakePlatform.Diff(ctx, w)
	if err != nil {
		return nil, err
	}
	if len(lines) > 0 && strings.HasPrefix(lines[0], "install ") {
		lines = lines[:1]
		for _, name := range practiceStackServices(w) {
			lines = append(lines, containerReads[s.name].prefix+name+": started")
		}
	}
	if len(lines) == 0 && len(needLines) == 0 {
		return nil, nil
	}
	return append(lines, needLines...), nil
}

// Apply deploys to the in-memory platform. The practice options act on
// the step that moves the services, where a real platform waits for them:
// "fail the next deployments" refuses it, and "never ready" starts
// services that never answer.
func (s *practiceService) Apply(ctx context.Context, w *stackWork) error {
	scenario := s.p.view().Scenario
	f := s.fakePlatform
	f.mu.Lock()
	delete(f.fail, "services")
	switch {
	case scenario.FailDeploy:
		f.fail["services"] = errors.New("simulated: the practice option \"Deployments fail\" is on, so the services were not moved")
	case scenario.NeverReady:
		f.fail["services"] = errors.New("simulated: the practice option \"Replicas never become ready\" is on, so no service became ready and the version did not take over")
	}
	f.mu.Unlock()
	// The needs first, as on every platform: the simulated cloud makes a
	// managed database or cache, and nothing else of them is used here.
	if w.needs != nil {
		say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }
		if _, err := w.needs.apply(ctx, say, nil); err != nil {
			return fmt.Errorf("needs: %w", err)
		}
	}
	err := f.Apply(ctx, w)

	services := practiceStackServices(w)
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if s.p.st.Services == nil {
		s.p.st.Services = map[string]*practiceDeployed{}
	}
	d := s.p.st.Services[s.key(w.name)]
	if d == nil {
		d = &practiceDeployed{}
		s.p.st.Services[s.key(w.name)] = d
	}
	if err != nil {
		d.Attempt = w.chartVersion
		// A first deployment whose services never answer leaves them
		// there, none ready; one that was refused leaves nothing.
		if d.Version == "" {
			d.Services, d.Down = nil, nil
			if scenario.NeverReady && !scenario.FailDeploy {
				d.Services, d.Down = services, slices.Clone(services)
			}
		}
	} else {
		previous := d.Version
		if previous == w.chartVersion {
			previous = d.Previous
		}
		d.Version, d.Previous, d.Services, d.Down, d.Attempt = w.chartVersion, previous, services, nil, ""
	}
	s.p.saveLocked()
	return err
}

// Health is one replica of each service, ready unless practice left it
// down, each named as its platform names a service.
func (s *practiceService) Health(_ context.Context, at stackPlace) (stackHealth, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	var h stackHealth
	if d := s.p.st.Services[s.key(at.Stack)]; d != nil {
		for _, name := range d.Services {
			ready := 1
			if slices.Contains(d.Down, name) {
				ready = 0
			}
			h.Services = append(h.Services, serviceHealth{Name: containerReads[s.name].prefix + name, Ready: ready, Desired: 1})
		}
	}
	return h, nil
}

func (s *practiceService) Rollback(ctx context.Context, at stackPlace) error {
	s.p.mu.Lock()
	d := s.p.st.Services[s.key(at.Stack)]
	if d == nil || d.Previous == "" {
		s.p.mu.Unlock()
		return errors.New(at.Stack + " has no earlier version on " + s.name.Title())
	}
	d.Version, d.Previous, d.Attempt, d.Down = d.Previous, "", "", nil
	s.p.saveLocked()
	s.p.mu.Unlock()
	// The in-memory platform follows; it may hold no earlier version of
	// its own after a restart.
	_ = s.fakePlatform.Rollback(ctx, at)
	return nil
}

func (s *practiceService) Remove(ctx context.Context, at stackPlace) error {
	if err := s.fakePlatform.Remove(ctx, at); err != nil {
		return err
	}
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	delete(s.p.st.Services, s.key(at.Stack))
	s.p.saveLocked()
	return nil
}
