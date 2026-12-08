// One project and the one environment it runs in: what it is for, what
// deploying creates or reuses, whether what is saved is what runs, what it
// costs and what happened.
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
// A release is a Helm revision on a cluster, a version on a container service.
const releaseLabel = r => r.revision ? `Revision ${r.revision}` : `Version ${r.version}`;
const readyWords = (st, o) => `${o.ready} of ${o.desired} ${st.unit || "replicas ready"}`;
// One service on a container service: its count, or whether it is ready
// where a service is only ready or not.
const serviceWords = (st, w) => st.unit === "services ready" ? `${w.kind} ${w.name} (${w.ready ? "ready" : "not ready"})` : `${w.kind} ${w.name} (${w.ready} of ${w.desired} ${st.unit})`;

// The address of a tab, with anything asked of the tab.
export function tabHref(project, view, extra) {
  const query = new URLSearchParams(extra || {});
  return projectPath(project, view) + (query.size ? "?" + query : "");
}

function fact(label, ...content) {
  const box = el("div", "", "pp-fact");
  box.append(el("span", label, "pp-label"), ...content);
  return box;
}

function note(text, cls = "pp-note") { return el("p", text, cls); }

const clock = at => at ? new Date(at).toLocaleTimeString([], { hour: "numeric", minute: "2-digit", second: "2-digit" }) : "";

// What an update changes, one line each: settings, parts and the month.
function changeList(changes) {
  const list = el("ul", "", "pp-points pp-changes");
  for (const c of changes) list.append(el("li", `${c.title}: ${c.from || "—"} → ${c.to || "—"}${c.delta ? ` · ${c.delta} / month` : ""}`));
  return list;
}

// Whether what is saved is what runs, in words that do not need color.
const pendingWords = { none: ["idle", "Not deployed yet"], matches: ["good", "Running what is saved"], changed: ["warn", "Changes not deployed"], unknown: ["idle", "Not known"] };

function savedFact(page) {
  const pd = page.pending;
  if (page.run?.state === "running") return fact("Saved and running", status("wait", "Deploying the saved changes"), el("small", "The page follows it as it runs."));
  const [tone, text] = pendingWords[pd?.state] || pendingWords.unknown;
  return fact("Saved and running", status(tone, text), el("small", pd?.text || "Not known."));
}

// Changes saved but not deployed: one action, review and deploy them.
function pendingAlert(page, ctx) {
  const pd = page.pending;
  if (pd?.state !== "changed" || page.run?.state === "running") return null;
  const alert = el("div", "", "plan-alert pp-pending");
  alert.setAttribute("role", "status");
  const text = el("div");
  text.append(el("p", pd.text), changeList(pd.changes));
  if (pd.difference) text.append(note(`Deploying them changes the estimate by ${pd.difference} / month.`));
  alert.append(text, link("Review and deploy", tabHref(ctx.project, "configuration", { review: "1" }), "btn-primary"));
  return alert;
}

