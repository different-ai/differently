package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// A stack runs on a platform (docs/stacks/platforms.md): the target's
// Kubernetes cluster, or the target's cloud's container service. diff,
// apply and update, and the local console, reach where a stack runs only
// through stackPlatform. Everything that does not depend on where the
// stack runs stays outside it: the chart, its check against the contract,
// the deployment plan, the needs, the generated secrets and the order of
// the steps.

// stackPlatform is one platform.
type stackPlatform interface {
	// Name is the platform's runsOn value.
	Name() platform.Name
	// Tools are the programs it runs, beside the helm every platform
	// renders the chart with.
	Tools() []string
	// Locate finds where the stack runs and checks it can be reached. It
	// needs no chart, so update and the console can call it alone.
	Locate(ctx context.Context, m *manifest.Manifest, name string, s chart.Stack) (stackPlace, error)
	// Installed is the release running now: nil when nothing of the stack
	// is installed. chartName, when known, tells the chart's name from its
	// version in what the platform recorded.
	Installed(ctx context.Context, at stackPlace, chartName string) (*installedRelease, error)
	// Diff reads what is installed and says what applying w would change:
	// nil when nothing would. An error is why the stack cannot be deployed
	// as written, and may hold several lines.
	Diff(ctx context.Context, w *stackWork) ([]string, error)
	// Apply makes where the stack runs match w, in the design's order: a
	// snapshot of each managed database before an update, the needs, the
	// stack's Secrets in the platform's secret store, then the rollout
	// (stackRollout): the platform's resources with the services on their
	// current version, the migration run and waited for, and the services
	// moved to the new version and waited for. A failed migration stops
	// the rollout with the old version still serving.
	Apply(ctx context.Context, w *stackWork) error
	// Health is how each of the stack's services is doing now: what the
	// console's Health tab shows and what update watches after an update.
	Health(ctx context.Context, at stackPlace) (stackHealth, error)
	// Rollback returns the stack to the version before the last update.
	// update calls it only when the chart says its migration can be undone.
	Rollback(ctx context.Context, at stackPlace) error
	// Remove takes away what the platform made to run the stack and leaves
	// what holds its data, the same on every platform: the secrets, the
	// volumes and shares, their backups and vaults, the buckets and the
	// logs. The needs follow their own rules and are left alone. No command
	// calls it yet: a stack is not removed by Differently, and a new
	// installation does not yet take back what a removal left.
	Remove(ctx context.Context, at stackPlace) error
}

// stackPlace is where one stack runs on its platform.
type stackPlace struct {
	Platform platform.Name
	// Stack is the stack's name: the Helm release on a cluster.
	Stack string
	// Namespace is the stack's namespace on a cluster; elsewhere it names
	// the stack's resources.
	Namespace string
	// Kube is the kubectl context, on a cluster.
	Kube string
	// Target is the setup file's target, "" for a stack on a context.
	Target string
	// Where is how diff names it: "kubectl context lab", "target prod
	// (kubectl context prod)".
	Where string
	// Arch is the CPU architecture a container service's tasks run on:
	// "arm64", or "" for amd64. The stack's images are resolved to the
	// manifest built for linux and it; an image without one is refused.
	// A cluster leaves it empty, and its nodes each pull their own.
	Arch string
	// Cloud is where on Google Cloud a stack on Cloud Run runs, nil
	// elsewhere.
	Cloud *cloudPlace
	// ECS is where the stack runs on Amazon ECS, nil elsewhere.
	ECS *ecsPlace
	// ContainerApps is where the stack runs on Azure Container Apps, nil
	// elsewhere.
	ContainerApps *caFound
}

// stackHealth is how a stack's services are doing.
type stackHealth struct {
	Services []serviceHealth `json:"services"`
}

// serviceHealth is one long-running service and its replicas.
type serviceHealth struct {
	// Name is the service as the platform names it: deployment/web on a
	// cluster.
	Name           string `json:"name"`
	Ready, Desired int    `json:",omitempty"`
}

// Down names the services with fewer ready replicas than they ask for.
func (h stackHealth) Down() []string {
	var down []string
	for _, s := range h.Services {
		if s.Ready < s.Desired {
			down = append(down, fmt.Sprintf("%s (%d of %d ready)", s.Name, s.Ready, s.Desired))
		}
	}
	return down
}

