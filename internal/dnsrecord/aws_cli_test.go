package dnsrecord

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Run the actual AWS CLI paginator, JMESPath filter and Route 53 XML marshaller
// against loopback. No AWS credentials or hosted zone are needed.
func TestRoute53LocalAWSCLI(t *testing.T) {
	aws, err := exec.LookPath("aws")
	if err != nil {
		t.Skip("AWS CLI v2 is not installed")
	}
	version, err := exec.CommandContext(t.Context(), aws, "--version").Output()
	if err != nil || !strings.Contains(string(version), "aws-cli/2.") {
		t.Skip("requires AWS CLI v2")
	}
	config := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(config, []byte("[default]\nregion = us-east-1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", config)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials"))
	t.Setenv("AWS_PROFILE", "default")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "us-east-1")
	const api = "/2013-04-01/hostedzone/ZTEST"
	const ns = "https://route53.amazonaws.com/doc/2013-04-01/"
	const encodedOwner = `\052.test.example.com.`
	current := "192.0.2.1"
	writes := 0
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		switch {
		case r.Method == "GET" && r.URL.Path == api:
			fmt.Fprintf(w, `<GetHostedZoneResponse xmlns="%s"><HostedZone><Id>/hostedzone/ZTEST</Id><Name>example.com.</Name><CallerReference>cli-fixture</CallerReference></HostedZone></GetHostedZoneResponse>`, ns)
		case r.Method == "GET" && r.URL.Path == api+"/rrset":
			if r.URL.Query().Get("name") == "" {
				fmt.Fprintf(w, `<ListResourceRecordSetsResponse xmlns="%s"><ResourceRecordSets><ResourceRecordSet><Name>keep.example.com.</Name><Type>A</Type><TTL>60</TTL><ResourceRecords><ResourceRecord><Value>192.0.2.8</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></ResourceRecordSets><IsTruncated>true</IsTruncated><NextRecordName>%s</NextRecordName><NextRecordType>A</NextRecordType><MaxItems>1</MaxItems></ListResourceRecordSetsResponse>`, ns, encodedOwner)
				return
			}
			if r.URL.Query().Get("name") != encodedOwner {
				t.Errorf("unexpected pagination %s", r.URL.RawQuery)
			}
			fmt.Fprintf(w, `<ListResourceRecordSetsResponse xmlns="%s"><ResourceRecordSets><ResourceRecordSet><Name>%s</Name><Type>A</Type><TTL>60</TTL><ResourceRecords><ResourceRecord><Value>%s</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></ResourceRecordSets><IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListResourceRecordSetsResponse>`, ns, encodedOwner, current)
		case r.Method == "POST" && r.URL.Path == api+"/rrset/":
			var payload struct {
				Changes []struct {
					Action string
					Set    struct {
						Name, Type string
						TTL        int
						Value      string `xml:"ResourceRecords>ResourceRecord>Value"`
					} `xml:"ResourceRecordSet"`
				} `xml:"ChangeBatch>Changes>Change"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if len(payload.Changes) != 2 {
				t.Errorf("change batch %+v", payload)
				w.WriteHeader(400)
				return
			}
			for i, ch := range payload.Changes {
				action, value := "DELETE", current
				if i == 1 {
					action, value = "CREATE", "192.0.2.2"
				}
				if ch.Action != action || ch.Set.Value != value || ch.Set.Name != "*.test.example.com." || ch.Set.Type != "A" || ch.Set.TTL != 60 {
					t.Errorf("unexpected %s change: %+v", action, ch)
				}
			}
			current = "192.0.2.2"
			writes++
			fmt.Fprintf(w, `<ChangeResourceRecordSetsResponse xmlns="%s"><ChangeInfo><Id>/change/C1</Id><Status>PENDING</Status><SubmittedAt>2026-01-01T00:00:00Z</SubmittedAt></ChangeInfo></ChangeResourceRecordSetsResponse>`, ns)
		default:
			t.Errorf("unexpected Route 53 request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	run := func(ctx context.Context, _ string, args ...string) (string, error) {
		args = append([]string{"--endpoint-url", srv.URL, "--no-sign-request"}, args...)
		out, err := exec.CommandContext(ctx, aws, args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("AWS CLI: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
	s := Spec{Provider: "route53", Zone: "example.com", ZoneID: "ZTEST", Host: "*.test.example.com", Replace: []string{"192.0.2.1"}, Address: "192.0.2.2"}
	c, err := Connect(t.Context(), s, run)
	if err != nil {
		t.Fatal(err)
	}
	p, err := addressPlan(t, c, s)
	if err != nil {
		t.Fatal(err)
	}
	if ch := p.Changes[0]; ch.Action != "update" || ch.Before != "192.0.2.1" || ch.TTL != 60 {
		t.Fatalf("plan %+v", p)
	}
	if _, err = addressApply(t, c, s, p.Review); err != nil {
		t.Fatal(err)
	}
	retry, err := addressApply(t, c, s, p.Review)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || !retry.Matches() || writes != 1 {
		t.Fatalf("retry %+v writes %d: %v", retry, writes, err)
	}
}

// An apex alias and a TXT record through the actual AWS CLI: its JSON-to-XML
// marshaller must take the alias with no TTL and the quoted TXT value.
func TestRoute53LocalAWSCLIAliasAndTXT(t *testing.T) {
	aws, err := exec.LookPath("aws")
	if err != nil {
		t.Skip("AWS CLI v2 is not installed")
	}
	version, err := exec.CommandContext(t.Context(), aws, "--version").Output()
	if err != nil || !strings.Contains(string(version), "aws-cli/2.") {
		t.Skip("requires AWS CLI v2")
	}
	config := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(config, []byte("[default]\nregion = us-east-1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", config)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials"))
	t.Setenv("AWS_PROFILE", "default")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "us-east-1")
	const api = "/2013-04-01/hostedzone/ZTEST"
	const ns = "https://route53.amazonaws.com/doc/2013-04-01/"
	type set struct {
		Name, Type string
		TTL        *int
		Value      string `xml:"ResourceRecords>ResourceRecord>Value"`
		Alias      *struct {
			HostedZoneId, DNSName string
			EvaluateTargetHealth  bool
		} `xml:"AliasTarget"`
	}
	var mu sync.Mutex
	var got []set
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		switch {
		case r.Method == "GET" && r.URL.Path == api:
			fmt.Fprintf(w, `<GetHostedZoneResponse xmlns="%s"><HostedZone><Id>/hostedzone/ZTEST</Id><Name>example.com.</Name><CallerReference>cli-fixture</CallerReference></HostedZone></GetHostedZoneResponse>`, ns)
		case r.Method == "GET" && r.URL.Path == api+"/rrset":
			fmt.Fprintf(w, `<ListResourceRecordSetsResponse xmlns="%s"><ResourceRecordSets></ResourceRecordSets><IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListResourceRecordSetsResponse>`, ns)
		case r.Method == "POST" && r.URL.Path == api+"/rrset/":
			var payload struct {
				Changes []struct {
					Action string
					Set    set `xml:"ResourceRecordSet"`
				} `xml:"ChangeBatch>Changes>Change"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Changes) != 1 || payload.Changes[0].Action != "CREATE" {
				t.Errorf("change batch %+v %v", payload, err)
				w.WriteHeader(400)
				return
			}
			got = append(got, payload.Changes[0].Set)
			fmt.Fprintf(w, `<ChangeResourceRecordSetsResponse xmlns="%s"><ChangeInfo><Id>/change/C1</Id><Status>PENDING</Status><SubmittedAt>2026-01-01T00:00:00Z</SubmittedAt></ChangeInfo></ChangeResourceRecordSetsResponse>`, ns)
		default:
			t.Errorf("unexpected Route 53 request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	run := func(ctx context.Context, _ string, args ...string) (string, error) {
		args = append([]string{"--endpoint-url", srv.URL, "--no-sign-request"}, args...)
		out, err := exec.CommandContext(ctx, aws, args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("AWS CLI: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
	s := Spec{Provider: "route53", Zone: "example.com", ZoneID: "ZTEST", Stack: "notes"}
	c, err := Connect(t.Context(), s, run)
	if err != nil {
		t.Fatal(err)
	}
	wants := []Want{
		{Host: "asuid.example.com", Type: "TXT", Value: "0A1B2C3D", For: "example.com"},
		{Host: "example.com", Type: "CNAME", Value: "lb-1.eu-west-1.elb.amazonaws.com", AliasZone: "Z32O12XQLNTSW2", For: "example.com"},
	}
	p, err := c.Plan(t.Context(), s, wants, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Apply(t.Context(), s, wants, nil, p.Review); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("%d changes", len(got))
	}
	if txt := got[0]; txt.Name != "asuid.example.com." || txt.Type != "TXT" || txt.Value != `"0A1B2C3D"` || txt.TTL == nil || *txt.TTL != 300 {
		t.Errorf("TXT %+v", txt)
	}
	alias := got[1]
	if alias.Name != "example.com." || alias.Type != "A" || alias.TTL != nil || alias.Alias == nil ||
		alias.Alias.HostedZoneId != "Z32O12XQLNTSW2" || alias.Alias.DNSName != "dualstack.lb-1.eu-west-1.elb.amazonaws.com." || alias.Alias.EvaluateTargetHealth {
		t.Errorf("alias %+v %+v", alias, alias.Alias)
	}
}
