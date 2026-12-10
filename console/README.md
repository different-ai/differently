# Differently console

A small admin app for Differently: sandboxes, snapshots, API keys, providers,
secrets, policies, stacks, live routing, usage, the audit log and the trust report. It is an Astro
site that talks only to Differently's public API. Every rule and every piece
of state stays in the control plane, so the console can run anywhere, run
several times, or be thrown away and rebuilt.

The server also ships a built-in dashboard at `/dashboard/`. Use the console
when you want the admin UI hosted somewhere else, or want to change it.

## Two ways to run it

| | Static (default) | Server |
|---|---|---|
| Build | `npm run build` gives plain files in `dist/` | `npm run build:server`, then `npm start` |
| Host | Any static host: Cloudflare Pages, GitHub Pages, S3, nginx, or your laptop | Any host with Node 22.13 or later |
| Sign-in | None; you paste a Differently API key | Better Auth: email and password, optionally GitHub |
| Where the API key lives | In the browser tab (`sessionStorage`, or `localStorage` if you tick "Remember") | On the console server; browsers never see it |
| Server-side setting | `cors.allowedOrigins` when the console is on another origin | None; the console server calls Differently |

Both modes build the same pages. Server mode adds two routes: `/api/auth/*`
for Better Auth, and `/api/*`, which forwards `/version`, `GET /readyz` and `/v1/*` to
Differently with the server's key after checking the session.

## Static

```bash
npm ci
npm run build                 # PUBLIC_DIFFERENTLY_URL=https://… presets the server URL
```

Upload `dist/` to any static host. To serve it under a path, build with
`CONSOLE_BASE=/console/`. Open it, enter the Differently URL and a key, and the
console checks both with `GET /v1/me`.

If the console is not on the same origin as Differently, allow its origin on
the server:

```yaml
# Differently config file, or config.cors in the Helm values
cors:
  allowedOrigins: ["https://console.example.com"]
```

Origins must be exact (`scheme://host[:port]`, no wildcard and no path). CORS
covers `/v1/*`, `/version` and `/openapi.yaml`. The summary shows state-store
readiness on same-origin and server-mode connections. Use `differently console`
to read it from a static console deployment on a separate origin.

Any script on the page can read the key, so give the console its own origin,
add no third-party scripts, and set a Content-Security-Policy on the host if
it lets you.

## Server

