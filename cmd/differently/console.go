package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/dashboard"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// The local console is a web page served by the CLI on this machine. It is the
// management channel, and it is not the server: it holds no state,
// enforces nothing and stops with the command. What it shows comes from
// `differently discover` (the operator's own tools and sign-ins) and, when
// one is configured and answers, from a server, reached with the key
// the CLI already uses. The browser never holds that key.

//go:embed localconsole
var localConsoleFiles embed.FS

const (
	// localSessionCookie, with the port added, holds the session token;
	// scripts cannot read it.
	localSessionCookie = "dly_local_session"
	// localMarkerCookie, with the port added, tells the dashboard's script
	// that the server in front of it adds the key, so it must not ask for one.
	// A name of its own per port: with one shared name, a second console on
	// this machine replaced the first one's cookie, and the first then asked
	// for a key.
	localMarkerCookie = "dly_local"
)

// serverStatus is what the local console knows about the server
// the CLI points at.
type serverStatus struct {
	URL           string       `json:"url"`
	Reachable     bool         `json:"reachable"`
	Version       string       `json:"version,omitempty"`
	Installation  string       `json:"installation,omitempty"`
	HasKey        bool         `json:"hasKey"`
	Authenticated bool         `json:"authenticated"`
	Operator      bool         `json:"operator,omitempty"`
	ProjectID     string       `json:"projectId,omitempty"`
	KeyID         string       `json:"keyId,omitempty"`
	Scopes        []string     `json:"scopes,omitempty"`
	Problem       string       `json:"problem,omitempty"`
	Store         string       `json:"store"`
	PoolProblem   string       `json:"poolProblem,omitempty"`
	Pools         []serverPool `json:"pools"`
}

type serverPool struct {
	Cloud          string            `json:"cloud,omitempty"`
	Pool           string            `json:"pool"`
	Trust          string            `json:"trust"`
	Health         string            `json:"health"`
	Adapter        string            `json:"adapter"`
	Region         string            `json:"region,omitempty"`
	Enabled        bool              `json:"enabled"`
	Draining       bool              `json:"draining"`
	Active         *int              `json:"active,omitempty"`
	MaxConcurrency int               `json:"maxConcurrency,omitempty"`
	Capacity       *api.PoolCapacity `json:"capacity,omitempty"`
	CostModel      *api.CostModel    `json:"costModel,omitempty"`
	CheckedAt      time.Time         `json:"checkedAt,omitzero"`
}

// localConsole serves the local console for one run of `differently console`.
type localConsole struct {
	parentSession *installWizardSession
	managedPlan   installPlan
	install       *installWizardSession
	run           context.Context
	applyMu       sync.Mutex // serialize review and execution across local browser tabs
	// token is this run's secret. The address the command prints carries it
	// once; after that a cookie does.
	token string
	// launch opens the session once, for the window the command opens itself.
	// A browser's command line can be read by other users of the machine and
	// its window may show the address while it loads, so that address carries
	// this code, which is spent on first use, and never the token.
	launchMu sync.Mutex
	launch   string
	// port is the listener's. Cookies are shared by every port of a host, so
	// both cookies carry it: two runs do not clash, and a dashboard served by
	// a real server on another port does not take itself for this one.
	port string
	// hosts are the Host headers the listener answers to. Anything else is
	// another site's name resolved to this machine.
	hosts    map[string]bool
	upstream settings
	// setupFile is the setup file the page shows and can apply
	// (console_setup.go): an absolute path, which need not exist.
	setupFile string
	// installation is the open installation (console_installation.go); Setup file
	// reads its differently.yaml unless -f named one.
	installationMu sync.Mutex
	// activityMu guards the record kept beside each plan (console_project_page.go).
	activityMu   sync.Mutex
	installation *installation
	// tools is the one install of tofu, terraform or helm the page may be
	// running (console_tools.go).
	tools toolJobs
	// stacks is the Stacks page's engine and its applies (console_stacks.go).
	stacks consoleStacks
}

func newLocalConsole(upstream settings, addr net.Addr) (*localConsole, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	_, port, _ := net.SplitHostPort(addr.String())
	return &localConsole{
		token:    hex.EncodeToString(b),
		port:     port,
		hosts:    map[string]bool{"127.0.0.1:" + port: true, "localhost:" + port: true},
		upstream: upstream,
	}, nil
}

