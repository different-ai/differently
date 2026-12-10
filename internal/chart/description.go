// Package chart reads a Helm chart the way Differently will deploy one, and
// reports where the chart does not meet the chart contract
// (docs/stacks/chart-contract.md).
//
// The chart itself is ordinary Helm. The only file of Differently's own is
// the description, stack.yaml, kept beside Chart.yaml: it says what the
// application needs and which chart values and Secret keys take it.
package chart

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
	"sigs.k8s.io/yaml"
)

// DescriptionFile is the description's name inside a chart.
const DescriptionFile = "stack.yaml"

// Description is stack.yaml.
type Description struct {
	// Release names the application, as a stack's `release` does.
	Release string `json:"release"`
	// Secret is the main Kubernetes Secret the chart reads, named after the
	// stack.
	Secret Secret `json:"secret"`
	// Secrets are the other Secrets the chart reads, by a short name: one a
	// part of the application keeps to itself. Each is written as
	// STACK-NAME.
	Secrets map[string]Secret `json:"secrets,omitempty"`
	// ServiceAccount names the chart values that take the name of the
	// Kubernetes service account Differently makes for the application. On
	// a cluster, the stack identity is federated to it.
	ServiceAccount *ServiceAccount `json:"serviceAccount,omitempty"`
	// Needs are what the application needs from outside its own containers:
	// a database, a cache.
	Needs map[string]Need `json:"needs,omitempty"`
	// Inputs are what the person installing must say.
	Inputs map[string]Input `json:"inputs,omitempty"`
	// Addresses are the public names the application answers on.
	Addresses map[string]Address `json:"addresses,omitempty"`
	// Values sets chart values, by dotted path.
	Values map[string]Source `json:"values,omitempty"`
	// Profiles are the sizes the chart knows: evaluation, small, production.
	Profiles map[string]Profile `json:"profiles,omitempty"`
	// Parts are the optional pieces a person can turn on.
	Parts map[string]Part `json:"parts,omitempty"`
	// Ingress names the chart values of the application's Ingress, for a
	// chart that is reached from outside the cluster.
	Ingress *IngressValues `json:"ingress,omitempty"`
	// PullSecrets names the chart value that takes the image pull Secrets,
	// for a chart whose images are in a private registry.
	PullSecrets PullSecrets `json:"pullSecrets,omitempty"`
	// Update says which versions may move to this one and what the
	// migration does to them.
	Update Update `json:"update"`
	// FirstRun are the steps a person takes once the application is
	// installed, such as the first administrator's sign-in: differently
	// apply and status say them, with each address as its URL and each
	// key as the person's own command that reads it.
	FirstRun []FirstRunStep `json:"firstRun,omitempty"`
}

// FirstRunStep is one step a person takes once the application is
// installed: a line to read, and at most one thing it points at, an
// address to open or a Secret key to read. A key's value is never printed:
// Differently says the command that reads it, which runs with the person's
// own access.
type FirstRunStep struct {
	// Text is the line the person reads.
	Text string `json:"text"`
	// Address is one of the addresses, opened at Path.
	Address string `json:"address,omitempty"`
	Path    string `json:"path,omitempty"`
	// Key is a key of the main Secret, or of the Secret named in Secret,
	// one of secrets.
	Key    string `json:"key,omitempty"`
	Secret string `json:"secret,omitempty"`
}

// firstRunTextLimit is the longest line a first-run step may have.
const firstRunTextLimit = 200

// IngressValues names the chart values Differently sets so that every
// application is reached the same way on every cluster: through the
// cluster's ingress controller, with a certificate cert-manager issues.
type IngressValues struct {
	// Class is the chart value that takes the IngressClass name.
	Class string `json:"class"`
	// Annotations is the chart value that takes the Ingress's annotations,
	// a map. The certificate issuer is named there.
	Annotations string `json:"annotations,omitempty"`
	// TLS is the chart value that takes the Ingress's tls list:
	// [{secretName: NAME, hosts: [HOST]}].
	TLS string `json:"tls,omitempty"`
	// TLSSecret is the chart value that takes the certificate Secret's name
	// alone, for an Ingress whose tls entry the chart writes itself. A
	// block names one of TLS and TLSSecret, never both.
	TLSSecret string `json:"tlsSecret,omitempty"`
}

// certificate is the field and the chart value that take the Ingress's
// certificate, in whichever form the block names; "" when it names none.
func (in *IngressValues) certificate() (field, path string) {
	switch {
	case in == nil:
		return "", ""
	case in.TLS != "":
		return "tls", in.TLS
	case in.TLSSecret != "":
		return "tlsSecret", in.TLSSecret
	}
	return "", ""
}

// fields are the block's chart values by field name, in a fixed order.
func (in *IngressValues) fields() [][2]string {
	return [][2]string{{"class", in.Class}, {"annotations", in.Annotations}, {"tls", in.TLS}, {"tlsSecret", in.TLSSecret}}
}

