package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const ingressClouds = `
version: 1
installation: sandbox-eu
runtime:
  ingress: {email: ops@example.test}
targets:
  - name: gcp
    cloud: gcp
    account: demo-project
    location: us-central1-a
  - name: azure
    cloud: azure
    account: demo-subscription
    location: eastus
`

// The same ingress goes onto every cloud's cluster: one class and one issuer
// name, with only the load balancer's own annotations differing, and a
// second diff reports the address to point DNS at instead of a step.
func TestInfraInstallsTheSameIngressOnEveryCloud(t *testing.T) {
	clouds := newFakeClouds(t)
	f, err := readInfraFile(writeInfra(t, ingressClouds))
	if err != nil {
		t.Fatal(err)
	}
	if f.Runtime.Ingress.Certificates != certificatesLetsEncrypt {
		t.Fatalf("certificates default to letsencrypt: %+v", f.Runtime.Ingress)
	}
	plan, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range plan.Targets {
		if len(target.Actions) != 2 || target.Actions[1].Ingress != target.Context {
			t.Fatalf("a missing cluster gets the ingress after it is created: %+v", target)
		}
		review := strings.Join(target.Actions[1].Commands[1], " ")
		if !strings.Contains(review, "--version "+clusterIngressRelease.Traefik) || !strings.Contains(review, "--repo "+clusterIngressRelease.TraefikRepo) {
			t.Fatalf("the review names the pinned chart: %s", review)
		}
	}
	if err := applyInfra(t.Context(), plan, func(string) {}); err != nil {
		t.Fatal(err)
	}
	again, err := planInfra(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	if again.pending() {
		t.Fatalf("a second diff after apply should be empty: %+v", again)
	}
	for _, target := range again.Targets {
		want := ingressState{Class: "differently", Issuer: "differently", Certificates: "letsencrypt", Email: "ops@example.test", Address: "203.0.113.7", loadBalancer: true,
			Controller: "traefik-" + clusterIngressRelease.Traefik, CertManager: "cert-manager-" + clusterIngressRelease.CertManager}
		if target.Ingress == nil || *target.Ingress != want {
			t.Fatalf("%s: ingress %+v, want %+v", target.Target, target.Ingress, want)
		}
		values := clouds.values[target.Context]
		if !strings.Contains(values, "name: differently") || !strings.Contains(values, "isDefaultClass: false") || !strings.Contains(values, "type: LoadBalancer") {
			t.Fatalf("%s: Traefik values:\n%s", target.Target, values)
		}
		if azure := strings.Contains(values, "port_80_health-probe_protocol"); azure != (target.Cloud == "azure") {
			t.Fatalf("%s: only Azure's load balancer gets Azure's annotations:\n%s", target.Target, values)
		}
	}
	var out bytes.Buffer
	writeInfraPlan(&out, again)
	if !strings.Contains(out.String(), "Point each application's host name at 203.0.113.7 with an A record.") {
		t.Fatalf("diff tells the person where DNS points:\n%s", out.String())
	}

	// Changing where certificates come from is a step again.
	f.Runtime.Ingress = &infraIngress{Certificates: certificatesSelfSigned}
	changed, err := planInfra(t.Context(), f, "gcp")
	if err != nil {
		t.Fatal(err)
	}
	if len(changed.Targets[0].Actions) != 1 || changed.Targets[0].Actions[0].Ingress == "" || changed.Targets[0].Ingress != nil {
		t.Fatalf("a changed issuer is applied again: %+v", changed.Targets[0])
	}
}

// An install that stopped half way, or one made before the pinned chart
// moved, is a step again instead of reading as done.
func TestInfraInstallsIngressAgainWhenAReleaseIsStaleOrFailed(t *testing.T) {
	clouds := newFakeClouds(t)
	f, err := readInfraFile(writeInfra(t, ingressClouds))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planInfra(t.Context(), f, "gcp")
	if err != nil {
		t.Fatal(err)
	}
	if err := applyInfra(t.Context(), plan, func(string) {}); err != nil {
		t.Fatal(err)
	}
	kubeContext := plan.Targets[0].Context
	traefik, certManager := kubeContext+"/"+clusterIngressNamespace+"/traefik", kubeContext+"/"+clusterCertNamespace+"/cert-manager"
	for name, damage := range map[string]func(){
		"an older Traefik chart":     func() { clouds.releases[traefik] = [2]string{"traefik-42.0.0", "deployed"} },
		"a failed Traefik upgrade":   func() { clouds.releases[traefik] = [2]string{"traefik-" + clusterIngressRelease.Traefik, "failed"} },
		"an older cert-manager":      func() { clouds.releases[certManager] = [2]string{"cert-manager-v1.20.0", "deployed"} },
		"cert-manager not installed": func() { delete(clouds.releases, certManager) },
	} {
		damage()
		stale, err := planInfra(t.Context(), f, "gcp")
		if err != nil {
			t.Fatal(err)
		}
		if target := stale.Targets[0]; len(target.Actions) != 1 || target.Actions[0].Ingress != kubeContext || target.Ingress != nil {
			t.Fatalf("%s: the ingress is a step again: %+v", name, target)
		}
		if err := applyInfra(t.Context(), stale, func(string) {}); err != nil {
			t.Fatal(err)
		}
		if again, _ := planInfra(t.Context(), f, "gcp"); again.pending() {
			t.Fatalf("%s: apply repairs it: %+v", name, again.Targets[0])
		}
	}
}

func TestIngressReviewsServiceType(t *testing.T) {
	newFakeClouds(t)
	cmd := []string{"cloud", "ingress", "--context", "fixture", "--certificates", "self-signed"}
	mustCLI(t, append(cmd, "--yes")...)
	read := toolRun
	for _, tc := range []struct {
		name, service, want string
		nodePorts           bool
	}{
		{"missing service", "", "+ Install ingress", false},
		{"cluster IP only", "ClusterIP|", "+ Install ingress", false},
		{"switch to node ports", "LoadBalancer|", "+ Install ingress", true},
		{"switch to load balancer", "NodePort||30080|30443", "+ Install ingress", false},
		{"load balancer awaiting IP", "LoadBalancer|||", "no address yet", false},
		{"dual stack load balancer", "LoadBalancer| 2001:db8::10  203.0.113.20 ||", "203.0.113.20 with an A record", false},
		{"node ports ready", "NodePort||30080|30443", "on every node's ports", true},
		{"allocated ports differ", "NodePort||31735|32002", "+ Install ingress", true},
		{"HTTPS port missing", "NodePort||30080|", "+ Install ingress", true},
		{"web and websecure ports swapped", "NodePort||30443|30080", "+ Install ingress", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
				if name == "kubectl" && strings.Contains(strings.Join(args, " "), "get service "+clusterIngressService) {
					return tc.service, nil
				}
				return read(ctx, name, args...)
			}
			args := cmd
			if tc.nodePorts {
				args = append(args, "--node-ports")
			}
			// Without --yes a plan installs nothing and exits 3.
			got, _, err := runCLI(t, "", args...)
			if planned := strings.HasPrefix(tc.want, "+ "); planned && exitCodeOf(err) != exitNotApplied || !planned && err != nil {
				t.Errorf("review with service %q: %v", tc.service, err)
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("review with service %q: %s", tc.service, got)
			}
		})
	}
}

