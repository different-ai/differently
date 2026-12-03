import { DurableObject } from "cloudflare:workers";

export class Counter extends DurableObject {
  constructor(ctx, env) {
    super(ctx, env);
    this.sql = ctx.storage.sql;
    this.sql.exec("CREATE TABLE IF NOT EXISTS visits (id INTEGER PRIMARY KEY, count INTEGER NOT NULL)");
    this.sql.exec("INSERT OR IGNORE INTO visits VALUES (1, 0)");
  }

  fetch(request) {
    if (request.method === "POST") {
      this.sql.exec("UPDATE visits SET count = count + 1 WHERE id = 1");
    } else if (request.method !== "GET") {
      return new Response(null, { status: 405 });
    }
    return Response.json(this.sql.exec("SELECT count FROM visits WHERE id = 1").one());
  }
}

export default {
  fetch(request, env) {
    const id = env.COUNTERS.idFromName("visitors");
    return env.COUNTERS.get(id).fetch(request);
  },
};
