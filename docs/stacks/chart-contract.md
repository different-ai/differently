# The chart contract

| | |
|---|---|
| Status | Built: `differently chart check`, and `differently apply` [deploys a chart that passes it](deploy.md). |
| Checked on | The example chart in [examples/stacks/notes](../../examples/stacks/notes), in the tests, and OpenWork's own chart on 2026-12-02 ([what it found](../../examples/stacks/openwork/README.md)). The check itself installs nothing. |

Differently is being taught to run a whole application beside the sandboxes:
its services, its database, its secrets and its updates. The application
arrives as a **Helm chart**, because that is how applications for Kubernetes
are already packaged. Helm starts and updates the containers. Differently
does what a chart cannot do alone: it gives the application a database,
writes the secrets, and runs the update in a safe order
([what is built](deploy.md)). Where this is going, and how it compares
with other tools, is in [the end state](overview.md).

For that to work without Differently knowing anything about one particular
application, the chart has to keep six promises. Five are ordinary Helm
practice that a careful chart already follows. The sixth is one small file.

```bash
differently chart check ./my-chart
```

```text
notes 1.4.2 (application 1.4.2)
Described by examples/stacks/notes/stack.yaml
Rendered with profile evaluation; profile evaluation and parts runner; profile production; profile production and parts runner; profile small; profile small and parts runner

1  Secrets come from an existing Secret              met: 5 keys read from 2 Secrets, each named in a chart value
2  A bundled database or cache can be switched off   met: 1 bundled need switched off
     note: database: the chart's own copy is StatefulSet check-mysql, left out when mysql.enabled is false
3  The migration runs before the upgrade             met: Job check-migrate (pre-install, pre-upgrade)
4  Every service has a health check                  met: 2 containers in 2 services
5  Images are pinned                                 met: 1 image, all by digest
6  The description file says the rest                met: 2 needs, 1 input, 3 profiles, 1 part

The chart meets the contract.

Where it can run (https://different-ai.github.io/differently/docs/stacks/platforms/):
  cluster          can run
  ecs              can run
     note: Deployment check-runner, container runner: no Ingress reaches it, so on ECS its HTTP readiness probe becomes a container health check, which needs a program in the image to run; the chart gives none, so readiness falls back to the task staying up (with profile evaluation and parts runner; profile production and parts runner; profile small and parts runner)
  cloud-run        can run
  container-apps   can run
```

The check renders the chart with `helm template`, which must be installed,
once for each profile and again with every part turned on. It renders the
chart the way Differently will deploy it: the Secret's name given, every
bundled database and cache switched off, made-up values for the inputs. It
installs nothing, reads no cluster and no secret, and exits with status 1
when an item is not met. `-o json` prints the same report for a program, and
`--description FILE` reads the description from somewhere other than the
chart, to check a chart you do not own.

