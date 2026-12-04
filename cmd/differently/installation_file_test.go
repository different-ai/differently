package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/manifest"
)

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.EvalSymlinks(filepath.Dir(path))
	return filepath.Join(dir, filepath.Base(path))
}

// realDir is dir with symlinks resolved (macOS's temp folder is one).
func realDir(t *testing.T, dir string) string {
	t.Helper()
	os.MkdirAll(dir, 0o755)
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func resolvedInstallation(t *testing.T) installation {
	t.Helper()
	p, err := resolveInstallation()
	if err != nil {
		t.Fatal(err)
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p.File)); err == nil {
		p.File = filepath.Join(dir, filepath.Base(p.File))
	}
	return p
}

func TestSetupFileResolutionOrder(t *testing.T) {
	isolate(t)
	t.Cleanup(func() { flagSetupFile = "" })
	root := realDir(t, t.TempDir())
	named := writeFile(t, filepath.Join(root, "named", "differently.yaml"), "pools: []\n")
	fromEnv := writeFile(t, filepath.Join(root, "env", "differently.yaml"), "pools: []\n")
	repo := writeFile(t, filepath.Join(root, "repo", "differently.yaml"), "pools: []\n")
	last := writeFile(t, filepath.Join(root, "last", "differently.yaml"), "pools: []\n")
	plain := realDir(t, filepath.Join(root, "plain"))
	deep := realDir(t, filepath.Join(root, "repo", "deep", "er"))

	// 4. Nothing anywhere: ./differently.yaml.
	t.Chdir(plain)
	if p := resolvedInstallation(t); p.How != "cwd" || p.File != filepath.Join(plain, "differently.yaml") {
		t.Fatalf("with nothing found got %s (%s)", p.File, p.How)
	}
	// 3. The last installation used.
	if err := rememberSetupFile(last, ""); err != nil {
		t.Fatal(err)
	}
	if p := resolvedInstallation(t); p.How != "last" || p.File != last {
		t.Fatalf("got %s (%s), want the last installation", p.File, p.How)
	}
	// 2. The nearest differently.yaml above beats the last one.
	t.Chdir(deep)
	if p := resolvedInstallation(t); p.How != "walk" || p.File != repo {
		t.Fatalf("got %s (%s), want the repository's file", p.File, p.How)
	}
	// 1. The environment, then the flag (a folder works too), beat it.
	t.Setenv(setupFileEnv, fromEnv)
	if p := resolvedInstallation(t); p.How != "env" || p.File != fromEnv {
		t.Fatalf("got %s (%s), want %s", p.File, p.How, setupFileEnv)
	}
	flagSetupFile = filepath.Dir(named)
	if p := resolvedInstallation(t); p.How != "flag" || p.File != named {
		t.Fatalf("got %s (%s), want --setup-file", p.File, p.How)
	}
	// A named setup file that does not exist is an error, not a fallback.
	flagSetupFile = filepath.Join(root, "missing")
	if _, err := resolveInstallation(); err == nil {
		t.Fatal("a missing --setup-file was accepted")
	}
}

func TestExplicitFileWinsOverTheInstallation(t *testing.T) {
	isolate(t)
	repo := realDir(t, t.TempDir())
	bad := writeFile(t, filepath.Join(repo, "differently.yaml"), "pools: [{name: a}]\n") // no adapter
	t.Chdir(realDir(t, filepath.Join(repo, "sub")))
	if _, _, err := runCLI(t, "", "diff", "--offline"); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("diff below an installation: %v, want the installation's file", err)
	}
	other := writeFile(t, filepath.Join(t.TempDir(), "other.yaml"), "pools: []\n")
	if _, _, err := runCLI(t, "", "diff", "--offline", "-f", other); err != nil {
		t.Fatalf("-f did not win: %v", err)
	}
}

func TestSymlinkOutOfItsFolderIsRefused(t *testing.T) {
	isolate(t)
	outside := writeFile(t, filepath.Join(t.TempDir(), "differently.yaml"), "pools: []\n")
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "differently.yaml")); err != nil {
		t.Skip(err)
	}
	if _, err := namedInstallation(dir, "open"); err == nil {
		t.Fatal("a symlink to another folder was opened")
	}
}

