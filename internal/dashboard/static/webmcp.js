import { deploymentCounts, setupStep } from "./ask-openwork.js";

// Keep the reading with the result panel that displayed it. Replacing the panel
// (navigation or remount) drops its reading, including any late completion.
export const screenReadings = new WeakMap();

const maxRows = 50;
const numeric = value => Number.isFinite(value) ? value : null;
const hours = seconds => Number.isFinite(seconds) ? seconds / 3600 : null;

// Pool and group names are the only user-supplied labels in readings. Keep
// ordinary identifiers, omitting links, Differently keys and bearer tokens.
function displayName(value) {
  return typeof value === "string" && /^[\p{L}\p{N} _.-]{1,100}$/u.test(value) &&
    !/(?:dly_|^Bearer |^eyJ[^.]*\.)/i.test(value) ? value : null;
}

export function statusReading(s, at, running) {
  const base = {
    readAt: new Date(at).toISOString(),
    server: s.reachable ? "answering" : "unavailable",
    store: ["ready", "unavailable"].includes(s.store) ? s.store : "unknown",
  };
  if (!s.reachable) return {...base, state: "unavailable"};
  if (s.problem || s.poolProblem || !Array.isArray(s.pools)) {
    return {...base, state: "partial", inventory: "unavailable"};
  }
  return {
    ...base, state: "ready", visiblePools: s.pools.length,
    runningSandboxes: running ? running.reduce((n, line) => n + line.poolDetails.running, 0) : null,
    pools: s.pools.slice(0, maxRows).map(p => ({
      name: displayName(p.pool),
      health: ["healthy", "degraded", "unavailable"].includes(p.health) ? p.health : "unknown",
      placement: p.draining ? "draining" : p.enabled ? "enabled" : "disabled",
      occupiedSlots: numeric(p.active), slotLimit: p.maxConcurrency > 0 ? numeric(p.maxConcurrency) : null,
    })),
  };
}

function usageFigures(line = {}) {
  const currency = typeof line.costCurrency === "string" && /^[A-Z]{3}$/.test(line.costCurrency) ? line.costCurrency : null;
  return {
    sandboxes: numeric(line.sandboxes), cpuHours: hours(line.cpuSeconds),
    memoryGiBHours: hours(line.memoryGiBSeconds), runHours: hours(line.runSeconds),
    currency, estimatedCost: currency ? numeric(line.estimatedCost) : null,
  };
}

export function usageReading(report, periodHours, groupBy, at) {
  const lines = report.lines ?? [];
  return {
    state: "ready", readAt: new Date(at).toISOString(), periodHours, groupBy,
    groupCount: lines.length, total: usageFigures(report.total),
    rows: lines.slice(0, maxRows).map(line => ({name: displayName(line.key), ...usageFigures(line)})),
  };
}

function currentView(doc, surface) {
  const active = (surface === "Local console" && doc.querySelector("#place[data-page]")) ||
    doc.querySelector('[aria-current="page"][data-page]');
  const entry = doc.querySelector("[data-webmcp-entry]")?.dataset.webmcpEntry;
  if (entry || doc.querySelector("#login")?.hidden === false) {
    return {surface, state: "signed_out", title: entry || "Sign in"};
  }
  if (!active) {
    const denied = surface === "Dashboard" && doc.querySelector("#nav")?.hidden === false;
    return {surface, state: denied ? "unavailable" : "loading"};
  }
  const page = active.dataset.page === "home" ? "summary" : active.dataset.page;
  const view = {
    surface, page, title: active.textContent.trim(), state: "ready",
    navigation: Array.from(doc.querySelectorAll("nav a[data-page], .sidebar-foot a[data-page]"))
      .filter(a => a.getClientRects().length && !a.closest("details:not([open])"))
      .map(a => a.textContent.trim()),
  };
  const description = doc.querySelector("[data-screen-description]");
  if (description) view.description = description.textContent.trim();
  // Only fixed control labels and panel visibility. Forms, messages, commands
  // and connection panels can contain private data even when they are visible.
  if (page === "summary") {
    const counts = deploymentCounts("Summary", doc);
    if (counts) view.deployment = counts;
  }
  if (page === "start") {
    const current = doc.querySelector("#start-tour:not([hidden]) [data-tour-step]:not([hidden]) h1");
    if (current) view.step = current.textContent.trim();
  }
  if (page === "launch") view.step = doc.querySelector('.launch-steps [aria-current="step"]')?.textContent.trim();
  if (page === "install") {
    if (doc.querySelector("#connection-ready")?.hidden === false) view.step = "Deployment ready";
    else if (doc.querySelector("#review-card")?.hidden === false) view.step = "Review installation";
    else view.step = setupStep(doc) || "Set up providers";
  }
  // Project setup is reached from Projects and keeps that place in the menu.
  if (page === "projects" && setupStep(doc)) view.step = setupStep(doc);
  if (page === "demos") view.step = doc.querySelector("#demo-result")?.hidden === false ? "Demo details" : "Gallery";
  if (page === "sandboxes") view.filter = doc.querySelector('#filter [aria-pressed="true"]')?.textContent.trim();
  return view;
}

export async function registerScreenTools(doc, surface) {
  const controller = new AbortController();
  try {
    const context = doc.modelContext || doc.defaultView?.navigator.modelContext;
    if (typeof context?.registerTool !== "function") return;
    const view = () => currentView(doc, surface);
    const reading = (page, title, selector) => {
      const current = view();
      if (current.state !== "ready") return {state: current.state};
      if (current.page !== page) return {state: "off_view", open: title};
      return screenReadings.get(doc.querySelector(selector)) ?? {state: "loading"};
    };
    const tools = [
      ["current_view", "Describe the current Differently screen, wizard step and visible navigation.", view],
      ["status", "Read service status and up to 50 visible pools from the latest Summary reading. Refresh Summary for a new reading.", () => reading("summary", "Summary", ".ds-results")],
      ["usage", "Read total and per-group usage for records overlapping the selected period on Usage. Figures cover their full recorded runtime. Includes up to 50 groups.", () => reading("usage", "Usage", ".ds-usage-results")],
    ];
    await Promise.all(tools.map(([name, description, execute]) => context.registerTool({
      name: "differently_" + name, description, execute,
      inputSchema: {type: "object", properties: {}, additionalProperties: false},
      annotations: {readOnlyHint: true, untrustedContentHint: true},
    }, {signal: controller.signal})));
  } catch {
    // A disabled API or rejected registration must not prevent the page loading.
    controller.abort();
  }
}
