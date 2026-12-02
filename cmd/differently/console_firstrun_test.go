package main

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/pkg/api"
)

func writeDevToken(t *testing.T, token string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".differently", "dev")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The console runs for a long time. A dev server started, or restarted with
// a new token, after it began must still be reachable without a restart.
func TestConsoleSettingsFollowTheDevServerToken(t *testing.T) {
	isolate(t)
	before := load()
	if before.APIKey != "" {
		t.Fatalf("no dev server yet, got key %q", before.APIKey)
	}
	writeDevToken(t, "dly_first")
	if got := before.current(); got.APIKey != "dly_first" || got.Project != "prj_default" {
		t.Fatalf("dev server started later: %+v", got)
	}
	started := load()
	writeDevToken(t, "dly_second")
	if got := started.current().APIKey; got != "dly_second" {
		t.Fatalf("dev server restarted: key %q", got)
	}

	t.Setenv("DIFFERENTLY_API_KEY", "dly_chosen")
	if got := load().current().APIKey; got != "dly_chosen" {
		t.Fatalf("a key from the environment must be kept, got %q", got)
	}
	t.Setenv("DIFFERENTLY_API_KEY", "")
	t.Setenv("DIFFERENTLY_URL", "https://differently.example.com")
	if got := load().current().APIKey; got != "" {
		t.Fatalf("the dev token went to a remote server: %q", got)
	}
}

func TestDemoGalleryExplainsAnUnreachableServer(t *testing.T) {
	refused := &url.Error{Op: "Get", URL: "http://localhost:8080/v1/projects", Err: errors.New("dial tcp [::1]:8080: connect: connection refused")}
	if got := demoReach(refused, "http://localhost:8080").Error(); !strings.Contains(got, "no Differently server answered at http://localhost:8080") ||
		!strings.Contains(got, "differently-server --dev") || strings.Contains(got, "dial tcp") {
		t.Fatalf("no server: %q", got)
	}
	unauthenticated := api.Errorf(api.CodeUnauthenticated, "missing or malformed API key")
	if got := demoReach(unauthenticated, "http://localhost:8080").Error(); !strings.Contains(got, "differently login") {
		t.Fatalf("refused key: %q", got)
	}
	other := api.Errorf(api.CodeInternal, "store unavailable")
	if got := demoReach(other, "http://localhost:8080"); got != other {
		t.Fatalf("a server's own answer must pass through, got %v", got)
	}
}
