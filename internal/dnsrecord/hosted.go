package dnsrecord

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func cfZone(s Spec) string { return "https://api.cloudflare.com/client/v4/zones/" + s.ZoneID }
func (c *Client) readCloudflare(ctx context.Context, s Spec) ([]Record, error) {
	var zone struct {
		Success bool
		Result  struct{ Name string }
	}
	if err := c.request(ctx, "GET", cfZone(s), nil, nil, &zone); err != nil {
		return nil, err
	}
	if !zone.Success || canonical(zone.Result.Name) != s.Zone {
		return nil, errors.New("Cloudflare zoneId does not identify zone")
	}
	var all []Record
	for page := 1; ; page++ {
		var reply struct {
			Success bool
			Result  []struct {
				ID, Name, Type, Content string
				TTL                     int64
				Proxied                 bool
				Meta                    struct {
					AutoAdded     bool `json:"auto_added"`
					ManagedByApps bool `json:"managed_by_apps"`
					ManagedByArgo bool `json:"managed_by_argo_tunnel"`
					Source        string
				}
			}
			Info *struct {
				TotalPages int `json:"total_pages"`
			} `json:"result_info"`
		}
		query := url.Values{"name.exact": {s.Host}, "page": {strconv.Itoa(page)}, "per_page": {"100"}}
		if err := c.request(ctx, "GET", cfZone(s)+"/dns_records?"+query.Encode(), nil, nil, &reply); err != nil {
			return nil, err
		}
		if !reply.Success || reply.Result == nil || reply.Info == nil {
			return nil, errors.New("incomplete Cloudflare DNS list")
		}
		for _, r := range reply.Result {
			if canonical(r.Name) == s.Host {
				all = append(all, Record{ID: r.ID, Type: r.Type, Value: r.Content, TTL: r.TTL, Protected: r.Proxied || r.Meta.AutoAdded || r.Meta.ManagedByApps || r.Meta.ManagedByArgo || r.Meta.Source != "" || !id.MatchString(r.ID)})
			}
		}
		if page >= reply.Info.TotalPages {
			return all, nil
		}
	}
}

func (c *Client) writeCloudflare(ctx context.Context, s Spec, ch Change) error {
	endpoint := cfZone(s) + "/dns_records"
	method := "POST"
	content := ch.After
	if ch.Type == "TXT" {
		// Cloudflare reads a TXT record's content as quoted strings.
		content = `"` + content + `"`
	}
	body := map[string]any{"name": s.Host, "type": ch.Type, "content": content, "ttl": ch.TTL}
	if ch.previous == nil {
		body["proxied"] = false
	} else {
		method = "PATCH"
		endpoint += "/" + ch.previous.ID
	}
	var response struct {
		Success bool
		Result  struct{ ID string }
	}
	if err := c.request(ctx, method, endpoint, body, nil, &response); err != nil {
		return err
	}
	if !response.Success || response.Result.ID == "" {
		return errors.New("Cloudflare did not confirm the DNS change")
	}
	return nil
}

func relative(s Spec) string {
	if s.Host == s.Zone {
		return ""
	}
	return strings.TrimSuffix(s.Host, "."+s.Zone)
}
func vercelDomain(s Spec, version string) string {
	return "https://api.vercel.com/" + version + "/domains/" + s.Zone + "/records"
}
func (c *Client) readVercel(ctx context.Context, s Spec) ([]Record, error) {
	var all []Record
	query := url.Values{"teamId": {s.TeamID}, "limit": {"100"}}
	var last int64
	for {
		var reply struct {
			Records []struct {
				ID, Name, Value, Type, Creator string
				TTL                            int64
			}
			Pagination struct{ Next int64 }
		}
		if err := c.request(ctx, "GET", vercelDomain(s, "v5")+"?"+query.Encode(), nil, nil, &reply); err != nil {
			return nil, err
		}
		if reply.Records == nil {
			return nil, errors.New("incomplete Vercel DNS list")
		}
		for _, r := range reply.Records {
			if canonical(r.Name) == relative(s) {
				all = append(all, Record{ID: r.ID, Type: r.Type, Value: r.Value, TTL: r.TTL, Protected: !id.MatchString(r.ID) || r.Creator == "system"})
			}
		}
		next := reply.Pagination.Next
		if next == 0 {
			return all, nil
		}
		if last != 0 && next >= last {
			return nil, errors.New("Vercel DNS pagination did not advance")
		}
		query.Set("until", strconv.FormatInt(next, 10))
		last = next
	}
}
func (c *Client) writeVercel(ctx context.Context, s Spec, ch Change) error {
	endpoint := vercelDomain(s, "v2")
	method := "POST"
	body := map[string]any{"value": ch.After}
	if ch.previous != nil {
		method = "PATCH"
		endpoint = "https://api.vercel.com/v1/domains/records/" + ch.previous.ID
	} else {
		body["name"] = relative(s)
		body["type"] = ch.Type
		body["ttl"] = ch.TTL
	}
	return c.request(ctx, method, fmt.Sprintf("%s?teamId=%s", endpoint, s.TeamID), body, nil, nil)
}
