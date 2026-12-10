package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func quickRetries(t *testing.T) *bytes.Buffer {
	t.Helper()
	oldWaits, oldProgress, oldRun, oldExec := transientWaits, stackProgress, toolRun, runInstallCommand
	t.Cleanup(func() {
		transientWaits, stackProgress, toolRun, runInstallCommand = oldWaits, oldProgress, oldRun, oldExec
	})
	transientWaits = []time.Duration{0, 0}
	var said bytes.Buffer
	stackProgress = &said
	return &said
}

func TestRepeatableCommands(t *testing.T) {
	for _, c := range []struct {
		command string
		want    bool
	}{
		{"kubectl --context k --namespace n get secret notes -o json", true},
		{"kubectl --context=k -n n apply -f -", true},
		{"kubectl config view --context k --minify", true},
		{"kubectl --context k rollout status deployment/web --timeout 5m", true},
		{"kubectl --context k auth can-i create secrets", true},
		{"kubectl --context k --namespace n rollout restart deployment/web", false},
		{"kubectl --context k delete secret notes", false},
		{"kubectl --context k patch secret notes --type merge -p {}", false},
		{"kubectl --context k create namespace notes", false},
		{"kubectl --context k exec web -- sh", false},
		{"helm list --kube-context k --namespace n -o json", true},
		{"helm history notes --kube-context k --namespace n --max 1 -o json", true},
		{"helm get values notes --kube-context k -o json", true},
		{"helm upgrade --install notes ./chart --kube-context k", false},
		{"helm rollback notes 3", false},
		{"helm uninstall notes", false},
		{"gcloud container clusters describe x", false},
	} {
		fields := strings.Fields(c.command)
		if got := repeatable(fields[0], fields[1:]); got != c.want {
			t.Errorf("%s: repeatable %v", c.command, got)
		}
	}
}

func TestTransientBreaks(t *testing.T) {
	for text, want := range map[string]string{
		`Error: UPGRADE FAILED: Get "https://10.0.0.1/api": local error: tls: bad record MAC`: "tls: bad record MAC",
		"Unable to connect to the server: net/http: TLS handshake timeout":                    "TLS handshake timeout",
		"read tcp 10.0.0.2:51234->10.0.0.1:443: read: connection reset by peer":               "connection reset by peer",
		"http2: client connection lost":                                                       "http2: client connection lost",
		`Error from server (Forbidden): secrets "notes" is forbidden`:                         "",
		"Error: INSTALLATION FAILED: timed out waiting for the condition":                     "",
		"error: context deadline exceeded":                                                    "",
	} {
		if got := transientBreak(text); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// A step safe to repeat runs again when its connection to the cluster
// broke, and says so; one that is not runs once.
func TestInstallExecRetriesOnlyWhatIsSafeToRepeat(t *testing.T) {
	said := quickRetries(t)
	var ran []string
	fail := 1
	runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		if fail > 0 {
			fail--
			return []byte(`error: Get "https://10.0.0.1/api": local error: tls: bad record MAC`), errors.New("exit status 1")
		}
		return []byte("secret/notes configured"), nil
	}
	if _, err := installExec(t.Context(), "write the Secret notes", []byte(`{"kind":"Secret"}`), "kubectl", "--context", "k", "apply", "-f", "-"); err != nil || len(ran) != 2 {
		t.Fatalf("kubectl apply is run again: %v %v", err, ran)
	}
	if got := said.String(); got != "  kubectl apply: the connection to the cluster broke (tls: bad record MAC); trying again in 0s (attempt 2 of 3)\n" {
		t.Fatalf("it says it tried again: %q", got)
	}

	// Never more than three attempts.
	ran, fail = nil, 10
	if _, err := installExec(t.Context(), "read", nil, "kubectl", "--context", "k", "get", "secret", "notes"); err == nil || len(ran) != 3 {
		t.Fatalf("bounded: %v %v", err, ran)
	}

	// A restart is not safe to repeat: each one rolls the pods again.
	ran, fail = nil, 1
	said.Reset()
	if _, err := installExec(t.Context(), "restart", nil, "kubectl", "--context", "k", "rollout", "restart", "deployment/web"); err == nil || len(ran) != 1 || said.Len() != 0 {
		t.Fatalf("a restart runs once: %v %v %q", err, ran, said.String())
	}

	// Another failure is an answer, not a broken connection.
	ran = nil
	runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		ran = append(ran, name)
		return []byte(`Error from server (Forbidden): secrets "notes" is forbidden`), errors.New("exit status 1")
	}
	if _, err := installExec(t.Context(), "read", nil, "kubectl", "get", "secret", "notes"); err == nil || len(ran) != 1 {
		t.Fatalf("a refusal is not tried again: %v %v", err, ran)
	}
}

