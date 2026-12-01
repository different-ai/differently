package api

// Egress describes the sandbox network configuration as reported by Differently.
// Allow is populated for a known allowlist. Unknown means the adapter cannot
// establish the effective provider configuration.
type Egress struct {
	Mode  string   `json:"mode"`
	Allow []string `json:"allow,omitempty"`
}

const (
	EgressNone      = "none"
	EgressAllowlist = "allowlist"
	EgressPublic    = "public"
	EgressUnknown   = "unknown"
)

// RuntimeSelection records the configuration used for a placement decision.
// EffectiveCapabilities describes supported operations on that configuration.
type RuntimeSelection struct {
	Pool                  string   `json:"pool"`
	Adapter               string   `json:"adapter"`
	RuntimeClass          string   `json:"runtimeClass"`
	Region                string   `json:"region,omitempty"`
	Egress                Egress   `json:"egress"`
	EffectiveCapabilities []string `json:"effectiveCapabilities"`
	UnmetPreferences      []string `json:"unmetPreferences"`
}
