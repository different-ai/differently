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
	"sync"
	"testing"
)

// fakeZone is one provider's zone, kept in the provider's own wire format:
// the reads parse what the provider would send, and each write is checked
// against what the provider requires (an exact match for a deletion, an
// ETag, a DNS-only Cloudflare record).
type fakeZone struct {
	t        *testing.T
	provider string
	mu       sync.Mutex
	// sets are the zone's record sets by owner and type, each as the
	// provider stores it: a JSON object in its own format.
	sets   map[string]map[string]map[string]any
	writes int
	next   int
}

func newFakeZone(t *testing.T, provider string) *fakeZone {
	return &fakeZone{t: t, provider: provider, sets: map[string]map[string]map[string]any{}}
}

func (z *fakeZone) put(owner, kind string, set map[string]any) {
	if z.sets[owner] == nil {
		z.sets[owner] = map[string]map[string]any{}
	}
	z.sets[owner][kind] = set
}

func (z *fakeZone) at(owner string) []map[string]any {
	var out []map[string]any
	for _, kind := range []string{"A", "AAAA", "CNAME", "ALIAS", "MX", "NS", "SOA", "TXT"} {
		if set, ok := z.sets[owner][kind]; ok {
			out = append(out, set)
		}
	}
	return out
}

func (z *fakeZone) all() []map[string]any {
	var owners []string
	for o := range z.sets {
		owners = append(owners, o)
	}
	var out []map[string]any
	for _, o := range owners {
		out = append(out, z.at(o)...)
	}
	return out
}

// seed puts a record a person made, in the provider's format.
func (z *fakeZone) seed(owner, kind, value string) {
	z.next++
	rel := strings.TrimSuffix(strings.TrimSuffix(owner, "example.com"), ".")
	switch z.provider {
	case "cloudflare":
		z.put(owner, kind, map[string]any{"id": fmt.Sprintf("r%d", z.next), "name": owner, "type": kind, "content": value, "ttl": 300})
	case "vercel":
		z.put(owner, kind, map[string]any{"id": fmt.Sprintf("r%d", z.next), "name": rel, "type": kind, "value": value, "ttl": 300, "creator": "user"})
	case "google":
		z.put(owner, kind, map[string]any{"name": owner + ".", "type": kind, "ttl": 300, "rrdatas": []any{value}})
	case "route53":
		z.put(owner, kind, map[string]any{"Name": owner + ".", "Type": kind, "TTL": 300, "ResourceRecords": []any{map[string]any{"Value": value}}})
	case "azure":
		if rel == "" {
			rel = "@"
		}
		props := map[string]any{"TTL": 300}
		switch kind {
		case "MX":
			props["MXRecords"] = []any{map[string]any{"preference": 10, "exchange": value}}
		case "TXT":
			props["TXTRecords"] = []any{map[string]any{"value": []any{value}}}
		}
		z.put(owner, kind, map[string]any{"name": rel, "type": "Microsoft.Network/dnsZones/" + kind, "etag": fmt.Sprintf("e%d", z.next), "properties": props})
	}
}

func decode(t *testing.T, r io.Reader) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.NewDecoder(r).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func ownerOf(rel string) string {
	if rel == "" || rel == "@" {
		return "example.com"
	}
	return rel + ".example.com"
}

