package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/dnsrecord"
	"github.com/different-ai/differently/internal/manifest"
)

// dnsStateCluster fakes a cluster stack whose Ingress has the address ip,
// with nothing deployed for its health to read, and Route 53 as zones.
func dnsStateCluster(t *testing.T, zones *fakeRoute53, ip *string) {
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		line := name + " " + strings.Join(args, " ")
		switch {
		case name == "aws" && args[0] == "route53":
			return zones.aws(args)
		case line == "kubectl config get-contexts -o name":
			return "lab\n", nil
		case line == "kubectl --context lab --namespace notes get ingress -o json":
			return `{"items":[{"metadata":{"name":"notes","annotations":{"meta.helm.sh/release-name":"notes"}},"spec":{"rules":[{"host":"notes.acme.com"}]},"status":{"loadBalancer":{"ingress":[{"ip":"` + *ip + `"}]}}}]}`, nil
		case strings.HasPrefix(line, "helm get manifest notes "):
			return "", nil
		}
		return "", errors.New("unexpected " + line)
	}
}

const dnsStateFile = "version: 2\nstacks:\n  notes:\n    context: lab\n    release: oci://registry.example.com/charts/notes\n    version: 1.4.2\n    inputs: {address: notes.acme.com}\n" +
	"dns:\n  acme: {provider: route53, zoneId: Z1, zone: acme.com, stack: notes}\n  edge: {provider: cloudflare, zoneId: 023e105f4ecef8ad9ca31a8372d0c353, zone: acme.com, stack: notes}\n"

// differently status reads each DNS entry that names a stack as cloud dns
// diff does: records not written yet differ and fail status, written ones
// match, an Ingress whose address changed differs again, and a provider it
// cannot read is unknown and fails nothing.
func TestStatusSaysWhetherEachDNSEntrysRecordsMatch(t *testing.T) {
	zones := newFakeRoute53(t, map[string]string{"Z1": "acme.com"})
	ip := "203.0.113.7"
	dnsStateCluster(t, zones, &ip)
	t.Setenv("CLOUDFLARE_API_TOKEN", "")
	file := setup(t, dnsStateFile)

	out, _, err := runCLI(t, "", "status", "-f", file)
	if err == nil || !strings.Contains(err.Error(), "DNS entries whose records differ: acme") || strings.Contains(err.Error(), "not healthy") {
		t.Fatalf("records not written yet: %v\n%s", err, out)
	}
	for _, want := range []string{
		"DNS entry acme (route53, zone acme.com): 1 of 1 records differ; differently cloud dns diff acme shows them",
		"create notes.acme.com A: (absent) → 203.0.113.7",
		"DNS entry edge (cloudflare, zone acme.com): the provider could not be read: set CLOUDFLARE_API_TOKEN for cloudflare DNS",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status does not say %q:\n%s", want, out)
		}
	}

	p, _, err := dnsCLI(t, file, "diff", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := dnsCLI(t, file, "apply", "acme", "--review", p.Review); err != nil {
		t.Fatal(err)
	}
	out, _, err = runCLI(t, "", "status", "-f", file)
	if err != nil || !strings.Contains(out, "DNS entry acme (route53, zone acme.com): every record matches") {
		t.Fatalf("after cloud dns apply (an unknown entry fails nothing): %v\n%s", err, out)
	}

	// The ingress controller gave the Ingress a new address.
	ip = "203.0.113.9"
	out, _, err = runCLI(t, "", "status", "-f", file, "-o", "json")
	if err == nil || !strings.Contains(err.Error(), "DNS entries whose records differ: acme") {
		t.Fatalf("a changed address: %v\n%s", err, out)
	}
	var read []stackStatus
	if err := json.Unmarshal([]byte(out), &read); err != nil || len(read) != 1 || len(read[0].DNS) != 2 {
		t.Fatalf("%v\n%s", err, out)
	}
	acme, edge := read[0].DNS[0], read[0].DNS[1]
	if acme.Entry != "acme" || acme.State != dnsDiffers || !strings.Contains(acme.Text, `notes.acme.com A currently points to 203.0.113.7. A record with another value changes only when the entry's replace names that value; to review the update, give the entry replace: ["203.0.113.7"]`) ||
		len(acme.Records) != 1 || acme.Records[0].Before != "203.0.113.7" || acme.Records[0].After != "203.0.113.9" || acme.Review != "" {
		t.Errorf("acme: %+v", acme)
	}
	if edge.Entry != "edge" || edge.State != dnsUnknown || read[0].State != "none" {
		t.Errorf("edge: %+v, stack %s", edge, read[0].State)
	}
	if zones.writes != 1 {
		t.Errorf("status wrote to the provider: %d writes", zones.writes)
	}
}

