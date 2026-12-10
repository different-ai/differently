package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/registry"
	"sigs.k8s.io/yaml"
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
	// Who runs them, when it is not the person who ran the command: "a
	// cluster admin" for a Kubernetes role only one can give.
	Who string `json:"who,omitempty"`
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
		if e.Who != "" {
			lines = append(lines, "To fix it, "+e.Who+" runs:")
		} else {
			lines = append(lines, "To fix it, run:")
		}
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
		run := " Run: "
		if e.Who != "" {
			run = " " + strings.ToUpper(e.Who[:1]) + e.Who[1:] + " runs: "
		}
		return e.Problem + run + strings.Join(e.Commands, " && ")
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
	if problem := cloudSignInProblem(name, t, err); problem != nil {
		return problem
	}
	// Not a sign-in the CLI said was missing or expired: a network, a
	// proxy or the cloud itself. Its own words, whole, and no login.
	return fmt.Errorf("%s could not check its sign-in for target %s: %s", tool, name, firstLine(err.Error()))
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
// profile the target names that is not signed in. nil for anything else,
// such as a network or proxy that did not let the CLI through: a login
// would not help.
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
	return nil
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
			return "gcloud auth login " + shellQuote(t.Identity)
		}
		return "gcloud auth login"
	case "azure":
		if t.Tenant != "" {
			return "az login --tenant " + shellQuote(t.Tenant)
		}
		return "az login"
	case "aws":
		command := "aws sso login"
		if why == "missing" {
			command = "aws configure sso"
		}
		if t.Profile != "" {
			command += " --profile " + shellQuote(t.Profile)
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
		e := &signInError{Problem: fmt.Sprintf("%s refused to let %s be read without a sign-in (%s): it is private, or nothing is at that address, and stack %s gives no registry sign-in for it.", host, what, code, stack)}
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

// shellQuote quotes an argument for a POSIX shell when it needs it.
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
// unauthorized: authentication required", or "basic credential not found"
// (a registry that asks for a password, given none). Only the status code
// as Helm prints it and the registry's own error codes count: a 401 in a
// chart version (0.18.401) or a proxy's bare "Forbidden" does not. The
// status is 0 when helm named none.
func helmRefusal(out []byte) (status int, refused bool) {
	lower := bytes.ToLower(out)
	switch {
	case helmStatus401.Match(lower):
		return http.StatusUnauthorized, true
	case helmStatus403.Match(lower):
		return http.StatusForbidden, true
	case helmUnauthorized.Match(lower):
		return http.StatusUnauthorized, true
	case helmDenied.Match(lower):
		return 0, true
	}
	return 0, false
}

var (
	helmStatus401    = regexp.MustCompile(`status code 401\b`)
	helmStatus403    = regexp.MustCompile(`status code 403\b`)
	helmUnauthorized = regexp.MustCompile(`\bunauthorized: authentication required|basic credential not found`)
	helmDenied       = regexp.MustCompile(`\bdenied: (denied|requested access to the resource is denied)|\binsufficient_scope\b`)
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

// signInCheck is one sign-in that doctor checked for a setup file's stacks.
type signInCheck struct {
	// Check says which sign-in it is: "target gcp: signed in to Google
	// Cloud", or why it was skipped.
	Check string `json:"check"`
	// Status is ok, failed, or skipped when the environment gives the
	// credentials and the CLI's sign-in is not used.
	Status  string `json:"status"`
	Target  string `json:"target,omitempty"`
	Stack   string `json:"stack,omitempty"`
	Problem string `json:"problem,omitempty"`
	// SignIn is the fix when the failure is a sign-in: the commands that
	// fix it and who runs them.
	SignIn *signInError `json:"signIn,omitempty"`
}

// signInChecks checks, for the stacks in a setup file, whether each
// target's cloud sign-in works and each registry sign-in's references
// read, with the commands that fix one that does not. It reaches no
// registry: whether a token may read a chart is known only by pulling it,
// which diff does. A file that cannot be read is left to diff to explain.
func signInChecks(ctx context.Context, file string) []signInCheck {
	d, err := readApplyFile(file)
	if err != nil || d.manifest == nil || len(d.manifest.Stacks) == 0 {
		return nil
	}
	m := d.manifest
	var checks []signInCheck
	check := func(c signInCheck, err error) {
		switch c.Status = "ok"; {
		case err == nil:
		case asSignIn(err) != nil:
			c.Status, c.SignIn = "failed", asSignIn(err)
			c.Problem = c.SignIn.Problem
		default:
			c.Status, c.Problem = "failed", firstLine(err.Error())
		}
		checks = append(checks, c)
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
				checks = append(checks, signInCheck{Check: fmt.Sprintf("target %s: the environment gives the %s credentials, so the CLI's sign-in is not checked", s.Target, host.name), Status: "skipped", Target: s.Target})
			default:
				check(signInCheck{Check: fmt.Sprintf("target %s: signed in to %s", s.Target, host.name), Target: s.Target}, targetSignIn(ctx, s.Target, t))
			}
		}
		if s.Registry != nil {
			_, _, _, err := registrySignIn(s)
			check(signInCheck{Check: fmt.Sprintf("stack %s: its registry sign-in for %s reads", name, s.RegistryHost()), Stack: name}, err)
		}
	}
	return checks
}

