<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/differently-splash-dark.svg">
    <img alt="Differently: your apps and agents call one API; differently-server handles tenancy, quotas, policy and audit, and places each sandbox on OpenSandbox or your own backend inside your infrastructure, or on a managed provider such as Daytona or Freestyle only if policy allows" src="docs/assets/differently-splash-light.svg" width="100%">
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

**Differently is the open-source infrastructure you control.** It does two
jobs, and keeps the setup of both in one file you review before it is
applied.

**Sandboxes.** Install it on infrastructure you already run (any cloud, your
own Kubernetes or bare metal), and your developers and agents get one sandbox
API: create, exec, files, snapshots, fork. Differently decides where each
sandbox runs and keeps account of it:

- by default on [OpenSandbox](https://github.com/opensandbox-group/OpenSandbox)
  on your own Docker hosts, Kubernetes clusters or microVM nodes;
- on Daytona or Freestyle, or a plugin for any other backend, only where
  your policies allow it;
- on 14 more [provider adapters](docs/providers/README.md#what-the-server-contains),
  from E2B and Vercel to the AWS, Azure and Google Cloud sandbox services,
  which are experimental: tested against fake servers and left out of the
  published build unless you compile them in.

**Application stacks.** Bring an application's Helm chart, and Differently
[deploys it](docs/stacks/deploy.md) into your own AWS, Google Cloud or Azure
account with what it needs: a network, managed Postgres, MySQL or Redis over
verified TLS, and buckets reached over S3 on all three (on Azure through an
S3 gateway Differently runs beside the stack). `differently diff` checks
every image by digest and says when a change needs downtime. Stacks run on a
Kubernetes cluster or, [with no cluster](docs/stacks/without-a-cluster.md),
on ECS on Fargate, Cloud Run or Azure Container Apps. On a cluster, one
stack has run in a real cloud account: on Google Cloud on 2026-12-04, with a
managed database and cache
([the run](docs/stacks/verification.md#run-on-google-cloud-december-4-2026)).
Nothing has run on AWS or Azure, and ECS, Cloud Run, Container Apps and
managed buckets are tested against fakes of each cloud's tools, not in a
real cloud account.

Apache-2.0, fully self-hosted, no telemetry. Built by the
[OpenWork](https://github.com/different-ai) team.

<p align="center">
  <a href="https://different-ai.github.io/differently/media/differently-intro.mp4"><img alt="Watch: Differently in 36 seconds" src="docs/assets/differently-intro-poster.jpg" width="640"></a>
  <br><sub>▶ <a href="https://different-ai.github.io/differently/media/differently-intro.mp4">Watch the 36-second intro</a></sub>
</p>

> **Pre-release ([`v0.1.0-rc.6`](https://github.com/different-ai/differently/releases)).**
> A [portable workspace](docs/guides/workspaces.md) moved from Azure to Google Cloud
> and back. You can also deploy an application from its Helm chart. The [OpenWork Den walkthrough](docs/guides/openwork.md#deploy-den-with-the-product-cli)
> verified the web service, API, MySQL migration and first sign-in on a local
> Kubernetes cluster.
> See the [release readiness record](docs/release/v0.1.0-readiness.md) for
> verified configurations and remaining stable release checks.

## Why

Teams adopting AI agents and automated code execution already run serious
infrastructure, with their own IAM, networking and observability. Most sandbox
products still ask them to add another vendor-run environment: another trust
boundary, another API, another place where code, credentials and data end up.

Good open-source sandbox *runtimes* exist. Turning them into a multi-tenant
platform is the hard part: quotas, fair queueing, deciding which runtime or
provider each sandbox may use, and proving where work ran. Differently is
that layer.

| | |
|---|---|
| **One sandbox API, many backends** | REST, CLI and SDKs for TypeScript, Python and Go. Applications never name a backend; operators change placement, code doesn't. |
| **Policy decides where work runs** | Private-first placement, data classifications, and external providers that are opt-in and fail-closed. |
| **Multi-tenant from day one** | Organizations, projects, scoped API keys with rotation, quotas and fair queueing. |
| **Provable** | A tamper-evident audit chain, a placement explanation for every sandbox, and an operator trust report. |
| **Keys stay with you** | Provider keys are stored sealed or by reference. Switch where new sandboxes go with one command. |
| **Capacity that follows use** | Paused microVMs give their pool slot back, resumes queue on a full pool, and preemption and run limits keep pools from filling up. |
| **Self-hosted, all of it** | API, dashboard and admin console, scheduler, queue, audit and metrics run on your infrastructure. No phone-home. |
| **Application stacks** | Deploy a chart with its services, database connections, credential references and migrations, to a Kubernetes cluster or to ECS on Fargate, Cloud Run or Azure Container Apps. |
| **Reviewable infrastructure** | Discover existing cloud resources with your signed-in tools and inspect the generated Terraform for a target, with a cluster or without one. |

## Get started

Three commands, on macOS or Linux. No account, no cluster, no database,
nothing to start by hand.

```bash
curl -fsSL https://different-ai.github.io/differently/install.sh | sh   # the CLI and the server, into ~/.local/bin
differently run -- echo hello                                           # a sandbox, on a local server started for the command
differently console                                                     # the local console in its own window
```

With no server configured, `run` and `console` start a local dev server for
as long as they run. `run` creates a sandbox, runs the command in it and
deletes it; `console` keeps the server up until you stop it with Ctrl-C.
Dev mode keeps state in memory and runs commands **on your machine with no
isolation**: it is for learning the API, CLI and SDKs, not for code you do
not trust. To keep a server up on its own, run `differently-server --dev`.

Run `differently sandbox launch` for a guided launch in the
terminal, or choose **Sandboxes → Create sandbox** in `differently console`. Both show the
connected pools, preview placement and give you a prompt to copy for an agent.
[Guided launch and desktop access](docs/guides/quickstart.md#launch-a-sandbox-interactively)

**With a coding agent.** Paste this into Claude Code, Codex, Cursor or any
agent that can run commands:

```text
Read https://different-ai.github.io/differently/agents.txt. Install Differently,
open the local console, and help me try my first sandbox. Then show me what
else I can do with it.
```

**From your code** ([TypeScript](sdk/typescript), [Python](sdk/python),
[Go](pkg/client)). Against the local server the SDKs need no key and no
project. They are not on npm or PyPI yet; each README says how to install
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
| The real stack on any Docker host | [One file and `docker compose up -d --wait`](docs/deploy/docker.md): Differently and an OpenSandbox server from published images, with no database to run | about 5 minutes |
| A server for your team | [One Linux VM on any cloud](docs/deploy/single-vm.md): k3s, OpenSandbox and Differently | about 30 minutes |
| Your Kubernetes cluster | The [Helm chart](docs/deploy/kubernetes.md) and images from the [latest release](https://github.com/different-ai/differently/releases) | |

New here? [Differently explained](docs/explainer.md) is the five-minute
version of what it is and what you can ignore until later. The
[quickstart](docs/guides/quickstart.md) has the longer tour.

**"Don't I need my snapshot on every provider?"** Yes, and that is the one
thing nothing can do for you. Differently makes it one name: build the
baseline once per provider, register them as a template
(`differently admin template set python --image POOL=IMAGE`, on a running
server), and your code asks for the name. Requests go only to pools that have it, each backend gets its
own image, and `differently templates` and `differently capabilities` show
what every provider has and can do. A sandbox is placed once and stays put,
and so do its snapshots. See
[one baseline on every provider](docs/guides/baselines.md) and the other
[questions people ask](docs/faq.md).

## Deploy anywhere

| Where | How | Status |
|---|---|---|
| Laptop | `differently console` | Verified (no isolation; for trying it) |
| Any Docker host | [One Compose file](docs/deploy/docker.md), published images | Verified in CI on every pull request: the file alone in an empty directory, started, one sandbox run. CI also runs the [end-to-end suite](test/e2e/README.md) on the same services |
| One Linux VM: Azure, AWS, Google Cloud, bare metal | [k3s + Helm](docs/deploy/single-vm.md) | Verified on Azure; same steps elsewhere, not yet run |
| Existing Kubernetes: EKS, GKE, AKS, k3s, RKE2 | [Helm chart](docs/deploy/kubernetes.md) | Helm install verified on k3s; managed clusters documented. On GKE the chart was installed once, on 2026-12-04, and one sandbox started; the end-to-end suite has not run there. EKS and AKS not run |
| Cloud notes | [AWS](docs/deploy/aws.md) · [Google Cloud](docs/deploy/gcp.md) · [Azure](docs/deploy/azure.md) · [Bare metal](docs/deploy/bare-metal.md) | Documented |
| No internet | [Air-gapped](docs/deploy/air-gapped.md) | Documented |

The [deployment overview](docs/deploy/README.md) has the support matrix,
prerequisites, [day-2 operations](docs/deploy/day-2.md) and the
[hardening checklist](docs/security/hardening-checklist.md).

## Status

The published **v0.1.0-rc.1** chart and images ran on a fresh Ubuntu arm64 VM with k3s and OpenSandbox 1.2.0 on November 30. The single-server guide produced a working sandbox. A two-replica installation with separate PostgreSQL retained the sandbox and its file across upgrade and rollback. [Release readiness](docs/release/v0.1.0-readiness.md)

**Earlier verification** (2026-10-28 and 29):
- the end-to-end suite on OpenSandbox's Docker runtime, 14/14, and on its
  Kubernetes runtime (k3s on Azure, both installed with Helm), 14/14: every
  test it then had. CI now runs the suite on the Docker runtime on every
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
- managed EKS, GKE and AKS, beyond the one GKE run of 2026-12-04
  ([what it covered](docs/stacks/verification.md#run-on-google-cloud-december-4-2026));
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
installs it: with Helm on a cluster, or as the cloud's own container service
resources translated from the same chart.
[Application deployment](docs/stacks/deploy.md) ·
[where a stack runs](docs/stacks/platforms.md)

### How a sandbox request reaches its pool

`differently-server` runs as stateless API replicas plus one elected scheduler
leader when using the shared Postgres store. Each request is admitted against
quota, queued fairly, then placed: the scheduler filters every registered pool
against global, organization and project policy, ranks what is left, and
records why. Adapters talk to the backends:

- `opensandbox`, the default private runtime;
- `daytona` and `freestyle`, managed providers that receive work only when
  policy allows it;
- 14 experimental adapters behind the `experimental_adapters` build tag,
  from `agent-sandbox` and `cubesandbox` you run to `e2b`, `vercel` and the
  cloud providers' sandbox services
  ([provider catalog](docs/providers/README.md));
- `remote`, any service speaking the [adapter protocol](docs/adapters/specification.md).

Isolation and egress belong to each backend's runtime. Differently records
what each pool declares and says so in the trust report.

Read the [architecture](docs/architecture/README.md) and the
[security model](docs/security/trust-model.md).

## How it compares

Self-hosted sandbox runtimes exist (OpenSandbox, CubeSandbox, E2B's runtime).
Differently builds on them rather than competing with them. What it adds is
policy-driven placement across your own runtimes *and* external providers,
under a control plane you run. See the
[feature parity matrix](docs/feature-parity.md) and the
[competitive landscape](docs/competitive-landscape.md).

## Community

- **Contribute:** [CONTRIBUTING.md](CONTRIBUTING.md) covers the branch model
  (PRs target `pre-release`), DCO sign-off and releases.
  [AGENTS.md](AGENTS.md) is the entry point for coding agents and
  maintainers who change Differently; agents that install or use it start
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
