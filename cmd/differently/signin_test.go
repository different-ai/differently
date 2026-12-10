package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
)

// The private chart of the December runs: oci://ghcr.io/…/openwork-ee
// answered 403 to a pull with no sign-in.
const ghcrDenied = `Error: failed to perform "FetchReference" on source: GET "https://ghcr.io/v2/acme/charts/notes/manifests/1.4.2": response status code 403: denied: denied`

// A private chart on ghcr.io and a stack with no registry sign-in: diff
// says the registry wants one, gives the gh commands that make a token
// with read:packages, and names the references to add, in the CLI and in
// diff's JSON. Nothing is installed.
func TestAPrivateChartWithNoSignInSaysWhichToGive(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.private = true
	file := setup(t, "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: oci://ghcr.io/acme/charts/notes\n    version: 1.4.2\n"+evaluation)

	out, _, _ := runCLI(t, "", "diff", "-f", file)
	for _, want := range []string{
		"! stack/notes",
		"ghcr.io refused to let the chart oci://ghcr.io/acme/charts/notes 1.4.2 be read without a sign-in (403): it is private, or nothing is at that address, and stack notes gives no registry sign-in for it.",
		"To fix it, run:",
		"gh auth refresh -h github.com -s read:packages",
		`export NOTES_REGISTRY_USERNAME="$(gh api user --jq .login)"`,
		`export NOTES_REGISTRY_TOKEN="$(gh auth token)"`,
		"registry: {username: env:NOTES_REGISTRY_USERNAME, password: env:NOTES_REGISTRY_TOKEN}",
		"only read:packages",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "FetchReference") {
		t.Errorf("diff shows helm's raw error:\n%s", out)
	}

	// An agent reads the same as data.
	raw, _, _ := runCLI(t, "", "diff", "-f", file, "-o", "json")
	var answer struct{ Changes []planned }
	if err := json.Unmarshal([]byte(raw[strings.Index(raw, "{"):]), &answer); err != nil {
		t.Fatalf("diff -o json: %v\n%s", err, raw)
	}
	items := answer.Changes
	if len(items) != 1 || items[0].SignIn == nil || len(items[0].SignIn.Commands) != 3 || items[0].SignIn.Commands[0] != "gh auth refresh -h github.com -s read:packages" {
		t.Errorf("diff -o json gives no sign-in: %s", raw)
	}
	if f.release != nil {
		t.Error("a refused pull installed the stack")
	}
}

