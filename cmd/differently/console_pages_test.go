package main

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func noRedirects() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Every screen and step has a path of its own that the server answers with
// the document that draws it, so a link or a reload lands where it was.
func TestConsoleServesEachPathItsPage(t *testing.T) {
	a, base := startLocalConsole(t, settings{URL: "http://127.0.0.1:1"})
	c := signedIn(t, a, base)
	documents := map[string]string{
		pageMain: `id="place"`, pageSetup: `id="setup-form"`, pageInstall: `data-page="install"`, pageDemos: `data-page="demos"`,
	}
	for path, page := range map[string]string{
		"/": pageMain, "/tour": pageMain, "/projects": pageMain, "/projects/prj_1": pageMain,
		"/projects/prj_1/sandboxes": pageMain, "/projects/prj_1/sandboxes/new": pageMain, "/sandboxes/new": pageMain,
		"/projects/prj_1/configuration": pageMain, "/projects/prj_1/deployments": pageMain, "/projects/prj_1/health": pageMain, "/projects/prj_1/costs": pageMain, "/projects/prj_1/activity?revision=2": pageMain,
		"/machine": pageMain, "/cloud": pageMain, "/cloud/secrets": pageMain,
		"/settings/installation": pageMain, "/settings/setup-file": pageMain,
		"/projects/new": pageSetup, "/projects/new/custom/provider": pageSetup, "/projects/prj_1/add": pageSetup,
		"/projects/prj_1/add/openwork": pageSetup, "/projects/prj_1/add/openwork/provider": pageSetup,
		"/projects/prj_1/add/openwork/configuration": pageSetup, "/projects/prj_1/add/custom/review": pageSetup,
		"/projects/prj_1/add/sandboxes/capacity": pageSetup, "/projects/prj_1/plans/team-openwork": pageSetup,
		"/plans": pageSetup, "/plans?file=%2Ftmp%2Fplan%2Fdifferently.yaml": pageSetup,
		"/providers/setup": pageInstall, "/providers/setup?cloud=gcp": pageInstall, "/demos": pageDemos,
	} {
		res, err := c.Get(base + path)
		code, text := body(t)(res, err)
		if code != http.StatusOK || !strings.Contains(text, documents[page]) {
			t.Errorf("GET %s: status %d, want the page %s", path, code, page)
		}
		if !strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'") || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("GET %s: headers %v", path, res.Header)
		}
	}
	// A page loads its files by absolute address, because its own is deep.
	for name, markers := range documents {
		page, _ := fs.ReadFile(localConsoleFiles, "localconsole/"+name)
		if relative := regexp.MustCompile(`(?:src|href)="[a-z][a-z-]*\.(?:js|css|png|svg)"`).FindAll(page, -1); len(relative) > 0 {
			t.Errorf("%s (%s) loads files by relative address: %s", name, markers, relative)
		}
	}
}

// An address the console does not have is a 404 page, never Summary; a page
// is not reachable by its file name either.
func TestConsoleUnknownPathIsNotFound(t *testing.T) {
	a, base := startLocalConsole(t, settings{URL: "http://127.0.0.1:1"})
	c := signedIn(t, a, base)
	for _, path := range []string{
		"/nothing", "/index.html", "/environment.html", "/install.html", "/demos.html", "/not-found.html",
		"/stacks", "/projects/", "/projects/prj_1/unknown", "/projects/prj_1/costs/more", "/projects/prj_1/health/more", "/projects/prj_1/add/unknown", "/projects/prj_1/add/openwork/capacity",
		"/projects/prj_1/add/sandboxes/review", "/projects/prj_1/plans", "/projects/new/openwork/provider/more",
		"/settings", "/cloud/secrets/more", "/missing.js", "/local/nothing",
	} {
		res, err := c.Get(base + path)
		code, text := body(t)(res, err)
		if code != http.StatusNotFound || !strings.Contains(text, "Page not found") || strings.Contains(text, `id="place"`) {
			t.Errorf("GET %s: status %d, want the 404 page", path, code)
		}
		if !strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'") {
			t.Errorf("GET %s: no content security policy on the 404 page", path)
		}
	}
	for path, kind := range map[string]string{
		"/routes.js": "javascript", "/icon.svg": "image/svg+xml", "/icon-192.png": "image/png", "/icon-512.png": "image/png",
		"/favicon.ico": "image/png", "/manifest.webmanifest": "application/manifest+json",
	} {
		res, err := c.Get(base + path)
		if code, _ := body(t)(res, err); code != http.StatusOK || !strings.Contains(res.Header.Get("Content-Type"), kind) {
			t.Errorf("GET %s: status %d, type %q", path, code, res.Header.Get("Content-Type"))
		}
	}
}

