package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// The notes chart with its runner: a part that keeps a Secret of its own
// and has a sandboxes need.
const withRunner = evaluation + "    parts: [runner]\n    needs:\n      sandboxes: {url: \"https://differently.acme.com\", template: python}\n" + pythonTemplate

// The template the runner's sandboxes start from, named in the same file.
const pythonTemplate = "templates:\n  python: {description: Python 3.12}\n"

// stackKeys are the keys the server has under a stack's key name.
func stackKeys(t *testing.T, c *client.Client, name string) (live, revoked []api.APIKey) {
	t.Helper()
	keys, err := c.ListAPIKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		switch {
		case k.Name != name:
		case k.Revoked:
			revoked = append(revoked, k)
		default:
			live = append(live, k)
		}
	}
	return live, revoked
}

func TestASandboxesNeedGivesTheApplicationAProjectAndAKey(t *testing.T) {
	needHelm(t)
	c := realServer(t)
	f := newFakeCluster(t, "lab")
	var progress bytes.Buffer
	stackProgress = &progress
	file := setup(t, stackFile(notesChart(t), withRunner))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"+ stack/notes",
		"profile evaluation, with runner",
		"sandboxes: sandboxes from this installation at https://differently.acme.com: project notes in organization applications, both created; a key for that project alone (stack-notes-sandboxes), made once and kept in the Secret, template python",
		"Secret notes: 3 keys",
		"Secret notes-runner: 2 keys (1 generated once and kept, 1 from a need's connection)",
		"values.runner.existingSecret = notes-runner",
		"values.runner.differently.project = (from the need, read at apply)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if live, _ := stackKeys(t, c, "stack-notes-sandboxes"); len(live) != 0 || len(f.applied) != 0 {
		t.Fatalf("diff made a key or changed the cluster")
	}

	applied := mustCLI(t, "apply", "-f", file)

	// The project, and one key that works in it and nowhere else.
	var orgs api.List[api.Organization]
	if err := c.Do(context.Background(), "GET", "/v1/admin/organizations", nil, &orgs); err != nil {
		t.Fatal(err)
	}
	var projects api.List[api.Project]
	for _, o := range orgs.Items {
		if o.Name == "applications" {
			if err := c.Do(context.Background(), "GET", "/v1/projects?orgId="+o.ID, nil, &projects); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(projects.Items) != 1 || projects.Items[0].Name != "notes" {
		t.Fatalf("projects of applications = %+v", projects.Items)
	}
	project := projects.Items[0]
	live, _ := stackKeys(t, c, "stack-notes-sandboxes")
	if len(live) != 1 || live[0].ProjectID != project.ID || strings.Join(live[0].Scopes, ",") != "sandboxes:read,sandboxes:write,sandboxes:exec" {
		t.Fatalf("keys = %+v", live)
	}
	runner := f.secrets["notes/notes-runner"]
	token := runner["DIFFERENTLY_API_KEY"]
	if token == "" || len(runner["RUNNER_TOKEN"]) < 40 {
		t.Fatalf("the runner's Secret lacks its keys")
	}
	if _, ok := f.secrets["notes/notes"]["DIFFERENTLY_API_KEY"]; ok {
		t.Errorf("the key that starts sandboxes is in the web service's Secret")
	}
	asRunner := client.New(c.BaseURL, token)
	if _, err := asRunner.ListSandboxes(context.Background(), nil); err != nil {
		t.Errorf("the key in the Secret does not list its project's sandboxes: %v", err)
	}
	if err := asRunner.Do(context.Background(), http.MethodGet, "/v1/admin/organizations", nil, nil); err == nil {
		t.Errorf("the application's key reads the admin API")
	}
	if err := asRunner.Do(context.Background(), http.MethodPost, "/v1/api-keys", api.CreateAPIKeyRequest{Name: "more", Scopes: []string{"sandboxes:read"}}, nil); err == nil {
		t.Errorf("the application's key makes keys")
	}

	// Helm is told where and under which project, never the key.
	differently := f.release["runner"].(map[string]any)["differently"].(map[string]any)
	if differently["url"] != "https://differently.acme.com" || differently["project"] != project.ID {
		t.Errorf("runner.differently = %v, want the address and %s", differently, project.ID)
	}
	if got := f.release["runner"].(map[string]any)["existingSecret"]; got != "notes-runner" {
		t.Errorf("runner.existingSecret = %v", got)
	}
	everything, _ := json.Marshal(f.release)
	for where, text := range map[string]string{"a command line": strings.Join(f.ran, "\n"), "Helm's values": string(everything), "apply's output": applied, "apply's progress": progress.String(), "diff's output": out} {
		if strings.Contains(text, token) {
			t.Errorf("the key is in %s", where)
		}
	}
	cache, _ := filepath.Glob(filepath.Join(filepath.Dir(file), ".differently", "*"))
	for _, path := range append(cache, file) {
		if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), token) {
			t.Errorf("the key is in %s", path)
		}
	}
	// What is recorded beside it is the key's ID, which is not a secret.
	if got := f.notes["notes/notes"][sandboxKeysAnnotation]; got != `{"sandboxes":"`+live[0].ID+`"}` {
		t.Errorf("the Secret records %q", got)
	}

	// Again: no second key, no second project, nothing done.
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply still shows the stack:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	again, revoked := stackKeys(t, c, "stack-notes-sandboxes")
	if len(again) != 1 || again[0].ID != live[0].ID || len(revoked) != 0 || f.upgrades != 1 || f.secrets["notes/notes-runner"]["DIFFERENTLY_API_KEY"] != token {
		t.Errorf("applying again made a key or ran Helm: live %d, revoked %d, helm %d", len(again), len(revoked), f.upgrades)
	}
}

