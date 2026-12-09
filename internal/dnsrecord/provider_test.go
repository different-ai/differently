package dnsrecord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Each fixture specifies the provider's wire format independently of the DNS
// implementation. Every case exercises two changes and two idempotent retries.
type wireFixture struct {
	spec                                                      Spec
	host, zonePath, zoneReply, listPath, queryKey, queryValue string
	list                                                      func(string) string
	createMethod, createPath, createBody                      string
	updateMethod, updatePath, updateBody                      string
}

const zoneID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const sub = "00000000-0000-0000-0000-000000000001"

func wireFixtures() []wireFixture {
	cf := "/client/v4/zones/" + zoneID
	g := "/dns/v1/projects/acme/managedZones/test"
	az := "/subscriptions/" + sub + "/resourceGroups/r/providers/Microsoft.Network/dnsZones/example.com"
	return []wireFixture{
		{spec: Spec{Provider: "cloudflare", ZoneID: zoneID}, host: "api.cloudflare.com", zonePath: cf, zoneReply: `{"success":true,"result":{"name":"example.com"}}`, listPath: cf + "/dns_records", queryKey: "name.exact", queryValue: "app.example.com",
			list: func(v string) string {
				item := ""
				if v != "" {
					item = fmt.Sprintf(`{"id":"r1","type":"A","name":"app.example.com","content":%q,"ttl":300,"proxied":false}`, v)
				}
				return `{"success":true,"result_info":{"total_pages":1},"result":[` + item + `]}`
			},
			createMethod: "POST", createPath: cf + "/dns_records", createBody: `{"name":"app.example.com","type":"A","ttl":300,"content":"192.0.2.1","proxied":false}`,
			updateMethod: "PATCH", updatePath: cf + "/dns_records/r1", updateBody: `{"name":"app.example.com","type":"A","ttl":300,"content":"192.0.2.2"}`},
		{spec: Spec{Provider: "vercel", TeamID: "team_acme"}, host: "api.vercel.com", listPath: "/v5/domains/example.com/records", queryKey: "teamId", queryValue: "team_acme",
			list: func(v string) string {
				item := `{"id":"keep","name":"sibling","type":"A","value":"192.0.2.9","ttl":300}`
				if v != "" {
					item += fmt.Sprintf(`,{"id":"r1","creator":"user","type":"A","name":"app","value":%q,"ttl":300}`, v)
				}
				return `{"records":[` + item + `],"pagination":{"next":null}}`
			},
			createMethod: "POST", createPath: "/v2/domains/example.com/records", createBody: `{"name":"app","type":"A","ttl":300,"value":"192.0.2.1"}`,
			updateMethod: "PATCH", updatePath: "/v1/domains/records/r1", updateBody: `{"value":"192.0.2.2"}`},
		{spec: Spec{Provider: "google", Project: "acme", ManagedZone: "test"}, host: "dns.googleapis.com", zonePath: g, zoneReply: `{"dnsName":"example.com."}`, listPath: g + "/rrsets", queryKey: "name", queryValue: "app.example.com.",
			list: func(v string) string {
				item := ""
				if v != "" {
					item = fmt.Sprintf(`{"type":"A","name":"app.example.com.","rrdatas":[%q],"ttl":300}`, v)
				}
				return `{"rrsets":[` + item + `]}`
			},
			createMethod: "POST", createPath: g + "/changes", createBody: `{"additions":[{"name":"app.example.com.","type":"A","ttl":300,"rrdatas":["192.0.2.1"]}]}`,
			updateMethod: "POST", updatePath: g + "/changes", updateBody: `{"deletions":[{"name":"app.example.com.","type":"A","ttl":300,"rrdatas":["192.0.2.1"]}],"additions":[{"name":"app.example.com.","type":"A","ttl":300,"rrdatas":["192.0.2.2"]}]}`},
		{spec: Spec{Provider: "azure", Subscription: sub, ResourceGroup: "r"}, host: "management.azure.com", listPath: az + "/all", queryKey: "api-version", queryValue: "2018-05-01",
			list: func(v string) string {
				item := ""
				if v != "" {
					item = fmt.Sprintf(`{"type":"Microsoft.Network/dnsZones/A","name":"app","etag":"etag-1","properties":{"TTL":300,"metadata":{"owner":"ops"},"ARecords":[{"ipv4Address":%q}]}}`, v)
				}
				return `{"value":[` + item + `]}`
			},
			createMethod: "PUT", createPath: az + "/A/app", createBody: `{"properties":{"TTL":300,"ARecords":[{"ipv4Address":"192.0.2.1"}]}}`,
			updateMethod: "PUT", updatePath: az + "/A/app", updateBody: `{"properties":{"TTL":300,"metadata":{"owner":"ops"},"ARecords":[{"ipv4Address":"192.0.2.2"}]}}`},
	}
}
func sameJSON(t *testing.T, got, want string) {
	t.Helper()
	var a, b any
	if json.Unmarshal([]byte(got), &a) != nil || json.Unmarshal([]byte(want), &b) != nil || !reflect.DeepEqual(a, b) {
		t.Errorf("body %s, want %s", got, want)
	}
}

