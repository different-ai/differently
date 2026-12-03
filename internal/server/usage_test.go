package server_test

import (
	"testing"

	"github.com/different-ai/differently/pkg/api"
)

// The usage key sees its own allocations even when another project uses the same pool.
func TestPoolUsageShowsRunningAllocationsAndRates(t *testing.T) {
	h := newHarness(t, api.PlacementPolicy{External: api.ExternalNever})
	_, _, key := h.tenant("metered", api.Quota{})
	_, _, other := h.tenant("other", api.Quota{})
	model := api.CostModel{Currency: "EUR", CPUHour: .25, MemoryGiBHour: .5, DiskGiBHour: .125, SandboxHour: 1}
	h.must(200, "PATCH", "/v1/admin/pools/fc", operatorToken, map[string]any{"costModel": model}, nil)
	size := api.Resources{CPU: 1, MemoryMiB: 2048, DiskGiB: 2}
	req := api.CreateSandboxRequest{Resources: &size}
	old := h.create(key, req)
	h.tick()
	h.must(202, "DELETE", "/v1/sandboxes/"+old.ID, key, nil, nil)
	h.tick()
	h.create(key, req)
	h.create(other, req)
	h.tick()

	var report api.UsageReport
	h.must(200, "GET", "/v1/usage", key, nil, &report)
	if len(report.Lines) != 1 {
		t.Fatalf("lines: %+v", report.Lines)
	}
	l := report.Lines[0]
	if l.Sandboxes != 2 || l.PoolDetails == nil || l.PoolDetails.Running != 1 || l.PoolDetails.Resources != size ||
		l.PoolDetails.HourlyEstimate != 2.5 || l.PoolDetails.CostModel == nil || *l.PoolDetails.CostModel != model ||
		l.CostCurrency != "EUR" || report.Total.CostCurrency != "EUR" || report.Total.PoolDetails != nil {
		t.Fatalf("unexpected metering: %+v, pool: %+v", report, l.PoolDetails)
	}
}

func TestUsageCostCurrencyRequiresComparablePrices(t *testing.T) {
	h := newHarness(t, overflowPolicy)
	_, _, key := h.tenant("currencies", api.Quota{})
	for _, pool := range []string{"fc", "burst"} {
		h.create(key, api.CreateSandboxRequest{Placement: &api.Placement{AllowedPools: []string{pool}}})
	}
	h.tick()
	h.must(200, "PATCH", "/v1/admin/pools/fc", operatorToken, map[string]any{"costModel": api.CostModel{Currency: "EUR", CPUHour: 1}}, nil)
	for _, tt := range []struct {
		name  string
		model api.CostModel
		want  string
	}{
		{"same currency", api.CostModel{Currency: "EUR", SandboxHour: 1}, "EUR"},
		{"mixed currencies", api.CostModel{Currency: "USD", SandboxHour: 1}, ""},
		{"currency missing", api.CostModel{SandboxHour: 1}, ""},
		{"rate missing", api.CostModel{Currency: "EUR"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h.must(200, "PATCH", "/v1/admin/pools/burst", operatorToken, map[string]any{"costModel": tt.model}, nil)
			var r api.UsageReport
			h.must(200, "GET", "/v1/usage?groupBy=project", key, nil, &r)
			if len(r.Lines) != 1 || r.Lines[0].Sandboxes != 2 || r.Total.CostCurrency != tt.want || r.Lines[0].CostCurrency != tt.want || r.Lines[0].PoolDetails != nil {
				t.Fatalf("unexpected combined estimate: %+v", r)
			}
		})
	}
}
