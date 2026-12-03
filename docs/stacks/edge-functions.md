# A Worker or Function for an application

A stack can call a Cloudflare Worker or a Vercel Function over HTTP. A Worker can bind a SQLite-backed Durable Object that keeps its data across Worker updates. The chart declares the need and chooses where the application reads its endpoint. For example, this chart takes the Worker URL from its Kubernetes Secret and the Function URL from a Helm value.

```yaml
# stack.yaml, beside Chart.yaml
needs:
  visits: {type: cloudflareWorker}
  greeting: {type: vercelFunction}
secret:
  value: existingSecret
  keys:
    VISITS_URL: {need: visits, field: url}
values:
  greetingUrl: {need: greeting, field: url}
```

The setup file names a JavaScript module for each need. Each source is one self-contained UTF-8 `.js` or `.mjs` file of up to 4 MiB, relative to the setup folder. Bundle external imports before deploying. Cloudflare's built-in `cloudflare:workers` module is available to the Worker.

```yaml
version: 2
installation: visitor-demo
stacks:
  visitor:
    context: lab
    release: ./visitor
    needs:
      visits:
        cloudflare:
          accountId: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
          token: env:CLOUDFLARE_API_TOKEN
          source: counter.mjs
          compatibilityDate: "2025-04-01"
          durableObject: {binding: COUNTERS, className: Counter}
      greeting:
        vercel:
          teamId: team_example
          projectId: prj_example
          token: env:VERCEL_TOKEN
          source: greeting.mjs
```

The [complete example](https://github.com/different-ai/differently/tree/pre-release/examples/stacks/edge) includes both modules and a chart that calls them. Replace the sample context and account IDs with your own. Supply the two provider tokens through environment variables or `file:/path` references. The application receives the endpoints. The operator tokens stay in the CLI process.

```sh
cd examples/stacks/edge
differently chart check ./visitor
differently diff -f differently.yaml
differently apply -f differently.yaml
differently diff --exit-code -f differently.yaml
```

`diff` reads the providers and reports what the stack would create, update, or wait for. `apply` carries out that plan, prints the ready endpoints and passes them to Helm and Kubernetes. For the example, run `kubectl --context lab -n visitor port-forward deployment/visitor 8080:8080`. A GET to `http://localhost:8080/` returns a greeting and the current count. A POST increments the count.

### Cloudflare account and Durable Object

The account must already have a registered `workers.dev` subdomain. Use a token with Workers Scripts Write scoped to that account. The CLI uploads the ES module to the Workers Scripts API and enables its public `workers.dev` URL. It reads the account's suffix, scopes the Worker name to the installation, Kubernetes context, namespace, stack and need, and requires an ownership tag before updating a Worker at that name. It compares the deployed module and settings on later runs. [Worker uploads](https://developers.cloudflare.com/api/resources/workers/subresources/scripts/methods/update/) and [workers.dev routing](https://developers.cloudflare.com/workers/configuration/routing/workers-dev/).

Omit `durableObject` for a stateless Worker. With the setting above, the module exports a class named `Counter` and the Worker reaches it as `env.COUNTERS`. The first upload creates the SQLite class through a Durable Object migration. Later uploads of the Worker code keep the class and its data. Changing or removing an existing binding requires a separate migration by its operator. If route setup fails after upload, the next apply can finish the route without repeating the migration. [Durable Object migrations](https://developers.cloudflare.com/durable-objects/reference/durable-objects-migrations/).

### Vercel team and project

Choose an existing project with the **Other** framework preset, default build settings and the repository root, and a token with deployment access to its team. The CLI checks the project ID and account, sends only the module as `api/function.js` and a minimal ES module `package.json`, and requests a preview by default. A matching ready preview supplies `https://<deployment-host>/api/function`. A build in progress is polled, and an error or cancellation stops the stack update before its new URL reaches the application. A later apply can retry the build. Updated source gets a new preview URL. [Vercel deployment API](https://vercel.com/docs/rest-api/deployments/create-a-new-deployment) and [Node.js functions](https://vercel.com/docs/functions/runtimes/node-js).

Preview access follows the project's deployment protection settings. For a protected preview, supply the project's automation bypass secret separately through the stack's `secrets.VERCEL_BYPASS`. The example sends it in the `x-vercel-protection-bypass` header only to the Function. [Protection bypass for automation](https://vercel.com/docs/deployment-protection/methods-to-bypass-deployment-protection/protection-bypass-automation).

### A stable production Function URL

Set `vercel.productionDomain` to opt into a production deployment for a dedicated project. The value is the exact hostname the application should call, such as the project's provider-assigned `dly-….vercel.app` domain. The application continues to use `https://HOST/api/function` across code updates. The Cloudflare Worker already has a stable `workers.dev` URL across uploads.

1. Set the team ID, include `productionDomain` and run `diff`. The CLI gives the required project name when the project is missing or has another name. This name is scoped to the team, installation, context, namespace, stack and need.
2. Create an empty Vercel project with that exact name in the selected team, the **Other** framework preset, and no linked Git repository. Set its project ID in `vercel.projectId`. Open the project's **Domains** settings and copy its verified production hostname into `productionDomain`. If the project has no domain yet, attach an available hostname to **Production** there. A provider-assigned `.vercel.app` hostname needs no DNS record in your zone.
3. Review `diff`. It names the production project, the source revision and the production hostnames affected. The CLI checks the active release, the most recent production attempt and the alias currently serving the requested hostname. A release owned by another publisher blocks the update. A second custom production hostname must be moved to its own project first.
4. `apply` creates a deployment with Vercel's `production` target, then checks the actual alias routing record for that deployment ID before supplying the stable URL. A failed build leaves the previous application URL in use. A staged build waiting for an operator's promotion remains pending. Project protection and deployment checks still apply. [Vercel deployments](https://vercel.com/docs/rest-api/deployments/create-a-new-deployment) and [alias lookup](https://vercel.com/docs/rest-api/aliases/get-an-alias).

### Connecting a custom domain

**Vercel.** Attach the hostname to the dedicated project in **Settings → Domains**, select **Production**, and complete any requested ownership verification. `vercel domains add HOST PROJECT` also attaches the domain. Run `vercel domains inspect HOST` and give the indicated A, CNAME or verification TXT records to the owner of the DNS zone. After verification, put the hostname in `vercel.productionDomain`. Differently checks the binding and uses the stable endpoint. [Vercel custom domain setup](https://vercel.com/docs/domains/set-up-custom-domain).

**Cloudflare.** Select the deployed Worker in **Workers & Pages → Settings → Domains & Routes → Add → Custom Domain** and add the hostname from your active Cloudflare zone. Cloudflare provisions the DNS record and certificate as part of that binding. Leave that record under Cloudflare's ownership. The stack continues to receive its stable `workers.dev` URL; consumers that need the custom hostname can use it directly after the binding is active. [Cloudflare Worker Custom Domains](https://developers.cloudflare.com/workers/configuration/routing/custom-domains/).

### Existing endpoints and removal

For a dependency you already run, replace its entire `cloudflare` or `vercel` mapping with `existing: env:VISITS_URL` or another credential reference. Its value must be an HTTP(S) endpoint without embedded credentials, a query string or a fragment. The endpoint may appear in Helm values and CLI output. Provider APIs are used only for connections with deployment settings.

The Worker, Durable Object data and Vercel project and deployment history stay at the provider when a need leaves the setup file. Their removal is an operator action.
