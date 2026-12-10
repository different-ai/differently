package server_test

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/adapters/fake"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

type signedPortFixture struct {
	*fake.Adapter
	origin string
}

func (p signedPortFixture) ExposePort(_ context.Context, ref string, port int) (string, error) {
	return fmt.Sprintf("%s/%s/%d/zzzzzz/aabbccddk/", p.origin, ref, port), nil
}

func TestSandboxGatewayGrantsAndPermissions(t *testing.T) {
	const credential = "a-dedicated-random-looking-test-credential"
	const resolver = "/v1/gateway/resolve"
	t.Setenv("DIFFERENTLY_GATEWAY_DOMAIN", "sandboxes.example.test")
	t.Setenv("DIFFERENTLY_GATEWAY_CREDENTIAL", credential)
	h := newHarness(t, api.PlacementPolicy{})
	for _, name := range []string{"azure", "gcp"} {
		pool := api.Pool{Name: name, Adapter: "opensandbox", Trust: api.TrustPrivate, Enabled: true,
			Config: map[string]string{"ports": "signed"}}
		if err := h.store.UpsertPool(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		a := fake.New(fake.Options{Trust: api.TrustPrivate, Features: []string{adapter.FeaturePorts}})
		h.pools.Set(pool, signedPortFixture{a, "http://" + name + ".private"})
	}
	h.pools.Refresh(t.Context())
	_, _, key := h.tenant("gateway-owner", api.Quota{})
	_, _, other := h.tenant("gateway-other", api.Quota{})
	a := h.create(key, api.CreateSandboxRequest{Placement: &api.Placement{AllowedPools: []string{"azure"}}})
	b := h.create(key, api.CreateSandboxRequest{Placement: &api.Placement{AllowedPools: []string{"gcp"}}})
	h.tick()
	path := func(sb api.Sandbox) string { return "/v1/sandboxes/" + sb.ID + "/ports" }
	expose := func(sb api.Sandbox, port int, mode string) api.PortURL {
		var result api.PortURL
		h.must(200, "POST", path(sb), key, api.PortRequest{Port: port, Mode: mode}, &result)
		return result
	}
	route := func(link api.PortURL) map[string]string {
		u, err := url.Parse(link.URL)
		if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Host, ".sandboxes.example.test") {
			t.Fatalf("unexpected route URL host: %v", err)
		}
		return map[string]string{"host": u.Host, "token": u.Query().Get("__dly_access")}
	}

	first := expose(a, 8080, "")
	if first.Mode != "gateway" || first.Pool != "azure" || first.ExpiresAt == nil {
		t.Fatal("missing Azure gateway metadata")
	}
	if repeat := expose(a, 8080, "gateway"); repeat.URL != first.URL || !repeat.ExpiresAt.Equal(*first.ExpiresAt) {
		t.Fatal("repeat exposure changed the current grant")
	}
	second, sibling := expose(b, 8080, ""), expose(a, 8081, "")
	for _, pair := range []struct {
		link api.PortURL
		pool string
	}{{first, "azure"}, {second, "gcp"}, {sibling, "azure"}} {
		var target struct{ Upstream, Pool string }
		h.must(200, "POST", resolver, credential, route(pair.link), &target)
		if target.Pool != pair.pool || !strings.HasPrefix(target.Upstream, "http://"+pair.pool+".private/") {
			t.Fatalf("resolver picked wrong runtime: pool %s", target.Pool)
		}
	}

	firstRoute := route(first)
	h.must(401, "POST", resolver, key, firstRoute, nil)
	h.must(401, "POST", resolver, operatorToken, firstRoute, nil)
	h.must(404, "POST", resolver, credential, map[string]string{"host": firstRoute["host"]}, nil)
	for _, independent := range []api.PortURL{second, sibling} {
		otherRoute := route(independent)
		if otherRoute["host"] == firstRoute["host"] {
			t.Fatal("independent route shares browser origin")
		}
		otherRoute["token"] = firstRoute["token"]
		h.must(404, "POST", resolver, credential, otherRoute, nil)
	}
	h.must(401, "POST", "/v1/sandboxes", credential, nil, nil)
	h.must(401, "DELETE", "/v1/sandboxes/"+a.ID, credential, nil, nil)
	h.must(401, "PUT", "/v1/policies/global", credential, nil, nil)
	h.must(401, "GET", "/v1/admin/secrets", credential, nil, nil)
	h.must(401, "POST", path(a), credential, api.PortRequest{Port: 8080}, nil)
	h.must(404, "DELETE", path(a)+"/8080", other, nil, nil)

	native := expose(a, 8080, "native")
	if !strings.HasPrefix(native.URL, "http://azure.private/") {
		t.Fatal("native exposure lost its provider URL")
	}
	h.must(204, "DELETE", path(a)+"/8080", key, nil, nil)
	h.must(404, "POST", resolver, credential, firstRoute, nil)
	renewed := route(expose(a, 8080, "gateway"))
	if renewed["host"] != firstRoute["host"] || renewed["token"] == firstRoute["token"] {
		t.Fatal("revocation did not rotate the token while preserving the route hostname")
	}
	h.must(404, "POST", resolver, credential, firstRoute, nil)
	if _, err := h.store.UpdateSandbox(t.Context(), a.ID, func(current *store.SandboxRecord) error {
		r := current.PortRoutes[8080]
		r.ExpiresAt = time.Now().Add(-time.Second)
		current.PortRoutes[8080] = r
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.must(404, "POST", resolver, credential, renewed, nil)
	reissued := route(expose(a, 8080, "gateway"))
	if reissued["host"] != renewed["host"] || reissued["token"] == renewed["token"] {
		t.Fatal("reissuing an expired grant did not rotate its token on the same hostname")
	}
	h.must(200, "POST", resolver, credential, reissued, nil)
	h.must(404, "POST", resolver, credential, renewed, nil)
	h.must(200, "POST", resolver, credential, route(sibling), nil)
	h.must(202, "DELETE", "/v1/sandboxes/"+b.ID, key, nil, nil)
	h.must(404, "POST", resolver, credential, route(second), nil)
}
