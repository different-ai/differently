package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/pkg/api"
)

// fakePage is a console page as `differently console show` sees one: it
// holds the event stream open and answers each show.
type fakePage struct {
	client *http.Client
	base   string
	link   string
	shows  chan windowShow
}

func connectPage(t *testing.T, c *http.Client, base string) *fakePage {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/local/window/events", nil)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("events: status %d, %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	p := &fakePage{client: c, base: base, shows: make(chan windowShow, 4)}
	hello := make(chan string, 1)
	go func() {
		defer res.Body.Close()
		lines := bufio.NewScanner(res.Body)
		event := ""
		for lines.Scan() {
			line := lines.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data := strings.TrimPrefix(line, "data: ")
				switch event {
				case "hello":
					var h struct{ Link string }
					_ = json.Unmarshal([]byte(data), &h)
					hello <- h.Link
				case "show":
					var s windowShow
					_ = json.Unmarshal([]byte(data), &s)
					p.shows <- s
				}
			}
		}
	}()
	select {
	case p.link = <-hello:
	case <-time.After(5 * time.Second):
		t.Fatal("the event stream sent no hello")
	}
	return p
}

func (p *fakePage) next(t *testing.T) windowShow {
	t.Helper()
	select {
	case s := <-p.shows:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the page got no show")
		return windowShow{}
	}
}

func (p *fakePage) answer(t *testing.T, s windowShown) {
	t.Helper()
	data, _ := json.Marshal(s)
	res, err := p.client.Post(p.base+"/local/window/shown", "application/json", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("answer: status %d", res.StatusCode)
	}
}

// consoleShow runs `differently console show args... -o json` and gives its
// answer and error.
func consoleShow(t *testing.T, args ...string) (showAnswer, error) {
	t.Helper()
	root := newRoot()
	t.Cleanup(func() { flagURL, flagKey, flagProject, flagOutput = "", "", "", "" })
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&strings.Builder{})
	root.SetArgs(append(append([]string{"console", "show"}, args...), "-o", "json"))
	err := root.Execute()
	var got showAnswer
	if jerr := json.Unmarshal([]byte(out.String()), &got); jerr != nil {
		t.Fatalf("console show %v printed %q (%v)", args, out.String(), err)
	}
	return got, err
}

// showAsync is consoleShow in the background, for a page to answer meanwhile.
func showAsync(t *testing.T, args ...string) <-chan showAnswer {
	t.Helper()
	done := make(chan showAnswer, 1)
	go func() {
		got, _ := consoleShow(t, args...)
		done <- got
	}()
	return done
}

func waitShow(t *testing.T, done <-chan showAnswer) showAnswer {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("console show did not return")
		return showAnswer{}
	}
}

// printedLink is the session link a console started with --no-open printed.
func printedLink(t *testing.T, printed string) (base, link string) {
	t.Helper()
	_, rest, ok := strings.Cut(printed, "Local console: ")
	if !ok {
		t.Fatalf("printed %q", printed)
	}
	link = strings.TrimSpace(strings.SplitN(rest, "\n", 2)[0])
	base = strings.SplitN(link, "/?token=", 2)[0]
	return base, link
}

func pageClient(t *testing.T, link string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if code, _ := body(t)(c.Get(link)); code != 200 {
		t.Fatalf("the session link: status %d", code)
	}
	return c
}

func shortShowWaits(t *testing.T) {
	moved, opened := showMovedWait, showOpenedWait
	t.Cleanup(func() { showMovedWait, showOpenedWait = moved, opened })
	showMovedWait, showOpenedWait = 2*time.Second, 2*time.Second
}

