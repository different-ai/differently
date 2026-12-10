# Configuration: one resource model

Status: implemented in `internal/manifest` and `differently config` / `fmt`;
`differently cloud` reading the targets from this file is in progress. This page is the contract the CLI, the setup folders
(`differently init`, `open`, the local console's folder picker) and
`differently cloud render` share.

## The problem

An installation is described today by four overlapping files:

| File | Read by | Holds |
| --- | --- | --- |
| Server config (`internal/config`, ~22 keys) | the server, at start | listen, store, auth, secrets, storage, workspaces, defaults, classifications, profiles, **templates, pools, policy**, scheduler, rateLimit, audit, metrics, dashboard, cors |
| Helm values `config:` | the chart, rendering the server config | a second copy of the server config, plus the chart-wired `opensandbox` and `providers.*` pools |
| `differently.yaml` (setup file) | `differently diff/apply` → admin API | **pools, policy, templates**, organizations, projects, quotas |
| `infrastructure.yaml` | `differently cloud diff/apply/render` | installation, cluster, runtime, targets |

Pools, policy and templates can be defined in three of them; the config file
wins a shared template name, and a stored policy hides the config file's.
Collections are lists, so reordering them is a diff.

## The model

One version-controlled `differently.yaml` (`version: 2`) is the source of
truth. Every resource has exactly one place it is defined. Everything else
(the server config file, Helm values, each cloud's deployment files) is
generated from it and never edited by hand.

Collections are **maps keyed by name**: reordering is never a diff, and a
name can be defined only once.

```yaml
version: 2
installation: acme            # the differently-installation label; names the installation

server:                       # read by the server at start (generated config.yaml / Helm config:)
  listen: ":8080"
  publicURL: https://sandboxes.acme.dev
  store: {driver: postgres, dsnEnv: DIFFERENTLY_DATABASE_URL}
  auth: {bootstrapTokenEnv: DIFFERENTLY_BOOTSTRAP_TOKEN}
  secrets: {keyEnv: DIFFERENTLY_SECRETS_KEY}
  scheduler: {...}
  rateLimit: {...}
  audit: {...}
  metrics: {...}
  dashboard: {...}
  cors: {...}
  storage: {...}              # optional
  workspaces: {...}           # optional

defaults:                     # server, at start
  classification: internal
  profile: small
  ttlSeconds: 3600

classifications:              # server, at start
  internal: {description: May overflow to approved external pools., external: overflow}
  private-only: {external: never}

profiles:                     # server, at start
  small: {resources: {cpu: 1, memoryMiB: 1024, diskGiB: 5}}

cluster:                      # differently cloud apply / render
  name: differently
  nodes: {size: standard, count: 2}
runtime: {opensandbox: true}

targets:                      # differently cloud apply / render
  gcp-prod: {cloud: gcp, account: acme-prod, location: us-central1}
  azure-eu: {cloud: azure, account: 0000-…, location: westeurope, resourceGroup: differently}

pools:                        # differently apply → admin API
  opensandbox:
    adapter: opensandbox
    trust: private
    config: {endpoint: http://opensandbox.opensandbox-system:8080}
    credentials: env:OPENSANDBOX_API_KEY
  daytona:
    adapter: daytona
    trust: external
    credentials: secret:daytona

policy:                       # differently apply → admin API (the global policy)
  external: overflow

templates:                    # differently apply → admin API
  python:
    images: {opensandbox: registry.acme.dev/python:3.12, daytona: python-312}

organizations:                # differently apply → admin API
  research:
    quota: {maxActiveSandboxes: 50}
    policy: {external: never}
    projects:
      notebooks: {quota: {maxActiveSandboxes: 10}}
```

Field names inside each resource are unchanged from today's types
(`config.PoolConfig`, `api.PlacementPolicy`, `api.Template`, `api.Quota`, the
infrastructure target), minus the `name` field, which is the map key.

## Ownership

| Resource | Key | Defined | Read or applied by | Console card |
| --- | --- | --- | --- | --- |
| installation | `installation` | root file | `cloud` (label), cache folder name | Project header |
| server | `server` | root file | the server at start, via the generated config | Settings |
| defaults | `defaults` | root file | the server at start | Settings › Defaults |
| classifications | `classifications.<name>` | root or `classifications/<name>.yaml` | the server at start | Policy › Classifications |
| profiles | `profiles.<name>` | root or `profiles/<name>.yaml` | the server at start | Settings › Profiles |
| cluster, runtime | `cluster`, `runtime` | root file | `differently cloud apply`, `render` | Infrastructure |
| targets | `targets.<name>` | root or `targets/<name>.yaml` | `differently cloud diff/apply/render` | Infrastructure › Targets |
| pools | `pools.<name>` | root or `pools/<name>.yaml` | `differently apply` (admin API) | Pools |
| policy | `policy` | root or `policy.yaml` | `differently apply` (admin API) | Policy |
| templates | `templates.<name>` | root or `templates/<name>.yaml` | `differently apply` (admin API) | Templates |
| organizations | `organizations.<name>` (projects and quotas nested) | root or `organizations/<name>.yaml` | `differently apply` (admin API) | Organizations |

The rule for "runtime versus apply": what the server needs before it can
answer a request (listen, store, auth, the key, defaults, classifications,
profiles) is read at start from the generated config. What an operator can
change on a running server through the admin API (pools, policy, templates,
tenancy) is pushed by `differently apply` and **not** written into the
generated config, so there is one copy and no "config wins" rule for new
installs.

## Two equivalent layouts

One file, as above, or a folder:

```
differently.yaml              # version, installation, server, defaults, cluster, runtime (and anything else)
policy.yaml                   # the policy resource itself (no `policy:` wrapper)
pools/opensandbox.yaml        # one pool; the file name is the key
pools/daytona.yaml
templates/python.yaml
targets/gcp-prod.yaml
organizations/research.yaml   # the organization with its projects
classifications/internal.yaml
profiles/small.yaml
```

Both load into the identical model. Defining a resource twice (in the root
file and in its own file, or a singleton both ways) is an error naming both
places. A file inside a resource folder that is not `<name>.yaml` (or `.yml`)
is an error, so a typo is never silently ignored. Unknown fields are errors
with `file:line`.

`differently config split` and `differently config join` convert losslessly
between the layouts; `differently fmt` writes the canonical form (fixed key
order, maps sorted by name) and `--check` exits non-zero when a file is not
canonical.

## Generated, never hand-written

| Output | Command | Default location |
| --- | --- | --- |
| The server config file | `differently config generate server` | `~/.differently/cache/<folder>/server.yaml` |
| Helm values (`config:` block) | `differently config generate helm` | `~/.differently/cache/<folder>/values.yaml` |
| Each cloud's deployment files | `differently cloud render` | `~/.differently/cache/<folder>/rendered/<target>/` |

`<folder>` is the setup folder's name plus 12 hex digits of the sha256 of its
absolute path (`manifest.CacheDir`), so two checkouts never share a cache;
`$DIFFERENTLY_HOME` replaces `~/.differently`. `--out` writes elsewhere (`-` for standard output) (for example into the repository when a pipeline wants
the files committed). The generated Helm values are passed to
`helm upgrade -f`; the chart's own values (image, replicas, Secrets) stay in
the chart.

The chart still wires the Kubernetes Secrets of its `opensandbox` and
`providers.*` pools. Those pools stay Helm's until the chart learns to take
them from the generated values; `apply` refuses a pool defined in both that
differs (today's behaviour). This is the one remaining exception and is
listed in the roadmap.

## Credentials

References only: `env:NAME`, `file:/path`, `secret:name` (sealed by
`internal/secrets`). The loader refuses anything else in a `credentials`
field, and no command prints a resolved value.

## Commands

- `differently config show` — the effective model with defaults filled in.
- `differently config split [PATH]` / `join [PATH]` — convert layouts in place
  (join removes the resource files it moved back).
- `differently fmt [--check] [PATH]` — canonical form, idempotent.
- `differently config generate server|helm [--out FILE]` — the generated files.
- `differently config migrate [--server-config F] [--helm-values F] [--setup F]
  [--infra F] [--out FILE]` — reads today's files and writes `version: 2`.
- `differently diff` reports per resource:
  `+ pool/daytona`, `~ policy.external: never → overflow`, `- template/old`.
  `differently config diff A B` compares two versions of the file (for a
  pull-request check) the same way, without a server.

## Migration and what changes for users

- Old forms keep loading. The server still reads today's config file; the
  setup file without `version` and `infrastructure.yaml` still load, each with
  a one-line deprecation notice naming `differently config migrate`.
- `migrate` merges the sources. Lists become maps. A resource defined in more
  than one source must be identical in each, or migrate stops and names the
  sources (no silent "config wins").
- Pools, templates and the policy that were in the server config move to
  `apply`. Until it runs, a server started from the generated config has no
  pools of its own; `differently apply` right after start (as the GitHub
  Actions kit and `differently run` do) restores them.
- Nothing is removed in this release. Dropping the old forms is a later
  decision.
