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

A file may also hold **`stacks`**: applications to deploy from their Helm
charts beside the sandboxes
([deploy an application from its chart](../stacks/deploy.md)). A stack can use [S3-compatible object storage](../stacks/deploy.md#a-bucket). A file with
only `stacks` and `targets` is applied without a Differently server. An
application that starts sandboxes gets its own project and key on this
installation; name that project under `organizations` in the same file to
give it a quota and a placement policy
([sandboxes for the application](../stacks/deploy.md#sandboxes-for-the-application)).

A version 2 file can also hold `dns` entries. Use `differently cloud dns diff NAME` and
`differently cloud dns apply NAME --review VALUE` to point a domain at an address.
[DNS providers and operator example](dns.md).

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
with no server, for a pull request job that cannot reach one (not in a
release yet: check `differently diff --help`). The
[GitHub Actions kit](../../deploy/github-actions/README.md) does both: it
reads `infra/differently/differently.yaml` offline on pull requests and
applies it after the Helm rollout.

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
