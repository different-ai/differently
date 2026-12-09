package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	githubactions "github.com/different-ai/differently/deploy/github-actions"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform/healthjob"
	"github.com/different-ai/differently/internal/tfrun"
	"sigs.k8s.io/yaml"
)

// The goldens of differently setup ci github, one per cloud. Refresh them
// with
//
//	DIFFERENTLY_UPDATE_GOLDEN=1 go test ./cmd/differently -run TestSetupCIGitHubGoldens

const ciSum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var ciSetupFiles = map[string]string{
	"aws": `version: 2
installation: acme
targets:
  prod:
    cloud: aws
    account: "123456789012"
    location: eu-west-1
    profile: alice
dns:
  # Read by the diff role: the same sign-in as the target.
  acme:
    provider: route53
    profile: alice
    zoneId: ZACME
    zone: acme.com
    stack: notes
  # Read with a token: left out.
  notes-io:
    provider: cloudflare
    zoneId: 023e105f4ecef8ad9ca31a8372d0c353
    zone: notes.io
    stack: notes
stacks:
  # The notes application.
  notes:
    target: prod
    runsOn: ecs
    release: oci://ghcr.io/acme/charts/notes
    version: 1.4.2
    needs:
      database: {existing: env:NOTES_DATABASE_URL}
    secrets:
      SMTP_PASSWORD: env:NOTES_SMTP_PASSWORD
    registry: {username: env:GHCR_USER, password: env:GHCR_TOKEN}
`,
	"gcp": `version: 2
installation: acme
targets:
  data:
    cloud: gcp
    account: acme-data
    location: us-central1
    identity: alice@acme.com
dns:
  data:
    provider: google
    project: acme-data
    managedZone: acme
    zone: acme.com
    stack: wiki
  shared:
    provider: google
    project: acme-dns
    managedZone: acme-io
    zone: acme.io
    stack: wiki
stacks:
  wiki:
    target: data
    runsOn: cloud-run
    release: oci://ghcr.io/acme/charts/wiki
    version: 2.0.0
    secrets:
      OAUTH_CLIENT_SECRET: env:WIKI_OAUTH_SECRET
`,
	"azure": `version: 2
installation: acme
targets:
  eu:
    cloud: azure
    account: 00000000-0000-0000-0000-000000000001
    location: westeurope
    resourceGroup: acme-eu
dns:
  eu:
    provider: azure
    subscription: 00000000-0000-0000-0000-000000000001
    resourceGroup: acme-eu
    zone: acme.eu
    stack: board
  apex:
    provider: route53
    zoneId: ZAPEX
    zone: acme.com
    stack: board
stacks:
  board:
    target: eu
    runsOn: container-apps
    release: oci://ghcr.io/acme/charts/board
    version: 0.3.1
`,
}

// ciRepo is a git repository's folder holding the setup file.
func ciRepo(t *testing.T, body string) (dir, file string) {
	t.Helper()
	dir = t.TempDir()
	file = filepath.Join(dir, "differently.yaml")
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, file
}

func setupCI(t *testing.T, dir, file string, more ...string) (string, error) {
	t.Helper()
	args := append([]string{"setup", "ci", "github", "-f", file, "--dir", dir, "--repository", "acme/infra", "--release", "v0.1.0-rc.7", "--sha256", ciSum}, more...)
	out, _, err := runCLI(t, "", args...)
	return out, err
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSetupCIGitHubGoldens(t *testing.T) {
	for cloud, body := range ciSetupFiles {
		t.Run(cloud, func(t *testing.T) {
			dir, file := ciRepo(t, body)
			out, err := setupCI(t, dir, file)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for name, got := range map[string]string{
				"differently-stacks.yml": readFile(t, filepath.Join(dir, ciWorkflowPath)),
				"output.txt":             out,
				"differently.yaml":       readFile(t, file),
			} {
				golden := filepath.Join("testdata", "ci", cloud, name)
				if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
					if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if want := readFile(t, golden); got != want {
					t.Errorf("%s differs from %s (rerun with DIFFERENTLY_UPDATE_GOLDEN=1):\n%s", name, golden, got)
				}
			}
			// The kit beside it is this repository's own.
			if readFile(t, filepath.Join(dir, githubactions.SignInPath)) != string(githubactions.SignIn) ||
				readFile(t, filepath.Join(dir, githubactions.FetchReleasePath)) != string(githubactions.FetchRelease) {
				t.Error("the kit written is not deploy/github-actions")
			}
			if fi, err := os.Stat(filepath.Join(dir, githubactions.FetchReleasePath)); err != nil || fi.Mode().Perm()&0o100 == 0 {
				t.Errorf("fetch-release.sh is not executable: %v", err)
			}
			// The setup file still loads, with ci on the stack.
			m, err := manifest.Load(file)
			if err != nil {
				t.Fatal(err)
			}
			for name, s := range m.Stacks {
				if s.CI == nil || s.CI.GitHub != "acme/infra" || s.CI.BranchOf() != "main" {
					t.Errorf("stack %s: ci = %+v", name, s.CI)
				}
			}
			// Again: nothing changes.
			again, err := setupCI(t, dir, file)
			if err != nil || strings.Contains(again, "Wrote") || strings.Contains(again, "Updated") || strings.Contains(again, ": ci") {
				t.Errorf("running again changed something (%v):\n%s", err, again)
			}
			lintWorkflow(t, dir)
		})
	}
}

// lintWorkflow runs actionlint, with shellcheck when it is installed, on the
// written workflow, where it finds the sign-in action beside it.
func lintWorkflow(t *testing.T, dir string) {
	t.Helper()
	lint, err := exec.LookPath("actionlint")
	if err != nil {
		t.Log("actionlint is not installed: the workflow is not linted")
		return
	}
	cmd := exec.Command(lint, ciWorkflowPath)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("actionlint: %v\n%s", err, out)
	}
}

func TestTheKitsOwnWorkflowLints(t *testing.T) {
	lint, err := exec.LookPath("actionlint")
	if err != nil {
		t.Skip("actionlint is not installed")
	}
	cmd := exec.Command(lint, "deploy/github-actions/differently.yml")
	cmd.Dir = filepath.Join("..", "..")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("actionlint: %v\n%s", err, out)
	}
}

