package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/ecs"
)

// fakeRoute53 is Route 53 as the AWS CLI answers it: hosted zones by ID,
// and their record sets as Route 53 stores them. A DELETE must match a set
// exactly and a CREATE must not replace one, as Route 53 requires.
type fakeRoute53 struct {
	t     *testing.T
	mu    sync.Mutex
	zones map[string]string // ID → name
	// sets are each zone's record sets by owner and type.
	sets   map[string]map[string]map[string]map[string]any
	writes int
}

func newFakeRoute53(t *testing.T, zones map[string]string) *fakeRoute53 {
	sets := map[string]map[string]map[string]map[string]any{}
	for id := range zones {
		sets[id] = map[string]map[string]map[string]any{}
	}
	return &fakeRoute53{t: t, zones: zones, sets: sets}
}

func (r *fakeRoute53) aws(args []string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch args[1] {
	case "get-hosted-zone":
		return fmt.Sprintf(`{"HostedZone":{"Name":%q}}`, r.zones[args[3]]+"."), nil
	case "list-resource-record-sets":
		owner := strings.TrimSuffix(strings.TrimPrefix(args[5], "ResourceRecordSets[?Name=='"), ".']")
		out := []map[string]any{}
		for _, set := range r.sets[args[3]][owner] {
			out = append(out, set)
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	case "change-resource-record-sets":
		var batch struct {
			Changes []struct {
				Action            string
				ResourceRecordSet map[string]any
			}
		}
		if err := json.Unmarshal([]byte(args[5]), &batch); err != nil {
			r.t.Fatal(err)
		}
		zone := r.sets[args[3]]
		for _, c := range batch.Changes {
			set := c.ResourceRecordSet
			owner, kind := strings.TrimSuffix(set["Name"].(string), "."), set["Type"].(string)
			if set["AliasTarget"] != nil {
				kind = "ALIAS"
			}
			have := zone[owner][kind]
			a, _ := json.Marshal(have)
			b, _ := json.Marshal(set)
			switch {
			case c.Action == "DELETE" && string(a) != string(b):
				return "", fmt.Errorf("InvalidChangeBatch: the DELETE does not match %s", a)
			case c.Action == "DELETE":
				delete(zone[owner], kind)
			case have != nil:
				return "", fmt.Errorf("InvalidChangeBatch: %s %s exists", owner, kind)
			default:
				if zone[owner] == nil {
					zone[owner] = map[string]map[string]any{}
				}
				zone[owner][kind] = set
			}
		}
		r.writes++
		return `{"ChangeInfo":{"Id":"/change/1"}}`, nil
	}
	return "", errors.New("unexpected route53 command " + strings.Join(args, " "))
}

// dnsCLI runs cloud dns as a person does, with JSON output.
func dnsCLI(t *testing.T, file string, args ...string) (dnsPlan, string, error) {
	t.Helper()
	original := flagOutput
	t.Cleanup(func() { flagOutput = original })
	var p dnsPlan
	run := func(output string) (string, error) {
		flagOutput = output
		c := cloudDNSCmd()
		var out bytes.Buffer
		c.SetOut(&out)
		c.SetErr(&out)
		c.SetArgs(append(append([]string{}, args...), "-f", file))
		err := c.Execute()
		return out.String(), err
	}
	text, err := run("")
	if err != nil {
		return p, text, err
	}
	out, err := run("json")
	if err == nil {
		err = json.Unmarshal([]byte(out), &p)
	}
	return p, text, err
}

// On ECS a DNS entry naming the stack writes ACM's validation record and
// the CNAME to the stack's load balancer in one review, while apply waits
// for the certificate, and at a zone's apex an alias to the load balancer.
func TestECSDNSEntryWritesTheStacksRecords(t *testing.T) {
	f := ecsSetup(t)
	zones := newFakeRoute53(t, map[string]string{"Z1": "acme.com", "Z2": "notes.acme.com"})
	f.route53 = zones
	dns := "dns:\n  acme: {provider: route53, zoneId: Z1, zone: acme.com, stack: notes}\n  apex: {provider: route53, zoneId: Z2, zone: notes.acme.com, stack: notes}\n"
	file := setup(t, ecsNotesFile(notesChart(t), "")+dns)
	mustCLI(t, "apply", "-f", file)

	// As apply is just after the certificate was requested: the load
	// balancer and the services' configuration are not applied yet, and the
	// certificate's record is known alone.
	f.mu.Lock()
	main, lb := f.main[ecs.StateKey("notes")], f.main[ecs.LoadBalancerKey("notes")]
	delete(f.main, ecs.StateKey("notes"))
	delete(f.main, ecs.LoadBalancerKey("notes"))
	f.mu.Unlock()
	p, text, err := dnsCLI(t, file, "diff", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 1 || p.Changes[0].Host != "_x.notes.acme.com" || p.Changes[0].Type != "CNAME" || p.Changes[0].After != "_y.acm-validations.aws" {
		t.Fatalf("before the load balancer: %+v", p.Changes)
	}
	if !strings.Contains(text, "not written: notes.acme.com: differently apply has not made the stack's load balancer yet") {
		t.Errorf("diff:\n%s", text)
	}

	// As apply waits for the certificate: the load balancer is made, with
	// no listener, so one review writes the validation record and the
	// record to the load balancer.
	f.mu.Lock()
	f.main[ecs.LoadBalancerKey("notes")] = lb
	f.mu.Unlock()
	p, text, err = dnsCLI(t, file, "diff", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 2 || p.Changes[0].Host != "_x.notes.acme.com" || p.Changes[0].Action != "create" ||
		p.Changes[1].Host != "notes.acme.com" || p.Changes[1].Action != "create" || p.Changes[1].Type != "CNAME" ||
		p.Changes[1].After != "acme-prod-notes-1234567890.eu-west-1.elb.amazonaws.com" {
		t.Fatalf("while apply waits: %+v", p.Changes)
	}
	if !strings.Contains(text, "validates notes.acme.com's ACM certificate") || !strings.Contains(text, "ACM issues each certificate once its validation record resolves") ||
		strings.Contains(text, "not written") {
		t.Errorf("diff:\n%s", text)
	}
	// Route 53 takes one change per record.
	if _, _, err := dnsCLI(t, file, "apply", "acme", "--review", p.Review); err != nil || zones.writes != 2 {
		t.Fatalf("apply both records: %v, %d writes", err, zones.writes)
	}
	if p, _, err := dnsCLI(t, file, "diff", "acme"); err != nil || !p.Matches() {
		t.Fatalf("after apply: %+v %v", p, err)
	}
	// The services' configuration, applied once the certificate is issued,
	// changes no record.
	f.mu.Lock()
	f.main[ecs.StateKey("notes")] = main
	f.mu.Unlock()
	if p, _, err := dnsCLI(t, file, "diff", "acme"); err != nil || !p.Matches() {
		t.Fatalf("after the services: %+v %v", p, err)
	}

	// The stack's address is the zone's apex: an alias to the load
	// balancer, by its hosted zone.
	p, _, err = dnsCLI(t, file, "diff", "apex")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 2 || p.Changes[1].Type != "ALIAS" || p.Changes[1].AliasZone != "Z32O12XQLNTSW2" {
		t.Fatalf("apex: %+v", p.Changes)
	}
	if _, _, err := dnsCLI(t, file, "apply", "apex", "--review", p.Review); err != nil {
		t.Fatal(err)
	}
	alias, _ := json.Marshal(zones.sets["Z2"]["notes.acme.com"]["ALIAS"])
	if !strings.Contains(string(alias), `"DNSName":"dualstack.acme-prod-notes-1234567890.eu-west-1.elb.amazonaws.com."`) {
		t.Errorf("the apex alias: %s", alias)
	}
	if len(f.events) == 0 || strings.Contains(strings.Join(f.ran, "\n"), "route53") {
		t.Error("the DNS commands reached the account's own fake")
	}
}

// With a listener the target names, the records point at that listener's
// load balancer, read from AWS.
func TestECSDNSEntryOnAnExistingListener(t *testing.T) {
	f := ecsSetup(t)
	f.cluster = "ACTIVE"
	f.route53 = newFakeRoute53(t, map[string]string{"Z1": "acme.com"})
	listener := "arn:aws:elasticloadbalancing:eu-west-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2"
	file := strings.Replace(ecsNotesFile(notesChart(t), "dns:\n  acme: {provider: route53, zoneId: Z1, zone: acme.com, stack: notes, host: notes.acme.com}\n"), "stacks:\n",
		"    existing: {ecsCluster: openwork-prod, listener: \""+listener+"\", listenerPriorities: 1000-1099}\nstacks:\n", 1)
	file = setup(t, file)
	mustCLI(t, "apply", "-f", file)
	p, text, err := dnsCLI(t, file, "diff", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 2 || p.Changes[1].After != "web-1234567890.eu-west-1.elb.amazonaws.com" || !strings.Contains(text, "the load balancer of the listener the target names") {
		t.Fatalf("%+v\n%s", p.Changes, text)
	}
}

// On a cluster a DNS entry naming the stack points each host of the
// release's Ingresses at the address its controller gave it, and leaves
// another release's Ingress alone.
func TestClusterDNSEntryPointsAtTheIngress(t *testing.T) {
	zones := newFakeRoute53(t, map[string]string{"Z1": "acme.com"})
	address := `{"ip":"203.0.113.7"},{"ip":"2001:db8::7"}`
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
			return `{"items":[
				{"metadata":{"name":"notes","annotations":{"meta.helm.sh/release-name":"notes"}},"spec":{"rules":[{"host":"notes.acme.com"},{"host":"api.notes.acme.com"}]},"status":{"loadBalancer":{"ingress":[` + address + `]}}},
				{"metadata":{"name":"other","annotations":{"meta.helm.sh/release-name":"wiki"}},"spec":{"rules":[{"host":"wiki.acme.com"}]},"status":{"loadBalancer":{"ingress":[{"ip":"198.51.100.1"}]}}}]}`, nil
		case strings.HasPrefix(line, "kubectl --context lab --namespace differently-ingress get service"):
			return "LoadBalancer", nil
		}
		return "", errors.New("unexpected " + line)
	}
	file := setup(t, "version: 2\nstacks:\n  notes:\n    context: lab\n    release: oci://registry.example.com/charts/notes\n    version: 1.4.2\n    inputs: {address: notes.acme.com}\n"+
		"dns:\n  acme: {provider: route53, zoneId: Z1, zone: acme.com, stack: notes}\n")
	p, text, err := dnsCLI(t, file, "diff", "acme")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range p.Changes {
		got = append(got, c.Action+" "+c.Host+" "+c.Type+" "+c.After)
	}
	want := "create notes.acme.com A 203.0.113.7,create notes.acme.com AAAA 2001:db8::7,create api.notes.acme.com A 203.0.113.7,create api.notes.acme.com AAAA 2001:db8::7"
	if strings.Join(got, ",") != want || strings.Contains(text, "wiki") {
		t.Fatalf("%s\n%s", strings.Join(got, ","), text)
	}
	if _, _, err := dnsCLI(t, file, "apply", "acme", "--review", p.Review); err != nil || zones.writes != 4 {
		t.Fatalf("%v, %d writes", err, zones.writes)
	}
	// The controller has given no address yet.
	address = ""
	_, text, err = dnsCLI(t, file, "diff", "acme")
	if err != nil || !strings.Contains(text, "not written: notes.acme.com: the ingress controller has given Ingress notes no address yet") {
		t.Fatalf("%v\n%s", err, text)
	}

	// The stack is taken down by hand: its Ingress is gone, and the
	// records the entry wrote stay, pointing at the address it had.
	ingresses := toolRun
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "kubectl" && strings.Contains(strings.Join(args, " "), "get ingress") {
			return `{"items":[{"metadata":{"name":"other","annotations":{"meta.helm.sh/release-name":"wiki"}},"spec":{"rules":[{"host":"wiki.acme.com"}]}}]}`, nil
		}
		return ingresses(ctx, name, args...)
	}
	_, _, err = dnsCLI(t, file, "diff", "acme")
	if err == nil || !strings.Contains(err.Error(), "stack notes has no Ingress") ||
		!strings.Contains(err.Error(), "If cloud dns apply wrote records for DNS entry acme before, they still point at the address stack notes had") ||
		!strings.Contains(err.Error(), "remove them in zone acme.com with the Route 53 console or a DELETE change with aws route53 change-resource-record-sets") {
		t.Fatalf("a stack taken down: %v", err)
	}
	if zones.writes != 4 || zones.sets["Z1"]["notes.acme.com"]["A"] == nil {
		t.Errorf("the records of a stack taken down were changed: %d writes", zones.writes)
	}
	// A cluster kubectl cannot reach says nothing of the records.
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "kubectl" && strings.Contains(strings.Join(args, " "), "get ingress") {
			return "", errors.New("Unable to connect to the server")
		}
		return ingresses(ctx, name, args...)
	}
	if _, _, err = dnsCLI(t, file, "diff", "acme"); err == nil || strings.Contains(err.Error(), "still point at") {
		t.Fatalf("an unreachable cluster: %v", err)
	}
}

