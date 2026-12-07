package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/updates"
)

// packageChart is helm package for a test: the chart at dir as a gzipped
// tar under notes/, at version, with edit changing a file first.
func packageChart(dir, version string, edit ...func(name string, b []byte) []byte) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if rel == "Chart.yaml" {
			b = regexp.MustCompile(`(?m)^version: .*$`).ReplaceAll(b, []byte("version: "+version))
		}
		for _, e := range edit {
			b = e(rel, b)
		}
		if err := tw.WriteHeader(&tar.Header{Name: "notes/" + filepath.ToSlash(rel), Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(b)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// testPublisher is a chart's author for a test: a signing key and the feed
// served at its address.
type testPublisher struct {
	t    *testing.T
	key  ed25519.PrivateKey
	pub  ed25519.PublicKey
	feed updates.Feed
	f    *fakeCluster
	// clock is what timeNow says; a watch moves it on.
	clock time.Time
}

const testFeedAddress = "https://updates.example.com/notes/feed.json"

func newPublisher(t *testing.T, f *fakeCluster, ref string) *testPublisher {
	t.Helper()
	pub, pemKey, err := updates.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := updates.ParsePrivateKey(pemKey)
	p := &testPublisher{t: t, key: priv, pub: pub, f: f, feed: updates.Feed{Feed: updates.Schema, Chart: ref}}
	oldFetch, oldNow, oldEvery, oldSleep := feedFetch, timeNow, watchEvery, watchSleep
	t.Cleanup(func() { feedFetch, timeNow, watchEvery, watchSleep = oldFetch, oldNow, oldEvery, oldSleep })
	feedFetch = func(_ context.Context, address string) ([]byte, error) {
		if address != testFeedAddress {
			t.Fatalf("fetched %s", address)
		}
		return p.signed(), nil
	}
	p.clock = time.Date(2026, 12, 5, 2, 30, 0, 0, time.UTC) // a Saturday, inside the default window
	timeNow = func() time.Time { return p.clock }
	watchSleep = func(context.Context, time.Duration) error { p.clock = p.clock.Add(10 * time.Second); return nil }
	return p
}

// release publishes a version: the example chart packaged at it, or the
// archive given.
func (p *testPublisher) release(version string, archive []byte, more ...func(*updates.Release)) {
	p.t.Helper()
	if archive == nil {
		var err error
		if archive, err = packageChart("../../examples/stacks/notes", version); err != nil {
			p.t.Fatal(err)
		}
	}
	p.f.archives[version] = archive
	r := updates.Release{Version: version, Digest: updates.Digest(archive)}
	for _, m := range more {
		m(&r)
	}
	p.feed.Releases = append(p.feed.Releases, r)
	p.feed.Sequence++
}

func (p *testPublisher) signed() []byte {
	f := p.feed
	f.Expires = timeNow().Add(30 * 24 * time.Hour)
	b, _ := json.Marshal(f)
	env, err := updates.Sign(b, p.key)
	if err != nil {
		p.t.Fatal(err)
	}
	return env
}

func (p *testPublisher) updatesBlock(extra string) string {
	return "    updates:\n      feed: " + testFeedAddress + "\n      keys: [\"" + updates.FormatKey(p.pub) + "\"]\n" + extra
}

func (f *fakeCluster) record(t *testing.T) updateStore {
	t.Helper()
	raw := f.objects["ConfigMap notes/notes-updates"]
	if raw == "" {
		t.Fatal("no update record")
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	_ = json.Unmarshal([]byte(raw), &cm)
	var st updateStore
	if err := json.Unmarshal([]byte(cm.Data["state.json"]), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

const testRef = "oci://registry.example.com/charts/notes"

func rangedStack(version, updatesBlock string) string {
	return "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: " + testRef + "\n    version: \"" + version + "\"\n" + evaluation + updatesBlock
}

func TestUpdateFollowsTheSignedFeed(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      runner: external\n")))

	out := mustCLI(t, "apply", "-f", file)
	if f.version != "1.4.2" || !strings.Contains(out, "^1.4.0 resolves to 1.4.2, the newest it allows, from the signed feed") {
		t.Fatalf("first apply installs the newest in range, %q:\n%s", f.version, out)
	}
	if st := f.record(t); st.Last == nil || st.Last.Result != "applied" || len(st.Asks) == 0 {
		t.Fatalf("apply records what it deployed: %+v", st)
	}

	// A new release: apply keeps what is installed, update takes it.
	p.release("1.5.0", nil)
	p.release("2.0.0", nil)
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatalf("a new release is not a change to the file:\n%s", out)
	}
	if out := mustCLI(t, "update", "-f", file, "--check"); !strings.Contains(out, "would update 1.4.2 → 1.5.0") || !strings.Contains(out, "2.0.0: outside the range ^1.4.0") || f.version != "1.4.2" {
		t.Fatalf("check:\n%s", out)
	}
	out = mustCLI(t, "update", "-f", file)
	if f.version != "1.5.0" || !strings.Contains(out, "updated 1.4.2 → 1.5.0, and it stayed healthy") {
		t.Fatalf("update to %q:\n%s", f.version, out)
	}
	st := f.record(t)
	if st.Last.Result != "updated" || st.Sequence != 3 {
		t.Fatalf("record after the update: %+v", st)
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatalf("after the update the file still matches:\n%s", out)
	}

	// A chart that is not the one signed is never deployed.
	other, _ := packageChart("../../examples/stacks/notes", "1.5.1", func(name string, b []byte) []byte {
		if name == "values.yaml" {
			return append(b, []byte("\n# changed after signing\n")...)
		}
		return b
	})
	p.release("1.5.1", nil)
	f.archives["1.5.1"] = other
	out = mustCLI(t, "update", "-f", file)
	if f.version != "1.5.0" || !strings.Contains(out, "it is not the chart its author signed") {
		t.Fatalf("a tampered chart is refused, at %q:\n%s", f.version, out)
	}

	// An older copy of the feed is refused.
	p.feed.Sequence = 1
	if _, _, err := runCLI(t, "", "update", "-f", file); err == nil {
		t.Fatal("an older feed must fail the update")
	}
}

func TestUpdateDueKeepsToItsWindowAndItsFeed(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      auto: true\n      runner: external\n      window: {days: [sun], start: \"03:00\", hours: 2}\n")))
	mustCLI(t, "apply", "-f", file)
	p.release("1.5.0", nil)

	// Saturday 02:30 is outside a Sunday window.
	out := mustCLI(t, "update", "-f", file, "--due")
	if f.version != "1.4.2" || !strings.Contains(out, "outside its window") || !strings.Contains(out, "next opens at Sun 6 Dec 03:00") {
		t.Fatalf("outside the window:\n%s", out)
	}
	p.clock = time.Date(2026, 12, 6, 3, 15, 0, 0, time.UTC)
	if out := mustCLI(t, "update", "-f", file, "--due"); f.version != "1.5.0" {
		t.Fatalf("inside the window:\n%s", out)
	}
	if st := f.record(t); !strings.Contains(st.Last.By, "external runner") {
		t.Fatalf("by %q", st.Last.By)
	}
	// The cluster's runner leaves a stack the external one updates.
	t.Setenv("DIFFERENTLY_UPDATER", "cluster")
	p.release("1.6.0", nil)
	if out := mustCLI(t, "update", "-f", file, "--due"); f.version != "1.5.0" || !strings.Contains(out, "left to the external runner") {
		t.Fatalf("runner:\n%s", out)
	}
}

func TestUpdateDueNeedsASignedFeed(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "lab")
	oldTags := tagList
	t.Cleanup(func() { tagList = oldTags })
	tagList = func(context.Context, string, string, string) ([]string, error) {
		return []string{"1.4.2", "1.5.0"}, nil
	}
	// A range from the registry's tags, with a person applying.
	file := setup(t, rangedStack("~1.4.0", ""))
	if out := mustCLI(t, "apply", "-f", file); f.version != "1.4.2" || !strings.Contains(out, "from the registry's tags") {
		t.Fatalf("tags:\n%s", out)
	}
	file = setup(t, rangedStack("^1.4.0", "    updates: {auto: true, runner: external}\n"))
	oldNow := timeNow
	t.Cleanup(func() { timeNow = oldNow })
	timeNow = func() time.Time { return time.Date(2026, 12, 5, 2, 30, 0, 0, time.UTC) }
	_, _, err := runCLI(t, "", "update", "-f", file, "--due")
	if err == nil {
		t.Fatal("an unattended update without a feed must fail")
	}
	out, _, _ := runCLI(t, "", "update", "-f", file, "--due")
	if !strings.Contains(out, "needs a signed feed") || f.version != "1.4.2" {
		t.Fatalf("no feed:\n%s", out)
	}
}

func TestAnUpdateThatDoesNotStayHealthy(t *testing.T) {
	needHelm(t)
	for _, c := range []struct {
		name       string
		reversible bool
	}{{"irreversible", false}, {"reversible", true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("DIFFERENTLY_HOME", t.TempDir())
			f := newFakeCluster(t, "lab")
			p := newPublisher(t, f, testRef)
			p.release("1.4.2", nil)
			file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      runner: external\n      watch: 1m\n")))
			mustCLI(t, "apply", "-f", file)
			archive, _ := packageChart("../../examples/stacks/notes", "1.5.0", func(name string, b []byte) []byte {
				if name == "stack.yaml" && c.reversible {
					return bytes.Replace(b, []byte("reversible: false"), []byte("reversible: true"), 1)
				}
				return b
			})
			p.release("1.5.0", archive)
			f.notReady = true
			out, _, err := runCLI(t, "", "update", "-f", file)
			if err == nil {
				t.Fatalf("an unhealthy update must fail:\n%s", out)
			}
			st := f.record(t)
			if len(st.Held) != 1 || st.Held[0] != "1.5.0" {
				t.Fatalf("held %v", st.Held)
			}
			if c.reversible && (f.rollbacks != 1 || st.Last.Result != "rolled-back") {
				t.Fatalf("a reversible chart is rolled back: %d, %+v\n%s", f.rollbacks, st.Last, out)
			}
			if !c.reversible && (f.rollbacks != 0 || !strings.Contains(err.Error()+out, "cannot be undone")) {
				t.Fatalf("an irreversible chart stays: %d\n%s %v", f.rollbacks, out, err)
			}
			f.notReady = false
			if !c.reversible {
				// Left in place: the newer version is what runs.
				if f.version != "1.5.0" {
					t.Fatalf("an irreversible update stays at 1.5.0, not %s", f.version)
				}
				return
			}
			// Rolled back, and a held version is not tried again.
			if f.version != "1.4.2" {
				t.Fatalf("rolled back to %s", f.version)
			}
			if out := mustCLI(t, "update", "-f", file, "--check"); !strings.Contains(out, "last: 1.4.2 → 1.5.0 rolled back") || !strings.Contains(out, "by a person, with differently update") {
				t.Fatalf("the last result in --check:\n%s", out)
			}
			if out := mustCLI(t, "update", "-f", file); !strings.Contains(out, "1.5.0: held") || f.version != "1.4.2" {
				t.Fatalf("held again:\n%s", out)
			}
		})
	}
}

