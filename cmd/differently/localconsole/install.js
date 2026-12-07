"use strict";
const form = document.getElementById("install-form");
const connection = document.getElementById("connection");
const target = document.getElementById("target");
const review = document.getElementById("review-card");
const ready = document.getElementById("ready-status");
const problem = document.getElementById("problem");
const providerKey = document.getElementById("provider-key");
const identityPicker = document.getElementById("cli-identity");
const accountPicker = document.getElementById("deployment-account");
const manualAccount = document.getElementById("manual-account");
const workerZone = document.getElementById("worker-zone");
const workerSubdomain = document.getElementById("worker-subdomain");
const workerZoneStatus = document.getElementById("worker-zone-status");
let zoneAccount = "";
let zoneRun = 0;
const selections = new Map();
const signInOpened = new Set();
const signInMessage = "Complete sign-in in the browser, then refresh connections.";
let discoveryRun = 0;
let discovery, plan, jobTimer, fixTimer;
let plannedCluster = "";

async function api(path, data) {
  const response = await fetch(
    "/local/install/" + path,
    data === undefined
      ? {}
      : {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(data),
        },
  );
  if (!response.ok) {
    const error = await response.json().catch(() => ({}));
    throw new Error(
      error.message || "Request failed (" + response.status + ")",
    );
  }
  return response;
}

function fail(error) {
  problem.hidden = false;
  problem.textContent = error.message;
}

function resetProblem() {
  problem.hidden = true;
}
function setting(name) {
  return form.elements.namedItem(name);
}
function chosen(name) {
  return new FormData(form).get(name) || "";
}

function selectedCloud() {
  const frontDoor = chosen("cloud");
  return frontDoor === "cloudflare" ? setting("workerCloud").value : frontDoor;
}

function renderConnection(element, host) {
  element.replaceChildren();
  if (!host) return;
  const platform = host.platform;
  const description = document.createElement("p");
  description.textContent = signInOpened.has(platform)
    ? signInMessage
    : host.identity
      ? "CLI account " + host.identity + ". " + host.message
      : host.message;
  element.append(description);
  if (!host.installed) {
    // A target of the setup file can still be approved in the cloud's console.
    renderFixes(element, host);
    return;
  }
  const signIn = document.createElement("button");
  signIn.type = "button";
  const names = { azure: "Azure", gcp: "Google Cloud", cloudflare: "Cloudflare" };
  signIn.textContent =
    (host.signedIn ? "Sign in again to " : "Sign in to ") + names[platform];
  signIn.addEventListener("click", async () => {
    try {
      await api("login/" + platform, {});
      selections.delete(platform);
      signInOpened.add(platform);
      if ([selectedCloud(), chosen("cloud")].includes(platform)) {
        if (platform === "cloudflare") {
          setting("workerAccount").value = "";
          loadWorkerZones(discovery?.worker);
        }
        invalidateReview();
        element.querySelector("p").textContent = signInMessage;
      }
    } catch (error) {
      fail(error);
    }
  });
  element.append(signIn);
  renderFixes(element, host);
}

// renderFixes offers the setup steps discovery found: turn on an API,
// register AKS, install the GKE auth plugin, connect kubectl to a cluster
// or create one. The server rebuilds and rechecks every command. An
// approval step needs no cloud CLI here, so it shows when signed out too.
function renderFixes(element, host) {
  const fixes = (host.fixes || []).filter((fix) => host.signedIn || fix.id === "bootstrap");
  if (!fixes.length) return;
  const box = document.createElement("div");
  box.className = "fixes";
  for (const fix of fixes) {
    if (fix.id === "bootstrap") {
      box.append(renderApproval(fix));
      continue;
    }
    const item = document.createElement("section");
    item.className = "fix";
    const title = document.createElement("strong");
    title.textContent = fix.label;
    const detail = document.createElement("p");
    detail.textContent = fix.detail;
    item.append(title, detail);
    const inputs = {};
    if (fix.id === "create-cluster") {
      const fields = document.createElement("div");
      fields.className = "fix-fields";
      const names = {
        cluster: "Cluster name",
        location: host.platform === "azure" ? "Region" : "Zone or region",
        resourceGroup: "Resource group",
      };
      for (const [key, value] of Object.entries(fix.defaults || {})) {
        const label = document.createElement("label");
        label.textContent = names[key] || key;
        const input = document.createElement("input");
        input.value = value;
        input.spellcheck = false;
        input.autocapitalize = "off";
        label.append(input);
        fields.append(label);
        inputs[key] = input;
      }
      item.append(fields);
    }
    if (fix.commands?.length) {
      const more = document.createElement("details");
      const summary = document.createElement("summary");
      summary.textContent = fix.id === "create-cluster" ? "Commands it runs (with the defaults)" : "Command it runs";
      const pre = document.createElement("pre");
      pre.textContent = fix.commands.map((command) => command.join(" ")).join("\n");
      more.append(summary, pre);
      item.append(more);
    }
    const run = document.createElement("button");
    run.type = "button";
    run.className = "primary";
    run.textContent = fix.id === "create-cluster" ? "Create cluster" : fix.label;
    run.addEventListener("click", () => {
      const request = {
        cloud: host.platform,
        account: host.account,
        identity: host.identity || "",
        fix: fix.id,
      };
      if (fix.id === "connect-cluster" || fix.id === "install-opensandbox") {
        request.cluster = fix.cluster;
        request.location = fix.location;
      }
      for (const [key, input] of Object.entries(inputs)) request[key] = input.value.trim();
      startFix(request, element);
    });
    item.append(run);
    box.append(item);
  }
  const status = document.createElement("div");
  status.className = "fix-status";
  status.setAttribute("role", "status");
  box.append(status);
  element.append(box);
  if (fixTimer) pollFix(element);
}

