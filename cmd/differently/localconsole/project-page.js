// One project, for one of its environments: what it is for, what deploying
// creates or reuses, whether it is running, what it costs and what happened.
// The server works all of it out (console_project_page.go); this file draws.
import { button, iconMark, link, mark, planHref, signInButton, status } from "./cards.js";
import { el, json } from "./local-dom.js";
import { health } from "./project-health.js";
import { projectPath } from "./routes.js";
import { stacksEditor } from "./stacks.js";

export const projectTabs = [["", "Overview"], ["configuration", "Configuration"], ["deployments", "Deployments"], ["health", "Health"], ["costs", "Costs"], ["activity", "Activity & logs"]];

const groups = [
  ["apps", "Applications and APIs", "app"], ["sandboxes", "Sandboxes and execution pools", "sandboxes"],
  ["databases", "Databases", "database"], ["caches", "Caches", "cache"], ["infrastructure", "Infrastructure", "compute"],
];

const when = at => at ? new Date(at).toLocaleString([], { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" }) : "";
const money = (monthly, currency = "USD") => `${currency} ${Number(monthly).toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
const outcomeWords = { deployed: "Deployed", superseded: "Replaced by a later revision", failed: "Failed", "in-progress": "In progress", uninstalled: "Removed" };
const outcomeTone = { deployed: "good", superseded: "idle", failed: "bad", "in-progress": "wait" };
const revisionOutcome = r => r.status.startsWith("pending") ? "in-progress" : r.status;

// The address of a tab, keeping the environment and anything asked of the tab.
export function tabHref(project, view, environment, extra) {
  const query = new URLSearchParams({ ...(environment ? { environment } : {}), ...(extra || {}) });
  return projectPath(project, view) + (query.size ? "?" + query : "");
}

function fact(label, ...content) {
  const box = el("div", "", "pp-fact");
  box.append(el("span", label, "pp-label"), ...content);
  return box;
}

function note(text, cls = "pp-note") { return el("p", text, cls); }

// What one component costs, in a few words.
function costText(cost) {
  if (cost.missing) return "No price: " + cost.missing;
  if (cost.included) return "Included";
  return money(cost.monthly, cost.currency) + " / month";
}

function totalText(total) {
  const text = money(total.monthly, total.currency) + " / month";
  return total.missing.length ? text + " + unpriced" : text;
}

function missingNote(total) {
  if (!total.missing.length) return null;
  return note(`A subtotal: no price is known for ${total.missing.join(" or ")}. The other amounts are counted.`, "pp-note pp-warn");
}

// ---- Overview

function componentRow(page, ctx, c) {
  const row = el("article", "", "pp-component");
  row.dataset.component = c.id;
  const head = el("div", "", "pp-component-head");
  const title = el("div");
  title.append(el("h4", c.title), el("p", c.purpose));
  head.append(title);
  row.append(head);

  const facts = el("div", "", "pp-component-facts");
  facts.append(
    fact("Deploying this plan", el("strong", c.supplyText)),
    fact("Where and state", el("span", c.where), status(c.state.tone, c.state.text)),
    fact("Adds to the month", el("strong", costText(c.cost)), ...(c.cost.included ? [el("small", c.cost.included)] : c.cost.quantity ? [el("small", c.cost.quantity)] : [])),
  );
  row.append(facts);

  const points = el("ul", "", "pp-points");
  for (const text of c.notes.slice(1)) points.append(el("li", text));
  for (const text of c.unknown) {
    const item = el("li", "", "pp-unknown");
    item.append(el("strong", "Not known: "), text);
    points.append(item);
  }
  if (points.childElementCount) row.append(points);

  const more = el("details", "", "pp-more");
  more.append(el("summary", "How it is set up"), el("p", c.notes[0]));
  if (c.cost.basis) more.append(el("p", "Price basis: " + c.cost.basis));
  if (c.workloads.length) {
    more.append(el("p", "In the cluster: " + c.workloads.map(w => `${w.kind.toLowerCase()}/${w.name} (${w.ready} of ${w.desired} ready)`).join(", ") + "."));
    more.append(link("Recent events and logs", tabHref(ctx.project, "activity", ctx.environment, { component: c.id }), "btn btn-small"));
  }
  row.append(more);
  return row;
}

function overview(page, ctx) {
  const box = el("div", "", "pp-panel");
  const st = page.status, env = page.environment, costs = page.costs;
  const strip = el("div", "", "pp-strip");
  const seen = el("small", "Checked " + when(st.at));
  if (st.lastSeen) seen.textContent = `Last answer ${when(st.lastSeen.at)}: ${st.lastSeen.deployment === "none" ? "not deployed" : `${st.lastSeen.ready} of ${st.lastSeen.desired} replicas ready`}`;
  const cost = costs.deployed || costs.proposed;
  const latest = st.latest
    ? [status(outcomeTone[revisionOutcome(st.latest)] || "idle", `Revision ${st.latest.revision} · ${outcomeWords[revisionOutcome(st.latest)] || st.latest.status}`), el("small", when(st.latest.updated))]
    : [status("idle", st.deployment === "unknown" && st.reason !== "no-context" ? "Not known" : "None yet")];
  strip.append(
    fact("Environment", el("strong", env.name), el("small", [env.title, env.where].filter(Boolean).join(" · "))),
    fact("Status", status(st.headline.tone, st.headline.text), seen),
    fact("Estimated monthly cost", el("strong", totalText(cost)), el("small", costs.deployed ? "For what is deployed now" : "If this plan is deployed. Nothing is billed for it yet.")),
    fact("Latest deployment", ...latest),
  );
  box.append(strip);

  if (st.signIn) {
    const alert = el("div", "", "plan-alert");
    alert.setAttribute("role", "status");
    alert.append(el("p", "Sign in to read this cluster."), signInButton(st.signIn, ctx.redraw));
    box.append(alert);
  }
  if (st.latest && revisionOutcome(st.latest) === "failed") {
    const alert = el("div", "", "plan-alert");
    alert.setAttribute("role", "status");
    alert.append(el("p", `Revision ${st.latest.revision} failed.`), link("See what failed", tabHref(ctx.project, "activity", ctx.environment, { revision: st.latest.revision }), "btn btn-small"));
    box.append(alert);
  }
  if (costs.deployed && costs.difference) {
    const changed = costs.rows.filter(r => r.delta).map(r => `${r.title} (${r.delta})`).join(", ");
    const alert = el("div", "", "plan-alert pp-quiet");
    alert.append(el("p", `Applying the saved plan changes the estimate by ${costs.difference} / month: ${changed}.`), link("See the difference", tabHref(ctx.project, "costs", ctx.environment), "btn btn-small"));
    box.append(alert);
  }

  const section = el("section", "", "ph-section");
  const head = el("div", "", "ph-section-head");
  head.append(el("h2", "What you’re deploying"), nextStep(page, ctx) || link("Open configuration", tabHref(ctx.project, "configuration", ctx.environment), "btn"));
  section.append(head);
  for (const [id, title, glyph] of groups) {
    const members = page.components.filter(c => c.group === id);
    if (!members.length) continue;
    const group = el("section", "", "pp-group");
    const groupHead = el("h3");
    groupHead.append(iconMark(glyph), title);
    group.append(groupHead);
    for (const c of members) group.append(componentRow(page, ctx, c));
    section.append(group);
  }
  box.append(section);
  return box;
}

// ---- Deployments

function table(headers, rows, cls = "pp-table") {
  const wrap = el("div", "", "pp-table-wrap");
  const t = el("table", "", cls);
  const head = el("tr");
  for (const h of headers) { const th = el("th", h); th.scope = "col"; head.append(th); }
  const thead = el("thead"); thead.append(head);
  const body = el("tbody");
  for (const cells of rows) {
    const tr = el("tr");
    cells.forEach((cell, i) => {
      const td = el(i ? "td" : "th");
      if (!i) td.scope = "row";
      td.append(...(Array.isArray(cell) ? cell : [cell ?? ""]));
      tr.append(td);
    });
    body.append(tr);
  }
  t.append(thead, body);
  wrap.append(t);
  return wrap;
}

function deployments(page, ctx) {
  const box = el("div", "", "pp-panel");
  const st = page.status, env = page.environment;
  const strip = el("div", "", "pp-strip");
  const attempt = st.latest
    ? [status(outcomeTone[revisionOutcome(st.latest)] || "idle", `Revision ${st.latest.revision} · ${outcomeWords[revisionOutcome(st.latest)] || st.latest.status}`), el("small", [when(st.latest.updated), st.latest.description].filter(Boolean).join(" · "))]
    : [status("idle", st.deployment === "unknown" ? "Not known" : "No deployment yet")];
  const running = st.running
    ? [status("good", `Revision ${st.running.revision}`), el("small", [st.running.chart, "since " + when(st.running.updated)].filter(Boolean).join(" · "))]
    : [status("idle", st.deployment === "unknown" ? "Not known" : "Nothing running")];
  strip.append(
    fact("Environment", el("strong", env.name), el("small", env.title)),
    fact("Cloud and region", el("strong", env.where)),
    fact("Last attempt", ...attempt),
    fact("Running release", ...running),
  );
  box.append(strip);
  box.append(status(st.headline.tone, st.headline.text));
  if (st.lastSeen) box.append(note(`The last look that got an answer was ${when(st.lastSeen.at)}: ${st.lastSeen.deployment === "none" ? "not deployed" : `${st.lastSeen.deployment}, ${st.lastSeen.ready} of ${st.lastSeen.desired} replicas ready`}${st.lastSeen.revision ? `, revision ${st.lastSeen.revision}` : ""}.`));
  if (st.latest && st.running && st.latest.revision !== st.running.revision && revisionOutcome(st.latest) === "failed") {
    const alert = el("div", "", "plan-alert");
    alert.append(el("p", `Revision ${st.latest.revision} failed. Revision ${st.running.revision} is still the running release.`), link("See what failed", tabHref(ctx.project, "activity", ctx.environment, { revision: st.latest.revision }), "btn btn-small"));
    box.append(alert);
  }

  const ready = el("section", "", "ph-section");
  ready.append(el("h2", "Component readiness"));
  ready.append(table(["Component", "In the cluster", "State"], page.components.map(c => [
    c.title,
    c.workloads.length ? c.workloads.map(w => `${w.kind.toLowerCase()}/${w.name}`).join(", ") : "—",
    status(c.state.tone, c.state.text),
  ])));
  box.append(ready);

  const history = el("section", "", "ph-section");
  history.append(el("h2", "Revisions"));
  if (st.revisions.length) {
    history.append(note(`What Helm records for the release ${st.release}. A revision is one install or update.`));
    history.append(table(["Revision", "When", "Outcome", "Chart", "What Helm said", ""], st.revisions.map(r => [
      String(r.revision) + (st.running?.revision === r.revision ? " · running" : ""),
      when(r.updated),
      status(outcomeTone[revisionOutcome(r)] || "idle", outcomeWords[revisionOutcome(r)] || r.status),
      r.chart || "—",
      r.description || "—",
      link(revisionOutcome(r) === "failed" ? "See what failed" : "Events and logs", tabHref(ctx.project, "activity", ctx.environment, { revision: r.revision }), "btn btn-small"),
    ])));
  } else {
    history.append(note(st.deployment === "unknown" ? "The cluster could not be read, so its revisions are not known." : "Nothing has been deployed from this plan yet."));
  }
  box.append(history);
  return box;
}

// ---- Costs

function costs(page) {
  const box = el("div", "", "pp-panel");
  const c = page.costs;
  const strip = el("div", "", "pp-strip");
  strip.append(
    fact("Deployed now", el("strong", c.deployed ? totalText(c.deployed) : "Nothing to bill"), el("small", c.deployedNote)),
    fact("If this plan is applied", el("strong", totalText(c.proposed)), el("small", "The plan as it is saved on this machine.")),
    fact("Difference", el("strong", c.deployed ? (c.difference ? c.difference + " / month" : "No change") : "—"),
      el("small", c.deployed ? (c.difference ? "From: " + c.rows.filter(r => r.delta).map(r => r.title).join(", ") : "The saved plan costs what is deployed.") : "Calculated once something is deployed.")),
  );
  box.append(strip);
  const missing = missingNote(c.proposed);
  if (missing) box.append(missing);

  const by = el("section", "", "ph-section");
  by.append(el("h2", "By component"));
  by.append(table(["Component", "Quantity", "Rate", ...(c.deployed ? ["Deployed"] : []), "This plan", ...(c.deployed ? ["Change"] : [])], c.rows.map(r => {
    const p = r.proposed;
    const plan = el("div");
    plan.append(el("strong", costText(p)));
    if (p.included) plan.append(el("small", p.included));
    const change = el("div");
    if (r.delta) change.append(el("strong", r.delta, "pp-delta"));
    if (r.change) change.append(el("small", r.change));
    if (!r.delta && !r.change) change.append("—");
    return [r.title, p.quantity || "—", p.rate || "—", ...(c.deployed ? [r.deployed ? costText(r.deployed) : "Not deployed"] : []), plan, ...(c.deployed ? [change] : [])];
  })));
  const basis = el("details", "", "pp-more");
  basis.append(el("summary", "Pricing basis"));
  for (const r of c.rows) if (r.proposed.basis) basis.append(el("p", `${r.title}: ${r.proposed.basis}`));
  basis.append(el("p", "Shared infrastructure is counted once, under Compute: components that run on the cluster’s nodes add nothing of their own."));
  by.append(basis);
  box.append(by);

  if (c.alternatives.length) {
    const alt = el("section", "", "ph-section");
    alt.append(el("h2", "The same plan on each cloud"));
    const grid = el("div", "", "pp-alternatives");
    for (const a of c.alternatives) {
      const card = el("article", "", "pp-alternative");
      if (a.current) card.dataset.current = "";
      const head = el("div", "", "pp-alternative-head");
      const name = el("div");
      name.append(el("strong", a.title), el("small", a.region + (a.current ? " · this plan" : " · reference region")));
      head.append(mark(a.cloud), name);
      card.append(head, el("p", totalText(a.total), "pp-total"));
      const list = el("dl", "", "pp-lines");
      for (const r of a.rows) list.append(el("dt", r.title), el("dd", costText(r.proposed)));
      card.append(list);
      const compute = a.rows.find(r => r.id === "compute")?.proposed.quantity;
      if (compute) card.append(el("small", "Compute: " + compute, "pp-source"));
      const gap = missingNote(a.total);
      if (gap) card.append(gap);
      grid.append(card);
    }
    alt.append(grid);
    box.append(alt);
  }
  box.append(note(c.note));
  return box;
}

// ---- Activity & logs

function evidenceView(ev) {
  const box = el("div", "", "pp-evidence");
  if (ev.unavailable) {
    box.append(status("warn", ev.unavailable));
    if (ev.lastSeen) box.append(note(`Last answer ${when(ev.lastSeen.at)}: ${ev.lastSeen.deployment === "none" ? "not deployed" : `${ev.lastSeen.deployment}, ${ev.lastSeen.ready} of ${ev.lastSeen.desired} replicas ready`}.`));
    return box;
  }
  const lines = (title, items, empty) => {
    box.append(el("h4", title));
    if (!items.length) { box.append(note(empty || "Nothing to show.")); return; }
    const list = el("ol", "", "pp-lines-log");
    for (const item of items) {
      const row = el("li");
      if (item.level === "Warning") row.dataset.level = "warning";
      row.append(el("time", item.at ? when(item.at) : "no time"), el("span", item.source, "pp-source"), el("code", item.text));
      list.append(row);
    }
    box.append(list);
  };
  if (ev.helm) {
    lines("What Helm recorded", [{ at: ev.helm.updated, source: `Helm · revision ${ev.helm.revision} · ${ev.helm.status}`, text: ev.helm.description || "No description.", level: ev.helm.status === "failed" ? "Warning" : "" }]);
  }
  lines(ev.helm ? "Warnings from Kubernetes" : "Kubernetes events", ev.events, ev.eventsNote);
  lines("Application logs", ev.logs, ev.logsNote);
  return box;
}

function activity(page, ctx) {
  const box = el("div", "", "pp-panel");
  const asked = ctx.query.get("revision") ? { revision: ctx.query.get("revision") } : ctx.query.get("component") ? { component: ctx.query.get("component") } : null;
  const viewer = el("section", "", "ph-section pp-viewer");
  viewer.setAttribute("aria-live", "polite");
  async function show(what, label) {
    viewer.replaceChildren(el("h2", "Events and logs · " + label), status("wait", "Reading the cluster…"));
    try {
      const ev = await json("/local/projects/evidence?" + new URLSearchParams({ project: ctx.project, environment: page.environment.name, ...what }));
      viewer.replaceChildren(el("h2", "Events and logs · " + (ev.title || label)), note("Read from the cluster just now. Nothing here is stored."), evidenceView(ev));
    } catch { viewer.replaceChildren(el("h2", "Events and logs · " + label), status("warn", "Couldn’t read this. Try again.")); }
  }
  const pick = el("div", "", "ph-actions pp-pick");
  pick.append(el("span", "Open:", "pp-label"));
  for (const c of page.components.filter(c => c.workloads.length)) pick.append(button(c.title, () => show({ component: c.id }, c.title), "btn btn-small"));
  for (const r of page.status.revisions.slice(0, 3)) pick.append(button("Revision " + r.revision, () => show({ revision: r.revision }, "Revision " + r.revision), "btn btn-small"));
  if (pick.childElementCount > 1) box.append(pick);
  else box.append(note("Events and logs appear here once something from this plan runs in a cluster this machine can read."));
  box.append(viewer);
  if (asked) show(asked, asked.revision ? "Revision " + asked.revision : page.components.find(c => c.id === asked.component)?.title || "Component");

  const timeline = el("section", "", "ph-section");
  timeline.append(el("h2", "Timeline"), note("Kept on this machine beside the plan: each change to the plan, and each deployment Helm reports."));
  const list = el("ol", "", "pp-timeline");
  for (const e of page.activity) {
    const item = el("li");
    item.dataset.kind = e.kind;
    const tone = e.kind === "deployment" ? outcomeTone[e.outcome] || "idle" : e.kind === "removal" ? "warn" : "idle";
    const head = el("div", "", "pp-timeline-head");
    head.append(status(tone, e.title), el("time", when(e.at)), el("span", e.source, "pp-source"));
    item.append(head);
    if (e.detail) item.append(el("p", e.detail));
    if (e.changes?.length) {
      const changes = el("ul", "", "pp-points");
      for (const c of e.changes) {
        const price = c.delta ? ` · ${c.delta} / month` : "";
        changes.append(el("li", `${c.title}: ${c.from || "—"} → ${c.to || "—"}${price}`));
      }
      item.append(changes);
    }
    if (e.kind === "deployment") item.append(button(e.outcome === "failed" ? "See what failed" : "Events and logs", () => { show({ revision: e.revision }, "Revision " + e.revision); viewer.scrollIntoView({ block: "start" }); }, "btn btn-small"));
    list.append(item);
  }
  if (!page.activity.length) timeline.append(note("Nothing recorded yet."));
  timeline.append(list);
  box.append(timeline);
  return box;
}

// The page for a project with at least one environment. ctx carries the
// project's id, the tab, the query and a function that draws the page again.
// The one step that deploys what the plan still lacks: the cluster first,
// then what runs on it. Nothing once it is deployed, or when the plan has
// nothing to put on its cluster.
function nextStep(page, ctx) {
  const st = page.status;
  if (st.deployment === "deployed" || st.deployment === "failed" || st.deployment === "in-progress") return null;
  const cluster = page.environment.next === "infrastructure" && st.deployment === "unknown" && st.reason === "no-context";
  if (cluster) return link("Review infrastructure", planHref(ctx.plan), "btn-primary");
  if (ctx.plan.preset === "sandboxes") return null;
  if (ctx.plan.preset === "openwork") return link("Review and deploy", tabHref(ctx.project, "configuration", ctx.environment), "btn-primary");
  return link("Review services", planHref(ctx.plan), "btn-primary");
}

// Configuration: what this environment is set to, where that is written, and
// the editor for its application when it has one.
function configuration(page, ctx) {
  const panel = el("div", "", "pp-panel");
  const env = page.environment, plan = ctx.plan;
  const head = el("div", "", "ph-section-head");
  head.append(el("h2", "Configuration"));
  const next = nextStep(page, ctx);
  if (next && plan.preset !== "openwork") head.append(next);
  const lead = el("p", "", "pp-note");
  lead.append("Everything set for this environment is written in one setup file on this machine: ", el("code", env.file), ". Changing a setting changes that file; nothing is deployed until you review and apply it.");
  panel.append(head, lead);

  const set = el("dl", "", "pp-config-facts");
  for (const c of page.components) set.append(el("dt", c.title), el("dd", c.supplyText + " · " + c.where));
  panel.append(set);

  if (plan.preset !== "openwork") {
    const note = el("div", "", "empty-card");
    note.append(el("h3", "No application settings"), el("p", plan.preset === "sandboxes"
      ? "This environment came from a sandbox template: a cluster and the sandbox runtime. There is no application to configure. Its cluster is created from Review infrastructure."
      : "This environment runs supporting services chosen when its plan was saved. To run something different, add another plan to the project."));
    panel.append(note);
    return panel;
  }
  const section = el("section", "", "ph-section");
  const box = el("div", "", "pp-config");
  box.append(el("p", "Opening this environment’s setup file…", "tag"));
  section.append(el("h3", "Application settings"), note("The questions come from the application’s own chart. Review shows what Helm would change; Apply deploys it."), box);
  panel.append(section);
  // The editor works on the open setup file, so this environment's is opened first.
  fetch("/local/projects/plan-open", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ file: plan.file }) })
    .then(async response => {
      if (!response.ok) throw new Error((await response.json().catch(() => ({}))).problem || "Could not open this environment’s setup file.");
      if (box.isConnected) await stacksEditor(box).open();
    })
    .catch(e => { box.replaceChildren(el("p", e.message, "ph-note")); });
  return panel;
}

export function projectPanels(page, ctx) {
  const view = projectTabs.some(([id]) => id === ctx.view) ? ctx.view : "";
  const nav = el("nav", "", "pp-tabs");
  nav.setAttribute("aria-label", "Project");
  for (const [id, label] of projectTabs) {
    const tab = link(label, tabHref(ctx.project, id, ctx.environment));
    if (id === view) tab.setAttribute("aria-current", "page");
    nav.append(tab);
  }
  const panel = { "": overview, configuration, deployments, health: (page, ctx) => health(page, ctx, tabHref), costs, activity }[view](page, ctx);
  return [nav, panel];
}

// The environment selector: one name when there is one, a menu when several.
export function environmentPicker(page, ctx, go) {
  const box = el("label", "", "pp-environment");
  box.append(el("span", "Environment", "pp-label"));
  if (page.environments.length < 2) {
    box.append(el("strong", page.environment.name));
    return box;
  }
  const select = el("select");
  for (const env of page.environments) {
    const option = el("option", `${env.name} · ${env.where}`);
    option.value = env.name;
    option.selected = env.name === page.environment.name;
    select.append(option);
  }
  select.onchange = () => go(tabHref(ctx.project, ctx.view, select.value));
  box.append(select);
  return box;
}
