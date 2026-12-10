package rights

import (
	"strings"
	"testing"
)

func runner(grants ...Grant) Set {
	return Set{Format: Format, Holder: Runner, Cloud: "azure", Grants: grants}
}

var (
	contributor = Grant{Scope: "resourceGroup", Role: "Contributor", Why: "the cluster"}
	assignNet   = Grant{Scope: "resourceGroup", Role: "Role Based Access Control Administrator", Assigns: []string{"Network Contributor"}}
	register    = Grant{Scope: "subscription", Actions: []string{"Microsoft.ContainerService/register/action", "Microsoft.Network/register/action"}}
)

func TestAnApprovalCoversWhatItHoldsWordForWord(t *testing.T) {
	approved := runner(contributor, assignNet, register)
	if d := Compare(approved, approved); d.Widens() || len(d.Unused) != 0 {
		t.Fatalf("a set covers itself: %+v", d)
	}
	// Order, repeats and reasons do not matter.
	shuffled := runner(register, Grant{Scope: "resourceGroup", Role: "Contributor"}, assignNet, register)
	if d := Compare(shuffled, approved); d.Widens() {
		t.Fatalf("the same grants in another order: %+v", d)
	}
	if shuffled.Digest() != approved.Digest() {
		t.Fatal("equal grants give equal digests")
	}
	// Fewer is covered, and what is no longer used is reported.
	if d := Compare(runner(contributor), approved); d.Widens() || len(d.Unused) != 2 {
		t.Fatalf("fewer: %+v", d)
	}
}

func TestMoreThanWasApprovedIsMissing(t *testing.T) {
	approved := runner(contributor, assignNet, register)
	for name, tc := range map[string]struct {
		needed Set
		want   string
	}{
		"another action": {runner(contributor, assignNet, Grant{Scope: "subscription", Actions: append(register.Actions, "Microsoft.App/register/action")}),
			"Microsoft.App/register/action on subscription"},
		"another role to give": {runner(contributor, Grant{Scope: "resourceGroup", Role: "Role Based Access Control Administrator", Assigns: []string{"Network Contributor", "Key Vault Secrets User"}}, register),
			"may give others Key Vault Secrets User on resourceGroup"},
		"another scope": {runner(contributor, assignNet, register, Grant{Scope: "stateAccount", Role: "Storage Blob Data Contributor"}),
			"Storage Blob Data Contributor on stateAccount"},
		// A narrower condition is still another grant: nothing is inferred.
		"a condition": {runner(Grant{Scope: "resourceGroup", Role: "Contributor", Condition: "tag differently-installation"}, assignNet, register),
			"Contributor on resourceGroup when tag differently-installation"},
	} {
		t.Run(name, func(t *testing.T) {
			d := Compare(tc.needed, approved)
			if !d.Widens() || len(d.Missing) != 1 {
				t.Fatalf("missing: %+v", d)
			}
			if got := d.Lines()[0]; !strings.Contains(got, tc.want) {
				t.Fatalf("says %q, want %q", got, tc.want)
			}
		})
	}
	// Only what is missing is named, not what the approval already holds.
	d := Compare(runner(Grant{Scope: "subscription", Actions: append(register.Actions, "Microsoft.App/register/action")}), approved)
	if got := d.Missing[0].Actions; len(got) != 1 || got[0] != "Microsoft.App/register/action" {
		t.Fatalf("missing actions: %v", got)
	}
}

func TestAnApprovalForSomethingElseCoversNothing(t *testing.T) {
	needed := runner(contributor)
	for name, approved := range map[string]Set{
		"none recorded":   {},
		"another holder":  {Format: Format, Holder: Updater, Cloud: "azure", Grants: []Grant{contributor}},
		"another cloud":   {Format: Format, Holder: Runner, Cloud: "aws", Grants: []Grant{contributor}},
		"an empty record": runner(),
	} {
		d := Compare(needed, approved)
		if !d.Widens() || len(d.Missing) != 1 {
			t.Errorf("%s: %+v", name, d)
		}
	}
	if d := Compare(needed, Set{Holder: Updater, Cloud: "azure"}); !strings.Contains(d.Mismatch, "the updater on azure, not the runner on azure") {
		t.Errorf("mismatch: %q", d.Mismatch)
	}
}