// renderApproval shows a step that happens in the cloud's console: sign in
// to the named account, paste the setup, review and approve. Nothing runs
// here; Check again looks for the new cluster once the cloud is done.
function renderApproval(fix) {
  const item = document.createElement("section");
  item.className = "fix approval";
  const title = document.createElement("strong");
  title.textContent = fix.label;
  const detail = document.createElement("p");
  detail.textContent = fix.detail;
  item.append(title, detail);
  if (!fix.link) return item;
  const steps = document.createElement("ol");
  for (const step of fix.steps || []) {
    const row = document.createElement("li");
    row.textContent = step;
    steps.append(row);
  }
  const label = document.createElement("label");
  label.className = "approval-setup";
  label.textContent = "Setup";
  const setup = document.createElement("input");
  setup.readOnly = true;
  setup.value = fix.setup;
  setup.spellcheck = false;
  setup.addEventListener("focus", () => setup.select());
  label.append(setup);
  const copy = document.createElement("button");
  copy.type = "button";
  copy.textContent = "Copy setup";
  copy.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(fix.setup);
      copy.textContent = "Copied";
    } catch {
      setup.focus();
    }
  });
  const open = document.createElement("a");
  open.className = "button primary";
  open.href = fix.link;
  open.target = "_blank";
  open.rel = "noopener noreferrer";
  open.textContent = "Open the Azure portal";
  const again = document.createElement("button");
  again.type = "button";
  again.textContent = "Check again";
  again.addEventListener("click", () => discover());
  const actions = document.createElement("div");
  actions.className = "approval-actions";
  actions.append(open, copy, again);
  item.append(steps, label, actions);
  return item;
}

async function startFix(request, element) {
  resetProblem();
  for (const button of element.querySelectorAll(".fix button")) button.disabled = true;
  try {
    await api("fix", request);
    pollFix(element);
  } catch (error) {
    for (const button of element.querySelectorAll(".fix button")) button.disabled = false;
    fail(error);
  }
}

async function pollFix(element) {
  clearTimeout(fixTimer);
  fixTimer = undefined;
  let job;
  try {
    job = await (await api("fix")).json();
  } catch (error) {
    fail(error);
    return;
  }
  const status = element.querySelector(".fix-status");
  if (status) {
    status.replaceChildren();
    const steps = document.createElement("ol");
    for (const step of job.steps || []) {
      const row = document.createElement("li");
      row.textContent = step;
      steps.append(row);
    }
    status.append(steps);
    if (job.error) {
      const error = document.createElement("p");
      error.className = "fix-error";
      error.textContent = job.error;
      status.append(error);
    }
  }
  const running = job.status === "running";
  for (const button of element.querySelectorAll(".fix button")) button.disabled = running;
  if (running) {
    fixTimer = setTimeout(() => pollFix(element), 2000);
  } else if (job.status === "ready") {
    // Show the result of the step: a new target, or the next step.
    discover();
  }
}

function refreshRouter(host) {
  const enabled = chosen("cloud") === "cloudflare";
  document.getElementById("worker-fields").hidden = !enabled;
  const picker = document.getElementById("worker-account-picker");
  picker.disabled = !enabled;
  setting("workerAccount").disabled = !enabled;
  for (const field of ["workerDomain", "workerOrigin", "workerCloud"]) {
    setting(field).required = enabled;
    setting(field).disabled = !enabled;
  }
  workerZone.disabled = !enabled;
  workerSubdomain.disabled = !enabled;
  if (!enabled) return;
  renderConnection(document.getElementById("worker-connection"), host);
  const accounts = host?.accounts ?? [];
  const manual = accounts.length === 0;
  document.getElementById("worker-account-field").hidden = !manual;
  document.getElementById("worker-account-picker-field").hidden = manual;
  setting("workerAccount").required = manual;
  picker.required = !manual;
  picker.replaceChildren(new Option("Choose a Cloudflare account", ""));
  for (const account of accounts) {
    picker.add(new Option(account.name + " (" + account.id + ")", account.id));
  }
  if (!setting("workerAccount").value && host?.account) {
    setting("workerAccount").value = host.account;
  }
  picker.value = setting("workerAccount").value;
  loadWorkerZones(host);
}

function updateWorkerHostname() {
  const compose = Boolean(workerZone.value);
  document.getElementById("worker-subdomain-field").hidden = !compose;
  workerSubdomain.required = compose;
  const hostname = setting("workerDomain");
  hostname.readOnly = compose;
  if (compose) {
    const subdomain = workerSubdomain.value.trim().toLowerCase();
    hostname.value = subdomain ? subdomain + "." + workerZone.value : "";
  }
}

async function loadWorkerZones(host, refresh = false) {
  const account = setting("workerAccount").value;
  const key = host?.zoneDiscovery && /^[0-9a-f]{32}$/.test(account) ? account : "";
  if (key === zoneAccount && !refresh) return;
  const sameAccount = key === zoneAccount;
  const previous = sameAccount ? workerZone.value : "";
  if (!sameAccount && workerZone.value) setting("workerDomain").value = "";
  const run = ++zoneRun;
  zoneAccount = key;
  workerZone.replaceChildren();
  updateWorkerHostname();
  document.getElementById("worker-zone-field").hidden = true;
  workerZoneStatus.hidden = !key;
  if (!key) return;
  workerZoneStatus.textContent = "Finding active zones with the Cloudflare CLI…";
  try {
    const zones = await (await api("cloudflare-zones?" + new URLSearchParams({ account }))).json();
    if (run !== zoneRun) return;
    if (!zones.length) {
      workerZoneStatus.textContent = "No active zones found for this account. You can enter a hostname manually.";
      return;
    }
    workerZone.replaceChildren(new Option("Enter a hostname manually", ""), ...zones.map((zone) => new Option(zone, zone)));
    if (zones.includes(previous)) {
      workerZone.value = previous;
      updateWorkerHostname();
    }
    document.getElementById("worker-zone-field").hidden = false;
    workerZoneStatus.textContent = "Choose a zone to set its subdomain. Wrangler checks publishing permissions during deploy.";
  } catch (error) {
    if (run === zoneRun) workerZoneStatus.textContent = error.message;
  }
}

