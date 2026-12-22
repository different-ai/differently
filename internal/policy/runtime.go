package policy

import (
	"slices"
	"strings"

	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

// RuntimeFor describes adapter capabilities and known sandbox configuration.
// Hosted providers without a Differently-managed policy report unknown egress.
func RuntimeFor(p PoolView, preferred []string) api.RuntimeSelection {
	s := api.RuntimeSelection{
		Pool: p.Pool.Name, Adapter: p.Pool.Adapter, Region: p.Pool.Region, RuntimeClass: "unknown",
		Egress:                api.Egress{Mode: api.EgressUnknown},
		EffectiveCapabilities: append([]string{}, p.Capabilities.Features...),
		UnmetPreferences:      append([]string{}, p.Capabilities.Missing(preferred)...),
	}
	slices.Sort(s.EffectiveCapabilities)
	if p.Reported != nil {
		s.RuntimeClass, s.Egress = p.Reported.RuntimeClass, p.Reported.Egress
		return s
	}
	c := p.Pool.Config
	switch p.Pool.Adapter {
	case "opensandbox":
		switch c["runtime"] {
		case "kubernetes", "fastsandbox", "docker":
			s.RuntimeClass = c["runtime"]
		case "":
			s.RuntimeClass = "docker"
		}
		if c["isolation"] == "gvisor" {
			// OpenSandbox cannot apply a network policy under gVisor. What the
			// host blocks is set outside this pool, so it stays unknown.
			break
		}
		switch c["egress"] {
		case api.EgressNone:
			s.Egress.Mode = api.EgressNone
		case api.EgressAllowlist:
			s.Egress.Mode = api.EgressAllowlist
			for _, host := range strings.Split(c["egressAllow"], ",") {
				if host = strings.TrimSpace(host); host != "" {
					s.Egress.Allow = append(s.Egress.Allow, host)
				}
			}
			slices.Sort(s.Egress.Allow)
			s.Egress.Allow = slices.Compact(s.Egress.Allow)
		case "", api.EgressPublic:
			s.Egress.Mode = api.EgressPublic
		}
	case "freestyle":
		s.RuntimeClass = "microvm"
		switch c["egress"] {
		case "", api.EgressNone:
			s.Egress.Mode = api.EgressNone
		case api.EgressPublic:
			s.Egress.Mode = api.EgressPublic
		}
	case "daytona":
		s.RuntimeClass = "container"
		if c["class"] == "linux-vm" {
			s.RuntimeClass = "microvm"
		}
	default:
		switch {
		case p.Capabilities.Has(adapter.FeatureMicroVM):
			s.RuntimeClass = "microvm"
		case p.Capabilities.Has(adapter.FeatureContainer):
			s.RuntimeClass = "container"
		case p.Capabilities.Has(adapter.FeatureGVisor):
			s.RuntimeClass = "gvisor"
		case p.Capabilities.Has(adapter.FeatureNoIsolation):
			s.RuntimeClass = "unisolated"
		}
	}
	return s
}

func ValidEgress(mode string) bool {
	return mode == api.EgressNone || mode == api.EgressAllowlist || mode == api.EgressPublic
}

// EgressWithin conservatively compares two configurations. A literal subset
// is the only allowed change to a named destination list.
func EgressWithin(candidate, ceiling api.Egress) bool {
	if candidate.Mode == api.EgressNone {
		return true
	}
	if ceiling.Mode == api.EgressPublic {
		return ValidEgress(candidate.Mode)
	}
	if candidate.Mode != api.EgressAllowlist || ceiling.Mode != api.EgressAllowlist {
		return false
	}
	for _, host := range candidate.Allow {
		if !slices.Contains(ceiling.Allow, host) {
			return false
		}
	}
	return true
}