// An update this console is running for the project, step by step; or the
// last one, when it stopped before Helm recorded anything.
function runAlert(page, ctx) {
  const r = page.run, st = page.status;
  if (!r) return null;
  if (r.state === "running") {
    const alert = el("div", "", "plan-alert pp-run");
    alert.setAttribute("role", "status");
    const step = r.steps.find(x => x.state === "running");
    const done = r.steps.filter(x => x.state === "done" || x.state === "skipped").length;
    const at = step ? r.steps.indexOf(step) + 1 : done;
    alert.append(el("p", `Deploying the saved changes to ${page.environment.where}: step ${Math.max(at, 1)} of ${r.steps.length}, ${(step || r.steps[0]).title.toLowerCase()}. ${(step?.detail || "")}`.trim()));
    return alert;
  }
  const helmFailed = st.latest && revisionOutcome(st.latest) === "failed";
  if (r.state !== "failed" || helmFailed || (st.latest && new Date(st.latest.updated) > new Date(r.finished))) return null;
  const alert = el("div", "", "plan-alert");
  alert.setAttribute("role", "status");
  const stop = r.stopped || {};
  alert.append(el("p", `The last update stopped${stop.title ? " at " + stop.title.toLowerCase() : ""}, before anything was deployed: ${stop.problem || "no reason was given."} ${stop.fix || ""}`.trim()),
    link("Open configuration", tabHref(ctx.project, "configuration"), "btn btn-small"));
  return alert;
}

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
    fact("Where and state", el("span", c.where), ...(c.state.text ? [status(c.state.tone, c.state.text)] : [])),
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
  if (c.workloads.length && page.status.unit) {
    more.append(el("p", `On ${page.status.platform}: ` + c.workloads.map(w => serviceWords(page.status, w)).join(", ") + "."));
  } else if (c.workloads.length) {
    more.append(el("p", "In the cluster: " + c.workloads.map(w => `${w.kind.toLowerCase()}/${w.name} (${w.ready} of ${w.desired} ready)`).join(", ") + "."));
    more.append(link("Recent events and logs", tabHref(ctx.project, "activity", { component: c.id }), "btn btn-small"));
  }
  row.append(more);
  return row;
}

