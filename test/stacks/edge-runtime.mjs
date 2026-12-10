// Run with Miniflare and @vercel/node available to Node's module resolver.
// Exercises the same module files and application that the example deploys.
import assert from "node:assert/strict";
import { copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { once } from "node:events";

const require = createRequire(import.meta.url);
const { Miniflare } = require("miniflare");
const { startDevServer } = require("@vercel/node");
const example = new URL("../../examples/stacks/edge/", import.meta.url);
const dir = await mkdtemp(join(tmpdir(), "differently-edge-"));
const options = {
  name: "counter",
  modules: true,
  script: await readFile(new URL("counter.mjs", example), "utf8"),
  compatibilityDate: "2025-04-01",
  durableObjects: { COUNTERS: { className: "Counter", useSQLite: true } },
  durableObjectsPersist: join(dir, "objects"),
  host: "127.0.0.1",
  cf: false,
};
let worker, fn, server;
try {
  worker = new Miniflare(options);
  process.env.VISITS_URL = (await worker.ready).href;

  await mkdir(join(dir, "api"));
  await copyFile(new URL("greeting.mjs", example), join(dir, "api/function.js"));
  await writeFile(join(dir, "package.json"), '{"type":"module","private":true}');
  fn = await startDevServer({ workPath: dir, entrypoint: "api/function.js", config: {}, files: {} });
  process.env.GREETING_URL = "http://127.0.0.1:" + fn.port + "/api/function";
  process.env.PORT = "0";
  delete process.env.VERCEL_BYPASS;
  ({ server } = await import(new URL("visitor/server.mjs", example)));
  if (!server.listening) await once(server, "listening");
  const endpoint = "http://127.0.0.1:" + server.address().port;
  for (const [method, visits] of [["GET", 0], ["POST", 1], ["POST", 2], ["GET", 2]]) {
    const res = await fetch(endpoint, { method });
    assert.equal(res.status, 200);
    assert.deepEqual(await res.json(), { greeting: "Hello from Vercel", visits });
  }
  await worker.dispose();
  worker = new Miniflare(options);
  assert.deepEqual(await (await fetch(await worker.ready)).json(), { count: 2 });
  console.log("Both dependencies served the application. The SQLite count survived a Worker restart.");
} finally {
  if (server) await new Promise((resolve) => server.close(resolve));
  if (fn) await fn.shutdown();
  if (worker) await worker.dispose();
  await rm(dir, { recursive: true, force: true });
}
