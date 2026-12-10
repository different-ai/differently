package server_test

import (
	"encoding/json"
	"testing"

	"github.com/different-ai/differently/pkg/api"
)

func TestSandboxMetadataIsDisplayContext(t *testing.T) {
	h := newHarness(t, api.PlacementPolicy{External: api.ExternalNever})
	_, project, key := h.tenant("sandbox-metadata", api.Quota{})
	_, foreignProject, foreign := h.tenant("other-project", api.Quota{})
	request := api.CreateSandboxRequest{Labels: map[string]string{"suite": "one"}, Metadata: api.Metadata{
		"projectId": json.RawMessage(`"` + foreignProject + `"`), "caller": json.RawMessage(`{"id":[42,{"ok":true}]}`),
	}}
	current := h.create(key, request)
	h.tick()
	sandbox := h.get(key, current.ID)
	if sandbox.ProjectID != project || string(sandbox.Metadata["projectId"]) != `"`+foreignProject+`"` ||
		string(sandbox.Metadata["caller"]) != `{"id":[42,{"ok":true}]}` {
		t.Fatalf("wrong sandbox identity or metadata: %+v", sandbox)
	}
	h.must(404, "GET", "/v1/sandboxes/"+current.ID, foreign, nil, nil)
	var report api.UsageReport
	h.must(200, "GET", "/v1/usage?groupBy=sandbox", key, nil, &report)
	if len(report.Lines) != 1 || report.Lines[0].Key != current.ID {
		t.Fatalf("usage was not attributed by sandbox ID: %+v", report)
	}
	h.must(200, "GET", "/v1/usage?groupBy=sandbox", foreign, nil, &report)
	if len(report.Lines) != 0 {
		t.Fatal("foreign project received sandbox usage")
	}
	var results api.List[api.Sandbox]
	h.must(200, "GET", "/v1/sandboxes?label=suite%3Done", key, nil, &results)
	if len(results.Items) != 1 || results.Items[0].ID != current.ID {
		t.Fatal("label filter changed")
	}
}
