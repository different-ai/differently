// The Health tab of a project's page: one verdict for what runs in the
// cluster, the component or node behind it, and the numbers underneath. The
// server reads the cluster and decides (console_project_health.go); this
// file asks for a reading, draws it, and asks again on request. Nothing is
// kept between readings.
import { button, link, signInButton, signInCommand, status } from "./cards.js";
import { el, json } from "./local-dom.js";

const clock = at => new Date(at).toLocaleTimeString([], { hour: "numeric", minute: "2-digit", second: "2-digit" });
const when = at => at ? new Date(at).toLocaleString([], { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" }) : "";

function note(text, cls = "pp-note") { return el("p", text, cls); }

// The lines of one reading: what is in use, against what, and what is not
// known. bound is how the upper figure reads: a container's limit, or what a
// node can allocate.
export function measureLines(m, bound = "limit") {
  const lines = [];
  // What is in use comes first; when it is not known, why comes first.
  if (m.used) lines.push(m.used + " in use");
  else if (m.unmeasured) lines.push(m.unmeasured);
  if (m.limit && bound === "limit") lines.push(m.percent != null ? `${m.percent}% of its ${m.limit} limit` : `Limit ${m.limit}`);
  if (m.limit && bound !== "limit") lines.push(m.percent != null ? `${m.percent}% of the ${m.limit} it can allocate` : `Can allocate ${m.limit}`);
  if (m.request) lines.push(m.request + " requested");
  if (m.unset) lines.push(m.unset);
  if (m.used && m.unmeasured) lines.push(m.unmeasured);
  return lines;
}

// A reading as a bar with its words. The bar repeats what the words say.
function measureView(m, bound, near) {
  const box = el("div", "", "hp-measure");
  const [first, ...rest] = measureLines(m, bound);
  box.append(el("strong", first || "Not known"));
  if (m.percent != null) {
    const bar = el("span", "", "hp-bar");
    bar.setAttribute("aria-hidden", "true");
    const fill = el("i");
    fill.style.width = Math.min(100, Math.max(0, m.percent)) + "%";
    if (m.percent >= near) bar.dataset.near = "";
    bar.append(fill);
    box.append(bar);
  }
  for (const line of rest) box.append(el("small", line));
  if (m.peak != null && m.peak !== m.percent) box.append(el("small", `Highest: ${m.peak}% of its limit, ${m.peakAt}`));
  return box;
}

function fact(label, ...content) {
  const box = el("div", "", "pp-fact");
  box.append(el("span", label, "pp-label"), ...content);
  return box;
}

function table(caption, headers, rows) {
  const wrap = el("div", "", "pp-table-wrap");
  const t = el("table", "", "pp-table hp-table");
  const cap = el("caption", caption, "visually-hidden");
  const head = el("tr");
  for (const h of headers) { const th = el("th", h); th.scope = "col"; head.append(th); }
  const thead = el("thead"); thead.append(head);
  const body = el("tbody");
  for (const cells of rows) {
    const tr = el("tr");
    cells.forEach((cell, i) => {
      const td = el(i ? "td" : "th");
      if (!i) td.scope = "row";
      td.dataset.label = headers[i];
      td.append(...(Array.isArray(cell) ? cell : [cell ?? ""]));
      tr.append(td);
    });
    body.append(tr);
  }
  t.append(cap, thead, body);
  wrap.append(t);
  return wrap;
}

function restartWords(c) {
  if (!c.restarts) return "None in the last day";
  const kills = c.oomKills ? ` · ${c.oomKills === 1 ? "1 container was" : c.oomKills + " containers were"} killed for running out of memory` : "";
  return `${c.restarts} since ${c.restarts === 1 ? "its pod" : "their pods"} started, the last on ${when(c.lastRestart)}${kills}`;
}

function containerRestarts(row) {
  if (!row.restarts) return "None";
  const reason = { OOMKilled: "out of memory", Error: "exited with an error", Completed: "exited" }[row.lastReason] || row.lastReason;
  return [el("span", String(row.restarts)), el("small", [row.lastRestart ? "last " + when(row.lastRestart) : "", reason].filter(Boolean).join(" · "))];
}

// A component on a container service: its services and their tasks, with
// no pods, containers or limits to show.
function serviceCard(c, card, h) {
  const facts = el("div", "", "pp-component-facts");
  facts.append(fact("Ready", el("strong", `${c.ready} of ${c.desired} ${h.unit}`), el("small", c.services.length === 1 ? "1 service" : `${c.services.length} services`)));
  card.append(facts);
  if (c.services.length) {
    const headers = h.count ? ["Service", "State", h.count] : ["Service", "State"];
    card.append(table(`${c.title}: each service`, headers, c.services.map(s => h.count
      ? [s.name, status(s.state.tone, s.state.text), `${s.ready} of ${s.desired}`]
      : [s.name, status(s.state.tone, s.state.text)])));
  }
  return card;
}

function componentCard(c, near, h) {
  const card = el("article", "", "pp-component hp-component");
  card.dataset.component = c.id;
  card.dataset.level = c.level;
  const head = el("div", "", "hp-component-head");
  head.append(el("h3", c.title), status(c.state.tone, c.state.text));
  card.append(head);
  if (c.services) return serviceCard(c, card, h);
  if (!c.containers.length && !c.desired) return card;

  const facts = el("div", "", "pp-component-facts");
  facts.append(
    fact("Memory", measureView(c.memory, "limit", near)),
    fact("CPU", measureView(c.cpu, "limit", near)),
    fact("Restarts", el("strong", restartWords(c)), el("small", `${c.ready} of ${c.desired} replicas ready`)),
  );
  card.append(facts);
  if (c.pending.length) {
    const list = el("ul", "", "pp-points");
    for (const p of c.pending) {
      const item = el("li");
      item.append(el("strong", "Waiting for a node: "), `${p.pod}. The scheduler said: ${p.reason}`);
      list.append(item);
    }
    card.append(list);
  }
  if (c.containers.length) {
    const more = el("details", "", "pp-more");
    more.append(el("summary", `Each container (${c.containers.length})`));
    more.append(table(`${c.title}: each container`, ["Pod and container", "State", "Memory", "CPU", "Restarts"], c.containers.map(row => [
      [el("span", row.container), el("small", [row.pod, row.node ? "on " + row.node : ""].filter(Boolean).join(" · "))],
      status(row.state.tone, row.state.text),
      measureView(row.memory, "limit", near),
      measureView(row.cpu, "limit", near),
      containerRestarts(row),
    ])));
    card.append(more);
  }
  return card;
}

function draw(h, ctx) {
  const parts = [];
  const verdict = el("section", "", "hp-verdict");
  verdict.dataset.level = h.level;
  const line = el("p", "", "hp-verdict-line");
  line.append(status(h.verdict.tone, h.verdict.text));
  verdict.append(line);
  if (h.next) {
    const next = el("p", "", "hp-next");
    next.append(el("strong", "Next: "), h.next);
    verdict.append(next);
  }
  const actions = el("div", "", "ph-actions");
  if (h.nextComponent) actions.append(link("Open its events and logs", ctx.href(ctx.project, "activity", { component: h.nextComponent }), "btn-primary"));
  if (h.signIn) actions.append(signInButton(h.signIn, ctx.again), signInCommand(h.signIn));
  actions.append(button("Check again", ctx.again, "btn btn-small"));
  const read = el("small", `Read from ${h.platform || "the cluster"} at ${clock(h.at)}. Nothing here is stored.`, "hp-read");
  verdict.append(actions, read);
  if (h.job) {
    const job = el("p", "", "hp-read hp-job");
    job.append(status(h.job.tone, h.job.text));
    verdict.append(job);
  }
  if (h.update) {
    const update = el("p", "", "hp-read hp-job");
    update.append(status(h.update.tone, h.update.text));
    verdict.append(update);
  }
  parts.push(verdict);

  if (h.findings.length > 1) {
    const all = el("section", "", "ph-section");
    all.append(el("h2", "Everything found"));
    const list = el("ol", "", "hp-findings");
    for (const f of h.findings) {
      const item = el("li");
      item.append(status(f.level === "failing" ? "bad" : "warn", `${f.level === "failing" ? "Failing" : "Under strain"}: ${f.subject} ${f.text}.`), el("small", "Next: " + f.next));
      list.append(item);
    }
    all.append(list);
    parts.push(all);
  }

  if (h.metrics.note) {
    const box = el("section", "", "plan-alert hp-metrics");
    box.setAttribute("role", "status");
    const copy = el("div");
    copy.append(el("p", h.metrics.note));
    for (const text of h.metrics.howTo || []) copy.append(text.startsWith("kubectl ") ? el("code", text) : el("p", text));
    box.append(copy);
    parts.push(box);
  }

  if (h.components.length) {
    const section = el("section", "", "ph-section");
    section.append(el("h2", h.platform ? `Components on ${h.platform}` : "Components in the cluster"));
    for (const c of h.components) section.append(componentCard(c, h.near.limit, h));
    parts.push(section);
  }

  if (h.nodes.length || h.nodesNote) {
    const section = el("section", "", "ph-section");
    section.append(el("h2", "Cluster nodes"), note("Every node of the cluster, with everything that runs on it, this project's or not."));
    if (h.nodes.length) {
      section.append(table("Cluster nodes", ["Node", "State", "Memory", "CPU", "Conditions"], h.nodes.map(n => [
        n.name,
        status(n.state.tone, n.state.text),
        measureView(n.memory, "node", h.near.node),
        measureView(n.cpu, "node", h.near.node),
        n.conditions.length ? n.conditions.map(text => el("small", text)) : "None reported",
      ])));
    }
    if (h.nodesNote) section.append(note(h.nodesNote));
    parts.push(section);
  }

  const gaps = el("details", "", "pp-more");
  gaps.append(el("summary", "What this view does not measure"));
  const list = el("ul", "", "pp-points hp-gaps");
  for (const g of h.notMeasured) {
    const item = el("li");
    item.append(el("strong", g.title + ": "), g.detail);
    list.append(item);
  }
  gaps.append(list);
  parts.push(gaps);

  const rules = el("details", "", "pp-more hp-rules");
  rules.append(el("summary", "How the verdict is decided"));
  const ruleList = el("ul", "", "pp-points");
  for (const text of h.rules) ruleList.append(el("li", text));
  rules.append(ruleList, el("p", h.platform ? `Read with ${h.tool} and nothing else:` : "Read with standard kubectl, the same on every cloud and nothing else:"));
  for (const command of h.commands) rules.append(el("code", command));
  parts.push(rules);
  return parts;
}

// The panel. href is the project page's address of a tab.
export function health(page, ctx, href) {
  const box = el("div", "", "pp-panel hp-panel");
  box.setAttribute("aria-live", "polite");
  async function read() {
    box.setAttribute("aria-busy", "true");
    const waiting = status("wait", "Reading the cluster…");
    // A second reading keeps the first in view until it has an answer.
    if (box.childElementCount) box.querySelector(".hp-read")?.replaceWith(waiting); else box.append(waiting);
    try {
      const h = await json("/local/projects/health?" + new URLSearchParams({ project: ctx.project, environment: page.environment.name }));
      box.replaceChildren(...draw(h, { ...ctx, href, again: read }));
    } catch {
      const failed = el("section", "", "hp-verdict");
      failed.append(status("warn", "Couldn't read the health of this project. The console did not answer."), button("Check again", read, "btn btn-small"));
      box.replaceChildren(failed);
    }
    box.removeAttribute("aria-busy");
  }
  read();
  return box;
}