// addressPlan and addressApply plan and apply an address entry, as cloud dns
// does.
func addressPlan(t *testing.T, c *Client, s Spec) (Plan, error) {
	t.Helper()
	w, err := s.AddressWant(s.Address)
	if err != nil {
		return Plan{}, err
	}
	return c.Plan(t.Context(), s, []Want{w}, nil)
}
func addressApply(t *testing.T, c *Client, s Spec, review string) (Plan, error) {
	t.Helper()
	w, err := s.AddressWant(s.Address)
	if err != nil {
		return Plan{}, err
	}
	return c.Apply(t.Context(), s, []Want{w}, nil, review)
}
func exerciseChanges(t *testing.T, c *Client, s Spec, writes *int) {
	t.Helper()
	for i, to := range []string{"192.0.2.1", "192.0.2.2"} {
		s.Address = to
		if i == 1 {
			if _, err := addressPlan(t, c, s); err == nil {
				t.Fatal("could repoint an existing record without replace")
			}
			s.Replace = []string{"192.0.2.1"}
		}
		p, err := addressPlan(t, c, s)
		if err != nil || p.Review == "" {
			t.Fatalf("plan %+v %v", p, err)
		}
		if _, err := addressApply(t, c, s, "stale"); err == nil || *writes != i {
			t.Fatalf("stale review allowed: %v", err)
		}
		if _, err := addressApply(t, c, s, p.Review); err != nil {
			t.Fatal(err)
		}
		again, err := addressApply(t, c, s, p.Review)
		if err != nil || !again.Matches() || *writes != i+1 {
			t.Fatalf("retry %+v writes=%d err=%v", again, *writes, err)
		}
	}
}
func TestDNSProviderWireContracts(t *testing.T) {
	for _, f := range wireFixtures() {
		t.Run(f.spec.Provider, func(t *testing.T) {
			t.Setenv("VERCEL_TOKEN", "local-test")
			t.Setenv("CLOUDFLARE_API_TOKEN", "local-test")
			value := ""
			writes := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Host != f.host || r.Header.Get("Authorization") != "Bearer local-test" {
					t.Error("incorrect host or auth")
					w.WriteHeader(401)
					return
				}
				if f.spec.Provider == "vercel" && r.URL.Query().Get("teamId") != "team_acme" {
					t.Error("missing team scope")
				}
				if r.Method == "GET" {
					switch r.URL.Path {
					case f.zonePath:
						fmt.Fprint(w, f.zoneReply)
					case f.listPath:
						if r.URL.Query().Get(f.queryKey) != f.queryValue {
							t.Errorf("wrong list query %s", r.URL.RawQuery)
						}
						fmt.Fprint(w, f.list(value))
					default:
						t.Errorf("unexpected GET %s", r.URL)
						w.WriteHeader(404)
					}
					return
				}
				method, path, body, next := f.createMethod, f.createPath, f.createBody, "192.0.2.1"
				if writes > 0 {
					method, path, body, next = f.updateMethod, f.updatePath, f.updateBody, "192.0.2.2"
				}
				if r.Method != method || r.URL.Path != path {
					t.Errorf("write %s %s, want %s %s", r.Method, r.URL.Path, method, path)
				}
				if f.spec.Provider == "azure" {
					if writes == 0 && r.Header.Get("If-None-Match") != "*" || writes == 1 && r.Header.Get("If-Match") != "etag-1" {
						t.Error("missing Azure write precondition")
					}
				}
				raw, _ := io.ReadAll(r.Body)
				sameJSON(t, string(raw), body)
				writes++
				value = next
				fmt.Fprint(w, `{"success":true,"result":{"id":"r1"}}`)
			}))
			defer srv.Close()
			s := f.spec
			s.Zone = "example.com"
			s.Host = "app.example.com"
			s.Address = "192.0.2.1"
			run := func(_ context.Context, tool string, args ...string) (string, error) {
				line := tool + " " + strings.Join(args, " ")
				if line != "gcloud auth print-access-token --quiet" && line != "az account get-access-token --subscription "+sub+" --resource https://management.azure.com/ --query accessToken -o tsv" {
					t.Fatalf("unexpected auth invocation %s", line)
				}
				return "local-test", nil
			}
			c, err := Connect(t.Context(), s, run)
			if err != nil {
				t.Fatal(err)
			}
			local, _ := url.Parse(srv.URL)
			c.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				req := r.Clone(r.Context())
				req.URL.Scheme, req.URL.Host = local.Scheme, local.Host
				return srv.Client().Transport.RoundTrip(req)
			})
			exerciseChanges(t, c, s, &writes)
		})
	}
}
func TestRoute53WireContract(t *testing.T) {
	s := Spec{Provider: "route53", Zone: "example.com", ZoneID: "Z123", Profile: "dns", Host: "*.sandboxes.example.com", Address: "192.0.2.1"}
	value := ""
	writes := 0
	run := func(_ context.Context, name string, a ...string) (string, error) {
		if name != "aws" || a[0] != "route53" || strings.Join(a[len(a)-5:], " ") != "--output json --no-cli-pager --profile dns" {
			t.Fatal("incorrect CLI or auth scope", name, a)
		}
		switch a[1] {
		case "get-hosted-zone":
			if a[2] != "--id" || a[3] != "Z123" {
				t.Fatal(a)
			}
			return `{"HostedZone":{"Name":"example.com."}}`, nil
		case "list-resource-record-sets":
			if strings.Join(a[2:6], " ") != `--hosted-zone-id Z123 --query ResourceRecordSets[?Name=='\052.sandboxes.example.com.']` {
				t.Fatal(a)
			}
			if value == "" {
				return "[]", nil
			}
			return `[{"Name":"\\052.sandboxes.example.com.","Type":"A","TTL":300,"ResourceRecords":[{"Value":` + strconv.Quote(value) + `}]}]`, nil
		case "change-resource-record-sets":
			if a[2] != "--hosted-zone-id" || a[3] != "Z123" || a[4] != "--change-batch" {
				t.Fatal(a)
			}
			const record = `"ResourceRecordSet":{"Name":"*.sandboxes.example.com.","Type":"A","TTL":300,"ResourceRecords":[{"Value":`
			before := ""
			if writes != 0 {
				before = `{"Action":"DELETE",` + record + strconv.Quote(value) + `}]}}` + ","
			}
			value = fmt.Sprintf("192.0.2.%d", writes+1)
			sameJSON(t, a[5], `{"Changes":[`+before+`{"Action":"CREATE",`+record+strconv.Quote(value)+`}]}}]}`)
			writes++
			return `{"ChangeInfo":{"Id":"/change/1","Status":"PENDING"}}`, nil
		}
		t.Fatalf("unexpected AWS command %v", a)
		return "", nil
	}
	c, err := Connect(t.Context(), s, run)
	if err != nil {
		t.Fatal(err)
	}
	exerciseChanges(t, c, s, &writes)
}

