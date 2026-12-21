# Deploy an application from its chart

| | |
|---|---|
| Status | Built: `differently diff` and `differently apply` deploy a stack from a chart that meets [the chart contract](chart-contract.md), on a Kubernetes cluster or, with no cluster, on ECS on Fargate, Cloud Run or Azure Container Apps ([where a stack runs](platforms.md), [the short path with no cluster](without-a-cluster.md)), with its database in a container in the cluster, one you already run, or one the cloud's own service runs (MySQL, PostgreSQL and Redis on AWS, Google Cloud and Azure), with a snapshot before each update. An application that starts sandboxes gets a project of its own on this installation and one key for it, and a chart may read more than one Secret. The stack may use an existing bucket, an in-cluster S3 gateway, or a managed bucket on AWS, Google Cloud or Azure, handed to the application as S3 credentials on every cloud; on Azure an S3 gateway Differently runs beside the stack serves the storage account's container. Removing a stack remains manual. [The list](#what-is-not-built). |
| Checked on | On December 3, 2026, a kind 1.37 cluster and Helm 4.2.3 passed stack installation, updates, failed migration recovery, credential rotation and revocation, HTTP routing and self-signed TLS. The packaged RC.3 console deployed nginx and agreed with CLI diff before and after apply. A local registry served authenticated chart pulls. Provider schemas were validated offline. The [official OpenWork Den 0.18.75 release](../guides/openwork.md#deploy-den-with-the-product-cli) ran on kind, including migration and first-admin sign-in. On 2026-12-04 OpenWork 0.18.76 ran on Google Cloud, on a GKE cluster `differently cloud apply` created, with Cloud SQL for MySQL and Memorystore for Valkey that `apply` created and Let's Encrypt certificates ([the run](verification.md#run-on-google-cloud-december-4-2026)). Nothing has run on AWS or Azure. ECS, Cloud Run, Container Apps, managed buckets, verified TLS to a managed database, the stack identity and the DNS entries that name a stack are tested against fakes of each cloud's tools and DNS provider only, and a snapshot before an update and public DNS remain unverified. [Verification details](verification.md). |

A **stack** is an application that runs beside the sandboxes: its services,
its database and its secrets. It arrives as a Helm chart. You add a few
lines to the [setup file](../guides/setup-file.md), and `differently apply`
does the rest in a fixed order.
[The end state](overview.md) says where this is going and why.

```yaml
stacks:
  notes:
    release: oci://registry.example.com/charts/notes
    version: 1.4.2
    target: gcp-prod
    profile: evaluation
    inputs:
      address: notes.acme.com
```

```text
$ differently diff
+ stack/notes
    runs on: cluster (rule 3: target gcp-prod has GKE cluster differently in us-central1, so its stacks stay on it; runsOn: cloud-run moves this one)
    chart oci://registry.example.com/charts/notes 1.4.2 on kubectl context gke_acme-prod_us-central1_differently, namespace notes
    profile evaluation
    database: mysql 8.4 in a container in the cluster, for trying the application out: one pod, no backups
    Secret notes: 3 keys (2 generated once and kept, 1 from a need's connection)
    values.mysql.enabled = false
    values.publicUrl = https://notes.acme.com
    values.secret.existingSecret = notes
    image registry.example.com/notes@sha256:4f2a8c1d9e3b7a6055c0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2: fixed by digest in the chart, and in the registry
1 to apply.
```

`diff` reads the chart, the cluster, the Secret's key names and each image's
digest from its registry. It changes nothing and prints no secret value.

A file that has only `stacks` and the targets they run on is planned and
applied with no Differently server at all. The server is read only when the
file names something it keeps, such as a pool, the policy, a template or an
organization, or when a stack has a
[`sandboxes` need](#sandboxes-for-the-application).

You need `helm` installed. For a stack on a cluster you also need
`kubectl`, connected to the cluster. A database on a cloud, and a stack with
no cluster, need `tofu` or `terraform` and that cloud's CLI signed in. A
stack with no cluster needs no `kubectl`. `differently tools` says whether Helm is there and
`differently tools install helm` shows how to install it.

## What apply does

For each stack, in this order:

1. **Checks the chart** against the [contract](chart-contract.md). A chart
   that does not meet it is not deployed, and `diff` lists what is missing.
   Then it **resolves every image** the chart runs to a digest
   ([images by digest](#images-by-digest)).
2. **Checks the update is allowed.** A chart says the oldest version it
   takes updates from (`update.from`). An older installation is refused,
   with the version to go through first. Going back to an older version is
   refused when the chart says its migration cannot be undone.
3. **Creates the namespace**, named after the stack unless you say
   otherwise.
4. **Takes a snapshot** of a database the cloud runs, when this is an update
   to another version or the plan changes the database itself (its size,
   its storage), and the profile is not `evaluation`. It comes before
   anything else touches the database.
5. **Gives each need a connection.** See [needs](#needs). What the cloud
   has to create is applied here, with the plan `diff` showed.
6. **Writes the application's Secret**, named after the stack: values it
   generates, each need's connection, and what you supplied. A chart that
   describes more Secrets, one for a part that keeps its credentials to
   itself, gets each written as `<stack>-<name>` in the same way.
7. **Runs `helm upgrade --install --wait`.** The chart's migration runs
   first, as its `pre-upgrade` hook, and the services roll after it.
8. **Restarts the services** if the Secret changed under a running release,
   because pods read a Secret only when they start. It restarts the
   Deployments, StatefulSets and DaemonSets Helm lists for the release,
   except one whose pod template the upgrade changed: Helm replaced its
   pods after the Secret was written, so they read it already. A StatefulSet
   or DaemonSet that updates `OnDelete` or by partition, or one that cannot
   be read, is restarted.
9. **Takes out the keys the chart no longer reads** that it wrote itself
   ([a key the chart no longer reads](#a-key-the-chart-no-longer-reads)),
   as it does on every platform.

Applying the same file again changes nothing: a generated value is made once
and kept, so the Secret is the same and Helm is not run.

Before step 3, `apply` resolves every image again, and stops if one is no
longer the digest the plan was made with. A change that needs
[downtime](#downtime) is made only once a person accepts it.

**A broken connection to the cluster is tried again** when what broke it is
the connection itself (`tls: bad record MAC`, `TLS handshake timeout`, a
connection reset by the peer, a lost HTTP/2 connection), and only for a step
that is safe to repeat: a read of the cluster (`kubectl get`, `helm status`
and the like), `kubectl apply`, `helm pull` and `helm show` of a chart from
its repository or registry, and a `helm upgrade` after which Helm's history
shows no revision written since the attempt began. That history is asked
only when the release's name comes straight after `upgrade` or `upgrade
--install`; anywhere later a flag's value could pass for it, so such an
upgrade is not repeated. Each is tried at most three times, 2 and then 5
seconds apart, and `apply` prints a line each time naming the step, what
the connection was to (the cluster, or the chart's repository or registry)
and the break. `kubectl rollout restart` and any other step that would act
twice is never repeated: its error is shown, and running `apply` again
picks up from there.

To see these steps written down before they run, review them in a pull
request, or change a setting the setup file does not have,
`differently render` writes them into a folder and `differently apply --from`
applies it ([render](render.md)).

### Images by digest

`diff`, `apply` and `update` render the chart with the stack's own values
and resolve every image it runs (each container, init container and job)
to a digest, through the registry's API:

```text
    image ghcr.io/acme/notes:1.4.2 is sha256:9c1e… today; the cluster pulls it by tag
```

- **A tag** is resolved to what it points at now. On a cluster that is
  shown and nothing else changes: Helm deploys the chart as it is, and the
  nodes pull the tag. On ECS, Cloud Run and Container Apps the stack is
  deployed by that digest, never by the tag, and there is no `latest`
  fallback ([where a stack runs](platforms.md)).
- **A multi-platform image** (an index) resolves to the image built for
  where the tasks run: `linux/amd64`, or `linux/arm64` when the platform
  runs on ARM. An image that has no build for it is refused, with the
  platforms it has. A cluster's nodes each pull their own, so on a cluster
  the digest shown is the index's.
- **An image the chart fixes by digest** is checked, never resolved again:
  the registry must have that digest, with content that hashes to it.
- **The sign-in** is the stack's [`registry`](#a-private-registry), the
  same one its image pull Secret holds, and goes to that registry alone.
  Other images are read anonymously. Nothing of the sign-in is printed.

An image that is not in its registry, a registry that cannot be reached or
that refuses the sign-in, or a tag that moved between the plan and the
change stops the stack before anything changes, naming the image:

```text
! stack/notes
    images: nothing is deployed until every image of the chart can be pulled:
    image ghcr.io/acme/notes:1.5.0 (Deployment check-web, container web): it is not in its registry: ghcr.io has no tag 1.5.0 in acme/notes
```

This holds on a cluster too, although Helm still deploys by tag there:
every `diff`, `apply` and `update` asks each image's registry, so every
registry the chart pulls from must be reachable from where the command
runs. That is your machine or CI, and for the
[in-cluster updater](updates.md#in-the-cluster) its pod: a cluster that
limits egress must let the updater's pod reach those registries, or each
update stops at this check. A registry that cannot be reached blocks the
stack with an error that names the image and the registry
(`could not reach the registry ghcr.io: …`), and nothing of the stack is
changed until it can be reached.

`diff -o json` lists each stack's `images`: the reference the chart
renders, the `digest`, the `platform` it was checked for and the `ref` to
deploy (`name@sha256:…`). On a cluster the window between `apply`'s check
and the nodes' pull is not covered: a tag moved in it is pulled as moved.
A container service deploys the digest, so it is.

### Downtime

Some changes stop the application for a while. `diff` says so, on a
`downtime:` line with the reason, and in its summary:

```text
~ stack/notes
    version: 1.4.2 → 1.5.0
    migration: runs to completion before the new version starts; the old version's code does not work on the new schema
    downtime: the chart says its migration is not rolling (update.migration.rolling: false): 1.4.2's code does not work on the schema 1.5.0 migrates to, so the application is down from the migration until 1.5.0 is ready
1 to apply, stack/notes needs downtime, which apply asks a person to accept (--accept-downtime).
```

The reasons:

- **A migration that is not rolling.** The chart's description says
  `update.migration.rolling: false`: the old version's code cannot run on
  the migrated schema.
- **A move between platforms.** A stack that runs on its target's cluster
  and is deployed on a container service, or the other way round, is a new
  deployment, not an update in place. A `dns:` line under the stack names
  each DNS entry that names it, whose records still point at the old
  deployment until they are repointed
  ([when a stack moves](../guides/dns.md#when-a-stack-moves-or-is-taken-down)).
- **A platform's own rollout** that cannot keep the old version serving
  until the new one is ready, or a service that starts scaling to zero.
  Each platform reports these from its own plan. On ECS a Deployment whose
  `strategy` is `Recreate` is one: its tasks stop before the new ones
  start. The cluster reports none: Helm keeps the old pods until the new
  ones are ready, and a `Recreate` Deployment there stops its pods as the
  chart asks, which `diff` does not report.

`apply` makes such a change only when a person accepts it. At a terminal
it shows the plan and asks. With no terminal, as in CI, it refuses and
changes nothing unless it is given `--accept-downtime`:

```bash
differently apply --accept-downtime
```

The workflow that [`differently setup ci github`](ci.md#downtime) writes
passes it only when a person runs it with **accept downtime** ticked.

`diff -o json` carries each stack's `downtime`, a list of `kind`
(`migration`, `platform`, `scale-to-zero`, `rollout`) and `why`. The local
console shows the downtime and leaves it to `apply` from a terminal. The
updater never takes downtime on its own ([updates](updates.md#downtime)).

A value that changes where it comes from is noticed without a change to the
file: a password the cloud rotated, a database you moved, the variable
behind a supplied key. `diff` reads each source, compares it with the
Secret, and names the key, never the value:

```text
~ stack/notes
    secret keys: DATABASE_URL changed where they come from; the services restart to read them
```

### Replacing a generated value

A chart's description says, for each value it has generated, whether it may
ever be replaced: `rotate: restart` (safe: sessions end, nothing is lost) or
`rotate: never` (a new value loses what the old one protects, such as rows
encrypted with it). `apply` keeps beside the Secret the names of the keys it
generated there, in the annotation `differently.dev/generated-keys`. A
chart that reads several Secrets has that record, and this protection, on
each of them.

- **To replace a `rotate: restart` value**, take the key out of the Secret
  and apply. `diff` shows `secret keys: (missing) → NAME`, `apply` makes a
  new value and restarts the services.

  ```bash
  kubectl --context CONTEXT -n NAMESPACE patch secret STACK --type json -p '[{"op":"remove","path":"/data/NAME"}]'
  ```

- **A `rotate: never` value is never made a second time.** If the key, or
  the whole Secret, is gone while the application is installed, `diff` marks
  the stack as one that cannot be applied and `apply` changes nothing. Put
  the old value back from a backup of the Secret. If that data is gone for
  good, set a value of your own for the key, or `helm uninstall` the release
  and apply for a new installation.

A `rotate: never` key that a newer chart version adds was never made, so it
is made at that update like any other.

Nothing replaces a value on a schedule, and no command replaces one for
you: taking the key out is the act.

### A key the chart no longer reads

A newer chart version can stop reading a key, as a mail server's settings
become one `EMAIL_URL`. `apply` takes such a key away if it wrote it, and
only then, on every platform. Beside the record of generated keys it keeps a
second: the keys it wrote from a need's connection, an input or address, or
a credential you supply. On a cluster that is the Secret's annotation
`differently.dev/written-keys`; a container service keeps it where it keeps
the record of generated keys (below). `diff` lists what goes and what stays:

```text
~ stack/notes
    secret keys: SMTP_HOST, SMTP_PASS → (removed); the description no longer reads them, and they go once the new version runs without them
    secret keys: OLD_TOKEN kept; the description no longer reads them, and Differently never takes away a value it generated
```

- **A key it wrote** goes once the services run the new version, so
  instances of the old version that start meanwhile still find it: on a
  cluster after `helm upgrade --wait` has rolled them out, on a container
  service once every service is on its new revision.
  [`differently update`](updates.md) takes it away only once the new
  version stayed healthy for its watch, because a rollback runs the old
  version, which reads it. On a container service Differently reads the
  record again just before, and takes away only a key it still names as
  written, and only while the services run what that apply rolled out:
  when another apply or a rollback changed them since, it leaves the key,
  says so, and the next `apply` decides.
- **A key it generated** stays: a later version may read it again, and a
  new value would lose what the old one protects. It is named once, and
  the record of generated keys no longer lists it.
- **A key in neither record** is someone else's, and stays without a word.
  A Secret written before Differently kept the second record has no key it
  can tell as its own: the first `apply` that writes it names the keys the
  description does not read, with the command that takes them out where
  there is a short one, and keeps the record from then on.

Each platform keeps the record, and takes a key away, in its own way:

| Platform | The record of written keys | A stale key goes by |
|---|---|---|
| Cluster | The Secret's annotation `differently.dev/written-keys`. | A merge patch that names the keys; no value is sent. The same patch takes away `kubectl.kubernetes.io/last-applied-configuration`, where `kubectl apply` keeps a copy of the whole Secret it last wrote, values included, so the removed value does not stay readable there. The next write puts the copy back, without it. |
| Amazon ECS | The `differently.notes` key of the stack's Secrets Manager secret, beside the record of generated keys. | A new version of that secret without the key. A task reads only the keys its task definition names, so none is restarted. Secrets Manager keeps the version before as `AWSPREVIOUS`, as it does for any value replaced, until the next write moves that label on. |
| Cloud Run | `written` in the stack's release record, beside `made`. | Destroying the key's Secret Manager secret, which is permanent: every version goes with it, and Secret Manager keeps no deleted secret to recover. The stack's configuration stops keeping it, and an apply that targets that key's secret alone takes it away. Until then the configuration keeps the secret of every key the record names, whether a container reads it or not: a stale key's until it goes; a generated key's, one written before the record of written keys, one the description still lists that no container reads (a chart value can turn its `secretKeyRef` off), and every key of a Secret the description no longer has, for good. |
| Azure Container Apps | `written` in the stack's release record, beside `made`. | Deleting the key's Key Vault secret. The vault keeps it for its retention, 7 days, and `az keyvault secret recover` brings it back; a later version that writes the key again recovers it first, since the name is the deleted secret's until then. |

The hint for a Secret from before the record is a `kubectl patch` on a
cluster, the keys to take out of the Secrets Manager secret's JSON on ECS,
and a `gcloud secrets delete` for each key on Cloud Run, which deletes
every version of it for good. On Container Apps
Differently reads only the keys the description and the records name, so a
key from before the record is never seen, and stays.

## The entry

| Field | Says |
|---|---|
| `release` | The chart: `oci://…`, or a folder beside the setup file. |
| `version` | The chart version, for an `oci://` chart, or a range such as `^1.4.0` ([automatic updates](updates.md)). A folder's version is its `Chart.yaml`'s. |
| `updates` | Whether and when the stack updates itself within its range, and who runs the updater. See [automatic updates](updates.md). |
| `ci` | The repository, and the branch, whose GitHub Actions workflow deploys the stack; a stack has `ci` or `updates.auto`, never both. See [deploy stacks from GitHub Actions](ci.md#in-the-setup-file). |
| `target` | One of the file's `targets`: the stack runs on that target's cluster or, when the target has none, on its cloud's container service ([where a stack runs](platforms.md#what-the-customer-writes)). |
| `runsOn` | The [platform](platforms.md): `cluster`, `ecs`, `cloud-run` or `container-apps`, a container service of the target's own cloud. Left out, [the rules](platforms.md#what-the-customer-writes) choose it, and `diff` prints the choice and the rule as `runs on: cluster (rule 1: …)`. All four are turned on: on a target with no cluster the rules choose ECS on AWS ([on Amazon ECS](#on-amazon-ecs)), Cloud Run on Google Cloud ([on Cloud Run](#on-cloud-run)) and Container Apps on Azure ([on Azure Container Apps](#on-azure-container-apps)). |
| `storage.backupDays` | Off a cluster, how many days the daily backups of each claim's share are kept: 0 to 90, 7 when left out, 0 for none. On ECS the share is EFS, backed up by AWS Backup ([on Amazon ECS](#on-amazon-ecs)); on Cloud Run it is Filestore, backed up by Backup and DR ([on Cloud Run](#on-cloud-run)); on Container Apps it is an Azure file share, backed up by Azure Backup ([on Azure Container Apps](#on-azure-container-apps)). Refused on a cluster, where the volume is the chart's own claim. |
| `context` | A kubectl context to use instead of a target, for a cluster Differently did not create. Give one or the other: with both, the chart and a managed need could land on different clusters. |
| `namespace` | The Kubernetes namespace. The stack's name when left out. |
| `profile` | `evaluation`, `small` or `production`: the sizes the chart describes. |
| `parts` | The optional parts of the application to turn on. |
| `inputs` | The answers the chart asks for, such as its address. |
| `needs.<name>` | How one need is met. See [needs](#needs). |
| `values` | Chart values by dotted path, on top of the description's. Never a secret: Helm stores chart values where anyone with access to the release can read them. |
| `secrets.<KEY>` | A Secret key the description leaves to you, as a credential reference: `env:NAME` or `file:/path`. |
| `files` | Helm values files, merged last. |
| `description` | A description file for a chart that carries none. |
| `ingress` | The cluster's own ingress class and certificate issuer, when they are not Differently's. See [how the application is reached](#how-the-application-is-reached). |
| `registry` | The sign-in to a private registry. See [a private registry](#a-private-registry). |

A stack's name is also the Helm release's name and the Secret's.

## Needs

A need is something the application needs from outside its own containers.
The chart's description lists them; the entry says how each is met.

| How | In the entry | What happens |
|---|---|---|
| A container in the cluster | `provider: container`, or nothing with the `evaluation` profile | Differently runs MySQL 8.4 or Redis 7 in the stack's namespace: one pod, a 10 GiB disk for MySQL, no backups. The disk comes from the cluster's default StorageClass, and `apply` refuses a cluster that has none. Each asks for a password, generated once and kept in the Secret `<stack>-<need>`, and a NetworkPolicy lets in pods of the stack's namespace only (a cluster whose network does not enforce NetworkPolicy ignores it; the password still stands). Refused for a database outside `evaluation`. |
| One you already run | `existing: env:NAME` | The variable holds the connection as a URL, such as `mysql://user:password@host:3306/name`. Nothing is created. `file:/path` works the same. |
| The cloud's own service | `provider: managed`, or nothing with `small` and `production` | Differently writes Terraform for it and runs `tofu` or `terraform`. See [a database on your cloud](#a-database-on-your-cloud). |
| This installation | A need of type `sandboxes`: `organization`, `project`, `template`, `url`, all optional | The application gets a project and a key on the Differently server the command line talks to. See [sandboxes for the application](#sandboxes-for-the-application). |

A stack can also deploy an HTTP endpoint from a local JavaScript module, including a Worker that uses a SQLite Durable Object. [Cloudflare Workers and Vercel Functions](edge-functions.md).

The chart's own bundled database is always switched off. If Differently let
the chart run it, the chart would hold the password and Differently could
not write the connection into the Secret.

An optional need, such as a cache, is left out unless the entry names it or
the profile requires it. Its Secret keys are then written empty.

## Sandboxes for the application

An application that starts sandboxes says so in its chart's description,
with a need of type `sandboxes`. The Differently installation that deploys
the chart is the one that serves it.

```yaml
stacks:
  notes:
    release: ./notes
    target: gcp-prod
    profile: small
    parts: [runner]
    inputs: {address: notes.acme.com}
    needs:
      sandboxes:
        template: python
        url: https://differently.acme.com
```

```text
$ differently diff
+ stack/notes
    ...
    sandboxes: sandboxes from this installation at https://differently.acme.com: project notes in organization applications, both created; a key for that project alone (stack-notes-sandboxes), made once and kept in the Secret, template python
    Secret notes: 3 keys (2 generated once and kept, 1 from a need's connection)
    Secret notes-runner: 2 keys (1 generated once and kept, 1 from a need's connection)
    values.runner.differently.project = (from the need, read at apply)
```

**What apply creates.** Through the admin API, with the operator's key the
command line already uses:

| | |
|---|---|
| An organization | Found by name, created when missing. `applications` unless the entry says `organization`. |
| A project | Found by name in that organization, created when missing. The stack's name unless the entry says `project`. Neither is ever deleted. |
| One key | Named `stack-<stack>-<need>`, for that project alone, with the scopes `sandboxes:read`, `sandboxes:write` and `sandboxes:exec`. It cannot read another project, make keys or projects, change a policy or reach the admin API. |
| No policy and no template | The project is governed by the installation's placement policy, and by what the same file says under [`organizations`](../guides/setup-file.md) for that organization and project. A stack never widens where work may run. |

**What the application is given.** The chart's description decides which
chart value or Secret key takes each:

| Field | What | Where it may go |
|---|---|---|
| `url` | The entry's `url`, or the address the command line uses. | a chart value or a Secret key |
| `key` | The key. | a Secret key only |
| `organization`, `project` | Their IDs (`org_…`, `prj_…`), known once they exist: `diff` shows `(from the need, read at apply)`. | a chart value or a Secret key |
| `template` | The entry's `template`, a name. | a chart value or a Secret key |

**What the entry may say.**

| Field | Says |
|---|---|
| `organization`, `project` | Where the application's sandboxes are kept, by name. Name the ones your file's `organizations` section already governs to give the application a quota and its own placement policy. |
| `template` | The template the application's sandboxes start from. It must be one of the installation's templates, or one the same file adds; a chart that asks for a template is refused until one is named. |
| `url` | The address the application's pods reach this installation at. Needed when the command line uses an address of this machine (`http://localhost:8080`), which no pod can open. |

**The key is made once.** Its value is in two places: the server, which
keeps only what it needs to recognise it, and the application's Secret.
The Secret also records the key's ID, which is not a secret, in the
annotation `differently.dev/sandbox-keys`. Applying again finds that key
live and changes nothing. The value is never in the setup file, `diff` or
`apply` output, a chart value, a command's arguments or the cache.

| What happened | What `diff` shows and `apply` does |
|---|---|
| The key was revoked on the server, or the Secret lost it | `needs.sandboxes: key …: (missing or revoked) → made anew`. A new key is made, any live key under the same name is revoked first, and the services restart to read it. |
| The need was taken away (its part turned off, or the chart dropped it) | `needs.sandboxes: no longer used: its key … is revoked`. The key is revoked and its record removed. The project, its sandboxes and its history are left. A Secret that belonged only to the part stays in the namespace, holding a key that no longer works. |
| The whole stack was taken out of the file, or removed with `differently remove` | Nothing: neither revokes the key, and [`differently remove`](#remove-a-stack) leaves the project. The key stays live until you revoke it: `differently key list` shows `stack-<stack>-<need>`, and `differently key revoke ID` ends it. |

**When it is refused.** `diff` and `apply` block the stack, and change
nothing, when:

- the installation has no pool and the file adds none: the application
  could not be given a sandbox. `differently cloud apply` installs
  OpenSandbox on a target's cluster when the file has
  `runtime.opensandbox`, and the installation's chart registers it as the
  pool `opensandbox` (`opensandbox.enabled`, the default); `pools` in the
  setup file registers a runtime that already runs. Installing a runtime
  because a stack asks for sandboxes is not automatic.
- the address is this machine's own and the entry gives no `url`;
- the chart asks for a template and the entry names none, or names one the
  installation does not have;
- the command line's key is not an operator's.

A need the chart marks `optional` is left out unless the entry names it,
like any other; its keys are then written empty and no server is asked.

## A bucket

A need of type `objectStorage` is a bucket reached over the S3 protocol
([the contract](chart-contract.md#a-bucket)). The same three ways meet it.

| How | In the entry | What happens |
|---|---|---|
| A container in the cluster | `provider: container`, or nothing with the `evaluation` profile | Differently runs [Versity Gateway](https://github.com/versity/versitygw) 1.11.0 in the stack's namespace: one pod that serves the S3 API over a 10 GiB disk, with one bucket named `<stack>-<need>`. Every request must be signed with its one access key, whose secret half is generated once and kept in the Secret `<stack>-<need>`; a NetworkPolicy lets in pods of the stack's namespace only, on a cluster whose network enforces policies. No backups, no TLS inside the cluster. Refused outside `evaluation`. |
| One you already have | `existing:` as a mapping, below | Nothing is created. The two keys are read from your references and written into the Secret. |
| The cloud's own service | `provider: managed`, or nothing with `small` and `production` | On AWS an Amazon S3 bucket, on Google Cloud a Cloud Storage bucket, on Azure a storage account's container served over S3 by a gateway Differently runs, all below. |

Whichever way meets it, the application is handed the same six S3 fields
on every cloud, which the chart's description gives to the same chart
values and Secret keys, and `api`, which says `s3`. A chart whose need
lists `azure-blob` in its [`api`](chart-contract.md#a-bucket) is given the
storage account itself on Azure where the application takes the stack
identity itself: on Container Apps, which attaches it, and on an AKS
cluster when every pod of the chart carries Microsoft Entra Workload ID's
label ([below](#a-bucket-on-azure-without-a-gateway)). `api` says
`azure-blob`, `accountURL` and `container` say where, and no gateway runs.
Everywhere else it is given S3 and its `accountURL` and `container` are
empty:

| Field | A container in the cluster | One you already have | AWS | Google Cloud | Azure, through the gateway |
|---|---|---|---|---|---|
| `endpoint` | `http://<stack>-<need>.<namespace>.svc.cluster.local:7070` | Yours | `https://s3.<region>.amazonaws.com` | `https://storage.googleapis.com` | `http://<stack>-<need>.<namespace>.svc.cluster.local:7070` on a cluster, `http://<stack>-<need>` on Container Apps |
| `bucket` | `<stack>-<need>` | Yours | The bucket's name | The bucket's name | The container: the need's name, such as `files` |
| `region` | `us-east-1` | Yours, or `us-east-1` | The bucket's region | The bucket's location, such as `europe-west1` | `us-east-1` |
| `pathStyle` | `true` | Yours | `false` | `false` | `true` |
| `accessKey`, `secretKey` | Generated once | Read from your references | The IAM user's access key | The stack identity's HMAC key | The gateway's, generated once |
| `api` | `s3` | `s3` | `s3` | `s3` | `s3` |
| `accountURL`, `container` | Empty | Empty | Empty | Empty | Empty |

The two keys go in the stack's Secret only: never into Terraform's state or
a plan file, a command line, a log or a chart value.

A bucket you already have is five settings, so `existing` is a mapping here
and not one reference:

```yaml
stacks:
  notes:
    needs:
      files:
        existing:
          endpoint: https://s3.eu-west-1.amazonaws.com
          bucket: acme-notes-files
          region: eu-west-1          # us-east-1 when left out
          pathStyle: false           # true for most services that are not Amazon S3
          accessKey: env:FILES_ACCESS_KEY
          secretKey: file:/run/secrets/files-secret-key
```

The endpoint is the address alone: no bucket, no path and no credentials in
it. `accessKey` and `secretKey` are credential references (`env:NAME` or
`file:/path`); a key written into the file is refused. `diff` names the
bucket, the endpoint and the two references. A key you replace where it is
kept shows in `diff` by the Secret key's name, and `apply` writes it and
restarts the services.

**The stack identity.** A stack whose needs the cloud runs has one
identity on the target's cloud: an IAM role on AWS, a Google service
account on Google Cloud, a user-assigned managed identity on Azure. Each
managed need grants on its own resource to it; today a bucket does, with
the same rights as its key. On Google Cloud it always exists, because the
HMAC key is its own; on AWS it exists when a service account takes it.
On Azure the stack identity exists whenever a bucket does, and on a
cluster the bucket's S3 gateway takes it, or the application's service
account when the chart speaks Azure Blob and every pod carries Microsoft
Entra Workload ID's label; that service account then carries the
annotation `azure.workload.identity/client-id`
([without a gateway](#a-bucket-on-azure-without-a-gateway)).
When the chart's description names a service account
([the contract](chart-contract.md#the-applications-service-account)),
`apply` makes that Kubernetes service account in the stack's namespace
before Helm runs, named after the stack, sets the chart values the
description names to it, and federates the stack identity to it and to no
other: EKS Pod Identity on AWS, Workload Identity Federation for GKE on
Google Cloud, where the service account carries the annotation
`iam.gke.io/gcp-service-account`. The application may then reach its
buckets with the cloud's own SDK and its default credentials instead of the
key; both work. `diff` shows it:

```text
service account notes: made for the application, taking the stack identity dfy-app-0a1b2c3d4e5f@acme-prod.iam.gserviceaccount.com through Workload Identity Federation for GKE, which its needs are granted to
```

On a cluster with the cloud's workload identity off, the service account
and the bucket are made all the same, the identity is federated to nothing,
and `diff` says why after "not taking the stack identity". On a container
service the identity is made for every stack, with or without a managed
need, and attached rather than federated: the task role on ECS, the service
account Cloud Run runs the services as, a user-assigned managed identity on
Container Apps ([the stack identity](platforms.md#the-stack-identity)).
`diff` says so, with the right whoever deploys the stack needs on it.
ECS names it as every task's role, Cloud Run runs every service and job as
it, and Container Apps attaches it to every app and job.

**On AWS** the managed bucket is private (public access blocked, ACLs
disabled), encrypted at rest with S3 managed keys, and refuses a request
that is not over TLS. Its name carries the installation, the stack, the
need, the target and the account, so the same stack on a second target is a
second bucket. Its key belongs to an IAM user whose only permission is
that bucket: list it, and read, write and delete its objects. When a
service account takes the stack identity, the stack's IAM role gets the
same permission, as a policy of its own, and only that service account in
that cluster can take the role.

| Setting | `evaluation` | `small` | `production` | Says |
|---|---|---|---|---|
| `backupDays` | 0 | 7 | 30 | Days an overwritten or deleted object can still be recovered (bucket versioning). 0 keeps no old versions. |
| `deletionProtection` | false | true | true | Refuse to delete the bucket while it holds objects. |

The user's access key is not made by Terraform, which would keep the secret
key in its state and in every later plan. `apply` makes it with
`aws iam create-access-key` and writes it into the stack's Secret, and that
is the only place it is kept. AWS shows a secret key once: when the Secret
no longer holds the key, or the key was deleted in AWS, `diff` says so and
`apply` makes a new one, writes it into the Secret and restarts the
services, and only then deletes the user's other keys, so a step that fails
leaves the stack the key it had. A user holds two keys at most: when it
already has two, `apply` deletes one before making the new one, an inactive
one or else the older. A key that is left over because a step failed
after the new one was made shows in `diff`, and the next `apply` deletes
it. The person applying needs `iam:ListAccessKeys`, `iam:CreateAccessKey` and
`iam:DeleteAccessKey` on that user, besides what Terraform needs (with a
service account, that includes creating the role and the EKS Pod Identity
association).

**On Google Cloud** the managed bucket is a Cloud Storage bucket in the
target's region, Standard class, with uniform bucket-level access and
public access prevention enforced, encrypted at rest with Google's key.
Its name carries the installation, the target, the stack, the need and the
project. It is granted to the stack identity, the stack's one Google
service account (`dfy-app-` and twelve characters of a hash of the
installation, the target and the stack), with two roles on that bucket
only: Storage Object User (list, read, write and delete its
objects and multipart uploads) and Storage Legacy Bucket Reader, which lets
it read the bucket's own settings: S3 clients send `HEAD` on the bucket and
ask its location before they start, and Storage Object User allows
neither. S3 clients reach the bucket through Cloud Storage's XML API:

| Field | Value |
|---|---|
| `endpoint` | `https://storage.googleapis.com` |
| `region` | The bucket's location, such as `europe-west1`: Cloud Storage accepts any region in a signature and recommends the bucket's. |
| `pathStyle` | `false`. Cloud Storage answers both forms. |

The settings are the AWS bucket's, in Cloud Storage's own terms:

| Setting | `evaluation` | `small` | `production` | Says |
|---|---|---|---|---|
| `backupDays` | 0 | 7 | 30 | Days a deleted or overwritten object, and the bucket itself, can still be restored: Cloud Storage's soft delete. 0, or 7 to 90. |
| `deletionProtection` | false | true | true | Refuse to delete the bucket while it holds objects. |

Where the meaning differs from AWS:

- **`backupDays` is soft delete, not old versions.** Google recommends soft
  delete over Object Versioning for recovering what was deleted, and with
  versioning off an overwritten object is soft-deleted too, so versioning
  stays off. An S3 client does not see soft-deleted objects: there is no
  `ListObjectVersions` to read them back through. `gcloud storage ls
  gs://BUCKET/** --soft-deleted` lists them and `gcloud storage restore`
  brings one back. Cloud Storage takes 0 or 7 to 90 days, where S3 takes
  up to 365, so 1 to 6 and anything above 90 are refused when the file is
  read. Soft-deleted objects are billed until they expire, like old
  versions.
- **A deleted bucket can come back.** Soft delete also keeps a deleted
  bucket for `backupDays` days (`gcloud storage restore gs://BUCKET#GENERATION`,
  then its objects separately). S3 has no such thing.
- **`deletionProtection` means the same:** Cloud Storage itself refuses to
  delete a bucket that holds objects; off, Terraform deletes the objects
  first (`force_destroy`). Bucket Lock is not used: a locked retention
  policy can never be removed and blocks replacing young objects.
- **Plain HTTP is not refused by the bucket.** The endpoint handed out is
  HTTPS. Cloud Storage's XML API also answers HTTP, and no setting on one
  bucket and no IAM condition refuses it: only the organization policy
  `constraints/storage.secureHttpTransport` does, for every bucket of a
  project, folder or organization. That is not one stack's to set, so the
  recipe sets none; an organization that wants it enforces it.

The HMAC key is not made by Terraform, which would keep its secret in
state and in every later plan. `apply` makes it with `gcloud storage hmac
create` for the stack identity and writes it into the stack's Secret, and
that is the only place it is kept. One key serves every bucket of the
stack, since they are all granted to the same account. Cloud Storage shows
a secret once: when the Secret no longer holds the key, or the key was
deleted, `diff` says so and `apply` makes a new one, writes it into the
Secret and restarts the services, and only then deactivates and deletes
the account's other keys, so a step that fails leaves the stack the key it
had. A service account holds ten keys at most, inactive ones included:
when it has ten, `apply` deletes one first, an inactive one or else the
oldest. A new key can take up to a minute to be accepted, so the first
requests after a new key may be refused. `apply` turns on the Cloud Storage and IAM APIs first. The person
applying needs the Storage HMAC Key Admin role (`storage.hmacKeys.*`) on
the project, besides what Terraform needs to create the bucket, the
service account and the bucket's roles (and, with a service account in the
chart, its Workload Identity binding). An organization policy that
restricts HMAC keys (`constraints/storage.restrictAuthTypes`) stops `apply`
with a message naming it.

The [updater in the cluster](updates.md#a-stack-with-managed-needs) never
lists, makes or deletes an HMAC key, and its identity has no
`storage.hmacKeys` permission, which Google grants on the whole project
only. It uses the key in the Secret, and checks it by signing a request to
the bucket with it. When the key is missing from the Secret, or Cloud
Storage refuses it, the update stops and says to run `differently apply`:
a lost key is replaced by a person, with `differently apply`.

**On Azure** the managed bucket is a storage account with one container,
in the target's resource group. Azure Blob Storage does not speak the S3
protocol, so on a cluster Differently runs an S3 gateway beside the stack:
[Versity Gateway](https://github.com/versity/versitygw) 1.11.0, the server
the `evaluation` container already is, with its Azure Blob backend. It
speaks S3 to the application and Azure Blob to the storage account, keeps
no data of its own, and signs in to the account as the stack identity, a
user-assigned managed identity with Storage Blob Data Contributor on this
container only. The account takes no key at all: Shared Key authorization
is off, so there is no account key to leak, rotate or keep, and nothing but
Microsoft Entra ID signs in. It has no public address either: it is
reached through a private endpoint in the target's network, whose name
answers in the zone `privatelink.blob.core.windows.net` that
`differently cloud apply` makes for the target, beside MySQL's.

| Setting | `evaluation` | `small` | `production` | Says |
|---|---|---|---|---|
| `backupDays` | 0 | 7 | 30 | Days a deleted or overwritten blob, and a deleted container, can still be restored: blob versioning, and soft delete of blobs and containers. 0 to 365. |
| `deletionProtection` | false | true | true | A `CanNotDelete` lock on the storage account, which also refuses to delete the resource group. |
| `zoneRedundant` | false | false | true | Keep the three copies in three of the region's zones (ZRS) and not in one datacenter (LRS). Changing it may replace the account with a new, empty one. |

On a cluster the gateway is a Deployment named `<stack>-<need>` in the
stack's namespace, one replica, running as a Kubernetes service account of
the same name. The needs' files federate the stack identity to that
service account through Microsoft Entra Workload ID, so the cluster's OIDC
issuer and workload identity must be on; `diff` stops and says how to turn
them on when they are not. A Service of the same name gives it the address
above, and a NetworkPolicy lets in pods of the stack's namespace only, on a
cluster whose network enforces policies. Every request must be signed with
the gateway's one access key: its ID is `<stack>-<need>`, and its secret
half is generated once and kept in the Secret `<stack>-<need>`, and written
into the stack's Secret for the application. `apply` runs the gateway
after the needs' files are applied, since its service account carries the
client ID Azure gives the identity, and waits for it before Helm runs.
`diff` says which path the bucket takes and why:

```text
files: Azure Blob Storage container, private, encrypted, deleted and old versions kept 7 days, reached as the stack identity; a CanNotDelete lock; gateway: the chart speaks S3 only, so Versity Gateway notes-files serves it over S3 to one access key, signed in to the account as the stack identity
```

### A bucket on Azure without a gateway

A chart that lists `azure-blob` is given the storage account itself on an
AKS cluster when the cluster can hand the stack identity to its pods. That
needs what the gateway needs, the cluster's OIDC issuer and workload
identity on, and two things only the chart sets, which `diff` reads from
the chart rendered with the stack's values: every pod it renders, its Jobs
and CronJobs included, runs as the service account the description names
in [`serviceAccount`](chart-contract.md#the-applications-service-account),
and carries the label `azure.workload.identity/use: "true"`, without which
Entra Workload ID's webhook gives the pod no token. Then the needs' files
federate the stack identity to that service account instead of a gateway,
`apply` writes the service account again with the identity's client ID
once the needs made it and before Helm starts a pod, and no gateway runs
for that bucket:

```text
files: Azure Blob Storage container, private, encrypted, deleted and old versions kept 7 days, reached as the stack identity; a CanNotDelete lock; native Azure Blob, signed in as the stack identity with no key
```

One pod that runs as another service account or lacks the label keeps the
bucket behind the gateway, which always works, and `diff` names it:

```text
gateway: Job check-migrate does not carry the label azure.workload.identity/use: "true", so AKS gives it no token for the stack identity, so Versity Gateway notes-files serves it over S3 to one access key, signed in to the account as the stack identity
```

When the pods of an installed stack come to take the identity, the
bucket's gateway is no longer federated, and `apply` deletes what is left
of it once Helm's rollout of the native values succeeds, so the services
run on the storage account before the gateway they used goes. A rollout
that fails deletes nothing. `diff` names each object first:

```text
gateway notes-files: no longer used, files is native Azure Blob; apply deletes deployment.apps/notes-files, service/notes-files, networkpolicy.networking.k8s.io/notes-files, serviceaccount/notes-files and secret/notes-files once Helm's rollout succeeds
```

Only objects with the gateway's name that carry every label Differently
gave them (`app.kubernetes.io/name: s3-gateway`,
`app.kubernetes.io/instance`, `app.kubernetes.io/managed-by: differently`
and `differently.dev/stack`) are deleted. One you took over and relabelled,
or a Secret or service account the stack itself uses under that name,
stays.

`diff` names the pod as the chart renders it for its check, with the
release `check`. It reads the rendered pods only: it cannot see whether
the application signs in with the identity it is given (Azure's
`DefaultAzureCredential` does). A Secret key the chart takes from the
other protocol's fields, `accessKey` for a bucket given as Azure Blob or
`container` for one given over S3, is written empty.

On [Container Apps](#on-azure-container-apps) the gateway is one more app
of the stack, named `<stack>-<need>` (cut to Azure's 32 characters when
longer), with one replica and internal ingress in the target's
environment: the application reaches it at `http://<stack>-<need>`, whose
port 80 is the gateway's 7070. Container Apps attaches the stack identity
to every app of the stack, so the gateway signs in as it with no
federation. Its access key is generated once, kept in the stack's key
vault, read by the gateway through a Key Vault reference and written into
the stack's Secret for the application; a second `apply` reads it back
rather than making a new one. The gateway is applied with the stack's
other apps. Two of the cluster's protections do not carry over: Container
Apps has no setting for the user a container runs as or for a read-only
file system, and internal ingress lets in every app in the target's
environment, which the target's stacks share, so the access key alone keeps
the other stacks out. A chart object that takes the gateway's name is
refused. A chart that lists `azure-blob` is given the storage account
itself there, and no gateway runs:

```text
files: Azure Blob Storage container, private, encrypted, deleted and old versions kept 30 days, zone-redundant, reached as the stack identity; protected against deletion by a CanNotDelete lock; native Azure Blob, signed in as the stack identity with no key
```

The person applying needs, besides what Terraform needs to create the
account, the container and the private endpoint, the right to assign a
role on the resource group (Role Based Access Control Administrator, or
Owner): the container's role goes to the stack identity. A bootstrap's
runner may assign no role, or Key Vault Secrets User alone on a target
without a cluster, so it refuses a managed bucket. The
[updater in the cluster](updates.md#a-stack-with-managed-needs) gets no
right for a bucket on Azure: there is no key to check or replace.

What was checked, and what was not: the files the recipe writes pass
OpenTofu's `validate` against `hashicorp/azurerm`, and
`test/buckets/azure-gateway.sh` runs the gateway, at the image and with the
arguments Differently gives it, against Azurite, the Azure Storage
emulator: HeadBucket, PutObject, GetObject, ListObjectsV2, a multipart
upload and DeleteObject, each object a plain blob of the same name, and
unsigned or wrongly signed requests refused. Azurite takes no Entra token,
so there the gateway signs in with the emulator's public development key;
signing in as the stack identity, the role on the container and the
private endpoint have not run against a real storage account.

**Differently's own storage.** Differently has storage pools and
per-project [storage allocations](../guides/storage-allocations.md) of its
own. An allocation does not meet this need: its data is reached through
Differently's API with a project key, as versioned sets of files, under a
prefix of a bucket all projects of a pool share, and no route hands out a
key. The direction, decided on 2026-12-02 and not built, is the other way
round: the bucket of this need is the one way to make a bucket, and the
buckets behind Differently's storage pools should be made by the same
recipe. Today `differently setup workspace-storage` makes them with its own
list of cloud CLI commands
([workspace storage](../guides/workspace-storage.md)). On AWS the two
buckets are nearly the same: public access blocked, ACLs off, S3 managed
encryption, unfinished uploads removed; the recipe adds the policy that
refuses requests without TLS. They differ in who reaches the bucket: the
storage pool uses the server's own role, the recipe a user with an access
key. The recipe's permissions cover every call the server makes. The
smallest step is for the setup command to take a bucket this recipe made
and write the pool's `store` from it (bucket, region, and the key as one
stored credential), leaving the endpoint out so the pool keeps Amazon's
own addressing. On Google Cloud the two buckets are alike too (uniform
access, public access prevention, soft delete), and differ the same way:
the pool's server signs with its own service account; the recipe's
application signs with the stack identity's HMAC key, or acts as the stack
identity.

What the two already share is in `internal/buckets`: the seven days of
soft delete or old versions a bucket gets when nobody chose, the seven
days after which unfinished uploads are removed, Cloud Storage's soft
delete range (0, or 7 to 90 days) and the role that reaches one Cloud
Storage bucket's objects (Storage Object User). The setup command and the
recipe read them from there, so the two cannot drift. The names cannot be
shared: the setup command takes the bucket the operator names, where the
recipe makes one from the stack.

## A database on your cloud

With the `small` or `production` profile, a need is met by the cloud's own
service on the stack's `target`. MySQL and PostgreSQL use Amazon RDS, Cloud
SQL or Azure Database. Redis uses ElastiCache on AWS, Memorystore for
Valkey on Google Cloud or Azure Managed Redis. The recipes have been
tested with local tools and fakes. Live account verification is still open.

```text
+ stack/notes
    chart ./charts/notes 1.4.2 on target prod (kubectl context differently-prod), namespace notes
    profile small
    database: Amazon RDS for MySQL 8.4, db.t4g.medium, 20 GiB, one zone, backups kept 7 days; protected against deletion by RDS deletion protection
    Secret notes: 3 keys (2 generated once and kept, 1 from a need's connection)
    …
    needs.database: + aws_db_instance acme-notes-database
    needs.database: + aws_security_group acme-notes-database
    before you apply: Storage only grows: it can be raised later, never lowered.
    before you apply: Encryption at rest is set when the database is created.
    state: apply first creates the bucket differently-acme-prod-123456789012-state, where OpenTofu keeps what it created; this plan is a preview until then
```

`diff` asks the installed tool for a plan and creates nothing, not even the
bucket for the tool's state. `apply` plans again, applies that plan, reads
the database's address from the tool's outputs and its password from where
the cloud keeps it (Secrets Manager, Secret Manager), and writes the
connection into the stack's Secret. The password is never in the setup
file, the generated files, a chart value or the output.

The database joins the target's network, which `differently cloud apply`
creates and records in the target's state, with a cluster or without one,
so the target is applied first. `diff` reads it from that state: on AWS
the VPC, its private subnets and, on a cluster, the nodes' security
groups, each let in on the database's port; on ECS a security group the
needs make for the stack instead, which ECS gives to every task
([the network](platforms.md#the-network)). A target without a cluster
that has not been applied is refused, saying to apply it. A cluster that
`cloud apply` did not make is read from the cloud:

| Cloud | What is read | With |
|---|---|---|
| AWS | The cluster's VPC, its private subnets (tagged `kubernetes.io/role/internal-elb=1`, at least two), the cluster security group and every security group on the cluster's nodes. Each group is let in on the database's port. | `aws eks describe-cluster`, `aws ec2 describe-subnets`, `aws ec2 describe-instances` |
| Google Cloud | The cluster's network and subnet. | `gcloud container clusters describe` |
| Azure | The subnet of the cluster's first node pool and its virtual network; the target must name its `resourceGroup`. A cluster in a network AKS manages itself is refused. | `az aks show` |

On Google Cloud, kubectl and Helm reach the cluster through
`gke-gcloud-auth-plugin`; `diff` says how to install it when it is missing.

**Verified connections.** Every managed database and cache requires TLS,
and the connection `apply` hands the application checks the server's
certificate against the authority that signed it and the server's name
against the address. Encryption without that check is never handed out: a
recipe whose connection does not check the server is refused before the
stack is deployed.

| Need | The URL in the Secret |
|---|---|
| PostgreSQL | `postgres://…/DB?sslmode=verify-full`, which libpq and the drivers that read its URLs (pgx, psycopg, node-postgres, JDBC) check. |
| MySQL | `mysql://…/DB?sslaccept=strict`, Prisma's form, which OpenWork's MySQL client also reads. MySQL drivers share no URL form. |
| Redis | `rediss://…`. The client checks the certificate and the name unless it is told not to. |

A Secret key's `tlsQuery` replaces that query with the form the
application's driver reads, such as `ssl-mode=VERIFY_IDENTITY` or
`sslmode=verify-full&sslrootcert=/etc/app/ca.pem`. `diff` refuses one that
encrypts without checking (`sslaccept=accept_invalid_certs`,
`sslmode=require`, `verify-ca`, `ssl=true`) or that names no TLS mode.
Prisma on PostgreSQL reads `verify-full` as `prefer`, so its form is
`sslmode=require&sslaccept=strict`
([the forms](chart-contract.md#6-the-description-file-says-the-rest)).

**The certificate authorities** are a file the application reads. A Secret
key `{need: database, field: caCertificate}` holds one need's authorities;
`{needs: [database, cache], field: caCertificate}` holds every named need's,
in one bundle, for an application that takes one file (Node's
`NODE_EXTRA_CA_CERTS`). The chart mounts the key as a file and points the
application or its driver at it; OpenWork's chart does that with
`customCa`. A need that is an existing database or a container has no
authorities to hand over, so its key is written empty; the value
`{needs: [database, cache], field: hasCaCertificate}` is `false` then, and
the chart leaves the file out (OpenWork's description sets
`customCa.enabled` with it), so the application is never pointed at an
empty file. On ECS, which mounts no secret as a file, a container that
starts first writes the file into a task volume where the chart mounts it
([how](platforms.md#settled-by-ecs)). `apply` reads the authorities each
time it writes the Secret, from these places only:

| Service | Authorities | Read from |
|---|---|---|
| Amazon RDS | The bundle of the database's region | `truststore.pki.rds.amazonaws.com/REGION/REGION-bundle.pem` ([AWS](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/UsingWithRDS.SSL.html)) |
| Amazon ElastiCache | Amazon Trust Services' roots, which AWS Certificate Manager's certificates chain to | `www.amazontrust.com/repository/` ([AWS](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/in-transit-encryption.html)) |
| Cloud SQL | The shared authority of the instance's region (`GOOGLE_MANAGED_CAS_CA`) | `storage.googleapis.com/cloudsql-ca-bundles/REGION.pem` ([Google](https://cloud.google.com/sql/docs/mysql/authorize-ssl)) |
| Memorystore for Valkey | The instance's own authority | `gcloud memorystore instances get-certificate-authority` ([Google](https://cloud.google.com/memorystore/docs/valkey/manage-in-transit-encryption)) |
| Azure Database for MySQL and PostgreSQL | DigiCert Global Root G2, Microsoft RSA Root Certificate Authority 2017, DigiCert Global Root CA | `cacerts.digicert.com`, `www.microsoft.com/pkiops/certs/` ([Microsoft](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/how-to-connect-tls-ssl)) |
| Azure Managed Redis | The same three roots | The same ([Microsoft](https://learn.microsoft.com/en-us/security/fundamentals/azure-certificate-authority-details)) |

A fetched file must hold certificate authorities and nothing else; an
expired one is left out. Cloud SQL is reached by the instance's DNS name,
which its certificate carries: the recipe puts that name in a private DNS
zone of the cluster's network, pointing at the Private Service Connect
endpoint. The Cloud SQL Auth Proxy would also verify the server, but it is a
sidecar on a cluster and a different process on each container service,
where a name and a file work everywhere.

**Protection against deletion.** In the `small` and `production` profiles
every managed database is protected against deletion, and so is every
cache where the cloud offers it. `diff` says so on the need's line.

| Service | What protects it |
|---|---|
| Amazon RDS | `deletion_protection` |
| Cloud SQL | `deletion_protection_enabled` (the API's) and `deletion_protection` (Terraform's) |
| Azure Database, Azure Managed Redis | A `CanNotDelete` lock, which also refuses to delete the resource group |
| Memorystore for Valkey | `deletion_protection_enabled` |
| Amazon ElastiCache | Nothing: ElastiCache has no deletion protection. `diff` says so. |

Differently never deletes a managed database or cache, protected or not.
To delete one, lift the protection first: set
`deletionProtection: false` in the entry's `needs.<name>` and apply. `diff`
says that the change lifts the protection, and the cloud then lets you
delete it with its own tools. A lock or flag does not stop a person with
access to the data from emptying it with SQL.

On Google Cloud this ran on 2026-12-09 (Los Angeles) with Cloud SQL for MySQL and
Memorystore for Valkey. Memorystore's certificate names the instance's IPs,
the address the application connects to, and a check against another IP
fails. The Cloud SQL certificate names only the instance's DNS name, which
the URL carries. Nothing has run on AWS or Azure. One thing the clouds do
not document is open until it does: which root signs Azure Managed Redis's
certificate. If it is not as assumed, the connection fails the check and
the application cannot connect: it fails closed, never open
([verifying stacks](verification.md#run-on-google-cloud-december-9-2026)).

Change it with the entry's `needs.<name>`: `size`, `storageGiB`,
`backupDays`, `highAvailability`, `deletionProtection`,
`maintenanceWindow`. `diff` shows what each change does to the running
database.

**A change that would delete the database, or put a new, empty one in its
place, is shown and never applied.** `diff` marks the stack as one that
cannot be applied and says which setting causes it. That includes a need
that leaves the file: removed, renamed, or changed to `existing:`. The
database is still running and billed, so the stack is refused until you put
the need back or delete the database yourself.

**`apply` applies the plan `diff` showed.** It plans again first, because
the cloud may have changed, and when the new plan differs it prints it and
applies nothing.

Each target has a kubectl context of its own, so a stack's `target` says
which cluster it goes to: AWS and Azure contexts carry the target's name,
and the file refuses two targets that name one cluster (two Google Cloud
targets in one project and region would otherwise share GKE's context).

`differently tools` says which of `tofu` and `terraform` is installed and
which one runs. A state written by one is never run with the other.

## How the application is reached

Every application is reached the same way on every cluster: through the
cluster's ingress controller, with a certificate that cert-manager issues.
`differently cloud apply` installs both on a target's cluster, as the
IngressClass `differently` and the ClusterIssuer `differently`.

For a chart whose description has an `ingress` block and a stack with an
address, `apply` sets these chart values:

| Chart value | Set to |
|---|---|
| the one named in `ingress.class` | `differently` |
| the one named in `ingress.annotations` | `cert-manager.io/cluster-issuer: differently` |
| the one named in `ingress.tls` | `[{secretName: <stack>-tls, hosts: [every address]}]` |
| the one named in `ingress.tlsSecret`, in place of `ingress.tls` | `<stack>-tls`: the chart writes the `tls` entry itself. With `issuer: ""` the name is still set, since such a chart may not render without one, and nothing writes that Secret: put a certificate there yourself, or check what your controller serves for a Secret that is missing. |
| the ones named in a part's own `ingress` block, while the part is on | The same, with the certificate Secret `<stack>-<part>-tls`, so each Ingress has a certificate of its own ([a part's own Ingress](chart-contract.md#a-parts-own-ingress)). |

`diff` refuses a cluster that has no such IngressClass, before anything is
installed: the application would run and nothing would route to it. After
Helm, `apply` waits up to two minutes for the Ingress's address and says
where the DNS names must point:

```text
  Reached at 203.0.113.7: point the DNS of notes.acme.com there (a dns entry that names the stack makes the records)
```

A DNS entry that names the stack writes them: for each host of the
Ingresses the stack's release made, an A and an AAAA record to the address
the controller gave it, or a CNAME to its host name, in one review per zone
([point a zone at a stack](../guides/dns.md#point-a-zone-at-a-stack)).

The certificate is issued once the name resolves there. On a local cluster
whose controller was installed to listen on node ports (`differently cloud
ingress --node-ports`), no Ingress gets an address: `apply` says so and does
not wait. A cluster's own controller that publishes no address costs the two
minutes and a line saying none came; it is not an error.

A cluster with its own controller or issuer names them in the stack:

```yaml
stacks:
  notes:
    ingress:
      class: nginx
      issuer: letsencrypt-prod
```

`issuer: ""` sets no annotation and no `tls`: the Ingress serves whatever
certificate the controller has. A `tlsSecret` value is still set, as the
table says. These chart values, a part's included while it is on, are
Differently's to set; giving one under `values` is refused.

### A trial address, with no DNS

To try an application on a cluster before you have a domain for it, ask for
a **trial address**:

```yaml
stacks:
  openwork:
    inputs:
      address: trial
```

`diff` and `apply` read the address of the cluster's ingress controller (the
load balancer `differently cloud apply` made for `runtime.ingress`) and name
the stack `<stack>.<address>.sslip.io`. Every address gets one, a subdomain
in front: `openwork.203.0.113.7.sslip.io` and
`api.openwork.203.0.113.7.sslip.io`. Every chart value that takes the
address follows. The certificate comes from the ClusterIssuer `differently`
as for any other address, and no DNS entry is needed: sslip.io answers each
such name with the address written in it.

**For trials only.** sslip.io is a public DNS service run by a third party.
The names depend on it, and they change when the load balancer's address
does; `diff` then shows the new names. `diff` says this on the stack's
line. It is never a default. To keep the application, give `inputs.address`
a domain you control and point it with a [DNS entry](../guides/dns.md).

On AWS the load balancer has a host name rather than an address; `diff`
resolves it and takes its lowest IPv4 address. A Network Load Balancer keeps
one address in each zone for its whole life. Its cross-zone load balancing
is off unless turned on, so the trial address reaches only the targets in
that address's own zone: the cluster's nodes there. With no healthy node in
that zone, the trial address does not answer, though the load balancer
does. A load balancer with an IPv4 and an IPv6 address gives the IPv4 one.

`diff` refuses the stack, saying why, when:

| Where | Why |
|---|---|
| The cluster has no ingress controller of Differently's | There is no address to read. Add `runtime.ingress` and run `differently cloud apply`, or `differently cloud ingress --context` on a cluster Differently did not create. |
| Its load balancer has no address yet | Run `diff` again in a minute. |
| The kubectl context may not read Service `traefik` in namespace `differently-ingress` | The refusal names the one permission the trial takes, `get` on that Service, as a Role with its name and a RoleBinding for a cluster admin to make. Nothing else in that namespace is asked for. |
| A local cluster whose controller listens on node ports | There is no address of its own. |
| The stack names its own `ingress.class` | Differently reads only its own controller's address. |
| `profile: production` | A trial address is for a trial: its names change with the load balancer's address and resolve through a third party's DNS. Choose `evaluation` or `small` for the trial. |
| `updates.auto` with the updater in the cluster | The updater reads the address again at each update, and its rights in the cluster do not reach the ingress controller. `runner: external` works. |
| Amazon ECS | Its certificate comes from ACM, which waits for a validation record that a name under sslip.io cannot carry. |
| Cloud Run | The load balancer whose address the name would carry is made by the stack's own `apply`, after the chart's values name the address. The services' own `run.app` addresses take traffic only through that load balancer, so they cannot stand in. |
| Container Apps | A name is bound to an app only after an `asuid` TXT record proves it. Giving the chart each app's own `azurecontainerapps.io` address instead is not built. |

`differently remove` reads no trial address: it takes a trial stack away
even after its ingress controller is gone.

### After apply

When `apply` deploys a stack, it ends by saying what to do next: the stack's
addresses, each tried once over HTTPS, with the first that answers marked,
and the first-run steps the chart describes
([`firstRun`](chart-contract.md#first-run-steps)):

```text
Next for stack openwork:
  https://openwork.203.0.113.7.sslip.io: HTTP 200  ← open this
  https://api.openwork.203.0.113.7.sslip.io: HTTP 404
  These are trial addresses under sslip.io, a public DNS service run by a third party: for a trial only.
  1. Open administrator setup and create the first administrator with the email given as adminEmail.
     https://openwork.203.0.113.7.sslip.io/setup
  2. Setup asks for a one-time bootstrap code. Read it with:
     kubectl --context gke_acme_us-central1_prod --namespace openwork get secret openwork -o 'jsonpath={.data.DEN_INITIAL_ADMIN_BOOTSTRAP_CODE}' | base64 -d
```

A step that reads a Secret key gives the command that reads it where the
stack runs, with your own access: `kubectl` on a cluster, `aws
secretsmanager` and `jq` on ECS, `gcloud secrets` on Cloud Run, `az
keyvault` on Container Apps. Differently never reads the value, and never
prints it.

Each address says how it answered:

| `state` | Means |
|---|---|
| `answers` | It answered over HTTPS with a certificate this machine trusts, whatever the HTTP status, 404 included. |
| `self-signed` | It answered with a certificate from a ClusterIssuer that signs its own (`runtime.ingress.certificates: self-signed`). A browser warns before it opens the address, and it stays that way. It can be the one marked to open. |
| `untrusted` | It answered with a certificate this machine does not trust yet. cert-manager may still be getting it: the text gives `kubectl --context … --namespace … get certificate -o wide`, which shows why an order is stuck. |
| `not-ready` | It answered 5xx: the ingress controller has no ready application behind it yet. |
| `no-answer` | Nothing answered in five seconds. |
| `not-tried` | Practice mode reaches no address. |

`differently status` tries again, and says what is deployed: on a cluster,
the hosts the release's Ingresses answer on, not the ones the setup file
gives now. `differently status -o json` gives the same in each stack's
`open` field. It never makes status fail.

| Field | Holds |
|---|---|
| `addresses[]` | `name` (the description's address; empty for a host the setup file no longer gives the stack), `url`, `state`, `text` (what the address answered, or why not) and `first` (the one to open). |
| `steps[]` | `text`, and `url` for a step that opens an address, or `secret` and `key` for one that reads a key. `command` is the person's own command that reads it; a key step has none when the platform could not be located. |
| `trial` | The addresses are trial addresses under sslip.io. |
| `problem` | Why what next is not the whole story: what is deployed differs from the setup file (an address not deployed, a host it no longer gives, a trial address whose load balancer has moved), the plan's own problems, or what could not be read. |

## On Azure Container Apps

A stack on an Azure target can run on
[Azure Container Apps](platforms.md) instead of a cluster. The chart and
its description stay the same. [Deploy with no cluster](without-a-cluster.md#on-azure-container-apps)
is the short path; this section has the rest:

```yaml
targets:
  prod: {cloud: azure, account: 00000000-0000-0000-0000-000000000000, location: westeurope, resourceGroup: acme-prod}
stacks:
  notes:
    target: prod
    runsOn: container-apps
    release: oci://ghcr.io/acme/charts/notes
    version: 1.4.2
    profile: production
    inputs: {address: notes.acme.com}
    needs:
      database: {existing: env:NOTES_DATABASE_URL}
    storage:
      backupDays: 14   # the volume's daily backups, kept 14 days; 7 when left out, 0 for none
```

`diff` says what a first install makes:

```text
+ stack/notes
    runs on: container-apps (runsOn)
    chart … 1.4.2 on target prod (Azure Container Apps, environment differently-prod), namespace notes
    …
    stack identity /subscriptions/…/userAssignedIdentities/acme-prod-notes-app: made for the stack; Azure Container Apps gives it to every task, service and job as a user-assigned managed identity on Container Apps, and the stack's needs are granted to it
    before you apply: whoever deploys the stack needs Microsoft.ManagedIdentity/userAssignedIdentities/assign/action on it (Managed Identity Operator), to attach it to apps and jobs
    Container Apps environment differently-prod: made for target prod in subnet …, shared by its stacks
    key vault dfy-567c01aa6d6366b22655: made for the stack's secrets, read by its apps through Key Vault references
    app notes-web: made from notes-web, public, HTTPS only, 2 replicas
    job notes-migrate: made from Job notes-migrate, run before the apps change
    host notes.acme.com: its DNS records are known once app notes-web exists; apply again after this one to see them
```

`apply` then, in order:

1. Applies the needs, with the stack identity.
2. Makes the target's Container Apps environment, once for all its stacks,
   in the Container Apps subnet of the target's network; or reads back the
   environment the target names, which it never changes.
3. Makes a key vault of the stack's own, and writes every key of the
   stack's Secrets to it with `az keyvault secret set --file`, from a file
   only you can read. No value is in Terraform's state, a command line or
   a chart value. Each app reads the version written, so a new value is a
   new version.
4. Makes the file share for the chart's volume, with its daily backups,
   and the migration's job; runs the migration and waits for it. A failed
   migration stops here, with the old version serving.
5. Applies the apps and the scheduled jobs with each public app's traffic
   held on the revision serving, waits until every new revision is
   healthy, then moves the traffic and keeps the old revisions, inactive,
   for a rollback. When only a secret's value changed, Azure makes no new
   revision, so `apply` restarts the one serving and waits until it is
   healthy on the new value.
6. Records the version beside the stack's state in the target's bucket.

**DNS.** For each address, `apply` prints the two records Azure checks
before it issues the free managed certificate:

```text
  host notes.acme.com: make DNS records CNAME notes.acme.com → notes-web.<environment>.westeurope.azurecontainerapps.io and TXT asuid.notes.acme.com → <verification ID> (a dns entry that names the stack makes them), then apply again to add the host and its managed certificate
```

A DNS entry that names the stack writes both records, and the A record a
route configuration's host or a zone's apex needs instead of the CNAME
([point a zone at a stack](../guides/dns.md#point-a-zone-at-a-stack)).
Once both resolve, `diff` shows `host notes.acme.com: its DNS records are
there; apply adds it to app notes-web with a managed certificate`, and
`apply` adds it. Until then the app answers at its own address.

A host whose paths go to more than one app, such as OpenWork's `api.`
host, which sends `/v1/ai` to its gateway, is a route configuration of the environment
([paths](platforms.md#public-addresses-and-certificates)). `diff` names it
and where each path goes, the first rule that matches winning:

```text
  route configuration routesopenworkapiacmecomaa4f9b30: made for host api.acme.com, sending /v1/ai and below to app openwork-gateway, every other path to app openwork-api
```

Its records are an A record to the environment's static IP and the TXT
record with the environment's verification ID, which `apply` prints the
same way. Until the host is added, its paths answer nowhere: the apps keep
their own addresses.

**What it needs.** `az` signed in to the target's subscription, with the
right to create resources and role assignments in its resource group
(Owner, or Contributor with Role Based Access Control Administrator), and
Key Vault Secrets Officer on that resource group, which Owner alone does
not give: `apply` writes the stack's secrets to its vault. The vault uses
role assignments, never an access policy, and the only one the recipe
makes gives the stack identity Key Vault Secrets User on it. When the
target's network is in another resource group, whoever applies also needs
to join its Container Apps subnet
(`Microsoft.Network/virtualNetworks/subnets/join/action`, which Network
Contributor on the network gives). The target's network needs a subnet of at least /27 delegated to
`Microsoft.App/environments`, unless the target names an environment.
What a chart may contain there, and what is refused, is
[where a stack runs](platforms.md#settled-by-container-apps).

## A private registry

When the chart or its images are in a registry that asks for a sign-in,
give one:

```yaml
stacks:
  notes:
    release: oci://ghcr.io/acme/charts/notes
    version: 1.4.2
    registry:
      username: env:REGISTRY_USERNAME
      password: env:REGISTRY_TOKEN
```

Both are credential references, `env:NAME` or `file:/path`; neither value is
ever in the file. The registry is the host of the `oci://` release. For a
chart in a folder, or images in another registry than the chart, name it:
`host: ghcr.io`.

`differently diff` and `apply` then:

1. **Sign Helm in for the one pull**, with `helm registry login
   --password-stdin` and a registry file of its own in a temporary folder.
   The password is never a command argument, and your own Helm sign-ins are
   neither read nor changed. The cache keeps each OCI address and version
   separately. Changing the registry or repository at the same version
   shows a chart source change in `diff` and deploys the selected chart on
   `apply`. A release installed before its source was recorded shows this
   change once.
2. **Write an image pull Secret** named `<stack>-pull` in the stack's
   namespace (`kubernetes.io/dockerconfigjson`), which the cluster's nodes
   present to the registry.
3. **Tell the chart its name**, through the chart value the description
   names in `pullSecrets.value`.

`diff` shows the Secret as made or changed, never what is in it:

```text
+ stack/notes
    …
    values.imagePullSecrets = [{"name":"notes-pull"}]
    image pull Secret notes-pull: made for ghcr.io from registry.username and registry.password
```

A new token is noticed on the next `diff` and written by `apply`. Nothing
restarts: a node presents the Secret when it next pulls an image.

A `registry` for a chart whose description names no `pullSecrets.value` is
refused: the cluster could not be told to use it. One sign-in covers one
registry; a chart whose images are spread over several private registries
is not supported.

For GitHub's registry, the username is a GitHub login and the password a
token that may read packages. With the GitHub CLI signed in:

```bash
gh auth refresh -h github.com -s read:packages
export REGISTRY_USERNAME=$(gh api user --jq .login) REGISTRY_TOKEN=$(gh auth token)
```

`gh auth status` lists the token's scopes. That is the quickest way to try
a private chart, but `apply` keeps the token where the stack runs: in the
image pull Secret `<stack>-pull` and, for a stack that updates itself,
`<stack>-updater` on a cluster, or in the stack's registry secret on a
container service. gh's own token (`gho_…`) reaches whatever your gh
sign-in can, so for a stack that stays deployed give it a [token with only
`read:packages`](https://github.com/settings/tokens/new?scopes=read:packages&description=differently),
read without echoing it:

```bash
read -rs REGISTRY_TOKEN && export REGISTRY_TOKEN
```

When the password `diff` is about to write for `ghcr.io` is a GitHub OAuth
token, the stack's lines say so, with that page and command. Only the
token's prefix is looked at, and the token is never shown.

Every chart pull, with a `registry` or without one, reads a registry file
made for that pull, and Docker's sign-ins are not read either
(`DOCKER_CONFIG` points at the same folder). A sign-in saved on your
machine for the same registry is never sent, even a stale one: before this,
a refused `ghcr.io` sign-in in Helm's registry file broke the pull of a
public chart until `HELM_REGISTRY_CONFIG` was emptied by hand.

## When a sign-in stops a command

`differently diff`, `apply`, `update`, `status` and the local console say
which sign-in is missing, expired or too narrow, and give the commands that
fix it, instead of a tool's raw error.

**The target's cloud.** Before a stack is read, its target's cloud CLI is
asked for a token (`gcloud auth print-access-token`, `az account
get-access-token`, `aws sts get-caller-identity`), with the target's
`identity`, `tenant` or `profile`. An expired or missing sign-in stops that
stack there, before any chart pull, Helm call or OpenTofu plan:

```text
! stack/openwork
    The gcloud sign-in has expired, so target gcp-prod (project openwork-rnd) cannot be read.
    To fix it, run:
      gcloud auth login
    Then run the command again.
```

A CLI that could not reach the cloud (a DNS or proxy failure, "Max retries
exceeded", "Could not connect to the endpoint URL") is not a sign-in to
renew: the stack stops with the CLI's own first line, whole, and no login
is suggested. A sign-in that worked is not asked again for two minutes. A workflow that
signed in with GitHub's OIDC token (`DIFFERENTLY_CLOUD_SIGN_IN`), or that
sets a cloud's credentials in the environment (`GOOGLE_OAUTH_ACCESS_TOKEN`,
`GOOGLE_APPLICATION_CREDENTIALS`, `ARM_CLIENT_ID`, `AWS_ACCESS_KEY_ID`), is
not checked this way.

**The chart's registry.** A 401 or 403 from the registry, to the chart
pull, the tag list of a version range or an image, says which of these it
is:

- no `registry` is given and the chart is private, or nothing is at that
  address (`ghcr.io` and Docker Hub answer a misspelled repository the same
  way): on `ghcr.io`, the `gh`
  commands that make a token with `read:packages`, and the `registry`
  entry to add, with variables named after the stack
  (`OPENWORK_REGISTRY_USERNAME`, `OPENWORK_REGISTRY_TOKEN`);
- the sign-in given was not accepted (401): it is wrong, expired or
  revoked;
- the sign-in was accepted and may not read the package (403): on
  `ghcr.io` the token lacks `read:packages`, or its account has no access
  to that package.

Each names the references the setup file gives, never their values, and
says how to fill them from `gh`: `export NAME=…` for `env:NAME`, a file
only you can read for `file:/path`. A reference that reads nothing (an
unset variable, a missing file) is said the same way.

```text
! stack/openwork
    ghcr.io refused to let the chart oci://ghcr.io/different-ai/charts/openwork-ee 0.18.79 be read without a sign-in (403): it is private, or nothing is at that address, and stack openwork gives no registry sign-in for it.
    To fix it, run:
      gh auth refresh -h github.com -s read:packages
      export OPENWORK_REGISTRY_USERNAME="$(gh api user --jq .login)"
      export OPENWORK_REGISTRY_TOKEN="$(gh auth token)"
    Then give stack openwork, in the setup file, registry: {username: env:OPENWORK_REGISTRY_USERNAME, password: env:OPENWORK_REGISTRY_TOKEN}, and run the command again from this shell.
```

**The cluster's roles.** When the Kubernetes API server refuses the
stack's kubectl context, the refusal is said as who may not do what in
which namespace, with what a cluster admin runs to allow it. Only a
command that changes the stack is told to ask for the built-in `edit`
role, and only in the stack's own namespace:

- `apply` and `update` need `edit` in the stack's namespace;
- `diff`, `status` and `update --check` only read. They need to read
  Helm's releases, which Helm keeps as Secrets in that namespace. The
  built-in `view` role reads no Secrets, so a viewer is given a Role with
  `get` and `list` on Secrets, which also reads the stack's own Secrets;
  any other refused read is given `view`;
- in any other namespace (the ingress controller's, which a trial address
  reads), only the refused verb on the refused object is given, as a Role
  with that object's name. When the refusal names no object, no binding is
  suggested: it is a cluster admin's decision;
- an object that belongs to no namespace (a ClusterRole, a
  CustomResourceDefinition, an IngressClass) is a cluster admin's step:
  no role in a namespace allows it;
- the updater in the cluster is never given a person's role. Its own Role
  or binding is missing or changed: `differently diff` names it, and
  `differently apply --stack STACK` puts it back;
- a refused Role or RoleBinding gets no role suggestion: the built-in
  `view` and `edit` roles hold none, and making one grants rights, which
  only someone who holds them may do. The step's own words
  stay, such as the updater's "a cluster admin applies this stack once".

A step of `apply` that fails on a refusal keeps its own words ("create the
namespace notes: …") and gets the same fix.

The stack's namespace itself is then looked for with the same context. When it
does not exist, the commands start with `kubectl create namespace`. A
person whose role is bound in another namespace is usually refused that
read too, whether or not the namespace is there. The message then says it
cannot tell, and the first command makes the namespace only if it is
missing.

```text
! stack/notes
    Kubernetes user bob may not list secrets in namespace team-c. Helm keeps each release in a Secret there, and apply also reads and writes the stack's Secrets. Deploying a stack takes the built-in edit role in team-c.
    To fix it, a cluster admin runs:
      kubectl create rolebinding differently-bob-edit --clusterrole=edit --user=bob --namespace=team-c
    Then run the command again.
```

When the chart, rendered with the stack's values (`helm template`), holds
objects that belong to no namespace, `diff` asks the cluster whether the
stack's context may create them (`kubectl auth can-i`, and `patch` too
when the stack is installed). If it may not, the stack is refused there,
before `apply` writes its Secrets and needs and stops at `helm upgrade`.
A value that a need fills is a placeholder in that rendering, and only the
kinds Kubernetes and cert-manager define are checked: a cluster-wide kind
from another CustomResourceDefinition is left to Helm to refuse.
`differently cloud ingress` says the same for the ingress, which belongs
to the whole cluster.

With `-o json`, `diff` gives each such stack a `signIn` object
(`problem`, `commands`, `who`, `then`, `note`), and `status` gives each stack it
could not read the same, so an agent can run the commands without parsing
the text. The local console shows the problem and the commands apart, in a
stack's review and on its chart. It reads `env:` references from the shell
it was started in: after exporting a variable elsewhere, start it again
from there with `differently console`.

`differently doctor` checks the same sign-ins for the setup file without
deploying: each target's cloud sign-in, and whether each stack's registry
references read. Whether a token may read a chart is known only once the
chart is pulled, which `diff` does.

## Updates

Change `version` (or the folder's chart) and apply.

```text
~ stack/notes
    version: 1.4.2 → 1.5.0
    migration: runs to completion before the new version starts; it cannot be undone, so going back means restoring a backup
```

The second line is the chart author's word about its migration, from the
description.

Before Helm runs, `apply` takes a snapshot of a database the cloud's
service runs and waits for it to complete. If the snapshot fails, the update
does not start. If the update then fails, the error names the snapshot.
Restoring one is never automatic: a person decides it. **A database you run
yourself (`existing:`) or one in a container gets no snapshot**: back it up
yourself before an update whose migration cannot be undone.

The same snapshot is taken when the version stays and the plan changes the
database itself, such as a larger size from another profile.

**Each change to a managed database or cache says whether it restarts
it.** The plan's line reads `restarts (settings.tier)` or
`online (settings.disk_size)`, attribute by attribute, from what each
provider documents: a new machine type, a new major version or turning
high availability on or off restarts Cloud SQL, while lifting
`deletionProtection`, growing the disk or moving the backup window does
not. Each recipe names its pages beside its list. A setting a recipe does
not name, in a block it names (Cloud SQL's `settings`), counts as a
restart, so an unknown change is never said to be safe.

**Going back.** Putting an older version in the file is refused when the
chart's description says `reversible: false`: the older code would run on a
database the newer version changed. `diff` says so and `apply` does not run
Helm. Going back then means restoring a backup and installing the older
version on it, which is yours to do. A chart that says `reversible: true`
goes back like any update.

When the migration fails, Helm stops before it changes any service, and the
old version keeps serving. `apply` exits with an error and rolls nothing
back. `diff` then shows it:

```text
~ stack/notes
    last update: to 1.5.0, failed; 1.4.2 is still running
    version: 1.4.2 → 1.5.0
```

Applying again tries again. Putting the old version back in the file and
applying clears the failed update: the old version is the one still
installed, so this is not going back.

To take new versions without editing the file, write a range and turn on
`updates.auto`: the updater moves the stack through these same steps inside
a window you choose, from a feed the chart's author signs, and rolls back
when that is safe. [Automatic updates](updates.md) describes it.

To apply what merges in a repository instead, with each pull request's diff
posted on it, run `differently setup ci github`:
[Deploy stacks from GitHub Actions](ci.md) describes it. A stack uses the
updater or CI, not both.

## From the local console

`differently console` edits the same `stacks` entries on a project’s **Configuration**
tab, and under **Settings**, **Installation** for a setup file no project owns. It runs the same code as the two commands, so the page and the commands
cannot disagree:

- **Add an application** takes a name, the chart's address (with a version
  for an `oci://` chart), a target and, for a private registry, the two
  credential references. It writes a new entry under `stacks`.
- The form of each stack is built from the chart's description: the chart is
  found or pulled into the same cache `diff` uses and checked against the
  contract, and the six items are shown as met, not met or not checked. A
  description beside the setup file (`description:`) builds the form even
  when its chart cannot be pulled yet.
- Each need the description declares is one row with the planner's answer:
  provided (and by what), not used, blocked with the reason, or missing.
  Its choices are the three above: the cloud's own service, a container
  Differently runs (the chart's bundled copy stays off), or one you already
  run, given as a reference. The needs are planned for where the stack
  runs: on a container service a container is not offered, because only a
  cluster runs one beside the application, and the `evaluation` profile
  takes the managed one at its smallest tier, as `diff` plans it.
- Where the stack runs, its services, its network and its cloud identity
  are four lines, each with its reason. On ECS the identity is the stack's
  own IAM role, which every task runs as, and the lines name the ECS
  cluster and load balancer `targets.NAME.existing` gives; those two are
  written in the setup file, not on the page. On Container Apps the
  identity is the stack's managed identity, which every app and job
  carries, and the lines name the environment `existing` gives.
- The project's **Overview** and **Costs** describe the plan where the
  stack runs. On ECS the cards are the application, its managed services,
  the load balancer (one of its own for a public address, or rules on the
  listener the target names) and Compute, which is the Fargate tasks in
  the ECS cluster apply creates or the one the target names: no cluster
  or nodes, and no cluster in **Where it runs**. The managed services are
  priced as `diff` resolves them. The Fargate tasks are priced from the
  chart as Helm renders it for the stack: each service's task size times
  its task count. A load balancer of the stack's own and the NAT gateway
  of a network Differently creates (a **Network** card) are priced by the
  hour. CloudWatch Logs is billed by use and left out; without Helm the
  tasks are named as unpriced, not guessed. On
  Container Apps the cards are the container apps in the environment
  apply creates or the target names, and the environment's ingress for a
  public address, which adds no load balancer. The apps are priced from
  the chart as Helm renders it: each app's fewest replicas times its
  replica size at the active rates, all month, and the basis says how low
  that goes if every replica sits idle. The free grant is named, not
  subtracted. Requests, job executions, the Log Analytics workspace and
  Key Vault are billed by use and left out. On Cloud Run
  the cards are the Cloud Run services and, for a public address, the
  external Application Load Balancer. The services are priced from the
  chart as Helm renders it: each service's fewest instances times its
  instance size, all month, because each keeps its CPU allocated. The
  free tier is named, not subtracted. The load balancer is priced by its
  forwarding rules' hour; Cloud Logging is billed by use and left out. On
  ECS the status, **Deployments**, **Health** and the lock on where it runs come
  from the release record apply keeps beside the stack's state and each
  service's running tasks, read with the `aws` CLI as `diff` reads them.
  On Container Apps they come from the record apply keeps there and each
  app's serving revision, read with `az`; on Cloud Run from the stack's
  services and the version their revisions carry, read with `gcloud`.
  On all three, **Health** also says what the target's
  [health job](platforms.md#the-health-job) last wrote, which
  `differently status` prints from a terminal.
- The inputs are asked with the description's own words, the optional parts
  are switches, and each Secret key shows where its value comes from. A key
  only you have takes a credential reference. No value is shown, stored or
  sent to the page.
- A choice the planner objects to is refused in the planner's words and
  nothing is written. A stack's name and keys are read by the setup file's
  loader, so an entry the page accepts is one `diff` accepts.
- **Review** prints what `differently diff` prints for that stack, from the
  same function, and reads the cluster and the cloud as `diff` does.
  **Apply** runs that reviewed plan, the steps `differently apply` runs for
  the stack, and shows Helm's progress lines. A plan that changed since the
  review is not applied.

The page writes only to the setup file. Set
`DIFFERENTLY_STACKS_ENGINE=sample` to try it with made-up answers and no
cluster.

## On Cloud Run

A stack on a Google Cloud target runs on Cloud Run when it says
`runsOn: cloud-run`, or when [the rules](platforms.md#what-the-customer-writes)
choose it. The chart is the same one a cluster runs: Differently renders it
with the stack's values and translates what it renders
(`internal/platform/cloudrun`).
[Deploy with no cluster](without-a-cluster.md#on-google-cloud-cloud-run) is
the short path; this section has the rest.

```yaml
targets:
  prod: {cloud: gcp, account: acme-prod, location: us-central1}
stacks:
  notes:
    target: prod
    runsOn: cloud-run
    release: oci://ghcr.io/acme/charts/notes
    version: 1.4.2
    inputs: {address: notes.acme.com}
    storage: {backupDays: 14}
```

What each rendered object becomes:

| In the chart | On Cloud Run |
|---|---|
| Deployment | A Cloud Run service running as the stack's identity, with Direct VPC egress into the target's subnet for all its traffic: the subnetwork `differently cloud apply` recorded for the target, with or without a cluster ([the network](platforms.md#the-network)). A target without a cluster that it has not applied has none, and the stack is refused until it does. One an Ingress reaches takes requests from the stack's load balancer only; every other takes internal requests only. Neither checks a token: the stack's services call each other as they do in a cluster. |
| `replicas`, a HorizontalPodAutoscaler | Minimum and maximum instances: the replicas, or the autoscaler's minimum and maximum. Cloud Run scales on requests and on CPU near 60%, which no setting changes, so diff notes another CPU target. |
| A value that names a Service | The Cloud Run service's address, `https://NAME-PROJECTNUMBER.REGION.run.app`. |
| The Ingresses | One external Application Load Balancer: one URL map routing every host through a serverless network endpoint group per service, and one Google-managed certificate for every host. A wildcard host, a route with no host and more than 100 hosts are refused. |
| The migration Job | A Cloud Run job that `apply` runs and waits for, never tried again by itself. |
| A CronJob | A Cloud Run job that Cloud Scheduler starts, in the CronJob's `timeZone` (UTC when it gives none), as the stack's identity. A suspended one (`suspend: true`) keeps its scheduler job, paused. |
| Each key of each Secret | A Secret Manager secret, `STACK-SECRET-KEY`. OpenTofu creates it with no version; `apply` writes the value with `gcloud secrets versions add --data-file`, from a file only you can read, so no value is in the state, an argument or the output. Services and jobs read the version written, never `latest`, so a changed value alone makes a new revision that reads it. A key no container reads any more, and every key of a Secret the description no longer has, keeps its secret: only a key Differently wrote and the description stopped listing goes, after the rollout, for good ([a key the chart no longer reads](#a-key-the-chart-no-longer-reads)). |
| An image not on Artifact Registry or Docker Hub | Pulled through an Artifact Registry remote repository in front of its registry, which signs in with the stack's `registry` password, kept as a secret. |
| A claim one pod writes | A Filestore basic HDD share over NFS (1 TiB at the least), backed up daily by Backup and DR and kept `storage.backupDays` days. Never a Cloud Storage bucket: it has no file locks, so nothing like SQLite may keep its files there. A claim larger than 63.9 TiB is refused. |
| A ReadWriteMany claim several pods share | A Cloud Storage bucket, mounted with Cloud Storage FUSE. |
| CPU and memory | The chart's limits, or its requests without them, rounded up to a pair Cloud Run takes (at least 512 MiB; 1, 2, 4, 6 or 8 CPU). More than 8 CPU or 32 GiB is refused. |
| A Secret key mounted as a file, such as a need's certificate authority | A secret volume: the key's secret, at the version written, mounted in the file's directory. That directory holds the file alone, so what the image has there is hidden. A Secret mounted whole, two files in one directory and a file in `/dev`, `/proc` or `/sys` are refused. |
| Every image | Its digest, as the registry gave it when the stack was read ([images by digest](#images-by-digest)): never a tag. |
| Readiness, startup and liveness probes | Startup and liveness probes. A readiness probe is the startup probe when the chart gives none, with four minutes to pass. An exec probe, and a TCP liveness probe, become notes; an HTTPS probe is refused, because Cloud Run sends plain HTTP to a container. |

`diff` shows what the chart changes, as on a cluster, then what OpenTofu or
Terraform would create, change or destroy in the project. `apply` then:

1. takes a snapshot of each managed database, applies the needs, which make
   the stack identity every service and job runs as even with no managed
   need, and writes the stack's Secret data, as on a cluster;
2. turns on the APIs the stack uses, applies the secrets, writes each
   secret's value as a new version when it changed, then applies everything
   but the services: the jobs and schedules on the new version, the
   storage, the remote repositories and the load balancer;
3. runs the migration job and waits for it. When it fails, the services were
   not changed and the old version still serves; the error names the
   command that shows its log;
4. applies the services, which make a revision on the new version and move
   all traffic to it once it is ready, and records the values;
5. prints the DNS record each host needs, and records the hosts and the
   load balancer's address for a DNS entry that names the stack: the
   certificate is issued once they point at that address. `apply` does not
   wait for it;
6. deletes a managed bucket's old access keys, now that every service runs on
   a revision that reads the new one. A rollout that failed deletes none.

The old revision serves until the new one is ready, so a rollout on Cloud
Run needs no [downtime](#downtime) of its own; a migration that is not
rolling and a move from another platform still do.

The state is in the target's bucket, under `stacks/STACK/cloud-run`, with a
record of the values the release was given, the keys generated in each
Secret and the secret versions the services read. Nothing in it is a
secret's value.

What is installed is what the serving revisions say: each carries the
chart, its version and its source as annotations. Health is each service's
Ready condition. A rollback sends each service's traffic back to the revision
it served before the last update; the jobs keep the new version until the
next apply. [`differently remove`](#remove-a-stack) takes away what the
stack made to run on Cloud Run, deletes its secrets and destroys its needs.
Its Filestore shares and buckets, and their backups, leave the state and
stay in the project.

What Cloud Run does not take:

- `egress` keeps a stack on a cluster; with `runsOn: cloud-run` it is
  refused. `updates.auto` with the default `runner: cluster` is refused on
  Cloud Run, as on every container service; a version range runs there,
  and a person or `updates.runner: external`
  [updates it](platforms.md#updates).
- A `container` need: give it `provider: managed`, or `existing:`.
- A ConfigMap mounted as files.

Checked without Google Cloud: the recipes of `examples/stacks/notes`,
`test/stacks/hello` and `test/stacks/platforms` are golden files that
`make infra-validate` validates with OpenTofu and Terraform, and tests with a
fake `gcloud` and OpenTofu prove the order above, a failed migration leaving
the old revision serving, values written from files, images deployed by
digest, health, rollback and remove. OpenWork's chart, at 0.18.76, the
release the example pins, translates with every part but the runner's: its
services, its trust bundle as a secret volume and its hosts on one load
balancer. A stack with the runner part, or with Workbot or its computers,
which need it, is refused on Cloud Run: the runner's Deployment says
`strategy: Recreate` and keeps its conversations on a volume
([what a chart may contain](platforms.md#what-a-chart-may-contain)).
`TestOpenWorkPublishedChart` pulls the published release and pins both;
the chart needs a sign-in to GHCR, so the test skips where it cannot pull
it. No Google Cloud project was used: nothing here was applied to one.

## On Amazon ECS

> Built, turned on and tested against fakes. Nothing here has run on an
> AWS account. [Where a stack runs](platforms.md#settled-by-ecs) has the
> design and what building it settled.

A stack on an AWS target can run on ECS on Fargate instead of a cluster,
from the same chart. [Deploy with no cluster](without-a-cluster.md#on-aws-ecs-on-fargate)
is the short path; this section has the rest:

```yaml
targets:
  aws-prod:
    cloud: aws
    account: "123456789012"
    location: eu-west-1
    network:                     # optional: Differently's network otherwise
      vpc: vpc-0123456789abcdef0
      privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2]
      publicSubnets: [subnet-0ccccccccccccccc3, subnet-0ddddddddddddddd4]
    existing:                    # optional: an ECS cluster and HTTPS listener you run
      ecsCluster: acme-prod
      listener: arn:aws:elasticloadbalancing:eu-west-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2
      listenerPriorities: 1000-1099

stacks:
  notes:
    release: oci://registry.example.com/charts/notes
    version: 1.4.2
    target: aws-prod
    runsOn: ecs                  # left out, rule 4 chooses ECS on a target with no cluster
    profile: small
    inputs: {address: notes.acme.com}
    needs:
      database: {existing: env:NOTES_DATABASE_URL}
    storage: {backupDays: 14}    # only for a chart with a volume; 0 for no backups
```

You need `aws` signed in to the target's account and `tofu` or `terraform`
installed; `helm` renders the chart, and no `kubectl` is needed.

```text
$ differently diff
+ stack/notes
    runs on: ecs (runsOn)
    chart oci://registry.example.com/charts/notes 1.4.2 on target aws-prod (ECS cluster acme-aws-prod in eu-west-1), namespace notes
    …
    ECS cluster acme-aws-prod: (none) → created, for the target's stacks
    host notes.acme.com: a certificate is requested from ACM, issued once its DNS record is in place
    ECS service acme-aws-prod-notes-web: 0.25 vCPU, 512 MiB, 1 task(s)
    migration: a task of 0.25 vCPU and 512 MiB, run once before the services move
    hosts notes.acme.com: on a load balancer of the stack's own
1 to apply.
```

`apply` then, in order:

1. Creates the target's ECS cluster, `INSTALLATION-TARGET`, if it is not
   there yet. A cluster the target names is used as it is.
2. Applies the stack's base: the security group its tasks carry and an ACM
   certificate for each host. Then it makes the stack's own Application
   Load Balancer with no listener, so it answers nothing yet. It prints
   each certificate's DNS validation record and the load balancer's
   address, and waits, up to 40 minutes, until ACM issues each
   certificate. Create both records in your DNS, or, while `apply` waits,
   run `differently cloud dns diff` and `apply` for a DNS entry that names
   the stack: one review writes the validation records and the records to
   the load balancer. On a listener the target names there is no load
   balancer of the stack's own, and the records point at the load balancer
   of that listener.
   The load balancer is billed from then on, also while `apply` waits and
   if the certificate is never issued.
3. Snapshots each managed database before an update, then creates or
   updates the needs: a managed database or cache with a security group of
   the stack's own, the only one it lets in, which every task also
   carries; and the stack identity, the IAM role every task runs as.
4. Registers the new task definitions with every service still on the
   version it runs, and writes the secret's values to Secrets Manager.
5. Runs the migration as a one-off task and waits for it. If it fails,
   nothing moves: every service keeps the version before, and `diff` says
   the last update failed.
6. Moves each service to its new task definition and waits until every one
   is stable, then records the version in the target's state bucket. A
   service that keeps its task definition while the secret's values
   changed is restarted, because a task reads them when it starts. The
   services' configuration adds the HTTPS listener, with each host's
   certificate, and plain HTTP redirected to it, so each host answers only
   now. It prints the load balancer's address again.
7. Deletes a managed bucket's old access keys, now that every service runs
   with the new one. A rollout that failed deletes none.

Images run by the digest `diff` showed, never by tag. The application's
logs are in the CloudWatch log group `/differently/INSTALLATION/TARGET/STACK`,
kept 30 days.

**Going back.** A service whose new version does not become healthy is
stopped by ECS's circuit breaker, which also rolls it back on its own when
the chart has no migration or says its migration can be undone
(`update.migration.reversible: true`). Otherwise ECS stops the new deployment while the tasks of the
version before keep serving, and apply reports it. When `differently
update` watches a new version stop being ready and its migration can be
undone, it puts each service and schedule back on the task definition it
ran before, and its record says the version before is installed again.
That works from any machine that can read the target's state bucket,
because the record there holds the configuration to apply again.

**Removing.** [`differently remove`](#remove-a-stack) takes away the
stack's services, schedules, listeners, roles and Service Connect
namespace, then its load balancer. It deletes the secret with no recovery
window and destroys the needs. The volume with its backups, the logs, the
security group and the certificates stay in their states until
`differently cloud destroy` destroys the target with them. The cluster and
anything the target names stay too. A stack that no
longer has a host, or whose rules move to a listener the target names,
loses its own load balancer the same way, at the end of the `apply` that
took the listeners off it.

**What the chart may hold** is in [where a stack runs](platforms.md#what-a-chart-may-contain),
and `differently chart check` says whether a chart runs on ECS and why
not. One rule is ECS's own: a Job or CronJob that calls one of the chart's
Services by name cannot run there, because a one-off task cannot reach
Service Connect names; give it the application's public address instead.
A helm test hook is not one of them: only `helm test` runs it, on a cluster.

## Remove a stack

`differently remove STACK` takes a stack away in one reviewed step, as
`differently cloud dns apply` writes records:

```bash
differently remove notes
differently remove notes --review VALUE
```

Without `--review` it reads what the stack has on its platform and in its
needs' state, prints what it would delete, what data is lost and what it
keeps, with a review value, and changes nothing. With the value it reads
everything again and runs only a plan with the same value: a stack that
changed since the review gets another value, and the old one approves
nothing. `-o json` prints the same plan and, after a run, what was taken
and removed.

The plan starts with what was read, on `read:` lines (`read` in JSON):
the deployment, on a cluster the stack's namespace, and the stack's needs
and updater identity states in the target's bucket with how many
resources each holds, so a plan that finds nothing still shows that the
managed database and cache were checked. These are read before the
chart. On a cluster, a stack with no release, no namespace and nothing in
its states has nothing left: the plan says so and the chart is not
pulled, so a registry sign-in that is no longer set stops nothing. When
something is left, the chart is read at the version that is installed,
which says what the stack made, whatever version or range the file asks
for now; the file's version, or the newest its range allows, only when
nothing is installed. Off a cluster the chart is always read, since only
it names the Secrets the platform keeps.

On a target's cluster it first checks that the kubectl context points at
the cluster the cloud describes for the target, its server being the
cluster's endpoint: EKS and AKS contexts carry only the cluster's and the
target's names, which another setup in another account can share. A
context that points elsewhere is refused before anything on it is read,
and `differently cloud connect --target TARGET` connects it. In order, it:

1. takes a snapshot of each managed database whose cloud keeps one once
   the database is deleted, as `differently update` does before a
   migration, and prints how to restore it then. When a snapshot fails,
   nothing is deleted. RDS keeps a manual snapshot as it is. Cloud SQL
   deletes an instance's backups with it, so remove first sets the
   instance to keep them (`gcloud sql instances patch NAME
   --retain-backups-on-delete`), which keeps its automated backups for
   their days too. Azure deletes a flexible server's backups with the
   server and offers no way to keep one, so there no snapshot is taken and
   the plan says that everything in the database is lost: dump it first
   if it is wanted;
2. with `--no-final-backup`, turns off the final backup Cloud SQL takes
   of an instance it deletes (`gcloud sql instances patch NAME
   --no-final-backup`). These changes are made before anything is
   deleted, and the plan lists them on `~` lines;
3. on a cluster, removes the updater's CronJob, so it does not deploy the
   stack again, with its Role, ClusterRole and their bindings;
4. takes the deployment away: `helm uninstall` on a cluster, with each
   volume of the release's claims set to `Retain` first, or the platform's
   own removal on ECS, Cloud Run or Container Apps;
5. on a cluster, deletes each need that runs as a container beside the
   stack (the `evaluation` profile's MySQL, Redis or object storage) with
   its password and its disk;
6. destroys the managed needs and the stack identity, everything in the
   stack's needs state, with the installed OpenTofu or Terraform. After a
   change in step 1 or 2 it plans the destroy again and goes on only if it
   is the one reviewed;
7. deletes the stack's Secrets, keys an older chart left included: on a
   cluster the Secrets and the update record, on ECS the Secrets Manager
   secret with no recovery window, on Cloud Run every Secret Manager
   secret that carries the stack's labels, on Container Apps the key
   vault, deleted and purged. They go after the needs, so a database a
   failed destroy leaves still has the keys it was written with;
8. removes the updater's identity.

The review value covers each resource the tool destroys by its address,
though the plan names it by its kind and name.

When Kubernetes refuses the kubectl context, the error says which role
lifts it, as `differently apply` does: removing writes, so in the stack's
namespace that is the built-in edit role, with the command a cluster admin
runs. The updater's Role, ClusterRole and their bindings give it rights,
so only someone who holds them may delete them: a cluster admin removes
such a stack once.

When a step fails it stops, says what was done before it, and the next
`differently remove` plans only what is left. Two failures say what to run,
filled in:

- the cloud says something the state holds is gone (a 404), as a Cloud
  SQL user and database are once a run that stopped half way deleted their
  instance: `tofu -chdir=DIR state rm ADDRESS...` with the addresses from
  the tool's error, then `differently remove` again. Each of the tool's
  errors is read on its own: a resource that failed for another reason,
  such as a 403, is never named, since forgetting it would leave it
  running, and billed, with nothing that knows of it;
- the tool could not save the state, as when a sign-in expires half way:
  it kept the state in `errored.tfstate`, and may have left the state
  locked. The error gives `tofu -chdir=DIR force-unlock ID` when it did,
  then `tofu -chdir=DIR state push errored.tfstate`, to run before
  anything else. `differently apply` and `differently cloud apply` say the
  same.

It refuses, and deletes nothing, while the needs' state says a managed
need has deletion protection on, as the `small` and `production` profiles
set it: it names the need and says to set `deletionProtection: false`
under `stacks.STACK.needs.ROLE`, apply, then remove again. A need written
`existing:` is never deleted. The plan says what is lost: what a database
gets after its snapshot, everything in a need with no snapshot, and the
keys Differently generated, without which data the application sealed
with them cannot be read, even from a snapshot. It keeps:

- the final backup Cloud SQL takes of an instance it deletes, under the
  `small` and `production` profiles: kept 30 days and billed until it
  expires. The plan says so on a `kept:` line; `--no-final-backup` turns
  it off before the destroy instead, and the plan then lists it as data
  lost. Turning it off is a patch, because Cloud SQL refuses a delete that
  asks for no final backup while the instance has one configured;
- the final snapshot RDS takes of a database it deletes, under the
  `small` and `production` profiles: kept and billed until you delete it.
  The plan names it on a `kept:` line, with the command that deletes it;

- on a cluster, the volumes of the release's claims, set to `Retain`, and
  the namespace, when it is there. `differently cloud destroy` deletes
  them, and their disks, before the cluster;
- on a container service, the stack's volume or share, their backups and
  its logs. On ECS `differently cloud destroy` destroys them with the
  target; on Cloud Run and Container Apps they leave the state, so delete
  them in the cloud's console;
- the snapshots it took, billed until you delete them.

A DNS entry that names the stack keeps pointing at the address the stack
had: the plan says so on a `dns:` line ([when a stack is taken
down](../guides/dns.md#when-a-stack-moves-or-is-taken-down)). `remove`
does not change the setup file: take `stacks.STACK` out of it, or the next
`differently apply` deploys the stack again. To take the target down too,
run [`differently cloud destroy`](../guides/infrastructure-file.md#destroy-a-target)
once no stack is left on it.

## What is not built

| Not built | What happens today |
|---|---|
| A second stack with a managed MySQL in one Azure resource group, on a cluster Differently did not create | The zone comes from a cluster `differently cloud apply` created. On another cluster each stack creates the private DNS zone itself, and a resource group holds one, so the second `apply` fails at the zone. |
| A managed bucket on Azure from a bootstrap's runner | Refused: the runner may assign only Key Vault Secrets User, and the bucket gives the stack identity Storage Blob Data Contributor. Apply it as a person. |
| A managed bucket created on a real account | The AWS, Google Cloud and Azure recipes are tested against fakes and their files pass `validate`; none has created a bucket. Azure's S3 gateway runs against Azurite, and its sign-in as the stack identity has not run on Azure. |
| The stack identity without a cluster, in a real account | Built: made for a stack on ECS, Cloud Run or Container Apps, with the platform's trust and its output. ECS names it as every task definition's task role, Cloud Run as every service's and job's service account, and Container Apps attaches it to every app and job. Tested against fakes; nothing has run on a cloud. |
| Installing a runtime for an application's sandboxes | A stack with a `sandboxes` need on an installation with no pool is refused, with the command to run. |
| Templates declared by the chart | The description cannot say which templates the application uses, their images or where each was verified to run. The person installing names one existing template. |
| Rotating an application's key on a schedule | The key has no expiry. Revoke it on the server and apply: a new one is made. |
| A snapshot of a database you run or a container | None is taken. |
| A stack on ECS in a real account | Built and tested against a fake AWS CLI and OpenTofu; its files pass `validate` with OpenTofu and Terraform. Nothing has run on AWS. |
| A stack on Cloud Run in a real project | Built and tested against a fake `gcloud` and OpenTofu; its files pass `validate` with OpenTofu and Terraform. Nothing has run on Google Cloud. |
| A stack on Container Apps on a real subscription | Built and tested against a fake `az` and `tofu` with the real Helm; its files pass `validate`. Nothing has run on Azure. |
| Rolling a stack on a container service back outside an update | Each platform can, but only an update that does not stay healthy calls the rollback. |
| Deleting the volumes `differently remove` keeps | On a cluster the volumes of the release's claims stay, set to `Retain`, with the namespace, until `differently cloud destroy` deletes them before the cluster. On ECS the volume, its backups and the logs stay in the stack's state until `differently cloud destroy`; on Cloud Run and Container Apps they leave the state and stay in the account. No command deletes them alone. |
| `differently remove` on a real cluster or account | Tested against a fake cluster with the real Helm, a fake tool and fake cloud CLIs only. Its steps follow the GCP teardown done by hand on 2026-12-10 (the final backup patch, the `state rm` after a 404, the lock and `errored.tfstate`), but `remove` itself has not run on a cloud, and neither has `--retain-backups-on-delete` or a restore from a backup kept that way. |
| A snapshot of a managed database on Azure before `differently remove` | None is taken: Azure deletes a flexible server's backups with the server. Dump the data yourself first; the plan says it is lost. |
| A change to a target's shared pieces, shown for a stack already installed | For a stack already installed on ECS or Container Apps, `differently diff` does not show a change to the target's shared pieces (the ECS cluster and listener, the Container Apps environment): they are shown at the first install. |
| Naming the parts that keep a chart off a platform | `differently chart check` names each object a platform cannot run, not the part that renders it. A stack is judged with its own parts, so `diff` on the stack says whether it runs there ([what a chart may contain](platforms.md#what-a-chart-may-contain)). |
| A credential stored in Differently (`secret:NAME`) for `existing:` and `secrets:` | Refused: the CLI cannot read a stored value back. Use `env:` or `file:`. |
| A second Ingress of the application's own, outside a part | The description names one `ingress` block for the application and one for each part. A chart that renders two Ingresses from different chart values whatever parts are on can describe only one; `differently chart check` refuses the other, which takes no block's class. |
| Images in more than one private registry | One `registry` sign-in, for one host. |
| A cluster deploying by digest | `diff` shows the digest each tag gives and `apply` checks it again before it changes anything, but Helm deploys the chart as it is and the nodes pull the tag. |
| Accepting downtime in the local console | The console shows it and refuses to apply; `differently apply` from a terminal, or with `--accept-downtime`, takes it. |
| A registry sign-in stored in Differently (`secret:NAME`), or one the cloud gives the nodes (ECR, Artifact Registry, ACR) | `env:` or `file:` only. A cloud's own registry needs no `registry` entry when the nodes may already pull from it. |
| External Secrets Operator instead of a Secret written by `apply` | Not offered. |
| `differently diff --offline` | Checks the entry's shape only. |
| In the local console's application editor | Removing a stack, `values`, `files`, `namespace`, `ingress` and a kubectl `context` are edited in the file. The page shows no status of a deployed stack beyond what Review prints, and its Apply runs one stack, not the whole file. |
| An Azure MySQL server in a delegated subnet, on a real subscription | Built: when the target names `network.mysqlSubnet`, a subnet delegated to `Microsoft.DBforMySQL/flexibleServers`, the server goes in it, with a private DNS zone of its own; without it the server has a private endpoint ([an existing network](../guides/infrastructure-file.md#an-existing-network)). Tested against fakes; not run on Azure. |
| Deleting a managed database or cache | Never done. A managed need that leaves the file blocks the stack until you put it back or delete it yourself, after lifting its protection against deletion. The note that it exists is kept on the machine that ran `apply`; from another machine, a need removed from the file is not noticed. |

## How it was checked

`make stacks-check` creates a kind cluster, starts a control plane, and runs
`differently diff` and `apply` on the chart in `test/stacks/hello`: nginx as
the service and a migration that connects to the MySQL it is given. It
checks the first install, a second apply that changes nothing, a changed
value, an update that records its migration, a migration that fails with
both old pods still ready, an update the chart refuses, a second stack
on a database that already exists, whose password appears in no output and
no Helm value, a generated key that is replaced and one that must never be,
and a cache in a container that refuses a client without its password. Last,
it turns on the chart's `worker` part, which has a
`sandboxes` need and a Secret of its own: it checks that the key is in that
Secret and in no output or Helm value, that the worker's pod reads it, that
the key starts a sandbox in the application's project on the control
plane's development pool (`differently run`, from the machine running the
check, with the key read back from the cluster) and is refused by the admin
API, that applying again keeps the same key, and that turning the part off
revokes it. The worker is nginx: no pod calls Differently in this check. CI
runs it each night on `pre-release` and when a maintainer starts it.

[Verifying stacks on real accounts](verification.md) is the order to prove
private pod image pulls, cloud disks, public certificates, managed databases
and password rotation on a cloud account. Those checks remain open.

To run it on a cluster you have:

```bash
KUBE_CONTEXT=my-context make stacks-check
```

It creates the namespace `stackcheck` and deletes it at the end.

Two runs on one machine need a port and a cluster name each:
`PORT=18940 CLUSTER=stacks-check-2 make stacks-check`. The check stops when
another server already answers on its port.

## Control outbound traffic from application pods

Set `egress` on a stack in `differently.yaml` to manage a Kubernetes NetworkPolicy. Use `scope: pods` with labels from the application's pod template. In a dedicated application namespace, `scope: namespace` selects every pod, including migration jobs and in-cluster databases. This example lets the selected pods query cluster DNS and reach an HTTPS endpoint.

```yaml
egress:
  scope: pods
  podLabels: {app.kubernetes.io/component: web}
  allow:
    - {namespace: kube-system, podLabels: {k8s-app: kube-dns}, protocol: UDP, port: 53}
    - {namespace: kube-system, podLabels: {k8s-app: kube-dns}, protocol: TCP, port: 53}
    - {cidr: 192.0.2.24/32, port: 443}
```

Replace the example IP and selectors with the application's actual destinations and labels. An external IPv4 or IPv6 prefix permits that address range. A namespace rule permits pods in that namespace and can narrow the destination with `podLabels`. An empty `allow: []` grants no outbound connections through this policy. Include required database, cache, sandbox API and DNS destinations explicitly.

`differently diff -f differently.yaml` shows the scope and proposed destinations. `differently apply -f differently.yaml` creates the policy before starting the application, or updates it at the reviewed Kubernetes resource version. Changing only egress leaves the Helm release at its current revision. Removing the field from the file leaves the last installed policy in place. To retire it, remove the field and explicitly delete the `differently-egress` NetworkPolicy in that namespace after reviewing the effect.

Kubernetes NetworkPolicies require a network plugin that enforces them. Other policies selecting the same pods may allow additional destinations. The API accepting an object establishes that it was installed. Verify traffic from a selected application pod to an allowed and a denied endpoint on the target cluster. Domain-name rules, NAT addresses, and cloud firewall rules belong to the cluster or provider. [Kubernetes NetworkPolicy behavior](https://kubernetes.io/docs/concepts/services-networking/network-policies/)
