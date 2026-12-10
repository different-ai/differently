package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// fakePlatform is a platform kept in memory, under the name of a container
// service: what the tests deploy to, and what the console's practice mode
// holds for ECS, Cloud Run and Container Apps until each is built. It
// creates nothing anywhere, and runs no tool.
type fakePlatform struct {
	name platform.Name

	mu sync.Mutex
	// stacks is what is installed, by stack.
	stacks map[string]*fakeStack
	// steps is every rollout step run, in order: "resources app 1.4.2".
	steps []string
	// fail makes the next rollout step of that kind ("resources",
	// "migration", "services") fail with the error.
	fail map[string]error
	// arch is the architecture its tasks run on, "" for amd64.
	arch string
	// rollout, when set, is why an update's rollout cannot keep the old
	// version serving: Diff reports it as downtime.
	rollout string
	// deployed are the image references the last rollout deployed, as a
	// container service deploys them: by digest.
	deployed []string
	// forgetsInstalled makes Diff leave w.installed unset, as a platform
	// with that fault would.
	forgetsInstalled bool
}

type fakeStack struct {
	version, previous string
	services          []string
	// down are the services that report no ready replica.
	down map[string]bool
}

func newFakePlatform(name platform.Name) *fakePlatform {
	return &fakePlatform{name: name, stacks: map[string]*fakeStack{}, fail: map[string]error{}}
}

func (f *fakePlatform) Name() platform.Name { return f.name }

func (f *fakePlatform) Tools() []string { return nil }

func (f *fakePlatform) Locate(_ context.Context, _ *manifest.Manifest, name string, s chart.Stack) (stackPlace, error) {
	if s.Target == "" {
		return stackPlace{}, fmt.Errorf("%s runs a stack on a target's cloud, and this stack names no target", f.name.Title())
	}
	return stackPlace{Platform: f.name, Stack: name, Namespace: stackNamespace(name, s), Target: s.Target,
		Where: fmt.Sprintf("target %s (%s)", s.Target, f.name.Title()), Arch: f.arch}, nil
}

func (f *fakePlatform) Installed(_ context.Context, at stackPlace, _ string) (*installedRelease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.stacks[at.Stack]
	if st == nil {
		return nil, nil
	}
	return &installedRelease{version: st.version, status: "deployed", attempt: st.version}, nil
}

// Diff says what would change: the version, and the services a first
// install starts.
func (f *fakePlatform) Diff(ctx context.Context, w *stackWork) ([]string, error) {
	rel, err := f.Installed(ctx, w.at, w.chartName)
	if err != nil {
		return nil, err
	}
	if rel == nil {
		lines := []string{fmt.Sprintf("install %s %s on %s", w.chartName, w.chartVersion, w.at.Where)}
		for _, s := range fakeServices(w) {
			lines = append(lines, s+": started")
		}
		return lines, nil
	}
	if !f.forgetsInstalled {
		w.installed = rel.version
	}
	if rel.version == w.chartVersion {
		return nil, nil
	}
	if f.rollout != "" {
		w.addDowntime(downtimeRollout, f.rollout)
	}
	return []string{fmt.Sprintf("version: %s → %s", rel.version, w.chartVersion), "migration: " + migrationWords(w.desc)}, nil
}

// Apply runs the rollout's three steps, each recorded, and records the
// version only when the services moved.
func (f *fakePlatform) Apply(ctx context.Context, w *stackWork) error {
	step := func(what string) func(context.Context) error {
		return func(context.Context) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.steps = append(f.steps, fmt.Sprintf("%s %s %s", what, w.name, w.chartVersion))
			if err := f.fail[what]; err != nil {
				delete(f.fail, what)
				return fmt.Errorf("%s of %s: %w", what, w.name, err)
			}
			if what == "resources" {
				// A container service deploys each image by digest, never
				// by tag.
				f.deployed = nil
				if w.form != nil {
					for _, o := range w.form.Objects {
						if o.Workload == nil {
							continue
						}
						for _, c := range append(append([]chart.PortableContainer{}, o.Workload.Init...), o.Workload.Containers...) {
							ref, err := w.pinnedImage(c.Image)
							if err != nil {
								return err
							}
							f.deployed = append(f.deployed, ref)
						}
					}
				}
			}
			if what == "services" {
				st := f.stacks[w.name]
				if st == nil {
					st = &fakeStack{down: map[string]bool{}}
					f.stacks[w.name] = st
				}
				st.previous, st.version, st.services = st.version, w.chartVersion, fakeServices(w)
			}
			return nil
		}
	}
	return stackRollout{Resources: step("resources"), Migrate: step("migration"), Services: step("services")}.run(ctx)
}

func (f *fakePlatform) Health(_ context.Context, at stackPlace) (stackHealth, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var h stackHealth
	if st := f.stacks[at.Stack]; st != nil {
		for _, s := range st.services {
			ready := 1
			if st.down[s] {
				ready = 0
			}
			h.Services = append(h.Services, serviceHealth{Name: s, Ready: ready, Desired: 1})
		}
	}
	return h, nil
}

func (f *fakePlatform) Rollback(_ context.Context, at stackPlace) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.stacks[at.Stack]
	if st == nil || st.previous == "" {
		return fmt.Errorf("%s has no earlier version on %s", at.Stack, f.name.Title())
	}
	st.version, st.previous = st.previous, ""
	return nil
}

func (f *fakePlatform) Remove(_ context.Context, at stackPlace) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.stacks, at.Stack)
	return nil
}

// fakeServices are the chart's long-running services, as its portable form
// names them. The check renders the chart as the release "check"; the
// names are given the stack's own, as its release would have them.
func fakeServices(w *stackWork) []string {
	if w.report == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, form := range w.report.Portable {
		for _, o := range form.Objects {
			if o.Role == chart.RoleService {
				seen["service/"+w.name+strings.TrimPrefix(o.Name, "check")] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// practicePlatforms are the platforms practice mode holds for the
// container services. They are registered on the practice run and are
// not chosen by any rule: the console's screens do not use them yet.
func practicePlatforms() map[platform.Name]stackPlatform {
	out := map[platform.Name]stackPlatform{}
	for _, n := range platform.All {
		if n != platform.Cluster {
			out[n] = newFakePlatform(n)
		}
	}
	return out
}
