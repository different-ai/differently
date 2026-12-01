package server_test

import (
	"context"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/adapters/fake"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

func (h *harness) preview(token string, req api.PreviewSandboxRequest) api.SandboxPreview {
	h.t.Helper()
	var out api.SandboxPreview
	h.must(200, "POST", "/v1/sandboxes/preview", token, req, &out)
	return out
}

// A preview answers what create would do with the same body, for a batch,
// and changes nothing: no sandbox, no queue entry.
func TestPreviewAnswersLikeCreateAndChangesNothing(t *testing.T) {
	h := newHarness(t, overflowPolicy)
	orgID, projectID, token := h.tenant("acme", api.Quota{MaxActiveSandboxes: 3, MaxQueued: 5})
	small := api.CreateSandboxRequest{Resources: &api.Resources{CPU: 1, MemoryMiB: 1024}}

	one := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: small})
	if one.Count != 1 || one.Accepted != 1 || one.StartNow != 1 || one.Refusal != nil || one.Waits != "" {
		t.Fatalf("one small sandbox: %+v", one)
	}
	if one.Decision == nil || one.Decision.Outcome != "placed" || one.Decision.Pool != "fc" {
		t.Fatalf("decision: %+v", one.Decision)
	}
	if one.Resolved.ProjectID != projectID || one.Resolved.Resources.CPU != 1 || one.Resolved.Classification == "" || one.Resolved.TTLSeconds <= 0 {
		t.Fatalf("resolved request: %+v", one.Resolved)
	}

	// Eight: the queue limit accepts five, the active limit starts three.
	batch := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: small, Count: 8})
	if batch.Accepted != 5 || batch.StartNow != 3 {
		t.Fatalf("batch of eight: %+v", batch)
	}
	if batch.Refusal == nil || batch.Refusal.Code != api.CodeQuotaExceeded || batch.Refusal.Details["dimension"] != "queued" {
		t.Fatalf("the sixth request should meet the queue limit: %+v", batch.Refusal)
	}
	if !strings.Contains(batch.Waits, "active sandbox limit 3") {
		t.Fatalf("why the rest wait: %q", batch.Waits)
	}

	// Nothing was created or queued by any of that.
	var list api.List[api.Sandbox]
	h.must(200, "GET", "/v1/sandboxes", token, nil, &list)
	if len(list.Items) != 0 {
		t.Fatalf("a preview created sandboxes: %+v", list.Items)
	}
	var quota api.QuotaReport
	h.must(200, "GET", "/v1/quotas?orgId="+orgID, token, nil, &quota)
	if quota.OrgUsage.Queued != 0 || quota.OrgUsage.ActiveSandboxes != 0 {
		t.Fatalf("a preview changed usage: %+v", quota.OrgUsage)
	}

	// Pinned to the external pool: its free slots bound the start, and the
	// tenant quota still applies.
	pinned := small
	pinned.Placement = &api.Placement{AllowedPools: []string{"burst"}}
	ext := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: pinned, Count: 2})
	if ext.Decision.Pool != "burst" || ext.Accepted != 2 || ext.StartNow != 2 {
		t.Fatalf("pinned to burst: %+v / %+v", ext, ext.Decision)
	}

	// Once sandboxes run, the preview counts them.
	h.create(token, small)
	h.create(token, small)
	h.tick()
	after := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: small, Count: 3})
	if after.Accepted != 3 || after.StartNow != 1 || after.Waits == "" {
		t.Fatalf("with two running under a limit of three: %+v", after)
	}
}

