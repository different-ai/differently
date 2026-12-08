# Where a stack runs: a cluster or the cloud's container service

| | |
|---|---|
| Status | **A design; its foundation is built, and ECS and Cloud Run are built and turned on.** Written on 2026-12-07 to settle how an application deployed from its chart runs without Kubernetes. Built: `runsOn` and the rules, `runs on:` in `diff`, where a chart can run in `chart check`, the container services in `discover`, and the platform every stack's diff, apply and update now go through, with the cluster, ECS and Cloud Run turned on. ECS on Fargate and Cloud Run are tested against fakes and have not run on a cloud account ([what ECS settled](#settled-by-ecs), [Cloud Run](deploy.md#on-cloud-run)). A stack runs on ECS when its target is on AWS and has no cluster, on Cloud Run when its target is on Google Cloud and has no cluster, or where its `runsOn` says; every other stack runs on a cluster. [The status table](#status) is kept current as the rest merges; [what the foundation settled](#settled-by-the-foundation) records where it differs from what follows. |
| Checked on | Nothing on a cloud. The Terraform ECS and Cloud Run write passes `validate` with OpenTofu and Terraform; their rollouts ran against a fake cloud CLI and a fake OpenTofu. The translations below come from each cloud's documentation and from OpenWork's own modules for ECS, Cloud Run and Container Apps (its `dev` branch, read on 2026-12-07). |

Until now a stack ran on a Kubernetes cluster, and only there. That made
one chart the whole description of an application, but it also meant a
customer who would not run Kubernetes could not use stacks at all. This
page changes that. A stack can run on any of four **platforms**:

| Platform | `runsOn` | Cloud |
|---|---|---|
| The target's Kubernetes cluster (EKS, GKE, AKS, or one named by `context`) | `cluster` | any |
| Amazon ECS on AWS Fargate | `ecs` | AWS |
| Google Cloud Run | `cloud-run` | Google Cloud |
| Azure Container Apps | `container-apps` | Azure |

The chart stays the only description of the application. Differently
renders it with `helm template`, which needs no cluster, and turns what it
renders into the platform's own resources. The author ships nothing new.

## What does not change

- **The input.** A Helm chart and its `stack.yaml`, checked against [the
  chart contract](chart-contract.md). There is no second workload format
  and no cloud-neutral section in `stack.yaml`.
- **Needs.** MySQL, PostgreSQL, Redis, a bucket, `existing`, `sandboxes`,
  and Cloudflare or Vercel functions are met the same way on every
  platform. They are cloud services or keys, not Kubernetes features.
  A bucket is handed out as S3 credentials on every platform, and granted
  to the stack identity, which each platform gives the application in its
  own way (below).
- **How cloud resources are made.** Terraform or OpenTofu, from a recipe
  Differently ships, with the state in the target's own bucket and the plan
  shown by `differently diff`. A platform's resources are one more recipe
  beside the needs' recipes.
- **Secrets.** References in the setup file, and values that never reach a
  command's arguments, a file, a line of output or Terraform state.
- **Updates.** The same range, feed, window and checks
  ([automatic updates](updates.md)).
- **Fail closed.** A chart object Differently cannot translate for a
  platform is refused with the reason, never dropped.

## What the customer writes

Nothing, in the usual case. A stack runs on its target's cluster when the
target has one and on the cloud's container service when it does not:

```yaml
targets:
  aws-prod: {cloud: aws, account: "123456789012", location: us-east-1}

stacks:
  openwork:
    release: oci://ghcr.io/different-ai/charts/openwork-ee
    version: ^0.18.0
    target: aws-prod
    profile: small
```

`runsOn` chooses for them:

```yaml
stacks:
  openwork:
    target: aws-prod
    runsOn: ecs        # or cluster; cloud-run and container-apps on their own clouds
```

**How the platform is chosen when `runsOn` is left out**, in this order:

1. The stack names a kubectl `context`: `cluster`.
2. The installation runs OpenSandbox (`runtime.opensandbox`), so every
   target has a cluster: `cluster`.
3. Another stack on the same target says `runsOn: cluster`, or its chart
   can only run on Kubernetes, or the target already has a cluster:
   `cluster`. A cluster stays until a person removes it, so its stacks stay
   on it unless their `runsOn` says otherwise.
4. Otherwise the target's cloud's container service.

