// Package install checks install.sh, the script a new user pipes into sh,
// against a release served from this machine: the archive layout and
// checksums.txt format are the ones .github/workflows/release.yml produces.
package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const version = "v9.9.9-test.1"

// What a stand-in CLI can do, oldest first.
const (
	noRun       = iota // a release older than "run"
	hasRun             // "run", with the server started by hand
	startsLocal        // "run" and "console" start a local server themselves
)

// release builds the archive for this machine with two stand-in binaries
// whose CLI behaves like a release at the given level.
func release(t *testing.T, level int) (name string, archive []byte) {
	t.Helper()
	name = fmt.Sprintf("differently_%s_%s_%s", version, runtime.GOOS, runtime.GOARCH)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, bin := range []string{"differently", "differently-server"} {
		body := []byte("#!/bin/sh\necho " + bin + " " + version + "\n")
		switch level {
		case noRun:
			body = append(body, "[ \"$1\" = run ] && exit 1\nexit 0\n"...)
		case startsLocal:
			body = append(body, "[ \"$1\" = console ] && echo 'set DIFFERENTLY_NO_LOCAL_SERVER=1 to skip that'\nexit 0\n"...)
		}
		if err := tw.WriteHeader(&tar.Header{Name: name + "/" + bin, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return name, buf.Bytes()
}

// serve publishes the archive and a checksums.txt holding sum for it.
func serve(t *testing.T, name string, archive []byte, sum string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /"+version+"/"+name+".tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) })
	mux.HandleFunc("GET /"+version+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s  differently_%s_other_arch.tar.gz\n%s  %s.tar.gz\n", strings.Repeat("0", 64), version, sum, name)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func run(t *testing.T, url, dir string, env ...string) (string, error) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("install.sh covers Linux and macOS")
	}
	for _, tool := range []string{"sh", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	cmd := exec.Command("sh", filepath.Join("..", "..", "install.sh"))
	cmd.Env = append(os.Environ(), "DIFFERENTLY_DOWNLOAD_URL="+url, "DIFFERENTLY_INSTALL_DIR="+dir)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestInstallsBothBinariesFromACheckedArchive(t *testing.T) {
	name, archive := release(t, hasRun)
	dir := filepath.Join(t.TempDir(), "bin")
	out, err := run(t, serve(t, name, archive, sum(archive)), dir, "DIFFERENTLY_VERSION="+version)
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	for _, bin := range []string{"differently", "differently-server"} {
		got, err := exec.Command(filepath.Join(dir, bin)).Output()
		if err != nil || strings.TrimSpace(string(got)) != bin+" "+version {
			t.Errorf("%s: output %q, err %v", bin, got, err)
		}
	}
	// The directory is new, so it cannot be on PATH: the script must say so
	// and give the next command.
	for _, want := range []string{"is not on your PATH", "differently-server --dev", "differently run -- echo hello"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A release whose CLI starts its own local server needs no server for the
// first command, so that command comes first and is not sent to another
// terminal. The step after it keeps a server running from the terminal: the
// script names no window.
func TestNextStepNeedsNoServerWhenTheCLIStartsOne(t *testing.T) {
	name, archive := release(t, startsLocal)
	out, err := run(t, serve(t, name, archive, sum(archive)), t.TempDir(), "DIFFERENTLY_VERSION="+version)
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	first, server := strings.Index(out, "differently run -- echo hello"), strings.Index(out, "differently-server --dev")
	if first < 0 || server < first || strings.Contains(out, "another terminal") {
		t.Errorf("the first step must be the command that needs no server:\n%s", out)
	}
	if strings.Contains(out, "differently console") {
		t.Errorf("the next steps send a person at a terminal to a window:\n%s", out)
	}
	if !strings.Contains(out, "no isolation") {
		t.Errorf("output does not say dev mode has no isolation:\n%s", out)
	}
}

// An older release has no "run": the next step shown must be one it has.
func TestNextStepMatchesTheInstalledRelease(t *testing.T) {
	name, archive := release(t, noRun)
	out, err := run(t, serve(t, name, archive, sum(archive)), t.TempDir(), "DIFFERENTLY_VERSION="+version)
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "differently run") || !strings.Contains(out, "differently sandbox create --wait") {
		t.Errorf("the next step names a command this release lacks:\n%s", out)
	}
}

// A version given without the leading v is the same release.
func TestAcceptsAVersionWithoutThePrefix(t *testing.T) {
	name, archive := release(t, hasRun)
	dir := t.TempDir()
	if out, err := run(t, serve(t, name, archive, sum(archive)), dir, "DIFFERENTLY_VERSION="+strings.TrimPrefix(version, "v")); err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "differently")); err != nil {
		t.Error(err)
	}
}

// An archive that does not match checksums.txt is never installed.
func TestRefusesAnArchiveThatFailsItsChecksum(t *testing.T) {
	name, archive := release(t, hasRun)
	dir := t.TempDir()
	out, err := run(t, serve(t, name, archive, strings.Repeat("a", 64)), dir, "DIFFERENTLY_VERSION="+version)
	if err == nil || !strings.Contains(out, "checksum mismatch") {
		t.Fatalf("want a checksum failure, got err %v\n%s", err, out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%d files were installed from an unverified archive", len(entries))
	}
}

func TestRejectsAVersionThatIsNotARelease(t *testing.T) {
	for _, bad := range []string{"latest", "v1/../../x", "v1 2"} {
		out, err := run(t, "http://127.0.0.1:1", t.TempDir(), "DIFFERENTLY_VERSION="+bad)
		if err == nil || !strings.Contains(out, "is not a release version") {
			t.Errorf("version %q: err %v\n%s", bad, err, out)
		}
	}
}

// A missing archive is reported with its address, and nothing is installed.
func TestReportsAReleaseThatDoesNotExist(t *testing.T) {
	name, archive := release(t, hasRun)
	dir := t.TempDir()
	out, err := run(t, serve(t, name, archive, sum(archive)), dir, "DIFFERENTLY_VERSION=v0.0.0")
	if err == nil || !strings.Contains(out, "could not download") {
		t.Fatalf("want a download failure, got err %v\n%s", err, out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%d files were installed", len(entries))
	}
}

// listing is what GitHub's release list returns, cut down to the fields the
// script reads, in the order given. The API prints one field to a line.
func listing(tags ...string) string {
	var b strings.Builder
	b.WriteString("[\n")
	for i, tag := range tags {
		fmt.Fprintf(&b, "  {\n    \"html_url\": \"https://github.com/different-ai/differently/releases/tag/%s\",\n    \"tag_name\": \"%s\",\n    \"name\": \"%s\",\n    \"prerelease\": true,\n    \"assets\": [\n      {\n        \"name\": \"checksums.txt\"\n      }\n    ]\n  }", tag, tag, tag)
		if i < len(tags)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("]\n")
	return b.String()
}

// feed is the releases feed for the same tags, one link to a line.
func feed(tags ...string) string {
	var b strings.Builder
	b.WriteString("<feed>\n")
	for _, tag := range tags {
		fmt.Fprintf(&b, "  <entry>\n    <link rel=\"alternate\" type=\"text/html\" href=\"https://github.com/different-ai/differently/releases/tag/%s\"/>\n    <title>%s</title>\n  </entry>\n", tag, tag)
	}
	b.WriteString("</feed>\n")
	return b.String()
}

// newest runs the script with no version named. A stand-in curl answers the
// release list with api and the releases feed with atom, an empty one
// meaning that address does not answer, and passes every other request to
// the real curl. The download then fails, since no such release is served,
// and the line before it says which version the script chose.
func newest(t *testing.T, api, atom string) string {
	t.Helper()
	real, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("curl is not installed")
	}
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	apiFile, atomFile := "", ""
	if api != "" {
		apiFile = write("releases.json", api)
	}
	if atom != "" {
		atomFile = write("releases.atom", atom)
	}
	write("curl", `#!/bin/sh
for a in "$@"; do url=$a; done
case "$url" in
  https://api.github.com/*) [ -n "$FAKE_API" ] || exit 22; cat "$FAKE_API"; exit 0 ;;
  https://github.com/*/releases.atom) [ -n "$FAKE_FEED" ] || exit 22; cat "$FAKE_FEED"; exit 0 ;;
esac
exec "$REAL_CURL" "$@"
`)
	name, archive := release(t, hasRun)
	out, _ := run(t, serve(t, name, archive, sum(archive)), filepath.Join(dir, "bin"),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"REAL_CURL="+real, "FAKE_API="+apiFile, "FAKE_FEED="+atomFile, "DIFFERENTLY_VERSION=")
	return out
}

// GitHub lists the releases of one day by name, so rc.9 came before rc.10
// and the script, which took the first one listed, installed rc.9.
func TestInstallsTheHighestVersionNotTheFirstListed(t *testing.T) {
	for _, c := range []struct {
		name string
		tags []string
		want string
	}{
		{"the order GitHub gave on the day of rc.9 and rc.10", []string{"v0.1.0-rc.9", "v0.1.0-rc.10", "v0.1.0-rc.8"}, "v0.1.0-rc.10"},
		{"a release is above its own candidates", []string{"v0.1.0-rc.10", "v0.1.0", "v0.1.0-rc.9"}, "v0.1.0"},
		{"the next version's candidate is above a release", []string{"v0.1.0", "v0.1.1-rc.1"}, "v0.1.1-rc.1"},
		{"a candidate is above an alpha", []string{"v0.2.0-alpha.9", "v0.2.0-rc.1"}, "v0.2.0-rc.1"},
		{"numbers compare as numbers", []string{"v0.9.0", "v0.10.0", "v0.2.0"}, "v0.10.0"},
		{"a tag that is no version is skipped", []string{"nightly", "update-feed", "v0.1.0-rc.2"}, "v0.1.0-rc.2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := newest(t, listing(c.tags...), "")
			if !strings.Contains(out, "Downloading Differently "+c.want+" for ") {
				t.Errorf("want %s chosen from %v:\n%s", c.want, c.tags, out)
			}
		})
	}
}

func TestReadsAReleaseListPrintedOnOneLine(t *testing.T) {
	api := strings.NewReplacer("\n", "", "  ", "").Replace(listing("v0.1.0-rc.9", "v0.1.0-rc.10"))
	out := newest(t, api, "")
	if !strings.Contains(out, "Downloading Differently v0.1.0-rc.10 for ") {
		t.Errorf("want v0.1.0-rc.10 from a list on one line:\n%s", out)
	}
}

func TestReadsTheFeedWhenTheReleaseListDoesNotAnswer(t *testing.T) {
	out := newest(t, "", feed("v0.1.0-rc.9", "v0.1.0-rc.10", "v0.1.0-rc.8"))
	if !strings.Contains(out, "Downloading Differently v0.1.0-rc.10 for ") {
		t.Errorf("want v0.1.0-rc.10 from the feed:\n%s", out)
	}
}

func TestSaysHowToNameAVersionWhenNoListAnswers(t *testing.T) {
	for _, c := range []struct{ name, api, atom string }{
		{"neither answers", "", ""},
		{"neither lists a version", listing("nightly"), feed("nightly")},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := newest(t, c.api, c.atom)
			if !strings.Contains(out, "could not find the newest release") || !strings.Contains(out, "DIFFERENTLY_VERSION=") {
				t.Errorf("want the script to ask for DIFFERENTLY_VERSION:\n%s", out)
			}
			if strings.Contains(out, "Downloading") {
				t.Errorf("nothing should be downloaded:\n%s", out)
			}
		})
	}
}