function overview(page, ctx) {
  const box = el("div", "", "pp-panel");
  const st = page.status, costs = page.costs;
  const strip = el("div", "", "pp-strip");
  const seen = el("small", "Checked " + when(st.at));
  if (st.lastSeen) seen.textContent = `Last answer ${when(st.lastSeen.at)}: ${st.lastSeen.deployment === "none" ? "not deployed" : readyWords(st, st.lastSeen)}`;
  const cost = costs.deployed || costs.proposed;
  const latest = st.latest
    ? [status(outcomeTone[revisionOutcome(st.latest)] || "idle", `${releaseLabel(st.latest)} · ${outcomeWords[revisionOutcome(st.latest)] || st.latest.status}`), el("small", when(st.latest.updated))]
    : [status("idle", st.deployment === "unknown" && st.reason !== "no-context" ? "Not known" : "None yet")];
  strip.append(
    fact("Status", status(st.headline.tone, st.headline.text), seen),
    savedFact(page),
    fact("Estimated monthly cost", el("strong", totalText(cost)), el("small", costs.deployed ? "For what is deployed now" : "If this plan is deployed. Nothing is billed for it yet.")),
    fact("Latest deployment", ...latest),
  );
  box.append(strip);
  for (const alert of [runAlert(page, ctx), pendingAlert(page, ctx)]) if (alert) box.append(alert);

  if (st.signIn) {
    const alert = el("div", "", "plan-alert");
    alert.setAttribute("role", "status");
    alert.append(el("p", st.platform ? `Sign in to read what runs on ${st.platform}.` : "Sign in to read this cluster."), signInButton(st.signIn, ctx.redraw));
    box.append(alert);
  }
  // The status already says it failed; the alert is for the way to its
  // events and logs, which a container service's release has none of here.
  if (st.latest?.revision && revisionOutcome(st.latest) === "failed") {
    const alert = el("div", "", "plan-alert");
    alert.setAttribute("role", "status");
    alert.append(el("p", `Revision ${st.latest.revision} failed.`), link("See what failed", tabHref(ctx.project, "activity", { revision: st.latest.revision }), "btn btn-small"));
    box.append(alert);
  }
  if (costs.deployed && costs.difference && page.pending?.state !== "changed") {
    const changed = costs.rows.filter(r => r.delta).map(r => `${r.title} (${r.delta})`).join(", ");
    const alert = el("div", "", "plan-alert pp-quiet");
    alert.append(el("p", `Applying the saved plan changes the estimate by ${costs.difference} / month: ${changed}.`), link("See the difference", tabHref(ctx.project, "costs"), "btn btn-small"));
    box.append(alert);
  }

  const section = el("section", "", "ph-section");
  const head = el("div", "", "ph-section-head");
  head.append(el("h2", "What you’re deploying"), nextStep(page, ctx) || link("Open configuration", tabHref(ctx.project, "configuration"), "btn"));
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
    ? [status(outcomeTone[revisionOutcome(st.latest)] || "idle", `${releaseLabel(st.latest)} · ${outcomeWords[revisionOutcome(st.latest)] || st.latest.status}`), el("small", [when(st.latest.updated), st.latest.description].filter(Boolean).join(" · "))]
    : [status("idle", st.deployment === "unknown" ? "Not known" : "No deployment yet")];
  const running = st.running
    ? [status("good", releaseLabel(st.running)), el("small", [st.running.chart, st.running.updated ? "since " + when(st.running.updated) : ""].filter(Boolean).join(" · "))]
    : [status("idle", st.deployment === "unknown" ? "Not known" : "Nothing running")];
  strip.append(
    fact("Where it runs", el("strong", env.where), el("small", env.title)),
    savedFact(page),
    fact("Last attempt", ...attempt),
    fact("Running release", ...running),
  );
  box.append(strip);
  const run = runAlert(page, ctx);
  if (run) box.append(run);
  box.append(status(st.headline.tone, st.headline.text));
  if (st.lastSeen) box.append(note(`The last look that got an answer was ${when(st.lastSeen.at)}: ${st.lastSeen.deployment === "none" ? "not deployed" : `${st.lastSeen.deployment}, ${readyWords(st, st.lastSeen)}`}${st.lastSeen.revision ? `, revision ${st.lastSeen.revision}` : st.lastSeen.version ? `, version ${st.lastSeen.version}` : ""}.`));
  if (st.latest?.revision && st.running && revisionOutcome(st.latest) === "failed") {
    const alert = el("div", "", "plan-alert");
    alert.append(el("p", `Revision ${st.latest.revision} failed. Revision ${st.running.revision} is still the running release.`), link("See what failed", tabHref(ctx.project, "activity", { revision: st.latest.revision }), "btn btn-small"));
    box.append(alert);
  }

  const ready = el("section", "", "ph-section");
  ready.append(el("h2", "Component readiness"));
  ready.append(table(["Component", page.runsOn && !page.runsOn.kubernetes ? "Running" : "In the cluster", "State"], page.components.map(c => [
    c.title,
    c.workloads.length ? c.workloads.map(w => st.unit ? `${w.kind} ${w.name}` : `${w.kind.toLowerCase()}/${w.name}`).join(", ") : "—",
    c.state.text ? status(c.state.tone, c.state.text) : "—",
  ])));
  box.append(ready);

  const history = el("section", "", "ph-section");
  history.append(el("h2", st.platform ? "Releases" : "Revisions"));
  if (st.revisions.length && st.platform) {
    history.append(note(`What ${st.platform} says of the release: the version the last apply tried, and the one serving. It keeps no older history here; the timeline under Activity keeps what this machine saw.`));
    history.append(table(["Version", "When", "Outcome", "Detail"], st.revisions.map(r => [
      r.version + (st.running?.version === r.version && revisionOutcome(r) === "deployed" ? " · running" : ""),
      r.updated ? when(r.updated) : "—",
      status(outcomeTone[revisionOutcome(r)] || "idle", outcomeWords[revisionOutcome(r)] || r.status),
      r.description || "—",
    ])));
  } else if (st.revisions.length) {
    history.append(note(`What Helm records for the release ${st.release}. A revision is one install or update.`));
    history.append(table(["Revision", "When", "Outcome", "Chart", "What Helm said", ""], st.revisions.map(r => [
      String(r.revision) + (st.running?.revision === r.revision ? " · running" : ""),
      when(r.updated),
      status(outcomeTone[revisionOutcome(r)] || "idle", outcomeWords[revisionOutcome(r)] || r.status),
      r.chart || "—",
      r.description || "—",
      link(revisionOutcome(r) === "failed" ? "See what failed" : "Events and logs", tabHref(ctx.project, "activity", { revision: r.revision }), "btn btn-small"),
    ])));
  } else {
    history.append(note(st.deployment === "unknown" ? (st.reason === "platform" ? `This page does not read ${st.platform} yet.` : st.platform ? `${st.platform} could not be read, so what is deployed there is not known.` : "The cluster could not be read, so its revisions are not known.") : "Nothing has been deployed from this plan yet."));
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
  basis.append(el("p", !page.runsOn || page.runsOn.kubernetes
    ? "Shared infrastructure is counted once, under Compute: components that run on the cluster’s nodes add nothing of their own."
    : "What the application’s services use is counted once, under Compute."));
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
      if (a.runsOn) card.append(el("small", a.runsOn, "pp-source"));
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
    if (ev.lastSeen) box.append(note(`Last answer ${when(ev.lastSeen.at)}: ${ev.lastSeen.deployment === "none" ? "not deployed" : `${ev.lastSeen.deployment}, ${ev.lastSeen.ready} of ${ev.lastSeen.desired} ready`}.`));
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
      const ev = await json("/local/projects/evidence?" + new URLSearchParams({ project: ctx.project, ...what }));
      viewer.replaceChildren(el("h2", "Events and logs · " + (ev.title || label)), note("Read from the cluster just now. Nothing here is stored."), evidenceView(ev));
    } catch { viewer.replaceChildren(el("h2", "Events and logs · " + label), status("warn", "Couldn’t read this. Try again.")); }
  }
  const st = page.status;
  const pick = el("div", "", "ph-actions pp-pick");
  pick.append(el("span", "Open:", "pp-label"));
  if (!st.platform) {
    for (const c of page.components.filter(c => c.workloads.length)) pick.append(button(c.title, () => show({ component: c.id }, c.title), "btn btn-small"));
    for (const r of st.revisions.slice(0, 3)) pick.append(button("Revision " + r.revision, () => show({ revision: r.revision }, "Revision " + r.revision), "btn btn-small"));
  }
  if (pick.childElementCount > 1) box.append(pick);
  else if (st.platform) box.append(note(`The logs of a stack on ${st.platform} are in ${st.logs || "its cloud’s own logging"}, which this page does not read yet.`));
  else box.append(note("Events and logs appear here once something from this plan runs in a cluster this machine can read."));
  box.append(viewer);
  if (asked) show(asked, asked.revision ? "Revision " + asked.revision : page.components.find(c => c.id === asked.component)?.title || "Component");

  const timeline = el("section", "", "ph-section");
  timeline.append(el("h2", "Timeline"), note(`Kept on this machine beside the plan: each change to the plan, and each deployment ${st.platform ? st.platform + " shows" : "Helm reports"}.`));
  const list = el("ol", "", "pp-timeline");
  for (const e of page.activity) {
    const item = el("li");
    item.dataset.kind = e.kind;
    const tone = e.kind === "deployment" ? outcomeTone[e.outcome] || "idle" : e.kind === "removal" ? "warn" : "idle";
    const head = el("div", "", "pp-timeline-head");
    head.append(status(tone, e.title), el("time", when(e.at)), el("span", e.source, "pp-source"));
    item.append(head);
    if (e.detail) item.append(el("p", e.detail));
    if (e.changes?.length) item.append(changeList(e.changes));
    if (e.kind === "deployment" && e.revision) item.append(button(e.outcome === "failed" ? "See what failed" : "Events and logs", () => { show({ revision: e.revision }, "Revision " + e.revision); viewer.scrollIntoView({ block: "start" }); }, "btn btn-small"));
    list.append(item);
  }
  if (!page.activity.length) timeline.append(note("Nothing recorded yet."));
  timeline.append(list);
  box.append(timeline);
  return box;
}

