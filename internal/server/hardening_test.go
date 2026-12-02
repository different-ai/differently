package server_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/server"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/api"
)

// failingStore fails audit appends on demand.
type failingStore struct {
	store.Store
	fail atomic.Bool
}

func (f *failingStore) AppendAudit(ctx context.Context, ev api.AuditEvent) (api.AuditEvent, error) {
	if f.fail.Load() {
		return ev, errors.New("audit storage offline")
	}
	return f.Store.AppendAudit(ctx, ev)
}

func TestAuditFailClosed(t *testing.T) {
	for _, closed := range []bool{true, false} {
		var fs *failingStore
		h := newHarnessWith(t, api.PlacementPolicy{}, func(c *config.Config) { c.Audit.FailClosed = closed },
			func(s store.Store) store.Store { fs = &failingStore{Store: s}; return fs })
		_, _, token := h.tenant("acme", api.Quota{})
		fs.fail.Store(true)
		var e api.ErrorEnvelope
		code := h.call("POST", "/v1/sandboxes", token, api.CreateSandboxRequest{}, &e)
		recs, _ := h.store.ListSandboxes(context.Background(), store.SandboxFilter{})
		switch {
		case closed && (code != 503 || len(recs) != 0):
			t.Fatalf("fail-closed: status %d, %d sandboxes admitted (%+v)", code, len(recs), e.Error)
		case !closed && (code != 202 || len(recs) != 1):
			t.Fatalf("fail-open: status %d, %d sandboxes", code, len(recs))
		}
		// Reads keep working either way.
		if code := h.call("GET", "/v1/sandboxes", token, nil, nil); code != 200 {
			t.Fatalf("reads blocked: %d", code)
		}
		fs.fail.Store(false)
		var report server.TrustReport
		h.must(200, "GET", "/v1/admin/trust-report", operatorToken, nil, &report)
		mentionsFailOpen := strings.Contains(strings.Join(report.Limitations, " "), "fail-open")
		if mentionsFailOpen == closed {
			t.Fatalf("trust report fail-open limitation shown=%v with failClosed=%v", mentionsFailOpen, closed)
		}
	}
}

func TestMetricsCanLeaveTheAPIListener(t *testing.T) {
	h := newHarnessWith(t, api.PlacementPolicy{}, func(c *config.Config) { c.Metrics.Listen = ":0" }, nil)
	resp, err := http.Get(h.srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("/metrics still on the API listener: %d", resp.StatusCode)
	}
	plain := newHarness(t, api.PlacementPolicy{})
	resp, err = http.Get(plain.srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("default /metrics: %d", resp.StatusCode)
	}
}

func TestOperatorCompletesTerminationWithMissingBackend(t *testing.T) {
	h := newHarness(t, api.PlacementPolicy{})
	_, _, token := h.tenant("lost", api.Quota{})
	sb := h.create(token, api.CreateSandboxRequest{})
	h.tick()
	endpoint := "/v1/admin/sandboxes/" + sb.ID + "/terminate"
	body := map[string]any{"skipBackend": true, "reason": "runtime retired"}
	h.must(403, "POST", endpoint, token, body, nil)
	h.must(409, "POST", endpoint, operatorToken, body, nil)
	h.must(202, "DELETE", "/v1/sandboxes/"+sb.ID, token, nil, nil)
	ctx := context.Background()
	_, err := h.store.UpdateSandbox(ctx, sb.ID, func(r *store.SandboxRecord) error { r.Pool = "decommissioned"; return nil })
	if err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.must(400, "POST", endpoint, operatorToken, map[string]any{"skipBackend": true}, nil)
	for range 2 {
		h.must(200, "POST", endpoint, operatorToken, body, nil)
	}
	rec, err := h.store.GetSandbox(ctx, sb.ID)
	if err != nil || rec.Status != api.StatusTerminated || rec.EndedAt == nil || rec.RunningSince != nil {
		t.Fatalf("termination: %+v %v", rec, err)
	}
	events, err := h.store.ListAudit(ctx, store.AuditFilter{Action: "admin.sandbox_abandon", Limit: 10})
	if err != nil || len(events) != 1 || events[0].Resource != sb.ID || events[0].Details["reason"] != "runtime retired" {
		t.Fatalf("abandon audit: %+v %v", events, err)
	}
	if h.fc.Count() != 1 {
		t.Fatal("operator completion contacted the backend")
	}
}

// The config file's global policy is read only while none is stored. A
// stored one that differs hides it, and the trust report says so, because a
// later change to the config file (Helm's config.policy) would do nothing.
func TestTrustReportNamesAConfigPolicyAStoredOneHides(t *testing.T) {
	h := newHarness(t, api.PlacementPolicy{External: api.ExternalNever, AllowedRegions: []string{"eu-west"}})
	shadowed := func() bool {
		var report server.TrustReport
		h.must(200, "GET", "/v1/admin/trust-report", operatorToken, nil, &report)
		return strings.Contains(strings.Join(report.Limitations, " "), "not read while a stored one exists")
	}
	if shadowed() {
		t.Fatal("nothing is stored yet, so nothing is hidden")
	}
	h.must(200, "PUT", "/v1/policies/global", operatorToken, api.PlacementPolicy{External: api.ExternalNever, AllowedRegions: []string{"eu-west"}}, nil)
	if shadowed() {
		t.Fatal("a stored policy equal to the config file's hides nothing")
	}
	h.must(200, "PUT", "/v1/policies/global", operatorToken, api.PlacementPolicy{External: api.ExternalNever}, nil)
	if !shadowed() {
		t.Fatal("a stored policy that differs from the config file's is not reported")
	}
	h.must(204, "DELETE", "/v1/policies/global", operatorToken, nil, nil)
	if shadowed() {
		t.Fatal("deleting the stored policy goes back to the config file's")
	}
}
