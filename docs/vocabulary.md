# Vocabulary

One word for each thing, the same in the docs, the CLI, the API and every
screen. Where a word people already know fits, Differently uses it. Where
nothing fits, this page says what the word means and why it is kept.

## Rules

1. **One thing, one word.** Each table's last column lists the other words
   people reach for. Differently does not use them.
2. **One word, one thing.** A word that is used for two things is always
   written with its qualifier: *storage pool*, *Google Cloud project*,
   *browser gateway*, *S3 gateway*.
3. **Borrow before inventing.** Prefer the word Kubernetes, the cloud
   providers or Compose already taught people. Invent a word only for
   something no one else has, and define it here first.
4. **Say the long form in prose.** `org`, `--org` and `org:<id>` are for
   commands and identifiers. Sentences say *organization*.
5. **A screen and a command share their name.** What `differently console`
   opens is the *local console*; the page that shows the installation is
   **Installation**, and the command is `differently installation`.

The same words name the code: a package, a route or a type is called what
this page calls the thing. `make vocabulary` fails when a word from a "Not"
column appears in the docs, on a screen or in the CLI's help
([test/vocabulary/check.sh](../test/vocabulary/check.sh)).

## The words

### What runs, and where

| Word | Means | The same idea elsewhere | Not |
|---|---|---|---|
| **Sandbox** | An isolated place to run commands and hold files, with a lifecycle: create, run, pause, snapshot, delete. | E2B and Daytona say sandbox too. OpenWork says *computer*, used only when quoting OpenWork. | workload, instance, environment |
| **Pool** | One configured place sandboxes can run: an adapter, an endpoint or account, a credential and limits. Written *execution pool* when a storage pool is nearby. The console’s menu lists pools under **Sandbox capacity**. | A Kubernetes node pool: named capacity you place work on. | compute pool, sandbox pool |
| **Provider** | The company or project whose product runs the sandboxes: OpenSandbox, Daytona, Freestyle. | Cloud provider. | vendor |
| **Adapter** | Differently's code that speaks one provider's API. One adapter serves many pools. | A driver or plugin. | connector, integration |
| **Backend** | The running system a pool points at, when no particular provider is meant. | | |
| **Runtime** | What isolates a sandbox inside a backend: Docker, Kubernetes, a microVM. | Container runtime. | |
| **Template** | One name for the image a sandbox starts from, mapped to each pool's own image or snapshot. | An image name or tag. | baseline (plain English for "what a sandbox starts from", never a name) |
| **Profile** | A named size: CPU, memory and disk. A stack's profile is its size too: `evaluation`, `small` or `production`. | Instance size, flavor. | |
| **Capability** | A feature a pool offers, such as `snapshots.disk`. | | feature flag |
| **Snapshot** | A sandbox's saved disk, kept on the pool that took it. | Disk snapshot. | checkpoint |

### Who it belongs to