// A stack that moves between platforms leaves the records of each DNS entry
// naming it pointing at the old deployment: diff and apply say which entry,
// and how its records are repointed. An entry for another name is not
// mentioned, and an update in place says nothing of DNS.
func TestAMoveNamesTheDNSEntriesToRepoint(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	ecs := newFakePlatform(platform.ECS)
	withPlatform(t, ecs)
	ecs.stacks["notes"] = &fakeStack{version: "1.4.2", down: map[string]bool{}}
	dns := "dns:\n  acme: {provider: route53, zoneId: Z1, zone: acme.com, stack: notes}\n" +
		"  www: {provider: route53, zoneId: Z1, zone: acme.com, host: www.acme.com, address: 192.0.2.1}\n"
	file := setup(t, awsStack(notesChart(t), "    runsOn: cluster\n"+dns))
	want := "    dns: DNS entry acme names this stack, so the records cloud dns apply wrote for it point at the deployment on Amazon ECS on AWS Fargate. " +
		"After this apply, differently cloud dns diff acme names each one to repoint, with its current value for the entry's replace list"
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, want) || strings.Contains(out, "DNS entry www") {
		t.Errorf("diff of a move:\n%s", out)
	}
	if !strings.Contains(out, "an address its platform may give to someone else") {
		t.Errorf("diff does not say why the records matter:\n%s", out)
	}
	if out := mustCLI(t, "apply", "-f", file, "--accept-downtime"); !strings.Contains(out, want) || f.upgrades != 1 {
		t.Errorf("apply of a move, %d upgrades:\n%s", f.upgrades, out)
	}
	// Installed on the cluster now: the next change is an update in place.
	file = setup(t, awsStack(newerNotes(t, "1.5.0", ""), "    runsOn: cluster\n"+dns))
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "1.5.0") || strings.Contains(out, "dns:") {
		t.Errorf("an update in place mentions DNS:\n%s", out)
	}
}