// A token that ghcr.io knows and that may not read the chart (403): the
// references the setup file names are said, and filled from gh in place,
// an env: one exported, a file: one written for its owner alone. The
// token is never shown.
func TestATokenWithoutReadPackagesIsNamedByItsReferences(t *testing.T) {
	isolate(t)
	tokenFile := filepath.Join(t.TempDir(), "ghcr token")
	if err := os.WriteFile(tokenFile, []byte("gho_notARealToken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REGISTRY_USER", "acme-bot")
	s := chart.Stack{Release: "oci://ghcr.io/acme/charts/notes", Version: "1.4.2",
		Registry: &chart.Registry{Username: "env:REGISTRY_USER", Password: "file:" + tokenFile}}
	var given [][]byte
	runs := fakeHelm(t, func(input []byte, args []string) ([]byte, error) {
		given = append(given, input)
		if args[0] == "pull" {
			return []byte(ghcrDenied), errors.New("exit status 1")
		}
		return nil, os.WriteFile(flag(args, "--registry-config"), []byte(`{"auths":{"ghcr.io":{"auth":"x"}}}`), 0o600)
	})
	err := helmPull(context.Background(), "notes", s, []string{"pull", s.Release, "--version", s.Version})
	signIn := asSignIn(err)
	if signIn == nil {
		t.Fatalf("not a sign-in: %v", err)
	}
	want := "ghcr.io refused the chart oci://ghcr.io/acme/charts/notes 1.4.2 to the sign-in in registry.username (env:REGISTRY_USER) and registry.password (file:" + tokenFile + ") (403): the token lacks read:packages, or its account may not read acme/charts/notes."
	if signIn.Problem != want {
		t.Errorf("problem = %q\nwant      %q", signIn.Problem, want)
	}
	commands := strings.Join(signIn.Commands, "\n")
	for _, want := range []string{"gh auth refresh -h github.com -s read:packages", `export REGISTRY_USER="$(gh api user --jq .login)"`, "(umask 077 && gh auth token > '" + tokenFile + "')"} {
		if !strings.Contains(commands, want) {
			t.Errorf("commands lack %q:\n%s", want, commands)
		}
	}
	if !strings.Contains(signIn.Then, "ask an owner of acme for read access to the package acme/charts/notes") {
		t.Errorf("then = %q", signIn.Then)
	}
	if strings.Contains(err.Error(), "gho_notARealToken") || len(*runs) != 2 || string(given[0]) != "gho_notARealToken" {
		t.Errorf("the token leaked, or did not reach helm on its standard input: %v", *runs)
	}

	// The same token, refused at sign-in (401): wrong, expired or revoked.
	fakeHelm(t, func(_ []byte, args []string) ([]byte, error) {
		return []byte(`Error: login attempt failed: response status code 401: unauthorized: authentication required`), errors.New("exit status 1")
	})
	err = helmPull(context.Background(), "notes", s, []string{"pull", s.Release})
	if signIn := asSignIn(err); signIn == nil || !strings.Contains(signIn.Problem, "did not accept the sign-in") || !strings.Contains(signIn.Problem, "(401)") || !strings.Contains(signIn.Problem, "wrong, expired or revoked") {
		t.Errorf("a refused login: %v", err)
	}
}

// Another registry than ghcr.io gets the same words without gh.
func TestAnotherRegistrysRefusalNamesNoGitHubCommand(t *testing.T) {
	s := chart.Stack{Release: "oci://registry.example.com/charts/notes", Version: "2.0.0"}
	e := registryRefusal("notes", s, "registry.example.com", "charts/notes", "the chart "+s.Release, 401, false)
	if len(e.Commands) != 0 || !strings.Contains(e.Then, "Give stack notes registry: username and password") || strings.Contains(e.Error(), "gh ") {
		t.Errorf("refusal = %+v", e)
	}
}

// Every chart pull reads a registry file of its own, and Docker's sign-ins
// are not read either: a stale sign-in saved on the machine for the same
// registry is never sent, whether the stack gives a sign-in or not. Helm 4
// falls back to Docker's file when its own names no registry, so both are
// pointed at the folder made for the pull, and the folder is removed.
func TestAChartPullNeverReadsTheMachinesSignIns(t *testing.T) {
	isolate(t)
	stale := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(stale, []byte(`{"auths":{"ghcr.io":{"auth":"c3RhbGU6c3RhbGU="}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HELM_REGISTRY_CONFIG", stale)
	t.Setenv("DOCKER_CONFIG", filepath.Dir(stale))
	t.Setenv("REGISTRY_USER", "acme-bot")
	t.Setenv("REGISTRY_TOKEN", "ghp_notARealToken")
	for _, s := range []chart.Stack{
		{Release: "oci://ghcr.io/acme/charts/public", Version: "1.0.0"},
		{Release: "oci://ghcr.io/acme/charts/notes", Version: "1.4.2", Registry: &chart.Registry{Username: "env:REGISTRY_USER", Password: "env:REGISTRY_TOKEN"}},
	} {
		var folders []string
		fakeHelmCtx(t, func(ctx context.Context, _ []byte, args []string) ([]byte, error) {
			config := flag(args, "--registry-config")
			env := strings.Join(commandEnv(ctx), " ")
			if config == "" || config == stale || env != "DOCKER_CONFIG="+filepath.Dir(config) {
				t.Errorf("%s: helm %v runs with %q", s.Release, args, env)
			}
			b, _ := os.ReadFile(config)
			if args[0] == "pull" && bytes.Contains(b, []byte("c3RhbGU6c3RhbGU=")) {
				t.Errorf("%s: the pull reads the stale sign-in", s.Release)
			}
			if args[0] == "pull" && s.Registry == nil && !bytes.Contains(b, []byte("no-registry.invalid")) {
				t.Errorf("%s: the registry file names no registry, so Helm would look for a credential helper: %s", s.Release, b)
			}
			folders = append(folders, filepath.Dir(config))
			return nil, nil
		})
		if err := helmPull(context.Background(), "notes", s, []string{"pull", s.Release, "--version", s.Version}); err != nil {
			t.Fatal(err)
		}
		for _, dir := range folders {
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: the pull's registry folder %s is left behind", s.Release, dir)
			}
		}
	}
}

// What Helm prints for a registry's refusal, as Helm 4.2 printed it to a
// local registry: a 403 to no sign-in on ghcr.io, a 401 to a refused token,
// a registry that asks for a password and was given none.
func TestHelmRefusalsAreReadFromWhatHelmPrints(t *testing.T) {
	for out, want := range map[string]int{
		ghcrDenied: 403,
		`Error: authenticating to "ghcr.io": GET "https://ghcr.io/token?scope=repository%3Aacme%2Fnotes%3Apull": response status code 401: unauthorized: authentication required`: 401,
		`Error: failed to perform "FetchReference" on source: GET "http://127.0.0.1:5917/v2/acme/notes/manifests/1.0.0": basic credential not found`:                              401,
		`Error: pull access denied, repository does not exist or may require authorization: server message: insufficient_scope`:                                                   0,
	} {
		if got, refused := helmRefusal([]byte(out)); !refused || got != want {
			t.Errorf("%s: %d %v, want %d", out, got, refused, want)
		}
	}
	for _, out := range []string{
		`Error: ghcr.io/acme/charts/notes:9.9.9: not found`,
		// A 401 in a version, and a proxy's own refusal, are no sign-in.
		`Error: ghcr.io/acme/charts/notes:0.18.401: not found`,
		`Error: Get "https://ghcr.io/v2/": Forbidden`,
	} {
		if _, refused := helmRefusal([]byte(out)); refused {
			t.Errorf("read as a refusal: %s", out)
		}
	}
}

// A cloud CLI that could not reach the cloud is no sign-in to renew: its
// words are kept whole, and no login is suggested.
func TestANetworkFailureIsNoSignIn(t *testing.T) {
	old, oldLook := toolRun, toolLook
	t.Cleanup(func() { toolRun, toolLook = old, oldLook })
	toolLook = func(name string) (string, error) { return "/tool/" + name, nil }
	t.Setenv(cloudSignInEnv, "")
	for _, k := range []string{"GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS", "ARM_CLIENT_ID", "AWS_ACCESS_KEY_ID", "AWS_WEB_IDENTITY_TOKEN_FILE"} {
		t.Setenv(k, "")
	}
	for name, tc := range map[string]struct {
		target manifest.Target
		said   string
	}{
		"gcloud's retries": {manifest.Target{Cloud: "gcp", Account: "net-down-1"}, "ERROR: (gcloud.auth.print-access-token) There was a problem refreshing your current auth tokens: HTTPSConnectionPool(host='oauth2.googleapis.com', port=443): Max retries exceeded with url: /token (Caused by NewConnectionError: Failed to establish a new connection: [Errno 8] nodename nor servname provided, or not known)"},
		"a proxy":          {manifest.Target{Cloud: "gcp", Account: "net-down-2"}, "ERROR: (gcloud.auth.print-access-token) HTTPSConnectionPool(host='oauth2.googleapis.com', port=443): Max retries exceeded with url: /token (Caused by ProxyError('Unable to connect to proxy', OSError('Tunnel connection failed: 403 Forbidden')))"},
		"aws's endpoint":   {manifest.Target{Cloud: "aws", Account: "123456789012", Profile: "net-down"}, `Could not connect to the endpoint URL: "https://sts.us-east-1.amazonaws.com/"`},
		"az's DNS":         {manifest.Target{Cloud: "azure", Account: "00000000-0000-0000-0000-000000000003"}, "ERROR: HTTPSConnectionPool(host='login.microsoftonline.com', port=443): Max retries exceeded with url: /organizations/oauth2/v2.0/token (Caused by NameResolutionError: Failed to resolve 'login.microsoftonline.com')"},
	} {
		t.Run(name, func(t *testing.T) {
			toolRun = func(context.Context, string, ...string) (string, error) { return "", errors.New(tc.said) }
			err := targetSignIn(t.Context(), "prod", tc.target)
			if err == nil || asSignIn(err) != nil || !strings.Contains(err.Error(), tc.said) {
				t.Errorf("got %v", err)
			}
			for _, login := range []string{"auth login", "az login", "sso login"} {
				if strings.Contains(err.Error(), login) && !strings.Contains(tc.said, login) {
					t.Errorf("suggests %q: %v", login, err)
				}
			}
		})
	}
	// An identity with a space is quoted in the login it is given.
	if got := targetLogin(manifest.Target{Cloud: "aws", Profile: "acme prod"}, "expired"); got != "aws sso login --profile 'acme prod'" {
		t.Errorf("login = %q", got)
	}
}

// A registry reference that reads nothing: the variable to set, from gh.
func TestAnUnsetRegistryReferenceSaysHowToSetIt(t *testing.T) {
	t.Setenv("OPENWORK_REGISTRY_USERNAME", "acme-bot")
	t.Setenv("OPENWORK_REGISTRY_TOKEN", "")
	_, _, _, err := registrySignIn(chart.Stack{Release: "oci://ghcr.io/different-ai/charts/openwork-ee",
		Registry: &chart.Registry{Username: "env:OPENWORK_REGISTRY_USERNAME", Password: "env:OPENWORK_REGISTRY_TOKEN"}})
	signIn := asSignIn(err)
	if signIn == nil || !strings.HasPrefix(signIn.Problem, "registry.password: environment variable OPENWORK_REGISTRY_TOKEN is empty, so nothing signs in to ghcr.io") ||
		strings.Join(signIn.Commands, "\n") != "gh auth refresh -h github.com -s read:packages\nexport OPENWORK_REGISTRY_TOKEN=\"$(gh auth token)\"" {
		t.Errorf("sign-in = %#v", signIn)
	}
}

// An expired or missing cloud sign-in is found before a stack is read,
// with the command that renews it for that target: its gcloud account,
// its AWS profile, its Entra tenant. A sign-in that worked is not asked
// again for a while; a workflow's own credentials are left to it.
func TestCloudSignInsAreCheckedForTheTarget(t *testing.T) {
	look, run := toolLook, toolRun
	t.Cleanup(func() { toolLook, toolRun = look, run })
	toolLook = func(name string) (string, error) { return "/tool/" + name, nil }
	t.Setenv(cloudSignInEnv, "")
	for _, name := range []string{"GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS", "ARM_CLIENT_ID", "AWS_ACCESS_KEY_ID", "AWS_WEB_IDENTITY_TOKEN_FILE"} {
		t.Setenv(name, "")
	}
	cases := []struct {
		target        manifest.Target
		said, problem string
		command       string
	}{
		{manifest.Target{Cloud: "gcp", Account: "openwork-rnd"}, "ERROR: (gcloud) There was a problem refreshing your current auth tokens: Reauthentication failed. Please run: gcloud auth login",
			"The gcloud sign-in has expired, so target prod (project openwork-rnd) cannot be read.", "gcloud auth login"},
		{manifest.Target{Cloud: "gcp", Account: "openwork-rnd", Identity: "ops@acme.com"}, "ERROR: (gcloud) Your current active account [ops@acme.com] does not have any valid credentials",
			"gcloud is not signed in as ops@acme.com, so target prod (project openwork-rnd) cannot be read.", "gcloud auth login ops@acme.com"},
		{manifest.Target{Cloud: "azure", Account: "sub-1", Tenant: "11111111-2222-3333-4444-555555555555"}, "ERROR: AADSTS700082: The refresh token has expired due to inactivity. Please run 'az login'.",
			"The az sign-in has expired, so target prod (subscription sub-1) cannot be read.", "az login --tenant 11111111-2222-3333-4444-555555555555"},
		{manifest.Target{Cloud: "aws", Account: "123456789012", Profile: "dev"}, "Error when retrieving token from sso: Token has expired and refresh failed",
			"The aws sign-in has expired, so target prod (account 123456789012) cannot be read.", "aws sso login --profile dev"},
		{manifest.Target{Cloud: "aws", Account: "123456789012"}, "Unable to locate credentials. You can configure credentials by running \"aws configure\".",
			"aws is not signed in, so target prod (account 123456789012) cannot be read.", "aws configure sso"},
	}
	for _, c := range cases {
		var asked []string
		toolRun = func(_ context.Context, name string, args ...string) (string, error) {
			asked = append(asked, name+" "+strings.Join(args, " "))
			return "", errors.New(c.said)
		}
		err := targetSignIn(context.Background(), "prod", c.target)
		signIn := asSignIn(err)
		if signIn == nil || signIn.Problem != c.problem || len(signIn.Commands) != 1 || signIn.Commands[0] != c.command {
			t.Errorf("%s %s: %#v", c.target.Cloud, c.said, signIn)
		}
		scoped := map[string]string{"ops@acme.com": "--account=ops@acme.com", "dev": "--profile dev", "11111111-2222-3333-4444-555555555555": "--tenant 11111111-2222-3333-4444-555555555555"}
		for key, flag := range scoped {
			if (c.target.Identity == key || c.target.Profile == key || c.target.Tenant == key) && !strings.Contains(asked[0], flag) {
				t.Errorf("%s: checked with %q, not for %s", c.target.Cloud, asked[0], key)
			}
		}
	}

	// Signed in: asked once in signInFresh.
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	old := timeNow
	t.Cleanup(func() { timeNow = old })
	timeNow = func() time.Time { return now }
	asked := 0
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		asked++
		return "ya29.notARealToken\n", nil
	}
	target := manifest.Target{Cloud: "gcp", Account: "fresh-project", Identity: "fresh@acme.com"}
	for range 3 {
		if err := targetSignIn(context.Background(), "prod", target); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(signInFresh + time.Second)
	if err := targetSignIn(context.Background(), "prod", target); err != nil || asked != 2 {
		t.Errorf("asked %d times, %v", asked, err)
	}

	// A workflow's OIDC sign-in, and a CLI that does not answer, are not
	// the CLI's sign-in to judge.
	toolRun = func(context.Context, string, ...string) (string, error) { return "", errors.New("no answer in 10s") }
	if err := targetSignIn(context.Background(), "prod", manifest.Target{Cloud: "aws", Account: "1"}); err != nil {
		t.Errorf("a CLI that did not answer: %v", err)
	}
	t.Setenv(cloudSignInEnv, cloudSignInEnvironment)
	toolRun = func(context.Context, string, ...string) (string, error) {
		t.Error("a workflow's sign-in was checked")
		return "", nil
	}
	if err := targetSignIn(context.Background(), "prod", manifest.Target{Cloud: "gcp", Account: "p"}); err != nil {
		t.Error(err)
	}
}

// diff stops at an expired sign-in before it pulls a chart, calls Helm or
// plans with OpenTofu, and says so in the stack's own lines; status says
// the same and the commands that fix it.
func TestAnExpiredSignInStopsDiffAndStatusFirst(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	stackSignIn = checkStackSignIn
	t.Cleanup(func() { stackSignIn = func(context.Context, *manifest.Manifest, string) error { return nil } })
	t.Setenv(cloudSignInEnv, "")
	t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("GOOGLE_CREDENTIALS", "")
	f.cloud = func(command string) (string, error) {
		if strings.HasPrefix(command, "gcloud auth print-access-token") {
			return "", errors.New("ERROR: (gcloud) There was a problem refreshing your current auth tokens: Reauthentication failed. Please run: gcloud auth login")
		}
		return "", errors.New("not answered: " + command)
	}
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: gcp, account: expired-project, location: us-central1}\nstacks:\n  notes:\n    target: prod\n    context: lab\n    release: oci://ghcr.io/acme/charts/notes\n    version: 1.4.2\n"+evaluation)

	out, _, _ := runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "The gcloud sign-in has expired, so target prod (project expired-project) cannot be read.") || !strings.Contains(out, "    To fix it, run:\n      gcloud auth login\n") {
		t.Errorf("diff with an expired sign-in:\n%s", out)
	}
	for _, command := range f.ran {
		if strings.HasPrefix(command, "helm ") || strings.HasPrefix(command, "tofu ") {
			t.Errorf("ran %q after the sign-in had failed", command)
		}
	}

	out, _, err := runCLI(t, "", "status", "-f", file)
	if err == nil || !strings.Contains(out, "notes: could not be read: The gcloud sign-in has expired") || !strings.Contains(out, "  To fix it, run:\n    gcloud auth login\n") {
		t.Errorf("status with an expired sign-in: %v\n%s", err, out)
	}
	raw, _, _ := runCLI(t, "", "status", "-f", file, "-o", "json")
	var statuses []stackStatus
	if err := json.Unmarshal([]byte(raw[strings.Index(raw, "["):]), &statuses); err != nil || len(statuses) != 1 || statuses[0].SignIn == nil || statuses[0].SignIn.Commands[0] != "gcloud auth login" {
		t.Errorf("status -o json: %v\n%s", err, raw)
	}
}

// The console's review and the stack's chart say a missing registry
// sign-in as diff does: which, and the commands apart, with the note that
// the console reads env: references from the shell it started in.
func TestTheConsoleSaysTheSignInAndItsCommands(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.private = true
	c, base, _ := stackConsole(t, "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: oci://ghcr.io/acme/charts/notes\n    version: 1.4.2\n"+evaluation, nil)

	p := consoleReview(t, c, base, "notes")
	if len(p.Refusals) != 1 || !strings.HasPrefix(p.Refusals[0].Problem, "ghcr.io refused to let the chart oci://ghcr.io/acme/charts/notes 1.4.2 be read without a sign-in (403)") ||
		!strings.Contains(p.Refusals[0].Fix, "gh auth refresh -h github.com -s read:packages") || !strings.Contains(p.Refusals[0].Fix, "start it again with differently console") {
		t.Errorf("refusals = %+v", p.Refusals)
	}
	st, _ := getStacks(t, c, base)
	if len(st.Stacks) != 1 || st.Stacks[0].Chart == nil || !strings.Contains(st.Stacks[0].Chart.Problem, "be read without a sign-in (403)") ||
		!strings.Contains(st.Stacks[0].Chart.Fix, `export NOTES_REGISTRY_TOKEN="$(gh auth token)"`) || strings.Contains(st.Stacks[0].Chart.Problem, "gh auth") {
		t.Errorf("chart = %+v", st.Stacks[0].Chart)
	}
}

// doctor says, for each target and registry sign-in of the setup file,
// whether it works, and the commands for one that does not.
func TestDoctorChecksTheSetupFilesSignIns(t *testing.T) {
	look, run := toolLook, toolRun
	t.Cleanup(func() { toolLook, toolRun = look, run })
	toolLook = func(name string) (string, error) { return "/tool/" + name, nil }
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "aws" {
			return "", errors.New("Error when retrieving token from sso: Token has expired and refresh failed")
		}
		return "token", nil
	}
	t.Setenv(cloudSignInEnv, "")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", "")
	t.Setenv("OPENWORK_REGISTRY_USERNAME", "")
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  aws-prod: {cloud: aws, account: \"123456789012\", location: us-east-1, profile: prod}\nstacks:\n  openwork:\n    target: aws-prod\n    release: oci://ghcr.io/different-ai/charts/openwork-ee\n    version: 0.18.79\n"+
		"    registry: {username: env:OPENWORK_REGISTRY_USERNAME, password: env:OPENWORK_REGISTRY_TOKEN}\n")
	var out bytes.Buffer
	printSignInChecks(context.Background(), &out, file)
	for _, want := range []string{
		"[FAIL] target aws-prod: signed in to AWS: The aws sign-in has expired, so target aws-prod (account 123456789012) cannot be read.",
		"       To fix it, run:\n         aws sso login --profile prod\n",
		"[FAIL] stack openwork: its registry sign-in for ghcr.io reads: registry.username: environment variable OPENWORK_REGISTRY_USERNAME is empty",
		`export OPENWORK_REGISTRY_USERNAME="$(gh api user --jq .login)"`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor lacks %q:\n%s", want, out.String())
		}
	}

	// doctor -o json gives the same checks, a reason for each that fails,
	// and the commands the caller runs itself as next steps.
	a := runDoctor(context.Background(), settings{URL: "http://127.0.0.1:1"}, toolReport{}, signInChecks(context.Background(), file))
	if len(a.SignIns) != 2 || a.SignIns[0].Status != "failed" || a.SignIns[0].Target != "aws-prod" || a.SignIns[0].SignIn == nil ||
		a.SignIns[1].Status != "failed" || a.SignIns[1].Stack != "openwork" {
		t.Errorf("signIns = %+v", a.SignIns)
	}
	failed := 0
	for _, r := range a.Reasons {
		if r.Code == "sign-in-failed" {
			failed++
		}
	}
	if failed != 2 || !slices.Contains(a.Next, "aws sso login --profile prod") {
		t.Errorf("reasons = %+v, next = %v", a.Reasons, a.Next)
	}
}

// fakeHelm replaces runInstallCommand for helm; it returns every command run.
func fakeHelm(t *testing.T, helm func(input []byte, args []string) ([]byte, error)) *[]string {
	return fakeHelmCtx(t, func(_ context.Context, input []byte, args []string) ([]byte, error) { return helm(input, args) })
}

func fakeHelmCtx(t *testing.T, helm func(ctx context.Context, input []byte, args []string) ([]byte, error)) *[]string {
	t.Helper()
	old, progress := runInstallCommand, stackProgress
	t.Cleanup(func() { runInstallCommand, stackProgress = old, progress })
	stackProgress = &bytes.Buffer{}
	var runs []string
	runInstallCommand = func(ctx context.Context, input []byte, name string, args ...string) ([]byte, error) {
		if name != "helm" {
			t.Fatalf("ran %s %v", name, args)
		}
		runs = append(runs, strings.Join(args, " "))
		return helm(ctx, input, args)
	}
	return &runs
}

// A ghcr.io password that is a GitHub OAuth token, the kind gh auth token
// prints: diff says the pull Secret would hold it and how to give a token
// with only read:packages instead, from a prompt that does not echo it.
// The token is never shown. A classic token gets no such line.
func TestAGitHubOAuthTokenForAPullSecretIsWarnedAbout(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.private = true
	t.Setenv("REGISTRY_USER", "acme-bot")
	t.Setenv("REGISTRY_TOKEN", "gho_notARealOAuthToken")
	file := setup(t, "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: oci://ghcr.io/acme/charts/notes\n    version: 1.4.2\n"+evaluation+
		"    registry: {username: env:REGISTRY_USER, password: env:REGISTRY_TOKEN}\n")
	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"image pull Secret notes-pull: made for ghcr.io from registry.username and registry.password",
		"registry sign-in: registry.password (env:REGISTRY_TOKEN) is a GitHub OAuth token, as gh auth token prints, and the image pull Secret notes-pull would hold it",
		"https://github.com/settings/tokens/new?scopes=read:packages",
		"read -rs REGISTRY_TOKEN && export REGISTRY_TOKEN",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "notARealOAuthToken") {
		t.Fatalf("the token leaked:\n%s", out)
	}
	t.Setenv("REGISTRY_TOKEN", "ghp_notARealClassicToken")
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "OAuth") {
		t.Errorf("a classic token is warned about:\n%s", out)
	}
}

func TestAPromptForATokenIsOneLineForEveryReference(t *testing.T) {
	for ref, want := range map[string]string{
		"env:REGISTRY_TOKEN":       "read -rs REGISTRY_TOKEN && export REGISTRY_TOKEN",
		"file:/home/me/ghcr token": `(umask 077 && read -rs token && printf '%s\n' "$token" > '/home/me/ghcr token')`,
		"secret:registry":          "",
	} {
		if got := refFromPrompt(ref); got != want {
			t.Errorf("refFromPrompt(%q) = %q, want %q", ref, got, want)
		}
	}
}

// A Kubernetes refusal names who may not do what where, and the role
// binding a cluster admin runs for it: edit for a command that deploys,
// read access to Helm's Secrets for one that only reads.
func TestAKubernetesRefusalNamesTheRoleThatLiftsIt(t *testing.T) {
	viewer := errors.New(`helm could not read what notes runs: Error: query: failed to query with labels: secrets is forbidden: User "bob" cannot list resource "secrets" in API group "" in the namespace "team-c"`)
	for _, tc := range []struct {
		name string
		err  error
		use  kubeUse
		want []string
		not  []string
	}{
		{"a viewer deploys", viewer, kubeUse{Namespace: "team-c", Writes: true}, []string{
			"Kubernetes user bob may not list secrets in namespace team-c. Helm keeps each release in a Secret there",
			"Deploying a stack takes the built-in edit role in team-c.",
			"To fix it, a cluster admin runs:\n  kubectl create rolebinding differently-bob-edit --clusterrole=edit --user=bob --namespace=team-c\n"}, nil},
		{"a viewer reads", viewer, kubeUse{Namespace: "team-c"}, []string{
			"the built-in view role reads no Secrets",
			"kubectl create role differently-releases --verb=get,list --resource=secrets --namespace=team-c\n  kubectl create rolebinding differently-bob-releases --role=differently-releases --user=bob --namespace=team-c\n",
			"These let bob read every Secret in team-c"}, []string{"--clusterrole=edit"}},
		{"a service account", errors.New(`deployments.apps is forbidden: User "system:serviceaccount:team-c:runner" cannot get resource "deployments" in API group "apps" in the namespace "team-c"`), kubeUse{Namespace: "team-c"}, []string{
			"Kubernetes user system:serviceaccount:team-c:runner may not get deployments.apps in namespace team-c.",
			"kubectl create rolebinding differently-team-c-runner-view --clusterrole=view --serviceaccount=team-c:runner --namespace=team-c"}, nil},
		{"GKE's Cloud IAM hint", errors.New(`deployments.apps is forbidden: User "dev-runner@acme-prod.iam.gserviceaccount.com" cannot create resource "deployments" in API group "apps" in the namespace "notes": requires one of ["container.deployments.create"] permission(s) in Cloud IAM or a Kubernetes RBAC role`), kubeUse{Namespace: "notes", Writes: true}, []string{
			"Kubernetes user dev-runner@acme-prod.iam.gserviceaccount.com may not create deployments.apps in namespace notes.",
			`GKE also allows it through Cloud IAM, with one of the permissions ["container.deployments.create"] on the project.`,
			"--user=dev-runner@acme-prod.iam.gserviceaccount.com --namespace=notes"}, nil},
		{"the cluster scope", errors.New(`Error from server (Forbidden): clusterroles.rbac.authorization.k8s.io "x" is forbidden: User "alice" cannot get resource "clusterroles" in API group "rbac.authorization.k8s.io" at the cluster scope`), kubeUse{Namespace: "notes", Writes: true}, []string{
			"Kubernetes user alice may not get clusterroles.rbac.authorization.k8s.io, which belong to no namespace",
			"A cluster admin does this step"}, []string{"kubectl create"}},
		// The ingress controller's namespace, which a trial address reads:
		// only the refused verb on the refused object, never edit there.
		{"another namespace's object", errors.New(`Error from server (Forbidden): services "traefik" is forbidden: User "alice" cannot get resource "services" in API group "" in the namespace "differently-ingress"`), kubeUse{Namespace: "notes", Writes: true}, []string{
			"Kubernetes user alice may not get services in namespace differently-ingress. It is not the stack's namespace notes, so the commands allow only that: get on services traefik.",
			"kubectl create role differently-get-services-traefik --verb=get --resource=services --resource-name=traefik --namespace=differently-ingress",
			"kubectl create rolebinding differently-alice-get-services-traefik --role=differently-get-services-traefik --user=alice --namespace=differently-ingress"}, []string{"--clusterrole=edit", "--clusterrole=view"}},
		{"another namespace, no object", errors.New(`secrets is forbidden: User "alice" cannot list resource "secrets" in API group "" in the namespace "differently-ingress"`), kubeUse{Namespace: "notes", Writes: true}, []string{
			"A cluster admin decides this step: it is not the stack's namespace notes, so no role is suggested for it."}, []string{"kubectl create", "To fix it"}},
		// The updater in the cluster: its own Role, which apply puts back.
		{"the updater", viewer, kubeUse{Namespace: "team-c", Writes: true, Updater: "notes"}, []string{
			"The updater of stack notes was refused: Kubernetes user bob may not list secrets in namespace team-c.",
			"The updater's Role or a binding is missing or changed: differently diff names it, and differently apply --stack notes puts it back."}, []string{"kubectl create", "edit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := kubeAccess(t.Context(), tc.err, tc.use)
			if asSignIn(got) == nil {
				t.Fatalf("not read as a refusal: %v", got)
			}
			for _, w := range tc.want {
				if !strings.Contains(got.Error(), w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(got.Error(), w) {
					t.Errorf("says %q:\n%s", w, got)
				}
			}
		})
	}
	if other := errors.New("helm could not read the cluster: no answer in 30s"); kubeAccess(t.Context(), other, kubeUse{Writes: true}) != other {
		t.Error("an error that is no refusal is kept as it is")
	}
	// Making a role grants rights, which edit cannot give: the caller's
	// own way on (a cluster admin applies the stack once) is kept.
	grant := errors.New(`install the updater of notes: roles.rbac.authorization.k8s.io "notes-updater" is forbidden: User "alice" cannot create resource "roles" in API group "rbac.authorization.k8s.io" in the namespace "notes". The updater's ClusterRole and ClusterRoleBinding belong to no namespace`)
	if kubeAccess(t.Context(), grant, kubeUse{Namespace: "notes", Writes: true}) != grant {
		t.Error("a refused role is said as a role binding to ask for")
	}
}

// A viewer's diff and status say which role is missing and what a cluster
// admin runs, not Helm's "secrets is forbidden".
func TestAViewerIsToldWhichRoleDiffAndStatusNeed(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.release, f.version = map[string]any{}, "1.4.2"
	f.forbidden = `Error: list: failed to list: secrets is forbidden: User "bob" cannot list resource "secrets" in API group "" in the namespace "notes"`
	f.namespaces = []string{"notes"}
	file := setup(t, "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: oci://ghcr.io/acme/charts/notes\n    version: 1.4.2\n"+evaluation)

	// diff only reads: a viewer is never told to bind edit.
	out, _, _ := runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "Kubernetes user bob may not list secrets in namespace notes.") || !strings.Contains(out, "To fix it, a cluster admin runs:") ||
		!strings.Contains(out, "kubectl create role differently-releases --verb=get,list --resource=secrets --namespace=notes") || strings.Contains(out, "--clusterrole=edit") {
		t.Errorf("diff as a viewer:\n%s", out)
	}
	// apply deploys: the edit role in the stack's namespace.
	out, errOut, aerr := runCLI(t, "", "apply", "-f", file)
	if !strings.Contains(out, "kubectl create rolebinding differently-bob-edit --clusterrole=edit --user=bob --namespace=notes") {
		t.Errorf("apply as a viewer: %v\n%s\n%s", aerr, out, errOut)
	}
	out, _, _ = runCLI(t, "", "status", "-f", file)
	if !strings.Contains(out, "notes on kubectl context lab: could not be read: Kubernetes user bob may not list secrets in namespace notes.") ||
		!strings.Contains(out, "kubectl create role differently-releases --verb=get,list --resource=secrets --namespace=notes") {
		t.Errorf("status as a viewer:\n%s", out)
	}

	// A role bound in another namespace: the stack's namespace may be
	// missing, which a cluster admin makes before binding a role in it.
	f.forbidden = strings.ReplaceAll(f.forbidden, `"bob"`, `"alice"`)
	f.namespaces = nil
	out, _, _ = runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "Namespace notes does not exist, and making one is a cluster admin's step.") ||
		!strings.Contains(out, "To fix it, a cluster admin runs:\n      kubectl create namespace notes\n      kubectl create role differently-releases") {
		t.Errorf("diff into a missing namespace:\n%s", out)
	}
	f.namespaceRefused = map[string]string{"notes": `Error from server (Forbidden): namespaces "notes" is forbidden: User "alice" cannot get resource "namespaces" in API group "" in the namespace "notes"`}
	out, _, _ = runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "Whether namespace notes exists cannot be read from kubectl context lab either.") ||
		!strings.Contains(out, "      kubectl get namespace notes >/dev/null 2>&1 || kubectl create namespace notes\n      kubectl create role differently-releases") {
		t.Errorf("diff into a namespace alice cannot see:\n%s", out)
	}
}