func TestARecordIsReadExactlyOrNotAtAll(t *testing.T) {
	good := runner(contributor, assignNet, register)
	back, err := Parse(good.JSON())
	if err != nil || back.Digest() != good.Digest() {
		t.Fatalf("round trip: %v", err)
	}
	for name, raw := range map[string]string{
		"another format":    `{"format":2,"holder":"runner","cloud":"azure","grants":[]}`,
		"an unknown field":  `{"format":1,"holder":"runner","cloud":"azure","grants":[],"admin":true}`,
		"a wildcard":        `{"format":1,"holder":"runner","cloud":"azure","grants":[{"scope":"subscription","actions":["Microsoft.Authorization/*"]}]}`,
		"a wildcard role":   `{"format":1,"holder":"runner","cloud":"azure","grants":[{"scope":"resourceGroup","role":"Role Based Access Control Administrator","assigns":["*"]}]}`,
		"every provider":    `{"format":1,"holder":"runner","cloud":"azure","grants":[{"scope":"resourceGroup","actions":["*"]}]}`,
		"a wildcard inside": `{"format":1,"holder":"runner","cloud":"azure","grants":[{"scope":"resourceGroup","actions":["Microsoft.*/read"]}]}`,
		"role assignments":  `{"format":1,"holder":"runner","cloud":"azure","grants":[{"scope":"resourceGroup","actions":["Microsoft.Authorization/roleAssignments/*"]}]}`,
		"an empty grant":    `{"format":1,"holder":"runner","cloud":"azure","grants":[{"scope":"resourceGroup"}]}`,
		"no scope":          `{"format":1,"holder":"runner","cloud":"azure","grants":[{"role":"Contributor"}]}`,
		"another holder":    `{"format":1,"holder":"admin","cloud":"azure","grants":[]}`,
		"not json":          `rights`,
	} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}

func TestTheEncodingIsCanonical(t *testing.T) {
	a := runner(register, contributor, assignNet)
	b := runner(assignNet, contributor, Grant{Scope: "subscription", Actions: []string{register.Actions[1], register.Actions[0], register.Actions[0]}})
	if string(a.JSON()) != string(b.JSON()) {
		t.Fatalf("\n%s\n%s", a.JSON(), b.JSON())
	}
	if strings.Contains(string(a.JSON()), "\n") {
		t.Fatal("one line")
	}
	withRelease := a
	withRelease.Release = "v0.1.0-rc.7"
	if withRelease.Digest() != a.Digest() {
		t.Fatal("the release that declared a set is not part of its digest")
	}
}

// A resource provider's or a resource type's actions may be declared, and
// cover only themselves: an approval of one action does not cover the
// provider, and the provider does not cover another provider.
func TestAWholeProviderIsDeclaredWordForWord(t *testing.T) {
	apps := Grant{Scope: "resourceGroup", Actions: []string{"Microsoft.App/*", "Microsoft.KeyVault/*"}}
	needed := Set{Format: Format, Holder: Runner, Cloud: "azure", Grants: []Grant{apps}}
	if err := needed.Validate(); err != nil {
		t.Fatal(err)
	}
	if d := Compare(needed, needed); d.Widens() {
		t.Fatalf("a provider covers itself: %v", d.Lines())
	}
	one := Set{Format: Format, Holder: Runner, Cloud: "azure", Grants: []Grant{{Scope: "resourceGroup", Actions: []string{"Microsoft.App/jobs/write", "Microsoft.KeyVault/*"}}}}
	if d := Compare(needed, one); !d.Widens() || !strings.Contains(strings.Join(d.Lines(), "\n"), "Microsoft.App/*") {
		t.Fatalf("one action covered the provider: %v", d.Lines())
	}
}

// A whole provider is allowed in a resource group only, and the refusal
// names the scope.
func TestAWholeProviderIsAllowedOnlyInAResourceGroup(t *testing.T) {
	for _, scope := range []string{"subscription", "stateAccount", "arn:aws:s3:::state"} {
		s := Set{Format: Format, Holder: Runner, Cloud: "azure", Grants: []Grant{{Scope: scope, Actions: []string{"Microsoft.Network/*"}}}}
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "on "+scope) || !strings.Contains(err.Error(), "at resource-group scope") {
			t.Errorf("%s: %v", scope, err)
		}
	}
	s := Set{Format: Format, Holder: Runner, Cloud: "azure", Grants: []Grant{{Scope: ResourceGroup, Actions: []string{"Microsoft.Network/*"}}}}
	if err := s.Validate(); err != nil {
		t.Errorf("a provider in the resource group: %v", err)
	}
}