func TestIngressIPv6DNS(t *testing.T) {
	for _, address := range []string{"2001:db8::10", "2001:db8:0:0:1:0:0:1"} {
		if got := ingressDNS(ingressState{Address: address}); !strings.Contains(got, address+" with an AAAA record") {
			t.Errorf("DNS for %s: %s", address, got)
		}
	}
}

func TestIngressSettings(t *testing.T) {
	for body, want := range map[string]string{
		"ingress: {certificates: acme}":                               "letsencrypt or self-signed",
		"ingress: {certificates: self-signed, email: a@example.test}": "email is for letsencrypt",
		"ingress: {email: \"a@example.test, b@example.test\"}":        "one email address",
		"ingress: {class: nginx}":                                     "unknown field",
	} {
		_, err := readInfraFile(writeInfra(t, strings.Replace(ingressClouds, "ingress: {email: ops@example.test}", body, 1)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want an error with %q", body, err, want)
		}
	}
	if aws := ingressServiceAnnotations("aws"); aws["service.beta.kubernetes.io/aws-load-balancer-type"] != "nlb" {
		t.Errorf("AWS gets a Network Load Balancer: %v", aws)
	}
	if len(ingressServiceAnnotations("gcp")) != 0 {
		t.Error("Google Cloud's load balancer needs no annotations")
	}
	local := ingressControllerValues("", true)
	if local["service"].(map[string]any)["spec"].(map[string]any)["type"] != "NodePort" {
		t.Errorf("--node-ports asks for no load balancer: %v", local["service"])
	}
	if !strings.Contains(ingressDNS(ingressState{Certificates: "letsencrypt", Address: "abc.elb.amazonaws.com"}), "CNAME record") {
		t.Error("a host name address is a CNAME")
	}
	if manifest := string(clusterIssuerManifest(infraIngress{Certificates: certificatesLetsEncrypt})); !strings.Contains(manifest, letsEncryptDirectory) ||
		!strings.Contains(manifest, `"ingressClassName":"differently"`) || strings.Contains(manifest, "email") {
		t.Errorf("Let's Encrypt issuer: %s", manifest)
	}
}

// differently.yaml version 2 carries the same setting, and an empty
// runtime.ingress is enough to ask for it.
func TestIngressInTheSetupFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "differently.yaml")
	body := "version: 2\ninstallation: acme\nruntime:\n  ingress: {}\ntargets:\n  gcp: {cloud: gcp, account: demo-project, location: us-central1-a}\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f, _, err := loadInfra(path, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Runtime.Ingress == nil || f.Runtime.Ingress.Certificates != certificatesLetsEncrypt || f.Runtime.OpenSandbox {
		t.Fatalf("runtime: %+v", f.Runtime)
	}
}

