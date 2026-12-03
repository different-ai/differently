# OpenWork as a Differently release, written in Compose

**Compose design proposal.** These files illustrate a Compose-based release format. The product CLI now deploys the official OpenWork Den Helm release through the [tested operator walkthrough](../../stacks/openwork/install/local/README.md). The Compose example below was not used for that install.

The application is plain [Compose](https://compose-spec.io/), with nothing
about Differently in it. One more file says where its variables come from.
It is independent of OpenWork's Helm chart, Terraform modules and Deployments
installer.

## Two sides

| Folder | Who writes it | What it holds |
| --- | --- | --- |
| [`release/`](release) | The vendor, once per version. | The application as Compose files, and [`stack.yaml`](release/stack.yaml): the defaults every install starts from. |
| [`install/`](install) | The customer, in their repository. | A `stacks` entry in the `differently.yaml` they already have. |

The customer runs the two commands that exist:

```bash
differently diff     # what would be created, what restarts, what cannot be undone
differently apply    # make it so; prints the first sign-in link when it is healthy
```

On a laptop there is no Differently at all:

```bash
docker compose --env-file .env up -d --wait
```

## The release

```
release/
  compose.yaml              MySQL, the migration, Den API and Den Web
  compose.gateway.yaml      adds the Gateway
  compose.workbot.yaml      adds the runner and Workbot
  compose.cache.yaml        adds Redis
  compose.production.yaml   two copies of the API and web app, with limits
  stack.yaml                profiles, parts, needs, addresses, values, schedules, update rules
```

`compose.yaml` is OpenWork's own evaluation Compose file with two changes: the
public addresses and the database URL are variables, and the first sign-in is
private by default. An optional part is a file, because it changes other
services too: the Gateway file adds the `gateway` service and three variables
on `den`. Compose merges them.

`stack.yaml` is the only file Differently reads that Compose does not. Its
keys are the customer's keys, so it reads as the entry a customer would write
if they wrote all of it.

## Three levels

Defaults are chosen already. A customer writes more only to change more, and
the local console would ask the same three levels of question.

**1. Accept.** The release and its version, where it runs, a size and the
two answers only they have ([`install/accept`](install/accept/differently.yaml)):

```yaml
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/openwork-release
    version: 0.18.46
    target: gcp-prod
    profile: small
    inputs:
      address: openwork.acme.com
      adminEmail: it@acme.com
```

**2. Adjust.** Optional parts, a few named changes to how a need is run, a
plain setting ([`install/adjust`](install/adjust/differently.yaml)):

```yaml
    profile: production
    parts: [gateway, workbot]
    needs:
      database:
        size: large
        backupDays: 30
    values:
      OPENWORK_ORG_NAME: Acme
```

**3. Replace.** A database they already run, another provider, their own
Compose override ([`install/replace`](install/replace/differently.yaml)):

```yaml
    needs:
      database:
        existing: secret:openwork-database-url
      cache:
        provider: container
    files: [./openwork.override.yaml]
```

Moving from Google Cloud to AWS changes `target` and nothing else. Updating
OpenWork changes `version` and nothing else.

## Needs and recipes

The release says what it needs, never a product:

```yaml
needs:
  database: {type: mysql, version: "8.4", service: mysql}
  cache: {type: redis, service: redis, in: compose.cache.yaml}
```

`service` is the Compose service that fills the need as a container. When
something else fills it, that service is not deployed. The services that use
it declare `depends_on` with `required: false`, so leaving it out is ordinary
Compose.

Differently owns one reviewed recipe for each need on each cloud at each
profile, so `provider: managed` alone gives a good result:

| Need | `evaluation` | `small` and `production` on AWS | on Google Cloud | on Azure |
| --- | --- | --- | --- | --- |
| `database` (`mysql` 8.4) | the release's container | Amazon RDS for MySQL | Cloud SQL for MySQL | Azure Database for MySQL Flexible Server |
| `cache` (`redis`) | the release's container | ElastiCache for Valkey | Memorystore for Valkey | Azure Managed Redis |
| `computers` (`sandboxes`) | this installation's pools | the same | the same | the same |

The products are the recipes page's choices, not checked here: Valkey where
the cloud offers it as the Redis-compatible service, and Azure Managed Redis
because Azure Cache for Redis is being retired.

What each recipe sets at each profile (size, storage, backups, a standby,
the private network, encryption) is written in one place,
`docs/research/need-recipes.md`, which is being drafted on the branch
`docs/need-recipes`. This example gives no settings of its own.

Two rules from the recipes page show in the installs here. A database in a
container has no backups, so it is refused outside `evaluation`; Redis in a
container is allowed at every profile, which the `replace` install uses. And
on Azure, `highAvailability` for MySQL can be chosen only when the database
is created.

A customer changes a recipe by name (`size`, `storageGiB`, `backupDays`,
`highAvailability`, `deletionProtection`, `maintenanceWindow`), picks another
`provider` (`container`, or a named one such as `planetscale`), or points at
an `existing` one by reference.

## Values

Every variable in the Compose files comes from one of three places, and
`stack.yaml` says which:

| Kind | Written as | Example |
| --- | --- | --- |
| A setting | a plain string, `{input: NAME}` or `{address: NAME}` | `OPENWORK_API_URL: {address: api}` |
| A secret | `{generate: 32-bytes, rotate: restart}` or `{from: secret:NAME}` | `OPENWORK_AUTH_SECRET` |
| A connection | `{need: NAME}`, or `{need: NAME, field: host}` | `OPENWORK_DATABASE_URL: {need: database}` |

A connection is what a need hands over: `url` unless a `field` is named
(`host`, `port`, `database`, `username`, `password`, `caCertificate`, `tls`).
It is always treated as a secret. `rotate: never` marks a secret that
`apply` refuses to regenerate, because losing it loses data.

**How secrets reach the services.** The source is the target cloud's secret
store. Each service reads a plain Kubernetes Secret whose keys are the
variable names. By default `differently apply` writes that Secret itself, so
nothing else has to be installed. A target can opt in to
`secrets: {delivery: external-secrets}`, and Differently then writes External
Secrets Operator's resources instead. The source, the Secret and the wiring
are the same, so switching is a setting.

A value never appears in the cache, a rendered file, `diff` output or a log;
`diff` says only changed or unchanged.

**What `differently diff` would check before anything runs:**

- a variable a service asks for that nothing supplies
- a declared value no service reads
- a secret wired into a larger plain setting
- which services restart when a secret changes
- a `rotate: never` secret that would be regenerated
- a need that hands its connection to no variable

The first four and the last are run on this example today (see below).

## What does the work

Differently runs no deployment engine of its own, as it runs no sandboxes of
its own. It owns the setup file, the recipes' choices, the checks, the order
of steps and the console. An existing engine does each job, and its own files
stay readable:

| Job | Engine |
| --- | --- |
| Describe the application | Compose |
| Create cloud resources (the database, the cache, their network) | Each cloud's native format through the signed-in CLI, as `differently cloud apply` does today |
| Run and update the containers on a cluster | Helm |
| Hand secrets to the containers | A plain Kubernetes Secret; External Secrets Operator by opt-in |
| Run on a laptop or one host | `docker compose` |

**From Compose to Helm.** The Compose files of a release version are
converted to a chart, with images pinned by digest. The stack entry becomes
the chart's values. `den-migrate` becomes a pre-upgrade hook. The chart names
the Secret and never holds a value. A need filled by a recipe or an existing
one leaves its service out of the chart.

**An update**, which the customer starts by changing `version`:

1. Check first: the stack is healthy, and `update.from` allows this jump.
2. Create or change cloud resources.
3. Write secrets.
4. Snapshot the database through its recipe.
5. Upgrade the Helm release: the migration hook, then the services, rolling
   or stop-first as `update.migration.rolling` says.
6. Verify health and report the snapshot's name.

Going back returns images and settings (`helm rollback`). Data never goes
back automatically: when `update.migration.reversible` is false, going back
means restoring the snapshot and losing later writes, and `diff` says so
before the update.

## What Compose says, and what `stack.yaml` adds

| Said by | What |
| --- | --- |
| Compose | Services, images, ports, variables, volumes, health, start order (`depends_on` with `service_completed_successfully` for the migration), copies and limits (`deploy`), stop-first replacement, required answers (`${NAME:?message}`), optional parts and the customer's own changes (more files, merged) |
| `stack.yaml` | Which files make a profile or a part, what the application needs, public HTTPS addresses, where each variable comes from, scheduled calls, which versions can update to this one, whether the migration allows a rolling update and can be undone, updates that need a person, keeping and backing up a volume, what to show after the first install |

## What it uses that Differently already has

| In this example | Exists today as |
| --- | --- |
| `targets` and the cluster the services run on | The version 2 file and `differently cloud apply` |
| Creating cloud resources as each cloud's native files | `differently cloud render` and `apply` |
| `secret:`, `env:` and `file:` references | Credential references and `internal/secrets` |
| Secrets kept in the cloud's secret store | `differently cloud secrets publish` |
| Health of each service | Stacks, which probe these routes today |
| The organization, project, quota, key and template behind `computers` | `differently apply` through the admin API |

## What would have to be built

- `stacks` with a `release` in the setup file, and its part of `diff` and `apply`.
- A small engine contract (render, compare, apply, report health, remove),
  and Helm as the first engine behind it.
- Converting a release's Compose files to a chart.
- Values: generating secrets into the target's store, writing the Kubernetes
  Secret, rolling the services that read a changed one, and the checks above.
- The recipes for `mysql` and `redis` on each cloud, with the private network
  between them and the cluster. That network is the largest part.
- `addresses`: a load balancer, certificates and DNS records, or an existing
  ingress class and TLS secret.
- The update flow above, stopping at a `manual` entry.

A first slice needs no recipe: the `accept` install with
`needs.database.existing` on one cloud.

## Where this stops

It ends when every service is healthy and the first administrator can sign
in. Model providers, SSO, connectors and members are OpenWork's own settings,
set in OpenWork. Email delivery is left out; it would be one more part that
sets Den's SMTP variables from an `email` need.

## What was checked, and what was not

Checked on 2 December 2026 with Docker Compose 5.3.1, without starting any
container:

- Each install's files load with `docker compose config`, and `compose.yaml`
  with no `.env` is refused with the message in the file.
- No Compose file mentions Differently, apart from the runner's own
  `HEADLESS_DIFFERENTLY_*` variables.
- For `accept`, `adjust` and `replace`: every required variable has a source,
  every declared value is read by a service, every secret and connection is
  a variable's whole value, every need hands its connection to a variable,
  and every address, schedule, snapshot and volume names something in the
  merged files. The services that restart with each secret were listed.
  `python3 check.py` runs all of this again.
- Every service that depends on `mysql` or `redis` does so with
  `required: false`, so the need can be filled elsewhere.
- `den-migrate` is a one-shot service that another service waits on with
  `service_completed_successfully`.
- The `replace` install's override applies: 4G for the API, three web copies.

Not checked, and to settle before relying on any of it:

- Nothing was run. No recipe exists, so no managed database was created.
- External Secrets Operator's current release and maintenance status, and
  each cloud's workload identity setup for it.
- Whether a service should read a secret as a variable or a mounted file.
  The plan is to support both and follow what the Compose file asks for;
  OpenWork asks for variables everywhere.
- How a release is published. Compose can publish an application as an OCI
  artifact (`docker compose publish`); carrying `stack.yaml` and several
  optional files in one artifact is this proposal's, not Compose's.
- Converting Compose to a Helm chart is assumed. Kompose is the candidate;
  it was not installed here, so how it handles
  `service_completed_successfully`, health checks and `required: false` on
  these files is untested.
- Whether OpenWork's migrations let the previous version keep serving, and
  whether any can be undone. `update.from`, `rolling` and `reversible` in
  `stack.yaml` are placeholders set to the cautious answer.
- Compose has its own hook for "another program supplies this service"
  (provider services). It is not used here, because it would put Differently
  into the vendor's files. It could later offer the same recipes to plain
  `docker compose`.
- The recipes page reports that MySQL 8.0 is, or soon will be, paid extended
  support on the three clouds, which is why the need says 8.4, and that 8.4
  turns `mysql_native_password` off. Neither was checked here, nor whether
  OpenWork's driver is affected.
- The image names, ports, health routes and variable names were read from
  OpenWork's repository at commit `cf47f55`: `compose.yaml` from its
  evaluation Compose file, the rest from the `openwork-ee` chart. The
  Gateway, runner and Workbot images have no digest here, their health
  checks assume the images hold `node` as Den's do, and their variable lists
  are a reading of the chart, not a tested minimum.
- The Redis image, the address names (`api.`, `models.`, `chat.`) and the
  Workbot computer image names are placeholders.
