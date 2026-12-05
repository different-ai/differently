package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A sign-in the console starts is followed to its end: while the CLI waits
// the page gets the provider's sign-in address and nothing else it printed,
// and when the CLI fails the page gets its last line, never the address.
func TestCloudSignInIsFollowed(t *testing.T) {
	release := make(chan error)
	old := startCloudLogin
	t.Cleanup(func() { startCloudLogin = old })
	var started []string
	startCloudLogin = func(_ context.Context, tool string, args []string, out io.Writer) (func() error, error) {
		started = append(started, tool+" "+strings.Join(args, " "))
		fmt.Fprint(out, "Your browser has been opened to visit:\n\n    https://accounts.google.com/o/oauth2/auth?response_type=code&state=abc\n\nSee https://example.com/elsewhere for help\n")
		return func() error {
			err := <-release
			if err != nil {
				fmt.Fprint(out, "ERROR: (gcloud.auth.login) There was a problem with web authentication.")
			}
			return err
		}, nil
	}
	a := &localConsole{}
	mux := http.NewServeMux()
	a.installRoutes(mux)
	call := func(method, path string) (int, cloudLogin) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
		var login cloudLogin
		_ = json.Unmarshal(rec.Body.Bytes(), &login)
		return rec.Code, login
	}
	if _, login := call("GET", "/local/install/login/gcp"); login.Status != "none" {
		t.Fatalf("before any sign-in: %+v", login)
	}
	if code, _ := call("POST", "/local/install/login/gcp"); code != http.StatusOK {
		t.Fatalf("start: %d", code)
	}
	// A second click while the window waits starts nothing new.
	if code, _ := call("POST", "/local/install/login/gcp"); code != http.StatusOK || len(started) != 1 {
		t.Fatalf("second click: %d, started %v", code, started)
	}
	if started[0] != "gcloud auth login --force --quiet" {
		t.Errorf("ran %q", started[0])
	}
	_, login := call("GET", "/local/install/login/gcp")
	if login.Status != "running" || login.Address != "https://accounts.google.com/o/oauth2/auth?response_type=code&state=abc" {
		t.Fatalf("while waiting: %+v", login)
	}
	release <- errors.New("exit status 1")
	login = waitLogin(t, call)
	if login.Status != "failed" || login.Address != "" || !strings.Contains(login.Problem, "problem with web authentication") {
		t.Fatalf("after a failed sign-in: %+v", login)
	}
	// Again, and this time the person finishes in the browser.
	call("POST", "/local/install/login/gcp")
	release <- nil
	if login = waitLogin(t, call); login.Status != "done" || login.Problem != "" {
		t.Fatalf("after signing in: %+v", login)
	}
	// AWS needs a profile set up in a terminal: a normal run does not start it.
	if code, _ := call("POST", "/local/install/login/aws"); code != http.StatusNotFound || len(started) != 2 {
		t.Errorf("AWS sign-in in a normal run: %d, started %v", code, started)
	}
}

func waitLogin(t *testing.T, call func(string, string) (int, cloudLogin)) cloudLogin {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, login := call("GET", "/local/install/login/gcp")
		if login.Status != "running" || time.Now().After(deadline) {
			return login
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSignedOutIsASignInToDo(t *testing.T) {
	for msg, want := range map[string]bool{
		"ERROR: Please run 'az login' to setup account.":                                            true,
		"Unable to locate credentials. You can configure credentials by running \"aws configure\".": true,
		"Error when retrieving token from sso: Token has expired and refresh failed":                true,
		"Could not connect to the endpoint URL":                                                     false,
		"no answer in 10s":                                                                          false,
	} {
		if got := signedOut(errors.New(msg)); got != want {
			t.Errorf("signedOut(%q) = %v", msg, got)
		}
	}
}
