// Package dnsrecord manages the records of one DNS entry in an existing
// provider zone: one address for one host, or every record a stack's
// addresses need in that zone. It only creates and updates records; it never
// deletes one, never changes a proxied, routed or provider-managed record,
// and writes only what an exact review of a fresh read approved.
package dnsrecord

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Spec is one DNS entry of the setup file: a zone at a provider, and either
// one address for one host (address or ingressContext) or a stack whose
// addresses' records the stack's platform says.
type Spec struct {
	Provider string `json:"provider"`
	Zone     string `json:"zone"`
	// Host is the record's owner for an address entry. For a stack entry
	// it is optional and picks one of the stack's addresses.
	Host           string `json:"host,omitempty"`
	Address        string `json:"address,omitempty"`
	IngressContext string `json:"ingressContext,omitempty"`
	Stack          string `json:"stack,omitempty"`
	// AliasZone is the Route 53 hosted zone of the load balancer an
	// address entry's host name belongs to: at the zone apex the record is
	// then an alias to it.
	AliasZone string `json:"aliasZone,omitempty"`
	// Replace lists the values existing records have now that this entry
	// may change. A record with another value is never changed.
	Replace       []string `json:"replace,omitempty"`
	ZoneID        string   `json:"zoneId,omitempty"`
	TeamID        string   `json:"teamId,omitempty"`
	Project       string   `json:"project,omitempty"`
	ManagedZone   string   `json:"managedZone,omitempty"`
	Subscription  string   `json:"subscription,omitempty"`
	ResourceGroup string   `json:"resourceGroup,omitempty"`
	Profile       string   `json:"profile,omitempty"`
}

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ownerLabel is a label of a record's owner or a CNAME's target, which may
// hold an underscore: ACM's validation records do (_x.notes.acme.com).
var ownerLabel = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)
var id = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
var cfID = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
var azureSubscription = regexp.MustCompile(`^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)
var stackName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,51}[a-z0-9])?$`)

// txtForm is a TXT value Differently writes: one string of printable
// ASCII with no quote, backslash or space, so no provider escapes it.
var txtForm = regexp.MustCompile(`^[!#-\[\]-~]{1,255}$`)

func domain(s string) bool { return name(s, label) }

// owner is a record's owner or a CNAME's target: a domain whose labels may
// hold an underscore.
func owner(s string) bool { return name(s, ownerLabel) }

func name(s string, l *regexp.Regexp) bool {
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if !l.MatchString(part) {
			return false
		}
	}
	return true
}

func address(v string) (kind, value string, err error) {
	if a, e := netip.ParseAddr(v); e == nil && a.Zone() == "" {
		if a.Is4() {
			return "A", a.String(), nil
		}
		return "AAAA", a.String(), nil
	}
	v = canonical(v)
	if owner(v) && strings.Trim(v, "0123456789.") != "" {
		return "CNAME", v, nil
	}
	return "", "", errors.New("give an IPv4 or IPv6 address or a DNS hostname")
}

func canonical(v string) string { return strings.ToLower(strings.TrimSuffix(v, ".")) }

// inZone says a name is the zone or under it.
func inZone(n, zone string) bool { return n == zone || strings.HasSuffix(n, "."+zone) }

