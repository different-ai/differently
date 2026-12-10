package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeWaitClock makes wait's sleeps move a clock instead of taking time,
// and runs each between readings.
func fakeWaitClock(t *testing.T, between ...func()) *time.Time {
	t.Helper()
	clock := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	oldNow, oldSleep := timeNow, waitSleep
	t.Cleanup(func() { timeNow, waitSleep = oldNow, oldSleep })
	timeNow = func() time.Time { return clock }
	n := 0
	waitSleep = func(_ context.Context, d time.Duration) error {
		clock = clock.Add(d)
		if n < len(between) {
			between[n]()
		}
		n++
		return nil
	}
	return &clock
}

func waitJSON(t *testing.T, out string) waitAnswer {
	t.Helper()
	var a waitAnswer
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		t.Fatalf("wait -o json printed what is not one JSON object: %v\n%s", err, out)
	}
	return a
}

func TestWaitHealthyBlocksUntilEveryServiceIsReady(t *testing.T) {
	f := newFakeCluster(t, "lab")
	f.release, f.version, f.notReady = map[string]any{}, "1.4.2", true
	fakeWaitClock(t, func() {}, func() { f.notReady = false })
	file := setup(t, stackFile(notesChart(t), evaluation))

	out, errOut, err := runCLI(t, "", "wait", "healthy", "notes", "-f", file, "-o", "json")
	if err != nil {
		t.Fatalf("wait healthy: %v\n%s\n%s", err, out, errOut)
	}
	a := waitJSON(t, out)
	if !a.OK || a.Exit != 0 || a.State != "healthy" || a.Readings != 3 || a.WaitedSeconds != 20 || len(a.Services) != 1 || a.Services[0].Ready != 1 {
		t.Errorf("wait healthy answered %+v", a)
	}
	if a.Where != "kubectl context lab" || a.Version != "1.4.2" {
		t.Errorf("wait healthy does not say where and what it read: %+v", a)
	}
	// One line while it was not healthy, on standard error: the reading
	// did not change between the first two readings.
	if strings.Count(errOut, "waiting until notes is healthy") != 1 || !strings.Contains(errOut, "not healthy: deployment/notes-web (0 of 1 ready)") {
		t.Errorf("progress on standard error:\n%s", errOut)
	}
	if len(a.Next) != 1 || a.Next[0] != "differently status notes -f "+file {
		t.Errorf("next = %v", a.Next)
	}
	checkNextCommands(t, a.Next)

	// In words, the answer is one line on standard output.
	f.notReady = false
	out = mustCLI(t, "wait", "healthy", "notes", "-f", file)
	if out != "notes is healthy, after 0s: healthy: 1 service, all ready\n" {
		t.Errorf("wait healthy said %q", out)
	}
}

func TestWaitHealthyTimesOutWithExit2AndTheLastReading(t *testing.T) {
	f := newFakeCluster(t, "lab")
	f.release, f.version, f.pending = map[string]any{}, "1.4.2", true
	fakeWaitClock(t)
	file := setup(t, stackFile(notesChart(t), evaluation))

	out, errOut, err := runCLI(t, "", "wait", "healthy", "notes", "-f", file, "--timeout", "1m", "--interval", "15s", "-o", "json")
	if err == nil || exitCodeOf(err) != exitTimeout {
		t.Fatalf("a wait that timed out must exit 2, got %v\n%s", err, out)
	}
	a := waitJSON(t, out)
	if a.OK || a.Exit != 2 || a.State != "in-progress" || a.Readings != 5 || a.TimeoutSeconds != 60 {
		t.Errorf("wait healthy answered %+v", a)
	}
	if len(a.Reasons) != 2 || a.Reasons[0].Code != "timeout" || a.Reasons[1].Code != "in-progress" ||
		!strings.Contains(a.Reasons[1].Text, "Helm says the release is pending-upgrade") {
		t.Errorf("reasons = %+v", a.Reasons)
	}
	// The same reading is said again once a minute, not at every reading.
	if n := strings.Count(errOut, "waiting until notes is healthy"); n != 2 {
		t.Errorf("%d progress lines in a minute of readings every 15s:\n%s", n, errOut)
	}
}

