package opensandbox

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalPortUsesPrivateServerAndStripsClientCredentials(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(APIKeyHeader) != "pool-key" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected headers sent to provider on %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/v1/sandboxes/ref/endpoints/6080":
			if r.URL.Query().Get("use_server_proxy") != "true" || r.URL.Query().Has("expires") {
				t.Errorf("endpoint query did not request private proxy: %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"endpoint":"not-used.example.test","headers":{"OPEN-SANDBOX-SECURE-ACCESS-TOKEN":"sandbox-token"}}`)
		case "/v1/sandboxes/ref/proxy/6080/viewer.html":
			if r.Header.Get("OPEN-SANDBOX-SECURE-ACCESS-TOKEN") != "sandbox-token" || r.URL.Query().Get("tab") != "main" {
				t.Error("secure access token or query was lost")
			}
			fmt.Fprint(w, "viewer")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	a := New(Options{APIURL: upstream.URL + "/v1", APIKey: "pool-key", UseServerProxy: true})
	handler, err := a.LocalPort(t.Context(), "ref", 6080)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/viewer.html?tab=main", nil)
	request.Header.Set("Authorization", "Bearer project-key")
	request.Header.Set("Cookie", "local-admin=private")
	request.Header.Set(APIKeyHeader, "untrusted")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Result().StatusCode != http.StatusOK || recorder.Body.String() != "viewer" {
		t.Fatalf("unexpected proxy response: %d %s", recorder.Result().StatusCode, recorder.Body.String())
	}
}