function refreshOptions() {
  const cloud = selectedCloud();
  const plannerLink = document.getElementById("plan-services");
  plannerLink.href = ["azure", "gcp"].includes(cloud) ? "/projects/new?provider=" + cloud : "/plans";
  const worker = chosen("cloud") === "cloudflare";
  const execution = chosen("execution");
  const host = discovery?.hosts.find((item) => item.platform === cloud);
  const existing = cloud === "existing";
  refreshRouter(discovery?.worker);
  document.getElementById("execution-fields").hidden = worker && !cloud;
  document.getElementById("api-domain-field").hidden = !cloud || existing;
  document.getElementById("api-domain-label").textContent = worker
    ? "Kubernetes ingress hostname (optional)"
    : "API hostname (optional)";
  for (const card of document.querySelectorAll("[data-hosted-primary]")) {
    card.hidden = worker;
  }
  if (worker) {
    form.querySelector("[name=execution][value=opensandbox]").checked = true;
  }
  document.getElementById("run-opensandbox").hidden = existing;
  if (existing && execution === "opensandbox") {
    form.querySelector("[name=execution][value=daytona]").checked = true;
  }
  const privatePool = chosen("execution") === "opensandbox";
  const fastSandbox = privatePool && chosen("privateRuntime") === "fastsandbox";
  const location = { gcp: "Google Cloud", azure: "Azure" }[cloud];
  document.getElementById("private-execution-title").textContent = location
    ? "Run in " + location
    : "Private OpenSandbox";
  document.getElementById("private-execution-note").textContent = fastSandbox
    ? "Fast Sandbox microVMs in the selected cloud"
    : "Default · Kubernetes containers on the selected cloud’s VM-backed workers";
  document.getElementById("private-runtime-setting").hidden = !privatePool;
  document.getElementById("vm-template-setting").hidden = !fastSandbox;
  document.getElementById("execution-heading").textContent = existing
    ? "Pool to add"
    : "Primary pool";
  document.getElementById("extra-pools").hidden = existing;
  document.getElementById("existing-mode").hidden = !existing;
  document.getElementById("shared").hidden = !privatePool || fastSandbox;
  document.getElementById("kvm").hidden = !privatePool;
  document.getElementById("overflow-label").hidden = !privatePool || existing;
  if (!privatePool) setting("overflow").value = "";
  const overflow = chosen("overflow");
  const overflowStatus = document.getElementById("overflow-status");
  overflowStatus.hidden = !overflow;
  overflowStatus.textContent = overflow
    ? "Overflow · " + setting("overflow").selectedOptions[0].text
    : "";
  document.getElementById("credentials").hidden =
    privatePool && !overflow;
  renderConnection(connection, host);
  if (existing) connection.textContent = discovery?.existing.authenticated
    ? "Signed in to the existing Differently server."
    : discovery ? "Sign in with differently login and restart the console to use the saved key." : "Checking the server…";
  else if (!host && !worker) connection.textContent = "Checking the provider…";
  const previous = target.value;
  let plannedContext = "";
  target.replaceChildren();
  for (const item of host?.targets || []) {
    const option = new Option(item.name + " · " + item.region, item.context);
    option.dataset.region = item.region;
    option.dataset.kvm = item.kvm || "";
    option.dataset.runtime = item.runtime || "";
    option.dataset.installations = (item.installations || []).join(",");
    target.add(option);
    if (item.name === plannedCluster) plannedContext = item.context;
  }
  if (plannedCluster) {
    target.value = plannedContext;
    if (!plannedContext) {
      setting("context").value = "";
      setting("region").value = "";
      const note = document.createElement("p");
      note.textContent = "The planned cluster " + plannedCluster + " is not connected in this account yet. Prepare the target in your environment plan, refresh connections, or explicitly choose another cluster.";
      connection.append(note);
    }
  } else if ([...target.options].some((o) => o.value === previous))
    target.value = previous;
  document.getElementById("target-field").hidden = target.options.length === 0;
  refreshAccountFields(host, cloud);
  if (target.selectedOptions.length) {
    setting("context").value = target.value;
    setting("region").value = target.selectedOptions[0].dataset.region;
    const names = target.selectedOptions[0].dataset.installations;
    if (names) {
      const found = document.createElement("p");
      found.textContent = "Existing Differently installs: " + names;
      connection.append(found);
      if (setting("name").value === "differently" && !names.includes(","))
        setting("name").value = names;
    }
  }
  describeKVM();
}

function refreshAccountFields(host, cloud) {
  const isCloud = cloud === "azure" || cloud === "gcp";
  const selected = selections.get(cloud) || {};
  const account = host?.account || selected.account || "";
  setting("account").value = account;
  setting("cloudIdentity").value = host?.identity || selected.identity || "";
  document.getElementById("deployment-account-fields").hidden = !isCloud;
  if (!isCloud) return;
  const azure = cloud === "azure";
  const noun = azure ? "Azure subscription" : "Google Cloud project";
  document.getElementById("deployment-account-label").textContent =
    "Deploy to " + noun;
  document.getElementById("manual-account-label").textContent = noun + " ID";
  const identities = host?.identities || [];
  document.getElementById("cli-identity-field").hidden = identities.length < 2;
  identityPicker.replaceChildren(new Option("Choose an account", ""));
  for (const identity of identities) identityPicker.add(new Option(identity, identity));
  identityPicker.value = host?.identity || "";
  const accounts = host?.accounts || [];
  const listed = accounts.some(({ id }) => id === account);
  accountPicker.replaceChildren(new Option("Choose " + noun, ""));
  for (const { id, name, identity } of accounts) {
    const label = (name && name !== id ? name + " (" + id + ")" : id) +
      (identity ? " · " + identity : "");
    accountPicker.add(new Option(label, id));
  }
  accountPicker.add(new Option("Enter " + noun + " ID", "__manual__"));
  const manual = (!listed && account !== "") || accounts.length === 0;
  accountPicker.value = manual ? "__manual__" : account;
  manualAccount.value = account;
  document.getElementById("manual-account-field").hidden = !manual;
}

function describeRuntime() {
  const note = document.getElementById("runtime-note");
  const missing = target.selectedOptions[0]?.dataset.runtime === "missing";
  note.hidden = !(missing && chosen("execution") === "opensandbox");
  note.textContent =
    "This cluster has no OpenSandbox server yet. Use Install OpenSandbox above, " +
    "or choose Daytona or Freestyle as the primary pool.";
}

function describeKVM() {
  describeRuntime();
  const mode = target.selectedOptions[0]?.dataset.kvm || "";
  const element = document.getElementById("kvm");
  element.textContent =
    mode === "advertised"
      ? "This target advertises KVM. Fast Sandbox also requires a prepared VM template."
      : mode === "unadvertised"
        ? "KVM is not advertised by this target. Choose shared-kernel containers or a hosted provider."
        : "Fast Sandbox needs a node with working KVM and a prepared VM template. This setup uses containers or a hosted provider.";
}

