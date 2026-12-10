// Package rights holds what a deploy-time identity may do on a cloud, as
// data a release declares, and the comparison of what a release needs with
// what a person approved.
//
// Three identities act without a person at the moment they act: the
// bootstrap's runner, which deploys a target from inside its cloud account
// (docs/architecture/install-from-a-browser.md), a stack's updater
// (docs/stacks/updates.md), and a target's health job, which reads its
// stacks' health on a container service (docs/stacks/platforms.md). A
// person approves each one's rights once: by deploying the bootstrap's
// template, or by running differently apply. Each release of Differently
// declares the rights its runner, its updater and its health job need.
// Before any of them acts, it compares what its release needs with what
// the approval recorded, and when the release needs more it stops before
// changing anything and hands a person a new approval. None ever grants
// itself a right.
//
// The comparison is cloud-neutral and literal: a grant is covered only by an
// approved grant at the same scope, with the same role and condition, whose
// actions and assignable roles include it. Nothing is inferred from a role's
// definition (that Contributor includes an action, say), so anything a
// release declares that an approval does not hold word for word counts as
// missing.
package rights

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Format is the shape of a Set as it is recorded. A record of another
// format is refused, so an approval is never read as something it is not.
const Format = 1

// Holders: who a set of rights is for.
const (
	// Runner is the bootstrap's runner, which runs differently cloud apply
	// (and, on a target without a cluster, differently apply) inside the
	// target's account.
	Runner = "runner"
	// Updater is a stack's updater, which updates the stack within a
	// version range without a person.
	Updater = "updater"
	// Health is a target's health job, which reads the health of the
	// target's stacks on its container service and writes it into the
	// target's state bucket.
	Health = "health"
)

// ResourceGroup is the scope of an Azure target's resource group, the only
// scope where a grant may name all of a resource provider's or a resource
// type's actions (`Microsoft.App/*`, `Microsoft.Insights/diagnosticSettings/*`).
const ResourceGroup = "resourceGroup"

var (
	holders = []string{Runner, Updater, Health}
	clouds  = []string{"aws", "azure", "gcp"}
)

// Set is what one identity may do on one cloud.
type Set struct {
	Format int    `json:"format"`
	Holder string `json:"holder"`
	Cloud  string `json:"cloud"`
	// Release is the release of Differently that declared the set, when it
	// is known. A template, committed before its release is tagged, records
	// none.
	Release string  `json:"release,omitempty"`
	Grants  []Grant `json:"grants"`
}

// Grant is one right at one scope, in the cloud's own terms.
type Grant struct {
	// Scope is where the grant applies: a name the cloud's declared sets
	// share ("resourceGroup", "stateAccount", "subscription") or a
	// resource's own ID, ARN or name.
	Scope string `json:"scope"`
	// Role is a role the cloud defines, such as Contributor or
	// roles/storage.objectViewer; "" when the grant is a list of actions.
	Role string `json:"role,omitempty"`
	// Actions are the operations of a custom role or an IAM policy.
	Actions []string `json:"actions,omitempty"`
	// Condition narrows the grant (an IAM or attribute-based condition),
	// compared as it is written.
	Condition string `json:"condition,omitempty"`
	// Assigns are the roles the grant lets its holder give to other
	// identities. The holder may never give one to itself.
	Assigns []string `json:"assigns,omitempty"`
	// Why says what the grant is for. It is not compared.
	Why string `json:"why,omitempty"`
}

// key is what makes two grants comparable.
func (g Grant) key() string { return g.Scope + "\x00" + g.Role + "\x00" + g.Condition }

// Words is the grant as a person reads it.
func (g Grant) Words() string {
	var parts []string
	if g.Role != "" {
		parts = append(parts, g.Role)
	}
	if len(g.Actions) > 0 {
		parts = append(parts, strings.Join(g.Actions, ", "))
	}
	if len(g.Assigns) > 0 {
		parts = append(parts, "may give others "+strings.Join(g.Assigns, ", "))
	}
	s := strings.Join(parts, "; ") + " on " + g.Scope
	if g.Condition != "" {
		s += " when " + g.Condition
	}
	if g.Why != "" {
		s += " (" + g.Why + ")"
	}
	return s
}

// Canonical is the set with its grants merged by scope, role and condition,
// and every list sorted and without repeats, so equal sets encode equally.
func (s Set) Canonical() Set {
	out := s
	out.Format = Format
	merged := map[string]*Grant{}
	var keys []string
	for _, g := range s.Grants {
		k := g.key()
		m, ok := merged[k]
		if !ok {
			c := Grant{Scope: g.Scope, Role: g.Role, Condition: g.Condition, Why: g.Why}
			merged[k], m = &c, &c
			keys = append(keys, k)
		}
		m.Actions = append(m.Actions, g.Actions...)
		m.Assigns = append(m.Assigns, g.Assigns...)
		if m.Why == "" {
			m.Why = g.Why
		}
	}
	sort.Strings(keys)
	out.Grants = make([]Grant, 0, len(keys))
	for _, k := range keys {
		g := *merged[k]
		g.Actions = sortedUnique(g.Actions)
		g.Assigns = sortedUnique(g.Assigns)
		out.Grants = append(out.Grants, g)
	}
	return out
}

func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	sort.Strings(out)
	return slices.Compact(out)
}

