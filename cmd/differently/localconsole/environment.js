// Project setup, for a new project or one with no environment yet: Start,
// then Provider, Configuration and Review. What a plan includes is always the
// server's outline of the setup file it would write, never a list kept here.
import { button, connectionReading, icon, link, mark, outlineView, planCard, planHref, planStage, practice, projectHref, providerNames, setupStepsToggle, signIn, signInButton, status } from "./cards.js";
import { el } from "./local-dom.js";
import { paths, sandboxPath, setupPath, setupRoute } from "./routes.js";

const $ = id => document.getElementById(id);
const form = $("setup-form");
const field = name => form.elements.namedItem(name);
// The start only a practice run has: the notes example, whose chart is in
// Differently's repository, so practice keeps its check on record and can
// run it on a container service. It is made here and not in the page, so a
// normal run's page holds nothing of it.
const notesNote = practice ? el("p", "The example asks for nothing else. Its address is written as notes.example.com, which you can change under Configuration once the plan is saved.") : null;
if (practice) {
  const card = el("label", "", "choice-card");
  const input = el("input");
  input.type = "radio"; input.name = "start"; input.value = "notes";
  const slot = el("span", "", "mark");
  slot.dataset.icon = "app"; slot.setAttribute("aria-hidden", "true");
  const title = el("strong", "Notes example ");
  title.append(el("span", "Practice only", "tag-plain"));
  card.append(input, slot, title, el("small", "Deploys a small web app with a MySQL database from the example chart in Differently's repository. Practice mode can deploy it to a container service or to a cluster."));
  form.querySelector('input[name="start"][value="omarchy"]').closest("label").after(card);
  $("advanced").before(notesNote);
}
const panels = { start: $("start-step"), sandboxes: $("sandboxes-step"), provider: $("provider-step"), configuration: $("configuration-step"), review: $("review-step") };
const order = ["start", "provider", "configuration", "review"];
const cli = { gcp: "gcloud", azure: "az", aws: "aws" };
const defaults = { gcp: "us-central1", azure: "eastus", aws: "us-east-1" };
const startTitles = { openwork: "Self-host OpenWork", notes: "Notes example", android: "Android sandboxes", omarchy: "Omarchy sandboxes", sandboxes: "Run sandboxes", custom: "Custom environment" };
// The starts that are sandbox templates: the Differently template each names, and what one sandbox asks for.
const sandboxTemplates = {
  android: ["gallery-android", "Each Android sandbox asks for 4 vCPU, 8 GiB of memory and 20 GiB of disk."],
  omarchy: ["gallery-omarchy", "Each Omarchy sandbox asks for 4 vCPU, 8 GiB of memory and 32 GiB of disk."],
};
const fields = ["start", "destination", "context", "account", "location", "name", "adminEmail", "database", "cache", "mysql", "redis", "edition", "chartDir", "address", "computers", "model", "protocol", "organization", "sandboxURL", "template"];
// The address names the project, the start and the step, or a saved plan.
const route = setupRoute(location.pathname, location.search) || {};
const provider = new URLSearchParams(location.search).get("provider");

let at = "start", busy = false, project, server, local, preview, named = false, accessRun = 0, outlineRun = 0, outlineTimer;

