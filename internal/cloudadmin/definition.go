package cloudadmin

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Definition struct {
	Coverage  []Coverage     `json:"coverage,omitempty"`
	Version   int            `json:"version"`
	Resources []ResourceSpec `json:"resources"`
}

func (i Inventory) Definition() Definition {
	d := Definition{Version: 1, Resources: []ResourceSpec{}, Coverage: i.Coverage}
	for _, r := range i.Resources {
		if r.Evidence != nameEvidence {
			d.Resources = append(d.Resources, r.ResourceSpec)
		}
	}
	return d
}

type Difference struct {
	Provider string   `json:"provider"`
	Scope    string   `json:"scope"`
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	Details  []string `json:"details,omitempty"`
}

func (d Definition) Compare(i Inventory) ([]Difference, error) {
	if d.Version != 1 || d.Resources == nil {
		return nil, errors.New("expected a version 1 definition with a resources array")
	}
	live := map[string]Resource{}
	for _, r := range i.Resources {
		live[resourceKey(r.ResourceSpec)] = r
	}
	// A scope is checked when its scan had no problem. A partial scan
	// cannot say that a resource is gone.
	checked := map[[2]string]bool{}
	for _, c := range i.Coverage {
		if c.Problem == "" {
			checked[[2]string{c.Provider, c.Scope}] = true
		}
	}
	seen := map[string]bool{}
	out := []Difference{}
	for _, want := range d.Resources {
		key := resourceKey(want)
		if (want.Provider != "Azure" && want.Provider != "AWS" && want.Provider != "GCP") || want.ID == "" || want.Scope == "" || seen[key] {
			return nil, errors.New("each resource needs a unique provider, scope and ID")
		}
		seen[key] = true
		row := Difference{Provider: want.Provider, Scope: want.Scope, ID: want.ID}
		got, ok := live[key]
		switch {
		case !ok && !checked[[2]string{want.Provider, want.Scope}]:
			row.Status = "Not verified"
		case !ok:
			row.Status = "Not discovered"
		default:
			if got.Evidence == nameEvidence {
				row.Details = append(row.Details, "Ownership metadata not found")
			}
			for _, f := range [][3]string{{"Type", want.Kind, got.Kind}, {"Region", want.Region, got.Region}, {"Installation", want.Installation, got.Installation}, {"State", want.State, got.State}} {
				if f[1] != "" && f[1] != f[2] {
					actual := f[2]
					if actual == "" {
						actual = "not reported"
					}
					row.Details = append(row.Details, fmt.Sprintf("%s: expected %s, observed %s", f[0], f[1], actual))
				}
			}
			if len(row.Details) == 0 {
				continue
			}
			row.Status = "Changed"
		}
		out = append(out, row)
	}
	for _, got := range i.Resources {
		if got.Evidence != nameEvidence && !seen[resourceKey(got.ResourceSpec)] {
			out = append(out, Difference{Provider: got.Provider, Scope: got.Scope, ID: got.ID, Status: "Remote only"})
		}
	}
	slices.SortFunc(out, func(a, b Difference) int { return strings.Compare(a.Provider+a.Scope+a.ID, b.Provider+b.Scope+b.ID) })
	return out, nil
}
