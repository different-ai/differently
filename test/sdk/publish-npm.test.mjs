// Runs scripts/publish-npm.mjs with the real npm against a registry made
// here, which records what is published and keeps it.
//
//   node --test test/sdk/publish-npm.test.mjs
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const script = fileURLToPath(new URL("../../scripts/publish-npm.mjs", import.meta.url));

async function setup(t) {
  const dir = mkdtempSync(join(tmpdir(), "publish-npm-"));
  const state = { versions: {}, puts: [], lookup: undefined, onPut: undefined, keep: true };
  const server = createServer(async (req, res) => {
    const answer = (status, body) => {
      res.writeHead(status, { "content-type": "application/json" });
      res.end(JSON.stringify(body));
    };
    const [name, version] = decodeURIComponent(req.url.slice(1)).split(/(?<=^@[^/]+\/[^/]+)\//);
    if (req.method === "PUT") {
      const chunks = [];
      for await (const c of req) chunks.push(c);
      const body = JSON.parse(Buffer.concat(chunks));
      state.puts.push({ name, tags: body["dist-tags"], access: body.access });
      if (state.keep) Object.assign(state.versions, body.versions);
      return state.onPut ? answer(...state.onPut) : answer(201, { ok: true });
    }
    if (state.lookup) return answer(state.lookup, {});
    const found = version && state.versions[version];
    return found ? answer(200, found) : answer(404, { error: "Not found" });
  });
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  t.after(() => {
    server.close();
    server.closeAllConnections();
    rmSync(dir, { recursive: true, force: true });
  });
  const host = `127.0.0.1:${server.address().port}`;
  writeFileSync(join(dir, "npmrc"), `//${host}/:_authToken=test\n`);

  const pack = (version, content = "") => {
    const pkg = join(dir, `src-${version}-${content.length}`);
    mkdirSync(join(pkg, "package"), { recursive: true });
    writeFileSync(join(pkg, "package", "package.json"), JSON.stringify({ name: "@differently/sdk", version, publishConfig: { access: "public" } }));
    writeFileSync(join(pkg, "package", "index.js"), content);
    const tarball = join(pkg, "sdk.tgz");
    assert.equal(spawnSync("tar", ["-czf", tarball, "-C", pkg, "package"]).status, 0);
    return tarball;
  };
  const publish = (tarball) =>
    new Promise((done) => {
      const env = { ...process.env, NPM_CONFIG_REGISTRY: `http://${host}`, NPM_CONFIG_USERCONFIG: join(dir, "npmrc"), NPM_CONFIG_CACHE: join(dir, "cache"), NPM_CONFIG_FETCH_RETRIES: "0", NPM_CONFIG_PROVENANCE: "false" };
      const child = spawn(process.execPath, [script, tarball], { env, cwd: dir });
      let output = "";
      child.stdout.on("data", (d) => (output += d));
      child.stderr.on("data", (d) => (output += d));
      child.on("close", (status) => done({ status, output }));
    });
  return { state, pack, publish };
}

test("a candidate goes out under next, a release under latest", async (t) => {
  const { state, pack, publish } = await setup(t);
  for (const [version, tag] of [["0.1.0-rc.13", "next"], ["0.1.0", "latest"]]) {
    const run = await publish(pack(version));
    assert.equal(run.status, 0, run.output);
    assert.deepEqual(state.puts.at(-1), { name: "@differently/sdk", tags: { [tag]: version }, access: "public" });
  }
});

test("a version npm has is left alone", async (t) => {
  const { state, pack, publish } = await setup(t);
  const tarball = pack("0.1.0-rc.13");
  assert.equal((await publish(tarball)).status, 0);
  const again = await publish(tarball);
  assert.equal(again.status, 0, again.output);
  assert.match(again.output, /on npm already, with these contents/);
  const other = await publish(pack("0.1.0-rc.13", "other"));
  assert.equal(other.status, 0, other.output);
  assert.match(other.output, /::warning::.*with other contents/);
  assert.equal(state.puts.length, 1);
});

test("a registry that gives no clear answer is asked for nothing", async (t) => {
  const { state, pack, publish } = await setup(t);
  state.lookup = 503;
  const run = await publish(pack("0.1.0-rc.13"));
  assert.notEqual(run.status, 0);
  assert.match(run.output, /answered 503/);
  assert.equal(state.puts.length, 0);
});

test("a refused publish fails, unless the version is there after all", async (t) => {
  const { state, pack, publish } = await setup(t);
  state.onPut = [403, { error: "cannot publish over the previously published version" }];
  const raced = await publish(pack("0.1.0-rc.13"));
  assert.equal(raced.status, 0, raced.output);
  assert.match(raced.output, /on npm already/);
  state.onPut = [403, { error: "no permission" }];
  state.keep = false;
  const refused = await publish(pack("0.1.0-rc.14"));
  assert.notEqual(refused.status, 0, refused.output);
});
