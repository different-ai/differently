package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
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
	if len(statuses) != 1 || statuses[0].Open == nil {
		t.Fatalf("status has no open: %s", out)
	}
	next := statuses[0].Open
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
	// Status says what is deployed, the old name, and that it moved.
	open := func() *stackNext {
		t.Helper()
		out, _, _ := runCLI(t, "", "status", "-f", file, "-o", "json")
		var statuses []stackStatus
		if err := json.Unmarshal([]byte(out), &statuses); err != nil || len(statuses) != 1 || statuses[0].Open == nil {
			t.Fatalf("status -o json: %v\n%s", err, out)
		}
		return statuses[0].Open
	}
	next = open()
	if len(next.Addresses) != 1 || next.Addresses[0].Name != "web" || next.Addresses[0].URL != "https://notes.203.0.113.7.sslip.io" ||
		next.Steps[0].URL != "https://notes.203.0.113.7.sslip.io/login" ||
		!strings.Contains(next.Problem, "the cluster's ingress controller has a new address since the stack was deployed, and its trial addresses name the old one: differently apply names them after the new one") {
		t.Errorf("status after the load balancer moved: %+v", next)
	}
	// With no address to read, status still says what is deployed, and why
	// it cannot say more.
	f.balancer = ""
	next = open()
	if len(next.Addresses) != 1 || next.Addresses[0].URL != "https://notes.203.0.113.7.sslip.io" || !next.Addresses[0].First ||
		next.Steps[0].URL != "https://notes.203.0.113.7.sslip.io/login" || !strings.Contains(next.Problem, "its load balancer has no address yet") {
		t.Errorf("status with no load balancer address: %+v", next)
	}
}

// Status reads the hosts the release's Ingresses answer on, not the ones
// the setup file gives now, and says what differs, with any problem of the
// plan.
func TestStatusOpensWhatIsDeployed(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesWithSteps(t), "    profile: evaluation\n    inputs: {address: notes.acme.com}\n"))
	mustCLI(t, "apply", "-f", file)
	open := func(file string) *stackNext {
		t.Helper()
		out, _, _ := runCLI(t, "", "status", "-f", file, "-o", "json")
		var statuses []stackStatus
		if err := json.Unmarshal([]byte(out), &statuses); err != nil || len(statuses) != 1 || statuses[0].Open == nil {
			t.Fatalf("status -o json: %v\n%s", err, out)
		}
		return statuses[0].Open
	}
	if next := open(file); len(next.Addresses) != 1 || next.Addresses[0].URL != "https://notes.acme.com" || next.Problem != "" {
		t.Errorf("as deployed: %+v", next)
	}
	// The setup file moves the stack to another name, not applied yet.
	moved := setup(t, stackFile(notesWithSteps(t), "    profile: evaluation\n    inputs: {address: wiki.acme.com}\n"))
	next := open(moved)
	if len(next.Addresses) != 1 || next.Addresses[0] != (nextAddress{URL: "https://notes.acme.com", State: addressNoAnswer, Text: "no answer yet: no test reaches a real address"}) ||
		!strings.Contains(next.Problem, "address web, wiki.acme.com, not deployed: differently diff shows the change and differently apply makes it") ||
		!strings.Contains(next.Problem, "the stack answers on notes.acme.com, which the setup file does not give it now") {
		t.Errorf("moved in the file: %+v", next)
	}
	// What the plan cannot do is said too.
	broken := setup(t, stackFile(notesWithSteps(t), "    profile: huge\n    inputs: {address: notes.acme.com}\n"))
	if next := open(broken); !strings.Contains(next.Problem, "profile") {
		t.Errorf("a plan's problem: %+v", next)
	}
	// Ingresses kubectl cannot read leave the setup file's addresses, said.
	reads := toolRun
	t.Cleanup(func() { toolRun = reads })
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "kubectl" && strings.Contains(strings.Join(args, " "), "get ingress") {
			return "", errors.New("Unable to connect to the server")
		}
		return reads(ctx, name, args...)
	}
	if next := open(file); len(next.Addresses) != 1 || next.Addresses[0].URL != "https://notes.acme.com" || !strings.Contains(next.Problem, "could not read the Ingresses of stack notes") {
		t.Errorf("unreadable Ingresses: %+v", next)
	}
	_ = f
}