func (s Spec) Validate() error {
	if !domain(s.Zone) {
		return errors.New("zone must be a lowercase DNS zone name such as example.com")
	}
	if s.Host != "" && (!domain(strings.TrimPrefix(s.Host, "*.")) || !inZone(s.Host, s.Zone)) {
		return errors.New("host must be the lowercase zone name or a subdomain, optionally starting with *.")
	}
	set := 0
	for _, v := range []string{s.Address, s.IngressContext, s.Stack} {
		if v != "" {
			set++
		}
	}
	if set != 1 {
		return errors.New("give exactly one of address, ingressContext and stack")
	}
	switch {
	case s.Stack != "":
		if !stackName.MatchString(s.Stack) {
			return errors.New("stack must name a stack of the setup file")
		}
		if s.AliasZone != "" {
			return errors.New("aliasZone is for an address entry; a stack's platform says its load balancer's zone")
		}
	case s.Host == "":
		return errors.New("host is the name the record is for: the zone name or a subdomain")
	}
	if s.Address != "" {
		if err := s.validateAddress(); err != nil {
			return err
		}
	}
	if s.AliasZone != "" && (s.Provider != "route53" || !id.MatchString(s.AliasZone)) {
		return errors.New("aliasZone is the Route 53 hosted zone ID of a load balancer, for a route53 entry")
	}
	for _, v := range s.Replace {
		if !value(v) {
			return fmt.Errorf("replace: %q is not a record value: give an address, a host name or a TXT value", v)
		}
	}
	// Reject scope fields meant for another provider instead of silently ignoring them.
	fields := map[string]string{"zoneId": s.ZoneID, "teamId": s.TeamID, "project": s.Project, "managedZone": s.ManagedZone, "subscription": s.Subscription, "resourceGroup": s.ResourceGroup, "profile": s.Profile}
	var required []string
	switch s.Provider {
	case "cloudflare":
		required = []string{"zoneId"}
		if !cfID.MatchString(s.ZoneID) {
			return errors.New("cloudflare needs the 32-character zoneId")
		}
	case "vercel":
		required = []string{"teamId"}
	case "route53":
		required = []string{"zoneId"}
		if s.Profile != "" {
			required = append(required, "profile")
		}
	case "google":
		required = []string{"project", "managedZone"}
	case "azure":
		required = []string{"subscription", "resourceGroup"}
		if !azureSubscription.MatchString(s.Subscription) {
			return errors.New("azure needs the subscription UUID")
		}
	default:
		return errors.New("provider must be cloudflare, vercel, route53, google or azure")
	}
	for _, key := range required {
		if !id.MatchString(fields[key]) {
			return fmt.Errorf("%s needs a valid %s", s.Provider, key)
		}
		delete(fields, key)
	}
	for key, v := range fields {
		if v != "" {
			return fmt.Errorf("%s does not use %s", s.Provider, key)
		}
	}
	return nil
}

// value says v can be a record's value: an address, a host name or a TXT
// value.
func value(v string) bool {
	if _, _, err := address(v); err == nil {
		return true
	}
	return txtForm.MatchString(v)
}

func (s Spec) validateAddress() error {
	kind, value, err := address(s.Address)
	if err != nil {
		return err
	}
	if kind == "CNAME" && value == s.Host {
		return errors.New("a CNAME cannot point to itself")
	}
	if kind == "CNAME" && s.Host == s.Zone {
		if _, err := asWritten(s, Want{Host: s.Host, Type: kind, Value: value, AliasZone: s.AliasZone}); err != nil {
			return err
		}
	}
	for _, r := range s.Replace {
		if k, _, err := address(r); err != nil || k != kind {
			return errors.New("replace must have the same record type as address")
		}
	}
	return nil
}

// Want is one record an entry needs: the entry's own address, or one the
// stack's platform says an address needs.
type Want struct {
	// Host is the record's owner.
	Host string `json:"host"`
	// Type is A, AAAA, CNAME or TXT.
	Type  string `json:"type"`
	Value string `json:"value"`
	// AliasZone is the Route 53 hosted zone of the load balancer a CNAME
	// points at: at the zone apex, Route 53 writes an alias to it.
	AliasZone string `json:"aliasZone,omitempty"`
	// For is the stack's address the record serves; Why says what it does.
	For string `json:"for,omitempty"`
	Why string `json:"why,omitempty"`
}

// Wait is an address of the stack whose records are not known yet, and why.
type Wait struct {
	For  string `json:"for"`
	Text string `json:"text"`
}

// AddressWant is the record an address entry needs.
func (s Spec) AddressWant(addr string) (Want, error) {
	kind, v, err := address(addr)
	if err != nil {
		return Want{}, err
	}
	if kind == "CNAME" && v == s.Host {
		return Want{}, errors.New("a CNAME cannot point to itself")
	}
	return Want{Host: s.Host, Type: kind, Value: v, AliasZone: s.AliasZone, For: s.Host}, nil
}

