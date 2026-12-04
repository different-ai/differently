import { el, glyph } from "./local-dom.js";
const $ = id => document.getElementById(id);
const form = $("environment-form");
const field = name => form.elements.namedItem(name);
const steps = [$("destination-step"), $("connection-step"), $("services-step"), $("review-step")];
const cloudName = { gcp: "Google Cloud", azure: "Azure", aws: "AWS" };
const cli = { gcp: "gcloud", azure: "az", aws: "aws" };
const dbText = {
  container: "One MySQL pod with a 10 GiB volume. Requires a default StorageClass. Evaluation data has no backups.",
  managed: "Creates a billed cloud database on the target network. Review its size and backup settings in Stacks.",
  existing: "Set OPENWORK_DATABASE_URL in the console’s shell to the connection URL of a MySQL database reachable from the cluster.",
};
const cacheText = {
  container: "One password-protected cache in the stack namespace. Den will allow a connection without TLS on this private cluster network.",
  managed: "Creates a billed Redis service on the target network and supplies its connection to Den.",
  existing: "Set OPENWORK_REDIS_URL in the console’s shell to a rediss:// connection reachable from the cluster.",
};
let step = 0, preview, local, savedPlan, busy = false, interacted = false, checkRun = 0;
const fields = ["preset", "mysql", "redis", "name", "destination", "context", "account", "location", "adminEmail", "database", "useCache", "cache", "edition", "chartDir", "address", "computers", "model", "protocol", "organization", "sandboxURL", "template"];
const query = new URLSearchParams(location.search);
const scoped = query.has("project") || query.has("installation");
const owner = scoped ? {projectId:query.get("project"), installation:query.get("installation")} : {};
const projectURL = "/#projects?" + new URLSearchParams({project:owner.projectId});
const draftKey = "dly-environment-planner-v1" + (scoped ? ":" + JSON.stringify(owner) : "");
let project, scopeReady = !scoped;

function serviceCards(panel, plan) {
  const items = [];
  const add = (icon, name, detail) => {
    const card = el("div", "", "service-tile");
    card.append(glyph(icon), el("strong", name), el("small", detail));
    items.push(card);
  };
  if (plan.preset !== "custom") {
    add("monitor", "OpenWork server", "Web app and API");
    if (plan.address || plan.chartDir) add("cloud", "Model gateway", "Model connections");
    if (plan.computers) add("box", "Workbot", "Computer runner");
  }
  function service(mode, title, icon, local) {
    const detail = {container:local, managed:"Managed service", existing:"Existing service"}[mode];
    if (detail) add(icon, title, detail);
  }
  service(plan.database, "MySQL", "database", "10 GiB volume");
  service(plan.cache, "Redis", "layers", "In-memory cache");
  panel.replaceChildren(...items);
}

