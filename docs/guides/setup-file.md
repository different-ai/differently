# Keep the setup in a file

Put the pools work may run on, the global placement policy, the templates
and the organizations with their projects and quotas in one file in your
repository, and let two commands keep a server in step with it:

```bash
differently diff     # what differs between differently.yaml and the server
differently apply    # make the server match
```

Applying the same file again changes nothing, so it can run on every merge.
It uses the admin API the other commands use, with an operator key
(`differently login`, or `DIFFERENTLY_URL` and `DIFFERENTLY_API_KEY`).

## The file

`differently.yaml`, or any file named with `-f`:

```yaml
# Where work may run on this installation.
pools:
  - name: opensandbox
    adapter: opensandbox
    trust: private
    maxConcurrency: 20
    config:
      apiURL: http://opensandbox-server:8090/v1
      image: debian:bookworm-slim
    credentials: {env: DIFFERENTLY_OPENSANDBOX_API_KEY}
  - name: daytona
    adapter: daytona
    trust: external
    maxConcurrency: 10
    credentials: {secret: daytona}
    costModel: {currency: USD, cpuHour: 0.05}
    budget: {monthly: 200}
    attestations:
      soc2-type2: {evidence: "https://trust.daytona.io"}

policy:
  external: overflow
  externalPools: [daytona]

templates:
  - name: python
    images:
      opensandbox: python:3.12-slim
      daytona: python-3.12

organizations:
  - name: acme
    quota: {maxActiveSandboxes: 50, maxCPU: 100}
    policy:
      allowedPools: [opensandbox]
    projects:
      - name: web
        quota: {maxActiveSandboxes: 10}
      - name: research
        policy:
          maxQueueSeconds: 600
```

- **`pools`** has the same shape as `pools` in the server's config file, so
  an entry can move from one to the other unchanged
  ([OpenSandbox pools](opensandbox-pools.md), [providers](../providers/README.md)).
