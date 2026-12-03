package opensandbox

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

type networkPolicy struct {
	DefaultAction string        `json:"defaultAction"`
	Egress        []networkRule `json:"egress"`
}

type networkRule struct {
	Action string `json:"action"`
	Target string `json:"target"`
}

// VerifyEgress reads the policy of the actual sandbox before the control
// plane releases it. A successful create with networkPolicy proves intent
// only: the DNS-only sidecar still permits connections to a literal IP.
func (a *Adapter) VerifyEgress(ctx context.Context, ref string) error {
	if a.opts.NetworkPolicy == nil {
		return nil
	}
	var live struct {
		Status, Mode, EnforcementMode string
		Policy                        struct {
			DefaultAction string
			Egress        []map[string]any
		}
	}
	if err := a.call(ctx, http.MethodGet, "/sandboxes/"+url.PathEscape(ref)+"/networkpolicy", nil, &live); err != nil {
		return adapter.SandboxFailed(fmt.Errorf("OpenSandbox could not confirm the sandbox egress policy: %w", err))
	}
	// Fast Sandbox's per-subject relay returns the applied policy, without
	// the Docker/Kubernetes sidecar's enforcementMode field.
	fast := a.opts.Runtime == runtimeFastSandbox && strings.HasPrefix(ref, "fsb-")
	if !fast && live.EnforcementMode != "dns+nft" {
		return api.Errorf(api.CodeInvalidRequest, "OpenSandbox reports egress enforcement %q; restricted egress requires runtime [egress] mode = \"dns+nft\"", live.EnforcementMode)
	}
	requested := a.opts.NetworkPolicy.Egress
	mode := "deny_all"
	if len(requested) > 0 {
		mode = "enforcing"
	}
	if live.Status != "ok" || live.Mode != mode || live.Policy.DefaultAction != "deny" || len(live.Policy.Egress) != len(requested) {
		return api.Errorf(api.CodeInvalidRequest, "OpenSandbox did not confirm the pool's default-deny egress policy and rules")
	}
	// All configured rules are allows. Extra targets or wider rules are a
	// disagreement. Comparing sorted rules tolerates backend reordering.
	var want, got []string
	for _, rule := range requested {
		want = append(want, rule.Target)
	}
	for _, rule := range live.Policy.Egress {
		target, _ := rule["target"].(string)
		if target == "" || len(rule) != 2 || rule["action"] != "allow" {
			return api.Errorf(api.CodeInvalidRequest, "OpenSandbox returned a different egress rule")
		}
		got = append(got, target)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) {
		return api.Errorf(api.CodeInvalidRequest, "OpenSandbox egress rules differ from the pool's allowlist")
	}
	return nil
}
