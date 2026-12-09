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

The agent installs the CLI and server, then opens the management console on
your machine. You can explore the console before connecting an installation.
After finishing or skipping the tour, open **Create sandbox** under **Sandboxes** to choose a pool, review placement
and launch your first sandbox. Browse demos to see what that installation can run. You can also
inspect cloud resources, preview cluster Terraform and configure application
stacks. Discovery uses your existing cloud sign-ins and only reads.

Other things you can ask for the same way: "add Differently to this
project", "deploy Differently on this VM", or "explain what Differently
would change for us". Concerns such as snapshots across providers are
answered in [questions people ask](../faq.md).

You can ask the agent to handle setup and management entirely in the
terminal. For a visual walkthrough, ask it to open the local console with
`differently console`. It opens in a window of its own, or in your browser, and shows your sandboxes, execution pools and installation. The [quickstart](quickstart.md) covers the local example.

For help with a screen already open, give a WebMCP-capable browser agent access
to that tab and ask "What does this screen show?" On Summary or Usage it can
also explain the current readings. See [Browser assistance](../../console/README.md#browser-assistance).

## If you are an agent

Do the one task below that matches what you were asked. Run the commands as
written. Every step has a check. If a check fails, stop and report the
command and its output instead of guessing a fix.

Rules that always apply:

- Dev mode has no isolation. Never use it to run code the person does not
  trust.
- The dev token is for this machine only. Never send it to another host,
  commit it, or print it.
- Leave placement alone. Do not add external providers or change policies
  unless the person asked for exactly that.
- Ask the person only for the things listed under "Ask first" in a task.
- Explain the target and the result in plain language. Name the cloud and
  account or project, selected runtime and isolation, limits, current pool
  health, and any steps still pending. Report what the CLI actually verified.
- Complete the task in the terminal if the person prefers. Offer to open
  `differently console` on their own machine so they can see the same status
  and make future changes there. If the browser cannot open automatically,
  `differently console --no-open` starts the console and prints a local
  session link. Keep the command running. Show the link only in the
  operator's local terminal. It grants access to that session and works on
  the machine running the console. For a remote agent, tell the operator
  how to connect their own CLI and run the console on their machine.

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

2. On the person's machine, run the following command in a terminal session
   that will stay open. It picks a free loopback port and opens the onboarding tour
   in a window of its own, or in a browser tab when no Chromium-family browser
   is installed. It opens the tour even when the CLI already has a setup file.

   ```bash
   differently console --start --port 0
   ```

   If the installed version's `differently console --help` lacks `--start`,
   use `differently console --port 0`. When you control a local browser and the
   default opener is unavailable, add `--no-open` and load the exact session
   link printed by that running process in the local browser. Keep the token
   out of chat. Verify the console page loads before telling the person it is
   open. A session on a remote agent's machine cannot open the person's local
   browser.

3. For a first sandbox, open **Create sandbox** under **Sandboxes** and point out the
   selected pool and resource limits before launch. **Try a sandbox** under **Help**
   shows runnable examples for this installation. **This machine** under
   **Infrastructure** uses local CLI sessions for a read-only inventory. Open
   **Installation** under **Settings** for cluster Terraform or **Set up providers**
   for Helm configuration.
   Offer application stacks when the person wants to deploy a whole application.

#### Optional: run a first sandbox locally

Use these steps if the person asks to try a sandbox locally, or needs a
local server for Task B. Dev mode executes trusted commands directly on the
machine with no isolation.

From v0.1.0-rc.4, when no server is configured, `differently run` and
`differently console` start a local dev server themselves for as long as
they run. Skip step 1 unless something else (the SDKs in Task B, a `--keep`
sandbox) needs the server to stay up.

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

#### Optional: plan an application deployment

Ask which application or chart the person wants to run, and where: a
Kubernetes cluster they have, or their AWS, Google Cloud or Azure account
with no cluster, where the stack runs on ECS on Fargate, Cloud Run or
Container Apps ([deploy an application with no cluster](../stacks/without-a-cluster.md)).
For a concrete example on a cluster, the [OpenWork Den
walkthrough](openwork.md#deploy-den-with-the-product-cli) uses a web service,
an API, a MySQL database and a migration on an existing cluster. Say plainly
that the container services are tested against fakes of each cloud's tools
and have not run in a real cloud account, and that `differently cloud apply`
and `differently apply` create billable resources. Show the plan and confirm
first.

1. Use **Create or open a setup file** or `differently open PATH` for an
   existing installation. For a new file, use `differently init PATH
   --no-discover` to start offline, or offer read-only discovery to suggest
   targets from the person's cloud CLI sessions.
2. Under **Applications in this setup file** on that page, or on a project's
   **Configuration** tab, choose the chart, version and target. Review the services
   the chart declares and how their database, cache, storage and secrets
   will be supplied. In the terminal, `differently chart check PATH` checks
   a local chart, and says for each platform whether the chart can run
   there. The [application deployment guide](../stacks/deploy.md) shows the
   corresponding `stacks` entry.
3. Use **Review** or `differently diff` from the setup folder and report the
   target and proposed changes. Stop at the review for a planning request.
   Apply the reviewed changes only when the person asks to deploy.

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
git clone --depth 1 --branch v0.1.0-rc.7 https://github.com/different-ai/differently.git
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
python -m pip install "git+https://github.com/different-ai/differently.git@v0.1.0-rc.7#subdirectory=sdk/python"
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
The install wizard and provider, workspace storage and gateway setup commands are available in v0.1.0-rc.2.

On a build that includes the [install wizard](install-wizard.md), run
`differently setup install` to review inputs in the local browser. The same
guide covers review and export from the terminal.

If the cloud is not ready (the Kubernetes Engine API is off, AKS is not
registered, the GKE auth plugin is missing, kubectl has no context for a
cluster, there is no cluster at all, or the cluster has no OpenSandbox
server), do not send the person to the cloud console or a manual chart
install. The wizard offers each of these as a step, and
`differently setup install prepare --cloud gcp|azure --account ID` prints
the same steps as JSON from the terminal. Show the person the step and its
commands (run it without `--yes` to print them), and confirm before
`create-cluster`, which creates billable nodes, and before
`install-opensandbox`, which installs cluster-wide CRDs. Then run it with `--yes`.
See [Get a cloud ready from the wizard](install-wizard.md#get-a-cloud-ready-from-the-wizard).

On a build that has `differently cloud diff` (check its `--help`), when
the person wants the clusters kept in their repository, or the same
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
5. Offer to run `differently console` on the operator's machine at the end.
   Show the service health, pools and setup file review in the browser, or
   summarize the same information in chat if the person prefers the terminal.
   Label addresses by purpose when reporting them: Differently API, local
   console, and sandbox app. Keep session links and signed grants private.

### Task D: inspect or manage an existing installation

Start with `differently console -o json`, `differently capabilities`, and
`differently templates`. Report the installation identity, what is healthy,
and where the person's workload can run. Use `differently setup export`
to save the current placement settings and `differently diff -f FILE` to
review changes before applying them. Follow the [setup file guide](setup-file.md)
for fields the live API can manage and fields owned by deployment configuration.

For Daytona or Freestyle use `differently setup connect PROVIDER` on builds
that include the command. For
unattended setup, use `--non-interactive` with a stored secret reference,
server-side credential reference, or key supplied on standard input. For a
browser login the operator completes the provider's sign-in. Connecting a
pool leaves it disabled for placement. Review and explicitly enable any
[external overflow](hybrid-overflow.md) the operator requests.

For workspace recovery and storage usage, follow the
[workspace guide](workspaces.md) and [storage allocations guide](storage-allocations.md).
Use the installed CLI's help to check command availability. Offer to open the
local console so the operator can see the installation and results in their
browser.

### Task E: change Differently itself

Read [`AGENTS.md`](../../AGENTS.md) in the repository. It says where to
branch, what to run before pushing, and where each part of the code lives.

## Facts for quick lookup

| Thing | Value |
|---|---|
| Install | `curl -fsSL https://different-ai.github.io/differently/install.sh \| sh` (macOS, Linux; amd64, arm64) |
| Programs | `differently` (CLI) and `differently-server` |
| Local server | Started by `differently run` and `differently console` when no server is configured (v0.1.0-rc.4 and later), or `differently-server --dev`. The API is at `http://localhost:8080` |
| Health check | `GET /healthz` (no key needed) |
| Dev token | `~/.differently/dev/token`, an operator key, valid on this machine's server only |
| Dev organization and project | `org_default`, `prj_default` |
| Local console | `differently console` opens [its own window, or your browser](local-console.md). `differently console -o json` prints the installation summary in the terminal |
| Environment variables | `DIFFERENTLY_URL`, `DIFFERENTLY_API_KEY`, `DIFFERENTLY_PROJECT` |
| Default sandbox size | profile `small`: 1 CPU, 1024 MiB memory, 5 GiB disk |
| Default placement | private pools only (`external: never`) |
| What each pool can do | `differently capabilities` (features side by side) |
| What each pool boots for a template | `differently templates` |
| Give a baseline one name on a running server (operator key) | `differently admin template set NAME --image POOL=IMAGE` |
| Portability | native sandbox resume and snapshot restore stay on their pool. Portable workspaces can restore a configured directory on an eligible pool |
| State in dev mode | In memory, and gone when the server stops |
| License and telemetry | Apache-2.0, and no telemetry |
| Source | <https://github.com/different-ai/differently> |

If something on this page does not match what the software does, the
software is right. Report the difference to the person and, if they agree,
[open an issue](https://github.com/different-ai/differently/issues).
