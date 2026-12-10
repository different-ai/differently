package chart

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
)

func TestTheTrialAddressCarriesTheIngressAddress(t *testing.T) {
	for ip, want := range map[string]string{
		"203.0.113.7":          "openwork.203.0.113.7.sslip.io",
		"::ffff:203.0.113.7":   "openwork.203.0.113.7.sslip.io",
		"2001:db8::1":          "openwork.2001-db8--1.sslip.io",
		"2001:db8:0:0:1:0:0:1": "openwork.2001-db8--1-0-0-1.sslip.io",
	} {
		if got := TrialBase("openwork", netip.MustParseAddr(ip)); got != want {
			t.Errorf("TrialBase(%s) = %s, want %s", ip, got, want)
		}
	}
	for _, in := range []string{"trial", "Trial", " trial "} {
		if !(Stack{Inputs: map[string]string{AddressInput: in}}).AsksTrial() {
			t.Errorf("%q does not ask for a trial address", in)
		}
	}
	if (Stack{Inputs: map[string]string{AddressInput: "trial.acme.com"}}).AsksTrial() {
		t.Error("a domain asks for a trial address")
	}
}

// Every address gets the trial address, a subdomain in front, and every
// value that takes the address input or an address follows it. The stack's
// own inputs are left as the setup file wrote them.
func TestATrialAddressNamesEveryAddress(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	s := stackFrom(t, strings.Replace(openworkAccept, "address: openwork.acme.com", "address: trial", 1))
	p := d.Plan("openwork", s.WithAddress(TrialBase("openwork", netip.MustParseAddr("203.0.113.7"))), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	if s.Inputs[AddressInput] != "trial" {
		t.Errorf("WithAddress changed the stack's own inputs: %v", s.Inputs)
	}
	for path, want := range map[string]any{
		"config.public.webOrigin": "https://openwork.203.0.113.7.sslip.io",
		"config.public.apiOrigin": "https://api.openwork.203.0.113.7.sslip.io",
		"ingress.web.host":        "openwork.203.0.113.7.sslip.io",
		"ingress.api.host":        "api.openwork.203.0.113.7.sslip.io",
		"ingress.tls":             []any{map[string]any{"secretName": "openwork-tls", "hosts": []any{"api.openwork.203.0.113.7.sslip.io", "openwork.203.0.113.7.sslip.io"}}},
	} {
		if got := value(p, path); !reflect.DeepEqual(got, want) {
			t.Errorf("value %s = %#v, want %#v", path, got, want)
		}
	}
	// The certificate comes from the cluster's own issuer.
	if got, ok := value(p, "ingress.annotations").(map[string]any); !ok || got["cert-manager.io/cluster-issuer"] != DefaultIssuer {
		t.Errorf("ingress.annotations = %#v", value(p, "ingress.annotations"))
	}
	if p.Trial {
		t.Error("a plan with the trial address read says it was not read")
	}
}

// Asked before the ingress controller's address is read, as a page that
// previews the stack asks, the planner names what the address will be, in
// a form no cluster takes as a host, and finds nothing wrong on a cluster.
func TestATrialAddressBeforeItIsRead(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	s := stackFrom(t, strings.Replace(openworkAccept, "address: openwork.acme.com", "address: trial", 1))
	p := d.Plan("openwork", s, platform.Cluster)
	if len(p.Problems) != 0 || !p.Trial {
		t.Fatalf("trial %v, problems %v", p.Trial, p.Problems)
	}
	if got := p.Addresses["api"]; got != "api.openwork.INGRESS-ADDRESS.sslip.io" {
		t.Errorf("api = %s", got)
	}
}

// Only a cluster's ingress controller has an address known before the
// stack deploys and a certificate issuer that needs no record of the
// person's own; elsewhere the planner refuses it, and says why.
func TestATrialAddressIsRefusedWhereItCannotWork(t *testing.T) {
	d := describe(t, "../../examples/stacks/notes/stack.yaml")
	trial := "release: ./notes\ntarget: prod\nprofile: small\ninputs: {address: trial}\n"
	for on, want := range map[platform.Name]string{
		platform.ECS:           "ACM, which waits for a validation record in a DNS zone you control",
		platform.CloudRun:      "its load balancer, whose address the name would carry, is made by the stack's own apply",
		platform.ContainerApps: "an asuid TXT record proves it",
	} {
		got := strings.Join(d.Plan("notes", stackFrom(t, trial), on).Problems, "\n")
		if !strings.Contains(got, "inputs.address: a trial address is the address of a cluster's ingress controller") || !strings.Contains(got, want) {
			t.Errorf("%s: problems lack %q:\n%s", on, want, got)
		}
	}
	own := d.Plan("notes", stackFrom(t, trial+"ingress: {class: nginx}\n"), platform.Cluster)
	if got := strings.Join(own.Problems, "\n"); !strings.Contains(got, "this stack names its own class, nginx") {
		t.Errorf("a stack with its own class: %s", got)
	}
	// Production is not a trial, whatever platform it runs on.
	production := strings.Replace(trial, "profile: small", "profile: production", 1)
	if got := strings.Join(d.Plan("notes", stackFrom(t, production), platform.Cluster).Problems, "\n"); !strings.Contains(got, "inputs.address: a trial address is for a trial, and this stack asks for profile production") {
		t.Errorf("a trial in production: %s", got)
	}
	// The updater in the cluster may not read the ingress controller; one
	// run elsewhere, with apply's access, may.
	auto := trial + "updates: {auto: true}\n"
	if got := strings.Join(d.Plan("notes", stackFrom(t, auto), platform.Cluster).Problems, "\n"); !strings.Contains(got, "the updater in the cluster may not read it") {
		t.Errorf("a trial with the updater in the cluster: %s", got)
	}
	if got := d.Plan("notes", stackFrom(t, trial+"updates: {auto: true, runner: external}\n"), platform.Cluster).Problems; len(got) != 0 {
		t.Errorf("a trial with an external updater: %v", got)
	}
}

func TestTheFirstRunStepsFollowTheStack(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	p := d.Plan("openwork", stackFrom(t, openworkAccept), platform.Cluster)
	want := []FirstRunUse{
		{Text: "Open administrator setup and create the first administrator with the email given as adminEmail.", URL: "https://openwork.acme.com/setup"},
		{Text: "Setup asks for a one-time bootstrap code.", Secret: "openwork", Key: "DEN_INITIAL_ADMIN_BOOTSTRAP_CODE"},
	}
	if !reflect.DeepEqual(p.FirstRun, want) {
		t.Errorf("first run = %#v", p.FirstRun)
	}

	// A part's steps come after the description's, only with the part
	// on, and a step reads a key of the Secret the stack writes for it.
	d.Parts["mail"] = withSteps(d.Parts["mail"], FirstRunStep{Text: "The mail server's password.", Key: "SMTP_PASS"})
	d.Parts["runner"] = withSteps(d.Parts["runner"], FirstRunStep{Text: "The runner's token.", Key: "HEADLESS_API_TOKEN", Secret: "runner"})
	if steps := d.Plan("openwork", stackFrom(t, openworkAccept), platform.Cluster).FirstRun; len(steps) != 2 {
		t.Errorf("parts that are off add steps: %#v", steps)
	}
	on := stackFrom(t, openworkAccept)
	on.Parts = []string{"mail", "runner"}
	for k, v := range map[string]string{"mailHost": "smtp.acme.com", "mailPort": "587", "mailUser": "openwork", "mailFrom": "openwork@acme.com"} {
		on.Inputs[k] = v
	}
	steps := d.Plan("openwork", on, platform.Cluster).FirstRun
	if len(steps) != 4 || steps[2] != (FirstRunUse{Text: "The mail server's password.", Secret: "openwork", Key: "SMTP_PASS"}) ||
		steps[3] != (FirstRunUse{Text: "The runner's token.", Secret: "openwork-runner", Key: "HEADLESS_API_TOKEN"}) {
		t.Errorf("with the parts on: %#v", steps)
	}
	if bad := d.Validate("0.2.0"); len(bad) != 0 {
		t.Fatalf("problems: %v", bad)
	}
}

func withSteps(p Part, steps ...FirstRunStep) Part {
	p.FirstRun = append(p.FirstRun, steps...)
	return p
}

func TestTheFirstRunStepsAreChecked(t *testing.T) {
	const good = `
release: notes
secret:
  value: secret.existingSecret
  keys:
    ADMIN_CODE: {generate: 16-bytes, rotate: never}
secrets:
  worker:
    value: worker.existingSecret
    keys:
      WORKER_TOKEN: {generate: 32-bytes, rotate: restart}
inputs:
  address: {description: Where people open it.}
addresses:
  web: {}
values:
  publicUrl: {address: web}
firstRun:
  - text: Open setup.
    address: web
    path: /setup
  - text: Setup asks for this code.
    key: ADMIN_CODE
  - text: The worker's token.
    key: WORKER_TOKEN
    secret: worker
  - text: Invite your team.
update:
  from: ">=1.0.0"
`
	d, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if bad := d.Validate("1.4.2"); len(bad) != 0 {
		t.Fatalf("a good description has problems: %v", bad)
	}
	for _, tc := range []struct{ name, from, to, says string }{
		{"no text", "  - text: Invite your team.", "  - text: ''", "firstRun[3].text: say the step"},
		{"two lines", "  - text: Invite your team.", `  - text: "Invite\nyour team."`, "firstRun[3].text: write the step on one line"},
		{"too long", "  - text: Invite your team.", "  - text: " + strings.Repeat("x", 201), "keep the step to 200 characters"},
		{"an address nobody gives", "    address: web\n", "    address: admin\n", "firstRun[0].address: there is no address admin"},
		{"a path with no address", "    address: web\n    path: /setup", "    path: /setup", "firstRun[0].path: belongs with address"},
		{"a path that is a URL", "path: /setup", "path: https://evil.example/setup", "firstRun[0].path: write a path on the address"},
		{"an address and a key", "    path: /setup\n", "    path: /setup\n    key: ADMIN_CODE\n", "firstRun[0]: a step opens an address or reads a key, not both"},
		{"a key nobody reads", "    key: ADMIN_CODE", "    key: ADMIN_PASSWORD", "firstRun[1].key: no Secret the chart reads has the key ADMIN_PASSWORD"},
		{"a key of another Secret", "    key: WORKER_TOKEN\n    secret: worker\n", "    key: WORKER_TOKEN\n", "firstRun[2].key: WORKER_TOKEN is a key of secrets.worker; name that Secret with secret"},
		{"a key not in the Secret named", "    key: ADMIN_CODE", "    key: ADMIN_CODE\n    secret: worker", "firstRun[1].key: ADMIN_CODE is not a key of the Secret worker"},
		{"a Secret nobody reads", "    secret: worker", "    secret: runner", "firstRun[2].secret: there is no Secret runner in secrets"},
		{"a Secret with no key", "  - text: Invite your team.", "  - text: Invite your team.\n    secret: worker", "firstRun[3].secret: belongs with key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(good, tc.from) {
				t.Fatalf("the good description has no %q to change", tc.from)
			}
			d, err := Parse([]byte(strings.Replace(good, tc.from, tc.to, 1)))
			if err != nil {
				t.Fatal(err)
			}
			bad := strings.Join(d.Validate("1.4.2"), "\n")
			if !strings.Contains(bad, tc.says) {
				t.Errorf("want a problem saying %q, got:\n%s", tc.says, bad)
			}
		})
	}
	// A field the contract does not know is refused, as everywhere else.
	if _, err := Parse([]byte(strings.Replace(good, "  - text: Invite your team.", "  - text: Invite your team.\n    command: rm -rf /", 1))); err == nil {
		t.Error("a step with a command of its own reads")
	}
}
