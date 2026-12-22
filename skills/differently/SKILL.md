---
name: differently
description: Run agents' sandboxes on infrastructure a team controls with Differently, the open-source sandbox control plane. Use when someone needs isolated sandboxes for code an agent or a model wrote, wants to avoid lock-in to one sandbox provider such as Daytona, Freestyle or E2B, wants one API across providers and their own machines, must keep sandboxes inside their own infrastructure, or asks to try, install, evaluate or operate Differently or its `differently` CLI. It helps recommend the smallest setup that fits (one server, no database, no Kubernetes) and what to add later. Also use when they ask Differently to deploy a whole application from its Helm chart into their cloud account.
license: Apache-2.0
compatibility: Needs a shell on macOS, Linux or WSL that can run the differently CLI, and network access to install it and to reach the person's providers or clouds.
metadata:
  homepage: https://different-ai.github.io/differently/
  source: https://github.com/different-ai/differently/tree/pre-release/skills/differently
---

# Differently

Differently runs agents' sandboxes on infrastructure the person controls.
Their code calls one API; Differently places each sandbox on a pool their
policy allows: OpenSandbox on their own machines, or a provider such as
Freestyle or Daytona. Changing provider does not change their code.

It is modular. The smallest setup is one server and one place to run
sandboxes, with no database and no Kubernetes. Everything else is added when
a need calls for it.

The full steps, each with a check, are in
<https://different-ai.github.io/differently/agents.txt>. Read the task this
skill names there before you run it. Every docs page is also Markdown: add
`index.md` to its address.

## Recommend the smallest setup

Ask only what the person has not said: may the code run in a provider's
cloud or must it stay on their infrastructure; is the code trusted (code a
model wrote is not); do sessions come back later; must a port be open to the
outside; one team or several, and must the API survive the loss of a
machine.

| The person | Recommend | agents.txt |
|---|---|---|
| Wants to try it, with code they trust | `differently run -- echo hello`: dev mode, no isolation | Task A |
| Needs isolation, and a provider's cloud is fine | [One server and a provider account](https://different-ai.github.io/differently/docs/deploy/one-server/index.md): Freestyle (a microVM each) for code they do not trust, Daytona when they have it | Task C |
| Needs sandboxes on one machine of theirs, for code they trust | [One Docker host](https://different-ai.github.io/differently/docs/deploy/docker/index.md) | Task C |
| Runs code they do not trust on a machine of their own without KVM | [One Docker host with gVisor](https://different-ai.github.io/differently/docs/deploy/docker/#for-code-you-do-not-trust-gvisor): the `runsc` package and `COMPOSE_PROFILES=gvisor`. Not a microVM; no snapshots or fork by default | Task C |
| Needs them on their own servers, for a team | [One Linux VM](https://different-ai.github.io/differently/docs/deploy/single-vm/index.md) or [their cluster](https://different-ai.github.io/differently/docs/deploy/kubernetes/index.md); microVMs on KVM machines for code they do not trust | Task C |
| Needs the API to survive the loss of a machine | Several replicas on Kubernetes with Postgres, the only setup that needs a database | Task C |
| Calls sandboxes from code | TypeScript, Python or Go SDK, or HTTP | Task B |
| Has an installation already | `differently doctor`, `differently capabilities` | Task D |
| Has one team, one provider and no wish to change either | Not Differently yet: call the provider directly, and say what would change that | |
| Asked to deploy a whole application | [references/applications.md](https://different-ai.github.io/differently/skills/differently/references/applications.md) | its own tasks |

Answer with the smallest setup and why, what it takes, what they do **not**
need by name (Postgres, Kubernetes and application stacks, unless something
they said calls for them), and the next piece with the event that would call
for it ([pick what you need](https://different-ai.github.io/differently/docs/guides/pick-what-you-need/index.md)).
Say what a choice does not give before they commit
([features of each](https://different-ai.github.io/differently/docs/guides/sandbox-choices/index.md)).
Do not list what else Differently does unless they ask.

## Start every time

```bash
differently --version
```

If it is missing, install the newest release (macOS, Linux or WSL), with
`brew install different-ai/tap/differently` or:

```bash
curl -fsSL https://different-ai.github.io/differently/install.sh | sh
export PATH="$HOME/.local/bin:$PATH"
```

The first three commands people run are that install command,
`differently run -- echo hello` and `differently-server --dev`.

Before a command you have not run in this session, read its
`differently COMMAND --help`. The installed CLI is right: if a command or
flag here is missing there, the release is older than this skill. Say so,
and offer to install the newest release.

## Rules

- **Ask before anything that costs money or changes something outside this
  machine.** Name the account and what will be created, and wait for a clear
  yes for that plan:

  | Command | What it does |
  |---|---|
  | A sandbox on an external provider | The provider bills it to the person's account |
  | `differently setup connect PROVIDER` | Adds an external provider as a pool, disabled for placement |
  | `differently admin pool use NAME --approve-external` | Lets new sandboxes run on that provider |
  | `differently apply` | Changes the server's pools, policy and templates to match the setup file, and deploys any stack in it. Show `differently diff` first |
  | `differently cloud apply --yes` | Networks, NAT gateways, state buckets and, when needed, a cluster. Billable. Show `differently cloud diff` and `differently cloud estimate` first |
  | `differently cloud opensandbox --yes` | Installs OpenSandbox and its cluster-wide CRDs |
  | `differently cloud destroy TARGET --review VALUE` | Destroys the target's cluster, network and state bucket. Cannot be undone |
  | `differently setup install prepare FIX --yes` | `create-cluster` is billable; `install-opensandbox` installs cluster-wide CRDs |
  | `differently tools install TOOL --yes`, or any command with `--install-tools` | Installs software without asking |

  `doctor`, `capabilities`, `templates`, `diff`, `cloud diff`,
  `cloud estimate`, `status`, `wait`, `discover`, `tools`, `init`, `open`,
  `console` and `console --practice` only read, or write only on this
  machine.
- **Credentials are references, never values.** Config names `env:NAME`,
  `file:/path` or `secret:NAME`. The person sets the variable in their own
  shell. Never ask for a token in chat, write one into a file under version
  control or print one, the dev token included.
- **Dev mode has no isolation.** Never run code the person does not trust
  on it.
- **Leave placement alone** unless the person asked to change pools,
  policies or external providers.
- **Work in the CLI, show the person in the console.** When they want to
  look, start `differently console` once in the background: it opens its own
  window. `differently console show SCREEN [--highlight WORDS] -o json`
  brings it to a screen (`summary`, `machine`, `create-sandbox`); read
  `answered` and `found`. Never open the console's address in a browser of
  your own.
- **Read JSON, wait with one command.** `-o json` gives `ok`, `exit`,
  `reasons` and `next` (commands to run; one that costs money still needs a
  yes). `differently wait` blocks until a condition holds: never poll with
  `sleep`. Exit 3 means a command needs a yes and changed nothing.
- **Report what the CLI verified**: where the sandbox ran, its isolation and
  its limits, and what is still pending. What has run on which cloud is in
  [choose where sandboxes run](https://different-ai.github.io/differently/docs/guides/sandbox-choices/index.md).

## When they need more than sandboxes

The same installation can deploy the applications around the sandboxes from
their Helm chart. Go there when the person asks, and do not lead with it:
[references/applications.md](https://different-ai.github.io/differently/skills/differently/references/applications.md).

## Read more

- Steps with checks: <https://different-ai.github.io/differently/agents.txt>
- What to start with and add: <https://different-ai.github.io/differently/docs/guides/pick-what-you-need/index.md>
- Every page: <https://different-ai.github.io/differently/llms.txt>
