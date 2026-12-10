# Use Differently with a coding agent

This page has two readers: a person who wants their coding agent to set
Differently up, and the agent doing it. The same text is served as plain
text at <https://different-ai.github.io/differently/agents.txt>, and
<https://different-ai.github.io/differently/llms.txt> lists every other page
as Markdown.

## If you are a person

Paste this into your agent (Claude Code, Codex, Cursor or any other that can
run commands):

```text
Read https://different-ai.github.io/differently/agents.txt. Install Differently,
open the local console, and help me try my first sandbox. Then show me what
else I can do with it.
```

The agent installs the CLI and server, then opens the local console on your
machine, in a window of its own beside your chat rather than in a browser
the agent controls. The agent does the work with the CLI; the console is
yours, to see your clouds the way the agent sees them. When you ask "what is
connected?", "what do we have deployed?" or "where do I change that?", the
agent brings the window forward on that screen and highlights the answer.
You can explore the console before connecting an installation.
After finishing or skipping the tour, open **Create sandbox** under **Sandboxes** to choose a pool, review placement
and launch your first sandbox. Browse demos to see what that installation can run. You can also
inspect cloud resources, preview cluster Terraform and configure application
stacks. Discovery uses your existing cloud sign-ins and only reads.

Other things you can ask for the same way:

- "Add Differently to this project", "deploy Differently on this VM", or
  "explain what Differently would change for us".
- "Deploy this Helm chart to our AWS account without a cluster."
- "Keep our application updated automatically on weekends."
- "Point notes.acme.com at our application."
- "Show each change on a pull request and deploy it when it merges."
- "Show me what we have deployed", or "show me where to change the domain."

Concerns such as snapshots across providers are answered in
[questions people ask](../faq.md).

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
`differently` folder in its own skills folder. The file is
[`skills/differently/SKILL.md`](../../skills/differently/SKILL.md) in the
repository, and it is updated with each release of these docs: fetch it
again to update it.

The CLI covers everything, so an agent can set up and manage Differently
entirely in the terminal. The local console exists for you: a lot of care
went into making your clouds, connections and deployments plain to read
there. `differently console` opens it in a window of its own, with a
browser profile made for that run and none of your tabs or sign-ins, and
closes it when the command stops. The [quickstart](quickstart.md) covers
the local example.

