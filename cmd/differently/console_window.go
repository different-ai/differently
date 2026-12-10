package main

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"sync"
	"time"
)

// `differently console` opens the console as an app would open: in a window
// of its own, with no tabs and no address bar. Differently bundles no
// browser. It asks a Chromium-family browser that is already installed to
// open the address in app mode (--app), and opens the default browser, as a
// tab, when there is none.
//
// The window is the console's, not a window of the person's browser: the
// browser runs with a profile folder made for this run, so it is a process
// of its own, with none of the person's tabs, extensions or sign-ins, and an
// agent's own browser is never involved. The command closes it when it
// stops and deletes the folder.

// consoleWindowSize fits the navigation rail beside a project's cards.
const consoleWindowSize = "1280,860"

// browserLookup is the machine as the search for a browser sees it.
type browserLookup struct {
	goos   string
	home   string
	env    func(string) string
	exists func(string) bool
	look   func(string) (string, error)
}

// appBrowsers are the browsers with an app mode, in the order they are tried.
var appBrowsers = []struct {
	mac     string   // the application's name in an Applications folder
	windows string   // its path under a Program Files or local application data folder
	linux   []string // its names on PATH
}{
	{"Google Chrome", `Google\Chrome\Application\chrome.exe`, []string{"google-chrome", "google-chrome-stable"}},
	{"Microsoft Edge", `Microsoft\Edge\Application\msedge.exe`, []string{"microsoft-edge", "microsoft-edge-stable"}},
	{"Brave Browser", `BraveSoftware\Brave-Browser\Application\brave.exe`, []string{"brave-browser", "brave"}},
	{"Chromium", `Chromium\Application\chrome.exe`, []string{"chromium", "chromium-browser"}},
}

// find is the executable of the first installed browser, or "".
func (l browserLookup) find() string {
	for _, b := range appBrowsers {
		switch l.goos {
		case "darwin":
			for _, apps := range []string{"/Applications", path.Join(l.home, "Applications")} {
				if p := path.Join(apps, b.mac+".app", "Contents", "MacOS", b.mac); l.exists(p) {
					return p
				}
			}
		case "windows":
			for _, root := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
				if dir := l.env(root); dir != "" {
					if p := dir + `\` + b.windows; l.exists(p) {
						return p
					}
				}
			}
		default:
			for _, name := range b.linux {
				if p, err := l.look(name); err == nil {
					return p
				}
			}
		}
	}
	return ""
}

// findAppBrowser, startAppWindow, raiseWindow and openBrowser are replaced
// in tests, which never open a window.
var findAppBrowser = func() string {
	home, _ := os.UserHomeDir()
	return browserLookup{
		goos: runtime.GOOS, home: home, env: os.Getenv, look: exec.LookPath,
		exists: func(p string) bool {
			info, err := os.Stat(p)
			return err == nil && !info.IsDir()
		},
	}.find()
}

// browserProcess is a browser this run started.
type browserProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func (p *browserProcess) running() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *browserProcess) pid() int {
	if p == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

// stop asks the browser to quit, as closing its last window would, and ends
// it if it has not after a few seconds.
func (p *browserProcess) stop() {
	if !p.running() {
		return
	}
	_ = terminateProcess(p.cmd.Process)
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		_ = p.cmd.Process.Kill()
		select {
		case <-p.done:
		case <-time.After(2 * time.Second):
		}
	}
}

// startAppWindow asks the browser for an app window with the given profile
// folder. The first start is the browser itself, kept apart from the
// terminal's Ctrl-C with its output discarded. A later start with the same
// folder, while that browser runs, hands the window to it and ends at once.
var startAppWindow = func(browser, profile, address string) (*browserProcess, error) {
	cmd := exec.Command(browser, "--user-data-dir="+profile, "--no-first-run", "--no-default-browser-check",
		"--app="+address, "--window-size="+consoleWindowSize)
	cmd.SysProcAttr = detachedProcess()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &browserProcess{cmd: cmd, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(p.done) }()
	return p, nil
}

// raiseWindow brings the browser with this process ID to the front. Only
// macOS can be asked from another process without a permission prompt:
// AppKit activates the application by its process ID. A browser newly
// started there opens its window behind the app in front, so the window is
// raised after it opens too. Elsewhere it reports false, and the window
// stays where the window manager put it.
var raiseWindow = func(pid int) bool {
	if runtime.GOOS != "darwin" || pid <= 0 {
		return false
	}
	// 3 is NSApplicationActivateAllWindows | NSApplicationActivateIgnoringOtherApps.
	script := fmt.Sprintf(`ObjC.import("AppKit"); var a = $.NSRunningApplication.runningApplicationWithProcessIdentifier(%d); a.isNil() ? false : a.activateWithOptions(3)`, pid)
	out, err := exec.Command("osascript", "-l", "JavaScript", "-e", script).Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

var openBrowser = func(address string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", address).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", address).Start()
	default:
		return exec.Command("xdg-open", address).Start()
	}
}

// consoleWindow is the window one run of `differently console` opens, and
// opens again when it was closed.
type consoleWindow struct {
	// mode is --window: "app" for a window of its own when a browser with an
	// app mode is installed, "browser" for a tab in the default browser.
	mode string
	mu   sync.Mutex
	// profile is the folder made for the window's browser, at its first start.
	profile string
	// browser is the browser this run started; nil while none runs.
	browser *browserProcess
	// tab says the last window opened was a tab in the default browser.
	tab bool
}

// open opens address the way mode asks: in a window of its own when a
// browser with an app mode is installed and starts, and in the default
// browser otherwise.
func (w *consoleWindow) open(address string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mode == "app" {
		if browser := findAppBrowser(); browser != "" && w.makeProfile() == nil {
			if p, err := startAppWindow(browser, w.profile, address); err == nil {
				// A start that handed the window to the running browser ends
				// at once: the one to stop and to raise is still the first.
				if !w.browser.running() {
					w.browser = p
				}
				w.tab = false
				return nil
			}
		}
	}
	w.tab = true
	return openBrowser(address)
}

func (w *consoleWindow) makeProfile() error {
	if w.profile != "" {
		return nil
	}
	dir, err := os.MkdirTemp("", "differently-console-")
	if err != nil {
		return err
	}
	w.profile = dir
	return nil
}

// raise brings the window's browser to the front where the system allows
// it (raiseWindow). A tab in the default browser is not this run's to raise.
func (w *consoleWindow) raise() bool {
	w.mu.Lock()
	p, tab := w.browser, w.tab
	w.mu.Unlock()
	if tab || !p.running() {
		return false
	}
	return raiseWindow(p.pid())
}

// close quits the browser this run started and deletes its profile folder.
func (w *consoleWindow) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.browser.stop()
	w.browser = nil
	if w.profile != "" {
		// A browser may still write to its folder while it quits; a second
		// try takes what it left.
		if os.RemoveAll(w.profile) != nil {
			time.Sleep(500 * time.Millisecond)
			_ = os.RemoveAll(w.profile)
		}
		w.profile = ""
	}
}
