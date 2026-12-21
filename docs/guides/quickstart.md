# Quickstart

Run your first sandbox and see where Differently placed it. The CLI works on
a fresh machine without a cloud account, cluster or database. The local
console shows the same installation in a window, when you want one. From
there, explore browser demos, execution pools and portable workspaces.

To open the setup interface with a coding agent, paste this prompt.

```text
Read https://different-ai.github.io/differently/agents.txt. Install Differently,
open the local console, and help me try my first sandbox. Then show me what
else I can do with it.
```

The same instructions are an [agent skill](agents.md#if-you-are-a-person)
your agent can keep, so it knows Differently in every session.

## 1. Install

```bash
curl -fsSL https://different-ai.github.io/differently/install.sh | sh
```

This puts two programs in `~/.local/bin`: `differently` (the CLI) and
`differently-server`. It works on macOS and Linux, and on Windows through
WSL. It checks the download against the release's checksums and does not use
`sudo`.
If the script says `~/.local/bin` is not on your `PATH`, run the `export`
line it prints.

Other ways to get them:

- **Homebrew.** `brew install different-ai/tap/differently` installs both programs.

- **By hand.** Download the archive for your machine from the
  [releases page](https://github.com/different-ai/differently/releases) and
  put its two programs anywhere on your `PATH`.
- **From source.** With Go 1.26 or newer, run
  `git clone https://github.com/different-ai/differently && cd differently && make build`.
  The programs are written to `./bin/`.
- **A specific version or directory.** Set `DIFFERENTLY_VERSION` or
  `DIFFERENTLY_INSTALL_DIR` before running the script.

## 2. Run something

```bash
differently run -- echo hello
```

That started a local server, created a sandbox, ran the command in it,
printed its output, deleted the sandbox and stopped the server. When no
server is configured and none is running on this machine, the CLI starts
`differently-server --dev` on `127.0.0.1:8080` for as long as the command
runs, and finds its token by itself. A URL or key from a flag, the
environment or `differently login` means you have a server of your own, and
nothing is started.

> **The local server is dev mode, with no isolation.** Sandboxes are
> directories on your machine and commands run as you. Use it to learn the
> API, never to run code you do not trust.

## 3. Keep a server running

```bash
differently-server --dev
```

The server stays up until you stop it with Ctrl-C, so run the commands that
follow in a second terminal. The CLI finds the server and its token by
itself, and `differently run` uses it instead of starting one. Other
terminals, the SDKs and `differently run --keep` need a server that stays
up. Set `DIFFERENTLY_NO_LOCAL_SERVER=1` to stop the CLI from starting
servers at all. The server also serves the installation summary at
<http://localhost:8080/dashboard/> after sign-in.

## See it in a window

```bash
differently console
```

Nothing above needs the console. It shows the same installation in a window
of its own, and it is how an agent shows you a screen. It uses the server
you started. With no server configured and none running, it starts one until
you stop the command with Ctrl-C. It uses the app mode of Chrome, Edge,
Brave or Chromium when one is installed, and a tab in your default browser
otherwise. `--window browser` asks for the tab, and `--no-open` prints the
link instead. See [how it opens, and its addresses](local-console.md). Dev
mode keeps its resources in memory.

On your first visit, finish the four-step tour or choose **Skip tour** to open
**Summary**. It lists the sandbox providers visible to your key. For your first
provider, select its card under **Cloud or cluster** or **Sandbox runtime** to open setup.
After deploying from provider setup, **Open provider summary** connects to the
deployed server. Choose **Create sandbox** under **Sandboxes** to select a pool and review placement.
Under **Help**, **Try a sandbox** shows runnable examples and **Replay tour**
returns to the first card. You can also run `differently console --start`.

Under **Infrastructure**, choose **Set up providers** to review and export Helm
configuration. Open a project and choose **Configuration** to configure its application, such as [OpenWork Den](openwork.md#deploy-den-with-the-product-cli). Under **Settings**,
choose **Installation** to open a setup file and preview cluster Terraform.
**This machine**, under **Infrastructure**, discovers targets through your existing CLI sign-ins.

## Practice the setup without a cloud

```bash
differently console --practice
```

Practice mode opens the same local console, with the same pages and the same
plan files, and answers every cloud CLI, `kubectl`, `helm` and the Terraform
tool from a simulation inside the command. It needs no cloud account, no
cluster and no server. A Differently server runs inside the command with one
pool of simulated capacity. A banner on every page says so, and each plan
card is marked **Practice**.

You can go from nothing to running. Sign in to a cloud from **Connections**,
save a plan and review its infrastructure. Choose **Apply in practice**, a
step a normal run leaves to your terminal. Then review and deploy the
services, watch the replicas become ready over a few seconds, and start a
sandbox.
**Practice options** in the banner makes things go wrong on purpose: cloud
CLIs that are not installed, expired sign-ins, a deployment the cluster
refuses, and replicas that never become ready. **Start over** there clears the
plans and what was deployed.

To see an application run with no cluster, start a project from **Notes
example**, which only a practice run offers. It is a small web app with a
MySQL database, from the example chart in Differently's repository. Practice
keeps that chart's check on record, so it can place the chart on a container
service and deploy it there through the same review and apply as a normal
run. The container service is ECS on AWS, Cloud Run on Google Cloud and
Container Apps on Azure. For a chart practice has no copy of, such as
OpenWork's, the place with no cluster stays off and the page says why.

Practice keeps its files apart. Plans, generated output, the CLI's settings
and the practice server's data are in `~/.differently/practice`. A normal run never
reads that folder, and practice mode never reads your real plans, your cloud
sign-ins or your kubeconfig. No real `gcloud`, `az`, `aws`, `kubectl`, `helm`,
`tofu` or `terraform` process starts.

What it cannot tell you:

- whether your real account has the permissions, quota or billing the plan
  needs, or what it will cost
- whether a chart meets the [chart contract](../stacks/chart-contract.md).
  The chart is not downloaded or rendered, so the six items read "not
  checked". The notes example is the one exception. Its check was made with
  the real Helm and is on record in the command
- whether your registry token, database or cache address works. Practice
  values stand in for them
- how long anything takes. A cluster appears in seconds
- what runs in a sandbox. A sandbox on simulated capacity runs no code
- whether a managed database or cache would come up as planned. Their
  review, apply and connection values are simulated, with made-up values
- a stack's health on a container service. Practice makes no health job, and
  the Health tab says so
- anything about DNS, connecting a provider as a pool, or the install
  wizard's own deploy step. These are not simulated, and the console says so
  instead of running the real step

## Launch a sandbox interactively

With the v0.1.0-rc.2 CLI and server, run `differently sandbox launch` in a
terminal, or run `differently console` and select **Create sandbox** under **Sandboxes**.

1. Pick a project and an execution pool. Each pool shows its adapter, trust,
   region when reported, and health. Azure and GCP appear here through pools
   already registered with this server. A cloud account visible under **Cloud
   resources** still needs an execution pool.
2. Choose a resource profile, a template offered on that pool and a lifetime.
   On a pool advertising `ports.expose`, you can also enter an application
   port and enable a desktop. The template must start the application or
   desktop service. For **Browser VNC viewer**, enter the web port and the
   relative path served by the image. For **VNC over WebSocket**, enter the
   bridge port and path expected by your VNC client.
3. Review the resolved resources, ports and placement result. Confirm to start
   one sandbox on the selected pool. If the server expects it to queue, the
   wizard shows why.
4. Once it runs, open the application or desktop link, or copy the agent
   prompt. The prompt contains the sandbox ID and CLI commands. The agent
   needs a configured CLI connection with permission to inspect and execute
   in the sandbox. Use `differently sandbox delete ID` to end the trial early.

The repository's `test/e2e/desktop` image serves a noVNC viewer at
`viewer.html` on port `6080` and a WebSocket bridge at `websockify` on the
same port. It is a passwordless test desktop for private, controlled ingress.
For a shared deployment, use a template and gateway that authenticate desktop
users. Dev mode's local pool supports the terminal and agent handoff steps.
Run `differently capabilities` to find a pool with ingress.

To use a deployed sandbox platform from your own app, follow the
[project client guide](project-client.md) for scoped credentials, placement
and the two-cloud web sample.

For a directory that needs to survive replacement or a move between pools,
follow the [portable workspace guide](workspaces.md).

## Keep your setup in a file

When you move past a trial, `differently init ~/code/my-infra` writes one
[setup file](installation.md), `differently.yaml`. It holds the clusters and
the server setup, in one file or split into a folder, with credential
references only, so it is safe to commit. `differently open PATH` picks up an existing one, and `differently
console` offers both under **Installation**.

## A longer tour

A sandbox you keep, with files, a fork and the placement decision:

```bash
differently doctor                                   # server, key, pools, and the tools beside the CLI
differently capabilities                             # what each pool can do, side by side
differently sandbox create --wait                    # prints the sandbox ID
ID=<the ID it printed>
differently sandbox exec $ID -- 'echo "hello from $(uname -sm)"'
echo "a note" > note.txt
differently sandbox files put $ID note.txt /work/note.txt
differently sandbox files cat $ID /work/note.txt
differently sandbox fork $ID                         # a copy, with its own ID
differently sandbox placement $ID                    # where it runs and why
differently sandbox list
differently sandbox delete $ID
differently admin verify-audit                       # the audit chain is intact
```

Ask for something no pool provides and you get a precise error instead of a
sandbox that never starts:

```bash
differently sandbox create --capability gpu
# error [unsupported_capability]: no permitted pool supports the requested capabilities
```

`differently sandbox snapshot $ID` prints a snapshot ID, and
`differently run --from-snapshot <snp-id> -- <command>` starts from it.
Snapshots stay on the pool that took them, and each provider boots its own
images. [One baseline on every provider](baselines.md) explains how one name
covers them all.

Every command is in the [CLI reference](https://different-ai.github.io/differently/docs/reference/cli/).

## Watch placement with pretend providers

```bash
differently-server --demo
```

This starts a separate installation with six mock providers, two private
and four external, each with a region, list prices, illustrative
certifications and a monthly budget, and sends them generated traffic. The
scheduler, policies, budgets, API and audit log are the real ones. Only the
sandboxes are simulated, and no real provider is called.

It prints where to look. The presenter page at `/demo/` switches between
situations: a normal day, a quarter-end peak, a regulated workload, EU data
residency and a vendor incident, each with what to point out. The console's
Live routing page shows where every sandbox goes and why. The demo uses
port 8080 like dev mode, so stop the dev server first or pass `--listen`.

## From your code

Against the local server the SDKs need no key and no project. On this
machine they read the dev server's token and use `prj_default`, like the
CLI.

```ts
import { Differently } from "@differently/sdk";

const differently = new Differently();
const sandbox = await differently.sandboxes.create();
for await (const ev of sandbox.execStream("uname -sm")) {
  if (ev.type === "stdout") process.stdout.write(ev.data);
}
await sandbox.delete();
```

```python
from differently import Differently

with Differently().sandboxes.create() as sandbox:
    print(sandbox.exec("uname -sm").stdout)
```

The SDKs are not on npm or PyPI yet. Each page says how to install it from
the repository: [TypeScript](../../sdk/typescript/README.md),
[Python](../../sdk/python/README.md), [Go](../../pkg/client/client.go). Any
other language can use the [HTTP API](../../api/openapi.yaml) directly. A
running server serves the contract at `/openapi.yaml`.

Against any other server, set `DIFFERENTLY_URL` and `DIFFERENTLY_API_KEY`,
and `DIFFERENTLY_PROJECT` when the key is not limited to one project. For
the CLI you can run `differently login` once instead.

## Next: a real backend

Dev mode proves the API. To run code in real isolation, Differently needs a
sandbox runtime to place work on. It does not run sandboxes itself. By
default it uses an
[OpenSandbox](https://github.com/opensandbox-group/OpenSandbox) server that
you install with its own chart or manifests.

| You have | Follow | What you get |
|---|---|---|
| A Docker host | [One Docker host](../deploy/docker.md). Download one file and run `docker compose up -d --wait` | Differently and OpenSandbox from published images, with no database to run. Sandboxes are containers |
| One Linux VM | [One Linux VM on any cloud](../deploy/single-vm.md) | k3s, OpenSandbox and Differently from release artifacts |
| A Kubernetes cluster | [Kubernetes](../deploy/kubernetes.md) | The Helm chart next to an OpenSandbox server |

On Kubernetes the install is, in short:

```bash
kubectl create namespace differently
kubectl -n differently create secret generic opensandbox-api-key \
  --from-literal=api-key='<the OpenSandbox server api_key>'
helm install differently deploy/helm/differently -n differently \
  --set opensandbox.apiURL=http://opensandbox-server.opensandbox-system.svc/v1 \
  --set opensandbox.existingSecret=opensandbox-api-key
kubectl -n differently get secret differently-tokens -o jsonpath='{.data.bootstrap-token}' | base64 -d
```

The chart registers the server as a pool named `opensandbox` with
`trust: private`. Then create a tenant and a scoped key as described in
[organization onboarding](organization-onboarding.md). Pool options and what
OpenSandbox supports are in [OpenSandbox pools](opensandbox-pools.md), and
the [deployment overview](../deploy/README.md) says which paths have been
tested.

## Next: your own application

Differently also deploys an application from its Helm chart into your own
AWS, Google Cloud or Azure account, with the database, cache or bucket it
needs. The application runs on a Kubernetes cluster
([deploy an application](../stacks/deploy.md)) or, with no cluster, on ECS on
Fargate, Cloud Run or Container Apps
([deploy an application with no cluster](../stacks/without-a-cluster.md)).

Once it runs:

- **New releases by themselves.** A version range and `updates.auto`
  install the chart author's signed releases inside a window
  ([automatic updates](../stacks/updates.md)).
- **Your own domain.** A DNS entry that names the stack writes its records
  at Cloudflare, Vercel, Route 53, Cloud DNS or Azure DNS after you review
  them ([point a domain at an application](dns.md)).
- **From pull requests.** `differently setup ci github` writes a GitHub
  Actions workflow that posts `differently diff` on each pull request and
  runs `differently apply` on each merge, with no cloud key stored
  ([deploy stacks from GitHub Actions](../stacks/ci.md)).

A stack takes new releases by itself or from merges, not both.
