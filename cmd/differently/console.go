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
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/dashboard"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// The local admin is a web page served by the CLI on this machine. It is the
// management channel, and it is not the orchestrator: it holds no state,
// enforces nothing and stops with the command. What it shows comes from
// `differently discover` (the operator's own tools and sign-ins) and, when
// one is configured and answers, from an orchestrator, reached with the key
// the CLI already uses. The browser never holds that key.

//go:embed localadmin
var localAdminFiles embed.FS

const (
	// localSessionCookie, with the port added, holds the session token;
	// scripts cannot read it.
	localSessionCookie = "dly_local_session"
	// localMarkerCookie tells the dashboard's script that the server in front
	// of it adds the key, so it must not ask for one. Its value is the port.
	localMarkerCookie = "dly_local"
)

// orchestratorStatus is what the local admin knows about the orchestrator
// the CLI points at.
type orchestratorStatus struct {
	URL           string             `json:"url"`
	Reachable     bool               `json:"reachable"`
	Version       string             `json:"version,omitempty"`
	Installation  string             `json:"installation,omitempty"`
	HasKey        bool               `json:"hasKey"`
	Authenticated bool               `json:"authenticated"`
	KeyID         string             `json:"keyId,omitempty"`
	Scopes        []string           `json:"scopes,omitempty"`
	Problem       string             `json:"problem,omitempty"`
	Store         string             `json:"store"`
	PoolProblem   string             `json:"poolProblem,omitempty"`
	Pools         []orchestratorPool `json:"pools"`
}

type orchestratorPool struct {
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
	CheckedAt      time.Time         `json:"checkedAt,omitzero"`
}

// localAdmin serves the local admin for one run of `differently console`.
type localAdmin struct {
	install *installWizardSession
	run     context.Context
	applyMu sync.Mutex // serialize review and execution across local browser tabs
	// token is this run's secret. The address the command prints carries it
	// once; after that a cookie does.
	token string
	// port is the listener's. Cookies are shared by every port of a host, so
	// both cookies carry it: two runs do not clash, and a dashboard served by
	// a real orchestrator on another port does not take itself for this one.
	port string
	// hosts are the Host headers the listener answers to. Anything else is
	// another site's name resolved to this machine.
	hosts map[string]bool
	orch  settings
	// setupFile is the setup file the page shows and can apply
	// (console_setup.go): an absolute path, which need not exist.
	setupFile string
	// project is the open project folder (console_project.go); Setup file
	// reads its differently.yaml unless -f named one.
	projectMu sync.Mutex
	project   *project
}

func newLocalAdmin(orch settings, addr net.Addr) (*localAdmin, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	_, port, _ := net.SplitHostPort(addr.String())
	return &localAdmin{
		token: hex.EncodeToString(b),
		port:  port,
		hosts: map[string]bool{"127.0.0.1:" + port: true, "localhost:" + port: true},
		orch:  orch,
	}, nil
}

// connection is the orchestrator and key to use for this request. A key
// from a local dev server's token file is read again each time, so the
// console keeps working when that server starts or restarts after it.
func (a *localAdmin) connection() settings { return a.orch.current() }

func (a *localAdmin) handler() http.Handler {
	mux := http.NewServeMux()
	pages, _ := fs.Sub(localAdminFiles, "localadmin")
	mux.Handle("/", getOnly(secureHeaders(http.FileServerFS(pages))))
	mux.Handle("/dashboard/", getOnly(http.StripPrefix("/dashboard/", dashboard.Handler())))
	mux.HandleFunc("GET /local/discover", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, discover(r.Context()))
	})
	mux.HandleFunc("GET /local/orchestrator", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, readDeployment(r.Context(), a.connection()))
	})
	localCloudRoutes(mux)
	a.projectRoutes(mux)
	a.installRoutes(mux)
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
	return a.guard(http.NewCrossOriginProtection().Handler(mux))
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
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// guard lets in only this run's browser session. The local admin acts with
// the CLI's key and the operator's cloud sign-ins, so a page on another site,
// another name pointed at this machine, or another user of this machine must
// get nothing.
func (a *localAdmin) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.hosts[r.Host] {
			http.Error(w, "this address is not the local admin's", http.StatusForbidden)
			return
		}
		if t := r.URL.Query().Get("token"); t != "" && r.Method == http.MethodGet && r.URL.Path == "/" {
			if !a.isToken(t) {
				http.Error(w, "that token is not this session's; use the address `differently console` printed", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: a.sessionCookie(), Value: a.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.SetCookie(w, &http.Cookie{Name: localMarkerCookie, Value: a.port, Path: "/", SameSite: http.SameSiteStrictMode})
			// Redirect so the token leaves the address bar and the history.
			w.Header().Set("Cache-Control", "no-store")
			next := "/"
			if r.URL.Query().Get("wizard") == "install" {
				next = "/install.html"
			} else if r.URL.Query().Get("wizard") == "demos" {
				next = "/demos.html"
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

func (a *localAdmin) sessionCookie() string { return localSessionCookie + "_" + a.port }

func (a *localAdmin) isToken(s string) bool {
	return subtle.ConstantTimeCompare([]byte(s), []byte(a.token)) == 1
}

// proxy forwards API calls to the orchestrator with the CLI's key. Nothing
// the browser sent to identify itself goes on: not its cookies, which hold
// this session's token, and not its Authorization header.
func (a *localAdmin) proxy() http.Handler {
	target, err := url.Parse(a.orch.URL)
	if err != nil || target.Host == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "no orchestrator is configured", http.StatusBadGateway)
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
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "unavailable", "message": "the orchestrator at " + a.orch.URL + " does not answer"}})
		},
	}
}

