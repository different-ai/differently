// Shared by the CLI, the built-in dashboard and the hosted console.
import { escape, poolUsageFacts, runningMetrics, runningRows } from "./usage.js";
import { screenReadings, statusReading } from "./webmcp.js";
import { hasScope } from "./navigation.js";

const paths = {
  services: '<rect x="3" y="4" width="18" height="6" rx="2"/><rect x="3" y="14" width="18" height="6" rx="2"/><path d="M7 7h.1M7 17h.1"/>',
  store: '<ellipse cx="12" cy="5" rx="8" ry="3"/><path d="M4 5v14c0 4 16 4 16 0V5M4 12c0 4 16 4 16 0"/>',
  pools: '<path d="m12 3 8.5 5v9L12 22l-8.5-5V8zM4 8l8 5 8-5m-8 5v9"/>',
  openwork: '<rect x="3" y="4" width="18" height="14" rx="4"/><path d="m7 18-1 3 5-3M8 10h8"/>',
  refresh: '<path d="M20 7v5h-5M4 17v-5h5"/><path d="M6 7a7 7 0 0 1 12-1l2 4M4 14l2 4a7 7 0 0 0 12-1"/>',
};
function icon(name) {
  return `<svg aria-hidden="true" viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">${paths[name]}</svg>`;
}

function pill(label) {
  const tone = { Answering: "good", Ready: "good", Healthy: "good", Degraded: "warn", Unavailable: "bad", "Check failed": "bad" }[label] || "neutral";
  return `<span class="ds-pill ${tone}">${escape(label)}</span>`;
}
const facts = (rows) => `<dl class="ds-facts">${rows.filter(([, v]) => v !== undefined && v !== "").map(([k, v]) => `<dt>${escape(k)}</dt><dd>${escape(v)}</dd>`).join("")}</dl>`;
function service(id, glyph, name, role, state, rows) {
  return `<details class="ds-service" data-resource="${escape(id)}"><summary><i class="ds-caret"></i>${icon(glyph)}<strong>${name}</strong><span class="ds-role">${escape(role)}</span>${pill(state)}</summary>${facts(rows)}</details>`;
}

function slotMeter(used, limit, label) {
  const text = `${used} of ${limit} configured slots occupied`;
  return `<meter class="ds-meter" aria-label="${escape(label)}" aria-valuetext="${escape(text)}" min="0" max="${limit}" value="${Math.min(used, limit)}">${escape(text)}</meter>`;
}

function poolCard(p, usage) {
  const health = { healthy: "Healthy", degraded: "Degraded", unavailable: "Unavailable" }[p.health] || "Unknown";
  const placement = p.draining ? "Draining" : p.enabled ? "Enabled" : "Disabled";
  const capacity = p.capacity;
  const rows = [["Placement", { Draining: "Existing sandboxes stay. New sandboxes go elsewhere.", Enabled: "May receive new sandboxes when policy and capacity allow.", Disabled: "Excluded from new placements." }[placement]],
    ["Occupied slots", p.active ?? "Not reported"], ["Slot limit", p.maxConcurrency || "No reported limit"], ...poolUsageFacts(usage, p.costModel)];
  if (capacity?.bounded) {
    if (capacity.totalCPU > 0) rows.push(["Free CPU", `${capacity.freeCPU ?? 0} of ${capacity.totalCPU} vCPU`]);
    if (capacity.totalMemoryMiB > 0) rows.push(["Free memory", `${(capacity.freeMemoryMiB ?? 0).toLocaleString()} of ${capacity.totalMemoryMiB.toLocaleString()} MiB`]);
    if (capacity.nodes > 0) rows.push(["Nodes", capacity.nodes]);
  }
  if (!(capacity?.bounded && (capacity.totalCPU > 0 || capacity.totalMemoryMiB > 0))) {
    rows.push(["Provider capacity", "CPU and memory totals are not reported."]);
  }
  if (p.checkedAt && !p.checkedAt.startsWith("0001-")) rows.push(["Health checked", new Date(p.checkedAt).toLocaleString()]);
  return `<article class="ds-pool"><div class="ds-pool-head"><span class="ds-pool-icon">${icon("pools")}</span><h3>${escape(p.pool)}</h3>${pill(health)}</div>
    <p>${[p.adapter, p.trust, p.region].filter(Boolean).map(escape).join(" · ")}</p>
    <div class="ds-load"><span class="ds-placement">${placement}</span>${p.active != null ? `<span>${escape(p.active)}${p.maxConcurrency ? " / " + escape(p.maxConcurrency) : ""} slot${(p.maxConcurrency || p.active) === 1 ? "" : "s"} occupied</span>` : ""}</div>
    ${p.maxConcurrency > 0 && p.active != null ? slotMeter(p.active, p.maxConcurrency, `Occupied slots on ${p.pool}`) : ""}
    <details data-resource="pool/${escape(p.pool)}"><summary><i class="ds-caret"></i>Provider details</summary>${facts(rows)}</details></article>`;
}

