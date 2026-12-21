# Questions people ask

These are the questions people ask when they first hear "one API in front
of many sandbox providers". Each answer says what Differently does about the
concern and where it stops.

## Do I need all of this?

### Do I need Postgres?

No. One server keeps its records in files, which is the default, or in
SQLite, which the Helm chart uses. Postgres is for several replicas, which
share their records so that the API survives the loss of a machine
([store drivers](adapters/stores.md)).

### Do I need everything Differently does?

No. The smallest setup is one server and one place to run sandboxes: a
provider account, or OpenSandbox on a machine of yours. Quotas, a second
provider, snapshots, replicas and application stacks are off, or not
installed, until you want them. [Pick what you need](guides/pick-what-you-need.md)
starts from the need and names what each piece takes.

### Do I need my own machines?

No. [One server and a provider account](deploy/one-server.md) runs sandboxes
at Freestyle or Daytona. Your own machines come in when code or data must
stay with you.

## Images, snapshots and moving between providers

### Do I need my image or snapshot on every provider?

Yes. Each backend boots its own images, and nothing copies one between
providers. You build the baseline once on each provider you want to use and
register them under **one name**, with one command on a running server:

```bash
differently admin template set python --image opensandbox=registry.example.com/python:3.12 --image daytona=python-312
```

Your code asks for that name, and Differently sends the request only to
pools that have it, and gives each backend its own image. Adding a provider
later is the same command with one `--image`, and nothing restarts. The
server's config file can declare templates too. `differently templates`
shows which pool has what, and a request for a baseline that no permitted
pool has fails at once with that reason.
[One baseline on every provider](guides/baselines.md) has the steps.

### Are snapshots portable between providers?

No. A snapshot stays with the backend that took it. You do not have to
remember where. The snapshot's record names its pool, and a restore or a
fork is sent there. If that pool is busy the new sandbox waits. If the
request cannot run there, it is refused with the reason, not started
somewhere it could not work.

### Can a running sandbox move to another provider?

No. Differently chooses the pool once, when the sandbox is created, and the
sandbox stays there. Backends have different runtimes and memory formats, so
there is no live migration. This is also why adding, draining or removing a
provider never disturbs work that is already running. To move the contents
of a sandbox, copy its files through the API into a new one.

### Do all providers do the same things?

No. One backend takes memory snapshots, another cannot fork, a third has no
stop and start. `differently capabilities` lists them side by side. When
your code needs a
feature it says so, and only pools that have it are considered. If none
does, you get `unsupported_capability` with the feature named, not a
sandbox that fails later. The [provider catalog](providers/README.md) says
what each adapter supports and what has been tested against the real
provider.

## Your code and your operators

### Does my code change when we add or switch a provider?

