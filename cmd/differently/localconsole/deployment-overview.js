import { el, glyph, json } from "./local-dom.js";
import { componentStatus, deploymentStatus, dnsRecordLine, monthlyEstimate } from "./deployment-readings.js";

function link(text, href) {
  return Object.assign(el("a", text), {href});
}

function metric(title, mark) {
  const card = el("div", "", "deployment-metric");
  const value = el("dd"), detail = el("dd", "", "metric-detail");
  const label = el("dt");
  label.append(glyph(mark), el("span", title));
  card.append(label, value, detail);
  return {card, value, detail};
}

function estimatesForm(inventory, update) {
  const details = el("details", "", "deployment-edit");
  details.append(el("summary", "Edit monthly estimates"), el("p", "Estimates are saved on this machine. Enter each component's share of the monthly cost. Use 0 if another component covers it. Leave the amount blank if you don't know it."));
  const form = el("form");
  const select = el("select");
  for (const component of inventory.components) {
    const label = [component.name, component.description, component.target || component.context, component.release].filter(Boolean).join(" · ");
    select.add(new Option(label, component.id));
  }
  const amount = el("input");
  Object.assign(amount, {type:"number", min:"0", max:"999999999.99", step:"0.01"});
  const currency = el("input");
  Object.assign(currency, {maxLength:3, pattern:"[A-Za-z]{3}", placeholder:"USD", size:4});
  const selected = () => inventory.components[select.selectedIndex];
  function choose() {
    amount.value = selected().estimate?.monthly || "";
    currency.value = selected().estimate?.currency || "";
  }
  choose();
  select.onchange = choose;
  for (const [label, field] of [["Component", select], ["Monthly amount", amount], ["Currency", currency]]) {
    const wrapper = el("label", label);
    field.setAttribute("aria-label", label);
    wrapper.append(field);
    form.append(wrapper);
  }
  const save = el("button", "Save estimate");
  save.type = "submit";
  const notice = el("p");
  notice.setAttribute("role", "status");
  form.onsubmit = async event => {
    event.preventDefault();
    const component = selected();
    const monthly = amount.value, code = currency.value.trim().toUpperCase();
    if (monthly && !/^[A-Z]{3}$/.test(code)) {
      currency.focus();
      notice.textContent = "Enter a three-letter currency, such as EUR.";
      return;
    }
    for (const field of form.elements) field.disabled = true;
    try {
      await json("/local/environment/estimate", {
        method:"POST", headers:{"Content-Type":"application/json"},
        body:JSON.stringify({scope:inventory.scope, component:component.id, currency:code, monthly}),
      });
      component.estimate = monthly ? {currency:code, monthly} : undefined;
      update();
      notice.textContent = "Saved on this machine.";
    } catch {
      notice.textContent = "Could not save this estimate. Refresh and try again.";
    } finally {
      for (const field of form.elements) field.disabled = false;
    }
  };
  form.append(save);
  details.append(form, notice);
  return details;
}

// dnsDetails are a DNS entry's records, what it does not write, and the
// commands that show and write them: the console reads, the CLI writes.
function dnsDetails(observation) {
  const out = [];
  if (observation.records?.length) {
    const list = el("ul", "", "dns-records");
    for (const record of observation.records) list.append(el("li", dnsRecordLine(record)));
    out.push(list);
  }
  for (const text of observation.notes || []) out.push(el("p", "Not written: " + text));
  if (observation.commands?.length) {
    const words = observation.review ? "To write them from a terminal, review the diff, then apply with its review value:" : "The same read from a terminal:";
    out.push(el("p", words), el("pre", observation.commands.join("\n")));
  }
  return out;
}

function releaseQuery(inventory, component) {
  return new URLSearchParams({
    file:inventory.file || "", release:component.release, namespace:component.namespace,
    context:component.context || "", source:component.source || "",
  }).toString();
}