// The page for a project with its environment. ctx carries the project's id,
// the tab, the query, the plan, a function that draws the page again and one
// that goes to another address.
// The one step that deploys what the plan still lacks: the cluster or the
// network first, then what runs there. Nothing once it is deployed, or when
// the plan has nothing to put on its cluster. A stack on a container service
// is not read here, and apply needs the target's network first, so its first
// step is the infrastructure, which says when there is nothing to change.
function nextStep(page, ctx) {
  const st = page.status;
  if (st.deployment === "deployed" || st.deployment === "failed" || st.deployment === "in-progress") return null;
  const cluster = page.environment.next === "infrastructure" && (st.platform || st.deployment === "unknown" && st.reason === "no-context");
  if (cluster) return link("Review infrastructure", planHref(ctx.plan), "btn-primary");
  if (ctx.plan.preset === "sandboxes") return null;
  if (ctx.plan.preset === "openwork") return link("Review and deploy", tabHref(ctx.project, "configuration", { review: "1" }), "btn-primary");
  return link("Review services", planHref(ctx.plan), "btn-primary");
}

async function post(path, body) {
  const response = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const out = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(out.problem || out.error || "That did not work. Try again.");
  return out;
}

const accountWords = { gcp: "Google Cloud project", aws: "AWS account", azure: "Azure subscription" };
const cloudWords = { gcp: "Google Cloud", aws: "AWS", azure: "Azure" };