// readDeployment asks the configured orchestrator who it is and what it has.
// One that does not answer is a normal state here, not an error.
func readDeployment(ctx context.Context, orch settings) orchestratorStatus {
	st := orchestratorStatus{URL: orch.URL, HasKey: orch.APIKey != "", Store: "unknown", Pools: []orchestratorPool{}}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	c := client.New(orch.URL, orch.APIKey)
	c.Retries = 0
	var v api.VersionInfo
	if err := c.Do(ctx, "GET", "/version", nil, &v); err != nil {
		st.Problem = "nothing answers at " + orch.URL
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
		Operator bool     `json:"operator"`
		KeyID    string   `json:"keyId"`
		Scopes   []string `json:"scopes"`
	}
	if err := c.Do(ctx, "GET", "/v1/me", nil, &me); err != nil {
		if api.IsCode(err, api.CodeUnauthenticated) {
			st.Problem = "it refused the saved key; run: differently login"
		} else {
			st.Problem = "could not check the saved key"
		}
		return st
	}
	st.Authenticated, st.KeyID, st.Scopes = true, me.KeyID, me.Scopes
	if me.Operator {
		var list api.List[api.Pool]
		if err := c.Do(ctx, "GET", "/v1/admin/pools", nil, &list); err != nil || list.Items == nil {
			st.PoolProblem = "Could not read the pool inventory."
			return st
		}
		for _, p := range list.Items {
			row := orchestratorPool{
				Pool: p.Name, Adapter: p.Adapter, Region: p.Region, Trust: p.Trust,
				Enabled: p.Enabled && !p.Draining, Draining: p.Enabled && p.Draining,
				Active: &p.Active, MaxConcurrency: p.MaxConcurrency,
				Capacity: p.Capacity, Health: "unknown",
			}
			if p.Health != nil {
				row.Health, row.CheckedAt = p.Health.Status, p.Health.CheckedAt
			}
			st.Pools = append(st.Pools, row)
		}
	} else {
		var caps api.List[orchestratorPool]
		if err := c.Do(ctx, "GET", "/v1/capabilities", nil, &caps); err != nil || caps.Items == nil {
			st.PoolProblem = "Could not read the pools visible to this key."
		} else {
			st.Pools = caps.Items
		}
	}
	return st
}

// serveLocalAdmin serves until ctx ends.
func serveLocalAdmin(ctx context.Context, ln net.Listener, a *localAdmin) error {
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

// openBrowser is replaced in tests.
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

func consoleCmd() *cobra.Command {
	var port int
	var noOpen, demos bool
	var file string
	cmd := &cobra.Command{
		Use:     "console",
		Aliases: []string{"summary"},
		Short:   "Open the deployment summary in your browser",
		Long: `Opens a deployment summary on this machine using the CLI's connection and key.
The first screen shows service health and sandbox pools. Refresh reads the
latest status. With -o json, the command prints one snapshot and exits.

Open Launch sandbox to choose an execution pool, ingress and desktop access.
Open Live activity for a running view of sandbox status. This machine lists
the resources your cloud tools can reach, as "differently discover" does.
Cloud resources scans Azure, AWS and Google Cloud with your local sign-ins.
Cloud secrets publishes new versions to the destinations you select.
With no project found (see "differently project"), the first screen opens a
differently.yaml by its path, lists recent ones or starts one as
"differently init" does. Setup file compares the project's differently.yaml
(or -f FILE) with the server. Its Apply
button applies the reviewed changes and preserves resources outside the file.

With no server configured and none running here, the console starts
differently-server --dev on 127.0.0.1:8080 for as long as it runs (set
DIFFERENTLY_NO_LOCAL_SERVER=1 to skip that). The browser opens
automatically. With --no-open, the CLI starts the console and prints its link
for you to open on the same machine. Keep the command running while using it.
The link authorizes this local session. Keep it private.

For a terminal-only status check, use "differently summary -o json".`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if flagOutput == "json" {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(readDeployment(cmd.Context(), load()))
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
			a, err := newLocalAdmin(load(), ln.Addr())
			if err != nil {
				ln.Close()
				return err
			}
			if cmd.Flags().Changed("file") {
				if a.setupFile, err = filepath.Abs(file); err != nil {
					ln.Close()
					return err
				}
			} else if p, err := resolveProject(); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "No project: %v\n", err)
			} else if _, err := os.Stat(p.File); err == nil {
				a.project = &p
			}
			address := "http://" + ln.Addr().String() + "/?token=" + a.token
			if demos {
				address += "&wizard=demos"
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Local admin: %s\n", address)
			fmt.Fprintf(out, "It runs on this machine only and holds nothing. Orchestrator: %s. Ctrl-C stops it.\n", a.orch.URL)
			if !noOpen {
				if err := openBrowser(address); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "could not open a browser (%v); open the address above\n", err)
				}
			}
			if err := serveLocalAdmin(run, ln, a); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&port, "port", 7878, "port on 127.0.0.1 (0 picks a free one)")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "print the address without opening a browser")
	cmd.Flags().BoolVar(&demos, "demos", false, "open the post-install demo launcher")
	cmd.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file the page shows and can apply (default: the project's)")
	return cmd
}