// A chart that renders a ClusterRole is refused in diff, before apply
// writes anything, when the stack's context may not create one; a context
// that may goes on.
func TestAClusterRoleTheContextMayNotMakeStopsDiffFirst(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.rendered = "---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: notes-reader\n---\napiVersion: v1\nkind: Service\nmetadata:\n  name: notes\n"
	f.mayNot = map[string]bool{"create clusterroles.rbac.authorization.k8s.io": true}
	file := setup(t, "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: oci://ghcr.io/acme/charts/notes\n    version: 1.4.2\n"+evaluation)

	out, _, _ := runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "kubectl context lab may not make them: ClusterRole (create).") ||
		!strings.Contains(out, "A cluster admin applies this stack") {
		t.Errorf("diff:\n%s", out)
	}
	f.ran = nil
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "may not make them: ClusterRole (create).") {
		t.Errorf("apply was not refused: %v\n%s", err, out)
	}
	for _, command := range f.ran {
		if strings.HasPrefix(command, "helm upgrade") || strings.HasSuffix(command, " apply -f -") {
			t.Errorf("apply ran %q though the plan was refused", command)
		}
	}

	f.mayNot = nil
	out, _, _ = runCLI(t, "", "diff", "-f", file)
	if strings.Contains(out, "! stack/notes") || !strings.Contains(out, "+ stack/notes") {
		t.Errorf("diff with a context that may make a ClusterRole:\n%s", out)
	}
}