// A failed helm step is reported with helm's reason, its last line, not the
// notice it opens with.
func TestIngressInstallReportsWhyHelmFailed(t *testing.T) {
	old := runInstallCommand
	t.Cleanup(func() { runInstallCommand = old })
	runInstallCommand = func(context.Context, []byte, string, ...string) ([]byte, error) {
		return []byte("Release \"cert-manager\" does not exist. Installing it now.\nError: context deadline exceeded\n"), errors.New("exit status 1")
	}
	err := installIngress(t.Context(), "kind-test", "", true, infraIngress{Certificates: certificatesSelfSigned}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "context deadline exceeded") || strings.Contains(err.Error(), "Installing it now") {
		t.Fatalf("got %v, want helm's last line", err)
	}
	runInstallCommand = func(context.Context, []byte, string, ...string) ([]byte, error) {
		return nil, errors.New("exit status 1")
	}
	if err := installIngress(t.Context(), "kind-test", "", true, infraIngress{Certificates: certificatesSelfSigned}, func(string) {}); err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("with no output the exit status is reported: %v", err)
	}
}

// A fresh cluster has neither resource. Reading a missing optional kind
// through discovery can consume the whole tool deadline.
func TestFreshIngressReviewUsesKnownAPIPaths(t *testing.T) {
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	toolRun = func(_ context.Context, tool string, args ...string) (string, error) {
		call := strings.Join(args, " ")
		if tool != "kubectl" || !strings.Contains(call, "get --raw /apis/") {
			return "", errors.New("unexpected discovery or Helm call: " + call)
		}
		return "", errors.New("Error from server (NotFound): the server could not find the requested resource")
	}
	state, err := readIngress(t.Context(), "local")
	if err != nil || state != (ingressState{}) {
		t.Fatalf("fresh cluster: %+v, %v", state, err)
	}
	toolRun = func(context.Context, string, ...string) (string, error) { return "", errors.New("no answer in 10s") }
	_, err = readIngress(t.Context(), "local")
	if err == nil || !strings.Contains(err.Error(), "IngressClass differently") || !strings.Contains(err.Error(), "10s") {
		t.Fatalf("read failure lost its resource or deadline: %v", err)
	}
}

