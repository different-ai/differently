package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// `differently console show` moves the console window to a screen and
// highlights one thing on it, so an agent working in the terminal can show
// the person what it means instead of describing it, or opening the console
// in a browser of its own. The CLI never holds the session's token:
//
//   - the running console writes a record, readable only by this user, with
//     its address and a control token that opens the /local/control/ routes
//     and nothing else (consoleRecord);
//   - every console page keeps one event stream open (/local/window/events).
//     A show goes to the window last in focus, which moves to the screen,
//     looks for what to highlight and answers (/local/window/shown);
//   - with no window open, the console opens one at the screen.

// consoleRecord is what a running console tells later commands on this
// machine. The file is the user's alone (0600), like the dev server's token.
type consoleRecord struct {
	PID     int    `json:"pid"`
	Address string `json:"address"`
	// Control opens /local/control/ on this console and nothing else: not a
	// page, and not the API the page uses.
	Control  string    `json:"control"`
	Practice bool      `json:"practice,omitempty"`
	Started  time.Time `json:"started"`
}

const consoleRecordFile = "console.json"

// consoleRecordPath is the record's file. It is read before practice mode
// moves the home folder, so a practice console is found too.
func consoleRecordPath() string { return filepath.Join(differentlyHome(), consoleRecordFile) }

func writeConsoleRecord(file string, rec consoleRecord) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".console-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

func readConsoleRecord(file string) (consoleRecord, error) {
	var rec consoleRecord
	data, err := os.ReadFile(file)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil || rec.Address == "" || rec.Control == "" {
		return rec, fmt.Errorf("%s is not a console's record", file)
	}
	return rec, nil
}

// removeConsoleRecord deletes the record when it is still this run's: a
// console started after this one keeps its own.
func removeConsoleRecord(file, control string) {
	if rec, err := readConsoleRecord(file); err == nil && rec.Control == control {
		_ = os.Remove(file)
	}
}

// --- the window's side ---

// windowShow asks a window to move to a screen and highlight one thing.
type windowShow struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Highlight string `json:"highlight,omitempty"`
}

// windowShown is a window's answer: where it is, and what it highlighted.
type windowShown struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Title string `json:"title"`
	// Found says whether something matched the highlight; nil when none was asked.
	Found *bool `json:"found,omitempty"`
	// Label is the words of what was highlighted.
	Label string `json:"label,omitempty"`
}

// consoleWindows are the pages connected to this console.
type consoleWindows struct {
	mu    sync.Mutex
	last  int
	links map[int]chan windowShow
	// focused is the link whose window was last in focus, newest the link
	// that connected last: a show goes to the first that is still connected.
	focused, newest int
	waiting         map[string]chan windowShown
	// pending is the show for a window being opened, given to the next page
	// that connects.
	pending   *windowShow
	pendingAt time.Time
	// joined is closed and replaced each time a page connects.
	joined chan struct{}
}

func newConsoleWindows() *consoleWindows {
	return &consoleWindows{links: map[int]chan windowShow{}, waiting: map[string]chan windowShown{}, joined: make(chan struct{})}
}

func (c *consoleWindows) join() (int, chan windowShow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last++
	id, events := c.last, make(chan windowShow, 4)
	c.links[id], c.newest = events, id
	if c.pending != nil && time.Since(c.pendingAt) < time.Minute {
		events <- *c.pending
		c.pending = nil
	}
	close(c.joined)
	c.joined = make(chan struct{})
	return id, events
}

func (c *consoleWindows) leave(id int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.links, id)
}

func (c *consoleWindows) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.links)
}

func (c *consoleWindows) focus(id int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.links[id]; ok {
		c.focused = id
	}
}

// send gives s to the window last in focus, or the newest, and says whether
// one was connected.
func (c *consoleWindows) send(s windowShow) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range []int{c.focused, c.newest} {
		if events, ok := c.links[id]; ok {
			select {
			case events <- s:
				return true
			default:
			}
		}
	}
	return false
}

// hold keeps s for the window about to open.
func (c *consoleWindows) hold(s windowShow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending, c.pendingAt = &s, time.Now()
}

func (c *consoleWindows) expect(id string) chan windowShown {
	c.mu.Lock()
	defer c.mu.Unlock()
	answer := make(chan windowShown, 1)
	c.waiting[id] = answer
	return answer
}

func (c *consoleWindows) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.waiting, id)
	if c.pending != nil && c.pending.ID == id {
		c.pending = nil
	}
}

func (c *consoleWindows) answer(s windowShown) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	answer, ok := c.waiting[s.ID]
	if ok {
		delete(c.waiting, s.ID)
		answer <- s
	}
	return ok
}

