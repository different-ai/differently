package chart

import (
	"os"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestParseRejectsWhatItDoesNotKnow(t *testing.T) {
	for _, tc := range []struct{ name, yaml, says string }{
		{"a field", "release: notes\nschedules: {}\n", `unknown field "schedules"`},
		{"a form's field", "release: notes\nvalues:\n  a: {inputs: address}\n", `unknown field "inputs"`},
		{"a list", "release: notes\nvalues:\n  a: [1, 2]\n", "a list is not a value the description can set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("err = %v, want it to say %q", err, tc.says)
			}
		})
	}
}

func TestAPlainValueKeepsItsType(t *testing.T) {
	d, err := Parse([]byte("release: notes\nvalues:\n  replicas: 2\n  ingress.enabled: true\n  name: web\n"))
	if err != nil {
		t.Fatal(err)
	}
	if v := d.Values["replicas"]; !v.Plain || v.Literal != float64(2) {
		t.Errorf("replicas = %+v", v)
	}
	if v := d.Values["ingress.enabled"]; !v.Plain || v.Literal != true {
		t.Errorf("ingress.enabled = %+v", v)
	}
	if v := d.Values["name"]; !v.Plain || v.Literal != "web" {
		t.Errorf("name = %+v", v)
	}
}

func TestValidate(t *testing.T) {
	const good = `
release: notes
secret:
  value: secret.existingSecret
  keys:
    DATABASE_URL: {need: database, tlsQuery: sslaccept=strict&sslcert=/etc/notes/ca.pem}
    REDIS_URL: {need: cache}
    CA_BUNDLE: {needs: [database, cache], field: caCertificate}
    SESSION_SECRET: {generate: 32-bytes, rotate: restart}
    SMTP_PASSWORD: {optional: true}
needs:
  database: {type: mysql, version: "8.4"}
  cache: {type: redis, optional: true}
inputs:
  address: {description: Where people open it.}
addresses:
  web: {}
values:
  publicUrl: {address: web}
  ingress.host: {address: web, field: host}
  database.host: {need: database, field: host}
profiles:
  production: {needs: [cache]}
parts:
  search:
    values: {search.enabled: true}
    keys: {SEARCH_KEY: {generate: 16-bytes, rotate: never}}
update:
  from: ">=1.0.0"
  migration: {rolling: false, reversible: false}
`
	d, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if bad := d.Validate("1.4.2"); len(bad) != 0 {
		t.Fatalf("a good description has problems: %v", bad)
	}
	// The other verifying forms: libpq's, MySQL's own, and Prisma's for
	// PostgreSQL, where sslmode=require turns TLS on and sslaccept=strict
	// checks the certificate.
	for _, query := range []string{"sslmode=verify-full&sslrootcert=/etc/notes/ca.pem", "ssl-mode=VERIFY_IDENTITY", "sslmode=require&sslaccept=strict&sslcert=/etc/notes/ca.pem"} {
		d, err := Parse([]byte(strings.Replace(good, "tlsQuery: sslaccept=strict&sslcert=/etc/notes/ca.pem", "tlsQuery: "+query, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if bad := d.Validate("1.4.2"); len(bad) != 0 {
			t.Errorf("tlsQuery %s: %v", query, bad)
		}
	}

	for _, tc := range []struct{ name, from, to, says string }{
		{"no Secret value", "  value: secret.existingSecret\n", "", "secret.value: name the chart value"},
		{"unknown need type", "type: redis", "type: memcached", `needs.cache.type: "memcached" is not one of`},
		{"database with no version", `, version: "8.4"`, "", "needs.database.version: say which mysql version"},
		{"a missing input", "publicUrl: {address: web}", "publicUrl: {input: domain}", "values.publicUrl: there is no input domain"},
		{"a missing need", "{need: cache}", "{need: queue}", "secret.keys.REDIS_URL: there is no need queue"},
		{"a connection in a chart value", "database.host: {need: database, field: host}", "database.url: {need: database}", "carries a password, so it belongs in secret.keys"},
		{"a generated chart value", "publicUrl: {address: web}", "publicUrl: {generate: 32-bytes, rotate: never}", "a generated value is a secret"},
		{"generate with no rotate", "{generate: 32-bytes, rotate: restart}", "{generate: 32-bytes}", "secret.keys.SESSION_SECRET.rotate: say restart"},
		{"too short to generate", "32-bytes, rotate: restart", "8-bytes, rotate: restart", "write a size from 16-bytes to 64-bytes"},
		{"a fixed Secret key", "SMTP_PASSWORD: {optional: true}", "SMTP_PASSWORD: hunter2", "a Secret key is not a place for a fixed value"},
		{"two forms at once", "publicUrl: {address: web}", "publicUrl: {address: web, input: address}", "use one of a plain value, input, address, need or generate"},
		{"an unused need", "    REDIS_URL: {need: cache}\n", "", "needs.cache: no Secret key takes its connection"},
		{"a profile nobody can ask for", "  production:", "  large:", "profiles.large: a profile is evaluation, small or production"},
		{"a profile needing what is always needed", "needs: [cache]", "needs: [database]", "database is always needed"},
		{"no update path", `  from: ">=1.0.0"`, "", "update.from: say the oldest version"},
		{"an update path from the future", ">=1.0.0", ">=2.0.0", "2.0.0 is newer than the chart's own version 1.4.2"},
		{"migration left unsaid", "  migration: {rolling: false, reversible: false}\n", "", "update.migration: the application has a database"},
		{"reversible left unsaid", "{rolling: false, reversible: false}", "{rolling: false}", "update.migration.reversible: say true"},
		{"tlsQuery on a cache", "REDIS_URL: {need: cache}", "REDIS_URL: {need: cache, tlsQuery: ssl=true}", "secret.keys.REDIS_URL.tlsQuery: is for a mysql or postgres need; cache is redis"},
		{"tlsQuery on one field", "database.host: {need: database, field: host}", "database.host: {need: database, field: host, tlsQuery: ssl=true}", "values.database.host.tlsQuery: belongs with a need's whole connection URL"},
		{"tlsQuery with a ?", "tlsQuery: sslaccept=strict&sslcert=/etc/notes/ca.pem", "tlsQuery: '?sslaccept=strict'", "write it as a URL query without the ?"},
		{"tlsQuery that would need escaping", "tlsQuery: sslaccept=strict&sslcert=/etc/notes/ca.pem", "tlsQuery: 'ssl={\"rejectUnauthorized\":true}'", "write it as a URL query without the ?"},
		// Encryption without the check is refused: a managed database is
		// reached only with its certificate and name verified.
		{"tlsQuery that accepts any certificate", "sslaccept=strict&", "sslaccept=accept_invalid_certs&", "sslaccept=accept_invalid_certs does not check the server's certificate"},
		{"tlsQuery that checks no name", "sslaccept=strict&", "sslmode=verify-ca&", "sslmode=verify-ca does not check"},
		{"tlsQuery that encrypts only", "sslaccept=strict&", "sslmode=require&", "sslmode=require does not check"},
		{"tlsQuery that only turns TLS on", "sslaccept=strict&", "ssl=true&", "ssl=true does not check"},
		{"tlsQuery that weakens a strict one", "sslaccept=strict&", "sslaccept=strict&sslmode=prefer&", "sslmode=prefer does not check"},
		{"tlsQuery with no TLS mode", "tlsQuery: sslaccept=strict&sslcert=/etc/notes/ca.pem", "tlsQuery: charset=utf8mb4", "it names no TLS mode"},
		{"a bundle with a single need", "{needs: [database, cache], field: caCertificate}", "{needs: [database], need: cache, field: caCertificate}", "use need or needs, not both"},
		{"a bundle without its field", "{needs: [database, cache], field: caCertificate}", "{needs: [database, cache], field: host}", "takes field: caCertificate"},
		{"a bundle of a missing need", "{needs: [database, cache], field: caCertificate}", "{needs: [database, queue], field: caCertificate}", "there is no need queue"},
		{"a bundle in a chart value", "  database.host: {need: database, field: host}\n", "  database.host: {need: database, field: host}\n  ca: {needs: [database], field: caCertificate}\n", "belongs in a Secret's keys"},
		{"a part requiring a missing part", "    values: {search.enabled: true}", "    requires: [index]\n    values: {search.enabled: true}", "parts.search.requires: there is no part index"},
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
}

// The description written for OpenWork's own chart must stay one the check
// reads, since the chart it describes is in another repository and no test
// here renders it.
func TestTheOpenWorkDescriptionReads(t *testing.T) {
	b, err := os.ReadFile("../../examples/stacks/openwork/stack.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if bad := d.Validate("0.2.0"); len(bad) != 0 {
		t.Fatalf("problems: %v", bad)
	}
}

func TestPin(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/acme/app@sha256:abc":     "digest",
		"ghcr.io/acme/app:1.2.3@sha256:a": "digest",
		"ghcr.io/acme/app:1.2.3":          "tag",
		"registry:5000/acme/app":          "",
		"ghcr.io/acme/app":                "",
		"ghcr.io/acme/app:latest":         "",
		"ghcr.io/acme/app:main":           "",
		"":                                "",
	} {
		if how, _ := pin(image); how != want {
			t.Errorf("pin(%q) = %q, want %q", image, how, want)
		}
	}
}

func TestBundledKind(t *testing.T) {
	for image, want := range map[string]string{
		"mysql:8.4":                             "MySQL",
		"docker.io/library/postgres:17":         "PostgreSQL",
		"bitnami/redis-cluster:7":               "Redis",
		"valkey/valkey:8":                       "Valkey",
		"ghcr.io/acme/notes:1.0":                "",
		"ghcr.io/acme/mysqlproxy:1.0":           "",
		"registry.example.com/redis@sha256:abc": "Redis",
	} {
		if got := bundledKind(image); got != want {
			t.Errorf("bundledKind(%q) = %q, want %q", image, got, want)
		}
	}
}

// The three setup files in the OpenWork example ask only for what the
// description offers: its profiles, parts, inputs and needs.
func TestTheOpenWorkInstallsAskForWhatTheDescriptionOffers(t *testing.T) {
	b, err := os.ReadFile("../../examples/stacks/openwork/stack.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, level := range []string{"accept", "adjust", "replace"} {
		t.Run(level, func(t *testing.T) {
			b, err := os.ReadFile("../../examples/stacks/openwork/install/" + level + "/differently.yaml")
			if err != nil {
				t.Fatal(err)
			}
			var file struct {
				Targets map[string]any `json:"targets"`
				Stacks  map[string]struct {
					Release string            `json:"release"`
					Version string            `json:"version"`
					Target  string            `json:"target"`
					Profile string            `json:"profile"`
					Parts   []string          `json:"parts"`
					Inputs  map[string]any    `json:"inputs"`
					Needs   map[string]any    `json:"needs"`
					Values  map[string]any    `json:"values"`
					Secrets map[string]string `json:"secrets"`
					Files   []string          `json:"files"`
				} `json:"stacks"`
			}
			if err := yaml.Unmarshal(b, &file); err != nil {
				t.Fatal(err)
			}
			s, ok := file.Stacks["openwork"]
			if !ok {
				t.Fatal("no stacks.openwork")
			}
			if _, ok := file.Targets[s.Target]; !ok {
				t.Errorf("target %q is not one of the file's targets", s.Target)
			}
			if _, ok := d.Profiles[s.Profile]; !ok {
				t.Errorf("profile %q is not in the description", s.Profile)
			}
			eff := d.with(s.Parts)
			for _, p := range s.Parts {
				if _, ok := d.Parts[p]; !ok {
					t.Errorf("part %q is not in the description", p)
				}
			}
			for name := range s.Inputs {
				if _, ok := eff.Inputs[name]; !ok {
					t.Errorf("input %q is not in the description", name)
				}
			}
			for name, in := range eff.Inputs {
				if _, ok := s.Inputs[name]; !ok && !in.Optional {
					t.Errorf("input %q is required and not given", name)
				}
			}
			for name := range s.Needs {
				if _, ok := eff.Needs[name]; !ok {
					t.Errorf("need %q is not in the description", name)
				}
			}
			for key, ref := range s.Secrets {
				if src, ok := eff.Secret.Keys[key]; !ok || src.kind() != "" {
					t.Errorf("secret %q is not a key the description leaves to the customer", key)
				}
				if !strings.HasPrefix(ref, "secret:") && !strings.HasPrefix(ref, "env:") && !strings.HasPrefix(ref, "file:") {
					t.Errorf("secret %q is %q, not a credential reference", key, ref)
				}
			}
			for _, f := range s.Files {
				if _, err := os.Stat("../../examples/stacks/openwork/install/" + level + "/" + f); err != nil {
					t.Errorf("file %s: %v", f, err)
				}
			}
		})
	}
}