// Every trust names the repository and the branch, or the repository's
// pull requests, exactly: never a wildcard.
func TestTheTrustIsScopedToTheRepositoryAndBranch(t *testing.T) {
	for cloud, body := range ciSetupFiles {
		m, err := manifest.Load(setup(t, body))
		if err != nil {
			t.Fatal(err)
		}
		s, err := planCI(m, manifest.Names(m.Stacks), "acme/infra", "release/2026", "differently.yaml", "0.1.0-rc.7", ciSum)
		if err != nil {
			t.Fatal(err)
		}
		ct := s.Targets[0]
		if ct.Plan.Subject != "repo:acme/infra:pull_request" || ct.Apply.Subject != "repo:acme/infra:ref:refs/heads/release/2026" {
			t.Errorf("%s: subjects %q and %q", cloud, ct.Plan.Subject, ct.Apply.Subject)
		}
		commands := ciTrustCommands(s, ct)
		all := strings.Join(slices.Concat(commands...), "\n")
		if strings.Contains(all, "*") {
			t.Errorf("%s: a wildcard in the trust:\n%s", cloud, all)
		}
		subjects := 0
		for _, c := range commands {
			line := strings.Join(c, " ")
			switch {
			case cloud == "aws" && slices.Contains(c, "create-role"):
				doc := c[slices.Index(c, "--assume-role-policy-document")+1]
				var policy struct {
					Statement []struct {
						Principal struct{ Federated string }
						Condition map[string]map[string]string
					}
				}
				if err := json.Unmarshal([]byte(doc), &policy); err != nil || len(policy.Statement) != 1 {
					t.Fatalf("aws: %v %s", err, doc)
				}
				st := policy.Statement[0]
				eq := st.Condition["StringEquals"]
				if len(st.Condition) != 1 || eq["token.actions.githubusercontent.com:aud"] != "sts.amazonaws.com" ||
					(eq["token.actions.githubusercontent.com:sub"] != ct.Plan.Subject && eq["token.actions.githubusercontent.com:sub"] != ct.Apply.Subject) ||
					st.Principal.Federated != "arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com" {
					t.Errorf("aws: the role's trust is not exact: %s", doc)
				}
				subjects++
			case cloud == "gcp" && slices.Contains(c, "create-oidc"):
				if !slices.Contains(c, "--attribute-condition=assertion.repository == 'acme/infra'") {
					t.Errorf("gcp: the provider accepts more than the repository: %s", line)
				}
			case cloud == "gcp" && slices.Contains(c, "add-iam-policy-binding"):
				if !slices.Contains(c, "--member="+gcpPrincipal(gcpProjectNumberVar, ct.Plan.Subject)) && !slices.Contains(c, "--member="+gcpPrincipal(gcpProjectNumberVar, ct.Apply.Subject)) {
					t.Errorf("gcp: the binding is not one subject: %s", line)
				}
				subjects++
			case cloud == "azure" && slices.Contains(c, "federated-credential"):
				at := slices.Index(c, "--subject")
				if c[at+1] != ct.Plan.Subject && c[at+1] != ct.Apply.Subject {
					t.Errorf("azure: the credential is not one subject: %s", line)
				}
				subjects++
			}
		}
		if subjects != 2 {
			t.Errorf("%s: %d identities trust a subject, want 2:\n%s", cloud, subjects, all)
		}
	}

	// A wildcard is refused wherever it could come in.
	dir, file := ciRepo(t, ciSetupFiles["aws"])
	for _, flags := range [][]string{{"--repository", "acme/*"}, {"--branch", "release/*"}, {"--branch", "refs/heads/main"}} {
		args := append([]string{"setup", "ci", "github", "-f", file, "--dir", dir, "--repository", "acme/infra", "--release", "v0.1.0-rc.7", "--sha256", ciSum}, flags...)
		if out, _, err := runCLI(t, "", args...); err == nil {
			t.Errorf("%v was taken:\n%s", flags, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ciWorkflowPath)); err == nil {
		t.Error("a refused setup wrote the workflow")
	}
	for _, bad := range []string{"ci: {github: acme/*}", "ci: {github: acme/infra, branch: \"*\"}", "ci: {github: acme}"} {
		body := strings.Replace(ciSetupFiles["azure"], "    version: 0.3.1\n", "    version: 0.3.1\n    "+bad+"\n", 1)
		if _, err := manifest.Load(setup(t, body)); err == nil || !strings.Contains(err.Error(), "ci.") {
			t.Errorf("%s loads: %v", bad, err)
		}
	}
}

// The comment the diff job posts keeps diff's last line, where it sums up
// and names the stacks whose secrets it did not compare, however long the
// diff is: the step itself runs here in bash, with a fake gh.
func TestTheDiffCommentKeepsTheLastLine(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	dir, file := ciRepo(t, ciSetupFiles["aws"])
	if out, err := setupCI(t, dir, file); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct{ Name, Run string }
		}
	}
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(dir, ciWorkflowPath))), &wf); err != nil {
		t.Fatal(err)
	}
	script := ""
	for _, st := range wf.Jobs["diff-prod"].Steps {
		if st.Name == "Post the diff on the pull request" {
			script = st.Run
		}
	}
	if script == "" {
		t.Fatal("the diff job has no step that posts the comment")
	}
	bin, tmp := t.TempDir(), t.TempDir()
	posted := filepath.Join(tmp, "posted.md")
	// gh api finds no earlier comment; gh pr comment keeps the body.
	fakeGH := "#!/bin/sh\nif [ \"$1 $2\" = \"pr comment\" ]; then\n  while [ $# -gt 0 ]; do [ \"$1\" = --body-file ] && cp \"$2\" \"$POSTED\"; shift; done\nfi\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	last := "secrets: not compared for stack notes, which this identity may not read; apply compares them"
	for _, lines := range []int{3, 6000} {
		var diff strings.Builder
		for i := range lines {
			fmt.Fprintf(&diff, "    ~ line %05d of what a merge applies, long enough to fill a comment\n", i)
		}
		diff.WriteString(last + "\n")
		if err := os.WriteFile(filepath.Join(tmp, "diff.txt"), []byte(diff.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Remove(posted)
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"RUNNER_TEMP="+tmp, "POSTED="+posted, "GITHUB_REPOSITORY=acme/infra", "PR=7", "CODE=0", "GH_TOKEN=unused")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%d lines: the step failed: %v\n%s", lines, err, out)
		}
		body := readFile(t, posted)
		if len(body) > 65536 || !strings.Contains(body, "\n"+last+"\n") || !strings.Contains(body, "    ~ line 00000 ") {
			t.Errorf("%d lines: %d characters, without the first or last line:\n%.400s", lines, len(body), body)
		}
		// Every line in the fence is one diff wrote, or the note on the cut.
		_, fenced, _ := strings.Cut(body, "````text\n")
		fenced, _, _ = strings.Cut(fenced, "\n````")
		cut := false
		for _, l := range strings.Split(strings.TrimSuffix(fenced, "\n"), "\n") {
			switch {
			case strings.HasPrefix(l, "[... the middle is cut"):
				cut = true
			case l != last && !regexp.MustCompile(`^    ~ line \d{5} of what a merge applies, long enough to fill a comment$`).MatchString(l):
				t.Errorf("%d lines: a line diff did not write: %q", lines, l)
			}
		}
		if cut != (lines > 3) {
			t.Errorf("%d lines: cut %v", lines, cut)
		}
	}
}

