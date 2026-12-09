package dnsrecord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func (c *Client) aws(ctx context.Context, s Spec, out any, args ...string) error {
	args = append([]string{"route53"}, args...)
	args = append(args, "--output", "json", "--no-cli-pager")
	if s.Profile != "" {
		args = append(args, "--profile", s.Profile)
	}
	raw, err := c.run(ctx, "aws", args...)
	if err != nil {
		return fmt.Errorf("aws route53 %s: %w", args[1], err)
	}
	return json.Unmarshal([]byte(raw), out)
}

type awsValue struct{ Value string }
type awsAlias struct {
	HostedZoneId         string
	DNSName              string
	EvaluateTargetHealth bool
}
type awsSet struct {
	Name, Type      string
	TTL             int64      `json:",omitempty"`
	ResourceRecords []awsValue `json:",omitempty"`
	AliasTarget     *awsAlias  `json:",omitempty"`
}

func (c *Client) readAWS(ctx context.Context, s Spec) ([]Record, error) {
	var zone struct{ HostedZone struct{ Name string } }
	if err := c.aws(ctx, s, &zone, "get-hosted-zone", "--id", s.ZoneID); err != nil {
		return nil, err
	}
	if canonical(zone.HostedZone.Name) != s.Zone {
		return nil, errors.New("Route 53 hosted zone ID does not identify zone")
	}
	// The CLI paginates the zone. Filter its JSON output before it reaches the caller.
	owner := strings.ReplaceAll(s.Host, "*", `\052`) + "."
	var records []json.RawMessage
	if err := c.aws(ctx, s, &records, "list-resource-record-sets", "--hosted-zone-id", s.ZoneID, "--query", "ResourceRecordSets[?Name=='"+owner+"']"); err != nil {
		return nil, err
	}
	if records == nil {
		return nil, errors.New("incomplete Route 53 record list")
	}
	var all []Record
	for _, b := range records {
		var r awsSet
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		if canonical(strings.ReplaceAll(r.Name, `\052`, "*")) != s.Host {
			continue
		}
		// Only simple record sets, and an A alias that evaluates no target
		// health, can be rewritten without losing routing data.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			return nil, err
		}
		rec := Record{Type: r.Type, TTL: r.TTL, Protected: len(r.ResourceRecords) != 1}
		if a := r.AliasTarget; a != nil {
			rec = Record{Type: ALIAS, Value: a.DNSName, AliasZone: a.HostedZoneId, Protected: r.Type != "A" || a.EvaluateTargetHealth || len(r.ResourceRecords) != 0}
		}
		for k, v := range fields {
			switch k {
			case "Name", "Type", "TTL", "ResourceRecords", "AliasTarget":
			case "MultiValueAnswer":
				if string(v) != "false" {
					rec.Protected = true
				}
			default:
				rec.Protected = true
			}
		}
		if len(r.ResourceRecords) == 1 && r.AliasTarget == nil {
			rec.Value = r.ResourceRecords[0].Value
		}
		all = append(all, rec)
	}
	return all, nil
}

// awsRecord is a change's record set as Route 53 writes it: a TXT value
// quoted, a CNAME fully qualified, and an alias to a load balancer by its
// dualstack name, as AWS says to write it.
func awsRecord(host, kind, value, zone string, ttl int64) awsSet {
	set := awsSet{Name: host + ".", Type: kind, TTL: ttl}
	switch kind {
	case ALIAS:
		if !strings.HasPrefix(value, "dualstack.") {
			value = "dualstack." + value
		}
		set.Type, set.TTL = "A", 0
		set.AliasTarget = &awsAlias{HostedZoneId: zone, DNSName: fqValue("CNAME", value)}
	case "TXT":
		set.ResourceRecords = []awsValue{{`"` + value + `"`}}
	default:
		set.ResourceRecords = []awsValue{{fqValue(kind, value)}}
	}
	return set
}

func (c *Client) writeAWS(ctx context.Context, s Spec, ch Change) error {
	type change struct {
		Action            string
		ResourceRecordSet awsSet
	}
	set := awsRecord(s.Host, ch.Type, ch.After, ch.AliasZone, ch.TTL)
	var changes []change
	if p := ch.previous; p != nil {
		// The set as Route 53 has it: a DELETE must match it exactly.
		old := awsSet{Name: set.Name, Type: set.Type, TTL: p.TTL, ResourceRecords: []awsValue{{p.Value}}}
		if ch.Type == ALIAS {
			old = awsSet{Name: set.Name, Type: "A", AliasTarget: &awsAlias{HostedZoneId: p.AliasZone, DNSName: p.Value}}
		}
		changes = append(changes, change{"DELETE", old})
	}
	changes = append(changes, change{"CREATE", set})
	body, _ := json.Marshal(map[string][]change{"Changes": changes})
	var reply struct{ ChangeInfo struct{ ID string } }
	if err := c.aws(ctx, s, &reply, "change-resource-record-sets", "--hosted-zone-id", s.ZoneID, "--change-batch", string(body)); err != nil {
		return err
	}
	if reply.ChangeInfo.ID == "" {
		return errors.New("Route 53 did not confirm the DNS change")
	}
	return nil
}