// withRoute53 sends the AWS CLI's Route 53 commands to zones and every
// other command to the fake already in place.
func withRoute53(t *testing.T, zones *fakeRoute53) {
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "aws" && len(args) > 0 && args[0] == "route53" {
			return zones.aws(args)
		}
		return old(ctx, name, args...)
	}
}

// On Cloud Run apply records the stack's hosts and the load balancer's
// address, and a DNS entry naming the stack points each host there. A
// stack whose record holds no host says how to record them.
func TestCloudRunDNSEntryPointsAtTheLoadBalancer(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	zones := newFakeRoute53(t, map[string]string{"Z1": "acme.com"})
	withRoute53(t, zones)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	file := setup(t, cloudRunFile(notesChart(t))+"dns:\n  acme: {provider: route53, zoneId: Z1, zone: acme.com, stack: notes}\n")
	mustCLI(t, "apply", "-f", file)

	var rec cloudRunRecord
	if err := json.Unmarshal([]byte(g.record), &rec); err != nil || strings.Join(rec.Hosts, ",") != "notes.acme.com" || rec.Address != "203.0.113.7" {
		t.Fatalf("record: %+v %v", rec, err)
	}
	p, text, err := dnsCLI(t, file, "diff", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 1 || p.Changes[0].Host != "notes.acme.com" || p.Changes[0].Type != "A" || p.Changes[0].After != "203.0.113.7" {
		t.Fatalf("%+v", p.Changes)
	}
	if !strings.Contains(text, "Google issues the load balancer's managed certificate") {
		t.Errorf("diff does not say what follows:\n%s", text)
	}
	if _, _, err := dnsCLI(t, file, "apply", "acme", "--review", p.Review); err != nil || zones.writes != 1 {
		t.Fatalf("%v, %d writes", err, zones.writes)
	}
	if p, _, err := dnsCLI(t, file, "diff", "acme"); err != nil || !p.Matches() {
		t.Fatalf("after apply: %+v %v", p, err)
	}

	g.mu.Lock()
	g.record = strings.Replace(g.record, `"hosts":["notes.acme.com"]`, `"hosts":null`, 1)
	g.mu.Unlock()
	_, _, err = dnsCLI(t, file, "diff", "acme")
	if err == nil || !strings.Contains(err.Error(), "the next differently apply that changes it records them") ||
		!strings.Contains(err.Error(), "they still point at the address stack notes had, which its platform may give to someone else. Differently never deletes a record") {
		t.Fatalf("a record without hosts: %v", err)
	}
	if zones.writes != 1 {
		t.Errorf("%d writes", zones.writes)
	}
}

// On Container Apps apply records each host and the app it reaches, and a
// DNS entry naming the stack writes the asuid TXT record with the app's
// verification ID and the CNAME to the app.
func TestContainerAppsDNSEntryWritesTheVerificationAndTheCNAME(t *testing.T) {
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	zones := newFakeRoute53(t, map[string]string{"Z1": "acme.com"})
	withRoute53(t, zones)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+notesChart(t)+"\n"+
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"+
		"dns:\n  acme: {provider: route53, zoneId: Z1, zone: acme.com, stack: notes}\n")

	// Before the stack is applied there is nothing to point at, and the
	// diff cannot tell a stack not applied yet from one taken down.
	if _, _, err := dnsCLI(t, file, "diff", "acme"); err == nil || !strings.Contains(err.Error(), "If cloud dns apply wrote records for DNS entry acme before") {
		t.Fatalf("a DNS entry for a stack not yet applied: %v", err)
	}
	mustCLI(t, "apply", "-f", file)
	p, text, err := dnsCLI(t, file, "diff", "acme")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ch := range p.Changes {
		got = append(got, ch.Action+" "+ch.Host+" "+ch.Type+" "+ch.After)
	}
	if want := "create asuid.notes.acme.com TXT VERIFY,create notes.acme.com CNAME notes-web.example.azurecontainerapps.io"; strings.Join(got, ",") != want {
		t.Fatalf("records:\n%s", strings.Join(got, "\n"))
	}
	if !strings.Contains(text, "the verification ID Azure checks before it adds the host") || !strings.Contains(text, "differently apply adds each host to its app") {
		t.Errorf("diff:\n%s", text)
	}
	if _, _, err := dnsCLI(t, file, "apply", "acme", "--review", p.Review); err != nil || zones.writes != 2 {
		t.Fatalf("%v, %d writes", err, zones.writes)
	}
	txt, _ := json.Marshal(zones.sets["Z1"]["asuid.notes.acme.com"]["TXT"])
	if !strings.Contains(string(txt), `"Value":"\"VERIFY\""`) {
		t.Errorf("Route 53 holds the TXT record as %s", txt)
	}
	if p, _, err := dnsCLI(t, file, "diff", "acme"); err != nil || !p.Matches() {
		t.Fatalf("after apply: %+v %v", p, err)
	}
}
