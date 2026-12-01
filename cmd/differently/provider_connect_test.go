package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
	"github.com/spf13/cobra"
)

func TestProviderConnectStdinResumesAfterRegistrationFailure(t *testing.T) {
	const key = "private-fixture-value"
	const name = "daytona-key"
	var puts, registrations int
	var created bool
	write := func(w http.ResponseWriter, value any) {
		t.Helper()
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Error(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/admin/pools/daytona":
			if !created {
				w.WriteHeader(http.StatusNotFound)
				write(w, api.ErrorEnvelope{Error: api.Errorf(api.CodeNotFound, "pool missing")})
				return
			}
			write(w, api.Pool{Name: "daytona", Adapter: "daytona", Trust: api.TrustExternal, CredentialRef: "secret:" + name, Health: &api.PoolHealth{Status: "healthy"}, Capabilities: []string{"exec"}})
		case "GET /v1/admin/secrets":
			var items []api.Secret
			if puts > 0 {
				items = append(items, api.Secret{Name: name})
			}
			write(w, api.List[api.Secret]{Items: items})
		case "POST /v1/admin/secrets/" + name:
			puts++
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["value"] != key {
				t.Error("secret endpoint did not receive the expected credential")
			}
			write(w, api.Secret{Name: name})
		case "POST /v1/admin/pools":
			registrations++
			var body connectPool
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Enabled || body.Trust != api.TrustExternal || body.Adapter != "daytona" || body.Credentials["secret"] != name {
				t.Error("pool endpoint did not receive the expected disabled, reference-only configuration")
			}
			if registrations == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			created = true
			write(w, api.Pool{Name: "daytona"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("DIFFERENTLY_URL", srv.URL)
	t.Setenv("DIFFERENTLY_API_KEY", "test-operator")
	run := func(input string, args ...string) (string, error) {
		t.Helper()
		var output bytes.Buffer
		root := newRoot()
		root.SetIn(strings.NewReader(input))
		root.SetOut(&output)
		root.SetErr(&output)
		root.SetArgs(args)
		err := root.Execute()
		if strings.Contains(output.String(), key) || (err != nil && strings.Contains(err.Error(), key)) {
			t.Fatal("provider key leaked")
		}
		return output.String(), err
	}
	_, err := run("", "setup", "connect", "daytona", "--non-interactive")
	if err == nil || !strings.Contains(err.Error(), "non-interactive setup requires") {
		t.Fatalf("missing credential error = %v", err)
	}
	_, err = run(key+"\n", "admin", "pool", "connect", "daytona", "--api-key-stdin")
	if err == nil || !strings.Contains(err.Error(), "--secret "+name) {
		t.Fatalf("registration failure did not provide recovery: %v", err)
	}
	out, err := run("", "setup", "connect", "daytona", "--secret", name, "--output", "yaml")
	for _, want := range []string{"enabled: false", "secret: " + name, "adapter: daytona"} {
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("resume output missing %q: %s, %v", want, out, err)
		}
	}
	if _, err := run("", "admin", "pool", "connect", "daytona", "--secret", name); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct{ input, want string }{
		{"", "provider API key is empty"},
		{"different-fixture-key", "--secret " + name},
	} {
		out, err := run(scenario.input, "setup", "connect", "daytona", "--non-interactive", "--api-key-stdin")
		if err == nil || !strings.Contains(err.Error(), scenario.want) || strings.Contains(out, "is healthy") || strings.Contains(out+err.Error(), "different-fixture-key") {
			t.Fatalf("existing pool did not reject stdin safely: %q, %v", out, err)
		}
	}

	if puts != 1 || registrations != 2 {
		t.Fatalf("put count %d; registration count %d", puts, registrations)
	}
}

func TestFreestyleConnectBrowserSelectionAndRecovery(t *testing.T) {
	for _, scenario := range []string{"browser canceled", "confirmation canceled", "existing provider key", "success"} {
		t.Run(scenario, func(t *testing.T) {
			var calls []string
			var session, minted bool
			keyName := "differently-" + connectDigest("https://example.test\x00pool")
			run := func(_ context.Context, visible io.Writer, args ...string) ([]byte, error) {
				calls = append(calls, strings.Join(args, " "))
				if visible != nil && args[0] != "login" {
					t.Fatal("non-login subprocess has visible output")
				}
				switch args[0] {
				case "--version":
					return []byte(freestyleVersion), nil
				case "team":
					if !session {
						return nil, errors.New("session expired")
					}
					return []byte(`{"teams":[{"teamId":"one"},{"teamId":"two","name":"Second","accountId":"acct-two"}]}`), nil
				case "login":
					// A canceled re-login must never fall back to an old
					// session that became available while the browser was open.
					session = true
					if scenario == "browser canceled" {
						return nil, errors.New("browser closed")
					}
					return []byte(`{}`), nil
				case "whoami":
					if !slices.Equal(args, []string{"whoami", "--team", "two", "--output", "json"}) {
						t.Fatal("whoami used wrong team")
					}
					return []byte(`{"credentialSource":"login","user":{"email":"test@example.test"},"team":{"teamId":"two"}}`), nil
				case "tokens":
					if !slices.Contains(args, "two") {
						t.Fatal("token operation used wrong team")
					}
					if args[1] == "create" {
						if args[2] != keyName || args[len(args)-1] != "json" {
							t.Fatal("key creation did not use the deterministic name and private JSON contract")
						}
						minted = true
						return []byte(`{"token":"keyid-privatefixture"}`), nil
					}
					if minted || scenario == "existing provider key" {
						return []byte(`{"tokens":[{"keyId":"keyid","name":"` + keyName + `"}]}`), nil
					}
					return []byte(`{"tokens":[]}`), nil
				default:
					t.Fatalf("unexpected CLI invocation %q", args)
					return nil, nil
				}
			}
			var out bytes.Buffer
			input := "y\n2\ny\n"
			if scenario == "confirmation canceled" {
				input = "y\n2\nn\n"
			}
			key, hint, err := connectFreestyle(context.Background(), connectPrompt{bufio.NewReader(strings.NewReader(input)), &out}, run, "https://example.test", "pool", "pool-key", false)
			if scenario == "success" {
				if err != nil || key != "keyid-privatefixture" || !strings.Contains(hint, "keyid") {
					t.Fatalf("key capture or recovery failed: %v", err)
				}
			} else if err == nil || minted {
				t.Fatalf("expected no mint, got error %v and calls %v", err, calls)
			}
			if scenario == "browser canceled" && len(calls) != 3 {
				t.Fatalf("canceled login used the old session: %v", calls)
			}
			if strings.Contains(out.String()+hint, "privatefixture") || (err != nil && strings.Contains(err.Error(), "privatefixture")) {
				t.Fatal("provider key leaked")
			}
		})
	}
}

func TestFreestyleConnectIsolatesNPMAndProviderEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell fixture")
	}
	dir := t.TempDir()
	fakeNPX := `#!/bin/sh
test "$npm_config_registry" = "https://registry.npmjs.org" || exit 1
test "$npm_config_userconfig" != "$npm_config_globalconfig" || exit 2
test "$FREESTYLE_DASHBOARD" = "https://dash.freestyle.sh" || exit 3
test -z "$FREESTYLE_API_KEY$DIFFERENTLY_API_KEY" || exit 4
test "$*" = "--yes --ignore-scripts --package=freestyle@` + freestyleVersion + ` -- freestyle --version" || exit 5
printf '%s\n' "` + freestyleVersion + `"
`
	if err := os.WriteFile(filepath.Join(dir, "npx"), []byte(fakeNPX), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FREESTYLE_API_KEY", "provider-fixture")
	t.Setenv("DIFFERENTLY_API_KEY", "operator-fixture")
	run, cleanup, err := newFreestyleCommand()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	version, err := run(context.Background(), nil, "--version")
	if err != nil || strings.TrimSpace(string(version)) != freestyleVersion {
		t.Fatalf("pinned CLI environment check failed: %v", err)
	}
}

func TestProviderConnectFreshLoginRejectsExistingCredential(t *testing.T) {
	for _, poolExists := range []bool{false, true} {
		t.Run(fmt.Sprintf("pool-exists=%t", poolExists), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/admin/pools/freestyle":
					if poolExists {
						_ = json.NewEncoder(w).Encode(api.Pool{Name: "freestyle", Adapter: "freestyle", Trust: api.TrustExternal, CredentialRef: "secret:freestyle-key", Health: &api.PoolHealth{Status: "healthy"}, Capabilities: []string{"exec"}})
						return
					}
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(api.ErrorEnvelope{Error: api.Errorf(api.CodeNotFound, "pool missing")})
				case "GET /v1/admin/secrets":
					_ = json.NewEncoder(w).Encode(api.List[api.Secret]{Items: []api.Secret{{Name: "freestyle-key"}}})
				default:
					t.Errorf("fresh login with an existing credential made unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()

			cmd := &cobra.Command{}
			cmd.SetIn(strings.NewReader(""))
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := runProviderConnect(context.Background(), cmd, client.New(srv.URL, "fixture-operator"), connectOptions{provider: "freestyle", freestyleLogin: true}, true, nil)
			if err == nil || !strings.Contains(err.Error(), "choose another --name") {
				t.Fatalf("fresh login with existing credential: %v", err)
			}
		})
	}
}

type notifyPromptWriter chan struct{}

func (w notifyPromptWriter) Write(b []byte) (int, error) {
	select {
	case w <- struct{}{}:
	default:
	}
	return len(b), nil
}

func TestProviderConnectCancelsWhilePromptIsBlocked(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	prompt := make(notifyPromptWriter, 1)
	cmd := &cobra.Command{}
	cmd.SetIn(in)
	cmd.SetErr(prompt)
	done := make(chan error, 1)
	go func() {
		done <- runProviderConnect(ctx, cmd, client.New("http://127.0.0.1", ""), connectOptions{}, true, nil)
	}()
	select {
	case <-prompt:
	case <-time.After(3 * time.Second):
		t.Fatal("provider prompt did not open")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled prompt returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("prompt still blocked waiting for a line after cancellation")
	}
}