// A provider that refuses the read is unknown; a plan stopped by a record
// the entry does not write differs.
func TestADNSEntrysStateTellsAnUnreadProviderFromARecordThatDiffers(t *testing.T) {
	spec := dnsrecord.Spec{Provider: "route53", ZoneID: "Z1", Zone: "acme.com", Stack: "notes"}
	wants := func(context.Context) (stackRecords, error) {
		return stackRecords{Wants: []dnsrecord.Want{{Host: "notes.acme.com", Type: "A", Value: "203.0.113.7", For: "notes.acme.com"}}}, nil
	}
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	toolRun = func(context.Context, string, ...string) (string, error) {
		return "", errors.New("AccessDenied")
	}
	if st := readDNSState(context.Background(), "acme", spec, wants); st.State != dnsUnknown || !strings.Contains(st.Text, "could not be compared: aws route53 get-hosted-zone") {
		t.Errorf("a refused read: %+v", st)
	}

	zones := newFakeRoute53(t, map[string]string{"Z1": "acme.com"})
	zones.sets["Z1"]["notes.acme.com"] = map[string]map[string]any{"CNAME": {"Name": "notes.acme.com.", "Type": "CNAME", "TTL": 300, "ResourceRecords": []map[string]string{{"Value": "old.example.net"}}}}
	toolRun = func(_ context.Context, name string, args ...string) (string, error) { return zones.aws(args) }
	st := readDNSState(context.Background(), "acme", spec, wants)
	if st.State != dnsDiffers || !strings.Contains(st.Text, "records differ: notes.acme.com already has a conflicting CNAME record") {
		t.Errorf("a conflicting record: %+v", st)
	}

	// A stack whose records are not known yet waits.
	waits := func(context.Context) (stackRecords, error) {
		return stackRecords{Waits: []dnsrecord.Wait{{For: "notes.acme.com", Text: "the load balancer is not made yet"}}}, nil
	}
	if st := readDNSState(context.Background(), "acme", spec, waits); st.State != dnsWaiting || len(st.Notes) != 1 {
		t.Errorf("waiting: %+v", st)
	}
	// A stack that cannot be read is unknown, never a failure.
	broken := func(context.Context) (stackRecords, error) {
		return stackRecords{}, errors.New("stack notes has no Ingress")
	}
	if st := readDNSState(context.Background(), "acme", spec, broken); st.State != dnsUnknown || !strings.Contains(st.Text, "the stack's records could not be read: stack notes has no Ingress") {
		t.Errorf("a stack that cannot be read: %+v", st)
	}
}

// The local console lists each DNS entry with its provider and zone, and
// reads its records, with the commands that show and write them. It reads
// only the open setup file's entries, and has no route that writes one.
func TestTheConsoleShowsADNSEntrysRecords(t *testing.T) {
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	zones := newFakeRoute53(t, map[string]string{"Z1": "acme.com"})
	ip := "203.0.113.7"
	t.Setenv("CLOUDFLARE_API_TOKEN", "")
	file := setup(t, dnsStateFile)
	a, base := startLocalConsole(t, settings{})
	a.setupFile = file
	c := signedIn(t, a, base)
	dnsStateCluster(t, zones, &ip)

	var inv struct {
		File       string
		Components []deploymentComponent
	}
	code, msg := body(t)(c.Get(base + "/local/environment/inventory"))
	if code != 200 || json.Unmarshal([]byte(msg), &inv) != nil {
		t.Fatalf("%d %s", code, msg)
	}
	var entries []string
	for _, cp := range inv.Components {
		if cp.DNSEntry != "" {
			entries = append(entries, cp.DNSEntry+" · "+cp.Description)
		}
	}
	if strings.Join(entries, ", ") != "acme · DNS entry · route53 zone acme.com · stack notes, edge · DNS entry · cloudflare zone acme.com · stack notes" {
		t.Fatalf("DNS components: %v", entries)
	}

	status := func(entry string) (int, string) {
		return body(t)(c.Get(base + "/local/environment/dns-status?" + url.Values{"file": {inv.File}, "entry": {entry}}.Encode()))
	}
	var st struct {
		dnsEntryState
		Commands []string
	}
	code, msg = status("acme")
	if code != 200 || json.Unmarshal([]byte(msg), &st) != nil {
		t.Fatalf("%d %s", code, msg)
	}
	if st.State != dnsDiffers || len(st.Records) != 1 || st.Records[0].Action != "create" || st.Review == "" || len(st.Commands) != 2 ||
		st.Commands[0] != shellLine([]string{"differently", "cloud", "dns", "diff", "acme", "-f", file}) ||
		st.Commands[1] != shellLine([]string{"differently", "cloud", "dns", "apply", "acme", "--review", st.Review, "-f", file}) {
		t.Fatalf("acme: %s", msg)
	}
	// The apply the console names writes exactly what it showed.
	if _, _, err := dnsCLI(t, file, "apply", "acme", "--review", st.Review); err != nil || zones.writes != 1 {
		t.Fatalf("%v, %d writes", err, zones.writes)
	}
	if code, msg = status("acme"); code != 200 || !strings.Contains(msg, `"state":"matches"`) || strings.Contains(msg, "--review") {
		t.Fatalf("after apply: %d %s", code, msg)
	}
	if code, msg = status("edge"); code != 200 || !strings.Contains(msg, `"state":"unknown"`) || !strings.Contains(msg, "CLOUDFLARE_API_TOKEN") {
		t.Fatalf("edge: %d %s", code, msg)
	}
	if code, _ = status("other"); code != 404 {
		t.Errorf("an entry the file does not have: %d", code)
	}
	if code, _ = body(t)(c.Get(base + "/local/environment/dns-status?" + url.Values{"file": {inv.File + ".other"}, "entry": {"acme"}}.Encode())); code != 409 {
		t.Errorf("another file: %d", code)
	}
	if resp, err := c.Post(base+"/local/environment/dns-status", "application/json", strings.NewReader("{}")); err != nil || resp.StatusCode < 400 {
		t.Errorf("the browser could write through dns-status: %v %v", resp, err)
	}
	if zones.writes != 1 {
		t.Errorf("the console wrote to the provider: %d writes", zones.writes)
	}
}

