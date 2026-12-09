package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/auditlog"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/pools"
	"github.com/different-ai/differently/internal/registry"
	"github.com/different-ai/differently/internal/scheduler"
	"github.com/different-ai/differently/internal/server"
	"github.com/different-ai/differently/internal/store"
	_ "github.com/different-ai/differently/internal/store/file" // the practice server keeps its projects in files
	"github.com/different-ai/differently/internal/tfrun"
	"github.com/different-ai/differently/internal/wiring"
	"github.com/different-ai/differently/pkg/api"
)

// Practice mode is `differently console --practice`: the same console, routes
// and plan files, with every cloud CLI, kubectl, helm and the Terraform tool
// answered by a simulation (practice_tools.go) and a Differently server that
// runs inside this command with simulated capacity. Nothing real is created,
// read or billed, and everything it writes stays in its own folder, apart
// from what a normal run uses.

// practiceRun is the practice mode this command runs in, nil in a normal run.
var practiceRun *practice

// errPracticeOnly is what a step that practice mode does not simulate says.
var errPracticeOnly = errors.New("practice mode does not simulate this step, and it never runs the real one")

type practiceScenario struct {
	// NoCLI says gcloud, az and aws are not installed.
	NoCLI bool `json:"noCLI"`
	// FailDeploy makes Helm refuse the next releases.
	FailDeploy bool `json:"failDeploy"`
	// NeverReady keeps the replicas of what is deployed next at zero ready.
	NeverReady bool `json:"neverReady"`
}

type practiceState struct {
	Scenario  practiceScenario            `json:"scenario"`
	SignedIn  map[string]bool             `json:"signedIn"`
	Expired   map[string]bool             `json:"expired"`
	Clusters  map[string]*practiceCluster `json:"clusters"`
	Contexts  []practiceContextEntry      `json:"contexts"`
	Current   string                      `json:"current"`
	Buckets   []string                    `json:"buckets"`
	Releases  []*practiceRelease          `json:"releases"`
	Workloads []practiceWorkload          `json:"workloads"`
	// Plans are the clusters the simulated Terraform tool planned, by folder.
	Plans map[string]practiceCluster `json:"plans"`
	// Needs are the stacks' managed databases and caches, by needs folder.
	Needs  map[string]*practiceNeeds `json:"needs"`
	Serial int                       `json:"serial"`
	// Services are the stacks deployed to a container service, by the
	// platform's name and the stack's (practice_services.go).
	Services map[string]*practiceDeployed `json:"services,omitempty"`
}

// newPracticeState is a machine with one cluster of the person's own
// connected to kubectl and no cloud sign-in.
func newPracticeState() practiceState {
	return practiceState{
		SignedIn: map[string]bool{}, Expired: map[string]bool{}, Clusters: map[string]*practiceCluster{}, Plans: map[string]practiceCluster{}, Needs: map[string]*practiceNeeds{},
		Contexts: []practiceContextEntry{{Name: practiceContext, Server: "https://198.51.100.10"}}, Current: practiceContext,
	}
}

type practiceJob struct {
	Status string   `json:"status"`
	Steps  []string `json:"steps"`
	Error  string   `json:"error,omitempty"`
}

type practice struct {
	// home is the practice folder: plans, cache, the CLI's settings, the
	// server's data and the simulation's state, all apart from a normal run's.
	home string

	mu sync.Mutex
	st practiceState
	// secrets are the Secrets kubectl was given. They are kept in memory for
	// this run and never written.
	secrets map[string]practiceSecret
	// asked is the cluster the console last asked a cloud about: the one the
	// simulated Terraform tool plans next.
	asked practiceCluster
	// ran is every command answered; missed are those with no answer.
	ran, missed []string

	// jobMu guards apply alone: the simulated tools report progress into it
	// while they hold mu.
	jobMu sync.Mutex
	apply practiceJob

	now  func() time.Time
	wait func(context.Context, time.Duration) error

	serverURL, serverKey string
	stop                 func()

	// platforms are the container services' platforms, held in memory
	// (practice_services.go): where a stack on ECS, Cloud Run or Container
	// Apps is deployed in a practice run.
	platforms map[platform.Name]stackPlatform
}

func practiceSleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func newPractice(home string) *practice {
	p := &practice{home: home, st: newPracticeState(), secrets: map[string]practiceSecret{}, now: time.Now, wait: practiceSleep}
	if b, err := os.ReadFile(p.stateFile()); err == nil {
		st := newPracticeState()
		if json.Unmarshal(b, &st) == nil && st.SignedIn != nil && st.Expired != nil && st.Clusters != nil && st.Plans != nil {
			if st.Needs == nil {
				st.Needs = map[string]*practiceNeeds{}
			}
			p.st = st
		}
	}
	p.platforms = p.newServices()
	return p
}

func (p *practice) stateFile() string { return filepath.Join(p.home, "practice.json") }

func (p *practice) saveLocked() {
	b, err := json.MarshalIndent(p.st, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(p.home, 0o700)
	tmp := p.stateFile() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, p.stateFile())
	}
}

// practiceHome is the folder practice mode keeps to: practice under the
// CLI's own folder, so DIFFERENTLY_HOME moves it with the rest.
func practiceHome() string { return filepath.Join(differentlyHome(), "practice") }

// enablePractice turns this process into a practice run: every seam the
// console runs a tool through now leads to the simulation, and every path
// the CLI writes to is inside home. It returns what puts things back, for
// tests; the command itself never leaves practice mode.
func enablePractice(home string) (*practice, func(), error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, nil, err
	}
	p := newPractice(home)
	oldRun, oldLook, oldInstall, oldRunner, oldInstaller, oldTerraform, oldLogin := toolRun, toolLook, runInstallCommand, toolRunner, toolInstaller, infraTerraformRunner, startCloudLogin
	oldHome, hadHome := os.LookupEnv(homeEnv)
	oldSetup, hadSetup := os.LookupEnv(setupFileEnv)
	oldURL, oldKey, oldFile, oldPractice := flagURL, flagKey, flagSetupFile, practiceRun
	toolRun, toolLook, runInstallCommand = p.toolRun, p.look, p.install
	toolRunner, toolInstaller, infraTerraformRunner = practiceRunner{p}, p.installer, tfrun.Runner(practiceTerraformRunner{p})
	startCloudLogin = p.login
	oldCheck, oldRender, oldCertificate := chartCheck, chartRender, fetchCertificate
	// A managed database's certificate bundle is published by the cloud; in
	// practice none is fetched.
	fetchCertificate = func(context.Context, string) (string, error) { return practiceCertificate, nil }
	chartCheck = practiceChartCheck
	chartRender = func(context.Context, string, map[string]any) ([]byte, error) { return nil, errPracticeOnly }
	// No chart is rendered, so no image is read from a registry: the stack
	// gets one simulated image with a made-up digest, so the review shows
	// what a real one would.
	oldImages, oldResolver := readStackImages, newImageResolver
	readStackImages = practiceStackImages
	newImageResolver = func(registry.Credentials) imageResolver { return practiceResolver{} }
	os.Setenv(homeEnv, home)
	os.Unsetenv(setupFileEnv)
	// The references a plan reads from the environment get practice values,
	// in this process only: a real registry token or database URL is not read.
	oldRefs := map[string]*string{}
	for name, value := range practiceReferences {
		if old, ok := os.LookupEnv(name); ok {
			oldRefs[name] = &old
		} else {
			oldRefs[name] = nil
		}
		os.Setenv(name, value)
	}
	flagSetupFile = ""
	practiceRun = p
	restore := func() {
		if p.stop != nil {
			p.stop()
		}
		toolRun, toolLook, runInstallCommand, toolRunner, toolInstaller, infraTerraformRunner, startCloudLogin = oldRun, oldLook, oldInstall, oldRunner, oldInstaller, oldTerraform, oldLogin
		flagURL, flagKey, flagSetupFile, practiceRun = oldURL, oldKey, oldFile, oldPractice
		chartCheck, chartRender, fetchCertificate = oldCheck, oldRender, oldCertificate
		readStackImages, newImageResolver = oldImages, oldResolver
		if hadHome {
			os.Setenv(homeEnv, oldHome)
		} else {
			os.Unsetenv(homeEnv)
		}
		if hadSetup {
			os.Setenv(setupFileEnv, oldSetup)
		}
		for name, old := range oldRefs {
			if old == nil {
				os.Unsetenv(name)
			} else {
				os.Setenv(name, *old)
			}
		}
	}
	if err := p.startServer(); err != nil {
		restore()
		return nil, nil, err
	}
	flagURL, flagKey = p.serverURL, p.serverKey
	return p, restore, nil
}