async function call(path, body) {
  const res = await fetch(path, body === undefined ? {} : {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  const out = await res.json().catch(() => ({}));
  if (!res.ok) {
    const error = new Error(out.problem || out.error?.message || out.message || "The console could not finish the request. Try again.");
    error.field = out.field;
    throw error;
  }
  return out;
}
const say = text => { $("status").textContent = text || ""; };
const isBox = name => field(name).type === "checkbox";
const draftKey = () => "dly-project-setup-v1:" + (project?.id || "new");
function remember() {
  const values = Object.fromEntries(fields.map(name => [name, isBox(name) ? field(name).checked : field(name).value]));
  try { sessionStorage.setItem(draftKey(), JSON.stringify({ values, at, named })); } catch { /* A draft is a convenience. */ }
}
function restore() {
  let draft;
  try { draft = JSON.parse(sessionStorage.getItem(draftKey()) || "null"); } catch { return; }
  if (!draft?.values) return;
  for (const name of fields) {
    const value = draft.values[name];
    if (isBox(name)) field(name).checked = value === true;
    else if (typeof value === "string" && value) field(name).value = value;
  }
  named = draft.named === true;
  return order.includes(draft.at) ? draft.at : "start";
}

function request() {
  const value = name => field(name).value.trim();
  const destination = value("destination");
  const custom = value("start") === "custom";
  const template = sandboxTemplates[value("start")]?.[0];
  if (template) {
    return { ...(project ? { projectId: project.id, installation: server?.installation || "" } : {}), name: value("name"), preset: "sandboxes", template,
      destination, account: value("account"), location: value("location") };
  }
  // The notes example is a template only practice offers.
  const notes = value("start") === "notes";
  const advanced = !custom && !notes && value("edition") === "runner";
  const computers = advanced && field("computers").checked;
  const runner = computers ? Object.fromEntries(["model", "protocol", "organization", "sandboxURL", "template"].map(key => [key, value(key)])) : {};
  return {
    ...(project ? { projectId: project.id, installation: server?.installation || "" } : {}), name: value("name"), preset: custom ? "custom" : notes ? "notes" : "openwork", destination, ...runner, computers,
    chartDir: advanced ? value("chartDir") : "", address: advanced ? value("address") : "",
    context: destination === "context" ? value("context") : "",
    account: destination === "context" ? "" : value("account"), location: destination === "context" ? "" : value("location"),
    adminEmail: custom || notes ? "" : value("adminEmail"),
    database: custom ? (field("mysql").checked ? "container" : "off") : value("database"),
    cache: custom ? (field("redis").checked ? "container" : "off") : notes ? "off" : value("cache"),
  };
}

function header() {
  const start = field("start").value;
  const back = $("back");
  $("crumb-project").hidden = !project;
  if (project) {
    $("title").textContent = project.name;
    // A project has one environment: this flow sets it up.
    $("subtitle").textContent = at !== "start" && startTitles[start] ? startTitles[start] + ". Choose where it runs and what it includes." : "Choose how this project starts.";
    back.textContent = project.name;
    back.href = projectHref(project.id);
  } else if (server?.authenticated) {
    $("title").textContent = "New project";
    $("subtitle").textContent = "A project holds an application, or sandboxes for your agents. Name it and choose how to start. Nothing is created until you have reviewed the plan.";
  } else {
    $("title").textContent = "New plan";
    $("subtitle").textContent = at === "start" ? "Choose what to plan." : startTitles[start];
  }
  document.title = (project?.name || "New project") + " · Project setup · Differently";
}

// Each cloud's own managed service for a need: the product a plan creates,
// as the recipes in internal/needs name it, and why it is the one chosen.
const managedServices = {
  database: {
    gcp: ["Cloud SQL for MySQL", "Google runs MySQL 8.4 for you, with daily backups, patching and failover."],
    azure: ["Azure Database for MySQL Flexible Server", "Microsoft runs MySQL 8.4 for you, with backups, patching and failover. It is the MySQL service Azure offers for new servers."],
    aws: ["Amazon RDS for MySQL", "AWS runs MySQL 8.4 for you, with backups, patching and failover."],
  },
  cache: {
    gcp: ["Memorystore for Valkey", "Google runs Valkey for you. It speaks the Redis protocol OpenWork uses."],
    azure: ["Azure Managed Redis", "Microsoft recommends this Redis service. Azure Cache for Redis takes no new caches."],
    aws: ["Amazon ElastiCache for Valkey", "AWS runs Valkey for you. It speaks the Redis protocol OpenWork uses, and costs less than Redis OSS there."],
  },
};

// appName is the application the chosen template deploys, as a sentence names it.
const appName = () => field("start").value === "notes" ? "the example" : "OpenWork";

function showManaged(set, kind, cloud, offered) {
  const [product, reason] = managedServices[kind][cloud] || [];
  const markBox = set.querySelector("[data-managed-mark]");
  // The logo comes from this table, never from a value on the page.
  const logo = { gcp: "/gcp.png", azure: "/azure.png", aws: "/aws.png" }[cloud];
  if (logo) {
    const img = el("img"); img.src = logo; img.alt = "";
    markBox.replaceChildren(img);
  } else markBox.replaceChildren(icon(kind));
  set.querySelector("[data-managed-title]").textContent = product || "Managed service";
  const pick = set.querySelector("[data-managed-pick]");
  if (pick) pick.hidden = !offered;
  const note = set.querySelector("[data-managed-note]");
  const what = kind === "database" ? "MySQL" : "Redis";
  note.textContent = !cloud ? `This needs a cloud provider, because a cluster you already run has no managed ${what} to create.`
    : practice ? `${reason} Practice mode simulates it, so nothing is created or billed. In a normal run ${providerNames[cloud]} bills it to your account.`
    : `${reason} ${providerNames[cloud]} bills it to your account, and the review shows the monthly estimate.`;
  const why = set.querySelector("[data-managed-why]");
  const app = appName();
  if (why) why.textContent = cloud
    ? `For people relying on it, use ${product}, because ${app} keeps its data there. A database in the cluster is quicker for trying it out.`
    : `${app[0].toUpperCase()}${app.slice(1)} keeps its data here.`;
}

function controls() {
  const dest = field("destination").value;
  const cloud = dest && dest !== "context";
  const start = field("start").value;
  const custom = start === "custom";
  const naming = !project && Boolean(server?.authenticated);
  $("name-fields").hidden = !naming;
  $("start-legend").textContent = project ? "What do you want to add?" : "How do you want to start?";
  $("start-next").textContent = naming ? "Create project and continue" : "Continue";
  $("context-fields").hidden = dest !== "context";
  $("cloud-fields").hidden = !cloud;
  $("account-label").textContent = { gcp: "Google Cloud project ID", azure: "Azure subscription ID", aws: "AWS account ID" }[dest] || "Account";
  field("account").placeholder = { gcp: "my-project", azure: "Subscription ID", aws: "12-digit account ID" }[dest] || "";
  const template = sandboxTemplates[start];
  const notes = start === "notes";
  $("openwork-fields").hidden = custom || Boolean(template);
  $("admin-field").hidden = custom || notes || Boolean(template);
  // The notes example has a database and nothing else to choose.
  form.querySelector('fieldset[data-kind="cache"]').hidden = notes;
  $("advanced").hidden = notes;
  if (notesNote) notesNote.hidden = !notes;
  for (const span of form.querySelectorAll("[data-app]")) span.textContent = appName();
  $("custom-fields").hidden = !custom;
  $("sandbox-fields").hidden = !template;
  $("sandbox-note").textContent = template?.[1] || "";
  // A sandbox template plans its own cluster.
  const existing = form.querySelector('[name="destination"][value="context"]');
  existing.dataset.unavailable = template ? "true" : "";
  if (template && dest === "context") existing.checked = false;
  $("provider-note").hidden = !template;
  field("mysql").setCustomValidity(custom && !field("mysql").checked && !field("redis").checked ? "Choose at least one service." : "");
  for (const name of ["database", "cache"]) {
    const managed = form.querySelector(`[name="${name}"][value="managed"]`);
    // A managed service needs a cloud. Practice mode simulates it.
    const offered = cloud;
    managed.dataset.unavailable = offered ? "" : "true";
    if (!offered && field(name).value === "managed") field(name).value = name === "database" ? "container" : "off";
    showManaged(managed.closest("fieldset"), name, cloud ? dest : "", offered);
  }
  const runner = field("edition").value === "runner";
  $("runner-fields").hidden = !runner;
  $("computers-fields").hidden = !runner || !field("computers").checked;
  for (const [id, panel] of Object.entries(panels)) {
    panel.hidden = id !== at;
    for (const input of panel.querySelectorAll("input, select, button")) {
      input.disabled = id !== at || busy || Boolean(input.closest("[hidden]")) || input.dataset.unavailable === "true";
    }
  }
  if (at === "review" && local?.pinned) $("save").disabled = true;
  const position = at === "sandboxes" ? 1 : order.indexOf(at);
  for (const [i, li] of [...$("progress").children].entries()) {
    li.classList.toggle("is-done", i < position);
    if (i === position) li.setAttribute("aria-current", "step");
    else li.removeAttribute("aria-current");
  }
  header();
}

// Each step has its own address, so Back, Forward and reload keep the place.
function address() {
  const start = at === "start" ? "" : field("start").value;
  return setupPath(project?.id, start, start && (at === "sandboxes" ? "capacity" : at));
}
function go(to, focus = true, record = "pushState") {
  at = to;
  if (record && address() !== location.pathname + location.search) history[record](null, "", address());
  say("");
  controls();
  if (to === "provider") { showConnections(); checkAccess(); }
  if (to === "configuration") refreshOutline();
  if (focus) (panels[to].querySelector("h2") || $("title")).focus();
  remember();
}

// The first name offered follows the project, so two projects' plans differ.
function suggestName() {
  if (named) return;
  const base = (project?.name || field("projectName").value || "my").toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^[^a-z]+|-+$/g, "") || "my";
  const suffix = { custom: "-services", android: "-android", omarchy: "-omarchy", notes: "-notes" }[field("start").value] || "-openwork";
  field("name").value = base.slice(0, 40 - suffix.length).replace(/-+$/, "") + suffix;
}

async function readLocal() {
  local = await call("/local/environment");
  if (local.chartDir && !field("chartDir").value) field("chartDir").value = local.chartDir;
  $("contexts").replaceChildren(...(local.contexts || []).map(name => new Option(name, name)));
  $("context-note").textContent = local.contexts?.length ? "Clusters kubectl knows on this machine are suggested. You can also type one you will connect later." :
    "kubectl knows no cluster on this machine. Type the name of one you will connect before deploying, or choose a cloud provider.";
  if (local.contexts?.length === 1 && !field("context").value) field("context").value = local.contexts[0];
}

let connectionStates;
async function showConnections() {
  if (!connectionStates) {
    try {
      const rows = await call("/local/connections");
      connectionStates = Object.fromEntries(rows.map(r => [{ gcloud: "gcp", az: "azure", aws: "aws", kubectl: "kubernetes" }[r.tool], r.state]));
    } catch { return; }
  }
  for (const slot of form.querySelectorAll("[data-connection]")) {
    const reading = connectionReading(slot.dataset.connection, connectionStates[slot.dataset.connection]);
    slot.replaceChildren(status(reading.tone, reading.text));
  }
}

// Reads the signed-in CLI for the chosen cloud, fills in what it knows and
// offers the sign-in here, so the step is never left.
async function checkAccess() {
  const run = ++accessRun, destination = field("destination").value, account = field("account").value.trim();
  const box = $("access-result");
  box.replaceChildren();
  if (!destination || destination === "context") return;
  if (!field("location").value) field("location").value = defaults[destination];
  const current = () => run === accessRun && at === "provider";
  const again = () => button("Check again", checkAccess, "btn btn-small");
  if (destination === "aws") {
    box.append(status("wait", "Checking your AWS sign-in…"));
    try {
      const { state } = await call("/local/connections/check", { provider: "aws" });
      if (!current()) return;
      connectionStates = { ...connectionStates, aws: state };
      showConnections();
      const reading = connectionReading("aws", state);
      box.replaceChildren(status(reading.tone, reading.text));
      // The account the CLI is signed in to is the one a plan deploys to.
      if (state === "verified" && !field("account").value) {
        const host = await call("/local/environment/access?cloud=aws").catch(() => null);
        if (current() && host?.account && !field("account").value) { field("account").value = host.account; remember(); }
      }
      if (state !== "verified" && practice) box.append(el("p", "You can keep planning. Deploying needs a sign-in."), signIn("aws", checkAccess, { label: "Sign in to AWS", again: true, alive: current }));
      else if (state !== "verified") box.append(el("p", "You can keep planning. To deploy, sign in with the AWS CLI, using aws sso login for IAM Identity Center, then check again."), again());
    } catch { if (current()) box.replaceChildren(status("warn", "Couldn't verify access"), again()); }
    return;
  }
  box.append(status("wait", `Checking your ${providerNames[destination]} sign-in…`));
  try {
    const host = await call("/local/environment/access?" + new URLSearchParams({ cloud: destination, account }));
    if (!current()) return;
    $("accounts").replaceChildren(...(host.accounts || []).map(entry => new Option(entry.name || entry.id, entry.id)));
    if (!field("account").value && host.account) { field("account").value = host.account; remember(); }
    box.replaceChildren();
    connectionStates = { ...connectionStates, [destination]: !host.installed ? "missing" : !host.signedIn || host.signInExpired ? "no-account" : host.ready ? "verified" : "selected" };
    showConnections();
    if (!host.installed) {
      box.append(status("idle", `The ${cli[destination]} CLI is not installed`), el("p", "You can keep planning. Deploying needs the CLI on this machine."), setupStepsToggle(destination));
      return;
    }
    if (!host.signedIn || host.signInExpired) {
      box.append(status("warn", host.signInExpired ? "Sign-in expired" : "Sign-in needed"));
      // The control follows the sign-in and checks again when the CLI is done.
      const actions = el("p", "", "ph-actions");
      actions.append(signIn(destination, checkAccess, { label: "Sign in to " + providerNames[destination], again: true, alive: current }));
      box.append(el("p", "You can keep planning without signing in, and your choices here are kept. Deploying needs a sign-in."), actions);
      return;
    }
    box.append(status(host.ready ? "good" : "idle", host.ready ? "Connected" : "Signed in, access to this account not confirmed"),
      el("p", [host.identity && "Signed in as " + host.identity, host.message].filter(Boolean).join(" · ")));
    for (const fix of (host.fixes || []).filter(f => ["enable-api", "register-provider"].includes(f.id))) {
      const action = button(fix.label, async () => {
        action.disabled = true;
        const progress = el("p", "Starting…"); box.append(progress);
        try {
          await call("/local/install/fix", { cloud: destination, account: host.account, identity: host.identity || "", fix: fix.id });
          while (current()) {
            const job = await call("/local/install/fix");
            if (!current()) return;
            if (job.status === "failed") throw new Error(job.error);
            if (job.status === "ready") { await checkAccess(); return; }
            progress.textContent = job.steps?.at(-1) || "Waiting for the provider…";
            await new Promise(resolve => setTimeout(resolve, 1500));
          }
        } catch (e) {
          if (current()) progress.textContent = e.message + " Check the account's permission to enable this service, then check again.";
        }
      }, "btn btn-small");
      box.append(el("p", fix.detail), action);
    }
  } catch (e) { if (current()) box.replaceChildren(status("warn", "Couldn't verify access"), el("p", e.message + " You can keep planning and check access later."), again()); }
}

// Included in this plan: asked of the server on every change, from the same
// request the save sends.
function refreshOutline() {
  clearTimeout(outlineTimer);
  outlineTimer = setTimeout(async () => {
    const run = ++outlineRun;
    try {
      const outline = await call("/local/environment/outline", request());
      if (run !== outlineRun) return;
      $("live-where").textContent = outline.where;
      $("live-outline").replaceChildren(outlineView(outline, { connections: false }));
    } catch (e) {
      if (run !== outlineRun) return;
      $("live-where").textContent = "";
      $("live-outline").replaceChildren(el("p", "The preview needs one more thing: " + e.message + ".", "outline-problem"));
    }
  }, 200);
}

function renderReview() {
  const r = request();
  $("review-title").textContent = "Review " + r.name;
  $("review-where").textContent = [preview.outline.title, preview.outline.where].join(" · ");
  $("review-outline").replaceChildren(outlineView(preview.outline));
  const next = preview.outline.next === "infrastructure"
    ? "Next you review the infrastructure. The cluster is created, and billed, only when you apply that review."
    : "Next you review the services against the cluster. They are deployed only when you confirm that review.";
  $("save-note").replaceChildren(el("strong", "Save plan writes files on this machine. Nothing is created yet. "), next);
  if (practice) $("save-note").append(el("p", "A normal run saves the same plan. Practice mode saves it in the practice folder, and the cloud and the cluster it names are simulated.", "practice-note"));
  const needs = [];
  const needTool = name => { if (!local.tools[name]) needs.push("Install " + name + " on this machine."); };
  needTool("helm"); needTool("kubectl");
  if (preview.cloud) {
    needTool(cli[preview.cloud]);
    if (!local.tools.tofu && !local.tools.terraform) needs.push("Install OpenTofu or Terraform to create the cloud resources.");
  } else if (!local.contexts?.includes(preview.context)) {
    needs.push("Connect kubectl to " + preview.context + " before the services are reviewed.");
  }
  const refs = r.preset === "openwork" ? ["OPENWORK_REGISTRY_USERNAME", "OPENWORK_REGISTRY_TOKEN"] : [];
  if (r.database === "existing") refs.push(r.preset === "notes" ? "NOTES_DATABASE_URL" : "OPENWORK_DATABASE_URL");
  if (r.cache === "existing") refs.push("OPENWORK_REDIS_URL");
  const missing = refs.filter(key => !local.references[key]);
  if (missing.length) needs.push("Set " + missing.join(" and ") + " in the shell that starts the console, then restart it." + (r.preset === "openwork" ? " The registry sign-in needs read access to the OpenWork chart and images." : ""));
  if (preview.address) {
    needs.push("Route " + preview.address + " and api." + preview.address + " to the cluster ingress with TLS, and the models hostname to the OpenWork gateway Service.");
    if (preview.computers) needs.push("Workbot needs its HTTPS route, a usable model and a reachable Differently project with the selected computer template.");
  }
  if (r.preset === "custom" && r.database === "container") needs.push("MySQL needs a default StorageClass on the cluster.");
  if (!needs.length) needs.push("Nothing is missing on this machine.");
  $("requirements").replaceChildren(...needs.map(note => el("li", note)));
  $("yaml").textContent = preview.yaml;
  $("preview-path").textContent = preview.file;
  if (local.pinned) $("save-note").replaceChildren("This console was started with -f, so it keeps to that setup file. Start differently console without -f to save a new plan.");
}

function sandboxesStep() {
  const body = $("sandboxes-body");
  const pools = (server?.pools || []).filter(p => p.enabled && !p.draining && p.health === "healthy");
  const names = [...new Set(pools.map(p => providerNames[p.cloud] || providerNames[p.adapter] || p.adapter))];
  const setups = el("div", "", "choice-grid");
  for (const [id, name, detail] of [["gcp", "Google Cloud", "Creates a new GKE cluster."], ["azure", "Microsoft Azure", "Creates a new AKS cluster."], ["opensandbox", "OpenSandbox", "Runs on a cluster you run."], ["daytona", "Daytona", "An external provider runs the sandboxes."], ["freestyle", "Freestyle", "An external provider runs the sandboxes."]]) {
    const choice = link("", "/local/provider/setup?provider=" + id, "choice-card");
    choice.append(mark(id), el("strong", name), el("small", detail));
    setups.append(choice);
  }
  if (!server?.authenticated) {
    $("sandboxes-title").textContent = "Sandboxes need the Differently server";
    body.replaceChildren(el("p", "Sandboxes are placed by your Differently server, which isn't answering. Start it and return to this project."));
  } else if (pools.length) {
    $("sandboxes-title").textContent = "Capacity is available";
    const text = `${pools.length === 1 ? "1 pool" : pools.length + " pools"} can take a sandbox now, on ${names.join(", ")}. Next you choose where it runs and its size, then review before it starts.`;
    const more = el("details");
    more.append(el("summary", "Set up another provider instead"), setups);
    const actions = el("p", "", "ph-actions");
    actions.append(link("Create a sandbox", sandboxPath(project.id), "btn-primary"));
    body.replaceChildren(el("p", text), actions, more);
  } else {
    $("sandboxes-title").textContent = "This project needs capacity first";
    body.replaceChildren(el("p", "No pool on this server can take a sandbox right now. Set up a provider, then return to this project to create a sandbox."), setups);
  }
}

const quote = word => "'" + word.replaceAll("'", "'\\''") + "'";

// After saving, the wizard gives way to the plan: what it is, three separate
// facts about it, and the one action that fits it now.
function showSaved(plan, focus = true) {
  at = "saved";
  form.hidden = true; $("progress").hidden = true;
  say("");
  plan.name ||= plan.file.split(/[\\/]/).at(-2);
  // The project's name comes from the server now, not from when the plan was saved.
  const owner = plan.project && project?.id === plan.project.projectId ? project : undefined;
  $("title").textContent = owner ? owner.name : plan.name;
  $("subtitle").textContent = owner ? "Saved plan" : plan.project ? "Saved for a project this console can't read right now." : "Saved on this machine. No project is recorded for this plan.";
  $("crumb-project").hidden = !owner;
  $("back").textContent = owner ? owner.name : "Summary";
  $("back").href = owner ? projectHref(owner.id) : paths.summary;
  document.title = plan.name + " · Differently";
  const custom = plan.preset === "custom";
  // A sandbox template has a cluster to create and nothing to deploy on it.
  const template = plan.preset === "sandboxes";
  const result = el("div", "", "plan-result");
  result.setAttribute("role", "status");
  const primary = button("", () => act(), "btn-primary");
  const backLink = link(owner ? "Back to project" : "Back to Summary", $("back").href, "btn");
  let stage = planStage(plan);
  // settled says the infrastructure review found nothing left to change,
  // or its practice apply finished: what a plan on a container service
  // goes by, where no reading says the target's network exists.
  let settled = false;
  const label = () => {
    primary.textContent = stage === "infrastructure" ? "Review infrastructure" : "Review services";
    primary.hidden = template && stage !== "infrastructure";
  };
  const card = planCard(plan, { heading: "h2", action: false, onObserve(observation) { stage = settled ? "services" : planStage(plan, observation); label(); } });
  label();
  card.actions.append(primary, backLink);

  async function act() {
    primary.disabled = true;
    try {
      if (stage === "infrastructure") {
        result.replaceChildren(el("p", "Reading this target and preparing the infrastructure plan…"));
        const review = await call("/local/environment/cloud-review", { file: plan.file, target: plan.target });
        const raw = el("details");
        raw.append(el("summary", "View the full infrastructure review"), el("pre", review.review));
        const how = el("details");
        how.append(el("summary", "Create it from your terminal"), el("pre", "differently cloud apply --yes -f " + quote(plan.file)));
        const count = Number.isInteger(review.actions) ? (review.actions === 1 ? "1 change" : review.actions + " changes") + " to review. " : "";
        const expired = review.problem && /sign in|log ?in|reauth/i.test(review.problem) && ["gcp", "azure"].includes(plan.cloud);
        result.replaceChildren(el("strong", expired ? `Sign in to ${providerNames[plan.cloud]} to review this cluster.` : review.problem ? "The infrastructure review needs attention" : (practice ? "Simulated infrastructure review complete" : "Infrastructure review complete")),
          el("p", review.problem || count + (practice ? "Nothing has been created. In a normal run your cloud bills for these resources once you apply them, from a terminal. Here the apply is simulated and runs from this page."
            : "Nothing has been created. Your cloud bills for these resources once you apply them.")));
        if (expired) result.append(signInButton(plan.cloud, act));
        if (!review.problem && review.actions === 0) { settled = true; stage = "services"; label(); }
        if (practice && !review.problem && review.actions > 0) result.append(practiceApply());
        result.append(raw);
        if (!practice) result.append(how);
      } else if (!custom) {
        // The application is configured and deployed in its project; a plan no project owns, under Installation.
        location.assign(owner ? projectHref(owner.id) + "/configuration?" + new URLSearchParams({ environment: plan.name }) : paths.installation);
      } else {
        result.replaceChildren(el("p", "Reading the saved services…"));
        const review = await call("/local/environment/review-services", { file: plan.file });
        const deploy = button("Deploy services", async () => {
          deploy.disabled = true;
          result.firstChild.textContent = "Deploying to " + plan.context + " and waiting for the services to be ready…";
          // The facts are read while Helm waits, so the deployment is seen in progress.
          const watching = setInterval(() => card.observe(1), 2000);
          try {
            await call("/local/environment/deploy-services", { file: plan.file, digest: review.digest });
            result.replaceChildren(el("p", (practice ? "The simulated Helm" : "Helm") + " finished the deployment. The facts above are read from the cluster again."));
          } catch (e) { result.replaceChildren(el("p", e.message)); }
          finally { clearInterval(watching); card.observe(); }
        }, "btn-primary");
        result.replaceChildren(el("p", (practice ? "Practice mode installs nothing on a real cluster. " : "") + review.description), deploy);
      }
    } catch (e) { result.replaceChildren(el("p", e.message)); }
    finally { primary.disabled = false; }
  }

  // In practice the apply a normal run leaves to the terminal runs here,
  // against the simulated cloud, and says each step as it goes.
  function practiceApply() {
    const box = el("div");
    const steps = el("div", "", "practice-steps");
    steps.setAttribute("role", "log");
    steps.hidden = true;
    const apply = button("Apply in practice", async () => {
      apply.disabled = true; primary.disabled = true;
      steps.hidden = false;
      try {
        await call("/local/practice/apply", { file: plan.file, target: plan.target });
        for (;;) {
          const job = await call("/local/practice/apply");
          steps.textContent = job.steps.join("\n");
          steps.scrollTop = steps.scrollHeight;
          if (job.status === "failed") throw new Error(job.error);
          if (job.status === "ready") break;
          await new Promise(resolve => setTimeout(resolve, 700));
        }
        const done = el("div");
        // A plan with no cluster made a network and nothing kubectl connects to.
        const cluster = (plan.outline?.parts || []).some(part => part.id === "compute" && part.billable);
        done.append(el("strong", cluster ? "The simulated cluster is ready" : "The simulated infrastructure is ready"),
          el("p", "Nothing was created or billed. " + (cluster ? "This machine now has the cluster's kubectl context, in the simulation only. " : "") + "Next, review the services."));
        result.replaceChildren(done, steps);
        settled = true;
        await card.observe();
      } catch (e) {
        box.append(el("p", e.message));
        apply.disabled = false;
      } finally { primary.disabled = false; }
    }, "btn-primary");
    box.append(apply, steps);
    return box;
  }

  const details = el("details", "", "plan-details");
  details.append(el("summary", "Details"), el("h4", "Files on this machine"), el("p", plan.file));
  const commands = [];
  if (plan.cloud) commands.push("differently cloud diff -f " + quote(plan.file), "differently cloud apply --yes -f " + quote(plan.file));
  if (custom) commands.push("helm upgrade --install environment-services " + quote(plan.file.replace(/[^/\\]+$/, "services")) + " --kube-context " + quote(plan.context) + " --namespace " + quote(plan.namespace) + " --create-namespace --wait");
  else commands.push("differently diff -f " + quote(plan.file));
  details.append(el("h4", "The same steps from a terminal"), el("pre", commands.join("\n")));
  // A stack on a container service has no cluster to forward a port from.
  if (plan.preset === "openwork" && !plan.address && plan.outline?.secret) {
    details.append(el("h4", "First sign-in, after deployment"),
      el("p", "It has no public address. Open /setup on its web service from inside the target's network, or give it an address under Configuration. Use your administrator email with the DEN_INITIAL_ADMIN_BOOTSTRAP_CODE key of " + plan.outline.secret + "."));
  } else if (plan.preset === "openwork" && !plan.address) {
    const forward = "kubectl --context " + quote(plan.context) + " -n " + quote(plan.namespace) + " port-forward --address 127.0.0.1 svc/openwork-den-";
    const guide = link("First sign-in and verification", "https://different-ai.github.io/differently/docs/guides/openwork/#deploy-den-with-the-product-cli");
    guide.target = "_blank"; guide.rel = "noreferrer";
    details.append(el("h4", "First sign-in, after deployment"),
      el("p", "Run each port forward in its own terminal and keep both open. Then open http://127.0.0.1:18480/setup and use your administrator email with the DEN_INITIAL_ADMIN_BOOTSTRAP_CODE key of the openwork Secret in this namespace."),
      el("pre", forward + "web 18480:3005\n" + forward + "api 18481:8788"), guide);
  }
  if (plan.address) {
    details.append(el("h4", "Sign-in, after deployment"), el("p", "Once DNS, TLS and the application are ready, open https://" + plan.address + "/setup. " +
      (plan.computers ? "Sign in to your OpenWork organization and start a Workbot computer, then check its placement in Differently." : "Connect a model and find your organization ID, then turn on computers in the project's Configuration and review again.")));
  }
  if (plan.cloud) {
    const providers = ["azure", "gcp"].includes(plan.cloud)
      ? link("Connect the runtime as a pool", paths.providers + "?" + new URLSearchParams({ cloud: plan.cloud, account: plan.account, cluster: plan.cluster, ...(plan.project ? { project: plan.project.projectId, installation: plan.project.installation } : {}) }))
      : link("Set up Differently on EKS", "https://different-ai.github.io/differently/docs/deploy/aws/#4-install-differently");
    details.append(el("h4", "Sandbox capacity"), el("p", "The new cluster's runtime takes sandboxes once it is connected to Differently as a pool."), providers);
  }
  card.append(result, details);
  $("saved").replaceChildren(card);
  $("saved").hidden = false;
  card.observe();
  if (focus) $("title").focus();
}

async function createProject() {
  const body = { name: field("projectName").value.trim() };
  if (server.operator) {
    const { items } = await call("/v1/admin/organizations");
    body.orgId = items.length > 1 ? field("org").value : items[0]?.id;
    if (!items.length) body.orgId = (await call("/v1/admin/organizations", { name: "default" })).id;
  }
  const created = await call("/v1/projects", body);
  // The draft moves with the project it now belongs to.
  try { sessionStorage.removeItem(draftKey()); } catch { /* Nothing to move. */ }
  project = { id: created.id, name: created.name };
  history.replaceState(null, "", setupPath(project.id));
}

form.addEventListener("input", event => {
  const name = event.target.name;
  if (name === "name") {
    named = true;
    $("name-error").hidden = true;
    field("name").removeAttribute("aria-invalid");
  }
  if (name === "destination") {
    $("accounts").replaceChildren();
    field("account").value = ""; field("location").value = "";
  }
  controls();
  if (name === "destination") checkAccess();
  if (at === "configuration") refreshOutline();
  remember();
});
field("account").addEventListener("change", checkAccess);

form.addEventListener("submit", async event => {
  event.preventDefault();
  if (busy) return;
  if (at === "provider") { suggestName(); go("configuration"); return; }
  busy = true; controls();
  try {
    if (at === "start") {
      // A project and its environment are made together, when the plan is
      // saved. Running sandboxes saves no plan, so its project is made now.
      if (!project && server?.authenticated && field("start").value === "sandboxes") {
        say("Creating the project…");
        await createProject();
      }
      busy = false;
      if (field("start").value === "sandboxes") { sandboxesStep(); go("sandboxes"); }
      else go("provider");
    } else if (at === "configuration") {
      say("Preparing your plan…");
      await readLocal();
      preview = await call("/local/environment/preview", request());
      busy = false;
      renderReview(); go("review");
    } else if (at === "review") {
      if (!project && server?.authenticated) {
        say("Creating the project…");
        await createProject();
      }
      say("Saving your plan…");
      const plan = await call("/local/environment/save", request());
      try { sessionStorage.removeItem(draftKey()); } catch { /* Already gone. */ }
      plan.name = plan.file.split(/[\\/]/).at(-2);
      history.replaceState(null, "", planHref(plan));
      showSaved(plan);
    }
  } catch (e) {
    busy = false;
    if (e.field === "name") {
      go("configuration", false);
      $("name-error").textContent = "This name is already in use on this machine. Choose another to keep your choices.";
      $("name-error").hidden = false;
      field("name").setAttribute("aria-invalid", "true");
      field("name").focus(); field("name").select();
    } else say(e.message);
  } finally { busy = false; if (at !== "saved") controls(); }
});
// Enter continues from the step on screen. The form's first submit button
// belongs to the first step, so the browser's own rule would do nothing.
form.addEventListener("keydown", event => {
  if (event.key !== "Enter" || !event.target.matches("input:not([type=checkbox], [type=radio])")) return;
  event.preventDefault();
  panels[at]?.querySelector('button[type="submit"]')?.click();
});
for (const back of form.querySelectorAll("[data-back]")) {
  back.onclick = () => go(at === "sandboxes" ? "start" : order[order.indexOf(at) - 1]);
}

// The step an address names, or the nearest earlier one the answers so far
// allow: a step opened from a link has none of the answers before it.
async function reach(step) {
  const start = field("start").value;
  if (!step || step === "start" || !Object.hasOwn(startTitles, start) || (start === "sandboxes" && !project && server?.authenticated)) return "start";
  if (start === "sandboxes") {
    if (step !== "capacity" || !project) return "start";
    sandboxesStep();
    return "sandboxes";
  }
  if (step === "provider" || !order.includes(step) || !field("destination").value) return "provider";
  if (step === "review") {
    try {
      await readLocal();
      preview = await call("/local/environment/preview", request());
      renderReview();
      return "review";
    } catch { return "configuration"; }
  }
  return "configuration";
}
// Back and Forward move between the steps. A saved plan, or another project's
// setup, is a different page: it loads again.
window.addEventListener("popstate", async () => {
  const to = setupRoute(location.pathname, location.search);
  if (at === "saved" || busy || !to || to.plan || to.open || (to.project || "") !== (project?.id || "")) { location.reload(); return; }
  if (Object.hasOwn(startTitles, to.start)) field("start").value = to.start;
  go(await reach(to.step), true, "replaceState");
});
for (const slot of form.querySelectorAll("[data-icon]")) slot.append(icon(slot.dataset.icon));

// A saved plan is named by its file, or by its name within a project.
async function openPlan(named, id) {
  let file = named;
  if (!/[\\/]/.test(named)) {
    const { plans } = await call("/local/projects/plans");
    file = plans.find(p => p.name === named && (!id || p.project?.projectId === id))?.file;
    if (!file) throw new Error("This saved plan is no longer on this machine.");
  }
  const plan = await call("/local/projects/plan-open", { file });
  if (plan.project) {
    try {
      const found = await call("/v1/projects/" + encodeURIComponent(plan.project.projectId));
      const version = await call("/version");
      if (version.installation === plan.project.installation) project = { id: found.id, name: found.name };
    } catch { /* Shown without its project. */ }
  }
  showSaved(plan, false);
}

async function open() {
  if (route.plan) {
    try { await openPlan(route.plan, route.project); }
    catch (e) {
      form.hidden = true; $("progress").hidden = true;
      $("title").textContent = "This plan couldn't be opened";
      $("subtitle").textContent = e.message;
    }
    return;
  }
  [server] = await Promise.all([call("/local/server").catch(() => null), readLocal().catch(e => say(e.message))]);
  const id = route.project;
  if (id && server?.authenticated) {
    try {
      const found = await call("/v1/projects/" + encodeURIComponent(id));
      project = { id: found.id, name: found.name };
    } catch { say("This project isn't visible to your key. Choose one from Projects."); }
  }
  // /plans is the plan that is open; with none, or a draft, it starts a plan.
  if (route.open && local?.saved && !sessionStorage.getItem(draftKey())) {
    await openPlan(local.saved.file);
    return;
  }
  // A draft resumes at its step unless the address names a start or a provider.
  let resume = restore();
  if (Object.hasOwn(startTitles, route.start)) { field("start").value = route.start; resume = route.step; }
  if (["context", "azure", "gcp", "aws"].includes(provider)) { field("destination").value = provider; resume = ""; }
  if (!server?.authenticated) {
    $("no-server").hidden = false;
    $("no-server").textContent = (server?.reachable ? "This console isn't signed in to your Differently server" : "Your Differently server isn't answering") +
      ", so a project can't be created now. You can still plan on this machine. The plan is listed under Setup files on this machine until a project owns it.";
    form.querySelector('[name="start"][value="sandboxes"]').dataset.unavailable = "true";
  } else if (!project && server.operator) {
    try {
      const { items } = await call("/v1/admin/organizations");
      field("org").replaceChildren(...items.map(o => new Option(o.name, o.id)));
      $("org-field").hidden = items.length < 2;
      $("org-note").hidden = items.length > 0;
    } catch { /* Asked again when the project is created. */ }
  }
  // A choice made on the project's page is not asked again: an address that
  // names a start and no step opens that start's first step.
  if (project && Object.hasOwn(startTitles, route.start) && !route.step) resume = route.start === "sandboxes" ? "capacity" : "provider";
  go(await reach(resume), false, "replaceState");
}
controls();
open().catch(e => { controls(); say(e.message); });
