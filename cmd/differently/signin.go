package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/registry"
)

// A sign-in that stops diff, apply, update, status or the local console is
// said as which sign-in it is, why the command cannot go on, and the
// commands that fix it, never as a tool's raw error
// (docs/stacks/deploy.md, "When a sign-in stops a command"). Nothing here reads a credential's value
// into a message: references (env:NAME, file:/path) are named, values never.

// signInError is a sign-in that is missing, expired or too narrow.
type signInError struct {
	// Problem is which sign-in it is, and why the command cannot go on.
	Problem string `json:"problem"`
	// Commands fix it, in order, each to be run as written.
	Commands []string `json:"commands,omitempty"`
	// Then is what is left after them: a setup-file change, say.
	Then string `json:"then,omitempty"`
	// Note is said beside the fix, such as a narrower credential.
	Note string `json:"note,omitempty"`
}

func (e *signInError) Error() string { return e.Problem + "\n" + e.Fix() }

// Fix is the fix, one line each: the commands, then what is left.
func (e *signInError) Fix() string {
	var lines []string
	if len(e.Commands) > 0 {
		lines = append(lines, "To fix it, run:")
		for _, c := range e.Commands {
			lines = append(lines, "  "+c)
		}
	}
	then := e.Then
	if then == "" {
		then = "Then run the command again."
	}
	lines = append(lines, then)
	if e.Note != "" {
		lines = append(lines, e.Note)
	}
	return strings.Join(lines, "\n")
}

// errorLine is err on one line: a sign-in's problem and its commands, or
// the error's first line, for a detail that has one line to say it in.
func errorLine(err error) string {
	if e := asSignIn(err); e != nil && len(e.Commands) > 0 {
		return e.Problem + " Run: " + strings.Join(e.Commands, " && ")
	}
	return firstLine(err.Error())
}

// asSignIn is the sign-in that err is, or wraps, nil when it is none.
func asSignIn(err error) *signInError {
	var s *signInError
	if errors.As(err, &s) {
		return s
	}
	return nil
}

// cloudSignInCheck is the command that proves a cloud CLI's sign-in works
// now: it asks the cloud for a token, or for who is signed in, and its
// answer is discarded. identity is the gcloud account, profile the AWS CLI
// profile and tenant the Entra tenant a target names, "" when it names none.
func cloudSignInCheck(cloud, identity, profile, tenant string) (string, []string) {
	switch cloud {
	case "gcp":
		args := []string{"auth", "print-access-token", "--quiet"}
		if identity != "" {
			args = append(args, "--account="+identity)
		}
		return "gcloud", args
	case "azure":
		args := []string{"account", "get-access-token", "--query", "expiresOn", "-o", "tsv", "--only-show-errors"}
		if tenant != "" {
			args = append(args, "--tenant", tenant)
		}
		return "az", args
	case "aws":
		args := []string{"sts", "get-caller-identity", "--query", "Account", "--output", "text", "--no-cli-pager"}
		if profile != "" {
			args = append(args, "--profile", profile)
		}
		return "aws", args
	}
	return "", nil
}

// signInFresh is how long a cloud sign-in that worked is not asked again:
// diff reads every stack, and the console reads them again and again.
const signInFresh = 2 * time.Minute

var signInsChecked = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

// stackSignIn checks, before a stack is read, that the CLI of its target's
// cloud is signed in: an expired or missing sign-in then stops the command
// at once, with the command that renews it, not halfway through a chart
// pull, a Helm call or an OpenTofu plan. The tests replace it.
var stackSignIn = checkStackSignIn

func checkStackSignIn(ctx context.Context, m *manifest.Manifest, stack string) error {
	s, ok := m.Stacks[stack]
	if !ok {
		return nil
	}
	t, ok := m.Targets[s.Target]
	if !ok {
		return nil
	}
	return targetSignIn(ctx, s.Target, t)
}

