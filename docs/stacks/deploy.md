# Deploy an application from its chart

| | |
|---|---|
| Status | Built: `differently diff` and `differently apply` deploy a stack from a chart that meets [the chart contract](chart-contract.md), with its database in a container in the cluster or one you already run. Not built: a database created on your cloud, sandboxes for the application, a snapshot before an update, and removing a stack. [The list](#what-is-not-built). |
| Checked on | A real Kubernetes cluster (kind 1.37, Helm 4.2.3) on 2026-12-02 and in CI, with `make stacks-check`: install, repeat, value change, update, a failed migration, a refused update and an existing database. The chart was a test chart of public images. OpenWork's own chart has not been deployed this way: its images are private. No cloud was used. |

A **stack** is an application that runs beside the sandboxes: its services,
its database and its secrets. It arrives as a Helm chart. You add a few
lines to the [setup file](../guides/setup-file.md), and `differently apply`
does the rest in a fixed order.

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
    chart oci://registry.example.com/charts/notes 1.4.2 on kubectl context gke_acme-prod_us-central1_differently, namespace notes
    profile evaluation
    database: mysql 8.4 in a container in the cluster, for trying the application out: one pod, no backups
    Secret notes: 3 keys (2 generated once and kept, 1 from a need's connection)
    values.mysql.enabled = false
    values.publicUrl = https://notes.acme.com
    values.secret.existingSecret = notes
1 to apply.
```

`diff` reads the chart, the cluster and the Secret's key names. It changes
nothing and prints no secret value.

You need `helm` and `kubectl` installed, and kubectl connected to the
cluster. `differently tools` says whether Helm is there and
`differently tools install helm` shows how to install it.

## What apply does

For each stack, in this order:

1. **Checks the chart** against the [contract](chart-contract.md). A chart
   that does not meet it is not deployed, and `diff` lists what is missing.
2. **Checks the update is allowed.** A chart says the oldest version it
   takes updates from (`update.from`). An older installation is refused,
   with the version to go through first.
3. **Creates the namespace**, named after the stack unless you say
   otherwise.
4. **Gives each need a connection.** See [needs](#needs).
5. **Writes one Kubernetes Secret**, named after the stack: values it
   generates, each need's connection, and what you supplied.
6. **Runs `helm upgrade --install --wait`.** The chart's migration runs
   first, as its `pre-upgrade` hook, and the services roll after it.
7. **Restarts the services** if the Secret changed under a running release,
   because pods read a Secret only when they start.

Applying the same file again changes nothing: a generated value is made once
and kept, so the Secret is the same and Helm is not run.

## The entry

| Field | Says |
|---|---|
| `release` | The chart: `oci://…`, or a folder beside the setup file. |
| `version` | The chart version, for an `oci://` chart. A folder's version is its `Chart.yaml`'s. |
| `target` | One of the file's `targets`: the stack runs on that target's cluster. |
| `context` | A kubectl context to use instead of a target's cluster, for a cluster Differently did not create. |
| `namespace` | The Kubernetes namespace. The stack's name when left out. |
| `profile` | `evaluation`, `small` or `production`: the sizes the chart describes. |
| `parts` | The optional parts of the application to turn on. |
| `inputs` | The answers the chart asks for, such as its address. |
| `needs.<name>` | How one need is met. See [needs](#needs). |
| `values` | Chart values by dotted path, on top of the description's. Never a secret: Helm stores chart values where anyone with access to the release can read them. |
| `secrets.<KEY>` | A Secret key the description leaves to you, as a credential reference: `env:NAME` or `file:/path`. |
| `files` | Helm values files, merged last. |
| `description` | A description file for a chart that carries none. |

A stack's name is also the Helm release's name and the Secret's.

## Needs

A need is something the application needs from outside its own containers.
The chart's description lists them; the entry says how each is met.

| How | In the entry | What happens |
|---|---|---|
| A container in the cluster | `provider: container`, or nothing with the `evaluation` profile | Differently runs MySQL 8.4 or Redis 7 in the stack's namespace: one pod, a 10 GiB disk for MySQL, no backups. The password is generated once and kept in the Secret `<stack>-<need>`. Refused for a database outside `evaluation`. |
| One you already run | `existing: env:NAME` | The variable holds the connection as a URL, such as `mysql://user:password@host:3306/name`. Nothing is created. `file:/path` works the same. |
| The cloud's own service | `provider: managed`, or nothing with `small` and `production` | **Not built.** `diff` says so and `apply` refuses. |

The chart's own bundled database is always switched off. If Differently let
the chart run it, the chart would hold the password and Differently could
not write the connection into the Secret.

An optional need, such as a cache, is left out unless the entry names it or
the profile requires it. Its Secret keys are then written empty.

## Updates

Change `version` (or the folder's chart) and apply.

```text
~ stack/notes
    version: 1.4.2 → 1.5.0
    migration: runs to completion before the new version starts; it cannot be undone, so going back means restoring a backup
```

The second line is the chart author's word about its migration, from the
description. **No snapshot is taken yet**, so back the database up yourself
before an update whose migration cannot be undone.

When the migration fails, Helm stops before it changes any service, and the
old version keeps serving. `apply` exits with an error and rolls nothing
back. `diff` then shows it:

```text
~ stack/notes
    last update: to 1.5.0, failed; 1.4.2 is still running
    version: 1.4.2 → 1.5.0
```

Applying again tries again. Putting the old version back in the file and
applying clears the failed update.

## What is not built

| Not built | What happens today |
|---|---|
| A database or cache created on your cloud (`provider: managed`) | `apply` refuses the stack. Use `existing:` with one you created. |
| Sandboxes for the application (a need of type `sandboxes`): its organization, project and key | `apply` refuses the stack. |
| A snapshot before an update | None is taken. |
| Removing a stack | Taking a stack out of the file removes nothing. `helm uninstall` it yourself; the namespace, the Secret and an in-cluster database's disk stay until you delete them. |
| A credential stored in Differently (`secret:NAME`) for `existing:` and `secrets:` | Refused: the CLI cannot read a stored value back. Use `env:` or `file:`. |
| A chart that reads more than one Secret | The description names one. |
| External Secrets Operator instead of a Secret written by `apply` | Not offered. |
| `differently diff --offline` | Checks the entry's shape only. |
| Stacks in the local console | Not shown. |

## How it was checked

`make stacks-check` creates a kind cluster, starts a control plane, and runs
`differently diff` and `apply` on the chart in `test/stacks/hello`: nginx as
the service and a migration that connects to the MySQL it is given. It
checks the first install, a second apply that changes nothing, a changed
value, an update that records its migration, a migration that fails with
both old pods still ready, an update the chart refuses, and a second stack
on a database that already exists, whose password appears in no output and
no Helm value. CI runs it on every pull request.

To run it on a cluster you have:

```bash
KUBE_CONTEXT=my-context make stacks-check
```

It creates the namespaces `stackcheck` and `stackcheck2` and deletes them at
the end.