// cloud ingress keeps the whole refusal, which names who may not read
// what, and says a cluster admin installs the ingress.
func TestCloudIngressSaysAClusterAdminInstallsIt(t *testing.T) {
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		return "", errors.New(`Error from server (Forbidden): ingressclasses.networking.k8s.io "differently" is forbidden: User "alice" cannot get resource "ingressclasses" in API group "networking.k8s.io" at the cluster scope`)
	}
	_, _, err := runCLI(t, "", "cloud", "ingress", "--context", "alice-edit")
	if err == nil || !strings.Contains(err.Error(), "Kubernetes user alice may not get ingressclasses.networking.k8s.io, which belong to no namespace") ||
		!strings.Contains(err.Error(), "a cluster admin installs them") {
		t.Errorf("cloud ingress as alice: %v", err)
	}
}

// A failed apply step keeps its own words and gets the fix diff and
// update give: never edit outside the stack's namespace, and the caller's
// way on for a refused role.
func TestAFailedApplyStepKeepsItsWordsAndGetsTheFix(t *testing.T) {
	use := kubeUse{Namespace: "notes", Writes: true}
	step := errors.New(`create the namespace notes: namespaces "notes" is forbidden: User "alice" cannot create resource "namespaces" in API group "" at the cluster scope`)
	got := stepAccess(t.Context(), step, use)
	if s := asSignIn(got); s == nil || s.Problem != step.Error() || !strings.Contains(got.Error(), "A cluster admin does this step") || len(s.Commands) != 0 {
		t.Errorf("namespace: %v", got)
	}
	ingress := errors.New(`read the ingress address: services "traefik" is forbidden: User "alice" cannot get resource "services" in API group "" in the namespace "differently-ingress"`)
	if got := stepAccess(t.Context(), ingress, use).Error(); strings.Contains(got, "--clusterrole=edit") || !strings.Contains(got, "--resource-name=traefik --namespace=differently-ingress") {
		t.Errorf("ingress: %s", got)
	}
	role := errors.New(`install the updater of notes: roles.rbac.authorization.k8s.io "notes-updater" is forbidden: User "alice" cannot create resource "roles" in API group "rbac.authorization.k8s.io" in the namespace "notes". The updater's ClusterRole and ClusterRoleBinding belong to no namespace, and its Role grants everything in notes, so only someone with those rights can create them: a cluster admin applies this stack once`)
	if got := stepAccess(t.Context(), role, use); got != role {
		t.Errorf("the updater's role: %v", got)
	}
}