On Kubernetes the Helm chart runs this for you: set `console.enabled`,
`console.url` and `console.allowedEmails`
([guide](../docs/deploy/kubernetes.md#the-console-with-sign-in)). The image is
built by [`build/console.Dockerfile`](../build/console.Dockerfile). To run it
yourself:

```bash
npm ci
npm run build:server
CONSOLE_MODE=server \
DIFFERENTLY_URL=https://differently.internal:8080 \
DIFFERENTLY_API_KEY=dly_… \
BETTER_AUTH_SECRET="$(openssl rand -base64 32)" \
BETTER_AUTH_URL=https://console.example.com \
CONSOLE_ALLOWED_EMAILS=you@example.com,teammate@example.com \
npm start
```

It listens on `HOST` and `PORT` (default `localhost:4321`) and also reads a
`.env` file in this folder ([`.env.example`](.env.example) lists everything).

| Variable | Meaning |
|---|---|
| `DIFFERENTLY_URL` | Where the console server reaches Differently. It can be a private address. |
| `DIFFERENTLY_API_KEY` | The key used for everyone who signs in. An operator key shows every page; a project key limits the console to that project, and admin pages say so. |
| `BETTER_AUTH_SECRET`, `BETTER_AUTH_URL` | Better Auth's signing secret and the console's public URL. |
| `CONSOLE_ALLOWED_EMAILS` | Comma-separated emails allowed to create an account. Empty means nobody can sign up. |
| `CONSOLE_DB_PATH` | The SQLite file for users and sessions (default `./console.db`, through Node's built-in `node:sqlite`). |
| `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET` | Optional GitHub sign-in. The allowlist still applies. |

Keep `console.db` on a persistent volume and keep the secret stable, or every
session ends on restart.

### Changing the sign-in

All of it is in [`src/server/auth.ts`](src/server/auth.ts); the proxy only
asks Better Auth for a session. Change that file to fit your installation:
add a social or SSO provider, require two-factor authentication with a Better
Auth plugin, move users to Postgres with a Better Auth database adapter, or
replace the email allowlist with your own rule. See the
[Better Auth documentation](https://www.better-auth.com/docs) for the options.

## Browser assistance

Open the screen you want help with and give your browser agent access to that tab.
For example, on **Usage**, select **Last 7 days** and **Project**, then ask
“How much runtime is recorded for the projects in this report?” An agent with WebMCP support can
discover these read-only tools in the local console, built-in dashboard and hosted console.

| Tool | What the agent can read |
| --- | --- |
| `differently_current_view` | The current screen and its navigation, including the step on local setup, launch and demo pages. |
| `differently_status` | The latest Summary reading, including service readiness, visible pools, placement, occupied slots and running sandboxes. Use **Refresh** for a new reading. |
| `differently_usage` | The Usage screen’s selected period and grouping, total resource-hours and estimated cost, and per-group figures. |

The last two tools read the report already displayed under your current access.
They return the time of the reading, up to 50 pool or group rows, and the full
count. The usage total covers all groups. A missing cost or slot reading is
reported as unknown. Changing the screen or filters changes what the agent sees.
Tool results omit credential fields, connection addresses, form values and raw
error messages.

The browser supplies the [WebMCP API](https://webmachinelearning.github.io/webmcp/).
Use HTTPS or loopback and a browser and agent that support it. If the browser
does not expose the API, you can still use every screen directly.

## Reading capacity and usage

The installation summary shows pool health and occupied slots from the latest inventory.
The green bar uses only pools that report both a slot count and a configured limit.
Pool details include provider-reported free CPU and memory when available.
After a second refresh, **Capacity and usage details** shows the two local observation
times and the change in running sandboxes and occupied slots. Slot counts are
compared only when both reads cover the same pools. Navigating away or reloading
starts a new comparison.

**Running sandboxes** counts records visible to the signed-in key. The CPU, RAM and
disk figures are their requested sizes. **Estimated per hour** uses those sizes and
the current pool rates. A combined price needs a known rate and a common currency
for every running sandbox. Expand a pool for its rates and estimate.

**Usage** selects sandbox records that overlapped the chosen period. CPU-hours,
GiB-hours, runtime and cost include those sandboxes’ full accumulated runtime.
Changing the period changes the set of records. Older servers can return these
resource-hours without running allocations or a cost currency. The console leaves
the missing readings unknown.

## Providers, prices and budgets

The **Providers** page is where an operator decides what each pool charges and
how much it may spend.

- **Your pools** lists every pool with its prices, this month's estimated
  spend against its budget, and the attestations recorded for it. **Manage**
  sets the pool's prices (per vCPU, per GiB of memory, per sandbox and per GiB
  of disk, each per hour), its monthly budget, its attestations, how many
  sandboxes it may run at once, and whether placement may use it.
- **A budget** stops new sandboxes on the pool once the estimate reaches it,
  until the month ends (UTC) or the budget is raised; sandboxes already there
  keep running. It needs prices, because the estimate is the prices times how
  long sandboxes ran. It is not an invoice.
- **The catalog** shows the same 29 providers as the website's
  [comparison](https://different-ai.github.io/differently/compare/): list
  price, how each bills, what it documents and what it states about
  compliance. A pool is matched to its entry by adapter; a pool on a remote
  plugin is matched by its `provider` label, then by its name. For a pool
  with an entry, Manage offers the provider's list price ("Use list prices")
  and the certifications the provider states ("Record SOC 2 Type II"), which
  you record only after seeing the proof: Differently does not verify them.
- Providers whose adapter is in the server's default build are added from the
  catalog with their list price and a budget in one step. The others link to
  their provider page.
- A pool declared in the server's config file keeps its budget and
  attestations there; the page says so and leaves those fields read-only.

The catalog is `site/src/data/providers.ts` and the marks are
`site/public/providers/`, bundled into the console at build time, so the page
needs no network access beyond Differently itself. List prices were read from
provider pages on the date the page shows. For a provider that bills only what
a sandbox uses, the list rates are those of a sandbox that is busy all the
time, so spend estimated from them is an upper bound.

## Live routing

The **Live routing** page shows where sandboxes are going as it happens, in
the same picture as the intro video: your apps, Differently, and one box per
pool, with your own pools first and external providers behind the gate.

- **Pools** show their health, the sandboxes on them (filled slots), how many
  were placed in the last five minutes, and, where set, this month's spend
  against the budget and the attestations the pool holds.
- **The gate** shows the global policy's external mode. An external pool the
  policy does not approve is greyed out and its wire is not live.
- **Packets** move as events arrive: a request reaches Differently, then goes
  to a pool. Work that is refused or fails turns red at the point it stopped.
- **Decisions** is the running log. Click a row to see how that sandbox was
  placed: every pool considered and why it was chosen, held or ruled out.
- **Waiting now** lists queued sandboxes with the reason each one waits.

**Launch sandboxes**, on this page and on Sandboxes, opens a four-step
wizard:

1. **What**: the project (for operator and organization keys), profile,
   template and time to live.
2. **Where**: let placement choose, with a count, or pin sandboxes to pools
   with a count beside each (say 5 on one provider and 10 on another). Each
   pool shows what the server says about it for this request, from
   `POST /v1/sandboxes/preview`: placement's first choice, kept for overflow,
   waiting and why, or refused and why. A pool placement would refuse cannot
   be chosen. Pinned sandboxes use `placement.allowedPools`, so policy,
   quotas and budgets still decide.
3. **Review**: how many the server would accept, how many could start now
   and why the rest would wait, a queue limit the whole batch would meet, and
   an estimated cost per hour from the pools' prices. It is a preview, not a
   reservation; each request is checked again when it is sent.
4. **Launch**: sends the requests, then reports what was accepted and what
   was refused, with the reason.

A batch is at most 50 per pool and 100 in all. If the server cannot answer a
preview, the wizard says so and still lets you launch.

The page uses only the public API, polled every two seconds: pools, policies,
queued sandboxes, and audit events after the last one seen. It needs a key
that can read the audit log. With an operator key it shows every pool and its
load. With a tenant key it shows the pools that tenant's policies allow and
that tenant's sandboxes, without each pool's load. Motion is off when the
browser asks for reduced motion and on narrow screens, where the picture
stacks into one column.

## Reaching a Differently you do not expose

- **From your laptop.** Run `npm run dev` and set `DIFFERENTLY_URL` to a
  forwarded port (`ssh -L 8080:differently.internal:8080 jump-host`, or a
  Tailscale or WireGuard address). The dev server forwards `/v1` and
  `/version` to it, so no CORS setting is needed and nothing is deployed.
- **Next to Differently.** Run server mode on the same private network and
  publish only the console, behind a tunnel such as `cloudflared` or your
  usual reverse proxy. Differently itself stays private.
- **Static, anywhere.** Host `dist/` publicly and allow its origin. Each
  browser still needs network access to Differently, for example over a VPN.

## Developing

To check native WebMCP in a browser that exposes it, open Summary on HTTPS or
loopback. Read the current status in that tab’s DevTools console.

```js
const context = document.modelContext;
const tools = await context.getTools();
const statusTool = tools.find(tool => tool.name === "differently_status");
JSON.parse(await context.executeTool(statusTool, {}));
```

The browser performs registration, discovery and invocation. Differently’s
callback reads the displayed report. Open another screen and repeat the check
to see the availability change. The Node tests in
`test/webmcp.test.mjs` exercise the callbacks with a test registry.

```bash
npm ci
npm run dev           # static mode on :4321, forwarding /v1 to DIFFERENTLY_URL (default http://localhost:8080)
npm run dev:server    # server mode, reading the variables above from .env
npm run typecheck
npm test              # the live routing, launch and wizard models, with Node's built-in test runner
```

With `differently-server --dev` running, connect with the token in
`~/.differently/dev/token`.

- `src/pages/` has one file per page; each loads its data in the browser
  through the [TypeScript SDK](../sdk/typescript/README.md), imported from
  source.
- `src/lib/nav.ts` is the sidebar, `src/lib/ui.ts` the table, dialog and
  toast helpers, and `src/styles/console.css` the light and dark tokens.
- `src/lib/providers.ts` lists the provider kinds and their main fields; keep
  it in step with `internal/dashboard/static/app.js` and
  [docs/providers/](../docs/providers/README.md).
- `poolState` in `src/lib/ui.ts` names what a pool does with new sandboxes
  (enabled, draining or disabled), shown apart from its health; keep it in
  step with `poolState` in `internal/dashboard/static/app.js`.
- `src/lib/catalog.ts` is the Providers page's model: a pool's catalog entry,
  list prices as a cost model, where a pool stands against its budget. It
  reads `../site/src/data/providers.ts`, the one file the website's comparison
  is built from; `npm test` checks that each provider's list rates add up to
  the hourly figure that page shows.