// JSON is the canonical set's encoding, on one line.
func (s Set) JSON() []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s.Canonical()); err != nil {
		panic(err) // strings and slices only
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// Digest names the set's grants: equal grants give equal digests, whatever
// their order, their reasons, or the release that declared them.
func (s Set) Digest() string {
	c := s.Canonical()
	c.Release = ""
	for i := range c.Grants {
		c.Grants[i].Why = ""
	}
	sum := sha256.Sum256(c.JSON())
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Validate refuses a set a release could not mean: an unknown holder or
// cloud, a grant with no scope or nothing in it, and any wildcard but one
// that ends an action of a grant at resource-group scope and names a whole
// resource provider or resource type ("Microsoft.App/*") outside
// Microsoft.Authorization. A declared set names every role it holds and
// every provider whose actions it takes; the comparison is literal, so
// "Microsoft.App/*" covers only itself.
func (s Set) Validate() error {
	if s.Format != Format {
		return fmt.Errorf("rights format %d is not %d", s.Format, Format)
	}
	if !slices.Contains(holders, s.Holder) {
		return fmt.Errorf("rights for %q: the holder is one of %s", s.Holder, strings.Join(holders, ", "))
	}
	if !slices.Contains(clouds, s.Cloud) {
		return fmt.Errorf("rights on %q: the cloud is one of %s", s.Cloud, strings.Join(clouds, ", "))
	}
	for _, g := range s.Grants {
		if strings.TrimSpace(g.Scope) == "" {
			return errors.New("a grant has no scope")
		}
		if g.Role == "" && len(g.Actions) == 0 {
			return fmt.Errorf("the grant on %s gives no role and no action", g.Scope)
		}
		for _, v := range append(append([]string{g.Role}, g.Actions...), g.Assigns...) {
			if !strings.Contains(v, "*") {
				continue
			}
			whole, ok := strings.CutSuffix(v, "/*")
			if !ok || g.Scope != ResourceGroup || !slices.Contains(g.Actions, v) || whole == "" || strings.Contains(whole, "*") || strings.EqualFold(strings.SplitN(whole, "/", 2)[0], "Microsoft.Authorization") {
				return fmt.Errorf("the grant on %s holds the wildcard %q: a declared set names every role, and every action but a resource provider's or a resource type's outside Microsoft.Authorization, at resource-group scope (%s)", g.Scope, v, ResourceGroup)
			}
		}
	}
	return nil
}

// Parse reads a recorded set. Unknown fields, another format and a set
// Validate refuses are errors: a record that cannot be read exactly
// approves nothing.
func Parse(b []byte) (Set, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var s Set
	if err := d.Decode(&s); err != nil {
		return Set{}, fmt.Errorf("the recorded rights cannot be read: %w", err)
	}
	if err := s.Validate(); err != nil {
		return Set{}, fmt.Errorf("the recorded rights cannot be used: %w", err)
	}
	return s.Canonical(), nil
}

// Diff is what a release needs that its approval lacks, and what the
// approval gives that the release no longer uses.
type Diff struct {
	// Missing are the parts of needed grants no approved grant covers.
	Missing []Grant
	// Unused are approved grants the release does not need. They are
	// reported and never removed by the holder itself: a new approval
	// removes them.
	Unused []Grant
	// Mismatch says why nothing could be compared: the approval is for
	// another holder or cloud.
	Mismatch string
}

// Widens says whether acting would need rights the approval lacks.
func (d Diff) Widens() bool { return len(d.Missing) > 0 || d.Mismatch != "" }

// Lines are the missing grants, one per line, as a person reads them.
func (d Diff) Lines() []string {
	var out []string
	if d.Mismatch != "" {
		out = append(out, d.Mismatch)
	}
	for _, g := range d.Missing {
		out = append(out, g.Words())
	}
	return out
}

// Compare says what needed holds that approved does not. An approval for
// another holder or cloud covers nothing: every needed grant is missing.
func Compare(needed, approved Set) Diff {
	needed, approved = needed.Canonical(), approved.Canonical()
	var d Diff
	if approved.Holder != needed.Holder || approved.Cloud != needed.Cloud {
		if approved.Holder != "" || approved.Cloud != "" {
			d.Mismatch = fmt.Sprintf("the approval is for the %s on %s, not the %s on %s", orNothing(approved.Holder), orNothing(approved.Cloud), needed.Holder, needed.Cloud)
		}
		d.Missing = needed.Grants
		return d
	}
	have := map[string]Grant{}
	for _, g := range approved.Grants {
		have[g.key()] = g
	}
	used := map[string]bool{}
	for _, g := range needed.Grants {
		a, ok := have[g.key()]
		if !ok {
			d.Missing = append(d.Missing, g)
			continue
		}
		used[g.key()] = true
		missing := Grant{Scope: g.Scope, Role: g.Role, Condition: g.Condition, Why: g.Why,
			Actions: without(g.Actions, a.Actions), Assigns: without(g.Assigns, a.Assigns)}
		if len(missing.Actions) > 0 || len(missing.Assigns) > 0 {
			d.Missing = append(d.Missing, missing)
		}
	}
	for _, g := range approved.Grants {
		if !used[g.key()] {
			d.Unused = append(d.Unused, g)
		}
	}
	return d
}

func orNothing(s string) string {
	if s == "" {
		return "nothing"
	}
	return s
}

// without is want less have.
func without(want, have []string) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(have, w) {
			out = append(out, w)
		}
	}
	return out
}