async function discover() {
  const run = ++discoveryRun;
  const cloud = selectedCloud();
  const selected = selections.get(cloud);
  const query = new URLSearchParams({ cloud });
  if (selected?.account) query.set("account", selected.account);
  if (selected?.identity) query.set("identity", selected.identity);
  const reviewButton = document.getElementById("review");
  reviewButton.disabled = true;
  resetProblem();
  try {
    const status = await (await api("status?" + query)).json();
    if (run !== discoveryRun) return;
    discovery = status;
    // Helm deploys the chart: offer to install it when it is missing.
    window.renderToolPrerequisites?.(document.getElementById("tool-prerequisites"), {
      only: ["helm"],
      quiet: true,
      onChange: discover,
    });
    for (const host of discovery.hosts) {
      const card = document.getElementById("host-" + host.platform);
      const signIn = !host.installed
        ? "CLI missing"
        : host.signInExpired
          ? "Sign-in expired"
          : host.signedIn
            ? "Signed in"
            : "Signed out";
      card.querySelector("[data-status]").textContent =
        signIn + " · " + (host.ready ? "Ready target" : "Deploy unavailable");
      card.querySelector("[data-account]").textContent = host.identity || "";
      const destination = host.accounts?.find((account) => account.id === host.account);
      card.querySelector("[data-scope]").textContent = destination?.name || host.account || "";
    }
    const workerCard = document.getElementById("host-cloudflare");
    const worker = discovery.worker;
    workerCard.querySelector("[data-status]").textContent = worker.signedIn
      ? "Signed in · add an environment"
      : worker.installed
        ? "Sign in with Wrangler"
        : "Wrangler missing";
    workerCard.querySelector("[data-account]").textContent = worker.identity || "";
    const existing = document.getElementById("host-existing");
    existing.querySelector("[data-status]").textContent = discovery.existing
      .authenticated
      ? "Connected"
      : "Connection needed";
    existing.querySelector("[data-account]").textContent =
      discovery.existing.url || "";
    if (!chosen("cloud") && discovery.recommended) {
      form.querySelector(
        "[name=cloud][value=" + discovery.recommended + "]",
      ).checked = true;
    }
    refreshOptions();
  } catch (error) {
    if (run === discoveryRun) fail(error);
  } finally {
    if (run === discoveryRun) reviewButton.disabled = false;
  }
}

function asRequest() {
  const body = {
    name: chosen("name"),
    cloud: selectedCloud(),
    execution: chosen("execution"),
  };
  if (body.cloud !== "existing") {
    body.account = accountPicker.value === "__manual__"
      ? manualAccount.value.trim()
      : chosen("account");
  }
  if (chosen("cloud") === "cloudflare") {
    body.router = "cloudflare";
    for (const field of ["workerAccount", "workerDomain", "workerOrigin"]) {
      body[field] = chosen(field).trim();
    }
  }
  for (const field of [
    "cloudIdentity",
    "region",
    "context",
    "storageClass",
    "runtimeSecret",
    "providerSecret",
    "openSandboxURL",
    "imageTag",
    "overflow",
    "existingMode",
    "nodeSelectorKey",
    "nodeSelectorValue",
    "serviceAccount",
    "providerCIDRs",
    "ingressHost",
    "ingressClass",
    "ingressTLSSecret",
    "privateRuntime",
    "fastSandboxTemplate",
  ]) {
    const value = chosen(field).trim();
    if (value && (body.cloud !== "existing" || field !== "ingressHost")) body[field] = value;
  }
  for (const field of ["maxActive", "ttl"]) {
    if (chosen(field)) body[field] = Number(chosen(field));
  }
  if (setting("sharedKernel").checked) body.sharedKernel = true;
  return body;
}

function list(id, entries) {
  const element = document.getElementById(id);
  element.replaceChildren();
  for (const entry of entries) {
    const row = document.createElement("li");
    row.textContent = entry;
    element.append(row);
  }
}

function showPlan() {
  const request = plan.request;
  const host = discovery?.hosts.find((item) => item.platform === request.cloud);
  const workerReady = request.router !== "cloudflare" ||
    (discovery?.worker.ready && discovery.worker.accounts?.some(({ id }) => id === request.workerAccount));
  const deployAllowed =
    request.cloud === "existing"
      ? discovery?.existing.authenticated
      : workerReady && host?.ready &&
        host.account === request.account &&
        host.identity === request.cloudIdentity &&
        host.targets.some(
          (item) =>
            item.context === request.context &&
            (request.privateRuntime !== "fastsandbox" ||
              item.kvm === "advertised"),
        );
  const rows = [
    ["Installation", request.name],
    [
      "Platform",
      {
        gcp: "Google Cloud",
        azure: "Azure",
        existing: "Existing control plane",
      }[request.cloud],
    ],
    ["API router", request.router === "cloudflare" ? "Cloudflare Worker" : ""],
    ["API URL", plan.apiURL || (request.cloud === "existing" ? "" : "Private Kubernetes access")],
    ["Cloudflare account", request.workerAccount],
    ["HTTPS origin", request.workerOrigin],
    ["CLI account", request.cloudIdentity],
    [
      request.cloud === "azure" ? "Azure subscription" : "Google Cloud project",
      request.account,
    ],
    ["Kubernetes target", request.context],
    ["Region", request.region],
    [
      request.cloud === "existing" ? "Pool to add" : "Primary pool",
      plan.executionLocation,
    ],
    [
      "Overflow pool",
      request.cloud === "existing"
        ? ""
        : { daytona: "Daytona", freestyle: "Freestyle" }[request.overflow] ||
          "Off",
    ],
    [
      "Placement",
      request.cloud === "existing"
        ? {
            connect: "Connect only",
            overflow: "Allow overflow",
            only: "Use this provider for new work",
          }[request.existingMode]
        : "",
    ],
    ["Runtime", plan.runtime],
    ["Isolation", plan.isolation],
    ["Storage", plan.storage],
    [
      "Maximum active",
      request.cloud === "existing" && request.existingMode === "connect"
        ? "Existing limits"
        : request.maxActive,
    ],
    ["Default TTL", request.ttl + " seconds"],
  ];
  const facts = document.getElementById("facts");
  facts.replaceChildren();
  for (const [label, value] of rows) {
    if (!value) continue;
    const title = document.createElement("dt");
    title.textContent = label;
    const description = document.createElement("dd");
    description.textContent = value;
    facts.append(title, description);
  }
  list("resources", plan.resources);
  list("prerequisites", plan.prerequisites);
  list("progress", []);
  document.getElementById("commands").textContent = plan.commands
    .map((c) => c.join(" "))
    .join("\n");
  document.getElementById("deploy").textContent =
    request.cloud === "existing" ? "Connect provider" : "Deploy";
  document.getElementById("deploy").disabled = !deployAllowed;
  document.getElementById("export").textContent =
    request.cloud === "existing"
      ? "Export connection plan"
      : "Export Helm configuration";
  const attached =
    request.cloud === "existing"
      ? deployAllowed
      : deployAllowed &&
        host.targets.some(
          (item) =>
            item.context === request.context &&
            item.installations?.includes(request.name),
        );
  document.getElementById("manage").disabled = !attached;
  document.getElementById("try-demos").disabled = !attached;
  document.getElementById("test").disabled =
    !attached ||
    (request.cloud === "existing" && request.existingMode === "connect");
  ready.textContent = deployAllowed
    ? ""
    : !workerReady
      ? "Sign in to Wrangler with access to the reviewed Cloudflare account to deploy."
      : request.privateRuntime === "fastsandbox"
      ? "Fast Sandbox needs a selected target that advertises KVM. You can export the plan for a suitable target."
      : "Complete the account and Kubernetes prerequisites to deploy.";
  showInstallStep(3);
  review.hidden = false;
  document.getElementById("review-heading").focus();
}

