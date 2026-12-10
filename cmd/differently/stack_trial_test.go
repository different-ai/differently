package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// notesWithSteps is the example chart with first-run steps: one that opens
// its address, one that reads a key of its Secret.
func notesWithSteps(t *testing.T) string {
	t.Helper()
	dir := notesChart(t)
	path := filepath.Join(dir, chart.DescriptionFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	steps := "\nfirstRun:\n  - text: Open the notes and sign in.\n    address: web\n    path: /login\n  - text: Sessions are signed with this key.\n    key: SESSION_SECRET\n"
	if err := os.WriteFile(path, append(b, steps...), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const trialStack = "    profile: evaluation\n    inputs: {address: trial}\n"

// A trial address: diff and apply name the stack after the address of the
// cluster's ingress controller under sslip.io, give the certificate to
// the cluster's issuer, say it is for a trial only, and apply ends with
// where to open the stack and the chart's first-run steps, a key read with
// the person's own command and never printed.
func TestATrialAddressNeedsNoDNS(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesWithSteps(t), trialStack))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"trial address: https://notes.203.0.113.7.sslip.io, the address of the cluster's ingress controller (203.0.113.7) under sslip.io",
		"sslip.io is a public DNS service run by a third party: use it for a trial only",
		"give inputs.address a domain you control and a DNS entry that names the stack",
		"values.publicUrl = https://notes.203.0.113.7.sslip.io",
		"values.ingress.annotations.cert-manager.io/cluster-issuer = differently",
		`values.ingress.tls = [{"hosts":["notes.203.0.113.7.sslip.io"],"secretName":"notes-tls"}]`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}

	var said strings.Builder
	stackProgress = &said
	out = mustCLI(t, "apply", "-f", file)
	if !strings.Contains(said.String(), "Reached at 203.0.113.7: the trial addresses notes.203.0.113.7.sslip.io resolve there through sslip.io, with no DNS of your own") {
		t.Errorf("apply does not say the trial address needs no DNS:\n%s", said.String())
	}
	for _, want := range []string{
		"Next for stack notes:",
		"https://notes.203.0.113.7.sslip.io: no answer yet",
		"These are trial addresses under sslip.io, a public DNS service run by a third party: for a trial only.",
		"1. Open the notes and sign in.\n     https://notes.203.0.113.7.sslip.io/login",
		"2. Sessions are signed with this key. Read it with:\n     kubectl --context lab --namespace notes get secret notes -o 'jsonpath={.data.SESSION_SECRET}' | base64 -d",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("apply lacks %q:\n%s", want, out)
		}
	}
	for _, s := range f.secrets {
		for k, v := range s {
			if len(v) > 8 && strings.Contains(out+said.String(), v) {
				t.Errorf("apply printed the value of %s", k)
			}
		}
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply:\n%s", out)
	}

	// Status says the same, and marks the first address that answers.
	probeAddress = func(context.Context, string) (string, string) { return addressAnswers, "HTTP 200" }
	t.Cleanup(func() {
		probeAddress = func(context.Context, string) (string, string) {
			return addressNoAnswer, "no answer yet: no test reaches a real address"
		}
	})
	out, _, _ = runCLI(t, "", "status", "-f", file, "-o", "json")
	var statuses []stackStatus
	if err := json.Unmarshal([]byte(out), &statuses); err != nil {
		t.Fatalf("status -o json: %v\n%s", err, out)
	}
	if len(statuses) != 1 || statuses[0].Next == nil {
		t.Fatalf("status has no next: %s", out)
	}
	next := statuses[0].Next
	if !next.Trial || len(next.Addresses) != 1 || next.Addresses[0] != (nextAddress{Name: "web", URL: "https://notes.203.0.113.7.sslip.io", State: addressAnswers, Text: "HTTP 200", First: true}) {
		t.Errorf("next addresses = %+v", next)
	}
	if len(next.Steps) != 2 || next.Steps[0].URL != "https://notes.203.0.113.7.sslip.io/login" ||
		next.Steps[1].Command != "kubectl --context lab --namespace notes get secret notes -o 'jsonpath={.data.SESSION_SECRET}' | base64 -d" || next.Steps[1].Key != "SESSION_SECRET" {
		t.Errorf("next steps = %+v", next.Steps)
	}
	out, _, _ = runCLI(t, "", "status", "-f", file)
	if !strings.Contains(out, "https://notes.203.0.113.7.sslip.io: HTTP 200  ← open this") {
		t.Errorf("status:\n%s", out)
	}

	// A new load balancer address is a new name, which diff shows.
	f.balancer = "203.0.113.9"
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "notes.203.0.113.9.sslip.io") {
		t.Errorf("diff after the load balancer moved:\n%s", out)
	}
}

