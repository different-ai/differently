# Applications from their own chart: the end state and the case for it

| | |
|---|---|
| Status | **A desired end state, partly built.** This page says where deploying applications with Differently is going and why. Each piece is marked as merged, in an open pull request, or not built in [the status table](#status), dated 2026-12-02. The December 2 tables record the review before integration. The [RC.3 changelog](https://github.com/different-ai/differently/blob/pre-release/CHANGELOG.md) and [deployment guide](deploy.md) describe the candidate. |
| Checked on | A local Kubernetes cluster (kind) with a test chart of public images, and on kind the cluster's ingress together with a chart that uses it. The [OpenWork Den 0.18.75 evaluation](../guides/openwork.md#deploy-den-with-the-product-cli) also ran on kind. Stacks have since run in a real cloud account, on GKE: OpenWork 0.18.76 on 2026-12-04 with a managed database and cache ([the run](verification.md#run-on-google-cloud-december-4-2026)); OpenWork 0.18.79 on Cloud SQL and Memorystore, and an update from 0.18.78 through OpenWork's signed feed, on 2026-12-09 (Los Angeles) ([the run](verification.md#run-on-google-cloud-december-9-2026)); and the same evening a test chart with a managed bucket whose in-cluster updater took updates as its Google identity ([the run](verification.md#run-on-kind-updates-and-limited-access-december-9-2026)). Nothing has run on AWS or Azure, and an application with no cluster is tested against fakes of each cloud's tools only. |

Differently places and governs sandboxes. It is being grown to deploy the
whole application that uses those sandboxes, beside them, in the customer's
own cloud. This page is the plan in one place: what the author of an
application ships, what the customer writes, what Differently does with the
two, what it takes off the author's hands, how that compares with the other
ways to do it, and how much of it exists.

The working parts have their own pages:
[the chart contract](chart-contract.md) and
[deploy an application from its chart](deploy.md).

## The problem

A company that ships an application for customers to run in their own cloud
ends up describing that application several times.

OpenWork is the example this work started from. At commit `cf47f55` of its
repository, read on 2026-12-02, OpenWork ships the same images four ways:

| What OpenWork maintains | For | Size |
|---|---|---|
| A Helm chart, `packaging/helm/openwork-ee` | Any Kubernetes cluster | One chart |
| Terraform module `openwork-self-host` | Wraps the chart: a namespace, a Secret, an ingress, a `helm_release` | 676 lines, 38 variables |
| Terraform module `openwork-aws-ecs` | AWS without Kubernetes: ECS services, load balancer rules, RDS, Secrets Manager, a migration task | 2,967 lines, 69 variables |
| Terraform module `openwork-azure-container-apps` | Azure without Kubernetes: Container Apps, MySQL Flexible Server, custom domains | 1,371 lines, 55 variables |
| Terraform module `openwork-gcp-cloud-run` | Google Cloud without Kubernetes: Cloud Run services, Cloud SQL, a load balancer | 1,525 lines, 49 variables |
| Three Helm values files, one per cloud | How the chart is exposed on AWS, Google Cloud and Azure | Each names that cloud's load balancer and certificate |

The three modules without Kubernetes each say again which services exist,
which variables each reads, how the migration runs and how they reach the
database, in that cloud's own resources. A new service or a new variable is
a change in four places, and each cloud's copy can drift from the others.
None of this is a criticism of OpenWork: it is what shipping to three clouds
costs when the tools stop at the edge of one cloud.

The customer has the mirror problem. Each application they install arrives
with its own installer, its own idea of where the database comes from, and
its own way to hold secrets.

## The idea

**The chart you already have, one small file, one command.**

- The author ships what they already ship for Kubernetes: container images
  and one Helm chart with nothing about any cloud in it. They add one small
  declarative file beside `Chart.yaml`, `stack.yaml`, that says what Helm
  has no words for: what the application needs from outside its own
  containers, which Secret key receives each connection, what the installer
  must answer, and what an update involves.
- The customer adds a few lines to `differently.yaml`, the file that already
  holds their clusters, pools and policies: which chart, which version,
  which target, which size, and the answers only they have.
- `differently apply` does the rest in a fixed order. Terraform creates what
  the cloud has to provide. Differently writes one Kubernetes Secret. Helm
  installs the chart, with the migration first.

Everything that differs between clouds is Differently's to know: the
cluster, the database and the cache, where the cloud keeps a password, the
load balancer and the certificates. The application is described once.

It is for two people:

- **The author of an application** that customers install in their own
  cloud account, who wants to maintain images, one chart and one file, and
  not a module per cloud.
- **The customer installing it**, who wants to read what will be created
  before it is, keep their own Terraform tool, their own database if they
  have one, and their secrets out of every file.

## The end state, with OpenWork

### What OpenWork ships

Three things, none of which mentions a cloud:

1. **Images**, pinned by the chart.
2. **One Helm chart**, as it is today. Checked on 2026-12-02, OpenWork's
   chart 0.2.0 already keeps the five promises of
   [the chart contract](chart-contract.md) that are ordinary Helm practice:
   secrets from an existing Secret, no bundled database that cannot be left
   out, a migration that is a `pre-upgrade` hook, a readiness probe on
   every service, and pinned images.
3. **`stack.yaml`** beside `Chart.yaml`, the sixth promise. OpenWork's would
   be about seventy lines
   ([the full file](../../examples/stacks/openwork/stack.yaml)); this is the
   core of it, with its chart `values` and its optional `parts` left out:

```yaml
release: openwork

secret:
  value: secret.existingSecret          # the chart value that takes the Secret's name
  keys:
    DATABASE_URL: {need: database}
    DATABASE_REDIS_URL: {need: cache}
    BETTER_AUTH_SECRET: {generate: 32-bytes, rotate: restart}
    DEN_DB_ENCRYPTION_KEY: {generate: 32-bytes, rotate: never}
    SMTP_PASS: {optional: true}         # the customer supplies it

needs:
  database: {type: mysql, version: "8.4"}
  cache: {type: redis, optional: true}

inputs:
  address:
    description: The address people will open OpenWork at.
  adminEmail:
    description: The email address of the first administrator.

addresses:
  web: {}
  api: {subdomain: api}

ingress:                                # the chart values that take the class,
  class: ingress.className              # the certificate annotation and the
  annotations: ingress.annotations      # TLS names, the same on every cluster
  tls: ingress.tls

pullSecrets:
  value: imagePullSecrets               # the chart value that takes a pull Secret

profiles:
  evaluation: {}
  small: {}
  production:
    needs: [cache]                      # more than one API pod needs the cache
    values: {denApi.replicaCount: 2, denWeb.replicaCount: 2}

update:
  from: ">=0.1.0"
  migration: {rolling: false, reversible: false}
```

`differently chart check DIR` verifies all six promises by rendering the
chart with `helm template`. It runs none of the author's code and installs
nothing.

Today that file is written in this repository, by reading OpenWork's chart.
OpenWork does not ship it yet.

### What the customer writes

One `differently.yaml` holds the whole installation. OpenWork uses
Differently both ways: its Workbot asks for sandboxes, and Differently
deploys OpenWork itself. The file says both. The comments mark what is not
built.

```yaml
version: 2
installation: acme

# --- Where it runs ---------------------------------------------------------
cluster:
  nodes: {size: standard, count: 2}

runtime:
  opensandbox: true            # the private sandbox runtime, on the cluster
  ingress: {}                  # the same ingress and certificates on every cluster

targets:
  gcp-prod: {cloud: gcp, account: acme-prod, location: us-central1}

# --- Sandboxes: where Workbot's computers may run ----------------------------
pools:
  opensandbox:
    adapter: opensandbox
    trust: private
    maxConcurrency: 20
    config: {apiURL: "http://opensandbox-server:8090/v1"}
    credentials: env:DIFFERENTLY_OPENSANDBOX_API_KEY
  daytona:
    adapter: daytona
    trust: external
    maxConcurrency: 10
    credentials: secret:daytona

policy:
  external: overflow           # outside pools only when the private pool is full
  externalPools: [daytona]

templates:
  workbot-computer:
    description: Workbot's Linux computer
    images:
      opensandbox: registry.acme.com/workbot-computer:1.0.0
      daytona: workbot-computer

organizations:
  openwork:
    quota: {maxActiveSandboxes: 50}
    policy: {allowedPools: [opensandbox, daytona]}
    projects:
      workbot: {}

# --- The application ----------------------------------------------------------
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/charts/openwork-ee
    version: 0.18.46
    registry:                  # the chart and its images are private
      username: env:OPENWORK_REGISTRY_USERNAME
      password: env:OPENWORK_REGISTRY_TOKEN
    target: gcp-prod
    profile: small
    inputs:
      address: openwork.acme.com
      adminEmail: it@acme.com
```

The `stacks` entry is eleven lines, eight for a chart anyone may pull. It
names no database: the `small` profile
on a Google Cloud target means Cloud SQL for MySQL, and `differently diff`
shows it before anything is created.

Two things in this file are longer than the end state wants them:

- **The sandbox side is written by hand.** In the end state a need of type
  `sandboxes` in OpenWork's `stack.yaml` asks for it, and Differently gives
  the application an organization, a project, a policy, a template and a
  scoped key, writes the key into the application's Secret, and installs
  OpenSandbox on the cluster when no pool exists. That need is **not
  built**: today `apply` refuses a stack that declares one, and the
  runner's key is created with `differently key create` and handed over by
  hand ([OpenWork on Differently](../guides/openwork.md)).
- **The chart carries no description yet**, so today the entry also needs
  `description: ./stack.yaml`.

### What `differently apply` does, in order

```mermaid
flowchart TD
  F["differently.yaml<br/>targets · pools · policy · stacks"] --> D["differently diff<br/>the whole change list, nothing created"]
  D --> A["differently apply"]
  A --> T["1 · Terraform or OpenTofu, the one you installed<br/>the cluster, then what each need asks of the cloud<br/>state in the target's own private bucket"]
  T --> S["2 · One Kubernetes Secret<br/>connections · keys generated once · what you supplied"]
  S --> H["3 · helm upgrade --install<br/>the migration hook first, then the services"]
  H --> W["Health checks pass, or the old version keeps serving"]
  C["The author's chart + stack.yaml"] --> D
  C --> H
```

1. **The cloud.** The cluster comes first (`differently cloud apply`, from
   the same file). Then, for each need the cloud is to provide, Differently
   renders a small Terraform configuration from a reviewed **recipe** for
   that need type on that cloud, and runs the `tofu` or `terraform` the
   person has installed, version 1.11.1 or later. Differently ships
   neither. The recipes are per need type and cloud, never per application.
   State lives in a private bucket in the target's own account.
2. **The Secret.** Differently writes one Kubernetes Secret named after the
   stack: each need's connection under the key `stack.yaml` names, the
   generated keys, made once and then kept, and what the customer supplied
   as credential references.
3. **Helm.** `helm upgrade --install --wait`. The chart's migration is a
   `pre-upgrade` hook, so it runs to completion before any service changes.
   If it fails, the old version keeps serving.

Before an update to another version, a snapshot is taken of a database the
cloud's service runs, and its name is reported if the update fails. **A
data rollback is never automatic**: a person decides it.

Secret values never appear in the setup file, in `diff` output, in the
cache, in Helm values or in logs. The file holds references (`env:NAME`,
`file:/path`); `diff` names a key that changed and never its value.

Today the cluster and the application are two commands, `differently cloud
apply` and then `differently apply`. The end state is one.

## Needs

A **need** is something the application needs from outside its own
containers. It is the centre of the design, because it is the one place
where the author and the customer each say only their own half.

**Named and typed.** The author gives each need a name and a type:

```yaml
needs:
  database: {type: mysql, version: "8.4"}
  cache:    {type: redis, optional: true}
```

The type is a protocol, never a product: `mysql`, not "RDS". The types the
description accepts are `mysql`, `postgres`, `redis`, `objectStorage` and
`sandboxes`. Accepting a type is not providing it: see the last two below.

**Several of one type.** The name is the author's, so an application may
declare two databases (`database`, `analytics`) and each is provided and
connected on its own. The format allows it; no test deploys two needs of
one type yet.

**Three ways to provide one.** The customer chooses, per need:

| Way | The customer writes | What happens |
|---|---|---|
| Managed | nothing with `small` or `production`, or `provider: managed` | The cloud's own service on the stack's target, created with Terraform from the recipe: Amazon RDS, Cloud SQL or Azure Database for MySQL. |
| Container | nothing with `evaluation`, or `provider: container` | Differently runs MySQL 8.4 or Redis 7 in the stack's namespace: one pod, no backups. Refused for a database outside `evaluation`. |
| Existing | `existing: env:OPENWORK_DATABASE_URL` | One the customer already runs. The reference holds the connection; nothing is created. |

**Defaults by profile.** A profile is a size. It decides what a need means
when the customer says nothing:

| Profile | For | A need is | Availability | Protection |
|---|---|---|---|---|
| `evaluation` | Trying it | A container in the cluster | One copy | None |
| `small` | A team | The cloud's managed service | One zone | Backups, deletion protection |
| `production` | A company | The cloud's managed service | A standby in a second zone | Longer backups, deletion protection |

A customer who wants something between the defaults changes a few named
settings on the need: `size`, `storageGiB`, `backupDays`,
`highAvailability`, `deletionProtection`, `maintenanceWindow`. Each recipe
fixes the rest on purpose: private network only, TLS required, encryption
at rest, the password kept by the cloud and out of Terraform state
([the recipes' design](../research/need-recipes.md)).

**How a connection reaches the application.** The author says which Secret
key or chart value takes it:

```yaml
secret:
  keys:
    DATABASE_URL: {need: database}                      # the whole connection, as a URL
    DB_PASSWORD:  {need: database, field: password}     # or one part of it
values:
  db.host: {need: database, field: host}                # parts that are not secret may be chart values
```

Whichever way the need is provided, the application reads the same key. It
never learns which cloud it is on.

**Types that are declared and not yet provided.**

- **`sandboxes`** is the join with Differently's core: the application gets
  an organization, a project, a policy, a template and a scoped key in its
  Secret. The description accepts the type; nothing provides it, and `apply`
  refuses a stack that requires one.
- **`objectStorage`** is a bucket that speaks the S3 protocol. A bucket has
  no single connection URL, so the description always names a field:
  `endpoint`, `bucket`, `region` and `pathStyle` to chart values or Secret
  keys, `accessKey` and `secretKey` to Secret keys only. Pull request 274
  wrote the contract and pull request 280 provided it three ways: a bucket
  you already have, a container for `evaluation`, and an S3 bucket on AWS
  with a user limited to it. The buckets change adds a Cloud Storage bucket
  on Google Cloud, reached over S3 with an HMAC key, and the stack
  identity: one identity on the cloud that each bucket is granted to,
  federated to the application's service account when the description
  names one (`serviceAccount.value`). Pull request 364 adds the bucket on
  Azure: a storage account that takes no key, served over S3 by Versity
  Gateway, which Differently runs beside the stack on its cluster, signed
  in as the stack identity. None of it has run against a real account; the
  Azure gateway has run against Azurite, the Azure Storage emulator.

## What Differently takes over

Each row is something that differs by cloud. In the end state none of them
is in the application's chart or in a module the author maintains.

| Concern | Without Differently | With it | State on 2026-12-02 |
|---|---|---|---|
| The cluster | A Terraform module or a console session per cloud | `cluster` and `targets` in the setup file; EKS, GKE or AKS | Merged, on all three clouds through generated Terraform run with the installed tool. **No cluster has been created by apply on a real cloud.** |
| The sandbox runtime | Installed by hand | OpenSandbox installed on the cluster | Merged |
| The database and cache | The author's module per cloud, or the customer's own work | A recipe per need type and cloud | MySQL on AWS, Google Cloud and Azure and Redis on AWS are merged as recipes; using them from `apply` is in pull requests 263, 267 and 273. PostgreSQL recipes for the three clouds are in pull request 275. **Tested against fakes only.** No Redis on Google Cloud or Azure. |
| Where the password lives | Differs by cloud | The cloud's secret store, read once into the Kubernetes Secret | Pull requests 263 and 267, against fakes |
| Secrets in the cluster | A values file, or a Secret made by hand | One Secret written by apply from references | Pull request 260, checked on kind |
| Ingress and certificates | A values file per cloud naming that cloud's load balancer and certificate | Traefik as IngressClass `differently` and cert-manager with ClusterIssuer `differently`, the same on every cluster | The cluster side is merged. The chart side, an `ingress` block in `stack.yaml`, is pull request 271. The two were run together on kind on 2026-12-02, by hand, and a certificate was issued and served. **No cloud load balancer and no Let's Encrypt certificate yet.** DNS records stay the customer's. |
| Pulling a private chart and private images | A pull secret made by hand in each namespace | A registry credential reference in the setup file | Pull request 269: one sign-in for one registry host, as `env:` or `file:` references. Tested against fakes of Helm's sign-in and the cluster; not run against a real private registry. |
| A bucket | Differs by cloud, and Azure has no S3 protocol | An `objectStorage` need, handed out over S3 on every cloud | The contract is pull request 274; a bucket on AWS, a container and an existing bucket are pull request 280; Cloud Storage and the stack identity are the buckets change; a storage account behind an S3 gateway on Azure is pull request 364. Against fakes, and the gateway against Azurite. |
| Sizes | Replica counts and instance types per cloud | `profile`, and size classes that map to each cloud's machine types | Cluster sizes merged; stack profiles in pull request 260 |
| The update order | A runbook | Snapshot, migration hook, then services | Pull requests 260 and 263; the snapshot against fakes only |

What stays with the author: the images, one cloud-neutral chart, and
`stack.yaml`. What stays with the customer: a cloud account, a domain name
and its DNS, and the decision to restore a backup.

## The benefits, and the mechanism behind each

**Accept, adjust or replace.** The same entry at three levels, so the
simple case is short and the hard case is possible:

| Level | The customer writes | Example |
|---|---|---|
| Accept | The chart, the target, a profile and the inputs | [Eight lines](../../examples/stacks/openwork/install/accept/differently.yaml) |
| Adjust | A few named settings on a need, an optional part, a chart value | [A larger database with 30 days of backups](../../examples/stacks/openwork/install/adjust/differently.yaml) |
| Replace | A need's provider, or their own Helm values file merged last | [Their own database, Redis as a container](../../examples/stacks/openwork/install/replace/differently.yaml) |

**Bring a database you already run.** `existing:` with a credential
reference. Nothing is created and the application reads the same key.

**Your own Terraform tool.** Differently runs the `tofu` or `terraform`
found on the machine and bundles neither, so the customer's version, their
provider mirror and their licence choice hold. The generated files are in a
cache the customer can read. The state is in a bucket in their own account.

**Any cloud by changing the target.** In the adjust example, moving from
Google Cloud to AWS changes `target` and nothing else: `production` then
means Amazon RDS and ElastiCache. This is a design property shown in a test
against the recipes, not a migration that was run: moving data between
clouds is not something Differently does.

**Read it before it happens.** `differently diff` shows the chart values,
the Secret's key names, the recipe behind each need in words ("Amazon RDS
for MySQL 8.4, db.t4g.medium, 20 GiB, one zone, backups kept 7 days") and
the Terraform plan, and creates nothing. A plan that would delete a
database or replace it with an empty one is shown and never applied.

**A chart can be checked without running anything of the author's.**
`stack.yaml` is data. `differently chart check` and `diff` read it and
render the chart with `helm template`; no program written by the author
runs on the customer's machine.

**The console and the file are the same thing.** The local console is
another way to edit `differently.yaml`. In the end state a person pastes a
chart, sees the contract check, sees each need as provided, missing or
blocked, answers the inputs, reviews the same change list `diff` prints,
and applies. Each choice is written to the file, so the file in version
control is still the whole truth. What is merged today is an application editor, on a
project’s **Configuration** tab and under **Settings**, **Installation**, that
writes each choice to the setup file and shows the recipe behind each need;
it assumes a MySQL database and a Redis cache instead of reading the
chart's description, and it does not apply. Pull request 279 replaces it
with a page built from the chart's description that runs the same code as
`diff` and `apply`.

## Compared with other ways to do it

Every claim about another tool below was read in that project's own
documentation on 2026-12-02, and the pages are listed under
[sources](#sources). They were read through a tool that summarises pages,
so nothing here is a quotation, and a detail may have been lost: where a
point could not be confirmed the table says so. If you work on one of these
projects and find it described wrongly, that is a bug in this page.

The tables compare on the same rows. Differently's answers come first, and
they describe the **end state**: [the status table](#status) says how much
of it exists.

### Differently, on the rows used below

| | Differently, in the end state |
|---|---|
| What the author writes | A Helm chart and `stack.yaml`, both data |
| What the customer writes | About ten lines in `differently.yaml` |
| Does the customer run the author's code | No program of the author's runs on the customer's machine. The chart is rendered by Helm, and its containers and hooks run on the cluster. |
| Who says how a need becomes a real database | Differently ships one recipe per need type and cloud |
| How cloud resources are created | Terraform or OpenTofu, the customer's install, run on the person's machine from Differently's recipe |
| Where state lives | Terraform state in a private bucket in the target's own account; the Helm release in the cluster; the setup file in version control |
| How secrets are handled | References in the file; the cloud keeps a database's password; one Kubernetes Secret; never a chart value |
| How a connection reaches the application | The Secret key or chart value `stack.yaml` names |
| What must be running | A command line that deploys the application and ends; no controller reconciles it. The sandbox side runs the Differently server, which the same `differently apply` configures, and the cluster gets Traefik and cert-manager for ingress. |
| Status, by its own account | Pre-release |
| Sandboxes for the application | Planned: the `sandboxes` need. Sandboxes themselves are what Differently does today |

### Tools an author would otherwise ship with

| | Helm alone | Terraform or OpenTofu modules | Pulumi | Alchemy |
|---|---|---|---|---|
| What the author writes | A Helm chart | A module per cloud, in HCL | A program in TypeScript, Python, Go, .NET or Java; or Pulumi YAML, which is declarative | A TypeScript program, `alchemy.run.ts` |
| What the customer writes | A values file, and whatever creates the database and the Secret | Module inputs, a backend for the state, and provider configuration | A stack's configuration; they run `pulumi up` | Not confirmed: the documentation describes one team deploying its own program, not an author handing it to a customer |
| Does the customer run the author's code | Chart templates are rendered by Helm; hooks run on the cluster | The module runs on the customer's machine through providers | Yes: a language host runs the program on the machine that deploys | Yes: the deploy command runs the program |
| How cloud resources are created | Not by Helm: a chart describes Kubernetes resources | The module's resources, through each cloud's provider | Provider plugins, including any Terraform or OpenTofu provider | Its own TypeScript providers, with no Terraform bridge. AWS, Cloudflare, Google Cloud and Kubernetes are documented; no Azure pages were found |
| Where state lives | Release records, as Secrets in the release's namespace by default | The configured backend; a local file by default | Pulumi Cloud by default; S3, Azure Blob Storage, Cloud Storage or a local file instead | A local `.alchemy/` folder by default; Cloudflare, AWS, Google Cloud or Postgres stores instead |
| How secrets are handled | Up to the chart. A value set with `--set` is kept in the release record and shown by `helm get values` | State can hold sensitive values. Ephemeral values and write-only arguments keep them out, in Terraform 1.10 and 1.11 or later and OpenTofu 1.11 | Encrypted in state, with a key from Pulumi Cloud, a passphrase or a cloud key service | Read from the deployer's environment; encryption in state is opt-in, and on by default in the AWS stores |
| What must be running | A command line | A command line | A command line; Pulumi Cloud unless another backend is chosen | A command line |
| Sandboxes for the application | No | No | No | No |

**Helm alone** is the better choice when the application needs nothing
from outside the cluster, or the customer already has a database and a way
to make the Secret. Differently does not replace Helm: it runs it. What it
adds is everything a chart cannot say: where the database comes from, who
writes the Secret, and what has to happen before the upgrade.

**Terraform or OpenTofu modules** are the better choice when the
customer's platform team wants every resource in their own Terraform. The
cost is the one in [the problem](#the-problem): the application is
described once per cloud, as OpenWork's ECS, Cloud Run and Container Apps
modules describe it. Differently runs a chart on those same services
without a second description ([where a stack runs](platforms.md)), so
avoiding Kubernetes is no longer a reason to write one module per cloud.
OpenWork's `openwork-self-host` module shows the other route, a module that
wraps the chart with a `helm_release`; its README says the keys it
generates are stored in Terraform state and asks for an encrypted remote
backend. Differently uses Terraform for the same job it is good at,
creating cloud resources, and keeps generated keys and passwords out of its
state.

**Pulumi** is the better choice for a team that wants infrastructure in a
general-purpose language with loops, types and tests, and for anything a
fixed recipe cannot express. Its Kubernetes provider can install a Helm
release, so the whole of this could be written as a Pulumi program. The
difference is who runs what: a Pulumi program from an author is code the
customer executes, where `stack.yaml` is data the customer's own tool
reads. Pulumi YAML is declarative too, and is the closest Pulumi comes to
this design.

**Alchemy** is the better choice for a team writing TypeScript that wants
its infrastructure and application logic in one program, especially on
Cloudflare, which its tutorial starts from. It has a Helm chart resource
that renders the chart with `helm template` and applies the result without
creating a Helm release. Version 2 is in beta and its documentation warns
of breaking changes. It is code as the input and its own providers;
Differently is data as the input and the standard tools. Whether Alchemy
has a managed database resource for RDS or Cloud SQL was not confirmed.

### Tools that describe what an application needs

| | Score | KubeVela (Open Application Model) | Radius | Crossplane |
|---|---|---|---|---|
| What the author writes | `score.yaml`, a workload specification that manifests are generated from | An `Application`: components, traits, policies and a workflow. A component can be an existing Helm chart | An application definition in Bicep, containers included | A composite resource definition and a Composition, for a platform's own API |
| Who says how a need becomes a real database | The platform engineer, as provisioners. The ones shipped run in the cluster | The platform team, as definitions in CUE, with the Terraform addon for cloud resources | The platform engineer, as recipes in Terraform or Bicep. Installing on a cloud does not configure cloud recipes by itself | The platform team, as Compositions over provider resources |
| What the customer writes | They run `score-k8s generate` and apply the manifests with their own tooling | An `Application`, applied to the control plane | They run `rad deploy` against an Environment | An instance of the composite resource |
| Does the customer run the author's code | No: the file is data | No: the Application is data; definitions run in the control plane | Bicep is declarative; recipes run in the control plane | Provider and function packages run as pods in the cluster |
| How cloud resources are created | Not by Score: it does not create the resources a workload asks for | Terraform, run as a Job by a controller in the cluster | Recipes, run by the control plane. AWS and Azure are documented; Google Cloud was not found | Providers that reconcile each resource against the cloud continuously |
| Where state lives | Files on disk, in `.score-k8s/` | The control plane cluster; Terraform state in a Secret by default | The control plane; Terraform state in Kubernetes Secrets by default | Kubernetes objects in the cluster that runs Crossplane |
| How a connection reaches the application | Placeholders in the file, which can refer to Kubernetes Secrets | A connection Secret the component names | An environment variable for each property of the connected resource | A Secret the managed resource writes; a Composition composes its own |
| What must be running | A command line | KubeVela on a control plane cluster, with its addons | Radius as a control plane on a cluster | Crossplane and its providers on a cluster |
| Status, by its own account | CNCF Sandbox | CNCF Incubating | CNCF Sandbox | CNCF Graduated |
| Sandboxes for the application | No | No | No | No |

**Score** is the better choice for a development team that wants one file
to run the same workload with Docker Compose on a laptop and on Kubernetes,
inside a company whose platform team owns the provisioners. Score replaces
the chart as the workload's description, and by its own account does not
create the resources the file asks for or deploy across environments.
`stack.yaml` sits beside the chart the author already has, and the recipes
come with Differently. The `needs` in `stack.yaml` and the `resources` in
`score.yaml` are the same idea.

**KubeVela** is the better choice for a platform team building an internal
platform with its own abstractions, delivery workflows and many clusters.
It can deploy an existing Helm chart as a component and create cloud
resources with Terraform, which is the nearest to this design of anything
here. It asks for a control plane cluster that stays running, and a
platform team to maintain the definitions. Differently asks for neither,
and in exchange offers no workflow engine and no abstractions of the
customer's own.

**Radius** is the better choice for a team that wants an application graph
and recipes its platform engineers control, on AWS or Azure. The
application is described in Bicep, containers included, so it stands in
place of a chart. Whether the current Radius deploys an existing Helm
chart was not confirmed.

**Crossplane** is the better choice when cloud resources should be
Kubernetes objects that are reconciled all the time, so that a change made
outside is put back, and when a platform team wants to publish its own
APIs. It needs a cluster that runs it. Differently's Terraform runs when a
person applies and never in between: a change made outside shows in the
next `diff` and is not reverted on its own. Providing a need with a
Crossplane resource, for a customer who already runs it, is an
[open question](#open-questions).

### Others a reader might expect

| | What it is | How it differs |
|---|---|---|
| A Kubernetes operator | The author writes a controller that runs in the customer's cluster and manages the application through custom resources. | It can do anything, continuously, and it is the author's code running in the customer's cluster for good. A database operator such as CloudNativePG is also a way to run PostgreSQL in the cluster, where Differently's `production` profile uses the cloud's service. |
| Porter | A bundle packages an application with its deployment logic and the tools it calls (Helm, Terraform, cloud CLIs) into one artifact. CNCF Sandbox. | The nearest in aim: one artifact a customer installs. The bundle's steps are the author's logic, run in a container on the customer's side with a Docker engine, and the author still writes the per-cloud steps. Where its Terraform mixin keeps state was not confirmed. |
| Replicated | A commercial platform for distributing an application to customers: release channels, licences, preflight checks, Helm installs. | It covers licensing and support, which Differently does not touch. Its documented pattern for a database is a choice between an embedded one and one the customer manages and types the address of; no page was found saying it creates a cloud database. |
| Service Binding for Kubernetes | A specification for projecting a Secret that describes a service into a workload as files. | It standardises the last step only, how the connection reaches the pod, and does not create the service. Differently writes the key the chart already reads, so a chart needs no change to its code. |

### What the comparison comes to

- **Nobody else in this list starts from the chart the author already
  ships and adds only a description.** Score, KubeVela's own components
  and Radius describe the workload again in their format. Helm, KubeVela's
  Helm component and Pulumi's Helm resource take the chart, without a
  portable statement of what it needs.
- **Most of the tools that provide dependencies leave the provider to a
  platform team.** That is right inside one company. An author shipping to
  many customers cannot count on each of them having one, so Differently
  ships the recipes.
- **The tools that keep everything reconciled need something running.**
  Differently chose a command that ends, and gave up continuous
  reconciliation for it.
- **None of them places or governs sandboxes.** That is what Differently
  already does, and the `sandboxes` need is where the two halves meet.

### Sources

Read on 2026-12-02.

- Helm: [charts](https://helm.sh/docs/topics/charts/), [hooks](https://helm.sh/docs/topics/charts_hooks/), [architecture](https://helm.sh/docs/topics/architecture/), [using Helm](https://helm.sh/docs/intro/using_helm/)
- Terraform: [modules](https://developer.hashicorp.com/terraform/language/modules), [backends](https://developer.hashicorp.com/terraform/language/backend), [sensitive data in state](https://developer.hashicorp.com/terraform/language/state/sensitive-data). OpenTofu: [modules](https://opentofu.org/docs/language/modules/), [ephemeral resources](https://opentofu.org/docs/language/ephemerality/ephemeral-resources/)
- OpenWork's modules: `infra/terraform/modules` in [different-ai/openwork](https://github.com/different-ai/openwork) at commit `cf47f55`, counted from a checkout
- Pulumi: [overview](https://www.pulumi.com/docs/iac/), [how Pulumi works](https://www.pulumi.com/docs/iac/concepts/how-pulumi-works/), [state and backends](https://www.pulumi.com/docs/iac/concepts/state-and-backends/), [secrets](https://www.pulumi.com/docs/iac/concepts/secrets/), [Pulumi YAML](https://www.pulumi.com/docs/iac/languages-sdks/yaml/), [Helm Release](https://www.pulumi.com/registry/packages/kubernetes/api-docs/helm/v3/release/)
- Alchemy: [home](https://alchemy.run), [compared with other tools](https://alchemy.run/compare), [state stores](https://alchemy.run/state-store), [secrets](https://alchemy.run/environments/secrets), [Helm charts](https://alchemy.run/kubernetes/objects/helm-charts), [the repository's README](https://github.com/alchemy-run/alchemy)
- Score: [documentation](https://docs.score.dev/docs/), [resource provisioners](https://docs.score.dev/docs/score-implementation/score-k8s/resources-provisioners/), [local state](https://docs.score.dev/docs/score-implementation/local-state/), [how Score differs](https://score.dev/blog/how-is-score-different-from-other-tools/) (a post from 2022), [CNCF](https://www.cncf.io/projects/score/)
- KubeVela: [documentation](https://kubevela.io/docs/), [Helm charts](https://kubevela.io/docs/tutorials/helm/), [core concepts](https://kubevela.io/docs/getting-started/core-concept/), [Terraform components](https://kubevela.io/docs/platform-engineers/components/component-terraform/), [how the Terraform controller works](https://kubevela.io/terraform/concepts/how-it-works/), [installation](https://kubevela.io/docs/installation/kubernetes/), [CNCF](https://www.cncf.io/projects/kubevela/)
- Radius: [documentation](https://docs.radapp.io/latest/), [concepts](https://docs.radapp.io/latest/concepts/), [recipe packs](https://docs.radapp.io/latest/concepts/recipe-packs/), [Terraform state](https://docs.radapp.io/latest/management/terraform-state/), [connections](https://docs.radapp.io/latest/applications/connections/), [AWS and Azure](https://docs.radapp.io/latest/aws-and-azure/), [CNCF](https://www.cncf.io/projects/radius/)
- Crossplane: [what is new in version 2](https://docs.crossplane.io/latest/whats-new/), [Compositions](https://docs.crossplane.io/latest/composition/compositions/), [managed resources](https://docs.crossplane.io/latest/managed-resources/managed-resources/), [connection details](https://docs.crossplane.io/latest/guides/connection-details-composition/), [CNCF](https://www.cncf.io/projects/crossplane/)
- Operators: [the operator pattern](https://kubernetes.io/docs/concepts/extend-kubernetes/operator/), [CloudNativePG](https://github.com/cloudnative-pg/cloudnative-pg)
- Porter: [bundles](https://porter.sh/docs/quickstart/bundles/), [mixins](https://porter.sh/docs/introduction/concepts-and-components/intro-mixins/), [credentials](https://porter.sh/docs/introduction/concepts-and-components/intro-credentials/), [CNCF](https://www.cncf.io/projects/porter/)
- Replicated: [introduction](https://docs.replicated.com/intro-replicated), [installing with Helm](https://docs.replicated.com/vendor/helm-install-overview), [adding database configuration](https://docs.replicated.com/vendor/tutorial-adding-db-config)
- Service Binding: [the specification](https://servicebinding.io/spec/core/1.1.0/)

## The opinions

Differently is an opinionated take. These are the opinions, and each one
closes a door on purpose.

1. **Standard tools over invented ones.** Helm installs the application and
   Terraform or OpenTofu creates cloud resources, because authors and
   customers already know them and can take them away. Differently's own
   format is one small file per side. If Differently went away, the
   customer would still hold a Helm release and Terraform state.
2. **Declarative over code.** `stack.yaml` is data with a fixed set of
   fields, and an unknown field is an error. That is what lets a chart be
   checked, diffed and shown on a screen without running it, and it is why
   a helper that writes the file may be code while the file itself may not.
3. **One reviewed recipe, not a menu.** For a need type on a cloud at a
   profile there is one product and one set of settings. The customer does
   not choose between Aurora and RDS. Someone who needs what a recipe
   leaves out, such as a customer-managed key or a read replica, runs their
   own and uses `existing:`.
4. **References, not values, for secrets.** A secret is `env:NAME` or
   `file:/path` in the file, and a key name in every output.
5. **Fail closed.** A chart that does not meet the contract is not
   deployed. An update the chart does not accept from the installed version
   is refused. A plan that would lose data is not applied. A need with no
   recipe is refused and never quietly replaced with a container.
6. **One file is the source of truth.** The console writes the file; the
   file does not follow the console.
7. **One chart, any platform.** The application runs on the target's
   Kubernetes cluster, or, with no cluster, on the cloud's container
   service: ECS on Fargate, Cloud Run or Container Apps. The chart is still
   the whole description: Differently renders it and turns what it renders
   into the platform's resources ([where a stack runs](platforms.md)). A
   chart that needs what only Kubernetes has, such as an operator, runs only
   on a cluster, and `differently chart check` says so.

### What Differently deliberately does not do

- **Replace the chart.** Differently has no workload format of its own, and
  does not turn a Compose file into Kubernetes resources. On a container
  service it translates the chart's own rendered objects, and refuses the
  ones the platform has no equivalent for rather than imitating
  Kubernetes.
- **Run the author's code** at check, diff or apply time, beyond what the
  chart's own containers do where the stack runs.
- **Bundle Terraform, OpenTofu or Helm.** It checks for them and shows the
  official install command.
- **Roll data back.** It takes the snapshot and names it.
- **Create DNS records**, or move data between clouds.
- **Keep a controller in the cluster that reconciles the application.**
  `apply` is a command that runs and ends. What it leaves behind is a Helm
  release, a Secret and Terraform state on a cluster, and Terraform state
  and the cloud's secrets on a container service.

## Status

As of **2026-12-02**, with the rows that changed since brought up to date
and marked with what changed them. "Merged" means on the `pre-release`
branch, in no release yet. Pull requests are in
[different-ai/differently](https://github.com/different-ai/differently/pulls).
The pages [deploy](deploy.md) and [chart contract](chart-contract.md)
describe the code in the open pull requests as built, because they travel
with it. Pull requests 249, 260, 263, 267, 269, 271, 272, 273 and 274 are one
chain, each stacked on the one before; 279 and 280 are stacked on its end.
[Verify on real accounts](verification.md) is the runbook for proving all of
this for real, cheapest step first. Its local steps have run, and its cluster
and managed database steps ran on Google Cloud on 2026-12-04
([the run](verification.md#run-on-google-cloud-december-4-2026)) and again on
2026-12-09 (Los Angeles)
([the run](verification.md#run-on-google-cloud-december-9-2026)); no step has
run on AWS or Azure.

| Piece | State | Proven on |
|---|---|---|
| Clusters from `differently.yaml` on AWS, Google Cloud and Azure, through generated Terraform run with the installed tool | Merged | Fakes of the tool and the cloud CLIs; the rendered files validated with OpenTofu and Terraform. Not run on a real account. |
| OpenSandbox installed on the cluster by `cloud apply` | Merged | Fakes of kubectl and Helm. Not run by `cloud apply` on a real cloud cluster ([verification](../guides/infrastructure-file.md#verification)). |
| Pools, policy, templates, organizations and projects through `differently apply` | Released in the file's older list form; version 2 of the file, which `stacks` needs, is merged | A released CLI against the released Docker host stack, 2026-11-27 ([setup file](../guides/setup-file.md)) |
| OpenWork's Workbot using sandboxes through Differently | Released | Run end to end on Azure VMs, 2026-10-29 ([guide](../guides/openwork.md)) |
| The needs engine and its recipes: MySQL on AWS, Google Cloud and Azure; Redis on AWS | Merged | A fake tool in tests. A live test against AWS exists and is off by default; no run of it is recorded. **Nothing created in a cloud.** |
| The chart contract, `differently chart check`, the examples | Pull request 249 | The example chart with real Helm in CI; OpenWork's chart from a checkout, read only |
| `stacks` in the setup file: the Secret, a container database, an existing database, Helm with the migration hook, updates and a failed migration | Pull request 260 | A kind cluster in CI, with a test chart of public images |
| Managed needs from `apply`, and the snapshot before an update | Pull request 263 | Fakes of the Terraform tool and the AWS CLI only |
| Fixes from the review and the cloud readiness checks: changed secret values noticed, the restart, Azure and Google Cloud network reading | Pull request 267 | Fakes; the Azure and Google Cloud network readers have no test |
| The same ingress and certificates on every cluster | Merged | A kind cluster, by hand and in a CI job. No cloud load balancer, no Let's Encrypt certificate. |
| The `ingress` block in `stack.yaml`: the class, the certificate annotation and the TLS names set on the chart | Pull request 271 | A fake cluster with real `helm template`; and with the cluster's ingress on kind, by hand, 2026-12-02 |
| A sign-in to a private registry, and a pull Secret for the chart | Pull request 269 | Fakes of Helm's sign-in and the cluster. No real private registry. |
| The runbook for verifying stacks on real accounts | Pull request 272 | Step 1 of 8 run |
| A managed database that leaves the file is never deleted; `apply` applies only the plan `diff` showed | Pull request 273 | Fakes |
| A context per Azure target and a target's Entra tenant | Pull request 278 | Fakes; rendered files validated |
| The local console's application editor | Merged: writes choices to the file and shows recipes. Does not read the chart's description and does not apply. | Tests, and the page in a browser with sample data |
| The console's page built from the chart's description: add a chart, the contract check, each need's state, review, apply | Pull request 279 | Tests against the example chart; not on a cloud |
| The `sandboxes` need | Built: `apply` makes the project and a key for it alone, and writes the key into the stack's Secret ([sandboxes for the application](deploy.md#sandboxes-for-the-application)) | Tests against the control plane in process; on GKE with OpenWork's runner on 2026-12-04 ([the run](verification.md#run-on-google-cloud-december-4-2026)) |
| The `objectStorage` need: the contract | Pull request 274, where `apply` refuses the stack | `chart check` with real Helm |
| The `objectStorage` need: an existing bucket, a container, an S3 bucket on AWS | Pull request 280 | Fakes; the rendered files validated. No bucket created. |
| The `objectStorage` need: a Cloud Storage bucket on Google Cloud over S3, the stack identity | The buckets change | Fakes, and `chart check` with real Helm; the rendered files validated. No bucket created. |
| The `objectStorage` need on Azure: Versity Gateway in front of a storage account | Pull request 364, on a cluster; on Container Apps the gateway is one more app of the stack, or a chart that lists `azure-blob` is given the account (pull request 355), as it is on AKS when every pod of the chart takes the stack identity. Refused from a bootstrap's runner, which may not assign the bucket's role | Fakes; the rendered files validated; the gateway against Azurite (`make bucket-gateway-check`). No storage account created. |
| PostgreSQL recipes on AWS, Google Cloud and Azure | Pull request 275 | A fake tool; the rendered files validated. Nothing created. |
| Redis on Google Cloud and Azure | Built: Memorystore for Valkey and Azure Managed Redis | A fake tool; the rendered files validated. Memorystore was created once, on 2026-12-04 ([the run](verification.md#run-on-google-cloud-december-4-2026)); nothing created on Azure. |
| Several Secrets for one chart | Built: a part of the description names a Secret of its own (`parts.NAME.secrets`), as OpenWork's runner, Workbot and computers do | A fake cluster with real `helm template`; on GKE on 2026-12-04, where `apply` wrote `openwork-computers` |
| Removing a stack | Built: `differently remove STACK`, one reviewed step: a snapshot, the deployment, its Secrets and its needs ([remove a stack](deploy.md#remove-a-stack)). Taking it out of the file still removes nothing | A fake cluster with the real Helm, a fake tool and fake cloud CLIs. Nothing removed on a cloud. |
| `secret:` references for a stack's secrets; External Secrets Operator | Not built | |
| One command for the cluster and the application | Not built: `cloud apply`, then `apply` | |
| An application on ECS, Cloud Run or Container Apps, with no cluster | ECS: pull request 354 ([on Amazon ECS](deploy.md#on-amazon-ecs)). Cloud Run: pull request 353 ([on Cloud Run](deploy.md#on-cloud-run)). Container Apps: pull request 355 ([on Azure Container Apps](deploy.md#on-azure-container-apps)) | ECS: a fake AWS CLI and OpenTofu, and the rendered files validated. Cloud Run: a fake `gcloud` and OpenTofu, and the recipe's files validated. Container Apps: a fake `az` and `tofu` with the real Helm, and the recipe's files validated. Nothing run on a cloud. |
| A managed need created on a real cloud | Run on Google Cloud: Cloud SQL for MySQL and Memorystore for Valkey on 2026-12-04 ([the run](verification.md#run-on-google-cloud-december-4-2026)) and 2026-12-09 ([the run](verification.md#run-on-google-cloud-december-9-2026)), and a Cloud Storage bucket with its HMAC key on 2026-12-09 ([the run](verification.md#run-on-kind-updates-and-limited-access-december-9-2026)). **Not run** on AWS or Azure. | |
| OpenWork deployed this way | Run on a cluster, on GKE: 0.18.76 from its published chart on 2026-12-04, with the description in [`examples/stacks/openwork`](../../examples/stacks/openwork/README.md) ([the run](verification.md#run-on-google-cloud-december-4-2026)), and 0.18.79, which carries its own `stack.yaml`, on 2026-12-09 with an update from 0.18.78 through OpenWork's signed feed ([the run](verification.md#run-on-google-cloud-december-9-2026)). **Not run** on AWS or Azure, or with no cluster. | |

## Open questions

These were discussed and are **not decided**, except where an item says a
decision is recorded. None is part of the plan above.

1. **A need provided by the customer's own Terraform module.** A `recipe:`
   on a need would point at a module with a standard set of outputs (host,
   port, a secret reference). It would let a customer keep their platform
   team's database module and still get the Secret written. Open: the
   output contract, and how much of `diff`'s plain-words summary survives.
2. **A published JSON Schema for `stack.yaml`**, for editors and for other
   tools to validate the file.
3. **A TypeScript helper that writes `stack.yaml`.** The file itself stays
   declarative, so it can still be checked without running the author's
   code. Open: whether a helper is worth a second thing to maintain.
4. **A command that drafts a description from a chart**, by reading its
   values and what it renders. OpenWork's was written by hand; a draft
   would still need the author's answers about migrations.
5. **Providing a need with a Crossplane resource** where a customer already
   runs Crossplane, in place of Terraform.
6. **Object storage on Azure.** Azure Blob Storage has no S3 protocol.
   Pull request 280 records a decision: a storage account behind an S3
   gateway, Versity Gateway, that Differently runs beside the stack. It is
   now the next change. Still to establish: that the gateway reaches the
   storage account with the stack identity and no account key, and how
   faithful it is to S3.
7. **`objectStorage` and Differently's own storage.** Pull request 280 found
   that a project's [storage allocation](../guides/storage-allocations.md)
   cannot meet the need as it is: its data is reached through Differently's
   file API, and nothing hands out S3 credentials. It records the direction
   as the reverse, Differently's own storage pools made by the same bucket
   recipe, which is not built. The two now read the same rules from
   `internal/buckets` (default soft delete, unfinished uploads, Cloud
   Storage's soft delete range and object role).
8. **Several Secrets, or one.** Whether the description learns to name
   several Secrets, or the contract asks a chart to read one.
9. **What OpenWork's migrations allow.** Its description says `rolling:
   false` and `reversible: false` because nobody has said otherwise. Only
   OpenWork can answer.
