package chart

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/platform"
)

func describe(t *testing.T, path string) *Description {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	d, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func stackFrom(t *testing.T, text string) Stack {
	t.Helper()
	var s Stack
	if err := yaml.UnmarshalStrict([]byte(text), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func value(p *Deployment, path string) any {
	for _, v := range p.Values {
		if v.Path == path {
			if v.Need != "" {
				return "need:" + v.Need + "." + v.Field
			}
			return v.Value
		}
	}
	return nil
}

func need(p *Deployment, name string) NeedUse {
	for _, n := range p.Needs {
		if n.Name == name {
			return n
		}
	}
	return NeedUse{}
}

func key(p *Deployment, name string) KeyUse {
	for _, k := range p.Keys {
		if k.Key == name {
			return k
		}
	}
	return KeyUse{}
}

const openworkAccept = `
release: oci://ghcr.io/different-ai/charts/openwork-ee
version: 0.18.46
target: gcp-prod
profile: small
inputs:
  address: openwork.acme.com
  adminEmail: it@acme.com
`

func TestPlanAcceptsTheDefaults(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	p := d.Plan("openwork", stackFrom(t, openworkAccept), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	if p.Namespace != "openwork" || p.Secret != "openwork" {
		t.Errorf("namespace %q, secret %q", p.Namespace, p.Secret)
	}
	if n := need(p, "database"); n.How != Managed || n.Version != "8.4" {
		t.Errorf("database = %+v", n)
	}
	if n := need(p, "cache"); n.How != Unused {
		t.Errorf("cache = %+v, want it unused in the small profile", n)
	}
	for path, want := range map[string]any{
		"secret.existingSecret":              "openwork",
		"secret.create":                      false,
		"config.public.webOrigin":            "https://openwork.acme.com",
		"config.public.apiOrigin":            "https://api.openwork.acme.com",
		"ingress.api.host":                   "api.openwork.acme.com",
		"config.public.bootstrapAdminEmails": "it@acme.com",
		"denApi.replicaCount":                nil,
		"config.public.gatewayPublicBaseUrl": nil,
	} {
		if got := value(p, path); !reflect.DeepEqual(got, want) {
			t.Errorf("value %s = %v, want %v", path, got, want)
		}
	}
	if k := key(p, "DATABASE_URL"); k.From != FromNeed || k.Need != "database" || k.Field != "url" {
		t.Errorf("DATABASE_URL = %+v", k)
	}
	if k := key(p, "DATABASE_REDIS_URL"); k.From != Empty {
		t.Errorf("DATABASE_REDIS_URL = %+v, want it written empty", k)
	}
	if k := key(p, "DEN_DB_ENCRYPTION_KEY"); k.From != Generated || k.Bytes != 32 || k.Rotate != "never" {
		t.Errorf("DEN_DB_ENCRYPTION_KEY = %+v", k)
	}
	// No mail key is written without the mail part.
	for _, name := range []string{"EMAIL_URL", "EMAIL_FROM"} {
		if k := key(p, name); k.Key != "" {
			t.Errorf("a mail key is planned without the mail part: %+v", k)
		}
	}
	if got := value(p, "config.tenancy.ownerEmails"); got != "it@acme.com" {
		t.Errorf("config.tenancy.ownerEmails = %v, want the first administrator", got)
	}
	if k := key(p, "INFERENCE_ADMIN_TOKEN"); k.Key != "" {
		t.Errorf("the gateway's key is planned without the gateway: %+v", k)
	}
}

func TestPlanFollowsTheProfileThePartsAndTheSetupFile(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	p := d.Plan("openwork", stackFrom(t, `
release: oci://ghcr.io/different-ai/charts/openwork-ee
version: 0.18.46
target: azure-prod
namespace: work
profile: production
parts: [gateway, mail]
inputs:
  address: "https://openwork.acme.com/"
  adminEmail: it@acme.com
  mailFrom: openwork@acme.com
needs:
  database: {existing: "secret:openwork-database-url"}
  cache: {provider: container}
values:
  denApi.replicaCount: 3
  config.tenancy.singleOrgName: Acme
secrets:
  EMAIL_URL: env:OPENWORK_EMAIL_URL
files: [./openwork.values.yaml]
`), platform.Cluster)

	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	if p.Namespace != "work" || !reflect.DeepEqual(p.Parts, []string{"gateway", "mail"}) {
		t.Errorf("namespace %q parts %v", p.Namespace, p.Parts)
	}
	if n := need(p, "database"); n.How != Existing || n.Existing != "secret:openwork-database-url" {
		t.Errorf("database = %+v", n)
	}
	if n := need(p, "cache"); n.How != Container {
		t.Errorf("cache = %+v, want a container", n)
	}
	for path, want := range map[string]any{
		"denApi.replicaCount":                float64(3), // the setup file over the profile's 2
		"denWeb.replicaCount":                float64(2),
		"gateway.enabled":                    true,
		"config.public.gatewayPublicBaseUrl": "https://models.openwork.acme.com",
		"config.public.webOrigin":            "https://openwork.acme.com",
		// Den reaches the gateway at its Service, whose name the
		// description fixes; the gateway reads both of its tokens.
		"config.internal.gatewayProxyBaseUrl":   "http://openwork-inference:8791",
		"fullnameOverride":                      "openwork",
		"gateway.admin.enabled":                 true,
		"gateway.webhook.enabled":               true,
		"config.internal.inferenceProxyBaseUrl": nil,
	} {
		if got := value(p, path); !reflect.DeepEqual(got, want) {
			t.Errorf("value %s = %v (%T), want %v", path, got, got, want)
		}
	}
	if k := key(p, "DATABASE_REDIS_URL"); k.From != FromNeed || k.Need != "cache" {
		t.Errorf("DATABASE_REDIS_URL = %+v", k)
	}
	if k := key(p, "EMAIL_URL"); k.From != Supplied || k.Ref != "env:OPENWORK_EMAIL_URL" {
		t.Errorf("EMAIL_URL = %+v", k)
	}
	if k := key(p, "EMAIL_FROM"); k.From != FromInput || k.Value != "openwork@acme.com" {
		t.Errorf("EMAIL_FROM = %+v, want the sender the file gives", k)
	}
	if k := key(p, "INFERENCE_ADMIN_TOKEN"); k.From != Generated {
		t.Errorf("INFERENCE_ADMIN_TOKEN = %+v", k)
	}
}

// The chart's own MySQL stays off under Differently, whichever way the
// need is met: a container is one Differently runs itself.
func TestPlanLeavesTheBundledCopyOff(t *testing.T) {
	d := describe(t, "../../examples/stacks/notes/stack.yaml")
	for profile, want := range map[string]string{"evaluation": Container, "small": Managed} {
		p := d.Plan("notes", Stack{Release: "./notes", Target: "lab", Profile: profile, Inputs: map[string]string{"address": "notes.acme.com"}}, platform.Cluster)
		if len(p.Problems) != 0 {
			t.Fatalf("%s: %v", profile, p.Problems)
		}
		if got := value(p, "mysql.enabled"); got != false {
			t.Errorf("%s: mysql.enabled = %v, want false", profile, got)
		}
		if n := need(p, "database"); n.How != want {
			t.Errorf("%s: database = %+v, want %s", profile, n, want)
		}
	}
}

func TestPlanSaysWhatIsWrong(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	for _, tc := range []struct{ name, from, to, says string }{
		{"no version", "version: 0.18.46\n", "", "version: say which chart version"},
		{"no target", "target: gcp-prod\n", "", "target: say which of the setup file's targets"},
		{"no profile", "profile: small\n", "", "profile: choose one of evaluation, production, small"},
		{"an unknown profile", "profile: small", "profile: huge", "the chart has no profile huge"},
		{"an input left out", "  adminEmail: it@acme.com\n", "", "inputs.adminEmail: not given, and the chart needs it: The email address of the first administrator."},
		{"an input nobody asked for", "  adminEmail: it@acme.com", "  adminEmail: it@acme.com\n  region: eu", "inputs.region: the chart asks for no such input"},
		{"an unknown part", "profile: small", "profile: small\nparts: [search]", "parts: the chart has no part search; it has computers, gateway, mail, runner, workbot"},
		{"an unknown need", "profile: small", "profile: small\nneeds: {queue: {provider: managed}}", "needs.queue: the chart has no such need"},
		{"a connection written out", "profile: small", "profile: small\nneeds: {database: {existing: \"mysql://root:hunter2@db/openwork\"}}", "needs.database.existing: give a credential reference"},
		{"existing and provider", "profile: small", "profile: small\nneeds: {database: {existing: \"env:DB\", provider: managed}}", "give existing or provider, not both"},
		{"a database container outside evaluation", "profile: small", "profile: small\nneeds: {database: {provider: container}}", "a mysql container is for the evaluation profile only"},
		{"settings on a container", "profile: small", "profile: evaluation\nneeds: {database: {backupDays: 7}}", "belong to a managed one"},
		{"an unknown provider", "profile: small", "profile: small\nneeds: {database: {provider: planetscale}}", "planetscale is not managed or container"},
		{"a value Differently sets", "profile: small", "profile: small\nvalues: {secret.existingSecret: mine}", "values.secret.existingSecret: Differently sets this (the Secret's name)"},
		{"a secret the chart does not read", "profile: small", "profile: small\nsecrets: {LICENSE: env:LICENSE}", "secrets.LICENSE: the chart reads no such key"},
		{"a secret the description already fills", "profile: small", "profile: small\nsecrets: {DATABASE_URL: env:DB}", "already says where this comes from"},
		{"a secret value written out", "profile: small", "profile: small\nparts: [mail]\nsecrets: {EMAIL_URL: hunter2}", "secrets.EMAIL_URL: give a credential reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(openworkAccept, tc.from) {
				t.Fatalf("nothing to change: %q", tc.from)
			}
			p := d.Plan("openwork", stackFrom(t, strings.Replace(openworkAccept, tc.from, tc.to, 1)), platform.Cluster)
			got := strings.Join(p.Problems, "\n")
			if !strings.Contains(got, tc.says) {
				t.Errorf("want a problem saying %q, got:\n%s", tc.says, got)
			}
			if strings.Contains(got, "hunter2") {
				t.Errorf("a problem repeats the secret it was given:\n%s", got)
			}
		})
	}
}

// An optional input left out of the setup file is written empty, as the
// mail part's mailSecure was before OpenWork took mail as one URL.
func TestPlanWritesAnOptionalInputLeftOutEmpty(t *testing.T) {
	d, err := Parse([]byte(`
release: notes
secret:
  value: secret.existingSecret
  keys:
    MAIL_HOST: {input: mailHost}
    MAIL_SECURE: {input: mailSecure}
inputs:
  mailHost: {description: The mail server.}
  mailSecure: {description: Say true for TLS from the first byte., optional: true}
`))
	if err != nil {
		t.Fatal(err)
	}
	p := d.Plan("notes", stackFrom(t, "release: oci://ghcr.io/acme/charts/notes\nversion: 1.0.0\ntarget: prod\ninputs: {mailHost: smtp.acme.com}\n"), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatal(p.Problems)
	}
	if k := key(p, "MAIL_HOST"); k.From != FromInput || k.Value != "smtp.acme.com" {
		t.Errorf("MAIL_HOST = %+v, want the host the file gives", k)
	}
	if k := key(p, "MAIL_SECURE"); k.From != FromInput || k.Value != "" {
		t.Errorf("MAIL_SECURE = %+v, want it written empty", k)
	}
}

func TestSecretDataKeepsWhatWasGenerated(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	p := d.Plan("openwork", stackFrom(t, openworkAccept+"  mailFrom: openwork@acme.com\nparts: [mail]\nsecrets: {EMAIL_URL: env:EMAIL_URL}\n"), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatal(p.Problems)
	}
	conns := map[string]Connection{"database": {URL: "mysql://openwork:pw@db.internal:3306/openwork"}}
	read := func(ref string) (string, error) { return "mail-" + ref, nil }

	first, changed, err := p.SecretData(nil, conns, read)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != len(p.Keys) {
		t.Errorf("first write changed %v, want every key", changed)
	}
	if string(first["DATABASE_URL"]) != conns["database"].URL || string(first["EMAIL_URL"]) != "mail-env:EMAIL_URL" {
		t.Errorf("DATABASE_URL or EMAIL_URL is wrong")
	}
	if got := len(first["BETTER_AUTH_SECRET"]); got < 40 {
		t.Errorf("BETTER_AUTH_SECRET is %d characters, want 32 bytes' worth", got)
	}
	if v, ok := first["DATABASE_REDIS_URL"]; !ok || len(v) != 0 {
		t.Errorf("DATABASE_REDIS_URL should be written empty")
	}

	// Again, with the database moved: only that key changes.
	conns["database"] = Connection{URL: "mysql://openwork:pw@db2.internal:3306/openwork"}
	second, changed, err := p.SecretData(first, conns, read)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(changed, []string{"DATABASE_URL"}) {
		t.Errorf("changed = %v, want only DATABASE_URL", changed)
	}
	for _, k := range []string{"BETTER_AUTH_SECRET", "DEN_DB_ENCRYPTION_KEY", "DEN_INITIAL_ADMIN_BOOTSTRAP_CODE"} {
		if string(second[k]) != string(first[k]) {
			t.Errorf("%s was generated again", k)
		}
	}

	if _, _, err := p.SecretData(nil, nil, read); err == nil || !strings.Contains(err.Error(), "database has no connection yet") {
		t.Errorf("err = %v", err)
	}
}

// A managed database is reached only with its certificate and name
// verified. Its URL carries the description's tlsQuery, a verifying form
// checked when the description was read, or else the type's own
// (VerifiedTLSQuery). A bundled database without TLS, and an existing URL
// that already says how, are written as they are.
func TestAManagedDatabasesURLRequiresVerifiedTLS(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	p := d.Plan("openwork", stackFrom(t, openworkAccept), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatal(p.Problems)
	}
	read := func(ref string) (string, error) { return "", nil }
	for _, tc := range []struct {
		name string
		conn Connection
		want string
	}{
		{"managed", Connection{URL: "mysql://differently:pw@db.example:3306/openwork", TLS: true, TLSQuery: VerifiedTLSQuery("mysql")},
			"mysql://differently:pw@db.example:3306/openwork?sslaccept=strict"},
		{"bundled, no TLS", Connection{URL: "mysql://openwork:pw@mysql:3306/openwork"}, "mysql://openwork:pw@mysql:3306/openwork"},
		{"existing, already saying how", Connection{URL: "mysql://u:pw@db:3306/openwork?sslaccept=strict", TLS: true}, "mysql://u:pw@db:3306/openwork?sslaccept=strict"},
		{"existing, with another parameter", Connection{URL: "mysql://u:pw@db:3306/openwork?charset=utf8mb4", TLS: true}, "mysql://u:pw@db:3306/openwork?charset=utf8mb4&sslaccept=strict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conns := map[string]Connection{"database": tc.conn}
			data, _, err := p.SecretData(nil, conns, read)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(data["DATABASE_URL"]); got != tc.want {
				t.Errorf("DATABASE_URL is %s, want %s", got, tc.want)
			}
			// What was written is what diff expects: nothing to change.
			if changed, err := SecretChanges(p.Keys, data, conns, read); err != nil || len(changed) != 0 {
				t.Errorf("diff after writing: %v, %v", changed, err)
			}
		})
	}

	// A description without a tlsQuery: the managed need's own form, for
	// each type that has one.
	for _, tc := range []struct{ typ, url, want string }{
		{"postgres", "postgres://u:pw@db.example:5432/notes", "postgres://u:pw@db.example:5432/notes?sslmode=verify-full"},
		{"mysql", "mysql://u:pw@db.example:3306/notes", "mysql://u:pw@db.example:3306/notes?sslaccept=strict"},
	} {
		k := KeyUse{Key: "DATABASE_URL", From: FromNeed, Need: "database", Field: "url"}
		got, err := k.fromNeed(Connection{URL: tc.url, TLS: true, TLSQuery: VerifiedTLSQuery(tc.typ)})
		if err != nil || got != tc.want {
			t.Errorf("%s: %s, %v; want %s", tc.typ, got, err, tc.want)
		}
	}
}

// OpenWork trusts the database's and the cache's certificate authorities
// through its chart's customCa: one file, read from the main Secret, each
// certificate once. A need with none of its own adds nothing, and with
// none the key is written empty.
func TestTheNeedsCertificateAuthoritiesAreOneBundle(t *testing.T) {
	d := describe(t, "../../examples/stacks/openwork/stack.yaml")
	p := d.Plan("openwork", stackFrom(t, openworkAccept+"needs:\n  cache: {provider: managed}\n"), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatal(p.Problems)
	}
	if value(p, "customCa.existingSecret") != "openwork" || value(p, "customCa.enabled") != true || value(p, "customCa.key") != "CA_CERTIFICATE" {
		t.Errorf("customCa = %v %v %v", value(p, "customCa.existingSecret"), value(p, "customCa.enabled"), value(p, "customCa.key"))
	}
	if files := p.NeedFiles(); !reflect.DeepEqual(files, []NeedFile{{Needs: []string{"database", "cache"}, Secret: "openwork", Key: "CA_CERTIFICATE"}}) {
		t.Errorf("need files %+v", files)
	}
	read := func(ref string) (string, error) { return "", nil }
	rds, cache := testCA(t, "rds"), testCA(t, "memorystore")
	for _, tc := range []struct{ name, db, cache, want string }{
		{"both", rds, cache, rds + cache},
		{"the same authority twice", rds, rds, rds},
		{"only the database", rds, "", rds},
		{"neither", "", "", ""},
	} {
		conns := map[string]Connection{
			"database": {URL: "mysql://u:pw@db:3306/openwork", TLS: true, TLSQuery: "sslaccept=strict", CACertificate: tc.db},
			"cache":    {URL: "rediss://default:t@10.0.0.7:6379", TLS: true, CACertificate: tc.cache},
		}
		data, _, err := p.SecretData(nil, conns, read)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := data["CA_CERTIFICATE"]; !ok || string(got) != tc.want {
			t.Errorf("%s: CA_CERTIFICATE is %q, want %q", tc.name, got, tc.want)
		}
		if changed, err := SecretChanges(p.Keys, data, conns, read); err != nil || len(changed) != 0 {
			t.Errorf("%s: diff after writing: %v, %v", tc.name, changed, err)
		}
	}
	// A stack without the cache: the bundle is the database's alone.
	p = d.Plan("openwork", stackFrom(t, openworkAccept), platform.Cluster)
	if files := p.NeedFiles(); len(files) != 1 || !reflect.DeepEqual(files[0].Needs, []string{"database"}) {
		t.Errorf("need files without the cache %+v", files)
	}
	if value(p, "customCa.enabled") != true {
		t.Errorf("a managed database's authorities are trusted: customCa.enabled = %v", value(p, "customCa.enabled"))
	}
	// Only containers: no authority to trust, so the chart is told to mount
	// no file and set no NODE_EXTRA_CA_CERTS. The key is still written,
	// empty, for a chart that mounts it whatever it is told.
	p = d.Plan("openwork", stackFrom(t, strings.Replace(openworkAccept, "profile: small", "profile: evaluation", 1)+"needs:\n  database: {provider: container}\n  cache: {provider: container}\n"), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatal(p.Problems)
	}
	if v := value(p, "customCa.enabled"); v != false {
		t.Errorf("with only containers customCa.enabled = %v, want false", v)
	}
	data, _, err := p.SecretData(nil, map[string]Connection{"database": {URL: "mysql://u:pw@openwork-database:3306/openwork"}, "cache": {URL: "redis://default:t@openwork-cache:6379"}},
		func(string) (string, error) { return "", nil })
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := data["CA_CERTIFICATE"]; !ok || len(got) != 0 {
		t.Errorf("CA_CERTIFICATE with only containers: %q, %v", got, ok)
	}
}

// hasCaCertificate is a chart value only, for a database or a cache.
func TestHasCACertificateIsAChartValue(t *testing.T) {
	raw, err := os.ReadFile("../../examples/stacks/openwork/stack.yaml")
	if err != nil {
		t.Fatal(err)
	}
	base := strings.Replace(string(raw), "  customCa.enabled: {needs: [database, cache], field: hasCaCertificate}\n", "", 1)
	for _, c := range []struct{ add, want string }{
		{"  customCa.enabled: {need: database, field: hasCaCertificate}\n", ""},
		{"  customCa.enabled: {needs: [database, cache], field: caCertificate}\n", "a chart value takes field: hasCaCertificate"},
		{"  customCa.enabled: {needs: [database, cache], field: tls}\n", "in a chart value, needs takes field: hasCaCertificate"},
	} {
		d, err := Parse([]byte(strings.Replace(base, "  customCa.key: CA_CERTIFICATE\n", "  customCa.key: CA_CERTIFICATE\n"+c.add, 1)))
		if err != nil {
			t.Fatal(err)
		}
		problems := strings.Join(d.Validate("0.18.46"), "\n")
		if (c.want == "") != (problems == "") || !strings.Contains(problems, c.want) {
			t.Errorf("%s: %q", c.add, problems)
		}
	}
	d, err := Parse([]byte(strings.Replace(base, "    CA_CERTIFICATE: {needs: [database, cache], field: caCertificate}\n", "    CA_CERTIFICATE: {needs: [database, cache], field: hasCaCertificate}\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if problems := strings.Join(d.Validate("0.18.46"), "\n"); !strings.Contains(problems, "needs gives one bundle of certificate authorities, so it takes field: caCertificate") {
		t.Errorf("a Secret key takes the bundle itself: %q", problems)
	}
}

// testCA is a PEM certificate authority made for the test.
func testCA(t *testing.T, name string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestHelmValuesTakeANeedsPlainFields(t *testing.T) {
	d, err := Parse([]byte(`
release: app
secret: {value: existingSecret, keys: {DB_PASSWORD: {need: database, field: password}}}
needs: {database: {type: postgres, version: "17"}}
values:
  db.host: {need: database, field: host}
  db.port: {need: database, field: port}
  db.tls: {need: database, field: tls}
update: {from: ">=1.0.0", migration: {rolling: true, reversible: true}}
`))
	if err != nil {
		t.Fatal(err)
	}
	if bad := d.Validate("1.0.0"); len(bad) != 0 {
		t.Fatal(bad)
	}
	p := d.Plan("app", Stack{Release: "./app", Target: "lab", Needs: map[string]StackNeed{"database": {Existing: "env:DB"}}}, platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatal(p.Problems)
	}
	c, err := ParseConnection("postgres://app:s3cret@db.acme.internal/app?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.HelmValues(map[string]Connection{"database": c})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"existingSecret": "app", "db": map[string]any{"host": "db.acme.internal", "port": 5432, "tls": true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("values = %v, want %v", got, want)
	}
	data, _, err := p.SecretData(nil, map[string]Connection{"database": c}, nil)
	if err != nil || string(data["DB_PASSWORD"]) != "s3cret" {
		t.Errorf("DB_PASSWORD wrong, err %v", err)
	}
}

func TestParseConnectionNeverRepeatsWhatItWasGiven(t *testing.T) {
	_, err := ParseConnection("root:hunter2@db")
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err = %v", err)
	}
}

func TestRunInCluster(t *testing.T) {
	db, err := RunInCluster("open-work", "database", "mysql", "work", "pw123")
	if err != nil {
		t.Fatal(err)
	}
	if db.Name != "open-work-database" || db.Workload != "statefulset/open-work-database" {
		t.Errorf("name %q workload %q", db.Name, db.Workload)
	}
	if want := "mysql://open_work:pw123@open-work-database.work.svc.cluster.local:3306/open_work"; db.Connection.URL != want {
		t.Errorf("url = %q, want %q", db.Connection.URL, want)
	}
	b, _ := yaml.Marshal(db.Objects)
	if strings.Contains(string(b), "pw123") {
		t.Error("the password is in an object other than the Secret")
	}
	if db.Secret == nil || !strings.Contains(string(b), "secretKeyRef") {
		t.Error("the database should read its password from its Secret")
	}

	// The cache asks for a password too, kept the same way.
	cache, err := RunInCluster("openwork", "cache", "redis", "openwork", "pw456")
	if err != nil {
		t.Fatal(err)
	}
	if cache.Secret == nil || cache.Connection.URL != "redis://:pw456@openwork-cache.openwork.svc.cluster.local:6379" || cache.Connection.Password != "pw456" {
		t.Errorf("cache = %+v", cache.Connection)
	}
	b, _ = yaml.Marshal(cache.Objects)
	if strings.Contains(string(b), "pw456") || !strings.Contains(string(b), "--requirepass") || !strings.Contains(string(b), "REDISCLI_AUTH") {
		t.Errorf("the cache should take its password from its Secret, and its probe sign in:\n%s", b)
	}

	// Only the stack's namespace reaches either.
	for _, c := range []InCluster{db, cache} {
		var policy map[string]any
		for _, o := range c.Objects {
			if o["kind"] == "NetworkPolicy" {
				policy = o
			}
		}
		b, _ := yaml.Marshal(policy)
		if policy == nil || !strings.Contains(string(b), "podSelector: {}") || !strings.Contains(string(b), "app.kubernetes.io/instance: "+c.Name) || strings.Contains(string(b), "namespaceSelector") {
			t.Errorf("%s: want a NetworkPolicy that lets in the namespace's own pods only:\n%s", c.Name, b)
		}
	}

	// MySQL takes a user's name up to 32 characters; two long stacks that
	// start alike keep users of their own.
	long, err := RunInCluster("a-stack-with-a-name-longer-than-mysql-takes-one", "database", "mysql", "x", "pw")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := RunInCluster("a-stack-with-a-name-longer-than-mysql-takes-two", "database", "mysql", "x", "pw")
	if u := long.Connection.Username; len(u) != 32 || u == other.Connection.Username || long.Connection.Database != "a_stack_with_a_name_longer_than_mysql_takes_one" {
		t.Errorf("user %q (%d), other %q, database %q", u, len(u), other.Connection.Username, long.Connection.Database)
	}
	if _, err := RunInCluster("a", "b", "postgres", "a", "x"); err == nil {
		t.Error("postgres has no container yet and should say so")
	}
}

// An optional need is left out unless the stack asks for it, sandboxes
// included: a chart that can use sandboxes of its own still deploys
// without them.
func TestAnOptionalSandboxesNeedIsLeftOut(t *testing.T) {
	d, err := Parse([]byte(`
release: notes
secret:
  value: secret.existingSecret
  keys:
    SANDBOX_KEY: {need: computers, field: key}
needs:
  computers: {type: sandboxes, optional: true}
update:
  from: ">=1.0.0"
`))
	if err != nil {
		t.Fatal(err)
	}
	p := d.Plan("notes", Stack{Release: "./notes", Context: "lab"}, platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	if len(p.Needs) != 1 || p.Needs[0].How != Unused {
		t.Errorf("needs: %+v", p.Needs)
	}
	if len(p.Keys) != 1 || p.Keys[0].From != Empty {
		t.Errorf("the key of a need left out: %+v", p.Keys)
	}
}

// A description may say the application needs a bucket that speaks the S3
// protocol. Its address parts may be chart values; its keys are secrets.
func TestAnObjectStorageNeedIsDescribed(t *testing.T) {
	const head = "release: notes\nsecret:\n  value: secret.existingSecret\n  keys:\n"
	const tail = "needs:\n  files: {type: objectStorage}\nupdate:\n  from: \">=1.0.0\"\n"
	good := head + "    S3_ACCESS_KEY: {need: files, field: accessKey}\n    S3_SECRET_KEY: {need: files, field: secretKey}\n" +
		"values:\n  storage.endpoint: {need: files, field: endpoint}\n  storage.bucket: {need: files, field: bucket}\n  storage.region: {need: files, field: region}\n" + tail
	d, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if bad := d.Validate("1.0.0"); len(bad) != 0 {
		t.Fatalf("a described bucket: %v", bad)
	}
	p := d.Plan("notes", Stack{Release: "./notes", Context: "lab"}, platform.Cluster)
	if len(p.Needs) != 1 || p.Needs[0].Type != "objectStorage" || p.Needs[0].How == Unused {
		t.Errorf("needs: %+v", p.Needs)
	}
	for _, tc := range []struct{ name, description, says string }{
		{"a key as a chart value", head + "    S3_SECRET_KEY: {need: files, field: secretKey}\nvalues:\n  storage.accessKey: {need: files, field: accessKey}\n" + tail,
			"values.storage.accessKey: a need's accessKey carries a password"},
		{"the whole connection", head + "    S3_URL: {need: files}\n" + tail,
			"secret.keys.S3_URL: object storage has no single connection URL; name a field"},
		{"a bucket of a database", head + "    DATABASE_URL: {need: files, field: secretKey}\n    X: {need: db, field: bucket}\nneeds:\n  files: {type: objectStorage}\n  db: {type: mysql, version: \"8.4\"}\nupdate:\n  from: \">=1.0.0\"\n  migration: {rolling: true, reversible: false}\n",
			"secret.keys.X: only an objectStorage need gives bucket"},
	} {
		d, err := Parse([]byte(tc.description))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := strings.Join(d.Validate("1.0.0"), "\n"); !strings.Contains(got, tc.says) {
			t.Errorf("%s: %s", tc.name, got)
		}
	}
}

// An address nobody gave makes an empty key and a problem, never the
// scheme alone.
func TestAKeyFromAnAddressNobodyGaveIsEmpty(t *testing.T) {
	b, err := os.ReadFile("../../examples/stacks/notes/stack.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, err := Parse([]byte(strings.Replace(string(b), "    DATABASE_URL: {need: database}\n", "    DATABASE_URL: {need: database}\n    PUBLIC_URL: {address: web}\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	p := d.Plan("notes", stackFrom(t, "release: ./notes\ncontext: lab\nprofile: evaluation\n"), platform.Cluster)
	if k := key(p, "PUBLIC_URL"); k.From != Empty || k.Value != "" {
		t.Errorf("PUBLIC_URL = %+v, want it empty", k)
	}
	if len(p.Problems) == 0 {
		t.Error("the missing address is not a problem")
	}
	p = d.Plan("notes", stackFrom(t, "release: ./notes\ncontext: lab\nprofile: evaluation\ninputs: {address: notes.acme.com}\n"), platform.Cluster)
	if k := key(p, "PUBLIC_URL"); k.From != FromInput || k.Value != "https://notes.acme.com" {
		t.Errorf("PUBLIC_URL = %+v", k)
	}
}

// A key that must never be replaced is lost when it was made here and is
// gone, or when the whole Secret is gone; not when the chart only now asks
// for it.
func TestLostKeys(t *testing.T) {
	d := describe(t, "../../examples/stacks/notes/stack.yaml")
	p := d.Plan("notes", stackFrom(t, "release: ./notes\ncontext: lab\nprofile: evaluation\ninputs: {address: notes.acme.com}\n"), platform.Cluster)
	full := map[string][]byte{"DATABASE_URL": []byte("u"), "SESSION_SECRET": []byte("s"), "ENCRYPTION_KEY": []byte("e")}
	if got := p.Made(full); strings.Join(got, ",") != "ENCRYPTION_KEY,SESSION_SECRET" {
		t.Errorf("made = %v", got)
	}
	for _, c := range []struct {
		name     string
		existing map[string][]byte
		made     []string
		want     string
	}{
		{"nothing missing", full, []string{"ENCRYPTION_KEY", "SESSION_SECRET"}, ""},
		{"the replaceable key gone", map[string][]byte{"ENCRYPTION_KEY": []byte("e")}, []string{"ENCRYPTION_KEY", "SESSION_SECRET"}, ""},
		{"the never key gone", map[string][]byte{"SESSION_SECRET": []byte("s")}, []string{"ENCRYPTION_KEY", "SESSION_SECRET"}, "ENCRYPTION_KEY"},
		{"the never key new to this version", map[string][]byte{"SESSION_SECRET": []byte("s")}, []string{"SESSION_SECRET"}, ""},
		{"the Secret gone", nil, nil, "ENCRYPTION_KEY"},
	} {
		if got := strings.Join(p.Lost(c.existing, c.made), ","); got != c.want {
			t.Errorf("%s: lost %q, want %q", c.name, got, c.want)
		}
	}
}

// The record of what Differently wrote tells a key a later description no
// longer reads from one someone else put there: a written key is stale, a
// generated one is kept, and one in neither record is left and named apart.
func TestStaleKeys(t *testing.T) {
	d := describe(t, "../../examples/stacks/notes/stack.yaml")
	p := d.Plan("notes", stackFrom(t, "release: ./notes\ncontext: lab\nprofile: evaluation\ninputs: {address: notes.acme.com}\n"), platform.Cluster)
	full := map[string][]byte{"DATABASE_URL": []byte("u"), "SESSION_SECRET": []byte("s"), "ENCRYPTION_KEY": []byte("e")}
	if got := strings.Join(Written(p.Keys, full), ","); got != "DATABASE_URL" {
		t.Errorf("written = %q: only what comes from the needs, inputs and supplied credentials", got)
	}
	// What an earlier version wrote: SMTP_HOST from an input, SMTP_PASS
	// supplied, OLD_TOKEN generated, and HAND_KEY put there by a person.
	held := map[string][]byte{"DATABASE_URL": []byte("u"), "SESSION_SECRET": []byte("s"), "ENCRYPTION_KEY": []byte("e"),
		"SMTP_HOST": []byte("smtp"), "SMTP_PASS": []byte("p"), "OLD_TOKEN": []byte("t"), "HAND_KEY": []byte("h")}
	written := []string{"DATABASE_URL", "SMTP_HOST", "SMTP_PASS", "GONE_ALREADY"}
	made := []string{"ENCRYPTION_KEY", "OLD_TOKEN", "SESSION_SECRET"}
	stale, kept := Stale(p.Keys, held, written, made)
	if strings.Join(stale, ",") != "SMTP_HOST,SMTP_PASS" || strings.Join(kept, ",") != "OLD_TOKEN" {
		t.Errorf("stale %v, kept %v", stale, kept)
	}
	if got := strings.Join(Unread(p.Keys, held, written, made), ","); got != "HAND_KEY" {
		t.Errorf("unread = %q", got)
	}
	// With no record, nothing is stale: every key the description does not
	// read is someone else's until Differently has written down its own.
	if stale, kept := Stale(p.Keys, held, nil, nil); len(stale)+len(kept) != 0 {
		t.Errorf("stale %v, kept %v with no record", stale, kept)
	}
	if got := strings.Join(Unread(p.Keys, held), ","); got != "HAND_KEY,OLD_TOKEN,SMTP_HOST,SMTP_PASS" {
		t.Errorf("unread with no record = %q", got)
	}
}

// A container service runs nothing beside the application: a trial there
// takes managed needs, which the recipes size at their smallest tier for
// the evaluation profile, and a container is refused with the reason. On a
// cluster a trial keeps its containers.
func TestATrialOnAContainerServiceTakesManagedNeeds(t *testing.T) {
	d := describe(t, "../../examples/stacks/notes/stack.yaml")
	trial := "release: ./notes\ntarget: prod\nprofile: evaluation\ninputs: {address: notes.acme.com}\n"
	if how := need(d.Plan("notes", stackFrom(t, trial), platform.Cluster), "database").How; how != Container {
		t.Errorf("a trial on a cluster: %s", how)
	}
	for _, on := range []platform.Name{platform.ECS, platform.CloudRun, platform.ContainerApps} {
		p := d.Plan("notes", stackFrom(t, trial), on)
		if how := need(p, "database").How; how != Managed || len(p.Problems) > 0 {
			t.Errorf("a trial on %s: %s %v", on, how, p.Problems)
		}
		p = d.Plan("notes", stackFrom(t, trial+"needs:\n  database: {provider: container}\n"), on)
		problems := strings.Join(p.Problems, "\n")
		for _, want := range []string{"needs.database: provider: container runs the mysql beside the application on its Kubernetes cluster", "this stack runs on " + on.Title(), "smallest tier", "runsOn: cluster"} {
			if !strings.Contains(problems, want) {
				t.Errorf("on %s, problems lack %q:\n%s", on, want, problems)
			}
		}
	}
	// Other profiles were managed already, everywhere.
	small := "release: ./notes\ntarget: prod\nprofile: small\ninputs: {address: notes.acme.com}\n"
	if how := need(d.Plan("notes", stackFrom(t, small), platform.ECS), "database").How; how != Managed {
		t.Errorf("small on ECS: %s", how)
	}
}

// A stack's ingress names the IngressClass and the certificate issuer of
// a cluster. Off a cluster the way in is the platform's own, so the
// setting is refused rather than taken and ignored, as storage is on a
// cluster.
func TestIngressIsRefusedOffACluster(t *testing.T) {
	d := describe(t, "../../examples/stacks/notes/stack.yaml")
	issuer := "letsencrypt-staging"
	stack := Stack{Release: "./notes", Target: "prod", Profile: "small", Inputs: map[string]string{"address": "notes.acme.com"}, Ingress: &StackIngress{Issuer: &issuer}}
	for n, title := range map[platform.Name]string{platform.ECS: "Amazon ECS on AWS Fargate", platform.CloudRun: "Google Cloud Run", platform.ContainerApps: "Azure Container Apps"} {
		want := "ingress is for a stack on a cluster, where it names the IngressClass and the certificate issuer; on " + title + " the way in and its certificate are the platform's own: take ingress out"
		if got := strings.Join(d.Plan("notes", stack, n).Problems, "\n"); !strings.Contains(got, want) {
			t.Errorf("%s: problems %q lack %q", n, got, want)
		}
	}
	if got := strings.Join(d.Plan("notes", stack, platform.Cluster).Problems, "\n"); strings.Contains(got, "ingress is for a stack on a cluster") {
		t.Errorf("a cluster refuses ingress: %s", got)
	}
}