func TestInitWritesOneFileAndNeverOverwrites(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "my-infra")
	out, _, err := runCLI(t, "", "init", dir, "--no-discover", "--target", "gcp=gcp:acme-prod:us-central1")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "differently.yaml")
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("init wrote %d files, want only differently.yaml:\n%s", len(entries), out)
	}
	if _, err := readApplyFile(file); err != nil {
		t.Fatalf("diff and apply cannot read what init wrote: %v", err)
	}
	m, err := manifest.Load(file)
	if err != nil || m.Version != manifest.Version || m.Installation != "my-infra" || len(m.Targets) != 1 || m.Targets["gcp"].Account != "acme-prod" {
		t.Fatalf("init wrote %+v, %v", m, err)
	}
	if changed, err := manifest.Format(file, true); err != nil || len(changed) > 0 {
		t.Errorf("init's file is not canonical: %v %v", changed, err)
	}
	if out, _, err := runCLI(t, "", "open", dir); err != nil || !strings.Contains(out, "Target:     gcp (gcp acme-prod, us-central1)") {
		t.Errorf("open of what init wrote: %v\n%s", err, out)
	}
	if m, _ := readInstallationMemory(); m.Last == "" {
		t.Error("init did not remember the installation")
	}

	writeFile(t, file, "pools: []\n# mine\n")
	if _, _, err := runCLI(t, "", "init", dir, "--no-discover"); err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("init over an existing file: %v", err)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "# mine") {
		t.Fatal("a refused init changed the file")
	}
	if _, _, err := runCLI(t, "", "init", dir, "--no-discover", "--force"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "# mine") {
		t.Fatal("--force did not replace the file")
	}
	if _, _, err := runCLI(t, "", "init", filepath.Join(t.TempDir(), "x"), "--no-discover", "--target", "a=gcp:p:nowhere!"); err == nil {
		t.Fatal("an invalid --target was accepted")
	}
	// With no targets the file still parses for diff and apply; open says
	// what is missing.
	empty := filepath.Join(t.TempDir(), "e")
	if _, _, err := runCLI(t, "", "init", empty, "--no-discover"); err != nil {
		t.Fatal(err)
	}
	if _, err := readApplyFile(filepath.Join(empty, "differently.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoveredTargets(t *testing.T) {
	targets, notes := discoverTargets(discovery{Tools: []toolFinding{
		{Name: "gcloud", Installed: true, PointedAt: "account me@example.com, project acme-dev"},
		{Name: "az", Installed: true, PointedAt: "account me, subscription Pay-As-You-Go"},
		{Name: "kubectl", Installed: true, PointedAt: "context x"},
	}})
	if len(targets) != 1 || targets[0].Cloud != "gcp" || targets[0].Account != "acme-dev" {
		t.Errorf("targets %+v", targets)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "Azure") {
		t.Errorf("notes %q", notes)
	}
}

func TestManagedInstallationAndMove(t *testing.T) {
	isolate(t)
	out, _, err := runCLI(t, "", "init", "--managed", "trial", "--no-discover")
	if err != nil {
		t.Fatal(err)
	}
	managed := filepath.Join(managedInstallationsDir(), "trial", "differently.yaml")
	if _, err := os.Stat(managed); err != nil || !strings.Contains(out, "not under version control") {
		t.Fatalf("managed init: %v\n%s", err, out)
	}
	t.Chdir(t.TempDir())
	p := resolvedInstallation(t)
	if want, _ := manifest.CacheDir(managed); !p.Managed || p.How != "last" || p.Cache != want {
		t.Fatalf("after a managed init the installation is %+v", p)
	}
	out, _, err = runCLI(t, "", "installation")
	if err != nil || !strings.Contains(out, "managed by Differently") || !strings.Contains(out, p.Cache) {
		t.Fatalf("differently installation: %v\n%s", err, out)
	}

	dest := filepath.Join(t.TempDir(), "infra")
	if _, _, err := runCLI(t, "", "installation", "move", dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(managed)); !os.IsNotExist(err) {
		t.Errorf("the managed copy is still there: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "differently.yaml"))
	if err != nil || strings.Contains(string(b), "Differently keeps this copy") {
		t.Fatalf("moved file: %v\n%s", err, b)
	}
	// A managed installation split by resource moves whole.
	if p := resolvedInstallation(t); p.Managed || p.How != "last" {
		t.Fatalf("after the move the installation is %+v", p)
	}
	if _, _, err := runCLI(t, "", "installation", "move", t.TempDir()); err == nil {
		t.Error("moved an installation that is not managed")
	}
	if _, err := initInstallation(context.Background(), initOptions{Managed: "two"}); err != nil {
		t.Fatal(err)
	}
	taken := t.TempDir()
	writeFile(t, filepath.Join(taken, "x"), "")
	if _, _, err := runCLI(t, "", "installation", "move", taken); err == nil {
		t.Error("moved into a folder that is not empty")
	}
}

func TestOpenValidates(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	if _, _, err := runCLI(t, "", "open", t.TempDir()); err == nil || !strings.Contains(err.Error(), "differently init") {
		t.Fatalf("open of a folder with no file: %v", err)
	}
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "differently.yaml"), `pools:
  - name: a
    config:
      apiKey: dly_live_value
      token: env:TOKEN
`)
	out, _, err := runCLI(t, "", "open", repo)
	if err == nil || !strings.Contains(err.Error(), "1 problem(s)") {
		t.Fatalf("open: %v\n%s", err, out)
	}
	for _, want := range []string{"has no adapter", "pools[0].config.apiKey looks like a credential", "older setup file form"} {
		if !strings.Contains(out, want) {
			t.Errorf("open does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "config.token") {
		t.Errorf("a reference was taken for a value:\n%s", out)
	}
	if p := resolvedInstallation(t); p.How != "last" {
		t.Errorf("open did not make the file current: %+v", p)
	}
}

func TestRenderStaleness(t *testing.T) {
	isolate(t)
	file := writeFile(t, filepath.Join(t.TempDir(), "differently.yaml"), "version: 2\ninstallation: web\n")
	p, _ := newInstallation(file, "flag")
	if want, _ := manifest.CacheDir(filepath.Dir(file)); p.Cache != want {
		t.Fatalf("cache %q, want %q", p.Cache, want)
	}
	if _, note := renderState(p); note == "" {
		t.Error("no note when nothing is rendered")
	}
	rendered := filepath.Join(p.Cache, "rendered")
	writeFile(t, filepath.Join(rendered, "gcp", "main.tf"), "")
	writeFile(t, filepath.Join(rendered, "azure", "main.json"), "")
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(rendered, "gcp", "main.tf"), old, old)
	render, note := renderState(p)
	if note != "" || len(render) != 2 {
		t.Fatalf("render %+v note %q", render, note)
	}
	for _, r := range render {
		if want := r.Target == "gcp"; r.Stale != want {
			t.Errorf("%s stale = %v, want %v", r.Target, r.Stale, want)
		}
	}
}

func postJSON(t *testing.T, c *http.Client, url, payload string) (int, map[string]any) {
	t.Helper()
	code, out := body(t)(c.Post(url, "application/json", strings.NewReader(payload)))
	var m map[string]any
	_ = json.Unmarshal([]byte(out), &m)
	return code, m
}

func TestConsoleTerraformPreview(t *testing.T) {
	isolate(t)
	a, base := startLocalConsole(t, settings{URL: "http://127.0.0.1:1"})
	c := signedIn(t, a, base)
	url := base + "/local/installation/terraform"
	if code, _ := body(t)(c.Get(url)); code != http.StatusConflict {
		t.Fatalf("preview with no installation returned %d", code)
	}
	file, err := filepath.Abs(infraExampleFile)
	if err != nil {
		t.Fatal(err)
	}
	code, result := postJSON(t, c, base+"/local/installation/open", `{"dir":"`+file+`"}`)
	if code != 200 {
		t.Fatal(code, result)
	}
	code, out := body(t)(c.Get(url))
	var preview struct {
		File  string
		Files map[string]string
	}
	if code != 200 || json.Unmarshal([]byte(out), &preview) != nil || preview.File != file || len(preview.Files) != 6 {
		t.Fatalf("preview status %d, expected six Terraform files", code)
	}
	for name, content := range preview.Files {
		want, err := os.ReadFile(filepath.Join(filepath.Dir(file), "infra", name))
		if err != nil || content != string(want) {
			t.Errorf("%s differs from the CLI output: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(a.currentInstallation().Cache, "rendered")); !os.IsNotExist(err) {
		t.Errorf("preview should not write rendered files, stat returned %v", err)
	}
}

func TestConsoleInstallationEndpoints(t *testing.T) {
	isolate(t)
	a, base := startLocalConsole(t, settings{URL: "http://127.0.0.1:1"})
	c := signedIn(t, a, base)

	code, out := body(t)(c.Get(base + "/local/installation"))
	if code != 200 || !strings.Contains(out, `"installation":null`) {
		t.Fatalf("no installation yet: %d %s", code, out)
	}
	if code, m := postJSON(t, c, base+"/local/installation/open", `{"dir":"infra"}`); code != 400 || !strings.Contains(m["problem"].(string), "full path") {
		t.Fatalf("relative open: %d %v", code, m)
	}
	if code, _ := body(t)(c.Post(base+"/local/installation/open", "application/x-www-form-urlencoded", strings.NewReader("dir=/"))); code != http.StatusUnsupportedMediaType {
		t.Fatalf("form post: %d", code)
	}
	if code, _ := postJSON(t, c, base+"/local/installation/open", `{"dir":"/tmp","file":"/etc/passwd"}`); code != 400 {
		t.Fatalf("extra field: %d", code)
	}

	code, m := postJSON(t, c, base+"/local/installation/init", `{"managed":"web","targets":["gcp=gcp:acme:us-central1"]}`)
	if code != 200 {
		t.Fatalf("init: %d %v", code, m)
	}
	p := a.currentInstallation()
	if p == nil || !p.Managed {
		t.Fatalf("after init the installation is %+v", p)
	}
	if code, _ := postJSON(t, c, base+"/local/installation/init", `{"managed":"web"}`); code != http.StatusConflict {
		t.Fatalf("second init: %d", code)
	}
	if st := getSetupStatus(t, c, base); st.File != p.File || !st.Exists {
		t.Fatalf("setup file %+v", st)
	}
	code, out = body(t)(c.Get(base + "/local/installation/infrastructure"))
	if code != 200 || !strings.Contains(out, `"account":"acme"`) {
		t.Fatalf("infrastructure: %d %s", code, out)
	}

	dest := filepath.Join(t.TempDir(), "web-infra")
	if code, m := postJSON(t, c, base+"/local/installation/move", `{"dir":"`+dest+`"}`); code != 200 {
		t.Fatalf("move: %d %v", code, m)
	}
	if p := a.currentInstallation(); p == nil || p.Managed || p.File != filepath.Join(dest, "differently.yaml") {
		t.Fatalf("after the move: %+v", p)
	}

	// A link to a file in another folder is refused, and the installation stays.
	evil := t.TempDir()
	os.Symlink("/etc/hosts", filepath.Join(evil, "differently.yaml"))
	if code, m := postJSON(t, c, base+"/local/installation/open", `{"dir":"`+evil+`"}`); code != 400 {
		t.Fatalf("link out: %d %v", code, m)
	}
	if p := a.currentInstallation(); p == nil || p.File != filepath.Join(dest, "differently.yaml") {
		t.Fatalf("a refused open changed the installation to %+v", p)
	}
	if _, out = body(t)(c.Get(base + "/local/installation")); !strings.Contains(out, "web-infra") {
		t.Fatalf("recent installations: %s", out)
	}
}