// practiceCertificate stands in for a cloud's published certificate bundle.
const practiceCertificate = "-----BEGIN CERTIFICATE-----\nUHJhY3RpY2UgbW9kZTogbm90IGEgY2VydGlmaWNhdGU=\n-----END CERTIFICATE-----\n"

// practiceReferences stand in for the credentials a plan names by reference.
var practiceReferences = map[string]string{
	"OPENWORK_REGISTRY_USERNAME": "practice",
	"OPENWORK_REGISTRY_TOKEN":    "practice-registry-token",
	"OPENWORK_DATABASE_URL":      "mysql://practice:practice@mysql.practice.example:3306/openwork",
	"OPENWORK_REDIS_URL":         "rediss://:practice@redis.practice.example:6379",
}

// practiceChartCheck stands in for the chart contract check, which renders
// the chart with Helm. Practice mode runs no Helm and has no real chart from
// a registry, so it reads the chart's name and its description and says the
// six items were not checked; the flow goes on as if they were met.
func practiceChartCheck(_ context.Context, o chart.Options) (*chart.Report, error) {
	raw, err := os.ReadFile(filepath.Join(o.Dir, "Chart.yaml"))
	if err != nil {
		return nil, fmt.Errorf("%s is not a chart: it has no Chart.yaml", o.Dir)
	}
	var meta struct{ Name, Version string }
	if err := yaml.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	report := &chart.Report{Chart: meta.Name, Version: meta.Version, Renders: []string{}, Met: true, Description: o.Description}
	if report.Description == "" {
		report.Description = filepath.Join(o.Dir, chart.DescriptionFile)
	}
	if _, err := os.Stat(report.Description); err != nil {
		return nil, errors.New("practice mode has no description for this chart: it needs a stack.yaml beside the setup file or in the chart folder")
	}
	// The notes example is the one chart with a check on record: the six
	// items and where it can run are what the real check said of it, so a
	// container service is offered for it.
	if isPracticeNotes(o.Dir) {
		return practiceNotesCheck(report.Description, o.Stack)
	}
	for i, title := range []string{"Secrets come from an existing Secret", "A bundled database or cache can be switched off", "The migration runs before the upgrade",
		"Every service has a health check", "Images are pinned", "The description file says the rest"} {
		report.Items = append(report.Items, chart.Item{Number: i + 1, Title: title, Status: chart.NotChecked,
			Summary: "practice mode renders no chart, so this is checked only in a normal run"})
	}
	return report, nil
}

var registerPracticeAdapters sync.Once

// startServer runs a Differently server inside this command, on a loopback
// port of its own: the real control plane in dev mode, with one pool whose
// sandboxes are simulated. Its projects are kept in the practice folder.
func (p *practice) startServer() error {
	registerPracticeAdapters.Do(wiring.Register)
	cfg := config.DevDefault(filepath.Join(p.home, "server"))
	cfg.Pools = []config.PoolConfig{{Name: "practice", Adapter: "fake", Trust: api.TrustPrivate, Region: "practice", MaxConcurrency: 20}}
	cfg.RateLimit.RequestsPerSecond = 0
	// Projects are kept between runs, so a plan saved in practice still has
	// its project the next time.
	cfg.Store.Driver = "file"
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	st, err := store.Open(ctx, cfg.Store.Driver, store.Options{DataDir: cfg.DataDir})
	if err != nil {
		cancel()
		return err
	}
	fail := func(err error) error {
		cancel()
		st.Close()
		return err
	}
	rec, err := auditlog.New(st, log, "")
	if err != nil {
		return fail(err)
	}
	inst, err := st.Installation(ctx)
	if err != nil {
		return fail(err)
	}
	pm := pools.NewManager(pools.Deps{Store: st, Dev: true, DataDir: cfg.DataDir, Logger: log, Resolve: server.CredentialResolver(st, nil)})
	sch := scheduler.New(st, pm, cfg, inst, rec, log)
	srv := server.New(cfg, st, pm, sch, rec, log, inst)
	if err := srv.Bootstrap(ctx); err != nil {
		return fail(err)
	}
	token, err := os.ReadFile(filepath.Join(cfg.DataDir, "token"))
	if err != nil {
		return fail(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail(err)
	}
	go sch.Run(ctx)
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = httpSrv.Serve(ln) }()
	p.serverURL, p.serverKey = "http://"+ln.Addr().String(), strings.TrimSpace(string(token))
	p.stop = func() {
		_ = httpSrv.Close()
		cancel()
		rec.Close()
		st.Close()
	}
	return nil
}

