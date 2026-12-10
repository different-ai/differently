# Deploy stacks from GitHub Actions

| | |
|---|---|
| Status | Built: `differently setup ci github`, which writes a workflow for AWS, Google Cloud and Azure targets and prints the trust it signs in with (or creates it with `--create`); `differently diff --stack` and `apply --stack`; `differently diff --no-state-lock`; `differently cloud connect`; the `ci:` field and its rules. A target whose stacks may run on its cluster gets no diff job yet ([a target with a cluster](#a-target-with-a-cluster)). [What is not built](#what-is-not-built). |
| Checked on | Golden workflows and output for each cloud, linted with actionlint; the trust's scope; every refusal; no secret value in any file it writes; `--create` against fake cloud CLIs. Not yet in a real GitHub repository or a real cloud account: [how it was checked](#how-it-was-checked). |

Many teams keep the setup file in a repository and change it through pull
requests. They want each pull request to show what would change, and each
merge to change it. Differently writes that workflow for GitHub Actions:

- **A pull request** runs `differently diff` for the stacks and posts the
  result on the pull request as a comment. Today this holds for stacks on a
  container service; [a target with a cluster](#a-target-with-a-cluster)
  gets no diff job yet.
- **A merge** runs `differently apply` for them.
- **No cloud key is stored.** Each job signs in with GitHub's OIDC token as
  an identity on the target's cloud that trusts only this repository: the
  pull requests for `diff`, one branch for `apply`.
- **No secret is in the repository.** The stack's credentials are `env:`
  references, filled from the repository's secrets.

A stack is changed by CI or by the [updater](updates.md), never both.
[The updater or CI](#the-updater-or-ci) explains how to choose and how to move
a stack between them.

**In a GitHub Actions run**, Differently names a stack only when the stack's
`ci` names that run's repository. `diff --stack`, `apply --stack` and
`apply --from` refuse a stack without `ci`, and the refusal gives the one
thing to write:

```text
! stack/notes
    ci: this is a GitHub Actions run in acme/infra, and the stack has no ci naming it; add `ci: {github: acme/infra}` to the stack, or run differently setup ci github, which adds it
```

A stack whose `ci` names another repository is never touched, and `apply`
changes a stack only in a run for its `ci` branch. A run that diffs or
applies the whole file, as the
[workflow that deploys Differently](#the-workflow-that-deploys-differently)
does, checks only the stacks that have `ci`. A stack without `ci`, and a
file with no stacks, are diffed and applied there as at your terminal. These
rules stop a run from changing a stack by mistake. What a run can change in
the cloud is decided by the identity it signs in as
([signing in](#signing-in)).

## Set it up

Run this in the repository that holds the setup file:

```bash
differently setup ci github
```

It does three things:

1. It marks each stack it deploys with `ci:` in the setup file, and keeps the
   file's comments.
2. It writes the workflow, `.github/workflows/differently-stacks.yml`, and the
   two files it uses: `deploy/github-actions/sign-in/action.yml`, which signs
   in to each cloud, and `deploy/github-actions/fetch-release.sh`, which
   downloads the CLI and checks its sha256.
3. For each target, it prints the trust to create, the repository variables
   and secrets to set, and the rights to give.

```text
differently.yaml: stack notes: ci
Wrote .github/workflows/differently-stacks.yml
Wrote deploy/github-actions/sign-in/action.yml
Wrote deploy/github-actions/fetch-release.sh

Trust for target prod on AWS, to run as yourself (or run this again with --create):

aws iam create-open-id-connect-provider --url https://token.actions.githubusercontent.com --client-id-list sts.amazonaws.com ...
aws iam create-role --role-name differently-ci-82d90a77-diff ... '{"Statement":[{"Action":"sts:AssumeRoleWithWebIdentity","Condition":{"StringEquals":{"token.actions.githubusercontent.com:aud":"sts.amazonaws.com","token.actions.githubusercontent.com:sub":"repo:acme/infra:pull_request"}}, ...
aws iam create-role --role-name differently-ci-82d90a77-apply ... "token.actions.githubusercontent.com:sub":"repo:acme/infra:ref:refs/heads/main" ...

Repository secrets for target prod, one per env: reference (gh asks for each value):

gh secret set NOTES_DATABASE_URL --repo acme/infra
gh secret set NOTES_SMTP_PASSWORD --repo acme/infra   # apply only

Rights for target prod: the trust above grants none. Give each identity what its job does, as narrowly as you know how (none of this has been checked against a real account):
  ...

Commit differently.yaml, .github/workflows/differently-stacks.yml and the kit, open a pull request, and its diff is posted on it.
```

Then commit those files and open a pull request. Its diff appears on it as a
comment.

Running the command again rewrites the workflow from the setup file. Do that
after you add a stack or a target, or rename a credential.

| Flag | What it does |
|---|---|
| `--stack NAME` | Deploy this stack. Repeat it for more. By default the command picks the stacks whose `ci` already names the repository, or every stack if none does. |
| `--repository OWNER/NAME` | The GitHub repository. By default it is read from git's `origin` remote. |
| `--branch NAME` | The branch whose merges are applied: `main` unless the stacks' `ci` names another. |
| `--create` | Create the trust with the cloud's CLI, signed in as you, instead of printing it ([below](#create-the-trust-for-you)). |
| `--move` | Take a stack away from the updater ([below](#the-updater-or-ci)). |
| `--release`, `--sha256` | The Differently release the workflow runs, and the sha256 of its `linux_amd64` archive. By default this CLI's release, with the sha256 from that release's `checksums.txt`. |
| `--dir` | The repository's folder. By default it is the git repository that holds the setup file. |

The setup file must be inside the repository. A stack that runs only on a
kubectl context (`context:`) is refused, because a GitHub job does not have
your kubeconfig.

## In the setup file

```yaml
stacks:
  notes:
    target: prod
    runsOn: ecs
    release: oci://ghcr.io/acme/charts/notes
    version: 1.4.2
    needs:
      database: {existing: 'env:NOTES_DATABASE_URL'}
    secrets:
      SMTP_PASSWORD: env:NOTES_SMTP_PASSWORD
    ci:
      github: acme/infra
      # branch: release      # main when left out
```

`ci.github` is one repository, `OWNER/NAME`. `ci.branch` is one branch name.
Neither takes a wildcard or a pattern. A stack with both `ci` and
`updates.auto` is refused when the file loads.

## What the workflow does

Each target gets an apply job. A target whose stacks all run on a container
service also gets a diff job. Each job signs in to that target's account and
to no other.

**diff (target T)** runs on a pull request into the branch. It checks out
the pull request and installs Helm, OpenTofu and the pinned CLI. It signs in
as the target's diff identity and runs:

```bash
differently diff -f differently.yaml --stack notes --no-state-lock
```

It posts the result as one comment per target, and edits that comment on
each new push. A diff too long for a comment keeps its start and its end,
where `diff` sums up, and the whole output is in the job's log. The job
fails when `diff` fails. Pull requests from forks are
not diffed, because GitHub gives them no OIDC token.

`--no-state-lock` plans without taking each state's lock, so `diff` only
reads the state and the diff identity needs no right to write it. A diff
taken while an apply writes the state can be stale; the next push to the
pull request diffs again. Only `diff` has the flag. `apply` always takes the
lock, and so does a plan that would have to create the state.

**apply (target T)** runs on a push to the branch: a merge, or a direct
push. It signs in as the apply identity, connects kubectl if the target has
a cluster, and runs `differently apply --stack` for the same stacks. The
output goes to the run's summary. A run is never cancelled partway through.
Runs for a target go one at a time. If several merges wait, GitHub keeps
only the newest, which applies the latest commit.

`--stack` limits `diff` and `apply` to those stacks. They read the whole file
so its rules still hold, but they plan and change only the named stacks.
They don't touch pools, policies, organizations or anything else the server
keeps. Use the same flag at a terminal to look at one stack.

An apply with `--stack` also leaves each target's
[health job](platforms.md#the-health-job) as it is, because the job reads
every stack of its target and the run planned only some. The next plain
`differently apply` plans it from all the target's stacks.

### Downtime

`apply` never takes [downtime](deploy.md#downtime) on a merge. It stops and
changes nothing, and the pull request's diff has already said why. To accept
the downtime, open the workflow in the Actions tab and choose **Run
workflow** on the branch with **accept downtime** ticked. That run passes
`--accept-downtime`.

### Kubectl for a cluster

```bash
differently cloud connect --target prod
```

It runs the cloud's own command (`aws eks update-kubeconfig`,
`gcloud container clusters get-credentials`, `az aks get-credentials`) for
the target's cluster, signed in as the job is. The apply job runs it. A
target without a cluster runs its stacks on its container service. There it
says so and does nothing.

### DNS entries

For each [DNS entry](../guides/dns.md) that names one of the target's
stacks, the diff job runs `differently cloud dns diff NAME` after
`differently diff`. It posts what it read under the diff, in the same
comment. It writes no record. A merge applies the stacks, never a DNS
entry: a person runs `cloud dns apply` with the review value, as at a
terminal ([see whether the records still match](../guides/dns.md#see-whether-the-records-still-match)).
An entry that cannot be read is said in the comment and does not fail the
job. The job passes or fails on `differently diff` alone.

The job reads an entry only when the diff identity can read its zone with
the rights [it already has](#the-rights), with nothing new granted. The
entry's name must also be only letters, digits, `.`, `_` and `-`:

| `provider` | Diffed when | What it would need otherwise |
| --- | --- | --- |
| `route53` | The target is on AWS and the entry's `profile` is the target's, or neither has one. Then the hosted zone is in the target's account, and `ReadOnlyAccess` includes `route53:GetHostedZone` and `route53:ListResourceRecordSets`. | For a zone in another account, a role there that the diff role may assume. The workflow does not assume roles. |
| `google` | The target is on Google Cloud and the entry's `project` is the target's. `roles/viewer` reads managed zones and their record sets. | `roles/dns.reader` on the zone's project for the diff service account. |
| `azure` | The target is on Azure and the entry's `subscription` and `resourceGroup` are the target's. Reader on the resource group reads its DNS zones. | Reader on the zone's resource group for the diff identity. |
| `cloudflare` | Never. | A token with Zone Read and DNS Read on the zone alone, as a repository secret. Any pull request can read the job's secrets, so it is not set up. |
| `vercel` | Never. | A token that can only read DNS records, which Vercel does not offer. |

A target with no diff job diffs no entry. `setup ci github` lists each
entry, saying what reads it or why it is left out. The workflow carries
that reason as a comment where the step would be. In the workflow,
`DIFFERENTLY_CLOUD_SIGN_IN` leaves out a Route 53 entry's `profile`, as it
does a target's. These rights have not been checked against a real
account.

## Signing in

The workflow signs in with the OIDC token GitHub gives each job. Each cloud exchanges the token for a short-lived credential through its own
federation. Each target has two identities, and each trusts exactly one
subject:

| Identity | Trusts the token whose `sub` is | Runs |
|---|---|---|
| diff | `repo:OWNER/NAME:pull_request` | `differently diff --no-state-lock` |
| apply | `repo:OWNER/NAME:ref:refs/heads/BRANCH` | `differently apply` |

A target with no diff job gets no diff identity: only the apply identity is
printed or created.

| Cloud | What is created |
|---|---|
| AWS | An IAM OIDC provider for `token.actions.githubusercontent.com` with the audience `sts.amazonaws.com`. Two roles, `differently-ci-<key>-diff` and `-apply`, whose trust policies match `aud` and `sub` exactly (`StringEquals`). |
| Google Cloud | A workload identity pool, `differently-github`. A provider, `ci-<key>`, whose attribute condition admits only the repository. Two service accounts, `dfy-ci-<key>-diff` and `-apply`. Each grants `roles/iam.workloadIdentityUser` to one principal: the pool's subject for its job. |
| Azure | Two user-assigned managed identities, `differently-ci-<key>-diff` and `-apply`, in the target's resource group. Each has one federated credential for its subject, with the audience `api://AzureADTokenExchange`. |

`<key>` is the first eight hex characters of the sha256 of the repository's
name in lower case. Two repositories never share an identity.

### A person's profile or account means nothing here

A target's `profile` (an AWS CLI profile) or `identity` (a gcloud account) is
how a person signs in on their own machine. A GitHub job has neither. The
workflow sets `DIFFERENTLY_CLOUD_SIGN_IN: environment`, so the CLI leaves
both out. It uses whatever the sign-in step put in the job's environment:
the role, the service account or the managed identity printed by
`setup ci github`. The target's `account`, Google Cloud project or
subscription still decides where anything runs.

You don't need to change the setup file for CI. The same file works at your
terminal with your profile, and in the workflow without it.

### Create the trust for you

```bash
differently setup ci github --create
```

This runs the commands it would print, with the cloud's CLI, signed in as
you, using the target's profile or account. It is safe to run again: it
skips what already exists. It refuses an identity of the same name that
trusts anything else, and changes nothing about it. Without `--create`,
copy the printed commands, read them, and run them yourself.

These commands change the account's identities and grant no rights. Nothing
in them is billed.

### Repository variables

Some values only the cloud knows. The workflow reads them from repository
variables, which are not secret. `setup ci github` prints a
`gh variable set` command for each one:

| Cloud | Variables |
|---|---|
| AWS | None. The role ARNs are in the workflow. |
| Google Cloud | `DIFFERENTLY_<TARGET>_GCP_PROVIDER`: the provider's full name, which holds the project number. |
| Azure | `DIFFERENTLY_<TARGET>_AZURE_DIFF_CLIENT_ID` and `..._APPLY_CLIENT_ID`. Also `DIFFERENTLY_<TARGET>_AZURE_TENANT_ID` when the target names no `tenant`. |

`<TARGET>` is the target's name in upper case, with each `-` as `_`.

### The rights

The trust lets the workflow sign in as each identity and nothing more. Give
each identity what its job does. `setup ci github` prints what to give when
you know nothing narrower. None of these rights has been run against a real
account yet, and each cell says so:

| Cloud | apply | diff |
|---|---|---|
| AWS | What your own `differently apply` uses. With nothing narrower, `AdministratorAccess`, since apply creates an IAM role for each stack. On a cluster, an EKS access entry with `AmazonEKSClusterAdminPolicy`. Not run against a real account. | `ReadOnlyAccess`, which reads the state bucket's objects. Nothing more. Not run against a real account. |
| Google Cloud | `roles/editor` and `roles/resourcemanager.projectIamAdmin`, since apply creates a service account for each stack and grants it roles. Not run against a real account. | `roles/viewer`, plus `roles/storage.objectViewer` on the state bucket, which `roles/viewer` does not read. Not run against a real account. |
| Azure | Contributor and Role Based Access Control Administrator on the resource group, plus Storage Blob Data Contributor on the state account. On a cluster, Azure Kubernetes Service RBAC Cluster Admin. Not run against a real account. | Reader on the resource group, plus Storage Blob Data Reader on the state account, which Reader does not read. Not run against a real account. |

The diff identity writes nothing. Because the diff job runs
`diff --no-state-lock`, it never takes the state's lock, so it needs no
write access to the state bucket on any cloud.

### What the diff job reads

Any pull request can sign in as the diff identity, so it is given no right
to read a secret value. It does need to read the target's state bucket,
which holds each configuration's state and, on a container service, the
record of what was deployed.

| Cloud | The state and the record | Secret values |
|---|---|---|
| AWS | `ReadOnlyAccess` reads the state bucket's objects, including `ecs-release.json` on ECS. The bucket uses S3's own encryption, so no KMS right is needed. | Not readable: `ReadOnlyAccess` has no `secretsmanager:GetSecretValue`. |
| Google Cloud | `roles/storage.objectViewer` on the state bucket reads the state, and Cloud Run's `release.json` beside it. `roles/viewer` alone reads no object. | Not readable: `roles/viewer` has no `secretmanager.versions.access`. |
| Azure | Storage Blob Data Reader on the state account reads the state and the Container Apps record. The backend signs in through Entra, so Reader alone reads no blob. | Not readable: Reader is not Key Vault Secrets User. |

The state holds no secret value. A database's or cache's password is made
by the cloud and read with its CLI, or passed to it only through write-only
arguments (RDS keeps its own in Secrets Manager). A bucket key is made by
`apply` outside OpenTofu. The values of a stack's secrets are written with
the cloud's CLI, outside OpenTofu. The recipe tests in `internal/needs`
check this, for example `TestRenderMySQLOnAWS` (no password attribute) and
`TestRenderMySQLOnGoogleCloud` (write-only arguments only). They check the
configuration that is written, not a state file from a real account.

**On a container service, the diff job compares everything but the
secrets.** `apply` compares the stack's stored secrets and its registry
sign-in with where they come from, and so does `diff` when it may read
them. The diff identity may not, so `diff` goes on without them: it lists a
stack only for what else changes, and ends with one line that names the
stacks it could not look into.

```text
The server matches /infra/differently.yaml.
secrets of notes were not compared: this identity may not read them; apply compares them
```

The line is outside the list of changes, so a diff that found nothing reads
differently from one that could not look, and `-o json` carries the same
stacks as `secretsNotCompared`. The exit code and the count of changes are
those of what was compared. Only the cloud's refusal of this identity is
taken this way: any other failure to read a secret stops `diff`, and
`apply` as an identity that may not read them changes nothing and says so.

### A target with a cluster

A target gets no diff job when one of its stacks may run on the target's
cluster: its `runsOn` is `cluster`, or it names no container service and so
the target's cluster may keep it ([where a stack runs](platforms.md)).
`setup ci github` says so for the target, writes a comment in the workflow
where the diff job would be, and creates or prints no diff identity. Merges
are applied as for any other target.

This is because `diff` on a cluster reads each stack's Helm releases, and
Helm keeps them in Secrets. Kubernetes cannot grant some Secrets in a
namespace and not others, so an identity that reads the releases reads every
Secret in the stacks' namespaces. Any pull request can sign in as the diff
identity, and no identity a pull request alone can sign in as may read a
secret value.

To have a target's pull requests diffed today, give each of its stacks
`runsOn:` a container service (`ecs`, `cloud-run` or `container-apps`).

What comes next is a diff identity that trusts a GitHub
[environment](https://docs.github.com/en/actions/deployment/targeting-different-environments/using-environments-for-deployment)
instead of every pull request: its subject would be
`repo:OWNER/NAME:environment:differently-diff-TARGET`, and the diff job would
run in that environment. With required reviewers on the environment, a
person approves each run before GitHub issues the token, so no pull request
alone can read the cluster's Secrets. `--create` would check the reviewers
with `gh api`; without it, `setup ci github` would print that check and a
warning. It is not built.

## Secrets

Each credential reference in a stack must be `env:NAME`. A repository
secret of the same name fills it. `setup ci github` prints a
`gh secret set NAME` for each one. `gh` asks for the value, so it never
appears in a command line or a file.

The workflow gives each job only the secrets it reads. The diff job gets
the references `diff` reads: a private registry's credentials, an existing
database or cache, bucket keys and edge function tokens. The apply job gets
all of them, including the stack's `secrets:`. These are marked
`# apply only` in the output.

These are refused:

- `file:` references, because the job has none of your files.
- `secret:` references, because those are sealed inside a Differently
  server.
- Names GitHub cannot hold as a secret, such as those that start with
  `GITHUB_`.

## Who can reach what

- **Anyone who can push a branch** can open a pull request whose workflow
  runs as the diff identity, with the repository secrets `diff` reads. They
  can also change the workflow in that branch. Keep the diff identity to the
  reading rights above: it reads no secret value in the cloud and writes
  nothing ([what it reads](#what-the-diff-job-reads)). Give push access only
  to people you trust with those repository secrets.
- **Anyone who can push to the branch** deploys. Protect it with a ruleset
  or branch protection that requires a review.
- **Pull requests from forks** get no OIDC token and no secrets, and are not
  diffed.
- **In a public repository, the comment is public.** `diff` names secret
  keys, never their values. It does show versions, resource names and what
  will change.

## The updater or CI

A stack changes without a person at a terminal in one of two ways:

- **The [updater](updates.md)** follows the chart's signed feed. It installs
  new versions within your range, in your window. It runs in the cluster
  beside the stack, or as `differently update --due` on a schedule of yours
  (`updates.runner: external`), which is how a stack on a container service
  is updated. A scheduled GitHub workflow that runs `update --due` is the
  updater too, not CI.
- **CI** follows your repository. It applies what merges.

Use one or the other. `diff` says which one changes each stack:

```text
~ stack/notes
    deploys: from GitHub Actions in acme/infra, when a change merges to main (ci); no updater
```

`setup ci github` refuses a stack the updater keeps:

```text
stack notes is kept up to date by the updater in its cluster (updates.auto), and a stack is deployed by CI or by the updater, not both. To move it to CI, run this again with --move: it takes updates.auto out of the setup file, and the workflow's first apply removes the updater from the cluster
```

`--move` removes `updates.auto` from the stack and keeps the rest of the
file. The workflow's first apply removes the updater from the cluster. With
`updates.runner: external` there is nothing in a cluster to remove:
`differently update --due` leaves a stack without `updates.auto` alone, so
the job that runs it stops moving the stack once it reads the changed file.
Remove that job if no other stack needs it. To go back, remove `ci` and turn
on `updates.auto`.

The rules for a GitHub Actions run, at the top of this page, hold for
`apply --from` a [rendered folder](render.md) too, which names its one stack
and cannot be combined with `--stack`. At your own terminal,
`differently apply` still works for any stack, for example to fix something
urgently. The next merge applies the file again.

## The workflow that deploys Differently

[deploy/github-actions](../../deploy/github-actions/README.md) also has a
workflow that installs Differently itself on a cluster with Helm. It signs
in with the same `sign-in` action.

## What is not built

| Not built | What happens today |
|---|---|
| A cloud secret store as a reference (AWS Secrets Manager, Secret Manager, Key Vault) | Only `env:` references, filled from repository secrets. |
| Rendered files in the pull request | The workflow posts `diff` only. You can commit a stack's [render](render.md) beside the setup file, so a pull request shows the steps as files, but the workflow neither writes it nor checks it against the stack. |
| A diff job for a target with a cluster | No diff job; merges are applied. Next: a diff identity that trusts a GitHub environment with required reviewers ([a target with a cluster](#a-target-with-a-cluster)). |
| Narrower rights | `setup ci github` prints recommendations and grants nothing. The broad defaults are yours to narrow. |
| Kubernetes access for a cluster target | Printed as a recommendation (an EKS access entry, a GKE role, an AKS role), not created. |
| `cloud dns diff` in the diff job for Cloudflare, Vercel, or a zone outside the diff identity's account, project or resource group | Left out, with the reason and what it would need ([DNS entries](#dns-entries)). `differently status` and the local console read every entry with your own sign-in. |
| Setting up CI from the local console | The console shows the plan, including the `deploys:` line. Setting up runs from the terminal. |
| Other CI systems | GitHub Actions only. |
| Pull requests from forks | Not diffed: GitHub gives them no OIDC token. |

## How it was checked

- **Golden files for each cloud** in `cmd/differently/testdata/ci`: the
  workflow, the command's output and the marked setup file, for an ECS stack
  on AWS, a Cloud Run stack on Google Cloud and a Container Apps stack on
  Azure. Refresh them with `DIFFERENTLY_UPDATE_GOLDEN=1`.
- **actionlint** 1.7.12, with shellcheck, on each generated workflow and on
  `deploy/github-actions/differently.yml`. The tests run it when it is
  installed and skip it when it is not.
- **The trust's scope**: the AWS trust policy is parsed and its `sub` must
  equal the repository's subject. The Google Cloud attribute condition and
  members, and the Azure federated subjects, are checked the same way. None
  may contain `*`, and `--repository` and `--branch` refuse one.
- **Refusals**: a stack the updater keeps, another repository's stack, a
  `file:` or `secret:` reference, and a run for the wrong repository or
  branch.
- **A run and a stack without `ci`**, with every variable a run is read
  from set by the test: `diff --stack`, `apply --stack` and `apply --from`
  refuse it with the `ci` block for the run's branch (a push's branch, or a
  pull request's base), while a whole-file `diff` and `apply`, and a file
  with no stacks in either shape, behave as outside a run.
- **No secret value** from the environment appears in any file it writes.
  The diff job gets no apply-only secret.
- **`--create`** against fake `aws`, `gcloud` and `az` CLIs: the commands it
  runs, that a second run creates nothing, and that it refuses an identity
  that trusts something else.
- **A target that may have a cluster**: a stack with `runsOn: cluster`, or
  with no container service in `runsOn`, gets its target no diff job, no
  diff identity and no diff rights.
- **`--no-state-lock`**: the diff job's command carries it and the apply
  job's does not. Through a recording OpenTofu, `diff --no-state-lock`
  plans with `-lock=false` for a stack on a cluster, ECS, Cloud Run and
  Container Apps, a plain `diff` and `apply` keep the lock, and a plan that
  would create the state refuses to skip it.
- **`--stack` and the health job**: an apply with `--stack` plans no health
  job item and narrows neither the job nor its rights; a plain apply plans
  it from all the target's stacks.
- **DNS entries**: each cloud's golden holds an entry the diff job reads
  (Route 53 with the target's profile, Cloud DNS in the target's project,
  Azure DNS in its resource group) and one it leaves out (Cloudflare,
  another project, another cloud). A unit test covers each rule, a target
  with no diff job, and a name a shell would read. Another checks that
  `DIFFERENTLY_CLOUD_SIGN_IN` leaves out a Route 53 entry's profile.

Not run: a workflow on GitHub, `cloud dns diff` in one, and any sign-in,
right, DNS read or apply in a real cloud account.
