package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/pkg/client"
)

// A stack deployed from its repository (docs/stacks/ci.md): the setup
// file's `ci` names the repository and branch whose GitHub Actions workflow
// runs differently diff on each pull request and differently apply on each
// merge. A stack is deployed by CI or by the updater, never both: the file
// refuses a stack with both, and a workflow run deploys only the stacks
// whose `ci` names its repository.

// cloudSignInEnv tells the CLI that the workflow it runs in signed the
// cloud's CLI in, with GitHub's OIDC token, as the identity `differently
// setup ci github` set up. The targets' AWS profile and gcloud account are
// then left out: they are a person's sign-ins, which mean nothing there.
const cloudSignInEnv = "DIFFERENTLY_CLOUD_SIGN_IN"

// cloudSignInEnvironment is its only value.
const cloudSignInEnvironment = "environment"

func cloudSignInFromEnvironment() (bool, error) {
	switch v := os.Getenv(cloudSignInEnv); v {
	case "":
		return false, nil
	case cloudSignInEnvironment:
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q: its only value is %s, set by a workflow whose cloud sign-in comes from GitHub's OIDC token (docs/stacks/ci.md)", cloudSignInEnv, v, cloudSignInEnvironment)
	}
}

// deploysLine is diff's line on what deploys a stack after this apply: its
// repository's workflow or the updater. "" when neither does, and a person's
// apply is all there is.
func deploysLine(s chart.Stack) string {
	switch {
	case s.CI != nil:
		return fmt.Sprintf("deploys: from GitHub Actions in %s, when a change merges to %s (ci); no updater", s.CI.GitHub, s.CI.BranchOf())
	case s.Updates.InCluster():
		return fmt.Sprintf("deploys: the updater in the cluster moves it within %s in its window (updates.auto); not from a repository", s.Version)
	case s.Updates != nil && s.Updates.Auto:
		return fmt.Sprintf("deploys: the updater, differently update --due run on a schedule of yours (updates.runner: external), moves it within %s in its window (updates.auto); not from a repository", s.Version)
	}
	return ""
}

// githubRun is the GitHub Actions run this is, "" outside one.
func githubRun() (repository, ref string) {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		return "", ""
	}
	return os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_REF")
}

// ciRepositoryProblem is why a GitHub Actions run must leave a stack alone:
// its ci names another repository. "" outside a run, and for a stack
// without ci (the control plane's workflow applies a setup file too).
func ciRepositoryProblem(s chart.Stack) string {
	repo, _ := githubRun()
	if repo == "" || s.CI == nil || strings.EqualFold(s.CI.GitHub, repo) {
		return ""
	}
	return fmt.Sprintf("ci: the stack is deployed from GitHub Actions in %s, and this run is in %s; nothing here touches it", s.CI.GitHub, repo)
}

// ciApplyProblem is why apply in a GitHub Actions run must not deploy a
// stack: its ci names a branch this run is not on (a pull request, another
// branch). "" outside a run, and for a stack without ci.
func ciApplyProblem(name string, s chart.Stack) string {
	repo, ref := githubRun()
	if repo == "" || s.CI == nil {
		return ""
	}
	if want := "refs/heads/" + s.CI.BranchOf(); ref != want {
		return fmt.Sprintf("stack %s is applied from %s of %s, and this run is for %s: nothing was changed", name, want, s.CI.GitHub, ref)
	}
	return ""
}

// ciNamedProblem is why a GitHub Actions run cannot name a stack (diff and
// apply --stack, apply --from): it has no ci. It says the one thing to
// write. A run that diffs or applies the whole file, as the Differently
// deploy workflow does, is not asked this: there only a stack with ci is
// checked, and a file without stacks is as it is outside a run.
func ciNamedProblem(s chart.Stack) string {
	repo, ref := githubRun()
	if repo == "" || s.CI != nil {
		return ""
	}
	return fmt.Sprintf("ci: this is a GitHub Actions run in %s, and the stack has no ci naming it; add `ci: %s` to the stack, or run differently setup ci github, which adds it", repo, ciBlockFor(repo, ref))
}

// ciBlockFor is the ci block that names this run's repository and branch:
// the branch pushed to, or a pull request's base branch. The branch is left
// out when it is main, ci's default, or when the run says neither.
func ciBlockFor(repo, ref string) string {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok {
		branch = os.Getenv("GITHUB_BASE_REF")
	}
	if branch == "" || branch == chart.DefaultCIBranch {
		return fmt.Sprintf("{github: %s}", repo)
	}
	return fmt.Sprintf("{github: %s, branch: %s}", repo, branch)
}

// ciApplyProblems is ciApplyProblem for each stack that would change.
func ciApplyProblems(items []planned) error {
	var lines []string
	for _, it := range items {
		if it.Kind != "stack" || it.work == nil || len(it.steps) == 0 {
			continue
		}
		if why := ciApplyProblem(it.Name, it.work.stack); why != "" {
			lines = append(lines, why)
		}
	}
	if len(lines) > 0 {
		return fmt.Errorf("%s", strings.Join(lines, "\n"))
	}
	return nil
}

// loadStackPlan plans only the named stacks (diff and apply --stack): what
// a CI job runs for the stacks of one target. Nothing the server keeps is
// read, so the job needs no key to it. In a GitHub Actions run, a named
// stack must have ci naming the run's repository.
func loadStackPlan(ctx context.Context, c *client.Client, file string, names []string) ([]planned, error) {
	d, err := readApplyFile(file)
	if err != nil {
		return nil, err
	}
	if d.manifest == nil {
		return nil, fmt.Errorf("--stack: %s is not differently.yaml version %d, which holds stacks", file, manifest.Version)
	}
	seen := map[string]bool{}
	for _, n := range names {
		if _, ok := d.manifest.Stacks[n]; !ok {
			return nil, fmt.Errorf("--stack %s: %s has no such stack (it has %s)", n, file, strings.Join(manifest.Names(d.manifest.Stacks), ", "))
		}
		seen[n] = true
	}
	srv := &stackServer{c: c, pools: map[string]string{}, templates: map[string]bool{}}
	for name, p := range d.manifest.Pools {
		srv.pools[name] = p.Adapter
	}
	for name := range d.manifest.Templates {
		srv.templates[name] = true
	}
	var items []planned
	var rest []string
	for _, n := range manifest.Names(d.manifest.Stacks) {
		if !seen[n] {
			continue
		}
		if why := ciNamedProblem(d.manifest.Stacks[n]); why != "" {
			items = append(items, planned{Kind: "stack", Name: n, Action: actBlocked, Details: []string{why}})
			continue
		}
		rest = append(rest, n)
	}
	// No health job: one is planned only from all of a target's stacks, and
	// a plain apply plans it (planHealthJobs).
	named, _ := planStackWorkNamed(ctx, d.manifest, file, srv, rest)
	return append(items, named...), nil
}
