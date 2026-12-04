// The hosted console and the two packaged consoles read the same usage report.
import { screenReadings, usageReading } from "./webmcp.js";

export const escape = value => String(value ?? "").replace(/[&<>"']/g, c =>
  ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const number = new Intl.NumberFormat(undefined, { maximumFractionDigits: 3 });
const money = new Intl.NumberFormat(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const units = { sandboxHour: "sandbox-hour", cpuHour: "vCPU-hour", memoryGiBHour: "GiB-hour of RAM", diskGiBHour: "GiB-hour of disk" };

export function amount(value, currency) {
  if (!currency || !Number.isFinite(value)) return "Unknown";
  return value > 0 && value < .005 ? `< ${currency} 0.01` : `${currency} ${money.format(value)}`;
}
export const formatEstimate = line => amount(line.estimatedCost, line.costCurrency);
const resourceSize = r => `${number.format(r.cpu)} vCPU · ${number.format(r.memoryMiB / 1024)} GiB RAM`;
const ratesFor = model => Object.entries(units).filter(([k]) => model?.[k] > 0)
  .map(([k, unit]) => `${model.currency || "(currency unset)"} ${model[k]} / ${unit}`).join(" + ");

// Older servers provide lifetime usage without current allocations.
export function runningRows(report) {
  const rows = report?.lines ?? [];
  if (rows.length) return rows.every(l => Number.isInteger(l.poolDetails?.running)) ? rows : undefined;
  return report?.total?.sandboxes === 0 ? [] : undefined;
}

export function runningMetrics(report, unavailable = "Usage unavailable") {
  const rows = runningRows(report);
  let running = 0, priced = 0, cpu = 0, memoryMiB = 0;
  const costs = new Map();
  for (const line of rows ?? []) {
    const d = line.poolDetails;
    running += d.running;
    cpu += d.resources.cpu;
    memoryMiB += d.resources.memoryMiB;
    if (d.running && line.costCurrency && Number.isFinite(d.hourlyEstimate)) {
      priced += d.running;
      costs.set(line.costCurrency, (costs.get(line.costCurrency) || 0) + d.hourlyEstimate);
    }
  }
  let cost = "—";
  if (priced && priced < running) cost = "Partial";
  else if (costs.size > 1) cost = "Mixed currencies";
  else if (costs.size === 1) {
    const [[currency, total]] = costs;
    cost = amount(total, currency);
  }
  return [
    { label: "Running sandboxes", value: rows ? number.format(running) : "—",
      detail: rows ? resourceSize({cpu, memoryMiB}) + " allocated" : unavailable },
    { label: "Estimated per hour", value: cost,
      detail: !rows ? unavailable : !running ? "No running sandboxes" : priced < running ? `${priced} of ${running} running sandbox${running === 1 ? "" : "es"} priced` : costs.size > 1 ? "See estimates by pool" : "At configured pool rates" },
  ];
}

export function poolUsageFacts(line, poolModel) {
  const d = line?.poolDetails;
  const rates = ["Configured rates", ratesFor(d?.costModel ?? poolModel) || "No rates reported"];
  if (!d) return [rates];
  return [
    ["Running sandboxes", d.running],
    ["Allocated now", resourceSize(d.resources) + ` · ${number.format(d.resources.diskGiB)} GiB disk`],
    rates,
    ["Estimated per hour", amount(d.hourlyEstimate, line.costCurrency)],
  ];
}

function lifetimeHours(seconds) {
  const h = seconds / 3600;
  return h > 0 && h < .001 ? "< 0.001" : number.format(h);
}

export function usageBreakdown(report) {
  const rows = report.lines ?? [];
  if (!rows.length) return '<p class="ds-message">No visible sandbox records overlap this period.</p>';
  const group = { pool: "Pool", project: "Project", trust: "Trust" }[report.groupBy] || "Group";
  const columns = [group, "Sandboxes", "vCPU-hours", "GiB-hours of RAM", "Run hours", "Estimated cost"];
  const cells = l => [l.sandboxes, lifetimeHours(l.cpuSeconds), lifetimeHours(l.memoryGiBSeconds), lifetimeHours(l.runSeconds), formatEstimate(l)]
    .map(v => `<td>${escape(v)}</td>`).join("");
  const rateDetails = report.groupBy === "pool" ? `<details class="ds-explanation"><summary>Configured rates by pool</summary>
    <dl class="ds-facts">${rows.map(l => `<dt>${escape(l.key)}</dt><dd>${escape(ratesFor(l.poolDetails?.costModel) || "No rates reported")}</dd>`).join("")}</dl></details>` : "";
  return `<div class="ds-usage-table" tabindex="0" role="region" aria-label="Accumulated usage by ${group.toLowerCase()}"><table>
    <thead><tr>${columns.map(c => `<th scope="col">${c}</th>`).join("")}</tr></thead>
    <tbody>${rows.map(l => `<tr><th scope="row">${escape(l.key)}</th>${cells(l)}</tr>`).join("")}</tbody>
    <tfoot><tr><th scope="row">Total</th>${cells(report.total)}</tr></tfoot></table></div>
    ${rateDetails}
    <details class="ds-explanation"><summary>Units and estimates</summary><p>Run hours count the time each sandbox ran. vCPU-hours and GiB-hours multiply that runtime by the requested CPU and memory. Cost uses the configured sandbox, CPU, memory and disk rates. Provider invoices can differ.</p>
    <p>A monetary total needs rates in a single stated currency for every included record. Switch to pools to see the individual estimates.</p></details>`;
}

export function mountUsage(root, getReport, initialHours = 720) {
  root.classList.add("deployment-summary");
  root.innerHTML = `<div class="ds-header"><div><h1>Usage</h1><p>Accumulated runtime and estimated cost for visible sandboxes.</p></div></div>
    <div class="ds-usage-controls"><label>Records overlapping<select name="period"><option value="24">Last 24 hours</option><option value="168">Last 7 days</option><option value="720">Last 30 days</option></select></label>
    <label>Group by<select name="group"><option value="pool">Pool</option><option value="project">Project</option><option value="trust">Trust</option></select></label></div>
    <p class="ds-window">Figures include the full recorded runtime of each matching sandbox, including time before the selected period.</p>
    <div class="ds-usage-results" aria-live="polite"></div>`;
  const period = root.querySelector('[name="period"]');
  const group = root.querySelector('[name="group"]');
  const results = root.querySelector(".ds-usage-results");
  period.value = String(initialHours);
  let revision = 0;
  async function load() {
    const request = ++revision;
    const periodHours = Number(period.value);
    const groupBy = group.value;
    screenReadings.set(results, {state: "loading", periodHours, groupBy});
    results.textContent = "Reading usage…";
    try {
      const from = new Date(Date.now() - periodHours * 3600000);
      const report = await getReport(from, groupBy);
      if (revision !== request) return;
      results.innerHTML = usageBreakdown(report);
      screenReadings.set(results, usageReading(report, periodHours, groupBy, Date.now()));
    } catch {
      if (revision !== request) return;
      screenReadings.set(results, {state: "unavailable", periodHours, groupBy});
      results.textContent = "Could not read usage. Check your connection and usage permission.";
    }
  }
  period.addEventListener("change", load);
  group.addEventListener("change", load);
  return load();
}