// An agent shows the person a screen: the window last in focus moves to it,
// highlights what was asked and answers, and the CLI reports what it said.
func TestConsoleShowMovesTheWindowToAScreen(t *testing.T) {
	shortShowWaits(t)
	t.Setenv(homeEnv, t.TempDir())
	printed, stop := runConsole(t, "--no-open")
	base, link := printedLink(t, printed())

	// The record names the console for later commands, and only this user
	// can read it: it holds the control token.
	file := filepath.Join(os.Getenv(homeEnv), consoleRecordFile)
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record: %v, mode %v", err, info.Mode())
	}
	rec, err := readConsoleRecord(file)
	if err != nil || rec.Address != base || rec.PID != os.Getpid() || strings.Contains(link, rec.Control) {
		t.Fatalf("record %+v: %v", rec, err)
	}

	first := connectPage(t, pageClient(t, link), base)
	second := connectPage(t, pageClient(t, link), base)
	// The first window is the one in focus: the show goes to it, not to the
	// newest.
	if res, err := first.client.Post(base+"/local/window/focus", "application/json", strings.NewReader(`{"link":"`+first.link+`"}`)); err != nil || res.StatusCode != http.StatusNoContent {
		t.Fatalf("focus: %v", err)
	}
	done := showAsync(t, "configuration", "prj_123", "--highlight", "Domain")
	s := first.next(t)
	if s.Path != "/projects/prj_123/configuration" || s.Highlight != "Domain" || s.ID == "" {
		t.Fatalf("show = %+v", s)
	}
	found := true
	first.answer(t, windowShown{ID: s.ID, Path: s.Path, Title: "Configuration · Differently", Found: &found, Label: "Domain"})
	got := waitShow(t, done)
	if !got.OK || got.Exit != 0 || got.Window != "moved" || !got.Answered || got.Path != "/projects/prj_123/configuration" ||
		got.Label != "Domain" || got.Found == nil || !*got.Found || len(got.Reasons) != 0 {
		t.Fatalf("answer = %+v", got)
	}
	select {
	case s := <-second.shows:
		t.Fatalf("the window not in focus got %+v", s)
	default:
	}

	// Nothing matching the highlight: the screen is shown, and the answer
	// says the words matched nothing, so the agent can try others.
	done = showAsync(t, "machine", "--highlight", "kubectl")
	s = first.next(t)
	missing := false
	first.answer(t, windowShown{ID: s.ID, Path: "/machine", Found: &missing})
	if got := waitShow(t, done); got.OK || got.Exit != 1 || len(got.Reasons) != 1 || got.Reasons[0].Code != "highlight-not-found" {
		t.Fatalf("not found: %+v", got)
	}

	// A window that does not answer is reported, not taken for shown.
	done = showAsync(t, "projects")
	_ = first.next(t)
	if got := waitShow(t, done); got.OK || got.Answered || len(got.Reasons) != 1 || got.Reasons[0].Code != "window-silent" {
		t.Fatalf("silent window: %+v", got)
	}

	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the record is left after the console stopped: %v", err)
	}
	// With no console running, show says what to start.
	got, err = consoleShow(t, "projects")
	if err == nil || got.OK || len(got.Reasons) != 1 || got.Reasons[0].Code != "no-console" || len(got.Next) != 1 || got.Next[0] != "differently console" {
		t.Fatalf("no console: %+v, %v", got, err)
	}
}

// With no window open, the console opens one at the screen, and the page
// that connects first gets the show.
func TestConsoleShowOpensAWindowWhenNoneIsOpen(t *testing.T) {
	shortShowWaits(t)
	t.Setenv(homeEnv, t.TempDir())
	f := fakeWindowOpeners(t, "/usr/bin/chromium", nil)
	printed, _ := runConsole(t, "--no-open")
	base, _ := printedLink(t, printed())

	done := showAsync(t, "/settings/installation", "--highlight", "Terraform")
	app, _ := f.opened(t, true)
	if len(app) != 1 || !strings.Contains(app[0], base+"/settings/installation?token=") {
		t.Fatalf("opened %q", app)
	}
	// The window arrives with the code the console gave it.
	opened := strings.TrimPrefix(app[0], "/usr/bin/chromium ")
	page := connectPage(t, pageClient(t, opened), base)
	s := page.next(t)
	if s.Path != "/settings/installation" || s.Highlight != "Terraform" {
		t.Fatalf("show = %+v", s)
	}
	found := true
	page.answer(t, windowShown{ID: s.ID, Path: s.Path, Found: &found, Label: "Terraform files"})
	if got := waitShow(t, done); !got.OK || got.Window != "opened" || got.Label != "Terraform files" {
		t.Fatalf("answer = %+v", got)
	}
}

