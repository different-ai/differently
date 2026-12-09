# Differently explained

Differently is open-source software for a team whose code must stay on
infrastructure it controls, its own or a customer's. It does two jobs. It
gives your applications and agents one API for sandboxes and places each
sandbox where your policy allows. It deploys your applications from their
Helm chart into your own AWS, Google Cloud or Azure account. Both are set up
in one file that you review before anything changes. To try Differently on
your own machine, start with the [quickstart](guides/quickstart.md).

## The problem

Agents, CI jobs and "run this code" features need somewhere to run code that
is not your laptop and not production. That place is a **sandbox**. It is a
container or a small virtual machine that you can start, run commands in,
read files from and delete.

There are many ways to get one. Some you host yourself, such as
[OpenSandbox](https://github.com/opensandbox-group/OpenSandbox) on your own
Docker hosts, Kubernetes clusters or microVM nodes. Others are services, such
as Daytona or Freestyle. Each has its own API, its own keys and its own
limits.

One team with one backend can call it directly. The questions start with the
second team or the second backend:

- Who may create sandboxes, and how many?
- Which code and data may leave our network, and which must not?
- Where did this particular sandbox run, and who asked for it?
- How do we move to another backend without changing every application?

## How sandbox placement works

Differently is a server you run on your own infrastructure. Applications and
agents ask it for a sandbox through one API. It checks who is asking, decides
which backend the sandbox goes to, and records the decision. Then it passes
your commands and files through to that sandbox.

```mermaid
flowchart LR
  A[Your apps and agents] -->|one API| D[Differently<br/>keys, quotas, policy, audit]
  D --> P1[OpenSandbox<br/>on your infrastructure]
  D -.->|only if policy allows| P2[Daytona]
  D -.->|only if policy allows| P3[Freestyle]
```

Differently does not run sandboxes itself. It is the layer in front of the
things that do, which is why it is called a control plane.

## Five words

| Word | Meaning |
|---|---|
| **Sandbox** | An isolated place to run commands. You create it, run commands in it, read and write its files, snapshot or fork it, and delete it. |
| **Pool** | One backend Differently can place sandboxes on, such as an OpenSandbox server or a Daytona account. A pool is either *private* (you run it) or *external* (someone else does). |
| **Policy** | The rules for where work may go. The default is private pools only. External pools get work only when an operator approves them. |
| **Organization and project** | Who the work belongs to. Quotas, keys and policies attach to them. |
| **Key** | What an application sends to prove who it is. A key is limited to a project, an organization or, for operators, the whole installation. |

## What happens when you ask for a sandbox

1. Your key says which project the request is for.
2. The request is checked against that project's quota. If the project is
   over its limit the request waits in a queue, and projects take turns so
   that one cannot take every slot.
3. The scheduler removes every pool the policies forbid, ranks the rest and
   picks one. It records why.
4. Differently asks that pool's backend to create the sandbox.
5. From then on you use the same calls whatever the backend is: run a
   command, read a file, take a snapshot. You can also ask where the sandbox
   runs and why.

Your application never names a backend. It says what it needs, such as a
size, a capability or "this data must stay private", and operators change
where work goes without touching application code.

The choice is made once. A sandbox stays on the pool it was created on, and
so do its snapshots. Nothing moves between providers afterwards. What you
can share across providers is the starting point, by giving each provider's
own image [one name](guides/baselines.md).

## Run an application alongside your sandboxes

Take OpenWork Den. Its web service and API need MySQL, and a migration must
run before the new version starts serving requests. The author ships a Helm
chart and describes those requirements in `stack.yaml`. The operator picks
the chart version, the target (a cloud account and location) and the
database in `differently.yaml`.

The CLI and the local console show the proposed changes. When the operator
applies them, Differently connects or provisions the database, writes the
secrets the chart expects, runs the migration and then starts the new
version. Where the application runs is the operator's choice, from the same
chart:

- on a Kubernetes cluster, where Differently installs or upgrades it with
  Helm;
- with no cluster, on the cloud's own container service: Amazon ECS on AWS
  Fargate, Google Cloud Run or Azure Container Apps
  ([deploy an application with no cluster](stacks/without-a-cluster.md)).

After the first deploy, a stack can take its author's signed releases by
itself inside a window ([automatic updates](stacks/updates.md)), or change
only when a pull request merges, through a GitHub Actions workflow
Differently writes ([deploy from GitHub Actions](stacks/ci.md)). A DNS
entry points the stack's domain at it after you review the records
([point a domain at an application](guides/dns.md)).

The Terraform for a target can be previewed locally. The [OpenWork
walkthrough](guides/openwork.md#deploy-den-with-the-product-cli) follows a
real installation on a cluster through its first administrator sign-in.
The container services are tested against fakes of each cloud's tools and
have not run in a real cloud account.

## What you need

To **try it**, you need one command to install it and nothing else: no
account, no cluster, no database. See the [quickstart](guides/quickstart.md).
This is *dev mode*. Commands run directly on your machine with no isolation,
so it is for learning the API, not for running code you do not trust.

To **run a team sandbox service**, you need:

- a Linux machine or a Kubernetes cluster for Differently;
- a sandbox runtime for it to place work on, by default an OpenSandbox
  server;
- a persistent store for server state, such as SQLite or Postgres.

To see all three working first, [One Docker host](deploy/docker.md) starts
them from one downloaded file, with sandboxes as containers.
[One Linux VM on any cloud](deploy/single-vm.md) sets up all three on a
single machine for a team. The [deployment overview](deploy/README.md) lists
the other ways and says which have been tested.

To **deploy an application** into your cloud account, you need its Helm
chart, the cloud's CLI signed in (`aws`, `gcloud` or `az`), `helm`, and
`tofu` or `terraform`. With no cluster, nothing else: no Differently server
and no database of Differently's own.

Everything else can wait until you need it: external providers, policies
beyond the default, quotas, the admin console and the experimental adapters.

## What it is not

- **Not a sandbox runtime.** Isolation comes from the backend you choose.
  Differently records what each pool declares and reports it.
- **Not a hosted service.** There is nothing to sign up for. You run all of
  it, and it sends no telemetry.
- **Not finished.** It is a pre-release. The
  [deployment overview](deploy/README.md) says what has run on real
  infrastructure and what has not, and the [roadmap](roadmap.md) says what is
  planned.

## Where next

| You want to | Go to |
|---|---|
| Run it now | [Quickstart](guides/quickstart.md) |
| Have a coding agent set it up, or give it the skill | [Use Differently with an agent](guides/agents.md) |
| Put it on a server for a team | [Deployment overview](deploy/README.md) |
| Deploy your application into your cloud account | [With no cluster](stacks/without-a-cluster.md), or [on a cluster](stacks/deploy.md) |
| Keep it current, at your domain, from pull requests | [Automatic updates](stacks/updates.md), [DNS](guides/dns.md), [GitHub Actions](stacks/ci.md) |
| See it route load in a browser | [Load simulator](https://different-ai.github.io/differently/simulator/) |
| Use the same image on every provider | [One baseline on every provider](guides/baselines.md) |
| Check a concern before you commit | [Questions people ask](faq.md) |
| Compare it with other products | [Feature parity](feature-parity.md) |
| Understand how it is built | [Architecture](architecture/README.md) |