// connection is the server and key to use for this request. A key
// from a local dev server's token file is read again each time, so the
// console keeps working when that server starts or restarts after it.
func (a *localConsole) connection() settings { return a.upstream.current() }

func (a *localConsole) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", getOnly(secureHeaders(consolePages())))
	mux.Handle("/dashboard/", getOnly(http.StripPrefix("/dashboard/", dashboard.Handler())))
	mux.HandleFunc("GET /local/connections", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, summaryCLIConnections(r.Context()))
	})
	mux.HandleFunc("GET /local/discover", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, discover(r.Context()))
	})
	mux.HandleFunc("GET /local/server", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, readDeployment(r.Context(), a.connection()))
	})
	localCloudRoutes(mux)
	a.installationRoutes(mux)
	a.environmentRoutes(mux)
	a.projectRoutes(mux)
	a.projectPageRoutes(mux)
	a.projectHealthRoutes(mux)
	a.stackRoutes(mux)
	a.installRoutes(mux)
	a.toolRoutes(mux)
	localLaunchRoutes(mux, a.connection)
	localDemoRoutes(mux, a.connection, a.run)
	mux.HandleFunc("GET /local/setup/export", a.downloadPlacement)
	mux.HandleFunc("POST /local/setup/helm-values", downloadHelmValues)
	mux.HandleFunc("GET /local/setup", a.getSetup)
	mux.HandleFunc("POST /local/setup/apply", a.applySetup)
	proxy := a.proxy()
	mux.Handle("/v1/", proxy)
	mux.Handle("GET /version", proxy)
	mux.Handle("GET /readyz", proxy)
	if practiceRun != nil {
		practiceRun.routes(mux, a)
	}
	return a.guard(http.NewCrossOriginProtection().Handler(practicePages(mux)))
}

func getOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func writeLocalJSON(w http.ResponseWriter, v any) {
	writeLocalStatus(w, http.StatusOK, v)
}

func writeLocalStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// guard lets in only this run's browser session. The local console acts with
// the CLI's key and the operator's cloud sign-ins, so a page on another site,
// another name pointed at this machine, or another user of this machine must
// get nothing.
func (a *localConsole) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.hosts[r.Host] {
			http.Error(w, "this address is not the local console's", http.StatusForbidden)
			return
		}
		// The token opens a page only: it is not a password for the API.
		if _, page := consolePage(r.URL.Path); page && r.Method == http.MethodGet && r.URL.Query().Has("token") {
			query := r.URL.Query()
			if t := query.Get("token"); !a.isToken(t) && !a.spendLaunch(t) {
				http.Error(w, "that token is not this session's; use the address `differently console` printed", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: a.sessionCookie(), Value: a.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.SetCookie(w, &http.Cookie{Name: a.markerCookie(), Value: "1", Path: "/", SameSite: http.SameSiteStrictMode})
			// Redirect to the same page so the token leaves the address bar,
			// the window title and the history.
			w.Header().Set("Cache-Control", "no-store")
			query.Del("token")
			next := r.URL.EscapedPath()
			if rest := query.Encode(); rest != "" {
				next += "?" + rest
			}
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		}
		c, err := r.Cookie(a.sessionCookie())
		if err != nil || !a.isToken(c.Value) {
			http.Error(w, "open the address `differently console` printed: it carries this session's token", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *localConsole) sessionCookie() string { return localSessionCookie + "_" + a.port }
func (a *localConsole) markerCookie() string  { return localMarkerCookie + "_" + a.port }

func (a *localConsole) isToken(s string) bool {
	return subtle.ConstantTimeCompare([]byte(s), []byte(a.token)) == 1
}

// address is the link to a page that the command prints. It carries the
// session's token, so it can be opened again for as long as the command runs.
func (a *localConsole) address(page string) string {
	return "http://127.0.0.1:" + a.port + page + "?token=" + a.token
}

// launchAddress is the link the command opens itself. Its code works once.
func (a *localConsole) launchAddress(page string) (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	a.launchMu.Lock()
	a.launch = hex.EncodeToString(b)
	code := a.launch
	a.launchMu.Unlock()
	return "http://127.0.0.1:" + a.port + page + "?token=" + code, nil
}

func (a *localConsole) spendLaunch(s string) bool {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	if a.launch == "" || subtle.ConstantTimeCompare([]byte(s), []byte(a.launch)) != 1 {
		return false
	}
	a.launch = ""
	return true
}

// proxy forwards API calls to the server with the CLI's key. Nothing
// the browser sent to identify itself goes on: not its cookies, which hold
// this session's token, and not its Authorization header.
func (a *localConsole) proxy() http.Handler {
	target, err := url.Parse(a.upstream.URL)
	if err != nil || target.Host == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "no server is configured", http.StatusBadGateway)
		})
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Origin")
			pr.Out.Header.Del("Referer")
			pr.Out.Header.Del("Authorization")
			if key := a.connection().APIKey; key != "" {
				pr.Out.Header.Set("Authorization", "Bearer "+key)
			}
		},
		// Streams (exec output, events) must not wait for a full buffer.
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "unavailable", "message": "the server at " + a.upstream.URL + " does not answer"}})
		},
	}
}