function action(includeKey = false) {
  const input = { planId: plan.id, request: plan.request };
  if (includeKey && providerKey.value) input.providerKey = providerKey.value;
  return input;
}

async function pollJob() {
  try {
    const job = await (await api("job")).json();
    if (!plan || job.planId !== plan.id) return;
    list("progress", job.steps);
    editPlan.disabled = job.status === "running";
    if (job.status === "running") {
      jobTimer = setTimeout(pollJob, 800);
      return;
    }
    document.getElementById("deploy").disabled = false;
    if (job.status === "failed") {
      ready.textContent = job.error + " Correct the issue and retry this plan.";
    } else {
      providerKey.value = "";
      document.getElementById("manage").disabled = false;
      document.getElementById("try-demos").disabled = false;
      document.getElementById("test").disabled =
        plan.request.cloud === "existing" &&
        plan.request.existingMode === "connect";
      ready.textContent = "Deployment is ready.";
      const readyPanel = document.getElementById("connection-ready");
      readyPanel.hidden = false;
      showOpenWorkOption();
      for (const id of ["install-heading", "install-intro", "install-form", "install-steps", "review-card", "refresh"]) {
        document.getElementById(id).hidden = true;
      }
      const readyTest = document.getElementById("ready-test");
      readyTest.hidden = document.getElementById("test").disabled;
      // Without a test sandbox, the demo gallery is the next thing to try.
      document.getElementById("ready-try-demos").classList.toggle("primary", readyTest.hidden);
      renderReadySummary();
      document.getElementById("connection-heading").focus();
      window.scrollTo(0, 0);
      await loadConnection();
    }
  } catch (error) {
    fail(error);
  }
}

const installPanels = [...form.querySelectorAll("[data-install-step]")];
let installStep = 0;
let reviewRevision = 0;
function showInstallStep(next, focus = true) {
  reviewRevision++;
  installStep = next;
  form.hidden = next === 3;
  review.hidden = next !== 3;
  document.getElementById("refresh").hidden = next !== 1;
  for (const [i, panel] of installPanels.entries()) panel.hidden = i !== next;
  for (const [i, item] of [...document.querySelectorAll("#install-steps li")].entries()) {
    if (i === next) item.setAttribute("aria-current","step"); else item.removeAttribute("aria-current");
  }
  resetProblem();
  if (focus && next < 3) installPanels[next].querySelector("h2").focus();
}
for (const back of form.querySelectorAll("[data-install-back]")) back.onclick = () => showInstallStep(installStep - 1);
const editPlan = document.getElementById("edit-plan");
editPlan.onclick = () => { invalidateReview(); showInstallStep(2); };
form.addEventListener("submit", async (event) => {
  event.preventDefault();
  resetProblem();
  const panel = installPanels[installStep];
  if (!panel) return;
  const invalid = [...panel.querySelectorAll("input, select")].find(input => !input.closest("[hidden]") && !input.validity.valid);
  if (invalid) {
    for (let parent = invalid.parentElement; parent && parent !== panel; parent = parent.parentElement) {
      if (parent.tagName === "DETAILS") parent.open = true;
    }
    invalid.reportValidity(); return;
  }
  if (installStep < 2) { showInstallStep(installStep + 1); return; }
  if (document.getElementById("review").disabled) return;
  const revision = ++reviewRevision;
  try {
    const candidate = await (await api("review", { request: asRequest() })).json();
    if (revision !== reviewRevision) return;
    plan = candidate;
    const saved = { ...plan.request };
    localStorage.setItem("dly-install-plan", JSON.stringify(saved));
    showPlan();
  } catch (error) {
    if (revision === reviewRevision) fail(error);
  }
});
form.addEventListener("input", (event) => {
  if (event.target === providerKey) return;
  if (["cloud", "workerCloud", "execution", "overflow"].includes(event.target.name)) {
    providerKey.value = "";
  }
  if (
    ["cloud", "workerCloud"].includes(event.target.name) &&
    ["azure", "gcp", "cloudflare"].includes(event.target.value)
  ) {
    form.querySelector("[name=execution][value=opensandbox]").checked = true;
    setting("privateRuntime").value = "kubernetes";
    setting("fastSandboxTemplate").value = "";
    setting("sharedKernel").checked = false;
    for (const field of [
      "account",
      "region",
      "context",
      "openSandboxURL",
      "runtimeSecret",
      "ingressHost",
      "ingressTLSSecret",
    ]) {
      setting(field).value = "";
    }
  }
  invalidateReview();
  if (
    ["execution", "overflow", "privateRuntime"].includes(
      event.target.name,
    )
  )
    refreshOptions();
});
function invalidateReview() {
  reviewRevision++;
  plan = undefined;
  clearTimeout(jobTimer);
  review.hidden = true;
}
function selectDestination(selection) {
  plannedCluster = "";
  selections.set(selectedCloud(), selection);
  for (const name of ["context", "region"]) setting(name).value = "";
  target.replaceChildren();
  discover();
}
identityPicker.addEventListener("change", () => {
  selectDestination({ identity: identityPicker.value });
});
accountPicker.addEventListener("change", () => {
  if (accountPicker.value === "__manual__") {
    for (const name of ["context", "region"]) setting(name).value = "";
    target.replaceChildren();
    document.getElementById("target-field").hidden = true;
    document.getElementById("manual-account-field").hidden = false;
    manualAccount.focus();
    return;
  }
  selectDestination({ account: accountPicker.value, identity: identityPicker.value });
});
document.getElementById("check-account").addEventListener("click", () => {
  selectDestination({ account: manualAccount.value.trim(), identity: identityPicker.value });
});
for (const radio of form.querySelectorAll("[name=cloud]")) {
  radio.addEventListener("change", () => {
    plannedCluster = "";
    refreshOptions();
    discover();
  });
}
setting("workerCloud").addEventListener("change", () => {
  refreshOptions();
  discover();
});
document.getElementById("worker-account-picker").addEventListener("change", (event) => {
  setting("workerAccount").value = event.target.value;
  loadWorkerZones(discovery?.worker);
  invalidateReview();
});
setting("workerAccount").addEventListener("change", () => loadWorkerZones(discovery?.worker));
workerZone.addEventListener("change", () => {
  updateWorkerHostname();
  invalidateReview();
});
workerSubdomain.addEventListener("input", updateWorkerHostname);
target.addEventListener("change", () => {
  plannedCluster = "";
  setting("context").value = target.value;
  setting("region").value = target.selectedOptions[0].dataset.region;
  describeKVM();
  plan = undefined;
  review.hidden = true;
});
document.getElementById("refresh").addEventListener("click", async () => {
  signInOpened.delete(chosen("cloud"));
  signInOpened.delete(selectedCloud());
  await discover();
  if (chosen("cloud") === "cloudflare") loadWorkerZones(discovery?.worker, true);
});
document.getElementById("export").addEventListener("click", async () => {
  resetProblem();
  try {
    const reviewed = action();
    const blob = await (await api("export", reviewed)).blob();
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = reviewed.request.name + "-install.zip";
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  } catch (error) {
    fail(error);
  }
});
document.getElementById("deploy").addEventListener("click", async (event) => {
  resetProblem();
  const button = event.target;
  button.disabled = editPlan.disabled = true;
  try {
    await api("deploy", action(true));
    ready.textContent = "Deployment started.";
    await pollJob();
  } catch (error) {
    fail(error);
    button.disabled = editPlan.disabled = false;
  }
});
const openWorkForm = document.getElementById("openwork-form");
const openWorkStatus = document.getElementById("openwork-status");
const openWorkReview = document.getElementById("openwork-review");
const openWorkVerify = document.getElementById("openwork-verify");
let openWorkReviewed;

