# Differently explained

Differently runs agents' sandboxes on infrastructure you control. Your
applications and agents call one API, and each sandbox goes where your policy
allows: to your own machines, or to a provider you approve. Changing
provider does not change your code.

It is modular. The smallest setup is one server and one place to run
sandboxes, and you add a piece when you need it. To try it on your own
machine, start with the [quickstart](guides/quickstart.md). To choose a
setup, start with [pick what you need](guides/pick-what-you-need.md).

## Why we built it

We built Differently for [OpenWork](https://github.com/different-ai/openwork),
the open-source alternative to Claude Cowork, backed by Y Combinator. Its
agents needed computers on different providers and inside customers' own
infrastructure, without rewriting code for each one. A company adopting
agents meets the same problem: it wants to choose where code runs, and to be
able to change its mind.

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

One team with one backend can call it directly. The questions start when you
want to be free to leave that backend, or with the second team or the second
backend:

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

## What you need

To **try it**, you need one command to install it and nothing else: no
account, no cluster, no database. See the [quickstart](guides/quickstart.md).
This is *dev mode*. Commands run directly on your machine with no isolation,
so it is for learning the API, not for running code you do not trust.

To **isolate sandboxes**, you need two things: one server, and one place to
run sandboxes. That place is a provider account, such as Freestyle or
Daytona, or a runtime on your own machines, by default OpenSandbox. The
server keeps its records in files or SQLite. It needs no database.

To **survive the loss of a machine**, run several replicas on Kubernetes.
Replicas share their records in Postgres, and this is the first setup that
needs it.

[Pick what you need](guides/pick-what-you-need.md) has each step from the
smallest to the largest, what it takes and what it does not give.

Everything else can wait until you need it: a second provider, policies
beyond the default, quotas, the admin console and the experimental adapters.

## When you need more than sandboxes

The same installation can deploy the application around the sandboxes. Bring
its Helm chart, and Differently deploys it into your own AWS, Google Cloud or
Azure account with the database and buckets it needs, on a Kubernetes cluster
or on the cloud's container service. You review each change before it is
applied. Nothing about sandboxes needs this, and this needs no sandboxes.
Start at [deploy an application](stacks/deploy.md), and see
[what has run where](stacks/verification.md).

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
| Choose the smallest setup for your need | [Pick what you need](guides/pick-what-you-need.md) |
| Have a coding agent set it up, or give it the skill | [Use Differently with an agent](guides/agents.md) |
| Put it on a server for a team | [Deployment overview](deploy/README.md) |
| See it route load in a browser | [Load simulator](https://different-ai.github.io/differently/simulator/) |
| Use the same image on every provider | [One baseline on every provider](guides/baselines.md) |
| Check a concern before you commit | [Questions people ask](faq.md) |
| Compare it with other products | [Feature parity](feature-parity.md) |
| Understand how it is built | [Architecture](architecture/README.md) |
| Deploy an application, not only sandboxes | [Deploy an application](stacks/deploy.md) |