| Word | Means | The same idea elsewhere | Not |
|---|---|---|---|
| **Organization** | The top owner of work. Projects, quotas, keys and policies attach to it. | Google Cloud and OpenAI organizations. | tenant (see below), org in prose |
| **Project** | A subdivision of an organization that owns sandboxes and storage. A cloud's project is always written *Google Cloud project*. | Google Cloud project. | the setup file, or the folder it is in (that is the *setup folder*) |
| **Tenant** | An organization with its projects, when the subject is isolation ("tenants cannot see each other"). Never a label, a command or a field. | Multi-tenancy. | |
| **Quota** | A limit on what an organization or project may hold at once. | Kubernetes ResourceQuota. | limit |
| **API key** | What a caller sends to prove who it is. Starts `dly_`. The string itself is the *token*. | API key. | secret, credential |
| **Scope** | What a key may do, such as `sandboxes:write`. | OAuth scopes. | permission, role |
| **Operator** | The person or team that runs the installation, and their key. | Cluster operator, administrator. | admin (that is a scope's name) |

### Where work may go

| Word | Means | Not |
|---|---|---|
| **Policy** | The rules for where a sandbox may run: allowed and denied pools, regions, cost and queue limits. Global, then organization, then project; a narrower one can only tighten. | rule set |
| **Private, external** | A pool's `trust`. *Private* is infrastructure you run. *External* is someone else's. | internal, public, hosted |
| **`never`, `overflow`, `allowed`** | Whether work may use external pools: not at all, only when private pools are full, or freely. | |
| **Classification** | A label on a request that sets its own external rule, such as `private-only`. | sensitivity, tier |
| **Placement** | The decision of which pool gets a sandbox, and its explanation. | scheduling, routing |
| **Drain** | Stop sending new sandboxes to a pool and keep the ones it has. | Kubernetes drain. |

### Files that outlive a sandbox

| Word | Means | The same idea elsewhere | Not |
|---|---|---|---|
| **Storage pool** | One registered object store: a bucket or container with its identity. Always two words. | A bucket you registered. | pool, destination |
| **Allocation** | A project's own space in storage, with a stable ID. | A bucket prefix with an ID. | volume, bucket |
| **Home** | The storage pool an allocation writes to. | Primary. | |
| **Copy** | A verified duplicate of an allocation in another storage pool. | Replica. | |
| **Workspace** | A directory with a stable ID that can be opened in a sandbox, saved and moved to another pool. | | volume |
| **Seed** | The versioned starter files a workspace begins from. | | template |
| **Checkpoint** | A saved, verified version of a workspace's directory. | | snapshot |
| **Operation** | One long-running workspace action you can wait on: open, move, recover. | A cloud's long-running operation. | job, task |

### The installation and its files

| Word | Means | The same idea elsewhere | Not |
|---|---|---|---|
| **Installation** | One Differently, with its clusters, pools and organizations: the thing a setup file describes and names (`installation: NAME`). The *current installation* is the one whose setup file commands act on. | A Helm release; a Compose project. | deployment (that is the act, or a Kubernetes object), project |
| **Server** | The program that answers the API, `differently-server`. | | orchestrator |
| **Control plane** | What the server is: the layer in front of the pools. Used to explain, not to instruct. | Kubernetes control plane. | |
| **Setup file** | `differently.yaml`: the source of an installation, kept in version control. You change the installation by editing it, reviewing with `differently diff` and `differently cloud diff`, and applying. Commands find it as git finds a repository: the nearest one above the current directory. A *setup folder* is the folder that holds it, with the same content split into files. | A Compose file; Terraform's `plan` and `apply`. | config file, manifest, project file, project folder |
| **Generated output** | What Differently writes from the setup file: each cloud's deployment files, Helm values, the server config. Kept in the cache, never beside the setup file, and always safe to delete. | Terraform's `.terraform`, a build directory. | |
| **Managed installation** | An installation whose setup file Differently keeps in its own folder because none was chosen. Not under version control until `differently installation move DIR`. | | |
| **Server config** | What the server reads when it starts. Generated from the setup file. | A daemon's config file. | setup file |
| **Target** | One cloud account and location that stacks are deployed into. `differently cloud apply` gives it a cluster when a stack or the sandbox runtime needs one, and otherwise only the network its cloud's container service runs the stacks in ([a target without a cluster](guides/infrastructure-file.md#a-target-without-a-cluster)). | A deployment target. | environment |
| **Stack** | An application running beside the sandboxes, such as an OpenWork installation: a group of services Differently [deploys from a chart](stacks/deploy.md), watches for health, or both. The local console configures a project’s stack on the project’s **Configuration** tab, and calls it an application. | A Compose or CloudFormation stack. | app, deployment |
| **Platform** | Where a stack's containers run: its target's Kubernetes cluster, ECS on Fargate, Cloud Run or Container Apps. A stack's `runsOn` sets it, or rules choose it; all four are built ([where a stack runs](stacks/platforms.md)). | A compute platform; GitHub Actions' `runs-on`. | runtime (that isolates a sandbox) |
| **Container service** | A cloud's own service that runs containers with no cluster to manage: Amazon ECS on AWS Fargate (*ECS on Fargate* for short), Google Cloud Run or Azure Container Apps. Three of the four platforms; the fourth is the target's cluster. A stack on one is *with no cluster* ([deploy with no cluster](stacks/without-a-cluster.md)). | Serverless containers; the clouds' own names. | container platform, serverless platform, ECS with Fargate |
| **Chart** | A Helm chart: how an application for a stack is packaged. The [chart contract](stacks/chart-contract.md) is what a chart must do before Differently can deploy it. | Helm chart. | package, bundle |
| **Portable form** | What `differently chart check` reads a rendered chart into before any platform: each object, the role it plays (a service, the migration, a schedule) and whether each platform can run it, with the reason when not. | | translated chart, manifest |
| **Rendered folder** | What `differently render STACK --out DIR` writes: everything `apply` would do for one stack, as the platform's own OpenTofu configurations, Helm's values and manifests, and `steps.yaml`, the steps in order. A team may keep it in version control, edit a configuration or the values, and apply it with `differently apply --from DIR` ([render](stacks/render.md)). | `helm template`, `cdk synth`. | export, bundle, eject |
| **Stand-in** | A placeholder value in a rendered folder for what only an earlier step of apply makes, such as a security group or a certificate. `render.json` names the configurations that hold one; `apply --from` fills it in and refuses an edit beside it. | | placeholder, dummy |
| **Description** | `stack.yaml` beside a chart's `Chart.yaml`: what the application needs, which Secret keys it reads and what an update involves. The only file in a chart that is Differently's own. | | manifest, metadata |
| **Need** | Something an application needs from outside its own containers: a database, a cache, a bucket. | A Compose `depends_on`; a service binding. | dependency, add-on |
| **Trial address** | A name for a stack on a cluster before anyone has a domain for it, asked for with `inputs.address: trial`: `<stack>.<address>.sslip.io`, where *address* is the cluster's ingress controller's, each address's subdomain in front. It rests on sslip.io, a public DNS service run by a third party, so it is for trials only and never a default ([a trial address](stacks/deploy.md#a-trial-address-with-no-dns)). | nip.io and sslip.io names; Heroku's and Vercel's default app domains. | preview URL, temporary domain, magic DNS |
| **First-run steps** | What a person does once an application is installed, such as the first administrator's sign-in, written by the chart's author under `firstRun` in the description. `differently apply` and `differently status` say them, a key as the command that reads it and never its value ([first-run steps](stacks/chart-contract.md#first-run-steps)). | Helm's `NOTES.txt`. | post-install notes, onboarding |
| **Stack identity** | The one identity on the target's cloud that a stack has, which each of its managed needs grants on its own resource: an IAM role, a Google service account or a user-assigned managed identity. On a cluster it is federated to the application's Kubernetes service account, and on Azure to the S3 gateway's instead; a container service attaches it to the application. | Workload Identity Federation for GKE, EKS Pod Identity, Microsoft Entra Workload ID; an ECS task role, a Cloud Run service identity. | application identity, service principal, cloud credentials |
| **S3 gateway** | The server Differently runs beside a stack to serve a bucket over the S3 protocol where the storage does not speak it: Versity Gateway in front of an Azure storage account's container, signed in as the stack identity, with one access key for the application. Always two words. | Versity Gateway; a protocol gateway. | proxy, adapter, gateway |
| **Version range** | A stack's `version` written as npm writes one, such as `^0.18.0`: the versions it may run. | npm and Cargo ranges. | constraint, version pin |
| **Update feed** | The signed list of a chart's releases, published by its author, that [automatic updates](stacks/updates.md) follow. Always signed; *feed* alone when the subject is clear. | Sparkle's appcast, Electron's update server. | manifest, catalog, appcast |
| **Update window** | When an automatic update may start: days, a start time, a length and a time zone. *Window* alone when the subject is clear. | A maintenance window. | schedule, slot |
| **Updater** | What moves a stack within its range: a CronJob in the cluster or `differently update --due` run elsewhere (the *runner*). | Electron's autoUpdater. | agent, bot |
| **CI identity** | One of the two identities on a target's cloud that a repository's workflow signs in as with GitHub's OIDC token, made by `differently setup ci github`: the *diff identity*, trusted by the repository's pull requests, which reads no secret value and writes nothing (a target whose stacks may run on its cluster gets none), and the *apply identity*, trusted only by the branch in the stack's `ci`. No key is stored. | An IAM role for GitHub OIDC, Workload Identity Federation, an Entra federated credential. | deploy key, service principal, cloud credentials |
| **State lock** | The lock OpenTofu takes on a state while it plans or applies, kept beside the state in the target's bucket: a lock file on S3 and Cloud Storage, a blob lease on Azure. `differently apply` always takes it. `differently diff --no-state-lock` plans without it, so it only reads the state; the CI diff job runs it that way, and its diff can be stale while an apply writes the state. | OpenTofu's state locking. | state lease, mutex |
| **Bootstrap** | What a person approves in their cloud's own console so a target gets its cluster with only a browser: the target's state bucket, a runner identity limited to the target, and a runner that runs `differently cloud apply` for it. Written in each cloud's deployment format (`differently cloud bootstrap`, [design](architecture/install-from-a-browser.md)). | `cdk bootstrap`; OpenWork's managed-deployment installer. | installer |
| **Approval link** | The link that opens a target's bootstrap in the cloud's console, in the target's account or directory, for a person to review and approve. A runner that needs more rights than its approval gave prints a new one: the bootstrap of its own release, with the same setup. | A CloudFormation quick-create link, a Deploy to Azure button. | deploy button, launch link |
| **Runner** | Differently's CLI run by a job in a cloud account instead of on a person's machine: `differently update --due` for an updater, `differently cloud bootstrap run` for a bootstrap. The cloud identity it acts as is its *runner identity*, a deploy-time identity that no stack runs as. A bootstrap's runner deploys a *kind* of target: `cluster`, or `container-apps` for an Azure target without a cluster, where the runner is a Container Apps job. | A CI runner. | agent, bot |
| **Declared rights** | What a release of Differently says its runner and its updater may do on a cloud, as data versioned with the code: `deploy/bootstrap/rights.json` for a bootstrap's runner, each recipe's grants for an updater. An approval records the rights it gave; a runner or updater whose release declares more stops before acting and asks for a new approval. | An IAM policy in a release's CloudFormation template. | permissions manifest, scopes |
| **Updater identity** | The runner identity of the updater in the cluster: the identity on the target's cloud that `apply` gives it for a stack's managed needs, through the cloud's workload identity: an IAM role, a Google service account or a managed identity, taken only by the updater's service account. | EKS Pod Identity, Workload Identity Federation for GKE, Microsoft Entra Workload ID. | cloud credentials, service principal |
| **Health job** | The job `differently apply` puts on a target whose stacks run on a container service: an ECS task that EventBridge Scheduler starts, a Cloud Run job that Cloud Scheduler starts, or a Container Apps job with a schedule trigger. Every 15 minutes it reads each such stack's health from the platform and writes it to the target's state bucket as the stack's *health record*, which `differently status` and the console read. It reports to nothing outside the account. A runner, with declared rights of its own that a person approves with `apply`. | A scheduled task in the account. | monitor, probe, heartbeat |
| **DNS entry** | One named entry under `dns:` in the setup file: a zone at one DNS provider and what to point at it. That is a stack, whose records Differently reads from the stack's platform (the address of each host and the validation records its certificates wait for), the cluster's ingress, or one address. `differently cloud dns diff NAME` shows the entry's records with a review value, and `apply` writes them only with that value. It never deletes a record. `differently status` and the local console read the same records and say whether they still match ([point a domain at an application](guides/dns.md)). | external-dns; a Terraform DNS record resource. | DNS record (one of an entry's records), domain mapping |
| **Review value** | The short value a plan prints that approves that plan alone: `cloud dns apply`, `remove` and `cloud destroy` run only with the value of the plan they would run now, so a plan that changed since the review gets another value and runs nothing. | A saved Terraform plan. | confirmation code |
| **Remove** | What `differently remove STACK` does to a stack in one reviewed step: a snapshot of its managed needs, then its deployment, its Secrets and the needs Differently made for it go. What it keeps, such as volumes and logs, it names ([remove a stack](stacks/deploy.md#remove-a-stack)). | `helm uninstall`. | tear down, decommission |
| **Destroy** | What `differently cloud destroy TARGET` does to a target in one reviewed step: everything `cloud apply` made for it goes through its state, then the state bucket ([destroy a target](guides/infrastructure-file.md#destroy-a-target)). | `tofu destroy`. | tear down, decommission |
| **Stored secret** | A provider credential sealed inside Differently and named `secret:NAME`. | | key |
| **Credential reference** | `env:NAME`, `file:/path` or `secret:NAME`: where a credential is, never its value. | | |
| **Browser gateway** | The optional service that gives a sandbox's port a shareable link. Always two words. | | gateway |

### Screens

| Word | What it is | Opened with | Not |
|---|---|---|---|
| **Dashboard** | The pages built into the server. | `/dashboard/` on the server | UI |
| **Local console** | The dashboard run by the CLI on your machine, with extra pages that use your own cloud sign-ins and your setup file. Its first page is the *installation summary*, which `differently console -o json` prints. | `differently console` | local admin, local management console, deployment summary, `differently summary` |
| **Console window** | The window of its own that `differently console` opens: an installed Chrome, Edge, Brave or Chromium in app mode, with a profile made for that run, closed when the command stops. To *show* a screen is to move the window there with `differently console show`; to *highlight* is to outline one thing on it. | `differently console`, `differently console show` | popup, kiosk |
| **Admin console** | The separate app with sign-in that a team opens at its own address. | `console.url` in the chart | console (alone) |
| **Practice mode** | The local console with every cloud, cluster and tool answered by a simulation, to go through setup and deployment with nothing created or billed. What it shows is *simulated*; its files are in the *practice folder*. | `differently console --practice` | mock mode, test mode, demo mode, dry run (a dry run reads the real cloud) |
| **Install wizard** | The guided pages that put Differently on a cloud. | `differently setup install` | setup wizard, installation wizard |

## Short forms in commands and addresses

A command or an address may shorten a word when its place already says the
rest. Prose uses the full word.

| Short form | Where | In prose |
|---|---|---|
| `org`, `--org`, `org:<id>`, `org:admin` | Commands, policy scopes, a key scope | organization |
| `pool` | Under `/v1/storage/` and `differently storage` | storage pool |
| `gateway` | `differently gateway`, `/v1/gateway/` | browser gateway |
| `admin` | `differently admin`, `/v1/admin/`, the `admin` scope | what an operator's key may do |
| `config` | `differently config` (show, split, join, generate, migrate) | the setup file |
| `-f`, `--setup-file`, `DIFFERENTLY_SETUP_FILE` | Every command that reads the setup file | the setup file |
| `/projects/{id}/add`, `/providers/setup`, `/plans` | [Addresses of the local console](guides/local-console.md#addresses) | project setup, Set up providers, a saved plan |

## Still to simplify

These change what the API accepts, so each is its own change. They are
proposals, not decisions.

- **One setting for "may this leave my infrastructure?"** Today three answer
  it together: a pool's `trust`, a policy's `external` and a request's
  `classification`. A user should set one and see the others derived.
- **Storage fields could use the words everyone knows.** An allocation's
  `home` is its primary, and its `copies` are replicas.
