package chart

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	CloudflareWorker = "cloudflareWorker"
	VercelFunction   = "vercelFunction"
)

// Each source is a single JavaScript module beside the setup file. Tokens
// are operator credential references, never connections handed to the chart.
type Cloudflare struct {
	AccountID         string         `json:"accountId"`
	Token             string         `json:"token"`
	Source            string         `json:"source"`
	CompatibilityDate string         `json:"compatibilityDate"`
	DurableObject     *DurableObject `json:"durableObject,omitempty"`
}

type DurableObject struct {
	Binding   string `json:"binding"`
	ClassName string `json:"className"`
}

type Vercel struct {
	// ProductionDomain opts into the dedicated project's production target.
	// Empty deploys a preview.
	ProductionDomain string `json:"productionDomain,omitempty"`
	TeamID           string `json:"teamId"`
	ProjectID        string `json:"projectId"`
	Token            string `json:"token"`
	Source           string `json:"source"`
}

var (
	cfAccountID     = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	vercelTeamID    = regexp.MustCompile(`^team_[A-Za-z0-9]+$`)
	vercelProjectID = regexp.MustCompile(`^prj_[A-Za-z0-9]+$`)
	edgeHostname    = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	jsIdentifier    = regexp.MustCompile(`^[a-zA-Z_$][a-zA-Z0-9_$]*$`)
)

func IsEdgeNeed(kind string) bool { return kind == CloudflareWorker || kind == VercelFunction }

// edgeProvider checks the setup entry for a declared edge need.
func (n StackNeed) edgeProvider(kind string) (string, error) {
	if n.Provider != "" || n.Bucket != nil || n.hasSettings() || n.hasSandboxSettings() {
		return "", fmt.Errorf("give existing or the %s deployment settings", kind)
	}
	if n.Existing != "" {
		if n.Cloudflare != nil || n.Vercel != nil || !IsReference(n.Existing) {
			return "", fmt.Errorf("give existing alone as an env:NAME or file:/path reference to the HTTP endpoint")
		}
		return Existing, nil
	}
	var how, source, token string
	switch kind {
	case CloudflareWorker:
		c := n.Cloudflare
		if c == nil || n.Vercel != nil {
			return "", fmt.Errorf("give cloudflare with accountId, token, source and compatibilityDate")
		}
		if !cfAccountID.MatchString(c.AccountID) {
			return "", fmt.Errorf("cloudflare.accountId must be a 32-digit hexadecimal account ID")
		}
		if _, err := time.Parse(time.DateOnly, c.CompatibilityDate); err != nil {
			return "", fmt.Errorf("cloudflare.compatibilityDate must be a date in YYYY-MM-DD format")
		}
		if obj := c.DurableObject; obj != nil && (!jsIdentifier.MatchString(obj.Binding) || !jsIdentifier.MatchString(obj.ClassName)) {
			return "", fmt.Errorf("cloudflare.durableObject needs a JavaScript binding name and exported className")
		}
		how, source, token = "cloudflare", c.Source, c.Token
	case VercelFunction:
		v := n.Vercel
		if v == nil || n.Cloudflare != nil {
			return "", fmt.Errorf("give vercel with teamId, projectId, token and source")
		}
		if !vercelTeamID.MatchString(v.TeamID) || !vercelProjectID.MatchString(v.ProjectID) {
			return "", fmt.Errorf("vercel.teamId and vercel.projectId must be team_ and prj_ IDs")
		}
		if v.ProductionDomain != "" && !IsEndpointHost(v.ProductionDomain) {
			return "", fmt.Errorf("vercel.productionDomain must be the verified production hostname alone")
		}
		how, source, token = "vercel", v.Source, v.Token
	}
	if !strings.HasSuffix(source, ".js") && !strings.HasSuffix(source, ".mjs") {
		return "", fmt.Errorf("%s.source must name a .js or .mjs module beside the setup file", how)
	}
	if !edgeTokenRef(token) {
		return "", fmt.Errorf("%s.token must be a credential reference (env:NAME or file:/path)", how)
	}
	return how, nil
}

func edgeTokenRef(s string) bool {
	return IsReference(s) && !strings.HasPrefix(s, "secret:")
}

// IsEndpointHost accepts a DNS hostname without a scheme, credentials or path.
func IsEndpointHost(s string) bool { return len(s) <= 253 && edgeHostname.MatchString(s) }
