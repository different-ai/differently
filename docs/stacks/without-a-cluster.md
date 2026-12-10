# Deploy an application with no cluster

| | |
|---|---|
| Status | Built for AWS, Google Cloud and Azure, and tested against fakes of each cloud's tools with the real Helm. None of the three has run in a real cloud account. |
| For | Someone with a Helm chart that meets [the chart contract](chart-contract.md) and an AWS, Google Cloud or Azure account, who does not want to run Kubernetes. |

Differently deploys an application from its Helm chart into your own cloud
account. With no Kubernetes cluster there, the application runs on the
cloud's own container service: Amazon ECS on AWS Fargate, Google Cloud Run
or Azure Container Apps. The chart is the same one a cluster would run.

The steps are the same on every cloud:

1. Write one file: the target (your account and a location) and the stack
   (the chart and its version).
2. `differently cloud apply` gives the target a network and a bucket for
   Terraform's state. It makes no cluster.
3. `differently diff` shows what deploying the stack would create.
   `differently apply` creates it, runs the chart's migration, and starts
   the services. It also puts one small scheduled job on the target, the
   [health job](platforms.md#the-health-job), which `diff` lists with every
   right its identity gets.
4. Point your DNS at the address `apply` prints, or add a
   [DNS entry](../guides/dns.md#point-a-zone-at-a-stack) that names the
   stack and let `differently cloud dns apply` write its records.

Every step creates billable resources in your account, such as a NAT
gateway, a load balancer, always-running instances and managed databases.
Nothing is created until you run `apply`, and both `diff` commands change
nothing.

## Before you start

- **The CLI.** `curl -fsSL https://different-ai.github.io/differently/install.sh | sh`
  ([quickstart](../guides/quickstart.md)). A file that holds only `targets`
  and `stacks` needs no Differently server.
- **`helm`**, which renders the chart, and **`tofu` or `terraform`** 1.11.1
  or later. `differently tools` says which are installed and how to install
  one that is missing. No `kubectl`.
- **Your cloud's CLI, signed in**: `aws`, `gcloud` or `az`.
  `differently discover` says whether the signed-in account can use its
  container service.
- **A chart that can run there.** `differently chart check PATH` ends with
  a line for each platform:

  ```text
  Where it can run (https://different-ai.github.io/differently/docs/stacks/platforms/):
    cluster          can run
    ecs              can run
    cloud-run        can run
    container-apps   can run
  ```

  A platform the chart cannot run on says `cannot run`, with each object
  that keeps it off, and a `note:` line under a platform says what works
  differently there
  ([what a chart may contain](platforms.md#what-a-chart-may-contain)).

## The file

`differently.yaml`, in a folder of its own:

```yaml
version: 2
installation: acme

targets:
  prod:
    cloud: aws                 # aws, gcp or azure; each section below shows its own
    account: "123456789012"
    location: us-east-1

stacks:
  notes:
    release: oci://registry.example.com/charts/notes
    version: 1.4.2             # or a range, such as ^1.4.0
    target: prod
    profile: small
    inputs:
      address: notes.acme.com
```

A stack runs with no cluster when all of this holds
([the rules](platforms.md#what-the-customer-writes)):

- the target has no Kubernetes cluster, and the installation does not run
  OpenSandbox (`runtime.opensandbox`), which needs one;
- it has no `egress`, because outbound rules are a NetworkPolicy, which only
  a cluster keeps;
- its chart can run on the target's container service.

Otherwise the stack runs on a cluster, and `differently cloud apply` plans
one for the target. `diff` says which rule chose. To choose yourself, write
`runsOn: ecs`, `cloud-run`, `container-apps` or `cluster` in the stack.

One thing is refused and never given a cluster. It is `updates.auto` with
the default `updates.runner: cluster`, which is an updater that runs in a
cluster. The refusal names the two ways on, `updates.runner: external` or
`runsOn: cluster` ([a new version](#after-the-first-deploy)).

The `small` and `production` profiles give each database, cache and bucket
the chart needs as the cloud's own managed service
([needs](deploy.md#needs)). So does `evaluation` here, at each service's
smallest size, because a container service runs no database beside the
application.
To use one you already run, give its connection as a reference:
`needs: {database: {existing: env:NOTES_DATABASE_URL}}`.

## On AWS: ECS on Fargate

```yaml
targets:
  prod: {cloud: aws, account: "123456789012", location: us-east-1}
```

**The target.** `differently cloud diff` reads the account and changes
nothing:

```text
prod (aws 123456789012): no cluster
  gets its network and state bucket, and no cluster: its stacks (notes) run on Amazon ECS on AWS Fargate, and no rule needs a cluster
  network: its own network, created without a cluster, for Amazon ECS on AWS Fargate and the stacks' needs
  > create network (VPC) 10.42.0.0/16
  > create 4 subnets
  > create NAT gateway
```

`differently cloud apply --yes` creates them. To use a VPC, an ECS cluster
or a load balancer's listener you already have, name them under the
target's `network` and `existing`
([a target without a cluster](../guides/infrastructure-file.md#a-target-without-a-cluster)).

**The stack.** `differently diff`:

```text
+ stack/notes
    runs on: ecs (rule 4: no earlier rule puts target prod's stacks on a cluster, so they run on AWS's container service)
    chart oci://registry.example.com/charts/notes 1.4.2 on target prod (ECS cluster acme-prod in us-east-1)
    …
    ECS cluster acme-prod: (none) → created, for the target's stacks
    host notes.acme.com: a certificate is requested from ACM, issued once its DNS record is in place
    ECS service acme-prod-notes-web: 0.25 vCPU, 512 MiB, 1 task(s)
    migration: a task of 0.25 vCPU and 512 MiB, run once before the services move
    hosts notes.acme.com: on a load balancer of the stack's own
+ health job/prod
    an ECS task that EventBridge Scheduler runs, every 15 minutes, reads the health of stack notes on Amazon ECS on AWS Fargate and writes it beside each stack's state (…); it calls nothing outside the account
    …
2 to apply.
```

`differently apply` prints each step as it runs. Two of them wait for you:

```text
  The certificate for notes.acme.com waits for this DNS record: _3f2a….notes.acme.com CNAME _9c1e….acm-validations.aws
  Point notes.acme.com at the load balancer acme-prod-notes-1234567890.us-east-1.elb.amazonaws.com too (a CNAME, or an alias record): it answers there once the certificate is issued
  Waiting for ACM to issue it (up to 40 minutes). A dns entry that names the stack makes this record and the one to the load balancer in one review: differently cloud dns diff, then apply, in another terminal
  …
  Running the migration
  Moving notes to 1.4.2
  Reached at acme-prod-notes-1234567890.us-east-1.elb.amazonaws.com: point the DNS of notes.acme.com there (a CNAME, or an alias record; a dns entry that names the stack makes them)
```

**DNS.** Create both records while `apply` waits: the validation record
and the CNAME or alias record to the load balancer, which `apply` makes
before it waits, with no listener until the certificate is issued. With a
DNS entry that names the stack, `differently cloud dns diff` and `apply`
write both in one review, a Route 53 alias at a zone's apex.

**You need** rights to create the VPC, ECS, load balancer, IAM role, ACM,
Secrets Manager and CloudWatch Logs resources in the account.
[On Amazon ECS](deploy.md#on-amazon-ecs) has every step and what goes
where.

## On Google Cloud: Cloud Run

```yaml
targets:
  prod: {cloud: gcp, account: acme-prod, location: us-central1}
```

**The target.** `differently cloud diff`:

```text
prod (gcp acme-prod): no cluster
  gets its network and state bucket, and no cluster: its stacks (notes) run on Google Cloud Run, and no rule needs a cluster
  network: its own network, created without a cluster, for Google Cloud Run and the stacks' needs
```

`differently cloud apply --yes` turns on the APIs the network needs and
creates it. To use a network you already have, Shared VPC included, name it
under the target's `network`
([its own network or an existing one](../guides/infrastructure-file.md#its-own-network-or-an-existing-one)).

**The stack.** `differently diff` shows the chart's side, then what
OpenTofu or Terraform would create in the project:

```text
+ stack/notes
    runs on: cloud-run (rule 4: no earlier rule puts target prod's stacks on a cluster, so they run on Google Cloud's container service)
    chart oci://registry.example.com/charts/notes 1.4.2 on target prod (Cloud Run, project acme-prod, us-central1)
    …
    cloud run: create google_cloud_run_v2_service.notes_web
    cloud run: create google_cloud_run_v2_job.notes_migrate
    …
    addresses: notes.acme.com, through one load balancer; apply prints the DNS records to make
+ health job/prod
    a Cloud Run job that Cloud Scheduler starts, every 15 minutes, reads the health of stack notes on Google Cloud Run and writes it beside each stack's state (…); it calls nothing outside the account
    …
2 to apply.
```

`differently apply` ends with the record to make:

```text
  Running the migration notes-migrate and waiting for it
  …
  Reached through the load balancer at 203.0.113.7. Make these DNS records (a dns entry that names the stack makes them); the certificate is issued once they point there:
    notes.acme.com A 203.0.113.7
```

**DNS.** Create the A record, or let a DNS entry that names the stack
write it. Google issues the certificate once it points at the load
balancer, and `apply` does not wait for it.

**You need** rights to create Cloud Run services and jobs, the load
balancer, Secret Manager secrets and service accounts in the project, and
`iam.serviceAccounts.actAs` on the stack identity, which `diff` names.
[On Cloud Run](deploy.md#on-cloud-run) has every step and what goes where.

## On Azure: Container Apps

```yaml
targets:
  prod:
    cloud: azure
    account: 00000000-0000-0000-0000-000000000000   # the subscription
    location: westeurope
    resourceGroup: acme-prod                        # required: the stack's apps are made in it
```

**The target.** `differently cloud diff`:

```text
prod (azure 00000000-0000-0000-0000-000000000000): no cluster
  gets its network and state bucket, and no cluster: its stacks (notes) run on Azure Container Apps, and no rule needs a cluster
  network: its own network, created without a cluster, for Azure Container Apps and the stacks' needs
```

`differently cloud apply --yes` registers the resource providers the
network needs and creates it, with a subnet for Container Apps. To use a
virtual network or a Container Apps environment you already have, name
them under the target's `network` and `existing`
([a target without a cluster](../guides/infrastructure-file.md#a-target-without-a-cluster)).

**The stack.** `differently diff`:

```text
+ stack/notes
    runs on: container-apps (rule 4: no earlier rule puts target prod's stacks on a cluster, so they run on Azure's container service)
    chart oci://registry.example.com/charts/notes 1.4.2 on target prod (Azure Container Apps, environment differently-prod)
    …
    Container Apps environment differently-prod: made for target prod in subnet …, shared by its stacks
    key vault dfy-567c01aa6d6366b22655: made for the stack's secrets, read by its apps through Key Vault references
    app notes-web: made from notes-web, public, HTTPS only, 2 replicas
    job notes-migrate: made from Job notes-migrate, run before the apps change
    host notes.acme.com: its DNS records are known once app notes-web exists; apply again after this one to see them
+ health job/prod
    a Container Apps job with a schedule trigger, every 15 minutes, reads the health of stack notes on Azure Container Apps and writes it beside each stack's state (…); it calls nothing outside the account
    …
2 to apply.
```

`differently apply` creates the apps, which answer at their own address,
and prints the records Azure checks before it issues a certificate:

```text
  host notes.acme.com: make DNS records CNAME notes.acme.com → notes-web.<environment>.westeurope.azurecontainerapps.io and TXT asuid.notes.acme.com → <verification ID> (a dns entry that names the stack makes them), then apply again to add the host and its managed certificate
```

**DNS.** Create both records, or let a DNS entry that names the stack
write them, then run `differently apply` again. It adds the host with a
managed certificate.

**You need** Owner on the resource group, or Contributor with Role Based
Access Control Administrator, and Key Vault Secrets Officer on it, which
Owner alone does not give. `apply` writes the stack's secrets to its vault.
[On Azure Container Apps](deploy.md#on-azure-container-apps) has every
step and what goes where.

## After the first deploy

- **A new version.** Change `version` and run `differently diff`, then
  `differently apply`. The migration runs first. If it fails, the old
  version keeps serving. A change that stops the application for a while is
  shown on a `downtime:` line and applied only when you accept it
  ([downtime](deploy.md#downtime)).
- **New versions without editing the file.** Write a
  [range](updates.md#choose-a-range) such as `^1.4.0`. The first `apply`
  installs the newest version the range allows and later ones keep it.
  `differently update` moves the stack to the newest one, through the same
  steps, then watches it and goes back when that is safe. To have a
  schedule of yours do it, set `updates.auto: true` with
  `updates.runner: external` and run `differently update --due` there. It
  acts inside the stack's window and only from the chart's signed feed
  ([on a machine of yours](updates.md#on-a-machine-of-yours)).
- **Is it healthy?** `differently status` prints each stack's health and
  exits with an error when one is not. It reads what the target's health
  job wrote, every 15 minutes, to the target's state bucket. For a stack
  with a range whose chart has a signed feed, the job also says when an
  update is ready. It takes none
  ([the health job](platforms.md#the-health-job)).
- **See the steps before they run.** `differently render notes --out DIR`
  writes what `apply` would do as a folder, with no secret value
  ([render](render.md)).
- **Deploy from a repository.** `differently setup ci github` writes a
  GitHub Actions workflow that posts `differently diff` on each pull
  request and runs `differently apply` on each merge. It signs in with
  GitHub's OIDC token, so no cloud key is stored. A stack is deployed by CI
  or kept current by `updates.auto`, never both
  ([deploy stacks from GitHub Actions](ci.md)).
- **In a browser.** `differently console` shows the same plan, its price
  and what is deployed ([from the local console](deploy.md#from-the-local-console)).
- **More than this page says.** [Where a stack runs](platforms.md) has how
  each chart object becomes the platform's own resource, and
  [deploy an application](deploy.md) has needs, secrets, registries and
  buckets.

## Where it stops

- **No real account yet.** ECS, Cloud Run and Container Apps are tested
  against fakes of `aws`, `gcloud`, `az` and OpenTofu, with the real Helm,
  and their Terraform passes `validate`. None has deployed a stack in a
  real cloud account, so the first real run may find what a fake cannot
  show ([what was checked](platforms.md#status)).
- **A chart must translate.** A StatefulSet, a DaemonSet, a custom
  resource and the other objects only Kubernetes has keep a chart on a
  cluster, and `chart check` names each one. Each container service also
  refuses a few things of its own, such as init containers on Cloud Run and
  exec probes on Container Apps
  ([the list](platforms.md#what-each-container-service-does-not-take)).
- **Differently runs no updater in the account.** A person runs
  `differently update`, or a schedule of yours runs `differently update
  --due`, with that person's or that schedule's access. The updater as the
  container service's own scheduled job is not built, so `updates.auto`
  with the default `runner: cluster` is refused
  ([updates](platforms.md#updates)).
- **No `egress`.** A stack with outbound rules runs on a cluster.
- **Removing is a command.** Taking a stack out of the file removes
  nothing; [`differently remove`](deploy.md#remove-a-stack) takes it away
  in one reviewed step. Its volume or share, their backups and its logs
  stay: on ECS until `differently cloud destroy`, on Cloud Run and
  Container Apps in the account.
- **DNS writes are reviewed.** `apply` prints the records. A DNS entry
  that names the stack writes them in a zone at Cloudflare, Vercel,
  Route 53, Cloud DNS or Azure DNS, one review per zone, and never deletes
  one ([point a domain at an application](../guides/dns.md)).
- **Sandboxes.** An application that starts sandboxes gets them from the
  installation's pools. OpenSandbox, the private runtime, needs a cluster
  ([sandboxes](platforms.md#sandboxes)).