// waitForWindow waits until a page is connected, for at most d.
func (c *consoleWindows) waitForWindow(ctx context.Context, d time.Duration) bool {
	deadline := time.After(d)
	for {
		c.mu.Lock()
		connected, joined := len(c.links) > 0, c.joined
		c.mu.Unlock()
		if connected {
			return true
		}
		select {
		case <-joined:
		case <-deadline:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (a *localConsole) windowRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/window/events", a.windowEvents)
	mux.HandleFunc("POST /local/window/focus", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Link string `json:"link"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
			http.Error(w, "send {\"link\": ID}", http.StatusBadRequest)
			return
		}
		if id, err := strconv.Atoi(in.Link); err == nil {
			a.windows.focus(id)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /local/window/shown", func(w http.ResponseWriter, r *http.Request) {
		var in windowShown
		if json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in) != nil || in.ID == "" {
			http.Error(w, "send the show's id and where the window is", http.StatusBadRequest)
			return
		}
		a.windows.answer(in)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /local/control/status", func(w http.ResponseWriter, _ *http.Request) {
		writeLocalJSON(w, map[string]any{"pid": os.Getpid(), "practice": practiceRun != nil, "windows": a.windows.count()})
	})
	mux.HandleFunc("POST /local/control/show", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Path      string `json:"path"`
			Highlight string `json:"highlight"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in) != nil {
			writeLocalStatus(w, http.StatusBadRequest, map[string]string{"error": "send {\"path\": ..., \"highlight\": ...}"})
			return
		}
		path, err := screenAddress(in.Path)
		if err == nil {
			err = checkHighlight(in.Highlight)
		}
		if err != nil {
			writeLocalStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeLocalJSON(w, a.showScreen(r.Context(), path, in.Highlight))
	})
}

// windowEvents is a page's event stream: "hello" with its link, then each
// show meant for it.
func (a *localConsole) windowEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "this connection cannot stream", http.StatusInternalServerError)
		return
	}
	id, events := a.windows.join()
	defer a.windows.leave(id)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	send := func(event string, v any) {
		data, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		flusher.Flush()
	}
	send("hello", map[string]string{"link": strconv.Itoa(id)})
	stopped := a.run
	if stopped == nil {
		stopped = context.Background()
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-stopped.Done():
			return
		case s := <-events:
			send("show", s)
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// showResult is what `differently console show` reports.
type showResult struct {
	// Path is where the window is, as it said; the screen asked for when it
	// did not answer.
	Path  string `json:"path"`
	Title string `json:"title,omitempty"`
	// Window is "moved" when a console window was open, "opened" when the
	// console opened one.
	Window string `json:"window"`
	// Answered says the window said it shows the screen.
	Answered bool `json:"answered"`
	// Raised says the window was brought to the front (macOS only).
	Raised    bool   `json:"raised"`
	Highlight string `json:"highlight,omitempty"`
	Found     *bool  `json:"found,omitempty"`
	Label     string `json:"label,omitempty"`
}

// How long a show waits for the window: one that is open answers within a
// second or two; a browser that has to start takes longer.
var (
	showMovedWait  = 10 * time.Second
	showOpenedWait = 25 * time.Second
)

// showScreen moves the window to path, or opens one there, and waits for its
// answer.
func (a *localConsole) showScreen(ctx context.Context, path, highlight string) showResult {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	s := windowShow{ID: hex.EncodeToString(b), Path: path, Highlight: highlight}
	answer := a.windows.expect(s.ID)
	defer a.windows.forget(s.ID)
	res := showResult{Path: path, Window: "moved", Highlight: highlight}
	wait := showMovedWait
	if !a.windows.send(s) {
		res.Window, wait = "opened", showOpenedWait
		a.windows.hold(s)
		address, err := a.launchAddress(path)
		if err == nil {
			err = a.window.open(address)
		}
		if err != nil {
			return res
		}
	}
	select {
	case got := <-answer:
		res.Answered, res.Path, res.Title, res.Found, res.Label = true, got.Path, got.Title, got.Found, got.Label
		res.Raised = a.window.raise()
	case <-time.After(wait):
	case <-ctx.Done():
	}
	return res
}

// screenAddress is p when it is the address of one of the console's
// screens, with its query: never another site, and never a token.
func screenAddress(p string) (string, error) {
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Fragment != "" ||
		!strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "", fmt.Errorf("%q is not a console address: give a path such as /projects", p)
	}
	if _, ok := consolePage(u.Path); !ok {
		return "", fmt.Errorf("the console has no screen at %s (the screens: differently console show --help)", u.Path)
	}
	if u.Query().Has("token") {
		return "", errors.New("a console address for show carries no token")
	}
	return u.RequestURI(), nil
}

func checkHighlight(h string) error {
	if len(h) > 200 {
		return errors.New("--highlight is the words of one thing on the screen, at most 200 characters")
	}
	if strings.IndexFunc(h, unicode.IsControl) >= 0 {
		return errors.New("--highlight is one line of words")
	}
	return nil
}

