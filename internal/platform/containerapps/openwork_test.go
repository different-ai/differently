package containerapps

import (
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/openworktest"
)

// specReading is a stack on a made-up subscription for a chart rendered here,
// with every Secret its containers read given as one Differently writes.
func specReading(p *chart.Portable) Spec {
	s := Spec{
		Installation: "acme", Stack: "openwork",
		Target:      Target{Name: "prod", Subscription: "00000000-0000-0000-0000-000000000000", ResourceGroup: "acme-prod", Location: "westeurope"},
		Environment: Environment{Name: EnvironmentName("prod"), ResourceGroup: "acme-prod"},
		Identity: Identity{
			ID:          "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-prod/providers/Microsoft.ManagedIdentity/userAssignedIdentities/acme-prod-openwork-app",
			ClientID:    "11111111-1111-1111-1111-111111111111",
			PrincipalID: "22222222-2222-2222-2222-222222222222",
		},
		Portable: p,
	}
	keys := map[string][]string{}
	read := func(secret string, key ...string) {
		if _, ok := keys[secret]; !ok {
			keys[secret] = []string{}
		}
		for _, k := range key {
			if !slices.Contains(keys[secret], k) {
				keys[secret] = append(keys[secret], k)
			}
		}
	}
	for _, o := range p.Objects {
		if o.Role == chart.RolePullSecret {
			s.Registry = &Registry{Secret: o.Name, Server: "ghcr.io", Username: "deploy"}
		}
		if o.Workload == nil {
			continue
		}
		for _, c := range append(slices.Clone(o.Workload.Containers), o.Workload.Init...) {
			for _, e := range c.Env {
				if e.Secret != "" {
					read(e.Secret, e.Key)
				}
			}
			for _, from := range c.EnvFrom {
				if name, ok := strings.CutPrefix(from, "Secret "); ok {
					read(name)
				}
			}
			for _, m := range c.Mounts {
				if name, ok := strings.CutPrefix(m.Source, "Secret "); ok {
					read(name)
					for _, f := range m.Files {
						read(name, f.Key)
					}
				}
			}
		}
	}
	for _, name := range sortedKeys(keys) {
		s.Secrets = append(s.Secrets, Secret{Name: name, Keys: keys[name]})
	}
	return s
}

// TestOpenWorkPublishedChart renders OpenWork's published chart, at the
// version examples/stacks/openwork/differently.yaml deploys, with its
// description there, and pins where Container Apps stands with it
// (internal/platform/openworktest says where the chart comes from and when
// the test is skipped).
//
// As on Cloud Run, the runner part cannot run on Container Apps and
// nothing else stops the chart: the runner's Deployment says strategy:
// Recreate and keeps its conversations on a volume, and Container Apps
// starts a new revision beside the old one, in single revision mode too.
// So the chart as a whole is refused by that reason alone, a stack with
// the runner (or Workbot or its computers, which need it) is refused by
// it, and a stack with every other part runs and translates.
func TestOpenWorkPublishedChart(t *testing.T) {
	dir, version := openworktest.Dir(t)
	free, runner := openworktest.Parts(t)
	const startsBeside = "Container Apps starts the new revision while the old one runs, and both would write the volume"

	// The chart, over every render.
	r := openworktest.Check(t, dir, nil)
	fit := r.Fit(platform.ContainerApps)
	if fit.Runs || len(fit.Reasons) != 1 || !strings.HasPrefix(fit.Reasons[0], openworktest.RunnerKeepsADisk+startsBeside) {
		t.Fatalf("openwork-ee %s on Container Apps: runs %v, want refused by the runner's disk alone:\n- %s", version, fit.Runs, strings.Join(fit.Reasons, "\n- "))
	}
	for _, l := range r.Renders {
		_, err := Translate(specReading(r.Portable[l]))
		switch {
		case openworktest.HasRunner(l) && (err == nil || !strings.Contains(err.Error(), openworktest.RunnerKeepsADisk)):
			t.Errorf("%s: translated with the runner, or refused for another reason: %v", l, err)
		case !openworktest.HasRunner(l) && err != nil:
			t.Errorf("%s: %v", l, err)
		}
	}

	// A stack, by its own profile and parts.
	for _, profile := range []string{"evaluation", "small", "production"} {
		for _, part := range runner {
			r := openworktest.Check(t, dir, &chart.Selection{Profile: profile, Parts: []string{part}})
			fit := r.StackFit(platform.ContainerApps)
			if fit.Runs || len(fit.Reasons) != 1 || fit.Reasons[0] != openworktest.RunnerKeepsADisk+startsBeside {
				t.Errorf("profile %s with part %s (%s): runs %v, want refused by the runner's disk alone: %v", profile, part, r.StackRender, fit.Runs, fit.Reasons)
			}
		}
		r := openworktest.Check(t, dir, &chart.Selection{Profile: profile, Parts: free})
		if fit := r.StackFit(platform.ContainerApps); r.StackRender == "" || !fit.Runs {
			t.Fatalf("profile %s with every part but the runner's (%v): refused:\n- %s", profile, free, strings.Join(fit.Reasons, "\n- "))
		}
		recipe, err := Translate(specReading(r.Portable[r.StackRender]))
		if err != nil {
			t.Fatalf("%s: %v", r.StackRender, err)
		}
		if len(recipe.Apps) == 0 || len(recipe.Main) == 0 {
			t.Errorf("%s: no app translated", r.StackRender)
		}
		t.Logf("%s: %d apps, %d routes", r.StackRender, len(recipe.Apps), len(recipe.Routes))
	}
}