// login stands in for the browser sign-in a cloud CLI opens: the cloud is
// signed in a moment later, as when the person finishes in the other window.
// It finishes as the real CLI does once the browser is done, so the page that
// waits for it moves on by itself.
func (p *practice) login(ctx context.Context, tool string, _ []string, _ io.Writer) (func() error, error) {
	cloud := practiceClouds[tool]
	if cloud == "" {
		return nil, errPracticeOnly
	}
	if _, err := p.look(tool); err != nil {
		return nil, err
	}
	return func() error {
		if err := p.wait(ctx, 1500*time.Millisecond); err != nil {
			return err
		}
		p.signIn(cloud)
		return nil
	}, nil
}

func (p *practice) signIn(cloud string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.st.SignedIn[cloud] = true
	delete(p.st.Expired, cloud)
	p.saveLocked()
}

// reset puts the simulated clouds and clusters back to the start and removes
// the plans saved in practice. The practice server's projects stay.
func (p *practice) reset() error {
	p.mu.Lock()
	p.st, p.secrets, p.asked, p.ran, p.missed = newPracticeState(), map[string]practiceSecret{}, practiceCluster{}, nil, nil
	p.platforms = p.newServices()
	p.saveLocked()
	p.mu.Unlock()
	p.jobMu.Lock()
	p.apply = practiceJob{}
	p.jobMu.Unlock()
	for _, dir := range []string{"installations", "cache"} {
		if err := os.RemoveAll(filepath.Join(p.home, dir)); err != nil {
			return err
		}
	}
	_ = os.Remove(installationMemoryPath())
	return nil
}

type practiceView struct {
	Scenario practiceScenario `json:"scenario"`
	SignedIn map[string]bool  `json:"signedIn"`
	Expired  map[string]bool  `json:"expired"`
	Home     string           `json:"home"`
}

func (p *practice) view() practiceView {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := practiceView{Scenario: p.st.Scenario, SignedIn: map[string]bool{}, Expired: map[string]bool{}, Home: p.home}
	for _, cloud := range []string{"gcp", "azure", "aws"} {
		v.SignedIn[cloud], v.Expired[cloud] = p.st.SignedIn[cloud], p.st.Expired[cloud]
	}
	return v
}

