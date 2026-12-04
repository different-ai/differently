package main

import (
	"os"
	"os/exec"
	"path"
	"runtime"
)

// `differently console` opens the console as an app would open: in a window
// of its own, with no tabs and no address bar. Differently bundles no
// browser. It asks a Chromium-family browser that is already installed to
// open the address in app mode (--app), and opens the default browser, as a
// tab, when there is none.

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

// The three below are replaced in tests, which never open a window.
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

// startAppWindow asks the browser for an app window. A browser that is
// already running opens it and this process ends at once; otherwise it is
// the browser, so it is kept apart from the terminal's Ctrl-C and its output
// is discarded.
var startAppWindow = func(browser, address string) error {
	cmd := exec.Command(browser, "--app="+address, "--window-size="+consoleWindowSize)
	cmd.SysProcAttr = detachedProcess()
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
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

// openConsoleWindow opens address the way --window asks: "app" in a window
// of its own when a browser with an app mode is installed and starts, and in
// the default browser otherwise; "browser" always in the default browser.
func openConsoleWindow(window, address string) error {
	if window == "app" {
		if browser := findAppBrowser(); browser != "" {
			if err := startAppWindow(browser, address); err == nil {
				return nil
			}
		}
	}
	return openBrowser(address)
}
