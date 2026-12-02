const unavailable = () =>
  new Response("Differently API is unavailable", {
    status: 502,
    headers: { "Cache-Control": "no-store" },
  });

export default {
  async fetch(request, env) {
    const incoming = new URL(request.url);
    if (
      incoming.hostname !== env.API_DOMAIN ||
      !(
        incoming.pathname.startsWith("/v1/") ||
        incoming.pathname === "/version" ||
        incoming.pathname === "/openapi.yaml"
      )
    ) {
      return new Response("Not found", { status: 404 });
    }
    // Build from the configured URL so a path can never replace the origin.
    const target = new URL(env.API_ORIGIN);
    target.pathname = incoming.pathname;
    target.search = incoming.search;
    const upstream = new Request(target, request);
    for (const header of ["Host", "Cookie", "Forwarded", "X-Forwarded-Host"]) {
      upstream.headers.delete(header);
    }
    try {
      const response = await fetch(upstream, {
        redirect: "manual",
        cf: { cacheEverything: false, cacheTtl: 0 },
      });
      if (response.status >= 300 && response.status < 400) return unavailable();
      const headers = new Headers(response.headers);
      headers.delete("Set-Cookie");
      headers.set("Cache-Control", "no-store");
      return new Response(response.body, { status: response.status, headers });
    } catch {
      return unavailable();
    }
  },
};