// routes are the practice mode's own: its options, and the apply a normal
// console leaves to the terminal.
func (p *practice) routes(mux *http.ServeMux, a *localConsole) {
	mux.HandleFunc("GET /local/practice", func(w http.ResponseWriter, _ *http.Request) { writeLocalJSON(w, p.view()) })
	mux.HandleFunc("POST /local/practice/scenario", func(w http.ResponseWriter, r *http.Request) {
		var req practiceScenario
		if !decodeLocalBody(w, r, &req) {
			return
		}
		p.mu.Lock()
		p.st.Scenario = req
		p.saveLocked()
		p.mu.Unlock()
		writeLocalJSON(w, p.view())
	})
	mux.HandleFunc("POST /local/practice/sign-in", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Cloud string `json:"cloud"`
			// Expire ends the sign-in instead, as a token does after a while.
			Expire bool `json:"expire"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		clouds := []string{req.Cloud}
		if req.Cloud == "" {
			clouds = []string{"gcp", "azure", "aws"}
		}
		for _, cloud := range clouds {
			if cloud != "gcp" && cloud != "azure" && cloud != "aws" {
				refuseJSON(w, http.StatusBadRequest, "choose Google Cloud, Azure or AWS")
				return
			}
		}
		p.mu.Lock()
		for _, cloud := range clouds {
			if !req.Expire {
				p.st.SignedIn[cloud] = true
				delete(p.st.Expired, cloud)
			} else if p.st.SignedIn[cloud] {
				p.st.Expired[cloud] = true
			}
		}
		p.saveLocked()
		p.mu.Unlock()
		writeLocalJSON(w, p.view())
	})
	mux.HandleFunc("POST /local/practice/reset", func(w http.ResponseWriter, r *http.Request) {
		if !a.applyMu.TryLock() {
			refuseJSON(w, http.StatusConflict, "a change is in progress. Try again when it has finished")
			return
		}
		defer a.applyMu.Unlock()
		if err := p.reset(); err != nil {
			refuseJSON(w, http.StatusInternalServerError, "could not clear the practice folder")
			return
		}
		a.installationMu.Lock()
		a.installation = nil
		a.installationMu.Unlock()
		writeLocalJSON(w, p.view())
	})
	mux.HandleFunc("GET /local/practice/apply", func(w http.ResponseWriter, _ *http.Request) {
		p.jobMu.Lock()
		defer p.jobMu.Unlock()
		writeLocalJSON(w, p.apply)
	})
	mux.HandleFunc("POST /local/practice/apply", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ File, Target string }
		if !decodeLocalBody(w, r, &req) {
			return
		}
		file, _ := a.currentSetupFile()
		if file == "" || req.File != file || req.Target == "" {
			refuseJSON(w, http.StatusConflict, "the open plan changed. Open the intended plan and review it again")
			return
		}
		if !a.applyMu.TryLock() {
			refuseJSON(w, http.StatusConflict, "another change is in progress. Wait for it to finish")
			return
		}
		p.jobMu.Lock()
		p.apply = practiceJob{Status: "running", Steps: []string{"Practice: applying the reviewed infrastructure plan"}}
		p.jobMu.Unlock()
		run := a.run
		if run == nil {
			run = context.Background()
		}
		go func() {
			defer a.applyMu.Unlock()
			ctx, cancel := context.WithTimeout(run, 5*time.Minute)
			defer cancel()
			err := p.applyInfrastructure(ctx, file, req.Target)
			p.jobMu.Lock()
			defer p.jobMu.Unlock()
			p.apply.Status = "ready"
			if err != nil {
				p.apply.Status, p.apply.Error = "failed", err.Error()
			}
		}()
		writeLocalJSON(w, map[string]bool{"started": true})
	})
}

func (p *practice) step(text string) {
	if text = strings.TrimSpace(text); text == "" {
		return
	}
	p.jobMu.Lock()
	defer p.jobMu.Unlock()
	p.apply.Steps = append(p.apply.Steps, text)
}

type practiceSteps struct{ p *practice }

func (w practiceSteps) Write(b []byte) (int, error) {
	for _, line := range strings.Split(string(b), "\n") {
		w.p.step(line)
	}
	return len(b), nil
}

// applyInfrastructure is what `differently cloud apply --yes` does for one
// target, run from the page: the same plan, the same apply and the same
// finishing steps, against the simulated cloud.
func (p *practice) applyInfrastructure(ctx context.Context, file, target string) error {
	f, source, err := loadInfra(file, io.Discard)
	if err != nil {
		return err
	}
	plan, err := planInfra(ctx, f, target)
	if err != nil {
		return err
	}
	dir, err := infraRenderDir(file)
	if err != nil {
		return err
	}
	unlock, err := tfrun.LockDir(ctx, dir)
	if err != nil {
		return err
	}
	defer unlock()
	plan = planInfraFiles(ctx, f, plan, infraFilesOptions{Dir: dir, Source: source, CreateState: true, Progress: practiceSteps{p}})
	for _, t := range plan.Targets {
		if t.Problem != "" {
			return errors.New(t.Problem)
		}
	}
	if err := applyInfraFiles(ctx, f, plan, target, p.step); err != nil {
		return err
	}
	after, err := planInfra(ctx, f, target)
	if err != nil {
		return err
	}
	if after.pending() {
		var left bytes.Buffer
		writeInfraPlan(&left, after)
		return fmt.Errorf("the apply finished and steps are still listed: %s", strings.TrimSpace(left.String()))
	}
	p.step("Practice: done. The cluster exists only in this simulation.")
	return nil
}

const practiceBanner = `<div class="practice-banner" id="practice-banner" role="region" aria-label="Practice mode">` +
	`<p><strong>Practice mode</strong> Nothing here is real. No cloud resource is created, nothing is billed, and your cloud sign-ins and clusters are not used.</p>` +
	`<div id="practice-controls"></div></div>`

const practiceHead = `<meta name="differently-practice" content="1"><link rel="stylesheet" href="/practice.css"><script type="module" src="/practice.js"></script>`

// practicePages puts the practice banner on every page the console serves.
// It is added here, to the HTML itself, so no page can leave it out and a
// normal run's pages hold nothing of it.
func practicePages(next http.Handler) http.Handler {
	if practiceRun == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A page can be at any path, so every GET that is not the API's is
		// read whole and the banner goes into whatever comes back as HTML,
		// the 404 page included.
		if r.Method != http.MethodGet || strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/local/") || r.URL.Path == "/version" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		// The whole page is needed, so ask for it uncompressed and unconditionally.
		r = r.Clone(r.Context())
		for _, h := range []string{"Accept-Encoding", "If-Modified-Since", "If-None-Match", "Range"} {
			r.Header.Del(h)
		}
		buf := &practicePage{header: http.Header{}, status: http.StatusOK}
		next.ServeHTTP(buf, r)
		body := buf.body.Bytes()
		if strings.HasPrefix(buf.header.Get("Content-Type"), "text/html") {
			body = practiceHTML(body)
			buf.header.Del("Content-Length")
			buf.header.Del("Last-Modified")
			buf.header.Del("Etag")
			buf.header.Set("Cache-Control", "no-store")
		}
		for k, v := range buf.header {
			w.Header()[k] = v
		}
		w.WriteHeader(buf.status)
		_, _ = w.Write(body)
	})
}

// practiceHTML adds the banner as the first thing in the body and its style
// and script to the head.
func practiceHTML(page []byte) []byte {
	lower := bytes.ToLower(page)
	at := bytes.Index(lower, []byte("<body"))
	if at < 0 {
		return append([]byte(practiceHead+practiceBanner), page...)
	}
	end := bytes.IndexByte(page[at:], '>')
	if end < 0 {
		return page
	}
	end += at + 1
	out := make([]byte, 0, len(page)+len(practiceBanner)+len(practiceHead))
	head := bytes.Index(lower, []byte("</head>"))
	if head >= 0 && head < at {
		out = append(out, page[:head]...)
		out = append(out, practiceHead...)
		out = append(out, page[head:end]...)
		out = append(out, practiceBanner...)
	} else {
		out = append(out, page[:end]...)
		out = append(out, practiceHead+practiceBanner...)
	}
	return append(out, page[end:]...)
}

type practicePage struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (p *practicePage) Header() http.Header         { return p.header }
func (p *practicePage) WriteHeader(status int)      { p.status = status }
func (p *practicePage) Write(b []byte) (int, error) { return p.body.Write(b) }

// practiceStackImages gives the stack one simulated image, named for its
// chart and version, with a digest made from that name: stable from one
// review to the next, and from no registry.
func practiceStackImages(_ context.Context, w *stackWork) error {
	name := w.chartName
	if name == "" {
		name = w.name
	}
	ref := fmt.Sprintf("practice.invalid/%s:%s", name, w.chartVersion)
	digest := practiceDigest(ref)
	w.images = map[string]*stackImage{ref: {Image: ref, Digest: digest, Ref: strings.SplitN(ref, ":", 2)[0] + "@" + digest,
		Where: []string{"Deployment " + w.name + ", container app"}}}
	return nil
}

func practiceDigest(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// practiceResolver answers for practice images, from no registry, with the
// digest practiceStackImages gave: apply's check right before deploying
// finds them unchanged.
type practiceResolver struct{}

func (practiceResolver) Resolve(_ context.Context, image string, _ *registry.Platform) (registry.Resolved, error) {
	return registry.Resolved{Image: image, Digest: practiceDigest(image)}, nil
}
