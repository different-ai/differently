# OpenWork on Differently

OpenWork's sandbox jobs are written against one provider contract,
[`@openwork/sandbox`](https://github.com/different-ai/openwork/tree/dev/packages/sandbox).
The Differently provider (`@openwork/sandbox-differently`) implements that
contract against this API. OpenWork then holds a single Differently key.
Differently holds the OpenSandbox, Daytona and Freestyle credentials, and
decides by policy where each computer runs.

Status: **run end to end on 2026-10-29.** OpenWork's headless runner, run
locally, drove Workbot computers through an install on Azure VMs
([azure-vms.md](../deploy/azure-vms.md)): a model turn used the computer on a
Fast Sandbox microVM, Workbot opened a page in the desktop's browser, the
viewer streamed it, and OpenWork's `proof:live` passed through the gateway,
pause and resume included. The runner fell back to its own provider when the
gateway could not start a computer.

## Deploy Den with the product CLI

The [OpenWork 0.18.75 walkthrough](../../examples/stacks/openwork/install/local/README.md) installs the published Den Web and Den API with `differently diff` and `differently apply`, runs the MySQL migration, and opens first-administrator setup on loopback. This path supports an existing Kubernetes context, including EKS. The acceptance run used kind and verified local administrator sign-in. EKS was not exercised.

The 0.18.75 chart predates the Workbot runner settings described below. The application-side sandbox acceptance used OpenWork's provider package and a real Differently/OpenSandbox pool. For a Workbot conversation, use a runner and chart build with the organization feature and Differently settings.

## Self-host OpenWork Den from the install wizard

After Differently deploys to a Google Cloud or Azure Kubernetes cluster, open
**Ways to use Differently → Use it in OpenWork → Deploy OpenWork**. The wizard
installs the official OpenWork Helm release in a separate namespace on that
cluster. The chosen chart pins the image versions. Use the optional image
override for a matching OpenWork build. Choose a release that supports
[first-administrator setup](https://github.com/different-ai/openwork/blob/dev/packages/docs/self-host/deploy-to-your-cloud/first-administrator.mdx).

Use the [OpenWork self-hosting guide](https://github.com/different-ai/openwork/blob/dev/packages/docs/start-here/self-host.mdx)
to prepare MySQL and the credentials Secret. Sign Helm in to the chart registry. If the nodes need registry credentials for the private images, enter the name of an existing image pull Secret in the OpenWork namespace under **Kubernetes prerequisites and settings**. **Deploy OpenWork** is opt-in.
By default the chart creates internal services and the CLI forwards Den Web
and Den API to `127.0.0.1`. Keep the wizard open and follow the local
**Open administrator setup** link. Use the nominated email and the one-time
code from the credentials Secret to create the administrator, then use
OpenWork's normal sign-in.

**Publish OpenWork with public ingress** is a separate choice in the deploy
form. Supply distinct Web and API hostnames, a public ingress class and a
Kubernetes TLS Secret covering both hostnames. The public deployment checks
HTTPS before providing the setup and team install links.

This installs Den Web and Den API. To route Workbot computers through Differently,
connect a compatible OpenWork runner separately using the steps below.

## What OpenWork needs, and where Differently provides it

| OpenWork contract | Differently | Notes |
|---|---|---|
| `idempotencyKey` names one live instance | `Idempotency-Key` header, plus the label `openwork.sandbox.key` | A key whose sandbox has ended creates a new one. A replay of a live key is reported to OpenWork as `conflict`. |
| `labels`, `find`, `list` | `labels`; `GET /v1/sandboxes?label=k=v` | |
| `image` | a [template](#templates-route-one-image-name-to-every-provider), or a snapshot ID to boot from | |
| `resources` | `resources` (`cpu`, `memoryMiB`, `diskGiB`) | |
| create-time `env` | `env` | |
| `lifecycle.autoDeleteMinutes` | `ttlSeconds`, extended each time the computer resumes | `PATCH ttlSeconds` also moves OpenSandbox's own expiry. |
| `lifecycle.autoStopMinutes`, `autoPauseMinutes` | not provided | Workbot pauses idle computers itself. |
| `run` (exact stdout, stderr, exit code) | `POST /v1/sandboxes/{id}/exec` | Exact on OpenSandbox with execd release-1.2.0 and `lineEndings: kept`. |
| `files` read, write, stat | `files/content` GET and PUT; directory listing | The adapter derives `stat` from the parent listing and applies `mode` with `chmod`. |
| `pause`, `start` | `/pause`, `/resume` (or `/stop`, `/start`) | |
| `snapshots` | `POST /v1/sandboxes/{id}/snapshots`, `DELETE /v1/snapshots/{id}` | A snapshot boots only on the pool that took it. |
| `endpoint(port)` | `POST /v1/sandboxes/{id}/ports` | Depends on the backend (see the [backend matrix](../feature-parity.md#3-backend-capability-matrix)). |
| storage volumes, detached exec | **not yet** | OpenWork Cloud workers (Den) need both, so they stay on their Daytona provider. Workbot computers do not. |

Errors map onto OpenWork's taxonomy by code, never by message:

| Differently code | OpenWork code |
|---|---|
| `not_found` | `not_found` |
| `conflict` | `conflict` |
| `invalid_state`, `unsupported_operation`, `unsupported_capability`, `invalid_request` | `invalid_state` (not retried) |
| `quota_exceeded`, `no_eligible_pool` | `capacity` |
| `rate_limited` | `rate_limited` |
| `unauthenticated`, `permission_denied`, `suspended` | `auth` |
| `provider_unavailable`, HTTP 5xx | `transient` |

## 1. Deploy Differently with the pools OpenWork may use

Follow [deploy/kubernetes.md](../deploy/kubernetes.md). For OpenWork:

- **OpenSandbox (private).** Run its server with `execd_image =
  "opensandbox/execd:release-1.2.0"` or later, and set
  `opensandbox.lineEndings: kept` in the chart. With execd 1.1, the output
  of commands that end without a newline gains one, and OpenWork's exact
  `run` contract fails.
- **Daytona or Freestyle (external, optional).** Enable
  `providers.daytona` or `providers.freestyle` with `existingSecret`, or add
  them at runtime with their key stored in Differently
  ([keys and providers](keys-and-providers.md)). Their
  API keys live in Kubernetes Secrets that only the Differently server reads,
  and never reach OpenWork. See [hybrid-overflow.md](hybrid-overflow.md).
- **Policy.** Registering a provider authorizes nothing. To route work there,
  set `config.policy.external` to `overflow` (only when private pools are
  full) or `allowed`, and list the pools in `config.policy.externalPools`.
  A narrower org or project policy can only tighten this.

### On OpenSandbox's Kubernetes runtime (AKS, k3s)

Observed on a single-node k3s install on Azure (OpenSandbox server,
controller and execd release-1.2.0, BatchSandbox): the end-to-end suite
passes 8 of 8 with pause and snapshots left out. What that means for
OpenWork computers:

- **Exact output.** Its Kubernetes runtime already uses `execd`
  release-1.2.0, so set `opensandbox.lineEndings: kept`.
- **Pause and snapshots need a registry.** On this runtime, OpenSandbox
  pauses by committing the sandbox's filesystem to an OCI image and resumes
  by re-creating it from that image (`controller.snapshot.registry` plus
  push and pull secrets). That is slower than Docker's memory freeze, and
  processes don't survive it. Without a registry, leave
  `lifecycle.pause-resume` and `snapshots.disk` out of `opensandbox.features`.
  Workbot then can't pause idle computers: the pause fails quietly and the
  computer runs until its TTL.
- **Port URLs need OpenSandbox's ingress gateway** (`server.gateway.enabled`),
  so a desktop viewer needs it, or a Daytona or Freestyle pool.
- **First image pull.** Pulling a new image can take longer than
  OpenSandbox's 60-second pod-ready timeout. OpenSandbox then deletes the
  sandbox and answers the create with a 504. Pre-pull large images, such as
  Workbot's computer image, on the nodes, or raise that timeout
  ([OpenSandbox pools](opensandbox-pools.md)).

## Templates: route one image name to every provider

Workbot boots a prepared image, and each provider names its own copy
differently (the runner's `HEADLESS_DIFFERENTLY_TEMPLATE` names the template). A Differently template maps one
name to each pool's image, so the same computer can be placed on any of them:

```yaml
config:
  templates:
    - name: workbot-computer
      description: Workbot's Linux computer
      pools: [opensandbox-microvm, freestyle]
      images:                                  # keyed by pool name
        opensandbox-microvm: tpl-...           # a Fast Sandbox template ID (the pool's templateId)
        freestyle: workbot-desktop-freestyle-0123456789abcdef  # the Freestyle snapshot's slug
        # opensandbox: <registry>/workbot-computer:<tag>     # an image, on the container runtimes
        # daytona: <snapshot name>
```

A template with `images` runs only on the pools it lists, and placement
explanations say so. A template name with no configured entry is passed to
the backend unchanged, as before. Freestyle's VM create takes the snapshot's
slug (the name OpenWork's snapshot builder prints), not its `sh-...` id.
Workbot's desktop needs Daytona's `linux-vm` class, so leave Daytona out of
the template where the account has none.

## 2. Give OpenWork a project and a key

```bash
differently admin org create openwork --default-project workbot
differently key create workbot-runner --org <org-id> --key-project <project-id>
```

The key holds the default `sandboxes:read`, `sandboxes:write` and
`sandboxes:exec` scopes and works only in that project. Set project quotas
(`maxActiveSandboxes`, CPU, memory) to cap what the runner can hold.

To replace the runner's key without downtime, rotate it with a grace period
(`differently key rotate <key-id> --grace 1h`), set the new token as the
runner's `HEADLESS_DIFFERENTLY_API_KEY`, and let the old key lapse
([rotating API keys](keys-and-providers.md#rotate-differently-api-keys-without-downtime)).
Provider keys can be stored in Differently, and which provider new computers
use can be switched there (`differently admin pool use NAME`), with no change
to OpenWork ([keys and providers](keys-and-providers.md)).

## 3. Turn it on in OpenWork

The runner is told where Differently is and which project and template to
ask under. These are the variables it reads at OpenWork commit `cf47f55`
(`ee/apps/headless-runner/src/config.ts`); its own provider setting
(`HEADLESS_COMPUTER`) stays as it is for the organizations that do not use
Differently.

```bash
HEADLESS_DIFFERENTLY_URL=https://differently.example.com   # HTTPS only
HEADLESS_DIFFERENTLY_API_KEY=<the project key>
HEADLESS_DIFFERENTLY_PROJECT_ID=<the Differently project's ID, prj_...>
HEADLESS_DIFFERENTLY_ORGANIZATION_ID=<the OpenWork organization's ID, org_...>
HEADLESS_DIFFERENTLY_TEMPLATE=workbot-computer             # the Differently template
```

`HEADLESS_DIFFERENTLY_ORGANIZATION_ID` is OpenWork's organization, the one
whose Workbot uses these computers, not Differently's. All five must be set
together, with the runner's `HEADLESS_DEN_API_URL` and
`HEADLESS_DEN_CALLBACK_TOKEN`. Optional: `HEADLESS_DIFFERENTLY_PORT_MODE`
(`native` or `gateway`), `HEADLESS_DIFFERENTLY_CONTRACT_COMMIT`, and
`HEADLESS_DIFFERENTLY_SEED_NAME` with `HEADLESS_DIFFERENTLY_SEED_VERSION`.
In OpenWork's Helm chart they are the values under
`headlessRunner.differently`, and the key is read from the Secret named in
`headlessRunner.differently.apiKeySecret`.

Then turn on the `workbotDifferently` feature for the organizations that
should use it (`config.features.workbotDifferently` in the chart, or the
organization's override in Den Admin); every other organization keeps the
runner's own provider.

When Differently deploys OpenWork itself, none of this is typed by hand:
the `computers` part of [the OpenWork stack](../../examples/stacks/openwork/README.md)
has a `sandboxes` need, and `differently apply` makes the project's key and
writes it into that Secret
([sandboxes for the application](../stacks/deploy.md#sandboxes-for-the-application)).

How Workbot behaves when Differently is unreachable or refuses, below, was
written from OpenWork's
[pull request #6649](https://github.com/different-ai/openwork/pull/6649),
which named these settings `SANDBOX_GATEWAY_*`. It has not been checked
again against `cf47f55`.

- **Health decides, per new computer.** A flagged conversation's computer
  goes through Differently when `GET /v1/capabilities` answers with an
  enabled, healthy pool (checked at most every 30 s). If Differently is
  unreachable, times out, answers 5xx or cannot start the sandbox, the
  computer is made on the runner's own provider instead.
- **Refusals are not routed around.** `quota_exceeded`, `no_eligible_pool`,
  permission and invalid or unsupported requests fail the call, so the
  policies in this project still hold.
- **Computers stay where they were made.** One made through Differently
  errors while Differently is down; one made on the fallback is kept until it
  is gone, and the next computer goes through Differently again. The runner
  records which side made each computer.
- **Size and pause.** Computers ask for their own size, so the project's
  quotas must allow it. The runner pauses idle computers only when every
  pool its key may use can pause (or every one can stop), which it reads
  from `GET /v1/capabilities`. That answer lists only the pools the key's
  placement policies allow, so give OpenWork's organization a policy that
  allows just the pools Workbot uses, each with pause and snapshots (on the
  Kubernetes runtime, a snapshot registry):

  ```bash
  echo '{"allowedPools":["opensandbox-microvm","freestyle"]}' > workbot.json
  differently admin policy org:<org-id> workbot.json
  ```

## Watch OpenWork's services from Differently

Differently can also show whether the OpenWork services around it are up:
Den, the Gateway, Workbot and the runner, beside the pools their sandboxes
run on. Register them as a *stack*, with each service's base URL as the
Differently server reaches it:

```bash
curl -X PUT "$DIFFERENTLY_URL/v1/admin/stacks/production" \
  -H "Authorization: Bearer $DIFFERENTLY_OPERATOR_KEY" -H 'Content-Type: application/json' -d '{
  "kind": "openwork",
  "components": [
    {"role": "den-api", "url": "http://den-api.openwork:8788"},
    {"role": "den-web", "url": "http://den-web.openwork:3005"},
    {"role": "gateway", "url": "http://gateway.openwork:8791"},
    {"role": "workbot", "url": "http://workbot.openwork:3020"},
    {"role": "headless-runner", "url": "http://headless-runner.openwork:8795", "optional": true}
  ]}'
```

In an `openwork` stack the role fills in the routes to probe:

| Role | Health | Readiness |
|---|---|---|
| `den-api` | `/health` | `/ready` |
| `den-web` | `/api/health` | `/api/ready` |
| `gateway` | `/health` | `/ready` |
| `den-gateway` | `/__gw/health` | `/__gw/ready` |
| `workbot` | `/healthz` | none |
| `headless-runner` | `/health` | none |

Any other service is a component with its own `healthPath` (default
`/health`) and, if it has one, `readyPath`. A route that needs a token takes a
`credentialRef` (`env:`, `file:` or `secret:`), sent as a bearer token.

Every replica probes each component about every 10 seconds: the health route,
then the readiness route. A component is `healthy`, `degraded` (up, but not
ready), `unavailable` or `unknown` (not probed yet), with the version its
health route reports. The stack's health is the worst of its components that
are not `optional`. `GET /v1/admin/stacks` returns it all,
`POST /v1/admin/stacks/{name}/check` probes at once, and the console's
**Applications** page shows it beside the pools. A status that holds for two probes
is written to the audit log as `stack.health`, and
`differently_stack_component_up{stack,component}` is 1 on `/metrics` while a
component is healthy, for alerts.

Stack monitoring reads these routes without changing the OpenWork installation.
A stack's health never changes where sandboxes are placed. The
routes above were read from OpenWork's source on 17 November 2026; the probes
are covered by tests against stand-in servers and have not yet been run
against a live OpenWork installation.

## Limits to know

- **Idle deletion** is built from TTL extensions: a computer expires
  `HEADLESS_COMPUTER_KEEP_DAYS` after it was last resumed, not after its last
  command. Differently has no idle-based lifecycle of its own yet.
- **Backstops.** A TTL change moves the Daytona and Freestyle deletion deadlines.
  Both receive a five-minute grace period so Differently can record expiry first.
- **Desktop viewers** need a pool whose backend exposes ports without the
  backend's API key: Freestyle (public TLS host), Daytona (signed preview
  URL), or OpenSandbox behind its ingress gateway (signed URLs on the
  Kubernetes runtime, route scopes on Fast Sandbox). OpenSandbox's proxied
  endpoints are not handed out.
- **OpenSandbox's maximum timeout.** The adapter sends a computer's TTL as
  OpenSandbox's own expiry, and the runner keeps computers
  `HEADLESS_COMPUTER_KEEP_DAYS` (14 by default). Set the OpenSandbox servers'
  `max_sandbox_timeout_seconds` above that, or every create is refused and
  the runner falls back to its own provider.
- **Fast Sandbox pause takes minutes** (a full checkpoint: about three for a
  4 GiB desktop, more once a burstable disk runs out of credits; see
  [shortening pauses](opensandbox-pools.md#shortening-pauses)). Differently
  finishes it even when the runner stops waiting; OpenWork's runner gives
  pauses five minutes.
- **Den's Cloud workers** need detached processes and persistent volumes;
  both are in the [backlog](../backlog.md) and Den stays on Daytona until
  then.
