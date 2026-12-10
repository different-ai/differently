package dnsrecord

import (
	"context"
	"strings"
	"testing"
)

// fakeRead answers a plan from records kept by owner.
func fakeRead(records map[string][]Record) func(context.Context, Spec) ([]Record, error) {
	return func(_ context.Context, s Spec) ([]Record, error) { return records[s.Host], nil }
}

func addressChange(t *testing.T, s Spec, records []Record) (Plan, error) {
	t.Helper()
	w, err := s.AddressWant(s.Address)
	if err != nil {
		t.Fatal(err)
	}
	return plan(t.Context(), s, []Want{w}, nil, fakeRead(map[string][]Record{s.Host: records}))
}

func TestReviewProtectsExistingRecord(t *testing.T) {
	spec := Spec{Provider: "cloudflare", Zone: "example.com", ZoneID: strings.Repeat("a", 32), Host: "app.example.com", Address: "192.0.2.2"}
	old := Record{Type: "A", Value: "192.0.2.1", TTL: 360, ID: "original"}
	if _, err := addressChange(t, spec, []Record{old}); err == nil {
		t.Fatal("unrequested replacement allowed")
	}
	spec.Replace = []string{old.Value}
	p, err := addressChange(t, spec, []Record{old})
	if err != nil || p.Changes[0].Action != "update" || p.Changes[0].TTL != 360 {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err = addressChange(t, spec, []Record{old, old}); err == nil {
		t.Fatal("multi-value set accepted")
	}
	if _, err = addressChange(t, spec, nil); err == nil {
		t.Fatal("missing precondition accepted")
	}
	old.Value = spec.Address
	p, err = addressChange(t, spec, []Record{old})
	if err != nil || !p.Matches() || p.Review != "" {
		t.Fatalf("%+v, %v", p, err)
	}
}

func TestApexAddressPreservesOtherRecordTypes(t *testing.T) {
	s := Spec{Provider: "route53", Zone: "example.com", Host: "example.com", ZoneID: "Z1", Address: "2001:db8::1"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	existing := []Record{{Type: "NS"}, {Type: "SOA"}, {Type: "MX"}, {Type: "TXT"}, {Type: "A", Value: "192.0.2.10"}}
	p, err := addressChange(t, s, existing)
	if err != nil || p.Changes[0].Type != "AAAA" || p.Changes[0].Action != "create" {
		t.Fatalf("%+v %v", p, err)
	}
	s.Address = "lb.example.net"
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "aliasZone") {
		t.Fatalf("a Route 53 apex at a host name without its zone: %v", err)
	}
	s.AliasZone = "Z35SXDOTRQ7X7K"
	if err := s.Validate(); err != nil {
		t.Fatalf("a Route 53 apex alias: %v", err)
	}
	p, err = addressChange(t, s, existing[:4])
	if err != nil || p.Changes[0].Type != ALIAS || p.Changes[0].AliasZone != "Z35SXDOTRQ7X7K" || p.Changes[0].TTL != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := addressChange(t, s, existing); err == nil || !strings.Contains(err.Error(), "conflicting A") {
		t.Fatalf("an alias over a simple A record converts its type: %v", err)
	}
	for _, provider := range []Spec{
		{Provider: "google", Project: "acme", ManagedZone: "test"},
		{Provider: "azure", Subscription: sub, ResourceGroup: "r"},
	} {
		provider.Zone, provider.Host, provider.Address = "example.com", "example.com", "lb.example.net"
		if err := provider.Validate(); err == nil || !strings.Contains(err.Error(), "subdomain") {
			t.Errorf("%s apex at a host name: %v", provider.Provider, err)
		}
	}
}

func TestEntryValidation(t *testing.T) {
	base := Spec{Provider: "route53", ZoneID: "Z1", Zone: "acme.com"}
	for _, tc := range []struct {
		name string
		edit func(*Spec)
		want string
	}{
		{"nothing", func(*Spec) {}, "exactly one"},
		{"two sources", func(s *Spec) { s.Stack, s.Address, s.Host = "notes", "192.0.2.1", "acme.com" }, "exactly one"},
		{"address without host", func(s *Spec) { s.Address = "192.0.2.1" }, "host is"},
		{"stack host outside the zone", func(s *Spec) { s.Stack, s.Host = "notes", "notes.acme.io" }, "host must"},
		{"stack with aliasZone", func(s *Spec) { s.Stack, s.AliasZone = "notes", "Z2" }, "aliasZone"},
		{"bad stack name", func(s *Spec) { s.Stack = "Notes_App" }, "stack must"},
		{"aliasZone on cloudflare", func(s *Spec) {
			*s = Spec{Provider: "cloudflare", ZoneID: zoneID, Zone: "acme.com", Host: "acme.com", Address: "lb.example.net", AliasZone: "Z2"}
		}, "aliasZone"},
		{"replace of another type", func(s *Spec) { s.Host, s.Address, s.Replace = "a.acme.com", "192.0.2.1", []string{"lb.example.net"} }, "same record type"},
		{"replace that is no value", func(s *Spec) { s.Stack, s.Replace = "notes", []string{`a "b"`} }, "not a record value"},
	} {
		s := base
		tc.edit(&s)
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	for _, s := range []Spec{
		{Provider: "route53", ZoneID: "Z1", Zone: "acme.com", Stack: "notes"},
		{Provider: "route53", ZoneID: "Z1", Zone: "acme.com", Stack: "notes", Host: "api.acme.com", Replace: []string{"192.0.2.1", "0A1B2C"}},
		{Provider: "cloudflare", ZoneID: zoneID, Zone: "acme.com", Host: "acme.com", Address: "lb.example.net"},
		{Provider: "vercel", TeamID: "team_acme", Zone: "acme.com", Host: "acme.com", Address: "lb.example.net"},
	} {
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

// A stack entry writes the records of the addresses in its zone, says the
// rest, and dedupes a validation record two certificates share.
func TestStackSelection(t *testing.T) {
	s := Spec{Provider: "route53", ZoneID: "Z1", Zone: "acme.com", Stack: "notes"}
	wants := []Want{
		{Host: "_a1.notes.acme.com.", Type: "CNAME", Value: "_b1.acm-validations.aws.", For: "notes.acme.com"},
		{Host: "_a1.notes.acme.com", Type: "CNAME", Value: "_b1.acm-validations.aws", For: "notes.acme.com"},
		{Host: "notes.acme.com", Type: "CNAME", Value: "lb-1.eu-west-1.elb.amazonaws.com", AliasZone: "Z32O12XQLNTSW2", For: "notes.acme.com"},
		{Host: "notes.acme.io", Type: "CNAME", Value: "lb-1.eu-west-1.elb.amazonaws.com", For: "notes.acme.io"},
	}
	waits := []Wait{{For: "api.acme.com", Text: "its load balancer is made once its certificate is issued"}}
	in, notes, err := s.selection(wants, waits)
	if err != nil || len(in) != 2 || in[0].Host != "_a1.notes.acme.com" || in[0].Value != "_b1.acm-validations.aws" {
		t.Fatalf("%+v %v", in, err)
	}
	if len(notes) != 2 || !strings.Contains(notes[0], "notes.acme.io CNAME") || !strings.Contains(notes[0], "not in zone acme.com") || !strings.HasPrefix(notes[1], "api.acme.com: its load balancer") {
		t.Fatalf("notes %q", notes)
	}
	s.Host = "api.acme.com"
	if in, notes, err = s.selection(wants, waits); err != nil || len(in) != 0 || len(notes) != 1 {
		t.Fatalf("one address: %+v %q %v", in, notes, err)
	}
	s.Host = "www.acme.com"
	if _, _, err = s.selection(wants, waits); err == nil || !strings.Contains(err.Error(), "its addresses are api.acme.com, notes.acme.com, notes.acme.io") {
		t.Fatalf("another host: %v", err)
	}
	s.Host, s.Zone = "", "acme.org"
	if _, _, err = s.selection(wants, waits); err == nil || !strings.Contains(err.Error(), "no address of stack notes is in zone acme.org") {
		t.Fatalf("another zone: %v", err)
	}
	// A host name at a Cloud DNS apex is not written, with the reason, and
	// the entry's other records stand.
	g := Spec{Provider: "google", Project: "p", ManagedZone: "m", Zone: "notes.acme.com", Stack: "notes"}
	in, notes, err = g.selection(wants[1:3], nil)
	if err != nil || len(in) != 1 || in[0].Host != "_a1.notes.acme.com" || len(notes) != 1 || !strings.Contains(notes[0], "Cloud DNS cannot point a zone apex") {
		t.Fatalf("apex on Cloud DNS: %+v %q %v", in, notes, err)
	}
	// On Route 53 a stack whose platform gives no hosted zone is told to
	// point a subdomain, not to give aliasZone, which a stack entry has not.
	r := Spec{Provider: "route53", ZoneID: "Z2", Zone: "notes.acme.com", Stack: "notes"}
	cluster := []Want{{Host: "notes.acme.com", Type: "CNAME", Value: "k8s-a.elb.eu-west-1.amazonaws.com", For: "notes.acme.com"}}
	if _, _, err = r.selection(cluster, nil); err != nil {
		t.Fatal(err)
	}
	if _, notes, _ = r.selection(cluster, nil); len(notes) != 1 || !strings.Contains(notes[0], "the stack's platform does not give it") {
		t.Fatalf("apex on Route 53 without a hosted zone: %q", notes)
	}
}

func TestRecordsBesideEachOther(t *testing.T) {
	for _, tc := range []struct {
		want, have string
		apex, ok   bool
	}{
		{"TXT", "A", false, true},
		{"TXT", "CNAME", false, false},
		{"CNAME", "TXT", false, false},
		{"A", "AAAA", false, true},
		{"A", "CNAME", false, false},
		{"A", ALIAS, true, false},
		{ALIAS, "MX", true, true},
		{ALIAS, "TXT", true, true},
		{ALIAS, "NS", true, true},
		{ALIAS, "AAAA", true, false},
		{"CNAME", "MX", true, true}, // Cloudflare's flattened apex CNAME
		{"CNAME", "A", true, false},
		{"TXT", ALIAS, true, true},
		{"A", "NS", false, false},
		{"A", "DNAME", true, false},
		{"A", "", false, false},
	} {
		if got := !conflicts(tc.want, tc.have, tc.apex); got != tc.ok {
			t.Errorf("%s beside %s (apex %v): %v, want %v", tc.want, tc.have, tc.apex, got, tc.ok)
		}
	}
}

func TestTXTValues(t *testing.T) {
	for raw, want := range map[string]string{`abc`: "abc", `"abc"`: "abc", `"ab" "c"`: "abc", `"a\"b"`: `a"b`, ` "x" `: "x"} {
		if got := txtValue(raw); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}

// One review covers every record of the entry; a record with another value
// changes only when replace names it, and a replace that names no record is
// refused until every record matches.
func TestStackEntryReview(t *testing.T) {
	s := Spec{Provider: "azure", Subscription: sub, ResourceGroup: "r", Zone: "acme.com", Stack: "notes"}
	wants := []Want{
		{Host: "notes.acme.com", Type: "CNAME", Value: "notes-web.happy.westeurope.azurecontainerapps.io", For: "notes.acme.com"},
		{Host: "asuid.notes.acme.com", Type: "TXT", Value: "0A1B2C3D", For: "notes.acme.com"},
	}
	records := map[string][]Record{}
	p, err := plan(t.Context(), s, wants, nil, fakeRead(records))
	if err != nil || len(p.Changes) != 2 || p.Review == "" || p.Changes[1].Action != "create" {
		t.Fatalf("%+v %v", p, err)
	}
	records["asuid.notes.acme.com"] = []Record{{Type: "TXT", Value: `"0A1B2C3D"`, TTL: 3600, ETag: "e"}}
	again, err := plan(t.Context(), s, wants, nil, fakeRead(records))
	if err != nil || again.Review == p.Review || again.Changes[1].Action != "matches" {
		t.Fatalf("the review must change with the zone: %+v %v", again, err)
	}
	records["asuid.notes.acme.com"][0].Value = "FFFF"
	if _, err := plan(t.Context(), s, wants, nil, fakeRead(records)); err == nil || !strings.Contains(err.Error(), "asuid.notes.acme.com TXT currently points to FFFF") || !strings.Contains(err.Error(), `replace: ["FFFF"]`) {
		t.Fatalf("a TXT record changed without replace: %v", err)
	}
	// A value replace cannot name is left for the provider's own tools.
	records["asuid.notes.acme.com"][0].Value = `"v=old one"`
	if _, err := plan(t.Context(), s, wants, nil, fakeRead(records)); err == nil || !strings.Contains(err.Error(), "v=old one is not a value replace can name") {
		t.Fatalf("a TXT value with a space: %v", err)
	}
	records["asuid.notes.acme.com"][0].Value = "a&b<c>#d,e"
	if _, err := plan(t.Context(), s, wants, nil, fakeRead(records)); err == nil || !strings.Contains(err.Error(), `replace: ["a&b<c>#d,e"]`) {
		t.Fatalf("a TXT value with YAML's own characters: %v", err)
	}
	records["asuid.notes.acme.com"][0].Value = "FFFF"
	s.Replace = []string{"FFFF", "192.0.2.9"}
	if _, err := plan(t.Context(), s, wants, nil, fakeRead(records)); err == nil || !strings.Contains(err.Error(), "replace names 192.0.2.9") {
		t.Fatalf("a replace no record has: %v", err)
	}
	s.Replace = []string{"FFFF"}
	p, err = plan(t.Context(), s, wants, nil, fakeRead(records))
	if err != nil || p.Changes[1].Action != "update" || p.Changes[1].Before != "FFFF" || p.Changes[1].TTL != 3600 {
		t.Fatalf("%+v %v", p, err)
	}
	records["notes.acme.com"] = []Record{{Type: "CNAME", Value: "notes-web.happy.westeurope.azurecontainerapps.io.", ETag: "c", TTL: 300}}
	records["asuid.notes.acme.com"][0].Value = "0A1B2C3D"
	p, err = plan(t.Context(), s, wants, nil, fakeRead(records))
	if err != nil || !p.Matches() || p.Review != "" {
		t.Fatalf("a retry once every record matches keeps a stale replace: %+v %v", p, err)
	}
	records["notes.acme.com"] = []Record{{Type: "A", Value: "192.0.2.4", ETag: "c"}}
	if _, err := plan(t.Context(), s, wants, nil, fakeRead(records)); err == nil || !strings.Contains(err.Error(), "conflicting A") {
		t.Fatalf("a CNAME over an A record: %v", err)
	}
}

// An apex CNAME becomes the provider's own alias.
func TestApexAsWritten(t *testing.T) {
	w := Want{Host: "acme.com", Type: "CNAME", Value: "lb.example.net", AliasZone: "Z2"}
	for provider, want := range map[string]string{"cloudflare": "CNAME", "vercel": ALIAS, "route53": ALIAS} {
		got, err := asWritten(Spec{Provider: provider, Zone: "acme.com"}, w)
		if err != nil || got.Type != want || (got.AliasZone != "") != (provider == "route53") {
			t.Errorf("%s: %+v %v", provider, got, err)
		}
	}
	for _, provider := range []string{"google", "azure"} {
		if _, err := asWritten(Spec{Provider: provider, Zone: "acme.com"}, w); err == nil {
			t.Errorf("%s pointed an apex at a host name", provider)
		}
	}
	sub := Want{Host: "app.acme.com", Type: "CNAME", Value: "lb.example.net", AliasZone: "Z2"}
	if got, _ := asWritten(Spec{Provider: "route53", Zone: "acme.com"}, sub); got.Type != "CNAME" || got.AliasZone != "" {
		t.Errorf("a subdomain stays a CNAME: %+v", got)
	}
}

func TestRefusedWants(t *testing.T) {
	s := Spec{Provider: "cloudflare", ZoneID: zoneID, Zone: "acme.com", Stack: "notes"}
	for _, w := range []Want{
		{Host: "evil.example.org", Type: "A", Value: "192.0.2.1"},
		{Host: "a.acme.com", Type: "MX", Value: "mail.acme.com"},
		{Host: "a.acme.com", Type: "TXT", Value: `with "quote"`},
		{Host: "a.acme.com", Type: "TXT", Value: "with space"},
		{Host: "a.acme.com", Type: "A", Value: "lb.example.net"},
		{Host: "a.acme.com", Type: "CNAME", Value: "a.acme.com"},
	} {
		if err := check(s, w); err == nil {
			t.Errorf("%+v was accepted", w)
		}
	}
}