// Where it runs: a form until anything exists there, then a fixed line.
function wherePanel(page, ctx) {
  const env = page.environment;
  const section = el("section", "", "ph-section pp-where-panel");
  section.append(el("h3", "Where it runs"));
  if (env.locked) {
    section.append(el("p", env.line, "pp-where-fixed"), note(env.lockedWhy));
    return section;
  }
  if (!env.cloud && !env.context) {
    section.append(el("p", env.line), note("This plan names no cluster of its own: where it runs is set in its setup file."));
    return section;
  }
  // A stack on a container service has no cluster to name.
  const onCluster = !page.runsOn || page.runsOn.kubernetes;
  section.append(note(env.cloud
    ? `Until something is created there, the ${onCluster ? "account, region and cluster" : "account and region"} can change. The cloud stays ${cloudWords[env.cloud] || env.cloud}: for another cloud, start a new project from the same template.`
    : "Until something is deployed there, the cluster can change. Once deployed, where it runs is fixed."));
  const form = el("form", "", "pp-where-form");
  const fields = env.cloud
    ? [["account", accountWords[env.cloud] || "Account", env.account], ["location", "Region", env.location], ...(onCluster ? [["cluster", "Cluster name", env.cluster]] : [])]
    : [["context", "kubectl context", env.context]];
  for (const [name, label, value] of fields) {
    const row = el("label", "", "pp-where-field");
    const input = el("input");
    Object.assign(input, { name, value: value || "", required: true, spellcheck: false, autocomplete: "off" });
    input.setAttribute("autocapitalize", "off");
    row.append(el("span", label, "pp-label"), input);
    form.append(row);
  }
  const save = el("button", "Save where it runs", "btn");
  save.type = "submit";
  const said = el("span", "", "tag");
  said.setAttribute("role", "status");
  const actions = el("div", "", "ph-actions");
  actions.append(save, said);
  form.append(actions);
  form.onsubmit = async event => {
    event.preventDefault();
    save.disabled = true;
    said.textContent = "Saving…";
    try {
      await post("/local/projects/where", { project: ctx.project, ...Object.fromEntries(new FormData(form)) });
      ctx.redraw();
    } catch (e) { said.textContent = e.message; save.disabled = false; }
  };
  section.append(form);
  return section;
}