// readDeployment asks the configured server who it is and what it has.
// One that does not answer is a normal state here, not an error.
func readDeployment(ctx context.Context, upstream settings) serverStatus {
	st := serverStatus{URL: upstream.URL, HasKey: upstream.APIKey != "", Store: "unknown", Pools: []serverPool{}}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	c := client.New(upstream.URL, upstream.APIKey)
	c.Retries = 0
	var v api.VersionInfo
	if err := c.Do(ctx, "GET", "/version", nil, &v); err != nil {
		st.Problem = "nothing answers at " + upstream.URL
		return st
	}
	st.Reachable, st.Version, st.Installation = true, v.Version, v.Installation
	var ready struct{ Status string }
	if err := c.Do(ctx, "GET", "/readyz", nil, &ready); err == nil && ready.Status == "ready" {
		st.Store = "ready"
	} else if api.IsCode(err, api.CodeProviderUnavailable) {
		st.Store = "unavailable"
	}
	if !st.HasKey {
		st.Problem = "no key is saved for it; run: differently login"
		return st
	}
	var me struct {
		ProjectID string   `json:"projectId"`
		Operator  bool     `json:"operator"`
		KeyID     string   `json:"keyId"`
		Scopes    []string `json:"scopes"`
	}
	if err := c.Do(ctx, "GET", "/v1/me", nil, &me); err != nil {
		if api.IsCode(err, api.CodeUnauthenticated) {
			st.Problem = "it refused the saved key; run: differently login"
		} else {
			st.Problem = "could not check the saved key"
		}
		return st
	}
	st.ProjectID = me.ProjectID
	st.Authenticated, st.KeyID, st.Scopes, st.Operator = true, me.KeyID, me.Scopes, me.Operator
	if me.Operator {
		var list api.List[api.Pool]
		if err := c.Do(ctx, "GET", "/v1/admin/pools", nil, &list); err != nil || list.Items == nil {
			st.PoolProblem = "Could not read the pool inventory."
			return st
		}
		for _, p := range list.Items {
			row := serverPool{
				Pool: p.Name, Adapter: p.Adapter, Region: p.Region, Trust: p.Trust, Cloud: p.Labels["cloud"],
				Enabled: p.Enabled && !p.Draining, Draining: p.Enabled && p.Draining,
				Active: &p.Active, MaxConcurrency: p.MaxConcurrency,
				Capacity: p.Capacity, CostModel: &p.CostModel, Health: "unknown",
			}
			if p.Health != nil {
				row.Health, row.CheckedAt = p.Health.Status, p.Health.CheckedAt
			}
			st.Pools = append(st.Pools, row)
		}
	} else {
		var caps api.List[serverPool]
		if err := c.Do(ctx, "GET", "/v1/capabilities", nil, &caps); err != nil || caps.Items == nil {
			st.PoolProblem = "Could not read the pools visible to this key."
		} else {
			st.Pools = caps.Items
		}
	}
	return st
}

// serveLocalConsole serves until ctx ends.
func serveLocalConsole(ctx context.Context, ln net.Listener, a *localConsole) error {
	a.run = ctx
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(stop)
		return nil
	}
}