No. Code asks for a size, a template, a feature or a data classification,
never a backend. Operators add a pool, drain one, or send new work
elsewhere (`differently admin pool use <pool>`), and running sandboxes stay
where they are. [Keys and providers](guides/keys-and-providers.md#switch-new-sandboxes-between-providers)
shows the commands.

### What happens when a provider is down?

Differently checks each pool's health every few seconds. New sandboxes go to
another pool that policy permits, or wait in the queue until one is ready.
Sandboxes already on the unreachable pool are not moved. Calls to them fail
with `provider_unavailable` until the pool is back. A failure that belongs to one
sandbox, such as an image that cannot be pulled, fails that sandbox and
leaves the pool in use for the others.

### Why not call the provider's SDK directly?

With one team, one backend and no plan to change either, do that.
Differently is for when you want to be able to change provider without
changing your code, or when there are several teams or more than one
backend, and someone has to answer who may create sandboxes and how many,
which data may leave your network, and where a given sandbox ran. [Differently explained](explainer.md)
explains it.

## Trust and control

### Could my code end up on a provider I did not choose?

Not unless an operator allows it. The default is private pools only. An
external provider receives work only after an operator approves that pool
in policy, and data classified `private-only` never leaves private pools
whatever the policy says. Every sandbox keeps a record of which pools were
considered and why it was placed where it was. See
[placement policy](scheduling/placement-policy.md).

### Is Differently another vendor in the path?

No. It is software you run. It is Apache-2.0 and self-hosted, it sends no
telemetry, and there is nothing to sign up for. Provider keys are stored sealed in your installation or
referenced from your own secret store, and are never returned by the API.

### Does it run the sandboxes?

No. Isolation, boot time and density belong to the backend you choose, by
default an [OpenSandbox](https://github.com/opensandbox-group/OpenSandbox)
server on your own hosts. Differently records what each pool declares and
reports it.

## Running it

### Do I need Kubernetes?

Not to try it. [Three commands](guides/quickstart.md) run it on a laptop.
To isolate sandboxes without it, use [one server and a provider
account](deploy/one-server.md) or [one Docker host](deploy/docker.md). For a
team on its own machines, the tested path is one Linux VM, where the
[guide](deploy/single-vm.md) installs a single-node Kubernetes (k3s) for
you. It ran on Azure, last on 2026-10-29. The Helm chart also installs on a
[cluster you already have](deploy/kubernetes.md), which has run on k3s. Of
the managed clusters, EKS and AKS have not been run. On GKE
sandboxes ran on 2026-12-04 and 2026-12-10, and the end-to-end suite has
not run there.

### Does it slow things down?

Commands and file transfers pass through Differently on their way to the
backend, which is one more hop. There are almost no measurements yet, and
[reliability and performance](reliability-and-performance.md) says so and
lists the ones to take.

### Is it ready for production?

No. It is a pre-release. The [deployment overview](deploy/README.md) says
what has run on real infrastructure and what has not, and the
[roadmap](roadmap.md) says what is planned.

## If you deploy applications too

### Do I need Kubernetes to deploy an application?

No. An application deployed from its Helm chart runs on a Kubernetes
cluster or, with no cluster, on the cloud's own container service: Amazon
ECS on Fargate, Google Cloud Run or Azure Container Apps. The chart is the
same one, and `differently chart check` says for each of the four whether
it can run there ([deploy with no cluster](stacks/without-a-cluster.md)).

**Where it stops.** A chart with an object only Kubernetes has, such as a
StatefulSet, a DaemonSet or a custom resource, runs on a cluster, and so
does a stack with `egress` rules. Differently runs no updater on a
container service. A person runs `differently update`, or a schedule of
yours runs `differently update --due`. `updates.auto` with the default
updater, which runs in a cluster, is refused there
([updates](stacks/platforms.md#updates)). OpenSandbox, the
private sandbox runtime, needs a cluster too. None of the three
container services has deployed a stack in a real cloud account. Each is
tested against fakes of its cloud's tools, with the real Helm
([where a stack runs](stacks/platforms.md)).

### Has deploying an application run in a real cloud account?

Twice, both times on a Google Cloud cluster that `differently cloud apply`
created.

- On 2026-12-04 OpenWork 0.18.76 was deployed from its published chart.
  `differently apply` created Cloud SQL for MySQL and Memorystore for
  Valkey, ran the migration and installed the chart, which answered over
  HTTPS with Let's Encrypt certificates
  ([the run](stacks/verification.md#run-on-google-cloud-december-4-2026)).
- On 2026-12-09 OpenWork 0.18.78 was updated to 0.18.79 through its signed
  update feed, and a fresh 0.18.79 reached Cloud SQL and Memorystore over
  verified TLS
  ([the run](stacks/verification.md#run-on-google-cloud-december-9-2026)).
  A test stack was given a Cloud Storage bucket and an identity of its own
  ([the run](stacks/verification.md#run-on-kind-updates-and-limited-access-december-9-2026)).

**Where it stops.** Nothing has run on AWS or Azure, and no stack has run
with no cluster. ECS, Cloud Run and Container Apps are tested against fakes
of each cloud's tools only. So are verified TLS, the stack identity and
managed buckets on AWS and Azure.
[Verifying stacks on real accounts](stacks/verification.md) is the order to
prove the rest, with each step's cost.

### Does an application deployed from its chart get a key to its bucket?

Yes, on every cloud. A bucket an application declares in its chart is
handed to it over the S3 protocol, as an endpoint, a bucket, a region and
an access key, under the same names everywhere. On AWS the key is an IAM
user's for that bucket alone. On Google Cloud it is an HMAC key of the
stack's own service account, which each of the stack's buckets is granted
to. The key is made when a person applies the stack and kept only in the
stack's Kubernetes Secret, never in Terraform state, a plan, a command line
or a log. When the chart also names the service account its pods run as,
that service account takes the same identity on the cloud (EKS Pod
Identity, Workload Identity Federation for GKE), so the application may
use the cloud's own SDK instead of the key. On Azure the bucket is a
storage account that takes no key at all. Differently runs Versity Gateway
beside the stack, signed in to the account as the stack identity, and the
application is handed the gateway's own access key, kept the same way.

**Where it stops.** The three recipes are tested against fakes and none has
created a bucket in a real account. The Azure gateway has run against
Azurite, the Azure Storage emulator, not a real storage account. The
updater in the cluster never makes a key, and on Google Cloud a lost key
is replaced by a person with `differently apply`. On Azure a bootstrap's
runner refuses a managed bucket, since it may not assign the role the bucket
gives the stack identity. On Container Apps the gateway runs as one more app
of the stack, with its key in the stack's key vault, and a chart that lists
`azure-blob` is given the storage account itself, with no gateway, as it
is on AKS when every pod of the chart carries Microsoft Entra Workload ID's
label. See
[a bucket](stacks/deploy.md#a-bucket).

## Something missing?

[Open an issue](https://github.com/different-ai/differently/issues) with the
question. If it comes up twice, it belongs on this page.
