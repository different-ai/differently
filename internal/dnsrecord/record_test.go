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