// A second `differently console` brings the running one's window to the
// screen instead of starting another console.
func TestSecondConsoleCommandShowsTheRunningOne(t *testing.T) {
	shortShowWaits(t)
	t.Setenv(homeEnv, t.TempDir())
	printed, _ := runConsole(t, "--no-open")
	base, link := printedLink(t, printed())
	page := connectPage(t, pageClient(t, link), base)

	root := newRoot()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"console", "--demos"})
	done := make(chan error, 1)
	go func() { done <- root.Execute() }()
	s := page.next(t)
	if s.Path != "/demos" {
		t.Fatalf("show = %+v", s)
	}
	page.answer(t, windowShown{ID: s.ID, Path: s.Path})
	select {
	case err := <-done:
		if err != nil || !strings.Contains(out.String(), "already running on this machine ("+base+")") || !strings.Contains(out.String(), "shows /demos") {
			t.Fatalf("second console: %v, printed %q", err, out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second console command did not return")
	}
}

// The control token opens /local/control/ and nothing else, and a page's
// cookie never opens it.
func TestConsoleControlTokenOpensOnlyTheControlRoutes(t *testing.T) {
	a, base := startLocalConsole(t, settings{URL: "http://127.0.0.1:1"})
	page := signedIn(t, a, base)
	do := func(c *http.Client, method, path, bearer, payload string) int {
		req, _ := http.NewRequest(method, base+path, strings.NewReader(payload))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		req.Header.Set("Content-Type", "application/json")
		code, _ := body(t)(c.Do(req))
		return code
	}
	plain := &http.Client{}
	for _, c := range []struct {
		name         string
		client       *http.Client
		method, path string
		bearer       string
		want         int
	}{
		{"control status with the control token", plain, "GET", "/local/control/status", a.control, 200},
		{"control status with no token", plain, "GET", "/local/control/status", "", 403},
		{"control status with the session token as a bearer", plain, "GET", "/local/control/status", a.token, 403},
		{"control status with the page's cookie", page, "GET", "/local/control/status", "", 403},
		{"the API with the control token", plain, "GET", "/local/server", a.control, 403},
		{"a page with the control token", plain, "GET", "/projects", a.control, 403},
		{"the event stream with the control token", plain, "GET", "/local/window/events", a.control, 403},
	} {
		if got := do(c.client, c.method, c.path, c.bearer, ""); got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
	}
	// A show names one of the console's screens, never another site or a token.
	for _, path := range []string{"https://example.com/", "//example.com/", "/nowhere", "/projects?token=abc", "/projects#x"} {
		if got := do(plain, "POST", "/local/control/show", a.control, `{"path":"`+path+`"}`); got != 400 {
			t.Errorf("show %q: status %d, want 400", path, got)
		}
	}
}

func TestShowTargetNamesScreensAndProjects(t *testing.T) {
	list := listProjects
	t.Cleanup(func() { listProjects = list })
	listProjects = func(context.Context, settings) ([]api.Project, error) {
		return []api.Project{{ID: "prj_1", Name: "openwork"}, {ID: "prj_2", Name: "Lab"}, {ID: "prj_3", Name: "lab"}}, nil
	}
	ctx := context.Background()
	for _, c := range []struct{ screen, project, want, problem string }{
		{"", "", "/", ""},
		{"machine", "", "/machine", ""},
		{"setup-file", "", "/settings/setup-file", ""},
		{"/projects/prj_9/costs", "", "/projects/prj_9/costs", ""},
		{"/projects/prj_9/configuration?review=1", "", "/projects/prj_9/configuration?review=1", ""},
		{"", "openwork", "/projects/prj_1", ""},
		{"configuration", "OpenWork", "/projects/prj_1/configuration", ""},
		{"create-sandbox", "prj_7", "/projects/prj_7/sandboxes/new", ""},
		{"create-sandbox", "", "/sandboxes/new", ""},
		{"costs", "", "", "is a project's screen"},
		{"costs", "nobody", "", `no project is named "nobody"; the projects: openwork, Lab, lab`},
		{"costs", "lab", "", "2 projects are named"},
		{"machine", "openwork", "", "a project has no screen named"},
		{"billing", "", "", `no screen named "billing"`},
		{"/nowhere", "", "", "no screen at /nowhere"},
		{"/projects", "openwork", "", "not both"},
	} {
		got, err := showTarget(ctx, c.screen, c.project)
		if c.problem == "" && (err != nil || got != c.want) {
			t.Errorf("%q %q: %q, %v; want %q", c.screen, c.project, got, err, c.want)
		}
		if c.problem != "" && (err == nil || !strings.Contains(err.Error(), c.problem)) {
			t.Errorf("%q %q: %q, %v; want an error with %q", c.screen, c.project, got, err, c.problem)
		}
	}
}