// A refusal comes back as the answer, with the error create would return,
// and create still refuses the same body.
func TestPreviewReportsTheRefusalCreateWouldReturn(t *testing.T) {
	h := newHarness(t, overflowPolicy)
	_, _, token := h.tenant("acme", api.Quota{})
	secret := api.CreateSandboxRequest{Classification: "private-only", Placement: &api.Placement{AllowedPools: []string{"burst"}}}

	got := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: secret, Count: 4})
	if got.Accepted != 0 || got.StartNow != 0 || got.Refusal == nil || got.Decision.Outcome != "rejected" {
		t.Fatalf("private-only work pinned to an external pool: %+v", got)
	}
	var env api.ErrorEnvelope
	h.must(422, "POST", "/v1/sandboxes", token, secret, &env)
	if env.Error == nil || env.Error.Code != got.Refusal.Code || env.Error.Message != got.Refusal.Message {
		t.Fatalf("create refused with %+v, preview said %+v", env.Error, got.Refusal)
	}

	// Under overflow, an external pool held while the private one has room
	// takes the rest once it fills: four CPUs fill the private pool, and the
	// external one has ten slots.
	big := api.CreateSandboxRequest{Resources: &api.Resources{CPU: 4, MemoryMiB: 1024}}
	if got := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: big, Count: 3}); got.StartNow != 3 || got.Decision.Pool != "fc" {
		t.Fatalf("overflow should count the held external pool: %+v", got)
	}

	// A pool that is full keeps the sandbox waiting, not refused.
	h.must(200, "PUT", "/v1/policies/global", operatorToken, api.PlacementPolicy{External: api.ExternalNever}, nil)
	huge := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: api.CreateSandboxRequest{Resources: &api.Resources{CPU: 4, MemoryMiB: 1024}}, Count: 2})
	if huge.Decision.Outcome != "placed" || huge.Accepted != 2 || huge.StartNow != 1 || !strings.Contains(huge.Waits, "room for 1") {
		t.Fatalf("two sandboxes that each fill the private pool: %+v", huge)
	}
	// Once it is full, a preview says which pool waits and why, as the
	// scheduler would in the sandbox's status reason.
	h.create(token, api.CreateSandboxRequest{Resources: &api.Resources{CPU: 4, MemoryMiB: 1024}})
	h.tick()
	h.pools.Refresh(context.Background()) // read the pool's free capacity again
	full := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: api.CreateSandboxRequest{Resources: &api.Resources{CPU: 4, MemoryMiB: 1024}}})
	if full.Decision.Outcome != "waiting" || full.Accepted != 1 || full.StartNow != 0 || full.Waits != "waiting for capacity: fc (insufficient free capacity)" {
		t.Fatalf("with the private pool full: %+v", full)
	}
}

func TestPreviewExplainsMissingWorkloadCapabilities(t *testing.T) {
	h := newHarness(t, api.PlacementPolicy{External: api.ExternalNever})
	pool := api.Pool{Name: "containers", Adapter: "fake", Trust: api.TrustPrivate, Enabled: true}
	if err := h.store.UpsertPool(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	h.pools.Set(pool, fake.New(fake.Options{Trust: api.TrustPrivate, Features: []string{adapter.FeatureContainer}}))
	h.pools.Refresh(t.Context())
	_, _, token := h.tenant("portable-web", api.Quota{})
	for _, feature := range []string{adapter.FeatureMicroVM, adapter.FeatureEgressControl, adapter.FeaturePorts} {
		t.Run(feature, func(t *testing.T) {
			req := api.CreateSandboxRequest{
				Placement:    &api.Placement{AllowedPools: []string{pool.Name}},
				Capabilities: []string{feature},
			}
			got := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: req})
			if got.Accepted != 0 || got.Refusal == nil || got.Refusal.Code != api.CodeUnsupportedCapability || got.Decision == nil {
				t.Fatalf("preview accepted a capability the selected pool lacks: %+v", got)
			}
			for _, candidate := range got.Decision.Candidates {
				if candidate.Pool == pool.Name && !candidate.Eligible && strings.Contains(strings.Join(candidate.Reasons, " "), feature) {
					return
				}
			}
			t.Fatalf("preview did not name %s in the selected pool's reasons: %+v", feature, got.Decision)
		})
	}
}

