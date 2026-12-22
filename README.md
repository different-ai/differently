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
  <b><a href="docs/guides/pick-what-you-need.md">Pick what you need</a></b> ·
  <b><a href="https://different-ai.github.io/differently/docs/">Docs</a></b> ·
  <b><a href="https://github.com/different-ai/differently/releases">Releases</a></b> ·
  <b><a href="CONTRIBUTING.md">Contribute</a></b>
</p>

# Run your agents' sandboxes on infrastructure you control

Start with one server and one place to run sandboxes. Add a piece only when
you need it.

Your applications and agents call one API to create a sandbox, run commands
in it, read and write its files, snapshot it and fork it. Differently places
each sandbox where your policy allows: on your own machines through
[OpenSandbox](https://github.com/opensandbox-group/OpenSandbox), or on a
provider such as Freestyle or Daytona. Changing provider does not change your
code. It is open source, you run it yourself, and it sends no telemetry.

<p align="center">
  <a href="https://different-ai.github.io/differently/media/differently-intro.mp4"><img alt="Watch: Differently in 36 seconds" src="docs/assets/differently-intro-poster.jpg" width="640"></a>
  <br><sub><a href="https://different-ai.github.io/differently/media/differently-intro.mp4">Watch the 36-second intro</a></sub>
</p>

## Get started

Three commands on macOS or Linux, with no account, no cluster and no
database:

```bash
curl -fsSL https://different-ai.github.io/differently/install.sh | sh   # the CLI and the server, into ~/.local/bin
differently run -- echo hello                                           # a sandbox, on a local server started for the command
differently-server --dev                                                # a local server that stays up for the commands that follow
```

This is dev mode. It runs commands **on your machine with no isolation**, so
use it to learn the API and not for code you do not trust. The
[quickstart](docs/guides/quickstart.md) goes further.

**With a coding agent**, paste this into Claude Code, Codex, Cursor or any
agent that can run commands:

```text
Read https://different-ai.github.io/differently/agents.txt. Ask me what I need
sandboxes for, recommend the smallest Differently setup that fits, and help me
run my first sandbox.
```

**From your code**, in [TypeScript](sdk/typescript), [Python](sdk/python) or
[Go](pkg/client), or over [HTTP](api/openapi.yaml):

```ts
import { Differently } from "@differently/sdk";

const differently = new Differently(); // or { baseUrl, apiKey } for a deployed server
const sandbox = await differently.sandboxes.create();
console.log((await sandbox.exec("uname -sm")).stdout);
await sandbox.delete();
```

## Pick what you need

One server needs no database and no Kubernetes.

| You want | Set up | It takes |
|---|---|---|
| Isolated sandboxes, with nothing else to operate | [One server and a provider account](docs/deploy/one-server.md) | One process, and a Freestyle or Daytona key |
| Sandboxes on a machine of yours, for code you trust | [One Docker host](docs/deploy/docker.md) | One Compose file |
| The same machine, for code you do not trust | [One Docker host with gVisor](docs/deploy/docker.md#for-code-you-do-not-trust-gvisor) | The `runsc` package and one setting. No KVM |
| Sandboxes on your own servers, for a team | [One Linux VM](docs/deploy/single-vm.md) or [your cluster](docs/deploy/kubernetes.md) | OpenSandbox beside the server |

Then add a piece when a need appears:

| When | Add |
|---|---|
| You want a second provider, or a way out of the first | [Another pool](docs/guides/keys-and-providers.md) |
| Several teams share it | [Projects, keys and quotas](docs/guides/organization-onboarding.md), already in the server |
| Sessions must come back later | [Stop and start, snapshots](docs/guides/sandbox-choices.md) |
| Each sandbox needs its own kernel | [MicroVMs](docs/guides/sandbox-choices.md) |
| The API must survive the loss of a machine | [Several replicas, with Postgres](docs/deploy/kubernetes.md) |
| The application around them needs deploying too | [An application stack](docs/stacks/deploy.md) |

[Pick what you need](docs/guides/pick-what-you-need.md) has the whole list,
three worked examples, and when you do not need Differently yet.

## Why we built it

We built Differently for [OpenWork](https://github.com/different-ai/openwork),
the open-source alternative to Claude Cowork, backed by Y Combinator. Its
agents needed computers on different providers and inside customers' own
infrastructure, without rewriting code for each one.

A company adopting agents meets the same problem. Most sandbox products ask
it to run its code in the vendor's environment, behind the vendor's API.
Differently keeps that choice with you:

- **One API over many providers.** Your code asks for a size, an image or a
  feature, never a provider. An operator changes where new sandboxes go with
  one command.
- **Private by default.** A provider receives work only after you approve it,
  and data marked private never leaves your own pools.
- **An answer to "where did it run?"** Each sandbox keeps the record of which
  pools were considered and why, in a tamper-evident audit log.

What does not move: sandboxes and snapshots that exist stay with the provider
that made them. New work can go elsewhere, and so can files in a
[portable workspace](docs/guides/workspaces.md).

## Status

> **Pre-release ([`v0.1.0-rc.12`](https://github.com/different-ai/differently/releases)).**
> The [deployment overview](docs/deploy/README.md) says what has run on which
> infrastructure, the [provider catalog](docs/providers/README.md) does the
> same for each provider, and the
> [readiness record](docs/release/v0.1.0-readiness.md) lists what is left
> before v0.1.0.

## Read more

- [Differently explained](docs/explainer.md), in five minutes
- [Questions people ask](docs/faq.md): databases, snapshots, switching, trust
- [Choose where sandboxes run](docs/guides/sandbox-choices.md): what each
  choice gives and does not
- [Architecture](docs/architecture/README.md) and
  [security model](docs/security/trust-model.md)
- [Comparison with other products](docs/feature-parity.md) and
  [the landscape](docs/competitive-landscape.md)
- [All docs](https://different-ai.github.io/differently/docs/), also as
  [llms.txt](https://different-ai.github.io/differently/llms.txt), and an
  [agent skill](skills/differently/SKILL.md)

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
| `internal/` | Server, scheduler, reconciler, policy, store (memory, files, SQLite and Postgres), auth, audit, secrets, adapters |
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
