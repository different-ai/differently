package opensandbox

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/different-ai/differently/pkg/api"
)

func TestVerifyActualEgressPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		rules      []map[string]string
		ok         bool
	}{
		{"matching rules, different order", "dns+nft", []map[string]string{{"target": "b.example", "action": "allow"}, {"target": "a.example", "action": "allow"}}, true},
		{"DNS-only runtime", "dns", []map[string]string{{"target": "a.example", "action": "allow"}, {"target": "b.example", "action": "allow"}}, false},
		{"missing enforcement mode", "", nil, false},
		{"broader rule", "dns+nft", []map[string]string{{"target": "*.example", "action": "allow"}, {"target": "b.example", "action": "allow"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/v1/sandboxes/ref/networkpolicy" || r.Header.Get(APIKeyHeader) != "test-key" {
					t.Errorf("unexpected policy read %s %s", r.Method, r.URL.Path)
				}
				json.NewEncoder(w).Encode(map[string]any{"status": "ok", "mode": "enforcing", "enforcementMode": tc.mode, "policy": map[string]any{"defaultAction": "deny", "egress": tc.rules}})
			}))
			defer server.Close()
			opts, err := FromConfig(map[string]string{"apiURL": server.URL + "/v1", "egress": "allowlist", "egressAllow": "a.example,b.example"}, api.TrustPrivate, "test-key")
			if err != nil {
				t.Fatal(err)
			}
			if err := New(opts).VerifyEgress(t.Context(), "ref"); (err == nil) != tc.ok {
				t.Fatalf("VerifyEgress returned %v", err)
			}
		})
	}
}