// selection is what of a stack's records this entry makes: those in its
// zone, for its host when it names one. The rest are said, not written.
func (s Spec) selection(wants []Want, waits []Wait) ([]Want, []string, error) {
	var in []Want
	var notes []string
	known := map[string]bool{}
	for _, w := range wants {
		known[w.For] = true
	}
	for _, w := range waits {
		known[w.For] = true
	}
	if s.Host != "" && !known[s.Host] {
		var all []string
		for h := range known {
			all = append(all, h)
		}
		slices.Sort(all)
		return nil, nil, fmt.Errorf("%s is not an address of stack %s; its addresses are %s", s.Host, s.Stack, orNone(all))
	}
	zoned := false
	for _, w := range wants {
		if s.Host != "" && w.For != s.Host {
			continue
		}
		w.Host, w.Value = canonical(w.Host), strings.TrimSuffix(w.Value, ".")
		if !inZone(w.Host, s.Zone) {
			notes = append(notes, fmt.Sprintf("%s %s %s: not in zone %s; a dns entry for its own zone makes it", w.Host, w.Type, w.Value, s.Zone))
			continue
		}
		zoned = true
		if slices.ContainsFunc(in, func(o Want) bool {
			return o.Host == w.Host && o.Type == w.Type && canonical(o.Value) == canonical(w.Value)
		}) {
			continue // two certificates validated by one record
		}
		if _, err := asWritten(s, w); err != nil {
			// A record the provider cannot hold here, such as a host
			// name at a Cloud DNS apex: the entry's other records stand.
			notes = append(notes, err.Error())
			continue
		}
		in = append(in, w)
	}
	for _, w := range waits {
		if (s.Host == "" || w.For == s.Host) && inZone(canonical(w.For), s.Zone) {
			zoned = true
			notes = append(notes, fmt.Sprintf("%s: %s", w.For, w.Text))
		}
	}
	if !zoned {
		return nil, nil, fmt.Errorf("no address of stack %s is in zone %s", s.Stack, s.Zone)
	}
	return in, notes, nil
}

func orNone(v []string) string {
	if len(v) == 0 {
		return "none yet"
	}
	return strings.Join(v, ", ")
}

// Record is a record set as the provider has it at one owner.
type Record struct {
	ID, Type, Value string
	// AliasZone is a Route 53 alias's hosted zone.
	AliasZone string
	TTL       int64
	Protected bool
	ETag      string
	Metadata  map[string]string
}

// Change is one record of a plan: what the provider has and what the entry
// wants.
type Change struct {
	Host   string `json:"host"`
	Type   string `json:"type"`
	Before string `json:"before,omitempty"`
	After  string `json:"after"`
	// AliasZone is the hosted zone of a Route 53 alias's target.
	AliasZone string `json:"aliasZone,omitempty"`
	TTL       int64  `json:"ttl,omitempty"`
	// Action is create, update or matches.
	Action   string `json:"action"`
	For      string `json:"for,omitempty"`
	Why      string `json:"why,omitempty"`
	previous *Record
}

// Plan is what applying an entry changes, and the review that approves it.
type Plan struct {
	Spec    Spec     `json:"entry"`
	Changes []Change `json:"records"`
	// Notes are what the entry does not write: records outside its zone,
	// and addresses whose records are not known yet.
	Notes  []string `json:"notes,omitempty"`
	Review string   `json:"review,omitempty"`
}

// Matches says the provider already has every record.
func (p Plan) Matches() bool {
	for _, c := range p.Changes {
		if c.Action != "matches" {
			return false
		}
	}
	return true
}

// ALIAS is a zone apex pointed at a host name: Route 53's alias record,
// Vercel's ALIAS record. Cloudflare writes it as a CNAME it flattens.
const ALIAS = "ALIAS"

// asWritten is how the provider writes a want: an apex CNAME becomes the
// provider's alias where it has one. Only a Route 53 alias keeps its
// target's hosted zone.
func asWritten(s Spec, w Want) (Want, error) {
	w, err := apex(s, w)
	if w.Type != ALIAS || s.Provider != "route53" {
		w.AliasZone = ""
	}
	return w, err
}