func TestSetupCIRefusesAStackTheUpdaterKeeps(t *testing.T) {
	body := strings.Replace(ciSetupFiles["azure"], "    version: 0.3.1\n",
		"    version: ^0.3.1\n    # Kept up to date at night.\n    updates:\n      auto: true\n      window: {days: [sat], start: \"02:00\", hours: 3, timeZone: UTC}\n", 1)
	dir, file := ciRepo(t, body)
	out, err := setupCI(t, dir, file)
	if err == nil || !strings.Contains(err.Error(), "stack board is kept up to date by the updater in its cluster (updates.auto)") || !strings.Contains(err.Error(), "--move: it takes updates.auto out of the setup file, and the workflow's first apply removes the updater from the cluster") {
		t.Fatalf("not refused (%v):\n%s", err, out)
	}
	// An updater of the person's own, such as a scheduled workflow that runs
	// differently update --due, is the updater too. Nothing in a cluster is
	// left to remove: the runner leaves a stack without updates.auto alone.
	external := strings.Replace(body, "      auto: true\n", "      auto: true\n      runner: external\n", 1)
	extDir, extFile := ciRepo(t, external)
	if out, err := setupCI(t, extDir, extFile); err == nil ||
		!strings.Contains(err.Error(), "stack board is kept up to date by the updater (differently update --due, run on a schedule of yours: updates.runner: external) (updates.auto)") ||
		!strings.Contains(err.Error(), "differently update --due leaves a stack without it alone, so the job that runs it stops moving this stack once it reads the file") ||
		strings.Contains(err.Error(), "cluster") {
		t.Errorf("an external updater (%v):\n%s", err, out)
	}
	if readFile(t, file) != body {
		t.Error("a refusal changed the setup file")
	}
	if _, err := os.Stat(filepath.Join(dir, ciWorkflowPath)); err == nil {
		t.Error("a refusal wrote the workflow")
	}

	// --move takes it from the updater: updates.auto goes, the rest of the
	// entry and its comments stay, and ci comes.
	out, err = setupCI(t, dir, file, "--move")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "stack board: ci, updates.auto removed") {
		t.Errorf("the move is not said:\n%s", out)
	}
	moved := readFile(t, file)
	if strings.Contains(moved, "auto:") || !strings.Contains(moved, "# Kept up to date at night.") || !strings.Contains(moved, "window:") || !strings.Contains(moved, "github: acme/infra") {
		t.Errorf("the move:\n%s", moved)
	}
	if _, err := os.Stat(filepath.Join(dir, ciWorkflowPath)); err != nil {
		t.Error("the move wrote no workflow")
	}

	// The file itself refuses both.
	both := strings.Replace(body, "    updates:\n", "    ci: {github: acme/infra}\n    updates:\n", 1)
	if _, err := manifest.Load(setup(t, both)); err == nil || !strings.Contains(err.Error(), "a stack uses one or the other") {
		t.Errorf("ci and updates.auto load together: %v", err)
	}

	// A stack another repository deploys is left to it.
	other := strings.Replace(ciSetupFiles["azure"], "    version: 0.3.1\n", "    version: 0.3.1\n    ci: {github: acme/other}\n", 1)
	dir, file = ciRepo(t, other)
	if _, err := setupCI(t, dir, file, "--stack", "board"); err == nil || !strings.Contains(err.Error(), "deployed from GitHub Actions in acme/other") {
		t.Errorf("another repository's stack was taken: %v", err)
	}
}

// On a container service diff reads a stack's registry sign-in, to compare
// it with what the platform keeps, so on every cloud the diff job gets the
// registry's references, and they are not printed as apply only.
func TestTheDiffJobGetsTheRegistrySignIn(t *testing.T) {
	for cloud, target := range map[string]string{"aws": "prod", "gcp": "data", "azure": "eu"} {
		body := ciSetupFiles[cloud]
		if !strings.Contains(body, "    registry: ") {
			body += "    registry: {username: env:GHCR_USER, password: env:GHCR_TOKEN}\n"
		}
		dir, file := ciRepo(t, body)
		out, err := setupCI(t, dir, file)
		if err != nil {
			t.Fatalf("%s: %v\n%s", cloud, err, out)
		}
		workflow := readFile(t, filepath.Join(dir, ciWorkflowPath))
		diffJob, applyJob, ok := strings.Cut(workflow, "  apply-"+target+":")
		if !ok || !strings.Contains(diffJob, "  diff-"+target+":") {
			t.Fatalf("%s: no diff and apply jobs for %s:\n%s", cloud, target, workflow)
		}
		for _, env := range []string{"GHCR_USER", "GHCR_TOKEN"} {
			fill := env + ": ${{ secrets." + env + " }}"
			if !strings.Contains(diffJob, fill) || !strings.Contains(applyJob, fill) {
				t.Errorf("%s: %s is not given to both jobs:\n%s", cloud, env, workflow)
			}
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "gh secret set "+env+" ") && strings.Contains(line, "apply only") {
					t.Errorf("%s: %q", cloud, line)
				}
			}
			if !strings.Contains(out, "gh secret set "+env+" ") {
				t.Errorf("%s: no gh secret set %s:\n%s", cloud, env, out)
			}
		}
	}
}

func TestNoSecretValueInAnyGeneratedFile(t *testing.T) {
	values := map[string]string{
		"NOTES_DATABASE_URL":  "mysql://notes:db-value-7f3a@db.internal/notes",
		"NOTES_SMTP_PASSWORD": "smtp-value-91c2",
		"GHCR_USER":           "registry-user-55d0",
		"GHCR_TOKEN":          "registry-token-ab12",
	}
	for k, v := range values {
		t.Setenv(k, v)
	}
	dir, file := ciRepo(t, ciSetupFiles["aws"])
	out, err := setupCI(t, dir, file)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	everything := out
	for _, path := range []string{ciWorkflowPath, githubactions.SignInPath, githubactions.FetchReleasePath, "differently.yaml"} {
		everything += readFile(t, filepath.Join(dir, path))
	}
	for k, v := range values {
		if strings.Contains(everything, v) {
			t.Errorf("the value of %s is in what was written", k)
		}
		if !strings.Contains(everything, k+": ${{ secrets."+k+" }}") {
			t.Errorf("%s is not filled from the repository's secret", k)
		}
	}
	// diff gets what it compares; only apply gets the stack's own secrets.
	workflow := readFile(t, filepath.Join(dir, ciWorkflowPath))
	diffJob, applyJob, _ := strings.Cut(workflow, "  apply-prod:")
	if strings.Contains(diffJob, "NOTES_SMTP_PASSWORD") || !strings.Contains(diffJob, "NOTES_DATABASE_URL: ${{ secrets.NOTES_DATABASE_URL }}") ||
		!strings.Contains(applyJob, "NOTES_SMTP_PASSWORD: ${{ secrets.NOTES_SMTP_PASSWORD }}") {
		t.Errorf("the jobs' secrets:\n%s", workflow)
	}

	// A reference to a file, or to the server's stored secrets, is refused:
	// in CI a value never comes from a file in the repository.
	for _, ref := range []string{"file:./notes-db-url", "secret:notes-db"} {
		dir, file := ciRepo(t, strings.Replace(ciSetupFiles["aws"], "env:NOTES_DATABASE_URL", ref, 1))
		if _, err := setupCI(t, dir, file); err == nil || !strings.Contains(err.Error(), "needs.database.existing") || !strings.Contains(err.Error(), "is not env:NAME") {
			t.Errorf("%s was taken: %v", ref, err)
		}
	}
	dir, file = ciRepo(t, strings.Replace(ciSetupFiles["aws"], "env:NOTES_SMTP_PASSWORD", "env:GITHUB_TOKEN", 1))
	if _, err := setupCI(t, dir, file); err == nil || !strings.Contains(err.Error(), "names no variable a GitHub secret can fill") {
		t.Errorf("env:GITHUB_TOKEN was taken: %v", err)
	}
}