A target gets a cluster from `differently cloud apply` only when rule 1, 2
or 3 needs one, and keeps one it has. A target with none gets the state
bucket and, unless the customer names a network of their own, a network
for the stacks and their needs
([a target without a cluster](../guides/infrastructure-file.md#a-target-without-a-cluster)).

`differently diff` says which platform each stack runs on and which rule
chose it. Changing the platform of a deployed stack is a new deployment,
shown as such: `diff` says it needs [downtime](deploy.md#downtime), and
`apply` takes it only once a person accepts it. The old one is removed only
after the new one is healthy, and its data stays in the managed needs,
which do not move.

`differently discover` says, for each signed-in account, which of the
container services it may use: the API is on, and the identity may call
it. Whether it may create what the recipe creates is checked by each
platform's pull request, with its recipe.

## What a chart may contain

`differently chart check` reports, for each platform, whether the chart can
run there and why not. A chart that uses only the objects below runs on
every platform. OpenWork's chart, at every part, renders only these: four
Deployments, four Services, two Ingresses, three CronJobs, the migration
Job, a ConfigMap, the stack's Secret and one PersistentVolumeClaim.

| In the rendered chart | ECS on Fargate | Cloud Run | Container Apps |
|---|---|---|---|
| Deployment | An ECS service and its task definition | A Cloud Run service | A container app |
| Service (ClusterIP) | A Service Connect name in the stack's namespace | The Cloud Run service's own internal address; see [names](#how-services-find-each-other) | The app's name inside the environment |
| Ingress, or the chart's ingress values | A rule on the stack's Application Load Balancer, with an ACM certificate | A URL map entry on an external Application Load Balancer, with a Google-managed certificate | The app's external ingress, with a managed certificate |
| The migration Job (`pre-install,pre-upgrade` hook) | A one-off ECS task, run and waited for before the services change | A Cloud Run job, executed and waited for | A Container Apps job with a manual trigger, started and waited for |
| CronJob | An EventBridge Scheduler schedule that runs an ECS task | A Cloud Run job started by Cloud Scheduler | A Container Apps job with a schedule trigger |
| ConfigMap, as variables or files | Variables in the task definition; files are refused for now | Variables; files are refused for now | Variables; files are refused for now |
| The stack's Secret and the parts' Secrets | Secrets Manager, read by the task | Secret Manager, read by the service | Container Apps secrets that refer to Key Vault |
| Readiness, liveness and startup probes | The load balancer's health check for a public service; a container health check for the others | Startup and liveness probes | Readiness, liveness and startup probes |
| CPU and memory requests | The task size, rounded up to a Fargate size | The service's CPU and memory | The app's CPU and memory, rounded up to an allowed pair |
| `replicas` | The service's desired count | Minimum instances | Minimum replicas |
| HorizontalPodAutoscaler on a Deployment, following the CPU | Application Auto Scaling on the service: the minimum, the maximum, and target tracking on CPU | Minimum and maximum instances | Minimum and maximum replicas, and a CPU scale rule |
| One PersistentVolumeClaim, ReadWriteMany or used by one pod | EFS | Filestore over NFS when one pod writes it, whatever its access mode, with daily backups kept `storage.backupDays` (7 by default); a Cloud Storage bucket through its volume mount only when it is ReadWriteMany and several pods share it, because a bucket has no file locks | Azure Files |
| Image pull Secret | Registry credentials in Secrets Manager | An Artifact Registry remote repository in front of the registry | Registry credentials on the app |
| The application's service account (`serviceAccount.value`) | The task role: the stack identity | The services' runtime service account: the stack identity | A user-assigned managed identity on the apps: the stack identity |

**What stays on a cluster.** Anything else makes the chart cluster-only,
and `chart check` names the object: StatefulSet, DaemonSet, a custom
resource or its definition, a NetworkPolicy the chart ships itself, a
Role or RoleBinding the application uses to call the Kubernetes API, a
`hostPath` or block volume, a sidecar that shares a pod's network with
another container beyond what the platform allows, and an init container
that must finish before the main one on a platform that cannot order them.
Differently does not imitate Kubernetes where the platform has no
equivalent.

## How one deployment works on a container service

`differently apply` keeps its order. The steps that differ from a cluster
are in bold:

1. Read the stack, the chart and the installed version, and check the
   update is allowed, as today.
2. Snapshot each managed database before an update, as today.
3. Create or update the needs.
4. **Write the stack's secrets to the cloud's secret store**, through the
   cloud's CLI on its standard input. Terraform creates each secret's
   container but never holds a value.
5. **Plan and apply the platform's recipe**: the network if it is
   Differently's, the load balancer or environment, the job definitions
   with the new images and [the stack identity](#the-stack-identity)
   attached to them, and the scheduled jobs.
   Services keep their current version.
6. **Run the migration** as the platform's one-off job and wait for it.
   If it fails, stop: the services still run the old version, which is
   what a failed `pre-upgrade` hook leaves on a cluster. Differently starts
   the job through the cloud's CLI between two Terraform applies, the way
   Helm runs a hook between its steps. Terraform alone cannot run a job and
   wait for it: OpenWork's modules need a Lambda function on AWS, a job
   execution token on Google Cloud and a polling script on Azure to make it
   wait.
7. **Move the services to the new version** and wait until each one is
   healthy. The platform's own deployment safety holds the old version
   until then.
8. **Record the version** in the recipe's outputs, in the target's bucket.
   `diff` and the updater read it from there, as they read a Helm release
   today.

Removing a stack destroys what the platform recipe made. The needs follow
the rules they follow today.

## How services find each other

Charts name each other by their Service, such as
`http://den-api:8788`.

- **ECS:** each Service becomes a Service Connect name in a namespace of the
  stack's own, so the same address works unchanged, short name included.
  That matters: OpenWork's Den accepts plain HTTP only to a one-word host
  name, which is why OpenWork's ECS module reaches its runner through
  Service Connect.
- **Container Apps:** apps in one environment reach each other by name
  over the environment's internal network. Differently names each app
  after its Service, and uses the Service's target port. One thing is left
  for the Container Apps pull request to settle: Container Apps redirects
  plain HTTP to HTTPS unless an app's ingress allows it, and OpenWork's
  module avoids the question by calling the other app's public default
  address. The answer must keep the chart's address unchanged and the
  public address HTTPS-only.
- **Cloud Run** has no names between services: each service has an address
  of its own. Differently rewrites every value in the rendered chart that is
  an address of one of its Services (`scheme://NAME:PORT`,
  `NAME.NAMESPACE`, `NAME.NAMESPACE.svc.cluster.local`) to that service's
  internal HTTPS address, drops the port, and keeps those services' ingress
  internal, with calls between them going through the stack's network. A
  value that mentions a Service in any other form makes the chart unable to
  run on Cloud Run, and `chart check` names the value. OpenWork's Cloud Run
  module uses each service's public address instead.

## Secrets

The stack's Secret and each part's Secret keep their keys. Where they live:

| | Where | How a container reads one key |
|---|---|---|
| ECS | One Secrets Manager secret per Kubernetes Secret, its keys in a JSON object | `valueFrom` with the secret's ARN and the key |
| Cloud Run | One Secret Manager secret per key, named `STACK-SECRET-KEY` | A variable that refers to the version Differently wrote |
| Container Apps | The app's own secrets, or Key Vault references when the target names a vault | A variable from the app's secret |

A value reaches the store without passing through Terraform state or a
command's arguments: through the cloud's CLI on its standard input, or
through a write-only Terraform argument, which is how OpenWork's modules
write theirs. Each platform's pull request says which it uses.
Generated values, such as a database password, are made by Differently and
written to the store, as they are written to a Kubernetes Secret today.
A generated value that is lost is reported, never quietly made again.

### Certificate authority files

A managed database or cache is reached only with its certificate checked,
so the application needs a file: the authorities that sign it
([verified connections](deploy.md#a-database-on-your-cloud)). On a cluster
it is a key of the stack's Secret, written by `apply`, that the chart mounts
as a file, with a Secret volume, and points the application at.

A container service gets the same file from the same chart:

- The chart's portable form lists each mounted Secret key and its path in
  the container (`PortableMount.Files`, from the volume's `items` or the
  mount's `subPath`).
- `Deployment.NeedFiles()` says which keys hold a need's authorities. Their
  content is public, so a platform may write it where any file goes; the
  other keys of the Secret are secrets.
- Each platform mounts it by its own means: Cloud Run and Container Apps
  mount a secret as a file; Fargate cannot, so ECS writes it into a task
  volume before the application's container starts
  ([settled by ECS](#settled-by-ecs)). Cloud Run mounts each named key as a
  secret volume in the file's directory. Container Apps' pull request says
  how it does it; until then the portable form refuses a Secret mounted as
  files there, and such a chart does not run there.

## The stack identity

Every stack on a container service has the stack identity, whether or not
it has a managed need: the platform attaches it to every task, service and
job, so the application reaches its needs and its cloud with the cloud's own
credentials and no key. It is made in step 3, with the needs and in their
state in the target's bucket, and federated to nothing. A need grants on its
own resource to it, as on a cluster.

| | ECS | Cloud Run | Container Apps |
|---|---|---|---|
| What it is | An IAM role: every task's task role | A Google service account: every service's and job's service identity | A user-assigned managed identity on every app and job |
| Who may take it | ECS tasks of the target's account and region (`ecs-tasks.amazonaws.com`, with `aws:SourceAccount` and `aws:SourceArn`) | The services and jobs deployed to run as it | The apps and jobs it is attached to |
| What deploying needs on it | `iam:PassRole` | `iam.serviceAccounts.actAs` (`roles/iam.serviceAccountUser`) | `Microsoft.ManagedIdentity/userAssignedIdentities/assign/action` (Managed Identity Operator) |
| The needs' output `stack_identity` | `arn` | `email` | `id`, `client_id`, `principal_id` |

The third row is the cloud's own check on who may hand the identity to a
workload, and `diff` names it when it makes the identity:

```text
needs.shared: + google_service_account dfy-app-0a1b2c3d4e5f
stack identity dfy-app-0a1b2c3d4e5f@acme-prod.iam.gserviceaccount.com: made for the stack; Google Cloud Run gives it to every task, service and job as the Cloud Run service identity, and the stack's needs are granted to it
before you apply: whoever deploys the stack needs iam.serviceAccounts.actAs on it (roles/iam.serviceAccountUser), to deploy services and jobs that run as it
```

Nothing in the output is a secret. The platform reads it after the needs are
applied and before its own recipe runs. Moving a stack with no managed need
from a container service to a cluster leaves the identity in place:
Differently deletes nothing on the way.

## The network

A stack on a container service, and its needs, share one network:

- **The customer's**, when the target names one
  ([an existing network](../guides/infrastructure-file.md)). Differently
  never changes it. Each platform needs something of it, checked before
  anything is created:
  - ECS: private subnets in at least two zones, with outbound access or
    endpoints for ECR (`ecr.api`, `ecr.dkr`, and S3 as a gateway), Secrets
    Manager and CloudWatch Logs.
  - Cloud Run: a subnet of /26 or larger in the service's region, for
    Direct VPC egress; with Shared VPC, Cloud Run's service agent needs
    `roles/compute.networkUser` on it.
  - Container Apps: a subnet of at least /27 delegated to
    `Microsoft.App/environments`, for an environment with workload
    profiles.
- **Differently's own** otherwise, one per target, made by `differently
  cloud apply` at the addresses a cluster's network has, so a cluster added
  later joins it.

The needs read the network from the `network` output of the target's
state, which `differently cloud apply` writes with a cluster or without
one, for the customer's network as for its own. A target without a
cluster that cloud apply has not applied has no network yet, and the
needs refuse with `run differently cloud apply for the target first: it
creates the target's network`; nothing guesses one from the file. A
cluster made some other way is still asked of the cloud's CLI. On each
cloud a need joins the network as follows:

- **AWS** lets a database or cache in by security group. On a cluster
  those are the nodes' groups. ECS has no nodes, so the needs make one
  security group for the stack (`<installation>-<target>-<stack>-clients`,
  holding no rule of its own) and let in that group alone; ECS gives it to
  every task beside its own groups. It is read back like the stack
  identity, from the needs' output `stack_clients`, so it exists before the
  tasks start and `diff` shows it with the needs' plan.
- **Google Cloud and Azure** reach a need through its endpoint in the
  network, which the whole network reaches, so nothing is added for Cloud
  Run or Container Apps. On Azure a MySQL server goes in the subnet the
  target delegates to it (`network.mysqlSubnet`) when there is one.

## Public addresses and certificates

The `addresses` in `stack.yaml` and the stack's inputs give the names, as
on a cluster. The certificate is the cloud's managed one: ACM on AWS, a
Google-managed certificate, a Container Apps managed certificate. Each needs
the name to point at the load balancer or the app, and some need a
validation record first. Differently does not create DNS records: it
prints the records to create. On Cloud Run `apply` does not wait for the
certificate, which Google issues once the records point at the load
balancer.

## Private images

OpenWork's images are on ghcr.io and private.

- ECS and Container Apps pull them with the registry's credentials, kept in
  the secret store.
- Cloud Run pulls only from Artifact Registry and Docker Hub. Differently
  creates an Artifact Registry remote repository in front of the registry,
  with the registry's credentials in Secret Manager as its upstream
  credentials, and rewrites the image addresses to it. Images stay pinned
  by digest.

**Every platform deploys by digest.** `diff` resolves every image of the
rendered chart to the manifest built for linux and the architecture the
platform's tasks run on, amd64 unless the platform says arm64, and refuses
an image without one ([images by digest](deploy.md#images-by-digest)). A
container service deploys that digest, never the tag, with no `latest`
fallback. For a platform's pull request:

- `stackPlace.Arch`, set by `Locate`, is `arm64` for tasks on ARM, empty for
  amd64.
- `w.form` is the chart rendered with the stack's values in portable form
  (as the release `check`, with a stand-in for each need's connection);
  each container's `Digest` is set. `w.pinnedImage(image)` gives
  `name@sha256:…` for any image of the chart, and an error for one that was
  not resolved: deploy what it gives.
- A platform's `Diff` reports what only it knows with `w.addDowntime`: a
  rollout that cannot keep the old version serving (`downtimeRollout`), or
  a service that starts scaling to zero (`downtimeScaleToZero`). `apply`
  and the updater then wait for a person. A migration that is not rolling
  and a move between platforms are added for every platform right after
  its `Diff`, from the installed version and source `diffInstalled` sets,
  so a platform does not add them itself. A `Diff` that leaves
  `w.installed` empty while the platform's `Installed` reports a version
  gets the stack refused rather than planned without those reasons.

## Health, rollback and status

- **Readiness** comes from the chart's probes. On ECS a service without a
  public address has no load balancer to check it, so the probe becomes a
  container health check, which needs a program in the image to run. When
  the probe is an HTTP request and the chart declares no command, `chart
  check` warns, and readiness on ECS falls back to the task staying up.
- **Rollback.** ECS stops a failing deployment with the deployment circuit
  breaker. Cloud Run and Container Apps keep sending traffic to the previous
  revision until the new one is ready. Going back to the previous version
  follows the rule the updater already has on a cluster: only when the
  chart says its migration can be undone, because otherwise the old code
  would run on a changed database. So the circuit breaker's own rollback
  is on only for such charts. OpenWork's ECS module turns it off for its
  API for the same reason.
- **Status** for `differently console`'s Health tab comes from the
  platform: ECS service events and running counts, Cloud Run revision
  conditions, Container Apps revision health.

## Updates

On a cluster the updater is a CronJob. On a container service it is the
platform's scheduled job running the same `differently update` code:

| | Started by | Runs as |
|---|---|---|
| ECS | EventBridge Scheduler | An ECS task with a task role |
| Cloud Run | Cloud Scheduler | A Cloud Run job with a service account |
| Container Apps | A schedule trigger | A Container Apps job with a managed identity |

Its identity may change only that stack's resources, its needs and its
state, under the rules the in-cluster updater's identity follows. That
lets it update an application that uses a managed database, including the
snapshot before an update. `updates.runner` names where it runs, and the
in-cluster runner's name changes to fit both.

## Trials

A trial (`profile: evaluation`) on a cluster runs its database and cache as
containers with a small disk. A container service is no place for a
database: instances come and go, and disks do not stay. On a container
service a trial's needs are managed instead, at the size each recipe
gives the evaluation profile: its smallest class (for example
`db.t4g.medium` and `cache.t4g.small` on AWS), the smallest disk, one
day of backups, one zone and no deletion protection. A need with
`provider: container` on a container service is refused with that reason,
and the refusal names the three ways on: leave `provider` out, give
`existing`, or set `runsOn: cluster`.

## Sandboxes

The `sandboxes` need is a project and a key on this installation, and
works on every platform. Where the sandboxes run is the installation's
pools, not the stack's platform. OpenSandbox, the private sandbox runtime,
runs on a cluster. With no cluster, the installation's other pools serve
the stack: Daytona, Freestyle, or a VM or Docker host pool. `diff` names
the pools the installation's policy places the sandboxes in, and an
installation with none is refused before anything is made: on a container
service the refusal names those pools and `runtime.openSandbox` on a
target with a cluster, not OpenSandbox beside the stack. The console says
plainly when none of them is in the customer's own cloud.

## Outbound traffic

`egress` on a cluster is a NetworkPolicy. On a container service it is the
platform's own control: security group rules on ECS, firewall rules on the
network that Cloud Run's egress uses, and the subnet's network security
group on Container Apps. Until each is built, `egress` on that platform is
refused rather than ignored.

## What it costs

`differently cloud estimate` and the console's estimate add each platform's
list prices. A stack on a container service has no nodes to pay for when
it is idle, but it does pay for the load balancer or environment, the
always-running instances of its services, and the managed needs. A trial
of OpenWork at its smallest is expected to cost well under a dollar an
hour on each cloud. The step for each platform in
[verification](verification.md) gives the exact list before anything is
run.

## Compared with OpenWork's own modules

OpenWork maintains a Terraform module for each of these services, written
by hand from the same images as its chart. Reading them showed what each
leaves out, and what this design takes from them.

| | OpenWork's modules | A stack on a container service |
|---|---|---|
| Where the application is described | Once per cloud, beside the chart | The chart, once |
| Scheduled jobs (usage audit, GitHub reconcile, inference retention) | Left out on all three clouds | Translated from the chart's CronJobs |
| Workers and sandboxes | A stub provisioner on Cloud Run and Container Apps; the gateway and automations off on Cloud Run | The `sandboxes` need, the same on every platform |
| The network | The customer's, given as inputs (none made on AWS) | The customer's when named, otherwise one Differently makes |
| The database | Made by the module; public IP on Cloud SQL by default | The needs' recipes, private to the stack's network |
| DNS | Route 53 records on AWS; listed for the customer on the others | Listed for the customer on every cloud |

Taken from them: secret values written with write-only arguments, images
pinned by digest, an Artifact Registry remote repository in front of ghcr
on Google Cloud, the database's certificate authority given to the
application for TLS, Service Connect for one-word names, and the circuit
breaker's rollback off when a migration cannot be undone.

## Settled by the foundation

Building the foundation settled these, some differently from the text
above:

- **On a cluster the rollout is one `helm upgrade`.** The platform's apply
  has three steps after the secrets: the platform's resources, the
  migration, the services. Helm keeps all three in one command, applying
  the chart, running the `pre-upgrade` hook and waiting for it before the
  Deployments change, so the cluster gives them as one step. What `apply`
  runs on a cluster is unchanged.
- **Rule 3 also looks at the stack itself.** A stack whose own chart cannot
  run on its target's container service stays on the cluster, as one
  whose neighbour's chart cannot. So does a stack that asks for what only a
  cluster keeps in this build: `egress`, which is a NetworkPolicy, and
  updates (a version range or `updates`), whose record and runner are in
  the cluster. Naming a container service for such a stack is refused with
  that reason, never deployed without it. The rules read a chart only when
  the target's container service is built: on Google Cloud, now that Cloud
  Run is.
- **A `runsOn` that names a platform not built yet is refused by `diff` and
  `apply`, not by the loader.** The loader checks the name and that a
  container service is the target's cloud's, at the file and line; a later
  build that has the platform takes the same file.
- **Cloud Run's rewrite** also takes `scheme://NAME` with no port. A value
  that is only a Service's name counts as a mention it cannot rewrite, as
  does `NAME:PORT` without a scheme.
- **A ServiceAccount** the pods run as becomes the platform's identity for
  them; it does not keep a chart on a cluster.
- **A Secret read as files** runs on ECS, which writes the files before the
  containers start ([settled by ECS](#settled-by-ecs)), and on Cloud Run
  when each key it mounts is named and has a directory of its own. Container
  Apps refuses it until it mounts it. A ConfigMap read as files is refused on
  every container service.
- **An init container** keeps a chart off Cloud Run only: ECS orders
  containers with dependencies and Container Apps runs init containers.
  More than one container in a pod that listens on a port keeps it off
  Cloud Run and Container Apps, which give a service one port. Every other
  kind Differently has no translation for, such as a PodDisruptionBudget,
  keeps it on a cluster.
- **A HorizontalPodAutoscaler** is read onto the Deployment it scales, in
  the portable form: its minimum, its maximum and its CPU target, with
  Kubernetes's defaults (one replica, 80%) where the chart leaves them out,
  from `autoscaling/v1`, `v2` and `v2beta1`. One that scales on memory or
  any other metric, scales something other than one of the chart's
  Deployments, or shares its Deployment with a second one keeps the chart
  on a cluster, named. Its `behavior` is noted on each container service
  and not carried over. A ReadWriteOnce claim's Deployment counts at its
  autoscaler's maximum. Each platform maps it in its own pull request.
- **`discover`** checks that the API is on and the account may call it,
  with read-only calls (`gcloud services list` and `gcloud run services
  list`, `aws ecs list-clusters`, `az provider show` and a GET of the
  subscription's Container Apps environments). Whether the account may
  create what a recipe creates is left to each platform's pull request,
  because the recipe defines what that is.
- **Diff has a half every platform shares.** The needs, the Cloudflare
  and Vercel functions, the chart values, the record of generated keys,
  the `rotate: never` refusals, the connections that can be read, which
  Secret keys changed where they come from, the update-from and going-back
  refusals and the migration's words are compared the same way on every
  platform, through a reader of what the platform has: its installed
  release and values, and the stack's Secrets with the record of the keys
  generated in them. What only a cluster has, the IngressClass, the image
  pull Secret as a Kubernetes Secret and the Helm release, stays in the
  cluster's own Diff.
- **Cloud Run sizes an instance from the limits**, or from the requests
  when the chart gives no limits, because a limit is what a container may
  use. It refuses an HTTPS probe, which Cloud Run cannot send, and notes a
  TCP liveness probe and an autoscaler's CPU target other than 60%, which
  it cannot carry over.
- **Cloud Run puts a claim one pod writes on Filestore**, whatever its
  access mode, because a bucket has no file locks; only a ReadWriteMany
  claim several pods share is a bucket. Filestore is backed up daily by
  Backup and DR, kept `storage.backupDays` days (7 by default).
- **Removing a stack from Cloud Run keeps its secrets and its backup
  vault**, as a cluster keeps a stack's Secrets: the recipe says so with
  OpenTofu's `removed` blocks.
- **The local console plans one stack at a time**, so rule 3 there does not
  see the target's other stacks. The console pull request settles it before
  a container service is built.

Making a target without a cluster first-class settled these:

- **Whether a target has a cluster is the cloud's answer**: one read-only
  call that describes the file's `cluster.name` in the target, asked only
  when rule 4 would choose a built container service, and kept for the
  command. A cluster made by the rendered files, by `--add-only` or by hand
  counts alike. An answer that cannot be read (no CLI, no sign-in, another
  account, an error) counts as a cluster. `diff` says it: `rule 3: target
  prod has EKS cluster differently in us-east-1, so its stacks stay on it;
  runsOn: ecs moves this one`.
- **`cloud apply` keeps a cluster and never removes one.** A target that no
  rule needs a cluster for and has none gets its network alone, under the
  same state key and resource addresses as a cluster's network. One that
  has a cluster keeps it, and diff says so. A plan that would remove a
  cluster the state holds is refused; removing one is a person's act, with
  no flag for it. `cloud render`, which reads no cloud, renders by the
  rules alone and notes the difference; `--add-only` refuses a target
  without a cluster.
- **The network's fields follow the placement.** A field only a cluster
  uses (`podRange`, `serviceRange`, `nodeSubnet`, `podCIDR`,
  `serviceCIDR`) is refused on a target without one and required only on a
  target that gets one. Azure adds `containerAppsSubnet`, and
  `mysqlSubnet` (delegated to `Microsoft.DBforMySQL/flexibleServers`, with
  a cluster or without), agreed with the managed needs.
- **Existing pieces are named under `existing`**: `ecsCluster`, `listener`
  and `listenerPriorities` on AWS, `containerAppsEnvironment` on Azure.
  They are validated at their line, read back with read-only calls before
  anything is created, and never changed.

## Settled by ECS

Building ECS on Fargate (`internal/platform/ecs` for the Terraform,
`cmd/differently/stack_platform_ecs.go` for the rollout) settled these:

- **Two configurations per stack**, in the target's state bucket beside the
  needs: its base (`stacks/NAME/ecs-base.tfstate`: the security group its
  tasks carry and an ACM certificate per host) and its services
  (`stacks/NAME/ecs.tfstate`). The base is applied first, so each host's
  certificate is issued before anything else changes. The base's group is
  what the load balancer, the stack's other tasks and its volumes let in.
- **The network** is the one `differently cloud apply` recorded for the
  target (its `network` output: the VPC, the private subnets the tasks run
  in and the public ones the load balancer goes in), which the needs read
  too, so the tasks and the stack's databases are always in one network.
  The file's `network` stands in only until cloud apply has recorded one;
  with neither, the stack is refused.
- **Two security groups on every task**: the base's, and the one the needs
  make for a stack on ECS whose managed database or cache joins the
  network (their `stack_clients` output, read after the needs are
  applied). The database and the cache let in that group alone. A stack
  with no such need carries the base's group only.
- **The cluster** is the target's, named `INSTALLATION-TARGET`, made with
  `aws ecs create-cluster` the first time a stack needs it, with Container
  Insights on, and shared by the target's stacks. It is in no stack's
  Terraform state, so removing a stack never removes it. A cluster the
  target names is used as it is, never created or changed.
- **The order of apply**: the cluster, the base (waiting until ACM issues
  each host's certificate, with the DNS validation record printed), a
  snapshot before an update, the needs, then the services' configuration
  with every service still on the task definition it runs, the secret's
  values, the migration, and the services' configuration again with each
  service on its new task definition. Task definitions are kept when
  replaced (`skip_destroy`), so the version before stays registered for a
  rollback.
- **The migration** is the chart's migration Job as a one-off task, started
  with `aws ecs run-task` on the new task definition, in the stack's private
  subnets and with both groups, waited for with `aws ecs wait tasks-stopped` for up to
  an hour, and successful only when its container exited 0. A migration
  that fails leaves every service on the version before, and the record
  says the attempt failed.
- **What runs is recorded** in `stacks/NAME/ecs-release.json`: the chart
  version, the setup file's values, the task definition each service and
  schedule runs now and ran before, the services' names, and the services'
  configuration as it was applied. That configuration holds no secret
  value, since the tasks read those by ARN, and lets a rollback run from
  any machine.
- **Secrets**: one Secrets Manager secret per stack,
  `differently/INSTALLATION/TARGET/STACK`, a JSON object whose keys are
  `SECRET/KEY` for every Kubernetes Secret the chart reads. A container
  reads one key with `valueFrom` `ARN:SECRET/KEY::`. Terraform creates the
  secret with no version; `apply` writes the values with `aws
  secretsmanager put-secret-value --secret-string file://…` from a file
  only the current user may read, deleted at once. The AWS CLI reads no
  secret string from its standard input, so a file stands in for it. The
  registry sign-in is a second secret, `…/registry`, that the execution
  role reads to pull the images.
- **A Secret mounted as files**, such as the certificate authorities
  OpenWork's chart mounts with `customCa`: Fargate mounts no secret as a
  file, so every task that mounts one gets a first container,
  `differently-files`, before the chart's own (busybox from Amazon ECR
  Public, by digest, for amd64 and arm64). It reads each key it mounts from
  the stack's secret, with `valueFrom` like any variable, writes it into a
  task volume of its own (a bind mount on the task's storage) and ends. The
  chart's containers wait for it to end well (`dependsOn` `SUCCESS`) and
  mount that volume read-only where the chart mounts the Secret, so the
  file is at the path the chart names. No value is in the task definition,
  an image or Terraform's state, and the container prints nothing. A
  migration whose container never started because it did not end well
  fails like one that exited non-zero. A Secret mounted as one file alone
  (`subPath`) is refused, since a task volume is a folder: mount the
  Secret's folder instead. So is a Secret that is not one of the stack's,
  a key the stack's Secret does not have, and a container the chart
  itself names `differently-files`. The tasks pull busybox from
  `public.ecr.aws`, through the network's NAT gateway like the chart's own
  images.
- **Images** are deployed by the digest `diff` resolved
  ([images by digest](deploy.md#images-by-digest)). An image that was not
  resolved stops the apply; no task definition names a tag.
- **Names between services**: each Service is a Service Connect name in a
  namespace of the stack's own, at the Service's port. A one-off task, the
  migration or a schedule, is not a Service Connect client, so a Job or
  CronJob whose values call one of the chart's Services keeps the chart
  off ECS, named by `chart check`. Calling the application's public
  address works.
- **Public addresses**: the stack's own Application Load Balancer, HTTPS
  only, with one certificate per host and a rule per Ingress path; plain
  HTTP is redirected. On a listener the target names, the rules take free
  priorities in the range it gives, and a priority another rule holds is
  never taken. `apply` prints the load balancer's address to point the
  hosts at. Differently makes no DNS record, the validation records
  included.
- **Health checks**: a public service's readiness probe becomes its target
  group's health check. A probe that runs a command becomes the
  container's health check; an HTTP probe on a service with no public
  address has none, so ECS counts the task healthy while it runs.
- **A changed secret**: a task reads the secret's values when it starts,
  so a service that keeps its task definition while they changed is
  restarted (`aws ecs update-service --force-new-deployment`) before the
  wait for every service. A managed bucket's old access keys are deleted
  only after that wait and the record, so no task holds a deleted key.
- **Rollback**: the circuit breaker is on for every service, and rolls
  back on its own only when the chart says its migration can be undone.
  `Rollback` puts each service and schedule back on the task definition
  the record says it ran before.
- **Autoscaling**: a HorizontalPodAutoscaler becomes Application Auto
  Scaling on the service, with its minimum, its maximum and target
  tracking on the service's average CPU.
- **Schedules**: each CronJob is an EventBridge Scheduler schedule that
  runs its task, in the CronJob's `timeZone` (UTC when it gives none). The
  schedule is translated to EventBridge's six fields: a day of the week
  with a step, or both a day of the month and of the week, is refused.
- **Volumes**: a PersistentVolumeClaim becomes an encrypted EFS file
  system with a mount target per private subnet, reachable only from the
  stack's group and over TLS, and backed up daily by AWS Backup, kept 7
  days unless the stack's `storage.backupDays` says otherwise (0 for
  none: the vault and the copies already in it stay).
- **Sizes**: each task is the containers' requests together, rounded up to
  the nearest Fargate size; a task above 16 vCPU or 120 GiB is refused with
  its size.
- **Logs**: one CloudWatch log group per stack,
  `/differently/INSTALLATION/TARGET/STACK`, kept 30 days, a stream prefix
  per workload.
- **Identity**: every task definition names the stack identity as its task
  role: the role the needs make for a stack on a container service,
  trusting ECS tasks in the target's account, with no Pod Identity
  association. A stack with no managed need gets it too. `apply` applies
  the needs after the base and before the services, so the role exists
  before a task definition names it.
- **Remove**, which no command runs yet, applies a configuration with
  only what holds data: the
  secret, the volume with its backups, and the log group. The services,
  schedules, load balancer, roles and Service Connect namespace go. The
  base, the needs, the cluster, and anything the target names stay, and
  the record is forgotten.
- **Not yet**: a certificate authority file mounted from the stack's
  secret (an init container that writes it into a task volume), DNS
  validation records made through the stack's Cloudflare need, and the
  updater as a scheduled task. A stack that needs one of them stays on a
  cluster.
- **Turned on after targets without a cluster.** Rule 4 chooses ECS only
  for an AWS target that has no cluster: rule 3 keeps the stacks of a
  target that has one on it, and a cluster that cannot be read counts as
  one. The target's own ECS cluster and HTTPS listener come from
  `targets.NAME.existing` (`ecsCluster`, `listener`,
  `listenerPriorities`); the stacks join them and Differently changes
  neither.

## Status

| Piece | Pull request | State |
|---|---|---|
| This design, and the reversal of "Kubernetes only" | This page | Written |
| The platform interface, the chart's portable form, `runsOn`, `chart check` per platform, `discover` | Foundation | Built: the cluster is the only platform; a fake one stands in for the container services in tests and practice mode. Checked in the tests, with the real Helm and fake clusters and clouds, and with `make stacks-check` on kind on 2026-12-07, where diff and apply ran through the cluster platform |
| A target without a cluster: rule 3 sees a cluster, `cloud apply` gives the network alone and never removes a cluster, the network's fields per placement, existing pieces | Targets without a cluster | Built. Checked in the tests with fake cloud CLIs, a fake Terraform tool and fake container services; not run on any cloud |
| ECS on Fargate | ECS | Built and turned on: rule 4 chooses it for an AWS target with no cluster, and `runsOn: ecs` moves a stack there. Checked with goldens that pass `validate` with OpenTofu and Terraform, and with a fake AWS CLI and OpenTofu for the rollout order, a failed migration, the secret, the circuit breaker, autoscaling, the backup, health, rollback and remove ([what ECS settled](#settled-by-ecs)). Not run on any AWS account |
| Cloud Run | Cloud Run | Built: `runsOn: cloud-run`, and rule 4 on a Google Cloud target with no cluster ([how-to](deploy.md#on-cloud-run)). Checked with golden recipes that `make infra-validate` validates with OpenTofu and Terraform, and with a fake `gcloud` and OpenTofu. Not run on Google Cloud. Images run by digest; a Secret's named keys mount as files; every service and job runs as the stack identity |
| Container Apps | Container Apps | Not built |
| Needs on a container service's network, trials on managed tiers | Target network | Built: the needs join the target's recorded network with a cluster or without, ECS's tasks get the stack's own security group, an Azure MySQL server takes the delegated subnet, a trial on a container service is managed at the smallest tier and `provider: container` is refused there, and the sandboxes need names its pools. Checked in the tests with fake cloud CLIs, a fake Terraform tool and fake container services, and the needs' files with `validate`; no platform attaches the security group yet, and nothing ran on a cloud |
| A bucket on Google Cloud, S3 credentials on every cloud, one stack identity | Buckets | Built against fakes, on a cluster: a Cloud Storage bucket granted to the stack identity, reached over S3 with its HMAC key, as Amazon S3 is with an IAM user's key; the stack identity is federated to the application's service account on EKS and GKE ([a bucket](deploy.md#a-bucket)) |
| The stack identity on a container service: made for every stack, with the platform's trust and the output `stack_identity` | Identity | Built against fakes, and its files pass `validate` with OpenTofu and Terraform; no platform attaches it yet ([the stack identity](#the-stack-identity)) |
| A bucket on Azure: a storage account and a container behind Versity Gateway | Buckets on Azure | Built on a cluster, against fakes: a storage account that takes no key, behind a private endpoint, with Storage Blob Data Contributor on its container for the stack identity, which the gateway's Kubernetes service account takes; the gateway runs as a Deployment ([a bucket](deploy.md#a-bucket)). Its files pass `validate`, and the gateway runs against Azurite (`make bucket-gateway-check`); not run on a real account. On Container Apps the needs give the gateway's spec (`needs.Gateway`), or the account itself to a chart that lists `azure-blob`; that platform runs neither yet |
| Verified TLS to every managed database and cache, and their protection against deletion | Managed databases | Built for every platform's needs: strict TLS and the certificate authority file, protection on by default in small and production, an Azure MySQL server in a delegated subnet. The file reaches the application on a cluster; on a container service it waits for that platform ([certificate authority files](#certificate-authority-files)). Checked with fakes, goldens and `validate`; not run on a real account |
| The console: where a project runs, estimates, health, practice mode | Console | Not built |
| Images resolved to a digest for the platform's architecture, and downtime shown before apply | Safe updates | Built for every platform: the cluster shows the digests and still pulls by tag; each container service deploys `w.pinnedImage` and reports its own downtime when it is built. Tested against a fake registry and the fake platform |
| The updater as the platform's scheduled job | Updater | Not built |
| A run on a real account | Verification | Not run on any cloud |

## Sources

- AWS: [Service Connect](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/service-connect.html),
  [the deployment circuit breaker](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/deployment-circuit-breaker.html),
  [secrets as variables](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/secrets-envvar-secrets-manager.html),
  [EventBridge Scheduler](https://docs.aws.amazon.com/scheduler/latest/UserGuide/what-is-scheduler.html).
- Google Cloud: [Direct VPC egress](https://cloud.google.com/run/docs/configuring/vpc-direct-vpc),
  [jobs](https://cloud.google.com/run/docs/create-jobs),
  [health checks](https://cloud.google.com/run/docs/configuring/healthchecks),
  [secrets](https://cloud.google.com/run/docs/configuring/services/secrets),
  [jobs on a schedule](https://cloud.google.com/run/docs/triggering/using-scheduler),
  [remote repositories](https://cloud.google.com/artifact-registry/docs/repositories/remote-repo).
- Azure: [apps calling each other](https://learn.microsoft.com/en-us/azure/container-apps/connect-apps),
  [jobs](https://learn.microsoft.com/en-us/azure/container-apps/jobs),
  [health probes](https://learn.microsoft.com/en-us/azure/container-apps/health-probes),
  [secrets](https://learn.microsoft.com/en-us/azure/container-apps/manage-secrets),
  [virtual networks](https://learn.microsoft.com/en-us/azure/container-apps/custom-virtual-networks).
