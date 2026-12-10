# OpenWork from its own chart

For the published OpenWork EE **0.18.75**, use the [local Den walkthrough and acceptance results](install/local/README.md). It deploys MySQL, migrates the database, and starts Den Web and API with `differently apply`. First-administrator setup and sign-in ran on a disposable Kubernetes cluster.

## Compatibility of the full-stack example

[differently.yaml](differently.yaml) deploys openwork-ee **0.18.79**. From that release the published chart carries its own description, `stack.yaml` beside its `Chart.yaml`. That description takes mail as one URL (`EMAIL_URL`) and names OpenWork's signed update feed and its key. A stack that names no `description` uses the chart's own, as the [accept, adjust and replace](#three-levels) levels do.

The [description in this folder](stack.yaml) differs from 0.18.79's in four places:

- The `workbot` part's `ingress` block, which sets Workbot's own Ingress. The chart's description doesn't name it yet, so the full example keeps `description: ./stack.yaml` for its `workbot` part. Without that part, leave `description` out.
- `firstRun`, the steps `apply` and `status` show once OpenWork is installed: open administrator setup, and the command that reads the bootstrap code ([#432](https://github.com/different-ai/differently/pull/432)).
- `customCa.enabled`, which is on only when the database or the cache is managed, the only case where the certificate bundle holds authorities. 0.18.79's turns it on always, which mounts an empty bundle when both are containers or ones you already run ([#435](https://github.com/different-ai/differently/pull/435)).
- The `update.from` floor: the published chart says `>=0.18.76`, which OpenWork's packaging writes, and this copy keeps `>=0.1.0` so it can be checked against a checkout of the chart (version 0.2.0).

The accept, adjust and replace levels use the chart's own description, so they get neither `firstRun` nor the conditional `customCa.enabled` until OpenWork's chart carries them.

Two more version limits:

- **Mail.** 0.18.78 and older read SMTP_HOST, SMTP_PORT, SMTP_USER, SMTP_SECURE and SMTP_PASS, which this description no longer writes. A stack moving from them gives `EMAIL_URL` (`smtp://user:password@host:587`) instead, then crosses with `differently update`. `diff` and `apply` refuse the installed version once the file asks for what only the new one reads.
- **Workbot's computers.** The `computers` part needs 0.18.76 or later: chart 0.18.75 rejects `config.features.workbotDifferently` during Helm schema validation and has no `headlessRunner.differently` settings. For 0.18.75, use the release-specific walkthrough above.

The full example pins `0.18.79` and shows automatic updates as a comment. `updates.auto` refuses an exact version, and the repository's platform tests pull the chart at the version named there, so a range would test whatever 0.18 release is newest. In your own file, write `version: ^0.18.79` and `updates: {auto: true}`. Every OpenWork update so far needs downtime (`update.migration.rolling: false`), so the updater leaves each one for a person, who takes it with `differently update --accept-downtime` ([automatic updates](../../../docs/stacks/updates.md)).

## The development configuration in one file

[differently.yaml](differently.yaml) is everything a company writes.
OpenWork uses Differently both ways, and the file says both:

| Section | What it sets up | Today |
|---|---|---|
| `targets` | The cloud account and region. | Works. |
| `pools`, `policy` | Where Workbot's computers may run: a private OpenSandbox runtime, with Daytona and Freestyle taking work only when it is full. | Works ([guide](../../../docs/guides/openwork.md)). |
| `templates` | `workbot-computer`: one name, with each pool's copy of the image. | Works. |
| `organizations` | OpenWork as an organization and Workbot as its project, with the pools it may use. | Works. |
| `stacks.openwork` | OpenWork from its chart: Helm, the Secret, the migration before each update, and Cloud SQL for MySQL created with Terraform, with a snapshot before each update. | Built. Run with OpenWork 0.18.76 on Google Cloud on 2026-12-04 ([the run](../../../docs/stacks/verification.md#run-on-google-cloud-december-4-2026)) and with 0.18.79 on 2026-12-09 (Los Angeles) ([the run](../../../docs/stacks/verification.md#run-on-google-cloud-december-9-2026)): a GKE cluster, Cloud SQL for MySQL and Memorystore for Valkey. On 2026-12-09, an install of 0.18.78 also updated to 0.18.79 through OpenWork's signed feed. Not run on AWS or Azure, and no update with its snapshot has run on a real account. |
| `stacks.openwork.parts`, `needs.sandboxes` | The runner, Workbot and Workbot's computers, each with a Secret of its own; the runner's project and key on this installation, written into the Secret it reads the key from. | Built. The description passes the check against the real chart with these parts on. The project and key were tested against an in-process control plane and a fake cluster, and on a real cluster with a test chart. In the run of 2026-12-04, `apply` made the project and its key and wrote it into `openwork-computers`, and from the runner's pod that key created a sandbox from `workbot-computer` ([the run](../../../docs/stacks/verification.md#run-on-google-cloud-december-4-2026)). A Workbot conversation that gets its computer this way is not recorded. |

With a matching OpenWork build, the `small` profile on Google Cloud plans a managed Cloud SQL database. The local walkthrough uses the `evaluation` profile and a MySQL container.

Where the stack runs follows [the placement rules](../../../docs/stacks/platforms.md#what-the-customer-writes). As written, the file gives `gcp-prod` no kubectl context and no `runtime.opensandbox`, and it turns on the `runner` part, which runs on a cluster or on ECS and not on Cloud Run or Container Apps: the runner's Deployment says `strategy: Recreate` and keeps its conversations on a volume, and those two start a new revision beside the old one. So the stack runs on a cluster, as in the run of 2026-12-04, and `differently cloud apply` gives `gcp-prod` one for it. On ECS the runner is kept, and every change to the stack is then downtime a person accepts. Without `runner`, and `workbot` and `computers`, which need it, the same file runs on Cloud Run when the project has no cluster. Write `runsOn: cluster` in the stack to say so yourself. OpenWork on Cloud Run has not been deployed: a test translates the published chart for Cloud Run, with every part but those three, where Helm is signed in to its registry, and nothing has run in a project.

## Who writes what

| | Who writes it | What it is |
|---|---|---|
| The chart | OpenWork | Ordinary Helm: `packaging/helm/openwork-ee` in `different-ai/openwork`. It says nothing about Differently. |
| [stack.yaml](stack.yaml) | OpenWork | The description that would sit beside the chart's `Chart.yaml`: MySQL 8.4 and an optional Redis, which Secret keys the chart reads and where each comes from, the two things only the customer knows, and what an update involves. |
| [install/](install/) | The customer | A `stacks` entry in their own `differently.yaml`. |

## Three levels

The `stacks` entry alone, said with as much or as little as a company
wants. The local console's Stacks page shows the same three levels, with
the first one filled in from [stack.yaml](stack.yaml). Accept is built. Adjust and replace also name stored
credentials (`secret:`), which `apply` cannot read yet: it takes `env:` and
`file:` today.

| Level | File | What the company says |
|---|---|---|
| Accept | [install/accept](install/accept/differently.yaml) | The chart and its version, the target, a size, an address and the first administrator's email. Six lines. The `small` profile on Google Cloud means Cloud SQL for MySQL. |
| Adjust | [install/adjust](install/adjust/differently.yaml) | The same, with the model gateway turned on, a larger database with 30 days of backups, one chart value and the mail service as one URL. Moving to AWS changed `target` and nothing else. |
| Replace | [install/replace](install/replace/differently.yaml) | A database the company already runs, given as a reference; Redis as a container; and the company's own [Helm values file](install/replace/openwork.values.yaml), merged last as `helm --values` does. |

| In a `stacks` entry | Means |
|---|---|
| `release`, `version` | The chart and the chart version. |
| `target` | Where it runs: one of the setup file's targets. |
| `profile` | `evaluation`, `small` or `production`. |
| `parts` | The optional pieces to turn on, from the description's `parts`. |
| `inputs` | The answers the description asks for. |
| `needs.<name>` | Changes to how a need is met: `provider: managed`, `container` or a named recipe; `existing:` with a credential reference to use one you already run; or `size`, `storageGiB`, `backupDays`, `highAvailability`, `deletionProtection`, `maintenanceWindow`. |
| `values` | Chart values by path, as `helm --set` takes them. Never a secret. |
| `secrets` | The Secret keys the description leaves to the customer, each as a credential reference (`secret:NAME`, `env:NAME`, `file:/path`). |
| `files` | Your own Helm values files, merged last. |

## Needs and recipes

The description says *MySQL 8.4*. A **recipe** turns that into something
real on the target, and the profile picks the recipe: `evaluation` runs a
container in the cluster, `small` and `production` use the cloud's own
service. Every cell of the table is built. Cloud SQL for MySQL and
Memorystore for Valkey were created in a real project on 2026-12-04 and
again on 2026-12-09; the others are tested against a fake of the Terraform
tool, with their rendered files validated.

| Need | Google Cloud | AWS | Azure | In the cluster |
|---|---|---|---|---|
| `mysql` 8.4 | Cloud SQL for MySQL | Amazon RDS for MySQL | Azure Database for MySQL Flexible Server | A MySQL container, `evaluation` only |
| `redis` | Memorystore for Valkey | ElastiCache for Valkey | Azure Managed Redis | A Redis container, any profile |

Whichever recipe runs, it hands the chart the same thing: a connection,
written into the Secret under the key the description names
(`DATABASE_URL: {need: database}`).

## What does the work

Each job goes to the tool that already does it. Differently passes through
and does not model the application again.

| Job | Done by |
|---|---|
| Run and update the containers | Helm, with OpenWork's chart |
| Create the database and the cache on a cloud | Terraform, from files Differently generates for the recipe |
| Put secrets in the cluster | `differently apply` writes the chart's Kubernetes Secrets, one for each the description names; External Secrets Operator instead, when a target asks for it (not built) |
| Give the runner its project and key | Differently's own admin API, from `differently apply` |
| Decide what goes where, show the changes | Differently |
| Snapshot before an update | Differently, with the cloud's CLI |

## What the check found in OpenWork's chart

Run on 2026-12-02 with Helm 4.2.3 against `packaging/helm/openwork-ee`,
chart 0.2.0, at commit `cf47f55` of `different-ai/openwork`:

```bash
differently chart check PATH/TO/openwork/packaging/helm/openwork-ee \
  --description examples/stacks/openwork/stack.yaml
```

```text
openwork-ee 0.2.0 (application 0.1.0)
Described by examples/stacks/openwork/stack.yaml
Rendered with profile evaluation; profile evaluation and parts computers, gateway, mail, runner, workbot; profile production; profile production and parts computers, gateway, mail, runner, workbot; profile small; profile small and parts computers, gateway, mail, runner, workbot

1  Secrets come from an existing Secret              met: 19 keys read from 4 Secrets, each named in a chart value
     note: some keys reach a pod only through envFrom, which gives it the whole Secret: the check sees that the pod is given the key, not that the application reads it
2  A bundled database or cache can be switched off   met: the chart bundles none: every need is given as a connection
3  The migration runs before the upgrade             met: Job openwork-migrate (pre-install, pre-upgrade)
4  Every service has a health check                  met: 5 containers in 5 services
5  Images are pinned                                 met: 5 images, 0 by digest
     note: 5 images are fixed by tag only (ghcr.io/different-ai/openwork-den-api:0.1.0, ghcr.io/different-ai/openwork-den-web:0.1.0, ghcr.io/different-ai/openwork-headless-runner:0.1.0, ghcr.io/different-ai/openwork-inference:0.1.0, ghcr.io/different-ai/openwork-workbot:0.1.0); a registry lets a tag be moved to other code, a digest cannot
6  The description file says the rest                met: 3 needs, 2 inputs, 3 profiles, 5 parts
     note: parts.computers.values.config.features.workbotDifferently is not in the chart's values.yaml; Helm ignores a misspelt path silently
     note: parts.gateway.values.config.internal.gatewayProxyBaseUrl is not in the chart's values.yaml; Helm ignores a misspelt path silently
     note: parts.gateway.values.gateway.admin.enabled is not in the chart's values.yaml; Helm ignores a misspelt path silently
     note: parts.gateway.values.gateway.enabled is not in the chart's values.yaml; Helm ignores a misspelt path silently
     note: parts.gateway.values.gateway.webhook.enabled is not in the chart's values.yaml; Helm ignores a misspelt path silently
     note: parts.runner.values.headlessRunner.enabled is not in the chart's values.yaml; Helm ignores a misspelt path silently
     note: parts.runner.values.headlessRunner.persistence.enabled is not in the chart's values.yaml; Helm ignores a misspelt path silently
     note: parts.workbot.values.workbot.enabled is not in the chart's values.yaml; Helm ignores a misspelt path silently

The chart meets the contract.
```

Run again on 2026-12-09 against the chart on OpenWork's `dev` branch at
`3b12c56`, with Workbot's Ingress turned on, the chart still meets all six
items. Item 6 adds one note, that `parts.workbot.values.workbot.ingress.enabled`
is not in the chart's values.yaml (the chart fills in Workbot's settings in
its templates), and ECS no longer notes that no Ingress reaches Workbot.

Run on 2026-12-09 against the published chart **0.18.79**, the chart meets
all six items both with this folder's description and with the chart's own:
16 keys read from 4 Secrets, 5 containers in 5 services, 3 needs, 2 inputs,
3 profiles and 5 parts. With this folder's description, item 6 has the same
notes on `gateway.*`, `headlessRunner.*` and `workbot.*` paths as above, and
nothing new.

Before 0.18.79 the published chart carried no description. Without one,
items 1 and 2 cannot be checked and item 6 is not met.

### What Differently would do with it

`differently diff` on the same checkout of the chart, with this folder's
description, the `evaluation` profile and a real (empty) cluster. Run on
2026-12-02; it only reads.

```text
+ stack/openwork
    chart PATH/TO/openwork/packaging/helm/openwork-ee 0.2.0 on kubectl context kind-dly-ow, namespace openwork
    profile evaluation
    cache: not used
    database: mysql 8.4 in a container in the cluster, for trying the application out: one pod, no backups
    Secret openwork: 7 keys (4 generated once and kept, 1 from a need's connection, 2 left empty)
    values.config.public.apiOrigin = https://api.openwork.acme.com
    values.config.public.authCallbackUrl = https://openwork.acme.com
    values.config.public.bootstrapAdminEmails = it@acme.com
    values.config.public.webOrigin = https://openwork.acme.com
    values.ingress.api.host = api.openwork.acme.com
    values.ingress.enabled = true
    values.ingress.web.host = openwork.acme.com
    values.secret.create = false
    values.secret.existingSecret = openwork
1 to apply.
```

`differently apply` was not run on it: that was before a stack could carry
a `registry` sign-in, and the chart's images are private.

That output is older than the description's `mail` part and its fixed name.
Today the same run shows one key fewer in the Secret (`SMTP_PASS` is written
with the `mail` part only) and two more values, `fullnameOverride` and
`config.tenancy.ownerEmails`. It was not run again.

### The gaps

What stands between this chart and Differently deploying it, most important
first.

1. **OpenWork's description lacks Workbot's Ingress.** Since 0.18.79 the
   published chart carries its own `stack.yaml`
   ([openwork#8079](https://github.com/different-ai/openwork/pull/8079)),
   and [stack.yaml](stack.yaml) here matches it except for the `workbot`
   part's `ingress` block. Until OpenWork adds that block, a stack with the
   `workbot` part names this folder's description.
2. **Nobody has said what a migration does to running code.** The
   description answers `rolling: false` and `reversible: false` because that
   is the careful answer, not because OpenWork said so. The chart's
   `migrations.writersStoppedFor0097` shows at least one migration that
   needs writers stopped first, so `rolling: false` is right for now; a
   rollback plan needs OpenWork's real answer.
3. **The runner, Workbot and Workbot's computers take a second apply.**
   Each reads a Secret of its own, and the description now
   names all four: `secret` (the chart's main one), and under the parts
   `runner`, `workbot` and `computers` the Secrets taken by
   `headlessRunner.secret.existingSecret`, `workbot.secret.existingSecret`
   and `headlessRunner.differently.apiKeySecret`. The check renders the
   chart with all of them and passes, and `apply` deployed them on GKE on
   2026-12-04. The `computers` part has a `sandboxes` need: `differently
   apply` gives the runner a project and a key on the installation that
   deploys it. What a real run takes:
   the runner's model alias and the OpenWork organization's ID exist only
   once OpenWork is running, so the parts are added in a second apply,
   and the runner takes an `https` address for Differently. Workbot's own
   Ingress (`workbot.ingress.*`) is named in the `workbot` part's
   `ingress` block, so `apply` sets its class, issuer and certificate
   Secret (`openwork-workbot-tls`) as it does the application's. The
   check passes with it against the chart on OpenWork's `dev` branch at
   `3b12c56`; no cluster has run it yet.
4. **The chart gives the gateway no public address.** Its Ingress routes the
   web and API hosts only, and its README says to provide the gateway's
   endpoint yourself. The `gateway` part therefore turns the gateway on,
   points Den at its Service inside the cluster
   (`config.internal.gatewayProxyBaseUrl`), turns on its two tokens, and
   tells OpenWork the public address `models.<address>`, and nothing sends
   that address to the gateway. Until the chart has an Ingress for it, route
   it to the Service `openwork-inference`, port 8791, with an Ingress of
   your own, or give the Service a load balancer from a values file.
   Differently sets the values of an Ingress the chart renders and adds
   none of its own: once the chart has an Ingress for the gateway, the
   `gateway` part names its values as the `workbot` part does.
5. **Images are named by tag.** The published chart sets every tag to the
   release version, which meets item 5. A digest would make a moved tag
   impossible.
6. **A changed Secret restarts nothing.** The chart's own README says that
   with `secret.existingSecret` an edited Secret needs a manual
   `kubectl rollout restart`. That is not a fault in the chart, and it means
   Differently has to restart the services itself after it replaces a value
   marked `rotate: restart`.
7. **The check passed on a checkout.** There the chart says version `0.2.0`
   and the application version is the placeholder `0.1.0`; the published
   chart carries OpenWork's release version in both. The checkout is 57
   commits after `0.18.75`, the newest release then, so no published chart
   was exactly what was checked, and none was pulled. On 2026-12-09 the
   published 0.18.79 was checked too (above), and the full-stack example
   pins it.

### What the check could not see

- Most keys reach the pods through `envFrom`, so the check knows the Secret
  is given to them, not which keys OpenWork reads.
- Which versions may update straight to which is OpenWork's to say. The
  published 0.18.79 says `>=0.18.76`; this folder's copy keeps `>=0.1.0`
  for a checkout of the chart.
- Whether MySQL 8.4 on each cloud's service works with OpenWork's
  migrations. The check runs nothing against a database. Since then the
  migrations of 0.18.76 (on 2026-12-04) and 0.18.79 (on 2026-12-09, from an
  empty database: 281 tables) ran on Cloud SQL for MySQL 8.4, and not on
  Amazon RDS or Azure.
- The notes on `gateway.*` and `config.internal.gatewayProxyBaseUrl` are the
  check being careful: the chart reads them from an empty `gateway: {}` map
  and from a key it leaves out of `values.yaml` on purpose. Rendered with
  Helm, the gateway's Service is `openwork-inference`, Den and the gateway
  are given `http://openwork-inference:8791`, and the gateway reads both
  tokens from the Secret. Whether Den reaches the gateway there was not
  run.
- The `mail` part writes `EMAIL_FROM` and `EMAIL_URL`, the two keys
  OpenWork 0.18.79 reads its mail service from. No email was sent.

## What is built and what is left

1. **Built.** `differently apply` deploys a conforming chart with Helm, with
   the database given as `existing` or as a container, the Secret written
   by `apply`, and updates through the migration hook
   ([guide](../../../docs/stacks/deploy.md)).
2. **Built, and run on Google Cloud.** Managed needs through
   Terraform: MySQL and Redis on AWS, Google Cloud and Azure, the plan shown
   in `differently diff`, the outputs written into the Secret, a snapshot
   before each update. Cloud SQL for MySQL and Memorystore for Valkey ran on
   2026-12-04 and 2026-12-09; nothing has run on AWS or Azure, and no
   snapshot before an update has been taken on a real account.
3. **Built, and run once on Google Cloud.** The application's own project
   and key on the installation, handed to the chart. The organization
   itself is the setup file's (`organizations`).
4. **Not built.** External Secrets Operator as a target's choice.
   Removing a stack is built:
   [#436](https://github.com/different-ai/differently/pull/436) added
   `differently remove`, tested against fakes and not yet run on a real
   account.
5. OpenWork ships `stack.yaml` in its chart (since 0.18.79). Left for
   OpenWork: Workbot's `ingress` block in it, and the questions above.