// isControl says whether a request carries this run's control token.
func (a *localConsole) isControl(r *http.Request) bool {
	t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && a.control != "" && subtle.ConstantTimeCompare([]byte(t), []byte(a.control)) == 1
}

// --- the command ---

// consoleScreens are the screens `differently console show` knows by name,
// and their addresses (docs/guides/local-console.md#addresses).
var consoleScreens = map[string]string{
	"summary": "/", "tour": "/tour", "projects": "/projects", "new-project": "/projects/new",
	"create-sandbox": "/sandboxes/new", "machine": "/machine", "cloud": "/cloud", "cloud-secrets": "/cloud/secrets",
	"installation": "/settings/installation", "setup-file": "/settings/setup-file",
	"providers": "/providers/setup", "demos": "/demos", "plans": "/plans",
}

// projectScreens are a project's screens: its tabs, and its sandboxes.
var projectScreens = map[string]string{
	"overview": "", "configuration": "/configuration", "deployments": "/deployments", "health": "/health",
	"costs": "/costs", "activity": "/activity", "sandboxes": "/sandboxes", "create-sandbox": "/sandboxes/new",
}

func screenNames(m map[string]string) string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// listProjects is the server's projects, as the CLI's key sees them.
// Replaced in tests.
var listProjects = func(ctx context.Context, s settings) ([]api.Project, error) {
	c := client.New(s.URL, s.APIKey)
	c.Retries = 0
	var list api.List[api.Project]
	if err := c.Do(ctx, "GET", "/v1/projects", nil, &list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// showTarget is the address for a screen name or a path, and a project by
// its name or ID.
func showTarget(ctx context.Context, screen, project string) (string, error) {
	if strings.HasPrefix(screen, "/") {
		if project != "" {
			return "", errors.New("give a screen's address, or a screen's name and a project, not both")
		}
		return screenAddress(screen)
	}
	if project == "" {
		if screen == "" {
			return "/", nil
		}
		if p, ok := consoleScreens[screen]; ok {
			return p, nil
		}
		if _, ok := projectScreens[screen]; ok {
			return "", fmt.Errorf("%s is a project's screen: name the project too, as in: differently console show %s PROJECT", screen, screen)
		}
		return "", fmt.Errorf("the console has no screen named %q. Screens: %s; a project's: %s; or an address such as /projects", screen, screenNames(consoleScreens), screenNames(projectScreens))
	}
	if screen == "" {
		screen = "overview"
	}
	tab, ok := projectScreens[screen]
	if !ok {
		return "", fmt.Errorf("a project has no screen named %q. A project's screens: %s", screen, screenNames(projectScreens))
	}
	id, err := projectID(ctx, project)
	if err != nil {
		return "", err
	}
	return "/projects/" + url.PathEscape(id) + tab, nil
}

// projectID is project when it is an ID, and otherwise the ID of the one
// project with that name.
func projectID(ctx context.Context, project string) (string, error) {
	if strings.HasPrefix(project, "prj_") {
		return project, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	projects, err := listProjects(ctx, load())
	if err != nil {
		return "", fmt.Errorf("could not list the projects to find %q (%v); give its ID from: differently project list", project, err)
	}
	var found []api.Project
	for _, p := range projects {
		if strings.EqualFold(p.Name, project) {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 1:
		return found[0].ID, nil
	case 0:
		var names []string
		for _, p := range projects {
			names = append(names, p.Name)
		}
		if len(names) == 0 {
			return "", fmt.Errorf("no project is named %q: the server has none this key can see", project)
		}
		return "", fmt.Errorf("no project is named %q; the projects: %s", project, strings.Join(names, ", "))
	default:
		var ids []string
		for _, p := range found {
			ids = append(ids, p.ID)
		}
		return "", fmt.Errorf("%d projects are named %q; give one's ID: %s", len(found), project, strings.Join(ids, ", "))
	}
}

// errNoConsole says that no console runs on this machine.
var errNoConsole = errors.New("no console is running on this machine")

// askConsole sends one control request to the console in rec.
func askConsole(ctx context.Context, rec consoleRecord, method, route string, body, out any, timeout time.Duration) error {
	var in io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		in = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, rec.Address+route, in)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+rec.Control)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return errNoConsole
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == http.StatusForbidden && !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		// Something else answers at that address now.
		return errNoConsole
	}
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("the console answered %s", res.Status)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// runningConsole is the console the record names, when it still answers.
func runningConsole(ctx context.Context, file string) (consoleRecord, bool) {
	rec, err := readConsoleRecord(file)
	if err != nil {
		return rec, false
	}
	return rec, askConsole(ctx, rec, "GET", "/local/control/status", nil, nil, 2*time.Second) == nil
}

// showOn asks the console in rec to show a screen.
func showOn(ctx context.Context, rec consoleRecord, path, highlight string) (showResult, error) {
	var res showResult
	err := askConsole(ctx, rec, "POST", "/local/control/show", map[string]string{"path": path, "highlight": highlight}, &res, showOpenedWait+5*time.Second)
	return res, err
}

// showAnswer is `differently console show -o json`.
type showAnswer struct {
	showResult
	agentOutcome
}

// showOutcome judges a show: it failed when the window did not answer, or
// when nothing on the screen matched the highlight.
func showOutcome(res showResult) agentOutcome {
	var reasons []agentReason
	switch {
	case !res.Answered && res.Window == "opened":
		reasons = append(reasons, agentReason{Code: "window-silent", Text: "the console opened a window, and it did not say it shows the screen: it may still be starting, or no browser could open it"})
	case !res.Answered:
		reasons = append(reasons, agentReason{Code: "window-silent", Text: "the console window did not say it shows the screen"})
	case res.Found != nil && !*res.Found:
		reasons = append(reasons, agentReason{Code: "highlight-not-found", Text: fmt.Sprintf("the window shows %s, and nothing on it matches %q", res.Path, res.Highlight)})
	}
	return outcome(len(reasons) > 0, reasons, nil)
}

func consoleShowCmd() *cobra.Command {
	var highlight string
	cmd := &cobra.Command{
		Use:   "show [SCREEN [PROJECT] | ADDRESS]",
		Short: "Show the person a screen in the console window",
		Long: `Moves the console window to a screen and brings it to the front, so the
person sees what you mean: what is connected, what is deployed, or where to
change a setting. With --highlight, the window scrolls to the first thing on
the screen whose words match and outlines it.

The console must be running: start it with "differently console" and keep it
running. With no window open, it opens one at the screen. On macOS the window
comes to the front; elsewhere it moves, and stays where the window manager
puts it.

Screens: summary (connections and projects), projects, new-project,
create-sandbox, machine, cloud, cloud-secrets, installation, setup-file,
providers, demos, plans, tour. A project's screens, with the project's name
or ID after them: overview, configuration, deployments, health, costs,
activity, sandboxes, create-sandbox. Or any address of the console, such as
/projects/prj_123/configuration?review=1.

With -o json the answer says where the window is, whether it answered and
what it highlighted, with ok, reasons and next. It exits 1 when no console
runs, when the window does not answer, or when nothing matches --highlight.`,
		Example: `  differently console show
  differently console show configuration openwork --highlight Domain
  differently console show costs openwork
  differently console show machine --highlight gcloud
  differently console show /projects/prj_123/deployments`,
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			screen, project := "", ""
			if len(args) > 0 {
				screen = args[0]
			}
			if len(args) > 1 {
				project = args[1]
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			fail := func(code, text string, next []string) error {
				o := outcome(true, []agentReason{{Code: code, Text: text}}, next)
				if flagOutput == "json" {
					_ = json.NewEncoder(cmd.OutOrStdout()).Encode(showAnswer{showResult: showResult{Highlight: highlight}, agentOutcome: o})
				}
				return failWith(o)
			}
			if err := checkHighlight(highlight); err != nil {
				return fail("usage", err.Error(), nil)
			}
			path, err := showTarget(ctx, screen, project)
			if err != nil {
				return fail("no-screen", err.Error(), nil)
			}
			rec, ok := runningConsole(ctx, consoleRecordPath())
			if !ok {
				return fail("no-console", errNoConsole.Error()+`: start one with "differently console" and keep it running, then show the screen again`, []string{"differently console"})
			}
			res, err := showOn(ctx, rec, path, highlight)
			if errors.Is(err, errNoConsole) {
				return fail("no-console", errNoConsole.Error(), []string{"differently console"})
			} else if err != nil {
				return fail("no-screen", err.Error(), nil)
			}
			o := showOutcome(res)
			if flagOutput == "json" {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(showAnswer{showResult: res, agentOutcome: o}); err != nil {
					return err
				}
				return failWith(o)
			}
			if res.Answered {
				where := res.Path
				if res.Title != "" {
					where = res.Title + " (" + res.Path + ")"
				}
				verb := "The console window shows "
				if res.Window == "opened" {
					verb = "Opened the console window at "
				}
				fmt.Fprintln(cmd.OutOrStdout(), verb+where+".")
				if res.Found != nil && *res.Found {
					fmt.Fprintf(cmd.OutOrStdout(), "Highlighted %q.\n", res.Label)
				}
			}
			return failWith(o)
		},
	}
	cmd.Flags().StringVar(&highlight, "highlight", "", "outline the first thing on the screen whose words match, such as a field's label or a project's name")
	return cmd
}
