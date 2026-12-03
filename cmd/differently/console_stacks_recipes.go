package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/needs"
)

// recipeStackEngine names the real recipe behind each need, from
// internal/needs, without running a tool or touching a cloud. It previews
// what the recipes create; it does not compare with a cloud or apply, and
// its review says so.
//
// Until this build reads a release's own description, it assumes the needs
// OpenWork declares: a MySQL database and a Redis cache.
type recipeStackEngine struct{}

var assumedNeeds = []struct{ role, typ, version string }{
	{"database", "mysql", "8.4"},
	{"cache", "redis", ""},
}

const recipeStackNote = "The recipe behind each need is the one Differently would use. This build assumes the release needs a MySQL database and a Redis cache, as OpenWork does, and it does not apply a stack yet: Review previews what the recipes create."

func needsProblem(err error) string {
	var r *needs.Refusal
	if errors.As(err, &r) {
		return strings.TrimSpace(r.Message + " " + r.Fix)
	}
	return err.Error()
}

// resolveOne resolves a single need of the entry, as written or, with
// plain, as the profile alone has it.
func resolveOne(f *consoleStackFile, e consoleStackEntry, role, typ, version string, plain bool) (needs.ResolvedNeed, error) {
	t := f.Targets[e.Target]
	installation := f.Installation
	if installation == "" {
		installation = "installation"
	}
	n := needs.Need{Type: typ, Version: version}
	if w := e.Needs[role]; !plain {
		n.Provider, n.Existing, n.Overrides = w.Provider, w.Existing, w.Overrides
		if len(n.Overrides) == 0 {
			n.Overrides = nil
		}
	}
	res, err := (&needs.Engine{}).Resolve(needs.Request{
		Installation: installation, Stack: e.Name, StackVersion: e.Version, Profile: e.Profile,
		Target: needs.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location},
		Needs:  map[string]needs.Need{role: n},
	})
	if err != nil || len(res.Needs) != 1 {
		return needs.ResolvedNeed{Role: role, Type: typ}, err
	}
	return res.Needs[0], nil
}

func recipeNeed(f *consoleStackFile, e consoleStackEntry, role, typ, version string) (consoleStackNeedV, needs.ResolvedNeed) {
	v := consoleStackNeedV{Role: role, Type: typ, Providers: []string{needs.ProviderManaged, needs.ProviderContainer}}
	plain, plainErr := resolveOne(f, e, role, typ, version, true)
	v.ProviderDefault = plain.Provider
	got, err := resolveOne(f, e, role, typ, version, false)
	if err != nil {
		v.Problem = needsProblem(err)
		v.Summary = "Not usable as written"
		// The form still opens on the profile's recipe, so it can be put right.
		got = plain
		if plainErr != nil {
			return v, needs.ResolvedNeed{}
		}
	}
	v.Provider = got.Provider
	switch got.Provider {
	case needs.ProviderExisting:
		v.Provider, v.Existing = "", got.Existing
		v.Summary = fmt.Sprintf("One you already run. Differently creates nothing and checks that it answers as %s.", typ)
	case needs.ProviderContainer:
		if err == nil {
			v.Summary = fmt.Sprintf("The %s container the chart bundles, in the cluster beside the services", typ)
			v.Reason = "Nothing to pay for and nothing to wait for. It has no backups."
		}
	default:
		if err == nil {
			v.Summary, v.Reason = got.Summary, got.Reason
		}
		set := map[string]bool{}
		for _, name := range got.Overridden {
			set[name] = true
		}
		for _, o := range got.Overrides {
			x := consoleStackOverride{Name: o.Name, Type: o.Kind, Value: got.Values[o.Name], Default: plain.Values[o.Name], Set: set[o.Name],
				Min: o.Min, Max: o.Max, Help: o.Help, Change: string(o.Change)}
			if o.GrowOnly {
				x.Help = strings.TrimSpace(x.Help + " It can only grow.")
			}
			for _, val := range o.Values {
				x.Values = append(x.Values, consoleStackOpt{Value: val, Label: o.Classes[val]})
			}
			v.Overrides = append(v.Overrides, x)
		}
		for _, fx := range got.Fixed {
			v.Fixed = append(v.Fixed, consoleStackFixed{Setting: fx.Setting, Value: fx.Value, Why: fx.Why})
		}
	}
	if err != nil {
		return v, needs.ResolvedNeed{}
	}
	return v, got
}

func (recipeStackEngine) Describe(_ context.Context, f *consoleStackFile, e consoleStackEntry) consoleStackDescription {
	d := consoleStackDescription{Note: recipeStackNote, Profiles: consoleStackProfiles, Inputs: writtenInputs(e), Secrets: writtenSecrets(e)}
	known := map[string]bool{}
	for _, a := range assumedNeeds {
		known[a.role] = true
		v, _ := recipeNeed(f, e, a.role, a.typ, a.version)
		d.Needs = append(d.Needs, v)
	}
	for _, w := range writtenNeeds(e) {
		if !known[w.Role] {
			d.Needs = append(d.Needs, w)
		}
	}
	return d
}

// Plan is a preview from the recipes alone. It always carries one refusal,
// so nothing can be applied from it.
func (recipeStackEngine) Plan(_ context.Context, f *consoleStackFile, e consoleStackEntry) (consoleStackPlan, error) {
	p := consoleStackPlan{Stack: e.Name, Steps: consoleStackSteps}
	var raw []string
	for _, a := range assumedNeeds {
		v, got := recipeNeed(f, e, a.role, a.typ, a.version)
		if v.Problem != "" || got.Provider != needs.ProviderManaged {
			continue
		}
		for _, r := range got.Creates {
			p.New = append(p.New, consoleStackItem{What: r.Name, Detail: "need " + a.role + ", " + r.Type, Billed: r.Billed})
			raw = append(raw, "+ "+r.Type+" "+r.Name)
		}
		p.Irreversible = append(p.Irreversible, got.Irreversible...)
	}
	p.Refusals = []consoleStackRefusal{{
		Problem: "This is a preview of what the recipes create, not yet compared with the cloud: this build does not apply a stack.",
		Fix:     "Nothing was changed. Commit the setup file; a release that deploys stacks reviews and applies it as written.",
	}}
	p.Raw = "# from the recipes; no tool has run\n" + strings.Join(raw, "\n") + "\n"
	return p, nil
}

func (recipeStackEngine) Apply(context.Context, *consoleStackFile, consoleStackEntry, func(step, state, detail string)) error {
	return errStacksPending
}