// serve answers the provider's HTTP API.
func (z *fakeZone) serve(w http.ResponseWriter, r *http.Request) {
	z.mu.Lock()
	defer z.mu.Unlock()
	t := z.t
	if r.Header.Get("Authorization") != "Bearer local-test" {
		t.Error("missing token")
		w.WriteHeader(401)
		return
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch z.provider {
	case "cloudflare":
		base := "/client/v4/zones/" + zoneID
		switch {
		case r.Method == "GET" && r.URL.Path == base:
			reply(map[string]any{"success": true, "result": map[string]any{"name": "example.com"}})
		case r.Method == "GET" && r.URL.Path == base+"/dns_records":
			rows := z.at(r.URL.Query().Get("name.exact"))
			reply(map[string]any{"success": true, "result": append([]map[string]any{}, rows...), "result_info": map[string]any{"total_pages": 1}})
		case r.Method == "POST" && r.URL.Path == base+"/dns_records":
			body := decode(t, r.Body)
			if body["proxied"] != false {
				t.Errorf("a new Cloudflare record is not DNS-only: %v", body)
			}
			name, kind := body["name"].(string), body["type"].(string)
			if _, ok := z.sets[name][kind]; ok {
				t.Errorf("created %s %s over an existing record", name, kind)
			}
			z.next++
			body["id"] = fmt.Sprintf("r%d", z.next)
			z.put(name, kind, body)
			z.writes++
			reply(map[string]any{"success": true, "result": map[string]any{"id": body["id"]}})
		case r.Method == "PATCH" && strings.HasPrefix(r.URL.Path, base+"/dns_records/"):
			body := decode(t, r.Body)
			id := strings.TrimPrefix(r.URL.Path, base+"/dns_records/")
			set := z.sets[body["name"].(string)][body["type"].(string)]
			if set == nil || set["id"] != id {
				t.Errorf("patched %s, which is not the record at %v", id, body["name"])
			}
			set["content"] = body["content"]
			z.writes++
			reply(map[string]any{"success": true, "result": map[string]any{"id": id}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	case "vercel":
		if r.URL.Query().Get("teamId") != "team_acme" {
			t.Error("missing team scope")
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/v5/domains/example.com/records":
			reply(map[string]any{"records": append([]map[string]any{}, z.all()...), "pagination": map[string]any{"next": nil}})
		case r.Method == "POST" && r.URL.Path == "/v2/domains/example.com/records":
			body := decode(t, r.Body)
			owner := ownerOf(body["name"].(string))
			kind := body["type"].(string)
			if _, ok := z.sets[owner][kind]; ok {
				t.Errorf("created %s %s over an existing record", owner, kind)
			}
			z.next++
			body["id"], body["creator"] = fmt.Sprintf("r%d", z.next), "user"
			z.put(owner, kind, body)
			z.writes++
			reply(map[string]any{"uid": body["id"]})
		case r.Method == "PATCH" && strings.HasPrefix(r.URL.Path, "/v1/domains/records/"):
			body := decode(t, r.Body)
			id := strings.TrimPrefix(r.URL.Path, "/v1/domains/records/")
			found := false
			for _, set := range z.all() {
				if set["id"] == id {
					set["value"], found = body["value"], true
				}
			}
			if !found {
				t.Errorf("patched the unknown record %s", id)
			}
			z.writes++
			reply(map[string]any{"id": id})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	case "google":
		base := "/dns/v1/projects/acme/managedZones/test"
		switch {
		case r.Method == "GET" && r.URL.Path == base:
			reply(map[string]any{"dnsName": "example.com."})
		case r.Method == "GET" && r.URL.Path == base+"/rrsets":
			reply(map[string]any{"rrsets": append([]map[string]any{}, z.at(strings.TrimSuffix(r.URL.Query().Get("name"), "."))...)})
		case r.Method == "POST" && r.URL.Path == base+"/changes":
			body := decode(t, r.Body)
			for _, d := range asList(body["deletions"]) {
				set := d.(map[string]any)
				have := z.sets[strings.TrimSuffix(set["name"].(string), ".")][set["type"].(string)]
				if !sameSet(have, set) {
					t.Errorf("Cloud DNS refuses a deletion that does not match: %v, have %v", set, have)
				}
			}
			for _, a := range asList(body["additions"]) {
				set := a.(map[string]any)
				owner := strings.TrimSuffix(set["name"].(string), ".")
				if _, ok := z.sets[owner][set["type"].(string)]; ok && len(asList(body["deletions"])) == 0 {
					t.Errorf("added %v over an existing set", set)
				}
				z.put(owner, set["type"].(string), set)
			}
			z.writes++
			reply(map[string]any{"id": "1"})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	case "azure":
		base := "/subscriptions/" + sub + "/resourceGroups/r/providers/Microsoft.Network/dnsZones/example.com"
		if r.URL.Query().Get("api-version") != "2018-05-01" {
			t.Error("missing api-version")
		}
		switch {
		case r.Method == "GET" && r.URL.Path == base+"/all":
			reply(map[string]any{"value": append([]map[string]any{}, z.all()...)})
		case r.Method == "PUT" && strings.HasPrefix(r.URL.Path, base+"/"):
			kind, rel, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, base+"/"), "/")
			owner := ownerOf(rel)
			have := z.sets[owner][kind]
			switch {
			case have == nil && r.Header.Get("If-None-Match") != "*":
				t.Errorf("created %s %s without If-None-Match", owner, kind)
			case have != nil && r.Header.Get("If-Match") != have["etag"]:
				t.Errorf("replaced %s %s without its ETag", owner, kind)
				w.WriteHeader(412)
				return
			}
			body := decode(t, r.Body)
			z.next++
			z.put(owner, kind, map[string]any{"name": rel, "type": "Microsoft.Network/dnsZones/" + kind, "etag": fmt.Sprintf("e%d", z.next), "properties": body["properties"]})
			z.writes++
			reply(map[string]any{})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}
}

func asList(v any) []any { l, _ := v.([]any); return l }

// sameSet compares two record sets as JSON values.
func sameSet(a, b map[string]any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	var x, y any
	_ = json.Unmarshal(ja, &x)
	_ = json.Unmarshal(jb, &y)
	return reflect.DeepEqual(x, y)
}

// aws answers the AWS CLI's Route 53 commands, as JSON.
func (z *fakeZone) aws(_ context.Context, tool string, args ...string) (string, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	t := z.t
	if tool != "aws" || args[0] != "route53" {
		t.Fatalf("unexpected %s %v", tool, args)
	}
	switch args[1] {
	case "get-hosted-zone":
		return `{"HostedZone":{"Name":"example.com."}}`, nil
	case "list-resource-record-sets":
		owner := strings.TrimSuffix(strings.TrimPrefix(args[5], "ResourceRecordSets[?Name=='"), ".']")
		b, _ := json.Marshal(append([]map[string]any{}, z.at(strings.ReplaceAll(owner, `\052`, "*"))...))
		return string(b), nil
	case "change-resource-record-sets":
		var batch struct {
			Changes []struct {
				Action            string
				ResourceRecordSet map[string]any
			}
		}
		if err := json.Unmarshal([]byte(args[5]), &batch); err != nil {
			t.Fatal(err)
		}
		for _, c := range batch.Changes {
			set := c.ResourceRecordSet
			owner := strings.TrimSuffix(set["Name"].(string), ".")
			kind := set["Type"].(string)
			if set["AliasTarget"] != nil {
				kind = "ALIAS"
			}
			have := z.sets[owner][kind]
			switch c.Action {
			case "DELETE":
				if !sameSet(have, set) {
					t.Errorf("Route 53 refuses a DELETE that does not match: %v, have %v", set, have)
				}
				delete(z.sets[owner], kind)
			case "CREATE":
				if have != nil {
					t.Errorf("Route 53 refuses a CREATE over %v", have)
				}
				z.put(owner, kind, set)
			default:
				t.Errorf("unexpected action %s", c.Action)
			}
		}
		z.writes++
		return `{"ChangeInfo":{"Id":"/change/1"}}`, nil
	}
	t.Fatalf("unexpected AWS command %v", args)
	return "", nil
}

func (z *fakeZone) connect(t *testing.T, s Spec) *Client {
	t.Setenv("CLOUDFLARE_API_TOKEN", "local-test")
	t.Setenv("VERCEL_TOKEN", "local-test")
	run := func(ctx context.Context, tool string, args ...string) (string, error) {
		if tool == "gcloud" || tool == "az" {
			return "local-test", nil
		}
		return z.aws(ctx, tool, args...)
	}
	c, err := Connect(t.Context(), s, run)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(z.serve))
	t.Cleanup(srv.Close)
	local, _ := url.Parse(srv.URL)
	c.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		req := r.Clone(r.Context())
		req.URL.Scheme, req.URL.Host = local.Scheme, local.Host
		return srv.Client().Transport.RoundTrip(req)
	})
	return c
}

// value reads a record's value back as the provider stores it.
func (z *fakeZone) value(owner, kind string) string {
	z.mu.Lock()
	defer z.mu.Unlock()
	set := z.sets[owner][kind]
	if set == nil {
		return ""
	}
	switch z.provider {
	case "cloudflare":
		return fmt.Sprint(set["content"])
	case "vercel":
		return fmt.Sprint(set["value"])
	case "google":
		return fmt.Sprint(asList(set["rrdatas"])[0])
	case "route53":
		if a, ok := set["AliasTarget"].(map[string]any); ok {
			return fmt.Sprintf("alias %v %v %v", a["HostedZoneId"], a["DNSName"], a["EvaluateTargetHealth"])
		}
		return fmt.Sprint(asList(set["ResourceRecords"])[0].(map[string]any)["Value"])
	case "azure":
		props := set["properties"].(map[string]any)
		switch kind {
		case "CNAME":
			return fmt.Sprint(props["CNAMERecord"].(map[string]any)["cname"])
		case "TXT":
			return fmt.Sprint(asList(asList(props["TXTRecords"])[0].(map[string]any)["value"])[0])
		case "A":
			return fmt.Sprint(asList(props["ARecords"])[0].(map[string]any)["ipv4Address"])
		}
	}
	return ""
}

// What one stack entry writes on every provider: ACM's validation CNAME,
// Azure's asuid TXT and the CNAME to the load balancer, in one review, then
// a repointed load balancer with replace. A record a person made at the apex
// and beside the stack's names is never touched.
func TestStackEntryOnEveryProvider(t *testing.T) {
	scope := map[string]Spec{
		"cloudflare": {ZoneID: zoneID},
		"vercel":     {TeamID: "team_acme"},
		"google":     {Project: "acme", ManagedZone: "test"},
		"route53":    {ZoneID: "Z1"},
		"azure":      {Subscription: sub, ResourceGroup: "r"},
	}
	stored := map[string][3]string{
		// the validation CNAME, the TXT and the pointer, as each stores them
		"cloudflare": {"_b1.acm-validations.aws", `"0A1B2C3D"`, "lb-2.example.net"},
		"vercel":     {"_b1.acm-validations.aws", "0A1B2C3D", "lb-2.example.net"},
		"google":     {"_b1.acm-validations.aws.", `"0A1B2C3D"`, "lb-2.example.net."},
		"route53":    {"_b1.acm-validations.aws.", `"0A1B2C3D"`, "lb-2.example.net."},
		"azure":      {"_b1.acm-validations.aws", "0A1B2C3D", "lb-2.example.net"},
	}
	for _, provider := range []string{"cloudflare", "vercel", "google", "route53", "azure"} {
		t.Run(provider, func(t *testing.T) {
			z := newFakeZone(t, provider)
			z.seed("example.com", "MX", "mail.example.com")
			z.seed("other.example.com", "TXT", "keep me")
			s := scope[provider]
			s.Provider, s.Zone, s.Stack = provider, "example.com", "notes"
			c := z.connect(t, s)
			wants := func(lb string) []Want {
				return []Want{
					{Host: "_a1.app.example.com.", Type: "CNAME", Value: "_b1.acm-validations.aws.", For: "app.example.com", Why: "validates the certificate"},
					{Host: "asuid.app.example.com", Type: "TXT", Value: "0A1B2C3D", For: "app.example.com"},
					{Host: "app.example.com", Type: "CNAME", Value: lb, For: "app.example.com"},
				}
			}
			ctx := t.Context()
			p, err := c.Plan(ctx, s, wants("lb-1.example.net"), nil)
			if err != nil || len(p.Changes) != 3 || p.Review == "" {
				t.Fatalf("plan %+v %v", p, err)
			}
			if _, err := c.Apply(ctx, s, wants("lb-1.example.net"), nil, "stale"); err == nil || z.writes != 0 {
				t.Fatalf("a stale review wrote: %v", err)
			}
			if _, err := c.Apply(ctx, s, wants("lb-1.example.net"), nil, p.Review); err != nil || z.writes != 3 {
				t.Fatalf("apply: %v, %d writes", err, z.writes)
			}
			again, err := c.Apply(ctx, s, wants("lb-1.example.net"), nil, p.Review)
			if err != nil || !again.Matches() || z.writes != 3 {
				t.Fatalf("retry %+v %v, %d writes", again, err, z.writes)
			}
			// The load balancer moved: the pointer changes only with replace.
			if _, err := c.Plan(ctx, s, wants("lb-2.example.net"), nil); err == nil || !strings.Contains(err.Error(), `replace: ["lb-1.example.net"]`) {
				t.Fatalf("repointed without replace: %v", err)
			}
			s.Replace = []string{"lb-1.example.net"}
			p, err = c.Plan(ctx, s, wants("lb-2.example.net"), nil)
			if err != nil || p.Changes[2].Action != "update" || p.Changes[0].Action != "matches" || p.Changes[1].Action != "matches" {
				t.Fatalf("plan %+v %v", p, err)
			}
			if _, err := c.Apply(ctx, s, wants("lb-2.example.net"), nil, p.Review); err != nil || z.writes != 4 {
				t.Fatalf("update: %v, %d writes", err, z.writes)
			}
			want := stored[provider]
			for i, rec := range [][2]string{{"_a1.app.example.com", "CNAME"}, {"asuid.app.example.com", "TXT"}, {"app.example.com", "CNAME"}} {
				if got := z.value(rec[0], rec[1]); got != want[i] {
					t.Errorf("%s %s is %q, want %q", rec[0], rec[1], got, want[i])
				}
			}
			if z.value("other.example.com", "TXT") == "" || z.sets["example.com"]["MX"] == nil {
				t.Error("a record the entry does not name was touched")
			}
		})
	}
}

// A stack that moved, or whose addresses changed, leaves each record it
// wrote with its old value: the refusal names every one with its value, and
// the replace list it prints, pasted into the entry, reviews them all. A
// record of another type where the new platform needs one is named with its
// value and left for the provider's own tools: nothing is deleted.
func TestRepointAMovedStackOnEveryProvider(t *testing.T) {
	scope := map[string]Spec{
		"cloudflare": {ZoneID: zoneID},
		"vercel":     {TeamID: "team_acme"},
		"google":     {Project: "acme", ManagedZone: "test"},
		"route53":    {ZoneID: "Z1"},
		"azure":      {Subscription: sub, ResourceGroup: "r"},
	}
	records := func(verification, app string) []Want {
		return []Want{
			{Host: "asuid.app.example.com", Type: "TXT", Value: verification, For: "app.example.com"},
			{Host: "app.example.com", Type: "CNAME", Value: app, For: "app.example.com"},
		}
	}
	for _, provider := range []string{"cloudflare", "vercel", "google", "route53", "azure"} {
		t.Run(provider, func(t *testing.T) {
			z := newFakeZone(t, provider)
			s := scope[provider]
			s.Provider, s.Zone, s.Stack = provider, "example.com", "notes"
			c := z.connect(t, s)
			ctx := t.Context()
			before := records("0A1B2C3D", "notes-web.happy.westeurope.azurecontainerapps.io")
			p, err := c.Plan(ctx, s, before, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Apply(ctx, s, before, nil, p.Review); err != nil || z.writes != 2 {
				t.Fatalf("apply: %v, %d writes", err, z.writes)
			}

			moved := records("9F8E7D6C", "notes-web.calm.northeurope.azurecontainerapps.io")
			_, err = c.Plan(ctx, s, moved, nil)
			if err == nil {
				t.Fatal("repointed without replace")
			}
			for _, want := range []string{
				"asuid.app.example.com TXT currently points to 0A1B2C3D",
				"app.example.com CNAME currently points to notes-web.happy.westeurope.azurecontainerapps.io",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %q:\n%v", want, err)
				}
			}
			_, line, ok := strings.Cut(err.Error(), "\n  replace: ")
			if !ok || json.Unmarshal([]byte(line), &s.Replace) != nil {
				t.Fatalf("no replace list to paste:\n%v", err)
			}
			if !reflect.DeepEqual(s.Replace, []string{"0A1B2C3D", "notes-web.happy.westeurope.azurecontainerapps.io"}) {
				t.Fatalf("replace: %q", s.Replace)
			}
			p, err = c.Plan(ctx, s, moved, nil)
			if err != nil || p.Changes[0].Action != "update" || p.Changes[1].Action != "update" {
				t.Fatalf("with the pasted replace: %+v %v", p, err)
			}
			if _, err := c.Apply(ctx, s, moved, nil, p.Review); err != nil || z.writes != 4 {
				t.Fatalf("update: %v, %d writes", err, z.writes)
			}
			if got := z.value("app.example.com", "CNAME"); strings.TrimSuffix(got, ".") != "notes-web.calm.northeurope.azurecontainerapps.io" {
				t.Errorf("the CNAME is %q", got)
			}

			// The stack moves on to a platform that gives an IP address:
			// an A record cannot stand beside the CNAME, which stays.
			s.Replace = nil
			_, err = c.Plan(ctx, s, []Want{{Host: "app.example.com", Type: "A", Value: "203.0.113.7", For: "app.example.com"}}, nil)
			if err == nil || !strings.Contains(err.Error(), "app.example.com already has a conflicting CNAME record, to notes-web.calm.northeurope.azurecontainerapps.io") ||
				!strings.Contains(err.Error(), "remove that record with the provider's own tools") {
				t.Fatalf("an A record over a CNAME: %v", err)
			}
			if z.writes != 4 || z.value("app.example.com", "CNAME") == "" {
				t.Errorf("a conflicting record was changed: %d writes", z.writes)
			}
		})
	}
}

// The zone apex pointed at a load balancer's host name: Route 53's alias by
// the load balancer's dualstack name and hosted zone, Vercel's ALIAS record
// and Cloudflare's flattened CNAME, each beside the apex's MX record.
func TestApexAliasOnEveryProvider(t *testing.T) {
	scope := map[string]Spec{"cloudflare": {ZoneID: zoneID}, "vercel": {TeamID: "team_acme"}, "route53": {ZoneID: "Z1"}}
	stored := map[string][2]string{
		"cloudflare": {"CNAME", "lb-1.eu-west-1.elb.amazonaws.com"},
		"vercel":     {"ALIAS", "lb-1.eu-west-1.elb.amazonaws.com"},
		"route53":    {"ALIAS", "alias Z32O12XQLNTSW2 dualstack.lb-1.eu-west-1.elb.amazonaws.com. false"},
	}
	for _, provider := range []string{"cloudflare", "vercel", "route53"} {
		t.Run(provider, func(t *testing.T) {
			z := newFakeZone(t, provider)
			z.seed("example.com", "MX", "mail.example.com")
			z.seed("example.com", "TXT", "v=spf1 -all")
			s := scope[provider]
			s.Provider, s.Zone, s.Stack = provider, "example.com", "notes"
			c := z.connect(t, s)
			wants := func(lb string) []Want {
				return []Want{{Host: "example.com", Type: "CNAME", Value: lb, AliasZone: "Z32O12XQLNTSW2", For: "example.com"}}
			}
			p, err := c.Plan(t.Context(), s, wants("lb-1.eu-west-1.elb.amazonaws.com"), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Apply(t.Context(), s, wants("lb-1.eu-west-1.elb.amazonaws.com"), nil, p.Review); err != nil {
				t.Fatal(err)
			}
			if got := z.value("example.com", stored[provider][0]); got != stored[provider][1] {
				t.Errorf("apex %s is %q, want %q", stored[provider][0], got, stored[provider][1])
			}
			again, err := c.Plan(t.Context(), s, wants("lb-1.eu-west-1.elb.amazonaws.com"), nil)
			if err != nil || !again.Matches() {
				t.Fatalf("the apex alias does not read back as written: %+v %v", again, err)
			}
			s.Replace = []string{"lb-1.eu-west-1.elb.amazonaws.com"}
			p, err = c.Plan(t.Context(), s, wants("lb-2.eu-west-1.elb.amazonaws.com"), nil)
			if err != nil || p.Changes[0].Action != "update" {
				t.Fatalf("repoint %+v %v", p, err)
			}
			if _, err := c.Apply(t.Context(), s, wants("lb-2.eu-west-1.elb.amazonaws.com"), nil, p.Review); err != nil || z.writes != 2 {
				t.Fatalf("repoint: %v, %d writes", err, z.writes)
			}
			if z.sets["example.com"]["MX"] == nil || z.sets["example.com"]["TXT"] == nil {
				t.Error("the apex's other records were touched")
			}
		})
	}
}

// A Route 53 alias that evaluates target health, or an AAAA alias, is the
// provider's own routing: Differently leaves it.
func TestRoute53RoutedAliasIsLeft(t *testing.T) {
	z := newFakeZone(t, "route53")
	z.put("example.com", "ALIAS", map[string]any{"Name": "example.com.", "Type": "A", "AliasTarget": map[string]any{"HostedZoneId": "Z2", "DNSName": "lb.example.net.", "EvaluateTargetHealth": true}})
	s := Spec{Provider: "route53", ZoneID: "Z1", Zone: "example.com", Stack: "notes", Replace: []string{"lb.example.net"}}
	c := z.connect(t, s)
	_, err := c.Plan(t.Context(), s, []Want{{Host: "example.com", Type: "CNAME", Value: "lb-2.example.net", AliasZone: "Z2", For: "example.com"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "manage it at the provider") {
		t.Fatalf("a routed alias was taken: %v", err)
	}
}

// A write that fails part way says how many records were written, and the
// next plan shows what is left with a new review.
func TestPartialApply(t *testing.T) {
	z := newFakeZone(t, "route53")
	s := Spec{Provider: "route53", ZoneID: "Z1", Zone: "example.com", Stack: "notes"}
	fail := false
	run := func(ctx context.Context, tool string, args ...string) (string, error) {
		if fail && args[1] == "change-resource-record-sets" && z.writes == 1 {
			return "", fmt.Errorf("throttled")
		}
		return z.aws(ctx, tool, args...)
	}
	c, err := Connect(t.Context(), s, run)
	if err != nil {
		t.Fatal(err)
	}
	wants := []Want{
		{Host: "asuid.app.example.com", Type: "TXT", Value: "0A1B", For: "app.example.com"},
		{Host: "app.example.com", Type: "A", Value: "203.0.113.7", For: "app.example.com"},
	}
	p, err := c.Plan(t.Context(), s, wants, nil)
	if err != nil {
		t.Fatal(err)
	}
	fail = true
	if _, err := c.Apply(t.Context(), s, wants, nil, p.Review); err == nil || !strings.Contains(err.Error(), "1 of the entry's records were written") {
		t.Fatalf("partial: %v", err)
	}
	fail = false
	if _, err := c.Apply(t.Context(), s, wants, nil, p.Review); err == nil {
		t.Fatal("the old review still applied after part of it was written")
	}
	left, err := c.Plan(t.Context(), s, wants, nil)
	if err != nil || left.Changes[0].Action != "matches" || left.Changes[1].Action != "create" || left.Review == p.Review {
		t.Fatalf("left %+v %v", left, err)
	}
	if _, err := c.Apply(t.Context(), s, wants, nil, left.Review); err != nil || z.writes != 2 {
		t.Fatalf("%v, %d writes", err, z.writes)
	}
	if got := z.value("asuid.app.example.com", "TXT"); got != strconv.Quote("0A1B") {
		t.Errorf("TXT %s", got)
	}
}
