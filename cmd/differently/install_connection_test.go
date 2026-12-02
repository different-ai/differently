package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/pkg/api"
)

func TestInstallConnectionIssuesProjectKeyAndRejectsInvalidPublicAddress(t *testing.T) {
	var grant api.CreateAPIKeyRequest
	var preview api.CreateSandboxRequest
	requests := 0
	operator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if got := r.Header.Get("Authorization"); got != "Bearer operator-token" {
			t.Errorf("missing operator authorization on %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			fmt.Fprint(w, `{"installation":"inst_install"}`)
		case "/v1/admin/organizations":
			if r.Method == "GET" {
				fmt.Fprint(w, `{"items":[]}`)
			} else {
				fmt.Fprint(w, `{"organization":{"id":"org_apps"},"project":{"id":"prj_app","orgId":"org_apps"}}`)
			}
		case "/v1/api-keys":
			if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
				t.Error(err)
			}
			fmt.Fprint(w, `{"id":"key_app","token":"application-token"}`)
		case "/v1/templates":
			fmt.Fprint(w, `{"items":[{"name":"agent-browser"}]}`)
		case "/v1/sandboxes/preview":
			if err := json.NewDecoder(r.Body).Decode(&preview); err != nil {
				t.Error(err)
			}
			if preview.ProjectID == "prj_app" {
				fmt.Fprint(w, `{"accepted":1}`)
			} else {
				fmt.Fprint(w, `{"accepted":0}`)
			}
		default:
			t.Errorf("unexpected call %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer operator.Close()
	connection := settings{URL: operator.URL, APIKey: "operator-token", Project: "prj_configured"}
	plan := installPlan{Request: installRequest{Cloud: "gcp"}, APIURL: "https://127.0.0.1"}
	got, err := connectionHandoff(t.Context(), plan, connection)
	if err != nil || got.Key != "application-token" || got.URL != operator.URL || !got.Local || got.Notice == "" || got.ProjectID != "prj_app" || got.BrowserNotice != "" {
		t.Fatalf("unexpected install handoff: %+v, %v", got, err)
	}
	if preview.ProjectID != "prj_app" || preview.Template != "agent-browser" || !slices.Equal(preview.Capabilities, []string{"exec", "files"}) {
		t.Fatalf("browser placement preview used unexpected requirements: %+v", preview)
	}
	if grant.ProjectID != "prj_app" || grant.OrgID != "org_apps" || !slices.Equal(grant.Scopes, []string{
		auth.ScopeSandboxesRead, auth.ScopeSandboxesWrite, auth.ScopeSandboxesExec,
	}) {
		t.Fatalf("key is not limited to the application project: %+v", grant)
	}

	plan.Request.Cloud = "existing"
	plan.APIURL = ""
	before := requests
	got, err = connectionHandoff(t.Context(), plan, connection)
	if err != nil || got.URL != operator.URL || !got.Local || got.ProjectID != "prj_configured" ||
		got.Key != "" || got.BrowserNotice == "" || requests != before+3 {
		t.Fatalf("unexpected existing handoff: %+v, %v", got, err)
	}
}
