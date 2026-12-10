package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/registry"
)

const fakeServerEnv = "DIFFERENTLY_TEST_FAKE_SERVER"

// TestMain lets this test binary stand in for differently-server, and keeps
// every other test from starting a real local server.
func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeServerEnv); mode != "" {
		fakeServer(mode)
		return
	}
	os.Setenv(noLocalServerEnv, "1")
	// CI runs these tests in GitHub Actions, whose run would turn on the
	// guards for a stack's ci (githubRun): a test asks for a run with
	// inGitHubRun instead.
	for _, name := range []string{"GITHUB_ACTIONS", "GITHUB_REPOSITORY", "GITHUB_REF", "GITHUB_BASE_REF", cloudSignInEnv} {
		os.Unsetenv(name)
	}
	// No test reaches a real registry: images resolve to digests made from
	// their names, unless a test points the resolver at a fake registry.
	newImageResolver = func(registry.Credentials) imageResolver { return madeUpImages{} }
	// Nor a real address or resolver: what next tries no address, and a
	// load balancer's host name resolves to nothing, unless a test says so.
	probeAddress = func(context.Context, string) (string, string) {
		return addressNoAnswer, "no answer yet: no test reaches a real address"
	}
	// Installing the ingress reads its load balancer's address once instead
	// of waiting minutes for a cloud, unless a test sets a wait.
	ingressAddressWait, ingressAddressPoll = 0, 0
	trialLookup = func(context.Context, string) ([]netip.Addr, error) {
		return nil, errors.New("no test reaches a real resolver")
	}
	// No test asks a cloud CLI whether it is signed in: a stack's target is
	// taken as signed in, unless a test checks the sign-in itself.
	stackSignIn = func(context.Context, *manifest.Manifest, string) error { return nil }
	os.Exit(m.Run())
}

// fakeServer behaves like differently-server --dev --listen ADDR with its
// data in $HOME/.differently/dev: it writes the token and answers /healthz
// until it gets SIGTERM. In "fail" mode it exits at once, as a server with a
// bad configuration does; in "hang" mode it never answers.
func fakeServer(mode string) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	switch mode {
	case "fail":
		os.Stderr.WriteString("error: the port is not usable\n")
		os.Exit(1)
	case "hang":
		<-stop
		os.Exit(0)
	}
	var addr string
	for i, a := range os.Args {
		if a == "--listen" && i+1 < len(os.Args) {
			addr = os.Args[i+1]
		}
	}
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".differently", "dev")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "token"), []byte("dly_devoperator_fake\n"), 0o600)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		os.Exit(2)
	}
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"status":"ok"}`)) }))
	<-stop
	os.WriteFile(filepath.Join(dir, "stopped"), nil, 0o600)
	os.Exit(0)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// Nothing is started for someone who has a server of their own.
func TestLocalServerOnlyWhenNothingIsConfigured(t *testing.T) {
	isolate(t)
	t.Setenv(noLocalServerEnv, "")
	if !wantsLocalServer() {
		t.Fatal("a fresh install should start a local server")
	}
	for name, set := range map[string]func(){
		"url env":  func() { t.Setenv("DIFFERENTLY_URL", "http://localhost:8080") },
		"key env":  func() { t.Setenv("DIFFERENTLY_API_KEY", "dly_x") },
		"url flag": func() { flagURL = "https://differently.example.com"; t.Cleanup(func() { flagURL = "" }) },
		"key flag": func() { flagKey = "dly_x"; t.Cleanup(func() { flagKey = "" }) },
		"opt out":  func() { t.Setenv(noLocalServerEnv, "1") },
		"login":    func() { save(settings{URL: "https://differently.example.com", APIKey: "dly_x"}) },
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			t.Setenv(noLocalServerEnv, "")
			set()
			if wantsLocalServer() {
				t.Fatalf("%s: a configured server must not start a local one", name)
			}
		})
	}
}

// The started server listens on loopback only, whatever name the URL uses.
func TestLocalServerListensOnLoopback(t *testing.T) {
	for raw, want := range map[string]string{
		"http://localhost:8080":    "127.0.0.1:8080",
		"http://127.0.0.1:9000":    "127.0.0.1:9000",
		"http://[::1]:8080":        "[::1]:8080",
		"http://app.localhost":     "127.0.0.1:80",
		"https://example.com:8080": "",
		"http://localhost.example": "",
	} {
		got, err := loopbackAddr(raw)
		if want == "" {
			if err == nil {
				t.Errorf("%s: a remote address must not get a local server (got %s)", raw, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %s", raw, got, err, want)
		}
	}
}

func TestLocalServerStartsAnswersAndStops(t *testing.T) {
	isolate(t)
	t.Setenv(fakeServerEnv, "serve")
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".differently", "dev")
	addr := freeAddr(t)
	s, err := startLocalServer(context.Background(), os.Args[0], addr, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !listening(addr) {
		t.Fatal("the server should be listening once started")
	}
	if got := load(); got.APIKey != "dly_devoperator_fake" || got.Project != "prj_default" {
		t.Fatalf("the CLI should use the started server's token, got %+v", got)
	}
	s.Stop()
	if _, err := os.Stat(filepath.Join(dir, "stopped")); err != nil {
		t.Fatal("Stop should shut the server down cleanly, not kill it")
	}
	if listening(addr) {
		t.Fatal("the server should be gone after Stop")
	}
	var none *localServer
	none.Stop()
}

func TestLocalServerThatCannotStartSaysWhy(t *testing.T) {
	isolate(t)
	t.Setenv(fakeServerEnv, "fail")
	home, _ := os.UserHomeDir()
	_, err := startLocalServer(context.Background(), os.Args[0], freeAddr(t), filepath.Join(home, ".differently", "dev"))
	if err == nil || !strings.Contains(err.Error(), "the port is not usable") {
		t.Fatalf("the error should carry the server's own message, got %v", err)
	}
}

func TestLocalServerGivesUpWhenItNeverAnswers(t *testing.T) {
	isolate(t)
	t.Setenv(fakeServerEnv, "hang")
	defer func(d time.Duration) { localServerWait = d }(localServerWait)
	localServerWait = 400 * time.Millisecond
	home, _ := os.UserHomeDir()
	_, err := startLocalServer(context.Background(), os.Args[0], freeAddr(t), filepath.Join(home, ".differently", "dev"))
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("a server that never answers should be stopped and reported, got %v", err)
	}
}

func TestServerBinaryFoundOnPath(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "differently-server")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	got, err := findServerBinary()
	if err != nil || got != bin {
		t.Fatalf("got %q, %v; want %s", got, err, bin)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := findServerBinary(); err == nil || !strings.Contains(err.Error(), "install.sh") {
		t.Fatalf("a missing server should say how to install it, got %v", err)
	}
}