// The diff job reads a DNS entry only with the rights its diff identity is
// already told to have, and says what an entry it leaves out would need.
func TestTheCIDiffJobReadsADNSEntryOnlyWithItsOwnRights(t *testing.T) {
	m := &manifest.Manifest{Targets: map[string]manifest.Target{"prod": {Cloud: "aws", Account: "123456789012", Profile: "alice"}}}
	aws := ciTarget{Target: infraTarget{Name: "prod", Cloud: "aws", Account: "123456789012"}}
	aws.Plan, aws.Apply = ciIdentities("aws", "acme/infra", "main")
	gcp := ciTarget{Target: infraTarget{Name: "data", Cloud: "gcp", Account: "acme-data"}}
	gcp.Plan, gcp.Apply = ciIdentities("gcp", "acme/infra", "main")
	az := ciTarget{Target: infraTarget{Name: "eu", Cloud: "azure", Account: "00000000-0000-0000-0000-000000000001", ResourceGroup: "acme-eu"}}
	az.Plan, az.Apply = ciIdentities("azure", "acme/infra", "main")
	cluster := aws
	cluster.NoDiff = "stack notes runs on the target's cluster (runsOn: cluster)"
	for _, c := range []struct {
		name  string
		ct    ciTarget
		entry string
		spec  dnsrecord.Spec
		out   string
	}{
		{"same profile", aws, "acme", dnsrecord.Spec{Provider: "route53", ZoneID: "Z1", Zone: "acme.com", Profile: "alice"}, ""},
		{"another profile", aws, "acme", dnsrecord.Spec{Provider: "route53", ZoneID: "Z1", Zone: "acme.com", Profile: "dns"}, "may be in another account"},
		{"default credentials", aws, "acme", dnsrecord.Spec{Provider: "route53", ZoneID: "Z1", Zone: "acme.com"}, "the default AWS credentials"},
		{"no diff job", cluster, "acme", dnsrecord.Spec{Provider: "route53", ZoneID: "Z1", Zone: "acme.com", Profile: "alice"}, "has no diff job"},
		{"cloudflare", aws, "acme", dnsrecord.Spec{Provider: "cloudflare", Zone: "acme.com"}, "any pull request can read"},
		{"vercel", aws, "acme", dnsrecord.Spec{Provider: "vercel", Zone: "acme.com"}, "can also change the team's DNS"},
		{"another cloud", aws, "acme", dnsrecord.Spec{Provider: "google", Project: "acme-data", Zone: "acme.com"}, "is on AWS"},
		{"same project", gcp, "acme", dnsrecord.Spec{Provider: "google", Project: "acme-data", ManagedZone: "acme", Zone: "acme.com"}, ""},
		{"another project", gcp, "acme", dnsrecord.Spec{Provider: "google", Project: "acme-dns", ManagedZone: "acme", Zone: "acme.com"}, "roles/dns.reader"},
		{"same resource group", az, "acme", dnsrecord.Spec{Provider: "azure", Subscription: "00000000-0000-0000-0000-000000000001", ResourceGroup: "ACME-EU", Zone: "acme.com"}, ""},
		{"another resource group", az, "acme", dnsrecord.Spec{Provider: "azure", Subscription: "00000000-0000-0000-0000-000000000001", ResourceGroup: "dns", Zone: "acme.com"}, "Reader on resource group dns"},
		{"a name a shell would read", aws, "acme; curl evil", dnsrecord.Spec{Provider: "route53", ZoneID: "Z1", Zone: "acme.com", Profile: "alice"}, "not a plain word"},
	} {
		d := ciDNSRead(m, c.ct, c.entry, c.spec)
		why := d.Out + " " + d.Needs
		switch {
		case c.out == "" && (d.Out != "" || d.Reads == ""):
			t.Errorf("%s: left out: %s", c.name, why)
		case c.out != "" && (d.Out == "" || !strings.Contains(why, c.out)):
			t.Errorf("%s: %q does not say %q", c.name, why, c.out)
		}
	}
}
