# Where a stack runs: a cluster or the cloud's container service

| | |
|---|---|
| Status | **Built: a stack runs on its target's Kubernetes cluster, on Amazon ECS on AWS Fargate, on Google Cloud Run or on Azure Container Apps.** Built: `runsOn` and the rules, `runs on:` in `diff`, where a chart can run in `chart check`, the container services in `discover`, and the one platform interface every stack's diff, apply and update go through. A stack runs on a container service when its target has no cluster, or where its `runsOn` says: ECS on AWS ([what ECS settled](#settled-by-ecs)), Cloud Run on Google Cloud ([Cloud Run](deploy.md#on-cloud-run)), Container Apps on Azure ([what Container Apps settled](#settled-by-container-apps)). Every other stack runs on a cluster. This page was written on 2026-12-07 as the design, and still says why each choice was made: [the status table](#status) says what is built and how each piece was checked, and the "Settled by" sections record where the build differs from the design. To deploy, start with [deploy with no cluster](without-a-cluster.md). |
| Checked on | No container service has run in a real cloud account. ECS, Cloud Run and Container Apps are tested against fakes of `aws`, `gcloud`, `az` and OpenTofu, with the real Helm, and the Terraform they write passes `validate` with OpenTofu and Terraform. On a cluster, stacks ran on Google Cloud: OpenWork 0.18.76 on 2026-12-04 ([the run](verification.md#run-on-google-cloud-december-4-2026)) and OpenWork 0.18.79 on 2026-12-09 ([the run](verification.md#run-on-google-cloud-december-9-2026)); nothing has run on AWS or Azure. The translations below come from each cloud's documentation and from OpenWork's own modules for ECS, Cloud Run and Container Apps (its `dev` branch, read on 2026-12-07). |

A stack used to run on a Kubernetes cluster, and only there. That made
one chart the whole description of an application, but it also meant a
customer who would not run Kubernetes could not use stacks at all. A stack
now runs on any of four **platforms**:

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
3. Another stack on the same target says `runsOn: cluster`, or its chart,
   with that stack's profile and parts, can only run on Kubernetes, or the
   target already has a cluster: `cluster`. A cluster stays until a person
   removes it, so its stacks stay on it unless their `runsOn` says
   otherwise.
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
it. Nothing checks ahead whether it may create what a platform's recipe
creates: the first `apply` finds out from the cloud.

## What a chart may contain

`differently chart check` reports, for each platform, whether the chart can
run there and why not. A chart that uses only the objects below, within
[what each container service takes](#what-each-container-service-does-not-take),
runs on every platform. OpenWork's chart, at every part, renders only
these: four Deployments, four Services, two Ingresses, three CronJobs, the
migration Job, a ConfigMap, the stack's Secret and one
PersistentVolumeClaim. Its runner part meets one of those limits, as the
next paragraph says.

`chart check` answers for the chart with every part on. A stack is judged
with its own profile and parts: a part that only some platforms can run
keeps from the others the stacks that turn it on, and no other stack.
`chart check` names each object a platform cannot run, not the part that
renders it.
OpenWork's runner part is one. Its Deployment says `strategy: Recreate` and
keeps the runner's conversations on a volume, so a stack with the runner,
or with Workbot or its computers, which need it, runs on a cluster or on
ECS, where every change to it is downtime a person accepts, and is refused
on Cloud Run and Container Apps, which start a new revision beside the old
one. With every other part OpenWork runs on all four. The tests pin this
against the published chart where Helm can pull it.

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

### What each container service does not take

A chart made of the objects above can still ask for something one
container service cannot keep. Each such ask is named with its object, and
none is ignored. There are two kinds:

- **What `chart check` finds** keeps the stack off that service. With
  `runsOn` left out the stack runs on a cluster instead, by rule 3, and
  `differently cloud apply` plans a cluster for its target; `diff` says so
  on the `runs on:` line. With `runsOn` naming the service, the stack is
  refused.
- **What only `diff` finds**, when the platform translates the rendered
  chart, is refused either way, with what to change.

| On | `chart check` says the chart cannot run there | `diff` refuses |
|---|---|---|
| Every container service | A ConfigMap or a projected volume mounted as files: give its keys as variables. A native sidecar (an init container with `restartPolicy: Always`). A claim that is not ReadWriteMany and is used by more than one pod, and a block volume. What only a node gives: its network, process or IPC namespace, a privileged container, a `hostPath`, a variable from a pod field (`fieldRef`), a service account token | A second migration Job. An Ingress rule with no host. A Service in front of more than one Deployment |
| ECS on Fargate | One folder of a claim or an emptyDir (`subPath`): a volume is mounted whole. A Job or CronJob that calls one of the chart's Services by name: Service Connect names reach only from services | A second PersistentVolumeClaim: a stack has one volume, on EFS. A Secret mounted as one file alone (`subPath`): mount its folder |
| Cloud Run | Init containers. More than one container in a pod that listens on a port. A Service with more than one port. `strategy: Recreate` on a Deployment that mounts a claim. One folder of a claim or an emptyDir (`subPath`). A Secret mounted with all its keys instead of named ones, and two mounts in one directory. A value that names a Service in a form Cloud Run cannot rewrite ([names](#how-services-find-each-other)) | A Deployment that listens on no port, or on several when no Service says which. `replicas: 0`. A probe over HTTPS. `$(NAME)` in a command, an argument or a variable's value, which Kubernetes fills in and Cloud Run does not. A wildcard host, and more than 100 hosts |
| Container Apps | More than one container in a pod that listens on a port. `strategy: Recreate` on a Deployment that mounts a claim. A container's `workingDir`: Container Apps has no setting for the directory a container starts in, so set `WORKDIR` in the image | A second PersistentVolumeClaim: a stack has one Azure file share. An exec or gRPC probe: probes are HTTP or TCP. Containers of one pod that together ask for more than 4 vCPU or 8 GiB. A Service with more than 5 ports besides 80. A Secret or an image pull Secret the chart renders itself: Differently writes the stack's secrets to Key Vault |

The table has what a chart's author is most likely to meet; `chart check`
and `diff` print every reason.

Some asks are kept in another form, with a note in `diff`: an exec probe
on Cloud Run becomes a check that the port listens, and `strategy:
Recreate` without a claim on Cloud Run and Container Apps runs with the old
and the new revision side by side. On ECS `strategy: Recreate` is kept as
written, and every change to such a stack is
[downtime](deploy.md#downtime) a person accepts. A CronJob's
`concurrencyPolicy: Forbid` or `Replace` is noted on all three: a container
service starts a scheduled run whether or not the last one ended.

Cloud Run's one load balancer also publishes more than the chart routes,
where a cluster's ingress answers 404. A request for a name the stack does
not give reaches the first host's service, which `diff` says at the first
install. A path a host's rules do not name, when none of them is `/`,
reaches that host's service, which `diff` notes with any change.
[What the foundation settled](#settled-by-the-foundation) has the reason
for each.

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

A platform's removal takes away what its recipe made to run the stack and
leaves what holds its data, the same on every platform: the secrets, the
volumes and shares, their backups and vaults, the buckets and the logs.
[`differently remove`](deploy.md#remove-a-stack) runs it, then deletes the
stack's secrets and destroys its needs after a snapshot; the volumes,
shares, their backups and the logs stay.

## How services find each other

Charts name each other by their Service, such as
`http://den-api:8788`.

- **ECS:** each Service becomes a Service Connect name in a namespace of the
  stack's own, so the same address works unchanged, short name included.
  That matters: OpenWork's Den accepts plain HTTP only to a one-word host
  name, which is why OpenWork's ECS module reaches its runner through
  Service Connect.
- **Container Apps:** apps in one environment reach each other by name
  over the environment's internal network
  ([apps calling each other](https://learn.microsoft.com/en-us/azure/container-apps/connect-apps)).
  Differently names each app after the Service that sends to it, so
  `http://den-api:8788` keeps working, short name included; a longer form
  (`NAME.NAMESPACE`, `NAME.NAMESPACE.svc.cluster.local`) is rewritten to the
  short one, which is the only one the environment answers. Container Apps
  redirects plain HTTP to HTTPS unless the app's ingress sets
  `allowInsecure`
  ([ingress](https://learn.microsoft.com/en-us/azure/container-apps/ingress-overview#http)),
  so:
  - an app no Ingress routes to gets internal ingress with `allowInsecure`:
    plain HTTP by name works, and nothing outside the environment reaches
    it;
  - an app an Ingress routes to gets external ingress, HTTPS only;
  - a Service port other than 80 is also exposed inside the environment
    as an additional TCP port under its own number
    ([additional TCP ports](https://learn.microsoft.com/en-us/azure/container-apps/ingress-overview#additional-tcp-ports)),
    so `NAME:PORT` reaches the same container. TCP is passed through, with
    no redirect.
  - A value that calls a public app over plain HTTP on port 80 would be
    redirected, so Differently rewrites it to the container's port, which
    it exposes the same way: `http://web` becomes `http://web:3000`. A
    container that itself listens on 80 is refused, named, because no port
    is left that answers plain HTTP.

  OpenWork's module calls the other app's public default address instead;
  this keeps the chart's address and the public address HTTPS-only.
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
| Container Apps | One Key Vault secret per key, in a vault of the stack's own | A Key Vault reference on the app, read with the stack identity, as a variable |

A value reaches the store without passing through Terraform state or a
command's arguments. Each platform writes it with its cloud's CLI, from a
file only the user running `apply` can read, removed at once: `aws
secretsmanager put-secret-value --secret-string file://…` on ECS, `gcloud
secrets versions add --data-file` on Cloud Run and `az keyvault secret set
--file` on Container Apps. OpenWork's modules reach the same end with a
write-only Terraform argument.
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
- Each platform mounts it by its own means. Container Apps mounts the keys
  as a secret volume on the app, each from the stack's vault at the path the
  chart gives ([settled by Container Apps](#settled-by-container-apps)).
  Cloud Run mounts each named key as a secret volume in the file's
  directory. Fargate mounts no secret as a file, so ECS writes it into a
  task volume before the application's container starts
  ([settled by ECS](#settled-by-ecs)).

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
validation record first. `apply` prints the records to create, and a
[DNS entry](../guides/dns.md#point-a-zone-at-a-stack) that names the stack
writes them in its zone, the validation records included. On Cloud Run
`apply` does not wait for the certificate, which Google issues once the
records point at the load balancer.

On Container Apps each Ingress host is a custom domain on the app the
Ingress routes to, with a free managed certificate
([custom domains and managed certificates](https://learn.microsoft.com/en-us/azure/container-apps/custom-domains-managed-certificates)).
Azure checks two records before it issues one: a CNAME from the host to the
app's address, or an A record to the environment's address for an apex
name, and a TXT record `asuid.HOST` with the app's verification ID.
`differently apply` prints both once the app exists, and a DNS entry that
names the stack writes both. `diff` looks the
records up; when both are there, apply adds the host and then binds the
certificate, the two steps Azure documents. A host still waiting for its
records changes nothing and keeps nothing waiting: the app is served at
its own address meanwhile.

A host whose paths go to more than one app, such as OpenWork's `api.`
host, which sends `/v1/ai` to its gateway, is a route configuration of the
environment instead: Container Apps' rule-based routing
([rule-based routing](https://learn.microsoft.com/en-us/azure/container-apps/rule-based-routing)). Each such host gets one, named after the stack
and the host, with a rule for each path, sent to the app that runs the
Service the Ingress names. Kubernetes takes the longest matching path and
Container Apps the first rule that matches, so the rules go longest
first, an exact path before a prefix of the same length. A `Prefix` path
matches by path segment, as on Kubernetes, an `Exact` path whole, and `/`
every path. The host is the route configuration's custom domain, with a
managed certificate in the same two steps; Azure checks an A record to the
environment's static IP and a TXT record `asuid.HOST` with the
environment's verification ID
([custom domains with rule-based routing](https://learn.microsoft.com/en-us/azure/container-apps/rule-based-routing-custom-domain)). A host whose every path
goes to one app stays that app's custom domain.

## Private images

OpenWork's images are on ghcr.io and private.

- ECS and Container Apps pull them with the registry's credentials, kept in
  the secret store. On ECS the credentials go only to the containers whose
  image is on the registry the stack signs in to: the helper that writes a
  Secret's files, and a sidecar from another registry, pull without them.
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
fallback. What a platform's code is given:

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
  chart has no migration or says its migration can be undone, because
  otherwise the old code would run on a changed database. So the circuit
  breaker's own rollback is on only for such charts, and every platform
  reads the chart the same way. OpenWork's ECS module turns it off for its
  API for the same reason.
- **Status** for `differently console`'s Health tab comes from the
  platform: ECS service events and running counts, Cloud Run revision
  conditions, Container Apps revision health. On a container service the
  tab also says what the target's health job last wrote.

### The health job

A stack on a cluster has the cluster to ask. A stack on a container
service has nothing of its own that keeps looking, so `differently apply`
puts one small job on each target whose stacks run on a container service:

| | Started by | Runs as |
|---|---|---|
| ECS | An EventBridge Scheduler schedule | An ECS task on Fargate (0.25 vCPU, 512 MiB) with a task role |
| Cloud Run | A Cloud Scheduler job | A Cloud Run job with a service account |
| Container Apps | The job's schedule trigger | A Container Apps job with a user-assigned managed identity |

Every 15 minutes it runs the updater's image for the target's cloud as
`differently health record`. It reads each stack's health as `differently
console` does, through the platform, and writes it to the target's state
bucket at `stacks/<stack>/health.json` with when it read it. It reports to
nothing outside the account.

For a stack with a version range it also says when an update is ready. It
fetches the stack's signed feed and checks it as `differently update` does:
the publisher's signature with the keys the setup file or the stack's
update record trusts, the feed's expiry, and a sequence no older than the
record's. Only then does it choose: the newest release within the range
and the channel, newer than the version running, not held by an earlier
failed update, and where the release's rollout has reached this
installation. It writes that version in the same health record. It reads
the stack's update record and never writes it, fetches no chart, and
changes nothing: the chart's digest, its own update rules and any
downtime are checked by the update that takes it. A feed it cannot fetch
or trust is written as the reason, with no version, and never as up to
date. The feed is the one place it calls outside the account: one host per
stack, the address the setup file's `updates.feed` gives or else the one
the chart's description names, over https, with no redirect off https and
a 30-second timeout.

`differently status` prints each stack's health: from that record on a
container service, from the cluster on a cluster. It exits with an error
when a stack is not healthy, so a script can use it, and `-o json` gives the
same as data. A record older than three of the job's runs means the job
has stopped: `status` and the console say so, and where its runs are
(the ECS cluster's stopped tasks and its CloudWatch log group, the Cloud
Run job's executions, the Container Apps job's executions). Under each
stack, `status` also lists the DNS entries that name it, and whether their
provider still holds every record
([see whether the records still match](../guides/dns.md#see-whether-the-records-still-match)).

When the job found an update ready, `status` adds a line such as
`Update ready: 1.5.0 (1.4.2 runs), offered by its signed feed; differently
update takes it, and nothing takes it on its own.`, and the console's
Health tab says the same sentence under the job's reading. A feed it could
not read is one sentence in both too, with the reason. Nothing in the account acts on
it: a person or a schedule of theirs takes it with `differently update`
([updates](#updates)).

Its identity can read the platform and write only the stacks' records:

- **ECS**: `ecs:DescribeServices` on the target's ECS cluster's services,
  `s3:GetObject` on each stack's release record and `s3:PutObject` on its
  health record.
- **Cloud Run**: Cloud Run Viewer on the project, Cloud Run Invoker on the
  job alone, which Cloud Scheduler starts as the job's service account,
  and Storage Object User on the bucket under a condition naming each
  stack's health record.
- **Container Apps**: a custom role that reads the container apps, their
  revisions and the storage account, in the target's resource group;
  Storage Blob Data Reader on each stack's release record; and a custom
  role that may only write blobs, on each stack's health record. Storage
  Blob Data Contributor would also let it delete the container.

For each stack with a version range it may also read that stack's update
record, `stacks/<stack>/updates.json`, for the versions held: `s3:GetObject`
on ECS, Storage Object Viewer under a condition naming the object on Cloud
Run, and Storage Blob Data Reader on the blob on Container Apps. Outside
the account the job then calls one host per such stack, its feed's, and
nothing else. A security group cannot name a host, so on ECS its task may
reach port 443 anywhere, which also reaches the AWS APIs; Cloud Run and
Container Apps jobs reach the internet by default. With no stack on a
version range the job calls nothing outside the account.

These are declared rights, like [the updater's](updates.md#when-the-updater-needs-more-rights):
`apply` gives the identity exactly these grants and records them in the
target's bucket at `shared/health-job.json`, with the release that declared
them. Before it reads anything, the job works out what its own release
needs for the stacks it was given and compares that with the record. When
it needs more, it reads nothing: each stack's record says it stopped and
why, `status` reports it, and `diff` shows the grants that grew under
`health job/<target>`. The next `apply` is the approval. The job runs no
Terraform, so it cannot widen its own rights. Its state is
`shared/health-job.tfstate` in the same bucket.

A development build of the CLI has no published updater image and plans
no health job, unless `DIFFERENTLY_UPDATER_IMAGE` names one by digest. An
image named by tag alone is refused.

Only a plain `differently apply` plans the job, from all of a target's
stacks. `apply --stack`, which the
[workflow for GitHub Actions](ci.md#what-the-workflow-does) runs, and
`apply --from`, which deploys one stack from a
[rendered folder](render.md), plan none and leave the job as it was.

Not built yet:

- Removing the job once a target no longer runs a stack on a container
  service: `apply` leaves it in place.
- A health job from a bootstrap's runner. The runner cannot give roles (on
  Azure it may give only Key Vault Secrets User), so it skips the job and
  says so; a person's `apply` makes it.
- An Arm task on ECS: the task is x86-64.
- A run on a real account. The recipes are checked with goldens that
  `make infra-validate` validates with OpenTofu, and the job, `status` and
  the console with fake cloud CLIs. Not known yet: whether
  `roles/storage.objectUser` under a condition on one object is enough for
  `gcloud storage cp`, whether Storage Object Viewer under such a condition
  is enough for `gcloud storage cat`, and whether the Azure role that may
  only write blobs is enough for `az storage blob upload --auth-mode
  login`. No run on a real account is planned for this release.

## Updates

A stack on a container service is updated by a person with `differently
update`, or by `differently update --due` with
`updates.runner: external`, through the same steps as on a cluster: the
signed feed, the window, the platform's own rollout, the health watch, and
the platform's rollback when the chart has no migration or says its
migration can be undone.
Its update record is kept beside the stack's state in the target's bucket,
`stacks/<stack>/updates.json`, where `apply` writes it too, read and written
with the cloud's CLI as whoever runs the command. The rollout of a release
over installations is seeded with the state bucket's name, which holds the
installation, the target and its account, as the namespace's UID seeds it
on a cluster.

Differently runs nothing in the account that updates a stack on a container
service: a person takes an update with `differently update`, or a schedule
of their own runs `differently update --due` with `runner: external` (a cron
job, a scheduled workflow), with that person's or that schedule's access. A
stack on a container service with `updates.auto` and the default
`runner: cluster` is refused, with the two ways on:
`updates.runner: external`, or `runsOn: cluster`. Without `updates.auto`
there is no updater to place, so the stack is accepted and a person updates
it.

What the account does run is [the health job](#the-health-job), which reads
the signed feed of each stack with a version range and says when an update
is ready, in `differently status` and the console. It has no right to
deploy and takes nothing: the update is still a person's `differently
update`, or their schedule's.

**Designed, not built: the updater as the platform's scheduled job.** On a
cluster the updater is a CronJob. On a container service it would be the
platform's scheduled job running the same `differently update` code:

| | Started by | Runs as |
|---|---|---|
| ECS | EventBridge Scheduler | An ECS task with a task role |
| Cloud Run | Cloud Scheduler | A Cloud Run job with a service account |
| Container Apps | A schedule trigger | A Container Apps job with a managed identity |

Its identity would change only that stack's resources, its needs and its
state, under the rules the in-cluster updater's identity follows, so that
it could update an application that uses a managed database, including the
snapshot before an update. `updates.runner` has no value for it yet: the
two it takes are `cluster` and `external`.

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

A stack on a container service has no nodes to pay for when it is idle,
but it does pay for the load balancer or environment, the always-running
instances of its services, and the managed needs. A trial of OpenWork at
its smallest is expected to cost well under a dollar an hour on each
cloud.

What is priced today: `differently cloud estimate` prices each target as
`cloud apply` places it, at public reference rates: a cluster's nodes, or
for a target with no cluster the NAT gateway of the network Differently
creates on AWS, and for each stack on a container service its services and
load balancer, with the project page's own code described below. The
console's project page prices a
cluster's nodes and each managed need as `diff` resolves it, for the
platform the stack runs on. On ECS it also prices the Fargate tasks
from the chart as Helm renders it for the stack, each service's task size
(its resource requests rounded up to a size Fargate runs) times its task
count, a service that scales at its fewest tasks; the Application Load
Balancer a public address gets, by the hour; and the NAT gateway of a
network Differently creates. CloudWatch Logs, LCUs and data processed are
billed by use and left out. Where the chart cannot be rendered (no Helm,
practice mode) the tasks are named as unpriced and the total says it is a
subtotal. On Cloud Run it prices each service's fewest instances times
its instance size, all month, because Differently keeps each one's CPU
allocated, and the load balancer's forwarding rules by the hour; the free
tier is named, not subtracted, and Cloud Logging is left out. On Container
Apps it prices each app's fewest replicas times its replica size at the
active rates, all month, and says how low that goes if every replica sits
idle; the free grant is named, not subtracted, and requests, job
executions, the Log Analytics workspace and Key Vault are left out. The
step for each platform in [verification](verification.md) gives the exact
list before anything is run.

## Compared with OpenWork's own modules

OpenWork maintains a Terraform module for each of these services, written
by hand from the same images as its chart. Reading them showed what each
leaves out, and what this design takes from them.

| | OpenWork's modules | A stack on a container service |
|---|---|---|
| Where the application is described | Once per cloud, beside the chart | The chart, once |
| Scheduled jobs (usage audit, GitHub reconcile, inference retention) | Left out on all three clouds | Translated from the chart's CronJobs |
| Workers and sandboxes | A stub provisioner on Cloud Run and Container Apps; the gateway and automations off on Cloud Run | The `sandboxes` need, the same on every platform. OpenWork's runner part, which uses it, runs on a cluster or on ECS only ([why](#what-a-chart-may-contain)) |
| The network | The customer's, given as inputs (none made on AWS) | The customer's when named, otherwise one Differently makes |
| The database | Made by the module; public IP on Cloud SQL by default | The needs' recipes, private to the stack's network |
| DNS | Route 53 records on AWS; listed for the customer on the others | Listed by `apply` on every cloud, and written by a DNS entry that names the stack, at any of five DNS providers |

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
  cluster keeps in this build: `egress`, which is a NetworkPolicy. Naming a
  container service for such a stack is refused with that reason, never
  deployed without it. A version range does not hold a stack on a
  cluster: the rules read its chart at the version installed on the
  container service while it is in the range, or else at the newest the
  range allows, so a new release never moves a deployed stack.
  `updates.auto` with the default `runner: cluster` asks for the updater in
  a cluster, which a container service has no place for yet: such a stack
  is refused there, with the two ways on (`updates.runner: external`, or
  `runsOn: cluster`), and is never given a cluster it did not ask for
  ([updates](#updates)). The rules read a chart only when
  the target's container service is built, and all three are.
- **A `runsOn` is checked twice.** The loader checks the name and that a
  container service is the target's cloud's, at the file and line. `diff`
  and `apply` refuse one that names a platform the build does not have,
  which no longer happens: all four are built, and the refusal stays for a
  platform added later.
- **Cloud Run's rewrite** also takes `scheme://NAME` with no port. A value
  that is only a Service's name counts as a mention it cannot rewrite, as
  does `NAME:PORT` without a scheme.
- **A ServiceAccount** the pods run as becomes the platform's identity for
  them; it does not keep a chart on a cluster.
- **A Secret read as files** runs on ECS, which writes the files before the
  containers start ([settled by ECS](#settled-by-ecs)), on Container Apps,
  as a secret volume, and on Cloud Run when each key it mounts is named and
  has a directory of its own. A ConfigMap read as files is refused on every
  container service.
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
  autoscaler's maximum. Each platform maps it to its own scaling rule
  ([what a chart may contain](#what-a-chart-may-contain)).
- **`discover`** checks that the API is on and the account may call it,
  with read-only calls (`gcloud services list` and `gcloud run services
  list`, `aws ecs list-clusters`, `az provider show` and a GET of the
  subscription's Container Apps environments). Whether the account may
  create what a recipe creates is not checked ahead: the first `apply`
  finds out from the cloud.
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
- **A container that gives limits and no requests** is sized by its
  limits on every container service, as Kubernetes takes them.
- **An Ingress path has one reading on every container service**: `Exact`
  is that path alone, `Prefix` the path and what is under it, and `/` every
  path of the host. A path that is a pattern, or a `pathType` each Ingress
  controller reads its own way (`ImplementationSpecific`, or none) on a
  path other than `/`, is refused, named.
- **An emptyDir is one volume for the pod**: every container that mounts
  it shares it, an init container and the one it prepares files for
  included.
- **`strategy: Recreate` is kept or refused, never ignored.** A Deployment
  that says it asks that its old pods stop before the new ones start. ECS
  keeps that as a setting of the service (a minimum healthy percent of 0),
  and every change to the installed stack is reported as downtime
  (`rollout`), which a person accepts. Cloud Run and Container Apps start
  the new revision while the old one runs: a `Recreate` Deployment that
  mounts a PersistentVolumeClaim is refused there, since both revisions
  would write the volume, and one without a claim runs with a note that
  the two overlap. On a cluster Kubernetes stops the pods itself and
  `diff` reports nothing, as before.
- **One folder of a volume** (`subPath` on a mount of a claim or an
  emptyDir) is mounted on Container Apps. ECS and Cloud Run mount a volume
  whole, which would put the container elsewhere in the volume than on a
  cluster, so they refuse it, named.
- **A native sidecar** (an init container with `restartPolicy: Always`) is
  refused on every container service, which runs an init container to its
  end before it starts the others: make it one of the pod's containers.
- **A stack's `ingress`** names a cluster's IngressClass and certificate
  issuer. Off a cluster the way in and its certificate are the platform's
  own, so `ingress` is refused there, as `storage` is on a cluster.
- **A platform's removal keeps the stack's data.** A cluster's
  volumes are set to `persistentVolumeReclaimPolicy: Retain` before
  `helm uninstall`, which deletes the chart's claims; ECS keeps the
  secret, the volume with its backups and the logs in the configuration
  that stays; on Cloud Run and Container Apps the secrets, the volumes and
  their backups leave the state (`removed` blocks) and stay in the
  account. A removal whose plan would still destroy one of them is
  refused whole. `differently remove` runs it, then deletes the secrets
  and destroys the needs ([remove a stack](deploy.md#remove-a-stack)); a
  new installation does not yet take back what a removal left.
- **Cloud Run sizes an instance from the limits**, or from the requests
  when the chart gives no limits, because a limit is what a container may
  use. It refuses an HTTPS probe, which Cloud Run cannot send, and notes a
  TCP liveness probe and an autoscaler's CPU target other than 60%, which
  it cannot carry over.
- **Cloud Run puts a claim one pod writes on Filestore**, whatever its
  access mode, because a bucket has no file locks; only a ReadWriteMany
  claim several pods share is a bucket. Filestore is backed up daily by
  Backup and DR, kept `storage.backupDays` days (7 by default).
- **Removing a stack from Cloud Run keeps its secrets, its volumes
  (Filestore shares and buckets) and their backups**, as a cluster keeps a
  stack's Secrets: they leave the state with OpenTofu's `removed` blocks
  and stay in the project.
- **The local console chooses where a stack runs from the whole file**, as
  `diff` does, so rule 3 there sees the target's other stacks, and it plans
  the stack's needs for that platform: on a container service a trial
  takes the managed tier and a container is never offered.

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

- **Three configurations per stack**, in the target's state bucket beside
  the needs: its base (`stacks/NAME/ecs-base.tfstate`: the security group
  its tasks carry and an ACM certificate per host), its load balancer
  (`stacks/NAME/ecs-load-balancer.tfstate`: the stack's own Application
  Load Balancer and its group, with no listener) and its services
  (`stacks/NAME/ecs.tfstate`, with the listeners). The base is applied
  first, so each host's certificate is issued before anything else
  changes, and the load balancer right after it, so its address is known
  while apply waits for the certificates. The base's group is what the
  load balancer, the stack's other tasks and its volumes let in. On a
  listener the target names, the load balancer's configuration holds
  nothing.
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
- **The order of apply**: the cluster, the base, the load balancer with no
  listener, the wait until ACM issues each host's certificate (with the
  DNS validation record and the load balancer's address printed), a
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
  only, with one certificate per host and a rule per Ingress path, read as
  [every container service reads it](#settled-by-the-foundation); plain HTTP is
  redirected. On a listener the target names, the rules take free
  priorities in the range it gives, and a priority another rule holds is
  never taken. The load balancer is made before the wait for the
  certificates, with no listener, so it answers nothing until the services'
  configuration adds the HTTPS listener with the issued certificates.
  `apply` prints its address with the validation records, and a DNS entry
  that names the stack writes both in one review: ACM's validation records
  and the records to the load balancer, a CNAME or a Route 53 alias at a
  zone's apex. The load balancer is billed from when it is made, also
  while apply waits.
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
  back on its own only when the chart has no migration or says its
  migration can be undone. `Rollback` puts each service and schedule back
  on the task definition the record says it ran before, and the record's
  version goes back to the chart version that ran them.
- **Autoscaling**: a HorizontalPodAutoscaler becomes Application Auto
  Scaling on the service, with its minimum, its maximum and target
  tracking on the service's average CPU. One that allows 0 replicas keeps
  1, noted: with no task there is no CPU to follow, and nothing would
  start one again.
- **Schedules**: each CronJob is an EventBridge Scheduler schedule that
  runs its task, in the CronJob's `timeZone` (UTC when it gives none); a
  suspended one (`suspend: true`) keeps its schedule, disabled. The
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
  schedules, listeners, roles and Service Connect namespace go, then the
  load balancer's configuration is applied holding nothing. The base, the
  needs, the cluster, and anything the target names stay, and the record
  is forgotten. An `apply` after which no listener of the stack is on its
  own load balancer (it has no host any more, or its rules moved to a
  listener the target names) empties that configuration the same way,
  after the services' configuration.
- **Not built**: the updater as a scheduled task ([updates](#updates)).
  `apply` still waits for ACM to issue each certificate; a DNS entry that
  names the stack writes the validation records and the records to the
  load balancer while it waits.
- **Turned on after targets without a cluster.** Rule 4 chooses ECS only
  for an AWS target that has no cluster: rule 3 keeps the stacks of a
  target that has one on it, and a cluster that cannot be read counts as
  one. The target's own ECS cluster and HTTPS listener come from
  `targets.NAME.existing` (`ecsCluster`, `listener`,
  `listenerPriorities`); the stacks join them and Differently changes
  neither.

## Settled by Container Apps

Building the Container Apps platform settled these:

- **The environment.** A target's stacks share one Container Apps
  environment, made by Differently in the target's resource group
  (`differently-TARGET`, workload profiles, the Consumption profile, its
  logs in a Log Analytics workspace) in the target network's Container Apps
  subnet, in a state of its own in the target's bucket
  (`shared/container-apps-environment.tfstate`). A target that names its
  own environment (`existing.containerAppsEnvironment`) has its
  environment read back first, with `az containerapp env show`: it must have succeeded, be in the target's region and have
  the Consumption profile. Differently adds the stacks' apps to it and
  never changes it: its Terraform reads it with a data source. Removing a
  stack never touches either.
- **A stack's own state** is `stacks/STACK/container-apps.tfstate`, beside
  the needs', with a record (`container-apps.json`) of the version, the
  chart values given and each app's serving revision, which `diff`, health
  and rollback read. Neither holds a secret value.
- **The rollout.** Each app runs in multiple revision mode. Step 5
  applies, with `-target`, the vault, the file share and its mount and the
  migration's job, never the apps. Step 7 applies the apps and the
  scheduled jobs, with each public app's traffic held on the revision serving
  (`revisionName`), waits for every new revision to be healthy, then moves
  the traffic to the latest revision and deactivates the old ones, which
  Azure keeps (ten at most) for a rollback
  ([revisions](https://learn.microsoft.com/en-us/azure/container-apps/revisions),
  [traffic splitting](https://learn.microsoft.com/en-us/azure/container-apps/traffic-splitting)).
  A new revision that does not become healthy within ten minutes stops the
  update with the traffic where it was, and the record says the update
  failed.
- **Rollback** is `az containerapp revision activate` of each app's
  previous revision, the traffic set back to it and the current one
  deactivated, only when the chart has no migration or says its migration
  can be undone, and every previous revision is still there. Terraform is
  not run.
- **The migration** is started with `az containerapp job start` and read
  with `az containerapp job execution show` until it ends, for 65 minutes
  at most; the job's own timeout is an hour, as on ECS and Cloud Run.
  Scheduled jobs change with the apps, after the migration, so no
  scheduled run of the new image starts on the old schema. Container Apps
  starts a scheduled run even while the last one runs, as every container
  service does, so a CronJob's `concurrencyPolicy: Forbid` or `Replace` is
  noted, not kept. It reads a schedule in UTC, so a
  CronJob's `timeZone` is noted too, and it cannot pause a schedule, so a
  suspended CronJob (`suspend: true`) has no job until the chart stops
  suspending it.
- **The volume.** The one PersistentVolumeClaim is an Azure file share
  (SMB, the claim's size, in a storage account of the stack's own: TLS 1.2,
  HTTPS only, no public blob access), backed up
  every day at 03:00 UTC by Azure Backup, kept 7 days by default
  (`storage.backupDays` in the stack's entry, 0 to 90, 0 for none)
  ([Azure Files mounts](https://learn.microsoft.com/en-us/azure/container-apps/storage-mounts),
  [file share backup](https://learn.microsoft.com/en-us/azure/backup/azure-file-share-backup-overview)).
  The environment's storage mount carries the account's key, so it is
  written with `az rest` from a file only the user can read, never through
  Terraform, and removed with the stack.
- **Autoscaling.** A Deployment's replicas are the app's minimum and
  maximum. An autoscaler's minimum and maximum, and a CPU scale rule at its
  target, replace them
  ([scaling](https://learn.microsoft.com/en-us/azure/container-apps/scale-app)).
  An autoscaler's minimum of 0 is raised to 1, noted, because a CPU rule
  cannot wake an app that runs no replica. A Deployment of 0 replicas is
  refused: Container Apps would start one at the first request.
- **Sizes.** CPU and memory requests are rounded up to the nearest pair the
  Consumption profile allows (0.25 vCPU and 0.5 GiB up to 4 vCPU and
  8 GiB); more than 4 vCPU is refused.
- **Probes.** HTTP and TCP probes carry over; an exec or gRPC probe is
  refused, named, because Container Apps has neither. A failure threshold
  above 10, the most Container Apps allows, becomes 10 with a longer
  period, so the probe waits as long as the chart says. An initial delay
  above 60 seconds becomes 60, noted.
- **Paths.** A host whose paths go to several apps is a route
  configuration (`Microsoft.App/managedEnvironments/httpRouteConfigs`,
  API version `2026-07-01`, generally available since November 2025),
  in the stack's own state; see
  [public addresses](#public-addresses-and-certificates). While an update
  starts new revisions, each rule sends to the revision serving, as the
  app's own traffic does, and moves to the latest with it; a rollback
  points the rules back at the earlier revisions with `az rest`, as it
  does the apps' traffic. A path that is a pattern, or whose `pathType`
  is `ImplementationSpecific` (each Ingress controller reads that its own
  way), is refused unless it is `/`, and so is one host and path sent to
  two Services by two Ingresses.
- **What is refused**, each named: an Ingress for any host; a path a route
  configuration cannot match, or one host and path sent to two Services
  (above); a Secret the chart reads
  that Differently does not write; an image pull Secret without a
  `registry` sign-in; a mysql, postgres or redis in a container; a second
  migration Job; more than five Service ports besides 80; and more than
  1000 replicas.
- **Secret files.** A Secret the chart mounts as files, such as the
  certificate authority a need hands out, becomes a secret volume on the
  app (`storageType: Secret`): each key Differently writes, from the
  stack's vault, at the path the chart gives, or one file at the mount's
  path when the chart uses `subPath`
  ([secrets](https://learn.microsoft.com/en-us/azure/container-apps/manage-secrets)).
  A key Differently does not write, a `subPath` that is no key's file, or
  a path outside the mount's folder, is refused.
- **A secret's new value.** Each app reads its secrets from the stack's
  vault by a reference that names the version `apply` wrote, never the
  latest: Container Apps reads an unversioned reference again only within
  30 minutes. A changed value is a new version, so the reference changes,
  but a revision is made from the app's template, which a secret is not
  part of. When nothing else changed, `apply` restarts each app's revision
  serving (`az containerapp revision restart`) and waits for it to be
  healthy before the record, so the app runs on the new value before the
  old one is retired. An `apply` with no new value writes and restarts
  nothing.
- **Rights.** The only role the recipe assigns is Key Vault Secrets User,
  to the stack identity, on the stack's own vault. Whoever runs `apply`
  writes the secrets, so they need Key Vault Secrets Officer on the
  target's resource group, which Owner alone does not give. The recipe
  never grants it to them: a runner that applies cannot grant itself a
  right. `diff` says so on a first install, and a refused write names the
  missing right.
- **The S3 gateway** of a managed bucket, for a chart that speaks S3
  only, is one more container app of the stack with internal ingress in
  the environment, reached by its name like the chart's own Services and
  signed in to the storage account as the stack identity, which Container
  Apps attaches; its access key is kept in the stack's vault. Container
  Apps cannot run it as a user other than the image's or on a read-only
  file system, and its internal ingress lets in every app of the target's
  environment, so the key is what keeps the target's other stacks out. A
  chart that lists `azure-blob` gets the storage account itself and no
  gateway ([a bucket](deploy.md#a-bucket)).
- **`diff`** shows what the recipe makes on a first install (the
  environment, the vault, each app and job) and, after that, what the
  shared half compares, but does not run Terraform's plan for the stack:
  its recipe reads the environment, which a first install has not made.
  `apply` plans each step and says how many changes each made.
- **Not run on Azure.** Every step above is tested against a fake `az` and
  `tofu`, and the recipe's files pass `validate` with OpenTofu and
  Terraform. No subscription was used.

## Status

| Piece | Pull request | State |
|---|---|---|
| This design, and the reversal of "Kubernetes only" | This page | Written |
| The platform interface, the chart's portable form, `runsOn`, `chart check` per platform, `discover` | Foundation | Built: the cluster and the three container services sit behind one interface; a fake container service stands in for them in tests and practice mode. Checked in the tests, with the real Helm and fake clusters and clouds, and with `make stacks-check` on kind on 2026-12-07, where diff and apply ran through the cluster platform |
| A target without a cluster: rule 3 sees a cluster, `cloud apply` gives the network alone and never removes a cluster, the network's fields per placement, existing pieces | Targets without a cluster | Built. Checked in the tests with fake cloud CLIs, a fake Terraform tool and fake container services; not run on any cloud |
| ECS on Fargate | ECS | Built and turned on: rule 4 chooses it for an AWS target with no cluster, and `runsOn: ecs` moves a stack there. Checked with goldens that pass `validate` with OpenTofu and Terraform, and with a fake AWS CLI and OpenTofu for the rollout order, a failed migration, the secret, the circuit breaker, autoscaling, the backup, health, rollback and remove ([what ECS settled](#settled-by-ecs)). Not run on any AWS account |
| Cloud Run | Cloud Run | Built: `runsOn: cloud-run`, and rule 4 on a Google Cloud target with no cluster ([how-to](deploy.md#on-cloud-run)). Checked with golden recipes that `make infra-validate` validates with OpenTofu and Terraform, and with a fake `gcloud` and OpenTofu. Not run on Google Cloud. Images run by digest; a Secret's named keys mount as files; every service and job runs as the stack identity |
| Container Apps | Container Apps | Built and turned on: rule 4 chooses it for an Azure target with no cluster, and `runsOn: container-apps` moves a stack there. Built against fakes: the platform, its recipe and its environment, on Differently's environment or one the target names, and a host's paths to several apps through a route configuration; checked with a fake `az` and `tofu`, the real Helm, and `validate` with OpenTofu and Terraform ([settled](#settled-by-container-apps)). Not run on Azure |
| Needs on a container service's network, trials on managed tiers | Target network | Built: the needs join the target's recorded network with a cluster or without, ECS's tasks get the stack's own security group, an Azure MySQL server takes the delegated subnet, a trial on a container service is managed at the smallest tier and `provider: container` is refused there, and the sandboxes need names its pools. Checked in the tests with fake cloud CLIs, a fake Terraform tool and fake container services, and the needs' files with `validate`; ECS attaches the stack's security group and its needs' to every task ([settled by ECS](#settled-by-ecs)). Nothing ran on a cloud |
| A bucket on Google Cloud, S3 credentials on every cloud, one stack identity | Buckets | Built against fakes, on a cluster: a Cloud Storage bucket granted to the stack identity, reached over S3 with its HMAC key, as Amazon S3 is with an IAM user's key; the stack identity is federated to the application's service account on EKS and GKE ([a bucket](deploy.md#a-bucket)) |
| The stack identity on a container service: made for every stack, with the platform's trust and the output `stack_identity` | Identity | Built against fakes, and its files pass `validate` with OpenTofu and Terraform; ECS, Cloud Run and Container Apps each run the stack as it ([the stack identity](#the-stack-identity)) |
| A bucket on Azure: a storage account and a container behind Versity Gateway | Buckets on Azure | Built on a cluster, against fakes: a storage account that takes no key, behind a private endpoint, with Storage Blob Data Contributor on its container for the stack identity, which the gateway's Kubernetes service account takes; the gateway runs as a Deployment ([a bucket](deploy.md#a-bucket)). Its files pass `validate`, and the gateway runs against Azurite (`make bucket-gateway-check`); not run on a real account. On Container Apps the gateway is one more app of the stack, or a chart that lists `azure-blob` is given the account itself, as it is on AKS when every pod of the chart runs as its service account with Entra Workload ID's label; tested against fakes |
| Verified TLS to every managed database and cache, and their protection against deletion | Managed databases | Built for every platform's needs: strict TLS and the certificate authority file, protection on by default in small and production, an Azure MySQL server in a delegated subnet. The file reaches the application on a cluster, on ECS through a task volume written before the containers start, on Cloud Run as a secret volume for each named key, and on Container Apps as a secret volume ([certificate authority files](#certificate-authority-files)). Checked with fakes, goldens and `validate`; not run on a real account |
| The console: where a project runs, estimates, health, practice mode | Console | Partly built: the project page and the application editor say where a stack runs and why, in the rules' words; on ECS they plan its needs as ECS does, say the IAM role every task runs as, and name the ECS cluster and load balancer the target gives (`existing`). Checked in the tests with the real Helm, a fake AWS CLI and fake container services, and in practice mode with `runsOn: ecs` written in the file. On Container Apps the same lines use its words, the managed identity every app and job carries and the environment the target gives, checked in a unit test only. The project page's plan cards and costs describe it where it runs: on ECS the Fargate service, the load balancer (its own, or rules on the target's listener) and the managed needs, with no cluster or nodes unless the installation runs OpenSandbox, which keeps a cluster for the sandboxes alone. The managed needs, the Fargate tasks (from the chart rendered with Helm), a load balancer of the stack's own and a NAT gateway Differently creates are priced; CloudWatch Logs is billed by use and left out. On Container Apps the cards are the container apps in the environment apply creates or the target names, the environment's ingress for a public address, and the gateway app that serves a managed bucket over S3 when the chart does not speak Azure Blob; the details name the stack's Key Vault, and what the apps use, the Log Analytics workspace and Key Vault are named as unpriced. Checked in the tests and in practice mode with `runsOn: container-apps` written in the file. On ECS the status, Deployments, Health and the lock on where it runs come from the release record apply keeps beside the stack's state and each service's running tasks, read with the `aws` CLI; on Container Apps from the record apply keeps there and each app's serving revision, read with `az`; on Cloud Run from the stack's services and their revisions' versions, read with `gcloud`. Checked in the tests with fake AWS, Azure and Google Cloud CLIs. On Cloud Run the cards are the Cloud Run services and the external Application Load Balancer; the services are priced at the instance-based rates from the chart rendered with Helm (each service's fewest instances, all month, the free tier named and not subtracted) and the load balancer by its forwarding rules, checked in the tests with the real Helm. Not built: pricing Container Apps' own charges; the services' logs, CPU and memory, which are in CloudWatch, Azure Monitor and Cloud Monitoring. Practice mode renders no chart, so its check never fits a container service and rule 4 never chooses one there |
| Images resolved to a digest for the platform's architecture, and downtime shown before apply | Safe updates | Built for every platform: the cluster shows the digests and still pulls by tag; each container service deploys the digest and reports its own downtime. Tested against a fake registry and the fake platform |
| A health job per target on a container service, read by `differently status` and the console | Health job | Built against fakes: an EventBridge Scheduler task on ECS, a Cloud Run job with Cloud Scheduler, a Container Apps job with a schedule trigger, each writing every stack's health to the target's state bucket, and for a stack with a version range the update its signed feed has ready, after checking the signature, with declared rights that stop it when they grow ([the health job](#the-health-job)). Checked with goldens that `make infra-validate` validates and with fake AWS, Google Cloud and Azure CLIs; not run on any cloud. Not built: removing it, and making it from a bootstrap's runner |
| Updates of a stack on a container service by a person or an external runner, with the record beside its state | Updates on container services | Built against fakes: `differently update` and `update --due` with `runner: external` take a stack on a container service through its platform's rollout, watch and rollback, and keep the record in the target's state bucket ([updates](#updates)). Checked with the fake container service and a fake state bucket; not run on any cloud. A version range no longer holds a stack on a cluster; `updates.auto` with the default runner is refused there, never given a cluster |
| The updater as the platform's scheduled job | Updater | Not built |
| A run on a real account | Verification | No container service has run on any cloud. On a cluster, stacks ran on Google Cloud on 2026-12-04 ([the run](verification.md#run-on-google-cloud-december-4-2026)) and 2026-12-09 ([the run](verification.md#run-on-google-cloud-december-9-2026)); nothing has run on AWS or Azure |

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
  [virtual networks](https://learn.microsoft.com/en-us/azure/container-apps/custom-virtual-networks),
  [ingress](https://learn.microsoft.com/en-us/azure/container-apps/ingress-overview),
  [revisions](https://learn.microsoft.com/en-us/azure/container-apps/revisions),
  [custom domains and managed certificates](https://learn.microsoft.com/en-us/azure/container-apps/custom-domains-managed-certificates),
  [rule-based routing](https://learn.microsoft.com/en-us/azure/container-apps/rule-based-routing),
  [custom domains with rule-based routing](https://learn.microsoft.com/en-us/azure/container-apps/rule-based-routing-custom-domain),
  [the route configuration's ARM reference](https://learn.microsoft.com/en-us/azure/templates/microsoft.app/2026-07-01/managedenvironments/httprouteconfigs),
  [Azure Files mounts](https://learn.microsoft.com/en-us/azure/container-apps/storage-mounts),
  [managed identities](https://learn.microsoft.com/en-us/azure/container-apps/managed-identity).