// A key someone revoked, or one whose value never reached the Secret, is
// replaced, and never left live beside the new one.
func TestALostKeyIsMadeAnewAndTheOldOneRevoked(t *testing.T) {
	needHelm(t)
	c := realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), withRunner))
	mustCLI(t, "apply", "-f", file)
	first, _ := stackKeys(t, c, "stack-notes-sandboxes")
	old := f.secrets["notes/notes-runner"]["DIFFERENTLY_API_KEY"]

	// The Secret lost the key: the server's copy cannot be read back.
	delete(f.secrets["notes/notes-runner"], "DIFFERENTLY_API_KEY")
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "needs.sandboxes: key stack-notes-sandboxes: (missing or revoked) → made anew") {
		t.Errorf("diff does not say the key is made anew:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	live, revoked := stackKeys(t, c, "stack-notes-sandboxes")
	if len(live) != 1 || live[0].ID == first[0].ID || len(revoked) != 1 {
		t.Fatalf("live %+v, revoked %+v", live, revoked)
	}
	token := f.secrets["notes/notes-runner"]["DIFFERENTLY_API_KEY"]
	if token == "" || token == old {
		t.Fatalf("the Secret was not given the new key")
	}
	if _, err := client.New(c.BaseURL, old).ListSandboxes(context.Background(), nil); err == nil {
		t.Errorf("the old key still works")
	}
	if f.restarts != 1 {
		t.Errorf("the services were restarted %d times, want once, to read the new key", f.restarts)
	}

	// Revoked on the server: the Secret's copy is no good.
	if err := c.Do(context.Background(), http.MethodDelete, "/v1/api-keys/"+live[0].ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "apply", "-f", file)
	if live, _ := stackKeys(t, c, "stack-notes-sandboxes"); len(live) != 1 || f.secrets["notes/notes-runner"]["DIFFERENTLY_API_KEY"] == token {
		t.Errorf("a revoked key was kept: live %d", len(live))
	}
}

// Taking the need away must not leave a live key behind.
func TestTakingTheNeedAwayRevokesItsKey(t *testing.T) {
	needHelm(t)
	c := realServer(t)
	f := newFakeCluster(t, "lab")
	chartDir := notesChart(t)
	file := setup(t, stackFile(chartDir, withRunner))
	mustCLI(t, "apply", "-f", file)
	token := f.secrets["notes/notes-runner"]["DIFFERENTLY_API_KEY"]
	live, _ := stackKeys(t, c, "stack-notes-sandboxes")

	if err := os.WriteFile(file, []byte(stackFile(chartDir, evaluation+pythonTemplate)), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustCLI(t, "diff", "-f", file)
	if want := "needs.sandboxes: no longer used: its key " + live[0].ID + " is revoked. The project and its sandboxes are left as they are"; !strings.Contains(out, want) {
		t.Errorf("diff lacks %q:\n%s", want, out)
	}
	mustCLI(t, "apply", "-f", file)
	if live, revoked := stackKeys(t, c, "stack-notes-sandboxes"); len(live) != 0 || len(revoked) != 1 {
		t.Errorf("live %d, revoked %d", len(live), len(revoked))
	}
	if _, err := client.New(c.BaseURL, token).ListSandboxes(context.Background(), nil); err == nil {
		t.Errorf("the key still works after its need was taken away")
	}
	if got := f.notes["notes/notes"][sandboxKeysAnnotation]; got != "" {
		t.Errorf("the Secret still records %q", got)
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply still shows the stack:\n%s", out)
	}
}

func TestASandboxesNeedIsRefusedWhenItCouldNotWork(t *testing.T) {
	needHelm(t)
	c := realServer(t)
	f := newFakeCluster(t, "lab")
	chartDir := notesChart(t)

	// The address the command line uses is this machine's own.
	file := setup(t, stackFile(chartDir, evaluation+"    parts: [runner]\n"))
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "needs.sandboxes.url: this installation is reached at "+c.BaseURL+" from here, which a pod in the cluster cannot open") {
		t.Errorf("err %v, output:\n%s", err, out)
	}
	// A template the installation does not have.
	file = setup(t, stackFile(chartDir, evaluation+"    parts: [runner]\n    needs:\n      sandboxes: {url: \"https://differently.acme.com\", template: android}\n"))
	out, _, err = runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "needs.sandboxes.template: this installation has no template android") {
		t.Errorf("err %v, output:\n%s", err, out)
	}
	// No pool: a key would start nothing.
	c = realServerWith(t, func(cfg *config.Config) { cfg.Pools = nil })
	file = setup(t, stackFile(chartDir, withRunner))
	out, _, err = runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "needs.sandboxes: this installation has no pool") || !strings.Contains(out, "differently cloud apply") {
		t.Errorf("err %v, output:\n%s", err, out)
	}
	if live, _ := stackKeys(t, c, "stack-notes-sandboxes"); len(live) != 0 || len(f.applied) != 0 {
		t.Errorf("a refused stack made a key or changed the cluster")
	}
}