// partTLSSecret is the name of the certificate Secret of a part's own
// Ingress: never the stack's own, STACK-tls, because cert-manager makes one
// Certificate for each Secret name, and two Ingresses that ask for
// different names under one Secret would take it from each other.
func partTLSSecret(stack, part string) string { return stack + "-" + part + "-tls" }

// PullSecrets names the chart value that takes a list of image pull
// Secrets, as Kubernetes writes it: [{name: NAME}]. Every pod of the chart
// must carry it.
type PullSecrets struct {
	Value string `json:"value,omitempty"`
}

// Secret names the chart value that takes an existing Secret's name, and the
// keys the chart reads from it.
type Secret struct {
	Value string `json:"value"`
	// Also are more chart values that take the same Secret's name.
	Also []string          `json:"also,omitempty"`
	Keys map[string]Source `json:"keys,omitempty"`
}

// paths are the chart values that take the Secret's name.
func (s Secret) paths() []string {
	if s.Value == "" {
		return s.Also
	}
	return append([]string{s.Value}, s.Also...)
}

// ServiceAccount names the chart value that takes the name of the
// application's Kubernetes service account, which Differently makes in the
// stack's namespace before Helm runs, and more values that take the same
// name, one for each part of the chart that runs pods of its own. On a
// cluster the stack identity, which every managed need grants on its own
// resource, is federated to that service account and to no other, so a pod
// that reaches a need with the cloud's identity instead of a key must run
// as it. It is optional: without it, needs are reached with what they hand
// out alone.
type ServiceAccount struct {
	Value string   `json:"value"`
	Also  []string `json:"also,omitempty"`
}

// paths are the chart values that take the service account's name.
func (s *ServiceAccount) paths() []string {
	if s == nil {
		return nil
	}
	return Secret{Value: s.Value, Also: s.Also}.paths()
}

// Need is one thing the application needs.
type Need struct {
	Type     string `json:"type"`
	Version  string `json:"version,omitempty"`
	Optional bool   `json:"optional,omitempty"`
	// API is, for an objectStorage need, the protocols the application can
	// reach its bucket with: s3 when none is written, or a list that holds
	// s3, such as [s3, azure-blob].
	API APIs `json:"api,omitempty"`
	// Bundled is set when the chart can run this itself: the chart value
	// that turns its own copy on and off.
	Bundled *Bundled `json:"bundled,omitempty"`
}

// Bundled names the boolean chart value that switches a bundled need.
type Bundled struct {
	Value string `json:"value"`
}

// Input is one thing the person installing must say.
type Input struct {
	Description string `json:"description"`
	// Example is what the check renders the chart with. Without one the
	// check uses a made-up value.
	Example  string `json:"example,omitempty"`
	Optional bool   `json:"optional,omitempty"`
}

// Address is one public name. The first has no subdomain.
type Address struct {
	Subdomain string `json:"subdomain,omitempty"`
}

// Profile is the chart values one size sets, and the optional needs that
// size cannot do without.
type Profile struct {
	Values map[string]Source `json:"values,omitempty"`
	Needs  []string          `json:"needs,omitempty"`
}

// Part is an optional piece: what it sets and what it adds to the needs,
// the inputs, the addresses and the Secret.
type Part struct {
	Description string            `json:"description,omitempty"`
	Requires    []string          `json:"requires,omitempty"`
	Values      map[string]Source `json:"values,omitempty"`
	Keys        map[string]Source `json:"keys,omitempty"`
	// Secrets are Secrets of the part's own, as the description's `secrets`.
	Secrets   map[string]Secret  `json:"secrets,omitempty"`
	Needs     map[string]Need    `json:"needs,omitempty"`
	Inputs    map[string]Input   `json:"inputs,omitempty"`
	Addresses map[string]Address `json:"addresses,omitempty"`
	// Ingress names the chart values of an Ingress the part renders
	// beside the application's own, with the same fields as the
	// description's ingress block. It names annotations and a certificate
	// exactly when that block does, so every Ingress is treated the same.
	Ingress *IngressValues `json:"ingress,omitempty"`
	// FirstRun are first-run steps of the part's own, said after the
	// description's when the part is on.
	FirstRun []FirstRunStep `json:"firstRun,omitempty"`
}

// Update is what an update from an older version involves.
type Update struct {
	// From is the oldest installed version that may update to this chart,
	// written ">=1.2.3".
	From      string     `json:"from"`
	Migration *Migration `json:"migration,omitempty"`
	// Feed is the address of the signed update feed the author publishes
	// on every release (docs/stacks/updates.md).
	Feed string `json:"feed,omitempty"`
	// Keys are the public keys that sign the feed, each "ed25519:BASE64".
	Keys []string `json:"keys,omitempty"`
}