export function poolMetrics(pools) {
  const count = (field, value) => pools.filter(p => p[field] === value).length;
  const total = (field) => pools.reduce((n, pool) => n + pool[field], 0).toLocaleString();
  const knownSlots = pools.every(p => Number.isInteger(p.active));
  const limited = pools.filter(p => p.maxConcurrency > 0 && Number.isInteger(p.active));
  const meter = limited.length ? {
    occupied: limited.reduce((n, p) => n + p.active, 0),
    limit: limited.reduce((n, p) => n + p.maxConcurrency, 0),
    pools: limited.length,
  } : undefined;
  const regions = [...new Set(pools.map(p => p.region).filter(Boolean))].sort();
  const healthCounts = new Map();
  for (const p of pools) {
    const health = p.health || "unknown";
    if (health !== "healthy") healthCounts.set(health, (healthCounts.get(health) || 0) + 1);
  }
  return [
    { label: "Visible pools", value: pools.length.toLocaleString(),
      detail: `${count("trust", "private")} private · ${count("trust", "external")} external` },
    { label: "Healthy pools", value: count("health", "healthy").toLocaleString(),
      detail: healthCounts.size ? [...healthCounts].map(([h, n]) => `${n} ${h}`).join(" · ") : (pools.length ? "All reporting healthy" : "No visible pools") },
    { label: "Occupied slots", value: knownSlots ? total("active") : "—",
      meter, detail: meter ? (limited.length === pools.length ? `of ${meter.limit} configured slot${meter.limit === 1 ? "" : "s"}${meter.occupied >= meter.limit ? " · Full" : ""}` : `${meter.occupied} of ${meter.limit} slots across ${limited.length} of ${pools.length} pools`)
        : !pools.length ? "No visible pools" : knownSlots ? "No reported slot limit" : "Occupancy not reported" },
    { label: "Reported regions", value: regions.length ? regions.length.toLocaleString() : "—",
      detail: regions.length ? regions.join(" · ") : "No region reported" },
  ];
}

// Two browser observations, held only while this summary is mounted.
export function observedLoad(s, at) {
  if (!s.keyId || !(s.installation || s.url) || s.problem) return undefined;
  const pools = s.poolProblem ? undefined : s.pools;
  const rows = runningRows(s.usage);
  return {
    at, identity: JSON.stringify([s.url, s.installation, s.keyId]),
    inventory: pools && JSON.stringify(pools.map(p => p.pool).sort()),
    occupied: pools?.every(p => Number.isInteger(p.active)) ? pools.reduce((n, p) => n + p.active, 0) : undefined,
    running: rows?.reduce((n, l) => n + l.poolDetails.running, 0),
  };
}

export function recentChange(before, after) {
  if (!before || !after || before.identity !== after.identity || after.at < before.at) return undefined;
  const rows = [];
  function compare(label, previous, current) {
    if (previous === undefined || current === undefined) return;
    const diff = current - previous;
    const delta = diff ? (diff > 0 ? "+" : "−") + Math.abs(diff).toLocaleString() : "no change";
    rows.push([label, `${previous.toLocaleString()} → ${current.toLocaleString()} (${delta})`]);
  }
  if (before.inventory === after.inventory) compare("Occupied slots", before.occupied, after.occupied);
  compare("Running sandboxes", before.running, after.running);
  if (rows.length) return { from: before.at, to: after.at, rows };
}