export async function showDeployment(panel) {
  const body = el("div", "", "deployment-overview");
  panel.replaceChildren(body);
  body.append(el("p", "Reading deployment components…"));
  let inventory;
  try {
    inventory = await json("/local/environment/inventory");
  } catch {
    body.replaceChildren(el("h2", "Deployment overview"), el("p", "Could not read the selected setup file."), link("Open installation settings", "/settings/installation"));
    return;
  }
  if (!body.isConnected) return;
  const heading = el("div", "", "deployment-heading");
  const title = el("div");
  title.append(el("small", "Deployment"), el("h2", inventory.installation || (inventory.components.length ? "Local installation" : "No setup selected")));
  heading.append(glyph("server"), title, link(inventory.file ? "View setup" : "Open setup", "/settings/installation"));
  body.replaceChildren(heading);
  body.dataset.components = inventory.components.length;
  body.dataset.priced = "0";
  if (!inventory.components.length) {
    const msg = inventory.file ? "No components in this setup." : "Open a setup file to see its services here.";
    body.append(el("p", msg));
    return;
  }
  const metrics = el("dl", "", "deployment-metrics");
  const components = metric("Components", "box"), releases = metric("Release status", "pulse"), cost = metric("Monthly estimate", "chart");
  components.value.textContent = inventory.components.length;
  const names = inventory.components.map(component => component.name);
  components.detail.textContent = names.slice(0, 2).join(", ") + (names.length > 2 ? " +" + (names.length - 2) : "");
  metrics.append(components.card, releases.card, cost.card);
  body.append(metrics);

  const table = el("table", "", "component-table");
  table.setAttribute("aria-label", "Deployment components");
  const header = table.createTHead().insertRow();
  for (const title of ["Component", "Deployment status", "Monthly estimate"]) {
    const th = el("th", title);
    th.scope = "col";
    header.append(th);
  }
  const rows = table.createTBody();
  const checks = new Map(), clusterChecks = [], dnsChecks = [], amounts = [];
  for (const component of inventory.components) {
    const row = rows.insertRow(), name = row.insertCell(), status = row.insertCell(), price = row.insertCell();
    name.append(el("strong", component.name), el("small", [component.description, component.target || component.context].filter(Boolean).join(" · ")));
    const explanation = el("details", "", "deployment-status");
    const label = el("summary"), note = el("p"), more = el("div");
    explanation.append(label, note, more);
    status.append(explanation);
    function render(observation) {
      const state = componentStatus(component, observation);
      label.textContent = state.label;
      label.className = "ds-pill " + state.tone;
      note.textContent = [state.detail, component.configuration, component.release && [component.namespace, component.release].join("/")].filter(Boolean).join(" · ");
      if (component.dnsEntry && observation) more.replaceChildren(...dnsDetails(observation));
      return state.tone;
    }
    render();
    if (component.dnsEntry) {
      const query = new URLSearchParams({file:inventory.file, entry:component.dnsEntry});
      dnsChecks.push({query:"/local/environment/dns-status?" + query, rows:[render], dns:true});
    } else if (component.release) {
      const key = "/local/environment/service-status?" + releaseQuery(inventory, component);
      if (!checks.has(key)) checks.set(key, {query:key, context:component.context, rows:[]});
      checks.get(key).rows.push(render);
    } else if (component.clusterTarget) {
      const query = new URLSearchParams({file:inventory.file, target:component.clusterTarget});
      clusterChecks.push({query:"/local/environment/cluster-status?" + query, rows:[render]});
    }
    amounts.push(() => {
      price.textContent = component.estimate ? component.estimate.currency + " " + Number(component.estimate.monthly).toLocaleString(undefined, {minimumFractionDigits:2, maximumFractionDigits:2}) : "Unpriced";
    });
  }
  const componentsView = el("details", "", "component-details");
  componentsView.append(el("summary", "Component details"), table);
  body.append(componentsView);
  function updatePrices() {
    body.dataset.priced = inventory.components.filter(c => c.estimate).length;
    const quote = monthlyEstimate(inventory.components);
    cost.value.textContent = quote.value === "Unpriced" ? "No estimate" : quote.value;
    cost.detail.textContent = quote.detail;
    amounts.forEach(draw => draw());
  }
  updatePrices();
  if (inventory.targets?.length) {
    const targets = el("details", "", "deployment-targets");
    targets.append(el("summary", "Cloud targets"));
    for (const target of inventory.targets) targets.append(el("p", target));
    targets.append(link("Inspect cloud resources", "/cloud"));
    componentsView.append(targets);
  }
  if (inventory.estimatesUnavailable) body.append(el("p", "Some saved estimates could not be read. Re-enter them to restore the total."));
  if (inventory.scope) componentsView.append(estimatesForm(inventory, updatePrices));

  function updateReleases() {
    const status = deploymentStatus(checks.values());
    releases.value.textContent = status.value;
    releases.detail.textContent = status.detail;
  }
  updateReleases();
  const pending = Array.from(checks.values()).filter(check => check.context).concat(clusterChecks, dnsChecks);
  async function observe() {
    while (pending.length && body.isConnected) {
      const check = pending.shift();
      let observation;
      try { observation = await json(check.query); }
      catch { observation = check.dns ? {state:"unknown", text:"the console could not read this entry"} : {state:"Unknown"}; }
      if (!body.isConnected) return;
      check.state = observation.state;
      const tones = check.rows.map(draw => draw(observation));
      check.attention = tones.includes("bad") || tones.includes("warn") && check.state === "deployed";
      updateReleases();
    }
  }
  await Promise.all(Array.from({length:Math.min(3, pending.length)}, observe));
}
