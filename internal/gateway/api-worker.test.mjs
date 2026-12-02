import test from "node:test";
import assert from "node:assert/strict";
import worker from "./api-worker.mjs";

const env = { API_DOMAIN: "api.example.test", API_ORIGIN: "https://origin.example.test" };

test("the Worker forwards authenticated requests and streams the response on a fixed origin", async (t) => {
  t.mock.method(globalThis, "fetch", async (request, options) => {
    assert.equal(request.url, "https://origin.example.test/v1/sandboxes?name=a%2Fb");
    assert.equal(request.method, "POST");
    assert.equal(request.headers.get("Authorization"), "Bearer project-test");
    assert.equal(request.headers.has("Cookie"), false);
    assert.equal(request.headers.has("X-Forwarded-Host"), false);
    assert.equal(options.redirect, "manual");
    assert.equal(options.cf.cacheTtl, 0);
    assert.equal(await request.text(), "application payload");
    return new Response("streamed result", {
      status: 202,
      headers: { "Content-Type": "application/json", "Set-Cookie": "drop-me=1" },
    });
  });
  const result = await worker.fetch(new Request("https://api.example.test/v1/sandboxes?name=a%2Fb", {
    method: "POST",
    headers: {
      Authorization: "Bearer project-test",
      Cookie: "drop-me=1",
      "X-Forwarded-Host": "unrelated.example.test",
    },
    body: "application payload",
  }), env);
  assert.equal(result.status, 202);
  assert.equal(result.headers.get("Cache-Control"), "no-store");
  assert.equal(result.headers.get("Content-Type"), "application/json");
  assert.equal(result.headers.has("Set-Cookie"), false);
  assert.equal(await result.text(), "streamed result");
});

test("unrelated hosts and non-API routes are refused and redirects are never followed", async (t) => {
  const upstream = t.mock.method(globalThis, "fetch", async () => new Response(null, {
    status: 307,
    headers: { Location: "https://unrelated.example.test" },
  }));
  for (const route of ["/dashboard/", "/metrics", "https://wrong.example.test/version"]) {
    const result = await worker.fetch(new Request(new URL(route, "https://api.example.test")), env);
    assert.equal(result.status, 404);
  }
  assert.equal(upstream.mock.callCount(), 0);
  const result = await worker.fetch(new Request("https://api.example.test/version"), env);
  assert.equal(result.status, 502);
  assert.equal(result.headers.has("Location"), false);
  assert.equal(upstream.mock.callCount(), 1);
});
