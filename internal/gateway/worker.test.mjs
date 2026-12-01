import assert from "node:assert/strict";
import test from "node:test";
import worker from "./worker.mjs";

const domain = "sandboxes.example.test";
const azure = "00000000000000000000000000-8080." + domain;
const gcp = "00000000000000000000000001-8080." + domain;
const sampleToken = "a".repeat(43);
const cookie = "__Host-differently-route=" + sampleToken;
const signed = "/backend-ref/8080/zzzzzz/aabbccddk";

function environment(upstream) {
  let resolutions = 0;
  const env = {
    SANDBOX_DOMAIN: domain,
    CONTROL_ORIGIN: "http://control.private:8080",
    ROUTE_CREDENTIAL: "test-resolver-only",
    POOL_BINDINGS: { azure: "AZURE", gcp: "GCP" },
    CONTROL_PLANE: {
      async fetch(url, init) {
        resolutions++;
        assert.equal(url, "http://control.private:8080/v1/gateway/resolve");
        assert.equal(init.headers.authorization, "Bearer test-resolver-only");
        assert.equal(init.redirect, "manual");
        const { host, token } = JSON.parse(init.body);
        const pool = host === azure ? "azure" : "gcp";
        return token === sampleToken ? Response.json({
          upstream: "http://" + pool + ".private" + signed + "/",
          pool,
          expiresAt: "2099-01-01T00:00:00Z",
        }) : new Response(null, { status: 404 });
      },
    },
    AZURE: { fetch: (url, init) => upstream("azure", url, init) },
    GCP: { fetch: (url, init) => upstream("gcp", url, init) },
  };
  return { env, resolutions: () => resolutions };
}

test("redeems a link on its own origin and routes subsequent requests by pool", async () => {
  const { env, resolutions } = environment((pool, url, init) => {
    assert.equal(url, "http://" + pool + ".private" + signed + "/app?view=detail");
    assert.equal(init.headers.get("cookie"), "theme=dark");
    assert.equal(init.headers.get("opensandbox-secure-access"), null);
    assert.equal(init.headers.get("referer"), null);
    assert.equal(init.redirect, "manual");
    const body = new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode(pool));
        controller.close();
      },
    });
    return new Response(body, { headers: { "cache-control": "public, max-age=60" } });
  });
  for (const [host, pool] of [[azure, "azure"], [gcp, "gcp"]]) {
    const redeem = await worker.fetch(new Request("https://" + host + "/app?view=detail&__dly_access=" + sampleToken), env);
    assert.equal(redeem.status, 303);
    assert.equal(redeem.headers.get("location"), "https://" + host + "/app?view=detail");
    assert.match(redeem.headers.get("set-cookie"), /Path=\/; Secure; HttpOnly; SameSite=Lax/);
    assert.doesNotMatch(redeem.headers.get("set-cookie"), /Domain=/i);
    const app = await worker.fetch(new Request(redeem.headers.get("location"), { headers: {
      cookie: cookie + "; theme=dark", "opensandbox-secure-access": "untrusted",
      referer: "https://" + host + "/?__dly_access=" + sampleToken,
    } }), env);
    assert.equal(await app.text(), pool);
    assert.equal(app.headers.get("cache-control"), "private, no-store");
  }
  assert.equal(resolutions(), 4);
});

test("rejects unauthorized and invalid requests before contacting any runtime", async () => {
  let calls = 0;
  const { env, resolutions } = environment(() => { calls++; });
  for (const [host, path, init, status] of [
    [azure, "/", {}, 404],
    ["nested." + azure, "/", { headers: { cookie } }, 404],
    [azure, "/a%2fb", { headers: { cookie } }, 400],
    [azure, "/?__dly_access=" + "b".repeat(43), {}, 404],
    [azure, "/submit", { method: "POST", headers: { cookie, origin: "https://" + gcp } }, 403],
  ]) {
    assert.equal((await worker.fetch(new Request("https://" + host + path, init), env)).status, status);
  }
  assert.equal(calls, 0);
  assert.equal(resolutions(), 2);
});

test("keeps signed ingress addresses and gateway cookie out of application redirects and responses", async () => {
  const { env } = environment((_pool, url) => {
    assert.equal(url, "http://azure.private" + signed + "/old");
    return new Response(null, { status: 302, headers: [
      ["location", signed + "/new"],
      ["set-cookie", "__Host-differently-route=untrusted; Path=/; Secure"],
      ["set-cookie", "theme=dark; Domain=.sandboxes.example.test; Path=/"],
    ] });
  });
  const response = await worker.fetch(new Request("https://" + azure + "/old", { headers: { cookie } }), env);
  assert.equal(response.status, 302);
  assert.equal(response.headers.get("location"), "https://" + azure + "/new");
  assert.deepEqual(response.headers.getSetCookie(), ["theme=dark; Path=/"]);
});

test("forwards WebSocket upgrade headers without forwarding the browser grant", async () => {
  let called = false;
  const { env } = environment((_pool, url, init) => {
    called = true;
    assert.equal(url, "http://azure.private" + signed + "/socket");
    assert.equal(init.headers.get("upgrade"), "websocket");
    assert.equal(init.headers.get("sec-websocket-protocol"), "echo");
    return new Response(null, { status: 426 });
  });
  const request = new Request("https://" + azure + "/socket?__dly_access=" + sampleToken, {
    headers: { upgrade: "websocket", "sec-websocket-protocol": "echo" },
  });
  assert.equal((await worker.fetch(request, env)).status, 426);
  assert.ok(called);
});

test("fails closed on a redirect from the credential-bearing resolver", async () => {
  const { env } = environment(() => assert.fail("runtime contacted"));
  env.CONTROL_PLANE.fetch = (_url, init) => {
    assert.equal(init.redirect, "manual");
    return Response.redirect("https://other.example.test/", 307);
  };
  const request = new Request("https://" + azure + "/", { headers: { cookie } });
  assert.equal((await worker.fetch(request, env)).status, 502);
});

test("preserves application query escaping on established sessions", async () => {
  const { env } = environment((_pool, url) => {
    assert.equal(url, "http://azure.private" + signed + "/app?signature=a%20b");
    return new Response(null, { status: 302, headers: {
      location: "/asset?signature=a%20b",
    } });
  });
  const request = new Request("https://" + azure + "/app?signature=a%20b", { headers: { cookie } });
  const response = await worker.fetch(request, env);
  assert.equal(response.headers.get("location"), "https://" + azure + "/asset?signature=a%20b");
});