// What leaves the ingress controller with no single public address
// blocks the stack, with the reason; an AWS load balancer's host name is
// resolved, and its lowest IPv4 address taken.
func TestATrialAddressNeedsTheIngressAddress(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), trialStack))

	f.balancer = ""
	out, _, _ := runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "inputs.address: trial names the stack after the address of the cluster's ingress controller, and its load balancer has no address yet") {
		t.Errorf("diff with no address yet:\n%s", out)
	}

	f.balancer = "k8s-traefik-0123.elb.us-east-1.amazonaws.com"
	old := trialLookup
	t.Cleanup(func() { trialLookup = old })
	trialLookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host != f.balancer {
			return nil, errors.New("asked for " + host)
		}
		return []netip.Addr{netip.MustParseAddr("2001:db8::5"), netip.MustParseAddr("198.51.100.9"), netip.MustParseAddr("198.51.100.2")}, nil
	}
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "trial address: https://notes.198.51.100.2.sslip.io, the address of the cluster's ingress controller (k8s-traefik-0123.elb.us-east-1.amazonaws.com, 198.51.100.2)") {
		t.Errorf("diff with a load balancer's host name:\n%s", out)
	}

	f.balancer = "203.0.113.7"
	f.nodePorts = true
	out, _, _ = runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "it listens on its nodes' ports 30080 and 30443, with no address of its own (a local cluster)") {
		t.Errorf("diff on a node-port cluster:\n%s", out)
	}
	f.nodePorts = false

	// No controller of Differently's at all.
	f.balancer = "none"
	out, _, _ = runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "has none of Differently's (no Service differently-ingress/traefik of type LoadBalancer). Add runtime.ingress to the setup file and run differently cloud apply") {
		t.Errorf("diff with no ingress controller:\n%s", out)
	}
}

// Off a cluster the way in is the platform's own, and the stack is
// refused before anything is read.
func TestATrialAddressIsRefusedOffACluster(t *testing.T) {
	d := mustDescription(t, "../../examples/stacks/notes/stack.yaml")
	s := chart.Stack{Release: "./notes", Target: "prod", Profile: "small", Inputs: map[string]string{"address": "trial"}}
	for _, on := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
		if problems, _ := stackProblems(d.Plan("notes", s, on), s, t.TempDir()); !strings.Contains(strings.Join(problems, "\n"), "a trial address is the address of a cluster's ingress controller") {
			t.Errorf("%s: %v", on, problems)
		}
	}
}

func mustDescription(t *testing.T, path string) *chart.Description {
	t.Helper()
	d, err := chart.Parse(mustRead(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The command that reads a key is the platform's own, with the names
// Differently gave the stack's secrets there.
func TestASecretKeyIsReadWithThePersonsOwnCommand(t *testing.T) {
	m := &manifest.Manifest{Installation: "acme"}
	for _, tc := range []struct {
		at   stackPlace
		want string
	}{
		{stackPlace{Platform: platform.Cluster, Stack: "openwork", Namespace: "openwork", Kube: "gke_p_us-central1_lab"},
			"kubectl --context gke_p_us-central1_lab --namespace openwork get secret openwork -o 'jsonpath={.data.tls\\.key}' | base64 -d"},
		{stackPlace{Platform: platform.ECS, Stack: "openwork", ECS: &ecsPlace{installation: "acme", target: infraTarget{Name: "prod", Location: "us-east-1", Profile: "work"}}},
			`aws secretsmanager get-secret-value --secret-id differently/acme/prod/openwork --query SecretString --output text --region us-east-1 --profile work | jq -r '.["openwork/tls.key"]'`},
		{stackPlace{Platform: platform.CloudRun, Stack: "openwork", Cloud: &cloudPlace{}},
			"gcloud secrets versions access latest --secret openwork-openwork-tls_key-"},
		{stackPlace{Platform: platform.ContainerApps, Stack: "openwork", ContainerApps: &caFound{target: infraTarget{Name: "prod", Account: "sub"}}},
			"az keyvault secret show --vault-name dfy-"},
	} {
		got := secretReadCommand(m, tc.at, "openwork", "tls.key")
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: %s, want %s", tc.at.Platform, got, tc.want)
		}
	}
}
