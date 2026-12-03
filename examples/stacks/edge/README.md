# A visitor counter with two HTTP dependencies

The visitor chart calls a Cloudflare Worker backed by a SQLite Durable Object and a Vercel Function. GET returns a greeting and the count. POST adds one visit. The [setup guide](../../../docs/stacks/edge-functions.md) covers account IDs, credential references, preview and production URLs, and custom domains.

## Run the application locally

From the repository root, with Node.js 24, install the two providers' local runtimes in a temporary directory and run the example. The check calls the application four times and verifies that the count survives a Worker restart.

```sh
runtime_dir=$(mktemp -d)
npm install --prefix "$runtime_dir" miniflare@4.20260730.0 @vercel/node@5.8.24
NODE_PATH="$runtime_dir/node_modules" node test/stacks/edge-runtime.mjs
rm -rf "$runtime_dir"
```

The CLI tests exercise the same setup file against recorded-in-memory provider state, including deployment failures, routing, changes of source, protected resources and repeated applies.

```sh
go test ./cmd/differently -run '^TestEdge'
```

For the same managed-provider check on a real cluster, preload the chart's Node image into a local kind cluster and run the integration test with its context. The test creates a temporary namespace, uses real Helm and kubectl, verifies both endpoint outputs, and deletes its namespace.

```sh
DIFFERENTLY_EDGE_KIND_CONTEXT=kind-lab go test ./cmd/differently -run '^TestEdgeManagedNeedsOnKind$' -count=1
```