function showOpenWorkOption() {
  const supported = ["azure", "gcp"].includes(plan.request.cloud) && !!plan.request.context;
  document.getElementById("openwork-start").hidden = !supported;
  document.getElementById("openwork-unsupported").hidden = supported;
  if (!supported) return;
  document.getElementById("openwork-target").textContent = plan.request.context;
  if (plan.request.ingressClass && !openWorkForm.elements.ingressClass.value) {
    openWorkForm.elements.ingressClass.value = plan.request.ingressClass;
  }
  restoreOpenWorkJob();
}

async function restoreOpenWorkJob() {
  try {
    const query = new URLSearchParams({ planId: plan.id });
    const job = await (await api("openwork/job?" + query)).json();
    if (job.status !== "running" && job.status !== "installed") return;
    const start = document.getElementById("openwork-start");
    start.hidden = true;
    start.closest("details").open = true;
    openWorkStatus.textContent = job.status === "running"
      ? "Installing Den Web and Den API and waiting for database migrations…"
      : "OpenWork is installed. Checking its setup URL…";
    await pollOpenWork(job.status === "installed");
  } catch {}
}

document.getElementById("openwork-start").addEventListener("click", (event) => {
  event.currentTarget.hidden = true;
  openWorkForm.hidden = false;
  openWorkForm.elements.adminEmail.focus();
});
openWorkForm.addEventListener("invalid", (event) => {
  const settings = event.target.closest("details");
  if (settings) settings.open = true;
}, true);
function updateOpenWorkAccess() {
  const publish = openWorkForm.elements.publish.checked;
  document.getElementById("openwork-public-fields").hidden = !publish;
  document.getElementById("openwork-local-fields").hidden = publish;
  for (const name of ["webHost", "apiHost", "ingressClass", "tlsSecret"]) {
    openWorkForm.elements[name].disabled = !publish;
    openWorkForm.elements[name].required = publish && name !== "apiHost";
  }
  for (const name of ["localWebPort", "localAPIPort"]) {
    openWorkForm.elements[name].disabled = publish;
  }
}
openWorkForm.elements.publish.addEventListener("change", updateOpenWorkAccess);
updateOpenWorkAccess();
openWorkForm.addEventListener("submit", (event) => {
  event.preventDefault();
  const fields = Object.fromEntries(new FormData(openWorkForm));
  for (const key in fields) fields[key] = fields[key].trim();
  fields.publish = openWorkForm.elements.publish.checked;
  if (fields.publish) {
    fields.apiHost ||= "api." + fields.webHost;
  } else {
    fields.localWebPort = Number(fields.localWebPort);
    fields.localAPIPort = Number(fields.localAPIPort);
  }
  openWorkReviewed = { install: plan.request, openwork: { ...fields, planId: plan.id } };
  const access = fields.publish
    ? "Public web " + fields.webHost + " and API " + fields.apiHost + " using ingress class " + fields.ingressClass + "."
    : "Local setup at 127.0.0.1:" + fields.localWebPort + " with API at 127.0.0.1:" + fields.localAPIPort + ".";
  document.getElementById("openwork-summary").textContent =
    "Install OpenWork chart " + fields.version + (fields.imageVersion ? " with images " + fields.imageVersion : "") + " on " + plan.request.context +
    " in namespace " + fields.namespace + ". " + access +
    " First administrator " + fields.adminEmail + ". Credentials Secret " + fields.secrets + "." +
    (fields.imagePullSecret ? " Image pull Secret " + fields.imagePullSecret + "." : "");
  openWorkStatus.textContent = "";
  openWorkForm.hidden = true;
  openWorkReview.hidden = false;
  document.getElementById("openwork-deploy").focus();
});
document.getElementById("openwork-edit").addEventListener("click", () => {
  openWorkReview.hidden = true;
  openWorkForm.hidden = false;
  openWorkForm.elements.adminEmail.focus();
});

