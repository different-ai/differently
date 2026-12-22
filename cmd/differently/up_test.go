package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"

	"github.com/different-ai/differently/internal/adapters/fake"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/adapter/adapterhttp"
	"github.com/different-ai/differently/pkg/api"
)

const upTestKey = "fs-key-that-must-not-be-written-anywhere"

// serverProgram builds the real differently-server once for these tests, or
// takes the folder of one that is built already.
var serverProgram = sync.OnceValues(func() (string, error) {
	if dir := os.Getenv("DIFFERENTLY_TEST_SERVER_DIR"); dir != "" {
		return dir, nil
	}
	dir, err := os.MkdirTemp("", "differently-up-test-")
	if err != nil {
		return "", err
	}
	out, err := exec.Command("go", "build", "-o", filepath.Join(dir, "differently-server"), "../differently-server").CombinedOutput()
	if err != nil {
		os.Stderr.Write(out)
	}
	return dir, err
})

// upHome is an empty home with the real server on PATH and nothing of the
// person's own environment. Whatever a test starts is stopped at its end.
func upHome(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("starts a real server")
	}
	dir, err := serverProgram()
	if err != nil {
		t.Fatal(err)
	}
	isolate(t)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, k := range []string{"FREESTYLE_API_KEY", "DAYTONA_API_KEY", "DOCKER_HOST", "DOCKER_CONTEXT", "DIFFERENTLY_IMAGE", "DIFFERENTLY_VERSION"} {
		t.Setenv(k, "")
	}
	// Away from 8080, which other tests and the person's own server use.
	was := upFirstPort
	_, port, _ := net.SplitHostPort(freeAddr(t))
	upFirstPort, _ = strconv.Atoi(port)
	t.Cleanup(func() { upFirstPort = was })
	t.Cleanup(func() {
		d := theUpDir()
		if s, _ := d.load(); s != nil && s.Setup == upProvider {
			if p := upProcess(d, s); p != nil {
				_ = p.Kill()
			}
		}
	})
}

// fakeFreestyle answers the calls one sandbox needs. It takes only
// upTestKey, and runs echo.
type fakeFreestyle struct {
	mu      sync.Mutex
	vms     map[string]map[string]any
	created int
	broken  bool // exec fails
}