// A file that only deploys applications is planned and applied with no
// server to talk to, and so is a chart whose sandboxes need is optional and
// not asked for.
func TestAStackWithoutSandboxesNeedsNoServer(t *testing.T) {
	needHelm(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	// Nothing listens here.
	t.Setenv("DIFFERENTLY_URL", "http://127.0.0.1:1")
	t.Setenv("DIFFERENTLY_API_KEY", "none")
	f := newFakeCluster(t, "lab")

	chartDir := notesChart(t)
	path := filepath.Join(chartDir, "stack.yaml")
	b := mustRead(t, path)
	// The same chart, with the need at the top and optional.
	edited := strings.Replace(string(b), "      sandboxes: {type: sandboxes}", "      sandboxes: {type: sandboxes, optional: true}", 1)
	if edited == string(b) {
		t.Fatal("the example's description has no sandboxes need to make optional")
	}
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rest := range []string{evaluation, evaluation + "    parts: [runner]\n    values: {runner.differently.url: \"https://unused.example\", runner.differently.project: none}\n"} {
		file := setup(t, stackFile(chartDir, rest))
		out := mustCLI(t, "diff", "-f", file)
		if !strings.Contains(out, "stack/notes") {
			t.Fatalf("diff:\n%s", out)
		}
		mustCLI(t, "apply", "-f", file)
	}
	if f.upgrades != 2 {
		t.Fatalf("helm ran %d times, want 2", f.upgrades)
	}
	if got, ok := f.secrets["notes/notes-runner"]["DIFFERENTLY_API_KEY"]; !ok || got != "" {
		t.Errorf("the unused need's key = %q, %v; want it written empty", got, ok)
	}

	// A file that names a pool still reads the server, and says it cannot.
	file := setup(t, stackFile(chartDir, evaluation)+"pools:\n  local:\n    adapter: fake\n")
	if _, _, err := runCLI(t, "", "diff", "-f", file); err == nil {
		t.Errorf("a file that names a pool was planned without the server")
	}
}

// A key that must never be replaced is protected in every Secret the chart
// reads, not only in the stack's own.
func TestANeverKeyInAnotherSecretIsNotMadeAgain(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	dir := notesChart(t)
	stackYAML := filepath.Join(dir, "stack.yaml")
	b, _ := os.ReadFile(stackYAML)
	const line = "RUNNER_TOKEN: {generate: 32-bytes, rotate: restart}"
	if !strings.Contains(string(b), line) {
		t.Fatal("the test chart's description changed")
	}
	if err := os.WriteFile(stackYAML, []byte(strings.Replace(string(b), line, "RUNNER_TOKEN: {generate: 32-bytes, rotate: never}", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	file := setup(t, stackFile(dir, withRunner))
	mustCLI(t, "apply", "-f", file)
	if got := f.notes["notes/notes-runner"]["differently.dev/generated-keys"]; got != "RUNNER_TOKEN" {
		t.Fatalf("the runner Secret's record of generated keys = %q", got)
	}
	if got := f.notes["notes/notes"]["differently.dev/generated-keys"]; got != "ENCRYPTION_KEY,SESSION_SECRET" || f.notes["notes/notes"][sandboxKeysAnnotation] == "" {
		t.Fatalf("the main Secret's records = %v", f.notes["notes/notes"])
	}

	delete(f.secrets["notes/notes-runner"], "RUNNER_TOKEN")
	upgrades := f.upgrades
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "the Secret notes-runner no longer holds RUNNER_TOKEN") {
		t.Errorf("diff:\n%s", out)
	}
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil {
		t.Error("apply went ahead")
	}
	if _, made := f.secrets["notes/notes-runner"]["RUNNER_TOKEN"]; made || f.upgrades != upgrades {
		t.Error("a second token was made, or Helm ran")
	}
}

// A part added to an installed stack brings a Secret the release never
// read. Its never-replace keys are made, not refused as lost; once it has
// been written, the same Secret gone is a loss again. Found adding
// OpenWork's runner (HEADLESS_GRANT_KEY, rotate: never) to a deployed
// OpenWork in a live rehearsal.
func TestAPartAddedLaterGetsItsSecretMade(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	dir := notesChart(t)
	b, err := os.ReadFile(filepath.Join(dir, "stack.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	never := strings.Replace(string(b), "RUNNER_TOKEN: {generate: 32-bytes, rotate: restart}", "RUNNER_TOKEN: {generate: 32-bytes, rotate: never}", 1)
	if never == string(b) {
		t.Fatal("the notes description has no RUNNER_TOKEN to change")
	}
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), []byte(never), 0o644); err != nil {
		t.Fatal(err)
	}
	file := setup(t, stackFile(dir, evaluation))
	mustCLI(t, "apply", "-f", file)

	if err := os.WriteFile(file, []byte(stackFile(dir, withRunner)), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustCLI(t, "diff", "-f", file)
	if strings.Contains(out, "! stack/notes") || strings.Contains(out, "is gone") {
		t.Fatalf("adding the part was refused:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	token := f.secrets["notes/notes-runner"]["RUNNER_TOKEN"]
	if token == "" {
		t.Fatal("the runner's Secret was not written")
	}

	delete(f.secrets, "notes/notes-runner")
	if out = mustCLI(t, "diff", "-f", file); !strings.Contains(out, "the Secret notes-runner is gone, and with it RUNNER_TOKEN") {
		t.Errorf("diff with the runner's Secret gone:\n%s", out)
	}
}