// helm upgrade runs again only while Helm has written nothing: no release,
// or a latest revision older than the attempt.
func TestHelmUpgradeRunsAgainOnlyWhenHelmWroteNothing(t *testing.T) {
	quickRetries(t)
	upgrade := []string{"upgrade", "--install", "notes", "/charts/notes", "--kube-context", "k", "--namespace", "n", "--values", "v.yaml"}
	for _, c := range []struct {
		name    string
		history func() (string, error)
		again   bool
	}{
		{"no release yet", func() (string, error) { return "", errors.New("Error: release: not found") }, true},
		{"the revision from before", func() (string, error) {
			return `[{"revision":4,"status":"deployed","updated":"` + time.Now().Add(-time.Hour).Format(time.RFC3339Nano) + `"}]`, nil
		}, true},
		{"a revision Helm started", func() (string, error) {
			return `[{"revision":5,"status":"pending-upgrade","updated":"` + time.Now().Format(time.RFC3339Nano) + `"}]`, nil
		}, false},
		{"a revision written just now", func() (string, error) {
			return `[{"revision":5,"status":"deployed","updated":"` + time.Now().Format(time.RFC3339Nano) + `"}]`, nil
		}, false},
		{"no answer", func() (string, error) { return "", errors.New("Error: Kubernetes cluster unreachable") }, false},
	} {
		var asked []string
		toolRun = func(_ context.Context, name string, args ...string) (string, error) {
			asked = append(asked, name+" "+strings.Join(args, " "))
			return c.history()
		}
		attempts := 0
		runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			attempts++
			if attempts == 1 {
				return []byte("Error: UPGRADE FAILED: local error: tls: bad record MAC"), errors.New("exit status 1")
			}
			return nil, nil
		}
		_, err := installExec(t.Context(), "helm upgrade --install notes", nil, "helm", upgrade...)
		if again := attempts == 2; again != c.again || (err == nil) != c.again {
			t.Errorf("%s: ran %d times, err %v", c.name, attempts, err)
		}
		if len(asked) != 1 || asked[0] != "helm history notes --max 1 -o json --kube-context k --namespace n" {
			t.Errorf("%s: asked %v", c.name, asked)
		}
	}
}

// A read through toolRun is asked again when its connection broke.
func TestExecToolRetriesAReadOfTheCluster(t *testing.T) {
	said := quickRetries(t)
	toolRun = execTool
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	script := "#!/bin/sh\nif [ ! -f " + count + " ]; then : > " + count + "; echo 'Unable to connect to the server: net/http: TLS handshake timeout' >&2; exit 1; fi\necho secret/notes\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	out, err := toolRun(t.Context(), "kubectl", "--context", "k", "get", "secret", "notes", "-o", "name")
	if err != nil || strings.TrimSpace(out) != "secret/notes" || !strings.Contains(said.String(), "kubectl get secret: the connection to the cluster broke (TLS handshake timeout)") {
		t.Fatalf("%q %v %q", out, err, said.String())
	}
}