func TestWaitVersionHoldsOnceTheReleaseDeployedAtIt(t *testing.T) {
	f := newFakeCluster(t, "lab")
	f.release, f.version = map[string]any{}, "1.4.2"
	fakeWaitClock(t, func() { f.pending = true }, func() { f.pending, f.version = false, "1.5.0" })
	file := setup(t, stackFile(notesChart(t), evaluation))

	out, errOut, err := runCLI(t, "", "wait", "version", "notes", "v1.5.0", "-f", file, "-o", "json")
	if err != nil {
		t.Fatalf("wait version: %v\n%s\n%s", err, out, errOut)
	}
	a := waitJSON(t, out)
	if a.State != "deployed" || a.Version != "1.5.0" || a.Readings != 3 {
		t.Errorf("wait version answered %+v", a)
	}
	for _, want := range []string{"runs 1.4.2, not 1.5.0", "an install or update is in progress"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("progress lacks %q:\n%s", want, errOut)
		}
	}
	checkNextCommands(t, a.Next)

	// An update to that version that failed will not deploy by waiting.
	f.version, f.failed = "1.4.2", "1.5.0"
	out, _, err = runCLI(t, "", "wait", "version", "notes", "1.5.0", "-f", file, "-o", "json")
	if err == nil || exitCodeOf(err) != exitFailed {
		t.Fatalf("a failed release must stop the wait with exit 1: %v", err)
	}
	if a := waitJSON(t, out); a.State != "failed" || a.Readings != 1 || !strings.Contains(a.Text, "the install or update to 1.5.0 failed, and 1.4.2 still runs") {
		t.Errorf("wait version on a failed release answered %+v", a)
	}

	if _, _, err := runCLI(t, "", "wait", "version", "notes", "^1.5.0", "-f", file); err == nil || !strings.Contains(err.Error(), "is a range") {
		t.Errorf("a range must be refused: %v", err)
	}
	if _, _, err := runCLI(t, "", "wait", "version", "nope", "1.5.0", "-f", file); err == nil || !strings.Contains(err.Error(), "has no stack nope") {
		t.Errorf("an unknown stack must be refused before waiting: %v", err)
	}
}

// updateRecord writes the stack's update record into the fake cluster, as
// update keeps it.
func (f *fakeCluster) writeRecord(t *testing.T, st updateStore) {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	cm, _ := json.Marshal(map[string]any{"data": map[string]string{"state.json": string(b)}})
	f.mu.Lock()
	f.objects["ConfigMap notes/notes-updates"] = string(cm)
	f.mu.Unlock()
}

