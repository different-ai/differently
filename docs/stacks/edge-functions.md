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

Choose an existing project with the **Other** framework preset, default build settings and the repository root, and a token with deployment access to its team. The CLI checks the project ID and account, sends only the module as `api/function.js` and a minimal ES module `package.json`, and requests a preview. A matching ready preview supplies `https://<deployment-host>/api/function`. A build in progress is polled, and an error or cancellation stops the stack update before its new URL reaches the application. A later apply can retry the build. Updated source gets a new preview URL. [Vercel deployment API](https://vercel.com/docs/rest-api/deployments/create-a-new-deployment) and [Node.js functions](https://vercel.com/docs/functions/runtimes/node-js).

Preview access follows the project's deployment protection settings. For a protected preview, supply the project's automation bypass secret separately through the stack's `secrets.VERCEL_BYPASS`. The example sends it in the `x-vercel-protection-bypass` header only to the Function. [Protection bypass for automation](https://vercel.com/docs/deployment-protection/methods-to-bypass-deployment-protection/protection-bypass-automation).

### Existing endpoints and removal

For a dependency you already run, replace its entire `cloudflare` or `vercel` mapping with `existing: env:VISITS_URL` or another credential reference. Its value must be an HTTP(S) endpoint without embedded credentials, a query string or a fragment. The endpoint may appear in Helm values and CLI output. Provider APIs are used only for connections with deployment settings.

The Worker, Durable Object data and Vercel preview history stay at the provider when a need leaves the setup file. Their removal is an operator action. The endpoints here use provider-assigned hostnames. Custom domains, DNS records and production aliases have a separate owner.