// Migration says the two things about a schema change that decide how an
// update and a rollback may run. Both must be stated.
type Migration struct {
	// Rolling: the previous version's code works on the migrated schema, so
	// old and new pods may run side by side.
	Rolling *bool `json:"rolling"`
	// Reversible: the migration can be undone without restoring a snapshot.
	Reversible *bool `json:"reversible"`
}

// Source is where one chart value or Secret key comes from: a plain value,
// or one of the forms {input}, {address}, {need}, {generate}.
type Source struct {
	// Literal is the value when it was written plainly.
	Literal any  `json:"-"`
	Plain   bool `json:"-"`

	Input   string `json:"input,omitempty"`
	Address string `json:"address,omitempty"`
	Need    string `json:"need,omitempty"`
	// Needs are several needs whose certificate authorities make one
	// bundle, with field: caCertificate: one file the application trusts
	// for all of them, such as the one NODE_EXTRA_CA_CERTS names.
	Needs    []string `json:"needs,omitempty"`
	Field    string   `json:"field,omitempty"`
	Generate string   `json:"generate,omitempty"`
	Rotate   string   `json:"rotate,omitempty"`
	// TLSQuery is added to a database need's URL when the connection
	// requires TLS: how this application's driver is told to verify the
	// server, such as sslaccept=strict. Each driver spells it differently,
	// and only a form that verifies the certificate and its host name is
	// taken (strictTLS).
	TLSQuery string `json:"tlsQuery,omitempty"`
	// Optional marks a Secret key the application runs without.
	Optional    bool   `json:"optional,omitempty"`
	Description string `json:"description,omitempty"`
}

// UnmarshalJSON accepts a plain value or one of the forms.
func (s *Source) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	if len(b) > 0 && b[0] == '{' {
		type form Source
		var f form
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&f); err != nil {
			return err
		}
		*s = Source(f)
		return nil
	}
	if len(b) > 0 && b[0] == '[' {
		return fmt.Errorf("a list is not a value the description can set; set it in the chart's values.yaml")
	}
	s.Plain = true
	return json.Unmarshal(b, &s.Literal)
}

// MarshalJSON writes a plain value back as it was written.
func (s Source) MarshalJSON() ([]byte, error) {
	if s.Plain {
		return json.Marshal(s.Literal)
	}
	type form Source
	return json.Marshal(form(s))
}

// kind is which form a source uses; "" when it names none, which for a
// Secret key means the person installing supplies it.
func (s Source) kind() string {
	var kinds []string
	if s.Plain {
		kinds = append(kinds, "plain")
	}
	if s.Input != "" {
		kinds = append(kinds, "input")
	}
	if s.Address != "" {
		kinds = append(kinds, "address")
	}
	if s.Need != "" || len(s.Needs) > 0 {
		kinds = append(kinds, "need")
	}
	if s.Generate != "" {
		kinds = append(kinds, "generate")
	}
	switch len(kinds) {
	case 0:
		return ""
	case 1:
		return kinds[0]
	}
	return "several"
}

// takesField says whether a chart value or a Secret key takes the field of
// the need.
func (d *Description) takesField(need, field string) bool {
	takes := func(s Source) bool { return s.Need == need && s.Field == field }
	for _, s := range d.Secret.Keys {
		if takes(s) {
			return true
		}
	}
	for _, sec := range d.Secrets {
		for _, s := range sec.Keys {
			if takes(s) {
				return true
			}
		}
	}
	for _, s := range d.Values {
		if takes(s) {
			return true
		}
	}
	return false
}

// Parse reads a description and rejects fields it does not know.
func Parse(b []byte) (*Description, error) {
	var d Description
	if err := yaml.UnmarshalStrict(b, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// The need types a recipe exists or is planned for, and the profile names a
// stack may ask for.
var (
	needTypes     = map[string]bool{"mysql": true, "postgres": true, "redis": true, "sandboxes": true, ObjectStorage: true, CloudflareWorker: true, VercelFunction: true}
	databaseTypes = map[string]bool{"mysql": true, "postgres": true}
	profileNames  = map[string]bool{"evaluation": true, "small": true, "production": true}
	// What a need hands out. A source with no field is the whole connection.
	needFields = map[string]bool{"url": true, "host": true, "port": true, "database": true, "username": true, "password": true, "caCertificate": true, "tls": true, "key": true, "organization": true, "project": true, "template": true,
		"endpoint": true, "bucket": true, "region": true, "pathStyle": true, "accessKey": true, "secretKey": true, "api": true, "accountURL": true, "container": true}
	plainFields = map[string]bool{"host": true, "port": true, "database": true, "tls": true, "organization": true, "project": true, "template": true,
		"endpoint": true, "bucket": true, "region": true, "pathStyle": true, "api": true, "accountURL": true, "container": true}
	// What a sandboxes need hands out: this installation's address, a key
	// for the application's own project, and the names it works under. Only
	// the key is a secret.
	sandboxFields = map[string]bool{"url": true, "key": true, "organization": true, "project": true, "template": true}
	sandboxOnly   = map[string]bool{"key": true, "organization": true, "project": true, "template": true}
	// A named Secret is written as STACK-NAME, so the name is short and is
	// not one Differently uses for a Secret of its own.
	secretNameForm  = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,18}[a-z0-9])?$`)
	reservedSecrets = map[string]bool{"pull": true, "tls": true}
	// A tlsQuery is name=value pairs joined by &, with nothing that would
	// need escaping. A value may be an absolute path, for the file where
	// the chart mounts a certificate authority (sslrootcert=/etc/...).
	tlsQueryForm = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*=[A-Za-z0-9_./-]+(&[A-Za-z][A-Za-z0-9_.-]*=[A-Za-z0-9_./-]+)*$`)

	generateForm = regexp.MustCompile(`^(\d+)-bytes$`)
	fromForm     = regexp.MustCompile(`^>=\s*(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)$`)
	pathForm     = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
	keyForm      = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// with returns the description as it reads with the named parts turned on:
// each part's needs, inputs, addresses, values and keys added to the top
// level's. A part's value wins over the top level's.
func (d *Description) with(parts []string) *Description {
	out := *d
	out.Needs, out.Inputs, out.Addresses = copyMap(d.Needs), copyMap(d.Inputs), copyMap(d.Addresses)
	out.Values, out.Secret.Keys = copyMap(d.Values), copyMap(d.Secret.Keys)
	out.Secrets = copyMap(d.Secrets)
	out.FirstRun = append([]FirstRunStep(nil), d.FirstRun...)
	for _, name := range parts {
		p := d.Parts[name]
		out.FirstRun = append(out.FirstRun, p.FirstRun...)
		for k, v := range p.Needs {
			out.Needs[k] = v
		}
		for k, v := range p.Inputs {
			out.Inputs[k] = v
		}
		for k, v := range p.Addresses {
			out.Addresses[k] = v
		}
		for k, v := range p.Values {
			out.Values[k] = v
		}
		for k, v := range p.Keys {
			out.Secret.Keys[k] = v
		}
		for k, v := range p.Secrets {
			out.Secrets[k] = v
		}
	}
	return &out
}

// With is the description as it reads with the named parts turned on. A
// form built from a description, the local console's for one, asks here
// for the needs, inputs and Secret keys those parts add.
func (d *Description) With(parts []string) *Description { return d.with(parts) }

// Supplied reports whether a Secret key names no source of its own: the
// person installing gives it, as a credential reference.
func (s Source) Supplied() bool { return s.kind() == "" }

func copyMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Validate returns what is wrong with the description on its own, before
// the chart is rendered: one sentence each, naming the field.
func (d *Description) Validate(chartVersion string) []string {
	var bad []string
	add := func(format string, a ...any) { bad = append(bad, fmt.Sprintf(format, a...)) }

	if d.Release == "" {
		add("release: name the application")
	}
	switch {
	case d.Secret.Value == "":
		add("secret.value: name the chart value that takes an existing Secret's name")
	case !pathForm.MatchString(d.Secret.Value):
		add("secret.value: %q is not a chart value path such as secret.existingSecret", d.Secret.Value)
	}
	ingress := func(where string, in *IngressValues) {
		if in.Class == "" {
			add("%s.class: name the chart value that takes the IngressClass, such as ingress.className", where)
		}
		for _, f := range in.fields() {
			if f[1] != "" && !pathForm.MatchString(f[1]) {
				add("%s.%s: %q is not a chart value path such as ingress.className", where, f[0], f[1])
			}
		}
		if in.TLS != "" && in.TLSSecret != "" {
			add("%s: name tls or tlsSecret, not both: tls takes the whole tls list, tlsSecret the certificate Secret's name alone, for a chart that writes the list itself", where)
		}
	}
	if d.Ingress != nil {
		ingress("ingress", d.Ingress)
	}
	if v := d.PullSecrets.Value; v != "" && !pathForm.MatchString(v) {
		add("pullSecrets.value: %q is not a chart value path such as imagePullSecrets", v)
	}
	if sa := d.ServiceAccount; sa != nil {
		if sa.Value == "" {
			add("serviceAccount.value: name the chart value that takes the service account's name, such as serviceAccount.name")
		}
		for _, v := range sa.paths() {
			if !pathForm.MatchString(v) {
				add("serviceAccount: %q is not a chart value path such as serviceAccount.name", v)
			}
		}
	}
	for _, name := range sortedKeys(d.Profiles) {
		if !profileNames[name] {
			add("profiles.%s: a profile is evaluation, small or production", name)
		}
	}
	for _, name := range sortedKeys(d.Parts) {
		for _, r := range d.Parts[name].Requires {
			if _, ok := d.Parts[r]; !ok {
				add("parts.%s.requires: there is no part %s", name, r)
			}
		}
	}

	// Everything below is checked once with every part on, so a part's own
	// needs and inputs count.
	all := d.with(sortedKeys(d.Parts))
	for _, name := range sortedKeys(all.Needs) {
		n := all.Needs[name]
		switch {
		case n.Type == "":
			add("needs.%s.type: say what it is: mysql, postgres, redis, objectStorage, sandboxes, cloudflareWorker or vercelFunction", name)
		case !needTypes[n.Type]:
			add("needs.%s.type: %q is not one of mysql, postgres, redis, objectStorage, sandboxes, cloudflareWorker, vercelFunction", name, n.Type)
		case databaseTypes[n.Type] && n.Version == "":
			add("needs.%s.version: say which %s version the application is tested with", name, n.Type)
		}
		for _, problem := range apiProblems(n.Type, n.API) {
			add("needs.%s.api: %s", name, problem)
		}
		if n.Bundled != nil && !pathForm.MatchString(n.Bundled.Value) {
			add("needs.%s.bundled.value: name the chart value that turns the bundled copy on and off", name)
		}
	}
	for _, name := range sortedKeys(all.Inputs) {
		if all.Inputs[name].Description == "" {
			add("inputs.%s.description: say what to enter, in the words the person installing will read", name)
		}
	}

	if _, ok := all.Inputs[AddressInput]; len(all.Addresses) > 0 && !ok {
		add("addresses: every address is built from the input named %s; add it to inputs", AddressInput)
	}

	source := func(where string, s Source, secret bool) {
		kind := s.kind()
		switch kind {
		case "several":
			add("%s: use one of a plain value, input, address, need or generate", where)
			return
		case "input":
			if _, ok := all.Inputs[s.Input]; !ok {
				add("%s: there is no input %s", where, s.Input)
			}
		case "address":
			if _, ok := all.Addresses[s.Address]; !ok {
				add("%s: there is no address %s", where, s.Address)
			}
			if s.Field != "" && s.Field != "host" && s.Field != "url" {
				add("%s: an address gives url or host, not %s", where, s.Field)
			}
		case "need":
			if len(s.Needs) > 0 {
				if problem := bundleSource(all, s, secret); problem != "" {
					add("%s: %s", where, problem)
				}
				break
			}
			n, ok := all.Needs[s.Need]
			if !ok {
				add("%s: there is no need %s", where, s.Need)
			}
			if ok && IsEdgeNeed(n.Type) {
				if s.Field != "url" {
					add("%s: a %s gives its HTTP endpoint with field: url", where, n.Type)
				}
				break
			}
			// Object storage has fields of its own and no URL form.
			if problem := objectStorageSource(n, ok, s.Field); problem != "" {
				add("%s: %s", where, problem)
				break
			}
			if s.Field == HasCACertificate {
				switch {
				case secret:
					add("%s: hasCaCertificate is whether a need has certificate authorities, a chart value; a Secret key takes the authorities themselves with field: caCertificate", where)
				case ok && !databaseTypes[n.Type] && n.Type != "redis":
					add("%s: %s is %s, which has no certificate authority to trust", where, s.Need, n.Type)
				}
				break
			}
			if s.Field != "" && !needFields[s.Field] {
				add("%s: a need does not give %s", where, s.Field)
			}
			if ok && n.Type == "sandboxes" {
				switch {
				case s.Field == "":
					add("%s: say which part of the sandboxes need it takes with field: url, key, organization, project or template", where)
				case !sandboxFields[s.Field]:
					add("%s: a sandboxes need gives url, key, organization, project or template, not %s", where, s.Field)
				case s.Field == "key" && !secret:
					add("%s: a sandboxes need's key is a secret, so it belongs in a Secret's keys, not in a chart value", where)
				}
				break
			}
			if ok && sandboxOnly[s.Field] {
				add("%s: only a sandboxes need gives %s; %s is %s", where, s.Field, s.Need, n.Type)
			}
			if !secret && !plainFields[s.Field] {
				what := s.Field
				if what == "" {
					what = "connection"
				}
				add("%s: a need's %s carries a password, so it belongs in secret.keys, not in a chart value", where, what)
			}
		case "generate":
			m := generateForm.FindStringSubmatch(s.Generate)
			n := 0
			if m != nil {
				n, _ = strconv.Atoi(m[1])
			}
			if n < 16 || n > 64 {
				add("%s.generate: write a size from 16-bytes to 64-bytes", where)
			}
			if s.Rotate != "restart" && s.Rotate != "never" {
				add("%s.rotate: say restart (safe to replace, pods restart) or never (replacing it loses data)", where)
			}
			if !secret {
				add("%s: a generated value is a secret, so it belongs in secret.keys", where)
			}
		case "plain":
			if secret {
				add("%s: a Secret key is not a place for a fixed value; set it in the chart's values.yaml", where)
			}
		case "":
			if !secret {
				add("%s: give a value or one of input, address, need", where)
			}
		}
		if kind != "generate" && (s.Generate != "" || s.Rotate != "") {
			add("%s: rotate belongs with generate", where)
		}
		if kind != "need" && kind != "address" && s.Field != "" {
			add("%s: field belongs with need or address", where)
		}
		if s.TLSQuery != "" {
			n, ok := all.Needs[s.Need]
			switch {
			case kind != "need" || (s.Field != "" && s.Field != "url"):
				add("%s.tlsQuery: belongs with a need's whole connection URL", where)
			case ok && !databaseTypes[n.Type]:
				add("%s.tlsQuery: is for a mysql or postgres need; %s is %s", where, s.Need, n.Type)
			case !tlsQueryForm.MatchString(s.TLSQuery):
				add("%s.tlsQuery: write it as a URL query without the ?, such as sslaccept=strict or sslmode=verify-full", where)
			default:
				if problem := strictTLS(s.TLSQuery); problem != "" {
					add("%s.tlsQuery: %s", where, problem)
				}
			}
		}
		if !secret && s.Optional {
			add("%s: optional is for Secret keys", where)
		}
	}
	values := func(where string, m map[string]Source) {
		for _, path := range sortedKeys(m) {
			if !pathForm.MatchString(path) {
				add("%s: %q is not a chart value path such as ingress.web.host", where, path)
				continue
			}
			source(where+"."+path, m[path], false)
		}
	}
	keys := func(where string, m map[string]Source) {
		for _, key := range sortedKeys(m) {
			if !keyForm.MatchString(key) {
				add("%s: %q is not a Secret key name", where, key)
				continue
			}
			source(where+"."+key, m[key], true)
		}
	}
	values("values", d.Values)
	keys("secret.keys", d.Secret.Keys)
	// The other Secrets: each with its own chart value and its own keys. A
	// key belongs to one Secret, so a stack gives a supplied key by name.
	owner := map[string]string{}
	for key := range d.Secret.Keys {
		owner[key] = "secret"
	}
	for _, name := range sortedKeys(d.Parts) {
		for key := range d.Parts[name].Keys {
			owner[key] = "secret"
		}
	}
	named := map[string]string{}
	secrets := func(where string, m map[string]Secret) {
		for _, name := range sortedKeys(m) {
			at := where + "." + name
			sec := m[name]
			switch _, isNeed := all.Needs[name]; {
			case !secretNameForm.MatchString(name):
				add("%s: name it in lower-case letters, digits and hyphens, at most 20 characters; the Secret is written as STACK-%s", at, name)
			case reservedSecrets[name] || isNeed:
				add("%s: Differently writes a Secret of its own under that name; choose another", at)
			}
			if before, ok := named[name]; ok {
				add("%s: %s already describes a Secret named %s", at, before, name)
			}
			named[name] = at
			if sec.Value == "" {
				add("%s.value: name the chart value that takes this Secret's name", at)
			}
			for _, path := range sec.paths() {
				if !pathForm.MatchString(path) {
					add("%s: %q is not a chart value path such as worker.existingSecret", at, path)
				}
			}
			if len(sec.Keys) == 0 {
				add("%s.keys: list the keys the chart reads from this Secret", at)
			}
			keys(at+".keys", sec.Keys)
			for _, key := range sortedKeys(sec.Keys) {
				if other, ok := owner[key]; ok && other != at {
					add("%s.keys.%s: %s lists the same key; a key belongs to one Secret", at, key, other)
				}
				owner[key] = at
			}
		}
	}
	secrets("secrets", d.Secrets)
	for _, name := range sortedKeys(d.Profiles) {
		values("profiles."+name+".values", d.Profiles[name].Values)
		for _, need := range d.Profiles[name].Needs {
			switch n, ok := d.Needs[need]; {
			case !ok:
				add("profiles.%s.needs: there is no need %s outside the parts", name, need)
			case !n.Optional:
				add("profiles.%s.needs: %s is always needed; list only the optional needs this profile requires", name, need)
			}
		}
	}
	for _, name := range sortedKeys(d.Parts) {
		values("parts."+name+".values", d.Parts[name].Values)
		keys("parts."+name+".keys", d.Parts[name].Keys)
		secrets("parts."+name+".secrets", d.Parts[name].Secrets)
	}
	firstRun := func(where string, steps []FirstRunStep) {
		for i, step := range steps {
			at := fmt.Sprintf("%s[%d]", where, i)
			switch {
			case strings.TrimSpace(step.Text) == "":
				add("%s.text: say the step in the words the person will read", at)
			case strings.ContainsAny(step.Text, "\r\n"):
				add("%s.text: write the step on one line", at)
			case len(step.Text) > firstRunTextLimit:
				add("%s.text: keep the step to %d characters; a longer guide belongs in the chart's README", at, firstRunTextLimit)
			}
			if step.Address != "" && step.Key != "" {
				add("%s: a step opens an address or reads a key, not both; make two steps", at)
			}
			if step.Address != "" {
				if _, ok := all.Addresses[step.Address]; !ok {
					add("%s.address: there is no address %s", at, step.Address)
				}
			}
			if step.Path != "" {
				u, err := url.Parse(step.Path)
				switch {
				case step.Address == "":
					add("%s.path: belongs with address", at)
				case err != nil || !strings.HasPrefix(step.Path, "/") || u.Host != "" || u.Scheme != "" || strings.ContainsAny(step.Path, " \t"):
					add("%s.path: write a path on the address, such as /setup", at)
				}
			}
			if step.Secret != "" && step.Key == "" {
				add("%s.secret: belongs with key", at)
			}
			if step.Key == "" {
				continue
			}
			if step.Secret != "" {
				if _, ok := all.Secrets[step.Secret]; !ok {
					add("%s.secret: there is no Secret %s in secrets", at, step.Secret)
					continue
				}
			}
			// owner says which Secret holds each key: "secret" for the
			// main one, "secrets.NAME" or "parts.PART.secrets.NAME".
			switch other, ok := owner[step.Key]; {
			case !ok:
				add("%s.key: no Secret the chart reads has the key %s", at, step.Key)
			case step.Secret == "" && other != "secret":
				add("%s.key: %s is a key of %s; name that Secret with secret", at, step.Key, other)
			case step.Secret != "" && !strings.HasSuffix(other, "secrets."+step.Secret):
				add("%s.key: %s is not a key of the Secret %s", at, step.Key, step.Secret)
			}
		}
	}
	firstRun("firstRun", d.FirstRun)
	for _, name := range sortedKeys(d.Parts) {
		firstRun("parts."+name+".firstRun", d.Parts[name].FirstRun)
	}
	// A need's container keeps its password in a Secret written as
	// STACK-NEED, so a need may not take a name Differently writes a
	// Secret of its own under.
	for _, name := range sortedKeys(all.Needs) {
		if reservedSecrets[name] {
			add("needs.%s: a need's container keeps its password in a Secret written as STACK-%s, and Differently writes a Secret of its own under that name; choose another", name, name)
		}
	}

	// A part's own Ingress: treated as the application's, with a
	// certificate Secret of its own.
	taken := map[string]string{} // chart value to the block that names it
	if d.Ingress != nil {
		for _, f := range d.Ingress.fields() {
			if f[1] != "" {
				taken[f[1]] = "ingress." + f[0]
			}
		}
	}
	for _, name := range sortedKeys(d.Parts) {
		in := d.Parts[name].Ingress
		if in == nil {
			continue
		}
		where := "parts." + name + ".ingress"
		top := d.Ingress
		if top == nil {
			add("%s: the description has no ingress block; name the chart values of the application's own Ingress there first", where)
			continue
		}
		ingress(where, in)
		switch {
		case top.Annotations != "" && in.Annotations == "":
			add("%s.annotations: the description's ingress block names annotations, so every Ingress takes the certificate issuer; name the chart value that takes this Ingress's annotations", where)
		case top.Annotations == "" && in.Annotations != "":
			add("%s.annotations: the description's ingress block names none, and every Ingress is treated the same; name them there too, or take them out here", where)
		}
		topField, _ := top.certificate()
		field, _ := in.certificate()
		switch {
		case topField != "" && field == "":
			add("%s: the description's ingress block names a certificate (%s), so every Ingress gets one; name the chart value that takes this Ingress's, as tls or tlsSecret", where, topField)
		case topField == "" && field != "":
			add("%s.%s: the description's ingress block names no certificate, and every Ingress is treated the same; name one there too, or take this out", where, field)
		}
		for _, f := range in.fields() {
			if f[1] == "" {
				continue
			}
			if other, ok := taken[f[1]]; ok {
				add("%s.%s: %s already names the chart value %s; each Ingress takes chart values of its own", where, f[0], other, f[1])
				continue
			}
			taken[f[1]] = where + "." + f[0]
		}
		if field == "" {
			continue
		}
		// The certificate Secret is written as STACK-PART-tls.
		id := name + "-tls"
		if !secretNameForm.MatchString(name) {
			add("parts.%s: its Ingress's certificate Secret is written as STACK-%s, so name the part in lower-case letters, digits and hyphens, at most 20 characters", name, id)
			continue
		}
		if at, ok := named[id]; ok {
			add("%s: STACK-%s is the certificate Secret of part %s's Ingress; choose another name", at, id, name)
		}
		if _, ok := all.Needs[id]; ok {
			add("needs.%s: the need's container keeps its password in a Secret written as STACK-%s, the certificate Secret of part %s's Ingress; choose another name", id, id, name)
		}
	}

	// A need nobody is given the connection of cannot be used. For
	// sandboxes that is the key: the address and the names open nothing.
	for _, name := range sortedKeys(all.Needs) {
		sandboxes := all.Needs[name].Type == "sandboxes"
		takes := func(s Source) bool { return s.Need == name && (!sandboxes || s.Field == "key") }
		used := false
		for _, s := range all.Secret.Keys {
			used = used || takes(s)
		}
		for _, sec := range all.Secrets {
			for _, s := range sec.Keys {
				used = used || takes(s)
			}
		}
		for _, s := range all.Values {
			used = used || takes(s)
		}
		switch {
		case used:
		case sandboxes:
			add("needs.%s: no Secret key takes its key; add one, for example DIFFERENTLY_API_KEY: {need: %s, field: key}", name, name)
		case IsEdgeNeed(all.Needs[name].Type):
			add("needs.%s: give its endpoint to a chart value or Secret key with {need: %s, field: url}", name, name)
		case all.Needs[name].Type == ObjectStorage:
			add("needs.%s: nothing takes its bucket; add, for example, S3_BUCKET: {need: %s, field: bucket} and a key for each of endpoint, accessKey and secretKey", name, name)
		default:
			add("needs.%s: no Secret key takes its connection; add one, for example DATABASE_URL: {need: %s}", name, name)
		}
		// An application given its bucket over Azure Blob Storage's protocol
		// must be told which protocol it was given, and where the account is.
		if n := all.Needs[name]; used && n.Type == ObjectStorage && n.API.Speaks(APIAzureBlob) {
			var missing []string
			for _, field := range []string{"api", "accountURL", "container"} {
				if !all.takesField(name, field) {
					missing = append(missing, field)
				}
			}
			if len(missing) > 0 {
				add("needs.%s: its api lists azure-blob, and nothing takes its %s; the application is given either S3 or Azure Blob Storage, and reads api to know which", name, strings.Join(missing, ", "))
			}
		}
	}

	hasDatabase := false
	for _, n := range all.Needs {
		hasDatabase = hasDatabase || databaseTypes[n.Type]
	}
	switch m := fromForm.FindStringSubmatch(d.Update.From); {
	case d.Update.From == "":
		add("update.from: say the oldest version that may update to this one, for example \">=1.4.0\"")
	case m == nil || !semver.IsValid("v"+m[1]):
		add("update.from: write it as \">=1.4.0\"")
	default:
		if semver.IsValid("v"+strings.TrimPrefix(chartVersion, "v")) && VersionBefore(chartVersion, m[1]) {
			add("update.from: %s is newer than the chart's own version %s", strings.TrimSpace(strings.TrimPrefix(d.Update.From, ">=")), chartVersion)
		}
	}
	for _, p := range FeedProblems(d.Update.Feed, d.Update.Keys) {
		add("update.%s", p)
	}
	if hasDatabase {
		switch m := d.Update.Migration; {
		case m == nil:
			add("update.migration: the application has a database, so say rolling (old code works on the new schema) and reversible (it can be undone), each true or false")
		default:
			if m.Rolling == nil {
				add("update.migration.rolling: say true when the previous version's code works on the migrated schema, false when it does not")
			}
			if m.Reversible == nil {
				add("update.migration.reversible: say true when the migration can be undone without restoring a snapshot, false when it cannot")
			}
		}
	}
	return bad
}

