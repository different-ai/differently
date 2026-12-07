---
name: install-wizard
description: Change or debug Differently's install wizard (`differently setup install`) and its cloud-readiness steps — enabling the GKE API, registering AKS, installing the GKE auth plugin, connecting kubectl, creating clusters, installing OpenSandbox — or turn a new setup blocker people hit into a step the wizard takes for them. Use when someone reports a wizard error such as "Could not list Kubernetes clusters", "Deploy unavailable" or a missing prerequisite, or asks the wizard to set something up.
---

# Install wizard: remove the blocker, don't report it

The wizard exists so people never leave it to fix their cloud. When a check
fails, the answer is a step the wizard runs (with its commands shown), not a
message pointing to the cloud console. Messages are for what only a person can
do: billing, permissions someone else grants, an expired sign-in.

## Where things are

| Piece | File |
| --- | --- |
| Discovery per cloud (`installCloudHost`), plan, deploy | `cmd/differently/install_wizard.go` |
| Readiness steps (`installFix`), failure classification, `prepare` CLI, `/local/install/fix` routes | `cmd/differently/install_cluster.go` |
| Approval step (`fixBootstrap`): a setup file target installed from the cloud's console, offered without a cloud CLI and never run by the server | `cmd/differently/install_bootstrap.go`, the template and link in `infra_bootstrap*.go` (`renderApproval` on the page) |
| Install OpenSandbox (`openSandboxSteps`, pinned images, values) | `cmd/differently/install_opensandbox.go`, charts vendored in `deploy/opensandbox` |
| Other routes (status, review, deploy, login, job) | `cmd/differently/console_install.go` |
| Page | `cmd/differently/localconsole/install.{html,js,css}` (`renderFixes`, `pollFix`) |
| Tests | `install_cluster_test.go` (`clusterFixture`), `install_opensandbox_test.go` (real `helm template` render; opt-in live install), `install_wizard_test.go` (`installFixture`) |
| User guide | `docs/guides/install-wizard.md` (table under "Get a cloud ready from the wizard") |
| Agent guide | `docs/guides/agents.md` (Task C), served as `/agents.txt` |

All cloud CLI calls go through `toolRun`/`toolLook` (discovery, stderr's first
line comes back as the error) and `runInstallCommand` via `installExec`
(steps and deploy). Tests replace those three; never call a real cloud from a
test.

## The contract for a step

1. Discovery detects the condition and appends an `installFix` to
   `host.Fixes` with a plain label, a detail that says what it changes and who
   bills it, and the exact `Commands`.
2. `resolveInstallFix` re-runs discovery for the same account and identity
   and runs a step only if it is offered again (for `connect-cluster`, the
   same cluster and location). Inputs the user types (cluster name, location,
   resource group) are checked against the regexes at the top of
   `install_cluster.go`, and nothing they type may begin with `-`.
3. The server builds every command, and `runInstallFix` takes the program
   from the `installFixTools` allowlist (CodeQL flags anything else). The
   request type has no command field and the decoder rejects unknown fields;
   keep it that way. Secrets go through standard input (`installStep.Input`)
   with a `Show` line for review, never through arguments.
4. Steps run in the background as `installWizardSession.fix`; the page polls
   `GET /local/install/fix` and rediscovers when a step finishes, so the next
   step (or the new target) shows up by itself.
5. Prefer idempotent commands, and put prerequisites inside the step that
   needs them (cluster creation enables the API first).

## Adding a step for a new blocker

1. Reproduce the failure text from the real CLI (read-only commands are fine
   to run: `gcloud ... list`, `az ... list`, `kubectl get`). Note the
   distinctive substring.
2. Classify it in `installListProblem`, or detect it in `installCloudHost`
   if it is not a listing failure. Add the command builder next to the
   others.
3. Add a case to `clusterFixture` and assert the message and the offered IDs,
   plus a refusal when the step is not offered.
4. Add the row to the guide's table and, if agents should know, a line in
   `docs/guides/agents.md`. Keep the CLI names in `installFixCmd`'s help in
   step with the constants.

## Checking your work

```bash
go test -race ./cmd/differently/
node --check cmd/differently/localconsole/install.js
go build -o /tmp/dly ./cmd/differently && /tmp/dly setup install prepare --cloud gcp --account PROJECT --list
/tmp/dly setup install --no-open   # open the printed URL to see the page
```

`prepare --list`, and `prepare STEP` without `--yes`, only read. Running a
step against a real account (`--yes`, or the button) changes the person's
cloud, and `create-cluster` creates billable nodes: get the owner's OK first,
and say in the PR and in `install-wizard.md`'s Verification table what ran
for real and what only ran against fakes. Then follow AGENTS.md: `make verify`,
a PR against `pre-release`.

## Upgrading OpenSandbox

Follow `deploy/opensandbox/README.md`: copy the three charts from the new
commit, take the image digests from that release's BOM, update
`openSandboxRelease`, and run `go test ./cmd/differently -run OpenSandbox`
(the render test needs Helm). A live check is
`DIFFERENTLY_LIVE_OPENSANDBOX_CONTEXT=CONTEXT go test ./cmd/differently -run TestLiveInstallOpenSandbox -v`
against a cluster the owner approved.

## Not done yet

- The plan does not set `opensandbox.lineEndings: kept`, which the docs say
  execd `release-1.2.0` needs. The adapter then strips trailing line endings
  from exec output.
- Fast Sandbox (microVM) installs, a snapshot registry for pause, and egress
  restrictions for sandboxes are not set up by the wizard.