func apex(s Spec, w Want) (Want, error) {
	if w.Type != "CNAME" || w.Host != s.Zone {
		return w, nil
	}
	switch s.Provider {
	case "cloudflare":
		return w, nil // a CNAME at the apex, which Cloudflare flattens
	case "vercel":
		w.Type = ALIAS
		return w, nil
	case "route53":
		switch {
		case w.AliasZone == "" && s.Stack != "":
			return w, fmt.Errorf("%s: Route 53 points a zone apex at %s with an alias record, which needs the load balancer's hosted zone ID, and the stack's platform does not give it; point a subdomain at it, or write an address entry with aliasZone", w.Host, w.Value)
		case w.AliasZone == "":
			return w, fmt.Errorf("%s: Route 53 points a zone apex at %s with an alias record, which needs the load balancer's hosted zone ID; give aliasZone, or point a subdomain", w.Host, w.Value)
		}
		w.Type = ALIAS
		return w, nil
	case "google":
		return w, fmt.Errorf("%s: Cloud DNS cannot point a zone apex at the host name %s; point a subdomain at it", w.Host, w.Value)
	default:
		return w, fmt.Errorf("%s: Azure DNS points a zone apex only at an Azure resource, not at the host name %s; point a subdomain at it", w.Host, w.Value)
	}
}

// check refuses a want Differently would not write.
func check(s Spec, w Want) error {
	if !owner(strings.TrimPrefix(w.Host, "*.")) || !inZone(w.Host, s.Zone) {
		return fmt.Errorf("%q is not a name in zone %s", w.Host, s.Zone)
	}
	switch w.Type {
	case "A", "AAAA", "CNAME":
		k, v, err := address(w.Value)
		if err != nil || k != w.Type {
			return fmt.Errorf("%s: %q is not a %s record's value", w.Host, w.Value, w.Type)
		}
		if k == "CNAME" && v == w.Host {
			return errors.New("a CNAME cannot point to itself")
		}
	case ALIAS:
		if k, _, err := address(w.Value); err != nil || k != "CNAME" {
			return fmt.Errorf("%s: an alias points at a host name, not %q", w.Host, w.Value)
		}
	case "TXT":
		if !txtForm.MatchString(w.Value) {
			return fmt.Errorf("%s: %q is not a TXT value Differently writes", w.Host, w.Value)
		}
	default:
		return fmt.Errorf("%s: Differently does not write %s records", w.Host, w.Type)
	}
	if w.AliasZone != "" && !id.MatchString(w.AliasZone) {
		return fmt.Errorf("%s: %q is not a hosted zone ID", w.Host, w.AliasZone)
	}
	return nil
}

// conflicts says an existing record of type have cannot stay beside a
// record of type want at owner.
func conflicts(want, have string, apex bool) bool {
	pointer := func(t string) bool { return t == "A" || t == "AAAA" || t == "CNAME" || t == ALIAS }
	switch {
	case have == "":
		return true
	case have == want:
		return false
	case have == "DNAME", have == "NS" && !apex:
		return true
	case want == "CNAME" && !apex:
		return true // a CNAME stands alone
	case want == "CNAME" || want == ALIAS:
		return pointer(have) // an apex alias or a flattened CNAME
	case have == "CNAME":
		return true
	case have == ALIAS:
		return pointer(want)
	}
	return false
}

// normal is a value as a comparison sees it.
func normal(kind, v string) (string, error) {
	switch kind {
	case "A", "AAAA", "CNAME":
		k, out, err := address(v)
		if err != nil || k != kind {
			return "", fmt.Errorf("cannot interpret existing %s record", kind)
		}
		return out, nil
	case ALIAS:
		k, out, err := address(v)
		if err != nil || k != "CNAME" {
			return "", errors.New("cannot interpret existing alias record")
		}
		return strings.TrimPrefix(out, "dualstack."), nil
	case "TXT":
		return txtValue(v), nil
	}
	return "", fmt.Errorf("cannot interpret existing %s record", kind)
}