func TestWaitUpdateSaysWhatTheLastUpdateDid(t *testing.T) {
	f := newFakeCluster(t, "lab")
	f.release, f.version, f.pending = map[string]any{}, "1.4.2", true
	var clock *time.Time
	clock = fakeWaitClock(t, func() {
		f.pending, f.version = false, "1.5.0"
		at := *clock
		f.writeRecord(t, updateStore{Checked: &at, Last: &updateResult{At: at, From: "1.4.2", To: "1.5.0", Result: "updated", By: "the updater in the cluster"}})
	})
	file := setup(t, stackFile(notesChart(t), evaluation))

	out, errOut, err := runCLI(t, "", "wait", "update", "notes", "-f", file, "-o", "json")
	if err != nil {
		t.Fatalf("wait update: %v\n%s\n%s", err, out, errOut)
	}
	a := waitJSON(t, out)
	if a.State != "finished" || a.Last == nil || a.Last.To != "1.5.0" || !strings.Contains(a.Text, "last: 1.4.2 → 1.5.0 updated") {
		t.Errorf("wait update answered %+v", a)
	}
	checkNextCommands(t, a.Next)

	// With --since, a record from before it does not count: the wait
	// waits for the updater's next run, which rolls back.
	since := clock.Add(time.Minute)
	clock2 := fakeWaitClock(t, func() {}, func() {
		at := since.Add(10 * time.Second)
		f.writeRecord(t, updateStore{Checked: &at, Held: []string{"1.6.0"}, Last: &updateResult{At: at, From: "1.5.0", To: "1.6.0", Result: "rolled-back", Detail: "deployment/notes-web stopped being ready"}})
	})
	*clock2 = since.Add(-time.Minute)
	out, errOut, err = runCLI(t, "", "wait", "update", "notes", "-f", file, "--since", since.Format(time.RFC3339), "-o", "json")
	if err == nil || exitCodeOf(err) != exitFailed {
		t.Fatalf("a rolled-back update must end the wait with exit 1: %v\n%s", err, out)
	}
	a = waitJSON(t, out)
	if a.State != "rolled-back" || a.Readings != 3 || len(a.Reasons) != 1 || a.Reasons[0].Code != "rolled-back" {
		t.Errorf("wait update --since answered %+v", a)
	}
	if !strings.Contains(errOut, "no update or check is recorded since "+since.Format(time.RFC3339)) {
		t.Errorf("progress does not say it waits for a newer record:\n%s", errOut)
	}
	if len(a.Next) != 1 || a.Next[0] != "differently update --check --stack notes -f "+file {
		t.Errorf("next = %v", a.Next)
	}
	checkNextCommands(t, a.Next)

	// A check that took nothing is an update finished too.
	at := clock2.Add(time.Minute)
	f.writeRecord(t, updateStore{Checked: &at, Next: "1.6.0"})
	out = mustCLI(t, "wait", "update", "notes", "-f", file, "--since", "0s", "-o", "json")
	if a := waitJSON(t, out); a.State != "finished" || !strings.Contains(a.Text, "no update is in progress, and 1.5.0 runs") {
		t.Errorf("wait update after a check answered %+v", a)
	}
}

func TestWaitDurationsAreSaidAsAPersonSetsThem(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "0s", 10 * time.Second: "10s", 90 * time.Second: "1m30s", 15 * time.Minute: "15m",
		time.Hour: "1h", 90 * time.Minute: "1h30m", 1500 * time.Millisecond: "2s",
	} {
		if got := waitDuration(d); got != want {
			t.Errorf("waitDuration(%s) = %s, want %s", d, got, want)
		}
	}
}

