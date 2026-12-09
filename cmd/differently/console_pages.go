package main

import (
	"io/fs"
	"net/http"
	"slices"
	"strings"
)

// Every screen and step of the local console has a path, so it can be linked,
// reloaded and reached with Back and Forward. The same list is in
// localconsole/routes.js, which reads a path in the browser, and in
// docs/guides/local-console.md.

const (
	pageMain     = "index.html"       // Summary, Projects, a project, Create sandbox and the settings pages
	pageSetup    = "environment.html" // project setup and a saved plan
	pageInstall  = "install.html"     // provider setup
	pageDemos    = "demos.html"
	pageNotFound = "not-found.html"
)

// setupStarts are the ways project setup starts, with the steps each has.
var setupStarts = map[string][]string{
	"sandboxes": {"capacity"},
	"openwork":  {"provider", "configuration", "review"},
	"custom":    {"provider", "configuration", "review"},
	// The sandbox templates: a cluster with the runtime, sized for one kind of sandbox.
	"android": {"provider", "configuration", "review"},
	"omarchy": {"provider", "configuration", "review"},
	// The notes example, which only a practice run offers (practice_notes.go).
	practiceNotesPreset: {"provider", "configuration", "review"},
}

// consolePage names the document that draws a path. Anything else is a file
// the pages load, or nothing.
func consolePage(p string) (string, bool) {
	switch p {
	case "/", "/tour", "/projects", "/sandboxes/new", "/machine", "/cloud", "/cloud/secrets",
		"/settings/installation", "/settings/setup-file":
		return pageMain, true
	case "/plans":
		return pageSetup, true
	case "/providers/setup":
		return pageInstall, true
	case "/demos":
		return pageDemos, true
	}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(parts) < 2 || parts[0] != "projects" || slices.Contains(parts, "") {
		return "", false
	}
	// /projects/new starts a project; every other second part is a project ID.
	if parts[1] == "new" {
		return pageSetup, setupSteps(parts[2:])
	}
	rest := parts[2:]
	switch {
	case len(rest) == 0:
		return pageMain, true
	case rest[0] == "sandboxes" && (len(rest) == 1 || len(rest) == 2 && rest[1] == "new"):
		return pageMain, true
	case len(rest) == 1 && slices.Contains([]string{"configuration", "deployments", "health", "costs", "activity"}, rest[0]):
		// A project's tabs after Overview.
		return pageMain, true
	case rest[0] == "plans" && len(rest) == 2:
		return pageSetup, true
	case rest[0] == "add":
		return pageSetup, setupSteps(rest[1:])
	}
	return "", false
}

// setupSteps reports whether the parts after /add name a start and one of
// its steps, or stop before either.
func setupSteps(parts []string) bool {
	if len(parts) > 0 && parts[0] == practiceNotesPreset && practiceRun == nil {
		return false
	}
	switch len(parts) {
	case 0:
		return true
	case 1:
		return setupStarts[parts[0]] != nil
	case 2:
		return slices.Contains(setupStarts[parts[0]], parts[1])
	}
	return false
}

// consolePages serves the page a path names, the files pages load, and a 404
// page for everything else. A page is never reachable by its file name.
func consolePages() http.Handler {
	pages, _ := fs.Sub(localConsoleFiles, "localconsole")
	files := http.FileServerFS(pages)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if page, ok := consolePage(r.URL.Path); ok {
			servePage(w, r, pages, page, http.StatusOK)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		// A page with no icon of its own (the dashboard) asks for this one.
		if name == "favicon.ico" {
			name, r = "icon-192.png", r.Clone(r.Context())
			r.URL.Path = "/" + name
		}
		if info, err := fs.Stat(pages, name); err == nil && !info.IsDir() && !strings.HasSuffix(name, ".html") {
			if strings.HasSuffix(name, ".webmanifest") {
				w.Header().Set("Content-Type", "application/manifest+json")
			}
			files.ServeHTTP(w, r)
			return
		}
		servePage(w, r, pages, pageNotFound, http.StatusNotFound)
	})
}

func servePage(w http.ResponseWriter, r *http.Request, pages fs.FS, name string, status int) {
	page, err := fs.ReadFile(pages, name)
	if err != nil {
		http.Error(w, "this page is missing from the console", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(page)
	}
}