func TestSetupCIReadsTheRepositoryFromGit(t *testing.T) {
	for remote, want := range map[string]string{
		"git@github.com:acme/infra.git\n":     "acme/infra",
		"https://github.com/acme/infra":       "acme/infra",
		"https://github.com/acme/infra.git/":  "acme/infra",
		"ssh://git@github.com/acme/infra.git": "acme/infra",
	} {
		if got, err := githubRepositoryOf(remote); err != nil || got != want {
			t.Errorf("%q: %q %v", remote, got, err)
		}
	}
	for _, remote := range []string{"https://gitlab.com/acme/infra.git", "git@github.com:acme.git", ""} {
		if got, err := githubRepositoryOf(remote); err == nil {
			t.Errorf("%q read as %q", remote, got)
		}
	}
}

func TestACISignInLeavesOutAPersonsProfileAndAccount(t *testing.T) {
	m, err := manifest.Load(setup(t, strings.Replace(ciSetupFiles["aws"], "dns:\n", "  data: {cloud: gcp, account: acme-data, location: us-central1, identity: alice@acme.com}\ndns:\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := infraFromManifest(m)
	if err != nil || f.Targets[1].Profile != "alice" || f.Targets[0].Identity != "alice@acme.com" {
		t.Fatalf("outside a workflow the sign-ins are kept: %+v %v", f.Targets, err)
	}
	if s, err := dnsEntry(m, "acme"); err != nil || s.Profile != "alice" {
		t.Fatalf("outside a workflow a DNS entry keeps its profile: %+v %v", s, err)
	}
	t.Setenv(cloudSignInEnv, cloudSignInEnvironment)
	f, err = infraFromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	// A Route 53 entry's profile is a person's sign-in too.
	if s, err := dnsEntry(m, "acme"); err != nil || s.Profile != "" || s.ZoneID != "ZACME" {
		t.Errorf("in a workflow a DNS entry keeps a person's profile: %+v %v", s, err)
	}
	for _, tg := range f.Targets {
		if tg.Profile != "" || tg.Identity != "" || tg.Account == "" {
			t.Errorf("in a workflow target %s keeps a person's sign-in or loses its account: %+v", tg.Name, tg)
		}
	}
	if args := awsArgs(f.Targets[1], "aws", "sts", "get-caller-identity"); slices.Contains(args, "--profile") {
		t.Errorf("aws still gets a profile: %v", args)
	}
	t.Setenv(cloudSignInEnv, "yes")
	if _, err := infraFromManifest(m); err == nil || !strings.Contains(err.Error(), "its only value is environment") {
		t.Errorf("another value was taken: %v", err)
	}
}

// ciStack is a stack on the fake cluster, with ci when ci is not "".
func ciStack(chartDir, ci string) string {
	return stackFile(chartDir, evaluation+ci)
}

// inGitHubRun sets every variable a run is read from, so a test never
// depends on what TestMain or the machine left.
func inGitHubRun(t *testing.T, repo, ref string) {
	inGitHubPullRequest(t, repo, ref, "")
}

// inGitHubPullRequest is a run for a pull request into base: GitHub sets
// GITHUB_BASE_REF only then.
func inGitHubPullRequest(t *testing.T, repo, ref, base string) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_REPOSITORY", repo)
	t.Setenv("GITHUB_REF", ref)
	t.Setenv("GITHUB_BASE_REF", base)
}

func outsideGitHub(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GITHUB_REPOSITORY", "")
	t.Setenv("GITHUB_REF", "")
	t.Setenv("GITHUB_BASE_REF", "")
}

func TestDiffSaysWhatDeploysAStack(t *testing.T) {
	needHelm(t)
	realServer(t)
	outsideGitHub(t)
	newFakeCluster(t, "lab")
	out := mustCLI(t, "diff", "-f", setup(t, ciStack(notesChart(t), "    ci: {github: acme/infra}\n")))
	if !strings.Contains(out, "deploys: from GitHub Actions in acme/infra, when a change merges to main (ci); no updater") {
		t.Errorf("diff does not say CI deploys the stack:\n%s", out)
	}
	out = mustCLI(t, "diff", "-f", setup(t, ciStack(notesChart(t), "")))
	if strings.Contains(out, "deploys:") {
		t.Errorf("a stack a person applies says something deploys it:\n%s", out)
	}
	if line := deploysLine(manifestStack(t, "    version: ^1.4.2\n    updates: {auto: true}\n")); !strings.Contains(line, "the updater in the cluster moves it within ^1.4.2") {
		t.Errorf("the updater's line: %q", line)
	}
	if line := deploysLine(manifestStack(t, "    version: ^1.4.2\n    updates: {auto: true, runner: external}\n")); line != "deploys: the updater, differently update --due run on a schedule of yours (updates.runner: external), moves it within ^1.4.2 in its window (updates.auto); not from a repository" {
		t.Errorf("the external updater's line: %q", line)
	}
}

func manifestStack(t *testing.T, rest string) chart.Stack {
	t.Helper()
	m, err := manifest.Load(setup(t, "version: 2\ninstallation: acme\nstacks:\n  notes:\n    context: lab\n    release: oci://ghcr.io/acme/charts/notes\n"+rest))
	if err != nil {
		t.Fatal(err)
	}
	return m.Stacks["notes"]
}

// A workflow run deploys only the stacks whose ci names its repository,
// and applies only on their branch.
func TestAGitHubRunTouchesOnlyItsOwnStacks(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	chartDir := notesChart(t)

	inGitHubRun(t, "acme/infra", "refs/pull/7/merge")
	out, _, err := runCLI(t, "", "diff", "-f", setup(t, ciStack(chartDir, "")), "--stack", "notes")
	if err != nil || !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "has no ci naming it") {
		t.Errorf("a stack without ci was planned in a run (%v):\n%s", err, out)
	}
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, ciStack(chartDir, "    ci: {github: acme/other}\n")))
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "deployed from GitHub Actions in acme/other, and this run is in acme/infra") {
		t.Errorf("another repository's stack was planned:\n%s", out)
	}
	file := setup(t, ciStack(chartDir, "    ci: {github: acme/infra}\n"))
	out = mustCLI(t, "diff", "-f", file, "--stack", "notes")
	if !strings.Contains(out, "+ stack/notes") || !strings.Contains(out, "deploys: from GitHub Actions in acme/infra") {
		t.Errorf("the run's own stack:\n%s", out)
	}
	// A pull request's run never applies.
	out, _, err = runCLI(t, "", "apply", "-f", file, "--stack", "notes")
	if err == nil || !strings.Contains(err.Error(), "is applied from refs/heads/main of acme/infra, and this run is for refs/pull/7/merge: nothing was changed") {
		t.Errorf("apply in a pull request's run (%v):\n%s", err, out)
	}
	// apply --from keeps the same rules, and names its own stack.
	rendered := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", rendered, "-f", file)
	out, _, err = runCLI(t, "", "apply", "-f", file, "--from", rendered)
	if err == nil || !strings.Contains(err.Error(), "is applied from refs/heads/main of acme/infra, and this run is for refs/pull/7/merge: nothing was changed") {
		t.Errorf("apply --from in a pull request's run (%v):\n%s", err, out)
	}
	bare := setup(t, ciStack(chartDir, ""))
	if _, _, err := runCLI(t, "", "apply", "-f", bare, "--from", rendered); err == nil || !strings.Contains(err.Error(), "has no ci naming it") {
		t.Errorf("apply --from of a stack without ci in a run: %v", err)
	}
	if _, _, err := runCLI(t, "", "apply", "-f", file, "--from", rendered, "--stack", "notes"); err == nil || !strings.Contains(err.Error(), "none of the others can be") {
		t.Errorf("--from with --stack: %v", err)
	}
	if f.upgrades != 0 || len(f.applied) != 0 {
		t.Fatalf("a refused apply reached the cluster: %v", f.applied)
	}
	inGitHubRun(t, "acme/infra", "refs/heads/main")
	mustCLI(t, "apply", "-f", file, "--stack", "notes")
	if f.upgrades != 1 {
		t.Errorf("the merge's apply ran helm %d times", f.upgrades)
	}

	// --stack names a stack the file has.
	if _, _, err := runCLI(t, "", "diff", "-f", file, "--stack", "wiki"); err == nil || !strings.Contains(err.Error(), "has no such stack") {
		t.Errorf("an unknown stack: %v", err)
	}
}