async function call(path, body) {
  const res = await fetch(path, body === undefined ? {} : {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  const out = await res.json().catch(() => ({}));
  if (!res.ok) {
    const error = new Error(out.problem || out.message || "The console could not finish the request. Try again.");
    error.field = out.field;
    throw error;
  }
  return out;
}
function element(tag, text) {
  const node = document.createElement(tag);
  node.textContent = text;
  return node;
}
function options(id, names) {
  $(id).replaceChildren(...names.map(name => new Option(name, name)));
}
function remember(savedFile) {
  const values = Object.fromEntries(fields.map(name => [name, field(name).type === "checkbox" ? field(name).checked : field(name).value]));
  try { sessionStorage.setItem(draftKey, JSON.stringify({ values, step, savedFile, version:2 })); } catch {}
}
function request() {
  const value = name => field(name).value.trim();
  const destination = value("destination");
  const custom = value("preset") === "custom";
  const advanced = !custom && value("edition") === "runner";
  const computers = advanced && field("computers").checked;
  const runner = computers ? Object.fromEntries(["model", "protocol", "organization", "sandboxURL", "template"].map(key => [key, value(key)])) : {};
  return { ...owner, name: value("name"), preset: value("preset"), destination, ...runner, computers,
    chartDir:advanced ? value("chartDir") : "", address:advanced ? value("address") : "", context: destination === "context" ? value("context") : "",
    account: destination === "context" ? "" : value("account"), location: destination === "context" ? "" : value("location"),
    adminEmail: custom ? "" : value("adminEmail"), database: custom ? (field("mysql").checked ? "container" : "off") : value("database"),
    cache: custom ? (field("redis").checked ? "container" : "off") : (field("useCache").checked ? value("cache") : "off") };
}
function controls() {
  const dest = field("destination").value;
  const cloud = dest !== "context";
  const custom = field("preset").value === "custom";
  $("custom-services").hidden = !custom;
  $("openwork-services").hidden = custom;
  $("environment-title").textContent = custom ? "Create a custom environment" : "Self-host OpenWork";

  field("mysql").setCustomValidity(custom && !field("mysql").checked && !field("redis").checked ? "Choose at least one service." : "");
  $("context-fields").hidden = cloud;
  $("cloud-fields").hidden = !cloud;
  $("access-actions").hidden = !["azure", "gcp"].includes(dest);
  $("account-label").textContent = { gcp: "Google Cloud project ID", azure: "Azure subscription ID", aws: "AWS account ID" }[dest] || "Account";
  field("account").placeholder = { gcp: "my-project", azure: "Subscription ID", aws: "12-digit account ID" }[dest] || "";
  field("location").placeholder = { gcp: "us-central1", azure: "eastus", aws: "us-east-1" }[dest] || "";
  for (const id of ["database", "cache"]) {
    const managed = field(id).querySelector('[value="managed"]');
    managed.disabled = !cloud;
    if (!cloud && field(id).value === "managed") field(id).value = "container";
  }
  $("preset-services").hidden = step >= 3;
  if (step < 3) serviceCards($("preset-services"), request());
  const runner = field("edition").value === "runner";
  $("edition-note").textContent = runner ? "The chart supplies the settings for Den, the gateway and optional Workbot computers." :
    "Den Web and Den API run together. First sign-in uses a private connection from this machine.";
  $("release-limit").hidden = runner;
  $("runner-fields").hidden = !runner;
  $("computers-fields").hidden = !runner || !field("computers").checked;
  $("cache-fields").hidden = !field("useCache").checked;
  $("database-note").textContent = dbText[field("database").value];
  $("cache-note").textContent = cacheText[field("cache").value];
  $("sandbox-note").textContent = cloud ? "The cloud plan includes OpenSandbox. Connect the runtime to a Differently pool after preparing the cluster." :
    "Your cluster stays under your management. Use Set up providers to connect sandbox capacity, then create a test sandbox from Sandboxes.";
  for (const [i, panel] of steps.entries()) {
    panel.hidden = i !== step;
    for (const input of panel.querySelectorAll("input, select, button")) {
      input.disabled = i !== step || busy || !scopeReady || Boolean(input.closest("[hidden]"));
    }
  }
  field("account").required = field("location").required = cloud;
  field("context").required = !cloud;
  $("save").disabled ||= Boolean(local?.pinned);
  for (const [i, li] of document.querySelectorAll(".progress li").entries()) {
    if (i === step) li.setAttribute("aria-current", "step");
    else li.removeAttribute("aria-current");
  }
}
function go(to, focus = true) {
  step = to;
  $("status").textContent = "";
  controls();
  if (focus) steps[step].querySelector("h2").focus();
  remember();
}
async function readLocal() {
  local = await call("/local/environment");
  if (local.chartDir && !field("chartDir").value) field("chartDir").value = local.chartDir;
  options("contexts", local.contexts || []);
  $("context-note").textContent = local.contexts?.length ? "Choose a context from this machine or type one you will connect later." :
    "No kubectl contexts were found. You can enter a future context name now, or go back to choose a cloud provider.";
  $("current-file").hidden = !local.file;
  $("current-path").textContent = local.file || "";
}
function renderReview() {
  const r = request();
  const chosen = name => field(name).selectedOptions[0].textContent;
  const facts = [
    ["Destination", preview.cloud ? cloudName[preview.cloud] + " · " + r.account + " · " + r.location : "Existing cluster · " + preview.context],
    ["Sandboxes", preview.cloud ? "OpenSandbox on the planned cluster. Provider connection follows." : "Connect an existing pool or set up a sandbox provider."],
  ];
  if (r.preset === "custom") {
    facts.push(["Preset", "Custom services"], ["MySQL", r.database === "off" ? "Off" : "In cluster · 10 GiB volume"], ["Redis", r.cache === "off" ? "Off" : "In cluster · in memory"]);
  } else {
    facts.push(["Application", (preview.computers ? "Den, gateway, runner and Workbot" : preview.address ? "Den and model gateway" : "OpenWork Den") + " · chart " + preview.version],
      ["Administrator", r.adminEmail], ["MySQL", chosen("database")], ["Redis", r.cache === "off" ? "Off" : chosen("cache")]);
  }
  $("review-facts").replaceChildren(...facts.flatMap(([label, value]) => [element("dt", label), element("dd", value)]));
  const needs = [];
  const needTool = name => { if (!local.tools[name]) needs.push("Install " + name + " on this machine."); };
  needTool("helm"); needTool("kubectl");
  if (preview.cloud) {
    needTool(cli[preview.cloud]);
    if (!local.tools.tofu && !local.tools.terraform) needs.push("Install OpenTofu or Terraform to provision the cloud resources.");
    needs.push("Review the cluster and runtime in the infrastructure plan before the application. Cloud resources incur charges after apply.");
  } else if (!local.contexts?.includes(preview.context)) {
    needs.push("Connect kubectl to " + preview.context + " before running the live review.");
  }
  const refs = r.preset === "custom" ? [] : ["OPENWORK_REGISTRY_USERNAME", "OPENWORK_REGISTRY_TOKEN"];
  if (r.database === "existing") refs.push("OPENWORK_DATABASE_URL");
  if (r.cache === "existing") refs.push("OPENWORK_REDIS_URL");
  const missing = refs.filter(key => !local.references[key]);
  if (missing.length) needs.push("Set " + missing.join(" and ") + " in the shell that starts the console, then restart it. GHCR credentials need read access to the chart and Den images.");
  if (preview.address) {
    needs.push("Route " + preview.address + " and api." + preview.address + " to the cluster ingress with TLS. Route the models hostname to the OpenWork gateway Service.");
    if (!preview.cloud) needs.push("The existing cluster needs the ingress class and certificate issuer expected by this chart.");
    if (preview.computers) needs.push("Workbot needs its HTTPS route, a usable model and a reachable Differently project with the selected computer template. Check that the chart’s images match its runner configuration.");
  }
  if (r.preset === "custom") needs.push("Deploy the exported Helm chart on your chosen cluster. " + (r.database === "container" ? "MySQL needs a default StorageClass." : ""));
  else needs.push("Stacks checks the chart and cluster when you review. Saving this plan only writes local files.");
  $("requirements").replaceChildren(...needs.map(note => element("li", note)));
  const toolsLink = element("a", "Check local tools"); toolsLink.href = "/#machine";
  $("requirements").lastElementChild.append(" ", toolsLink);
  $("yaml").textContent = preview.yaml;
  $("preview-path").textContent = preview.file;
  if (local.pinned) {
    const link = element("a", "Open your pinned installation in Stacks"); link.href = "/#stacks";
    $("save-note").replaceChildren("To save a new environment, start differently console without -f. ", link, ".");
  } else {
    $("save-note").textContent = "Save this plan locally to continue to deployment review.";
  }
}
const quote = word => "'" + word.replaceAll("'", "'\\''") + "'";
function saved(plan, focus = true) {
  savedPlan = plan;
  $("cloud-review").replaceChildren();
  $("deployment-options").querySelectorAll("details").forEach(details => details.open = false);
  step = 4;
  controls(); form.hidden = true; $("saved").hidden = false;
  const custom = plan.preset === "custom";
  document.querySelector(".progress").hidden = true;
  $("current-file").hidden = true;
  $("environment-title").hidden = true;
  $("saved-name").textContent = plan.namespace;
  $("saved-destination").replaceChildren();
  const brand = el("img");
  brand.src = "/" + (plan.cloud || "kubernetes") + ".png"; brand.width = brand.height = 20; brand.alt = "";
  $("saved-destination").append(brand, el("span", [cloudName[plan.cloud] || "Kubernetes", plan.cloud ? plan.location : plan.context].filter(Boolean).join(" · ")));
  serviceCards($("saved-services"), plan);
  $("saved-next").textContent = plan.cloud ? "Review the infrastructure changes before creating cloud resources." : "Review the changes before deploying to this cluster.";
  $("deployment-options").open = false;
  $("saved-file").textContent = plan.file;
  $("review-cloud").hidden = !plan.cloud;
  $("openwork-deploy-next").hidden = custom;
  $("review-services").hidden = !custom;
  const later = $("after-cloud");
  later.hidden = !plan.cloud;
  const serviceAction = $(custom ? "review-services" : "openwork-deploy-next");
  (plan.cloud ? later : $("saved-action")).append(serviceAction);
  if (scoped) {
    $("test-sandbox").href = "/#launch?" + new URLSearchParams({project:owner.projectId});
    $("new-plan").hidden = true;
    $("saved-back").href = projectURL;
    $("saved-back").textContent = "Back to " + project.name;
  }
  $("cloud-next").hidden = !plan.cloud;
  $("cloud-commands").textContent = ["diff", "apply --yes"].map(action => "differently cloud " + action + " -f " + quote(plan.file)).join("\n");
  $("pool-next").textContent = plan.cloud ? "After the runtime is available, connect Differently to the pool on " + plan.context + ". Then launch a test sandbox to verify placement." :
    "Choose a runtime if this environment also needs sandboxes.";
  const providersQuery = new URLSearchParams({cloud:plan.cloud, account:plan.account, cluster:plan.cluster});
  $("providers").href = ["azure", "gcp"].includes(plan.cloud) ? "/install.html?" + providersQuery : plan.cloud === "aws" ? "https://different-ai.github.io/differently/docs/deploy/aws/#4-install-differently" : "/install.html";
  if (scoped && plan.cloud !== "aws") {
    const url = new URL($("providers").href);
    url.searchParams.set("project", owner.projectId);
    url.searchParams.set("installation", owner.installation);
    $("providers").href = url.href;
  }
  $("providers").textContent = plan.cloud === "aws" ? "Set up Differently on EKS" : "Set up sandbox providers";
  $("custom-deploy-next").hidden = !custom;
  $("service-review").replaceChildren();
  if (custom) {
    const dir = plan.file.replace(/[^/\\]+$/, "services");
    $("custom-command").textContent = "helm upgrade --install environment-services " + quote(dir) + " --kube-context " + quote(plan.context) + " --namespace " + quote(plan.namespace) + " --create-namespace --wait";
  }
  $("local-signin").hidden = custom || Boolean(plan.address);
  $("runner-signin").hidden = !plan.address;
  if (plan.address) {
    const admin = element("a", "Open administrator setup"); admin.href = "https://" + plan.address + "/setup"; admin.target="_blank"; admin.rel="noreferrer";
    $("runner-handoff").replaceChildren("Once DNS, TLS and the application are ready, ", admin, ". ",
      plan.computers ? "Sign in to your OpenWork organization and start a Workbot computer. Verify its placement in Differently." :
        "Connect a model and find your organization ID. In Stacks, turn on computers, fill in the new inputs and sandbox connection, then review again.");
  }
  const forward = "kubectl --context " + quote(plan.context) + " -n " + quote(plan.namespace) + " port-forward --address 127.0.0.1 svc/openwork-den-";
  $("forward-commands").textContent = forward + "web 18480:3005\n" + forward + "api 18481:8788";
  if (scoped) {
    query.set("plan", plan.namespace);
    history.replaceState(null, "", location.pathname + "?" + query);
  }
  if (focus) $("saved-name").focus();
  remember(plan.file);
}
form.addEventListener("input", event => {
  interacted = true;
  if (event.target.name === "name") {
    $("name-error").hidden = true;
    field("name").removeAttribute("aria-invalid");
  }
  if (["destination", "account"].includes(event.target.name)) {
    checkRun++; $("access-result").replaceChildren();
    if (event.target.name === "destination") {
      options("accounts", []); field("account").value = ""; field("location").value = "";
    }
  }
  controls(); remember();
});
form.addEventListener("submit", async event => {
  event.preventDefault();
  interacted = true;
  if (busy) return;
  if (step < 2) { go(step + 1); return; }
  busy = true; controls(); $("status").textContent = step === 2 ? "Preparing your plan…" : "Saving your plan…";
  try {
    if (step === 2) {
      await readLocal();
      preview = await call("/local/environment/preview", request());
      renderReview(); go(3);
    } else {
      const plan = await call("/local/environment/save", request());
      $("status").textContent = "";
      saved(plan);
    }
  } catch (e) {
    if (e.field === "name") {
      busy = false;
      go(0, false);
      $("name-error").textContent = "This name is already in use. Choose a new name to keep your service choices.";
      $("name-error").hidden = false;
      field("name").setAttribute("aria-invalid", "true");
      field("name").focus(); field("name").select();
    } else $("status").textContent = e.message;
  } finally { busy = false; controls(); }
});
for (const btn of form.querySelectorAll("[data-back]")) btn.onclick = () => go(step - 1);
$("new-plan").onclick = () => {
  $("saved").hidden = true; $("environment-title").hidden = false;
  document.querySelector(".progress").hidden = false;
  form.hidden = false; form.reset(); preview = null; savedPlan = null;
  query.delete("plan"); history.replaceState(null, "", location.pathname + (query.size ? "?" + query : ""));
  $("access-result").replaceChildren(); go(0);
  readLocal().catch(e => { $("status").textContent = e.message; });
};

$("openwork-deploy-next").onclick = async event => {
  event.preventDefault();
  const plan = savedPlan;
  try {
    const {file} = await call("/local/environment");
    if (file !== plan.file) {
      const state = await call("/local/installation/open", {dir:plan.file});
      if ((state.pinned || state.installation?.installation.file) !== plan.file) throw new Error("Open this setup file in Installation before reviewing the stack.");
    }
    if (savedPlan === plan) location.assign("/#stacks");
  } catch (e) { $("status").textContent = e.message; }
};

$("review-services").onclick = async () => {
  const plan = savedPlan, button = $("review-services"), out = $("service-review");
  button.disabled = true;
  out.textContent = "Reading the saved chart…";
  try {
    const review = await call("/local/environment/review-services", {file:plan.file});
    if (savedPlan !== plan) return;
    const deploy = element("button", "Deploy services");
    deploy.type = "button";
    deploy.className = "primary";
    out.replaceChildren(element("p", review.description), deploy);
    button.hidden = true;
    deploy.onclick = async () => {
      deploy.disabled = true;
      $("new-plan").disabled = true;
      out.firstChild.textContent = "Deploying to " + plan.context + " and waiting for ready workloads…";
      try {
        await call("/local/environment/deploy-services", {file:plan.file, digest:review.digest});
        location.assign(scoped ? projectURL : "/#summary");
      } catch (e) {
        out.textContent = e.message;
        button.hidden = false;
      } finally { $("new-plan").disabled = false; }
    };
  } catch (e) { out.textContent = e.message; }
  finally { button.disabled = false; }
};

$("review-cloud").onclick = async () => {
  const plan = savedPlan, button = $("review-cloud"), output = $("cloud-review");
  button.disabled = true;
  output.textContent = "Reading this target and preparing the Terraform plan…";
  try {
    const result = await call("/local/environment/cloud-review", {file:plan.file, target:plan.target});
    if (savedPlan === plan) {
      const details = element("details", "");
      details.append(element("summary", "View cloud review"), element("pre", result.review));
      const summary = result.problem ? "Cloud review needs attention" : "Cloud review complete";
      output.replaceChildren(el("strong", summary));
      if (result.problem) output.append(el("p", result.problem));
      else if (Number.isInteger(result.actions)) output.append(el("p", result.actions === 1 ? "1 action to review." : result.actions + " actions to review."));
      output.append(details);
    }
  } catch (e) { if (savedPlan === plan) output.textContent = e.message; }
  finally { button.disabled = false; }
};

async function checkAccess() {
  const run = ++checkRun, destination = field("destination").value, account = field("account").value.trim();
  const box = $("access-result"); box.textContent = "Checking your signed-in cloud CLI…";
  const current = () => run === checkRun;
  try {
    const host = await call("/local/environment/access?" + new URLSearchParams({cloud:destination, account}));
    if (!current()) return;
    options("accounts", (host.accounts || []).map(entry => entry.id));
    if (!account && host.account) { field("account").value = host.account; remember(); }
    box.replaceChildren(element("p", [host.identity, host.account, host.message].filter(Boolean).join(" · ")));
    for (const fix of (host.fixes || []).filter(f => ["enable-api", "register-provider"].includes(f.id))) {
      const action = element("button", fix.label); action.type = "button";
      box.append(element("p", fix.detail), action);
      action.onclick = async () => {
        action.disabled = true;
        const progress = element("p", "Starting…"); box.append(progress);
        try {
          await call("/local/install/fix", {cloud: destination, account: host.account, identity: host.identity || "", fix: fix.id});
          while (current()) {
            const job = await call("/local/install/fix");
            if (!current()) return;
            if (job.status === "failed") throw new Error(job.error);
            if (job.status === "ready") { await checkAccess(); return; }
            progress.textContent = job.steps?.at(-1) || "Waiting for the provider…";
            await new Promise(resolve => setTimeout(resolve, 1500));
          }
        } catch (e) {
          if (current()) progress.textContent = e.message + " Check the account’s permission to enable this service, then check cloud access again.";
        }
      };
    }
    if (host.installed && (!host.signedIn || host.signInExpired)) {
      const signIn = element("button", "Sign in to " + cloudName[destination]);
      signIn.type = "button";
      signIn.onclick = async () => {
        signIn.disabled = true;
        try {
          await call("/local/install/login/" + destination, {});
          if (current()) box.replaceChildren(element("p", "Finish signing in, then check cloud access again."));
        } catch (e) { if (current()) { box.append(element("p", e.message)); signIn.disabled = false; } }
      };
      box.append(signIn);
    }
  } catch (e) { if (current()) box.textContent = e.message + " You can continue planning and check access later."; }
}
$("check-access").onclick = checkAccess;
controls();
try {
  if (scoped) {
    const [version, selected] = await Promise.all([call("/version"), call("/v1/projects/" + encodeURIComponent(owner.projectId))]);
    if (!owner.projectId || !owner.installation || version.installation !== owner.installation || selected.id !== owner.projectId) throw new Error("This project is unavailable. Open Projects to choose it again.");
    project = selected;
    const crumb = document.querySelector(".crumb a");
    crumb.href = projectURL; crumb.textContent = project.name;
    scopeReady = true;
  }
  const destination = query.get("destination");
  const preset = query.get("preset");
  const hasDestination = ["context", "azure", "gcp", "aws"].includes(destination);
  const hasPreset = ["openwork", "custom"].includes(preset);
  const picked = hasDestination || hasPreset;
  const draft = !picked && JSON.parse(sessionStorage.getItem(draftKey) || "null");
  if (draft?.values) for (const name of fields) {
    if (!Object.hasOwn(draft.values, name)) continue;
    if (field(name).type === "checkbox") field(name).checked = draft.values[name] === true;
    else if (typeof draft.values[name] === "string") field(name).value = draft.values[name];
  }
  if (picked) {
    if (scoped) {
      const slug = project.name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^[^a-z]+|[-]+$/g, "").slice(0, 29);
      field("name").value = (slug || "my") + (preset === "custom" ? "-services" : "-openwork");
    }
    if (hasDestination) field("destination").value = destination;
    if (hasPreset) field("preset").value = preset;
    query.delete("destination"); query.delete("preset");
    history.replaceState(null, "", location.pathname + (query.size ? "?" + query : ""));
    controls(); remember();
  }
  const restoredStep = draft?.version === 2 ? draft.step : ({1:2, 2:3}[draft?.step] || 0);
  await readLocal();
  if (scoped && query.has("plan")) {
    const plans = await call("/local/projects/" + encodeURIComponent(owner.projectId) + "/environments?" + new URLSearchParams({installation:owner.installation}));
    const selected = plans.find(entry => entry.name === query.get("plan"));
    if (!selected) throw new Error("This saved plan is unavailable in this project.");
    if (local.file !== selected.file) {
      await call("/local/installation/open", {dir:selected.file});
      await readLocal();
    }
    if (!local.saved || local.file !== selected.file) throw new Error("Could not open the saved plan.");
    saved(local.saved, false);
  } else if (interacted || picked) { controls(); }
  else if (local.saved && ((!scoped && !draft) || draft?.savedFile === local.file)) {
    saved(local.saved, false);
  } else if (restoredStep === 3) {
    preview = await call("/local/environment/preview", request());
    renderReview(); go(3, false);
  } else go([1, 2].includes(restoredStep) ? restoredStep : 0, false);
} catch (e) { controls(); $("status").textContent = e.message; }