function readingInterval(from, to) {
  const ms = to - from;
  const [unit, divisor] = ms < 1000 ? ["millisecond", 1] : ms < 60000 ? ["second", 1000] : ms < 3600000 ? ["minute", 60000] : ["hour", 3600000];
  const elapsed = new Intl.NumberFormat(undefined, {style: "unit", unit, unitDisplay: "long", maximumFractionDigits: 1}).format(ms / divisor);
  return `${new Date(from).toLocaleString()} → ${new Date(to).toLocaleString()} (${elapsed} apart)`;
}

const setupGroups = [
  {label: "Cloud or cluster", choices: [
    {id: "azure", name: "Microsoft Azure", detail: "AKS cluster"},
    {id: "gcp", name: "Google Cloud", detail: "GKE cluster"},
    {id: "aws", name: "AWS", detail: "Plan an EKS cluster"},
    {id: "context", mark: "kubernetes", name: "Kubernetes", detail: "Existing cluster"},
  ]},
  {label: "Sandbox runtime", compact: true, choices: [
    {id: "opensandbox", name: "OpenSandbox", detail: "On your cluster"},
    {id: "daytona", name: "Daytona", detail: "Hosted sandboxes"},
    {id: "freestyle", name: "Freestyle", detail: "Hosted sandboxes"},
  ]},
];

function providerSetup() {
  return `<div class="provider-picker">${setupGroups.map(({label, choices, compact}) => `
    <div class="provider-group"><p class="provider-group-label">${label}</p>
      <ul class="provider-choices${compact ? " provider-runtimes" : ""}" aria-label="${label}">${choices.map(({id, mark = id, name, detail}) => `
        <li><a class="provider-choice" href="/local/provider/setup?provider=${id}">
          <span class="provider-logo"><img src="/${mark}.png" width="28" height="28" alt=""></span>
          <span class="provider-copy"><strong>${name}</strong><small>${detail}</small></span>
          <span class="provider-arrow" aria-hidden="true">→</span>
        </a></li>`).join("")}</ul>
    </div>`).join("")}</div>`;
}

function localWorkspace() {
  return `<div class="ds-workspace">
    <section aria-label="CLI connections"><h2>CLI connections</h2><div data-connections-panel aria-live="polite">Checking this machine…</div></section>
    <section aria-label="Differently projects"><h2>Differently projects</h2><div data-projects-panel aria-live="polite">Reading projects…</div></section>
  </div>`;
}

function createActions(s) {
  const launch = s.authenticated && hasScope(s.scopes || [], "sandboxes:write") &&
    s.pools?.some(p => p.enabled && !p.draining && p.health !== "unavailable");
  const actions = [
    ["pools", "Sandboxes", launch ? "Run a sandbox on a connected pool." : "Set up a pool to run sandboxes.", launch ? "/#launch" : "/install.html?intent=sandboxes"],
    ["openwork", "Self-host OpenWork", "Set up OpenWork on your infrastructure.", "/environment.html?preset=openwork"],
    ["store", "Custom environment", "Choose a database, a cache, or both.", "/environment.html?preset=custom"],
  ];
  return `<section class="ds-section ds-create"><h2>What do you want to create?</h2><div class="ds-goals">${actions.map(([glyph, title, detail, href]) =>
    `<a href="${href}"><span class="goal-mark">${icon(glyph)}</span><strong>${title}</strong><small>${detail}</small><span aria-hidden="true">→</span></a>`
  ).join("")}</div></section>`;
}