// targetSignIn checks one target's cloud sign-in. A workflow that signed in
// with GitHub's OIDC token, or set the cloud's credentials in the
// environment, is left to them: the tools use those, not the CLI's sign-in.
func targetSignIn(ctx context.Context, name string, t manifest.Target) error {
	if pipelineSignIn(t.Cloud) {
		return nil
	}
	tool, args := cloudSignInCheck(t.Cloud, t.Identity, t.Profile, t.Tenant)
	if tool == "" {
		return nil
	}
	key := tool + " " + strings.Join(args, " ")
	signInsChecked.Lock()
	at, ok := signInsChecked.at[key]
	signInsChecked.Unlock()
	if ok && timeNow().Sub(at) < signInFresh {
		return nil
	}
	host := cloudHosts[t.Cloud]
	if _, err := toolLook(tool); err != nil {
		return &signInError{
			Problem: fmt.Sprintf("Target %s is on %s, and %s is not installed, so nothing can sign in to it.", name, host.name, tool),
			Then:    fmt.Sprintf("Install it (%s), sign in with %s, then run the command again.", host.install, targetLogin(t, "")),
		}
	}
	out, err := toolRun(ctx, tool, args...)
	if err == nil && strings.TrimSpace(out) != "" {
		signInsChecked.Lock()
		signInsChecked.at[key] = timeNow()
		signInsChecked.Unlock()
		return nil
	}
	if err != nil && strings.HasPrefix(err.Error(), "no answer in ") {
		// Not a sign-in's doing: the commands that follow say what is wrong.
		return nil
	}
	return cloudSignInProblem(name, t, err)
}

// pipelineSignIn says the environment gives the cloud's tools their
// credentials: a workflow's OIDC sign-in, a Google key or token, an Azure
// service principal, or AWS keys.
func pipelineSignIn(cloud string) bool {
	if os.Getenv(cloudSignInEnv) != "" {
		return true
	}
	var names []string
	switch cloud {
	case "gcp":
		names = []string{"GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS"}
	case "azure":
		names = []string{"ARM_CLIENT_ID"}
	case "aws":
		names = []string{"AWS_ACCESS_KEY_ID", "AWS_WEB_IDENTITY_TOKEN_FILE"}
	}
	for _, n := range names {
		if os.Getenv(n) != "" {
			return true
		}
	}
	return false
}

// cloudSignInProblem says why a cloud CLI gave no token or identity, from
// what it printed: an expired sign-in, none at all, or an account or
// profile the target names that is not signed in.
func cloudSignInProblem(name string, t manifest.Target, err error) *signInError {
	said := ""
	if err != nil {
		said = err.Error()
	}
	lower := strings.ToLower(said)
	host := cloudHosts[t.Cloud]
	where := fmt.Sprintf("target %s (%s %s)", name, host.account, t.Account)
	expired := strings.Contains(lower, "reauthentication") || strings.Contains(lower, "invalid_grant") ||
		strings.Contains(lower, "refresh token has expired") || strings.Contains(lower, "token has expired") ||
		strings.Contains(lower, "expiredtoken") || strings.Contains(lower, "aadsts700082") || strings.Contains(lower, "sso session")
	missing := strings.Contains(lower, "do not currently have an active account") || strings.Contains(lower, "no credentialed accounts") ||
		strings.Contains(lower, "does not have any valid credentials") || strings.Contains(lower, "unable to locate credentials") ||
		strings.Contains(lower, "could not be found") || strings.Contains(lower, "please run 'az login'") || strings.Contains(lower, "az login")
	tool, _ := cloudSignInCheck(t.Cloud, "", "", "")
	switch {
	case expired:
		return &signInError{Problem: fmt.Sprintf("The %s sign-in has expired, so %s cannot be read.", tool, where), Commands: []string{targetLogin(t, "expired")}}
	case missing:
		return &signInError{Problem: fmt.Sprintf("%s is not signed in%s, so %s cannot be read.", tool, cloudAs(t), where), Commands: []string{targetLogin(t, "missing")}}
	case err == nil:
		return &signInError{Problem: fmt.Sprintf("%s gave no token for %s: its sign-in is missing or expired.", tool, where), Commands: []string{targetLogin(t, "expired")}}
	}
	return &signInError{Problem: fmt.Sprintf("%s could not prove its sign-in for %s: %s", tool, where, toolProblem(err)), Commands: []string{targetLogin(t, "expired")}}
}

// cloudAs names the account or profile a target signs in as.
func cloudAs(t manifest.Target) string {
	switch {
	case t.Cloud == "gcp" && t.Identity != "":
		return " as " + t.Identity
	case t.Cloud == "aws" && t.Profile != "":
		return " with profile " + t.Profile
	case t.Cloud == "azure" && t.Tenant != "":
		return " to tenant " + t.Tenant
	}
	return ""
}

