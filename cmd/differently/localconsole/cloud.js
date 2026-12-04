import { paths, visit } from "./routes.js";

const $ = id => document.getElementById(id);

async function read(path, body) {
  const response = await fetch("/local/cloud/" + path, body === undefined ? {} : {
    method: "POST", headers: { "Content-Type": "application/json" }, body,
  });
  if (!response.ok) throw new Error((await response.text()).trim() || "The local CLI could not complete the request.");
  return response.json();
}

export function cloudAdmin({esc, table}) {
  let definition, busy = false, publishing = false;
  const list = (columns, rows) => table(columns, rows.map(row => row.map(esc)));

  let inventoryResources = [];
  function targetFor(r) {
    if (r.provider === "GCP") return {project: r.scope, name: r.kind === "secretmanager.googleapis.com/Secret" ? r.name : ""};
    if (r.provider === "AWS" && r.region && r.region !== "global") {
      // A secret's ARN ends in its name and six characters AWS added.
      const name = r.kind === "secretmanager:secret" ? (r.id.split(":secret:")[1] || "").replace(/-[A-Za-z0-9]{6}$/, "") : "";
      return {awsAccount: r.scope, awsRegion: r.region, name};
    }
    if (r.kind?.toLowerCase() === "microsoft.keyvault/vaults") return {subscription: r.scope, vault: r.name};
    if (r.kind?.toLowerCase() === "microsoft.keyvault/vaults/secrets") {
      const vault = r.id.match(/\/vaults\/([^/]+)\/secrets\//i)?.[1];
      if (vault) return {subscription: r.scope, vault, name: r.name};
    }
  }
  $("inventory").addEventListener("click", event => {
    const button = event.target.closest("button[data-target]");
    if (!button || publishing) return;
    const target = targetFor(inventoryResources[Number(button.dataset.target)]);
    clearValue();
    $("secret-name").value = target.name || "";
    $("use-gcp").checked = Boolean(target.project);
    $("use-azure").checked = Boolean(target.vault);
    $("use-aws").checked = Boolean(target.awsAccount);
    $("secret-aws-account").value = target.awsAccount || "";
    $("secret-aws-region").value = target.awsRegion || "";
    $("secret-sub").value = target.subscription || "";
    $("secret-vault").value = target.vault || "";
    $("secret-project").value = target.project || "";
    destinations();
    visit(paths["cloud-secrets"]);
    $("secret-name").focus();
  });
  function renderInventory(report) {
    inventoryResources = report.resources;
    const indexes = new Map(inventoryResources.map((r, index) => [r, index]));
    const managed = report.resources.filter(r => r.evidence !== "Name match");
    const matches = report.resources.filter(r => r.evidence === "Name match");
    const complete = report.coverage.filter(c => !c.problem);
    const coverageRows = report.coverage.map(c => [c.provider, c.scope || "Account", c.problem || "Scanned"]);
    const renderResources = rows => table(["Resource", "Cloud / scope", "Location", "State"], rows.map(r => [
      '<details><summary>' + esc(r.name) + '</summary><dl class="ds-facts">' +
      [["Type",r.kind], ["Installation",r.installation], ["Identified by",r.evidence], ["Resource ID",r.id]].filter(([,v]) => v)
        .map(([k,v]) => '<dt>' + esc(k) + '</dt><dd>' + esc(v) + '</dd>').join("") + '</dl>' +
        (targetFor(r) ? '<button type="button" data-target="' + indexes.get(r) + '">Use as secret destination</button>' : '') + '</details>',
      esc(r.provider) + '<small>' + esc(r.scope) + '</small>', esc(r.region || "Unreported"), '<span class="ds-pill">' + esc(r.state || "Unreported") + '</span>',
    ]));
    $("inventory").innerHTML =
      '<h2>Identified resources <span class="cloud-count">' + managed.length + '</span></h2>' +
      (managed.length ? renderResources(managed) : '<p class="ds-message">No resources with Differently ownership metadata were found in the visible inventory.</p>') +
      (matches.length ? '<details class="cloud-disclosure"><summary>Possible matches (' + matches.length + ')</summary><p class="ds-caption">These names follow a Differently convention. Check ownership before managing them.</p>' + renderResources(matches) + '</details>' : "") +
      '<details class="cloud-disclosure"' + (complete.length !== report.coverage.length ? ' open' : '') + '><summary>Scan coverage · ' + complete.length + ' of ' + report.coverage.length +
        ' entries complete</summary>' + list(["Cloud", "Subscription, account or project", "Result"], coverageRows) + '</details>';
    $("cloud-status").textContent = "Checked " + new Date(report.checkedAt).toLocaleString();
  }

  async function scan(file) {
    if (busy) return;
    busy = true;
    $("cloud-compare").disabled = $("cloud-scan").disabled = $("cloud-export").disabled = true;
    $("cloud-status").textContent = "Reading your cloud accounts…";
    $("cloud-diff").replaceChildren();
    try {
      if (file && file.size > 8 * 1024 * 1024) throw new Error("Choose a definition smaller than 8 MiB.");
      const data = file ? await read("compare", await file.text()) : await read("inventory");
      definition = data.definition;
      renderInventory(data.inventory);
      if (file) {
        const diffs = data.differences;
        const title = document.createElement("h3");
        title.textContent = file.name + " · " + diffs.length + (diffs.length === 1 ? " difference" : " differences");
        $("cloud-diff").replaceChildren(title);
        if (diffs.length) $("cloud-diff").insertAdjacentHTML("beforeend", list(["Result", "Scope", "Resource", "Details"], diffs.map(d => [d.status, d.provider + " · " + d.scope, d.id, (d.details || []).join(". ")])));
        else $("cloud-diff").insertAdjacentHTML("beforeend", '<p class="ds-message">The observed resources match the definition' + (data.inventory.coverage.some(c => c.problem) ? ' within the reported scan coverage.' : '.') + '</p>');
      }
    } catch (error) {
      $("cloud-status").textContent = error.message;
    } finally {
      busy = false;
      $("cloud-compare").disabled = $("cloud-scan").disabled = false;
      $("cloud-export").disabled = !definition || (!definition.resources.length && !definition.coverage.some(c => !c.problem));
    }
  }
  $("cloud-scan").addEventListener("click", () => scan());
  $("cloud-compare").addEventListener("click", () => $("cloud-file").click());
  $("cloud-file").addEventListener("change", () => {
    const file = $("cloud-file").files[0];
    $("cloud-file").value = "";
    if (file) scan(file);
  });
  $("cloud-export").addEventListener("click", () => {
    const url = URL.createObjectURL(new Blob([JSON.stringify(definition, null, 2) + "\n"], {type: "application/json"}));
    const a = document.createElement("a");
    a.href = url; a.download = "differently-cloud.json"; a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  });

  function destinations() {
    for (const provider of ["azure", "aws", "gcp"]) {
      const active = $("use-" + provider).checked;
      const fields = $(provider + "-fields");
      fields.hidden = !active;
      for (const field of fields.querySelectorAll("input")) field.disabled = !active || publishing;
    }
    const count = ["use-azure", "use-aws", "use-gcp"].filter(id => $(id).checked).length;
    $("publish").disabled = publishing || !count;
    $("publish").textContent = publishing ? "Publishing…" : count > 1 ? "Publish to " + count + " destinations" : "Publish version";
  }
  for (const id of ["use-azure", "use-aws", "use-gcp"]) $(id).addEventListener("change", destinations);
  function clearValue() { $("secret-value").value = $("secret-multiline").value = ""; }
  $("use-multiline").addEventListener("change", () => {
    clearValue();
    const multi = $("use-multiline").checked;
    $("multiline-label").hidden = !multi;
    $("secret-value").parentElement.hidden = multi;
    $("secret-value").disabled = multi;
    $("secret-multiline").disabled = !multi;
    $("secret-multiline").required = multi;
    (multi ? $("secret-multiline") : $("secret-value")).focus();
  });
  $("publish-secret").addEventListener("submit", async event => {
    event.preventDefault();
    if (publishing) return;
    const payload = {name: $("secret-name").value, value: ($("use-multiline").checked ? $("secret-multiline") : $("secret-value")).value};
    if ($("use-azure").checked) { payload.subscription = $("secret-sub").value.trim(); payload.vault = $("secret-vault").value.trim(); }
    if ($("use-aws").checked) { payload.awsAccount = $("secret-aws-account").value.trim(); payload.awsRegion = $("secret-aws-region").value.trim(); }
    if ($("use-gcp").checked) payload.project = $("secret-project").value.trim();
    publishing = true;
    destinations();
    const fieldsets = $("publish-secret").querySelectorAll("fieldset");
    fieldsets.forEach(f => f.disabled = true);
    clearValue();
    $("publish-result").textContent = "Waiting for the selected destinations…";
    try {
      const receipts = await read("secrets", JSON.stringify(payload));
      const heading = document.createElement("h2");
      heading.textContent = "Publication results · " + payload.name;
      $("publish-result").replaceChildren(heading);
      $("publish-result").insertAdjacentHTML("beforeend", list(["Destination", "Status", "Version", "Details"], receipts.map(r => [r.target, r.status, r.version || "—", r.message || ""])));
      const aws = payload.awsAccount && payload.awsAccount + "/" + payload.awsRegion;
      for (const r of receipts) if (r.status !== "Failed") $(r.target === payload.project ? "use-gcp" : r.target === aws ? "use-aws" : "use-azure").checked = false;
    } catch (error) {
      $("publish-result").textContent = error instanceof TypeError ? "The connection was interrupted. Check the selected destinations before retrying." : error.message;
    } finally {
      publishing = false;
      fieldsets.forEach(f => f.disabled = false);
      destinations();
    }
  });
  window.addEventListener("pagehide", clearValue);
  return {open() { if (!definition && !busy) scan(); }, clearValue};
}