export function resources(s, change, local = false) {
  const result = s.reachable ? "Answering" : "Check failed";
  const services = [service("api", "services", "Differently server", s.version ? `Routes sandbox requests · ${s.version}` : "Routes sandbox requests", result, [
    ["Address", s.url], ["Version", s.version], ["Installation", s.installation], ["Signed in as", s.keyId], ["Access", s.scopes?.join(", ")],
  ])];
  if (s.store) services.push(service("store", "store", "State store", "Keeps installation records", {ready:"Ready", unavailable:"Unavailable"}[s.store] || "Unknown", [
    ["Check", s.store === "ready" ? "The server read its installation record." : s.store === "unavailable" ? "The server could not read its installation record." : "No readiness result was available."],
  ]));
  const usageByPool = new Map((s.usage?.lines || []).map(l => [l.key, l]));
  const all = s.pools || [];
  const providers = all.filter(p => p.adapter !== "devhost" && p.adapter !== "fake");
  const localPools = all.filter(p => p.adapter === "devhost" || p.adapter === "fake");
  const activeLocal = localPools.filter(p => p.active > 0);
  const idleLocal = localPools.filter(p => !(p.active > 0));
  const primaryPools = providers.concat(activeLocal);
  const cards = items => `<div class="ds-grid">${items.map(p => poolCard(p, usageByPool.get(p.pool))).join("")}</div>`;
  const setup = local ? providerSetup() : "";
  let pools;
  const sectionTitle = "<h2>Sandbox providers</h2>";
  if (s.problem || s.poolProblem) {
    pools = `<p class="ds-message">${escape(s.problem || s.poolProblem)}</p>`;
  } else if (primaryPools.length) {
    pools = cards(primaryPools);
  } else {
    pools = `<p class="ds-caption">${s.operator && local ? "No cloud sandbox providers set up." : "No sandbox providers visible to this key."}</p>`;
  }
  if (setup) pools += `<details class="ds-explanation" data-resource="setup"><summary>Add a provider</summary>${setup}</details>`;
  if (idleLocal.length && !s.problem && !s.poolProblem) pools += `<details class="ds-explanation" data-resource="local-runtime"><summary>Local and test runtimes (${idleLocal.length})</summary>${cards(idleLocal)}</details>`;
  const inventoryKnown = !s.problem && !s.poolProblem;
  const [visible, health, slots] = poolMetrics(s.pools || []);
  const usage = runningMetrics(s.usage, s.usageProblem || "Usage not reported");
  const metrics = [
    { ...health, value: inventoryKnown ? `${health.value} / ${visible.value}` : "—" },
    slots, ...usage,
  ];
  if (!inventoryKnown) {
    for (const m of metrics.slice(0, 2)) { m.value = "—"; m.detail = "Inventory unavailable"; m.meter = undefined; }
  }
  const overview = `<dl class="ds-stats" aria-label="Current status for this key">${metrics.map(m =>
    `<div><dt>${m.label}</dt><dd>${escape(m.value)}</dd>${m.meter ? `<dd class="ds-meter-cell">${slotMeter(m.meter.occupied, m.meter.limit, "Occupied slots on pools reporting a limit")}</dd>` : ""}
    <dd class="ds-stat-detail">${escape(m.detail)}</dd></div>`
  ).join("")}</dl>`;
  const help = `<details class="ds-explanation" data-resource="readings"><summary><i class="ds-caret"></i>Capacity and usage details</summary>
    ${change ? `<h3>Since the previous reading</h3><p>${escape(readingInterval(change.from, change.to))}</p>${facts(change.rows)}`
      : '<p>Refresh to compare two readings on this page.</p>'}
    <p>Pool health and occupied slots use the latest pool inventory. Slots count sandboxes holding a place on a pool. The bar covers only pools reporting both occupancy and a limit. A full bar means those slots are occupied.</p>
    <p>Running sandboxes and their requested resources come from records visible to this key. The hourly estimate assumes those sandboxes keep running at their current sizes. Provider details show the configured rates. Provider invoices can differ.</p></details>`;
  const idle = !primaryPools.length && inventoryKnown && all.every(p => p.active === 0) && usage[0].value === "0";
  const capacity = idle ? `<details class="ds-explanation" data-resource="capacity"><summary>Capacity and usage</summary>${overview}${help}</details>` : overview + help;
  const showStatusFirst = local && primaryPools.length > 0;
  return `${showStatusFirst ? capacity : ""}
    ${local && !primaryPools.length ? createActions(s) : ""}
    <section class="ds-section provider-section">${sectionTitle}${pools}</section>
    ${local && primaryPools.length ? createActions(s) : ""}
    ${local ? '<section class="ds-section" data-environment-panel></section>' : ""}
    ${showStatusFirst ? "" : capacity}
    <details class="ds-explanation" data-resource="services"><summary>Control plane services</summary><div class="ds-services">${services.join("")}</div></details>`;

}