// An address that answers with a certificate this machine does not trust
// says why. A self-signed issuer is how it stays: the address is the one
// to open, with the browser's warning. Otherwise cert-manager may still be
// getting it, and the person's own command shows why it is not there.
func TestAnUntrustedCertificateSaysWhy(t *testing.T) {
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	issuers := map[string]string{
		"differently": `{"metadata":{"name":"differently"},"spec":{"selfSigned":{}}}`,
		"corp-ca":     `{"metadata":{"name":"corp-ca"},"spec":{"selfSigned":{}}}`,
		"acme":        `{"metadata":{"name":"acme"},"spec":{"acme":{"server":"https://acme-v02.api.letsencrypt.org/directory"}}}`,
	}
	var reads int
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		line := strings.Join(args, " ")
		issuer, ok := strings.CutPrefix(line, "--context lab get --raw /apis/cert-manager.io/v1/clusterissuers/")
		if name != "kubectl" || !ok {
			return "", errors.New("unexpected read: " + line)
		}
		reads++
		if b, ok := issuers[issuer]; ok {
			return b, nil
		}
		if issuer == "broken" {
			return "", errors.New("Unable to connect to the server")
		}
		return "", errors.New("Error from server (NotFound): clusterissuers " + issuer)
	}
	at := stackPlace{Stack: "notes", Platform: platform.Cluster, Kube: "lab", Namespace: "notes"}
	explain := func(issuer *string, at stackPlace) []nextAddress {
		t.Helper()
		m := &manifest.Manifest{Stacks: map[string]chart.Stack{"notes": {}}}
		if issuer != nil {
			m.Stacks["notes"] = chart.Stack{Ingress: &chart.StackIngress{Issuer: issuer}}
		}
		addresses := []nextAddress{{Name: "web", State: addressUntrusted}, {Name: "api", State: addressNoAnswer, Text: "no answer yet"}}
		explainUntrusted(t.Context(), m, at, addresses)
		markFirst(addresses)
		return addresses
	}
	name := func(s string) *string { return &s }

	got := explain(nil, at)
	if got[0].State != addressSelfSigned || !got[0].First || got[1].First ||
		got[0].Text != "it answers with a certificate this machine does not trust: ClusterIssuer differently signs its own certificates (runtime.ingress.certificates: self-signed), so a browser warns before it opens the address. For one a browser trusts, give runtime.ingress.certificates: letsencrypt" {
		t.Errorf("self-signed: %+v", got)
	}
	if got := explain(name("corp-ca"), at); got[0].State != addressSelfSigned || strings.Contains(got[0].Text, "runtime.ingress") {
		t.Errorf("a self-signed issuer of the stack's own: %+v", got)
	}
	for _, issuer := range []string{"acme", "missing", "broken"} {
		got := explain(name(issuer), at)
		if got[0].State != addressUntrusted || got[0].First ||
			got[0].Text != "it answers with a certificate this machine does not trust: cert-manager may still be getting it from ClusterIssuer "+issuer+". See why with: kubectl --context lab --namespace notes get certificate -o wide" {
			t.Errorf("%s: %+v", issuer, got)
		}
	}
	if got := explain(name(""), at); got[0].State != addressUntrusted || !strings.Contains(got[0].Text, "asks for no certificate") {
		t.Errorf("no issuer: %+v", got)
	}
	reads = 0
	ecs := stackPlace{Stack: "notes", Platform: platform.ECS}
	if got := explain(nil, ecs); got[0].State != addressUntrusted || got[0].Text != "it answers with a certificate this machine does not trust: the platform may still be issuing it. differently status tries again" || reads != 0 {
		t.Errorf("ECS, %d reads: %+v", reads, got)
	}
	// Nothing untrusted reads nothing.
	addresses := []nextAddress{{Name: "web", State: addressAnswers}}
	explainUntrusted(t.Context(), &manifest.Manifest{}, at, addresses)
	if reads != 0 {
		t.Errorf("%d reads with nothing untrusted", reads)
	}
}