// printSignInChecks prints signInChecks for a setup file, one line each,
// with the commands that fix a sign-in that fails.
func printSignInChecks(ctx context.Context, out io.Writer, file string) {
	printSignIns(out, signInChecks(ctx, file))
}

func printSignIns(out io.Writer, checks []signInCheck) {
	for _, c := range checks {
		switch {
		case c.Status == "skipped":
			fmt.Fprintf(out, "[--  ] %s\n", c.Check)
		case c.Status == "ok":
			fmt.Fprintf(out, "[ok  ] %s\n", c.Check)
		default:
			fmt.Fprintf(out, "[FAIL] %s: %s\n", c.Check, c.Problem)
			if c.SignIn != nil {
				for _, line := range strings.Split(c.SignIn.Fix(), "\n") {
					fmt.Fprintf(out, "       %s\n", line)
				}
			}
		}
	}
}

// A Kubernetes refusal is said as who may not do what where, and with the
// role binding a cluster admin gives for it: kubectl and Helm print only
// the API server's sentence.

// kubeForbidden is the API server's refusal as kubectl and Helm print it:
// User "bob" cannot list resource "secrets" in API group "" in the
// namespace "team-c" (or "at the cluster scope").
var kubeForbidden = regexp.MustCompile(`User "([^"]+)" cannot ([a-z]+) resource "([^"]+)" in API group "([^"]*)" (?:in the namespace "([^"]+)"|at the cluster scope)`)

// kubeUse is what a command does with a stack, which decides the role a
// refusal may suggest: the built-in edit role only in the stack's own
// namespace and only for a command that changes it, never a person's role
// for the updater.
type kubeUse struct {
	// Namespace is the stack's own namespace, "" when the command has none.
	Namespace string
	// Writes says the command changes the stack: apply, or update without
	// --check. diff, status and update --check only read.
	Writes bool
	// Updater is the stack whose in-cluster updater ran the command: its own
	// Role or binding was refused, which apply puts back.
	Updater string
}

// kubeWritesKey marks a context whose command changes what it plans.
type kubeWritesKey struct{}

// withKubeWrites marks ctx as apply's: a refusal while planning suggests
// what deploying takes, not what reading does.
func withKubeWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, kubeWritesKey{}, true)
}

func kubeWrites(ctx context.Context) bool {
	writes, _ := ctx.Value(kubeWritesKey{}).(bool)
	return writes
}

