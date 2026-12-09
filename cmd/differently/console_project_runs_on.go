package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// pageRunsOn is where a project's stack runs, and the one-line reason, in
// words a first-time user reads without knowing Kubernetes. It comes from
// the same rules diff and apply use (docs/stacks/platforms.md), so the
// page and `differently diff` never disagree.
type pageRunsOn struct {
	// Platform is the runsOn value: cluster, ecs, cloud-run or
	// container-apps.
	Platform string `json:"platform"`
	// Title is the platform in words.
	Title string `json:"title"`
	// Why says in one plain line why it runs there.
	Why string `json:"why"`
	// Rule is 0 when the setup file's runsOn chose it, else 1 to 4.
	Rule int `json:"rule"`
	// Chosen is the runsOn the setup file writes, "" when it leaves the
	// choice to the rules.
	Chosen string `json:"chosen"`
	// Kubernetes is true when it runs on a cluster: only then does the page
	// use Kubernetes words.
	Kubernetes bool `json:"kubernetes"`
	// Line is the choice as differently diff prints it, for details.
	Line string `json:"line"`
	// Refused is true when this build cannot deploy the stack there: Why
	// then says so and what to do, and the page never shows the platform
	// as where it runs.
	Refused bool `json:"refused,omitempty"`
	// Refusal is the refusal as apply prints it, for details.
	Refusal string `json:"refusal,omitempty"`
	// Joins is the piece of the customer's own it runs in there, such as
	// "in your ECS cluster shared-apps": "" for none.
	Joins string `json:"joins,omitempty"`
}

// runsOnFact applies the platform rules to the project's stack. Nil when
// the setup file has no such stack.
func runsOnFact(ctx context.Context, m *manifest.Manifest, file, stack string) *pageRunsOn {
	s, ok := m.Stacks[stack]
	if stack == "" || !ok {
		return nil
	}
	c := chooseStackPlatform(ctx, m, stack, func(name string) (*stackWork, error) {
		return readStackChart(ctx, m, file, name, nil, nil, nil)
	})
	r := runsOnOf(c, manifest.PlatformStack(m, s), platformBuilt)
	if !r.Refused {
		r.Joins = joinsWords(m, s, c.Platform)
	}
	return r
}

// joinsWords is the piece of the customer's own the stack runs in on
// platform n, which its target names (manifest.Existing): "" for none, as
// on a cluster.
func joinsWords(m *manifest.Manifest, s chart.Stack, n platform.Name) string {
	return existingOn(m.Targets[s.Target], n, func(w serviceWords) func(manifest.Existing) string { return w.joins })
}

// runsOnOf says a choice for the page, asking the same refusal apply asks
// (stackPlatformFor), so the page never shows a place apply would refuse.
func runsOnOf(c platform.Choice, s platform.Stack, built func(platform.Name) bool) *pageRunsOn {
	r := &pageRunsOn{Platform: string(c.Platform), Title: runsOnTitle(c.Platform), Why: runsOnWhy(c, s),
		Rule: c.Rule, Chosen: string(s.RunsOn), Kubernetes: c.Platform == platform.Cluster, Line: c.Line()}
	if why := platform.Refusal(c, built); why != "" {
		r.Refused, r.Refusal, r.Kubernetes = true, why, false
		r.Title = "Cannot deploy yet"
		if c.Rule == 0 {
			r.Why = fmt.Sprintf("The setup file asks for %s (runsOn: %s), which this version of Differently cannot deploy to yet. Remove runsOn from the setup file to let Differently choose, or wait for a release with %s.",
				c.Platform.Title(), c.Platform, c.Platform.Title())
		} else {
			// The rules chose it: say their reason, and what changes it.
			r.Why = fmt.Sprintf("%s This version of Differently cannot deploy to %s yet. Write runsOn in the setup file to choose where it runs, or wait for a release with %s.",
				runsOnWhy(c, s), c.Platform.Title(), c.Platform.Title())
		}
	}
	return r
}

func runsOnTitle(n platform.Name) string {
	if n == platform.Cluster {
		return "Your Kubernetes cluster"
	}
	return n.Title()
}

// runsOnWhy is the rule that chose the platform, said for the console.
func runsOnWhy(c platform.Choice, s platform.Stack) string {
	cloud := platform.CloudTitle(s.Cloud)
	switch c.Rule {
	case 0:
		return fmt.Sprintf("Chosen in the setup file (runsOn: %s).", c.Platform)
	case 1:
		return "It names the kubectl context " + s.Context + ", so it runs on that cluster."
	case 2:
		return "This installation runs sandboxes on a cluster in every target, so the stack shares it."
	case 3:
		return capitalize(strings.TrimPrefix(c.Why, "rule 3: ")) + "."
	}
	if c.Platform == platform.Cluster {
		if service := platform.Service(s.Cloud); service != "" {
			return fmt.Sprintf("%s is not available in this build yet, so it runs on the target's cluster.", service.Title())
		}
		return fmt.Sprintf("%s has no container service Differently runs stacks on, so it needs a cluster.", cloud)
	}
	return fmt.Sprintf("Nothing here needs a cluster, so %s's managed container service runs it, with no servers or cluster to look after.", cloud)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