// In a GitHub Actions run, diff and apply --stack and apply --from name a
// stack only when its ci names the run's repository, and the refusal says
// the ci block to write. A run that diffs or applies the whole file checks
// only the stacks that have ci: a stack without one, and a file without
// stacks, are as they are outside a run. Every variable a run is read from
// is set here, never left from the machine.
func TestAGitHubRunNamesOnlyStacksWithCIAndLeavesTheRestAsOutsideOne(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	bare := setup(t, ciStack(notesChart(t), ""))
	outsideGitHub(t)
	rendered := filepath.Join(t.TempDir(), "notes")
	mustCLI(t, "render", "notes", "--out", rendered, "-f", bare)

	for _, run := range []struct{ ref, base, block string }{
		{"refs/heads/main", "", "{github: acme/infra}"},
		{"refs/heads/release", "", "{github: acme/infra, branch: release}"},
		{"refs/pull/7/merge", "release", "{github: acme/infra, branch: release}"},
		{"refs/pull/7/merge", "main", "{github: acme/infra}"},
	} {
		inGitHubPullRequest(t, "acme/infra", run.ref, run.base)
		want := "ci: this is a GitHub Actions run in acme/infra, and the stack has no ci naming it; add `ci: " + run.block + "` to the stack, or run differently setup ci github, which adds it"
		out, _, err := runCLI(t, "", "diff", "-f", bare, "--stack", "notes")
		if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, want) {
			t.Errorf("%s: diff --stack (%v):\n%s", run.ref, err, out)
		}
		out, _, err = runCLI(t, "", "apply", "-f", bare, "--stack", "notes")
		if err == nil || !strings.Contains(out+err.Error(), want) {
			t.Errorf("%s: apply --stack (%v):\n%s", run.ref, err, out)
		}
		out, _, err = runCLI(t, "", "apply", "-f", bare, "--from", rendered)
		if err == nil || !strings.Contains(err.Error(), "stack notes cannot be applied from "+rendered+", and nothing was changed: "+want) {
			t.Errorf("%s: apply --from (%v):\n%s", run.ref, err, out)
		}
	}
	if f.upgrades != 0 || len(f.applied) != 0 {
		t.Fatalf("a refused run reached the cluster: %v", f.applied)
	}

	// The whole file: a stack without ci is planned and applied as outside
	// a run.
	inGitHubPullRequest(t, "acme/infra", "refs/pull/7/merge", "main")
	if out := mustCLI(t, "diff", "-f", bare); !strings.Contains(out, "+ stack/notes") || strings.Contains(out, "! stack/notes") {
		t.Errorf("the whole file's diff in a run:\n%s", out)
	}
	inGitHubRun(t, "acme/infra", "refs/heads/main")
	mustCLI(t, "apply", "-f", bare)
	if f.upgrades != 1 {
		t.Errorf("the whole file's apply in a run ran helm %d times", f.upgrades)
	}

	// A file without stacks, in either shape: diffed on a pull request's
	// run and applied on a push's, as at a terminal.
	for _, file := range []struct{ body, diff, applied string }{
		{firstSetup, "4 to apply.", "Applied 4 change(s)."},
		{"version: 2\ninstallation: acme\npools:\n  private-c: {adapter: fake, trust: private}\n", "+ pool/private-c", "Applied 1 change(s)."},
	} {
		path := setup(t, file.body)
		inGitHubPullRequest(t, "acme/infra", "refs/pull/7/merge", "main")
		if out := mustCLI(t, "diff", "-f", path); !strings.Contains(out, file.diff) {
			t.Errorf("a file without stacks, diffed in a run:\n%s", out)
		}
		inGitHubRun(t, "acme/infra", "refs/heads/main")
		if out := mustCLI(t, "apply", "-f", path); !strings.Contains(out, file.applied) {
			t.Errorf("a file without stacks, applied in a run:\n%s", out)
		}
	}
}

func TestCloudConnectConnectsOnlyAClusterThatIsThere(t *testing.T) {
	file := setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: eu-west-1}\n")
	for _, cluster := range []bool{false, true} {
		answer := awsCloud(cluster)
		oldRun, oldLook, oldInstall := toolRun, toolLook, runInstallCommand
		var connected []string
		toolLook = func(string) (string, error) { return "/usr/bin/true", nil }
		toolRun = func(_ context.Context, name string, args ...string) (string, error) {
			return answer(name + " " + strings.Join(args, " "))
		}
		runInstallCommand = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			connected = append(connected, name+" "+strings.Join(args, " "))
			return nil, nil
		}
		out, _, err := runCLI(t, "", "cloud", "connect", "-f", file, "--target", "prod")
		toolRun, toolLook, runInstallCommand = oldRun, oldLook, oldInstall
		switch {
		case err != nil:
			t.Errorf("cluster %v: %v\n%s", cluster, err, out)
		case !cluster && (len(connected) != 0 || !strings.Contains(out, "has no cluster differently")):
			t.Errorf("no cluster, yet: %v\n%s", connected, out)
		case cluster && (len(connected) != 1 || connected[0] != "aws eks update-kubeconfig --name differently --alias differently-prod --region eu-west-1"):
			t.Errorf("connected %v\n%s", connected, out)
		}
	}
}

// fakeCloudCLI answers a cloud's CLI from a table of command prefixes, and
// records what it ran.
type fakeCloudCLI struct {
	answers map[string]string
	missing []string
	ran     []string
}

func (f *fakeCloudCLI) install(t *testing.T) {
	oldRun, oldLook := toolRun, toolLook
	t.Cleanup(func() { toolRun, toolLook = oldRun, oldLook })
	toolLook = func(string) (string, error) { return "/usr/bin/true", nil }
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		line := name + " " + strings.Join(args, " ")
		f.ran = append(f.ran, line)
		for _, prefix := range f.missing {
			if strings.HasPrefix(line, prefix) {
				return "", errors.New("NoSuchEntity / NOT_FOUND / ResourceNotFound: " + prefix + " was not found")
			}
		}
		best := ""
		for prefix := range f.answers {
			if strings.HasPrefix(line, prefix) && len(prefix) > len(best) {
				best = prefix
			}
		}
		if best == "" {
			return "", errors.New("the fake does not answer " + line)
		}
		return f.answers[best], nil
	}
}

