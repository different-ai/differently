package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/different-ai/differently/internal/cloudadmin"
)

// cloudStepsFixture is the Cloud resources page after a scan as
// ops@example.com that found Cloud Asset Inventory turned off in
// openwork-rnd and the account unable to search locked-project. It records
// the commands a step runs instead of running them.
func cloudStepsFixture(t *testing.T, active *string) ([]cloudStep, *http.ServeMux, func() [][]string) {
	t.Helper()
	var mu sync.Mutex
	var ran [][]string
	old := runInstallCommand
	t.Cleanup(func() { runInstallCommand = old })
	runInstallCommand = func(_ context.Context, _ []byte, binary string, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, append([]string{binary}, args...))
		return nil, nil
	}
	s := &cloudSteps{activeAccount: func(context.Context) string { return *active }}
	steps := s.offer(cloudadmin.Inventory{GoogleAccount: "ops@example.com", Coverage: []cloudadmin.Coverage{
		{Provider: "AWS", Scope: "123456789012"},
		{Provider: "GCP", Scope: "locked-project", Problem: "This account cannot search resources", Blocker: cloudadmin.BlockerAccessDenied},
		{Provider: "GCP", Scope: "openwork-rnd", Problem: "Cloud Asset Inventory is turned off", Partial: true, Blocker: cloudadmin.BlockerAPIDisabled},
	}})
	mux := http.NewServeMux()
	s.routes(mux)
	return steps, mux, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(ran)
	}
}

func postCloudFix(mux *http.ServeMux, payload string) (int, string) {
	req := httptest.NewRequest("POST", "/local/cloud/fix", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestCloudAssetStepOfferedOnlyWhereTheAPIIsOff(t *testing.T) {
	active := "ops@example.com"
	steps, _, _ := cloudStepsFixture(t, &active)
	want := []string{"gcloud", "services", "enable", "cloudasset.googleapis.com", "--project=openwork-rnd", "--account=ops@example.com", "--quiet"}
	if len(steps) != 1 || steps[0].Provider != "GCP" || steps[0].Scope != "openwork-rnd" || steps[0].ID != fixEnableAPI ||
		steps[0].Label != "Turn on Cloud Asset Inventory in openwork-rnd" || len(steps[0].Commands) != 1 || !slices.Equal(steps[0].Commands[0], want) {
		t.Fatalf("steps %+v", steps)
	}
	if !strings.Contains(steps[0].Detail, "Turns on an API in the Google Cloud project") || !strings.Contains(steps[0].Detail, "a minute or two") ||
		strings.Contains(strings.ToLower(steps[0].Detail), "free") {
		t.Fatalf("detail %q", steps[0].Detail)
	}
	// With no account, the scan cannot say whose step it would be.
	if steps := (&cloudSteps{}).offer(cloudadmin.Inventory{Coverage: []cloudadmin.Coverage{{Provider: "GCP", Scope: "openwork-rnd", Blocker: cloudadmin.BlockerAPIDisabled}}}); len(steps) != 0 {
		t.Fatal(steps)
	}
}

func TestCloudAssetStepRunsOnlyWhatTheScanOffered(t *testing.T) {
	active := "ops@example.com"
	_, mux, ran := cloudStepsFixture(t, &active)
	for name, payload := range map[string]string{
		"permission denied":       `{"cloud":"gcp","account":"locked-project","fix":"enable-api"}`,
		"a project not reported":  `{"cloud":"gcp","account":"other-project","fix":"enable-api"}`,
		"another step":            `{"cloud":"gcp","account":"openwork-rnd","fix":"create-cluster","cluster":"x","location":"us-central1"}`,
		"another cloud":           `{"cloud":"azure","account":"openwork-rnd","fix":"enable-api"}`,
		"another account by name": `{"cloud":"gcp","account":"openwork-rnd","identity":"other@example.com","fix":"enable-api"}`,
	} {
		if code, s := postCloudFix(mux, payload); code != http.StatusConflict {
			t.Errorf("%s: %d %s", name, code, s)
		}
	}
	// The browser cannot send a command.
	if code, _ := postCloudFix(mux, `{"cloud":"gcp","account":"openwork-rnd","fix":"enable-api","commands":[["gcloud","projects","delete","openwork-rnd"]]}`); code != http.StatusBadRequest {
		t.Fatal(code)
	}
	active = "other@example.com"
	if code, s := postCloudFix(mux, `{"cloud":"gcp","account":"openwork-rnd","fix":"enable-api"}`); code != http.StatusConflict || !strings.Contains(s, "another account") {
		t.Fatal(code, s)
	}
	if got := ran(); len(got) != 0 {
		t.Fatalf("ran %v", got)
	}
	active = "ops@example.com"
	code, s := postCloudFix(mux, `{"cloud":"gcp","account":"openwork-rnd","identity":"ops@example.com","fix":"enable-api"}`)
	if code != http.StatusOK || !strings.Contains(s, `"done":true`) {
		t.Fatal(code, s)
	}
	want := [][]string{{"gcloud", "services", "enable", "cloudasset.googleapis.com", "--project=openwork-rnd", "--account=ops@example.com", "--quiet"}}
	if got := ran(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("ran %v", got)
	}
	// Done once; it is offered again only when a new scan finds the API off.
	if code, _ := postCloudFix(mux, `{"cloud":"gcp","account":"openwork-rnd","fix":"enable-api"}`); code != http.StatusConflict || len(ran()) != 1 {
		t.Fatal(code, ran())
	}
}