func TestWaitSinceTakesATimeOrADurationBeforeNow(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"":                     {},
		"10m":                  now.Add(-10 * time.Minute),
		"2026-12-10T08:00:00Z": now.Add(-time.Hour),
	} {
		if got, err := waitSince(in, now); err != nil || !got.Equal(want) {
			t.Errorf("waitSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := waitSince("yesterday", now); err == nil {
		t.Error("waitSince must refuse what is neither a time nor a duration")
	}
}

func TestWaitAddressWaitsForAValidCertificateAndAnAnswerBelow500(t *testing.T) {
	status := http.StatusServiceUnavailable
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshakes are the point
	srv.StartTLS()
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	fakeWaitClock(t, func() { status = http.StatusOK })

	// This machine does not trust the test server's certificate: a staging
	// or default certificate looks the same.
	out, errOut, err := runCLI(t, "", "wait", "address", srv.URL, "--timeout", "20s", "-o", "json")
	if exitCodeOf(err) != exitTimeout {
		t.Fatalf("an untrusted certificate must keep the wait waiting: %v\n%s", err, out)
	}
	if a := waitJSON(t, out); a.State != "certificate-invalid" || a.Subject != u.Host {
		t.Errorf("wait address on an untrusted certificate answered %+v", a)
	}
	if !strings.Contains(errOut, "not signed by an authority this machine trusts") {
		t.Errorf("progress:\n%s", errOut)
	}

	oldClient := addressClient
	t.Cleanup(func() { addressClient = oldClient })
	addressClient = func() *http.Client { return srv.Client() }
	status = http.StatusServiceUnavailable
	fakeWaitClock(t, func() { status = http.StatusOK })
	out, errOut, err = runCLI(t, "", "wait", "address", srv.URL+"/healthz", "-o", "json")
	if err != nil {
		t.Fatalf("wait address: %v\n%s\n%s", err, out, errOut)
	}
	a := waitJSON(t, out)
	if a.State != "answers" || a.HTTPStatus != 200 || a.Certificate == nil || a.Readings != 2 {
		t.Errorf("wait address answered %+v", a)
	}
	if !strings.Contains(errOut, "answers with HTTP 503") {
		t.Errorf("progress does not say the server answered 503:\n%s", errOut)
	}

	if _, _, err := runCLI(t, "", "wait", "address", "http://notes.acme.com"); err == nil || !strings.Contains(err.Error(), "is not https") {
		t.Errorf("an http address must be refused: %v", err)
	}
	if u, err := waitAddressURL("notes.acme.com"); err != nil || u.String() != "https://notes.acme.com/" {
		t.Errorf("a host name is asked at https://NAME/: %v %v", u, err)
	}
}

func TestAddressProblemsSayWhyInWords(t *testing.T) {
	state, text := addressProblem("notes.acme.com", &url.Error{Op: "Get", URL: "https://notes.acme.com/", Err: &netDNSError})
	if state != "no-answer" || !strings.Contains(text, "notes.acme.com does not resolve yet") {
		t.Errorf("a name that does not resolve: %s %s", state, text)
	}
	if state, _ := addressProblem("notes.acme.com", errors.New("connection refused")); state != "no-answer" {
		t.Errorf("a refused connection: %s", state)
	}
}

// clusterCalls answers kubectl get --raw=/readyz on top of the fake
// cluster: answers says whether the API server is ready.
func clusterCalls(t *testing.T, answers *bool) {
	t.Helper()
	inner := toolRun
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "kubectl" && strings.Contains(strings.Join(args, " "), "get --raw=/readyz") {
			if *answers {
				return "ok", nil
			}
			return "", errors.New("Unable to connect to the server: dial tcp 10.0.0.1:443: i/o timeout")
		}
		return inner(ctx, name, args...)
	}
}

func TestWaitClusterWaitsForTheContextAndTheAPIServer(t *testing.T) {
	f := newFakeCluster(t)
	answers := false
	clusterCalls(t, &answers)
	const context = "differently-prod"
	fakeWaitClock(t, func() { f.contexts = []string{context} }, func() { answers = true })
	file := setup(t, "version: 2\ninstallation: acme\ncluster: {name: differently}\nruntime: {opensandbox: true}\n"+
		"targets:\n  prod: {cloud: aws, account: \"123456789012\", location: eu-west-1}\n")

	out, errOut, err := runCLI(t, "", "wait", "cluster", "prod", "-f", file, "-o", "json")
	if err != nil {
		t.Fatalf("wait cluster: %v\n%s\n%s", err, out, errOut)
	}
	a := waitJSON(t, out)
	if a.State != "answers" || a.Context != context || a.Readings != 3 {
		t.Errorf("wait cluster answered %+v", a)
	}
	for _, want := range []string{"no context differently-prod", "does not answer yet: Unable to connect to the server"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("progress lacks %q:\n%s", want, errOut)
		}
	}
	checkNextCommands(t, a.Next)

	if _, _, err := runCLI(t, "", "wait", "cluster", "staging", "-f", file); err == nil || !strings.Contains(err.Error(), "has no target staging") {
		t.Errorf("an unknown target must be refused: %v", err)
	}
}

func TestWaitClusterFailsAtOnceForATargetWithNoCluster(t *testing.T) {
	f := newFakeCluster(t)
	f.cloud = awsCloud(false)
	fakeWaitClock(t)
	ecs := newFakePlatform("ecs")
	withPlatform(t, ecs)
	file := setup(t, awsStack(notesChart(t), "    runsOn: ecs\n"))
	out, _, err := runCLI(t, "", "wait", "cluster", "prod", "-f", file, "-o", "json")
	if exitCodeOf(err) != exitFailed {
		t.Fatalf("a target with no cluster must fail at once: %v\n%s", err, out)
	}
	if a := waitJSON(t, out); a.State != "no-cluster" || a.Readings != 1 {
		t.Errorf("wait cluster answered %+v", a)
	}
}