// kubeAccess is err said as a Kubernetes refusal, with what lifts it, when
// err holds one; err otherwise. In the stack's own namespace that is the
// built-in edit role for a command that writes, read access for one that
// reads. Anywhere else only the refused verb on the refused object is
// suggested, or nothing, for a cluster admin to decide. When err says
// which kubectl context was refused (kubeAt), the stack's namespace is
// looked for: a role bound in a namespace that is not there allows nothing.
func kubeAccess(ctx context.Context, err error, use kubeUse) error {
	if err == nil || asSignIn(err) != nil {
		return err
	}
	text := err.Error()
	m := kubeForbidden.FindStringSubmatch(text)
	if m == nil {
		return err
	}
	user, verb, resource, group, namespace := m[1], m[2], m[3], m[4], m[5]
	if group == "rbac.authorization.k8s.io" && namespace != "" {
		// Roles and their bindings in a namespace: the built-in view and
		// edit roles hold none, and making one grants rights, which takes
		// holding them. The caller says the way on (a cluster admin applies
		// the stack once). At the cluster scope it is a cluster admin's
		// step, as for any object that belongs to no namespace.
		return err
	}
	what := resource
	if group != "" {
		what += "." + group
	}
	object := ""
	if o := kubeObject.FindStringSubmatch(text); o != nil {
		object = o[1]
	}
	// GKE names the Cloud IAM permission that would allow it too.
	iam := ""
	if g := gkeRequires.FindStringSubmatch(text); g != nil {
		iam = fmt.Sprintf(" GKE also allows it through Cloud IAM, with one of the permissions %s on the project.", g[1])
	}
	where := "in namespace " + namespace
	if namespace == "" {
		where = "at the cluster scope"
	}
	if use.Updater != "" {
		return &signInError{
			Problem: fmt.Sprintf("The updater of stack %s was refused: Kubernetes user %s may not %s %s %s.%s", use.Updater, user, verb, what, where, iam),
			Then:    fmt.Sprintf("The updater's Role or a binding is missing or changed: differently diff names it, and differently apply --stack %s puts it back.", use.Updater),
		}
	}
	if namespace == "" {
		return &signInError{
			Problem: fmt.Sprintf("Kubernetes user %s may not %s %s, which belong to no namespace, so no role in a namespace allows it.%s", user, verb, what, iam),
			Then:    fmt.Sprintf("A cluster admin does this step: run the command again from a kubectl context that may %s %s (a cluster admin's), or ask one for a ClusterRole that allows it.", verb, what),
		}
	}
	e := &signInError{Problem: fmt.Sprintf("Kubernetes user %s may not %s %s %s.", user, verb, what, where), Who: "a cluster admin"}
	subject := kubeSubject(user)
	binding := "differently-" + kubeName(user)
	if namespace != use.Namespace {
		// Not the stack's namespace: the ingress controller's, say, which
		// every stack's traffic goes through. Only what was refused.
		stack := "this command names no stack's namespace"
		if use.Namespace != "" {
			stack = "it is not the stack's namespace " + use.Namespace
		}
		if object == "" {
			e.Who = ""
			e.Problem += iam
			e.Then = fmt.Sprintf("A cluster admin decides this step: %s, so no role is suggested for it. Then run the command again.", stack)
			return e
		}
		role := "differently-" + kubeName(verb+"-"+resource+"-"+object)
		e.Problem += fmt.Sprintf(" %s, so the commands allow only that: %s on %s %s.%s", strings.ToUpper(stack[:1])+stack[1:], verb, what, object, iam)
		e.Commands = []string{
			fmt.Sprintf("kubectl create role %s --verb=%s --resource=%s --resource-name=%s --namespace=%s", role, verb, what, shellQuote(object), namespace),
			fmt.Sprintf("kubectl create rolebinding %s-%s --role=%s %s --namespace=%s", binding, kubeName(verb+"-"+resource+"-"+object), role, subject, namespace),
		}
		return e
	}
	switch {
	case use.Writes:
		if resource == "secrets" {
			e.Problem += " Helm keeps each release in a Secret there, and apply also reads and writes the stack's Secrets."
		}
		e.Problem += fmt.Sprintf(" Deploying a stack takes the built-in edit role in %s.", namespace)
		e.Commands = []string{fmt.Sprintf("kubectl create rolebinding %s-edit --clusterrole=edit %s --namespace=%s", binding, subject, namespace)}
	case resource == "secrets":
		e.Problem += " Helm keeps each release in a Secret there, and the built-in view role reads no Secrets, so a viewer cannot see what runs."
		e.Commands = []string{
			fmt.Sprintf("kubectl create role differently-releases --verb=get,list --resource=secrets --namespace=%s", namespace),
			fmt.Sprintf("kubectl create rolebinding %s-releases --role=differently-releases %s --namespace=%s", binding, subject, namespace),
		}
		e.Note = "These let " + user + " read every Secret in " + namespace + ", not only Helm's: the stack's own Secrets hold its keys. Deploying takes the built-in edit role instead, which differently apply names."
	default:
		e.Problem += fmt.Sprintf(" Reading a stack takes the built-in view role in %s.", namespace)
		e.Commands = []string{fmt.Sprintf("kubectl create rolebinding %s-view --clusterrole=view %s --namespace=%s", binding, subject, namespace)}
	}
	e.Problem += iam
	e.Commands = append(namespaceSteps(ctx, err, namespace, e), e.Commands...)
	return e
}