After the six items the check says [where the chart can
run](#where-the-chart-can-run): on a cluster, and on each cloud's
container service.

## 1. Secrets come from an existing Secret

**The promise.** Given the name of a Kubernetes Secret that already exists,
the chart reads every secret value from it and creates no Secret of its own.
No secret value is ever a chart value.

**Why.** Chart values are stored in the release record, printed by
`helm get values` and shown by `differently diff`. A password that is a
chart value is in all three. With an existing Secret, Differently writes the
Secret, or External Secrets Operator does, and Helm never sees the values.

**More than one Secret.** A part of an application may keep a Secret to
itself, so that one service never holds another's credentials: a worker
that starts sandboxes, beside a web service that must not. The description
lists each under `secrets.<name>` (or under the part that needs it, as
`parts.<part>.secrets.<name>`), with the chart value that takes its name
and its own keys. Differently writes it as `STACK-NAME`, in the same
namespace, before Helm runs. A key belongs to one Secret.

**How it is checked.** The chart is rendered with the description's
`secret.value`, and the `value` of every Secret under `secrets`, each set
to a made-up name. For each of them the check fails when no pod reads a
Secret of that name, when the chart still renders a Secret holding one of
the described keys, when a described key reaches no pod, when a pod asks
for a key the description does not list, or when a described key appears as
a plain `value:` in a manifest. It also fails when a pod must read a Secret
that the chart does not create and the description does not describe (a
`secretKeyRef` that is not `optional`): nobody would write that Secret, the
pod would never start, and Helm would wait for it and then fail. A Secret
read only through `envFrom` or a volume, or by an optional reference, is a
note.

**What it cannot see.** A pod given the whole Secret with `envFrom` is
counted as reading every key. The check knows the key reaches the pod, not
that the application uses it. The report says so when it happens.

## 2. A bundled database or cache can be switched off

**The promise.** If the chart can run its own MySQL, PostgreSQL or Redis,
one boolean chart value turns that off, and the connection then comes from
the Secret. A chart that bundles none already keeps this promise.

**Why.** A database in a container beside the application is right for
trying it out and wrong for a company's data. Differently gives the
application a database from the cloud's own service, or one you already
run, and that only works if the chart's own copy can be left out.
Differently always switches the chart's copy off, even for a trial: it runs
its own container then, because it must know the password to write the
connection into the Secret.

**How it is checked.** With every `needs.<name>.bundled.value` set to false,
no service may run an image named for a database or a cache. Then each
switch is turned on alone, and the render must gain a Deployment or
StatefulSet: a switch that changes nothing is not the switch.

**What it cannot see.** A database under an image name the check does not
recognise. It knows `mysql`, `mariadb`, `postgres`, `redis`, `valkey` and
`mongo`.

## 3. The migration runs before the upgrade

**The promise.** A schema change runs as a Job with Helm's `pre-upgrade`
hook. Helm runs a hook to completion before it changes anything else, and a
failed hook fails the upgrade with the old pods still serving.

**Why.** It is the one point where an update can stop safely. Differently
takes the snapshot just before it, and reports the snapshot's name if the
Job fails.

**How it is checked.** When the description has a database need, the render
must hold a Job annotated `helm.sh/hook` with `pre-upgrade`, and that Job
must read the database's key from the Secret. The report notes a Job that
does not also run `pre-install`, and one that is deleted when it fails,
because the log goes with it.

**What it cannot see.** What the Job does. Whether old code works on the new
schema, and whether the migration can be undone, are the chart author's word
in the description (`update.migration`).

## 4. Every service has a health check

**The promise.** Every container of every Deployment, StatefulSet and
DaemonSet has a `readinessProbe`.

**Why.** It is how a rolling update knows a new pod can take traffic before
an old one stops, and how `helm upgrade --wait` knows the update worked.
Without it an update that broke the application reports success.

**How it is checked.** Each container in the render is looked at. Jobs are
not services and need none.

**What it cannot see.** Whether the probe's route really means ready.

## 5. Images are pinned

**The promise.** One chart version always starts the same code. Every image
is named by digest, or by a tag that is a version.

**Why.** An update and a rollback are both "run this chart version". If the
same version can pull different code on different days, neither means
anything.

**How it is checked.** Every container in the render, hooks and tests
included. An image with no tag, or with a tag that moves (`latest`, `main`,
`master`, `edge`, `nightly`, `dev`, `develop`, `canary`, `stable`, `head`),
fails. A version tag passes with a note: a registry lets a tag be pushed
again, and a digest cannot change.

## 6. The description file says the rest

**The promise.** A file named `stack.yaml` sits beside `Chart.yaml`. It says
what Helm has no words for: what the application needs from outside its own
containers, which Secret keys it reads and where each comes from, what the
person installing must say, and what an update involves. It is the only part
of the contract that is Differently's own, and Helm ignores it.

```yaml
release: notes

secret:
  value: secret.existingSecret        # the chart value that takes the Secret's name
  keys:
    DATABASE_URL: {need: database}
    SESSION_SECRET: {generate: 32-bytes, rotate: restart}
    ENCRYPTION_KEY: {generate: 32-bytes, rotate: never}

needs:
  database:
    type: mysql
    version: "8.4"
    bundled: {value: mysql.enabled}   # the switch of item 2

inputs:
  address:
    description: The address people will open the notes at, such as notes.acme.com.
    example: notes.acme.com

addresses:
  web: {}

values:                               # chart values, by path
  publicUrl: {address: web}
  ingress.enabled: true
  ingress.host: {address: web, field: host}

profiles:
  evaluation: {}
  small: {}
  production:
    values:
      replicas: 2

update:
  from: ">=1.0.0"
  migration:
    rolling: true
    reversible: false
```

| Field | Says |
|---|---|
| `release` | The application's name. |
| `secret.value` | The chart value that takes the name of an existing Secret. |
| `secret.keys` | Each key the chart reads from that Secret, and where it comes from. |
| `secrets.<name>` | Another Secret the chart reads, written as `STACK-NAME`: `value` is the chart value that takes its name, `also` lists more chart values that take the same name, and `keys` are its keys, in the same forms as `secret.keys`. The name is lower-case, at most 20 characters, and not `pull`, `tls` or a need's name, which Differently uses itself. |
| `needs.<name>` | Something the application needs: `type` is `mysql`, `postgres`, `redis`, `objectStorage`, `sandboxes`, `cloudflareWorker` or `vercelFunction`; `version` is the one it is tested with; `optional: true` when it runs without; `bundled.value` when the chart can run its own. An `objectStorage` need says `access: keys` when the application signs with a key over S3; it is reached with the cloud's identity otherwise ([a bucket](#a-bucket)). A `sandboxes` need is met by the Differently installation that deploys the chart: [what it gives](#a-sandboxes-need). |
| `inputs.<name>` | What the person installing must say, with the `description` they will read. `example` is what the check renders with. |
| `addresses.<name>` | A public name the application answers on. The first has no `subdomain`. |
| `values` | Chart values by dotted path, set as written or from one of the forms below. |
| `profiles.<name>` | What `evaluation`, `small` or `production` changes: more chart `values`, and the optional `needs` that size cannot do without. |
| `parts.<name>` | An optional piece: its own `values`, `keys` (added to the main Secret), `secrets`, `needs`, `inputs` and `addresses`, and the parts it `requires`. |
| `ingress.class` | The chart value that takes the IngressClass name. With `ingress.annotations` (a map) and `ingress.tls` (the Ingress's `tls` list), it lets Differently give every application the cluster's own way in and a certificate. Left out by a chart nobody reaches from outside. |
| `pullSecrets.value` | The chart value that takes the image pull Secrets, as Kubernetes writes the list: `[{name: NAME}]`. Left out by a chart whose images are public. |
| `serviceAccount.value` | The chart value that takes the name of the Kubernetes service account the application's pods run as; `also` lists more chart values that take the same name. Differently makes that service account, named after the stack, and gives it the cloud identity a bucket is granted to ([a bucket](#a-bucket)). Required by a bucket reached with identity; left out otherwise. |
| `update.from` | The oldest installed version that may update to this chart, as `">=1.0.0"`. |
| `update.migration.rolling` | `true` when the previous version's code works on the migrated schema, so old and new pods may serve side by side. |
| `update.migration.reversible` | `true` when the migration can be undone without restoring a snapshot. |
| `update.feed` | Optional: the HTTPS address of the chart's signed update feed, which lets an installation update without a person ([automatic updates](updates.md#what-the-charts-author-ships)). |
| `update.keys` | The keys that sign that feed, each written `ed25519:` and the public key in base64. Required with `update.feed`. |

A chart value or a Secret key comes from one of these:

| Form | Gives | Where |
|---|---|---|
| a plain value | Itself. | `values` |
| `{input: NAME}` | What the person installing entered. | `values`, `secret.keys` |
| `{address: NAME}` | That address as a URL; with `field: host`, the host name alone. | `values`, `secret.keys` |
| `{need: NAME}` | The need's whole connection, as a URL. | `secret.keys` |
| `{need: NAME, tlsQuery: sslaccept=accept_invalid_certs}` | The URL of a `mysql` or `postgres` need, with this query added when the connection requires TLS: how the application's driver is told to use it, since each spells it differently. A URL that already names one of its keys, as an existing database may, is written as it is. | `secret.keys` |
| `{need: NAME, field: host}` | One part of it: `host`, `port`, `database`, `tls` in `values`; `username`, `password`, `url`, `caCertificate` in `secret.keys` only, because they are or carry a secret. `caCertificate` is the authority that signs the server's certificate when no default trust store holds it (Amazon RDS, Memorystore); a need with none of its own writes the key empty. | both |
| `{need: NAME, field: bucket}` | For an `objectStorage` need: `api`, `endpoint`, `bucket`, `region` in `values` or `secret.keys`; with `access: keys`, also `pathStyle`, and `accessKey`, `secretKey` in `secret.keys` only. It has no single URL, so a field is always named. | both |
| `{need: NAME, field: key}` | For a `sandboxes` need: `key` in a Secret's keys only; `url`, `organization`, `project` and `template` in `values` or a Secret. A field is always named. | both |
| `{generate: 32-bytes, rotate: restart}` | A random value made once. `rotate: restart` means it is safe to replace and the pods restart; `rotate: never` means replacing it loses data, so nothing ever will. `differently apply` acts on it: a `restart` key taken out of the Secret is made again and the pods restart; a `never` key that is gone is not made again, and the stack is refused until it is put back ([replacing a generated value](deploy.md#replacing-a-generated-value)). | `secret.keys` |
| nothing, or `{optional: true}` | The person installing supplies the key, as a credential reference under their stack's `secrets`; with `optional`, the application runs without it. | `secret.keys` |

### A Worker or Function

A `cloudflareWorker` or `vercelFunction` gives the application one HTTP endpoint. A chart value or a Secret key takes it with `{need: NAME, field: url}`. The setup file names the module to deploy or supplies an endpoint the operator already runs. A Worker can use a Durable Object through its own binding. [Deployment and example](edge-functions.md).

### A bucket

An application that keeps files in a bucket declares a need of type
`objectStorage`. By default it reaches the bucket with the cloud's own
identity: Differently creates the bucket, grants it to the application's
Kubernetes service account, and gives the chart the bucket's name. No key
exists anywhere. The application uses the cloud's client library, which
takes short-lived credentials from the cluster, so the description names the
chart value of that service account:

```yaml
serviceAccount:
  value: serviceAccount.name

needs:
  files: {type: objectStorage}

values:
  storage.bucket: {need: files, field: bucket}
```

Some pod of the chart must run as that service account (`serviceAccountName`
set from the value), or none could reach the bucket. Differently makes the
service account itself, named after the stack, so the chart must not make
one of the same name. On Google Cloud the service account acts as the
stack's own Google service account through Workload Identity Federation for
GKE, and the application reaches Cloud Storage with Google's client
libraries ([on Google Cloud](deploy.md#a-bucket)). A bucket reached this way
is always one Differently creates, in every profile: a bucket you already
have, or the container for trying the application out, gives no identity to
grant.

An application that can only sign with a key over the S3 protocol says so
with `access: keys`, and takes the endpoint, the addressing style and the
key as well. An S3 client is configured with several settings and not with
one URL, so each setting is a field:

```yaml
needs:
  files: {type: objectStorage, access: keys}

secret:
  keys:
    S3_ACCESS_KEY_ID: {need: files, field: accessKey}
    S3_SECRET_ACCESS_KEY: {need: files, field: secretKey}

values:
  storage.endpoint: {need: files, field: endpoint}
  storage.bucket: {need: files, field: bucket}
  storage.region: {need: files, field: region}
  storage.forcePathStyle: {need: files, field: pathStyle}
```

| Field | Gives | Where |
|---|---|---|
| `api` | How the bucket is reached: `gcs` for Cloud Storage's own API with the cloud's identity, `s3` for the S3 protocol. | both |
| `endpoint` | Where that API answers, such as `https://s3.eu-west-1.amazonaws.com`, or `https://storage.googleapis.com` for Cloud Storage. | both |
| `bucket` | The bucket's name. | both |
| `region` | The bucket's region; with keys, the region to sign requests with: the bucket's own on Amazon S3 and Cloud Storage, `us-east-1` for a service that has none. | both |
| `pathStyle` | With keys: `true` when the bucket is addressed as `endpoint/bucket` and not as `bucket.endpoint`: most services that are not Amazon S3, and the container Differently runs. | both |
| `accessKey`, `secretKey` | With keys: the credential for that bucket. | `secret.keys` only |

With keys, the application must take all of them from its configuration: an
endpoint other than Amazon's, and path-style addressing, are what make it
work with an S3-compatible service as well as with Amazon S3. A bucket the
cloud's own service gives (Amazon S3 on AWS, Cloud Storage over its
S3-compatible XML API on Google Cloud) keeps its key in the Secret, so both
`accessKey` and `secretKey` must go to Secret keys. Azure Blob Storage does
not speak the S3 protocol, so on Azure a bucket reached with keys is one you
already have or, for trying the application out, the container
([on Azure](deploy.md#a-bucket)).

Which clouds give which today: on Google Cloud, both. On AWS, keys; a bucket
reached with identity (EKS Pod Identity) is not built yet. On Azure, neither
from Azure's own storage yet: identity (Microsoft Entra Workload ID and a
Blob Storage role) is not built, and keys need a bucket you already have.

### A sandboxes need

An application that starts sandboxes declares `needs.<name>: {type:
sandboxes}`. The installation that deploys the chart then gives it a
project of its own and one key that works in that project alone
([how](deploy.md#sandboxes-for-the-application)). The chart says where each
part goes:

| Field | Gives | A secret |
|---|---|---|
| `url` | The address the application reaches this installation at. | no |
| `key` | The key: it creates, runs and reads sandboxes in the application's project, and nothing else. | yes: a Secret key only |
| `organization` | The ID of the organization the project is in. | no |
| `project` | The project's ID, which the application sends with each request. | no |
| `template` | The name of the template its sandboxes start from, as the person installing chose it. | no |

```yaml
parts:
  runner:
    needs:
      sandboxes: {type: sandboxes}
    values:
      runner.enabled: true
      runner.differently.url: {need: sandboxes, field: url}
      runner.differently.project: {need: sandboxes, field: project}
      runner.differently.template: {need: sandboxes, field: template}
    secrets:
      runner:
        value: runner.existingSecret
        keys:
          DIFFERENTLY_API_KEY: {need: sandboxes, field: key}
          RUNNER_TOKEN: {generate: 32-bytes, rotate: restart}
```

This is the `runner` part of the [example chart](../../examples/stacks/notes).
The description does not say which templates the application uses or where
they may run: that stays with the installation, whose `templates` and
policies decide it. A stack never widens where work may run.

**How it is checked.** The file must read, with no field it does not know.
Every reference must name something the file declares, a need must have a
key that takes its connection (for a `sandboxes` need, its `key`; for a bucket, its `bucket`), a bucket reached with identity needs `serviceAccount.value` and takes no key, an application with a database must say
`rolling` and `reversible`, `update.from` must not be newer than the
chart, and `update.feed` and `update.keys` come together, with an HTTPS
address and keys that read. Then each input and address is set to a made-up value, and the check
fails for a chart value that changes nothing in the render: a misspelt path
is silent in Helm.

When the file has an `ingress` block, the chart is rendered with a made-up
ingress class, issuer annotation and certificate. Every Ingress must name
that class; when `annotations` and `tls` are named, every Ingress must carry
them, and its `tls` must list each name it routes. No Service may be of type
`LoadBalancer`: that is a second way in, beside the cluster's ingress
controller, with no certificate.

When the file names `pullSecrets.value`, the chart is rendered with a
made-up image pull Secret and **every pod must carry it**, the migration
Job and any other hook or test included. A pod without it cannot pull from
a private registry, and the install stops at that pod.

When the file names `serviceAccount.value`, the chart is rendered with a
made-up service account name, and **some pod must run as it**. The check
cannot see which pod reaches the bucket, so it does not ask that every pod
run as it, nor that the one that does is the one that reads the files; and
it cannot see whether the application uses the cloud's client library,
which is what takes the identity.

Both `rolling` and `reversible` must be stated because the careful answer
differs by application and a wrong guess loses data. When you do not know,
say `false`.

## Where the chart can run

A stack runs on a [platform](platforms.md): a Kubernetes cluster, Amazon
ECS on AWS Fargate, Google Cloud Run or Azure Container Apps. The check
reads every object each render produced into a form no platform owns (the
chart's **portable form**) and says, for each platform, `can run` or every
object that keeps the chart off it. `-o json` gives the same as
`platforms`: each with `platform`, `runs`, `reasons` and `notes`. Where the
chart can run does not change whether it meets the contract, or the exit
status.

A chart runs on a cluster whenever it renders. On a container service:

- **Translated:** Deployments, ClusterIP Services, Ingresses to the chart's
  own Services, the `pre-install,pre-upgrade` migration Job, CronJobs,
  ConfigMaps and Secrets read as variables, the image pull Secret, one
  PersistentVolumeClaim (ReadWriteMany, or used by one pod), the
  ServiceAccount the pods run as (it becomes the platform's identity for
  them) and `helm test` hooks, which a deployment does not run.
- **Kept on a cluster, with the object named:** a StatefulSet,
  DaemonSet or bare Pod; a Job that is not the migration hook; a Deployment run as a
  hook; a Service that is not ClusterIP or is headless; a
  CustomResourceDefinition or any custom resource; a NetworkPolicy the
  chart ships; a Role, ClusterRole or binding; any other kind, such as a
  HorizontalPodAutoscaler, that Differently has no translation for; a pod
  on the host's network, PID or IPC; a privileged container; a variable
  from `fieldRef` or `resourceFieldRef`; a `hostPath`, block or unknown
  volume; a ConfigMap, Secret or projected volume read as files; a
  service-account token; a ReadWriteOnce claim used by more than one pod.
- **Cloud Run only:** an init container, more than one listening
  container in a pod (Container Apps too), and a Service with more than
  one port are refused. Every value that addresses one of the chart's
  Services, in an environment variable, a ConfigMap, a command or its
  arguments, is rewritten to that service's internal HTTPS address:
  `scheme://NAME`, `scheme://NAME:PORT`, `NAME.NAMESPACE` and
  `NAME.NAMESPACE.svc.cluster.local`, with or without a port and path.
  `http` and `https` become `https`, `ws` and `wss` become `wss`, the port
  is dropped and the path kept. A value that mentions a Service in any
  other form, such as `NAME:PORT` with no scheme, a value that is only
  the name, a list of addresses or another scheme, keeps the chart off
  Cloud Run, and the reason quotes it.
- **ECS, a note:** a Deployment no Ingress reaches, with an HTTP readiness
  probe and no command of its own, gets a container health check that
  needs a program in the image; the check says so and the chart still
  runs.

What it cannot see: whether the images run without root or a writable
root filesystem, whether a service listens where its probe says, and a
Service address built at run time from parts. A container platform is
checked against what it will be given, before it is built
([status](platforms.md#status)).

## What the check does not prove

It reads what Helm renders. It does not install the chart, run the
migration, call a health route or pull an image. A chart that passes can
still fail on a cluster; a chart that fails cannot be deployed safely by
Differently at all.

## What Differently does with a conforming chart

On `differently apply`, for each stack in the setup file
([the guide](deploy.md)):

1. Check the chart against this contract, and that the installed version
   may update to this one (`update.from`).
2. Give each need a connection: a container in the cluster, a database you
   already run, or one created on the target's cloud with Terraform.
3. Write the Secret: generated values made once and kept, each need's
   connection, and what the person installing supplied.
4. Take a snapshot of a database the cloud's service runs, before an
   update.
5. Run `helm upgrade --install`. The migration hook runs first; the services
   roll after it.
6. Wait for the health checks.

A data rollback is never automatic. When `reversible` is false, going back
means restoring a backup, and a person decides it.

The setup file's side of this is shown whole in the
[OpenWork example](../../examples/stacks/openwork/README.md).
