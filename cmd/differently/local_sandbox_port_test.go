package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

func TestLocalSandboxForwardBindsLoopbackAndNeverPublishes(t *testing.T) {
	var app, publish atomic.Int32
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-project-key" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected forwarded credentials on %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/v1/sandboxes/sb_test/local-port/6080":
			w.WriteHeader(http.StatusNoContent)
		case "/v1/sandboxes/sb_test/local-port/6080/viewer.html":
			app.Add(1)
			w.Header().Set("Set-Cookie", "foreign=session")
			fmt.Fprint(w, "viewer")
		case "/v1/sandboxes/sb_test/ports":
			publish.Add(1)
			http.Error(w, "unexpected publish", http.StatusBadRequest)
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiServer.Close()
	c := client.New(apiServer.URL, "test-project-key")
	address, closeForward, err := startLocalSandboxPort(t.Context(), t.Context(), c, api.Sandbox{ID: "sb_test"}, 6080)
	if err != nil {
		t.Fatal(err)
	}
	defer closeForward()
	local, _ := url.Parse(address)
	if local.Scheme != "http" || local.Hostname() != "127.0.0.1" {
		t.Fatalf("unexpected listener %s", address)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, address+"/viewer.html", nil)
	req.Header.Set("Cookie", "local-admin=private")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || string(body) != "viewer" || res.Header.Get("Set-Cookie") != "" || app.Load() != 1 || publish.Load() != 0 {
		t.Fatalf("local app body=%q status=%d app=%d publish=%d err=%v", body, res.StatusCode, app.Load(), publish.Load(), err)
	}
}