func newFakeFreestyle(t *testing.T) *fakeFreestyle {
	f := &fakeFreestyle{vms: map[string]map[string]any{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	upProviderAPI["freestyle"] = srv.URL
	t.Cleanup(func() { delete(upProviderAPI, "freestyle") })
	return f
}

func (f *fakeFreestyle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(status int, v any) { w.WriteHeader(status); json.NewEncoder(w).Encode(v) }
	if r.Header.Get("Authorization") != "Bearer "+upTestKey {
		answer(401, map[string]string{"code": "UNAUTHORIZED", "message": "bad key"})
		return
	}
	id, action, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/v5/vms"), "/"), "/")
	var vm map[string]any
	for _, v := range f.vms {
		if v["id"] == id || v["slug"] == id {
			vm = v
		}
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch {
	case id == "" && r.Method == "GET":
		all := []any{}
		for _, v := range f.vms {
			all = append(all, v)
		}
		answer(200, map[string]any{"vms": all, "totalCount": len(all)})
	case id == "":
		f.created++
		id = "vm-" + strconv.Itoa(f.created)
		f.vms[id] = map[string]any{"id": id, "slug": body["slug"], "state": "running", "metadata": body["metadata"],
			"resources": map[string]int{"cpu": 8, "memory": 65536, "storage": 262144}}
		answer(201, f.vms[id])
	case vm == nil:
		answer(404, map[string]string{"code": "NOT_FOUND", "message": "no vm"})
	case r.Method == "DELETE":
		delete(f.vms, vm["id"].(string))
		w.WriteHeader(204)
	case action == "exec-await" && f.broken:
		answer(200, map[string]any{"statusCode": 1, "stderr": "no shell"})
	case action == "exec-await":
		answer(200, map[string]any{"statusCode": 0, "stdout": "hello\n"})
	default:
		answer(200, vm)
	}
}

func (f *fakeFreestyle) counts() (created, left int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.created, len(f.vms)
}

// upJSON runs up with --json and checks what holds for every answer: one
// JSON object, with the exit status the command has, and no secret.
func upJSON(t *testing.T, args ...string) upAnswer {
	t.Helper()
	out, errOut, err := runCLI(t, "", append(append([]string{"up"}, args...), "--json")...)
	var a upAnswer
	if jerr := json.Unmarshal([]byte(out), &a); jerr != nil {
		t.Fatalf("up %v printed no JSON object: %v\n%s\n%s", args, jerr, out, errOut)
	}
	exit := exitOK
	if err != nil {
		exit = exitCodeOf(err)
	}
	if a.Exit != exit || a.OK != (err == nil) {
		t.Errorf("up %v says exit %d ok %v, and exits %d", args, a.Exit, a.OK, exit)
	}
	secrets := []string{upTestKey, "dly_"}
	for _, s := range secrets {
		if strings.Contains(out+errOut, s) {
			t.Errorf("up %v printed a secret (%s...)", args, s[:4])
		}
	}
	return a
}

func wantReason(t *testing.T, a upAnswer, exit int, code string) agentReason {
	t.Helper()
	for _, r := range a.Reasons {
		if r.Code == code && a.Exit == exit {
			return r
		}
	}
	t.Fatalf("exit %d, reasons %+v; want exit %d with %s", a.Exit, a.Reasons, exit, code)
	return agentReason{}
}

func upFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	d := string(theUpDir())
	err := filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o077 != 0 && !strings.Contains(p, "/data/") {
			t.Errorf("%s can be read by others: %v", p, info.Mode())
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(d, p)
		files[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(d); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v %v, want 0700", d, info.Mode(), err)
	}
	return files
}

// The whole flow with the real server and a stand-in for the provider: set
// up, use, run again, stop, start again, delete.
func TestUpAtAProvider(t *testing.T) {
	upHome(t)
	f := newFakeFreestyle(t)
	t.Setenv("FREESTYLE_API_KEY", upTestKey)

	a := upJSON(t, "--where", "provider", "--code", "untrusted")
	wantReason(t, a, exitNotApplied, "needs-yes")
	if a.State != "planned" || a.Plan == nil || !strings.Contains(a.Plan.Cost, "bills") || !strings.Contains(a.Plan.Isolation, "microVM") {
		t.Errorf("plan %+v", a.Plan)
	}
	if _, err := os.Stat(string(theUpDir())); err == nil {
		t.Fatal("a plan made the folder")
	}
	if len(a.Next) != 1 || a.Next[0] != "differently up --provider freestyle --code untrusted --yes" {
		t.Errorf("next %q", a.Next)
	}

	// --yes sets it up, and spends nothing.
	a = upJSON(t, "--provider", "freestyle", "--code", "untrusted", "--yes")
	wantReason(t, a, exitOK, "first-sandbox-not-run")
	if made, _ := f.counts(); made != 0 {
		t.Fatalf("--yes alone made %d sandboxes at the provider", made)
	}
	a = upJSON(t, strings.Fields(a.Next[0])[2:]...)
	if made, left := f.counts(); made != 1 || left != 0 || a.FirstSandbox == nil || a.FirstSandbox.Output != "hello" || !a.FirstSandbox.Deleted {
		t.Fatalf("first sandbox %+v; provider made %d and has %d left", a.FirstSandbox, made, left)
	}
	if !strings.HasPrefix(a.URL, "http://127.0.0.1:") {
		t.Errorf("url %s", a.URL)
	}

	files := upFiles(t)
	for name, content := range files {
		if strings.Contains(content, upTestKey) {
			t.Errorf("%s holds the provider's key", name)
		}
	}
	cfg, err := config.Load(theUpDir().path(upConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Store.Driver != "file" || cfg.Pools[0].Credentials.String() != "env:FREESTYLE_API_KEY" || !strings.HasPrefix(cfg.Listen, "127.0.0.1:") {
		t.Errorf("config %+v", cfg)
	}

	// The CLI needs no flags now.
	privateConfig(t)
	if s := saved(); s.URL != a.URL || s.Project != a.Project {
		t.Errorf("saved %s %s", s.URL, s.Project)
	}

	// Again: nothing is made, changed or billed.
	b := upJSON(t)
	if !b.OK || b.Project != a.Project || b.FirstSandbox != nil {
		t.Errorf("second run %+v", b)
	}
	again := upFiles(t)
	for _, name := range []string{upConfigFile, upKeyFile, upSecretsFile, upStateFile} {
		if files[name] == "" || files[name] != again[name] {
			t.Errorf("a second run changed %s", name)
		}
	}
	if st := upJSON(t, "status"); !st.OK || st.State != upRunning || len(st.Pools) != 1 || st.Pools[0].Health != "healthy" {
		t.Errorf("status %+v", st)
	}

	// Another setup is refused, not made over this one.
	wantReason(t, upJSON(t, "--where", "here", "--code", "trusted", "--yes"), exitFailed, "setup-exists")
	wantReason(t, upJSON(t, "--port", "9999"), exitFailed, "setup-exists")

	// Deleting records is refused while a sandbox exists.
	out, errOut, err := runCLI(t, "", "sandbox", "create", "--wait", "-o", "json")
	if err != nil {
		t.Fatalf("%v %s %s", err, out, errOut)
	}
	refused := upJSON(t, "stop", "--delete-data", "--yes")
	wantReason(t, refused, exitFailed, "sandboxes-exist")
	if len(refused.Sandboxes) != 1 {
		t.Fatalf("sandboxes %v", refused.Sandboxes)
	}

	// Stopped, it says so, remembers the sandbox and keeps the records.
	if st := upJSON(t, "stop"); !st.OK || st.State != upStopped {
		t.Errorf("stop %+v", st)
	}
	wantReason(t, upJSON(t, "status"), exitFailed, "stopped")
	wantReason(t, upJSON(t, "stop", "--delete-data", "--yes"), exitFailed, "sandboxes-exist")
	if got := startCommandFor(a.URL); got != "differently up" {
		t.Errorf("start hint %q", got)
	}

	// Without the provider's key it says which one, and starts nothing.
	t.Setenv("FREESTYLE_API_KEY", "")
	r := wantReason(t, upJSON(t), exitFailed, "no-provider-key")
	if !strings.Contains(r.Text, "FREESTYLE_API_KEY") {
		t.Errorf("reason %q", r.Text)
	}
	t.Setenv("FREESTYLE_API_KEY", upTestKey)
	if c := upJSON(t); !c.OK || c.Project != a.Project {
		t.Errorf("after a stop: %+v", c)
	}
	mustCLI(t, "sandbox", "delete", refused.Sandboxes[0])

	wantReason(t, upJSON(t, "stop", "--delete-data"), exitNotApplied, "needs-yes")
	if st := upJSON(t, "stop", "--delete-data", "--yes"); !st.OK || st.State != "none" {
		t.Errorf("delete %+v", st)
	}
	if _, left := f.counts(); left != 0 {
		t.Errorf("%d sandboxes left at the provider", left)
	}
	if _, err := os.Stat(string(theUpDir())); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
	if s := saved(); s.URL != "" || s.APIKey != "" {
		t.Error("the CLI still points at the deleted setup")
	}
	wantReason(t, upJSON(t, "status"), exitFailed, "no-setup")
}

// A key the provider refuses: the server is stopped, so that a corrected key
// is the one the next up starts it with. The first sandbox's failure keeps
// the server, and up tries it again.
func TestUpRecovers(t *testing.T) {
	upHome(t)
	f := newFakeFreestyle(t)
	wait := upPoolWait
	upPoolWait = 2 * time.Second
	t.Cleanup(func() { upPoolWait = wait })
	args := []string{"--provider", "freestyle", "--code", "untrusted", "--yes", "--accept-cost"}

	wantReason(t, upJSON(t, args...), exitFailed, "no-provider-key")
	t.Setenv("FREESTYLE_API_KEY", "wrong")
	a := upJSON(t, args...)
	wantReason(t, a, exitFailed, "pool-not-healthy")
	if a.State != upStopped {
		t.Errorf("state %s", a.State)
	}
	upPoolWait = wait
	t.Setenv("FREESTYLE_API_KEY", upTestKey)
	f.broken = true
	wantReason(t, upJSON(t, "--accept-cost"), exitFailed, "first-sandbox-failed")
	if made, left := f.counts(); made != 1 || left != 0 {
		t.Errorf("made %d, left %d: a failed sandbox must be deleted", made, left)
	}
	f.broken = false
	if a = upJSON(t, "--accept-cost"); !a.OK || a.FirstSandbox == nil {
		t.Errorf("after a failure: %+v", a)
	}

	// The server ended by itself: up starts it again.
	d := theUpDir()
	s, _ := d.load()
	_ = upProcess(d, s).Kill()
	for upProcess(d, s) != nil {
		time.Sleep(20 * time.Millisecond)
	}
	wantReason(t, upJSON(t, "stop", "--delete-data"), exitNotApplied, "sandboxes-unknown")
	if b := upJSON(t); !b.OK || b.Project != a.Project {
		t.Errorf("after a crash: %+v", b)
	}
	upJSON(t, "stop")

	// Its port is taken meanwhile by something that is not it.
	ln, err := net.Listen("tcp", strings.TrimPrefix(a.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	other := &http.Server{Handler: http.NotFoundHandler()}
	go other.Serve(ln)
	defer other.Close()
	wantReason(t, upJSON(t), exitFailed, "port-in-use")
	if st := upJSON(t, "stop"); !st.OK {
		t.Errorf("stop while something else has the port: %+v", st)
	}
}

// A run that was cut short after writing some files keeps them.
func TestUpResumesWhatWasInterrupted(t *testing.T) {
	upHome(t)
	newFakeFreestyle(t)
	t.Setenv("FREESTYLE_API_KEY", upTestKey)
	d := theUpDir()
	plan := &upPlan{Setup: upProvider, Provider: "freestyle", port: strings.Split(freeAddr(t), ":")[1], ref: config.ParseCredentialRef("env:FREESTYLE_API_KEY")}
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := makeUp(t.Context(), d, plan); err != nil {
		t.Fatal(err)
	}
	before := upFiles(t)
	a := upJSON(t, "--accept-cost")
	if !a.OK || a.FirstSandbox == nil {
		t.Fatalf("%+v", a)
	}
	if after := upFiles(t); after[upKeyFile] != before[upKeyFile] || after[upConfigFile] != before[upConfigFile] {
		t.Error("resuming replaced the key or the config")
	}

	// Without up.json, up touches nothing.
	upJSON(t, "stop")
	if err := os.Remove(d.path(upStateFile)); err != nil {
		t.Fatal(err)
	}
	wantReason(t, upJSON(t, "--provider", "freestyle", "--code", "untrusted", "--yes"), exitFailed, "setup-incomplete")
	if after := upFiles(t); after[upKeyFile] != before[upKeyFile] {
		t.Error("the key was replaced")
	}
}

// What up decides before it makes anything.
func TestUpChoosesAndRefuses(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
		args []string
		exit int
		code string
		next string
	}{
		{"no answers", nil, nil, exitNotApplied, "needs-answer", ""},
		{"one answer", nil, []string{"--where", "provider"}, exitNotApplied, "needs-answer", ""},
		{"untrusted code in Daytona's containers", map[string]string{"DAYTONA_API_KEY": "k"}, []string{"--provider", "daytona", "--code", "untrusted", "--yes"}, exitFailed, "not-isolated", "differently up --provider freestyle --code untrusted"},
		{"untrusted code picks Freestyle whatever key there is", map[string]string{"DAYTONA_API_KEY": "k"}, []string{"--where", "provider", "--code", "untrusted"}, exitFailed, "no-provider-key", "differently up --provider freestyle --code untrusted"},
		{"trusted code uses the key there is", map[string]string{"DAYTONA_API_KEY": "k"}, []string{"--where", "provider", "--code", "trusted"}, exitNotApplied, "needs-yes", "differently up --provider daytona --code trusted --yes"},
		{"contradiction", nil, []string{"--where", "here", "--provider", "freestyle"}, exitFailed, "bad-flag", ""},
		{"unknown provider", nil, []string{"--provider", "nowhere"}, exitFailed, "bad-flag", ""},
		{"key instead of a reference", nil, []string{"--provider", "freestyle", "--code", "trusted", "--credential", upTestKey}, exitFailed, "bad-flag", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			isolate(t)
			t.Setenv("FREESTYLE_API_KEY", "")
			t.Setenv("DAYTONA_API_KEY", "")
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			a := upJSON(t, c.args...)
			wantReason(t, a, c.exit, c.code)
			if c.next != "" && (len(a.Next) == 0 || a.Next[0] != c.next) {
				t.Errorf("next %q, want %q", a.Next, c.next)
			}
			if _, err := os.Stat(string(theUpDir())); err == nil {
				t.Error("a refusal made the folder")
			}
		})
	}
}

// At a terminal: two questions, one yes, and the yes covers the sandbox the
// plan named.
func TestUpAsks(t *testing.T) {
	upHome(t)
	f := newFakeFreestyle(t)
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte(upTestKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	was := upTerminal
	upTerminal = func(*cobra.Command) bool { return true }
	t.Cleanup(func() { upTerminal = was })

	_, errOut, err := runCLI(t, "y\nn\nn\n", "up", "--credential", "file:"+key)
	if exitCodeOf(err) != exitNotApplied || !strings.Contains(errOut, "bills your account") {
		t.Fatalf("after a no: %v\n%s", err, errOut)
	}
	if _, err := os.Stat(string(theUpDir())); err == nil {
		t.Fatal("a no made the folder")
	}
	out, errOut, err := runCLI(t, "maybe\ny\nn\ny\n", "up", "--credential", "file:"+key)
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if n := strings.Count(errOut, "[y/n]"); n != 4 { // one repeated for "maybe"
		t.Errorf("asked %d times\n%s", n, errOut)
	}
	if made, left := f.counts(); made != 1 || left != 0 {
		t.Errorf("made %d, left %d", made, left)
	}
	if !strings.Contains(out, `printed "hello"`) || strings.Contains(out+errOut, upTestKey) || strings.Contains(out+errOut, "dly_") {
		t.Errorf("output\n%s\n%s", out, errOut)
	}
	out, _, err = runCLI(t, "y\n", "up", "stop", "--delete-data")
	if err != nil || !strings.Contains(out, "deleted") {
		t.Errorf("%v %s", err, out)
	}
	if _, err := os.Stat(key); err != nil {
		t.Errorf("up deleted the person's key file: %v", err)
	}
}

// The person's own login is left alone, and up says how to use its server.
func TestUpKeepsALogin(t *testing.T) {
	upHome(t)
	newFakeFreestyle(t)
	t.Setenv("FREESTYLE_API_KEY", upTestKey)
	mine := settings{URL: "https://differently.example.com", APIKey: "mine", Project: "prj_mine"}
	if err := save(mine); err != nil {
		t.Fatal(err)
	}
	a := upJSON(t, "--provider", "freestyle", "--code", "trusted", "--yes", "--accept-cost")
	wantReason(t, a, exitOK, "cli-not-switched")
	t.Logf("%.1f s from the yes to a deleted first sandbox, with a stand-in for the provider", a.TookSeconds)
	if got := saved(); got != mine {
		t.Errorf("the login became %s", got.URL)
	}
	if !strings.Contains(a.Next[0], "DIFFERENTLY_URL="+a.URL) {
		t.Errorf("next %q", a.Next)
	}
	upJSON(t, "stop", "--delete-data", "--yes")
	if got := saved(); got != mine {
		t.Error("deleting the setup changed the login")
	}
}

// fakeDocker puts a docker on PATH that answers what up asks. Compose up
// starts the real server in dev mode with the operator key from .env. It
// says what it was called with in calls.
func fakeDocker(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/sh
F='` + dir + `'
echo "$*" >> "$F/calls"
case "$*" in
"context show") echo desktop ;;
"context inspect"*) cat "$F/endpoint" 2>/dev/null || echo unix:///var/run/docker.sock ;;
"version "*) cat "$F/engine" 2>/dev/null || echo 29.4.2 ;;
"compose version"*) echo v2.40.3 ;;
"ps "*) cat "$F/ps" 2>/dev/null || true ;;
"volume ls"*) cat "$F/volumes" 2>/dev/null || true ;;
"network inspect"*) echo 172.18.0.1 ;;
"network ls"*) cat "$F/networks" 2>/dev/null || true ;;
"info "*) cat "$F/info" 2>/dev/null || echo 'linux {"io.containerd.runc.v2":{"path":"runc"},"runc":{"path":"runc"}}' ;;
"compose "*" logs "*) for service; do :; done; cat "$F/log-$service" 2>/dev/null || true ;;
"compose "*" up "*)
	env | grep -E '^(DIFFERENTLY_|COMPOSE_|DOCKER_CONTEXT)' > "$F/env"
	if [ -e "$F/broken" ]; then cat "$F/broken" >&2; exit 1; fi
	mode=--dev
	if grep -qx COMPOSE_PROFILES=gvisor .env; then mode="--config $F/config.yaml"; fi
	port=$(sed -n 's/^DIFFERENTLY_PORT=//p' .env)
	DIFFERENTLY_BOOTSTRAP_TOKEN=$(sed -n 's/^DIFFERENTLY_BOOTSTRAP_TOKEN=//p' .env) \
		differently-server $mode --listen "127.0.0.1:$port" --data-dir "$F/data" >"$F/log" 2>&1 &
	echo $! > "$F/pid"
	n=0
	until grep -q started "$F/log"; do n=$((n+1)); [ $n -lt 100 ] || exit 1; sleep 0.1; done ;;