// Readiness is public on the API host. A separately hosted static console
// cannot read it cross-origin; its operator can check it through the CLI.
export async function readReadiness(baseURL) {
  const url = new URL(baseURL.replace(/\/$/, "") + "/readyz", location.origin);
  if (url.origin !== location.origin) return undefined;
  try {
    const response = await fetch(url, {cache: "no-store", signal: AbortSignal.timeout(5000)});
    const data = await response.json();
    if (response.ok && data.status === "ready") return "ready";
    if (response.status === 503 && data.error?.code === "provider_unavailable") return "unavailable";
  } catch { /* A missing probe gives no reading. */ }
  return "unknown";
}

// The signed-in dashboards read the public API under their existing session.
// The CLI supplies the same fields from its loopback server, including errors
// before a key or a server exists.
export async function withUsage(s, readUsage) {
  if (!s.reachable) return { ...s, usageProblem: "Server unavailable" };
  if (!readUsage || !hasScope(s.scopes || [], "usage:read")) return { ...s, usageProblem: "Usage permission required" };
  try { return { ...s, usage: await readUsage() }; }
  catch { return { ...s, usageProblem: "Usage report unavailable" }; }
}

export async function connectedSummary({version, identity, adminPools, visiblePools, readiness, usage}) {
  const [v, me, store] = await Promise.allSettled([version(), identity(), readiness?.()]);
  const s = {reachable: v.status === "fulfilled", version: v.value?.version, installation: v.value?.installation,
    operator: me.value?.operator, keyId: me.value?.keyId, scopes: me.value?.scopes, store: v.status === "rejected" && store.value === "unavailable" ? "unknown" : store.value, pools: []};
  if (me.status === "rejected") return {...s, problem: "Could not check your access. Check your connection and sign-in."};
  try {
    s.pools = me.value.operator ? (await adminPools()).map(p => ({
      pool: p.name, adapter: p.adapter, trust: p.trust, region: p.region, enabled: p.enabled && !p.draining, draining: p.enabled && p.draining,
      costModel: p.costModel, health: p.health?.status, checkedAt: p.health?.checkedAt, capacity: p.capacity, active: p.active, maxConcurrency: p.maxConcurrency,
    })) : await visiblePools();
  } catch {
    s.poolProblem = "Could not read the pool inventory. Check your connection and try again.";
  }
  return withUsage(s, usage);
}

export function mountSummary(root, load, localPanels) {
  root.classList.add("deployment-summary");
  root.innerHTML = `<div class="ds-header"><div><h1>Summary</h1>${localPanels ? "" : "<p>Providers and capacity visible to this key.</p>"}</div>
    <div class="ds-actions"><button type="button" class="ds-refresh">${icon("refresh")}Refresh</button><span class="ds-read" role="status"></span></div></div>
    ${localPanels ? '<div data-workspace></div>' : ""}<div class="ds-results"></div>`;
  const button = root.querySelector("button");
  const read = root.querySelector(".ds-read");
  const results = root.querySelector(".ds-results");
  let previous;
  async function refresh() {
    screenReadings.set(results, {state: "loading"});
    button.disabled = true;
    read.textContent = "Checking resources…";
    const workspace = root.querySelector("[data-workspace]");
    if (workspace) {
      workspace.innerHTML = localWorkspace();
      localPanels.connections(workspace.querySelector("[data-connections-panel]"));
    }
    try {
      const s = await load();
      const open = new Set(Array.from(results.querySelectorAll("details[open]"), el => el.dataset.resource).filter(Boolean));
      const at = Date.now();
      const current = observedLoad(s, at);
      results.innerHTML = resources(s, recentChange(previous, current), Boolean(localPanels));
      screenReadings.set(results, statusReading(s, at, runningRows(s.usage)));
      if (current) previous = current;
      for (const el of results.querySelectorAll("details")) el.open = open.has(el.dataset.resource);
      if (localPanels) {
        localPanels.projects(workspace.querySelector("[data-projects-panel]"), s);
        localPanels.services(results.querySelector("[data-environment-panel]"));
      }
      read.textContent = "Last read at " + new Date(at).toLocaleTimeString();
    } catch {
      if (workspace) workspace.querySelector("[data-projects-panel]").textContent = "Could not read projects from the server.";
      results.innerHTML = '<p class="ds-message">Could not read the summary. Check your connection and refresh.</p>';
      read.textContent = "Check failed";
      screenReadings.set(results, {state: "unavailable"});
    } finally { button.disabled = false; }
  }
  button.addEventListener("click", refresh);
  return refresh();
}