// A preview needs the right to create, and malformed requests fail as they
// would on create.
func TestPreviewValidatesLikeCreate(t *testing.T) {
	h := newHarness(t, overflowPolicy)
	orgID, projectID, token := h.tenant("acme", api.Quota{})
	var key api.CreateAPIKeyResponse
	h.must(201, "POST", "/v1/api-keys", operatorToken, api.CreateAPIKeyRequest{Name: "ro", OrgID: orgID, ProjectID: projectID, Scopes: []string{"sandboxes:read"}}, &key)

	h.must(403, "POST", "/v1/sandboxes/preview", key.Token, api.PreviewSandboxRequest{}, nil)
	h.must(400, "POST", "/v1/sandboxes/preview", token, api.PreviewSandboxRequest{CreateSandboxRequest: api.CreateSandboxRequest{Profile: "nope"}}, nil)
	h.must(400, "POST", "/v1/sandboxes/preview", token, api.PreviewSandboxRequest{Count: -1}, nil)
	h.must(400, "POST", "/v1/sandboxes/preview", token, api.PreviewSandboxRequest{Count: api.MaxPreviewCount + 1}, nil)
	h.must(400, "POST", "/v1/sandboxes/preview", token, map[string]any{"bogus": true}, nil)
	// An operator key must name the project, as on create.
	h.must(400, "POST", "/v1/sandboxes/preview", operatorToken, api.PreviewSandboxRequest{}, nil)
	// A project key cannot ask about another project.
	_, otherProject, _ := h.tenant("other", api.Quota{})
	h.must(403, "POST", "/v1/sandboxes/preview", token, api.PreviewSandboxRequest{CreateSandboxRequest: api.CreateSandboxRequest{ProjectID: otherProject}}, nil)
}

func TestPreviewAndLaunchReportRuntimeSelection(t *testing.T) {
	h := newHarness(t, api.PlacementPolicy{External: api.ExternalNever})
	_, _, token := h.tenant("requirements", api.Quota{})
	pool := api.Pool{Name: "gcp", Adapter: "opensandbox", Trust: api.TrustPrivate, Enabled: true, Region: "us-central1",
		Config: map[string]string{"runtime": "kubernetes", "egress": "none"}}
	if err := h.store.UpsertPool(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	h.pools.Set(pool, fake.New(fake.Options{Trust: api.TrustPrivate, Features: []string{adapter.FeatureContainer, adapter.FeatureExec}}))
	h.pools.Refresh(t.Context())

	defaults := h.create(token, api.CreateSandboxRequest{})
	h.tick()
	if running := h.get(token, defaults.ID); running.Status != api.StatusRunning || running.Decision.Selected == nil {
		t.Fatalf("minimal launch did not use the defaults: %+v", running)
	}
	req := api.CreateSandboxRequest{
		Capabilities:          []string{adapter.FeatureContainer},
		PreferredCapabilities: []string{adapter.FeaturePorts, adapter.FeatureExec},
		Placement:             &api.Placement{AllowedEgress: []string{api.EgressNone}},
	}
	preview := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: req})
	assertSelection := func(dec *api.PlacementDecision) {
		t.Helper()
		if s := dec.Selected; s == nil || s.Pool != pool.Name || s.Adapter != "opensandbox" || s.RuntimeClass != "kubernetes" ||
			s.Region != pool.Region || s.Egress.Mode != "none" || len(s.EffectiveCapabilities) != 2 ||
			len(s.UnmetPreferences) != 1 || s.UnmetPreferences[0] != adapter.FeaturePorts {
			t.Fatalf("invalid placement selection: %+v", dec)
		}
	}
	assertSelection(preview.Decision)
	h.must(400, "POST", "/v1/sandboxes/preview", token, map[string]any{"preferredCapabilities": []string{"not-a-capability"}}, nil)
	live := h.create(token, req)
	h.tick()
	got := h.get(token, live.ID)
	if got.Status != api.StatusRunning {
		t.Fatalf("expected running sandbox: %+v", got)
	}
	assertSelection(got.Decision)

	req.Capabilities = append(req.Capabilities, adapter.FeaturePorts)
	if got := h.preview(token, api.PreviewSandboxRequest{CreateSandboxRequest: req}); got.Refusal == nil ||
		got.Refusal.Code != api.CodeUnsupportedCapability || got.Decision.Selected != nil {
		t.Fatalf("hard requirement should refuse same pool: %+v", got)
	}
}