// What deploying the saved plan would change, kept current as settings are
// written below it.
function pendingPanel(page) {
  const box = el("section", "", "ph-section pp-update");
  box.setAttribute("aria-live", "polite");
  const pd = page.pending;
  if (page.run?.state === "running") {
    box.append(el("h3", "Deploying"), status("wait", "The saved changes are being deployed. The steps are below; the page follows them."));
    return box;
  }
  if (pd?.state === "changed") {
    box.append(el("h3", "What this update changes"), el("p", pd.text), changeList(pd.changes));
    box.append(note(pd.difference ? `Monthly cost: ${pd.difference} / month once deployed.` : "Monthly cost: no change."));
    box.append(note(!page.runsOn || page.runsOn.kubernetes
      ? "Review below shows what Helm would change. Apply deploys it to " + page.environment.where + " as a new revision."
      : "Review below shows what apply would change. Apply deploys it to " + page.environment.where + "."));
    return box;
  }
  box.append(el("h3", "Saved and deployed"));
  const [tone, text] = pendingWords[pd?.state] || pendingWords.unknown;
  box.append(status(tone, text), note(pd?.text || "Not known."));
  if (pd?.state === "matches") box.append(note("Change a setting below to start an update. Nothing is deployed until you review and apply it."));
  return box;
}

// Configuration: where it runs, what deploying would change, and the editor
// for its application when it has one.
function configuration(page, ctx) {
  const panel = el("div", "", "pp-panel");
  const env = page.environment, plan = ctx.plan;
  const head = el("div", "", "ph-section-head");
  head.append(el("h2", "Configuration"));
  const next = nextStep(page, ctx);
  if (next && plan.preset !== "openwork") head.append(next);
  const lead = el("p", "Everything set for this project is written in one setup file on this machine. Changing a setting changes that file; nothing is deployed until you review and apply it.", "pp-note");
  const file = el("details", "", "pp-more");
  file.append(el("summary", "Where the setup file is"), el("p", "", "pp-note"));
  file.lastChild.append(el("code", env.file));
  panel.append(head, lead, file, wherePanel(page, ctx));

  const set = el("dl", "", "pp-config-facts");
  for (const c of page.components) set.append(el("dt", c.title), el("dd", c.supplyText + " · " + c.where));
  panel.append(set);

  if (plan.preset !== "openwork") {
    const empty = el("div", "", "empty-card");
    empty.append(el("h3", "No application settings"), el("p", plan.preset === "sandboxes"
      ? "This project came from a sandbox template: a cluster and the sandbox runtime. There is no application to configure. Its cluster is created from Review infrastructure."
      : "This project runs supporting services chosen when its plan was saved. To run something different, start a new project."));
    panel.append(empty);
    return panel;
  }
  let pending = pendingPanel(page);
  panel.append(pending);
  const section = el("section", "", "ph-section");
  const box = el("div", "", "pp-config");
  box.append(el("p", "Opening this project’s setup file…", "tag"));
  section.append(el("h3", "Application settings"), note(`The questions come from the application’s own chart. Review shows what ${!page.runsOn || page.runsOn.kubernetes ? "Helm" : "apply"} would change; Apply deploys it.`), box);
  panel.append(section);
  // A setting written below changes what the update would do: say so above.
  function redrawPending(next) {
    if (!next?.environment || !pending.isConnected) return;
    const fresh = pendingPanel(next);
    pending.replaceWith(fresh);
    pending = fresh;
    // Where it runs, under the project's name, follows Run it on below.
    const runsOn = document.querySelector(".pp-runs-on");
    if (runsOn && next.runsOn) runsOn.replaceWith(runsOnLine(next.runsOn));
  }
  async function refresh() {
    redrawPending(await json("/local/projects/page?" + new URLSearchParams({ project: ctx.project })).catch(() => null));
  }
  ctx.changed = redrawPending;
  const hooks = {
    fixedWhere: "Where this project runs, above.",
    // The project's name has where its stack runs, and why, under it.
    runsOnAbove: true,
    // The review says what the project is estimated to cost.
    cost: page.costs ? totalText(page.costs.proposed) : "",
    written: refresh,
    // Once Apply starts, the project's pages follow the new revision.
    applying: () => ctx.go(tabHref(ctx.project, "deployments")),
  };
  // The editor works on the open setup file, so this project's is opened first.
  post("/local/projects/plan-open", { file: plan.file })
    .then(async () => {
      if (!box.isConnected) return;
      const editor = stacksEditor(box, hooks);
      await editor.open();
      if (ctx.query.get("review")) editor.review();
    })
    .catch(e => { box.replaceChildren(el("p", e.message || "Could not open this project’s setup file.", "ph-note")); });
  return panel;
}