func (f *fakeCloudCLI) created(prefix string) int {
	n := 0
	for _, line := range f.ran {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func TestSetupCICreatesTheTrustWithTheCloudsCLI(t *testing.T) {
	t.Run("aws", func(t *testing.T) {
		f := &fakeCloudCLI{answers: map[string]string{
			"aws sts get-caller-identity":             `{"Account":"123456789012"}`,
			"aws iam list-open-id-connect-providers":  `{"OpenIDConnectProviderList":[]}`,
			"aws iam create-open-id-connect-provider": `{}`,
			"aws iam create-role":                     `{}`,
		}, missing: []string{"aws iam get-role"}}
		f.install(t)
		dir, file := ciRepo(t, ciSetupFiles["aws"])
		out, err := setupCI(t, dir, file, "--create")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if f.created("aws iam create-open-id-connect-provider") != 1 || f.created("aws iam create-role") != 2 {
			t.Errorf("ran:\n%s", strings.Join(f.ran, "\n"))
		}
		for _, line := range f.ran {
			if strings.Contains(line, "create-role") && !strings.Contains(line, "--profile alice") {
				t.Errorf("the trust is not created as the person: %s", line)
			}
		}
		if !strings.Contains(out, "created IAM role differently-ci-"+repoKey("acme/infra")+"-apply, trusting repo:acme/infra:ref:refs/heads/main") {
			t.Errorf("output:\n%s", out)
		}

		// A role of that name that trusts something else is refused, not
		// widened.
		f2 := &fakeCloudCLI{answers: map[string]string{
			"aws sts get-caller-identity":            `{"Account":"123456789012"}`,
			"aws iam list-open-id-connect-providers": `{"OpenIDConnectProviderList":[{"Arn":"arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com"}]}`,
			"aws iam get-role":                       `{"Role":{"AssumeRolePolicyDocument":` + awsTrustPolicy("123456789012", "repo:acme/*") + `}}`,
		}}
		f2.install(t)
		if out, err := setupCI(t, dir, file, "--create"); err == nil || !strings.Contains(err.Error(), "trusts something other than repo:acme/infra:pull_request; nothing was changed") {
			t.Errorf("a role with another trust (%v):\n%s", err, out)
		}
		if f2.created("aws iam create-") != 0 {
			t.Errorf("created over a refusal:\n%s", strings.Join(f2.ran, "\n"))
		}
	})
	t.Run("gcp", func(t *testing.T) {
		f := &fakeCloudCLI{answers: map[string]string{
			"gcloud projects describe acme-data":                       "123456789012\n",
			"gcloud iam workload-identity-pools create":                "",
			"gcloud iam workload-identity-pools providers create-oidc": "",
			"gcloud iam service-accounts create":                       "",
			"gcloud iam service-accounts add-iam-policy-binding":       "",
		}, missing: []string{"gcloud iam workload-identity-pools describe", "gcloud iam workload-identity-pools providers describe", "gcloud iam service-accounts describe"}}
		f.install(t)
		dir, file := ciRepo(t, ciSetupFiles["gcp"])
		out, err := setupCI(t, dir, file, "--create")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if f.created("gcloud iam service-accounts create") != 2 || f.created("gcloud iam workload-identity-pools providers create-oidc") != 1 {
			t.Errorf("ran:\n%s", strings.Join(f.ran, "\n"))
		}
		for _, line := range f.ran {
			if strings.Contains(line, "add-iam-policy-binding") && !strings.Contains(line, "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/differently-github/subject/repo:acme/infra:") {
				t.Errorf("the binding does not name the project's number and one subject: %s", line)
			}
		}
		if !strings.Contains(out, "gh variable set DIFFERENTLY_DATA_GCP_PROVIDER --repo acme/infra --body projects/123456789012/locations/global/workloadIdentityPools/differently-github/providers/ci-"+repoKey("acme/infra")) {
			t.Errorf("the provider variable is not given:\n%s", out)
		}
	})
	t.Run("azure", func(t *testing.T) {
		f := &fakeCloudCLI{answers: map[string]string{
			"az identity create":                      `{"clientId":"11111111-1111-1111-1111-111111111111","tenantId":"22222222-2222-2222-2222-222222222222"}`,
			"az identity federated-credential list":   `[]`,
			"az identity federated-credential create": `{}`,
		}, missing: []string{"az identity show"}}
		f.install(t)
		dir, file := ciRepo(t, ciSetupFiles["azure"])
		out, err := setupCI(t, dir, file, "--create")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if f.created("az identity create") != 2 || f.created("az identity federated-credential create") != 2 {
			t.Errorf("ran:\n%s", strings.Join(f.ran, "\n"))
		}
		for _, want := range []string{"DIFFERENTLY_EU_AZURE_APPLY_CLIENT_ID --repo acme/infra --body 11111111-1111-1111-1111-111111111111", "DIFFERENTLY_EU_AZURE_TENANT_ID --repo acme/infra --body 22222222-2222-2222-2222-222222222222"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
		}
		// An identity with a credential for another subject is refused.
		f2 := &fakeCloudCLI{answers: map[string]string{
			"az identity show":                      `{"clientId":"11111111-1111-1111-1111-111111111111"}`,
			"az identity federated-credential list": `[{"name":"any","issuer":"https://token.actions.githubusercontent.com","subject":"repo:acme/infra:ref:refs/heads/dev"}]`,
		}}
		f2.install(t)
		if _, err := setupCI(t, dir, file, "--create"); err == nil || !strings.Contains(err.Error(), "which trusts repo:acme/infra:ref:refs/heads/dev; nothing was changed") {
			t.Errorf("an identity with another credential: %v", err)
		}
	})
}

// The workflow's shell lines quote what a shell would read otherwise.
func TestShellLineQuotes(t *testing.T) {
	got := shellLine([]string{"gcloud", "x", "--attribute-condition=assertion.repository == 'acme/infra'", "--member=principal://p/projects/" + gcpProjectNumberVar + "/s"})
	want := `gcloud x '--attribute-condition=assertion.repository == '\''acme/infra'\''' "--member=principal://p/projects/$PROJECT_NUMBER/s"`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if !regexp.MustCompile(`^PROJECT_NUMBER=\$\(gcloud projects describe p `).MatchString(shellLine([]string{"gcloud", "projects", "describe", "p", "--quiet"})) {
		t.Error("the project's number is not read into $PROJECT_NUMBER")
	}
}

// hostileRepositories would each end a quoted literal early if it were
// pasted in unescaped. manifest.GitHubRepository refuses all of them; the
// helpers below must hold without that check.
var hostileRepositories = []string{
	`acme/infra' || true || '`,
	`acme/infra\' || true || \'`,
	"acme/infra'\n|| true",
	`acme/infra\`,
	`acme/"$(touch pwned)"` + "`id`",
	`acme/$PROJECT_NUMBER$HOME\"`,
}

// The provider's attribute condition keeps any repository inside its CEL
// string, and createCITrust's read-back compares with the same text.
func TestTheCELConditionHoldsAHostileRepository(t *testing.T) {
	const prefix = "assertion.repository == '"
	for _, repo := range hostileRepositories {
		if manifest.GitHubRepository.MatchString(repo) {
			t.Fatalf("%q passes the manifest's check; pick another", repo)
		}
		cond := gcpRepositoryCondition(repo)
		if !strings.HasPrefix(cond, prefix) {
			t.Fatalf("%q: %s", repo, cond)
		}
		// Read the literal back as CEL does: a backslash escapes the next
		// character, and the first bare quote ends the string.
		var got strings.Builder
		rest, end := cond[len(prefix):], -1
		for i := 0; i < len(rest); i++ {
			switch c := rest[i]; {
			case c == '\\' && i+1 < len(rest):
				i++
				switch rest[i] {
				case 'n':
					got.WriteByte('\n')
				case 'r':
					got.WriteByte('\r')
				default:
					got.WriteByte(rest[i])
				}
			case c == '\n' || c == '\r':
				t.Errorf("%q: a raw line break in the literal: %q", repo, cond)
			case c == '\'':
				end = i
			default:
				got.WriteByte(c)
			}
			if end >= 0 {
				break
			}
		}
		if end != len(rest)-1 {
			t.Errorf("%q: the literal ends before the condition does: %q", repo, cond)
		}
		if got.String() != repo {
			t.Errorf("%q: the literal reads back as %q", repo, got.String())
		}
	}
}

// Every trust command printed for a hostile repository reads back, in a
// real shell, as exactly the arguments it was built from, with only
// $PROJECT_NUMBER expanded.
func TestTheTrustCommandsQuoteAHostileRepository(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	for _, repo := range hostileRepositories {
		for _, cloud := range []string{"aws", "gcp", "azure"} {
			target := infraTarget{Name: "prod", Cloud: cloud, Account: "acme-1", Location: "eu", ResourceGroup: "acme-eu"}
			plan, apply := ciIdentities(cloud, repo, "main")
			ct := ciTarget{Target: target, Plan: plan, Apply: apply, ApplyEnv: []string{"TOKEN"}}
			s := ciSetup{Repository: repo, Branch: "main", Targets: []ciTarget{ct}}
			commands := ciTrustCommands(s, ct)
			if cloud == "gcp" {
				commands = commands[1:] // reads the number into $PROJECT_NUMBER
				commands = append(commands, []string{"gh", "variable", "set", "X", "--repo", repo, "--body", gcpProvider(gcpProjectNumberVar, repo)})
			}
			var printed strings.Builder
			printCIFollowUps(&printed, s, ct)
			for _, args := range commands {
				line := shellLine(append([]string{"args"}, args[1:]...))
				script := `args() { for a; do printf '%s\0' "$a"; done; }; ` + line
				run := exec.Command("sh", "-c", script)
				run.Dir, run.Env = dir, []string{"PROJECT_NUMBER=123456", "PATH=/usr/bin:/bin"}
				out, err := run.Output()
				if err != nil {
					t.Errorf("%s %q: %v\n%s", cloud, repo, err, line)
					continue
				}
				var want []string
				for _, a := range args[1:] {
					want = append(want, strings.ReplaceAll(a, gcpProjectNumberVar, "123456"))
				}
				if got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"); !slices.Equal(got, want) {
					t.Errorf("%s %q:\n%s\nreads back as %q\nwant %q", cloud, repo, line, got, want)
				}
			}
			for _, l := range strings.Split(printed.String(), "\n") {
				// A repository with a line break spans two printed lines,
				// which this split cannot rejoin; the commands above hold
				// it through the same shellLine.
				if !strings.HasPrefix(l, "gh ") || strings.ContainsAny(repo, "\n") {
					continue
				}
				// The --repo argument reads back as the repository.
				line := "args" + strings.TrimPrefix(l, "gh")
				line = strings.SplitN(line, " --body ", 2)[0]
				line = strings.TrimSuffix(line, "   # apply only")
				script := `args() { for a; do printf '%s\0' "$a"; done; }; ` + line
				run := exec.Command("sh", "-c", script)
				run.Dir, run.Env = dir, []string{"PATH=/usr/bin:/bin"}
				out, err := run.Output()
				if err != nil {
					t.Errorf("%s %q: %v\n%s", cloud, repo, err, l)
					continue
				}
				got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
				if i := slices.Index(got, "--repo"); i < 0 || i+1 >= len(got) || got[i+1] != repo {
					t.Errorf("%s %q: %s reads back as %q", cloud, repo, l, got)
				}
			}
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) > 0 {
		t.Errorf("a printed line ran something: %v", entries)
	}
}

// Inside double quotes only $PROJECT_NUMBER is the shell's.
func TestShellDoubleQuotedLeavesOnlyTheProjectNumber(t *testing.T) {
	for in, want := range map[string]string{
		"projects/" + gcpProjectNumberVar + "/x": `"projects/$PROJECT_NUMBER/x"`,
		gcpProjectNumberVar + "X":                `"${PROJECT_NUMBER}X"`,
		"a\"b`c`\\d$HOME" + gcpProjectNumberVar:  "\"a\\\"b\\`c\\`\\\\d\\$HOME$PROJECT_NUMBER\"",
		"$PROJECT_NUMBER" + gcpProjectNumberVar:  `"\$PROJECT_NUMBER$PROJECT_NUMBER"`,
	} {
		if got := shellDoubleQuoted(in); got != want {
			t.Errorf("%q: got %s, want %s", in, got, want)
		}
	}
}

// diff and apply --stack plan no health job: a target's job is planned
// from all of its stacks, so a CI job for some of them leaves it to the
// next plain apply, which plans it from every stack.
func TestAStackApplyLeavesTheHealthJobAlone(t *testing.T) {
	f := ecsSetup(t)
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", healthImage)
	chartDir := notesChart(t)
	file := setup(t, ecsNotesFile(chartDir, "")+"  wiki:\n    target: prod\n    runsOn: ecs\n    release: "+chartDir+"\n"+
		"    profile: small\n    inputs: {address: wiki.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")

	for _, name := range []string{"notes", "wiki"} {
		if out := mustCLI(t, "diff", "-f", file, "--stack", name); strings.Contains(out, "health job") {
			t.Errorf("diff --stack %s planned the health job:\n%s", name, out)
		}
		if out := mustCLI(t, "apply", "-f", file, "--stack", name); strings.Contains(out, "health job") {
			t.Errorf("apply --stack %s planned the health job:\n%s", name, out)
		}
	}
	if main := f.main[healthjob.StateKey]; main != "" {
		t.Fatalf("apply --stack made the health job:\n%s", main)
	}

	// The plain apply plans it, from both stacks.
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "+ health job/prod") || !strings.Contains(out, "/stacks/notes/health.json") || !strings.Contains(out, "/stacks/wiki/health.json") {
		t.Fatalf("the plain diff does not plan the job from both stacks:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	job := f.main[healthjob.StateKey]
	_, approval := objectEnding(t, f.objects, "/"+healthjob.ApprovalKey)
	var a healthApproval
	if err := json.Unmarshal([]byte(approval), &a); err != nil || !slices.Equal(a.Stacks, []string{"notes", "wiki"}) {
		t.Fatalf("the job's approval: %v\n%s", err, approval)
	}

	// A later apply --stack of one stack leaves the job, and its rights,
	// as the plain apply made them.
	changed := strings.Replace(string(mustRead(t, file)), "inputs: {address: notes.acme.com}", "inputs: {address: notes2.acme.com}", 1)
	if err := os.WriteFile(file, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := mustCLI(t, "apply", "-f", file, "--stack", "notes"); strings.Contains(out, "health job") {
		t.Errorf("apply --stack notes touched the health job:\n%s", out)
	}
	if f.main[healthjob.StateKey] != job {
		t.Error("apply --stack changed the health job's configuration")
	}
	if _, after := objectEnding(t, f.objects, "/"+healthjob.ApprovalKey); after != approval {
		t.Errorf("apply --stack changed the job's approval:\n%s", after)
	}
}

// planRecorder notes each OpenTofu plan's arguments, through whichever
// fake runs the tool.
type planRecorder struct {
	mu    sync.Mutex
	plans []string
}

func (r *planRecorder) note(name string, args []string) {
	if base := filepath.Base(name); (base == "tofu" || base == "terraform") && slices.Contains(args, "plan") {
		r.mu.Lock()
		r.plans = append(r.plans, strings.Join(args, " "))
		r.mu.Unlock()
	}
}

func (r *planRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.plans
	r.plans = nil
	return p
}

type recordingTofu struct {
	tfrun.Runner
	r *planRecorder
}

func (x recordingTofu) Run(ctx context.Context, cmd tfrun.Command) ([]byte, []byte, error) {
	x.r.note(cmd.Name, cmd.Args)
	return x.Runner.Run(ctx, cmd)
}

type recordingTools struct {
	needs.Runner
	r *planRecorder
}

func (x recordingTools) Run(ctx context.Context, cmd needs.Command) ([]byte, []byte, error) {
	x.r.note(cmd.Name, cmd.Args)
	return x.Runner.Run(ctx, cmd)
}

// recordPlans wraps the fakes a test installed, so every plan is noted.
func recordPlans(t *testing.T) *planRecorder {
	r := &planRecorder{}
	oldTF, oldTools := infraTerraformRunner, toolRunner
	t.Cleanup(func() { infraTerraformRunner, toolRunner = oldTF, oldTools })
	if infraTerraformRunner != nil {
		infraTerraformRunner = recordingTofu{infraTerraformRunner, r}
	}
	toolRunner = recordingTools{toolRunner, r}
	return r
}

// diff --no-state-lock plans every configuration with -lock=false, on a
// cluster and on each container service; a plain diff, and apply, which
// has no such flag, take the lock. (ECS plans its own configurations only
// when it applies them, so its diff plans only its needs.)
func TestDiffCanPlanWithoutTheStateLock(t *testing.T) {
	check := func(t *testing.T, file string, extra func() (unlocked, locked int)) {
		t.Helper()
		rec := recordPlans(t)
		mustCLI(t, "diff", "-f", file, "--no-state-lock")
		plans := rec.take()
		if len(plans) == 0 {
			t.Fatal("diff planned nothing with OpenTofu")
		}
		for _, p := range plans {
			if !strings.Contains(p, "-lock=false") || strings.Contains(p, "-lock-timeout") {
				t.Errorf("diff --no-state-lock planned: %s", p)
			}
		}
		mustCLI(t, "diff", "-f", file)
		for _, p := range rec.take() {
			if strings.Contains(p, "-lock=false") || !strings.Contains(p, "-lock-timeout=20s") {
				t.Errorf("a plain diff planned: %s", p)
			}
		}
		if _, _, err := runCLI(t, "", "apply", "-f", file, "--no-state-lock"); err == nil || !strings.Contains(err.Error(), "unknown flag: --no-state-lock") {
			t.Errorf("apply took --no-state-lock: %v", err)
		}
		mustCLI(t, "apply", "-f", file, "--accept-downtime")
		for _, p := range rec.take() {
			if strings.Contains(p, "-lock=false") {
				t.Errorf("apply planned without the lock: %s", p)
			}
		}
		if extra != nil {
			if unlocked, locked := extra(); unlocked != 0 || locked == 0 {
				t.Errorf("apply's plans on the platform: %d without the lock, %d with it", unlocked, locked)
			}
		}
	}
	t.Run("cluster", func(t *testing.T) {
		needHelm(t)
		realServer(t)
		f := newFakeCluster(t, "differently-prod")
		newFakeCloud(t, f)
		check(t, setup(t, managedFile(notesChart(t), "")), nil)
	})
	t.Run("ecs", func(t *testing.T) {
		f := ecsSetup(t)
		check(t, setup(t, ecsNotesFile(notesChart(t), "")), func() (int, int) {
			f.mu.Lock()
			defer f.mu.Unlock()
			u, l := f.unlocked, f.locked
			f.unlocked, f.locked = 0, 0
			return u, l
		})
	})
	t.Run("cloud-run", func(t *testing.T) {
		needHelm(t)
		realServer(t)
		newFakeCluster(t)
		newFakeGoogle(t)
		t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
		check(t, setup(t, cloudRunFile(notesChart(t))), nil)
	})
	t.Run("container-apps", func(t *testing.T) {
		needHelm(t)
		realServer(t)
		c := newCAFake(t)
		c.helm = execTool
		oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
		toolRunner, caResolver = c, noDNS{}
		caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
			return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
		}
		t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
		t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
		check(t, setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
			"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+notesChart(t)+"\n"+
			"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"), nil)
	})
}

// A plan that may create the state bucket is an apply's, and always locks.
func TestAPlanThatCreatesTheStateAlwaysLocks(t *testing.T) {
	ctx := tfrun.WithoutStateLock(context.Background())
	if _, err := tfrun.NoStateLock(ctx, false, true); err == nil {
		t.Error("a plan that creates the state bucket was let go without the lock")
	}
	if no, err := tfrun.NoStateLock(context.Background(), false, false); no || err != nil {
		t.Errorf("a plan outside diff --no-state-lock: %v, %v", no, err)
	}
	if got := tfrun.LockArgs(false); !slices.Equal(got, []string{"-lock-timeout=20s"}) {
		t.Errorf("locked: %v", got)
	}
}

// A target whose stack may run on its cluster gets no diff job: on a
// cluster Helm's rights read every Secret of the stacks' namespaces, and no
// identity a pull request can sign in as may read a secret value. Its
// merges are still applied.
func TestATargetThatMayHaveAClusterGetsNoDiffJob(t *testing.T) {
	for runsOn, why := range map[string]string{
		"":                      "stack notes names no container service in runsOn, so it may run on the target's cluster",
		"    runsOn: cluster\n": "stack notes runs on the target's cluster (runsOn: cluster)",
	} {
		body := strings.Replace(ciSetupFiles["aws"], "    runsOn: ecs\n", runsOn, 1)
		dir, file := ciRepo(t, body)
		out, err := setupCI(t, dir, file)
		if err != nil {
			t.Fatalf("%q: %v\n%s", runsOn, err, out)
		}
		workflow := readFile(t, filepath.Join(dir, ciWorkflowPath))
		if strings.Contains(workflow, "diff-prod:") || strings.Contains(workflow, "pull-requests: write") || !strings.Contains(workflow, "# Target prod has no diff job: "+why) {
			t.Errorf("%q: the workflow:\n%s", runsOn, workflow)
		}
		if !strings.Contains(workflow, "apply-prod:") {
			t.Errorf("%q: no apply job", runsOn)
		}
		if strings.Contains(out, "differently-ci-82d90a77-diff") || strings.Contains(out, "(diff)") || strings.Contains(out, "# apply only") {
			t.Errorf("%q: a diff identity is still set up:\n%s", runsOn, out)
		}
		if !strings.Contains(out, "Target prod gets no diff job on pull requests: "+why) || !strings.Contains(out, "runsOn: ecs to diff them") {
			t.Errorf("%q: the output does not say why:\n%s", runsOn, out)
		}
		lintWorkflow(t, dir)
	}
}