async function pollOpenWork(verify = false) {
  const query = new URLSearchParams({ planId: plan.id, verify: String(verify) });
  try {
    const job = await (await api("openwork/job?" + query)).json();
    if (job.status === "running") {
      setTimeout(pollOpenWork, 1200);
      return;
    }
    if (job.status === "failed") {
      openWorkStatus.textContent = job.error;
      openWorkForm.hidden = false;
      return;
    }
    if (!verify) {
      openWorkStatus.textContent = "OpenWork is installed. Checking its setup URL…";
      await pollOpenWork(true);
      return;
    }
    openWorkVerify.hidden = !job.error;
    if (job.error) {
      openWorkStatus.textContent = "OpenWork is installed. " + job.error;
      return;
    }
    document.getElementById("openwork-admin").hidden = !job.setupURL;
    if (job.setupURL) document.getElementById("openwork-setup-url").href = job.setupURL;
    const install = document.getElementById("openwork-install-url");
    install.href = job.installURL;
    install.textContent = job.local ? "Open the local OpenWork install page" : "Open the public OpenWork install page";
    document.getElementById("openwork-local-note").hidden = !job.local;
    document.getElementById("openwork-links").hidden = false;
    openWorkStatus.textContent = job.setupURL
      ? "OpenWork is ready for administrator setup."
      : "OpenWork is installed and administrator setup is already complete.";
  } catch (error) {
    openWorkStatus.textContent = error.message;
    openWorkVerify.hidden = false;
  }
}
document.getElementById("openwork-deploy").addEventListener("click", async () => {
  const buttons = openWorkReview.querySelectorAll("button");
  for (const button of buttons) button.disabled = true;
  try {
    await api("openwork/deploy", openWorkReviewed);
    openWorkReview.hidden = true;
    openWorkVerify.hidden = true;
    openWorkStatus.textContent = "Installing Den Web and Den API and waiting for database migrations…";
    await pollOpenWork();
  } catch (error) {
    openWorkStatus.textContent = error.message;
  } finally {
    for (const button of buttons) button.disabled = false;
  }
});
openWorkVerify.addEventListener("click", async () => {
  openWorkVerify.hidden = true;
  await pollOpenWork(true);
});
document.getElementById("openwork-copy").addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(document.getElementById("openwork-setup-url").href);
    openWorkStatus.textContent = "OpenWork setup URL copied.";
  } catch {
    openWorkStatus.textContent = "Use the link’s context menu to copy the setup URL.";
  }
});

// What was deployed, from the reviewed plan, at the top of the ready panel.
function renderReadySummary() {
  const request = plan.request;
  const existing = request.cloud === "existing";
  const platform = { gcp: "Google Cloud", azure: "Azure", existing: "your existing control plane" }[request.cloud];
  document.getElementById("ready-summary").textContent = existing
    ? "The provider is connected to " + platform + "."
    : (request.name ? request.name + " runs on " : "Differently runs on ") + platform + ".";
  const rows = [
    [existing ? "Pool added" : "Primary pool", plan.executionLocation],
    ["Region", request.region],
    ["Overflow", existing ? "" : { daytona: "Daytona", freestyle: "Freestyle" }[request.overflow] || "Off"],
    ["API router", request.router === "cloudflare" ? "Cloudflare Worker" : ""],
    ["Isolation", plan.isolation],
  ];
  const facts = document.getElementById("ready-facts");
  facts.replaceChildren();
  for (const [label, value] of rows) {
    if (!value) continue;
    const item = document.createElement("div");
    const title = document.createElement("dt");
    title.textContent = label;
    const description = document.createElement("dd");
    description.textContent = value;
    item.append(title, description);
    facts.append(item);
  }
}

function setHealth(label, tone) {
  const pill = document.getElementById("ready-health");
  pill.textContent = label;
  pill.className = "ds-pill" + (tone ? " " + tone : "");
}

async function loadConnection() {
  const notice = document.getElementById("connection-notice");
  const retry = document.getElementById("retry-connection");
  retry.hidden = true;
  notice.textContent = "Checking the deployment connection…";
  setHealth("Checking", "");
  const browserAvailability = document.getElementById("browser-agent-availability");
  const browserAction = document.getElementById("browser-agent-action");
  browserAvailability.textContent = "Checking browser template availability…";
  browserAction.hidden = true;
  try {
    const data = await (await api("connection", action())).json();
    document.getElementById("application-url").value = data.url;
    document.getElementById("application-key").value = data.key || "";
    document.getElementById("application-key-field").hidden = !data.key;
    document.getElementById("existing-key-note").hidden = !!data.key;
    document.getElementById("local-api-note").hidden = !data.local;
    document.getElementById("openwork-api-note").hidden = !data.local && data.url.startsWith("https://");
    document.getElementById("connection-project").textContent = data.projectId
      ? "Project " + data.projectId
      : "";
    document.getElementById("connection-cli").textContent =
      "differently login --url " + shellArgument(data.url) + "\ndifferently run -- echo hello";
    document.getElementById("connection-app").textContent =
      'curl --fail --header "Authorization: Bearer $DIFFERENTLY_API_KEY" ' +
      shellArgument(data.url.replace(/\/$/, "") + "/v1/me");
    document.getElementById("connection-prompt").textContent =
      "Read https://different-ai.github.io/differently/agents.txt. " +
      "Connect to Differently at " + data.url + ". " +
      "Use the project key I provide through a secure credential input. " +
      "Run a short-lived test sandbox, tell me where it ran, and confirm cleanup.";
    document.getElementById("browser-agent-prompt").textContent =
      "Read https://different-ai.github.io/differently/agents.txt. " +
      "Connect to Differently at " + data.url + " with the project key I provide securely. " +
      "Check differently templates for agent-browser. If it is missing, show me how to register it. " +
      "Create a short-lived sandbox with that template and exec and files capabilities. " +
      "Run differently-browser to capture the built-in page. Download /tmp/agent-browser.png, " +
      "show me the screenshot, tell me which pool ran it, and verify sandbox deletion even if the capture fails.";
    browserAvailability.textContent = data.browserNotice || "The browser template meets the project's placement requirements.";
    browserAction.hidden = Boolean(data.browserNotice);
    document.getElementById("connection-details").hidden = false;
    notice.textContent = data.notice || "";
    // The connection check reached the installed API's /version.
    setHealth("Answering", "good");
  } catch (error) {
    setHealth("Unreachable", "bad");
    notice.textContent = error.message;
    browserAvailability.textContent = "Browser template availability is unchecked. Retry the connection setup.";
    retry.hidden = false;
  }
}
function shellArgument(value) {
  return "'" + value.replaceAll("'", "'\\''") + "'";
}