func TestDNSCLIReviewsTheIngressAddressBeforeApplying(t *testing.T) {
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	host := "2001:db8::a"
	var writes int
	present := false
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		line := strings.Join(args, " ")
		switch {
		case name == "kubectl" && strings.Contains(line, "get service traefik"):
			return "LoadBalancer|" + host + " ||", nil
		case name == "aws" && args[1] == "get-hosted-zone":
			return `{"HostedZone":{"Name":"example.test."}}`, nil
		case name == "aws" && args[1] == "list-resource-record-sets":
			if present {
				return `[{"Name":"example.test.","Type":"AAAA","TTL":300,"ResourceRecords":[{"Value":"2001:db8::a"}]}]`, nil
			}
			return "[]", nil
		case name == "aws" && args[1] == "change-resource-record-sets":
			if !strings.Contains(line, `"Name":"example.test.","Type":"AAAA"`) {
				t.Fatal(line)
			}
			writes++
			present = true
			return `{"ChangeInfo":{"Id":"one"}}`, nil
		}
		return "", errors.New("unexpected DNS command " + line)
	}
	file := writeFile(t, filepath.Join(t.TempDir(), "differently.yaml"), "version: 2\ndns:\n  web: {provider: route53, zoneId: Z1, zone: example.test, host: example.test, ingressContext: test}\n")
	command := func(action string, more ...string) (string, error) {
		c := cloudDNSCmd()
		var out bytes.Buffer
		c.SetOut(&out)
		c.SetErr(&out)
		c.SetArgs(append([]string{action, "web", "-f", file}, more...))
		err := c.Execute()
		return out.String(), err
	}
	original := flagOutput
	flagOutput = "json"
	t.Cleanup(func() { flagOutput = original })
	out, err := command("diff")
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Review  string
		Records []struct{ After string }
	}
	if err := json.Unmarshal([]byte(out), &plan); err != nil || plan.Review == "" || len(plan.Records) != 1 || plan.Records[0].After != host || writes != 0 {
		t.Fatalf("review: %s %v", out, err)
	}
	host = "2001:db8::b"
	if _, err := command("apply", "--review", plan.Review); err == nil || writes != 0 {
		t.Fatal("a changed load balancer address was applied")
	}
	host = "2001:db8::a 192.0.2.1"
	if _, err := command("diff"); err == nil || !strings.Contains(err.Error(), "multiple addresses") {
		t.Fatalf("ambiguous ingress: %v", err)
	}
	host = "2001:db8::a"
	for range 2 {
		if _, err := command("apply", "--review", plan.Review); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 1 {
		t.Fatalf("%d DNS writes", writes)
	}
}

