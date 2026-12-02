package server_test

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/different-ai/differently/internal/adapters/fake"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

type localPortFixture struct{ *fake.Adapter }

func (p localPortFixture) LocalPort(_ context.Context, _ string, port int) (http.Handler, error) {
	if port != 8080 {
		return nil, adapter.Unsupported(adapter.FeatureLocalPorts)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Method+" "+r.URL.RequestURI())
	}), nil
}

func TestLocalPortRequiresProjectAndExecutionScope(t *testing.T) {
	h := newHarness(t, api.PlacementPolicy{})
	pool := api.Pool{Name: "fc", Adapter: "fake", Trust: api.TrustPrivate, Enabled: true}
	h.pools.Set(pool, localPortFixture{fake.New(fake.Options{Trust: api.TrustPrivate, Features: []string{adapter.FeatureLocalPorts}})})
	h.pools.Refresh(t.Context())
	org, project, key := h.tenant("local-owner", api.Quota{})
	_, _, other := h.tenant("local-other", api.Quota{})
	var readOnly api.CreateAPIKeyResponse
	h.must(http.StatusCreated, http.MethodPost, "/v1/api-keys", operatorToken, api.CreateAPIKeyRequest{
		Name: "viewer", OrgID: org, ProjectID: project, Scopes: []string{"sandboxes:read"},
	}, &readOnly)
	sb := h.create(key, api.CreateSandboxRequest{Capabilities: []string{adapter.FeatureLocalPorts}})
	h.tick()
	path := "/v1/sandboxes/" + sb.ID + "/local-port/8080"
	h.must(http.StatusNoContent, http.MethodGet, path, key, nil, nil)
	h.must(http.StatusNotFound, http.MethodGet, path, other, nil, nil)
	h.must(http.StatusForbidden, http.MethodGet, path+"/app", readOnly.Token, nil, nil)
	h.must(http.StatusUnauthorized, http.MethodGet, path+"/app", "", nil, nil)
	var body string
	if status := h.call(http.MethodPost, path+"/app?test=1", key, nil, &body); status != http.StatusOK || body != "POST /app?test=1" {
		t.Fatalf("application result: status=%d body=%q", status, body)
	}
}