// The token opens the session on any page and the redirect drops it, so it
// stays out of the address bar, the window title and the history.
func TestConsoleTokenLandsOnThePageItOpened(t *testing.T) {
	a, base := startLocalConsole(t, settings{URL: "http://127.0.0.1:1"})
	for path, want := range map[string]string{
		"/?token=":         "/",
		"/tour?token=":     "/tour",
		"/demos?token=":    "/demos",
		"/projects?token=": "/projects",
		"/projects/prj_1/add/openwork/provider?token=": "/projects/prj_1/add/openwork/provider",
		"/providers/setup?cloud=gcp&token=":            "/providers/setup?cloud=gcp",
		"/projects/a%20b?token=":                       "/projects/a%20b",
	} {
		res, err := noRedirects().Get(base + path + a.token)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != want || len(res.Cookies()) != 2 {
			t.Errorf("GET %s<token>: status %d, to %q, %d cookies", path, res.StatusCode, res.Header.Get("Location"), len(res.Cookies()))
		}
	}
	// Not on an address that is no page, and not with another token.
	for _, path := range []string{"/nothing?token=" + a.token, "/local.js?token=" + a.token, "/local/server?token=" + a.token, "/tour?token=wrong", "/tour?token="} {
		res, err := noRedirects().Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden || len(res.Cookies()) != 0 {
			t.Errorf("GET %s: status %d, %d cookies", path, res.StatusCode, len(res.Cookies()))
		}
	}
}

// The address the command opens itself carries a code that works once: what
// a process list or a loading window showed of it opens nothing afterwards.
func TestConsoleLaunchCodeWorksOnce(t *testing.T) {
	a, base := startLocalConsole(t, settings{URL: "http://127.0.0.1:1"})
	address, err := a.launchAddress("/tour")
	if err != nil || !strings.HasPrefix(address, base+"/tour?token=") || strings.Contains(address, a.token) {
		t.Fatalf("launch address %q, %v", address, err)
	}
	get := func(address string) *http.Response {
		res, err := noRedirects().Get(address)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	if res := get(base + "/tour?token=guess"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("a guess: status %d", res.StatusCode)
	}
	first := get(address)
	if first.StatusCode != http.StatusSeeOther || first.Header.Get("Location") != "/tour" {
		t.Fatalf("first use: status %d, to %q", first.StatusCode, first.Header.Get("Location"))
	}
	var session string
	for _, ck := range first.Cookies() {
		if ck.Name == a.sessionCookie() {
			session = ck.Value
		}
	}
	if session != a.token {
		t.Fatal("the launch code did not start this session")
	}
	if res := get(address); res.StatusCode != http.StatusForbidden || len(res.Cookies()) != 0 {
		t.Fatalf("second use: status %d", res.StatusCode)
	}
	// The printed link still opens the session.
	if res := get(a.address("/")); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("the printed link after a launch: status %d", res.StatusCode)
	}
}

// A provider's Set up link lands on the page that sets it up.
func TestProviderSetupOpensItsPage(t *testing.T) {
	a, base := startLocalConsole(t, settings{URL: "http://127.0.0.1:1"})
	c := signedIn(t, a, base)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for provider, want := range map[string]string{
		"gcp": "/providers/setup?cloud=gcp", "azure": "/providers/setup?cloud=azure",
		"aws": "/projects/new?provider=aws", "context": "/projects/new?provider=context",
		"opensandbox": "/providers/setup?provider=opensandbox", "daytona": "/providers/setup?provider=daytona",
	} {
		res, err := c.Get(base + "/local/provider/setup?provider=" + provider)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if _, page := consolePage(strings.SplitN(want, "?", 2)[0]); !page || res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != want {
			t.Errorf("%s: status %d, to %q, want %q", provider, res.StatusCode, res.Header.Get("Location"), want)
		}
	}
}

// Screens are named by path. No page or script may produce an address of the
// earlier kinds: a fragment on the root, or a page's file name.
func TestConsoleProducesNoOldAddress(t *testing.T) {
	old := regexp.MustCompile("[\"'`]/#|href=\"#|(?:,|href\\s*=)\\s*[\"'`]#[a-z]" +
		"|location\\.hash\\s*=|hashchange|\\b(?:index|environment|install|demos)\\.html|wizard=")
	check := func(name string, text []byte) {
		for _, found := range old.FindAll(text, -1) {
			t.Errorf("%s produces an old address: %s", name, found)
		}
	}
	files, _ := fs.Glob(localConsoleFiles, "localconsole/*")
	for _, name := range files {
		if strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".html") {
			text, _ := fs.ReadFile(localConsoleFiles, name)
			check(name, text)
		}
	}
	if len(files) < 20 {
		t.Fatalf("read %d console files", len(files))
	}
	// The dashboard's pages keep their own hash addresses; what they must not
	// do is link into the console by an address it no longer has.
	old = regexp.MustCompile("[\"'`]/#|/(?:environment|install|demos)\\.html")
	shared, _ := filepath.Glob("../../internal/dashboard/static/*")
	for _, name := range shared {
		if strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".html") {
			text, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			check(name, text)
		}
	}
	if len(shared) < 10 {
		t.Fatalf("read %d dashboard files", len(shared))
	}
}
