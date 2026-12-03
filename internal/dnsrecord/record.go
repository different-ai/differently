// Package dnsrecord manages a single DNS address in an existing provider zone.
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
	"strings"
	"time"
)

type Spec struct {
	Provider       string `json:"provider"`
	Zone           string `json:"zone"`
	Host           string `json:"host"`
	Address        string `json:"address,omitempty"`
	IngressContext string `json:"ingressContext,omitempty"`
	Replace        string `json:"replace,omitempty"`
	ZoneID         string `json:"zoneId,omitempty"`
	TeamID         string `json:"teamId,omitempty"`
	Project        string `json:"project,omitempty"`
	ManagedZone    string `json:"managedZone,omitempty"`
	Subscription   string `json:"subscription,omitempty"`
	ResourceGroup  string `json:"resourceGroup,omitempty"`
	Profile        string `json:"profile,omitempty"`
}

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var id = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
var cfID = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
var azureSubscription = regexp.MustCompile(`^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)

func domain(s string) bool {
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if !label.MatchString(l) {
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
	if domain(v) && strings.Trim(v, "0123456789.") != "" {
		return "CNAME", v, nil
	}
	return "", "", errors.New("give an IPv4 or IPv6 address or a DNS hostname")
}

func canonical(v string) string { return strings.ToLower(strings.TrimSuffix(v, ".")) }

func (s Spec) Validate() error {
	if !domain(s.Zone) || !domain(strings.TrimPrefix(s.Host, "*.")) || len(s.Host) > 253 || (s.Host != s.Zone && !strings.HasSuffix(s.Host, "."+s.Zone)) {
		return errors.New("host must be the lowercase zone name or a subdomain, optionally starting with *.")
	}
	if (s.Address == "") == (s.IngressContext == "") {
		return errors.New("give exactly one of address and ingressContext")
	}
	if s.Address != "" {
		if err := s.validateAddress(); err != nil {
			return err
		}
	}
	if s.Replace != "" {
		if _, _, err := address(s.Replace); err != nil {
			return fmt.Errorf("replace: %w", err)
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
func (s Spec) validateAddress() error {
	kind, value, err := address(s.Address)
	if err != nil {
		return err
	}
	if kind == "CNAME" && s.Host == s.Zone {
		return errors.New("zone apex needs an IPv4 or IPv6 address; manage alias or CNAME flattening at the provider")
	}
	if kind == "CNAME" && value == s.Host {
		return errors.New("a CNAME cannot point to itself")
	}
	if s.Replace != "" {
		k, _, err := address(s.Replace)
		if err != nil || k != kind {
			return errors.New("replace must have the same record type as address")
		}
	}
	return nil
}

type Record struct {
	ID, Type, Value string
	TTL             int64
	Protected       bool
	ETag            string
	Metadata        map[string]string
}

type Plan struct {
	Spec     Spec   `json:"record"`
	Type     string `json:"type"`
	Before   string `json:"before,omitempty"`
	After    string `json:"after"`
	TTL      int64  `json:"ttl"`
	Action   string `json:"action"`
	Review   string `json:"review,omitempty"`
	previous *Record
}

func review(s Spec, records []Record) (Plan, error) {
	var p Plan
	if err := s.validateAddress(); err != nil {
		return p, err
	}
	kind, to, _ := address(s.Address)
	p = Plan{Spec: s, Type: kind, After: to, TTL: 300, Action: "create"}
	for _, r := range records {
		if r.Type == "" || (r.Type != kind && (kind == "CNAME" || r.Type == "CNAME" || (r.Type == "NS" && s.Host != s.Zone) || r.Type == "ALIAS" || r.Type == "DNAME")) {
			return p, fmt.Errorf("%s already has a conflicting %s record", s.Host, r.Type)
		}
		if r.Type != kind {
			continue
		}
		if r.Protected || p.previous != nil {
			return p, fmt.Errorf("%s has a managed, routed or multi-value %s record; manage it at the provider", s.Host, kind)
		}
		k, v, e := address(r.Value)
		if e != nil || k != kind || r.TTL < 0 {
			return p, fmt.Errorf("cannot interpret existing %s record", kind)
		}
		p.previous = &r
		p.Before = v
		p.TTL = r.TTL
	}
	switch {
	case p.previous == nil && s.Replace != "":
		return p, errors.New("expected an existing record to replace, found none")
	case p.previous != nil && p.Before == to:
		p.Action = "matches"
		return p, nil
	case p.previous != nil:
		_, from, _ := address(s.Replace)
		if from != p.Before {
			return p, fmt.Errorf("%s %s currently points to %s; set replace to that value to review an update", s.Host, kind, p.Before)
		}
		p.Action = "update"
	}
	b, _ := json.Marshal([]any{p, p.previous})
	p.Review = fmt.Sprintf("%x", sha256.Sum256(b))
	return p, nil
}

type Run func(context.Context, string, ...string) (string, error)

type Client struct {
	run   Run
	http  *http.Client
	token string
	read  func(context.Context, Spec) ([]Record, error)
	write func(context.Context, Plan) error
}

// Connect obtains credentials only for this record's provider.
func Connect(ctx context.Context, s Spec, run Run) (*Client, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	c := &Client{run: run, http: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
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

func (c *Client) Plan(ctx context.Context, s Spec) (Plan, error) {
	records, err := c.read(ctx, s)
	if err != nil {
		return Plan{}, err
	}
	return review(s, records)
}

// Apply always plans again, including a fresh provider read. Only an exact review
// can authorize a write. A retry that already matches is a successful no-op.
func (c *Client) Apply(ctx context.Context, s Spec, approved string) (Plan, error) {
	p, err := c.Plan(ctx, s)
	if err != nil {
		return p, err
	}
	if p.Action == "matches" {
		return p, nil
	}
	if p.Review != approved {
		return p, errors.New("DNS review differs or is missing; run cloud dns diff and supply its --review value")
	}
	return p, c.write(ctx, p)
}
