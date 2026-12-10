package chart

import (
	"bytes"
	"encoding/pem"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Verified TLS to a need. A managed database or cache hands the
// application a connection that requires TLS, with the server's
// certificate checked against a certificate authority and its host name
// checked against the address: never encryption alone.
//
// The URL of a managed mysql or postgres need carries the query that says
// so in the form most of its drivers read (VerifiedTLSQuery). A driver that
// spells it differently is told with the description's tlsQuery, which must
// itself be one of the verifying forms (strictTLS). The certificate
// authority is a file: the need hands it out as caCertificate, written into
// a Secret key that the chart mounts (NeedFiles), and the application finds
// it through a variable such as NODE_EXTRA_CA_CERTS or the driver's own
// parameter (sslrootcert=, sslcert=) in the tlsQuery.

// VerifiedTLSQuery is the query a managed need's URL carries when the
// description gives none of its own: what makes the common drivers of the
// type verify the server's certificate and its name. "" for a type whose
// URL says it another way (rediss://).
func VerifiedTLSQuery(needType string) string {
	switch needType {
	case "postgres":
		// libpq and every driver that reads its URLs: psql, pgx, psycopg,
		// node-postgres, the JDBC driver.
		return "sslmode=verify-full"
	case "mysql":
		// Prisma's form, which OpenWork's own MySQL client reads too. MySQL
		// has no URL form all its drivers share.
		return "sslaccept=strict"
	}
	return ""
}

// tlsModes are the URL parameters drivers read to decide whether and how to
// use TLS, by lower-cased name, and the values of each that verify both
// the certificate and the host name. A parameter with no verifying value
// turns verification off or leaves it out.
var tlsModes = map[string][]string{
	"sslaccept": {"strict"},
	"sslmode":   {"verify-full"},
	// MySQL's own URI form and its JDBC spelling.
	"ssl-mode": {"verify_identity"},
	"ssl_mode": {"verify_identity"},
	// Turn TLS on or off, or skip the check, without saying how to verify.
	"ssl":                     nil,
	"tls":                     nil,
	"usessl":                  nil,
	"requiressl":              nil,
	"verifyservercertificate": nil,
	"rejectunauthorized":      nil,
	"sslverify":               nil,
	"ssl-verify-server-cert":  nil,
}

// strictTLS says why a description's tlsQuery would not verify the server,
// "" when it does: every TLS parameter it names takes a verifying value,
// and at least one is named.
func strictTLS(query string) string {
	values, err := url.ParseQuery(query)
	if err != nil {
		return "write it as a URL query without the ?"
	}
	strict := false
	// Prisma checks a PostgreSQL server with sslaccept=strict, needs
	// sslmode=require to use TLS at all, and reads verify-full as prefer.
	prisma := slices.ContainsFunc(values["sslaccept"], func(v string) bool { return strings.EqualFold(v, "strict") })
	for _, name := range sortedKeys(values) {
		allowed, mode := tlsModes[strings.ToLower(name)]
		if !mode {
			continue
		}
		for _, v := range values[name] {
			if prisma && strings.EqualFold(name, "sslmode") && strings.EqualFold(v, "require") {
				continue
			}
			if !slices.Contains(allowed, strings.ToLower(v)) {
				return fmt.Sprintf("%s=%s does not check the server's certificate and its name, and a managed database is reached only that way. Use sslaccept=strict, sslmode=verify-full or ssl-mode=VERIFY_IDENTITY, whichever the application's driver reads", name, v)
			}
			strict = true
		}
	}
	if !strict {
		return "it names no TLS mode, so the driver may connect without checking the server. Add sslaccept=strict, sslmode=verify-full or ssl-mode=VERIFY_IDENTITY, whichever the application's driver reads"
	}
	return ""
}

// bundleSource says what is wrong with a {needs: [...], field:
// caCertificate} source, "" when nothing is.
func bundleSource(all *Description, s Source, secret bool) string {
	switch {
	case s.Need != "":
		return "use need or needs, not both"
	case secret && s.Field != "caCertificate":
		return "needs gives one bundle of certificate authorities, so it takes field: caCertificate"
	case !secret && s.Field == "caCertificate":
		return "a certificate authority bundle is a file the chart mounts, so it belongs in a Secret's keys; a chart value takes field: hasCaCertificate, whether the bundle holds any"
	case !secret && s.Field != HasCACertificate:
		return "in a chart value, needs takes field: hasCaCertificate, whether the bundle of their authorities holds any"
	}
	seen := map[string]bool{}
	for _, name := range s.Needs {
		n, ok := all.Needs[name]
		switch {
		case !ok:
			return "there is no need " + name
		case seen[name]:
			return "needs names " + name + " twice"
		case !databaseTypes[n.Type] && n.Type != "redis":
			return fmt.Sprintf("%s is %s, which has no certificate authority to trust", name, n.Type)
		}
		seen[name] = true
	}
	return ""
}

// HasCACertificate is the field of a chart value that says whether the
// named needs have certificate authorities of their own: true when their
// bundle (field caCertificate) holds any. A chart that mounts the bundle
// only when it has something in it (OpenWork's customCa.enabled) takes it,
// so an application with no managed database or cache is pointed at no
// empty file.
const HasCACertificate = "hasCaCertificate"

// hasAuthorities is that value, known from the plan alone: only a need the
// cloud runs for the stack has authorities of its own. Every managed
// database and cache names them, or it is never handed to the application
// (needs.Connection.CheckVerified); a container or an existing need gives
// none, and so does one the stack does without.
func hasAuthorities(src Source, how map[string]NeedUse) bool {
	names := src.Needs
	if src.Need != "" {
		names = []string{src.Need}
	}
	for _, n := range names {
		if how[n].How == Managed {
			return true
		}
	}
	return false
}

// caBundle joins certificate authorities into one PEM file, each
// certificate once, in the order given. A need with none adds nothing.
func caBundle(pems []string) string {
	var out bytes.Buffer
	seen := map[string]bool{}
	for _, p := range pems {
		rest := []byte(p)
		for {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			if block.Type != "CERTIFICATE" || seen[string(block.Bytes)] {
				continue
			}
			seen[string(block.Bytes)] = true
			_ = pem.Encode(&out, block)
		}
	}
	return out.String()
}

// NeedFile is a file a need hands the application: the certificate
// authority bundle of a managed database or cache. It is public, not a
// secret. It is written as a key of one of the stack's Secrets, and the
// chart mounts that key as a file. A platform without Kubernetes reads the
// mount from the chart's portable form (PortableMount.Files) and puts the
// file there by its own means.
type NeedFile struct {
	// Needs are the needs whose authorities the file holds.
	Needs []string `json:"needs"`
	// Secret is the Kubernetes Secret it is written into; Key, its key.
	Secret string `json:"secret"`
	Key    string `json:"key"`
}

// NeedFiles lists the files the stack's needs hand out, Secret by Secret.
func (p *Deployment) NeedFiles() []NeedFile {
	var out []NeedFile
	for _, s := range p.AllSecrets() {
		for _, k := range s.Keys {
			if k.From != FromNeed || k.Field != "caCertificate" {
				continue
			}
			out = append(out, NeedFile{Needs: k.needs(), Secret: s.Name, Key: k.Key})
		}
	}
	return out
}

// needs are the needs a key takes its value from.
func (k KeyUse) needs() []string {
	if len(k.Needs) > 0 {
		return k.Needs
	}
	if k.Need == "" {
		return nil
	}
	return []string{k.Need}
}
