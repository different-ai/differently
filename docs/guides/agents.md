# Use Differently with a coding agent

This page has two readers: a person who wants their coding agent to set
Differently up, and the agent doing it. The same text is served as plain
text at <https://different-ai.github.io/differently/agents.txt>, and
<https://different-ai.github.io/differently/llms.txt> lists every other page
as Markdown.

Differently runs agents' sandboxes on infrastructure you control. One server
gives your code one API, and places each sandbox on a provider or on your
own machines. It is modular: start with one server and one place to run
sandboxes, with no database and no Kubernetes, and add a piece only when a
need calls for it.

## If you are a person

Paste this into your agent (Claude Code, Codex, Cursor or any other that can
run commands):

```text
Read https://different-ai.github.io/differently/agents.txt. Ask me what I need
sandboxes for, recommend the smallest Differently setup that fits, and help me
run my first sandbox.
```

Other things you can ask for the same way:

- "Do we need Differently, and what is the least we would run?"
- "Put our Daytona sandboxes behind Differently."
- "Add Differently to this project" or "deploy Differently on this VM".
- "Show me what is connected", which opens the [local console](local-console.md)
  on your machine.

**Teach your agent Differently once.** The same guidance is an
[Agent Skill](https://agentskills.io/specification), a `SKILL.md` your
agent loads by itself whenever you mention Differently, without the prompt
above. For Claude Code, in every project:

```bash
mkdir -p ~/.claude/skills/differently
curl -fsSL https://different-ai.github.io/differently/skills/differently/SKILL.md -o ~/.claude/skills/differently/SKILL.md
```

Use `.claude/skills/differently/` inside a repository instead to add it to
that repository only. Another agent that reads Agent Skills takes the same
`differently` folder in its own skills folder. Fetch the file again to
update it: it changes with each release of these docs.

For help with a screen already open, give a WebMCP-capable browser agent access
to that tab and ask "What does this screen show?" On Summary or Usage it can
also explain the current readings. See [Browser assistance](../../console/README.md#browser-assistance).

## If you are an agent

[Recommend the smallest setup](#recommend-the-smallest-setup) first, then do
that setup's task. Every step has a check. If a check fails, stop and report
the command and its output instead of guessing a fix.

### Recommend the smallest setup

Ask only what the person has not said:

1. May the code and its data run in a provider's cloud, or must they stay on
   the person's infrastructure?
2. Is the code trusted? Code a model wrote, or a customer sent, is not.
3. Do sessions have to come back later?
4. Does anything outside need to open a port in a sandbox?
5. Is it one team or several, and must the API survive the loss of a
   machine?

| The person | Recommend | Task |
|---|---|---|
| Wants to try it, with code they trust | Dev mode on this machine. It has no isolation | [A](#task-a-install-differently-and-run-a-first-sandbox) |
| Needs isolated sandboxes, and a provider's cloud is fine | **One server and a provider account.** Freestyle when the code is not trusted (a microVM each); Daytona when they have it already (a container each by default) | [C](#task-c-set-up-a-server) |
| Needs sandboxes on a machine of theirs, for code they trust | **One Docker host** | [C](#task-c-set-up-a-server) |
| Runs code they do not trust on a machine of their own without KVM | **One Docker host with gVisor**: the `runsc` package and `COMPOSE_PROFILES=gvisor` | [C](#task-c-set-up-a-server) |
| Needs them on their own servers, for a team | **One Linux VM**, or a cluster they have. For code that is not trusted, microVMs on machines with KVM | [C](#task-c-set-up-a-server) |
| Needs the API to survive the loss of a machine | **Several replicas on Kubernetes, with Postgres.** The only setup that needs a database | [C](#task-c-set-up-a-server) |
| Wants to call sandboxes from code | An SDK or plain HTTP, against any of these | [B](#task-b-call-it-from-code) |
| Has an installation, and wants to see it, add a provider or change a policy | What they have | [D](#task-d-inspect-or-manage-an-existing-installation) |
| Has one team and one provider, and no wish to change either | **Not Differently yet**: call the provider directly. Say what would change that | |
| Asks to deploy a whole application | An application stack | [The applications guide](agents-applications.md) |

Answer in this order, and keep it short:

1. The smallest setup that meets what they said, and why it fits.
2. What it takes: every process, account and machine.
3. What they do not need, by name. Say it about Postgres, Kubernetes and
   application stacks unless something they said calls for them.
4. The next piece, and the event that would call for it, from
   [pick what you need](pick-what-you-need.md).

Say what a choice does not give before the person commits to it
([choose where sandboxes run](sandbox-choices.md) has the features of each,
and what has run where). Do not list what else Differently does unless they
ask.

### Rules

- **Ask before anything that costs money or changes something outside this
  machine.** [What costs money](#what-costs-money-and-what-only-reads)
  lists those commands. Show the plan, name the account and what will be
  created, and wait for a clear yes for that plan.
- **Credentials are references, never values.** Config names `env:NAME`,
  `file:/path` or `secret:NAME`. Ask the person to set the variable in their
  own shell. Never ask for a token in chat, write one into a file under
  version control, or print one.
- **Dev mode has no isolation.** Never use it to run code the person does
  not trust. Its token is for this machine only: never send it to another
  host, commit it or print it.
- **Leave placement alone.** Do not add an external provider or change a
  policy unless the person asked for exactly that.
- **Report what the CLI verified**: where the sandbox ran, its isolation and
  its limits, and any step still pending.
- **The installed CLI is right.** Before a command you have not run in this
  session, read its `differently COMMAND --help`. If a command or flag on
  this page is missing there, the installed release is older than this page:
  say so, and offer to install the newest.

### Task A: install Differently and run a first sandbox

There is nothing to ask first. This works on macOS and Linux, and on Windows
through WSL.

1. If `differently --version` and `differently-server version` already work,
   continue to step 2. If Homebrew is available, run
   `brew install different-ai/tap/differently` and verify both commands.
   Otherwise install from the newest release:

   ```bash
   curl -fsSL https://different-ai.github.io/differently/install.sh | sh
   export PATH="$HOME/.local/bin:$PATH"
   differently --version
   ```

   Check: the last command prints a version.

   The script downloads one archive from the project's GitHub releases,
   verifies it against the release's `checksums.txt`, and writes two files
   into `~/.local/bin`. It does not use `sudo`. If you may not pipe a script
   into a shell, read it first at the same address, or build from source
   instead, with Go 1.26 or newer: `git clone
   https://github.com/different-ai/differently && cd differently && make
   build`, then use `./bin/differently` and `./bin/differently-server`.

2. Run a command in a sandbox:

   ```bash
   differently run -- echo hello
   ```

   Check: it prints `hello` and exits 0. With no server configured, the CLI
   started a local dev server, created a sandbox, ran the command, deleted
   the sandbox and stopped the server. Tell the person this was dev mode, so
   the command ran on their machine with no isolation.

3. For the SDKs in Task B, or a sandbox that stays, keep a server running:

   ```bash
   differently-server --dev > differently-dev.log 2>&1 &
   until curl -fsS http://localhost:8080/healthz > /dev/null; do sleep 0.2; done
   differently doctor
   ```

   Check: `doctor` prints an `[ok  ]` line for the server, for the key and
   for the pool `local`. Its lines about `tofu`, `terraform` and `helm`
   matter only when you deploy applications or create cloud resources. If
   port 8080 is taken, add `--listen 127.0.0.1:18080` and set
   `DIFFERENTLY_URL=http://127.0.0.1:18080` for every later command. Stop
   the process when you finish.

4. Say what comes next in one sentence: isolation takes a real server, and
   the smallest one is a single process
   ([recommend the smallest setup](#recommend-the-smallest-setup)). When the
   person wants to look around, open the
   [console](#show-the-person-in-the-console).

### Task B: call it from code

Ask first: which language, and whether a Differently server already exists
(its URL and a key) or the optional local dev server from Task A is enough.

Against a local dev server the CLI and the SDKs need no configuration. On
this machine they read the dev token from `~/.differently/dev/token` and use
project `prj_default`. Against any other server, set `DIFFERENTLY_URL` and
`DIFFERENTLY_API_KEY`, and `DIFFERENTLY_PROJECT` when the key is not limited
to one project.

TypeScript (Node.js 20 or newer). The package is not on npm yet, so install
it from a checkout:

```bash
git clone --depth 1 --branch v0.1.0-rc.12 https://github.com/different-ai/differently.git
(cd differently/sdk/typescript && npm ci && npm run build)
npm install --install-links ./differently/sdk/typescript
```

```ts
import { Differently } from "@differently/sdk";

const differently = new Differently();
const sandbox = await differently.sandboxes.create();
console.log((await sandbox.exec("uname -sm")).stdout);
await sandbox.delete();
```

Python (3.9 or newer). Use a fresh virtual environment and the same tag as the server. The distribution is `differently-sdk` and the import is `differently`. The PyPI project named `differently` belongs to another publisher.

```bash
python -m pip install "git+https://github.com/different-ai/differently.git@v0.1.0-rc.12#subdirectory=sdk/python"
```

```python
from differently import Differently

with Differently().sandboxes.create() as sandbox:
    print(sandbox.exec("uname -sm").stdout)
```

Go. Run `go get github.com/different-ai/differently/pkg/client`, then see
the [Go SDK page](../../pkg/client).

Plain HTTP, for any other language. Every call sends
`Authorization: Bearer <key>`. A key that is not limited to one project,
such as the dev token, must name the project when it creates a sandbox:

```bash
KEY=$(cat ~/.differently/dev/token)
curl -s -X POST http://localhost:8080/v1/sandboxes \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"projectId": "prj_default"}'
# 202 with {"id": "sbx_...", "status": "queued", ...}
curl -s -H "Authorization: Bearer $KEY" \
  "http://localhost:8080/v1/sandboxes/$ID/wait?status=running&timeoutSeconds=60"
curl -s -X POST http://localhost:8080/v1/sandboxes/$ID/exec \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"command": "echo hello"}'
# {"exitCode": 0, "stdout": "hello\n", "stderr": "", ...}
curl -s -X DELETE -H "Authorization: Bearer $KEY" http://localhost:8080/v1/sandboxes/$ID
```

Check, whatever the language: the program prints the command's output and
the sandbox is gone afterwards (`differently sandbox list` shows it
`terminated`).

Write application code so that it:

- never names a backend. Ask for a profile, a template, a capability or a
  data classification, and let the server's policy place the sandbox;
- does not assume a sandbox or a snapshot can move. A sandbox stays on the
  pool it was created on, and a restore (`fromSnapshot`) or fork runs on the
  pool that holds the snapshot. Each provider boots its own images, which a
  template gives one name ([one baseline on every provider](baselines.md));
- deletes sandboxes it creates, or sets `ttlSeconds`;
- branches on the error `code`, not the message. The codes are
  `invalid_request`, `unauthenticated`, `permission_denied`, `not_found`,
  `conflict`, `quota_exceeded`, `no_eligible_pool`, `unsupported_capability`,
  `unsupported_operation`, `provider_unavailable`, `invalid_state`,
  `rate_limited`, `suspended` and `internal`;
- reads its key from the environment, never from source.

The full contract is the
[HTTP API reference](../../api/openapi.yaml), which a running server also
serves at `/openapi.yaml`. Every CLI command is in the
[CLI reference](https://different-ai.github.io/differently/docs/reference/cli/).

### Task C: set up a server

Follow one guide from start to finish. They are in order of what they take,
so use the first that meets the need:

| Guide | Runs | For |
|---|---|---|
| [One server and a provider account](../deploy/one-server.md) | One `differently-server` process. Sandboxes run at Freestyle or Daytona | Isolation with nothing else to operate |
| [One Docker host](../deploy/docker.md) | OpenSandbox and Differently, from one Compose file | One machine. Plain containers by default, for code the person trusts: they can run commands in each other. For code they do not trust, [one setting](../deploy/docker.md#for-code-you-do-not-trust-gvisor) puts every sandbox under gVisor and blocks it from other sandboxes, the host, private networks and cloud metadata, with no internet unless turned on. Its limits: not a microVM, no snapshots or fork by default, no egress rules by host name, and one setting for the whole pool |
| [One Linux VM](../deploy/single-vm.md) | k3s, OpenSandbox and Differently on one machine. It ran end to end on Azure; the same steps on other clouds have not run | A team, on their own server |
| [An existing Kubernetes cluster](../deploy/kubernetes.md) | The Helm chart next to an OpenSandbox server, one replica on a volume | A team that has a cluster |
| [Several replicas](../deploy/kubernetes.md#5-write-values-and-install) | The same chart with Postgres | An API that survives the loss of a machine |

None but the last needs a database: one server keeps its records in files or
SQLite. The Helm chart refuses dev mode.

Ask which machine or cluster the person means, and whether a sandbox runtime
already runs there. Keep the API private, and publish a sandbox's port only
when the person asks for it. When it runs, check it the same way everywhere:

```bash
differently doctor
differently admin org create my-team    # on a new installation
differently run -- echo hello
differently capabilities
```

Check: `doctor` shows the pool healthy, `run` prints `hello` and names the
pool it ran on, and `capabilities` lists what the person asked for. Then
give their code a key limited to one project
([organization onboarding](organization-onboarding.md)), not the operator
key.

#### When there is no cluster yet, or the setup belongs in git

Skip this unless the person asked for a cluster or a reviewed setup file.

Keep the [installation in version control](installation.md) as one setup file:
`differently init DIR --no-discover --target NAME=CLOUD:ACCOUNT:LOCATION`
writes `differently.yaml` version 2 (installation, cluster, targets, empty
pools and templates) without prompting or touching a cloud, and refuses to overwrite it
without `--force`. `differently open PATH` checks an existing one. Commands
run below it use it, and `-f` names a file for one command. Generated output goes to
`~/.differently/cache`, never into the repository.

Run `differently --version` and check the relevant command's help before a deployment.

`differently setup install` opens the [install wizard](install-wizard.md)
to review inputs in the local browser. The same guide covers review and
export from the terminal.

If the cloud is not ready (the Kubernetes Engine API is off, AKS is not
registered, the GKE auth plugin is missing, kubectl has no context for a
cluster, there is no cluster at all, or the cluster has no OpenSandbox
server), do not send the person to the cloud console or a manual chart
install. The wizard offers each of these as a step.
`differently setup install prepare --list --cloud gcp --account ID` (or
`--cloud azure`) prints what discovery found and the steps it offers, as
JSON. Show the person the step and its commands
(`differently setup install prepare FIX --cloud gcp --account ID` without
`--yes` prints them), and confirm before `create-cluster`, which creates
billable nodes, and before `install-opensandbox`, which installs
cluster-wide CRDs. Then run it with `--yes`.
See [Get a cloud ready from the wizard](install-wizard.md#get-a-cloud-ready-from-the-wizard).

When the person wants the clusters kept in their repository, or the same
cluster on more than one cloud, add `installation`, `cluster`, `runtime` and
`targets` (keyed by name, one per project or subscription) to a version 2
`differently.yaml` and run `differently cloud diff`. Show the plan, and
confirm before `differently cloud apply --yes`, which creates billable
clusters. Diff, and apply without `--yes`, show the plan in plain words.
Apply deploys each target's generated Terraform
files with the installed `tofu` or `terraform`, so a cluster that differs from the file
is changed to match. `--add-only` only adds and reports drift instead.
See [Keep the clusters in a file](infrastructure-file.md). When the person
has no cloud CLI or no rights to create a cluster and the target is on
Azure, run `differently cloud bootstrap --target NAME -o json` and give them
its `link`, `setup` and `steps`. Someone who may assign roles approves it in
the Azure portal, and Azure runs `cloud apply` for the target
([install from a browser](infrastructure-file.md#install-a-target-from-a-browser)).

For a cluster installation from the terminal, use these steps:

1. Run `differently discover --show-commands` to find the local tools and
   current context. Use `differently cloud inventory -o json` to find tagged
   Azure, AWS and Google Cloud resources if the operator has signed in. Check the
   cloud CLI installation and sign-in separately. Show the signed-in
   account and the exact project or subscription, cluster and region that
   will receive the deployment. Offer sign-in or reauthentication if needed.
   List other available accounts or targets when the person wants to switch,
   then reread and confirm the selected target. Verify deployment access and
   runtime prerequisites, including KVM for Firecracker. A valid sign-in alone
   does not establish either.
2. For compatible OpenSandbox container pools, the
   [project client guide](project-client.md) shows how to generate a Helm
   values overlay with `differently setup helm-values FILE`. Follow the
   [Kubernetes guide](../deploy/kubernetes.md) to review and install the
   pinned chart. For workspace storage, use the
   [storage setup guide](workspace-storage.md) to preview the destination
   before applying changes. Confirm new billable resources and public access
   with the operator.
3. [Connect the CLI and set up the organization and project](organization-onboarding.md).
   Run `differently doctor` and `differently console -o json`. Confirm service
   readiness and authentication, then inspect `differently capabilities`
   and `differently templates` before choosing a pool for the first test.
4. Run a short-lived, trusted test sandbox on an approved pool. Confirm
   where it ran, execute a command and verify cleanup. Report the actual
   region, pool and isolation. Test a browser port or restricted egress
   separately if the person asked for it. If they want a shared sandbox
   domain, follow the [Cloudflare gateway runbook](../../deploy/gateway/README.md).
   Use `differently gateway deploy --help` for the local CLI inputs. Review
   the Cloudflare account, zone, sandbox domain, API origin and pool origins.
   Preview the Worker deployment before applying, and verify DNS, TLS and
   that a real app opens through the gateway. Show which callback or origin
   check failed if the route is still unavailable.
5. At the end, run `differently console` on the operator's machine and show
   the service health, pools and setup file review with
   `differently console show summary` and `show setup-file`, or summarize
   the same information in chat if the person prefers the terminal.
   Label addresses by purpose when reporting them: Differently API, local
   console, and sandbox app. Keep session links and signed grants private.

### Task D: inspect or manage an existing installation

Start with `differently console -o json`, `differently capabilities`, and
`differently templates`. Report the installation identity, what is healthy,
and where the person's workload can run. Use `differently setup export`
to save the current placement settings and `differently diff -f FILE` to
review changes before applying them. Follow the [setup file guide](setup-file.md)
for fields the live API can manage and fields owned by deployment configuration.

For Daytona or Freestyle use `differently setup connect PROVIDER`. For
unattended setup, use `--non-interactive` with a stored secret reference,
server-side credential reference, or key supplied on standard input. For a
browser login the operator completes the provider's sign-in. Connecting a
pool leaves it disabled for placement. Review and explicitly enable any
[external overflow](hybrid-overflow.md) the operator requests.

For workspace recovery and storage usage, follow the
[workspace guide](workspaces.md) and [storage allocations guide](storage-allocations.md).
Use the installed CLI's help to check command availability. Show the
operator the installation and results in the local console
(`differently console show summary`, or the screen the question is about).

### When the person needs more than sandboxes

The same installation can deploy the applications around the sandboxes from
their Helm chart, with the database and buckets they need, into the person's
own cloud account. Go there when they ask for it, and do not lead with it.
[The applications guide](agents-applications.md), served as
<https://different-ai.github.io/differently/agents-applications.txt>, has
the tasks: deploy a chart, keep it up to date, point a domain at it, deploy
from GitHub Actions, and take it down.

### What costs money and what only reads

These only read, or write only on this machine, and may run without asking:
`differently --version`, `version`, `doctor`, `tools`, `discover`,
`capabilities`, `templates`, `installation`, `open`, `init`, `fmt`, `diff`,
`cloud diff`, `cloud render`, `cloud estimate`, `cloud inventory`, `status`,
`wait`, `console` and `console --practice`.

Ask first for each of these:

| Command | What it does |
|---|---|
| A sandbox on an external provider | The provider bills it to the person's account, `differently run` included when the server's pool is external. |
| `differently setup connect PROVIDER` | Adds a Daytona or Freestyle account as a pool. It stays disabled for placement until the operator enables it. |
| `differently admin pool use NAME --approve-external` | Lets new sandboxes run on that provider. |
| `differently apply` | Changes the server's pools, policy and templates to match the setup file, and deploys any application stack in it. Show `differently diff` first. |
| `differently cloud apply --yes` | Creates or changes a target's network, NAT gateway, state bucket and cluster. Billable. Show `differently cloud diff` and `differently cloud estimate` first. |
| `differently cloud opensandbox --yes` | Installs OpenSandbox and its cluster-wide CRDs on a cluster. |
| `differently cloud destroy TARGET --review VALUE` | Destroys a target's cluster with everything on it. It cannot be undone. Show the plan it prints without `--review` first. |
| `differently setup install prepare FIX --yes` | Runs a step that makes a cloud ready. `create-cluster` creates billable nodes and `install-opensandbox` installs cluster-wide CRDs. |
| `differently tools install TOOL --yes`, or any command with `--install-tools` | Installs `tofu`, `terraform` or `helm` with its official command, without asking. |

Unsure, or not ready to spend money? `differently console --practice` goes
through setup against simulated clouds and clusters. Nothing is created or
billed.

### Show the person, in the console

The CLI is for you; the local console is for the person. Use it to show
them what you mean instead of describing a screen:

1. Start it once, in the background, on the person's machine:
   `differently console`. It opens its own window and keeps running. Run
   it again any time: with one already running, it brings that window
   forward instead of starting another, and exits.
2. When the person asks about something the console shows, or after you
   change something they will want to see, run
   `differently console show SCREEN [PROJECT] [--highlight WORDS]`. The
   window moves to the screen, comes to the front on macOS, and outlines
   the first thing whose words match. Read the answer with `-o json`:
   `answered` says the window shows it, `found` says the words matched.

| The person asks | Show |
|---|---|
| Is my cloud connected? Which accounts can it see? | `differently console show machine --highlight gcloud` (or `aws`, `az`, `kubectl`), or `summary` |
| What do we have? | `differently console show projects` |
| What is deployed, and is it running? | `differently console show deployments PROJECT`, then `health PROJECT` |
| Where do I change a setting? | `differently console show configuration PROJECT --highlight "the setting's label"` |
| What does it cost? | `differently console show costs PROJECT` |
| What happened? | `differently console show activity PROJECT` |
| How do I start something new? | `differently console show new-project` |

A project is named by its name or its ID (`differently project list`).
`differently console show --help` lists every screen, and any address of
the console works too, such as `/projects/prj_123/configuration?review=1`.
If `found` is false, try the words the screen uses, or show the screen
without `--highlight`.

Never open the console's address in a browser of your own (a browser tool,
a headless browser, a web fetch). The window is the person's: it runs a
browser apart from theirs with a profile made for this run, and the
command prints no token while it is open. To check the console works, use
`differently console show` and read `answered`. `differently console
--no-open` prints a session link instead of opening a window: use it only
when the person asks to open the console themselves, show the link only in
their own terminal, and keep it out of chat. An agent on another machine
cannot open the person's window: tell the person to connect their own CLI
and run `differently console` themselves.

### Wait and read JSON instead of loops and words

Do not poll in a loop with `sleep`, and do not read the words a command
prints for a person. `differently wait` blocks until a condition holds and
exits 0; it exits 1 when the condition cannot hold without a person, and 2
when `--timeout` passed first. `differently wait --help` lists the
conditions, such as `differently wait cluster prod`.

With `-o json`, `doctor`, `wait`, `status`, `diff`, `apply`, `cloud diff`,
`cloud apply` and `cloud estimate` print one JSON document on standard
output, with the words on standard error:

| Field | What it holds |
|---|---|
| `ok` | true exactly when `exit` is 0 |
| `exit` | the status the command exits with |
| `reasons` | `{code, text, subject}`: a code that stays the same between releases, the words, and what it is about |
| `next` | the commands to run next, ready to paste. One that costs money still needs the person's yes |

`apply`, `cloud apply`, `cloud opensandbox` and `setup install prepare` exit
3 when they stopped before changing anything because they need a yes
(`--yes`). Exit 0 always means it was done. When no server answers on this
machine, `next` holds `differently-server --dev`: it keeps running, so start
it in the background.

### Change Differently itself

Read [`AGENTS.md`](../../AGENTS.md) in the repository. It says where to
branch, what to run before pushing, and where each part of the code lives.

## Facts for quick lookup

| Thing | Value |
|---|---|
| Install | `curl -fsSL https://different-ai.github.io/differently/install.sh \| sh` (macOS, Linux; amd64, arm64), or `brew install different-ai/tap/differently` |
| First three commands | the install command, `differently run -- echo hello`, `differently-server --dev` |
| Programs | `differently` (CLI) and `differently-server` |
| Agent skill | <https://different-ai.github.io/differently/skills/differently/SKILL.md> ([Agent Skills](https://agentskills.io/specification) format) |
| Local server | Started by `differently run` and `differently console` when no server is configured, or `differently-server --dev`. The API is at `http://localhost:8080` |
| Health check | `GET /healthz` (no key needed) |
| Dev token | `~/.differently/dev/token`, an operator key, valid on this machine's server only |
| Dev organization and project | `org_default`, `prj_default` |
| Local console | `differently console` opens [its own window, or your browser](local-console.md), and brings it forward when it already runs. `differently console -o json` prints the installation summary in the terminal |
| Show the person a screen | `differently console show SCREEN [PROJECT] [--highlight WORDS]`, with `-o json` for `answered` and `found`. Never open the console in a browser of your own |
| Practice mode | `differently console --practice`: simulated clouds and clusters, nothing created or billed |
| Setup file | `differently.yaml`, found as git finds a repository: the nearest one above the current folder. `-f` names another |
| Review, then change | `differently diff` and `apply` for the server; `differently cloud diff` and `cloud apply --yes` for the targets |
| Environment variables | `DIFFERENTLY_URL`, `DIFFERENTLY_API_KEY`, `DIFFERENTLY_PROJECT`, `DIFFERENTLY_SETUP_FILE` |
| Default sandbox size | profile `small`: 1 CPU, 1024 MiB memory, 5 GiB disk |
| A database | Not needed for one server: files (the default) or SQLite (the Helm chart's default). Postgres only for several replicas ([store drivers](../adapters/stores.md)) |
| Default placement | private pools only (`external: never`) |
| What each pool can do | `differently capabilities` (features side by side) |
| What each pool boots for a template | `differently templates` |
| Give a baseline one name on a running server (operator key) | `differently admin template set NAME --image POOL=IMAGE` |
| Portability | native sandbox resume and snapshot restore stay on their pool. Portable workspaces can restore a configured directory on an eligible pool |
| State in dev mode | In memory, and gone when the server stops |
| Every page as Markdown | add `index.md` to a docs page's address; [llms.txt](https://different-ai.github.io/differently/llms.txt) lists them |
| License and telemetry | Apache-2.0, and no telemetry |
| Source | <https://github.com/different-ai/differently> |

If something on this page does not match what the software does, the
software is right. Report the difference to the person and, if they agree,
[open an issue](https://github.com/different-ai/differently/issues).