// stackRollout is the part of Apply after the Secrets are written. Every
// platform keeps its order; a step a platform does inside another is nil.
// On a cluster Helm keeps all three in one helm upgrade: it applies the
// chart, runs the pre-upgrade hook and waits for it before the Deployments
// change, then waits for them.
type stackRollout struct {
	// Resources applies the platform's own resources with the services on
	// the version they run now: on a container service the network, the
	// load balancer or environment, the identity, the job definitions with
	// the new images and the schedules.
	Resources func(ctx context.Context) error
	// Migrate runs the chart's migration as the platform's one-off job and
	// waits for it to finish.
	Migrate func(ctx context.Context) error
	// Services moves the services to the new version and waits until each
	// is healthy, and records the version.
	Services func(ctx context.Context) error
}

// run runs the steps in order and stops at the first that fails.
func (r stackRollout) run(ctx context.Context) error {
	for _, step := range []struct {
		what string
		run  func(context.Context) error
	}{{"resources", r.Resources}, {"migration", r.Migrate}, {"services", r.Services}} {
		if step.run == nil {
			continue
		}
		if err := step.run(ctx); err != nil {
			return err
		}
	}
	return nil
}

// stackPlatforms are the platforms this build deploys to. One that is not
// here is not built: the rules never choose it, and a runsOn that names it
// is refused.
var stackPlatforms = map[platform.Name]stackPlatform{
	platform.Cluster:       clusterPlatform{},
	platform.ECS:           ecsPlatform{},
	platform.CloudRun:      cloudRunPlatform{},
	platform.ContainerApps: containerAppsPlatform{},
}

func platformBuilt(n platform.Name) bool {
	_, ok := stackPlatforms[n]
	return ok
}

// chooseStackPlatform applies the rules of docs/stacks/platforms.md to one
// stack. chartOf reads another stack's chart; it, and the cloud that says
// whether the target has a cluster, are asked only when the answer could
// change the choice: when the target's container service is built.
func chooseStackPlatform(ctx context.Context, m *manifest.Manifest, name string, chartOf func(stack string) (*stackWork, error)) platform.Choice {
	return platform.Choose(name, stackFacts(ctx, m, chartOf))
}

// stackPlatformFor is the platform a choice names, or why the stack cannot
// run there in this build.
func stackPlatformFor(c platform.Choice) (stackPlatform, error) {
	if why := platform.Refusal(c, platformBuilt); why != "" {
		return nil, fmt.Errorf("%s", why)
	}
	// A practice run of the local console deploys to nothing real: it holds
	// its container services in memory (practice_services.go). Nil outside
	// one.
	if p := practicePlatformFor(c.Platform); p != nil {
		return p, nil
	}
	return stackPlatforms[c.Platform], nil
}

// locateStack is where a stack runs, without reading its chart: what
// update and the console need before anything else.
func locateStack(ctx context.Context, m *manifest.Manifest, file, name string) (stackPlatform, stackPlace, error) {
	p, err := stackPlatformFor(chooseStackPlatform(ctx, m, name, func(stack string) (*stackWork, error) {
		return readStackChart(ctx, m, file, stack, nil, nil, nil)
	}))
	if err != nil {
		return nil, stackPlace{}, err
	}
	at, err := p.Locate(ctx, m, name, m.Stacks[name])
	return p, at, err
}

var (
	// watchEvery is how often a watched stack is read.
	watchEvery = 10 * time.Second
	watchSleep = func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}
)

// watchStack reads a stack's health until d has passed, and fails when a
// service stops being ready for three readings in a row.
func watchStack(ctx context.Context, p stackPlatform, at stackPlace, d time.Duration) error {
	deadline := timeNow().Add(d)
	bad := 0
	for first := true; ; first = false {
		h, err := p.Health(ctx, at)
		if err != nil {
			return err
		}
		if first && len(h.Services) == 0 {
			return nil
		}
		if down := h.Down(); len(down) > 0 {
			bad++
			if bad >= 3 {
				return fmt.Errorf("%s stopped being ready", strings.Join(down, ", "))
			}
		} else {
			bad = 0
		}
		if !timeNow().Before(deadline) && bad == 0 {
			return nil
		}
		if err := watchSleep(ctx, watchEvery); err != nil {
			return err
		}
	}
}
