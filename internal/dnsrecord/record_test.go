package dnsrecord

import (
	"strings"
	"testing"
)

func TestReviewProtectsExistingRecord(t *testing.T) {
	spec := Spec{Provider: "cloudflare", Zone: "example.com", ZoneID: strings.Repeat("a", 32), Host: "app.example.com", Address: "192.0.2.2"}
	old := Record{Type: "A", Value: "192.0.2.1", TTL: 360, ID: "original"}
	if _, err := review(spec, []Record{old}); err == nil {
		t.Fatal("unrequested replacement allowed")
	}
	spec.Replace = old.Value
	p, err := review(spec, []Record{old})
	if err != nil || p.Action != "update" || p.TTL != 360 {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err = review(spec, []Record{old, old}); err == nil {
		t.Fatal("multi-value set accepted")
	}
	if _, err = review(spec, nil); err == nil {
		t.Fatal("missing precondition accepted")
	}
	old.Value = spec.Address
	p, err = review(spec, []Record{old})
	if err != nil || p.Action != "matches" {
		t.Fatalf("%+v, %v", p, err)
	}
}

func TestApexAddressPreservesOtherRecordTypes(t *testing.T) {
	s := Spec{Provider: "route53", Zone: "example.com", Host: "example.com", ZoneID: "Z1", Address: "2001:db8::1"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	existing := []Record{{Type: "NS"}, {Type: "SOA"}, {Type: "MX"}, {Type: "TXT"}, {Type: "A", Value: "192.0.2.10"}}
	p, err := review(s, existing)
	if err != nil || p.Type != "AAAA" || p.Action != "create" {
		t.Fatalf("%+v %v", p, err)
	}
	s.Address = "lb.example.net"
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "apex") {
		t.Fatalf("apex CNAME: %v", err)
	}
}