- **`policy`** is the global [placement policy](../scheduling/placement-policy.md).
- **`templates`** gives [one name on every pool](baselines.md).
- **`organizations`** are the tenants, each with its `quota`, its placement
  `policy` and its `projects`, which have the same two
  ([organization onboarding](organization-onboarding.md)). See
  [Organizations and projects](#organizations-and-projects).

A file may also hold **`targets`** and **`stacks`**: cloud accounts, and
the applications to deploy into them from their Helm charts
([targets and stacks](#targets-and-stacks) lists their fields). A stack can use [S3-compatible object storage](../stacks/deploy.md#a-bucket). A file with
only `stacks` and `targets` is applied without a Differently server. An
application that starts sandboxes gets its own project and key on this
installation; name that project under `organizations` in the same file to
give it a quota and a placement policy
([sandboxes for the application](../stacks/deploy.md#sandboxes-for-the-application)).

A version 2 file can also hold DNS entries under `dns`. Use
`differently cloud dns diff NAME` and `differently cloud dns apply NAME --review VALUE`
to point a zone at a stack, whose records Differently reads from where it runs,
or at one address ([point a domain at an application](dns.md)).

Credentials are never in the file. A pool names an environment variable or
a file on the server, or a secret stored in Differently
(`differently admin secret`, [keys and providers](keys-and-providers.md)).
The server refuses a pool whose credential it cannot open.

An unknown key is an error, with the file left unapplied.

## What "match" means

The file states what it names.

- **A field the file leaves out stays as the server has it.** Taking
  `maxConcurrency` out of the file does not reset it.
- **A pool or template the file does not name is left alone**, and listed.
  `--prune` deletes those that were set through the API.
- **Three things are exact when the file gives them**, because each decides
  where work may run:
  - a pool's `attestations`: one the server holds and the file does not is
    removed (`attestations: {}` removes them all);
  - a template's `images`: an image for a pool the file does not list is
    removed;
  - the `policy`: the file is the whole global policy, not a part of it.
    In it, leaving `strategy` or `external` out means their defaults,
    `private-first` and `never`.

## Organizations and projects

The server gives organizations and projects IDs and lets names repeat. The
file has no IDs: it finds an organization by name, and a project by name
within its organization.

- **One that is missing is created**, with its projects and policies in the
  same apply.
- **None is ever deleted, renamed or suspended from the file**, with or
  without `--prune`: each of those ends or interrupts someone's work. One
  the server has and the file does not name is listed and left alone. Use
  `differently admin org` and `differently project` for those.
- **A `quota` is the whole quota when the file gives one.** A limit taken
  out of it is taken off. With no `quota` key, the quota is not compared;
  a new organization or project then gets the server's default.
- **A `policy` under an organization or a project is that scope's whole
  policy** when given. It can only narrow what the global policy allows.
  With no `policy` key, it is not compared.
- **A name the server has twice cannot be applied.** The file cannot say
  which one it means; rename all but one first.
- With no `organizations` key, the file says nothing about tenants and none
  is listed. `organizations: []` lists them all as not in the file.

A quota of active sandboxes does not refuse the next one: it waits in the
queue until one ends.

## Targets and stacks

A version 2 file may also say where applications run and which ones: a
**target** is a cloud account and a location, and a **stack** is an
application deployed there from its Helm chart.

```yaml
version: 2
installation: acme

targets:
  prod:
    cloud: aws
    account: "123456789012"
    location: us-east-1

stacks:
  notes:
    release: oci://registry.example.com/charts/notes
    version: 1.4.2
    target: prod
    profile: small
    inputs:
      address: notes.acme.com
```

`differently cloud diff` and `cloud apply` read the targets and give each
one its network and, when something needs one, a cluster
([keep the clusters in a file](infrastructure-file.md)). `differently diff`
and `apply` read the stacks and deploy them
([deploy an application](../stacks/deploy.md), or
[with no cluster](../stacks/without-a-cluster.md)). Each field is explained
on one page:

| In a target | Means | Explained in |
|---|---|---|
| `cloud`, `account`, `location` | `aws`, `gcp` or `azure`; the account ID, project ID or subscription ID; the region, or a zone on Google Cloud | [The file](infrastructure-file.md#the-file) |
| `resourceGroup`, `tenant` | On Azure: the resource group the target's resources are made in, and the Entra tenant | [The file](infrastructure-file.md#the-file) |
| `profile`, `identity` | The AWS CLI profile, or the `gcloud` account, to act as when it is not the active one | [State, sign-in and what runs](infrastructure-file.md#state-sign-in-and-what-runs) |
| `machineType` | The cluster's machine type on this target, in place of the size class | [The file](infrastructure-file.md#the-file) |
| `network` | A network you already have, joined instead of one made for the target. AWS: `vpc`, `privateSubnets`, `publicSubnets`. Google Cloud: `hostProject`, `network`, `subnetwork`, `podRange`, `serviceRange`. Azure: `resourceGroup`, `virtualNetwork`, `nodeSubnet`, `endpointSubnet`, `podCIDR`, `serviceCIDR`, `containerAppsSubnet`, `mysqlSubnet` | [An existing network](infrastructure-file.md#an-existing-network), [its own network or an existing one](infrastructure-file.md#its-own-network-or-an-existing-one) |
| `existing` | Pieces a stack with no cluster joins instead of making its own. AWS: `ecsCluster`, `listener`, `listenerPriorities`. Azure: `containerAppsEnvironment` | [Existing pieces](infrastructure-file.md#existing-pieces) |

| In a stack | Means | Explained in |
|---|---|---|
| `release`, `version`, `description` | The chart, its version (exact, or a range such as `^1.4.0`), and a description file for a chart that carries none | [The entry](../stacks/deploy.md#the-entry) |
| `registry` | The sign-in to a private registry | [A private registry](../stacks/deploy.md#a-private-registry) |
| `target` | One of the file's targets | [The entry](../stacks/deploy.md#the-entry) |
| `runsOn` | The platform, when you choose it yourself: `cluster`, `ecs`, `cloud-run` or `container-apps`. Left out, the rules choose and `diff` says which rule | [Where a stack runs](../stacks/platforms.md#what-the-customer-writes) |
| `context`, `namespace` | A kubectl context in place of a target, for a cluster Differently did not create; the Kubernetes namespace | [The entry](../stacks/deploy.md#the-entry) |
| `profile`, `parts`, `inputs` | `evaluation`, `small` or `production`; the optional parts to turn on; the answers the chart asks for | [The entry](../stacks/deploy.md#the-entry) |
| `values`, `files`, `secrets` | Chart values by dotted path, Helm values files, and the Secret keys left to you, each as an `env:` or `file:` reference | [The entry](../stacks/deploy.md#the-entry) |
| `needs.NAME` | How one need is met: `provider` (`managed`, `container` or a recipe's name) or `existing` (a credential reference), and for a managed one `size`, `storageGiB`, `backupDays`, `highAvailability`, `deletionProtection`, `maintenanceWindow`. A `sandboxes` need takes `organization`, `project`, `template`, `url` | [Needs](../stacks/deploy.md#needs), [a database on your cloud](../stacks/deploy.md#a-database-on-your-cloud), [a bucket](../stacks/deploy.md#a-bucket), [sandboxes for the application](../stacks/deploy.md#sandboxes-for-the-application) |
| `storage.backupDays` | With no cluster, how many days the daily backups of the chart's volumes are kept: 0 to 90, 7 when left out | [The entry](../stacks/deploy.md#the-entry) |
| `ingress` | On a cluster, its own ingress class and certificate issuer when they are not Differently's | [How the application is reached](../stacks/deploy.md#how-the-application-is-reached) |
| `egress` | Outbound rules for the application's pods. Only a cluster keeps them, so a stack with `egress` runs on one | [Control outbound traffic](../stacks/deploy.md#control-outbound-traffic-from-application-pods) |
| `updates` | Whether and when the stack updates itself within its range, and who runs the updater. With no cluster the runner is `external`, a schedule of yours: the default, the updater in a cluster, is refused there | [Automatic updates](../stacks/updates.md), [with no cluster](../stacks/platforms.md#updates) |
| `ci` | The repository whose GitHub Actions workflow deploys the stack: `github` (one `OWNER/NAME`) and `branch` (one branch, `main` when left out), with no wildcard. `differently setup ci github` writes it. A stack has `ci` or `updates.auto`, never both | [Deploy stacks from GitHub Actions](../stacks/ci.md#in-the-setup-file) |

Two things people look for here are the chart's to say, not the file's:

- **Autoscaling.** A HorizontalPodAutoscaler in the chart becomes each
  platform's own scaling rule; the setup file has no field for it
  ([what a chart may contain](../stacks/platforms.md#what-a-chart-may-contain)).
- **A bucket's protocols.** The need in the chart's description lists
  them, `api: [s3, azure-blob]`, and the application reads which one it
  was given ([a bucket](../stacks/chart-contract.md#a-bucket)).

A file with only `targets` and `stacks` is applied without a Differently
server. An unknown field is an error with its file and line.

## What cannot be applied

`apply` changes nothing at all when the file asks for something the API
cannot do, and says which:

- **An existing pool's `adapter`, `trust`, `labels` or `config`.** A pool
  with another backend or another trust is another pool: drain and delete it
  (`differently admin pool`), then apply again.
- **Anything the server's own config file declares.** That file is applied
  again at every start and wins. A pool or template named in both must be
  the same in both; change it there, or take it out of one of the two.

The global **policy** is the exception, the other way round: the server's
config file only gives the starting policy. Once a policy is stored, by
`apply` or the policy commands, the server uses it and no longer reads the
config file's. `diff` says so before the first one is stored, and the trust
report (`GET /v1/admin/trust-report`) lists a stored policy that hides a
different one in the config file. Keep the policy in one of the two.

## Which file owns what

> **Version 2.** `differently.yaml` can now hold the whole installation as
> resources keyed by name, in one file or a folder (`pools/<name>.yaml`, ...),
> and the list form below keeps working with a notice. `differently config
> migrate` converts it. See [the resource model](../architecture/configuration.md).

An installation is described by three files, each applied by its own
command. Keep each setting in one of them.

| Setting | Owned by | Applied by |
| --- | --- | --- |
| Clusters, nodes, the OpenSandbox runtime, [the ingress and certificate issuer](infrastructure-file.md#ingress-and-certificates) | `differently.yaml` version 2's `cluster`, `runtime` and `targets` ([guide](infrastructure-file.md)), or an older `infrastructure.yaml` | `differently cloud apply` |
| The control plane, its store and Secrets; the `opensandbox` pool and the `providers.*` pools, whose credentials the chart wires | Helm values | `helm upgrade --install`, the [GitHub Actions kit](../../deploy/github-actions/README.md) |
| Other pools, templates, organizations, projects, quotas and their policies | `differently.yaml` | `differently apply` |
| The global policy | `differently.yaml` once you use it; until then, Helm's `config.policy` as the starting policy | `differently apply` |

A pool or template in both the Helm values and `differently.yaml` must be
the same in both, or `apply` refuses it.

## How it applies

In this order: the policy, pools, templates (which name pools),
organizations with their policies and projects, then with `--prune` the
deletions, templates before the pools they name.

These are separate API calls, not one transaction. If the server refuses
one, the ones before it stay, the error says how far it got, and applying
again goes on from there. Between the first call and the last, the server
is partly in the old setup and partly in the new one.

A deletion the server refuses (a pool that still hosts sandboxes, or that a
template can run only on) stops the apply in the same way.

## In the local console

`differently console` shows the same comparison on its page for the
[installation](installation.md)'s `differently.yaml` (or the file `-f` names): each difference, what
cannot be applied, and what the file does not name. Its Apply button does
what `differently apply` does and never deletes; `--prune` is the command
line's alone. The button applies the plan the page shows: if the file or
the server has changed since the page read them, it applies nothing and
asks you to look again.

## In CI

```bash
differently diff --exit-code   # fails when the server does not match the file
differently diff -o json       # the same, for a script
```

Run `diff --exit-code` on pull requests to see what a change would do, and
`apply` on merge. `differently diff --offline` reads and checks the file
with no server, for a pull request job that cannot reach one. The
[GitHub Actions kit](../../deploy/github-actions/README.md) does both: it
reads `infra/differently/differently.yaml` offline on pull requests and
applies it after the Helm rollout. For stacks,
`differently setup ci github` writes the workflow, with a diff on each pull
request, an apply on each merge and no cloud key stored
([deploy stacks from GitHub Actions](../stacks/ci.md)).

## What it does not cover yet

API keys, stored secrets and the stacks Differently only watches for health
are not in the file: use their own commands. A key is a secret shown once, so it cannot be written down
here. Nothing here creates infrastructure: a pool's backend has to exist
already.

Tested against the real control plane in one process (first apply, repeat,
changes, exact sets, what cannot be applied, `--prune`, a refusal part-way,
a new organization with its projects and policies, quotas and scoped
policies changed whole, two organizations with one name, the local console's
page and its Apply) and by hand against a dev-mode server with `fake` and
`devhost` pools, the page in a browser against a demo-mode server.

On 2026-11-27 the released `v0.1.0-alpha.9` CLI applied a file to the
released [Docker host stack](../deploy/docker.md) (OpenSandbox's Docker
runtime, the file store, on Colima): a template, an organization with a
quota and a project. A second apply changed nothing, a sandbox created in
that project from that template ran on the real pool, a quota edited in the
file was applied, and the audit chain verified afterwards.

Not run: an external provider's pool (the file only named the stack's own,
config-declared pool), a server on Postgres, and `--prune` on a real stack.
