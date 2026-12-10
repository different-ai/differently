package dnsrecord

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

func googleZone(s Spec) string {
	return "https://dns.googleapis.com/dns/v1/projects/" + s.Project + "/managedZones/" + s.ManagedZone
}

type googleSet struct {
	Name    string         `json:"name"`
	Type    string         `json:"type"`
	TTL     int64          `json:"ttl"`
	Data    []string       `json:"rrdatas"`
	Routing map[string]any `json:"routingPolicy,omitempty"`
}

func (c *Client) readGoogle(ctx context.Context, s Spec) ([]Record, error) {
	var zone struct{ DNSName string }
	if err := c.request(ctx, "GET", googleZone(s), nil, nil, &zone); err != nil {
		return nil, err
	}
	if canonical(zone.DNSName) != s.Zone {
		return nil, errors.New("Google managedZone does not identify zone")
	}
	query := url.Values{"name": {s.Host + "."}}
	var all []Record
	for {
		var list struct {
			RRsets        []googleSet
			NextPageToken string
		}
		if err := c.request(ctx, "GET", googleZone(s)+"/rrsets?"+query.Encode(), nil, nil, &list); err != nil {
			return nil, err
		}
		for _, r := range list.RRsets {
			if canonical(r.Name) != s.Host {
				continue
			}
			rec := Record{Type: r.Type, TTL: r.TTL, Protected: r.Routing != nil || len(r.Data) != 1}
			if len(r.Data) == 1 {
				rec.Value = r.Data[0]
			}
			all = append(all, rec)
		}
		if list.NextPageToken == "" {
			return all, nil
		}
		if list.NextPageToken == query.Get("pageToken") {
			return nil, errors.New("Google DNS pagination did not advance")
		}
		query.Set("pageToken", list.NextPageToken)
	}
}

// fqValue is a value as Route 53 and Cloud DNS write it: a host name fully
// qualified, a TXT value as one quoted string.
func fqValue(kind, value string) string {
	switch kind {
	case "CNAME":
		return strings.TrimSuffix(value, ".") + "."
	case "TXT":
		return `"` + value + `"`
	}
	return value
}
func (c *Client) writeGoogle(ctx context.Context, s Spec, ch Change) error {
	add := googleSet{Name: s.Host + ".", Type: ch.Type, TTL: ch.TTL, Data: []string{fqValue(ch.Type, ch.After)}}
	change := map[string][]googleSet{"additions": {add}}
	if ch.previous != nil {
		// The set as Cloud DNS has it: a deletion must match it exactly.
		old := add
		old.TTL = ch.previous.TTL
		old.Data = []string{ch.previous.Value}
		change["deletions"] = []googleSet{old}
	}
	return c.request(ctx, "POST", googleZone(s)+"/changes", change, nil, nil)
}