// targetLogin is the command that signs a target's cloud CLI in again. On
// AWS a missing sign-in is a profile to set up first; an expired one is an
// SSO session to renew.
func targetLogin(t manifest.Target, why string) string {
	switch t.Cloud {
	case "gcp":
		if t.Identity != "" {
			return "gcloud auth login " + t.Identity
		}
		return "gcloud auth login"
	case "azure":
		if t.Tenant != "" {
			return "az login --tenant " + t.Tenant
		}
		return "az login"
	case "aws":
		command := "aws sso login"
		if why == "missing" {
			command = "aws configure sso"
		}
		if t.Profile != "" {
			command += " --profile " + t.Profile
		}
		return command
	}
	return ""
}

var cloudHosts = map[string]struct{ name, account, install string }{
	"gcp":   {"Google Cloud", "project", "https://cloud.google.com/sdk/docs/install"},
	"azure": {"Azure", "subscription", "https://learn.microsoft.com/cli/azure/install-azure-cli"},
	"aws":   {"AWS", "account", "https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html"},
}

// A registry that will not let a stack's chart or images be read is said as
// the registry sign-in to give: none was given and what is read is private,
// or the one given is wrong, expired, or may not read it. On ghcr.io that
// is a GitHub token with read:packages, which gh gives.

const ghcrHost = "ghcr.io"

// ghcrNarrower says where apply keeps a ghcr.io token and how to give one
// with read:packages alone instead of gh's own, which reaches whatever the
// person's gh sign-in can: a prompt that reads it without echoing it, so it
// is in neither the screen nor the shell's history.
func ghcrNarrower(stack, ref string) string {
	pull, updater := "<stack>-pull", "<stack>-updater"
	if stack != "" {
		pull, updater = stack+"-pull", stack+"-updater"
	}
	note := fmt.Sprintf("differently apply keeps this token where the stack runs: in the image pull Secret %s on a cluster (and %s for a stack that updates itself), in the stack's registry secret on a container service. gh's own token reaches whatever your gh sign-in can, so for a stack that stays deployed give it a token with only read:packages: create one at %s", pull, updater, ghcrTokenPage)
	if prompt := refFromPrompt(ref); prompt != "" {
		note += ", then run " + prompt + " and paste it"
	}
	return note + "."
}

// ghcrTokenPage makes a classic token with read:packages already ticked.
const ghcrTokenPage = "https://github.com/settings/tokens/new?scopes=read:packages&description=differently"

// refFromPrompt is the command that reads a pasted token, unechoed, into
// where a reference reads it; "" for a stored secret:.
func refFromPrompt(ref string) string {
	r := config.ParseCredentialRef(ref)
	switch {
	case r.Env != "":
		return "read -rs " + r.Env + " && export " + r.Env
	case r.File != "":
		return `(umask 077 && read -rs token && printf '%s\n' "$token" > ` + shellQuote(r.File) + ")"
	}
	return ""
}

// ghcrOAuthToken is a diff line for a ghcr.io sign-in whose password is a
// GitHub OAuth token, the kind gh auth token prints (gho_…): what apply
// would write where the stack runs reaches far more than the registry.
// Only the prefix is looked at, in memory; "" for any other token, or one
// that cannot be read here.
func ghcrOAuthToken(stack string, s chart.Stack, where string) string {
	if s.Registry == nil || !registry.SameRegistry(s.RegistryHost(), ghcrHost) {
		return ""
	}
	password, err := readCredential(s.Registry.Password)
	if err != nil || !strings.HasPrefix(strings.TrimSpace(password), "gho_") {
		return ""
	}
	line := fmt.Sprintf("registry sign-in: registry.password (%s) is a GitHub OAuth token, as gh auth token prints, and %s would hold it: it reaches whatever that gh sign-in can, not only packages. A token with only read:packages is narrower: create one at %s", s.Registry.Password, where, ghcrTokenPage)
	if prompt := refFromPrompt(s.Registry.Password); prompt != "" {
		line += ", then run " + prompt + " and paste it"
	}
	return line
}

