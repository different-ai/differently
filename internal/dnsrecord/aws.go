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
type awsSet struct {
	Name, Type      string
	TTL             int64
	ResourceRecords []awsValue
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
		// Only simple record sets can be rewritten without losing routing data.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			return nil, err
		}
		rec := Record{Type: r.Type, TTL: r.TTL, Protected: len(r.ResourceRecords) != 1}
		for k, v := range fields {
			switch k {
			case "Name", "Type", "TTL", "ResourceRecords":
			case "MultiValueAnswer":
				if string(v) != "false" {
					rec.Protected = true
				}
			default:
				rec.Protected = true
			}
		}
		if len(r.ResourceRecords) == 1 {
			rec.Value = r.ResourceRecords[0].Value
		}
		all = append(all, rec)
	}
	return all, nil
}
func (c *Client) writeAWS(ctx context.Context, p Plan) error {
	type change struct {
		Action            string
		ResourceRecordSet awsSet
	}
	set := awsSet{Name: p.Spec.Host + ".", Type: p.Type, TTL: p.TTL, ResourceRecords: []awsValue{{fqValue(p.Type, p.After)}}}
	var changes []change
	if p.previous != nil {
		old := set
		old.ResourceRecords = []awsValue{{p.previous.Value}}
		changes = append(changes, change{"DELETE", old})
	}
	changes = append(changes, change{"CREATE", set})
	body, _ := json.Marshal(map[string][]change{"Changes": changes})
	var reply struct{ ChangeInfo struct{ ID string } }
	if err := c.aws(ctx, p.Spec, &reply, "change-resource-record-sets", "--hosted-zone-id", p.Spec.ZoneID, "--change-batch", string(body)); err != nil {
		return err
	}
	if reply.ChangeInfo.ID == "" {
		return errors.New("Route 53 did not confirm the DNS change")
	}
	return nil
}
