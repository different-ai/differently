package chart

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
)

// ingresses is the test chart with two Ingresses: the application's, which
// takes the whole tls list, and the bot part's, whose tls entry the chart
// writes itself from a Secret's name.
const ingresses = "testdata/ingresses"

func ingressesDescription(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ingresses, DescriptionFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A part's own Ingress is described like the application's, and is held
// to the same treatment: annotations and a certificate exactly when the
// description's ingress block names them, and a certificate Secret no
// other Secret of the stack is written as.
func TestAPartsIngressIsDescribedLikeTheApplications(t *testing.T) {
	good := ingressesDescription(t)
	d, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if bad := d.Validate("1.0.0"); len(bad) != 0 {
		t.Fatalf("the test chart's description has problems: %v", bad)
	}
	const (
		topBlock  = "ingress:\n  class: ingress.className\n  annotations: ingress.annotations\n  tls: ingress.tls\n"
		partBlock = "    ingress:\n      class: bot.ingress.className\n      annotations: bot.ingress.annotations\n      tlsSecret: bot.ingress.tlsSecretName\n"
		update    = "update:\n"
	)
	for _, tc := range []struct{ name, from, to, says string }{
		{"tls and tlsSecret both", "  tls: ingress.tls\n", "  tls: ingress.tls\n  tlsSecret: ingress.tlsSecretName\n", "ingress: name tls or tlsSecret, not both"},
		{"a part's block with no block of the application's", topBlock, "", "parts.bot.ingress: the description has no ingress block; name the chart values of the application's own Ingress there first"},
		{"a part's block with no class", "      class: bot.ingress.className\n", "", "parts.bot.ingress.class: name the chart value that takes the IngressClass"},
		{"a part's block with a path that is not one", "tlsSecret: bot.ingress.tlsSecretName", "tlsSecret: bot ingress", `parts.bot.ingress.tlsSecret: "bot ingress" is not a chart value path`},
		{"a part's block with both forms", "      tlsSecret: bot.ingress.tlsSecretName\n", "      tlsSecret: bot.ingress.tlsSecretName\n      tls: bot.ingress.tls\n", "parts.bot.ingress: name tls or tlsSecret, not both"},
		{"a part's block without the annotations", "      annotations: bot.ingress.annotations\n", "", "parts.bot.ingress.annotations: the description's ingress block names annotations, so every Ingress takes the certificate issuer"},
		{"a part's block with annotations the application's lacks", "  annotations: ingress.annotations\n", "", "parts.bot.ingress.annotations: the description's ingress block names none, and every Ingress is treated the same"},
		{"a part's block without a certificate", "      tlsSecret: bot.ingress.tlsSecretName\n", "", "parts.bot.ingress: the description's ingress block names a certificate (tls), so every Ingress gets one"},
		{"a part's block with a certificate the application's lacks", "  tls: ingress.tls\n", "", "parts.bot.ingress.tlsSecret: the description's ingress block names no certificate"},
		{"a chart value two blocks name", "tlsSecret: bot.ingress.tlsSecretName", "tlsSecret: ingress.tls", "parts.bot.ingress.tlsSecret: ingress.tls already names the chart value ingress.tls; each Ingress takes chart values of its own"},
		{"a part whose name makes no Secret's", "  bot:\n    description:", "  Bot_1:\n    description:", "parts.Bot_1: its Ingress's certificate Secret is written as STACK-Bot_1-tls, so name the part in lower-case letters"},
		{"a Secret written as the part's certificate Secret", update, "secrets:\n  bot-tls:\n    value: botTls.existingSecret\n    keys: {BOT_TOKEN: {generate: 16-bytes, rotate: restart}}\n" + update, "secrets.bot-tls: STACK-bot-tls is the certificate Secret of part bot's Ingress; choose another name"},
		{"a part's Secret written as another part's certificate Secret", partBlock, partBlock + "  tools:\n    values: {tools.enabled: true}\n    secrets:\n      bot-tls:\n        value: tools.existingSecret\n        keys: {TOOLS_TOKEN: {generate: 16-bytes, rotate: restart}}\n", "parts.tools.secrets.bot-tls: STACK-bot-tls is the certificate Secret of part bot's Ingress"},
		{"a need written as the part's certificate Secret", update, "needs:\n  bot-tls: {type: redis, optional: true}\n" + update, "needs.bot-tls: the need's container keeps its password in a Secret written as STACK-bot-tls, the certificate Secret of part bot's Ingress"},
		{"a need written as the application's certificate Secret", update, "needs:\n  tls: {type: redis, optional: true}\n" + update, "needs.tls: a need's container keeps its password in a Secret written as STACK-tls, and Differently writes a Secret of its own under that name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(good, tc.from) {
				t.Fatalf("the description has no %q to change", tc.from)
			}
			d, err := Parse([]byte(strings.Replace(good, tc.from, tc.to, 1)))
			if err != nil {
				t.Fatal(err)
			}
			if bad := strings.Join(d.Validate("1.0.0"), "\n"); !strings.Contains(bad, tc.says) {
				t.Errorf("want a problem saying %q, got:\n%s", tc.says, bad)
			}
		})
	}
	// A part's block with no certificate needs no Secret, so its name is
	// free; the application's block then names none either.
	plain := strings.NewReplacer("  tls: ingress.tls\n", "", "      tlsSecret: bot.ingress.tlsSecretName\n", "", "  bot:\n    description:", "  Bot_1:\n    description:").Replace(good)
	if d, err := Parse([]byte(plain)); err != nil {
		t.Fatal(err)
	} else if bad := d.Validate("1.0.0"); len(bad) != 0 {
		t.Errorf("a part's block with no certificate: %v", bad)
	}
}

