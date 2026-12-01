const access = "__dly_access";
const session = "__Host-differently-route";
const tokenPattern = /^[A-Za-z0-9_-]{43}$/;
const labelPattern = /^[0-9a-hjkmnp-tv-z]{26}-[1-9][0-9]{0,4}$/;
const privatePath = /^\/[-a-zA-Z0-9_]+\/[1-9][0-9]{0,4}\/[a-z0-9]{1,13}\/[0-9a-f]{8}[0-9a-z]\/?$/;

function failure(status) {
  return new Response(null, {
    status,
    headers: { "cache-control": "no-store", "referrer-policy": "no-referrer" },
  });
}

function requestHeaders(request) {
  const headers = new Headers(request.headers);
  for (const name of [...headers.keys()]) {
    if (name === "host" || name === "referer" || name === "forwarded" ||
        name.startsWith("x-forwarded-") || name.startsWith("cf-") ||
        name.startsWith("opensandbox-")) {
      headers.delete(name);
    }
  }
  const cookies = (headers.get("cookie") ?? "").split(";")
    .map((part) => part.trim()).filter((part) => part.split("=", 1)[0] !== session);
  headers.delete("cookie");
  if (cookies.filter(Boolean).length) headers.set("cookie", cookies.join("; "));
  return headers;
}

function responseHeaders(response, target, prefix, browser) {
  const headers = new Headers(response.headers);
  headers.set("cache-control", "private, no-store");
  headers.set("referrer-policy", "no-referrer");
  headers.delete("set-cookie");
  for (const cookie of response.headers.getSetCookie()) {
    if (cookie.split("=", 1)[0].trim() === session) continue;
    headers.append("set-cookie", cookie.replace(/;\s*domain\s*=[^;]*/gi, ""));
  }

  const location = headers.get("location");
  if (location) {
    const destination = new URL(location, target);
    if (destination.origin === target.origin) {
      const path = destination.pathname;
      const localPath = path === prefix ? "/" :
        path.startsWith(prefix + "/") ? path.slice(prefix.length) : path;
      destination.host = browser.host;
      destination.protocol = browser.protocol;
      destination.pathname = localPath;
      if (destination.searchParams.has(access)) destination.searchParams.delete(access);
      headers.set("location", destination.href);
    }
  }
  return headers;
}

async function forward(request, env) {
  const browser = new URL(request.url);
  const suffix = "." + env.SANDBOX_DOMAIN;
  const label = browser.hostname.slice(0, -suffix.length);
  if (browser.protocol !== "https:" || browser.port ||
      !browser.hostname.endsWith(suffix) || !labelPattern.test(label)) {
    return failure(404);
  }
  // Reject ambiguous separators before joining the provider's signed prefix.
  const decoded = decodeURIComponent(browser.pathname);
  if (/%(?:2f|5c|25)/i.test(browser.pathname) || decoded.includes("\\") ||
      decoded.split("/").some((part) => part === "." || part === "..")) {
    return failure(400);
  }

  const link = browser.searchParams.get(access);
  const token = link ?? (request.headers.get("cookie") ?? "").split(";")
    .map((part) => part.trim()).find((part) => part.startsWith(session + "="))?.slice(session.length + 1);
  if (!tokenPattern.test(token ?? "") || (link !== null && request.method !== "GET")) {
    return failure(404);
  }
  const control = env.CONTROL_PLANE ?? { fetch: (...args) => fetch(...args) };
  const result = await control.fetch(new URL("/v1/gateway/resolve", env.CONTROL_ORIGIN).href, {
    method: "POST",
    headers: { "authorization": "Bearer " + env.ROUTE_CREDENTIAL, "content-type": "application/json" },
    body: JSON.stringify({ host: browser.hostname, token }),
    redirect: "manual",
  });
  if (result.status === 404) return failure(404);
  if (result.status !== 200) return failure(502);
  const { upstream, pool, expiresAt } = await result.json();
  const binding = Object.hasOwn(env.POOL_BINDINGS, pool) && env[env.POOL_BINDINGS[pool]];
  const target = new URL(upstream);
  const prefix = target.pathname.replace(/\/$/, "");
  if (!binding || !["http:", "https:"].includes(target.protocol) || target.username ||
      target.password || target.search || target.hash || !privatePath.test(prefix)) {
    return failure(502);
  }

  const upgrade = request.headers.get("upgrade")?.toLowerCase() === "websocket";
  if (link !== null) browser.searchParams.delete(access);
  if (link !== null && !upgrade) {
    return new Response(null, {
      status: 303,
      headers: {
        location: browser.href,
        "set-cookie": session + "=" + token + "; Path=/; Secure; HttpOnly; SameSite=Lax; Expires=" +
          new Date(expiresAt).toUTCString(),
        "cache-control": "no-store",
        "referrer-policy": "no-referrer",
      },
    });
  }

  target.pathname = prefix + browser.pathname;
  target.search = browser.search;
  const headers = requestHeaders(request);
  // A hostile sibling origin is still same-site for browser cookies.
  const origin = request.headers.get("origin");
  if (origin !== null && origin !== browser.origin &&
      (!["GET", "HEAD", "OPTIONS"].includes(request.method) || upgrade)) {
    return failure(403);
  }
  const response = await binding.fetch(target.href, {
    method: request.method,
    headers,
    body: request.body,
    redirect: "manual",
  });
  const outgoing = responseHeaders(response, target, prefix, browser);
  if (response.status === 101 && response.webSocket) {
    return new Response(null, { status: 101, webSocket: response.webSocket, headers: outgoing });
  }
  return new Response(response.body, { status: response.status, headers: outgoing });
}

export default {
  async fetch(request, env) {
    try {
      return await forward(request, env);
    } catch {
      return failure(502);
    }
  },
};