// VersionBefore compares Helm chart versions by SemVer precedence, including
// prerelease identifiers. Build metadata does not affect precedence.
func VersionBefore(a, b string) bool {
	return semver.Compare("v"+strings.TrimPrefix(a, "v"), "v"+strings.TrimPrefix(b, "v")) < 0
}

// FeedProblems checks an update feed's address and keys, as stack.yaml or
// a setup file's updates block gives them: a feed needs a key, and a key a
// feed.
func FeedProblems(feed string, keys []string) []string {
	var bad []string
	switch {
	case feed == "" && len(keys) > 0:
		bad = append(bad, "feed: keys sign a feed, so give the feed's address too")
	case feed == "":
	case strings.HasPrefix(feed, "file:"):
	default:
		u, err := url.Parse(feed)
		if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && loopbackHost(u.Hostname()))) {
			bad = append(bad, fmt.Sprintf("feed: %q is not an https:// address", feed))
		}
		if len(keys) == 0 {
			bad = append(bad, "keys: name the public key that signs the feed, as ed25519:BASE64 (differently feed keygen prints it)")
		}
	}
	for i, k := range keys {
		rest, ok := strings.CutPrefix(strings.TrimSpace(k), "ed25519:")
		b, err := base64.StdEncoding.DecodeString(rest)
		if !ok || err != nil || len(b) != 32 {
			bad = append(bad, fmt.Sprintf("keys[%d]: %q is not an Ed25519 public key written ed25519:BASE64", i, k))
		}
	}
	return bad
}

func loopbackHost(h string) bool {
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
