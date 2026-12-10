---
name: differently
description: Install, set up and run Differently, the open-source control plane that places agents' sandboxes on infrastructure a team controls and deploys applications from their Helm chart into the team's own AWS, Google Cloud or Azure account, on a Kubernetes cluster or with no cluster on ECS on Fargate, Cloud Run or Container Apps. Use when someone asks to install or try Differently or its `differently` CLI, open its local console, run sandboxes for a team (Docker host, Linux VM, Kubernetes), call sandboxes from code, write or review a differently.yaml setup file, deploy an application (a stack) from a chart, turn on automatic updates from a signed feed, point a domain at a stack with a DNS entry, or set up the GitHub Actions workflow that `differently setup ci github` writes and what it needs.
license: Apache-2.0
compatibility: Needs a shell on macOS, Linux or WSL that can run the differently CLI, and network access to install it and to reach the person's clouds.
metadata:
  homepage: https://different-ai.github.io/differently/
  source: https://github.com/different-ai/differently/tree/pre-release/skills/differently
---

# Differently

Differently does two jobs, both set up from one file, `differently.yaml`,
that the person reviews before anything changes:

- **Sandboxes.** Applications and agents ask one API for a sandbox, and
  Differently places it on a pool the policy allows (OpenSandbox on the
  team's own infrastructure, or Daytona and Freestyle when approved).
- **Stacks.** It deploys an application from its Helm chart into the
  person's cloud account, with the database, cache and buckets it needs, on
  a Kubernetes cluster or on the cloud's container service.

The full steps, each with a check, are in
<https://different-ai.github.io/differently/agents.txt>. Read the task this
skill names there before you run it. Every docs page is also Markdown: add
`index.md` to its address.

## Start every time

```bash
differently --version
```

If it is missing, install the newest release (macOS, Linux or WSL), with
`brew install different-ai/tap/differently` or:

```bash
curl -fsSL https://different-ai.github.io/differently/install.sh | sh
export PATH="$HOME/.local/bin:$PATH"
```

The first three commands people run are that install command,
`differently run -- echo hello` and `differently console`.

Before a command you have not run in this session, read its
`differently COMMAND --help`. The installed CLI is right: if a command or
flag here is missing there, the release is older than this skill. Say so,
and offer to install the newest release.

## Rules

- **Ask before anything that costs money or changes something outside
  this machine.** Show the review first, name the cloud, the account or
  project and the location, and wait for a clear yes for that plan:

  | Command | What it does |
  |---|---|
  | `differently cloud apply --yes` | Networks, NAT gateways, state buckets and, when needed, a cluster. Billable. |
  | `differently apply` | Deploys stacks: load balancers, services, managed databases. Billable; taking a stack out of the file removes nothing. Also changes the server's pools, policy and templates when the file names them. |
  | `differently remove STACK --review VALUE` | Deletes a stack, its Secrets and its managed needs after a snapshot. Data a need gets after its snapshot, or with none, is lost. |
  | `differently cloud destroy TARGET --review VALUE` | Destroys the target's cluster, network and state bucket. Cannot be undone. |
  | `differently update` | Moves a stack to a newer version. |
  | `differently cloud dns apply NAME --review VALUE` | Writes public DNS records. |
  | `differently setup ci github --create` | Creates identities in the person's cloud. Not billed. |
  | `differently setup install prepare FIX --yes` | `create-cluster` is billable; `install-opensandbox` installs cluster-wide CRDs. |
  | `differently setup connect PROVIDER` | Adds an external provider as a pool. |
  | `differently tools install TOOL --yes`, or any command with `--install-tools` | Installs software without asking. |

  Everything else in this skill only reads, or writes only on this machine:
  `diff`, `cloud diff`, `cloud estimate`, `cloud dns diff`, `remove` and
  `cloud destroy` without `--review`, `chart check`, `status`, `wait`,
  `update --check`, `version`, `discover`, `tools`, `init`, `open`,
  `render`, `console`, `console show`, `console --practice`.
- **Work in the CLI, show the person in the console.** Start
  `differently console` once, in the background: it opens its own window
  on the person's machine and keeps running, and running it again brings
  that window forward. When the person asks what is connected, what is
  deployed or where to change something, run
  `differently console show SCREEN [PROJECT] [--highlight WORDS] -o json`
  (screens such as `machine`, `projects`, `deployments`, `configuration`,
  `costs`; a project by name or ID) and read `answered` and `found`. Never
  open the console's address in a browser of your own.
  <!-- Remove this note in the release that ships `differently console show` (the first after v0.1.0-rc.10); do not bump its version. -->
  Version note: `console show` is newer than `v0.1.0-rc.10`. With that
  release or an older one, start `differently console` once, keep that
  command running, and tell the person which screen to open. It prints the
  session link when it starts, so keep its output out of chat.
- **Wait with one command, read JSON.** Never poll with `sleep` in a loop
  or read words meant for a person. `differently wait cluster TARGET`,
  `wait healthy STACK`, `wait version STACK VERSION`,
  `wait address ADDRESS` and `wait update STACK --since 10m` block until
  the condition holds and exit 0; 1 means it cannot hold without a person,
  2 means `--timeout` passed. `apply`, `update` and `cloud apply` exit 3
  when they need a yes and changed nothing, so exit 0 always means done. With
  `-o json`, `wait`, `status`, `diff`, `apply`, `chart check`, `doctor`,
  `cloud diff`, `cloud apply` and `cloud estimate` print one JSON document
  with `ok`, `exit`, `reasons` (`code`, `text`, `subject`) and `next`
  (commands to run) beside their own fields, and the words on standard
  error. A `next` command that costs money still needs a yes.
- **Name one stack.** `differently diff --stack NAME` and
  `apply --stack NAME` read that stack's chart and plan its needs only.
  Without `--stack`, every run pulls every stack's chart again and plans
  every stack's managed needs with `tofu`.
- **Credentials are references, never values.** The setup file names
  `env:NAME` or `file:/path`. The person sets the variable in their own
  shell or runs `gh secret set NAME` themselves. Never ask for a token in
  chat, write one into a file or print one. Never print the dev token
  (`~/.differently/dev/token`) or a console session link into a shared
  place.
- **Dev mode has no isolation.** Never run code the person does not trust
  on it.
- **Leave placement alone** unless the person asked to change pools,
  policies or external providers.
- **Report what the CLI verified**, and say what is not verified yet:
  container services (ECS on Fargate, Cloud Run, Container Apps) are tested
  against fakes of each cloud's tools and have not deployed a stack in a
  real account; on a cluster, a stack has run on GKE and kind, not on AWS or
  Azure; no DNS entry has written to a public zone; the GitHub Actions
  workflow has not run on GitHub.

## Choose what to set up

Ask what the person wants, then follow the row. Rows combine: a stack can
have a DNS entry and either automatic updates or GitHub Actions.

| The person wants to | Do | agents.txt |
|---|---|---|
| Try sandboxes or the console | `differently run -- echo hello`, then `differently console` | Task A |
| Call sandboxes from code | TypeScript, Python or Go SDK, or HTTP | Task B |
| Isolated sandboxes on one trusted machine | [One Docker host](https://different-ai.github.io/differently/docs/deploy/docker/index.md): one Compose file | Task C |
| A sandbox service for a team | One Linux VM, a Kubernetes cluster, or `differently cloud apply` | Task C |
| Look at or change a running installation | `differently console -o json`, `differently capabilities` | Task D |
| Deploy an application from its Helm chart | A stack, on a cluster or with no cluster | Task E |
| Have new releases install themselves | `updates.auto` with a version range | Task F |
| Reach it at their own domain | A DNS entry that names the stack | Task G |
| A diff on each pull request, apply on merge | `differently setup ci github` | Task H |
| Take a trial or test install down | `differently remove`, then `differently cloud destroy` | Task I |
| Try setup with nothing created or billed | `differently console --practice` | |

**A cluster or not?** A stack runs on a cluster when the target has one,
the installation runs OpenSandbox there, the stack has `egress` rules, or
the chart holds objects only Kubernetes runs (`differently chart check`
says where it can run). Otherwise it can run on the container service.
When the person wants no cluster, write `runsOn: ecs`, `cloud-run` or
`container-apps`: a chart that cannot run there is then refused with the
reason instead of getting a cluster, and GitHub Actions diffs pull requests
only for stacks whose `runsOn` names a container service.

**Updates or GitHub Actions?** Updates take the author's new releases
inside a window, with no pull request. GitHub Actions changes the stack
only when a change to the setup file merges. Never both on one stack.

## Deploy an application (Task E)

Needs: the cloud's CLI signed in (`aws`, `gcloud` or `az`), `helm`, and
`tofu` or `terraform` 1.11.1 or later; `kubectl` for a cluster. Ask for the
chart and its registry sign-in, the account and region, the address and its
DNS zone, the profile, and whether each database is the cloud's or one they
run. With `small` and `production` every database, cache and bucket is the
cloud's managed service; `evaluation` runs them in a container on a cluster
and at the smallest managed size on a container service;
`existing: env:NAME` uses theirs.

```bash
differently tools                       # helm and tofu or terraform
differently discover                    # the signed-in accounts; whether the container service can be used
helm pull oci://registry.example.com/charts/notes --version 1.4.2 --untar --untardir charts
differently chart check charts/notes    # the chart contract, and where it can run
```

With no cluster, the setup file holds only the target and the stack:

```yaml
version: 2
installation: acme
targets:
  prod: {cloud: aws, account: "123456789012", location: us-east-1}  # Azure also needs resourceGroup
stacks:
  notes:
    release: oci://registry.example.com/charts/notes
    version: 1.4.2              # or a range such as ^1.4.0
    target: prod
    runsOn: ecs                 # cloud-run on gcp, container-apps on azure
    profile: small              # evaluation, small or production
    inputs: {address: notes.acme.com}
    # needs: {database: {existing: env:NOTES_DATABASE_URL}}
    # secrets: {SMTP_PASSWORD: env:NOTES_SMTP_PASSWORD}
```

For a cluster Differently creates, start from
`differently init DIR --no-discover --target prod=aws:123456789012:us-east-1`
(it adds `cluster` and `runtime.opensandbox`, which give the target a
cluster) and add the stack. For a cluster that runs already, give the stack
`context: KUBECTL_CONTEXT` instead of `target`. On a cluster, the context
needs `edit` in the stack's namespace (`view` cannot read the Secrets Helm
keeps releases in), and `cluster-admin` once for `updates.auto` and the
ingress. When the cluster refuses, say which right the message names and
who grants it ([what each command needs](https://different-ai.github.io/differently/docs/guides/permissions/index.md)).

```bash
differently open .                      # no problem in the file
differently cloud diff                  # the target's network and, if needed, cluster
differently cloud apply --yes           # after a yes; billable
differently wait cluster prod           # only when the target gets a cluster
differently diff --stack notes          # runs on, needs, downtime lines, the health job
differently apply --stack notes         # after a yes; billable; ends with "Next for stack NAME:"
differently wait healthy notes          # every service ready, read where it runs
differently wait address notes.acme.com # HTTPS answers with a valid certificate, once DNS points at it
differently status -o json              # ok, reasons, next and "open" for each stack
```

With no domain yet, a stack on a cluster may say `inputs: {address:
trial}`: diff names it `<stack>.<ingress address>.sslip.io` from the
cluster's ingress controller, every address and its certificate included,
with no DNS. It is for a trial only (sslip.io is a public DNS service run by
a third party); ECS, Cloud Run and Container Apps refuse it. `apply` ends
with the stack's addresses, the first that answers marked `← open this`,
and the chart's first-run steps (`open` in `status -o json`). A step that
reads a Secret key, such as a first administrator's code, comes with the
command that reads it: give it to the person to run, and never paste the
value into the conversation.

`differently cloud estimate` prices what each target gets: a cluster's
nodes, or without one the NAT gateway on AWS and each stack's services and
load balancer. Managed needs are not in it. Without a terminal,
`apply` needs `--accept-downtime` for a change that stops the application;
add it only when the person accepts the downtime. On ECS on Fargate,
`apply` waits up to 40 minutes for ACM's validation record: run it in the
background or a second terminal and write the DNS records it prints (Task
G) while it waits. A private registry needs the stack's `registry` field.

## Automatic updates (Task F)

Needs a version range and a chart whose author publishes a signed update
feed.

```yaml
    version: "^1.4.0"
    updates:
      auto: true
      window: {days: [sat, sun], start: "02:00", hours: 3, timeZone: Europe/Paris}
      runner: external          # with no cluster; leave out on a cluster
```

On a cluster, `differently apply` installs the updater as a CronJob. With
no cluster, Differently runs no updater in the account: a schedule of the
person's runs `differently update --due` with the same file and the same
access as `apply`. That job needs the CLI, `helm`, `tofu` or `terraform`,
a sign-in with `apply`'s rights and every `env:` value the stack
references; `--due` does nothing outside the window, so running it every
15 minutes is fine. `differently update --check` says what would happen and
why a version waits; with `-o json`, each waiting version has a `reason`,
the steps in `do` and the `command` that takes it. A version whose
`stack.yaml` changed the entry's settings, asks for something new, needs
downtime, or failed waits for a person. `differently update STACK` takes it
once the file gives what it asks for; `--accept-downtime` takes downtime
now, and `--accept-downtime --in-window` lets the updater take that one
version inside its window, changing nothing now. Downtime is the person's
yes. `--retry` tries a failed version again.
`differently wait update notes --since 1m` waits for the updater's next run
and exits 1 if that update failed or was rolled back;
`differently wait version notes 1.5.0` waits for one version.

## DNS for a stack's domain (Task G)

```yaml
dns:
  acme:
    provider: cloudflare        # cloudflare, vercel, route53, google or azure
    zoneId: 023e105f4ecef8ad9ca31a8372d0c353
    zone: acme.com
    stack: notes
```

Credentials: `CLOUDFLARE_API_TOKEN` (Zone Read and DNS Read, plus DNS Edit
for apply, on this zone only), `VERCEL_TOKEN` (with `teamId`), or the
`aws`, `gcloud` or `az` sign-in for `route53` (`zoneId`), `google`
(`project`, `managedZone`) and `azure` (`subscription`, `resourceGroup`).

```bash
differently cloud dns diff acme                     # each record, why, and a review value
differently cloud dns apply acme --review VALUE     # after a yes
differently cloud dns diff acme                     # Every record matches
```

It never deletes a record. A record that exists with another value changes
only when the entry's `replace` lists it. On Container Apps, run
`differently apply` again once the records exist. Cloudflare shows the zone
ID on the zone's Overview page. The GitHub Actions diff job reads only
Route 53, Cloud DNS and Azure DNS zones in the target's own account: never
put a DNS token in a repository secret.

## GitHub Actions (Task H)

Use it when the setup file is in a GitHub repository and the team wants a
diff on each pull request and an apply on each merge. Not for a stack the
updater keeps, a stack on a kubectl `context`, or another CI system.

The person must provide:

- every credential reference in a deployed stack as `env:NAME` (`file:` and
  `secret:` are refused);
- rights in each target's cloud to create two identities (AWS: an IAM OIDC
  provider and two roles; Google Cloud: a workload identity pool, a provider
  and two service accounts; Azure: two managed identities with federated
  credentials), and then to grant them the rights the command prints;
- one repository secret per `env:` reference (`gh secret set NAME`, which
  asks for the value), and on Google Cloud and Azure the repository
  variables it prints (`gh variable set`);
- a ruleset or branch protection that requires a review on the branch;
- for a diff on pull requests, each stack's `runsOn` naming a container
  service (with `runsOn` left out or `cluster`, the target gets only an
  apply job).

Do the deploy once from a terminal first: the workflow applies stacks, not
targets, so `differently cloud apply --yes` must have run, and only a plain
`differently apply` makes the health job that `differently status` reads.

Rights to grant, with nothing narrower (none checked in a real account
yet): AWS `AdministratorAccess` for apply, `ReadOnlyAccess` for diff;
Google Cloud `roles/editor` and `roles/resourcemanager.projectIamAdmin` for
apply, `roles/viewer` and `roles/storage.objectViewer` on the state bucket
for diff; Azure Contributor and Role Based Access Control Administrator on
the resource group and Storage Blob Data Contributor on the state account
for apply, Reader and Storage Blob Data Reader for diff.

```bash
differently setup ci github             # --stack, --branch, --repository when the defaults are wrong
differently setup ci github --create    # after a yes: creates the trust as the person is signed in
```

It adds `ci` to each stack, writes `.github/workflows/differently-stacks.yml`
and `deploy/github-actions/`, and prints the trust, variables, secrets,
rights and DNS reads for each target. No cloud key is stored: each job
signs in with GitHub's OIDC token.

| Event | Job | Runs |
|---|---|---|
| Pull request into the branch (not from a fork) | diff, as the identity that trusts `repo:OWNER/NAME:pull_request` | `differently diff --stack NAME --no-state-lock`, and `cloud dns diff` for Route 53, Cloud DNS or Azure DNS entries in the target's account, posted as a comment; writes nothing. No diff job for a target whose stacks may run on its cluster. |
| Push to the branch (a merge) | apply, as the identity that trusts `repo:OWNER/NAME:ref:refs/heads/BRANCH` | `differently apply --stack NAME`; never takes downtime, never writes DNS |
| **Run workflow** with **accept downtime** | apply | `apply --accept-downtime` |

On each pull request, review the `runs on:` and `downtime:` lines, versions,
images, new needs and the `deploys:` line. "Secrets were not compared" is
expected: the apply job compares them. Commit and push only when the person
says so.

## Take a stack or a target down (Task I)

Each command prints its plan and a review value without `--review`, and
runs only that plan with it. Show each plan and wait for a yes for it.

```bash
differently remove notes                   # what is deleted, lost, kept
differently remove notes --review VALUE    # after a yes
differently cloud destroy prod             # once no stack is left on it
differently cloud destroy prod --review VALUE
```

Report the snapshots, each `~`, `data lost:`, `kept:` and `dns:` line; on
Azure no snapshot outlives the server, and the plan says the data is lost.
A line starting with `!` is a refusal: deletion protection on a need,
which only the person decides to lift (`deletionProtection: false` under
`stacks.NAME.needs.ROLE`, then `apply`), or, for `cloud destroy`, a stack
still deployed on the target, a cluster it cannot read or whose kubectl
context points at another cluster (`cloud connect` first), or a file that
differs from the state on Google Cloud (the person decides the fix). `remove` keeps Cloud SQL's final backup unless the person agrees to
`--no-final-backup`; `cloud destroy --keep-state-bucket` keeps the state
bucket. An error that gives a `state rm`, `force-unlock` or `state push`
command gives it filled in: run it only on a yes. Neither command edits the
setup file: take `stacks.NAME` out, or the next `apply` deploys it again.
`remove`'s `read:` lines say what it checked (the deployment, the
namespace, the needs and updater states). Run `cloud destroy` in the
background; it takes many minutes, prints its steps, shows the tool's
output only for a step that fails (`--verbose` for all of it), and takes
the destroyed cluster's kubectl context out of the kubeconfig.

## Read more

- Steps with checks: <https://different-ai.github.io/differently/agents.txt>
- Deploy with no cluster: <https://different-ai.github.io/differently/docs/stacks/without-a-cluster/index.md>
- Deploy from a chart: <https://different-ai.github.io/differently/docs/stacks/deploy/index.md>
- Automatic updates: <https://different-ai.github.io/differently/docs/stacks/updates/index.md>
- DNS entries: <https://different-ai.github.io/differently/docs/guides/dns/index.md>
- GitHub Actions: <https://different-ai.github.io/differently/docs/stacks/ci/index.md>
- What each command needs: <https://different-ai.github.io/differently/docs/guides/permissions/index.md>
- Every command and flag: <https://different-ai.github.io/differently/docs/reference/cli/index.md>
- Every page: <https://different-ai.github.io/differently/llms.txt>