function copyConnectionValue(buttonID, value, onFailure) {
  const button = document.getElementById(buttonID);
  button.addEventListener("click", async () => {
    const status = document.getElementById("connection-copy-status");
    try {
      await navigator.clipboard.writeText(value());
      status.textContent = "Copied.";
    } catch {
      status.textContent = onFailure;
    }
  });
}
copyConnectionValue("copy-api-url", () => document.getElementById("application-url").value, "Select the API URL to copy it.");
copyConnectionValue("copy-project-key", () => document.getElementById("application-key").value, "Reveal and select the key to copy it.");
copyConnectionValue("copy-connection-prompt", () => document.getElementById("connection-prompt").textContent, "Select the prompt to copy it.");
copyConnectionValue("copy-browser-agent-prompt", () => document.getElementById("browser-agent-prompt").textContent, "Select the browser prompt to copy it.");
document.getElementById("reveal-project-key").addEventListener("click", (event) => {
  const field = document.getElementById("application-key");
  const revealing = field.type === "password";
  field.type = revealing ? "text" : "password";
  event.currentTarget.textContent = revealing ? "Hide" : "Reveal";
  event.currentTarget.setAttribute("aria-pressed", String(revealing));
});
document.getElementById("retry-connection").addEventListener("click", loadConnection);
document.getElementById("ready-manage").addEventListener("click", () => document.getElementById("manage").click());
document.getElementById("ready-test").addEventListener("click", () => document.getElementById("test").click());

async function openInstalled(demos) {
  const tab = window.open("about:blank", "_blank");
  try {
    const data = await (await api("manage", action())).json();
    const address = new URL(data.url);
    address.pathname = demos ? "/demos" : "/";
    if (tab) {
      tab.opener = null;
      tab.location = address.href;
    } else window.location.assign(address.href);
  } catch (error) {
    if (tab) tab.close();
    document.getElementById("ready-test-result").textContent = error.message;
    document.getElementById("ready-test-result").dataset.tone = "bad";
    fail(error);
  }
}
document.getElementById("manage").addEventListener("click", () => openInstalled(false));
document.getElementById("try-demos").addEventListener("click", () => openInstalled(true));
document.getElementById("ready-try-demos").addEventListener("click", () => openInstalled(true));
document.getElementById("test").addEventListener("click", async (event) => {
  const button = event.target;
  const readyButton = document.getElementById("ready-test");
  const resultText = document.getElementById("ready-test-result");
  button.disabled = readyButton.disabled = true;
  resultText.dataset.tone = "";
  ready.textContent = resultText.textContent = "Launching a short-lived test sandbox…";
  try {
    const result = await (await api("test", action())).json();
    ready.textContent = resultText.textContent =
      "Test sandbox ran on " + result.pool + " and was deleted.";
    resultText.dataset.tone = "good";
  } catch (error) {
    resultText.textContent = error.message;
    resultText.dataset.tone = "bad";
    fail(error);
  } finally {
    button.disabled = readyButton.disabled = false;
  }
});
let savedInstall;
showInstallStep(0, false);
try {
  const query = new URLSearchParams(location.search);
  const pickedCloud = ["azure", "gcp"].includes(query.get("cloud"));
  if (query.get("project") && query.get("installation")) {
    const crumb = document.querySelector(".ask-bar .crumb");
    const back = document.createElement("a");
    back.href = "/projects/" + encodeURIComponent(query.get("project"));
    back.textContent = "Back to project";
    crumb.replaceChildren(back, " / Set up providers");
  }
  const fromPlanner = pickedCloud && query.has("cluster");
  const provider = ["opensandbox","daytona","freestyle"].includes(query.get("provider")) ? query.get("provider") : "";
  const saved = provider ? {execution:provider, cloud:provider === "opensandbox" ? "azure" : "existing"} : pickedCloud ? {cloud:query.get("cloud"), account:query.get("account") || ""} :
    query.get("intent") === "sandboxes" ? {} : JSON.parse(localStorage.getItem("dly-install-plan") || "{}");
  if (fromPlanner) {
    plannedCluster = query.get("cluster") || "";
    const back = document.getElementById("return-environment");
    back.hidden = false;
    if (query.get("project")) back.querySelector("a").href = "/projects/" + encodeURIComponent(query.get("project")) + "/plans/" + encodeURIComponent(plannedCluster);
  }
  for (const [name, value] of Object.entries(saved)) {
    if (name === "cloud" || name === "execution") {
      const item = [...form.querySelectorAll("input[type=radio]")].find(
        (input) => input.name === name && input.value === value,
      );
      if (item) item.checked = true;
    } else if (name === "sharedKernel") {
      setting(name).checked = value === true;
    } else if (setting(name)) setting(name).value = value;
  }
  if (saved.router === "cloudflare") {
    setting("workerCloud").value = saved.cloud;
    form.querySelector("[name=cloud][value=cloudflare]").checked = true;
  }
  if (pickedCloud || provider) showInstallStep(1, false);
  if (saved.cloud && !provider && !pickedCloud) savedInstall = saved;
  if (saved.cloud && (saved.account || saved.cloudIdentity)) {
    selections.set(saved.cloud, { account: saved.account, identity: saved.cloudIdentity });
  }
} catch {}
discover().then(async () => {
  if (!savedInstall || plan) return;
  try {
    const active = await (await api("job")).json();
    if (!active.planId || active.status !== "ready" || plan) return;
    const restored = await (await api("review", { request: savedInstall })).json();
    if (restored.id !== active.planId || plan) return;
    plan = restored;
    await pollJob();
  } catch {}
});
