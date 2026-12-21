<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/differently-splash-dark.svg">
    <img alt="Your applications and agents call one API. differently-server handles tenancy, quotas, policy and audit. It places each sandbox on OpenSandbox or your own backend inside your infrastructure, or on a managed provider such as Daytona or Freestyle only if policy allows." src="docs/assets/differently-splash-light.svg" width="100%">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/different-ai/differently/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/different-ai/differently?include_prereleases&sort=semver&label=release&color=111"></a>
  <a href="https://github.com/different-ai/differently/actions/workflows/ci.yml?query=branch%3Apre-release"><img alt="CI on pre-release" src="https://img.shields.io/github/actions/workflow/status/different-ai/differently/ci.yml?branch=pre-release&label=ci"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
  <img alt="Go 1.26" src="https://img.shields.io/badge/go-1.26-00ADD8">
  <a href="https://different-ai.github.io/differently/"><img alt="Documentation" src="https://img.shields.io/badge/docs-different--ai.github.io-111"></a>
</p>

<p align="center">
  <b><a href="https://different-ai.github.io/differently/">Website</a></b> ·
  <b><a href="#get-started">Get started</a></b> ·
  <b><a href="docs/explainer.md">Explainer</a></b> ·
  <b><a href="docs/guides/agents.md">For agents</a></b> ·
  <b><a href="docs/deploy/README.md">Deploy anywhere</a></b> ·
  <b><a href="https://different-ai.github.io/differently/docs/">Docs</a></b> ·
  <b><a href="https://github.com/different-ai/differently/releases">Releases</a></b> ·
  <b><a href="CONTRIBUTING.md">Contribute</a></b>
</p>

Differently is open-source software for a team whose code has to stay on
infrastructure it controls, its own or a customer's. Such a team writes
rules for where each agent's sandbox may run, and it rebuilds each
application's deployment for every cloud. Differently puts both in one file.
`differently diff` shows what a change will do, and `differently apply`
makes it.

**Sandboxes.** Install Differently on infrastructure you already run, on any
cloud, your own Kubernetes cluster or bare metal. Your developers and agents
get one sandbox API to create a sandbox, run commands in it, read and write
its files, snapshot it and fork it. Differently decides where each sandbox
runs and records the decision:

- By default a sandbox runs on
  [OpenSandbox](https://github.com/opensandbox-group/OpenSandbox) on your own
  Docker hosts, Kubernetes clusters or microVM nodes.
- It runs on Daytona or Freestyle, or on a plugin for any other backend, only
  where your policies allow it.
- 14 more [provider adapters](docs/providers/README.md#what-the-server-contains)
  cover E2B, Vercel, the AWS, Azure and Google Cloud sandbox services and
  others. They are experimental. They are tested against fake servers and
  left out of the published build unless you compile them in.

**Application stacks.** Bring an application's Helm chart, and Differently
[deploys it](docs/stacks/deploy.md) into your own AWS, Google Cloud or Azure
account. It creates what the application needs there. That is a network,
managed Postgres, MySQL or Redis reached over verified TLS, and buckets
reached over S3 on all three clouds. On Azure the buckets go through an S3
gateway that Differently runs beside the stack. `differently diff` checks
every image by digest and says when a change needs downtime.

A stack runs on a Kubernetes cluster or,
[with no cluster](docs/stacks/without-a-cluster.md), on ECS on Fargate, Cloud
Run or Azure Container Apps. Stacks have run in a real cloud account twice,
both times on a Google Cloud cluster that Differently created. On 2026-12-04
OpenWork ran there with a managed database and cache
([the run](docs/stacks/verification.md#run-on-google-cloud-december-4-2026)).
On 2026-12-09 it was updated through its signed update feed, and a fresh
install reached a managed database and cache over verified TLS
([the run](docs/stacks/verification.md#run-on-google-cloud-december-9-2026)).
Nothing has run on AWS or Azure. ECS, Cloud Run and Container Apps are
tested against fakes of each cloud's tools, not in a real cloud account.

Differently is Apache-2.0 and self-hosted, and it sends no telemetry. The
[OpenWork](https://github.com/different-ai) team builds it.

<p align="center">
  <a href="https://different-ai.github.io/differently/media/differently-intro.mp4"><img alt="Watch: Differently in 36 seconds" src="docs/assets/differently-intro-poster.jpg" width="640"></a>
  <br><sub><a href="https://different-ai.github.io/differently/media/differently-intro.mp4">Watch the 36-second intro</a></sub>
</p>

> **Pre-release ([`v0.1.0-rc.12`](https://github.com/different-ai/differently/releases)).**
> A [portable workspace](docs/guides/workspaces.md) moved from Azure to Google Cloud
> and back. You can also deploy an application from its Helm chart. The [OpenWork Den walkthrough](docs/guides/openwork.md#deploy-den-with-the-product-cli)
> verified the web service, API, MySQL migration and first sign-in on a local
> Kubernetes cluster.
> See the [release readiness record](docs/release/v0.1.0-readiness.md) for
> verified configurations and remaining stable release checks.

## Why

Teams that adopt AI agents and automated code execution already run their
own infrastructure, with their own IAM, networking and observability. Most
sandbox products ask them to add an environment that a vendor runs. That is
another trust boundary, another API and another place where code, credentials
and data end up.

Good open-source sandbox runtimes exist. The hard part is turning one into a
platform for several teams. That takes quotas, fair queueing, a decision
about which runtime or provider each sandbox may use, and proof of where work
ran. Differently does that part.

| | |
|---|---|
| **One sandbox API, many backends** | Differently has a REST API, a CLI and SDKs for TypeScript, Python and Go. An application never names a backend, so operators change where work goes without changing code. |
| **Policy decides where work runs** | Placement is private-first. Data classifications narrow it, and external providers are opt-in and fail closed. |
| **Multi-tenant** | Differently has organizations, projects, scoped API keys with rotation, quotas and fair queueing. |
| **Provable** | Differently keeps a tamper-evident audit chain, explains the placement of every sandbox and gives operators a trust report. |
| **Keys stay with you** | Provider keys are stored sealed or by reference. Switch where new sandboxes go with one command. |
| **Capacity that follows use** | Paused microVMs give their pool slot back, resumes queue on a full pool, and preemption and run limits keep pools from filling up. |
| **Self-hosted, all of it** | The API, the dashboard, the admin console, the scheduler, the queue, the audit log and the metrics run on your infrastructure. Differently sends no telemetry. |
| **Application stacks** | Deploy a chart with its services, database connections, credential references and migrations, to a Kubernetes cluster or to ECS on Fargate, Cloud Run or Azure Container Apps. |
| **Reviewable infrastructure** | Discover existing cloud resources with your signed-in tools and inspect the generated Terraform for a target, with a cluster or without one. |

## Get started

Three commands start it on macOS or Linux. You need no account, no cluster
and no database.

```bash
curl -fsSL https://different-ai.github.io/differently/install.sh | sh   # the CLI and the server, into ~/.local/bin
differently run -- echo hello                                           # a sandbox, on a local server started for the command
differently-server --dev                                                # a local server that stays up for the commands that follow
```

`run` needs no server. With none configured, it starts a local dev server
for as long as it runs. It creates a sandbox, runs the command in it and
deletes it. `differently-server --dev` keeps a server up until you stop it
with Ctrl-C, so run the commands that follow in a second terminal. Dev mode
keeps state in memory and runs commands **on your machine with no
isolation**. It is for learning the API, CLI and SDKs, not for code you do
not trust.

All of this works in the terminal. `differently console` opens the same
installation in a window of its own, when you want to look at it or when
your agent shows you a screen.

Run `differently sandbox launch` for a guided launch in the terminal, or
choose **Create sandbox** under **Sandboxes** in `differently console`. Both
show the connected pools, preview placement and give you a prompt to copy for
an agent. See
[guided launch and desktop access](docs/guides/quickstart.md#launch-a-sandbox-interactively).

**With a coding agent.** Paste this into Claude Code, Codex, Cursor or any
agent that can run commands:

```text
Read https://different-ai.github.io/differently/agents.txt. Install Differently,
open the local console, and help me try my first sandbox. Then show me what
else I can do with it.
```

The [agent guide](docs/guides/agents.md) helps it choose among dev mode, a
Docker host, Kubernetes and a stack on your cloud, says what costs money
before it runs, and covers automatic updates, DNS and GitHub Actions. To
have your agent know Differently without the prompt, add the
[skill](skills/differently/SKILL.md), in the Agent Skills format. For
Claude Code:

```bash
mkdir -p ~/.claude/skills/differently
curl -fsSL https://different-ai.github.io/differently/skills/differently/SKILL.md -o ~/.claude/skills/differently/SKILL.md
```

**From your code**, in [TypeScript](sdk/typescript), [Python](sdk/python) or
[Go](pkg/client). Against the local server the SDKs need no key and no
project. They are not on npm or PyPI yet. Each README says how to install
from this repository.

```ts
import { Differently } from "@differently/sdk";

const differently = new Differently(); // or { baseUrl, apiKey } for a deployed server
const sandbox = await differently.sandboxes.create();
console.log((await sandbox.exec("uname -sm")).stdout);
await sandbox.delete();
```

**Then, when you want real isolation:**

| Step up to | How | Time |
|---|---|---|
| The real stack on any Docker host | [One file and `docker compose up -d --wait`](docs/deploy/docker.md). It starts Differently and an OpenSandbox server from published images, with no database to run | about 5 minutes |
| A server for your team | [One Linux VM on any cloud](docs/deploy/single-vm.md), with k3s, OpenSandbox and Differently | about 30 minutes |
| Your Kubernetes cluster | The [Helm chart](docs/deploy/kubernetes.md) and images from the [latest release](https://github.com/different-ai/differently/releases) | |

New here? [Differently explained](docs/explainer.md) is the five-minute
version of what it is and what you can ignore until later. The
[quickstart](docs/guides/quickstart.md) has the longer tour.

**"Don't I need my snapshot on every provider?"** Yes, and that is the one
thing nothing can do for you. Differently makes it one name. Build the
baseline once per provider and register them as a template, with
`differently admin template set python --image POOL=IMAGE` on a running
server. Your code then asks for the name. Requests go only to pools that
have it, and each backend gets its own image. `differently templates` and
`differently capabilities` show what every provider has and can do. A
sandbox is placed once and stays on its pool, and so do its snapshots. See
[one baseline on every provider](docs/guides/baselines.md) and the other
[questions people ask](docs/faq.md).

## Deploy anywhere

| Where | How | Status |
|---|---|---|
| Laptop | `differently-server --dev` | Verified. It has no isolation and is for trying Differently |
| Any Docker host | [One Compose file](docs/deploy/docker.md), published images | Verified in CI on every pull request that changes code, which starts the file alone in an empty directory with the server image built from it and runs one sandbox. Each night CI does the same with the published image and runs the [end-to-end suite](test/e2e/README.md) on the same services |
| One Linux VM on Azure, AWS, Google Cloud or bare metal | [k3s and Helm](docs/deploy/single-vm.md) | Verified on Azure. The same steps apply elsewhere and have not run there |
| An existing EKS, GKE, AKS, k3s or RKE2 cluster | [Helm chart](docs/deploy/kubernetes.md) | The Helm install is verified on k3s, and managed clusters are documented. On GKE the chart was installed once, on 2026-12-04, and one sandbox started. The end-to-end suite has not run there. Nothing has run on EKS or AKS |
| Cloud notes | [AWS](docs/deploy/aws.md), [Google Cloud](docs/deploy/gcp.md), [Azure](docs/deploy/azure.md) and [bare metal](docs/deploy/bare-metal.md) | Documented |
| No internet | [Air-gapped](docs/deploy/air-gapped.md) | Documented |

The [deployment overview](docs/deploy/README.md) has the support matrix,
prerequisites, [day-2 operations](docs/deploy/day-2.md) and the
[hardening checklist](docs/security/hardening-checklist.md).

## Status

The published **v0.1.0-rc.1** chart and images ran on a fresh Ubuntu arm64 VM with k3s and OpenSandbox 1.2.0 on November 30. The single-server guide produced a working sandbox. A two-replica installation with separate PostgreSQL retained the sandbox and its file across upgrade and rollback. [Release readiness](docs/release/v0.1.0-readiness.md)

**Earlier verification** (2026-10-28 and 29):
- the end-to-end suite on OpenSandbox's Docker runtime, 14 of 14, and on its
  Kubernetes runtime (k3s on Azure, both installed with Helm), 14 of 14,
  which was every test it then had. CI now runs the suite on the Docker
  runtime on every
  pull request ([results](test/e2e/README.md#verified-on));
- on the Kubernetes runtime: stop/start keeping the disk, snapshots and fork
  through a snapshot registry, signed port URLs (including WebSockets) and
  egress policy;
- idle sandboxes stop (Kubernetes) or pause (Docker) and wake on the next
  call;
- the published `v0.1.0-alpha.1` chart and images install from public
  artifacts alone;
- real OpenSandbox responses are recorded and replayed in every `go test`;
- the experimental `agent-sandbox` adapter against a Kubernetes cluster
  (kind);
- the Daytona (container class) and Freestyle adapters against live
  accounts: exec, files, port URLs, stop/start and snapshots on both, and
  egress policy, pause/resume, memory snapshots and fork on Freestyle;
- [OpenWork](https://github.com/different-ai/openwork)'s Workbot computers run
  through Differently as a sandbox gateway, behind a flag, desktops on Fast
  Sandbox microVMs included, driven by OpenWork's runner;
- Fast Sandbox microVMs on Azure (two-node k3s with one KVM node): the
  adapter scenario (recorded), the end-to-end suite on the microVM pool (14
  of the 18 tests it then had ran, and passed), and Workbot's desktop
  streamed over a port URL, paused and resumed with its memory, idled and
  woken by a request (pause takes minutes).

**Not verified yet:**
- Fast Sandbox on the release candidate (last exercised on October 29);
- node drains, and more than one KVM node;
- managed EKS and AKS, and GKE beyond the runs of 2026-12-04
  ([what it covered](docs/stacks/verification.md#run-on-google-cloud-december-4-2026))
  and 2026-12-09
  ([what it covered](docs/stacks/verification.md#run-on-google-cloud-december-9-2026));
- application stacks on AWS or Azure, and on ECS, Cloud Run or Container
  Apps on any cloud: tested against fakes of each cloud's tools;
- the other 12 provider adapters against live accounts: each is tested
  against a fake of its provider's published API. These 12,
  `agent-sandbox` and `groundbox` are experimental and not in the published
  image or binaries; a server built with `-tags experimental_adapters` has them
  ([what the server contains](docs/providers/README.md#what-the-server-contains)).

Each of the 27 providers has a page with its tested status, capabilities and
configuration in the [provider catalog](docs/providers/README.md). The
[roadmap](docs/roadmap.md) and [feature parity](docs/feature-parity.md)
pages track the details. Releases follow [semantic versioning](https://semver.org/):
pre-releases are tagged `vX.Y.Z-alpha.N` or `-rc.N`, and images are
`ghcr.io/different-ai/differently-{server,cli}:X.Y.Z`.

## How it works

The CLI reads the setup file and the application chart, checks the target and
shows a plan. Applying a stack supplies the services its chart declares and
installs it. On a cluster it installs with Helm. On a container service it
creates the cloud's own resources, translated from the same chart. See
[application deployment](docs/stacks/deploy.md) and
[where a stack runs](docs/stacks/platforms.md).

### How a sandbox request reaches its pool

`differently-server` runs as stateless API replicas plus one elected scheduler
leader when using the shared Postgres store. Each request is admitted against
quota, queued fairly, then placed. The scheduler filters every registered pool
against global, organization and project policy, ranks what is left and
records why. Adapters talk to the backends:

- `opensandbox` is the default private runtime.
- `daytona` and `freestyle` are managed providers that receive work only when
  policy allows it.
- 14 experimental adapters are behind the `experimental_adapters` build tag.
  Some are for runtimes you run, such as `agent-sandbox` and `cubesandbox`.
  Others are for services, such as `e2b`, `vercel` and the cloud providers'
  sandbox services ([provider catalog](docs/providers/README.md)).
- `remote` is any service that speaks the
  [adapter protocol](docs/adapters/specification.md).

Isolation and egress belong to each backend's runtime. Differently records
what each pool declares and says so in the trust report.

Read the [architecture](docs/architecture/README.md) and the
[security model](docs/security/trust-model.md).

## How it compares

Self-hosted sandbox runtimes exist, such as OpenSandbox, CubeSandbox and
E2B's runtime. Differently builds on them and does not compete with them. It
adds placement by policy across your own runtimes and external providers, in
a control plane you run. See the
[feature parity matrix](docs/feature-parity.md) and the
[competitive landscape](docs/competitive-landscape.md).

## Community

- **Contribute:** [CONTRIBUTING.md](CONTRIBUTING.md) covers the branch model
  (PRs target `pre-release`), DCO sign-off and releases.
  [AGENTS.md](AGENTS.md) is the entry point for coding agents and
  maintainers who change Differently. Agents that install or use it start
  at [docs/guides/agents.md](docs/guides/agents.md).
- **Get help:** [SUPPORT.md](SUPPORT.md).
- **Report a vulnerability:** [SECURITY.md](SECURITY.md), privately.
- **Conduct and decisions:** [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md),
  [GOVERNANCE.md](GOVERNANCE.md).

<details>
<summary>Repository layout</summary>

| Path | What |
|---|---|
| `cmd/` | `differently-server` and the `differently` CLI |
| `pkg/api`, `pkg/adapter`, `pkg/client` | Wire types, the versioned adapter contract and plugin protocol, the Go SDK |
| `internal/` | Server, scheduler, reconciler, policy, store (memory and Postgres), auth, audit, secrets, adapters |
| `api/openapi.yaml` | The HTTP API contract (a test keeps it in sync with the router) |
| `sdk/typescript`, `sdk/python` | Official SDKs |
| `console/` | The admin console: static files for any host, or Node with sign-in |
| `deploy/` | Helm chart (control plane only), the Compose file for one Docker host, Terraform (AWS) |
| `docs/` | Guides, deployment, architecture, security, roadmap |
| `site/` | The website and docs site |
| `test/e2e`, `test/opensandbox` | The real-stack end-to-end suite and the live OpenSandbox checks |

</details>

## License

[Apache License 2.0](LICENSE).