// txtValue joins a TXT value's quoted strings, as providers write them
// ("ab" "c" is abc); an unquoted value is itself.
func txtValue(v string) string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, `"`) {
		return v
	}
	var b strings.Builder
	in, escaped := false, false
	for _, r := range v {
		switch {
		case escaped:
			b.WriteRune(r)
			escaped = false
		case r == '\\' && in:
			escaped = true
		case r == '"':
			in = !in
		case in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func change(s Spec, w Want, records []Record) (Change, error) {
	c := Change{Host: w.Host, Type: w.Type, After: w.Value, AliasZone: w.AliasZone, TTL: 300, Action: "create", For: w.For, Why: w.Why}
	if w.Type == ALIAS && s.Provider == "route53" {
		c.TTL = 0 // an alias has its target's TTL
	}
	after, err := normal(w.Type, w.Value)
	if err != nil {
		return c, err
	}
	for _, r := range records {
		if conflicts(w.Type, r.Type, w.Host == s.Zone) {
			// A stack that moved between platforms can need an A record
			// where its old CNAME is: Differently converts no type, and
			// says the old address so a person can remove the record.
			v, err := normal(r.Type, r.Value)
			if err != nil || r.Type == "TXT" {
				return c, fmt.Errorf("%s already has a conflicting %s record", w.Host, orUnknown(r.Type))
			}
			return c, fmt.Errorf("%s already has a conflicting %s record, to %s, which the %s record to %s cannot stand beside. Differently never deletes a record: if %s is an old address, remove that record with the provider's own tools, then run cloud dns diff again", w.Host, r.Type, v, w.Type, w.Value, v)
		}
		if r.Type != w.Type {
			continue
		}
		if r.Protected || c.previous != nil {
			return c, fmt.Errorf("%s has a managed, routed or multi-value %s record; manage it at the provider", w.Host, w.Type)
		}
		before, err := normal(r.Type, r.Value)
		if err != nil || r.TTL < 0 {
			return c, fmt.Errorf("cannot interpret existing %s record at %s", w.Type, w.Host)
		}
		r := r
		c.previous = &r
		c.Before = before
		if r.TTL > 0 {
			c.TTL = r.TTL
		}
		if before == after && r.AliasZone == w.AliasZone {
			c.Action = "matches"
		} else {
			c.Action = "update"
		}
	}
	return c, nil
}

func orUnknown(t string) string {
	if t == "" {
		return "unknown"
	}
	return t
}

// DiffersError is a plan that read the provider and found a record the
// entry does not write as it stands: a conflicting, managed or multi-value
// record, or one with another value that replace does not name. The records
// differ, and only a change to the entry or at the provider makes them
// match. A plan's other errors leave the records unread.
type DiffersError struct{ Err error }

func (e *DiffersError) Error() string { return e.Err.Error() }
func (e *DiffersError) Unwrap() error { return e.Err }

// plan compares the wants with what the provider has, one owner at a time.
func plan(ctx context.Context, s Spec, wants []Want, notes []string, read func(context.Context, Spec) ([]Record, error)) (Plan, error) {
	p := Plan{Spec: s, Notes: notes}
	cache := map[string][]Record{}
	for _, w := range wants {
		w, err := asWritten(s, w)
		if err != nil {
			return p, err
		}
		if err := check(s, w); err != nil {
			return p, err
		}
		records, ok := cache[w.Host]
		if !ok {
			at := s
			at.Host = w.Host
			if records, err = read(ctx, at); err != nil {
				return p, err
			}
			cache[w.Host] = records
		}
		c, err := change(s, w, records)
		if err != nil {
			return p, &DiffersError{err}
		}
		p.Changes = append(p.Changes, c)
	}
	// A record with another value changes only when the entry says which
	// value it replaces; a value it names is one a record has now, unless
	// every record already matches (the retry after the update).
	if err := unreplaced(s, p.Changes); err != nil {
		return p, &DiffersError{err}
	}
	if !p.Matches() {
		for _, v := range s.Replace {
			if !slices.ContainsFunc(p.Changes, func(c Change) bool { r, _ := normal(c.Type, v); return c.previous != nil && r == c.Before }) {
				return p, &DiffersError{fmt.Errorf("replace names %s, and no record of this entry has it: expected an existing record to replace, found none", v)}
			}
		}
	}
	if len(p.Changes) > 0 && !p.Matches() {
		var previous []*Record
		for _, c := range p.Changes {
			previous = append(previous, c.previous)
		}
		b, _ := json.Marshal([]any{p, previous})
		p.Review = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	return p, nil
}

// unreplaced refuses updates whose current value the entry's replace does
// not name. It says every such record with its value, and the replace list
// that reviews them all, ready to paste: a stack that moved, or whose
// address changed, leaves each record pointing at its old address.
func unreplaced(s Spec, changes []Change) error {
	var held, values []string
	for _, c := range changes {
		if c.Action != "update" {
			continue
		}
		if !slices.Contains(values, c.Before) {
			values = append(values, c.Before)
		}
		if !slices.ContainsFunc(s.Replace, func(v string) bool { r, _ := normal(c.Type, v); return r == c.Before }) {
			held = append(held, fmt.Sprintf("%s %s currently points to %s", c.Host, c.Type, c.Before))
		}
	}
	if len(held) == 0 {
		return nil
	}
	quoted := make([]string, len(values))
	for i, v := range values {
		if !value(v) {
			return fmt.Errorf("%s; %s is not a value replace can name, so change that record with the provider's own tools", strings.Join(held, ", "), v)
		}
		// A value replace can name holds no quote and no backslash, so a
		// double-quoted YAML string holds it as it is.
		quoted[i] = fmt.Sprintf("%q", v)
	}
	return fmt.Errorf("%s. A record with another value changes only when the entry's replace names that value; to review the update, give the entry\n  replace: [%s]", strings.Join(held, ", "), strings.Join(quoted, ", "))
}

type Run func(context.Context, string, ...string) (string, error)

type Client struct {
	spec  Spec
	run   Run
	http  *http.Client
	token string
	read  func(context.Context, Spec) ([]Record, error)
	write func(context.Context, Spec, Change) error
}

// Connect obtains credentials only for this entry's provider.
func Connect(ctx context.Context, s Spec, run Run) (*Client, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	c := &Client{spec: s, run: run, http: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	var env string
	var args []string
	switch s.Provider {
	case "cloudflare":
		c.read, c.write, env = c.readCloudflare, c.writeCloudflare, "CLOUDFLARE_API_TOKEN"
	case "vercel":
		c.read, c.write, env = c.readVercel, c.writeVercel, "VERCEL_TOKEN"
	case "route53":
		c.read, c.write = c.readAWS, c.writeAWS
	case "google":
		c.read, c.write = c.readGoogle, c.writeGoogle
		args = []string{"gcloud", "auth", "print-access-token", "--quiet"}
	case "azure":
		c.read, c.write = c.readAzure, c.writeAzure
		args = []string{"az", "account", "get-access-token", "--subscription", s.Subscription, "--resource", "https://management.azure.com/", "--query", "accessToken", "-o", "tsv"}
	}
	if env != "" {
		c.token = os.Getenv(env)
		if c.token == "" {
			return nil, fmt.Errorf("set %s for %s DNS", env, s.Provider)
		}
	}
	if len(args) > 0 {
		v, err := run(ctx, args[0], args[1:]...)
		if err != nil || strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("could not obtain a DNS access token from %s; check the local sign-in", args[0])
		}
		c.token = strings.TrimSpace(v)
	}
	return c, nil
}

// Plan reads the provider at each record's owner and says what applying
// the entry would change. A stack entry's wants and waits are what its
// platform says; an address entry's want is its address.
func (c *Client) Plan(ctx context.Context, s Spec, wants []Want, waits []Wait) (Plan, error) {
	if s.Provider != c.spec.Provider {
		return Plan{Spec: s}, errors.New("the client was connected for another provider")
	}
	if err := s.Validate(); err != nil {
		return Plan{Spec: s}, err
	}
	var notes []string
	if s.Stack != "" {
		var err error
		if wants, notes, err = s.selection(wants, waits); err != nil {
			return Plan{Spec: s}, err
		}
	}
	return plan(ctx, s, wants, notes, c.read)
}

// Apply always plans again, including a fresh provider read. Only an exact
// review can authorize a write. A retry that already matches is a
// successful no-op. Records are written in order; one that fails stops the
// rest, and the next diff shows what is left.
func (c *Client) Apply(ctx context.Context, s Spec, wants []Want, waits []Wait, approved string) (Plan, error) {
	p, err := c.Plan(ctx, s, wants, waits)
	if err != nil {
		return p, err
	}
	if p.Matches() {
		return p, nil
	}
	if p.Review != approved {
		return p, errors.New("DNS review differs or is missing; run cloud dns diff and supply its --review value")
	}
	written := 0
	for _, ch := range p.Changes {
		if ch.Action == "matches" {
			continue
		}
		at := s
		at.Host = ch.Host
		if err := c.write(ctx, at, ch); err != nil {
			if written > 0 {
				return p, fmt.Errorf("%d of the entry's records were written, then %s %s failed: %w; run cloud dns diff for a new review", written, ch.Host, ch.Type, err)
			}
			return p, err
		}
		written++
	}
	return p, nil
}