"compose "*" stop" | "compose "*" down --volumes") kill "$(cat "$F/pid")" 2>/dev/null; rm -f "$F/pid"; sleep 0.5 ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() {
		if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
			_ = exec.Command("kill", strings.TrimSpace(string(b))).Run()
		}
	})
	return dir
}

func TestUpOnDocker(t *testing.T) {
	upHome(t)
	dir := fakeDocker(t)
	put := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--where", "here", "--code", "trusted", "--yes"}

	// The plan says what plain containers do not keep apart.
	if p := upJSON(t, args[:4]...).Plan; p == nil || !strings.Contains(p.Isolation, "run commands in another") {
		t.Fatalf("%+v", p)
	}

	for _, c := range []struct{ file, content, code string }{
		{"ps", "differently /home/someone/differently\n", "stack-exists"},
		{"ps", "differently-up /home/other/.differently/up\n", "stack-exists"},
		{"volumes", "differently-up_differently-data\n", "records-exist"},
		{"engine", "24.0.9\n", "docker-too-old"},
		{"endpoint", "ssh://me@elsewhere\n", "docker-elsewhere"},
	} {
		put(c.file, c.content)
		wantReason(t, upJSON(t, args...), exitFailed, c.code)
		os.Remove(filepath.Join(dir, c.file))
	}
	if _, err := os.Stat(string(theUpDir())); err == nil {
		t.Fatal("a refusal made the folder")
	}

	// The install script's variable must not become an image tag.
	t.Setenv("DIFFERENTLY_VERSION", "v0.1.0-rc.1")
	put("broken", "pull failed\n")
	wantReason(t, upJSON(t, args...), exitFailed, "stack-not-started")
	before := upFiles(t)
	os.Remove(filepath.Join(dir, "broken"))

	a := upJSON(t)
	if !a.OK || a.FirstSandbox == nil || a.FirstSandbox.Output != "hello" {
		t.Fatalf("%+v", a)
	}
	after := upFiles(t)
	if before[upEnvFile] != after[upEnvFile] || before[upComposeFile] != after[upComposeFile] {
		t.Error("running again changed .env or compose.yaml")
	}
	guide, err := os.ReadFile("../../deploy/compose/compose.yaml")
	if err != nil || after[upComposeFile] != string(guide) {
		t.Errorf("the stack is not the guide's: %v", err)
	}
	if !strings.Contains(after[upEnvFile], "SANDBOX_BRIDGE_GATEWAY=172.18.0.1") || strings.Contains(after[upEnvFile], "DIFFERENTLY_VERSION") {
		t.Error("the settings in .env are wrong")
	}
	if env, _ := os.ReadFile(filepath.Join(dir, "env")); strings.Contains(string(env), "DIFFERENTLY_VERSION") || !strings.Contains(string(env), "DOCKER_CONTEXT=desktop") {
		t.Errorf("docker ran with\n%s", env)
	}
	if a.Isolation != upPlainIsolation || strings.Contains(after[upEnvFile], "COMPOSE_PROFILES") {
		t.Errorf("isolation %q", a.Isolation)
	}

	// It never becomes the setup for code nobody trusts, whatever this
	// machine can do now, and says how to start over.
	wasOS := upGOOS
	t.Cleanup(func() { upGOOS = wasOS })
	upGOOS = "linux"
	for info, next := range map[string]string{
		`linux {"runc":{}}`:            "differently up --provider freestyle --code untrusted",
		`linux {"runc":{},"runsc":{}}`: "differently up --where here --code untrusted",
	} {
		put("info", info)
		r := upJSON(t, "--code", "untrusted", "--yes")
		wantReason(t, r, exitFailed, "not-isolated")
		if want := []string{"differently up stop --delete-data", next}; !slices.Equal(r.Next, want) {
			t.Errorf("next %q, want %q", r.Next, want)
		}
	}
	envFile := theUpDir().path(upEnvFile)
	if err := os.WriteFile(envFile, []byte(after[upEnvFile]+"COMPOSE_PROFILES=gvisor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantReason(t, upJSON(t), exitFailed, "isolation-changed")
	if s := upJSON(t, "status"); s.Isolation != upPlainIsolation {
		t.Errorf("status says %q", s.Isolation)
	} else {
		wantReason(t, s, exitOK, "isolation-changed")
	}
	if err := os.WriteFile(envFile, []byte(after[upEnvFile]), 0o600); err != nil {
		t.Fatal(err)
	}

	if s := upJSON(t, "stop"); !s.OK {
		t.Errorf("stop %+v", s)
	}
	if b := upJSON(t); !b.OK || b.FirstSandbox != nil {
		t.Errorf("start again %+v", b)
	}
	if s := upJSON(t, "stop", "--delete-data", "--yes"); !s.OK || s.State != "none" {
		t.Errorf("delete %+v", s)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if n := strings.Count(string(calls), "down --volumes"); n != 1 {
		t.Errorf("down --volumes ran %d times", n)
	}
	for call := range strings.Lines(string(calls)) {
		if strings.HasPrefix(call, "compose ") && !strings.HasPrefix(call, "compose version") && !strings.HasPrefix(call, "compose --project-name "+upComposeProject+" ") {
			t.Errorf("a compose command without up's own project: %s", call)
		}
	}
}

// The stack for code nobody trusts: made only where gVisor is, never as
// plain containers, and torn down again. The server is real; a stand-in
// plays its pool.
func TestUpOnDockerForUntrustedCode(t *testing.T) {
	upHome(t)
	dir := fakeDocker(t)
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(name string) { os.Remove(filepath.Join(dir, name)) }
	wasOS, wasWait := upGOOS, upPoolWait
	t.Cleanup(func() { upGOOS, upPoolWait = wasOS, wasWait })
	upGOOS = "linux"
	const runsc = `linux {"runc":{"path":"runc"},"runsc":{"path":"/usr/bin/runsc"}}`
	const freestyle = "differently up --provider freestyle --code untrusted"
	const again = "differently up --where here --code untrusted"
	t.Setenv("DIFFERENTLY_IMAGE", "differently-server")
	t.Setenv("DIFFERENTLY_VERSION", "dev")
	args := []string{"--where", "here", "--code", "untrusted", "--yes"}

	for _, c := range []struct{ name, os, info, version, networks, code, next, says string }{
		{"not Linux", "darwin", runsc, "dev", "", "not-isolated", freestyle, "Linux host"},
		{"no runsc", "linux", "", "dev", "", "not-isolated", again, "#for-code-you-do-not-trust-gvisor"},
		{"a runtime with a similar name", "linux", `linux {"runc":{},"runsc-kvm":{}}`, "dev", "", "not-isolated", again, "runsc"},
		{"Windows containers", "linux", `windows {"runsc":{}}`, "dev", "", "not-isolated", again, "Linux host"},
		{"an answer that is no list", "linux", "linux ?", "dev", "", "not-isolated", again, "runtimes"},
		{"an old server", "linux", runsc, "v0.1.0-rc.12", "", "server-too-old", again, "newer than 0.1.0-rc.12"},
		{"another gVisor stack", "linux", runsc, "dev", "4f1c\n", "stack-exists", "", "differently-sandboxes"},
	} {
		upGOOS = c.os
		t.Setenv("DIFFERENTLY_VERSION", c.version)
		put("networks", c.networks)
		put("info", c.info)
		if c.info == "" {
			remove("info") // the stand-in's own list
		}
		a := upJSON(t, args...)
		if r := wantReason(t, a, exitFailed, c.code); !strings.Contains(r.Text, c.says) {
			t.Errorf("%s: %q does not say %q", c.name, r.Text, c.says)
		}
		if (c.next == "") != (len(a.Next) == 0) || (c.next != "" && a.Next[0] != c.next) {
			t.Errorf("%s: next %q, want %q", c.name, a.Next, c.next)
		}
		if _, err := os.Stat(string(theUpDir())); err == nil {
			t.Fatalf("%s: a refusal made the folder", c.name)
		}
	}
	put("info", runsc)
	remove("networks")

	a := upJSON(t, args[:4]...)
	wantReason(t, a, exitNotApplied, "needs-yes")
	if p := a.Plan; p.Isolation != upGVisorIsolation("") || !strings.Contains(p.Isolation, "no internet access") ||
		!strings.HasPrefix(p.Internet, "off.") || !strings.Contains(strings.Join(p.Creates, "\n"), "inet differently_sandboxes") {
		t.Errorf("plan %+v", p)
	}

	// Every way the stack can fail to start says what to do, and none of them
	// leaves a setup of plain containers.
	for _, c := range []struct{ broken, service, log, code, says string }{
		{"Error response from daemon: unknown or invalid runtime name: runsc\n", "", "", "gvisor-missing", "step 1"},
		{"cannot create network: networks have same bridge name\n", "", "", "stack-exists", "another gVisor stack"},
		{"dependency failed\n", "sandbox-firewall", "/tmp/rules:3:1-9: Error: Operation not supported\ntable inet x\n^^^^^\n", "network-not-blocked", "Operation not supported"},
		{"dependency failed\n", "sandbox-check", "172.17.0.1:22 is not blocked\n", "sandbox-check-failed", "172.17.0.1:22 is not blocked"},
		{"unhealthy\n", "server", `opensandbox config.isolation must be microvm or container, not "gvisor"` + "\n", "server-too-old", "0.1.0-rc.12"},
		{"pull failed\n", "sandbox-check", "under gVisor, and blocked from the host\n", "stack-not-started", "if-something-fails"},
	} {
		put("broken", c.broken)
		if c.service != "" {
			put("log-"+c.service, c.log)
		}
		a := upJSON(t, args...)
		if r := wantReason(t, a, exitFailed, c.code); !strings.Contains(r.Text, c.says) {
			t.Errorf("%s: %q does not say %q", c.code, r.Text, c.says)
		}
		if n := strings.Count(upFiles(t)[upEnvFile], "COMPOSE_PROFILES=gvisor\n"); n != 1 || a.FirstSandbox != nil {
			t.Errorf("%s: .env turns gVisor on %d times, first sandbox %+v", c.code, n, a.FirstSandbox)
		}
		remove("log-" + c.service)
	}
	remove("broken")

	// The pool behind the real server. It counts what is created.
	backend := fake.New(fake.Options{Features: []string{adapter.FeatureExec, adapter.FeatureExecStream},
		ExecFunc: func(api.ExecRequest) api.ExecResult { return api.ExecResult{Stdout: "hello\n"} }})
	var gvisor atomic.Bool
	created := atomic.Int32{}
	plain := adapterhttp.Handler(backend, "")
	proud := adapterhttp.Handler(gvisorPool{backend}, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/adapter/v1/instances" {
			created.Add(1)
		}
		if gvisor.Load() {
			proud.ServeHTTP(w, r)
		} else {
			plain.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	put("config.yaml", "dev: true\nstore: {driver: file}\npools:\n  - name: opensandbox\n    adapter: remote\n    trust: private\n    config: {endpoint: \""+srv.URL+"\", dns: \"9.9.9.9\"}\n")

	// A healthy pool that does not offer gVisor gets no sandbox.
	upPoolWait = time.Second
	if r := wantReason(t, upJSON(t), exitFailed, "pool-not-healthy"); !strings.Contains(r.Text, adapter.FeatureGVisor) || strings.Contains(r.Text, "provider") {
		t.Errorf("%q", r.Text)
	}
	upJSON(t, "stop")
	if n := created.Load(); n != 0 {
		t.Fatalf("%d sandboxes on a pool of plain containers", n)
	}

	gvisor.Store(true)
	upPoolWait = wasWait
	a = upJSON(t, "--code", "untrusted")
	if !a.OK || a.FirstSandbox == nil || a.FirstSandbox.Output != "hello" || created.Load() != 1 {
		t.Fatalf("%+v, %d created", a, created.Load())
	}
	// What the running server says, not .env, decides what up tells.
	if a.Isolation != upGVisorIsolation("9.9.9.9") || strings.Contains(a.Isolation, "commands in another") {
		t.Errorf("isolation %q", a.Isolation)
	}
	if out, _, err := runCLI(t, "", "up", "status"); err != nil || !strings.Contains(out, "gVisor") || strings.Contains(out, "commands in another") {
		t.Errorf("status: %v\n%s", err, out)
	}

	// Without the profile the next start would use plain containers.
	env := upFiles(t)[upEnvFile]
	envFile := theUpDir().path(upEnvFile)
	if err := os.WriteFile(envFile, []byte(strings.Replace(env, "COMPOSE_PROFILES=gvisor\n", "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	upJSON(t, "stop")
	starts := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return strings.Count(string(b), " up --detach")
	}
	before := starts()
	wantReason(t, upJSON(t), exitFailed, "isolation-changed")
	if starts() != before {
		t.Error("a stack without gVisor was started")
	}

	a = upJSON(t, "stop", "--delete-data", "--yes")
	if r := wantReason(t, a, exitOK, "network-rules-kept"); !strings.Contains(r.Text, "sudo nft delete table inet differently_sandboxes; sudo nft delete table bridge differently_sandboxes") {
		t.Errorf("%q", r.Text)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if !strings.Contains(string(calls), "--profile gvisor down --volumes") {
		t.Error("the firewall's container could stay behind")
	}
}

// gvisorPool is a pool that says it runs gVisor.
type gvisorPool struct{ *fake.Adapter }

func (p gvisorPool) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	c, err := p.Adapter.Capabilities(ctx)
	c.Features = append(slices.Clone(c.Features), adapter.FeatureGVisor)
	return c, err
}

func TestServerKnowsGVisor(t *testing.T) {
	for tag, want := range map[string]bool{"0.1.0-rc.12": false, "0.1.0-rc.9": false, "0.1.0-alpha.9": false, "0.1.0-rc.13": true, "0.1.0": true, "0.2.0-rc.1": true, "dev": true} {
		if got := serverKnowsGVisor(tag); got != want {
			t.Errorf("%s: %v", tag, got)
		}
	}
	t.Setenv("DIFFERENTLY_IMAGE", "")
	t.Setenv("DIFFERENTLY_VERSION", "v9.9.9")
	if _, version := upServerImage(); !semver.IsValid("v"+version) || version == "9.9.9" || !serverKnowsGVisor(version) {
		t.Errorf("the Compose file's server version is %q, and gVisor needs a newer one than %s", version, upLastServerWithoutGVisor)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for v, want := range map[string]bool{"v2.23.1": true, "2.23.0": false, "2.23": false, "2.40.3-desktop.1": true, "5.1.3": true, "1.29.2": false, "dev": true} {
		if got := versionAtLeast(v, 2, 23, 1); got != want {
			t.Errorf("%s: %v", v, got)
		}
	}
}
