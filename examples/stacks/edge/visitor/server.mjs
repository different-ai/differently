import { createServer } from "node:http";

const { VISITS_URL, GREETING_URL, VERCEL_BYPASS } = process.env;
const headers = VERCEL_BYPASS ? { "x-vercel-protection-bypass": VERCEL_BYPASS } : {};

export const server = createServer(async (req, res) => {
  if (req.url === "/ready") {
    res.end("ready");
    return;
  }
  if (req.url !== "/" || !["GET", "POST"].includes(req.method)) {
    res.writeHead(404).end();
    return;
  }
  try {
    const [visits, greeting] = await Promise.all([
      fetch(VISITS_URL, { method: req.method, signal: AbortSignal.timeout(10000) }),
      fetch(GREETING_URL, { headers, redirect: "error", signal: AbortSignal.timeout(10000) }),
    ]);
    if (!visits.ok || !greeting.ok) throw new Error("dependency unavailable");
    const { count } = await visits.json();
    const { greeting: message } = await greeting.json();
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ greeting: message, visits: count }));
  } catch {
    res.writeHead(502).end("Could not reach the greeting or counter");
  }
}).listen(Number(process.env.PORT || 8080));