For help with a screen already open, give a WebMCP-capable browser agent access
to that tab and ask "What does this screen show?" On Summary or Usage it can
also explain the current readings. See [Browser assistance](../../console/README.md#browser-assistance).

## If you are an agent

Find the option that fits in [choose what to set up](#choose-what-to-set-up),
then do its task below. Run the commands as written. Every step has a check.
If a check fails, stop and report the command and its output instead of
guessing a fix.

Rules that always apply:

- **Ask before anything that costs money or changes something outside this
  machine.** [What costs money](#what-costs-money-and-what-only-reads)
  lists those commands. Show the plan first (a `diff`), name the account,
  the location and what will be created, and run the command only after a
  clear yes for that plan.
- **Credentials are references, never values.** The setup file names
  `env:NAME` or `file:/path` (and, for a pool, `secret:NAME`). Ask the
  person to set the variable in their own shell, or to run
  `gh secret set NAME` themselves. Never ask for a token in chat, write one
  into a file, or print one.
- Dev mode has no isolation. Never use it to run code the person does not
  trust.
- The dev token is for this machine only. Never send it to another host,
  commit it, or print it.
- Leave placement alone. Do not add external providers or change policies
  unless the person asked for exactly that.
- Ask the person for the things listed under "Ask first" in a task, and
  for anything else only when a command needs it and the person has not
  said it.
- Explain the target and the result in plain language. Name the cloud and
  account or project, selected runtime and isolation, limits, current pool
  health, and any steps still pending. Report what the CLI actually verified.
- Before a command you have not run in this session, read its
  `differently COMMAND --help`. The installed CLI is right. If a command or
  flag on this page is missing there, the installed release is older than
  this page: say so, and offer to install the newest release.
- Do the work with the CLI, and use the console to show the person what you
  did. [Show the person, in the console](#show-the-person-in-the-console)
  says how.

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

<!-- Remove this note in the release that ships `differently console show` (the first after v0.1.0-rc.10); do not bump its version. -->
Version note: `differently console show` is newer than `v0.1.0-rc.10`. So
is a second `differently console` that brings the running window forward.
If `differently --version` prints that version or an older one:

- Start `differently console` once and keep that command running. It opens
  the console in a window of its own, or in a tab of the person's browser.
  It prints the session link when it starts, so keep its output out of
  chat.
- Instead of `differently console show SCREEN`, tell the person which
  screen to open, by the name the console's menu gives it.
- Where a step checks with `differently console show ... -o json`, read
  `differently console -o json` instead. It prints one status snapshot of
  the server and exits. It does not say what the window shows, so ask the
  person.

### Wait and read JSON instead of loops and words

Do not poll in a loop with `sleep`, and do not read the words a command
prints for a person. Run one command that blocks, and read its JSON.

`differently wait` blocks until a condition holds, then exits 0:

```bash
differently wait cluster prod             # the target's cluster answers kubectl
differently wait healthy notes            # every service of the stack is ready
differently wait version notes 1.5.0      # the stack runs that version
differently wait address notes.acme.com   # HTTPS answers with a valid certificate
differently wait update notes --since 10m # the updater ran since then, and did not fail
```

It exits 1 when the condition cannot hold without a person, such as an
update that failed, and 2 when `--timeout` passed first: waiting again may
still see it hold. `apply`, `update`, `cloud apply`, `cloud ingress`,
`cloud opensandbox` and `setup install prepare` exit 3 when they stopped before changing anything
because they need a yes: `--yes`, or `--accept-downtime` for a change that
needs downtime. Exit 0 always means it was done. Each condition has a default timeout of 15 to 30
minutes. It prints a line on standard error when the reading changes, and
the reason it stopped as its last line there. `differently wait --help`
lists each condition's states. A session that may not poll
can still run it, because it is one command.

With `-o json`, `wait`, `status`, `diff`, `apply`, `chart check`,
`doctor`, `cloud diff`, `cloud apply` and `cloud estimate` print one JSON
document on standard output, with the words on standard error. Beside its
own fields each answer has:

| Field | What it holds |
|---|---|
| `ok` | true exactly when `exit` is 0 |
| `exit` | the status the command exits with |
| `reasons` | `{code, text, subject}`: a code that stays the same between releases, the words, and the stack, target, item or tool it is about |
| `next` | the commands to run next, ready to paste |

`status` and `cloud estimate` print an array, so each element has `ok`,
`reasons` and `next`, and the exit status is the whole command's. In
`status`, each newer version that waits for a person is a reason with the
code `update -o json` gives it, such as `downtime-not-accepted`, and the
commands that take it are in `next`; the stack stays `ok` while the version
it runs is healthy. `doctor` lists the setup file's sign-ins in `signIns`,
and each one that fails is a `sign-in-failed` reason, with the commands
that fix it in `next` when the caller runs them, not a cluster admin.
`differently version -o json` gives the CLI's version and commit. A
command in `next` that costs money, such as `differently cloud apply --yes`,
still needs the person's yes first. In a checkout of the repository,
`scripts/e2e/gcp-stack.sh PROJECT REGION` runs Task E on Google Cloud the
same way and asks before each billable step (`aws-stack.sh` and
`azure-stack.sh` too).

To check or change one stack, name it: `differently diff --stack NAME`
and `differently apply --stack NAME` read that stack's chart and plan that
stack's managed needs only, and leave the server's pools and policy alone.
Without `--stack`, each run pulls every stack's chart again and plans every
stack's managed needs with `tofu`, which takes minutes once there are
several.

### Choose what to set up

Ask what the person wants to do, then pick the row. Rows combine: a stack
can have a DNS entry, and either automatic updates or GitHub Actions.

| The person wants to | Option | Task |
|---|---|---|
| Try sandboxes or the console on this machine | Dev mode: a local server the CLI starts | [A](#task-a-install-differently-and-open-the-management-console) |
| Call sandboxes from their code | An SDK or plain HTTP, against dev mode or a server | [B](#task-b-call-it-from-code) |
| Run isolated sandboxes on one machine they trust | One Docker host, from one Compose file | [C](#task-c-deploy-the-sandbox-service-for-a-team) |
| Run a sandbox service for a team | One Linux VM, or a Kubernetes cluster they have or that `differently cloud apply` creates | [C](#task-c-deploy-the-sandbox-service-for-a-team) |
| See or change an installation that runs already | Its URL and an operator key | [D](#task-d-inspect-or-manage-an-existing-installation) |
| Deploy an application from its Helm chart into their cloud account | A stack, on the target's cluster or, with no cluster, on ECS on Fargate, Cloud Run or Container Apps | [E](#task-e-deploy-an-application-from-its-chart) |
| Have new releases of that application install themselves | Automatic updates from the chart's signed update feed, inside a window | [F](#task-f-keep-a-stack-up-to-date-automatically) |
| Reach the application at their own domain | A DNS entry that names the stack | [G](#task-g-point-a-domain-at-a-stack) |
| Review each change on a pull request and deploy it on merge | The GitHub Actions workflow `differently setup ci github` writes | [H](#task-h-deploy-stacks-from-github-actions) |
| Take a trial or a test install down: a stack, then the target's cluster and network | `differently remove`, then `differently cloud destroy`, each one reviewed step | [I](#task-i-take-a-stack-or-a-target-down) |
| Change Differently itself | | [J](#task-j-change-differently-itself) |

Questions that decide between options:

- **A cluster or not, for a stack?** A stack runs on a cluster when the
  target has one, when the installation runs OpenSandbox there
  (`runtime.opensandbox`), when it has `egress` rules, or when its chart
  holds objects only Kubernetes runs, such as a StatefulSet
  (`differently chart check` says). Otherwise it can run on the cloud's
  container service, with no cluster to operate. When the person does not
  want a cluster, write `runsOn: ecs`, `cloud-run` or `container-apps` in
  the stack: a stack whose chart cannot run there is then refused with the
  reason, instead of getting a cluster planned for it.
- **Updates or GitHub Actions, for a stack?** Automatic updates install the
  chart author's new releases inside a window, with no pull request. GitHub
  Actions changes the stack only when a change to the setup file merges. A
  stack has one or the other, never both.
- **Unsure, or not ready to spend money?** `differently console --practice`
  goes through setup and deployment against simulated clouds and clusters.
  Nothing is created or billed, and the person's sign-ins are not used.

### What costs money and what only reads

These only read, or write only on this machine (the setup file, the cache
in `~/.differently/cache`), and may run without asking:
`differently --version`, `version`, `doctor`, `tools`, `discover`, `installation`,
`open`, `init`, `fmt`, `chart check`, `diff`, `diff --offline`,
`cloud diff`, `cloud render`, `cloud estimate`, `cloud inventory`,
`render`, `status`, `wait`, `update --check`, `cloud dns diff`, `remove` and
`cloud destroy` without `--review` (they print the plan and the review
value),
`cloud bootstrap` (it writes files and a link, and creates nothing until
someone approves the link), `console` and `console --practice`.

Ask first for each of these:

| Command | What it does |
|---|---|
| `differently cloud apply --yes` | Creates or changes each target's network, NAT gateway, state bucket and, when one is needed, a cluster with its nodes. Billable. Show `differently cloud diff` first, and `differently cloud estimate`, which prices what each target gets: a cluster's nodes, or without one the NAT gateway on AWS and each stack's services and load balancer. |
| `differently apply` | Deploys each stack: load balancers, running services, managed databases, caches and buckets, and on a container service the health job. Billable. Taking a stack out of the file removes nothing: `differently remove` does. It also writes the stack's secrets into the cloud's secret store, and changes the server's pools, policy and templates when the file names them. Show `differently diff` first. |
| `differently remove STACK --review VALUE` | Deletes a stack: its deployment, its Secrets and the generated keys in them, its managed databases, caches and buckets after a snapshot of each the recipe can take, and the needs it runs as containers. What a database gets after its snapshot, and everything in a need with no snapshot, is lost. Show the plan `differently remove STACK` prints first, with what it says is lost. |
| `differently cloud destroy TARGET --review VALUE` | Destroys a target's cluster with everything on it, its network, what the stacks shared, what `remove` kept on ECS, and the state bucket. It cannot be undone. Show the plan `differently cloud destroy TARGET` prints first. |
| `differently update` | Moves a stack to a newer version: a database snapshot, the migration, then the new version. |
| `differently cloud dns apply NAME --review VALUE` | Writes public DNS records in the person's zone. |
| `differently setup ci github --create` | Creates identities in each target's cloud (IAM roles, a workload identity pool and service accounts, managed identities). Not billed, but it changes who may sign in to the account. |
| `differently setup install prepare FIX --yes` | Runs a step that makes a cloud ready. `create-cluster` creates billable nodes and `install-opensandbox` installs cluster-wide CRDs. |
| `differently setup connect PROVIDER` | Adds a Daytona or Freestyle account as a pool. It stays disabled for placement until the operator enables it. |
| `differently tools install TOOL --yes`, or any command with `--install-tools` | Installs `tofu`, `terraform` or `helm` with its official command, without asking. |

`differently setup ci github` without `--create` changes no cloud: it
writes files into the repository. Show what it wrote, and commit or push
only when the person says so. A workflow's runs count against the
repository's GitHub Actions minutes.

### What each option needs from the person

| Option | Accounts and tools | Credentials, as references |
|---|---|---|
| Dev mode (A, B) | Nothing | The CLI reads the dev token from `~/.differently/dev/token` by itself. |
| A server that exists (B, D) | Its URL and an API key | `DIFFERENTLY_URL`, `DIFFERENTLY_API_KEY`, and `DIFFERENTLY_PROJECT` when the key is not limited to one project, in the environment, or saved by `differently login`. |
| One Docker host (C) | Docker Engine 25 or newer, Docker Compose 2.23.1 or newer | A `.env` beside the Compose file, generated by the guide's commands. Never print it. |
| A VM or a cluster (C) | `kubectl` with a context, `helm`, the cloud's CLI for a cloud cluster | The OpenSandbox server's API key, as a Kubernetes Secret. |
| An external provider (D) | A Daytona or Freestyle account | `--credential env:NAME` or `file:/path` (read by the server), `--api-key-stdin`, or `--secret NAME` for one stored before. |
| A stack (E) | The cloud's CLI signed in (`aws`, `gcloud` or `az`), `helm`, `tofu` or `terraform` 1.11.1 or later, and `kubectl` for a cluster. Rights to create what `differently diff` lists ([what each command needs](permissions.md)). | A private registry's sign-in, a database you already run, and the chart's `secrets:`, each as `env:NAME` or `file:/path`. |
| Automatic updates (F) | A chart whose author publishes a signed update feed. With no cluster, a schedule of the person's own that runs `differently update --due` with the same access as `apply`. | Nothing new: the keys that sign the feed come with the chart, or from `updates.keys`. |
| A DNS entry (G) | A zone at Cloudflare, Vercel, Route 53, Cloud DNS or Azure DNS | Cloudflare: `CLOUDFLARE_API_TOKEN`. Vercel: `VERCEL_TOKEN`. Route 53, Cloud DNS and Azure DNS: the `aws`, `gcloud` or `az` sign-in. |
| GitHub Actions (H) | The setup file in a GitHub repository, `gh` signed in, and rights to create identities in each target's cloud | No cloud key: each job signs in with GitHub's OIDC token. A repository secret of the same name for each `env:` reference, set with `gh secret set NAME`. |

### Task A: install Differently and open the management console

There is nothing to ask first. This works on macOS and Linux, and on Windows through WSL.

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

2. On the person's machine, start the console in the background and leave
   it running. It opens the onboarding tour in a window of its own (a tab in
   the default browser when no Chrome, Edge, Brave or Chromium is
   installed), even when the CLI already has a setup file.

   ```bash
   differently console --start
   ```

   Check: `differently console show tour -o json` prints `"answered": true`.
   Do not open the console's address in a browser of your own (see
   [show the person, in the console](#show-the-person-in-the-console)). If
   the installed version's `differently console --help` lacks `show`, it is
   older than this page: check that the command printed `Local console:`,
   and offer to install the newest release.

3. For a first sandbox, show **Create sandbox**
   (`differently console show create-sandbox --highlight Pool`) and point
   out the selected pool and resource limits before launch.
   `differently console show demos` shows runnable examples for this
   installation, `machine` the read-only inventory from local CLI sessions,
   `installation` cluster Terraform, and `providers` Helm configuration.
   Offer application stacks ([Task E](#task-e-deploy-an-application-from-its-chart))
   when the person wants to deploy a whole application.

#### Optional: run a first sandbox locally

Use these steps if the person asks to try a sandbox locally, or needs a
local server for Task B. Dev mode executes trusted commands directly on the
machine with no isolation.

When no server is configured, `differently run` and `differently console`
start a local dev server themselves for as long as they run. Skip step 1
unless something else (the SDKs in Task B, a `--keep` sandbox) needs the
server to stay up.

1. Start a local server in the background and wait until it answers:

   ```bash
   differently-server --dev > differently-dev.log 2>&1 &
   until curl -fsS http://localhost:8080/healthz > /dev/null; do sleep 0.2; done
   differently doctor
   ```

   Check: `doctor` prints an `[ok  ]` line for the server, for the key and
   for the pool `local`. Its lines about `tofu`, `terraform` and `helm` come
   first and matter only when you deploy applications or create cloud
   resources ([tools](../deploy/prerequisites.md#tools-beside-the-cli)).

   If port 8080 is taken, add `--listen 127.0.0.1:18080` and set
   `DIFFERENTLY_URL=http://127.0.0.1:18080` for every later command.

2. Run a command in a sandbox:

   ```bash
   differently run -- echo hello
   ```

   Check: it prints `hello` and exits 0. One sandbox was created, used and
   deleted.

3. If you used only `differently run`, its temporary server stops when the
   command exits. If you started a server in step 1, share its dashboard
   address (by default <http://localhost:8080/dashboard/>) and log path
   (`differently-dev.log`). Stop that process when you finish.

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
git clone --depth 1 --branch v0.1.0-rc.10 https://github.com/different-ai/differently.git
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
python -m pip install "git+https://github.com/different-ai/differently.git@v0.1.0-rc.10#subdirectory=sdk/python"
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

### Task C: deploy the sandbox service for a team

Help the person choose where Differently receives API requests, where
sandboxes execute, and how people open exposed sandbox apps. Explain these
as three separate choices:

| Choice | What to explain |
|---|---|
| Differently API | The lightweight control plane receives application requests and routes work according to policy. The API address is what clients and the CLI connect to. It can stay private or use an approved hostname. |
| Pools | The runtimes execute the work. An Azure installation can use an Azure pool by default when prerequisites are met. A GCP installation can use a GCP pool. Additional providers are optional. |
| Browser access | Start with access on the operator's machine where the configured pool supports it. Create a public link or a shared sandbox domain only when the operator asks to publish it. |

Ask which deployment target the person wants (Docker host, Linux VM, or
existing Kubernetes cluster), whether a runtime already exists there, and
whether they need a shared browser domain. Use an existing approved
installation or plan when one is available.

Do not improvise this from the dev-mode steps. A real installation needs a
sandbox runtime, which is an OpenSandbox server by default. It also needs
somewhere to keep its records, which is files on a volume for one server and
Postgres for several replicas. The Helm chart refuses dev mode. Follow one
guide from start to finish:

- [One Docker host](../deploy/docker.md) runs OpenSandbox and Differently
  from published images, with no database to run, from one downloaded file
  and `docker compose up`. It is the quickest real stack, for one machine
  and code the person trusts, because sandboxes are containers. The guide
  lists the tested Docker environments and release versions.
- [One Linux VM on any cloud](../deploy/single-vm.md) runs k3s, OpenSandbox
  and Differently on a single machine. It has run end to end on Azure. The
  same steps on other clouds have not been run.
- [Kubernetes (existing cluster)](../deploy/kubernetes.md) installs the Helm
  chart next to an OpenSandbox server.
- [Prerequisites](../deploy/prerequisites.md) and the
  [deployment overview](../deploy/README.md), which says what is tested,
  documented or unverified.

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

For a terminal walkthrough, use these steps:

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

For deployed stacks, `differently status` says how each one is doing and
whether its DNS entries still match, and exits 1 when one is not healthy.

### Task E: deploy an application from its chart

Ask first: the chart (an `oci://` address and a version, or a folder), and
whether its registry needs a sign-in; the cloud (AWS, Google Cloud or
Azure), the account or project and the region; whether a Kubernetes cluster
runs there already, or whether they want none; the address people will
reach the application at, and the DNS provider of its zone (Task G), or, to
try it on a cluster with no domain yet, a trial address; the
profile (`evaluation` to try it, `small`, or `production`); and for each
database or cache whether the cloud should run it or one they run already
should be used.

What the profile means for needs: with `small` and `production`, each
database, cache and bucket the chart needs is the cloud's own managed
service. With `evaluation`, a cluster runs MySQL or Redis in a container
beside the application, and a container service gets the managed service at
its smallest size. A need written `existing: env:NAME` uses one the person
runs, and creates nothing.

Say plainly before you start: on a cluster, a stack has run on Google Cloud
(GKE, on 2026-12-04) and on local kind clusters, and nothing has run on AWS
or Azure. ECS on Fargate, Cloud Run and Container Apps are tested against
fakes of each cloud's tools and have not deployed a stack in a real cloud
account. `differently cloud apply --yes` and `differently apply` create
billable resources.

1. Check the tools and the sign-in:

   ```bash
   differently tools
   differently discover
   ```

   Check: `tools` prints `[ok  ]` for `helm` and for `tofu` or `terraform`.
   `discover` names the signed-in account and, for a stack with no cluster,
   says the cloud's container service can be used. For a missing tool,
   `differently tools install helm` shows the official install command;
   run it with `--yes` only after the person agrees. For a cloud CLI that
   is not signed in, ask the person to sign in themselves, for example with
   `aws sso login`, `gcloud auth login` or `az login`.

2. Check the chart. For an `oci://` chart, fetch it first:

   ```bash
   helm pull oci://registry.example.com/charts/notes --version 1.4.2 --untar --untardir charts
   differently chart check charts/notes
   ```

   Check: it exits 0, and under "Where it can run" the platform the person
   wants says `can run`. When an item is not met, the chart's author must
   change the chart ([the chart contract](../stacks/chart-contract.md)):
   report what `chart check` says, and do not edit the chart.

3. Write the setup file in a folder of its own, to keep in version control.
   With no cluster, it holds only the target and the stack:

   ```yaml
   version: 2
   installation: acme
   targets:
     prod:
       cloud: aws                 # aws, gcp or azure
       account: "123456789012"    # the AWS account, Google Cloud project or Azure subscription
       location: us-east-1
       # resourceGroup: acme-prod # required on Azure
   stacks:
     notes:
       release: oci://registry.example.com/charts/notes
       version: 1.4.2             # or a range such as ^1.4.0 (Task F)
       target: prod
       runsOn: ecs                # ecs on aws, cloud-run on gcp, container-apps on azure
       profile: small             # evaluation, small or production
       inputs:
         address: notes.acme.com  # or trial, on a cluster: see below
       # needs:
       #   database: {existing: env:NOTES_DATABASE_URL}
       # secrets:
       #   SMTP_PASSWORD: env:NOTES_SMTP_PASSWORD
   ```

   A chart in a private registry also needs the stack's `registry`, with
   its sign-in as references
   ([a private registry](../stacks/deploy.md#a-private-registry)).

   With no domain yet, a stack on a cluster may say `address: trial`: `diff`
   names it `<stack>.<ingress address>.sslip.io` from the cluster's ingress
   controller, every address and its certificate included, with no DNS
   ([a trial address](../stacks/deploy.md#a-trial-address-with-no-dns)).
   Tell the person it is for a trial only: sslip.io is a public DNS service
   run by a third party. ECS, Cloud Run and Container Apps refuse it.

   For a cluster Differently creates, start with
   `differently init DIR --no-discover --target prod=aws:123456789012:us-east-1`
   and add the `stacks` entry. Its file has `cluster` and
   `runtime.opensandbox`, which give the target a cluster, so leave both
   out for a stack with no cluster, and write `runsOn: cluster` for a stack
   that must run on the cluster. For a cluster that runs already, give the
   stack `context: KUBECTL_CONTEXT` instead of `target`. Left out, `runsOn`
   is chosen by rules and `diff` prints which one; GitHub Actions diffs pull
   requests only for stacks whose `runsOn` names a container service
   (Task H).

   Check: `differently open DIR` reports no problem.

4. Give the target what it needs (skip this for a stack with `context`):

   ```bash
   differently cloud diff
   ```

   Show the plan: a network, a NAT gateway and a state bucket, and a
   cluster only when something needs one. `differently cloud estimate`
   prices what the target gets at public reference rates and says whether
   it gets a cluster: a cluster's nodes, or without one the NAT gateway on
   AWS and the stack's services and load balancer. It leaves out the
   stack's managed needs, which the local console's **Costs** tab on a
   project prices. After a yes:

   ```bash
   differently cloud apply --yes
   ```

   Check: it ends without an error, and a second `differently cloud diff`
   says `Nothing to do.` for the target. When the target gets a cluster,
   `differently wait cluster prod` exits 0 once kubectl reaches it.

5. Deploy the stack:

   ```bash
   differently diff --stack notes
   ```

   Name the stack with `--stack` whenever the file has more than one: only
   that stack is read, and `apply --stack` changes only what was shown.
   Report the `runs on:` line and its rule, each need and how it is met,
   each `downtime:` line, and on a container service the health job and the
   rights its identity gets. After a yes:

   ```bash
   differently apply --stack notes
   ```

   Without a terminal, `apply` refuses a change that needs downtime unless
   it has `--accept-downtime`, and exits 3 having changed nothing: add the
   flag only when the person accepts that downtime. On ECS on Fargate, `apply` waits up to 40 minutes for ACM to
   issue the certificate, until its validation record exists: run it in the
   background or in a second terminal, and while it waits write the records
   (Task G, or by hand from the lines `apply` prints). Each record it waits
   for is printed before the wait.

   Check: `apply` ends with `Next for stack NAME:`, the stack's addresses
   with the first that answers marked `← open this`, and the chart's
   first-run steps ([after apply](../stacks/deploy.md#after-apply)). Give
   the person the URL and each step. A step that reads a Secret key, such
   as a first administrator's code, comes with the command that reads it:
   give the person that command to run themselves, and do not run it and
   paste the value into the conversation. `apply -o json` has the same by
   stack in `open`. Then these exit 0:

   ```bash
   differently wait healthy notes
   differently status
   ```

   `wait healthy` reads the services where they run, as `update` does after
   an update. `differently status -o json` has the addresses and steps in
   each stack's `open` field, with each address's `state` and `first`, and
   a `problem` when what is deployed differs from the setup file. `self-signed` means the cluster's
   issuer signs its own certificates: the address is the one to open, and
   the person's browser warns first. `untrusted` means the certificate may
   still be on its way: the address's `text` has the `kubectl … get
   certificate -o wide` command that shows why. `not-ready` means it
   answered 5xx; `no-answer` means nothing answered. On a container
   service, `status` reads what the health job writes every 15 minutes, so
   the first reading comes after its first run.

6. Point the address at it: the records `apply` prints, or a DNS entry
   ([Task G](#task-g-point-a-domain-at-a-stack)). On Container Apps, run
   `differently apply` again once the records exist, to add the host with
   its certificate. A trial address needs none of this.

   Check: `differently wait address notes.acme.com` exits 0 once the
   address answers over HTTPS with a valid certificate.

The same steps are in the local console: open a project, then
**Configuration**. After `apply`, show the person what runs with
`differently console show deployments PROJECT`. Details: [deploy with no
cluster](../stacks/without-a-cluster.md), [deploy an application from its
chart](../stacks/deploy.md), [where a stack runs](../stacks/platforms.md),
and [render](../stacks/render.md) for a folder of what `apply` would do.

### Task F: keep a stack up to date automatically

Ask first: which versions to accept (a range: the console writes `^` of the
installed version), when updates may start (days, start time, hours and
time zone), and, for a stack with no cluster, what will run the updater on a
schedule.

`updates.auto` needs a version range and a chart whose author publishes a
signed update feed. A stack that has `ci` cannot have it (Task H).

1. Edit the stack's entry:

   ```yaml
   stacks:
     notes:
       version: "^1.4.0"
       updates:
         auto: true
         window: {days: [sat, sun], start: "02:00", hours: 3, timeZone: Europe/Paris}
         # runner: external   # required for a stack with no cluster
   ```

   On a cluster, the updater runs there by default (`runner: cluster`). With
   no cluster, add `runner: external`: Differently runs no updater in the
   account, so a schedule of the person's own runs `differently update --due`
   with the same setup file and the same cloud access as `apply`
   ([on a machine of yours](../stacks/updates.md#on-a-machine-of-yours)).
   `differently setup ci github` does not write that schedule. The job
   needs the CLI, `helm`, `tofu` or `terraform`, the setup file, a sign-in
   to the target's cloud with the rights `apply` uses, and every `env:`
   value the stack references. `--due` does nothing outside the window, so
   running it every 15 minutes is fine. Building that job is the person's
   choice; help them write it for the scheduler they already run.

2. Review and apply:

   ```bash
   differently diff
   differently apply
   ```

   `diff` shows the stack's `deploys:` line and, on a cluster, the updater
   it installs (a CronJob, its service account and a Role in the stack's
   namespace), or the reason `auto` is refused. Apply after a yes.

3. Check:

   ```bash
   differently update --check -o json
   ```

   It says what the updater would do now, what the last update did and why
   it skips each newer version. Under `waiting` is each newer version that
   waits for a person: its `reason`, `why`, the steps in `do` and the
   `command` that takes it. `differently status -o json` reads the same from
   the stack's update record. To wait for the updater's next run inside the
   window instead of checking again and again, run
   `differently wait update notes --since 1m`. It exits 1 when that update
   failed or was rolled back, and `differently wait version notes 1.5.0`
   waits for one version.

What waits for a person: a version whose `stack.yaml` changed the settings
the stack's entry gives (`reason: settings`, with the setup file's change
in `edit`), a version that asks for something new (a need, an input or a
Secret key), a version that needs downtime, and a version that failed.
`differently update STACK` takes such a version once the file gives what it
asks for, `--accept-downtime` takes the downtime, and `--retry` tries a
failed version again. Downtime is the person's yes: `--accept-downtime
--in-window` records it for the updater to take inside the window, and
changes nothing now. A range without `auto` is also useful: a person runs
`differently update` when they want the newest version it allows.

A chart's author signs the feed with `differently feed keygen`, `add`,
`sign`, `verify` and `yank`
([what the chart's author ships](../stacks/updates.md#what-the-charts-author-ships)).
Details: [automatic updates](../stacks/updates.md).

### Task G: point a domain at a stack

Ask first: the zone and its DNS provider, and the hosts to point (the
stack's `inputs.address`, or `host` for one). Writing DNS records is
public: show the review and confirm before `apply`.

1. The person sets the provider's credentials in their own shell:

   | `provider` | In the entry | Credentials |
   |---|---|---|
   | `cloudflare` | `zoneId` | `CLOUDFLARE_API_TOKEN`, with Zone Read and DNS Read for diff, and DNS Edit for apply, on this zone only |
   | `vercel` | `teamId` | `VERCEL_TOKEN`, scoped to the team |
   | `route53` | `zoneId`, optional `profile` | The AWS CLI's sign-in: `route53:GetHostedZone` and `route53:ListResourceRecordSets`, and `route53:ChangeResourceRecordSets` for apply |
   | `google` | `project`, `managedZone` | The `gcloud` sign-in, which can read the managed zone and, for apply, change its record sets |
   | `azure` | `subscription`, `resourceGroup` | The `az` sign-in, which can list and write the zone's record sets |

2. Add the entry to the setup file. Cloudflare shows the zone ID on the
   zone's Overview page; Route 53 shows the hosted zone ID in its list of
   hosted zones.

   ```yaml
   dns:
     acme:
       provider: cloudflare
       zoneId: 023e105f4ecef8ad9ca31a8372d0c353
       zone: acme.com
       stack: notes
   ```

3. Read the records and the review value, then write them after a yes:

   ```bash
   differently cloud dns diff acme
   differently cloud dns apply acme --review VALUE
   ```

   Report each record: its owner, type, current and new value, and why it is
   needed. `diff` lists a record it cannot write yet, such as one for a load
   balancer `apply` has not made, under `not written`, with the reason.

   Check: `differently cloud dns diff acme` says `Every record matches`.
   Then `dig +short notes.acme.com` and `curl https://notes.acme.com/`
   once the certificate is issued.

The commands never delete a record. A record that exists with another
value changes only when the entry's `replace` lists that value: `diff`
prints the list to paste, and each value in it must be read first, since a
value nobody expected is a record someone else made. `differently status`
and the local console say whether each entry's records still match. The
GitHub Actions diff job reads only Route 53, Cloud DNS and Azure DNS zones
in the target's own account, project or resource group, never Cloudflare or
Vercel: never put a DNS token in a repository secret. No test has written to
a public zone yet. Details: [point a domain at an
application](dns.md).

### Task H: deploy stacks from GitHub Actions

Use it when the setup file is in a GitHub repository and the team wants
each pull request to show what would change and each merge to apply it.
Do not use it for a stack that should take new releases by itself (Task F),
for a setup file outside GitHub, or for a stack that runs on a kubectl
`context`, which a GitHub job does not have. GitHub Actions is the only CI
system.

Ask first: the repository (`OWNER/NAME`, read from git's `origin` by
default), the branch whose merges deploy (`main` by default), which stacks,
and who creates the cloud identities: the person, from the commands
printed, or this command with `--create` as the person is signed in.

What the person must provide:

- The setup file inside the repository, with every credential reference in
  a deployed stack written as `env:NAME`. `file:` and `secret:` references
  are refused, because a job has neither.
- In each target's cloud, rights to create two identities: an IAM OIDC
  provider and two roles on AWS, a workload identity pool, a provider and
  two service accounts on Google Cloud, or two user-assigned managed
  identities with federated credentials in the target's resource group on
  Azure. Then rights to grant each one what its job does.
- One repository secret for each `env:` reference, set with
  `gh secret set NAME --repo OWNER/NAME`, which asks for the value. On
  Google Cloud and Azure, repository variables too, printed as
  `gh variable set` commands.
- A ruleset or branch protection on the branch that requires a review:
  anyone who can push to it deploys.
- For a diff on each pull request, each stack's `runsOn` naming a container
  service (`ecs`, `cloud-run` or `container-apps`). A target with a stack
  that may run on its cluster, which includes one with `runsOn` left out,
  gets an apply job and no diff job.

Before the workflow's first apply, do Task E once from a terminal: the
workflow applies stacks, never targets, so `differently cloud apply --yes`
must have given each target its network and state bucket. Its plain
`differently apply` also makes the health job, which the workflow's
`apply --stack` leaves as it is, so `differently status` has something to
read.

1. From the repository:

   ```bash
   differently setup ci github
   ```

   Add `--stack NAME` (repeatable), `--branch NAME` or
   `--repository OWNER/NAME` when the defaults are wrong. It adds `ci` to
   each stack in the setup file, writes
   `.github/workflows/differently-stacks.yml`,
   `deploy/github-actions/sign-in/action.yml` and
   `deploy/github-actions/fetch-release.sh`, and prints for each target the
   commands that create the trust, the `gh variable set` and
   `gh secret set` commands, the rights to grant and which DNS entries the
   diff job reads.

   Check: `git status` shows those files, and the output names one diff
   identity and one apply identity for each target (only the apply identity
   for a target whose stacks may run on its cluster).

2. Create the trust: the person runs the printed commands, or, after their
   yes, `differently setup ci github --create` creates it with the cloud's
   CLI. It grants no rights, is not billed, and is safe to run again.

3. The person grants the rights the output lists, as narrowly as they
   know how. With nothing narrower:

   | Cloud | apply identity | diff identity |
   |---|---|---|
   | AWS | `AdministratorAccess`; on a cluster, an EKS access entry with `AmazonEKSClusterAdminPolicy` | `ReadOnlyAccess` |
   | Google Cloud | `roles/editor` and `roles/resourcemanager.projectIamAdmin` | `roles/viewer`, and `roles/storage.objectViewer` on the state bucket |
   | Azure | Contributor and Role Based Access Control Administrator on the resource group, Storage Blob Data Contributor on the state account; on a cluster, Azure Kubernetes Service RBAC Cluster Admin | Reader on the resource group, and Storage Blob Data Reader on the state account |

   The diff identity is never given a right to read a secret value or write
   the state. None of these rights has been checked against a real account
   yet.

4. The person sets the repository variables and secrets with the printed
   `gh` commands.

5. Commit the files and open a pull request, when the person says so.

   Check: the pull request gets a comment per target with the diff.

What runs when:

| Event | Job | Signs in as the identity that trusts | Runs |
|---|---|---|---|
| A pull request into the branch, not from a fork | diff, per target whose stacks all run on a container service | `repo:OWNER/NAME:pull_request` | `differently diff --stack NAME --no-state-lock`, and `cloud dns diff` for each DNS entry its identity can read. Posts one comment per target and edits it on each push. Writes nothing. |
| A push to the branch, such as a merge | apply, per target | `repo:OWNER/NAME:ref:refs/heads/BRANCH` | `differently cloud connect`, then `differently apply --stack NAME`. Never takes downtime, never writes DNS. |
| **Run workflow** on the branch, with **accept downtime** ticked | apply | the same | `differently apply --stack NAME --accept-downtime` |

What to review on each pull request's comment: the `runs on:` line, each
`downtime:` line (a merge applies nothing that needs downtime), versions and
images, new needs, the `deploys:` line, and the DNS entries' state. A line
saying a stack's secrets were not compared is expected: the diff identity
may not read them, and the apply job compares them. In a public repository
the comment is public.

Run `differently setup ci github` again after adding a stack or a target, or
renaming a credential. A stack the updater keeps is refused; `--move` takes
`updates.auto` out of the setup file and hands the stack to CI. The
workflow is checked with golden files and actionlint; it has not run on
GitHub or signed in to a real cloud account yet. Details: [deploy stacks
from GitHub Actions](../stacks/ci.md).

### Task I: take a stack or a target down

Use it to clean up a trial or a test install. Ask first: which stacks, and
whether the target's cluster and network go too. Everything here deletes
things that cannot be brought back: show each plan and wait for a clear yes
for it.

1. Read what removing each stack deletes, loses and keeps, with its review
   value:

   ```bash
   differently remove notes
   ```

   The `read:` lines say what was checked: the deployment, the namespace
   on a cluster, and the needs and updater identity states with how many
   resources each holds. A stack with nothing left says so, with no
   review value, and needs no registry sign-in. Report the snapshots it
   takes, each `~` line (what it changes first,
   such as a Cloud SQL instance set to keep its backups), each `data lost:`
   line, each `kept:` line (volumes billed until deleted, the namespace, a
   Cloud SQL final backup kept 30 days, an RDS final snapshot kept until
   deleted) and each `dns:` line. On Azure no snapshot outlives the
   server, so the plan says the database is lost: say so plainly before
   any yes. A line starting with `!` is a refusal: deletion protection on
   a managed need, as `small` and `production` set it. Lifting it is the
   person's decision: they set `deletionProtection: false` under
   `stacks.notes.needs.ROLE`, then `differently apply`, then the plan
   again. Keeping Cloud SQL's final backup is the default; ask before
   planning with `--no-final-backup`, which drops it. An error that says
   the kubectl context does not point at the target's cluster means
   another cluster answers to that name: run `differently cloud connect
   --target TARGET`, then plan again.

2. After a yes for that plan:

   ```bash
   differently remove notes --review VALUE
   ```

   A value from an older plan is refused: plan again. When a step fails it
   says what was done; the next plan lists only what is left. An error that
   names a `tofu ... state rm`, `force-unlock` or `state push` command
   gives it filled in: show it to the person and run it only on a yes,
   since it changes the state. Then take
   `stacks.notes` out of the setup file, or the next `apply` deploys it
   again, and delete the records each `dns:` line names with the DNS
   provider's own tools.

3. Once no stack is left on the target, read what destroying it deletes:

   ```bash
   differently cloud destroy aws
   ```

   It refuses while a stack is deployed there, and names it: go back to
   step 1. It also refuses a cluster it cannot read, or one whose kubectl
   context points at another cluster: run `differently cloud connect
   --target aws`, then plan again. On Google Cloud it refuses a file that
   differs from the state, since turning off the cluster's deletion
   protection would change more: report the lines it names; the person
   decides whether to put the file back or run `differently cloud apply`.
   Before the cluster it deletes its volumes' disks and its load
   balancers, listed as data lost; `--keep-state-bucket` keeps the state
   bucket. After a yes for the plan:

   ```bash
   differently cloud destroy aws --review VALUE
   ```

   It waits until the cluster and the network are gone, which can take
   many minutes: run it in the background. It prints its steps and what
   each took away, not the tool's plans; a step that fails prints what
   the tool said with the error, and `--verbose` prints it all. It takes
   the target's kubectl context out of the kubeconfig once the cluster is
   gone; the plan lists that step. Check: `differently cloud destroy aws`
   again says `Nothing to destroy`. A `kept:` line names what stays, such
   as the Azure resource group.

`-o json` prints each plan with `deletes`, `dataLost`, `kept`, `refused`
and `review`, and `read` and `changes` for `remove`, `notes` for `cloud destroy`. Neither command changes the setup file. Both are tested
against fakes only. Details: [remove a stack](../stacks/deploy.md#remove-a-stack)
and [destroy a target](infrastructure-file.md#destroy-a-target).

### Task J: change Differently itself

Read [`AGENTS.md`](../../AGENTS.md) in the repository. It says where to
branch, what to run before pushing, and where each part of the code lives.

## Facts for quick lookup

| Thing | Value |
|---|---|
| Install | `curl -fsSL https://different-ai.github.io/differently/install.sh \| sh` (macOS, Linux; amd64, arm64), or `brew install different-ai/tap/differently` |
| First three commands | the install command, `differently run -- echo hello`, `differently console` |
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
| Review, then change | `differently diff` and `apply` for the server and the stacks; `differently cloud diff` and `cloud apply --yes` for the targets; `differently cloud dns diff` and `cloud dns apply` for DNS |
| Rights each command needs | [What each command needs](permissions.md): on a cluster, `edit` in the stack's namespace for `diff`, `apply`, `update` and `status` (not `view`, which excludes the Secrets Helm keeps releases in), and `cluster-admin` once for the in-cluster updater and the ingress |
| Wait without a loop | `differently wait healthy`, `version`, `address`, `update` or `cluster`: exit 0 when it holds, 1 when it cannot, 2 at `--timeout` |
| Planned, not applied | `apply`, `update`, `cloud apply`, `cloud ingress`, `cloud opensandbox` and `setup install prepare` exit 3 when they need a yes (`--yes`, `--accept-downtime`) and changed nothing |
| One stack only | `differently diff --stack NAME` and `apply --stack NAME`: that stack's chart and needs, not every stack's |
| Read as data | `-o json`: `ok`, `exit`, `reasons` (`code`, `text`, `subject`) and `next` (commands) beside each command's own fields |
| Environment variables | `DIFFERENTLY_URL`, `DIFFERENTLY_API_KEY`, `DIFFERENTLY_PROJECT`, `DIFFERENTLY_SETUP_FILE` |
| Default sandbox size | profile `small`: 1 CPU, 1024 MiB memory, 5 GiB disk |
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