func TestAVersionThatAsksForMoreWaitsForAPerson(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      runner: external\n")))
	mustCLI(t, "apply", "-f", file)
	// 1.5.0 reads a key the person installing supplies: something to decide.
	asks, _ := packageChart("../../examples/stacks/notes", "1.5.0", func(name string, b []byte) []byte {
		switch name {
		case "stack.yaml":
			return regexp.MustCompile(`(?m)^(  keys:\n)`).ReplaceAll(b, []byte("$1    SMTP_PASSWORD: {optional: true}\n"))
		case filepath.Join("templates", "_helpers.tpl"):
			return bytes.Replace(b, []byte(`"ENCRYPTION_KEY" }}`), []byte(`"ENCRYPTION_KEY" "SMTP_PASSWORD" }}`), 1)
		}
		return b
	})
	p.release("1.5.0", asks)
	out := mustCLI(t, "update", "-f", file)
	if f.version != "1.4.2" || !strings.Contains(out, "1.5.0 asks for key SMTP_PASSWORD") {
		t.Fatalf("a new key waits for a person:\n%s", out)
	}
}

func TestTheUpdaterInTheCluster(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", "registry.example.com/differently-updater:test")
	t.Setenv("REGISTRY_TOKEN", "s3cret")
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	block := p.updatesBlock("      auto: true\n      window: {days: [sat, sun], start: \"02:00\", hours: 3, timeZone: Europe/Paris}\n      cluster:\n        serviceAccount: {annotations: {iam.gke.io/gcp-service-account: updater@acme.iam.gserviceaccount.com}}\n")
	t.Setenv("REGISTRY_USER", "robot")
	signIn := "    registry: {username: env:REGISTRY_USER, password: env:REGISTRY_TOKEN}\n"
	file := setup(t, rangedStack("^1.4.0", signIn+block))
	out := mustCLI(t, "apply", "-f", file)
	if !strings.Contains(out, "a CronJob notes-updater runs differently update in the window (Sun and Sat, 02:00 for 3 hours, Europe/Paris)") {
		t.Fatalf("diff says what the updater is:\n%s", out)
	}
	raw := f.objects["CronJob notes/notes-updater"]
	for _, want := range []string{`"schedule":"0 2 * * 0,6"`, `"timeZone":"Europe/Paris"`, `"concurrencyPolicy":"Forbid"`, `"backoffLimit":0`,
		`"image":"registry.example.com/differently-updater:test"`, `"readOnlyRootFilesystem":true`, `"--due"`, `"--in-cluster"`} {
		if !strings.Contains(raw, want) {
			t.Errorf("the CronJob lacks %s:\n%s", want, raw)
		}
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	_ = json.Unmarshal([]byte(f.objects["ConfigMap notes/notes-updater"]), &cm)
	setupFile := cm.Data["differently.yaml"]
	if !strings.Contains(setupFile, "context: in-cluster") || strings.Contains(setupFile, "serviceAccount") || strings.Contains(setupFile, "s3cret") ||
		!strings.Contains(setupFile, "password: file:/var/run/differently/credentials/credential-1") {
		t.Fatalf("the updater's setup file:\n%s", setupFile)
	}
	if s := f.secrets["notes/notes-updater"]; s["credential-0"] != "robot" || s["credential-1"] != "s3cret" {
		t.Fatalf("the updater's Secret holds the referenced credentials: %v", s)
	}
	for _, kind := range []string{"ServiceAccount", "Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding"} {
		found := false
		for _, a := range f.applied {
			found = found || strings.HasPrefix(a, kind+" ")
		}
		if !found {
			t.Errorf("no %s applied: %v", kind, f.applied)
		}
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatalf("applied again, nothing changes:\n%s", out)
	}

	// Turning it off removes it.
	off := strings.Replace(rangedStack("^1.4.0", signIn+block), "auto: true", "auto: false", 1)
	if err := os.WriteFile(file, []byte(off), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := mustCLI(t, "apply", "-f", file); !strings.Contains(out, "updater: removed from the cluster, because updates.auto is off") {
		t.Fatalf("off:\n%s", out)
	}
	if f.objects["CronJob notes/notes-updater"] != "" {
		t.Fatal("the CronJob is still there")
	}
}

func TestTheUpdaterNeedsAFeedAndAnImage(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	f := newFakeCluster(t, "lab")
	oldTags := tagList
	t.Cleanup(func() { tagList = oldTags })
	tagList = func(context.Context, string, string, string) ([]string, error) { return []string{"1.4.2"}, nil }
	file := setup(t, rangedStack("^1.4.0", "    updates: {auto: true}\n"))
	if out, _, _ := runCLI(t, "", "diff", "-f", file); !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "publishes no signed update feed") {
		t.Fatalf("no feed:\n%s", out)
	}
	// A development build has no published image to point the CronJob at.
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	file = setup(t, rangedStack("^1.4.0", p.updatesBlock("      auto: true\n")))
	if out, _, _ := runCLI(t, "", "diff", "-f", file); !strings.Contains(out, "development build") {
		t.Fatalf("no image:\n%s", out)
	}
}

func TestFeedCommands(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "feed-key.pem")
	out := mustCLI(t, "feed", "keygen", "--out", key)
	pub := regexp.MustCompile(`ed25519:[A-Za-z0-9+/=]+`).FindString(out)
	if pub == "" {
		t.Fatalf("keygen prints the key:\n%s", out)
	}
	if fi, err := os.Stat(key); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the private key is readable by its owner only: %v", err)
	}
	if _, _, err := runCLI(t, "", "feed", "keygen", "--out", key); err == nil {
		t.Fatal("an existing key must never be replaced")
	}
	archive, err := packageChart("../../examples/stacks/notes", "1.5.0")
	if err != nil {
		t.Fatal(err)
	}
	tgz := filepath.Join(dir, "notes-1.5.0.tgz")
	if err := os.WriteFile(tgz, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	feed := filepath.Join(dir, "feed.json")
	mustCLI(t, "feed", "add", feed, tgz, "--chart", testRef, "--rollout", "25")
	mustCLI(t, "feed", "yank", feed, "1.5.0")
	mustCLI(t, "feed", "sign", feed, "--key", "file:"+key, "--expires", "7d")
	out = mustCLI(t, "feed", "verify", filepath.Join(dir, "feed.signed.json"), "--key", pub)
	if !strings.Contains(out, "Feed number 2 for "+testRef) || !strings.Contains(out, updates.Digest(archive)) || !strings.Contains(out, "yanked") {
		t.Fatalf("verify:\n%s", out)
	}
	other, _, _ := updates.GenerateKey()
	if _, _, err := runCLI(t, "", "feed", "verify", filepath.Join(dir, "feed.signed.json"), "--key", updates.FormatKey(other)); err == nil {
		t.Fatal("another key must not verify it")
	}
}

func TestUntarChartStaysInside(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "../escape", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("x"))
	tw.Close()
	gz.Close()
	if err := untarChart(buf.Bytes(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("got %v", err)
	}
}