// An address is asked once: a 5xx is not ready, any other answer answers,
// a redirect is not followed, and a certificate this machine does not
// trust is said as such.
func TestAnAddressIsAskedOnce(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/down":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/gateway":
			w.WriteHeader(http.StatusBadGateway)
		case "/missing":
			http.NotFound(w, r)
		case "/moved":
			http.Redirect(w, r, "/down", http.StatusFound)
		}
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the untrusted handshake below
	srv.StartTLS()
	t.Cleanup(srv.Close)
	for path, want := range map[string]string{
		"/":        addressAnswers + " HTTP 200",
		"/missing": addressAnswers + " HTTP 404",
		"/moved":   addressAnswers + " HTTP 302",
		"/down":    addressNotReady + " HTTP 503: what answers behind it is not ready yet. differently status tries again",
		"/gateway": addressNotReady + " HTTP 502: what answers behind it is not ready yet. differently status tries again",
	} {
		if state, text := probeWith(t.Context(), srv.Client(), srv.URL+path); state+" "+text != want {
			t.Errorf("%s: %s %s, want %s", path, state, text, want)
		}
	}
	if state, text := probeWith(t.Context(), &http.Client{}, srv.URL); state != addressUntrusted || text != "it answers with a certificate this machine does not trust" {
		t.Errorf("untrusted: %s %s", state, text)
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

	// The controller's Service is refused. The trial needs only get on
	// that one Service, in a namespace that is not the stack's: that is
	// all a cluster admin is asked for, never a role in the controller's
	// namespace, whether the command reads (diff) or deploys (apply).
	f.balancer, f.serviceRefused = "203.0.113.7", "alice"
	for _, command := range []string{"diff", "apply"} {
		out, _, err := runCLI(t, "", command, "-f", file)
		if command == "apply" && err == nil {
			t.Errorf("apply deployed a stack whose trial address it could not read")
		}
		for _, want := range []string{
			"inputs.address: trial names the stack after the address of the cluster's ingress controller, and Kubernetes user alice may not get services in namespace differently-ingress. It is not the stack's namespace notes, so the commands allow only that: get on services traefik.",
			"kubectl create role differently-get-services-traefik --verb=get --resource=services --resource-name=traefik --namespace=differently-ingress",
			"kubectl create rolebinding differently-alice-get-services-traefik --role=differently-get-services-traefik --user=alice --namespace=differently-ingress",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s with the Service refused lacks %q:\n%s", command, want, out)
			}
		}
		if strings.Contains(out, "--clusterrole=") {
			t.Errorf("%s with the Service refused suggests a built-in role:\n%s", command, out)
		}
	}
	if f.release != nil {
		t.Error("apply deployed the stack")
	}
}

// remove reads no trial address: it plans with the placeholder, so a
// trial stack comes down when its ingress controller is gone.
func TestRemoveReadsNoTrialAddress(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), trialStack))
	mustCLI(t, "apply", "-f", file)
	if f.release == nil {
		t.Fatal("apply did not deploy the trial stack")
	}

	f.balancer = "none"
	f.mu.Lock()
	f.ran = nil
	f.mu.Unlock()
	out := mustCLI(t, "remove", "notes", "-f", file)
	if !strings.Contains(out, "- Helm release notes (notes ") || strings.Contains(out, "INGRESS-ADDRESS") {
		t.Errorf("the plan of a trial stack with no ingress controller:\n%s", out)
	}
	review := reviewValue.FindStringSubmatch(out)
	if review == nil {
		t.Fatalf("no review value:\n%s", out)
	}
	mustCLI(t, "remove", "notes", "-f", file, "--review", review[1])
	if f.release != nil || f.secrets["notes/notes"] != nil {
		t.Error("the release or its Secret is still there")
	}
	for _, line := range f.ran {
		if strings.Contains(line, "get service traefik") {
			t.Errorf("remove read the ingress controller: %s", line)
		}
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

// apply -o json gives what its "Next for stack" lines say in open, by
// stack, and still says the lines on standard error.
func TestApplyJSONSaysWhereToOpenTheStack(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesWithSteps(t), trialStack))

	stackProgress = io.Discard
	out, errOut, err := runCLI(t, "", "apply", "-f", file, "-o", "json")
	if err != nil {
		t.Fatalf("apply -o json: %v\n%s", err, errOut)
	}
	var a applyAnswer
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		t.Fatalf("apply -o json: %v\n%s", err, out)
	}
	n := a.Open["notes"]
	if !a.OK || n == nil || !n.Trial || len(n.Addresses) != 1 || n.Addresses[0].URL != "https://notes.203.0.113.7.sslip.io" || len(n.Steps) != 2 ||
		!strings.HasPrefix(n.Steps[1].Command, "kubectl --context lab --namespace notes get secret notes") {
		t.Errorf("apply -o json open = %+v\n%s", n, out)
	}
	if !strings.Contains(errOut, "Next for stack notes:") {
		t.Errorf("apply -o json does not say the next steps on standard error:\n%s", errOut)
	}
}
