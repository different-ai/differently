# Google Cloud readiness for the first real run (2026-12-02)

**A review, not a feature.** Differently is about to deploy an application
(OpenWork) with the cloud resources it needs onto Google Cloud for the first
time. This page lists what would make that first run fail, found before any
money was spent, and the checks to do first.

Nothing was created in any cloud and no command here used an account. Each
finding is marked:

- **Run**: reproduced on this machine with OpenTofu 1.13.11 and Terraform
  1.17.3, each in its own folder, with `hashicorp/google` 8.12.0 (`init`,
  `validate`, the provider's schema), with `gcloud` 567.0.0's built-in help,
  or by reading the code. The two tools agreed except where
  [they differ](#where-opentofu-and-terraform-differ).
- **Docs**: read in the provider's, a module's or Google Cloud's current
  documentation, linked beside it.
- **Unconfirmed**: expected from experience or from one side of the
  documentation only; a real Google Cloud project is needed to settle it.

No linter (`tflint`) was available.

What was reviewed: the cluster Differently renders today
(`cmd/differently/infra_render.go`, `install_cluster.go`,
`examples/infrastructure/infra/gcp/main.tf`); the recipes design
([PR 247](https://github.com/different-ai/differently/pull/247)) and the
standards review
([PR 246](https://github.com/different-ai/differently/pull/246)); and the two
branches being built, as they stood on 2026-12-02: the Terraform engine
(`internal/needs`, AWS only so far) and stacks over Helm (`internal/chart`).
No Google Cloud recipe had been written yet, so the recipe findings are
against the design and the modules it names.

## Since this review

The findings below describe the code as it stood on the morning of
2026-12-02, when clusters on Google Cloud went through Infrastructure
Manager and no Google Cloud recipe existed. The same day's changes answered
most of them. This section is the current state; the findings are kept as
the record of why.

| Finding | Now |
| --- | --- |
| A1, the sign-in | Fixed for clusters: the tool is given an access token from the `gcloud` sign-in, unless the environment already holds Google credentials ([PR 266](https://github.com/different-ai/differently/pull/266)). Fixed for needs too: a managed database or cache plans and applies with the same token, found missing in a live rehearsal on GKE when `differently diff` asked for `gcloud auth application-default login` after `cloud apply` had worked without it. |
| A2, the GKE auth plugin | Fixed: `cloud apply` offers the install as a step. |
| A3, the backend's settings | Fixed: `bucket` and `prefix`, and the preview replaces whichever backend the cloud uses (PR 262). |
| A4, the bundled MySQL | Fixed on the stacks branch (`subPath: mysql`); not on `pre-release` yet. |
| B1, the edition | Fixed: `edition = "ENTERPRISE"`. |
| B2, passwords in state | Fixed for the application's user: write-only arguments to the user and to Secret Manager, the module's own user off. **Open:** nothing sets a root password, so `root@%` has none inside the private network. |
| B3, B4, the module's defaults | Fixed: one more backup than days of logs, no public address, both deletion switches set together. |
| B5, the service connection policy | The MySQL recipe makes its own endpoint, so it needs none. The Redis recipe in [PR 283](https://github.com/different-ai/differently/pull/283) creates one in the stack's state; the collision between two stacks on one target was not traced there. |
| B6, the host and TLS | Settled as `required` with the endpoint's address. |
| B7, B8, Valkey | PR 283 writes the provider's own resource, not the module, and reads the token with `gcloud`. The command's name and output are still unconfirmed and need a first real run. |
| C1 to C4, the cluster | Fixed (PR 266): the default pool is created and removed, the cluster has its own network and subnet, nodes run as their own service account with the one role, and APIs are enabled with `gcloud` first. |
| C6, cluster state | Fixed: the cluster's state is in the target's bucket. |
| The two-tool lock file | Not shipped: providers float within their pins, as PR 262 says. |

Three things this pass found in the new code:

- **Raising `storageGiB` later does nothing.** The Google module ignores
  changes to the disk's size (`ignore_changes = [settings[0].disk_size]`),
  so the override applies only when the database is created. *Run (read).*
- **A Cloud SQL backup is restored by its number, not its description.**
  The snapshot step reports the description it gave the backup; the restore
  command it prints takes the ID. The person needs
  `gcloud sql backups list --instance=NAME` between the two. *Run*
  (`gcloud` help).
- **The roles to run the cluster file grew.** It now creates a network, a
  service account and a role binding, so the person or pipeline also needs
  `roles/iam.serviceAccountAdmin` and
  `roles/resourcemanager.projectIamAdmin`. *Unconfirmed* as a set.

Validated on both tools at this point (`fmt -check`, `init`, `validate`;
OpenTofu 1.13.11 and Terraform 1.17.3): the new cluster file
(`examples/infrastructure/infra/gcp/main.tf`, with one deprecation warning
for `remove_default_node_pool`), the MySQL rendering on `pre-release`
(`internal/needs/testdata/mysql-gcp-production`), and the Redis and
PostgreSQL renderings of PR 283. All pass. The needs configurations resolve
`hashicorp/google` 7.46.2 and the cluster file 8.12.0; they are separate
configurations, so the two pins do not meet.

## Summary

*As found that morning; see above for what has changed.*

The cluster file Differently renders is valid and resolves a current
provider. The first run would still stop in five places, in this order:

1. No application-default credentials on the machine: the state backend
   fails at `init` ([A1](#a1)).
2. `kubectl` and `helm` cannot reach GKE without `gke-gcloud-auth-plugin`,
   which is not installed here and which only the install wizard checks
   ([A2](#a2)).
3. The state backend settings copied from AWS are refused by the Cloud
   Storage backend ([A3](#a3)).
4. The Cloud SQL recipe as designed either lands on the wrong edition, fails
   the module's own validation, or keeps a password in state ([B1](#b1) to
   [B3](#b3)).
5. The bundled MySQL does not start on a GKE disk ([A4](#a4)).

Redis on Memorystore for Valkey cannot hand a password to the application
with today's released provider or the `gcloud` installed here ([B7](#b7)).

## Findings

### Blocks the first run

<a id="a1"></a>**A1. The provider and the state backend do not use the
`gcloud` sign-in.** They use application-default credentials, which
`gcloud auth login` does not create. With none, `init` fails:
`storage.NewClient() failed: dialing: credentials: could not find default
credentials`. This machine has no application-default credentials file.
*Run.* Two fixes, either is enough:

- Tell the person: `gcloud auth application-default login`, and recognise
  that error text so the refusal names the command.
- Or pass `GOOGLE_OAUTH_ACCESS_TOKEN` to the tool, from
  `gcloud auth print-access-token --account=IDENTITY`. Both the provider
  and the backend read it ([provider reference](https://registry.terraform.io/providers/hashicorp/google/latest/docs/guides/provider_reference),
  [gcs backend](https://opentofu.org/docs/language/settings/backends/gcs/);
  *Docs*). It needs no second sign-in and makes the target's `identity`
  apply, which application-default credentials ignore. The token lasts one
  hour; a first apply with a highly available database can approach that
  (*Unconfirmed*).

With a person's sign-in, some APIs also refuse a call that names no quota
project. Set `user_project_override = true` and `billing_project` to the
target's Google Cloud project in the provider block
([quota project](https://cloud.google.com/docs/quotas/quota-project);
*Docs*; which of the APIs used here need it is *Unconfirmed*).

<a id="a2"></a>**A2. `gke-gcloud-auth-plugin` is missing.** After
`gcloud container clusters get-credentials`, every `kubectl` and `helm` call
needs it ([cluster access](https://cloud.google.com/kubernetes-engine/docs/how-to/cluster-access-for-kubectl);
*Docs*). `gcloud components list` reports it as not installed here, and only
the install wizard looks for it; `differently cloud apply` and the stacks
branch do not. *Run.* Fix: check for it before any cluster call on a Google
Cloud target; install with `gcloud components install gke-gcloud-auth-plugin`.

<a id="a3"></a>**A3. The Cloud Storage backend takes `bucket` and `prefix`,
nothing else from the AWS shape.** `key` is refused at `init` ("An argument
named "key" is not expected here"). There is no `region`, `encrypt` or
`use_lockfile`; locking is built in. The state object is
`<prefix>/default.tfstate`, so the prefix should be `stacks/<stack>/needs`.
*Run.* In the engine as it stands, the preview plan also replaces the literal
text `backend "s3" {}`, which will not match on Google Cloud. *Run (read).*

<a id="a4"></a>**A4. The bundled MySQL mounts its volume at the data
directory.** A GKE disk is a fresh ext4 file system whose root holds
`lost+found`, and `mysqld --initialize` aborts when the data directory is not
empty. `internal/chart/incluster.go` mounts the claim at `/var/lib/mysql`
with no `subPath`. *Unconfirmed* (well known; local clusters hide it because
their volumes are plain directories). Fix: `subPath: mysql`, as the
Kubernetes
[StatefulSet example](https://kubernetes.io/docs/tasks/run-application/run-replicated-stateful-application/)
does.

### Blocks a recipe

<a id="b1"></a>**B1. MySQL 8.4 defaults to the Enterprise Plus edition.**
Created without an edition, a MySQL 8.4 instance is Enterprise Plus
([editions](https://cloud.google.com/sql/docs/mysql/editions-intro); *Docs*),
which does not take the `db-custom-1-3840` class the recipe chooses. The
Google module's `edition` defaults to null. Set `edition = "ENTERPRISE"`.

<a id="b2"></a>**B2. The Google module cannot keep a password out of state.**
`terraform-google-modules/sql-db` 28.4.0 has only `root_password`, which is
stored, and `enable_default_user` defaults to true and writes a generated
password into state. The provider has what the design asks for:
`root_password_wo` on the instance, `password_wo` on `google_sql_user` and
`secret_data_wo` on `google_secret_manager_secret_version`. *Run* (schema of
8.12.0; a configuration using all three validates). This answers two items
the recipes design left unverified. With no root password at all,
`root@%` has none.

<a id="b3"></a>**B3. The module refuses the `small` and `evaluation` backup
settings.** Its validation requires `retained_backups` to be greater than
`transaction_log_retention_days`, whose default is 7. `backupDays: 7`
fails ("backup retention should be > transaction log retention"), and
`backupDays: 1` has no valid value. *Run.*

**B4. The module's other defaults are the opposite of the recipe.**
`ipv4_enabled = true` (a public address), `availability_type = "REGIONAL"`,
maintenance track `canary`, and two deletion switches that disagree
(`deletion_protection` true in Terraform, `deletion_protection_enabled`
false in the API). `evaluation` must turn both off or destroy fails. *Run
(read).*

**B5. Private Service Connect needs an endpoint and a name, and a policy
that is one per network.** The module only switches Private Service Connect
on. Cloud SQL can create the endpoint and its DNS record itself
(`psc_auto_connections`, `psc_auto_dns_enabled`), given a service connection
policy for class `google-cloud-sql` on the cluster's network
([Private Service Connect for Cloud SQL](https://cloud.google.com/sql/docs/mysql/configure-private-service-connect);
*Docs*, and *Run* for the arguments). Memorystore requires such a policy for
class `gcp-memorystore`, and a policy is unique per Google Cloud project,
network, region and service class
([networking](https://cloud.google.com/memorystore/docs/valkey/networking);
*Docs*). Two stacks on one target that each create it in their own state
collide on the second. The policy belongs to the target, beside the cluster,
or the recipe must adopt one that exists. The recipe's network inputs on
Google Cloud are the network and one subnet in the target's region, not
security groups.

**B6. `verify-full` needs the instance's DNS name as the host.** With the
per-instance certificate authority, name verification works only for Private
Service Connect instances and only by DNS name
([TLS](https://cloud.google.com/sql/docs/mysql/configure-ssl-instance);
*Docs*). Hand out `dns_name` as `host`, which needs the record from B5, or
hand out `required` with the address. Also, `server_ca_cert` is marked
sensitive: a root output that contains it fails OpenTofu's validation
("Output refers to sensitive values") unless wrapped in `nonsensitive()`.
Terraform's `validate` accepts the same file. *Run.*

<a id="b7"></a>**B7. Memorystore for Valkey cannot hand over its token
today.** `google_memorystore_auth_token` is not in provider 8.12.0. *Run.*
The documented commands that read a token
(`gcloud memorystore instances token-auth-users auth-tokens list`;
[token authentication](https://cloud.google.com/memorystore/docs/valkey/manage-basic-auth);
*Docs*) are not in `gcloud` 567.0.0 installed here. *Run.* The recipe either
waits, requires a newer `gcloud` and checks its version, or starts without
authentication inside the private network for `evaluation` only.

**B8. Three module defaults break the Valkey recipe.**
`terraform-google-modules/memorystore` 16.4.1: `shard_count` defaults to 3
and must be 1 with `CLUSTER_DISABLED`; `node_type` takes upper-case names
(`CUSTOM_PICO`, `STANDARD_SMALL`, `HIGHMEM_MEDIUM`), not the lower-case ones
in the design; and the endpoint needs `service_connection_policies` or an
existing policy (B5). The module also pulls a second module
(`project-factory` 18.4.0) and prints two deprecation warnings. *Run.*
Which entry of `endpoints[0].connections` is the primary on port 6379 is
*Unconfirmed*.

### Fails in some Google Cloud projects

**C1. A cluster with no default node pool needs a recent GKE.** The rendered
file sets `initial_node_count = 0`. The provider documents that this skips
the default pool only on GKE 1.36.4-gke.1469000 or later; older versions
need `initial_node_count = 1` with `remove_default_node_pool = true`
([`google_container_cluster`](https://registry.terraform.io/providers/hashicorp/google/latest/docs/resources/container_cluster);
*Docs*). The file's own pool is named `default-pool`, the name a default
pool would take. Which version the `REGULAR` channel serves in a region today
is *Unconfirmed*; the checklist reads it.

**C2. No network is named.** Both the rendered file and the `gcloud` path
put the cluster in the Google Cloud project's `default` network. One
whose organization enforces `compute.skipDefaultNetworkCreation` has none,
and creation fails. *Unconfirmed* (not run).

**C3. Nodes run as the Compute Engine default service account.**
Organizations created since 2024 enforce
`iam.automaticIamGrantsForDefaultServiceAccounts`
([secure by default](https://cloud.google.com/resource-manager/docs/secure-by-default-organizations);
*Docs*), which leaves that account with no roles; nodes then lack what GKE
needs for logs, metrics and image pulls
([node service accounts](https://cloud.google.com/kubernetes-engine/docs/how-to/service-accounts);
*Docs*). Grant it `roles/container.defaultNodeServiceAccount`, or render a
node service account with that role.

**C4. The roles the refusal names are not enough.** `cloud apply` asks for a
service account with `roles/config.agent` and `roles/container.admin`. The
rendered file also enables an API (`roles/serviceusage.serviceUsageAdmin`)
and creates nodes that run as a service account
(`roles/iam.serviceAccountUser` on it; same page as C3, *Docs*).

**C5. A regional location triples the nodes.** `nodes.count` is per zone.
Two `e2-standard-4` nodes in three zones are 24 vCPU and 600 GB of boot
disk, which can exceed the regional quotas of a new Google Cloud project. *Unconfirmed.*

**C6. Running the tool directly leaves cluster state in the cache.** The
rendered file's hint is `tofu init && tofu apply`, with no backend. The
state then sits in the folder the vocabulary calls always safe to delete.
A cluster applied this way needs the target's state bucket. *Run (read).*

### Worth knowing

- **The rendered cluster file is sound.**
  `examples/infrastructure/infra/gcp/main.tf` passes `init` and `validate`
  on OpenTofu 1.13.11 and Terraform 1.17.3 and resolves `hashicorp/google`
  8.12.0. *Run.* (That file was the one deployed through Infrastructure
  Manager, which clusters no longer use.)
- **Enable APIs before the first plan**, with `gcloud services enable`, not
  with `google_project_service` in the same configuration: a create right
  after enablement often fails while it propagates. *Unconfirmed.*
- **State bucket.** Bucket names are global and may not contain `google` or
  begin with `goog`
  ([naming](https://cloud.google.com/storage/docs/buckets#naming); *Docs*).
  `--uniform-bucket-level-access`, `--public-access-prevention`,
  `--versioning` and `--update-labels` exist as the design assumes. *Run*
  (`gcloud` help).
- **Snapshots cannot be named on Cloud SQL.**
  `gcloud sql backups create --instance=NAME --description=TEXT` returns a
  numeric ID; that ID is what `gcloud sql backups restore ID
  --restore-instance=NAME` takes. *Run* (`gcloud` help). The engine's
  snapshot step builds a name and treats errors as AWS's.
- **Valkey has scheduled backups.** The provider has
  `automated_backup_config` with a start hour and a retention. *Run*
  (schema). The design left this unverified, so `backupDays` can be an
  override on Google Cloud.
- **Maintenance window.** Cloud SQL's `day` is 1 to 7 with Monday as 1:
  "Sunday 03:00" is day 7, hour 3. *Docs.*
- **Providers.** With the Google modules the configuration needs `google`,
  `google-beta`, `random` and `null`; hand-written it needs `google` and
  `random`. *Run.*
- **Private services access is not needed.** The recipes use Private Service
  Connect, so there is no peering range to allocate and no
  `servicenetworking` connection to remove later.

## Where OpenTofu and Terraform differ

Every configuration here gave the same result on both tools: the rendered
cluster file, Cloud SQL hand-written and over the module, Valkey over the
module, the module's backup validation, the backend refusing `key`, and the
missing-credentials error, word for word. Two things differ. *Run.*

- **A sensitive value in a root output.** OpenTofu's `validate` refuses it;
  Terraform's `validate` passes the same file (whether its `plan` then
  refuses was not run). A recipe test that runs only `terraform validate`
  would miss it. Run both, as the recipes design asks.
- **One lock file does not serve both.** This settles the design's open
  question 11. The tools record providers under different registry names.
  Terraform, given OpenTofu's `.terraform.lock.hcl`, replaces its entries
  with its own. OpenTofu, given Terraform's, keeps the versions and replaces
  the checksums. With `-lockfile=readonly`, each refuses the other's file
  ("Provider dependency changes detected"). So a generated lock file must be
  written by the tool that will run, per target, and never passed read-only
  to the other; or none is generated and the exact provider versions are
  pinned in `required_providers`.

## What a chart meets on GKE

- **Storage.** The default class is `standard-rwo`: a balanced disk,
  `ReadWriteOnce`, bound to one zone when the pod is scheduled
  ([persistent volumes](https://cloud.google.com/kubernetes-engine/docs/concepts/persistent-volumes);
  *Docs*). A claim for `ReadWriteMany` stays pending unless the Filestore
  driver is enabled, which Differently's cluster does not do.
- **Addresses.** The cluster has GKE's own ingress controller and nothing
  else: no `nginx` class, no certificate manager, no DNS automation. An
  Ingress with no class gets an external Application Load Balancer, after
  some minutes, with a health check taken from the readiness probe and no
  certificate unless the chart supplies one
  ([GKE Ingress](https://cloud.google.com/kubernetes-engine/docs/concepts/ingress);
  *Docs*). An Ingress that names `nginx` gets no address. The chart contract
  does not yet say who supplies the controller, the certificate and the DNS
  record.
- **Reaching Cloud SQL and Memorystore.** The endpoint is an address in the
  cluster's own network, and new GKE clusters are VPC-native, so pods reach
  it with nothing added: no Auth Proxy and no Workload Identity. Dataplane
  V2 enforces NetworkPolicy, so a chart with a default-deny egress policy
  must allow the endpoint. *Docs*; not run.

## Reference configurations

Three configurations that pass `init` and `validate` are in the shared notes
of the sessions building this (`gcp-reference/`): Cloud SQL hand-written,
Cloud SQL over the Google module, and Valkey over the Google module. The
hand-written Cloud SQL is about sixty lines and is the only one of the three
that keeps the password out of state and lets Cloud SQL create its own
endpoint and DNS name. The recipes design allows a hand-written body; on
Google Cloud it is the better choice for MySQL.

## Pre-flight checklist for the first real run

Use one Google Cloud project made for this, so that deleting it removes
everything. `PROJECT` is its ID and `REGION` its region below.

**On the machine**

```bash
gcloud components install gke-gcloud-auth-plugin
```

```bash
gcloud auth login
```

```bash
gcloud auth application-default login
```

```bash
gcloud auth application-default set-quota-project PROJECT
```

The last two are no longer needed for the cluster, which is given an access
token; keep them for needs until that path is confirmed ([A1](#a1)). `tofu` or `terraform` 1.11.1 or later, `helm` and `kubectl`
must be installed; `tofu` 1.13.11 and `terraform` 1.17.3 are here.

**The Google Cloud project**

- Billing is linked: `gcloud billing projects describe PROJECT`.
- APIs, enabled once, by hand, a few minutes before the run:

```bash
gcloud services enable container.googleapis.com compute.googleapis.com sqladmin.googleapis.com networkconnectivity.googleapis.com dns.googleapis.com secretmanager.googleapis.com serviceusage.googleapis.com cloudresourcemanager.googleapis.com memorystore.googleapis.com serviceconsumermanagement.googleapis.com --project=PROJECT
```

  `differently cloud apply` now enables the cluster's own APIs itself; the
  rest are the needs'.
- Nothing to prepare for the network, the GKE version or the node service
  account: the cluster file now creates its own
  ([Since this review](#since-this-review)).

- Quotas in `REGION`: at least 8 vCPU and 200 GB of SSD for a zonal cluster
  of two `e2-standard-4` nodes, three times that for a regional one:
  `gcloud compute regions describe REGION --project=PROJECT`.
- Organization policies, if it is in an organization:
  `gcloud org-policies list --project=PROJECT`. The ones that still matter
  are `compute.vmExternalIpAccess` (the nodes have public addresses) and
  `gcp.resourceLocations`.

**Roles**

For a person on the first run, `roles/owner` on that Google Cloud project is
the honest choice. The narrower set, for a pipeline's identity or a shared
one:

| Role | For |
| --- | --- |
| `roles/serviceusage.serviceUsageAdmin` | Enabling APIs |
| `roles/container.admin` | The cluster and its node pool |
| `roles/iam.serviceAccountUser` on the node service account | Creating nodes that run as it |
| `roles/iam.serviceAccountAdmin`, `roles/resourcemanager.projectIamAdmin` | The node service account and its role |
| `roles/compute.networkAdmin` | Reading the network, the endpoint's address |
| `roles/networkconnectivity.consumerNetworkAdmin` | The service connection policy |
| `roles/cloudsql.admin` | The database and its backups |
| `roles/memorystore.admin` | The cache and its tokens |
| `roles/secretmanager.admin` | The administrator's password |
| `roles/storage.admin` | Creating the state bucket; `roles/storage.objectAdmin` on it afterwards |

The set was assembled from each product's page and not tested as a whole.
*Unconfirmed.* In GitHub Actions, `google-github-actions/auth` with workload
identity federation writes a credentials file that the provider and the
backend read as application-default credentials, so [A1](#a1) does not
arise there; the service account it impersonates needs the roles above, and
the job needs `gke-gcloud-auth-plugin` too.

**Expected cost**

Approximate list prices in a United States region, from memory and not
checked against today's price list
([GKE](https://cloud.google.com/kubernetes-engine/pricing),
[Cloud SQL](https://cloud.google.com/sql/pricing)). *Unconfirmed.*

| What | About |
| --- | --- |
| GKE cluster fee | $0.10 an hour; one zonal cluster a month is covered by the free tier |
| Two `e2-standard-4` nodes and their disks | $0.30 an hour |
| Cloud SQL `db-custom-1-3840`, one zone, 20 GB | $0.07 an hour; twice that with a standby |
| Memorystore for Valkey, smallest node | a few cents an hour |
| Private Service Connect endpoints, load balancer | $0.01 to $0.03 an hour each |

A first run of a few hours, deleted afterwards, should cost under ten
dollars. Left running, the `small` shape is roughly $300 a month. What keeps
billing after a careless teardown: the database if deletion protection
stopped the destroy, retained and final backups, the state bucket, and
disks from claims that outlive their StatefulSet.

**Teardown**

Delete the stack, then the cluster. If either refuses, turn deletion
protection off first (two switches on Cloud SQL, one on the cluster). When it
was made for this, `gcloud projects delete PROJECT` removes all of it.

## What could not be checked

- Anything that needs an account: `plan`, `apply`, enabling an API, quotas,
  organization policies, the GKE versions a channel serves, prices.
- Any version of the tools other than Terraform 1.17.3 and OpenTofu
  1.13.11.
- The builders' Google Cloud renderings were validated, not planned: what
  `validate` cannot see (a tier an edition refuses, a missing policy, an
  API that is off) still needs the first real run.
- Whether the one-hour access token is long enough for a highly available
  first apply; which APIs demand a quota project; which Valkey connection is
  the primary; whether OpenWork's drivers accept MySQL 8.4's default
  authentication and a Valkey token.
- That the bundled MySQL fails on a GKE disk ([A4](#a4)) was not reproduced.
