package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is what a running command prints, read while it runs.
type lockedBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

// No test opens a window: the search for a browser finds none unless a test
// supplies one, and starting one fails.
func init() {
	findAppBrowser = func() string { return "" }
	startAppWindow = func(string, string, string) (*browserProcess, error) {
		return nil, errors.New("tests do not open windows")
	}
	raiseWindow = func(int) bool { return false }
}

func TestAppBrowserIsFoundWhereEachSystemInstallsIt(t *testing.T) {
	installed := func(paths ...string) func(string) bool {
		return func(p string) bool {
			for _, have := range paths {
				if p == have {
					return true
				}
			}
			return false
		}
	}
	none := func(string) (string, error) { return "", exec.ErrNotFound }
	env := func(values map[string]string) func(string) string { return func(k string) string { return values[k] } }
	windows := map[string]string{"ProgramFiles": `C:\Program Files`, "ProgramFiles(x86)": `C:\Program Files (x86)`, "LocalAppData": `C:\Users\ada\AppData\Local`}
	for _, c := range []struct {
		name   string
		lookup browserLookup
		want   string
	}{
		{"macOS, Chrome", browserLookup{goos: "darwin", home: "/Users/ada", exists: installed(
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")},
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"},
		{"macOS, Brave in the user's Applications", browserLookup{goos: "darwin", home: "/Users/ada", exists: installed(
			"/Users/ada/Applications/Brave Browser.app/Contents/MacOS/Brave Browser")},
			"/Users/ada/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"},
		{"macOS, Safari only", browserLookup{goos: "darwin", home: "/Users/ada", exists: installed("/Applications/Safari.app/Contents/MacOS/Safari")}, ""},
		{"Linux, Chromium", browserLookup{goos: "linux", look: func(name string) (string, error) {
			if name == "chromium-browser" {
				return "/usr/bin/chromium-browser", nil
			}
			return "", exec.ErrNotFound
		}}, "/usr/bin/chromium-browser"},
		{"Linux, Edge before Chromium", browserLookup{goos: "linux", look: func(name string) (string, error) {
			if name == "chromium" || name == "microsoft-edge-stable" {
				return "/usr/bin/" + name, nil
			}
			return "", exec.ErrNotFound
		}}, "/usr/bin/microsoft-edge-stable"},
		{"Linux, Firefox only", browserLookup{goos: "linux", look: none}, ""},
		{"Windows, Edge", browserLookup{goos: "windows", env: env(windows), exists: installed(
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`)},
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`},
		{"Windows, Chrome for one user", browserLookup{goos: "windows", env: env(windows), exists: installed(
			`C:\Users\ada\AppData\Local\Google\Chrome\Application\chrome.exe`, `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`)},
			`C:\Users\ada\AppData\Local\Google\Chrome\Application\chrome.exe`},
		{"Windows, no folders named", browserLookup{goos: "windows", env: env(nil), exists: installed(`\Google\Chrome\Application\chrome.exe`)}, ""},
	} {
		if got := c.lookup.find(); got != c.want {
			t.Errorf("%s: found %q, want %q", c.name, got, c.want)
		}
	}
}

// fakeWindows replaces the ways a window opens and records their use.
type fakeWindows struct {
	mu           sync.Mutex
	app, browser []string
	// profiles are the profile folders app windows were started with.
	profiles []string
}

// opened waits for the command to open something, then gives what it opened.
func (f *fakeWindows) opened(t *testing.T, wait bool) (app, browser []string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		app, browser = append([]string(nil), f.app...), append([]string(nil), f.browser...)
		f.mu.Unlock()
		if !wait || len(app)+len(browser) > 0 || time.Now().After(deadline) {
			return app, browser
		}
	}
}

func fakeWindowOpeners(t *testing.T, installed string, startErr error) *fakeWindows {
	t.Helper()
	f := &fakeWindows{}
	find, start, open := findAppBrowser, startAppWindow, openBrowser
	t.Cleanup(func() { findAppBrowser, startAppWindow, openBrowser = find, start, open })
	findAppBrowser = func() string { return installed }
	startAppWindow = func(browser, profile, address string) (*browserProcess, error) {
		if startErr != nil {
			return nil, startErr
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.app = append(f.app, browser+" "+address)
		f.profiles = append(f.profiles, profile)
		return nil, nil
	}
	openBrowser = func(address string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.browser = append(f.browser, address)
		return nil
	}
	return f
}

func TestConsoleWindowFallsBackToTheDefaultBrowser(t *testing.T) {
	const address = "http://127.0.0.1:7878/?token=code"
	for _, c := range []struct {
		name, window, installed string
		startErr                error
		app, browser            int
	}{
		{"app mode with Chrome", "app", "/usr/bin/google-chrome", nil, 1, 0},
		{"app mode without a browser that has one", "app", "", nil, 0, 1},
		{"app mode when the browser does not start", "app", "/usr/bin/google-chrome", errors.New("exec format error"), 0, 1},
		{"browser mode with Chrome installed", "browser", "/usr/bin/google-chrome", nil, 0, 1},
	} {
		f := fakeWindowOpeners(t, c.installed, c.startErr)
		w := &consoleWindow{mode: c.window}
		if err := w.open(address); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		app, browser := f.opened(t, false)
		if len(app) != c.app || len(browser) != c.browser || w.tab != (c.browser == 1) {
			t.Errorf("%s: %d app windows, %d browser tabs, tab %v", c.name, len(app), len(browser), w.tab)
		}
		if c.app == 1 && app[0] != "/usr/bin/google-chrome "+address {
			t.Errorf("%s: started %q", c.name, app[0])
		}
		// The app window's browser runs with a folder of its own, which
		// closing the window deletes.
		if c.app == 1 {
			profile := f.profiles[0]
			if info, err := os.Stat(profile); err != nil || !info.IsDir() || profile != w.profile {
				t.Errorf("%s: profile %q: %v", c.name, profile, err)
			}
			w.close()
			if _, err := os.Stat(profile); !os.IsNotExist(err) {
				t.Errorf("%s: the profile folder is left after close: %v", c.name, err)
			}
		}
		w.close()
	}
}

// The window's browser is stopped with the command: a real process stands in
// for it here, and close ends it.
func TestConsoleWindowCloseStopsItsBrowser(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep command")
	}
	cmd := exec.Command(sleep, "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &browserProcess{cmd: cmd, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(p.done) }()
	w := &consoleWindow{mode: "app", browser: p}
	if !p.running() || p.pid() == 0 {
		t.Fatal("the stand-in browser is not running")
	}
	w.close()
	if p.running() {
		t.Fatal("close left the browser running")
	}
	// A second window started while the first browser runs hands itself to
	// it and ends: the one kept is still the first.
	first := &browserProcess{cmd: exec.Command(sleep, "60"), done: make(chan struct{})}
	if err := first.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = first.cmd.Wait(); close(first.done) }()
	handed := &browserProcess{cmd: exec.Command(sleep, "0"), done: make(chan struct{})}
	find, start := findAppBrowser, startAppWindow
	t.Cleanup(func() { findAppBrowser, startAppWindow = find, start })
	findAppBrowser = func() string { return "/usr/bin/chromium" }
	startAppWindow = func(string, string, string) (*browserProcess, error) { return handed, nil }
	w = &consoleWindow{mode: "app", browser: first}
	if err := w.open("http://127.0.0.1:1/"); err != nil || w.browser != first {
		t.Fatalf("open: %v, kept the second start: %v", err, w.browser != first)
	}
	w.close()
	if first.running() {
		t.Fatal("close left the first browser running")
	}
}

// runConsole starts `differently console` with args and returns what it
// printed once the window (or nothing, with --no-open) has opened.
func runConsole(t *testing.T, args ...string) (printed func() string, stop func() error) {
	t.Helper()
	fakeTools(t, nil, nil)
	t.Setenv("DIFFERENTLY_URL", "http://127.0.0.1:1")
	// The console's record goes to a folder of the test's, never the
	// developer's, where a console of theirs may be running.
	if _, set := os.LookupEnv(homeEnv); !set || !strings.HasPrefix(os.Getenv(homeEnv), os.TempDir()) {
		t.Setenv(homeEnv, t.TempDir())
	}
	root := newRoot()
	t.Cleanup(func() { flagURL, flagKey, flagProject, flagOutput = "", "", "", "" })
	ctx, cancel := context.WithCancel(context.Background())
	out := &lockedBuffer{}
	root.SetOut(out)
	root.SetErr(out)
	root.SetArgs(append([]string{"console", "--port", "0"}, args...))
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()
	stopped := false
	stop = func() error {
		if stopped {
			return nil
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("console did not stop when its context ended")
			return nil
		}
	}
	t.Cleanup(func() { _ = stop() })
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "Keep this command running") {
		if time.Now().After(deadline) {
			t.Fatalf("console printed %q", out.String())
		}
		select {
		case err := <-done:
			done <- err
			t.Fatalf("console stopped early: %v, printed %q", err, out.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	return out.String, stop
}

func TestConsoleCommandOpensAnAppWindow(t *testing.T) {
	f := fakeWindowOpeners(t, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", nil)
	printed, stop := runConsole(t, "--start")
	app, browser := f.opened(t, true)
	if len(app) != 1 || len(browser) != 0 {
		t.Fatalf("%d app windows, %d browser tabs", len(app), len(browser))
	}
	opened := strings.TrimPrefix(app[0], "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome ")
	if !strings.Contains(opened, "/tour?token=") {
		t.Fatalf("opened %q", opened)
	}
	// With the window open, the command prints no token at all: whoever
	// reads its output has no use for one.
	if !strings.Contains(printed(), "Local console: opened in its own window at http://127.0.0.1:") ||
		!strings.Contains(printed(), "differently console show") || strings.Contains(printed(), "token=") {
		t.Fatalf("printed %q", printed())
	}
	jar, _ := cookiejar.New(nil)
	window := &http.Client{Jar: jar}
	res, err := window.Get(opened)
	code, page := body(t)(res, err)
	if code != 200 || res.Request.URL.Path != "/tour" || res.Request.URL.RawQuery != "" || !strings.Contains(page, "Skip tour") {
		t.Fatalf("the app window: status %d at %s", code, res.Request.URL)
	}
	if code, _ := body(t)(http.Get(opened)); code != http.StatusForbidden {
		t.Fatalf("the window's address a second time: status %d", code)
	}
	// Reloading and moving about in the window needs nothing but its cookie.
	if code, _ := body(t)(window.Get("http://" + res.Request.URL.Host + "/projects")); code != 200 {
		t.Fatalf("the next page in the window: status %d", code)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleCommandWindowFlag(t *testing.T) {
	f := fakeWindowOpeners(t, "/usr/bin/chromium", nil)
	printed, stop := runConsole(t, "--window", "browser")
	app, browser := f.opened(t, true)
	if len(app) != 0 || len(browser) != 1 || !strings.Contains(browser[0], "/?token=") {
		t.Fatalf("--window browser: %d app windows, browser %q", len(app), browser)
	}
	if !strings.Contains(printed(), "Local console: opened in your default browser at http://127.0.0.1:") || strings.Contains(printed(), "token=") {
		t.Fatalf("printed %q", printed())
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	printed, stop = runConsole(t, "--no-open")
	link := strings.TrimSpace(strings.SplitN(strings.SplitN(printed(), "Local console: ", 2)[1], "\n", 2)[0])
	if code, _ := body(t)(http.Get(link)); code != http.StatusForbidden {
		// A client with no cookie jar is refused after the redirect: the link itself was accepted.
		t.Fatalf("--no-open: the printed link: status %d", code)
	}
	jar, _ := cookiejar.New(nil)
	if code, page := body(t)((&http.Client{Jar: jar}).Get(link)); code != 200 || !strings.Contains(page, "Local console") {
		t.Fatalf("--no-open: the printed link with cookies: status %d", code)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if app, browser = f.opened(t, false); len(app) != 0 || len(browser) != 1 {
		t.Fatalf("--no-open opened something: %d app windows, %d tabs", len(app), len(browser))
	}

	root := newRoot()
	root.SetArgs([]string{"console", "--port", "0", "--window", "kiosk"})
	root.SetOut(&strings.Builder{})
	root.SetErr(&strings.Builder{})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--window is app or browser") {
		t.Fatalf("--window kiosk: %v", err)
	}
}
