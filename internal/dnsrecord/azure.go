package dnsrecord

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
)

const azVersion = "?api-version=2018-05-01"

func azureRelative(s Spec) string {
	if s.Host == s.Zone {
		return "@"
	}
	return relative(s)
}

func azureZone(s Spec) string {
	return "https://management.azure.com/subscriptions/" + s.Subscription + "/resourceGroups/" + s.ResourceGroup + "/providers/Microsoft.Network/dnsZones/" + s.Zone
}

type azureProperties struct {
	TTL            int64                          `json:"TTL"`
	Metadata       map[string]string              `json:"metadata,omitempty"`
	TargetResource struct{ ID string }            `json:"targetResource"`
	ARecords       []struct{ IPv4Address string } `json:"ARecords"`
	AAAARecords    []struct{ IPv6Address string } `json:"AAAARecords"`
	CNAMERecord    struct{ Cname string }         `json:"CNAMERecord"`
	TXTRecords     []struct{ Value []string }     `json:"TXTRecords"`
}

func (c *Client) readAzure(ctx context.Context, s Spec) ([]Record, error) {
	zone := azureZone(s)
	endpoint := zone + "/all" + azVersion
	var all []Record
	for {
		var list struct {
			Value []struct {
				Name, Type, Etag string
				Properties       azureProperties
			}
			NextLink string
		}
		if err := c.request(ctx, "GET", endpoint, nil, nil, &list); err != nil {
			return nil, err
		}
		if list.Value == nil {
			return nil, errors.New("incomplete Azure DNS list")
		}
		for _, r := range list.Value {
			if canonical(r.Name) != azureRelative(s) {
				continue
			}
			v := r.Properties
			rec := Record{Type: path.Base(r.Type), ETag: r.Etag, TTL: v.TTL, Metadata: v.Metadata, Protected: r.Etag == "" || v.TargetResource.ID != ""}
			switch rec.Type {
			case "A":
				if len(v.ARecords) == 1 {
					rec.Value = v.ARecords[0].IPv4Address
				} else {
					rec.Protected = true
				}
			case "AAAA":
				if len(v.AAAARecords) == 1 {
					rec.Value = v.AAAARecords[0].IPv6Address
				} else {
					rec.Protected = true
				}
			case "CNAME":
				rec.Value = v.CNAMERecord.Cname
			case "TXT":
				// One TXT record, whose strings make one value.
				if len(v.TXTRecords) == 1 {
					rec.Value = strings.Join(v.TXTRecords[0].Value, "")
				} else {
					rec.Protected = true
				}
			}
			all = append(all, rec)
		}
		if list.NextLink == "" {
			return all, nil
		}
		if !strings.HasPrefix(list.NextLink, zone+"/") || list.NextLink == endpoint {
			return nil, errors.New("invalid Azure DNS continuation URL")
		}
		endpoint = list.NextLink
	}
}
func (c *Client) writeAzure(ctx context.Context, s Spec, ch Change) error {
	props := map[string]any{"TTL": ch.TTL}
	switch ch.Type {
	case "A":
		props["ARecords"] = []map[string]string{{"ipv4Address": ch.After}}
	case "AAAA":
		props["AAAARecords"] = []map[string]string{{"ipv6Address": ch.After}}
	case "CNAME":
		props["CNAMERecord"] = map[string]string{"cname": ch.After}
	case "TXT":
		props["TXTRecords"] = []map[string][]string{{"value": {ch.After}}}
	default:
		return fmt.Errorf("Azure DNS has no %s record", ch.Type)
	}
	headers := map[string]string{"If-None-Match": "*"}
	if ch.previous != nil {
		headers = map[string]string{"If-Match": ch.previous.ETag}
		if ch.previous.Metadata != nil {
			props["metadata"] = ch.previous.Metadata
		}
	}
	endpoint := azureZone(s) + "/" + ch.Type + "/" + url.PathEscape(azureRelative(s)) + azVersion
	return c.request(ctx, "PUT", endpoint, map[string]any{"properties": props}, headers, nil)
}