export function projectPanels(page, ctx) {
  const view = projectTabs.some(([id]) => id === ctx.view) ? ctx.view : "";
  const nav = el("nav", "", "pp-tabs");
  nav.setAttribute("aria-label", "Project");
  for (const [id, label] of projectTabs) {
    const tab = link(label, tabHref(ctx.project, id));
    if (id === view) tab.setAttribute("aria-current", "page");
    nav.append(tab);
  }
  const panel = { "": overview, configuration, deployments, health: (page, ctx) => health(page, ctx, tabHref), costs, activity }[view](page, ctx);
  return [nav, panel];
}

// The fixed line under the project's name: where it runs, and whether it is
// deployed there.
export function environmentLine(page) {
  const line = el("p", "", "pp-where");
  line.append(mark(page.environment.cloud || page.environment.provider || "cluster"), el("span", page.environment.line || page.environment.where));
  if (!page.runsOn) return line;
  const wrap = el("div", "", "pp-where-wrap");
  wrap.append(line, runsOnLine(page.runsOn));
  return wrap;
}

// Where the stack runs and why, in one line. The rule's own words, as diff
// prints them, stay under details.
export function runsOnLine(r) {
  const box = el("div", "", "pp-runs-on");
  const head = el("p", "");
  if (r.refused) {
    box.classList.add("pp-runs-on-refused");
    head.append(el("strong", r.title), el("span", " · " + r.why));
  } else {
    head.append(el("span", "Runs on ", "pp-runs-on-label"), el("strong", r.title));
    if (r.joins) head.append(el("span", ", " + r.joins));
    head.append(el("span", " · " + r.why));
  }
  const more = el("details", "");
  more.append(el("summary", r.refused ? "As differently apply says it" : "As differently diff says it"), el("code", r.refused ? r.refusal : r.line));
  box.append(head, more);
  return box;
}

// Plans saved for the project before a project had one environment. Each can
// become a project of its own; the page reads only the project's environment.
export function othersNotice(page, project, go) {
  if (!page.others?.length) return null;
  const box = el("section", "", "plan-alert pp-others");
  const text = el("div");
  text.append(el("p", `${page.others.length === 1 ? "Another plan was" : page.others.length + " other plans were"} saved for this project before a project had one environment. This page reads only ${page.environment.name}.`));
  const list = el("ul", "", "pp-points");
  for (const other of page.others) {
    const row = el("li");
    const said = el("span", "", "tag");
    said.setAttribute("role", "status");
    const move = button("Make it its own project", async () => {
      move.disabled = true;
      said.textContent = "Creating the project…";
      try {
        const created = await post("/v1/projects", { name: other.name, ...(project.orgId ? { orgId: project.orgId } : {}) });
        await post("/local/projects/plan-move", { file: other.file, projectId: created.id });
        go(projectPath(created.id));
      } catch (e) { said.textContent = e.message; move.disabled = false; }
    }, "btn btn-small");
    row.append(el("strong", other.name), " · " + (other.line || other.where) + " ", move, said);
    list.append(row);
  }
  text.append(list);
  box.append(text);
  return box;
}
