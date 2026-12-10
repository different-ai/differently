package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// A first run needs nothing but the CLI: when no server is configured and
// none answers on this machine, the console and "differently run" start
// differently-server --dev for as long as they run, listening on loopback
// only. A URL or key from a flag, the environment or a login means the user
// has a server of their own, and nothing is started.

// noLocalServerEnv turns the automatic local server off.
const noLocalServerEnv = "DIFFERENTLY_NO_LOCAL_SERVER"

// localServerWait is how long a started server has to answer.
var localServerWait = 20 * time.Second

// localServer is a differently-server --dev this command started.
type localServer struct {
	cmd  *exec.Cmd
	done chan struct{}
	log  string
}

// wantsLocalServer reports whether this command may start a local server:
// nothing names a server or a key, and the user has not turned it off.
func wantsLocalServer() bool {
	if os.Getenv(noLocalServerEnv) != "" || flagURL != "" || flagKey != "" ||
		os.Getenv("DIFFERENTLY_URL") != "" || os.Getenv("DIFFERENTLY_API_KEY") != "" {
		return false
	}
	f := saved()
	return f.URL == "" && f.APIKey == ""
}

// ensureLocalServer starts a local dev server when wantsLocalServer allows
// it and nothing listens at the default address. It returns nil when it
// started nothing, and says on w what it started and where its log is.
func ensureLocalServer(ctx context.Context, w io.Writer) (*localServer, error) {
	if !wantsLocalServer() {
		return nil, nil
	}
	addr, err := loopbackAddr(defaultURL)
	if err != nil {
		return nil, nil
	}
	if listening(addr) {
		return nil, nil
	}
	bin, err := findServerBinary()
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, ".differently", "dev")
	s, err := startLocalServer(ctx, bin, addr, dir)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(w, "Started a local Differently server at %s. It stops when this command ends.\n", defaultURL)
	fmt.Fprintf(w, "It runs in dev mode. Sandboxes are folders on this machine and commands run as you, with no isolation. Its log is %s\n", s.log)
	return s, nil
}

// loopbackAddr is the host:port of raw, which must be on this machine. A
// name is pinned to 127.0.0.1 so the started server never listens beyond it.
func loopbackAddr(raw string) (string, error) {
	if !isLoopbackURL(raw) {
		return "", errors.New("not a loopback address")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip == nil {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port), nil
}

// listening reports whether anything accepts connections at addr. Something
// that is not a Differently server still counts: the started server could
// not take its port, and the user should see that program's answer.
func listening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// findServerBinary finds differently-server beside this program first, as
// the installer, Homebrew and the release archives put it, then on PATH.
func findServerBinary() (string, error) {
	name := "differently-server"
	if self, err := os.Executable(); err == nil {
		for _, p := range []string{self, resolved(self)} {
			candidate := filepath.Join(filepath.Dir(p), name)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				return candidate, nil
			}
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", errors.New("no server is running and differently-server was not found beside differently or on PATH; " +
		"install both with: curl -fsSL https://different-ai.github.io/differently/install.sh | sh")
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// startLocalServer runs bin --dev on addr with its data in dir, the place the
// CLI reads the dev token from, and waits until it answers and that token
// exists. Its output goes to dir/server.log.
func startLocalServer(ctx context.Context, bin, addr, dir string) (*localServer, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	logPath := filepath.Join(dir, "server.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, "--dev", "--listen", addr)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// Its own process group: Ctrl-C reaches this command, which can then
	// finish (delete a sandbox, close the console) before stopping it.
	cmd.SysProcAttr = detachedProcess()
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, fmt.Errorf("could not start %s: %w", bin, err)
	}
	s := &localServer{cmd: cmd, done: make(chan struct{}), log: logPath}
	go func() {
		cmd.Wait()
		logFile.Close()
		close(s.done)
	}()

	ready := ctx
	var cancel context.CancelFunc
	ready, cancel = context.WithTimeout(ready, localServerWait)
	defer cancel()
	health := "http://" + addr + "/healthz"
	token := filepath.Join(dir, "token")
	for {
		if answers(ready, health) {
			if _, err := os.Stat(token); err == nil {
				return s, nil
			}
		}
		select {
		case <-s.done:
			return nil, fmt.Errorf("the local server stopped while starting:\n%s", tail(logPath, 12))
		case <-ready.Done():
			s.Stop()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("the local server did not answer at %s within %s:\n%s", addr, localServerWait, tail(logPath, 12))
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func answers(ctx context.Context, address string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false
	}
	res, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusOK
}

// tail is the last n lines of the file at path, for an error message.
func tail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "(no log)"
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return "  " + strings.Join(lines, "\n  ")
}

// Stop asks the server to shut down and waits for it, killing it if it has
// not stopped after a few seconds. It is safe to call on nil.
func (s *localServer) Stop() {
	if s == nil {
		return
	}
	select {
	case <-s.done:
		return
	default:
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
}