// registryRefusal is the sign-in to give when host refused to let what (a
// chart or an image, in words) be read. status is the HTTP status, 0 when
// unknown; signedIn says the stack's registry sign-in was sent.
func registryRefusal(stack string, s chart.Stack, host, repo, what string, status int, signedIn bool) *signInError {
	code := "denied"
	if status != 0 {
		code = fmt.Sprint(status)
	}
	ghcr := registry.SameRegistry(host, ghcrHost)
	if !signedIn || s.Registry == nil {
		e := &signInError{Problem: fmt.Sprintf("%s refused to let %s be read without a sign-in (%s): it is private, and stack %s gives no registry sign-in for it.", host, what, code, stack)}
		if !ghcr {
			e.Then = fmt.Sprintf("Give stack %s registry: username and password, each a reference (env:NAME or file:/path) to a sign-in that may pull from %s, then run the command again.", stack, host)
			return e
		}
		user, token := registryEnvNames(stack)
		e.Commands = []string{"gh auth refresh -h github.com -s read:packages", "export " + user + `="$(gh api user --jq .login)"`, "export " + token + `="$(gh auth token)"`}
		e.Then = fmt.Sprintf("Then give stack %s, in the setup file, registry: {username: env:%s, password: env:%s}, and run the command again from this shell.", stack, user, token)
		e.Note = ghcrNarrower(stack, "env:"+token)
		return e
	}
	given := fmt.Sprintf("registry.username (%s) and registry.password (%s)", s.Registry.Username, s.Registry.Password)
	e := &signInError{}
	switch {
	case status == http.StatusUnauthorized:
		e.Problem = fmt.Sprintf("%s did not accept the sign-in in %s (%s) for %s: it is wrong, expired or revoked.", host, given, code, what)
	case ghcr:
		e.Problem = fmt.Sprintf("%s refused %s to the sign-in in %s (%s): the token lacks read:packages, or its account may not read %s.", host, what, given, code, repo)
	default:
		e.Problem = fmt.Sprintf("%s refused %s to the sign-in in %s (%s): it may not read %s.", host, what, given, code, repo)
	}
	if !ghcr {
		e.Then = fmt.Sprintf("Give registry.username and registry.password a sign-in that may pull %s from %s, then run the command again.", repo, host)
		return e
	}
	e.Commands = append([]string{"gh auth refresh -h github.com -s read:packages"}, refFromGH(s.Registry.Username, "gh api user --jq .login")...)
	e.Commands = append(e.Commands, refFromGH(s.Registry.Password, "gh auth token")...)
	owner, _, _ := strings.Cut(repo, "/")
	e.Then = fmt.Sprintf("Then run the command again from this shell. If it is still refused, ask an owner of %s for read access to the package %s.", owner, repo)
	e.Note = ghcrNarrower(stack, s.Registry.Password)
	return e
}

// registryEnvNames are the variables a stack's registry sign-in is kept in
// when the setup file names none: OPENWORK_REGISTRY_USERNAME and
// OPENWORK_REGISTRY_TOKEN for stack openwork.
func registryEnvNames(stack string) (string, string) {
	base := strings.ToUpper(nonVariable.ReplaceAllString(stack, "_"))
	return base + "_REGISTRY_USERNAME", base + "_REGISTRY_TOKEN"
}

var nonVariable = regexp.MustCompile(`[^A-Za-z0-9]+`)

// refFromGH is the command that puts what a gh command prints where a
// reference reads it: an exported variable for env:, a file only its owner
// reads for file:. A stored secret: is not the CLI's to write.
func refFromGH(ref, gh string) []string {
	r := config.ParseCredentialRef(ref)
	switch {
	case r.Env != "":
		return []string{"export " + r.Env + `="$(` + gh + `)"`}
	case r.File != "":
		return []string{"(umask 077 && " + gh + " > " + shellQuote(r.File) + ")"}
	}
	return nil
}