// kubeObject is the refused object's name, when the API server gives one:
// services "traefik" is forbidden: User ...
var kubeObject = regexp.MustCompile(`[a-z0-9.-]+ "([^"]+)" is forbidden: User "`)

// gkeRequires is the permission list GKE adds to a refusal: requires one
// of ["container.roles.create"] permission(s) in Cloud IAM or a Kubernetes
// RBAC role.
var gkeRequires = regexp.MustCompile(`requires one of (\[[^\]]*\]) permission\(s\)`)

// namespaceSteps are the commands that make the namespace a refusal named,
// before a role is bound in it, when it is missing or when the refused
// context cannot tell: a person whose role is bound in another namespace
// is refused the namespace itself whether or not it is there.
func namespaceSteps(ctx context.Context, err error, namespace string, e *signInError) []string {
	var at *kubeContextError
	if !errors.As(err, &at) {
		return nil
	}
	exists, rerr := namespaceExists(ctx, at.kube, namespace)
	switch {
	case rerr == nil && exists:
		return nil
	case rerr == nil:
		e.Problem += fmt.Sprintf(" Namespace %s does not exist, and making one is a cluster admin's step.", namespace)
		return []string{"kubectl create namespace " + namespace}
	}
	e.Problem += fmt.Sprintf(" Whether namespace %s exists cannot be read from kubectl context %s either.", namespace, at.kube)
	return []string{fmt.Sprintf("kubectl get namespace %s >/dev/null 2>&1 || kubectl create namespace %s", namespace, namespace)}
}

// kubeContextError is an error from a kubectl or Helm call, with the
// context it was made from.
type kubeContextError struct {
	kube string
	err  error
}

func (e *kubeContextError) Error() string { return e.err.Error() }
func (e *kubeContextError) Unwrap() error { return e.err }

// kubeAt says which kubectl context err came from, for kubeAccess.
func kubeAt(kube string, err error) error {
	if err == nil || kube == "" {
		return err
	}
	return &kubeContextError{kube: kube, err: err}
}

// kubeSubject is the flag that names a Kubernetes user in a role binding:
// a service account's own flag for system:serviceaccount:NAMESPACE:NAME.
func kubeSubject(user string) string {
	if rest, ok := strings.CutPrefix(user, "system:serviceaccount:"); ok {
		return "--serviceaccount=" + shellQuote(rest)
	}
	return "--user=" + shellQuote(user)
}

// kubeName is a user's name as part of an object's name.
func kubeName(user string) string {
	user = strings.TrimPrefix(user, "system:serviceaccount:")
	return strings.Trim(strings.ToLower(nonName.ReplaceAllString(user, "-")), "-")
}

var nonName = regexp.MustCompile(`[^A-Za-z0-9]+`)

// clusterScoped are the kinds a chart may render that belong to no
// namespace, with the resource kubectl auth can-i names: a person with
// only a namespace's edit role can create none of them.
var clusterScoped = map[string]string{
	"APIService":                     "apiservices.apiregistration.k8s.io",
	"CSIDriver":                      "csidrivers.storage.k8s.io",
	"ClusterIssuer":                  "clusterissuers.cert-manager.io",
	"ClusterRole":                    "clusterroles.rbac.authorization.k8s.io",
	"ClusterRoleBinding":             "clusterrolebindings.rbac.authorization.k8s.io",
	"CustomResourceDefinition":       "customresourcedefinitions.apiextensions.k8s.io",
	"IngressClass":                   "ingressclasses.networking.k8s.io",
	"MutatingWebhookConfiguration":   "mutatingwebhookconfigurations.admissionregistration.k8s.io",
	"Namespace":                      "namespaces",
	"PersistentVolume":               "persistentvolumes",
	"PriorityClass":                  "priorityclasses.scheduling.k8s.io",
	"RuntimeClass":                   "runtimeclasses.node.k8s.io",
	"StorageClass":                   "storageclasses.storage.k8s.io",
	"ValidatingWebhookConfiguration": "validatingwebhookconfigurations.admissionregistration.k8s.io",
}