// Installing the ingress on a cloud waits, bounded, for its load balancer's
// address and names it, so apply does not end with "run diff again in a
// minute" (2026-12-10: the first apply on Google Cloud did).
func TestIngressInstallWaitsForTheLoadBalancersAddress(t *testing.T) {
	oldRun, oldTool := runInstallCommand, toolRun
	oldWait, oldPoll, oldSay := ingressAddressWait, ingressAddressPoll, ingressAddressSay
	t.Cleanup(func() {
		runInstallCommand, toolRun = oldRun, oldTool
		ingressAddressWait, ingressAddressPoll, ingressAddressSay = oldWait, oldPoll, oldSay
	})
	runInstallCommand = func(context.Context, []byte, string, ...string) ([]byte, error) { return nil, nil }
	var reads int
	answer := func(n int) (string, error) { return "LoadBalancer|||", nil }
	toolRun = func(_ context.Context, tool string, args ...string) (string, error) {
		if line := strings.Join(args, " "); tool != "kubectl" || !strings.Contains(line, "--context gke-test") || !strings.Contains(line, "get service "+clusterIngressService) {
			return "", errors.New("unexpected read: " + tool + " " + line)
		}
		reads++
		return answer(reads)
	}
	install := func(nodePorts bool) []string {
		reads = 0
		var said []string
		if err := installIngress(t.Context(), "gke-test", "gcp", nodePorts, infraIngress{Certificates: certificatesLetsEncrypt}, func(s string) { said = append(said, s) }); err != nil {
			t.Fatal(err)
		}
		return said
	}
	waited := func(said []string) []string {
		for i, s := range said {
			if strings.HasPrefix(s, "Waiting for the load balancer's address") {
				return said[i:]
			}
		}
		return nil
	}

	// The address comes on the fourth read, and every wait is said.
	ingressAddressWait, ingressAddressPoll, ingressAddressSay = time.Minute, time.Millisecond, 0
	answer = func(n int) (string, error) {
		if n < 4 {
			return "LoadBalancer|||", nil
		}
		return "LoadBalancer|203.0.113.7 ||", nil
	}
	said := waited(install(false))
	if reads != 4 || len(said) != 5 || said[0] != "Waiting for the load balancer's address (at most 1m0s)" ||
		!strings.HasPrefix(said[1], "Still waiting for the load balancer's address (") || said[4] != "The load balancer's address is 203.0.113.7" {
		t.Fatalf("%d reads, said %q", reads, said)
	}

	// An address that does not come ends the wait when it is due, and the
	// install still succeeds: the cloud is still making it.
	ingressAddressWait, ingressAddressSay = 30*time.Millisecond, time.Hour
	answer = func(int) (string, error) { return "LoadBalancer|||", nil }
	start := time.Now()
	said = waited(install(false))
	if time.Since(start) > 10*time.Second || reads < 2 || len(said) != 2 || !strings.HasPrefix(said[1], "The load balancer has no address after 30ms: the cloud is still making it. Run diff again") {
		t.Fatalf("%d reads in %s, said %q", reads, time.Since(start), said)
	}

	// A Service that cannot be read is said with the reason, once the wait
	// is due, and is not a failed install either.
	answer = func(int) (string, error) {
		return "", errors.New("Unable to connect to the server: dial tcp: i/o timeout")
	}
	said = waited(install(false))
	if len(said) != 2 || !strings.Contains(said[1], "Could not read the load balancer's address: ") || !strings.Contains(said[1], "i/o timeout") {
		t.Fatalf("said %q", said)
	}

	// A host name is an address too (AWS), and a cluster on node ports has
	// no load balancer to wait for.
	answer = func(int) (string, error) { return "LoadBalancer| a1b2.elb.us-east-1.amazonaws.com|", nil }
	if said = waited(install(false)); reads != 1 || said[len(said)-1] != "The load balancer's address is a1b2.elb.us-east-1.amazonaws.com" {
		t.Fatalf("%d reads, said %q", reads, said)
	}
	if said = waited(install(true)); reads != 0 || said != nil {
		t.Fatalf("node ports: %d reads, said %q", reads, said)
	}

	// A canceled apply stops waiting at once.
	ingressAddressWait = time.Hour
	answer = func(int) (string, error) { return "LoadBalancer|||", nil }
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var late []string
	if err := installIngress(ctx, "gke-test", "gcp", false, infraIngress{Certificates: certificatesLetsEncrypt}, func(s string) { late = append(late, s) }); err != nil {
		t.Fatal(err)
	}
	if last := late[len(late)-1]; !strings.Contains(last, "Could not read the load balancer's address") || !strings.Contains(last, "context canceled") {
		t.Fatalf("canceled: %q", late)
	}
}

// A dual-stack load balancer lists an IPv6 address too, first or not: the
// IPv4 address is the one every network reaches, and the one a trial
// address carries.
func TestTheLoadBalancersIPv4AddressComesFirst(t *testing.T) {
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	for answer, want := range map[string]string{
		"LoadBalancer|2001:db8::a  203.0.113.7  ||":  "203.0.113.7",
		"LoadBalancer|203.0.113.7  2001:db8::a  ||":  "203.0.113.7",
		"LoadBalancer|2001:db8::a  ||":               "2001:db8::a",
		"LoadBalancer| a1b2.elb.amazonaws.com ||":    "a1b2.elb.amazonaws.com",
		"LoadBalancer|2001:db8::a  198.51.100.2  ||": "198.51.100.2",
	} {
		toolRun = func(context.Context, string, ...string) (string, error) { return answer, nil }
		var s ingressState
		if err := s.readService(t.Context(), "gke-test"); err != nil || s.Address != want {
			t.Errorf("%q: address %q (%v), want %q", answer, s.Address, err, want)
		}
		trial, err := readTrialAddress(t.Context(), "notes", "gke-test")
		if ip, perr := netip.ParseAddr(want); perr == nil && (err != nil || trial.IP != ip) {
			t.Errorf("%q: trial %+v (%v), want %s", answer, trial, err, want)
		}
	}
}
