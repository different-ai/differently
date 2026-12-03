package manifest

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Change is one resource-level difference between two models.
type Change struct {
	Op    string `json:"op"` // "+", "-" or "~"
	ID    string `json:"id"` // pool/daytona, policy, server
	Field string `json:"field,omitempty"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
}

func (c Change) String() string {
	if c.Op != "~" {
		return c.Op + " " + c.ID
	}
	return fmt.Sprintf("~ %s.%s: %s → %s", c.ID, c.Field, orUnset(c.From), orUnset(c.To))
}

func orUnset(s string) string {
	if s == "" {
		return "(unset)"
	}
	return s
}

// Resources flattens a model into resource id → field path → value.
func (m *Manifest) Resources() map[string]map[string]string {
	out := map[string]map[string]string{}
	add := func(id string, v any) {
		b, _ := json.Marshal(v)
		var x any
		_ = json.Unmarshal(b, &x)
		if mm, ok := x.(map[string]any); ok {
			delete(mm, "name")
		}
		fields := map[string]string{}
		flatten("", x, fields)
		out[id] = fields
	}
	if m.Installation != "" {
		out["installation"] = map[string]string{"name": m.Installation}
	}
	single := map[string]any{"server": m.Server, "defaults": m.Defaults, "cluster": m.Cluster, "runtime": m.Runtime, "policy": m.Policy}
	for id, v := range single {
		if b, _ := json.Marshal(v); string(b) != "null" {
			add(id, v)
		}
	}
	for n, v := range m.Classifications {
		add("classification/"+n, v)
	}
	for n, v := range m.Profiles {
		add("profile/"+n, v)
	}
	for n, v := range m.Targets {
		add("target/"+n, v)
	}
	for n, v := range m.Pools {
		add("pool/"+n, v)
	}
	for n, v := range m.Templates {
		add("template/"+n, v)
	}
	for n, v := range m.Organizations {
		add("organization/"+n, v)
	}
	for n, v := range m.DNS {
		add("dnsRecord/"+n, v)
	}
	for n, v := range m.Stacks {
		add("stack/"+n, v)
	}
	return out
}

func flatten(prefix string, v any, out map[string]string) {
	switch t := v.(type) {
	case map[string]any:
		if len(t) == 0 && prefix != "" {
			return
		}
		for k, x := range t {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			flatten(p, x, out)
		}
	case nil:
	case string:
		if t != "" {
			out[prefix] = t
		}
	default:
		b, _ := json.Marshal(t)
		if s := string(b); s != "[]" && s != "false" && s != "0" {
			out[prefix] = s
		}
	}
}

// Diff lists what changes from a to b, one line per resource created or
// deleted and one per field changed, in a stable order.
func Diff(a, b *Manifest) []Change {
	ra, rb := a.Resources(), b.Resources()
	ids := map[string]bool{}
	for id := range ra {
		ids[id] = true
	}
	for id := range rb {
		ids[id] = true
	}
	var out []Change
	for _, id := range sortedKeys(ids) {
		fa, inA := ra[id]
		fb, inB := rb[id]
		switch {
		case !inA:
			out = append(out, Change{Op: "+", ID: id})
		case !inB:
			out = append(out, Change{Op: "-", ID: id})
		default:
			fields := map[string]bool{}
			for f := range fa {
				fields[f] = true
			}
			for f := range fb {
				fields[f] = true
			}
			keys := sortedKeys(fields)
			sort.Strings(keys)
			for _, f := range keys {
				if fa[f] != fb[f] {
					out = append(out, Change{Op: "~", ID: id, Field: f, From: fa[f], To: fb[f]})
				}
			}
		}
	}
	return out
}