// clusterScopedRefusal is why apply would stop at helm upgrade, after
// writing the stack's Secrets and needs: the chart, rendered with the
// stack's values, holds objects that belong to no namespace, and the
// stack's kubectl context may not create or change them. nil when it may,
// or when that cannot be told here (the chart does not render without
// what apply makes first, or kubectl cannot answer): apply then says what
// Helm says.
func (w *stackWork) clusterScopedRefusal(ctx context.Context) error {
	if w.chartDir == "" || w.dep == nil {
		return nil
	}
	kinds := w.renderedClusterKinds(ctx)
	if len(kinds) == 0 {
		return nil
	}
	verbs := []string{"create"}
	if w.installed != "" {
		verbs = append(verbs, "patch")
	}
	var refused []string
	for _, kind := range kinds {
		for _, verb := range verbs {
			if allowed, known := kubeCanI(ctx, w.kube, verb, clusterScoped[kind], ""); known && !allowed {
				refused = append(refused, fmt.Sprintf("%s (%s)", kind, verb))
				break
			}
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return &signInError{
		Problem: fmt.Sprintf("The chart, with this stack's values, holds objects that belong to no namespace, and kubectl context %s may not make them: %s. apply would write the stack's Secrets and needs, then stop at helm upgrade.", w.kube, strings.Join(refused, ", ")),
		Then:    fmt.Sprintf("A cluster admin applies this stack, from a kubectl context that may make them, or gives context %s a ClusterRole that may create and patch them. Then run the command again.", w.kube),
	}
}

// renderedClusterKinds are the kinds in clusterScoped that the chart
// renders with the stack's values, sorted. A value a need fills, which
// only apply knows, is a placeholder here: the kinds a chart renders
// rarely hang on a connection's address.
func (w *stackWork) renderedClusterKinds(ctx context.Context) []string {
	nested := map[string]any{}
	for _, v := range w.dep.Values {
		value := v.Value
		if v.Need != "" {
			value = "differently-pending"
		}
		setValue(nested, v.Path, value)
	}
	b, err := yaml.Marshal(nested)
	if err != nil {
		return nil
	}
	if b, err = editedHelmValues(b); err != nil {
		return nil
	}
	f, err := os.CreateTemp("", "differently-render-values-*.yaml")
	if err != nil {
		return nil
	}
	defer os.Remove(f.Name())
	_, werr := f.Write(b)
	if cerr := f.Close(); werr != nil || cerr != nil {
		return nil
	}
	args := []string{"template", w.name, w.chartDir, "--namespace", w.dep.Namespace, "--values", f.Name()}
	for _, file := range w.files {
		args = append(args, "--values", file)
	}
	out, err := toolRun(ctx, "helm", args...)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, part := range strings.Split("\n"+out, "\n---") {
		var doc struct {
			Kind string `json:"kind"`
		}
		if yaml.Unmarshal([]byte(part), &doc) == nil && clusterScoped[doc.Kind] != "" {
			seen[doc.Kind] = true
		}
	}
	return sortedKeysOf(seen)
}

// kubeCanI asks the cluster whether a kubectl context may do verb to a
// resource, in a namespace or at the cluster scope (""), as kubectl auth
// can-i answers: yes, or no with exit status 1. known is false when it gave
// neither answer.
func kubeCanI(ctx context.Context, kube, verb, resource, namespace string) (allowed, known bool) {
	args := []string{"--context", kube, "auth", "can-i", verb, resource}
	if namespace != "" {
		args = append(args, "--namespace", namespace)
	}
	out, err := toolRun(ctx, "kubectl", args...)
	if err == nil {
		answer := strings.TrimSpace(out)
		return answer == "yes", answer == "yes" || answer == "no"
	}
	var exit *exec.ExitError
	if (errors.As(err, &exit) && exit.ExitCode() == 1) || err.Error() == "exit status 1" {
		return false, true
	}
	return false, false
}
