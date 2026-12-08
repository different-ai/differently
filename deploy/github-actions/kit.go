// Package githubactions holds the files of the GitHub Actions kit that
// differently setup ci github writes into a repository beside its
// workflow: the same files the control plane's workflow, differently.yml,
// uses from this folder.
package githubactions

import _ "embed"

// SignInPath is where the sign-in action is, in this repository and in
// one the kit is copied or written into.
const SignInPath = "deploy/github-actions/sign-in/action.yml"

// FetchReleasePath is where the script that fetches a release, checked by
// its SHA-256, is.
const FetchReleasePath = "deploy/github-actions/fetch-release.sh"

// SignIn signs a cloud's CLI in with the job's GitHub OIDC token.
//
//go:embed sign-in/action.yml
var SignIn []byte

// FetchRelease fetches the Differently CLI or chart of a release and checks
// its SHA-256.
//
//go:embed fetch-release.sh
var FetchRelease []byte