// Deploying sets each Ingress's values the same way, a part's only while
// the part is on, each Ingress with a certificate Secret of its own.
func TestEachIngressGetsTheClassTheIssuerAndACertificateOfItsOwn(t *testing.T) {
	d, err := Parse([]byte(ingressesDescription(t)))
	if err != nil {
		t.Fatal(err)
	}
	withTLS, err := Parse([]byte(strings.Replace(ingressesDescription(t), "tlsSecret: bot.ingress.tlsSecretName", "tls: bot.ingress.tls", 1)))
	if err != nil {
		t.Fatal(err)
	}
	topSecret, err := Parse([]byte(strings.Replace(ingressesDescription(t), "  tls: ingress.tls\n", "  tlsSecret: ingress.tlsSecretName\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	issuer := func(name string) map[string]any { return map[string]any{IssuerAnnotation: name} }
	tls := func(secret string, hosts ...any) []any {
		return []any{map[string]any{"secretName": secret, "hosts": hosts}}
	}
	none := ""
	own := "letsencrypt-prod"
	for _, tc := range []struct {
		name  string
		d     *Description
		parts []string
		in    *StackIngress
		on    platform.Name
		want  map[string]any
	}{
		{"the part off", d, nil, nil, platform.Cluster, map[string]any{
			"ingress.className":         DefaultIngressClass,
			"ingress.annotations":       issuer(DefaultIssuer),
			"ingress.tls":               tls("greeter-tls", "greeter.acme.com"),
			"bot.ingress.className":     nil,
			"bot.ingress.annotations":   nil,
			"bot.ingress.tlsSecretName": nil,
			"bot.ingress.enabled":       nil,
		}},
		{"the part on", d, []string{"bot"}, nil, platform.Cluster, map[string]any{
			"ingress.className":         DefaultIngressClass,
			"ingress.annotations":       issuer(DefaultIssuer),
			"ingress.tls":               tls("greeter-tls", "bot.greeter.acme.com", "greeter.acme.com"),
			"bot.ingress.className":     DefaultIngressClass,
			"bot.ingress.annotations":   issuer(DefaultIssuer),
			"bot.ingress.tlsSecretName": "greeter-bot-tls",
			"bot.ingress.enabled":       true,
		}},
		{"the stack's own class and issuer", d, []string{"bot"}, &StackIngress{Class: "nginx", Issuer: &own}, platform.Cluster, map[string]any{
			"ingress.className":         "nginx",
			"ingress.annotations":       issuer(own),
			"bot.ingress.className":     "nginx",
			"bot.ingress.annotations":   issuer(own),
			"bot.ingress.tlsSecretName": "greeter-bot-tls",
		}},
		// No issuer: no annotation and no tls list, but a chart that
		// writes its tls entry itself still gets the Secret's name, or it
		// would not render the Ingress.
		{"no issuer", d, []string{"bot"}, &StackIngress{Issuer: &none}, platform.Cluster, map[string]any{
			"ingress.className":         DefaultIngressClass,
			"ingress.annotations":       nil,
			"ingress.tls":               nil,
			"bot.ingress.className":     DefaultIngressClass,
			"bot.ingress.annotations":   nil,
			"bot.ingress.tlsSecretName": "greeter-bot-tls",
		}},
		{"a part's block with the tls list", withTLS, []string{"bot"}, nil, platform.Cluster, map[string]any{
			"bot.ingress.tls":           tls("greeter-bot-tls", "bot.greeter.acme.com", "greeter.acme.com"),
			"bot.ingress.tlsSecretName": nil,
		}},
		{"a part's block with the tls list and no issuer", withTLS, []string{"bot"}, &StackIngress{Issuer: &none}, platform.Cluster, map[string]any{
			"bot.ingress.tls":       nil,
			"bot.ingress.className": DefaultIngressClass,
		}},
		{"the application's block with a Secret's name", topSecret, []string{"bot"}, nil, platform.Cluster, map[string]any{
			"ingress.tlsSecretName":     "greeter-tls",
			"ingress.tls":               nil,
			"bot.ingress.tlsSecretName": "greeter-bot-tls",
		}},
		{"the application's block with a Secret's name and no issuer", topSecret, nil, &StackIngress{Issuer: &none}, platform.Cluster, map[string]any{
			"ingress.tlsSecretName": "greeter-tls",
			"ingress.annotations":   nil,
		}},
		// A container service translates every Ingress the chart renders,
		// so the part's is rendered there too.
		{"on a container service", d, []string{"bot"}, nil, platform.CloudRun, map[string]any{
			"ingress.className":         DefaultIngressClass,
			"bot.ingress.className":     DefaultIngressClass,
			"bot.ingress.tlsSecretName": "greeter-bot-tls",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Stack{Release: "./greeter", Target: "lab", Parts: tc.parts, Inputs: map[string]string{"address": "greeter.acme.com"}, Ingress: tc.in}
			p := tc.d.Plan("greeter", s, tc.on)
			if len(p.Problems) != 0 {
				t.Fatalf("problems: %v", p.Problems)
			}
			for path, want := range tc.want {
				if got := value(p, path); !reflect.DeepEqual(got, want) {
					t.Errorf("value %s = %#v, want %#v", path, got, want)
				}
			}
			if p.IngressClass == "" {
				t.Error("no ingress class")
			}
		})
	}
}

// The values Differently sets for a part's Ingress are refused under the
// stack's values while the part is on, as the application's are.
func TestAPartsIngressValuesAreDifferentlysToSet(t *testing.T) {
	d, err := Parse([]byte(ingressesDescription(t)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		parts      []string
		says       string
	}{
		{"the class", "bot.ingress.className", []string{"bot"}, "values.bot.ingress.className: Differently sets this (the cluster's ingress class, for part bot's Ingress; change ingress.class in the stack instead)"},
		{"the annotations", "bot.ingress.annotations", []string{"bot"}, "values.bot.ingress.annotations: Differently sets this (the certificate issuer, for part bot's Ingress; change ingress.issuer in the stack instead)"},
		{"the certificate Secret", "bot.ingress.tlsSecretName", []string{"bot"}, "values.bot.ingress.tlsSecretName: Differently sets this (the certificate's Secret, for part bot's Ingress; change ingress.issuer in the stack instead)"},
		{"the application's class", "ingress.className", nil, "values.ingress.className: Differently sets this (the cluster's ingress class; change ingress.class in the stack instead)"},
		// With the part off, nothing sets them and nothing renders them.
		{"the class of a part that is off", "bot.ingress.className", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Stack{Release: "./greeter", Target: "lab", Parts: tc.parts, Inputs: map[string]string{"address": "greeter.acme.com"}, Values: map[string]any{tc.path: "mine"}}
			got := strings.Join(d.Plan("greeter", s, platform.Cluster).Problems, "\n")
			switch {
			case tc.says == "" && got != "":
				t.Errorf("problems: %s", got)
			case !strings.Contains(got, tc.says):
				t.Errorf("want a problem saying %q, got:\n%s", tc.says, got)
			}
		})
	}
}

// OpenWork's Workbot gets its own Ingress's values, with a certificate
// Secret apart from the application's.
func TestOpenWorksWorkbotIsReachedThroughItsOwnIngress(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	s := stackFrom(t, openworkAccept+"  runnerModel: gwm_x\n  runnerModelProtocol: anthropic\nparts: [workbot]\n")
	p := d.Plan("openwork", s, platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	for path, want := range map[string]any{
		"workbot.ingress.enabled":       true,
		"workbot.ingress.className":     DefaultIngressClass,
		"workbot.ingress.annotations":   map[string]any{IssuerAnnotation: DefaultIssuer},
		"workbot.ingress.tlsSecretName": "openwork-workbot-tls",
		"workbot.publicUrl":             "https://workbot.openwork.acme.com",
		"ingress.className":             DefaultIngressClass,
	} {
		if got := value(p, path); !reflect.DeepEqual(got, want) {
			t.Errorf("value %s = %#v, want %#v", path, got, want)
		}
	}
	app, _ := value(p, "ingress.tls").([]any)
	if len(app) != 1 || app[0].(map[string]any)["secretName"] != "openwork-tls" {
		t.Errorf("ingress.tls = %#v", value(p, "ingress.tls"))
	}
}

// The check renders the chart with each block given values of its own, so
// each Ingress is matched to the block it took them from, and a part that
// is on must render its Ingress.
func TestEachIngressTakesTheValuesOfItsBlock(t *testing.T) {
	needsHelm(t)
	copyChart := func(t *testing.T) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "greeter")
		if err := os.CopyFS(dir, os.DirFS(ingresses)); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	change := func(t *testing.T, dir, file, old, new string) {
		t.Helper()
		path := filepath.Join(dir, file)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := strings.Replace(string(b), old, new, 1)
		if changed == string(b) {
			t.Fatalf("%s has no %q to change", file, old)
		}
		if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	r, err := Check(context.Background(), Options{Dir: ingresses, Render: Helm})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Met {
		t.Fatalf("the test chart does not meet the contract: %+v", r.Items)
	}
	if got := strings.Join(r.Renders, "; "); got != "default values; default values and parts bot" {
		t.Errorf("renders = %q", got)
	}
	// On ECS, an Ingress reaches the bot, so its readiness probe is the
	// load balancer's: the part's Ingress is translated like the
	// application's.
	for _, n := range r.Fit(platform.ECS).Notes {
		if strings.Contains(n, "no Ingress reaches it") {
			t.Errorf("ECS: %s", n)
		}
	}

	const botClass = "  {{- with .Values.bot.ingress.className }}\n  ingressClassName: {{ . }}\n  {{- end }}\n"
	const botAnnotations = "  {{- with .Values.bot.ingress.annotations }}\n  annotations:\n    {{- toYaml . | nindent 4 }}\n  {{- end }}\n"
	for _, tc := range []struct {
		name        string
		file        string
		old, new    string
		description [2]string
		says        string
	}{
		{name: "the part's class is fixed", file: "templates/bot.yaml", old: botClass, new: "  ingressClassName: nginx\n",
			says: "parts.bot.ingress.class: Ingress check-bot does not take its class from the chart value bot.ingress.className (with default values and parts bot)"},
		{name: "the part's annotations are ignored", file: "templates/bot.yaml", old: botAnnotations, new: "",
			says: "parts.bot.ingress.annotations: Ingress check-bot does not take its annotations from the chart value bot.ingress.annotations"},
		{name: "the part's Secret is fixed", file: "templates/bot.yaml", old: `{{ required "bot.ingress.tlsSecretName is required for HTTPS" .Values.bot.ingress.tlsSecretName | quote }}`, new: "bot-tls",
			says: "parts.bot.ingress.tlsSecret: Ingress check-bot does not take its certificate Secret from the chart value bot.ingress.tlsSecretName"},
		{name: "the part's tls lists another host", file: "templates/bot.yaml", old: "    - hosts:\n        - {{ $host | quote }}", new: "    - hosts:\n        - other.example.com",
			says: "parts.bot.ingress.tlsSecret: Ingress check-bot routes bot.check.example.com and its tls does not list it"},
		{name: "the part's Ingress is not turned on", description: [2]string{"      bot.ingress.enabled: true\n", ""},
			says: "parts.bot.ingress: part bot is on and no Ingress takes the chart values of its own Ingress; check that the part's values turn it on (with default values and parts bot)"},
		{name: "only the part's Ingress is on", description: [2]string{"  ingress.enabled: true\n", ""},
			says: "ingress: no Ingress takes the chart values the description's ingress block names; check that the description's values turn the application's Ingress on (with default values and parts bot)"},
		{name: "an Ingress that takes no block's values", file: "templates/ingress.yaml", old: "                port: {name: http}\n{{- end }}\n", new: "                port: {name: http}\n---\napiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: {{ .Release.Name }}-extra\nspec:\n  ingressClassName: nginx\n  rules:\n    - host: extra.example.com\n      http:\n        paths:\n          - {path: /, pathType: Prefix, backend: {service: {name: {{ .Release.Name }}-web, port: {name: http}}}}\n{{- end }}\n",
			says: "ingress.class: Ingress check-extra does not take its class from the chart value ingress.className or bot.ingress.className (with default values and parts bot)"},
		{name: "a load balancer of the part's own", file: "templates/bot.yaml", old: "  selector: {app.kubernetes.io/component: bot}\n", new: "  type: LoadBalancer\n  selector: {app.kubernetes.io/component: bot}\n",
			says: "ingress: Service check-bot is of type LoadBalancer, a way in beside the cluster's ingress controller"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := copyChart(t)
			if tc.file != "" {
				change(t, dir, tc.file, tc.old, tc.new)
			}
			if tc.description[0] != "" {
				change(t, dir, DescriptionFile, tc.description[0], tc.description[1])
			}
			r, err := Check(context.Background(), Options{Dir: dir, Render: Helm})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(r.Items[5].Problems, "\n"); r.Met || !strings.Contains(got, tc.says) {
				t.Errorf("met %v, want item 6 to say %q, got:\n%s", r.Met, tc.says, got)
			}
		})
	}
}