// The provider-specific names below are deliberate: Vercel uses "", Azure "@",
// Cloudflare the apex name, and Route 53 and Cloud DNS fully qualified names.
func TestApexWireContracts(t *testing.T) {
	for _, provider := range []string{"cloudflare", "vercel", "route53", "google", "azure"} {
		for _, tc := range []struct{ kind, value string }{{"A", "192.0.2.3"}, {"AAAA", "2001:db8::3"}} {
			t.Run(provider+"/"+tc.kind, func(t *testing.T) {
				s := Spec{Provider: provider, Host: "example.com", Zone: "example.com", Address: tc.value}
				var read []map[string]any
				for _, kind := range []string{"SOA", "NS", "MX", "TXT"} {
					switch provider {
					case "cloudflare":
						read = append(read, map[string]any{"name": "example.com", "type": kind})
					case "vercel":
						read = append(read, map[string]any{"name": "", "type": kind})
					case "route53", "google":
						read = append(read, map[string]any{"name": "example.com.", "type": kind})
					case "azure":
						read = append(read, map[string]any{"name": "@", "type": "Microsoft.Network/dnsZones/" + kind})
					}
				}
				rows, _ := json.Marshal(read)
				var response, wantBody, path string
				switch provider {
				case "cloudflare":
					s.ZoneID = zoneID
					t.Setenv("CLOUDFLARE_API_TOKEN", "test")
					response = `{"success":true,"result_info":{"total_pages":1},"result":` + string(rows) + `}`
					wantBody = fmt.Sprintf(`{"name":"example.com","type":%q,"ttl":300,"content":%q,"proxied":false}`, tc.kind, tc.value)
					path = "/client/v4/zones/" + zoneID + "/dns_records"
				case "vercel":
					s.TeamID = "team_acme"
					t.Setenv("VERCEL_TOKEN", "test")
					response = `{"records":` + string(rows) + `}`
					wantBody = fmt.Sprintf(`{"name":"","type":%q,"ttl":300,"value":%q}`, tc.kind, tc.value)
					path = "/v2/domains/example.com/records"
				case "route53":
					s.ZoneID = "Z1"
					wantBody = fmt.Sprintf(`{"Changes":[{"Action":"CREATE","ResourceRecordSet":{"Name":"example.com.","Type":%q,"TTL":300,"ResourceRecords":[{"Value":%q}]}}]}`, tc.kind, tc.value)
				case "google":
					s.Project, s.ManagedZone = "acme", "test"
					response = `{"rrsets":` + string(rows) + `}`
					wantBody = fmt.Sprintf(`{"additions":[{"name":"example.com.","type":%q,"ttl":300,"rrdatas":[%q]}]}`, tc.kind, tc.value)
					path = "/dns/v1/projects/acme/managedZones/test/changes"
				case "azure":
					s.Subscription, s.ResourceGroup = sub, "r"
					response = `{"value":` + string(rows) + `}`
					ipField := "ipv4Address"
					if tc.kind == "AAAA" {
						ipField = "ipv6Address"
					}
					wantBody = fmt.Sprintf(`{"properties":{"TTL":300,"%sRecords":[{%q:%q}]}}`, tc.kind, ipField, tc.value)
					path = "/subscriptions/" + sub + "/resourceGroups/r/providers/Microsoft.Network/dnsZones/example.com/" + tc.kind + "/@"
				}
				writes := 0
				run := func(_ context.Context, tool string, args ...string) (string, error) {
					if tool == "gcloud" || tool == "az" {
						return "test", nil
					}
					switch args[1] {
					case "get-hosted-zone":
						return `{"HostedZone":{"Name":"example.com."}}`, nil
					case "list-resource-record-sets":
						if args[5] != "ResourceRecordSets[?Name=='example.com.']" {
							t.Fatal(args)
						}
						return string(rows), nil
					case "change-resource-record-sets":
						sameJSON(t, args[5], wantBody)
						writes++
						return `{"ChangeInfo":{"ID":"change"}}`, nil
					}
					t.Fatalf("unexpected invocation %v", args)
					return "", nil
				}
				c, err := Connect(t.Context(), s, run)
				if err != nil {
					t.Fatal(err)
				}
				c.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
					body := response
					switch {
					case r.Method != "GET":
						if r.URL.Path != path {
							t.Errorf("write path %s, want %s", r.URL.Path, path)
						}
						raw, _ := io.ReadAll(r.Body)
						sameJSON(t, string(raw), wantBody)
						writes++
						body = `{"success":true,"result":{"id":"changed"}}`
					case provider == "cloudflare" && strings.HasSuffix(r.URL.Path, zoneID):
						body = `{"success":true,"result":{"name":"example.com"}}`
					case provider == "google" && strings.HasSuffix(r.URL.Path, "/test"):
						body = `{"dnsName":"example.com."}`
					case provider == "cloudflare" && r.URL.Query().Get("name.exact") != "example.com", provider == "google" && r.URL.Query().Get("name") != "example.com.":
						t.Errorf("wrong apex lookup %s", r.URL)
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
				})
				p, err := addressPlan(t, c, s)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = addressApply(t, c, s, p.Review); err != nil || writes != 1 {
					t.Fatalf("writes=%d, err=%v", writes, err)
				}
			})
		}
	}
}