func consoleCmd() *cobra.Command {
	var port int
	var noOpen, start, demos, practiceMode bool
	var file, window string
	cmd := &cobra.Command{
		Use:   "console",
		Short: "Open the local console in its own window",
		Long: `Opens the local console on this machine, using the CLI's connection and key.
The first visit opens a short, skippable tour. The console then opens on the
installation summary, where you can launch a sandbox or plan an environment.
Use --start to replay the tour. With -o json, the command prints one status
snapshot and exits.

The console opens in a window of its own, with no tabs or address bar, when
Chrome, Edge, Brave or Chromium is installed. Without one of them, or with
--window browser, it opens as a tab in your default browser. Every screen has
its own address, so Back, Forward and reload work in either.

Discovery uses your existing CLI sign-ins and only reads. The Installation
page previews the Terraform files for your cluster targets. The provider
install wizard reviews and exports a Helm configuration. Cloud changes
require a separate action, such as creating a cluster or deploying a plan.

With no server configured and none running here, the console starts
differently-server --dev on 127.0.0.1:8080 for as long as it runs (set
DIFFERENTLY_NO_LOCAL_SERVER=1 to skip that). The window opens
automatically. With --no-open, the CLI starts the console and prints its link
for you to open on the same machine. Keep the command running while using it.
The link authorizes this local session. Keep it private.

With --practice the console is the same, and every cloud CLI, kubectl, helm
and the Terraform tool is simulated inside this command, with a Differently
server of its own. Nothing is created or billed, your sign-ins and clusters
are not used, and what you save stays in a practice folder a normal run
never reads.

For a terminal-only status check, use "differently console -o json".`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if flagOutput == "json" {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(readDeployment(cmd.Context(), load()))
			}
			if window != "app" && window != "browser" {
				return fmt.Errorf("--window is app or browser, not %q", window)
			}
			if practiceMode {
				// Before anything is read: from here every tool is simulated
				// and every file is in the practice folder.
				if _, _, err := enablePractice(practiceHome()); err != nil {
					return fmt.Errorf("could not start practice mode: %w", err)
				}
				defer practiceRun.stop()
				fmt.Fprintf(cmd.ErrOrStderr(), "Practice mode: clouds, clusters and the Differently server are simulated. Nothing is created or billed. Its files are in %s.\n", practiceRun.home)
			}
			ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				return fmt.Errorf("cannot listen on 127.0.0.1:%d (%w); choose another with --port", port, err)
			}
			run := cmd.Context()
			if run == nil || run == context.Background() {
				run = ctx()
			}
			// The console is useful without a server (setup, discovery), so a
			// local server that cannot start is reported, not fatal.
			local, err := ensureLocalServer(run, cmd.ErrOrStderr())
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "No local server: %v\n", err)
			}
			defer local.Stop()
			a, err := newLocalConsole(load(), ln.Addr())
			if err != nil {
				ln.Close()
				return err
			}
			// What apply says while it deploys a stack reaches the page too.
			a.consoleStackProgress(cmd.ErrOrStderr())
			if cmd.Flags().Changed("file") {
				if a.setupFile, err = filepath.Abs(file); err != nil {
					ln.Close()
					return err
				}
			} else if practiceRun != nil {
				// A setup file found from the current folder is a real one.
			} else if p, err := resolveInstallation(); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "No setup file: %v\n", err)
			} else if _, err := os.Stat(p.File); err == nil {
				a.installation = &p
			}
			page := "/"
			if start {
				page = "/tour"
			} else if demos {
				page = "/demos"
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Local console: %s\n", a.address(page))
			fmt.Fprintf(out, "Keep this command running while using the console. Ctrl-C stops it. Server: %s.\n", a.upstream.URL)
			if !noOpen {
				opened, err := a.launchAddress(page)
				if err == nil {
					err = openConsoleWindow(window, opened)
				}
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "could not open a window (%v); open the address above\n", err)
				}
			}
			if err := serveLocalConsole(run, ln, a); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&port, "port", 7878, "port on 127.0.0.1 (0 picks a free one)")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "print the address without opening a window")
	cmd.Flags().StringVar(&window, "window", "app", "how to open the console: app (its own window, in an installed Chrome, Edge, Brave or Chromium) or browser (a tab in your default browser)")
	cmd.Flags().BoolVar(&start, "start", false, "open the onboarding tour from the first step")
	cmd.Flags().BoolVar(&demos, "demos", false, "open the post-install demo launcher")
	cmd.Flags().BoolVar(&practiceMode, "practice", false, "practice mode: go through setup and deployment against simulated clouds and clusters; nothing is created or billed")
	cmd.MarkFlagsMutuallyExclusive("start", "demos")
	cmd.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file the page shows and can apply (default: the installation's differently.yaml)")
	cmd.MarkFlagsMutuallyExclusive("practice", "file")
	return cmd
}