// shellQuote quotes a path for a POSIX shell when it needs it.
func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`!*?[]{}()<>|&;#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// unreadRegistryRef is the sign-in to give when a registry reference reads
// nothing: an unset variable, a missing file.
func unreadRegistryRef(s chart.Stack, field, ref string, err error) error {
	host := s.RegistryHost()
	e := &signInError{Problem: fmt.Sprintf("registry.%s: %v, so nothing signs in to %s.", field, err, host)}
	if !registry.SameRegistry(host, ghcrHost) {
		e.Then = fmt.Sprintf("Set %s to a sign-in that may pull from %s, then run the command again.", ref, host)
		return e
	}
	gh := "gh auth token"
	if field == "username" {
		gh = "gh api user --jq .login"
	}
	e.Commands = append([]string{"gh auth refresh -h github.com -s read:packages"}, refFromGH(ref, gh)...)
	e.Then = "Then run the command again from this shell."
	if field == "password" {
		e.Note = ghcrNarrower("", ref)
	}
	return e
}

// helmRefusal reads a registry's 401 or 403 out of what helm printed:
// "response status code 403: denied: denied" (ghcr.io, to no sign-in or to
// a token that may not read the package), "response status code 401:
// unauthorized", or "basic credential not found" (a registry that asks for
// a password, given none). The status is 0 when helm named none.
func helmRefusal(out []byte) (status int, refused bool) {
	lower := bytes.ToLower(out)
	switch {
	case helmStatus401.Match(lower):
		return http.StatusUnauthorized, true
	case helmStatus403.Match(lower):
		return http.StatusForbidden, true
	case bytes.Contains(lower, []byte("unauthorized")) || bytes.Contains(lower, []byte("authentication required")) || bytes.Contains(lower, []byte("credential not found")):
		return http.StatusUnauthorized, true
	case bytes.Contains(lower, []byte("denied")) || bytes.Contains(lower, []byte("forbidden")) || bytes.Contains(lower, []byte("insufficient_scope")):
		return 0, true
	}
	return 0, false
}

var (
	helmStatus401 = regexp.MustCompile(`\b401\b`)
	helmStatus403 = regexp.MustCompile(`\b403\b`)
)

// ociRepository is an oci:// chart's host and repository.
func ociRepository(release string) (host, repo string) {
	rest := strings.TrimPrefix(release, "oci://")
	host, repo, _ = strings.Cut(strings.TrimRight(rest, "/"), "/")
	return host, repo
}

// helmRegistryFile is a Helm registry file for one call, in a folder of its
// own that DOCKER_CONFIG names too: Helm reads its sign-ins from there and
// nowhere else, so neither a stale sign-in in the person's Helm registry
// file nor one in Docker's is sent. It names one made-up registry: a file
// that names none would let Helm look for a credential helper on the
// machine instead (oras-go's DetectDefaultNativeStore). remove deletes the
// folder and whatever a login wrote into it.
func helmRegistryFile() (dir, file string, remove func(), err error) {
	dir, err = os.MkdirTemp("", "differently-registry-*")
	if err != nil {
		return "", "", nil, err
	}
	remove = func() { os.RemoveAll(dir) }
	file = filepath.Join(dir, "config.json")
	if err := os.WriteFile(file, []byte(`{"auths":{"no-registry.invalid":{}}}`+"\n"), 0o600); err != nil {
		remove()
		return "", "", nil, err
	}
	return dir, file, remove, nil
}

// commandEnvKey carries variables the next command runs with, beside the
// process's own: withCommandEnv adds them, runInstallCommand reads them.
type commandEnvKey struct{}

func withCommandEnv(ctx context.Context, env ...string) context.Context {
	return context.WithValue(ctx, commandEnvKey{}, append(commandEnv(ctx), env...))
}

func commandEnv(ctx context.Context) []string {
	env, _ := ctx.Value(commandEnvKey{}).([]string)
	return append([]string(nil), env...)
}

// printSignInChecks says, for the stacks in a setup file, whether each
// target's cloud sign-in works and each registry sign-in's references
// read, with the commands that fix one that does not. It reaches no
// registry: whether a token may read a chart is known only by pulling it,
// which diff does. A file that cannot be read is left to diff to explain.
func printSignInChecks(ctx context.Context, out io.Writer, file string) {
	d, err := readApplyFile(file)
	if err != nil || d.manifest == nil || len(d.manifest.Stacks) == 0 {
		return
	}
	m := d.manifest
	report := func(what string, err error) {
		if err == nil {
			fmt.Fprintf(out, "[ok  ] %s\n", what)
			return
		}
		signIn := asSignIn(err)
		if signIn == nil {
			fmt.Fprintf(out, "[FAIL] %s: %s\n", what, firstLine(err.Error()))
			return
		}
		fmt.Fprintf(out, "[FAIL] %s: %s\n", what, signIn.Problem)
		for _, line := range strings.Split(signIn.Fix(), "\n") {
			fmt.Fprintf(out, "       %s\n", line)
		}
	}
	targets := map[string]bool{}
	for _, name := range manifest.Names(m.Stacks) {
		s := m.Stacks[name]
		if t, ok := m.Targets[s.Target]; ok && !targets[s.Target] {
			targets[s.Target] = true
			host, cloud := cloudHosts[t.Cloud]
			switch {
			case !cloud:
			case pipelineSignIn(t.Cloud):
				fmt.Fprintf(out, "[--  ] target %s: the environment gives the %s credentials, so the CLI's sign-in is not checked\n", s.Target, host.name)
			default:
				report(fmt.Sprintf("target %s: signed in to %s", s.Target, host.name), targetSignIn(ctx, s.Target, t))
			}
		}
		if s.Registry != nil {
			_, _, _, err := registrySignIn(s)
			report(fmt.Sprintf("stack %s: its registry sign-in for %s reads", name, s.RegistryHost()), err)
		}
	}
}
